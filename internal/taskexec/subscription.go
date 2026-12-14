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

		// Cancel reads when the execution completes so single-execution subscriptions exit even when
		// task-lived subscribers keep the task's eventqueue alive.
		readCtx, cancelRead := context.WithCancel(ctx)
		watchDone := make(chan struct{})
		go func() {
			defer close(watchDone)
			select {
			case <-s.execution.result.done:
				cancelRead()
			case <-readCtx.Done():
			}
		}()
		defer func() {
			cancelRead()
			<-watchDone
		}()

		for {
			if ctx.Err() != nil {
				yield(nil, fmt.Errorf("queue read failed: %w", ctx.Err()))
				return
			}

			execDone := isChanClosed(s.execution.result.done)
			if execDone && s.execution.broadcastEvents == 0 {
				break
			}

			msg, err := s.queue.Read(readCtx)
			if errors.Is(err, eventqueue.ErrQueueClosed) || (ctx.Err() == nil && readCtx.Err() != nil && errors.Is(err, readCtx.Err())) {
				log.Info(ctx, "local subscription execution finished, falling back to promise")
				break
			}

			if err != nil {
				log.Debug(ctx, "local subscription error", "error", err)
				yield(nil, fmt.Errorf("queue read failed: %w", err))
				return
			}

			if isChanClosed(s.execution.result.done) && s.execution.lastBroadcastVersion != taskstore.TaskVersionMissing &&
				msg.TaskVersion != taskstore.TaskVersionMissing && msg.TaskVersion.After(s.execution.lastBroadcastVersion) {
				break
			}

			if msg.TaskVersion != taskstore.TaskVersionMissing && !msg.TaskVersion.After(emittedTaskVersion) {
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

func isChanClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

type localLiveSession struct {
	manager       *localManager
	tid           a2a.TaskID
	queue         eventqueue.Reader
	store         taskstore.Store
	startWithTask bool
	lastSeenGen   *a2a.TaskGeneration
	openingExec   *localExecution
	consumed      bool
}

var _ LiveSession = (*localLiveSession)(nil)

func newLocalLiveSession(m *localManager, tid a2a.TaskID, q eventqueue.Reader, startWithTask bool, lastSeenGen *a2a.TaskGeneration, openingExec *localExecution) *localLiveSession {
	return &localLiveSession{
		manager:       m,
		tid:           tid,
		queue:         q,
		store:         m.store,
		startWithTask: startWithTask,
		lastSeenGen:   lastSeenGen,
		openingExec:   openingExec,
	}
}

func (s *localLiveSession) TaskID() a2a.TaskID {
	return s.tid
}

func (s *localLiveSession) Submit(ctx context.Context, req *a2a.SendMessageRequest) error {
	return s.manager.submit(ctx, req)
}

func (s *localLiveSession) Events(ctx context.Context) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if s.consumed {
			yield(nil, fmt.Errorf("subscription already consumed"))
			return
		}
		s.consumed = true

		defer func() {
			safeCloseReader(context.WithoutCancel(ctx), s.queue)
			s.manager.releaseLiveSub(context.WithoutCancel(ctx), s.tid)
		}()

		emittedTaskVersion := taskstore.TaskVersionMissing
		var lastGen a2a.TaskGeneration
		hasEvent := false

		if s.startWithTask {
			storedTask, err := s.store.Get(ctx, s.tid)
			if err != nil {
				yield(nil, fmt.Errorf("task snapshot loading failed: %w", err))
				return
			}
			task := storedTask.Task
			terminal := task.Status.State.Terminal()
			emittedTaskVersion = storedTask.Version
			lastGen = task.Generation
			hasEvent = true
			if !skipSnapshot(task, s.lastSeenGen) || terminal {
				if !yield(task, nil) || terminal {
					return
				}
			}
		}

		// For a brand-new task, watch the opening execution until the first event arrives so an
		// unrecoverable opening failure doesn't leave the live session hanging on an empty queue.
		var firstReadCtx context.Context
		var stopOpeningWatch func()
		if !hasEvent && s.openingExec != nil {
			var cancelFirstRead context.CancelFunc
			firstReadCtx, cancelFirstRead = context.WithCancel(ctx)
			watchDone := make(chan struct{})
			go func() {
				defer close(watchDone)
				select {
				case <-s.openingExec.result.done:
					cancelFirstRead()
				case <-firstReadCtx.Done():
				}
			}()
			stopOpeningWatch = func() {
				cancelFirstRead()
				<-watchDone
				stopOpeningWatch = nil
			}
			defer func() {
				if stopOpeningWatch != nil {
					stopOpeningWatch()
				}
			}()
		}

		for {
			if ctx.Err() != nil {
				return
			}
			readCtx := ctx
			if !hasEvent && firstReadCtx != nil {
				readCtx = firstReadCtx
			}
			msg, err := s.queue.Read(readCtx)
			if err != nil {
				if !hasEvent && s.openingExec != nil && (errors.Is(err, eventqueue.ErrQueueClosed) || (ctx.Err() == nil && firstReadCtx != nil && firstReadCtx.Err() != nil && errors.Is(err, firstReadCtx.Err()))) {
					result, execErr := s.openingExec.result.wait(ctx)
					if execErr != nil {
						yield(nil, execErr)
						return
					}
					if result != nil && a2aevent.IsTerminal(result) {
						yield(result, nil)
						return
					}
					yield(nil, fmt.Errorf("execution finished without producing any events: %w", a2a.ErrInvalidAgentResponse))
					return
				}
				if errors.Is(err, eventqueue.ErrQueueClosed) {
					return
				}
				if ctx.Err() == nil {
					yield(nil, fmt.Errorf("queue read failed: %w", err))
				}
				return
			}

			if msg.TaskVersion != taskstore.TaskVersionMissing && !msg.TaskVersion.After(emittedTaskVersion) {
				continue
			}
			if gen := eventGeneration(msg.Event); gen > 0 && lastGen > 0 && gen <= lastGen {
				continue
			}

			if !hasEvent {
				hasEvent = true
				if stopOpeningWatch != nil {
					stopOpeningWatch()
				}
			}
			if msg.TaskVersion != taskstore.TaskVersionMissing && msg.TaskVersion.After(emittedTaskVersion) {
				emittedTaskVersion = msg.TaskVersion
			}
			if gen := eventGeneration(msg.Event); gen > lastGen {
				lastGen = gen
			}

			if !yield(msg.Event, nil) || a2aevent.IsTerminal(msg.Event) {
				return
			}
		}
	}
}

type remoteLiveSession struct {
	manager *distributedManager
	*remoteSubscription
}

var _ LiveSession = (*remoteLiveSession)(nil)

func newRemoteLiveSession(m *distributedManager, sub *remoteSubscription) *remoteLiveSession {
	return &remoteLiveSession{manager: m, remoteSubscription: sub}
}

func (s *remoteLiveSession) Submit(ctx context.Context, req *a2a.SendMessageRequest) error {
	return s.manager.submit(ctx, req)
}

type remoteSubscription struct {
	tid          a2a.TaskID
	store        taskstore.Store
	queueManager eventqueue.Manager
	queue        eventqueue.Reader
	consumed     bool

	// skipActiveSnapshot is set for subscriptions to a request on an existing task. A non-terminal task snapshot is not
	// emitted, because it can be the task state from before the request, and events up to fromVersion are skipped.
	skipActiveSnapshot bool
	// openWithAppliedSnapshot makes a live subscription on an existing task open with a Task snapshot reflecting
	// the applied request (either immediately if the worker already persisted it, or reloaded on the first event).
	openWithAppliedSnapshot bool
	appliedMsgID            string
	// reconnectOnTimeout reconnects the queue reader on ErrInactivityTimeout or ErrQueueClosed, reloading a
	// snapshot if the task advanced while reconnecting.
	reconnectOnTimeout bool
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
			if s.queue != nil {
				if err := s.queue.Close(); err != nil {
					log.Warn(ctx, "remote subscription queue close failed", "error", err)
				} else {
					log.Debug(ctx, "remote subscription destroyed")
				}
			}
		}()

		storedTask, err := s.store.Get(ctx, s.tid)
		if err != nil && !errors.Is(err, a2a.ErrTaskNotFound) {
			yield(nil, fmt.Errorf("task snapshot loading failed: %w", err))
			return
		}

		snapshotVersion := taskstore.TaskVersionMissing
		var lastGen a2a.TaskGeneration
		opened := !s.openWithAppliedSnapshot

		if s.openWithAppliedSnapshot {
			if s.genGuard != nil {
				emit, err := s.genGuard.prepare(ctx, storedTask, true)
				if err != nil {
					yield(nil, err)
					return
				}
				if emit != nil {
					opened = true
					snapshotVersion = storedTask.Version
					lastGen = emit.Generation
					if !yield(emit, nil) || emit.Status.State.Terminal() {
						return
					}
				} else {
					snapshotVersion = s.fromVersion
				}
			} else if storedTask != nil && storedTask.Task != nil && (storedTask.Task.Status.State.Terminal() || taskHasMessage(ctx, storedTask.Task, s.appliedMsgID)) {
				opened = true
				snapshotVersion = storedTask.Version
				lastGen = storedTask.Task.Generation
				if !yield(storedTask.Task, nil) || storedTask.Task.Status.State.Terminal() {
					return
				}
			} else {
				snapshotVersion = s.fromVersion
			}
		} else if s.genGuard != nil {
			emit, err := s.genGuard.prepare(ctx, storedTask, s.skipActiveSnapshot)
			if err != nil {
				yield(nil, err)
				return
			}
			if emit != nil {
				lastGen = emit.Generation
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
			} else {
				lastGen = task.Generation
			}
		} else if s.skipActiveSnapshot {
			snapshotVersion = s.fromVersion
		}

		for {
			msg, err := s.queue.Read(ctx)
			if err != nil {
				if s.reconnectOnTimeout && (errors.Is(err, eventqueue.ErrInactivityTimeout) || errors.Is(err, eventqueue.ErrQueueClosed)) {
					if !s.reconnect(ctx, &snapshotVersion, &lastGen, &opened, yield) {
						return
					}
					continue
				}
				log.Debug(ctx, "remote subscription error", "error", err)
				yield(nil, err)
				return
			}
			if msg.TaskVersion != taskstore.TaskVersionMissing && !msg.TaskVersion.After(snapshotVersion) {
				log.Info(ctx, "skipping old event", "event", msg.Event, "version", msg.TaskVersion)
				continue
			}
			if gen := eventGeneration(msg.Event); gen > 0 && lastGen > 0 && gen <= lastGen {
				log.Info(ctx, "skipping old generation event", "event", msg.Event, "generation", gen)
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
			if !opened {
				applied, err := s.store.Get(ctx, s.tid)
				if err != nil {
					yield(nil, fmt.Errorf("task snapshot loading failed: %w", err))
					return
				}
				opened = true
				snapshotVersion = applied.Version
				lastGen = applied.Task.Generation
				if !yield(applied.Task, nil) || applied.Task.Status.State.Terminal() {
					return
				}
				if msg.TaskVersion != taskstore.TaskVersionMissing && !msg.TaskVersion.After(snapshotVersion) {
					continue
				}
				if gen := eventGeneration(msg.Event); gen > 0 && lastGen > 0 && gen <= lastGen {
					continue
				}
				if m, ok := msg.Event.(*a2a.TaskMessageUpdateEvent); ok && m.Message != nil && m.Message.ID == s.appliedMsgID {
					continue
				}
			}
			if msg.TaskVersion != taskstore.TaskVersionMissing && msg.TaskVersion.After(snapshotVersion) {
				snapshotVersion = msg.TaskVersion
			}
			if gen := eventGeneration(msg.Event); gen > lastGen {
				lastGen = gen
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

func (s *remoteSubscription) reconnect(ctx context.Context, snapshotVersion *taskstore.TaskVersion, lastGen *a2a.TaskGeneration, opened *bool, yield func(a2a.Event, error) bool) bool {
	safeCloseReader(ctx, s.queue)
	s.queue = nil
	if ctx.Err() != nil {
		return false
	}

	// Create the new reader before reloading the snapshot so no event persisted
	// after the snapshot load can be missed between the snapshot and the new reader.
	queue, err := s.queueManager.CreateReader(ctx, s.tid)
	if err != nil {
		yield(nil, fmt.Errorf("failed to get event queue: %w", err))
		return false
	}
	s.queue = queue

	storedTask, err := s.store.Get(ctx, s.tid)
	if err != nil {
		if errors.Is(err, a2a.ErrTaskNotFound) && *snapshotVersion == taskstore.TaskVersionMissing && *lastGen == 0 {
			return true
		}
		yield(nil, fmt.Errorf("task snapshot loading failed: %w", err))
		return false
	}

	if !*opened {
		if s.genGuard != nil {
			emit, err := s.genGuard.prepare(ctx, storedTask, true)
			if err != nil {
				yield(nil, err)
				return false
			}
			if emit != nil {
				*opened = true
				*snapshotVersion = storedTask.Version
				*lastGen = emit.Generation
				return yield(emit, nil) && !emit.Status.State.Terminal()
			}
			return true
		}
		if storedTask.Task.Status.State.Terminal() || taskHasMessage(ctx, storedTask.Task, s.appliedMsgID) {
			*opened = true
			*snapshotVersion = storedTask.Version
			*lastGen = storedTask.Task.Generation
			return yield(storedTask.Task, nil) && !storedTask.Task.Status.State.Terminal()
		}
		return true
	}

	task := storedTask.Task
	newer := task.Generation > *lastGen ||
		(task.Generation == 0 && storedTask.Version != taskstore.TaskVersionMissing && storedTask.Version.After(*snapshotVersion))
	if newer {
		*snapshotVersion = storedTask.Version
		if task.Generation > *lastGen {
			*lastGen = task.Generation
		}
		if !yield(task, nil) {
			return false
		}
	}
	return !task.Status.State.Terminal()
}

func taskHasMessage(ctx context.Context, task *a2a.Task, msgID string) bool {
	if msgID == "" {
		return false
	}
	if slices.ContainsFunc(task.Timeline, func(e *a2a.TimelineEntry) bool {
		return e != nil && e.Message != nil && e.Message.ID == msgID
	}) {
		return true
	}
	return slices.ContainsFunc(task.History, func(m *a2a.Message) bool {
		return m != nil && m.ID == msgID
	})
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
