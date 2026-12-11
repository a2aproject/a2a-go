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
	"log/slog"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/eventpipe"
	"github.com/a2aproject/a2a-go/v2/log"
)

type workQueueHandler struct {
	queueManager      eventqueue.Manager
	taskStore         taskstore.Store
	factory           Factory
	panicHandler      PanicHandlerFn
	inactivityTimeout time.Duration
	liveInput         bool
	// inputs is set if the work queue routes live input to the process which runs the execution of a task.
	inputs   workqueue.InputReadWriter
	ctxCodec ContextCodec
	logger   *slog.Logger

	mu        sync.Mutex
	running   map[a2a.TaskID]*workerExecution
	canceling map[a2a.TaskID]struct{}
}

func newWorkQueueHandler(cfg DistributedManagerConfig) *workQueueHandler {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	backend := &workQueueHandler{
		queueManager:      cfg.QueueManager,
		taskStore:         cfg.TaskStore,
		factory:           cfg.Factory,
		panicHandler:      cfg.PanicHandler,
		inactivityTimeout: cfg.AgentInactivityTimeout,
		liveInput:         cfg.LiveInput,
		ctxCodec:          cfg.ContextCodec,
		logger:            cfg.Logger,
		running:           make(map[a2a.TaskID]*workerExecution),
		canceling:         make(map[a2a.TaskID]struct{}),
	}
	if cfg.LiveInput {
		backend.inputs = inputReader(cfg.WorkQueue)
	}

	cfg.WorkQueue.RegisterHandler(workqueue.HandlerConfig{
		Limiter: cfg.ConcurrencyConfig,
	}, func(ctx context.Context, p *workqueue.Payload) (a2a.SendMessageResult, error) {
		ctx, err := backend.payloadContext(ctx, p)
		if err != nil {
			return nil, err
		}
		return backend.handle(ctx, p)
	})
	return backend
}

// payloadContext restores the call context of a payload and attaches a logger to it.
func (b *workQueueHandler) payloadContext(ctx context.Context, p *workqueue.Payload) (context.Context, error) {
	attrs := []any{
		slog.String("task_id", string(p.TaskID)),
		slog.String("work_type", string(p.Type)),
	}

	if p.ExecuteRequest != nil && p.ExecuteRequest.Message != nil {
		attrs = append(attrs, slog.String("message_id", p.ExecuteRequest.Message.ID))
	}

	if b.ctxCodec != nil && p.CallContext != nil {
		localCtx, err := b.ctxCodec.Decode(ctx, p.CallContext)
		if err != nil {
			return nil, fmt.Errorf("context decoding failed: %w", err)
		}
		ctx = localCtx
	}

	return log.AttachLogger(ctx, b.logger.WithGroup("a2a").With(attrs...)), nil
}

func (b *workQueueHandler) handle(ctx context.Context, payload *workqueue.Payload) (a2a.SendMessageResult, error) {
	switch payload.Type {
	case workqueue.PayloadTypeExecute, workqueue.PayloadTypeInput:
		if payload.ExecuteRequest == nil {
			return nil, fmt.Errorf("execution request not set: %w", workqueue.ErrMalformedPayload)
		}
		if b.liveInput {
			return b.executeLive(ctx, payload.TaskID, payload.ExecuteRequest)
		}
		return b.execute(ctx, payload.TaskID, payload.ExecuteRequest, eventpipe.NewLocal(), nil)

	case workqueue.PayloadTypeCancel:
		if payload.CancelRequest == nil {
			return nil, fmt.Errorf("cancelation request not set: %w", workqueue.ErrMalformedPayload)
		}
		b.setCanceling(payload.TaskID, true)
		defer b.setCanceling(payload.TaskID, false)
		canceler, processor, cleaner, err := b.factory.CreateCanceler(ctx, payload.CancelRequest)
		if err != nil {
			return nil, fmt.Errorf("canceler setup failed: %w", err)
		}
		result, err := b.run(ctx, payload.TaskID, eventpipe.NewLocal(), canceler.Cancel, processor, cleaner)
		if task, ok := result.(*a2a.Task); ok && task.Status.State.Terminal() {
			b.closeInputs(payload.TaskID)
		}
		return result, err

	default:
		// do not return non-retryable ErrMalformedPayload, the process might be running outdated code
		return nil, fmt.Errorf("unknown payload type: %q", payload.Type)
	}
}

func (b *workQueueHandler) execute(ctx context.Context, tid a2a.TaskID, req *a2a.SendMessageRequest, pipe *eventpipe.Local, inbox *Inbox[*Input]) (a2a.SendMessageResult, error) {
	executor, processor, cleaner, err := b.factory.CreateExecutor(ctx, tid, req, inbox)
	if err != nil {
		if errors.Is(err, a2a.ErrTaskGenerationMismatch) {
			log.Info(ctx, "skipping execution due to task generation mismatch", "error", err)
			return nil, nil
		}
		return nil, fmt.Errorf("executor setup failed: %w", err)
	}
	return b.run(ctx, tid, pipe, executor.Execute, processor, cleaner)
}

// executeLive runs an execution which receives live input. Input which the agent did not read starts the next
// execution, which keeps the lease and the concurrency slot of the work item.
func (b *workQueueHandler) executeLive(ctx context.Context, tid a2a.TaskID, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	execution := newWorkerExecution()
	b.mu.Lock()
	b.running[tid] = execution
	b.mu.Unlock()
	for {
		stopInputs := b.readInputs(ctx, tid, execution)
		result, err := b.execute(ctx, tid, req, execution.pipe, execution.inbox)
		first, next := b.endLive(ctx, tid, execution, result)
		stopInputs()
		if next == nil {
			return result, err
		}
		ctx, req, execution = first.Ctx, unreadRequest(first), next
	}
}

// readInputs delivers the input and cancel payloads which the work queue routes to the execution until the returned
// function is called after the execution ended.
func (b *workQueueHandler) readInputs(ctx context.Context, tid a2a.TaskID, execution *workerExecution) func() {
	if b.inputs == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			msg, err := b.inputs.ReadInput(ctx, tid)
			if err == nil {
				err = b.deliverInput(ctx, execution, msg.Payload())
				b.settleInput(ctx, msg, err)
				if errors.Is(err, errExecutionEnded) {
					return
				}
				continue
			}
			if ctx.Err() != nil || errors.Is(err, workqueue.ErrQueueClosed) {
				return
			}
			log.Warn(ctx, "work queue input read failed", "error", err, "retry_in_s", inputReadRetryDelay.Seconds())
			select {
			case <-time.After(inputReadRetryDelay):
			case <-ctx.Done():
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// deliverInput runs a cancel payload or delivers an input payload to the execution. It returns an error if the
// payload should be read again.
func (b *workQueueHandler) deliverInput(ctx context.Context, execution *workerExecution, p *workqueue.Payload) error {
	ctx, err := b.payloadContext(ctx, p)
	if err != nil {
		return err
	}
	if p.Type == workqueue.PayloadTypeCancel {
		_, err := b.handle(context.WithoutCancel(ctx), p)
		return err
	}
	if p.Type != workqueue.PayloadTypeInput || p.ExecuteRequest == nil || p.ExecuteRequest.Message == nil {
		return fmt.Errorf("unexpected input payload: %w", workqueue.ErrMalformedPayload)
	}
	sub, err := offerInput(ctx, execution.pipe, execution.ended, p.ExecuteRequest)
	if sub == nil && (err == nil || errors.Is(err, ctx.Err())) {
		return errExecutionEnded
	}
	if err != nil {
		log.Info(ctx, "input rejected", "error", err)
	}
	return nil
}

func (b *workQueueHandler) settleInput(ctx context.Context, msg workqueue.Message, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inputSettlementTimeout)
	defer cancel()
	if err == nil || errors.Is(err, workqueue.ErrMalformedPayload) {
		err = msg.Complete(ctx)
	} else {
		err = msg.Return(ctx, err)
	}
	if err != nil {
		log.Warn(ctx, "failed to settle work queue input", "error", err)
	}
}

// endLive unregisters an ended execution or, if the agent did not read some input, registers the next execution and
// returns the input which becomes its request.
func (b *workQueueHandler) endLive(ctx context.Context, tid a2a.TaskID, execution *workerExecution, result a2a.SendMessageResult) (*Input, *workerExecution) {
	b.mu.Lock()
	defer b.mu.Unlock()
	defer close(execution.ended)
	_, canceling := b.canceling[tid]
	unread := takeUnread(ctx, execution.inbox, result, canceling || execution.canceled)
	if len(unread) == 0 {
		delete(b.running, tid)
		return nil, nil
	}
	next := newWorkerExecution(unread[1:]...)
	b.running[tid] = next
	return unread[0], next
}

// runningExecution returns the execution of the task which runs in this process with live input, or nil.
func (b *workQueueHandler) runningExecution(tid a2a.TaskID) *workerExecution {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running[tid]
}

// closeInputs closes the inbox of the execution of a canceled task, if it runs in this process. The cancelation is
// stored by another processor, which the processor of the execution sees only on its next write, so an agent which
// waits for input would not end otherwise.
func (b *workQueueHandler) closeInputs(tid a2a.TaskID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if execution := b.running[tid]; execution != nil {
		execution.inbox.Close()
		execution.canceled = true
	}
}

func (b *workQueueHandler) setCanceling(tid a2a.TaskID, canceling bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if canceling {
		b.canceling[tid] = struct{}{}
	} else {
		delete(b.canceling, tid)
	}
}

// run runs a producer, processes its events and broadcasts the processed events.
func (b *workQueueHandler) run(ctx context.Context, tid a2a.TaskID, pipe *eventpipe.Local, produce func(context.Context, eventpipe.Writer) error, processor Processor, cleaner Cleaner) (a2a.SendMessageResult, error) {
	defer pipe.Close()

	tracker := newInactivityTracker(b.inactivityTimeout)
	producerWriter := newActivityTrackingWriter(pipe.Writer, tracker)
	eventProducer := func(ctx context.Context) error {
		if err := produce(ctx, producerWriter); err != nil {
			return err
		}
		pipe.Close()
		return nil
	}

	queue, err := b.queueManager.CreateWriter(ctx, tid)
	if err != nil {
		return nil, fmt.Errorf("failed to create a queue: %w", err)
	}

	defer func() {
		if closeErr := queue.Close(); closeErr != nil {
			log.Warn(ctx, "queue close failed", "error", closeErr)
		}
	}()

	handler := &executionHandler{
		agentEvents:       &preludeReader{Reader: pipe.Reader, prelude: processor.Prelude()},
		handledEventQueue: queue,
		handleEventFn:     processor.Process,
		handleErrorFn:     processor.ProcessError,
	}

	var heartbeater workqueue.Heartbeater
	if hb, ok := workqueue.HeartbeaterFrom(ctx); ok {
		heartbeater = hb
	}

	result, err := runProducerConsumer(ctx, eventProducer, handler.processEvents, heartbeater, b.panicHandler, tracker)
	cleaner.Cleanup(ctx, result, err)
	return result, err
}

// workerExecution is an execution running on this node which receives live input.
type workerExecution struct {
	pipe  *eventpipe.Local
	inbox *Inbox[*Input]
	// ended is closed after the execution ended and the next one, if any, was registered.
	ended chan struct{}
	// canceled is set when a cancelation ended the task, so that unread input is dropped.
	canceled bool
}

func newWorkerExecution(queued ...*Input) *workerExecution {
	return &workerExecution{pipe: eventpipe.NewLocal(), inbox: NewInbox(queued...), ended: make(chan struct{})}
}
