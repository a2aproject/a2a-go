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
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/taskupdate"
	"github.com/a2aproject/a2a-go/v2/log"
)

type localSubscription struct {
	execution         *localExecution
	queue             eventqueue.Reader
	store             taskstore.Store
	startWithTask     bool
	lastSeenGen       *a2a.TaskGeneration
	initialVersion    taskstore.TaskVersion
	initialEventsRead int
	consumed          bool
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

		emittedTaskVersion := s.initialVersion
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
				} else {
					notifyStreamEstablished(ctx)
				}
				emittedTaskVersion = storedTask.Version
			}
		}

		readCtx, stopWatch := s.watchExecutionDone(ctx)
		defer stopWatch()

		for eventsRead := s.initialEventsRead; ; {
			msg, ok, err := s.readExecutionEvent(ctx, readCtx, emittedTaskVersion, eventsRead)
			if err != nil {
				log.Debug(ctx, "local subscription error", "error", err)
				yield(nil, fmt.Errorf("queue read failed: %w", err))
				return
			}
			if !ok {
				break
			}

			if msg.TaskVersion != taskstore.TaskVersionMissing && !msg.TaskVersion.After(emittedTaskVersion) {
				log.Info(ctx, "skipping old event", "version", msg.TaskVersion, "emitted", emittedTaskVersion)
				continue
			}

			eventsRead++
			if msg.TaskVersion != taskstore.TaskVersionMissing {
				emittedTaskVersion = msg.TaskVersion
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

func (s *localSubscription) watchExecutionDone(ctx context.Context) (context.Context, func()) {
	readCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-s.execution.result.done:
			if !s.execution.queueDestroyed {
				cancel()
			}
		case <-readCtx.Done():
		}
	}()
	return readCtx, func() {
		cancel()
		<-done
	}
}

func (s *localSubscription) hasUnreadEvents(emittedVersion taskstore.TaskVersion, eventsRead int) bool {
	if s.execution.broadcastEvents == 0 {
		return false
	}
	if s.execution.lastBroadcastVersion != taskstore.TaskVersionMissing {
		return s.execution.lastBroadcastVersion.After(emittedVersion)
	}
	return !s.startWithTask && eventsRead < s.execution.broadcastEvents
}

func (s *localSubscription) readExecutionEvent(ctx, readCtx context.Context, emittedVersion taskstore.TaskVersion, eventsRead int) (*eventqueue.Message, bool, error) {
	for {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		execDone := isChanClosed(s.execution.result.done)
		if execDone && !s.hasUnreadEvents(emittedVersion, eventsRead) {
			return nil, false, nil
		}
		activeCtx := readCtx
		if execDone {
			activeCtx = ctx
		}
		msg, err := s.queue.Read(activeCtx)
		if errors.Is(err, eventqueue.ErrQueueClosed) {
			log.Info(ctx, "local subscription queue closed, falling back to promise")
			return nil, false, nil
		}
		if ctx.Err() == nil && activeCtx == readCtx && readCtx.Err() != nil && errors.Is(err, readCtx.Err()) {
			if isChanClosed(s.execution.result.done) && s.hasUnreadEvents(emittedVersion, eventsRead) {
				continue
			}
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if isChanClosed(s.execution.result.done) {
			if !s.hasUnreadEvents(emittedVersion, eventsRead) {
				return nil, false, nil
			}
			if s.execution.lastBroadcastVersion != taskstore.TaskVersionMissing &&
				msg.TaskVersion != taskstore.TaskVersionMissing &&
				msg.TaskVersion.After(s.execution.lastBroadcastVersion) {
				return nil, false, nil
			}
		}
		return msg, true, nil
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

type localLiveSubscription struct {
	manager         *localManager
	tid             a2a.TaskID
	queue           eventqueue.Reader
	initialSnapshot *taskstore.StoredTask
	lastSeenGen     *a2a.TaskGeneration
	openingExec     *localExecution
	consumed        bool
}

var _ LiveSubscription = (*localLiveSubscription)(nil)

func (s *localLiveSubscription) TaskID() a2a.TaskID {
	return s.tid
}

func (s *localLiveSubscription) Submit(ctx context.Context, req *a2a.SendMessageRequest) error {
	return s.manager.submit(ctx, req)
}

func (s *localLiveSubscription) Events(ctx context.Context) iter.Seq2[a2a.Event, error] {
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

		emittedTaskVersion, openingExec := taskstore.TaskVersionMissing, s.openingExec
		var lastGen a2a.TaskGeneration
		if s.initialSnapshot != nil {
			task := s.initialSnapshot.Task
			emittedTaskVersion, lastGen = s.initialSnapshot.Version, task.Generation
			terminal := task.Status.State.Terminal()
			if !skipSnapshot(task, s.lastSeenGen) || terminal {
				if !yield(task, nil) || terminal {
					return
				}
			} else {
				notifyStreamEstablished(ctx)
			}
		}

		for {
			if ctx.Err() != nil {
				yield(nil, fmt.Errorf("queue read failed: %w", ctx.Err()))
				return
			}
			msg, err := s.queue.Read(ctx)
			if errors.Is(err, eventqueue.ErrQueueClosed) {
				break
			}
			if err != nil {
				yield(nil, fmt.Errorf("queue read failed: %w", err))
				return
			}

			if isStaleEvent(msg, emittedTaskVersion, lastGen) {
				continue
			}

			openingExec = nil
			if msg.TaskVersion != taskstore.TaskVersionMissing {
				emittedTaskVersion = msg.TaskVersion
			}
			if gen := eventGeneration(msg.Event); gen > lastGen {
				lastGen = gen
			}
			if !yield(msg.Event, nil) || a2aevent.IsTerminal(msg.Event) {
				return
			}
		}

		if openingExec != nil {
			result, err := openingExec.result.wait(ctx)
			if err != nil {
				yield(nil, err)
			} else if a2aevent.IsTerminal(result) {
				yield(result, nil)
			} else {
				yield(nil, fmt.Errorf("execution finished without producing any events: %w", a2a.ErrInvalidAgentResponse))
			}
		}
	}
}

// deliveredSubscription reads the events of a task to which a request was delivered, starting with the event which
// recorded the request. If first is set, it is that event, and release frees Subscription if it is not read. Events
// of a generation before from are skipped. If store is set, from is learned from the event which recorded the request
// or from the stored task. A request recorded before starts with a task snapshot.
type deliveredSubscription struct {
	Subscription
	first   a2a.Event
	release func()
	from    a2a.TaskGeneration
	store   taskstore.Store
	msgID   string
	// checked is the generation of the last stored task which did not have the request.
	checked a2a.TaskGeneration
}

// Delivered reports whether the request of the subscription was delivered to a running execution.
func Delivered(sub Subscription) bool {
	_, ok := sub.(*deliveredSubscription)
	return ok
}

func (s *deliveredSubscription) Events(ctx context.Context) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if s.first != nil && !yield(s.first, nil) {
			s.release()
			return
		}
		for event, err := range s.Subscription.Events(ctx) {
			if err == nil && s.store != nil && s.from == 0 && !a2aevent.IsTerminal(event) {
				if s.from, err = s.recordedAt(ctx, event); err != nil {
					yield(nil, err)
					return
				}
				if s.from == 0 {
					continue
				}
			}
			if gen := eventGeneration(event); gen > 0 && gen < s.from {
				continue
			}
			if !yield(event, err) || err != nil {
				return
			}
		}
	}
}

// recordedAt returns the generation at which the request was recorded, or 0 if it is not recorded yet.
func (s *deliveredSubscription) recordedAt(ctx context.Context, event a2a.Event) (a2a.TaskGeneration, error) {
	if m, ok := event.(*a2a.TaskMessageUpdateEvent); ok && m.Message != nil && m.Message.ID == s.msgID {
		return m.Generation, nil
	}
	if eventGeneration(event) <= s.checked {
		return 0, nil
	}
	task, err := LoadTask(ctx, s.store, s.TaskID())
	if err != nil {
		return 0, err
	}
	for _, e := range task.Timeline {
		if e != nil && e.Message != nil && e.Message.ID == s.msgID {
			return e.Generation, nil
		}
	}
	s.checked = task.Generation
	return 0, nil
}

// snapshotSubscription yields the stored task. It is returned for a request which was recorded before or returns
// immediately.
type snapshotSubscription struct {
	tid   a2a.TaskID
	store taskstore.Store
}

func (s snapshotSubscription) TaskID() a2a.TaskID {
	return s.tid
}

func (s snapshotSubscription) Events(ctx context.Context) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		yield(LoadTask(ctx, s.store, s.tid))
	}
}

// LoadTask loads a task snapshot from the store.
func LoadTask(ctx context.Context, store taskstore.Store, tid a2a.TaskID) (*a2a.Task, error) {
	stored, err := store.Get(ctx, tid)
	if err == nil && (stored == nil || stored.Task == nil) {
		err = a2a.ErrTaskNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("task snapshot loading failed: %w", err)
	}
	return stored.Task, nil
}

type remoteLiveSubscription struct {
	manager *distributedManager
	*remoteSubscription
}

var _ LiveSubscription = (*remoteLiveSubscription)(nil)

func (s *remoteLiveSubscription) Submit(ctx context.Context, req *a2a.SendMessageRequest) error {
	return s.manager.submit(ctx, req)
}

type remoteSubscription struct {
	tid      a2a.TaskID
	store    taskstore.Store
	queue    eventqueue.Reader
	consumed bool

	// skipActiveSnapshot is set for subscriptions to a request on an existing task. A non-terminal task snapshot is not
	// emitted, because it can be the task state from before the request, and events up to fromVersion are skipped.
	skipActiveSnapshot bool
	// openWithAppliedSnapshot makes a live subscription on an existing task open with a Task snapshot reflecting
	// the applied request (either immediately if the worker already persisted it, or reloaded on the first event).
	openWithAppliedSnapshot bool
	appliedMsgID            string
	initialSnapshot         *taskstore.StoredTask
	fromVersion             taskstore.TaskVersion
	followUp                bool
	genGuard                *generationGuard
	lastSeenGen             *a2a.TaskGeneration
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
	if d, ok := sub.(*deliveredSubscription); ok {
		sub = d.Subscription
	}
	if s, ok := sub.(*remoteSubscription); ok && s.followUp {
		s.skipActiveSnapshot = true
	}
}

func (s *remoteSubscription) TaskID() a2a.TaskID {
	return s.tid
}

func (s *remoteSubscription) emitInitialSnapshot(
	ctx context.Context,
	storedTask *taskstore.StoredTask,
	yield func(a2a.Event, error) bool,
) (snapshotVersion taskstore.TaskVersion, lastGen a2a.TaskGeneration, opened, keepReading bool) {
	snapshotVersion = taskstore.TaskVersionMissing
	opened = !s.openWithAppliedSnapshot

	var emit *a2a.Task
	var err error
	switch {
	case s.genGuard != nil:
		emit, err = s.genGuard.prepare(ctx, storedTask, s.skipActiveSnapshot || s.openWithAppliedSnapshot)
		if emit != nil && s.skipActiveSnapshot && !emit.Status.State.Terminal() {
			emit = nil
		}
	case s.openWithAppliedSnapshot:
		if storedTask != nil && storedTask.Task != nil && (storedTask.Task.Status.State.Terminal() || taskHasMessage(storedTask.Task, s.appliedMsgID)) {
			emit = storedTask.Task
		}
	case storedTask != nil && storedTask.Task != nil:
		task := storedTask.Task
		if (!s.skipActiveSnapshot && !skipSnapshot(task, s.lastSeenGen)) || task.Status.State.Terminal() {
			emit = task
		} else if !s.skipActiveSnapshot {
			notifyStreamEstablished(ctx)
		}
	}
	if err != nil {
		yield(nil, err)
		return snapshotVersion, lastGen, opened, false
	}
	if emit != nil {
		opened = true
		lastGen = emit.Generation
		if !yield(emit, nil) || emit.Status.State.Terminal() {
			return snapshotVersion, lastGen, opened, false
		}
	}

	switch {
	case !opened || s.skipActiveSnapshot:
		snapshotVersion = s.fromVersion
	case storedTask != nil:
		snapshotVersion = storedTask.Version
		if !s.openWithAppliedSnapshot && !s.skipActiveSnapshot && s.genGuard == nil && storedTask.Task != nil {
			lastGen = storedTask.Task.Generation
		}
	}
	return snapshotVersion, lastGen, opened, true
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

		storedTask := s.initialSnapshot
		if storedTask == nil {
			var err error
			storedTask, err = s.store.Get(ctx, s.tid)
			if err != nil && !errors.Is(err, a2a.ErrTaskNotFound) {
				yield(nil, fmt.Errorf("task snapshot loading failed: %w", err))
				return
			}
		}

		snapshotVersion, lastGen, opened, ok := s.emitInitialSnapshot(ctx, storedTask, yield)
		if !ok {
			return
		}

		for {
			msg, err := s.queue.Read(ctx)
			if err != nil {
				log.Debug(ctx, "remote subscription error", "error", err)
				yield(nil, err)
				return
			}
			if isStaleEvent(msg, snapshotVersion, lastGen) {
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
			if !opened {
				applied, err := s.store.Get(ctx, s.tid)
				if err != nil {
					yield(nil, fmt.Errorf("task snapshot loading failed: %w", err))
					return
				}
				if s.genGuard == nil && s.appliedMsgID != "" && !applied.Task.Status.State.Terminal() && !taskHasMessage(applied.Task, s.appliedMsgID) {
					continue
				}
				opened = true
				snapshotVersion, lastGen = applied.Version, applied.Task.Generation
				if !yield(applied.Task, nil) || applied.Task.Status.State.Terminal() {
					return
				}
				if isStaleEvent(msg, snapshotVersion, lastGen) {
					continue
				}
			}
			if msg.TaskVersion != taskstore.TaskVersionMissing {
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

func isStaleEvent(msg *eventqueue.Message, version taskstore.TaskVersion, lastGen a2a.TaskGeneration) bool {
	if msg.TaskVersion != taskstore.TaskVersionMissing && !msg.TaskVersion.After(version) {
		return true
	}
	gen := eventGeneration(msg.Event)
	return gen > 0 && gen <= lastGen
}

func taskHasMessage(task *a2a.Task, msgID string) bool {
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

type streamEstablishedKey struct{}

// WithStreamEstablished attaches a one-shot signal to ctx that closes when a subscription is
// established without emitting an opening snapshot, so HTTP handlers can flush SSE response headers.
func WithStreamEstablished(ctx context.Context) (context.Context, <-chan struct{}) {
	ch := make(chan struct{})
	return context.WithValue(ctx, streamEstablishedKey{}, sync.OnceFunc(func() { close(ch) })), ch
}

func notifyStreamEstablished(ctx context.Context) {
	if notify, ok := ctx.Value(streamEstablishedKey{}).(func()); ok {
		notify()
	}
}
