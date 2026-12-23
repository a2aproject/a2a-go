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

package a2asrv

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/push"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/eventpipe"
	"github.com/a2aproject/a2a-go/v2/internal/taskexec"
	"github.com/a2aproject/a2a-go/v2/internal/taskupdate"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
	"github.com/a2aproject/a2a-go/v2/log"
)

// AgentExecutor implementations translate agent outputs to A2A events.
// AgentExecutor can optionally implement [AgentExecutionCleaner] if some logic needs to run
// after both successful and failed executions.
// The provided [ExecutorContext] should be used as a [a2a.TaskInfoProvider] argument
// for [a2a.Event]-s constructor functions, for example:
//
//	a2a.NewSubmittedTask(execCtx, nil)
//	a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil)
//	a2a.NewArtifactEvent(execCtx, parts...)
//	a2a.NewArtifactUpdateEvent(execCtx, artifactID, parts...)
//
// For streaming responses [a2a.TaskArtifactUpdatEvent]-s should be emitted.
// A2A server stops processing events after one of these events:
//   - An [a2a.Message] with any payload.
//   - An [a2a.Task] or [a2a.TaskStatusUpdateEvent] with a [a2a.TaskState.Terminal] equal to true.
//
// Execution also ends when Execute returns, which is expected after an [a2a.TaskStateInputRequired] event.
//
// In general, the executor should not emit an error after the first event was emitted,
// but an [a2a.TaskStatusUpdateEvent] with a failed state.
//
// The following code can be used as a streaming implementation template with generateOutputs and toParts missing:
//
//	func Execute(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
//		return func(yield func(a2a.Event, error) bool) {
//			if execCtx.StoredTask == nil {
//				if !yield(a2a.NewSubmittedTask(execCtx, nil), nil) {
//					return
//				}
//			}
//
//			/* performs the necessary setup */
//
//			if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
//				return
//			}
//
//			var artifactID a2a.ArtifactID
//			for output, err := range generateOutputs() {
//				if err != nil {
//					event := a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateFailed, toErrorMessage(err))
//					if !yield(event, nil) {
//						return
//					}
//				}
//
//				parts := toParts(output)
//				var event *a2a.TaskArtifactUpdateEvent
//				if artifactID == "" {
//					event = a2a.NewArtifactEvent(execCtx, parts...)
//					artifactID = event.Artifact.ID
//				} else {
//					event = a2a.NewArtifactUpdateEvent(execCtx, artifactID, parts...)
//				}
//
//				if !yield(event, nil) {
//					return
//				}
//			}
//
//			if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil) {
//				return
//			}
//		}
//	}
type AgentExecutor interface {
	// Execute invokes the agent passing information about the request which triggered the execution,
	// translates agent outputs to A2A events and emits them for processing.
	// Every invocation runs in a dedicated goroutine.
	//
	// Failures should generally be reported by writing events carrying the cancelation information
	// and task state. An error should be returned in special cases or before a task was created.
	//
	// An [a2a.Task] is only accepted as the first event. Later task changes must be written as
	// [a2a.TaskStatusUpdateEvent] or [a2a.TaskArtifactUpdateEvent]. A2AGODEBUG=midstreamtask=1 restores
	// accepting an [a2a.Task] later in the stream. The setting will be removed in a future release.
	//
	// Events are only shallow-copied by the server stack: they are passed to the task store and delivered to subscribers
	// concurrently, and parts of them can be shared with the tracked task state. An event and the data it references
	// (messages, artifacts, parts, metadata) MUST NOT be modified after the event was emitted.
	// [ExecutorContext.StoredTask] MUST NOT be modified either.
	Execute(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error]

	// Cancel is called when a client requests the agent to stop working on a task.
	// The simplest implementation can emit an [a2a.TaskStatusUpdateEvent] with [a2a.TaskStateCanceled].
	//
	// Optimistic concurrent control is used during task store updates to prevent concurrent writes
	// and propagate cancelation signal in a server cluster when execution and cancelation is handled
	// by different processes.
	//
	// TaskStatusUpdateEvent with a failed state is handled differently in terms
	// of retries. If a concurrent task modification is detected server stack will re-fetch
	// the latest state from the task store and retry update request.
	//
	// If the event gets applied during an active execution, the next execution update will
	// fail on OCC and execution will be canceled.
	//
	// An error should be returned if the cancelation request cannot be processed.
	Cancel(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error]
}

// AgentExecutorFunc is a helper for creating an [AgentExecutor] implementation with the default
// cancelation logic which only attempts to apply TaskStateCanceled status update to a task.
type AgentExecutorFunc func(context.Context, *ExecutorContext) iter.Seq2[a2a.Event, error]

var _ AgentExecutor = (AgentExecutorFunc)(nil)

// Execute implements [AgentExecutor.Execute].
func (fn AgentExecutorFunc) Execute(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
	return fn(ctx, execCtx)
}

// Cancel implements [AgentExecutor.Cancel].
func (AgentExecutorFunc) Cancel(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCanceled, nil), nil)
	}
}

// AgentExecutionCleaner is an optional interface [AgentExecutor] can implement to perform cleanup after execution finishes.
type AgentExecutionCleaner interface {
	// Cleanup is called after an agent execution completes with either result or an error.
	Cleanup(ctx context.Context, execCtx *ExecutorContext, result a2a.SendMessageResult, err error)
}

type factory struct {
	taskStore          taskstore.Store
	pushDelivery       push.DeliveryHandler
	pushConfigStore    push.ConfigStore
	agent              AgentExecutor
	cleaners           []AgentExecutionCleaner
	interceptors       []ExecutorContextInterceptor
	taskRetrySupported bool
	materializer       taskstore.UpdateMaterializer
	userArtifacts      UserArtifactsConfig
}

var _ taskexec.Factory = (*factory)(nil)

// CreateExecutor creates a new task executor for the given task ID and request parameters.
func (f *factory) CreateExecutor(ctx context.Context, tid a2a.TaskID, params *a2a.SendMessageRequest, inbox *taskexec.Inbox[*taskexec.Input]) (taskexec.Executor, taskexec.Processor, taskexec.Cleaner, error) {
	execCtx, err := f.loadExecutionContext(ctx, tid, params)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to load exec ctx: %w", err)
	}

	if callCtx, ok := CallContextFrom(ctx); ok {
		execCtx.ctx.User = callCtx.User
		execCtx.ctx.ServiceParams = callCtx.ServiceParams()
		execCtx.ctx.Tenant = callCtx.Tenant()
	}
	execCtx.ctx.Inputs = noInputs
	if inbox != nil {
		execCtx.ctx.Inputs = executionInputs{inbox}
	}

	rollbackPush, err := savePushConfig(ctx, f.pushConfigStore, f.pushDelivery, tid, params, execCtx.appendMessage || len(execCtx.appendArtifacts) > 0)
	if err != nil {
		return nil, nil, nil, err
	}

	mgrOpts := []taskupdate.ManagerOption{taskupdate.WithDisallowCollaboration(f.userArtifacts.DisallowCollaboration)}
	if execCtx.task == nil && len(params.ArtifactUpdates) > 0 {
		mgrOpts = append(mgrOpts, taskupdate.WithInitialArtifacts(params.ArtifactUpdates))
	}
	updateManager, err := taskupdate.NewManager(f.taskStore, execCtx.ctx.TaskInfo(), execCtx.task, execCtx.ctx.Message, f.materializer, mgrOpts...)
	if err != nil {
		rollbackPush(ctx)
		return nil, nil, nil, fmt.Errorf("taskupdate manager: %w", err)
	}
	var prelude []preludeEvent
	if execCtx.appendMessage || len(execCtx.appendArtifacts) > 0 {
		prelude, err = f.applyFollowUp(ctx, tid, params, execCtx, updateManager)
		if err != nil {
			rollbackPush(ctx)
			return nil, nil, nil, err
		}
	}

	executor := &executor{agent: f.agent, execCtx: execCtx.ctx, interceptors: f.interceptors}
	processor := newProcessor(
		updateManager,
		f.pushConfigStore,
		f.pushDelivery,
		execCtx.ctx,
		f.taskStore,
	)
	processor.prelude, processor.inbox, processor.userArtifacts = prelude, inbox, f.userArtifacts
	return executor, processor, &cleaner{cleaners: f.cleaners, execCtx: execCtx.ctx}, nil
}

func (f *factory) applyFollowUp(ctx context.Context, tid a2a.TaskID, params *a2a.SendMessageRequest, execCtx *executionContext, updateManager *taskupdate.Manager) ([]preludeEvent, error) {
	var prelude []preludeEvent
	var appliedEvents []a2a.Event
	var recordedArtifacts []*a2a.TaskArtifactUpdateEvent
	checkConditionalOCC := func(err error) error {
		conditionalSend := taskexec.RequestTaskID(params) != "" && params.Config != nil && params.Config.IfGenerationMatch != nil
		if errors.Is(err, taskstore.ErrConcurrentModification) && conditionalSend {
			stored, getErr := f.taskStore.Get(ctx, tid)
			if getErr != nil {
				log.Warn(ctx, "failed to reload task after concurrent modification", "error", getErr)
			} else if stored != nil && stored.Task != nil && (params.Message == nil || !taskexec.MessageRecorded(stored.Task, params.Message.ID)) {
				if mismatchErr := taskexec.CheckGeneration(tid, params, stored.Task.Generation); mismatchErr != nil {
					return mismatchErr
				}
			}
		}
		return err
	}

	var msg *a2a.Message
	if execCtx.appendMessage {
		msg = execCtx.ctx.Message
	}
	recorded, err := updateManager.AppendClientInput(ctx, msg, execCtx.appendArtifacts)
	if err != nil {
		if len(recorded) == 0 {
			err = checkConditionalOCC(err)
		}
		return nil, fmt.Errorf("follow-up update: %w", err)
	}

	for _, r := range recorded {
		appliedEvents = append(appliedEvents, r.Event)
		switch ev := r.Event.(type) {
		case *a2a.TaskMessageUpdateEvent:
			if !taskupdate.LegacyMessageUpdate(ctx) {
				prelude = append(prelude, preludeEvent{event: ev, version: r.Version})
			}
		case *a2a.TaskArtifactUpdateEvent:
			recordedArtifacts = append(recordedArtifacts, ev)
			prelude = append(prelude, preludeEvent{event: ev, version: r.Version})
		}
	}

	// The agent gets a copy, so that it can't modify the state tracked by the manager.
	if snapshot, ok := updateManager.InMemorySnapshot(); ok {
		execCtx.ctx.StoredTask, err = utils.DeepCopy(snapshot.Task)
	} else {
		for _, ev := range appliedEvents {
			execCtx.ctx.StoredTask, err = a2aevent.ApplyShallowUpdate(execCtx.ctx.StoredTask, ev)
			if err != nil {
				break
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("task state update: %w", err)
	}
	if len(recordedArtifacts) > 0 {
		copiedArtifacts, copyErr := copyArtifactUpdates(recordedArtifacts)
		if copyErr != nil {
			return nil, fmt.Errorf("artifact update copy: %w", copyErr)
		}
		offset := len(execCtx.ctx.ArtifactUpdates) - len(copiedArtifacts)
		if offset >= 0 {
			copy(execCtx.ctx.ArtifactUpdates[offset:], copiedArtifacts)
		} else {
			execCtx.ctx.ArtifactUpdates = copiedArtifacts
		}
	}
	return prelude, nil
}

func copyArtifactUpdates(events []*a2a.TaskArtifactUpdateEvent) ([]*a2a.TaskArtifactUpdateEvent, error) {
	copied := make([]*a2a.TaskArtifactUpdateEvent, len(events))
	for i, ev := range events {
		c, err := utils.DeepCopy(ev)
		if err != nil {
			return nil, err
		}
		copied[i] = c
	}
	return copied, nil
}

func savePushConfig(ctx context.Context, store push.ConfigStore, delivery push.DeliveryHandler, tid a2a.TaskID, params *a2a.SendMessageRequest, withRollback bool) (func(context.Context), error) {
	noop := func(context.Context) {}
	if params.Config == nil || params.Config.PushConfig == nil {
		return noop, nil
	}
	if store == nil || delivery == nil {
		return noop, fmt.Errorf("bug: message with push config received bug push is not configured: %w", a2a.ErrPushNotificationNotSupported)
	}
	cfg := withCallerProtocolVersion(ctx, params.Config.PushConfig)
	var prev *a2a.PushConfig
	wasNew := cfg.ID == ""
	if withRollback && !wasNew {
		existing, err := store.Get(ctx, tid, cfg.ID)
		switch {
		case err == nil && existing != nil:
			prev = existing
		case err == nil || errors.Is(err, push.ErrPushConfigNotFound) || errors.Is(err, a2a.ErrTaskNotFound):
			wasNew = true
		default:
			log.Warn(ctx, "failed to load existing push config before save", "task_id", tid, "config_id", cfg.ID, "error", err)
		}
	}
	saved, err := store.Save(ctx, tid, cfg)
	if err != nil {
		return noop, fmt.Errorf("failed to save push config for task %s: %w", tid, err)
	}
	if !withRollback {
		return noop, nil
	}
	return func(rbCtx context.Context) {
		rbCtx = context.WithoutCancel(rbCtx)
		if prev != nil {
			if _, rbErr := store.Save(rbCtx, tid, prev); rbErr != nil {
				log.Warn(rbCtx, "failed to restore push config after task update failure", "task_id", tid, "config_id", prev.ID, "error", rbErr)
			}
			return
		}
		if wasNew && saved != nil && saved.ID != "" {
			if rbErr := store.Delete(rbCtx, tid, saved.ID); rbErr != nil {
				log.Warn(rbCtx, "failed to delete push config after task update failure", "task_id", tid, "config_id", saved.ID, "error", rbErr)
			}
		}
	}, nil
}

type executionContext struct {
	ctx             *ExecutorContext
	task            *taskstore.StoredTask
	appendMessage   bool
	appendArtifacts []*a2a.TaskArtifactUpdateEvent
}

// loadExecutionContext returns the information necessary for creating agent executor and agent event processor.
func (f *factory) loadExecutionContext(ctx context.Context, tid a2a.TaskID, params *a2a.SendMessageRequest) (*executionContext, error) {
	reqTaskID := taskexec.RequestTaskID(params)

	if reqTaskID == "" && !f.taskRetrySupported {
		return f.createNewExecutionContext(tid, params)
	}

	taskStoreTask, err := f.taskStore.Get(ctx, tid)
	if reqTaskID == "" && errors.Is(err, a2a.ErrTaskNotFound) {
		return f.createNewExecutionContext(tid, params)
	}

	if err != nil {
		return nil, fmt.Errorf("task loading failed: %w", err)
	}

	storedTask := taskStoreTask.Task
	if reqTaskID != "" && reqTaskID != tid {
		return nil, fmt.Errorf("bug: request task id different from executor task id")
	}

	if storedTask == nil {
		return nil, fmt.Errorf("bug: nil task returned instead of ErrTaskNotFound")
	}

	if recordedArtifacts, ok := taskexec.RecordedInputFrom(ctx, tid, params); ok {
		if storedTask.Status.State.Terminal() {
			return nil, fmt.Errorf("task in a terminal state %q: %w", storedTask.Status.State, a2a.ErrUnsupportedOperation)
		}
		return &executionContext{
			ctx: &ExecutorContext{
				Message:             params.Message,
				ArtifactUpdates:     recordedArtifacts,
				StoredTask:          storedTask,
				TaskID:              storedTask.ID,
				ContextID:           storedTask.ContextID,
				AcceptedOutputModes: acceptedOutputModes(params),
				Metadata:            params.Metadata,
				Tenant:              params.Tenant,
			},
			task: taskStoreTask,
		}, nil
	}

	// The message (and any accompanying artifacts) may already be recorded if we're retrying the execution.
	appendMessage, appendArtifacts, err := checkFollowUp(storedTask, params, f.taskRetrySupported)
	if err != nil {
		return nil, err
	}
	if params.Message != nil && !appendMessage {
		log.Debug(ctx, "history update skipped because message was already recorded")
	}

	if storedTask.Status.State.Terminal() {
		return nil, fmt.Errorf("task in a terminal state %q: %w", storedTask.Status.State, a2a.ErrUnsupportedOperation)
	}

	if err := taskupdate.ValidateClientArtifacts(storedTask, appendArtifacts, f.userArtifacts.DisallowCollaboration); err != nil {
		return nil, err
	}

	return &executionContext{
		ctx: &ExecutorContext{
			Message:             params.Message,
			ArtifactUpdates:     normalizeClientArtifacts(storedTask.ID, storedTask.ContextID, storedTask.Artifacts, params.ArtifactUpdates),
			StoredTask:          storedTask,
			TaskID:              storedTask.ID,
			ContextID:           storedTask.ContextID,
			AcceptedOutputModes: acceptedOutputModes(params),
			Metadata:            params.Metadata,
			Tenant:              params.Tenant,
		},
		task:            taskStoreTask,
		appendMessage:   appendMessage,
		appendArtifacts: appendArtifacts,
	}, nil
}

// checkFollowUp validates a request sent to an existing task. It reports whether the message and which
// artifact updates still need to be applied.
func checkFollowUp(task *a2a.Task, params *a2a.SendMessageRequest, taskRetrySupported bool) (bool, []*a2a.TaskArtifactUpdateEvent, error) {
	if reqCtxID := taskexec.RequestContextID(params); reqCtxID != "" && reqCtxID != task.ContextID {
		return false, nil, fmt.Errorf("request contextID different from task contextID: %w", a2a.ErrInvalidParams)
	}
	for _, u := range params.ArtifactUpdates {
		if u.ContextID != "" && u.ContextID != task.ContextID {
			return false, nil, fmt.Errorf("artifact update contextID different from task contextID: %w", a2a.ErrInvalidParams)
		}
	}
	if params.Message == nil {
		if taskRetrySupported && params.Config != nil && params.Config.IfGenerationMatch != nil {
			expected := *params.Config.IfGenerationMatch
			if task.Generation > expected && len(params.ArtifactUpdates) > 0 {
				applied := taskexec.CountRecordedArtifacts(task, expected, params.ArtifactUpdates)
				if applied == len(params.ArtifactUpdates) {
					return false, nil, nil
				}
				if applied > 0 && task.Generation == expected+a2a.TaskGeneration(applied) {
					return false, params.ArtifactUpdates[applied:], nil
				}
			}
		}
		return false, params.ArtifactUpdates, taskexec.CheckGeneration(task.ID, params, task.Generation)
	}
	msg := params.Message
	if msgGen, recorded := taskexec.MessageGeneration(task, msg.ID); recorded {
		if msgGen > 0 && len(params.ArtifactUpdates) > 0 {
			applied := taskexec.CountRecordedArtifacts(task, msgGen, params.ArtifactUpdates)
			if applied < len(params.ArtifactUpdates) {
				if params.Config != nil && params.Config.IfGenerationMatch != nil && task.Generation != msgGen+a2a.TaskGeneration(applied) {
					return false, nil, taskexec.CheckGeneration(task.ID, params, task.Generation)
				}
				return false, params.ArtifactUpdates[applied:], nil
			}
		}
		return false, nil, nil
	}
	if msg.TaskID == "" {
		return true, params.ArtifactUpdates, nil
	}
	return true, params.ArtifactUpdates, taskexec.CheckGeneration(task.ID, params, task.Generation)
}

func (f *factory) createNewExecutionContext(tid a2a.TaskID, params *a2a.SendMessageRequest) (*executionContext, error) {
	if err := taskupdate.ValidateClientArtifacts(nil, params.ArtifactUpdates, f.userArtifacts.DisallowCollaboration); err != nil {
		return nil, err
	}
	contextID := taskexec.RequestContextID(params)
	if contextID == "" {
		contextID = a2a.NewContextID()
	}
	execCtx := &ExecutorContext{
		Message:             params.Message,
		ArtifactUpdates:     normalizeClientArtifacts(tid, contextID, nil, params.ArtifactUpdates),
		TaskID:              tid,
		ContextID:           contextID,
		Metadata:            params.Metadata,
		AcceptedOutputModes: acceptedOutputModes(params),
	}
	return &executionContext{ctx: execCtx, task: nil}, nil
}

func normalizeClientArtifacts(tid a2a.TaskID, contextID string, existing []*a2a.Artifact, updates []*a2a.TaskArtifactUpdateEvent) []*a2a.TaskArtifactUpdateEvent {
	if len(updates) == 0 {
		return nil
	}
	roles := make(map[a2a.ArtifactID]a2a.Role, len(existing))
	for _, a := range existing {
		if a != nil {
			role := a.Role
			if role == a2a.RoleUnspecified {
				role = a2a.RoleAgent
			}
			roles[a.ID] = role
		}
	}
	res := make([]*a2a.TaskArtifactUpdateEvent, len(updates))
	for i, u := range updates {
		cp := *u
		cp.TaskID = tid
		cp.ContextID = contextID
		cp.Generation = 0
		art := *u.Artifact
		art.StartGeneration = 0
		art.EndGeneration = 0
		art.UpdatedAt = nil
		if role, ok := roles[art.ID]; ok {
			art.Role = role
		} else {
			art.Role = a2a.RoleUser
			roles[art.ID] = a2a.RoleUser
		}
		cp.Artifact = &art
		res[i] = &cp
	}
	return res
}

// CreateCanceler creates a new task canceler for the given cancel request.
func (f *factory) CreateCanceler(ctx context.Context, params *a2a.CancelTaskRequest) (taskexec.Canceler, taskexec.Processor, taskexec.Cleaner, error) {
	storedTask, err := f.taskStore.Get(ctx, params.ID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to load a task: %w", err)
	}

	task, version := storedTask.Task, storedTask.Version
	if task.Status.State.Terminal() && task.Status.State != a2a.TaskStateCanceled {
		return nil, nil, nil, fmt.Errorf("task in non-cancelable state %s: %w", task.Status.State, a2a.ErrTaskNotCancelable)
	}

	execCtx := &ExecutorContext{
		TaskID:     task.ID,
		StoredTask: task,
		ContextID:  task.ContextID,
		Metadata:   params.Metadata,
		Inputs:     noInputs,
	}
	if callCtx, ok := CallContextFrom(ctx); ok {
		execCtx.User = callCtx.User
		execCtx.ServiceParams = callCtx.ServiceParams()
		execCtx.Tenant = callCtx.Tenant()
	}

	canceler := &canceler{agent: f.agent, execCtx: execCtx, task: task, interceptors: f.interceptors}
	// if the task was already canceled the canceler emits it as is, which the manager accepts as an idempotent update
	updateManager, err := taskupdate.NewManager(f.taskStore, execCtx.TaskInfo(), &taskstore.StoredTask{Task: task, Version: version}, nil, f.materializer, taskupdate.WithDisallowCollaboration(f.userArtifacts.DisallowCollaboration))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("taskupdate manager: %w", err)
	}
	processor := newProcessor(updateManager, f.pushConfigStore, f.pushDelivery, execCtx, f.taskStore)
	return canceler, processor, &cleaner{cleaners: f.cleaners, execCtx: execCtx, isCancelation: true}, nil
}

func acceptedOutputModes(req *a2a.SendMessageRequest) []string {
	if req.Config == nil {
		return nil
	}
	return req.Config.AcceptedOutputModes
}

type executor struct {
	agent        AgentExecutor
	execCtx      *ExecutorContext
	interceptors []ExecutorContextInterceptor
}

var _ taskexec.Executor = (*executor)(nil)

// Execute invokes the agent execution logic and writes events to the provided writer.
func (e *executor) Execute(ctx context.Context, q eventpipe.Writer) error {
	var err error
	for _, interceptor := range e.interceptors {
		ctx, err = interceptor.Intercept(ctx, e.execCtx)
		if err != nil {
			return fmt.Errorf("interceptor failed: %w", err)
		}
	}

	for event, err := range e.agent.Execute(ctx, e.execCtx) {
		if err != nil {
			return err
		}
		if err := q.Write(ctx, event); err != nil {
			return err
		}
	}
	return nil
}

type cleaner struct {
	cleaners      []AgentExecutionCleaner
	execCtx       *ExecutorContext
	isCancelation bool
}

// Cleanup is called after an agent execution finishes with either result or an error.
func (e *cleaner) Cleanup(ctx context.Context, result a2a.SendMessageResult, err error) {
	if err != nil {
		if e.isCancelation {
			log.Warn(ctx, "task cancelation failed", "cause", err)
		} else {
			log.Warn(ctx, "agent execution failed", "cause", err)
		}
	} else {
		if e.isCancelation {
			if t, ok := result.(*a2a.Task); ok && t.Status.State != a2a.TaskStateCanceled {
				log.Warn(ctx, "task cancelation failed, resolving to a different state", "state", t.Status.State)
			}
		}
	}

	for _, cleaner := range e.cleaners {
		cleaner.Cleanup(ctx, e.execCtx, result, err)
	}
}

type canceler struct {
	agent        AgentExecutor
	task         *a2a.Task
	execCtx      *ExecutorContext
	interceptors []ExecutorContextInterceptor
}

var _ taskexec.Canceler = (*canceler)(nil)

// Cancel invokes the agent cancellation logic and writes events to the provided writer.
func (c *canceler) Cancel(ctx context.Context, q eventpipe.Writer) error {
	if c.task.Status.State == a2a.TaskStateCanceled {
		return q.Write(ctx, c.task)
	}

	var err error
	for _, interceptor := range c.interceptors {
		ctx, err = interceptor.Intercept(ctx, c.execCtx)
		if err != nil {
			return fmt.Errorf("interceptor failed: %w", err)
		}
	}

	for event, err := range c.agent.Cancel(ctx, c.execCtx) {
		if err != nil {
			return err
		}
		if err := q.Write(ctx, event); err != nil {
			return err
		}
	}
	return nil
}

type preludeEvent struct {
	event   a2a.Event
	version taskstore.TaskVersion
}

type processor struct {
	// Processor is running in event consumer goroutine, but request context loading
	// happens in event consumer goroutine. Once request context is loaded and validate the processor
	// gets initialized.
	updateManager   *taskupdate.Manager
	pushConfigStore push.ConfigStore
	pushDelivery    push.DeliveryHandler
	execCtx         *ExecutorContext
	store           taskstore.Store
	// prelude holds stored client request events which the processor broadcasts and pushes before agent events.
	prelude []preludeEvent
	// inbox receives the recorded inputs. It is nil if live input is off.
	inbox         *taskexec.Inbox[*taskexec.Input]
	userArtifacts UserArtifactsConfig
}

var _ taskexec.Processor = (*processor)(nil)

func newProcessor(updateManager *taskupdate.Manager, pushStore push.ConfigStore, pushDelivery push.DeliveryHandler, execCtx *ExecutorContext, store taskstore.Store) *processor {
	return &processor{
		updateManager:   updateManager,
		pushConfigStore: pushStore,
		pushDelivery:    pushDelivery,
		execCtx:         execCtx,
		store:           store,
	}
}

// Prelude implements taskexec.Processor interface method. It returns the stored client request events.
func (p *processor) Prelude() []a2a.Event {
	if len(p.prelude) == 0 {
		return nil
	}
	events := make([]a2a.Event, len(p.prelude))
	for i, pe := range p.prelude {
		events[i] = pe.event
	}
	return events
}

// Process implements taskexec.Processor interface method.
// A (nil, nil) result means the processing should continue.
// A non-nill result becomes the result of the execution.
func (p *processor) Process(ctx context.Context, event a2a.Event) (*taskexec.ProcessorResult, error) {
	if in, ok := event.(*taskexec.Input); ok {
		return p.processInput(ctx, in)
	}
	if len(p.prelude) > 0 && event == p.prelude[0].event {
		version := p.prelude[0].version
		p.prelude = p.prelude[1:]
		if err := p.sendPushNotifications(ctx, event); err != nil {
			return p.setTaskFailed(ctx, err)
		}
		return &taskexec.ProcessorResult{TaskVersion: version}, nil
	}
	emitted, version, processingErr := p.updateManager.Process(ctx, event)

	if processingErr != nil && errors.Is(processingErr, taskstore.ErrConcurrentModification) {
		log.Debug(ctx, "occ conflict detected, reloading task")

		storedTask, err := p.store.Get(ctx, p.execCtx.TaskID)
		if err != nil {
			return nil, fmt.Errorf("failed to load a task: %w: %w", err, processingErr)
		}
		if !storedTask.Task.Status.State.Terminal() {
			return nil, fmt.Errorf("parallel active execution: %w", processingErr)
		}

		log.Debug(ctx, "occ conflict resolved to terminal state", "state", storedTask.Task.Status.State)

		return &taskexec.ProcessorResult{
			ExecutionResult:       storedTask.Task,
			EventOverride:         storedTask.Task,
			TaskVersion:           storedTask.Version,
			ExecutionFailureCause: processingErr,
		}, nil
	}

	if processingErr != nil {
		return p.setTaskFailed(ctx, processingErr)
	}

	if msg, ok := event.(*a2a.Message); ok {
		withCtx := *msg
		if withCtx.ContextID == "" {
			withCtx.ContextID = p.execCtx.ContextID
		}
		withCtx.TaskID = ""
		if err := p.sendPushNotifications(ctx, &withCtx); err != nil {
			return nil, fmt.Errorf("failed to send push notification for message response: %w", err)
		}
		return &taskexec.ProcessorResult{ExecutionResult: &withCtx, EventOverride: &withCtx}, nil
	}

	if err := p.sendPushNotifications(ctx, emitted); err != nil {
		return p.setTaskFailed(ctx, err)
	}

	if !a2aevent.IsTerminal(event) {
		return &taskexec.ProcessorResult{TaskVersion: version, EventOverride: emitted}, nil
	}
	result, err := p.loadResult(ctx)
	if err != nil {
		return nil, fmt.Errorf("load result: %w", err)
	}
	result.EventOverride = emitted
	return result, nil
}

type recordedInput struct {
	events    []*eventqueue.Message
	artifacts []*a2a.TaskArtifactUpdateEvent
	lastGen   a2a.TaskGeneration
}

// processInput records a client input sent while the agent works and queues it in the inbox of the execution.
// A rejection is reported only to the sender of the input.
func (p *processor) processInput(ctx context.Context, in *taskexec.Input) (*taskexec.ProcessorResult, error) {
	rec, err := p.recordInput(in)
	if err != nil {
		in.Reject(err)
	} else {
		if rec != nil {
			in.Generation = rec.lastGen
			in.ArtifactUpdates = rec.artifacts
			p.inbox.Write(in)
		}
		in.Accept()
	}
	if rec == nil || len(rec.events) == 0 {
		return &taskexec.ProcessorResult{}, nil
	}
	for _, msg := range rec.events {
		if pushErr := p.sendPushNotifications(ctx, msg.Event); pushErr != nil {
			return p.setTaskFailed(ctx, pushErr)
		}
	}
	return &taskexec.ProcessorResult{BroadcastEvents: rec.events}, nil
}

// recordInput returns a nil result if the request was already recorded, for example when a client sends it again after
// reconnecting. The agent has it already or gets it with unread input, so it is accepted without being queued.
func (p *processor) recordInput(in *taskexec.Input) (*recordedInput, error) {
	current, err := p.loadResult(in.Ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load a task: %w", err)
	}
	task, ok := current.ExecutionResult.(*a2a.Task)
	if !ok {
		return nil, fmt.Errorf("bug: loaded %T instead of a task", current.ExecutionResult)
	}
	appendMessage, appendArtifacts, err := checkFollowUp(task, in.Request, false)
	if err != nil || (!appendMessage && len(appendArtifacts) == 0) {
		return nil, err
	}
	if task.Status.State.Terminal() {
		return nil, fmt.Errorf("task in a terminal state %q: %w", task.Status.State, a2a.ErrUnsupportedOperation)
	}
	if err := taskupdate.ValidateClientArtifacts(task, appendArtifacts, p.userArtifacts.DisallowCollaboration); err != nil {
		return nil, err
	}
	rollbackPush, err := savePushConfig(in.Ctx, p.pushConfigStore, p.pushDelivery, task.ID, in.Request, true)
	if err != nil {
		return nil, err
	}

	handleOCC := func(err error) error {
		if !errors.Is(err, taskstore.ErrConcurrentModification) {
			return err
		}
		stored, getErr := p.store.Get(in.Ctx, task.ID)
		if getErr != nil {
			return fmt.Errorf("failed to load a task: %w: %w", getErr, err)
		}
		if state := stored.Task.Status.State; state.Terminal() {
			return fmt.Errorf("task in a terminal state %q: %w", state, a2a.ErrUnsupportedOperation)
		}
		return err
	}

	var msg *a2a.Message
	if appendMessage {
		msg = in.Request.Message
	}
	recorded, err := p.updateManager.AppendClientInput(in.Ctx, msg, appendArtifacts)

	var broadcast []*eventqueue.Message
	var recordedArtifacts []*a2a.TaskArtifactUpdateEvent
	var lastGen a2a.TaskGeneration
	for _, r := range recorded {
		lastGen = eventGeneration(r.Event)
		switch ev := r.Event.(type) {
		case *a2a.TaskMessageUpdateEvent:
			if !taskupdate.LegacyMessageUpdate(in.Ctx) {
				broadcast = append(broadcast, &eventqueue.Message{Event: ev, TaskVersion: r.Version})
			}
		case *a2a.TaskArtifactUpdateEvent:
			recordedArtifacts = append(recordedArtifacts, ev)
			broadcast = append(broadcast, &eventqueue.Message{Event: ev, TaskVersion: r.Version})
		}
	}
	if err != nil {
		rollbackPush(in.Ctx)
		if len(broadcast) == 0 {
			return nil, handleOCC(err)
		}
		return &recordedInput{events: broadcast}, handleOCC(err)
	}

	var inputArtifacts []*a2a.TaskArtifactUpdateEvent
	if len(in.Request.ArtifactUpdates) > 0 {
		copiedArtifacts, copyErr := copyArtifactUpdates(recordedArtifacts)
		if copyErr != nil {
			return &recordedInput{events: broadcast}, fmt.Errorf("artifact update copy: %w", copyErr)
		}
		if len(copiedArtifacts) == len(in.Request.ArtifactUpdates) {
			inputArtifacts = copiedArtifacts
		} else {
			inputArtifacts = normalizeClientArtifacts(task.ID, task.ContextID, task.Artifacts, in.Request.ArtifactUpdates)
			copy(inputArtifacts[len(inputArtifacts)-len(copiedArtifacts):], copiedArtifacts)
		}
	}

	return &recordedInput{events: broadcast, artifacts: inputArtifacts, lastGen: lastGen}, nil
}

// ProcessError implements taskexec.ProcessError interface method.
// Here we can try handling producer or queue error by moving the task to failed state and making it the execution result.
func (p *processor) ProcessError(ctx context.Context, cause error) (*taskexec.ProcessorResult, error) {
	if errors.Is(cause, eventpipe.ErrPipeClosed) {
		result, err := p.loadResult(ctx)
		if err != nil {
			return nil, fmt.Errorf("load result: %w: %w", err, cause)
		}
		return result, nil
	}

	if err := p.updateManager.SetTaskFailed(ctx); err != nil {
		return nil, fmt.Errorf("set failed: %w: %w", err, cause)
	}

	result, err := p.loadResult(ctx)
	if err != nil {
		return nil, fmt.Errorf("set failed result: %w: %w", err, cause)
	}

	log.Warn(ctx, "task moved to failed state due to an error", "cause", cause)

	result.EventOverride = result.ExecutionResult
	return result, nil
}

func (p *processor) setTaskFailed(ctx context.Context, cause error) (*taskexec.ProcessorResult, error) {
	if err := p.updateManager.SetTaskFailed(ctx); err != nil {
		return nil, fmt.Errorf("set failed: %w: %w", err, cause)
	}

	result, err := p.loadResult(ctx)
	if err != nil {
		return nil, fmt.Errorf("set failed result: %w: %w", err, cause)
	}

	log.Warn(ctx, "task moved to failed state due to a processor error", "cause", cause)

	result.EventOverride = result.ExecutionResult
	result.ExecutionFailureCause = cause
	return result, nil
}

func (p *processor) loadResult(ctx context.Context) (*taskexec.ProcessorResult, error) {
	if stored, ok := p.updateManager.InMemorySnapshot(); ok {
		return &taskexec.ProcessorResult{ExecutionResult: stored.Task, TaskVersion: stored.Version}, nil
	}
	stored, err := p.store.Get(ctx, p.execCtx.TaskID)
	if err != nil {
		return nil, err
	}
	return &taskexec.ProcessorResult{ExecutionResult: stored.Task, TaskVersion: stored.Version}, nil
}

func (p *processor) sendPushNotifications(ctx context.Context, event a2a.Event) error {
	if p.pushDelivery == nil || p.pushConfigStore == nil {
		return nil
	}
	taskID := p.execCtx.TaskID

	configs, err := p.pushConfigStore.List(ctx, taskID)
	if err != nil {
		return err
	}

	// TODO(yarolegovich): consider dispatching in parallel with max concurrent calls cap
	for _, config := range configs {
		if _, err := p.pushDelivery(ctx, &push.Delivery{Config: config, Event: event, Headers: http.Header{}}); err != nil {
			return err
		}
	}
	return nil
}
