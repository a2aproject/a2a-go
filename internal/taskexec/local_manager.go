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

	mu           sync.Mutex
	executions   map[a2a.TaskID]*localExecution
	cancelations map[a2a.TaskID]*cancelation
	limiter      *concurrencyLimiter
	liveSubs     map[a2a.TaskID]int
}

type cancelation struct {
	req    *a2a.CancelTaskRequest
	result *promise
}

type localExecution struct {
	tid       a2a.TaskID
	req       *a2a.SendMessageRequest
	result    *promise
	isNewTask bool

	pipe         *eventpipe.Local
	queueManager eventqueue.Manager
	store        taskstore.Store

	// exiting flag is set to true after we know the execution is about to finish.
	// a fast client might attempt to send a follow-up before the execution gets unregistered.
	exiting atomic.Bool
	// broadcastEvents, lastBroadcastVersion, and queueDestroyed are updated before result.signalDone()
	// is called and read by single-execution subscriptions only after result.done is closed.
	broadcastEvents      int
	lastBroadcastVersion taskstore.TaskVersion
	queueDestroyed       bool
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
}

// NewLocalManager is a [localManager] constructor function.
func NewLocalManager(cfg LocalManagerConfig) Manager {
	manager := &localManager{
		queueManager:      cfg.QueueManager,
		factory:           cfg.Factory,
		store:             cfg.TaskStore,
		panicHandler:      cfg.PanicHandler,
		inactivityTimeout: cfg.AgentInactivityTimeout,
		limiter:           newConcurrencyLimiter(cfg.ConcurrencyConfig),
		executions:        make(map[a2a.TaskID]*localExecution),
		cancelations:      make(map[a2a.TaskID]*cancelation),
		liveSubs:          make(map[a2a.TaskID]int),
	}
	if manager.queueManager == nil {
		manager.queueManager = eventqueue.NewInMemoryManager()
	}
	return manager
}

func newCancelation(req *a2a.CancelTaskRequest) *cancelation {
	return &cancelation{req: req, result: newPromise()}
}

func newLocalExecution(qm eventqueue.Manager, store taskstore.Store, tid a2a.TaskID, req *a2a.SendMessageRequest, isNewTask bool) *localExecution {
	return &localExecution{
		tid:          tid,
		req:          req,
		isNewTask:    isNewTask,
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

func (m *localManager) SubscribeLive(ctx context.Context, req *a2a.StreamRequest) (LiveSubscription, error) {
	if req == nil || (req.Request == nil) == (req.Subscribe == nil) {
		return nil, fmt.Errorf("stream request must have exactly one of request and subscribe: %w", a2a.ErrInvalidParams)
	}
	if req.Subscribe != nil {
		tid := req.Subscribe.ID
		if tid == "" {
			return nil, fmt.Errorf("missing TaskID: %w", a2a.ErrInvalidParams)
		}
		reader, err := m.acquireLiveSub(ctx, tid)
		if err != nil {
			return nil, fmt.Errorf("failed to create a queue reader: %w", err)
		}
		storedTask, err := m.store.Get(ctx, tid)
		if err != nil {
			safeCloseReader(ctx, reader)
			m.releaseLiveSub(ctx, tid)
			return nil, fmt.Errorf("task snapshot loading failed: %w", err)
		}
		return &localLiveSubscription{
			manager:         m,
			tid:             tid,
			queue:           reader,
			initialSnapshot: storedTask,
			lastSeenGen:     req.Subscribe.LastSeenGeneration,
		}, nil
	}

	reader, snapshot, execution, err := m.startExecution(ctx, req.Request, true, true)
	if err != nil {
		return nil, err
	}
	var openingExec *localExecution
	if snapshot == nil {
		openingExec = execution
	}
	return &localLiveSubscription{
		manager:         m,
		tid:             execution.tid,
		queue:           reader,
		initialSnapshot: snapshot,
		openingExec:     openingExec,
	}, nil
}

func (m *localManager) submit(ctx context.Context, req *a2a.SendMessageRequest) error {
	if req == nil || req.Message == nil || len(req.Message.TaskID) == 0 {
		return fmt.Errorf("message with task ID is required: %w", a2a.ErrInvalidParams)
	}
	_, _, _, err := m.startExecution(ctx, req, true, false)
	return err
}

func (m *localManager) acquireLiveSub(ctx context.Context, tid a2a.TaskID) (eventqueue.Reader, error) {
	m.mu.Lock()
	m.liveSubs[tid]++
	m.mu.Unlock()

	reader, err := m.queueManager.CreateReader(ctx, tid)
	if err != nil {
		m.releaseLiveSub(ctx, tid)
		return nil, err
	}
	return reader, nil
}

func (m *localManager) releaseLiveSub(ctx context.Context, tid a2a.TaskID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.liveSubs[tid]--
	if m.liveSubs[tid] <= 0 {
		delete(m.liveSubs, tid)
		m.maybeDestroyQueueLocked(ctx, tid)
	}
}

func (m *localManager) maybeDestroyQueueLocked(ctx context.Context, tid a2a.TaskID) bool {
	if m.executions[tid] != nil || m.cancelations[tid] != nil || m.liveSubs[tid] > 0 {
		return false
	}
	m.destroyQueue(ctx, tid)
	return true
}

func safeCloseWriter(ctx context.Context, w eventqueue.Writer) {
	if w == nil {
		return
	}
	if err := w.Close(); err != nil {
		log.Warn(ctx, "event queue writer close failed", "error", err)
	}
}

type trackingWriter struct {
	inner     eventqueue.Writer
	execution *localExecution
}

func (w *trackingWriter) Write(ctx context.Context, msg *eventqueue.Message) error {
	if err := w.inner.Write(ctx, msg); err != nil {
		return err
	}
	w.execution.broadcastEvents++
	if msg.TaskVersion != taskstore.TaskVersionMissing {
		w.execution.lastBroadcastVersion = msg.TaskVersion
	}
	return nil
}

func (w *trackingWriter) Close() error {
	return w.inner.Close()
}

// Execute starts two goroutine in a detached context. One will invoke [Executor] for event generation and
// the other one will be processing events passed through an [eventqueue.Queue].
// There can only be a single active execution per TaskID.
func (m *localManager) Execute(ctx context.Context, req *a2a.SendMessageRequest) (Subscription, error) {
	reader, _, execution, err := m.startExecution(ctx, req, false, false)
	if err != nil {
		return nil, err
	}
	return newLocalSubscription(execution, reader), nil
}

func (m *localManager) startExecution(ctx context.Context, req *a2a.SendMessageRequest, syncSetup, liveSub bool) (eventqueue.Reader, *taskstore.StoredTask, *localExecution, error) {
	if syncSetup && (req == nil || req.Message == nil) {
		return nil, nil, nil, fmt.Errorf("message is required: %w", a2a.ErrInvalidParams)
	}
	isNewTask := req.Message == nil || len(req.Message.TaskID) == 0
	var tid a2a.TaskID
	if isNewTask {
		tid = a2a.NewTaskID()
	} else {
		tid = req.Message.TaskID
		if err := m.waitForExiting(ctx, tid); err != nil {
			return nil, nil, nil, err
		}
	}

	execution, err := m.createExecution(ctx, tid, req, isNewTask)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create execution failure: %w", err)
	}

	var reader eventqueue.Reader
	var eventBroadcastQueue eventqueue.Writer
	var cleaner Cleaner
	var failedErr error
	defer func() {
		if failedErr == nil {
			return
		}
		if cleaner != nil {
			cleaner.Cleanup(context.WithoutCancel(ctx), nil, failedErr)
		}
		safeCloseWriter(ctx, eventBroadcastQueue)
		if reader != nil {
			safeCloseReader(ctx, reader)
			if liveSub {
				m.releaseLiveSub(ctx, tid)
			}
		}
		m.failExecution(ctx, execution, failedErr)
	}()

	if liveSub {
		if reader, err = m.acquireLiveSub(ctx, tid); err != nil {
			failedErr = fmt.Errorf("failed to create a queue reader: %w", err)
			return nil, nil, nil, failedErr
		}
	}
	if eventBroadcastQueue, err = m.queueManager.CreateWriter(ctx, tid); err != nil {
		failedErr = fmt.Errorf("failed to create a queue: %w", err)
		return nil, nil, nil, failedErr
	}
	if !syncSetup {
		if reader, err = m.queueManager.CreateReader(ctx, tid); err != nil {
			failedErr = fmt.Errorf("failed to create a default subscription event queue: %w", err)
			return nil, nil, nil, failedErr
		}
		go m.handleExecution(context.WithoutCancel(ctx), execution, eventBroadcastQueue)
		return reader, nil, execution, nil
	}

	executor, processor, localCleaner, err := m.factory.CreateExecutor(ctx, tid, req)
	if err != nil {
		failedErr = fmt.Errorf("executor setup failed: %w", err)
		return nil, nil, nil, failedErr
	}
	cleaner = localCleaner

	var initialSnapshot *taskstore.StoredTask
	if liveSub && !isNewTask {
		if initialSnapshot, err = m.store.Get(ctx, tid); err != nil {
			failedErr = fmt.Errorf("task snapshot loading failed: %w", err)
			return nil, nil, nil, failedErr
		}
	}

	go m.runExecution(context.WithoutCancel(ctx), execution, eventBroadcastQueue, executor, processor, cleaner)
	return reader, initialSnapshot, execution, nil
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

func (m *localManager) createExecution(ctx context.Context, tid a2a.TaskID, req *a2a.SendMessageRequest, isNewTask bool) (*localExecution, error) {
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

	execution := newLocalExecution(m.queueManager, m.store, tid, req, isNewTask)
	m.executions[tid] = execution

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

func (m *localManager) failExecution(ctx context.Context, execution *localExecution, err error) {
	execution.result.setError(err)
	m.cleanupExecution(ctx, execution)
}

func (m *localManager) cleanupExecution(ctx context.Context, execution *localExecution) {
	execution.pipe.Close()

	m.mu.Lock()
	m.limiter.releaseQuotaLocked(ctx)
	delete(m.executions, execution.tid)
	if execution.isNewTask && execution.broadcastEvents == 0 {
		m.destroyQueue(ctx, execution.tid)
		execution.queueDestroyed = true
	} else {
		execution.queueDestroyed = m.maybeDestroyQueueLocked(ctx, execution.tid)
	}
	execution.result.signalDone()
	m.mu.Unlock()
}

// Uses an errogroup to start two goroutines.
// Execution is started in one of them. Another is processing events until a result or error
// is returned.
// The returned value is set as Execution result.
func (m *localManager) handleExecution(ctx context.Context, execution *localExecution, eventBroadcast eventqueue.Writer) {
	executor, processor, cleaner, err := m.factory.CreateExecutor(ctx, execution.tid, execution.req)
	if err != nil {
		log.Error(ctx, "executor setup failed", err)
		m.failExecution(ctx, execution, fmt.Errorf("executor setup failed: %w", err))
		if !execution.queueDestroyed {
			safeCloseWriter(ctx, eventBroadcast)
		}
		return
	}
	m.runExecution(ctx, execution, eventBroadcast, executor, processor, cleaner)
}

func (m *localManager) runExecution(ctx context.Context, execution *localExecution, eventBroadcast eventqueue.Writer, executor Executor, processor Processor, cleaner Cleaner) {
	defer func() {
		if !execution.queueDestroyed {
			safeCloseWriter(ctx, eventBroadcast)
		}
	}()
	defer m.cleanupExecution(ctx, execution)

	handler := &executionHandler{
		agentEvents:       execution.pipe.Reader,
		handledEventQueue: &trackingWriter{inner: eventBroadcast, execution: execution},
		handleEventFn: func(ctx context.Context, e a2a.Event) (*ProcessorResult, error) {
			result, err := processor.Process(ctx, e)
			if err != nil || result.ExecutionResult != nil || a2aevent.IsFinal(e) {
				execution.exiting.Store(true)
			}
			return result, err
		},
		handleErrorFn: processor.ProcessError,
	}
	tracker := newInactivityTracker(m.inactivityTimeout)
	producerWriter := newActivityTrackingWriter(execution.pipe.Writer, tracker)
	result, err := runProducerConsumer(
		ctx,
		func(ctx context.Context) error {
			defer execution.exiting.Store(true)
			if err := executor.Execute(ctx, producerWriter); err != nil {
				return err
			}
			execution.exiting.Store(true)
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
	var eventBroadcast eventqueue.Writer
	var queueDestroyed bool
	defer func() {
		if !queueDestroyed {
			safeCloseWriter(ctx, eventBroadcast)
		}
	}()
	defer func() {
		m.mu.Lock()
		delete(m.cancelations, cancel.req.ID)
		queueDestroyed = m.maybeDestroyQueueLocked(ctx, cancel.req.ID)
		cancel.result.signalDone()
		m.mu.Unlock()
	}()

	canceler, processor, cleaner, err := m.factory.CreateCanceler(ctx, cancel.req)
	if err != nil {
		log.Error(ctx, "canceler setup failed", err)
		cancel.result.setError(fmt.Errorf("canceler setup failed: %w", err))
		return
	}

	eventBroadcast, err = m.queueManager.CreateWriter(ctx, cancel.req.ID)
	if err != nil {
		log.Warn(ctx, "cancel queue creation failed", "error", err)
	}

	pipe := eventpipe.NewLocal()
	defer pipe.Close()

	handler := &executionHandler{
		agentEvents:       pipe.Reader,
		handledEventQueue: eventBroadcast,
		handleEventFn:     processor.Process,
		handleErrorFn: func(ctx context.Context, err error) (*ProcessorResult, error) {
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
		m.maybeDestroyQueueLocked(ctx, cancel.req.ID)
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
	if err := m.queueManager.Destroy(context.WithoutCancel(ctx), tid); err != nil {
		log.Error(ctx, "failed to destroy a queue", err)
	}
}
