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
	ctxCodec          ContextCodec
	logger            *slog.Logger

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
		ctxCodec:          cfg.ContextCodec,
		logger:            cfg.Logger,
		running:           make(map[a2a.TaskID]*workerExecution),
		canceling:         make(map[a2a.TaskID]struct{}),
	}
	if cfg.LiveInput {
		if q, ok := cfg.WorkQueue.(workqueue.LiveInputQueue); ok {
			backend.liveInput = q.RegisterInputHandler(backend.handleLiveInput)
		}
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
	case workqueue.PayloadTypeExecute:
		if payload.ExecuteRequest == nil {
			return nil, fmt.Errorf("execution request not set: %w", workqueue.ErrMalformedPayload)
		}
		if b.liveInput {
			return b.executeLive(ctx, payload.TaskID, payload.ExecuteRequest)
		}
		return b.execute(ctx, payload.TaskID, payload.ExecuteRequest, eventpipe.NewLocal(), nil)

	case workqueue.PayloadTypeInput:
		if payload.ExecuteRequest == nil || payload.ExecuteRequest.Message == nil {
			return nil, fmt.Errorf("execution request not set: %w", workqueue.ErrMalformedPayload)
		}
		if b.liveInput {
			return b.handleInput(ctx, payload.TaskID, payload.ExecuteRequest)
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

func (b *workQueueHandler) executeLive(ctx context.Context, tid a2a.TaskID, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	execution := newWorkerExecution()
	b.mu.Lock()
	b.running[tid] = execution
	b.mu.Unlock()
	return b.runLive(ctx, tid, req, execution)
}

func (b *workQueueHandler) handleInput(ctx context.Context, tid a2a.TaskID, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	for {
		b.mu.Lock()
		existing := b.running[tid]
		if existing == nil {
			execution := newWorkerExecution()
			b.running[tid] = execution
			b.mu.Unlock()
			return b.runLive(ctx, tid, req, execution)
		}
		b.mu.Unlock()
		if handled, err := offerToExecution(ctx, existing, req); handled {
			return nil, err
		}
	}
}

func (b *workQueueHandler) runLive(ctx context.Context, tid a2a.TaskID, req *a2a.SendMessageRequest, execution *workerExecution) (a2a.SendMessageResult, error) {
	for {
		result, err := b.execute(ctx, tid, req, execution.pipe, execution.inbox)
		first, next := b.endLive(ctx, tid, execution, result)
		if next == nil {
			return result, err
		}
		ctx, req, execution = first.Ctx, unreadRequest(first), next
	}
}

func (b *workQueueHandler) handleLiveInput(ctx context.Context, p *workqueue.Payload) (bool, error) {
	switch p.Type {
	case workqueue.PayloadTypeCancel:
		if p.CancelRequest == nil {
			return true, fmt.Errorf("cancelation request not set: %w", workqueue.ErrMalformedPayload)
		}
		if b.runningExecution(p.TaskID) == nil {
			return false, nil
		}
		inputCtx, err := b.payloadContext(ctx, p)
		if err != nil {
			return true, err
		}
		_, err = b.handle(context.WithoutCancel(inputCtx), p)
		return true, err

	case workqueue.PayloadTypeInput:
		if p.ExecuteRequest == nil || p.ExecuteRequest.Message == nil {
			return true, fmt.Errorf("unexpected input payload: %w", workqueue.ErrMalformedPayload)
		}
		var inputCtx context.Context
		for {
			execution := b.runningExecution(p.TaskID)
			if execution == nil {
				return false, nil
			}
			if inputCtx == nil {
				var err error
				if inputCtx, err = b.payloadContext(ctx, p); err != nil {
					return true, err
				}
			}
			if handled, err := offerToExecution(inputCtx, execution, p.ExecuteRequest); handled {
				return true, err
			}
		}

	default:
		return true, fmt.Errorf("unexpected input payload: %w", workqueue.ErrMalformedPayload)
	}
}

func offerToExecution(ctx context.Context, execution *workerExecution, req *a2a.SendMessageRequest) (bool, error) {
	delivered, err := offerInput(ctx, execution.pipe, execution.ended, req)
	if delivered && err == nil {
		return true, nil
	}
	if err == nil {
		return false, nil
	}
	if ctx.Err() != nil {
		return true, err
	}
	log.Info(ctx, "input rejected", "error", err)
	return true, nil
}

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

func (b *workQueueHandler) runningExecution(tid a2a.TaskID) *workerExecution {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running[tid]
}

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

type workerExecution struct {
	pipe     *eventpipe.Local
	inbox    *Inbox[*Input]
	ended    chan struct{}
	canceled bool
}

func newWorkerExecution(queued ...*Input) *workerExecution {
	return &workerExecution{pipe: eventpipe.NewLocal(), inbox: NewInbox(queued...), ended: make(chan struct{})}
}
