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
	"slices"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/limiter"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/log"
)

// DistributedManagerConfig contains configuration for A2A task execution
// mode where work is distributed across an A2A cluster.
type DistributedManagerConfig struct {
	WorkQueue         workqueue.Queue
	QueueManager      eventqueue.Manager
	Factory           Factory
	TaskStore         taskstore.Store
	ConcurrencyConfig limiter.ConcurrencyConfig
	Logger            *slog.Logger
	PanicHandler      PanicHandlerFn
	ContextCodec      ContextCodec
	// AgentInactivityTimeout, if positive, terminates an execution when the
	// agent's producer has not written any events to the pipe for the
	// configured duration. The terminating cause is [ErrAgentInactivityTimeout].
	// A value of 0 disables the watcher, preserving prior behavior.
	AgentInactivityTimeout time.Duration
	// LiveInput enables live input delivery when the work queue supports it.
	LiveInput bool
}

const (
	leaseAttempts   = 10
	leaseRetryDelay = 5 * time.Millisecond
)

type distributedManager struct {
	workHandler  *workQueueHandler
	workQueue    workqueue.Queue
	queueManager eventqueue.Manager
	taskStore    taskstore.Store
	ctxCodec     ContextCodec
}

var _ Manager = (*distributedManager)(nil)

// NewDistributedManager creates a new [Manager] instance which uses WorkQueue for work distribution across A2A cluster.
func NewDistributedManager(cfg DistributedManagerConfig) Manager {
	frontend := &distributedManager{
		workHandler:  newWorkQueueHandler(cfg),
		queueManager: cfg.QueueManager,
		workQueue:    cfg.WorkQueue,
		taskStore:    cfg.TaskStore,
		ctxCodec:     cfg.ContextCodec,
	}
	return frontend
}

func (m *distributedManager) Resubscribe(ctx context.Context, req *a2a.SubscribeToTaskRequest) (Subscription, error) {
	if _, err := taskstore.GetView(ctx, m.taskStore, req.ID, a2a.TaskViewSummary); err != nil {
		return nil, a2a.ErrTaskNotFound
	}
	queue, err := m.queueManager.CreateReader(ctx, req.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get event queue: %w", err)
	}
	subscription := newRemoteSubscription(queue, m.taskStore, req.ID)
	subscription.lastSeenGen = req.LastSeenGeneration
	return subscription, nil
}

func (m *distributedManager) Execute(ctx context.Context, req *a2a.SendMessageRequest) (Subscription, error) {
	if m.workHandler.liveInput && req != nil && req.Message != nil && req.Message.TaskID != "" {
		return m.executeLiveInput(ctx, req)
	}
	return m.execute(ctx, req)
}

func (m *distributedManager) execute(ctx context.Context, req *a2a.SendMessageRequest) (Subscription, error) {
	taskID, queue, fromVersion, isNewTask, _, err := m.enqueueExecute(ctx, req, workqueue.PayloadTypeExecute, true, nil)
	if err != nil {
		return nil, err
	}
	if isNewTask {
		return newRemoteSubscription(queue, m.taskStore, taskID), nil
	}
	sub := newRemoteFollowUpSubscription(queue, m.taskStore, taskID, fromVersion)
	if req.Config != nil && req.Config.IfGenerationMatch != nil {
		sub.genGuard = newGenerationGuard(m.taskStore, taskID, *req.Config.IfGenerationMatch, req.Message.ID)
	}
	return sub, nil
}

func (m *distributedManager) executeLiveInput(ctx context.Context, req *a2a.SendMessageRequest) (Subscription, error) {
	tid := req.Message.TaskID
	for attempt := 1; ; attempt++ {
		if execution := m.workHandler.runningExecution(tid); execution != nil {
			if returnsImmediately(req) {
				return queueInput(ctx, m, m.taskStore, execution.pipe, execution.ended, req)
			}
			in := newInput(ctx, req)
			queue, err := deliver(ctx, m.taskStore, execution.pipe, execution.ended, in, func() (eventqueue.Reader, error) {
				return m.queueManager.CreateReader(in.Ctx, tid)
			})
			if queue != nil {
				sub := newRemoteSubscription(queue, m.taskStore, tid)
				sub.skipActiveSnapshot = true
				return newDeliveredSubscription(sub, in, func() { safeCloseReader(ctx, queue) }), nil
			}
			if errors.Is(err, errRecorded) {
				return recordedSubscription(ctx, m, m.taskStore, tid), nil
			}
			if err != nil {
				return nil, err
			}
			continue
		}

		subscribe := !returnsImmediately(req)
		taskID, queue, fromVersion, _, recorded, err := m.enqueueExecute(ctx, req, workqueue.PayloadTypeInput, subscribe, nil)
		if err != nil {
			if attempt >= leaseAttempts || !errors.Is(err, workqueue.ErrLeaseAlreadyTaken) {
				return nil, err
			}
			if err := waitLeaseRetry(ctx); err != nil {
				return nil, err
			}
			continue
		}
		if !subscribe {
			return snapshotSubscription{tid: taskID, store: m.taskStore}, nil
		}
		sub := newRemoteFollowUpSubscription(queue, m.taskStore, taskID, fromVersion)
		// The worker accepts a message recorded before without recording it again, or executes it if nothing runs. The
		// subscription starts with a snapshot which includes it, unless a caller skips it.
		if recorded {
			return &deliveredSubscription{Subscription: sub}, nil
		}
		if req.Config != nil && req.Config.IfGenerationMatch != nil {
			sub.genGuard = newGenerationGuard(m.taskStore, taskID, *req.Config.IfGenerationMatch, req.Message.ID)
		}
		sub.skipActiveSnapshot = true
		return &deliveredSubscription{Subscription: sub, store: m.taskStore, msgID: req.Message.ID}, nil
	}
}

func waitLeaseRetry(ctx context.Context) error {
	select {
	case <-time.After(leaseRetryDelay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *distributedManager) SubscribeLive(ctx context.Context, req *a2a.StreamRequest) (LiveSubscription, error) {
	if req == nil || (req.Request == nil) == (req.Subscribe == nil) {
		return nil, fmt.Errorf("stream request must have exactly one of request and subscribe: %w", a2a.ErrInvalidParams)
	}
	if req.Subscribe != nil {
		tid := req.Subscribe.ID
		if tid == "" {
			return nil, fmt.Errorf("missing TaskID: %w", a2a.ErrInvalidParams)
		}
		queue, err := m.queueManager.CreateReader(ctx, tid)
		if err != nil {
			return nil, fmt.Errorf("failed to get event queue: %w", err)
		}
		storedTask, err := m.taskStore.Get(ctx, tid)
		if err != nil {
			safeCloseReader(ctx, queue)
			return nil, fmt.Errorf("task snapshot loading failed: %w", err)
		}
		sub := newRemoteSubscription(queue, m.taskStore, tid)
		sub.initialSnapshot = storedTask
		sub.lastSeenGen = req.Subscribe.LastSeenGeneration
		return &remoteLiveSubscription{manager: m, remoteSubscription: sub}, nil
	}

	sendReq := req.Request
	if m.workHandler.liveInput && sendReq.Message != nil && sendReq.Message.TaskID != "" {
		return m.subscribeLiveWithInput(ctx, sendReq)
	}

	taskID, queue, fromVersion, isNewTask, _, err := m.enqueueExecute(ctx, sendReq, workqueue.PayloadTypeExecute, true, nil)
	if err != nil {
		return nil, err
	}
	sub := newRemoteSubscription(queue, m.taskStore, taskID)
	if !isNewTask {
		sub.fromVersion = fromVersion
		sub.openWithAppliedSnapshot = true
		sub.appliedMsgID = sendReq.Message.ID
		if sendReq.Config != nil && sendReq.Config.IfGenerationMatch != nil {
			sub.genGuard = newGenerationGuard(m.taskStore, taskID, *sendReq.Config.IfGenerationMatch, sendReq.Message.ID)
		}
	}
	return &remoteLiveSubscription{manager: m, remoteSubscription: sub}, nil
}

func (m *distributedManager) subscribeLiveWithInput(ctx context.Context, req *a2a.SendMessageRequest) (LiveSubscription, error) {
	tid := req.Message.TaskID
	for attempt := 1; ; attempt++ {
		// Authorize: only callers with access to the task can send input to its execution.
		summary, err := taskstore.GetView(ctx, m.taskStore, tid, a2a.TaskViewSummary)
		if err != nil {
			return nil, fmt.Errorf("task loading failed: %w", err)
		}
		if execution := m.workHandler.runningExecution(tid); execution != nil {
			queue, err := m.queueManager.CreateReader(ctx, tid)
			if err != nil {
				return nil, fmt.Errorf("failed to get event queue: %w", err)
			}
			delivered, err := offerInput(ctx, execution.pipe, execution.ended, req)
			if err != nil {
				safeCloseReader(ctx, queue)
				return nil, err
			}
			if !delivered {
				safeCloseReader(ctx, queue)
				continue
			}
			storedTask, err := m.taskStore.Get(ctx, tid)
			if err != nil {
				safeCloseReader(ctx, queue)
				return nil, fmt.Errorf("task snapshot loading failed: %w", err)
			}
			sub := newRemoteSubscription(queue, m.taskStore, tid)
			sub.initialSnapshot = storedTask
			return &remoteLiveSubscription{manager: m, remoteSubscription: sub}, nil
		}

		taskID, queue, fromVersion, _, recorded, err := m.enqueueExecute(ctx, req, workqueue.PayloadTypeInput, true, summary)
		if err != nil {
			if attempt >= leaseAttempts || !errors.Is(err, workqueue.ErrLeaseAlreadyTaken) {
				return nil, err
			}
			select {
			case <-time.After(leaseRetryDelay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			continue
		}
		sub := newRemoteSubscription(queue, m.taskStore, taskID)
		if recorded {
			storedTask, err := m.taskStore.Get(ctx, taskID)
			if err != nil {
				safeCloseReader(ctx, queue)
				return nil, fmt.Errorf("task snapshot loading failed: %w", err)
			}
			sub.initialSnapshot = storedTask
		} else {
			sub.fromVersion = fromVersion
			sub.openWithAppliedSnapshot = true
			sub.appliedMsgID = req.Message.ID
			if req.Config != nil && req.Config.IfGenerationMatch != nil {
				sub.genGuard = newGenerationGuard(m.taskStore, taskID, *req.Config.IfGenerationMatch, req.Message.ID)
			}
		}
		return &remoteLiveSubscription{manager: m, remoteSubscription: sub}, nil
	}
}

func (m *distributedManager) submit(ctx context.Context, req *a2a.SendMessageRequest) error {
	if req == nil || req.Message == nil || req.Message.TaskID == "" {
		return fmt.Errorf("message with task ID is required: %w", a2a.ErrInvalidParams)
	}
	if !m.workHandler.liveInput {
		_, _, _, _, _, err := m.enqueueExecute(ctx, req, workqueue.PayloadTypeExecute, false, nil)
		return err
	}
	tid := req.Message.TaskID
	for attempt := 1; ; attempt++ {
		// Authorize: only callers with access to the task can send input to its execution.
		summary, err := taskstore.GetView(ctx, m.taskStore, tid, a2a.TaskViewSummary)
		if err != nil {
			return fmt.Errorf("task loading failed: %w", err)
		}
		if execution := m.workHandler.runningExecution(tid); execution != nil {
			delivered, err := offerInput(ctx, execution.pipe, execution.ended, req)
			if err != nil {
				return err
			}
			if delivered {
				return nil
			}
			continue
		}
		_, _, _, _, _, err = m.enqueueExecute(ctx, req, workqueue.PayloadTypeInput, false, summary)
		if attempt >= leaseAttempts || !errors.Is(err, workqueue.ErrLeaseAlreadyTaken) {
			return err
		}
		select {
		case <-time.After(leaseRetryDelay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (m *distributedManager) enqueueExecute(ctx context.Context, req *a2a.SendMessageRequest, payloadType workqueue.PayloadType, subscribe bool, preloaded *taskstore.StoredTask) (a2a.TaskID, eventqueue.Reader, taskstore.TaskVersion, bool, bool, error) {
	if req == nil || req.Message == nil {
		return "", nil, taskstore.TaskVersionMissing, false, false, fmt.Errorf("message is required: %w", a2a.ErrInvalidParams)
	}

	var requestedTaskID a2a.TaskID
	isNewTask := req.Message.TaskID == ""
	if isNewTask {
		requestedTaskID = a2a.NewTaskID()
	} else {
		requestedTaskID = req.Message.TaskID
	}

	msg := req.Message
	var fromVersion taskstore.TaskVersion
	var recorded bool
	if !isNewTask {
		_, isVG := m.taskStore.(taskstore.ViewGetter)
		taskStoreTask := preloaded
		if taskStoreTask == nil || (payloadType == workqueue.PayloadTypeInput && isVG) {
			view := a2a.TaskViewSummary
			if payloadType == workqueue.PayloadTypeInput {
				view = a2a.TaskViewFull
			}
			var err error
			taskStoreTask, err = taskstore.GetView(ctx, m.taskStore, msg.TaskID, view)
			if err != nil {
				return "", nil, taskstore.TaskVersionMissing, false, false, fmt.Errorf("task loading failed: %w", err)
			}
		}
		storedTask := taskStoreTask.Task
		if storedTask == nil {
			return "", nil, taskstore.TaskVersionMissing, false, false, a2a.ErrTaskNotFound
		}
		if msg.ContextID != "" && msg.ContextID != storedTask.ContextID {
			return "", nil, taskstore.TaskVersionMissing, false, false, fmt.Errorf("message contextID different from task contextID: %w", a2a.ErrInvalidParams)
		}
		if err := CheckGeneration(msg.TaskID, req, storedTask.Generation); err != nil {
			return "", nil, taskstore.TaskVersionMissing, false, false, err
		}
		if state := storedTask.Status.State; state.Terminal() {
			return "", nil, taskstore.TaskVersionMissing, false, false, fmt.Errorf("task in a terminal state %q: %w", state, a2a.ErrUnsupportedOperation)
		}
		recorded = payloadType == workqueue.PayloadTypeInput && MessageRecorded(storedTask, msg.ID)
		fromVersion = taskStoreTask.Version
	}

	encodedCtx, err := m.encodeContext(ctx)
	if err != nil {
		return "", nil, taskstore.TaskVersionMissing, false, false, err
	}

	// Subscribe before submitting work so that a fast (eg. in-memory) workqueue
	// implementation cannot broadcast an event before there's a reader
	var queue eventqueue.Reader
	if subscribe {
		queue, err = m.queueManager.CreateReader(ctx, requestedTaskID)
		if err != nil {
			return "", nil, taskstore.TaskVersionMissing, false, false, fmt.Errorf("failed to subscribe to execution events: %w", err)
		}
	}

	taskID, err := m.workQueue.Write(ctx, &workqueue.Payload{
		Type:           payloadType,
		TaskID:         requestedTaskID,
		ExecuteRequest: req,
		CallContext:    encodedCtx,
	})
	if err != nil {
		if queue != nil {
			safeCloseReader(ctx, queue)
		}
		return "", nil, taskstore.TaskVersionMissing, false, false, fmt.Errorf("failed to create work item: %w", err)
	}

	if taskID != requestedTaskID {
		if queue != nil {
			safeCloseReader(ctx, queue)
		}

		if req.Message.TaskID != "" {
			return "", nil, taskstore.TaskVersionMissing, false, false, fmt.Errorf("bug: work queue task id override only allowed for new tasks")
		}
		log.Info(ctx, "work queue task id override", "provided", string(requestedTaskID), "used", taskID)

		if subscribe {
			queue, err = m.queueManager.CreateReader(ctx, taskID)
			if err != nil {
				return "", nil, taskstore.TaskVersionMissing, false, false, fmt.Errorf("failed to subscribe to execution events after task id override: %w", err)
			}
		}
	}

	return taskID, queue, fromVersion, isNewTask, recorded, nil
}

func (m *distributedManager) Cancel(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	storedTask, err := m.taskStore.Get(ctx, req.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to load a task: %w", err)
	}

	task := storedTask.Task
	if task.Status.State == a2a.TaskStateCanceled {
		return task, nil
	}

	if task.Status.State.Terminal() {
		return nil, fmt.Errorf("task in non-cancelable state %q: %w", task.Status.State, a2a.ErrTaskNotCancelable)
	}

	queue, err := m.queueManager.CreateReader(ctx, req.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get or create queue: %w", err)
	}

	encodedCtx, err := m.encodeContext(ctx)
	if err != nil {
		safeCloseReader(ctx, queue)
		return nil, err
	}

	taskID, err := m.workQueue.Write(ctx, &workqueue.Payload{
		Type:          workqueue.PayloadTypeCancel,
		TaskID:        req.ID,
		CancelRequest: req,
		CallContext:   encodedCtx,
	})
	if err != nil {
		// if cancelation lease is already taken we can tap into the running cancellation events
		if !errors.Is(err, workqueue.ErrLeaseAlreadyTaken) {
			return nil, fmt.Errorf("failed to create work item: %w", err)
		}
	} else if taskID != req.ID {
		return nil, fmt.Errorf("bug: work-queue task id override is only allowed for executions")
	}

	subscription := newRemoteCancelSubscription(queue, m.taskStore, req.ID, storedTask.Version)

	var subscriptionErr error
	for event, err := range subscription.Events(ctx) {
		if err != nil {
			subscriptionErr = err
			break
		}
		if a2aevent.IsFinal(event) {
			if result, ok := event.(*a2a.Task); ok {
				return convertToCancelationResult(ctx, result, nil)
			}
			break
		}
	}

	storedTask, err = m.taskStore.Get(ctx, req.ID)
	if err != nil {
		if subscriptionErr == nil {
			return nil, fmt.Errorf("failed to load a task: %w", err)
		} else {
			return nil, fmt.Errorf("failed to load a task after subscription error: %w: %w", err, subscriptionErr)
		}
	}

	if subscriptionErr != nil {
		log.Warn(ctx, "cancelation subscription error, fallback to taskstore state", "error", subscriptionErr)
	}

	return convertToCancelationResult(ctx, storedTask.Task, nil)
}

func (m *distributedManager) encodeContext(ctx context.Context) (map[string]any, error) {
	if m.ctxCodec == nil {
		return nil, nil
	}
	r, err := m.ctxCodec.Encode(ctx)
	if err != nil {
		return nil, fmt.Errorf("context encoding failed: %w", err)
	}
	return r, nil
}

func safeCloseReader(ctx context.Context, r eventqueue.Reader) {
	if closeErr := r.Close(); closeErr != nil {
		log.Warn(ctx, "event queue reader close failed", "error", closeErr)
	}
}

// MessageRecorded reports whether the message is in the history or the timeline of the task.
func MessageRecorded(task *a2a.Task, msgID string) bool {
	return slices.ContainsFunc(task.History, func(m *a2a.Message) bool { return m != nil && m.ID == msgID }) ||
		slices.ContainsFunc(task.Timeline, func(e *a2a.TimelineEntry) bool { return e != nil && e.Message != nil && e.Message.ID == msgID })
}
