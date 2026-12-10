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
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/limiter"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/eventpipe"
	"github.com/a2aproject/a2a-go/v2/log"
)

var (
	// ErrExecutionInProgress is returned when a caller attempts to start an execution for
	// a Task concurrently with another execution.
	ErrExecutionInProgress = a2a.NewError(a2a.ErrUnsupportedOperation, "task execution is already in progress")
	// ErrCancelationInProgress is returned when a caller attempts to start an execution for
	// a Task concurrently with its cancelation.
	ErrCancelationInProgress = a2a.NewError(a2a.ErrUnsupportedOperation, "task cancelation is in progress")
)

// localManager provides an API for executing and canceling tasks in a way that ensures
// concurrent calls don't interfere with one another in unexpected ways.
// The following guarantees are provided:
//   - If a Task is being canceled, a concurrent Execution can't be started.
//   - If a Task is being canceled, a concurrent cancelation will await the existing cancelation.
//   - If a Task is being executed, a concurrent cancelation will have the same result as the execution.
//   - If a Task is being executed, a concurrent execution will be rejected.
//
// Both cancelations and executions are started in detached context and run until completion.
// The type is suitable only for single-process execution management.
type localManager struct {
	queueManager      eventqueue.Manager
	factory           Factory
	store             taskstore.Store
	panicHandler      PanicHandlerFn
	inactivityTimeout time.Duration
	liveInput         bool

	mu           sync.Mutex
	executions   map[a2a.TaskID]*localExecution
	cancelations map[a2a.TaskID]*cancelation
	limiter      *concurrencyLimiter
	watchers     map[a2a.TaskID]map[*localWatcher]struct{}
}

type cancelation struct {
	req    *a2a.CancelTaskRequest
	result *promise
}

type localExecution struct {
	tid    a2a.TaskID
	req    *a2a.SendMessageRequest
	result *promise

	pipe         *eventpipe.Local
	queueManager eventqueue.Manager
	store        taskstore.Store
	// inbox holds the inputs recorded while the execution runs. It is nil if live input is off.
	inbox *Inbox[*Input]
	// quotaCtx is the context with which the concurrency slot was acquired.
	quotaCtx context.Context

	// exiting flag is set to true after we know the execution is about to finish.
	// a fast client might attempt to send a follow-up before the execution gets unregistered.
	exiting atomic.Bool
	// closing is set under the manager mutex before the event queue is destroyed.
	closing bool
}

var _ Manager = (*localManager)(nil)

// LocalManagerConfig contains in-process execution Manager configuration parameters.
type LocalManagerConfig struct {
	QueueManager      eventqueue.Manager
	ConcurrencyConfig limiter.ConcurrencyConfig
	Factory           Factory
	TaskStore         taskstore.Store
	PanicHandler      PanicHandlerFn
	// AgentInactivityTimeout, if positive, terminates an execution when the
	// agent's producer has not written any events to the pipe for the
	// configured duration. The terminating cause is [ErrAgentInactivityTimeout].
	// A value of 0 disables the watcher, preserving prior behavior.
	AgentInactivityTimeout time.Duration
	// LiveInput makes Offer deliver requests to running executions.
	LiveInput bool
}

// NewLocalManager is a [localManager] constructor function.
func NewLocalManager(cfg LocalManagerConfig) Manager {
	manager := &localManager{
		queueManager:      cfg.QueueManager,
		factory:           cfg.Factory,
		store:             cfg.TaskStore,
		panicHandler:      cfg.PanicHandler,
		inactivityTimeout: cfg.AgentInactivityTimeout,
		liveInput:         cfg.LiveInput,
		limiter:           newConcurrencyLimiter(cfg.ConcurrencyConfig),
		executions:        make(map[a2a.TaskID]*localExecution),
		cancelations:      make(map[a2a.TaskID]*cancelation),
		watchers:          make(map[a2a.TaskID]map[*localWatcher]struct{}),
	}
	if manager.queueManager == nil {
		manager.queueManager = eventqueue.NewInMemoryManager()
	}
	return manager
}

func newCancelation(req *a2a.CancelTaskRequest) *cancelation {
	return &cancelation{req: req, result: newPromise()}
}

func newLocalExecution(qm eventqueue.Manager, store taskstore.Store, tid a2a.TaskID, req *a2a.SendMessageRequest) *localExecution {
	return &localExecution{
		tid:          tid,
		req:          req,
		queueManager: qm,
		store:        store,
		pipe:         eventpipe.NewLocal(),
		result:       newPromise(),
	}
}

func (m *localManager) Resubscribe(ctx context.Context, req *a2a.SubscribeToTaskRequest) (Subscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	execution, ok := m.executions[req.ID]
	if !ok {
		return nil, fmt.Errorf("no active execution")
	}
	queue, err := m.queueManager.CreateReader(ctx, req.ID)
	if err != nil {
		return nil, fmt.Errorf("no queue for active execution")
	}
	subscription := newLocalSubscription(execution, queue)
	subscription.startWithTask = true
	subscription.lastSeenGen = req.LastSeenGeneration
	return subscription, nil
}

// Watch implements [Manager.Watch]. The event queue of a task is destroyed when its execution ends, so the watch
// is registered when Watch is called and every execution started after it creates a reader for the watch before
// it starts. The returned sequence must be iterated to release the registration.
func (m *localManager) Watch(ctx context.Context, taskID a2a.TaskID, after a2a.TaskGeneration) iter.Seq2[a2a.Event, error] {
	watcher, queue, err := m.addWatcher(ctx, taskID)
	w := newTaskWatcher(ctx, m.store, taskID, after)
	return func(yield func(a2a.Event, error) bool) {
		defer m.removeWatcher(ctx, taskID, watcher)
		if err != nil {
			yield(nil, err)
			return
		}
		w.yield = yield
		snapshot := true
		for {
			var next <-chan watchItem
			if queue != nil {
				ok := w.yieldQueue(ctx, queue, snapshot)
				closeWatchQueue(ctx, queue)
				if !ok {
					return
				}
				next = watcher.next
			}
			if !w.yieldSnapshot(ctx, next) {
				return
			}
			select {
			case item := <-watcher.next:
				queue, snapshot = item.queue, item.snapshot
			case <-ctx.Done():
				return
			}
		}
	}
}

// watchItem is handed over to a watcher when an execution starts. A nil queue means the task can have changed
// without an execution, for example by a cancelation.
type watchItem struct {
	queue    eventqueue.Reader
	snapshot bool
}

type localWatcher struct {
	next chan watchItem
}

// addWatcher registers a watcher and returns a reader of the running execution's events. The reader is not created
// for a closing execution, because its queue can already be destroyed.
func (m *localManager) addWatcher(ctx context.Context, taskID a2a.TaskID) (*localWatcher, eventqueue.Reader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	watcher := &localWatcher{next: make(chan watchItem, 1)}
	if m.watchers[taskID] == nil {
		m.watchers[taskID] = make(map[*localWatcher]struct{})
	}
	m.watchers[taskID][watcher] = struct{}{}
	if execution, ok := m.executions[taskID]; ok && !execution.closing {
		queue, err := m.queueManager.CreateReader(ctx, taskID)
		if err != nil {
			return watcher, nil, fmt.Errorf("failed to create a queue reader: %w", err)
		}
		return watcher, queue, nil
	}
	return watcher, nil, nil
}

func (m *localManager) removeWatcher(ctx context.Context, taskID a2a.TaskID, watcher *localWatcher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.watchers[taskID], watcher)
	if len(m.watchers[taskID]) == 0 {
		delete(m.watchers, taskID)
	}
	select {
	case item := <-watcher.next:
		closeWatchQueue(ctx, item.queue)
	default:
	}
}

// notifyWatchersLocked hands over a reader of a starting execution's events, or a nil queue if the task changed
// without an execution. An item which was not taken yet is replaced, and the watcher then loads a snapshot first.
func (m *localManager) notifyWatchersLocked(ctx context.Context, taskID a2a.TaskID, started bool) {
	for watcher := range m.watchers[taskID] {
		item := watchItem{}
		if started {
			queue, err := m.queueManager.CreateReader(ctx, taskID)
			if err != nil {
				log.Warn(ctx, "failed to create a watch queue reader", "error", err)
			}
			item.queue = queue
		}
		select {
		case old := <-watcher.next:
			closeWatchQueue(ctx, old.queue)
			item.snapshot = true
		default:
		}
		watcher.next <- item
	}
}

func closeWatchQueue(ctx context.Context, queue eventqueue.Reader) {
	if queue == nil {
		return
	}
	if err := queue.Close(); err != nil {
		log.Warn(ctx, "watch queue close failed", "error", err)
	}
}

// Execute starts two goroutine in a detached context. One will invoke [Executor] for event generation and
// the other one will be processing events passed through an [eventqueue.Queue].
// There can only be a single active execution per TaskID.
func (m *localManager) Execute(ctx context.Context, req *a2a.SendMessageRequest) (Subscription, error) {
	var tid a2a.TaskID
	if req.Message == nil || len(req.Message.TaskID) == 0 {
		tid = a2a.NewTaskID()
	} else {
		tid = req.Message.TaskID
		// handle fast client sending a follow-up message before execution was unregistered
		if err := m.waitForExiting(ctx, tid); err != nil {
			return nil, err
		}
	}

	execution, err := m.createExecution(ctx, tid, req)
	if err != nil {
		return nil, fmt.Errorf("create execution failure: %w", err)
	}

	eventBroadcastQueue, err := m.queueManager.CreateWriter(ctx, tid)
	if err != nil {
		m.cleanupExecution(ctx, execution)
		return nil, fmt.Errorf("failed to create a queue: %w", err)
	}

	defaultSubReadQueue, err := m.queueManager.CreateReader(ctx, tid)
	if err != nil {
		m.cleanupExecution(ctx, execution)
		return nil, fmt.Errorf("failed to create a default subscription event queue: %w", err)
	}

	detachedCtx := context.WithoutCancel(ctx)

	go m.handleExecution(detachedCtx, execution, eventBroadcastQueue)

	return newLocalSubscription(execution, defaultSubReadQueue), nil
}

func (m *localManager) waitForExiting(ctx context.Context, tid a2a.TaskID) error {
	m.mu.Lock()
	exec, ok := m.executions[tid]
	m.mu.Unlock()
	if !ok {
		return nil
	}
	if !exec.exiting.Load() {
		return ErrExecutionInProgress
	}
	_, _ = exec.result.wait(ctx)
	return ctx.Err()
}

func (m *localManager) createExecution(ctx context.Context, tid a2a.TaskID, req *a2a.SendMessageRequest) (*localExecution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// TODO(yarolegovich): handle idempotency once spec establishes the key. We can return
	// an execution in progress here and decide whether to tap it or not on the caller side.
	if _, ok := m.executions[tid]; ok {
		return nil, ErrExecutionInProgress
	}

	if _, ok := m.cancelations[tid]; ok {
		return nil, ErrCancelationInProgress
	}

	if err := m.limiter.acquireQuotaLocked(ctx); err != nil {
		return nil, fmt.Errorf("concurrency quota exceeded: %w", err)
	}

	execution := newLocalExecution(m.queueManager, m.store, tid, req)
	execution.quotaCtx = ctx
	if m.liveInput {
		execution.inbox = NewInbox[*Input]()
	}
	m.executions[tid] = execution
	m.notifyWatchersLocked(ctx, tid, true)

	return execution, nil
}

// Cancel uses [Canceler] to signal task cancelation and waits for it to take effect.
// If there's a cancelation in progress we wait for its result instead of starting a new one.
// If there's an active [execution] Canceler will be writing to the same result queue. Consumers
// subscribed to the Execution will receive a task cancelation event and handle it accordingly.
// If there's no active Execution Canceler will be processing task events.
func (m *localManager) Cancel(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	m.mu.Lock()
	tid := req.ID
	execution := m.executions[tid]
	cancel, cancelInProgress := m.cancelations[tid]

	if cancel == nil {
		cancel = newCancelation(req)
		m.cancelations[tid] = cancel
	}
	m.mu.Unlock()

	if !cancelInProgress {
		detachedCtx := context.WithoutCancel(ctx)
		if execution != nil {
			go m.handleCancelWithConcurrentRun(detachedCtx, cancel, execution)
		} else {
			go m.handleCancel(detachedCtx, cancel)
		}
	} else {
		log.Debug(ctx, "waiting for existing cancelation result")
	}

	result, err := cancel.result.wait(ctx)
	return convertToCancelationResult(ctx, result, err)
}

func (m *localManager) cleanupExecution(ctx context.Context, execution *localExecution) {
	m.mu.Lock()
	execution.closing = true
	m.mu.Unlock()
	m.destroyQueue(ctx, execution.tid)
	execution.pipe.Close()

	m.mu.Lock()
	delete(m.executions, execution.tid)
	execution.result.signalDone()
	if !m.startUnreadLocked(ctx, execution) {
		m.limiter.releaseQuotaLocked(execution.quotaCtx)
	}
	m.mu.Unlock()
}

// startUnreadLocked starts the next execution from the inputs which the agent did not read.
func (m *localManager) startUnreadLocked(ctx context.Context, execution *localExecution) bool {
	if execution.inbox == nil {
		return false
	}
	_, canceling := m.cancelations[execution.tid]
	unread := takeUnread(ctx, execution.inbox, execution.result.value, canceling)
	if len(unread) == 0 {
		return false
	}
	first := unread[0]
	next := newLocalExecution(m.queueManager, m.store, execution.tid, unreadRequest(first))
	next.inbox, next.quotaCtx = NewInbox(unread[1:]...), execution.quotaCtx
	m.executions[next.tid] = next
	m.notifyWatchersLocked(first.Ctx, next.tid, true)
	go func() {
		queue, err := m.queueManager.CreateWriter(first.Ctx, next.tid)
		if err != nil {
			next.result.setError(fmt.Errorf("failed to create a queue: %w", err))
			m.cleanupExecution(first.Ctx, next)
			return
		}
		m.handleExecution(first.Ctx, next, queue)
	}()
	return true
}

// Offer implements [Manager.Offer]. A request is delivered by writing an [Input] to the event pipe of the running
// execution. If the execution ends before the input was processed, the request is offered again.
func (m *localManager) Offer(ctx context.Context, req *a2a.SendMessageRequest) (Subscription, error) {
	if !m.liveInput {
		return m.Execute(ctx, req)
	}
	tid := req.Message.TaskID
	for {
		m.mu.Lock()
		execution := m.executions[tid]
		m.mu.Unlock()
		if execution == nil {
			sub, err := m.Execute(ctx, req)
			if errors.Is(err, ErrExecutionInProgress) {
				continue
			}
			return sub, err
		}
		if sub, err := offerInput(ctx, execution.pipe, execution.result.done, req); sub != nil || err != nil {
			return sub, err
		}
	}
}

// offerInput delivers a request to a running execution as an [Input] and waits for the processor to handle it. ended
// must be closed after the execution ended. It returns a nil subscription if the execution ended before the request
// was handled.
func offerInput(ctx context.Context, pipe *eventpipe.Local, ended <-chan struct{}, req *a2a.SendMessageRequest) (Subscription, error) {
	in := &Input{Event: req.Message, Ctx: context.WithoutCancel(ctx), Request: req, done: make(chan struct{})}
	if err := pipe.Writer.Write(ctx, in); err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	select {
	case <-in.done:
	case <-ended:
	case <-ctx.Done():
	}
	select {
	case <-in.done:
		if in.err != nil {
			return nil, in.err
		}
		return deliveredSubscription{tid: req.Message.TaskID}, nil
	default:
		return nil, ctx.Err()
	}
}

// deliveredSubscription is returned for a request delivered to a running execution. Its events are delivered to
// the subscribers of the execution.
type deliveredSubscription struct {
	tid a2a.TaskID
}

var _ Subscription = deliveredSubscription{}

func (s deliveredSubscription) TaskID() a2a.TaskID {
	return s.tid
}

func (deliveredSubscription) Events(context.Context) iter.Seq2[a2a.Event, error] {
	return func(func(a2a.Event, error) bool) {}
}

// Uses an errogroup to start two goroutines.
// Execution is started in one of them. Another is processing events until a result or error
// is returned.
// The returned value is set as Execution result.
func (m *localManager) handleExecution(ctx context.Context, execution *localExecution, eventBroadcast eventqueue.Writer) {
	defer m.cleanupExecution(ctx, execution)

	executor, processor, cleaner, err := m.factory.CreateExecutor(ctx, execution.tid, execution.req, execution.inbox)
	if err != nil {
		log.Error(ctx, "executor setup failed", err)
		execution.result.setError(fmt.Errorf("executor setup failed: %w", err))
		return
	}

	handler := &executionHandler{
		agentEvents:       &preludeReader{Reader: execution.pipe.Reader, prelude: processor.Prelude()},
		handledEventQueue: eventBroadcast,
		handleEventFn: func(ctx context.Context, e a2a.Event) (*ProcessorResult, error) {
			result, err := processor.Process(ctx, e)
			// An input doesn't change whether the agent is about to finish.
			if _, input := e.(*Input); input && err == nil && result.ExecutionResult == nil {
				return result, nil
			}
			execution.exiting.Store(err != nil || result.ExecutionResult != nil || a2aevent.IsFinal(e))
			return result, err
		},
		handleErrorFn: processor.ProcessError,
	}
	tracker := newInactivityTracker(m.inactivityTimeout)
	producerWriter := newActivityTrackingWriter(execution.pipe.Writer, tracker)
	result, err := runProducerConsumer(
		ctx,
		func(ctx context.Context) error {
			if err := executor.Execute(ctx, producerWriter); err != nil {
				return err
			}
			execution.pipe.Close()
			return nil
		},
		handler.processEvents,
		nil,
		m.panicHandler,
		tracker,
	)

	cleaner.Cleanup(ctx, result, err)

	if err != nil {
		execution.result.setError(err)
		return
	}
	execution.result.setValue(result)
}

// Uses an errogroup to start two goroutines.
// Cancelation is started in on of them. Another is processing events until a result or error
// is returned.
// The returned value is set as Cancelation result.
func (m *localManager) handleCancel(ctx context.Context, cancel *cancelation) {
	defer func() {
		m.mu.Lock()
		delete(m.cancelations, cancel.req.ID)
		cancel.result.signalDone()
		m.notifyWatchersLocked(ctx, cancel.req.ID, false)
		m.mu.Unlock()
	}()

	canceler, processor, cleaner, err := m.factory.CreateCanceler(ctx, cancel.req)
	if err != nil {
		log.Error(ctx, "canceler setup failed", err)
		cancel.result.setError(fmt.Errorf("canceler setup failed: %w", err))
		return
	}

	pipe := eventpipe.NewLocal()
	defer pipe.Close()

	handler := &executionHandler{
		agentEvents:   pipe.Reader,
		handleEventFn: processor.Process,
		handleErrorFn: func(ctx context.Context, err error) (a2a.SendMessageResult, error) {
			if errors.Is(err, eventpipe.ErrPipeClosed) {
				return processor.ProcessError(ctx, err)
			}
			return nil, err
		},
	}
	tracker := newInactivityTracker(m.inactivityTimeout)
	producerWriter := newActivityTrackingWriter(pipe.Writer, tracker)
	result, err := runProducerConsumer(
		ctx,
		func(ctx context.Context) error {
			if err := canceler.Cancel(ctx, producerWriter); err != nil {
				return err
			}
			pipe.Close()
			return nil
		},
		handler.processEvents,
		nil,
		m.panicHandler,
		tracker,
	)

	cleaner.Cleanup(ctx, result, err)

	if err != nil {
		cancel.result.setError(err)
		return
	}
	cancel.result.setValue(result)
}

func (m *localManager) cancelOnPipe(ctx context.Context, canceler Canceler, pipe eventpipe.Writer) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = m.cancelationPanicError(ctx, r)
		}
	}()
	return canceler.Cancel(ctx, pipe)
}

func (m *localManager) cancelationPanicError(ctx context.Context, r any) error {
	if m.panicHandler != nil {
		return m.panicHandler(r)
	}
	err := fmt.Errorf("task cancelation panicked: %v\n%s", r, debug.Stack())
	log.Warn(ctx, "cancelation panicked", "error", err)
	return err
}

// Sends a cancelation request on the queue which is being used by an active execution.
// Then waits for the execution to complete and resolves cancelation to the same result.
func (m *localManager) handleCancelWithConcurrentRun(ctx context.Context, cancel *cancelation, run *localExecution) {
	defer func() {
		if r := recover(); r != nil {
			cancel.result.setError(m.cancelationPanicError(ctx, r))
		}
		m.mu.Lock()
		delete(m.cancelations, cancel.req.ID)
		cancel.result.signalDone()
		m.mu.Unlock()
	}()

	canceler, _, cleaner, err := m.factory.CreateCanceler(ctx, cancel.req)
	if err != nil {
		log.Error(ctx, "task cancelation setup failed", err)
		cancel.result.setError(fmt.Errorf("setup failed: %w", err))
		return
	}

	// TODO(yarolegovich): better handling for concurrent Execute() and Cancel() calls.
	// Currently we try to send a cancelation signal on the same queue which active execution uses for events.
	// This means a cancelation will fail if the concurrent execution fails or resolves to a
	// non-terminal state (eg. input-required) before receiving the cancelation signal.
	// In this case our cancel will resolve to ErrTaskNotCancelable. It would probably be more
	// correct to restart the cancelation as if there was no concurrent execution at the moment of Cancel call.
	if err := m.cancelOnPipe(ctx, canceler, run.pipe.Writer); err != nil {
		// The pipe is closed after the execution finishes. This happens when the agent ends the execution in
		// response to the cancelation before the canceler writes its events, so we resolve to the execution result.
		if !errors.Is(err, eventqueue.ErrQueueClosed) {
			cleaner.Cleanup(ctx, nil, err)
			cancel.result.setError(err)
			return
		}
		log.Debug(ctx, "execution finished before the cancelation was written")
	}

	log.Debug(ctx, "waiting for concurrent cancelation result")

	result, err := run.result.wait(ctx)

	cleaner.Cleanup(ctx, result, err)

	if err != nil {
		cancel.result.setError(err)
		return
	}
	cancel.result.setValue(result)
}

func (m *localManager) destroyQueue(ctx context.Context, tid a2a.TaskID) {
	if err := m.queueManager.Destroy(ctx, tid); err != nil {
		log.Error(ctx, "failed to destroy a queue", err)
	}
}
