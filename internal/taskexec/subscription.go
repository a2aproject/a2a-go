// Copyright 2025 The A2A Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package taskexec

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/taskupdate"
	"github.com/a2aproject/a2a-go/v2/log"
)

type localSubscription struct {
	execution     *localExecution
	queue         eventqueue.Reader
	store         taskstore.Store
	startWithTask bool
	lastSeenGen   *a2a.TaskGeneration
	consumed      bool
}

var _ Subscription = (*localSubscription)(nil)

func newLocalSubscription(e *localExecution, q eventqueue.Reader) *localSubscription {
	return &localSubscription{execution: e, queue: q, store: e.store}
}

func (s *localSubscription) TaskID() a2a.TaskID {
	return s.execution.tid
}

func (s *localSubscription) Events(ctx context.Context) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if s.consumed {
			yield(nil, fmt.Errorf("subscription already consumed"))
			return
		}
		s.consumed = true

		log.Debug(ctx, "local subscription created")

		defer func() {
			if err := s.queue.Close(); err != nil {
				log.Warn(ctx, "local subscription queue close failed", "error", err)
			} else {
				log.Debug(ctx, "local subscription destroyed")
			}
		}()

		emittedTaskVersion := taskstore.TaskVersionMissing
		if s.startWithTask {
			storedTask, err := s.store.Get(ctx, s.execution.tid)
			if err != nil && !errors.Is(err, a2a.ErrTaskNotFound) {
				yield(nil, fmt.Errorf("task snapshot loading failed: %w", err))
				return
			}

			if storedTask != nil {
				task := storedTask.Task
				terminal := task.Status.State.Terminal()
				if !skipSnapshot(task, s.lastSeenGen) || terminal {
					if !yield(task, nil) || terminal {
						return
					}
				}
				emittedTaskVersion = storedTask.Version
			}
		}

		for {
			msg, err := s.queue.Read(ctx)
			if errors.Is(err, eventqueue.ErrQueueClosed) {
				log.Info(ctx, "local subscription queue closed, falling back to promise")
				break
			}

			if err != nil {
				log.Debug(ctx, "local subscription error", "error", err)
				yield(nil, fmt.Errorf("queue read failed: %w", err))
				return
			}

			if !msg.TaskVersion.After(emittedTaskVersion) {
				log.Info(ctx, "skipping old event", "version", msg.TaskVersion, "emitted", emittedTaskVersion)
				continue
			}

			event := msg.Event
			if !yield(event, nil) {
				return
			}
			if a2aevent.IsTerminal(event) {
				return
			}
		}

		// execution might not report the terminal event in case execution context.Context was canceled which
		// might happen if event producer panics.
		log.Debug(ctx, "subscription waiting for execution promise")
		if result, err := s.execution.result.wait(ctx); err != nil || a2aevent.IsTerminal(result) {
			yield(result, err)
		}
	}
}

type remoteSubscription struct {
	tid      a2a.TaskID
	store    taskstore.Store
	queue    eventqueue.Reader
	consumed bool

	// skipActiveSnapshot is set for subscriptions to a request on an existing task. A non-terminal task snapshot is not
	// emitted, because it can be the task state from before the request, and events up to fromVersion are skipped.
	skipActiveSnapshot bool
	fromVersion        taskstore.TaskVersion
	followUp           bool
	genGuard           *generationGuard
	lastSeenGen        *a2a.TaskGeneration
}

var _ Subscription = (*remoteSubscription)(nil)

func newRemoteSubscription(queue eventqueue.Reader, store taskstore.Store, tid a2a.TaskID) *remoteSubscription {
	return &remoteSubscription{tid: tid, queue: queue, store: store}
}

// newRemoteCancelSubscription creates a subscription to the events of a cancelation. A non-terminal task snapshot
// is not emitted, because an input-required snapshot would be treated as the final event of the cancelation.
// fromVersion must be loaded before the cancel request is written, so that a refusal persisted by a fast worker
// before the snapshot is loaded is not skipped.
func newRemoteCancelSubscription(queue eventqueue.Reader, store taskstore.Store, tid a2a.TaskID, fromVersion taskstore.TaskVersion) *remoteSubscription {
	return &remoteSubscription{tid: tid, queue: queue, store: store, skipActiveSnapshot: true, fromVersion: fromVersion}
}

// newRemoteFollowUpSubscription creates a subscription to the events of a follow-up message. fromVersion must be loaded
// before the message is written, so that events persisted by a fast worker are not skipped if [SkipActiveSnapshot] is used.
func newRemoteFollowUpSubscription(queue eventqueue.Reader, store taskstore.Store, tid a2a.TaskID, fromVersion taskstore.TaskVersion) *remoteSubscription {
	return &remoteSubscription{tid: tid, queue: queue, store: store, fromVersion: fromVersion, followUp: true}
}

// SkipActiveSnapshot makes a subscription to a follow-up message in cluster mode skip a non-terminal task snapshot,
// which is the task state from before the message. Callers which wait for the result of the message use it, so that
// they don't take that state for the result.
func SkipActiveSnapshot(sub Subscription) {
	if s, ok := sub.(*remoteSubscription); ok && s.followUp {
		s.skipActiveSnapshot = true
	}
}

func (s *remoteSubscription) TaskID() a2a.TaskID {
	return s.tid
}

func (s *remoteSubscription) Events(ctx context.Context) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if s.consumed {
			yield(nil, fmt.Errorf("subscription already consumed"))
			return
		}
		s.consumed = true

		log.Debug(ctx, "remote subscription created")

		defer func() {
			if err := s.queue.Close(); err != nil {
				log.Warn(ctx, "remote subscription queue close failed", "error", err)
			} else {
				log.Debug(ctx, "remote subscription destroyed")
			}
		}()

		storedTask, err := s.store.Get(ctx, s.tid)
		if err != nil && !errors.Is(err, a2a.ErrTaskNotFound) {
			yield(nil, fmt.Errorf("task snapshot loading failed: %w", err))
			return
		}

		snapshotVersion := taskstore.TaskVersionMissing
		if s.genGuard != nil {
			emit, err := s.genGuard.prepare(ctx, storedTask, s.skipActiveSnapshot)
			if err != nil {
				yield(nil, err)
				return
			}
			if emit != nil {
				if !yield(emit, nil) || emit.Status.State.Terminal() {
					return
				}
			}
			snapshotVersion = storedTask.Version
			if !s.genGuard.passed && s.skipActiveSnapshot {
				snapshotVersion = s.fromVersion
			}
		} else if storedTask != nil {
			task := storedTask.Task
			terminal := task.Status.State.Terminal()
			if (!s.skipActiveSnapshot && !skipSnapshot(task, s.lastSeenGen)) || terminal {
				if !yield(task, nil) || terminal {
					return
				}
			}
			snapshotVersion = storedTask.Version
			if s.skipActiveSnapshot {
				snapshotVersion = s.fromVersion
			}
		} else if s.skipActiveSnapshot {
			snapshotVersion = s.fromVersion
		}

		for {
			msg, err := s.queue.Read(ctx)
			if err != nil {
				log.Debug(ctx, "remote subscription error", "error", err)
				yield(nil, err)
				return
			}
			if msg.TaskVersion != taskstore.TaskVersionMissing && !msg.TaskVersion.After(snapshotVersion) {
				log.Info(ctx, "skipping old event", "event", msg.Event, "version", msg.TaskVersion)
				continue
			}
			// A task store which publishes its updates delivers the history update made for
			// the caller's message. It is not an agent response and must not end the subscription.
			if m, ok := msg.Event.(*a2a.Message); ok && m.Role == a2a.MessageRoleUser {
				log.Debug(ctx, "skipping user message", "id", m.ID)
				continue
			}
			if s.genGuard != nil {
				pending, skip, err := s.genGuard.check(ctx, msg.Event)
				if err != nil {
					yield(nil, err)
					return
				}
				if skip {
					continue
				}
				if pending != nil {
					if !yield(pending, nil) {
						return
					}
				}
			}
			if !yield(msg.Event, nil) {
				return
			}
			if a2aevent.IsTerminal(msg.Event) {
				return
			}
		}
	}
}

type generationGuard struct {
	store           taskstore.Store
	tid             a2a.TaskID
	expected        a2a.TaskGeneration
	messageID       string
	passed          bool
	pendingSnapshot *a2a.Task
}

func newGenerationGuard(store taskstore.Store, tid a2a.TaskID, expected a2a.TaskGeneration, messageID string) *generationGuard {
	return &generationGuard{store: store, tid: tid, expected: expected, messageID: messageID}
}

func (g *generationGuard) prepare(ctx context.Context, storedTask *taskstore.StoredTask, skipActiveSnapshot bool) (*a2a.Task, error) {
	if storedTask == nil || storedTask.Task == nil {
		return nil, fmt.Errorf("task snapshot loading failed: %w", a2a.ErrTaskNotFound)
	}
	task := storedTask.Task
	target := g.expected + 1
	if task.Generation >= target {
		if !taskHasMessageAt(ctx, task, target, g.messageID) {
			return nil, generationMismatchError(g.tid, g.expected, task.Generation)
		}
		g.passed = true
		return task, nil
	}
	if task.Status.State.Terminal() {
		return nil, fmt.Errorf("task in a terminal state %q: %w", task.Status.State, a2a.ErrUnsupportedOperation)
	}
	if !skipActiveSnapshot {
		g.pendingSnapshot = task
	}
	return nil, nil
}

func (g *generationGuard) check(ctx context.Context, event a2a.Event) (pending *a2a.Task, skip bool, err error) {
	if g.passed {
		return nil, false, nil
	}
	resolved, err := g.verifyEventGeneration(ctx, event)
	if err != nil {
		return nil, false, err
	}
	if !resolved {
		return nil, true, nil
	}
	g.passed = true
	pending, g.pendingSnapshot = g.pendingSnapshot, nil
	return pending, false, nil
}

func (g *generationGuard) verifyEventGeneration(ctx context.Context, event a2a.Event) (bool, error) {
	target := g.expected + 1
	evGen := eventGeneration(event)
	if evGen > 0 && evGen < target {
		return false, nil
	}
	if evGen == target {
		m, ok := event.(*a2a.TaskMessageUpdateEvent)
		if !ok || m.Message == nil || m.Message.ID != g.messageID {
			return false, generationMismatchError(g.tid, g.expected, evGen)
		}
		return true, nil
	}
	current, err := g.store.Get(ctx, g.tid)
	if err != nil {
		return false, fmt.Errorf("task snapshot loading failed: %w", err)
	}
	if current == nil || current.Task == nil {
		return false, fmt.Errorf("task snapshot loading failed: %w", a2a.ErrTaskNotFound)
	}
	if (evGen > target || current.Task.Generation >= target) && !taskHasMessageAt(ctx, current.Task, target, g.messageID) {
		return false, generationMismatchError(g.tid, g.expected, max(current.Task.Generation, evGen))
	}
	return true, nil
}

func taskHasMessageAt(ctx context.Context, task *a2a.Task, gen a2a.TaskGeneration, msgID string) bool {
	if slices.ContainsFunc(task.Timeline, func(e *a2a.TimelineEntry) bool {
		return e != nil && e.Generation == gen && e.Message != nil && e.Message.ID == msgID
	}) {
		return true
	}
	return taskupdate.LegacyMessageUpdate(ctx) && slices.ContainsFunc(task.History, func(m *a2a.Message) bool {
		return m != nil && m.ID == msgID
	})
}

// skipSnapshot reports whether the client already saw the snapshot. Generation 0 means the task
// doesn't track generations, so it never matches.
func skipSnapshot(task *a2a.Task, lastSeen *a2a.TaskGeneration) bool {
	return lastSeen != nil && *lastSeen > 0 && *lastSeen == task.Generation
}
