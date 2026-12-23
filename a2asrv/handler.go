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
	"log/slog"
	"slices"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/limiter"
	"github.com/a2aproject/a2a-go/v2/a2asrv/push"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/compat"
	"github.com/a2aproject/a2a-go/v2/internal/taskexec"
	"github.com/a2aproject/a2a-go/v2/log"
)

// ErrAgentInactivityTimeout is the cancellation cause set on an agent's
// execution context when no events are written to the event pipe for the
// duration configured via [WithAgentInactivityTimeout]. Callers can detect
// this condition with errors.Is.
var ErrAgentInactivityTimeout = taskexec.ErrAgentInactivityTimeout

const defaultLongPollTimeout = 30 * time.Second

var defaultMaterializer = taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate)

// RequestHandler defines a transport-agnostic interface for handling incoming A2A requests.
type RequestHandler interface {
	// GetTask handles the 'GetTask' protocol method.
	GetTask(context.Context, *a2a.GetTaskRequest) (*a2a.Task, error)

	// ListTasks handles the 'ListTasks' protocol method.
	ListTasks(context.Context, *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error)

	// CancelTask handles the 'CancelTask' protocol method.
	CancelTask(context.Context, *a2a.CancelTaskRequest) (*a2a.Task, error)

	// SendMessage handles the 'SendMessage' protocol method (non-streaming).
	SendMessage(context.Context, *a2a.SendMessageRequest) (a2a.SendMessageResult, error)

	// SubscribeToTask handles the `SubscribeToTask` protocol method.
	SubscribeToTask(context.Context, *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error]

	// SendStreamingMessage handles the 'SendStreamingMessage' protocol method (streaming).
	SendStreamingMessage(context.Context, *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error]

	// SendLiveMessage handles the 'SendLiveMessage' protocol method. The first input request opens the stream
	// and binds it to a task. Output events can contain [a2a.StreamError] rejections of single requests.
	// The end of the input ends only request intake: events are delivered until the task reaches a terminal state.
	// A returned error ends the stream. The input iterator must stop when the context is done.
	SendLiveMessage(context.Context, iter.Seq2[*a2a.StreamRequest, error]) iter.Seq2[a2a.Event, error]

	// GetTaskPushConfig handles the `GetTaskPushNotificationConfig` protocol method.
	GetTaskPushConfig(context.Context, *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error)

	// ListTaskPushConfigs handles the `ListTaskPushNotificationConfigs` protocol method.
	ListTaskPushConfigs(context.Context, *a2a.ListTaskPushConfigRequest) (*a2a.ListTaskPushConfigResponse, error)

	// CreateTaskPushConfig handles the `CreateTaskPushNotificationConfig` protocol method.
	CreateTaskPushConfig(context.Context, *a2a.PushConfig) (*a2a.PushConfig, error)

	// DeleteTaskPushConfig handles the `DeleteTaskPushNotificationConfig` protocol method.
	DeleteTaskPushConfig(context.Context, *a2a.DeleteTaskPushConfigRequest) error

	// GetExtendedAgentCard handles the `GetExtendedAgentCard` protocol method.
	GetExtendedAgentCard(context.Context, *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error)
}

// Implements a2asrv.RequestHandler.
type defaultRequestHandler struct {
	agentExecutor AgentExecutor
	execManager   taskexec.Manager
	panicHandler  taskexec.PanicHandlerFn

	pushSender        push.Sender
	queueManager      eventqueue.Manager
	concurrencyConfig limiter.ConcurrencyConfig

	pushConfigStore        push.ConfigStore
	taskStore              taskstore.Store
	materializer           taskstore.UpdateMaterializer
	workQueue              workqueue.Queue
	ctxCodec               ContextCodec
	reqContextInterceptors []ExecutorContextInterceptor

	agentInactivityTimeout time.Duration
	longPollTimeout        time.Duration
	liveInput              bool
	userArtifacts          *UserArtifactsConfig

	authenticatedCardProducer ExtendedAgentCardProducer
}

var _ RequestHandler = (*defaultRequestHandler)(nil)

// RequestHandlerOption can be used to customize the default [RequestHandler] implementation behavior.
type RequestHandlerOption func(*InterceptedHandler, *defaultRequestHandler)

// WithCapabilityChecks sets the provided capabilities for the request handler.
//
// Deprecated: Use [WithCallInterceptors] with [NewAgentCardEnforcer] instead.
func WithCapabilityChecks(capabilities *a2a.AgentCapabilities) RequestHandlerOption {
	if capabilities == nil {
		return func(ih *InterceptedHandler, h *defaultRequestHandler) {}
	}
	interceptor, err := NewAgentCardEnforcer(&a2a.AgentCard{Capabilities: *capabilities})
	if err != nil {
		panic(fmt.Errorf("failed to create agent card enforcer: %w", err))
	}
	return WithCallInterceptors(interceptor)
}

// WithLogger sets a custom logger. Request scoped parameters will be attached to this logger
// on method invocations. Any injected dependency will be able to access the logger using
// [github.com/a2aproject/a2a-go/v2/log] package-level functions.
// If not provided, defaults to slog.Default().
func WithLogger(logger *slog.Logger) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		ih.Logger = logger
	}
}

// WithEventQueueManager overrides eventqueue.Manager with custom implementation
func WithEventQueueManager(manager eventqueue.Manager) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		h.queueManager = manager
	}
}

// WithExecutionPanicHandler allows to set a custom handler for panics occurred during execution.
func WithExecutionPanicHandler(handler func(r any) error) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		h.panicHandler = handler
	}
}

// WithAgentInactivityTimeout configures the maximum time the server will wait
// for the next event from an agent's producer before terminating its execution.
// The timer is reset whenever the agent writes an event to the event pipe.
// When the timeout fires the producer and consumer contexts are canceled with
// [ErrAgentInactivityTimeout] as the cause, and the task is finalized via the
// existing failure path.
//
// A value of 0 (default) or negative disables the inactivity watcher and
// preserves prior behavior. The timeout applies in both single-process and
// cluster modes.
func WithAgentInactivityTimeout(d time.Duration) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		h.agentInactivityTimeout = d
	}
}

// WithLongPollTimeout sets the maximum time GetTask holds a request with CurrentGeneration set
// while waiting for the task generation to advance. Defaults to 30 seconds. Keep it below the request timeouts
// of proxies and load balancers in front of the server. A value of 0 or negative disables long-polling.
func WithLongPollTimeout(d time.Duration) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		h.longPollTimeout = d
	}
}

// WithConcurrencyConfig allows to set limits on the number of concurrent executions.
func WithConcurrencyConfig(config limiter.ConcurrencyConfig) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		h.concurrencyConfig = config
	}
}

// WithPushNotifications adds support for push notifications. If dependencies are not provided
// push-related methods will be returning a2a.ErrPushNotificationNotSupported,
func WithPushNotifications(store push.ConfigStore, sender push.Sender) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		h.pushConfigStore = store
		h.pushSender = sender
	}
}

// UserArtifactsConfig configures support for client-written artifacts in [a2a.SendMessageRequest.ArtifactUpdates].
type UserArtifactsConfig struct {
	// DisallowCollaboration rejects updates to an existing artifact whose creator role differs from the sender's.
	DisallowCollaboration bool
}

// WithUserArtifacts declares that the [AgentExecutor] handles client-written artifacts in
// [ExecutorContext.ArtifactUpdates] and [ExecutorContext.StoredTask] (including requests where
// [ExecutorContext.Message] is nil). Without this option, requests containing
// [a2a.SendMessageRequest.ArtifactUpdates] are rejected with [a2a.ErrUnsupportedOperation].
// Custom [taskstore.Store] implementations should also implement [taskstore.BatchUpdater] so
// requests carrying multiple mutations are persisted atomically.
func WithUserArtifacts(config *UserArtifactsConfig) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		if config == nil {
			h.userArtifacts = &UserArtifactsConfig{}
			return
		}
		cp := *config
		h.userArtifacts = &cp
	}
}

// WithTaskStore overrides TaskStore with a custom implementation. If not provided,
// default to an in-memory implementation.
func WithTaskStore(store taskstore.Store) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		h.taskStore = store
	}
}

// WithUpdateMaterializer overrides the [taskstore.UpdateMaterializer] which computes the task state passed to [taskstore.Store.Update]
// during agent execution. By default the full task state is kept in memory while an agent is running.
// Custom implementations allow stores which derive the task state from [taskstore.UpdateRequest.Event]
// to avoid the cost of materialization.
func WithUpdateMaterializer(m taskstore.UpdateMaterializer) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		h.materializer = m
	}
}

// ContextCodec is used for propagating context values through [workqueue.Queue].
type ContextCodec = taskexec.ContextCodec

// ClusterConfig groups the necessary dependencies for A2A cluster mode operation.
type ClusterConfig struct {
	QueueManager eventqueue.Manager
	WorkQueue    workqueue.Queue
	TaskStore    taskstore.Store
	ContextCodec ContextCodec
}

// WithClusterMode is an experimental feature where work queue is used to distribute tasks across multiple instances.
// Rolling upgrades from earlier SDK versions need A2AGODEBUG=nomessageupdateevent=1 (see [taskstore.UpdateRequest.Event]).
func WithClusterMode(config ClusterConfig) RequestHandlerOption {
	return func(ih *InterceptedHandler, h *defaultRequestHandler) {
		h.workQueue = config.WorkQueue
		h.taskStore = config.TaskStore
		h.queueManager = config.QueueManager
		h.ctxCodec = config.ContextCodec
	}
}

// NewHandler creates a new request handler.
func NewHandler(executor AgentExecutor, options ...RequestHandlerOption) RequestHandler {
	h := &defaultRequestHandler{agentExecutor: executor, longPollTimeout: defaultLongPollTimeout}
	ih := &InterceptedHandler{Handler: h, Logger: slog.Default()}

	for _, option := range options {
		option(ih, h)
	}
	for _, interceptor := range ih.Interceptors {
		if enforcer, ok := interceptor.(*agentCardEnforcer); ok {
			if enforcer.capabilities.PushNotifications && (h.pushConfigStore == nil || h.pushSender == nil) {
				panic("push notifications are enforced and supported but push config store or sender are not configured")
			}
			if enforcer.capabilities.UserArtifacts && h.userArtifacts == nil {
				panic("user artifacts are enforced and supported but WithUserArtifacts is not configured")
			}
		}
	}

	materializer := h.materializer
	if materializer == nil {
		materializer = defaultMaterializer
	}

	if h.workQueue == nil && h.taskStore == nil {
		h.taskStore = taskstore.NewInMemory(&taskstore.InMemoryStoreConfig{
			Authenticator: NewTaskStoreAuthenticator(),
		})
	}
	if h.taskStore != nil {
		h.taskStore = wrapWithPlugins(h.taskStore, ih.plugins, Plugin.WrapTaskStore)
	}

	pushDelivery := push.NewDeliveryHandler(h.pushSender)
	if pushDelivery != nil {
		pushDelivery = adaptToPushVersion(wrapWithPlugins(pushDelivery, ih.plugins, Plugin.WrapPushDelivery))
	}

	var userArtifacts UserArtifactsConfig
	if h.userArtifacts != nil {
		userArtifacts = *h.userArtifacts
		if h.taskStore != nil {
			if _, ok := h.taskStore.(taskstore.BatchUpdater); !ok {
				ih.Logger.Warn("task store does not implement taskstore.BatchUpdater; multi-mutation user artifact requests will not be atomic")
			}
		}
	}
	agent, cleaners := wrapExecutor(h.agentExecutor, ih.plugins)
	execFactory := &factory{
		agent:           agent,
		cleaners:        cleaners,
		taskStore:       h.taskStore,
		pushDelivery:    pushDelivery,
		pushConfigStore: h.pushConfigStore,
		interceptors:    h.reqContextInterceptors,
		materializer:    materializer,
		userArtifacts:   userArtifacts,
		// TODO(yarolegovich): there should be a flag to specify whether workqueue implementation supports
		// retries or not to be able to opt-out of extra GetTask RPC
		taskRetrySupported: h.workQueue != nil,
	}
	if h.workQueue != nil {
		if h.taskStore == nil || h.queueManager == nil {
			panic("TaskStore and QueueManager must be provided for cluster mode")
		}
		if h.liveInput {
			if cg, ok := h.workQueue.(workqueue.CapabilitiesGetter); !ok || !cg.GetCapabilities().LiveInput {
				ih.Logger.Warn("live input is off, because the work queue doesn't support it")
				h.liveInput = false
			}
		}
		h.execManager = taskexec.NewDistributedManager(taskexec.DistributedManagerConfig{
			WorkQueue:                     h.workQueue,
			TaskStore:                     h.taskStore,
			QueueManager:                  h.queueManager,
			ConcurrencyConfig:             h.concurrencyConfig,
			Factory:                       execFactory,
			ContextCodec:                  &callCtxCodec{AttrCodec: h.ctxCodec},
			PanicHandler:                  h.panicHandler,
			AgentInactivityTimeout:        h.agentInactivityTimeout,
			LiveInput:                     h.liveInput,
			DisallowArtifactCollaboration: userArtifacts.DisallowCollaboration,
		})
	} else {
		if h.queueManager == nil {
			h.queueManager = eventqueue.NewInMemoryManager()
		}
		h.execManager = taskexec.NewLocalManager(taskexec.LocalManagerConfig{
			QueueManager:           h.queueManager,
			ConcurrencyConfig:      h.concurrencyConfig,
			Factory:                execFactory,
			TaskStore:              h.taskStore,
			PanicHandler:           h.panicHandler,
			AgentInactivityTimeout: h.agentInactivityTimeout,
			LiveInput:              h.liveInput,
		})
	}

	return ih
}

// GetTask implements RequestHandler.
func (h *defaultRequestHandler) GetTask(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	taskID := req.ID
	if taskID == "" {
		return nil, fmt.Errorf("missing TaskID: %w", a2a.ErrInvalidParams)
	}

	view := taskViewFor(ctx, req.View)
	storedTask, err := taskstore.GetView(ctx, h.taskStore, taskID, view)
	if err != nil {
		return nil, fmt.Errorf("failed to get task: %w", err)
	}

	if cur := req.CurrentGeneration; h.longPollTimeout > 0 && cur != nil && callerSupports11(ctx) && storedTask.Task.Generation <= *cur && !storedTask.Task.Status.State.Terminal() {
		h.waitForGeneration(ctx, taskID, *cur)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if storedTask, err = h.taskStore.Get(ctx, taskID); err != nil {
			return nil, fmt.Errorf("failed to load task after long-poll: %w", err)
		}
	}

	return applyTaskView(trimTaskHistory(storedTask.Task, req.HistoryLength), view), nil
}

func (h *defaultRequestHandler) waitForGeneration(ctx context.Context, taskID a2a.TaskID, after a2a.TaskGeneration) {
	ctx, cancel := context.WithTimeout(ctx, h.longPollTimeout)
	defer cancel()

	sub, err := h.execManager.SubscribeLive(ctx, &a2a.StreamRequest{Subscribe: &a2a.SubscribeToTaskRequest{ID: taskID}}, false)
	if err != nil {
		log.Debug(ctx, "long-poll subscribe failed", "error", err)
		return
	}
	for ev, err := range sub.Events(ctx) {
		if err != nil {
			log.Debug(ctx, "long-poll subscription cancelled", "error", err)
			return
		}
		if eventGeneration(ev) > after {
			return
		}
	}
}

func eventGeneration(event a2a.Event) a2a.TaskGeneration {
	switch v := event.(type) {
	case *a2a.Task:
		return v.Generation
	case *a2a.TaskStatusUpdateEvent:
		return v.Generation
	case *a2a.TaskArtifactUpdateEvent:
		return v.Generation
	case *a2a.TaskMessageUpdateEvent:
		return v.Generation
	}
	return 0
}

// ListTasks implements RequestHandler.
func (h *defaultRequestHandler) ListTasks(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	storeReq := *req
	storeReq.View = taskViewFor(ctx, req.View)
	hasView := storeReq.View == a2a.TaskViewFull || storeReq.View == a2a.TaskViewSummary
	if hasView {
		storeReq.IncludeArtifacts = storeReq.View == a2a.TaskViewFull
	}
	listResponse, err := h.taskStore.List(ctx, &storeReq)
	if err != nil {
		return nil, fmt.Errorf("failed to list tasks: %w", err)
	}
	for i, task := range listResponse.Tasks {
		if hasView {
			listResponse.Tasks[i] = applyTaskView(task, storeReq.View)
			continue
		}
		withoutTimeline := *task
		withoutTimeline.Timeline = nil
		listResponse.Tasks[i] = &withoutTimeline
	}
	return listResponse, nil
}

// CancelTask implements RequestHandler.
func (h *defaultRequestHandler) CancelTask(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	if req == nil || req.ID == "" {
		return nil, a2a.ErrInvalidParams
	}

	response, err := h.execManager.Cancel(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("failed to cancel: %w", err)
	}
	return response, nil
}

// SendMessage implements RequestHandler.
func (h *defaultRequestHandler) SendMessage(ctx context.Context, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	result, err := h.sendMessage(ctx, req)
	if err != nil {
		return nil, err
	}
	if task, ok := result.(*a2a.Task); ok && req.Config != nil {
		return applyTaskView(trimTaskHistory(task, req.Config.HistoryLength), taskViewFor(ctx, req.Config.TaskView)), nil
	}
	return result, nil
}

// SendStreamingMessage implements RequestHandler.
func (h *defaultRequestHandler) SendStreamingMessage(ctx context.Context, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		subscription, err := h.handleSendMessage(ctx, req, callerSupports11(ctx))
		if err != nil {
			yield(nil, err)
			return
		}

		for ev, err := range subscription.Events(ctx) {
			if task, ok := ev.(*a2a.Task); ok && req.Config != nil {
				ev = applyTaskView(trimTaskHistory(task, req.Config.HistoryLength), taskViewFor(ctx, req.Config.TaskView))
			}
			if !yield(ev, err) {
				return
			}
		}
	}
}

// SubscribeToTask implements RequestHandler.
func (h *defaultRequestHandler) SubscribeToTask(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if req == nil {
			yield(nil, a2a.ErrInvalidParams)
			return
		}

		var subscription taskexec.Subscription
		if callerSupports11(ctx) {
			var err error
			if subscription, err = h.subscribeLive(ctx, req); err != nil {
				yield(nil, err)
				return
			}
		} else {
			subReq := req
			if req.LastSeenGeneration != nil {
				cp := *req
				cp.LastSeenGeneration = nil
				subReq = &cp
			}
			var err error
			if subscription, err = h.execManager.Resubscribe(ctx, subReq); err != nil {
				storedTask, getErr := h.taskStore.Get(ctx, req.ID)
				if getErr != nil || storedTask == nil {
					yield(nil, fmt.Errorf("%w: %w", a2a.ErrTaskNotFound, err))
					return
				}
				if storedTask.Task.Status.State.Terminal() {
					yield(nil, fmt.Errorf("task in a terminal state %q: %w", storedTask.Task.Status.State, a2a.ErrUnsupportedOperation))
					return
				}
				yield(storedTask.Task, nil)
				return
			}
		}

		for ev, err := range subscription.Events(ctx) {
			if !yield(ev, err) {
				return
			}
		}
	}
}

// subscribeLive opens a subscription which reads events across executions. It fails for a terminal task,
// so that SubscribeToTask returns an error instead of a terminal snapshot.
func (h *defaultRequestHandler) subscribeLive(ctx context.Context, req *a2a.SubscribeToTaskRequest) (taskexec.Subscription, error) {
	storedTask, err := taskstore.GetView(ctx, h.taskStore, req.ID, a2a.TaskViewSummary)
	if err != nil {
		return nil, fmt.Errorf("failed to get task: %w", err)
	}
	if state := storedTask.Task.Status.State; state.Terminal() {
		return nil, fmt.Errorf("task in a terminal state %q: %w", state, a2a.ErrUnsupportedOperation)
	}
	return h.execManager.SubscribeLive(ctx, &a2a.StreamRequest{Subscribe: req}, false)
}

// SendLiveMessage implements RequestHandler.
func (h *defaultRequestHandler) SendLiveMessage(ctx context.Context, input iter.Seq2[*a2a.StreamRequest, error]) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if !callerSupports11(ctx) {
			yield(nil, fmt.Errorf("SendLiveMessage requires A2A 1.1 or later: %w", a2a.ErrVersionNotSupported))
			return
		}
		s := &liveSession{h: h, yield: yield, submitDone: make(chan *a2a.StreamError)}
		s.run(ctx, input)
	}
}

func (h *defaultRequestHandler) sendMessage(ctx context.Context, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	subscription, err := h.handleSendMessage(ctx, req, false)
	if err != nil {
		return nil, err
	}
	if req.Config == nil || !req.Config.ReturnImmediately {
		taskexec.SkipActiveSnapshot(subscription)
	}

	var view a2a.TaskView
	if req.Config != nil {
		view = req.Config.TaskView
	}
	var preludeArtifacts []*a2a.TaskArtifactUpdateEvent
	if req.Config != nil && req.Config.ReturnImmediately && taskexec.RequestTaskID(req) != "" {
		preludeArtifacts = req.ArtifactUpdates
	}
	var lastEvent a2a.Event
	for event, err := range subscription.Events(ctx) {
		if err != nil {
			return nil, err
		}

		if len(preludeArtifacts) > 0 {
			switch v := event.(type) {
			case *a2a.TaskMessageUpdateEvent:
				lastEvent = event
				continue
			case *a2a.TaskArtifactUpdateEvent:
				if i := slices.IndexFunc(preludeArtifacts, func(u *a2a.TaskArtifactUpdateEvent) bool {
					return taskexec.SameClientArtifactUpdate(v, u)
				}); i >= 0 {
					preludeArtifacts = preludeArtifacts[i+1:]
					lastEvent = event
					continue
				}
				preludeArtifacts = nil
			default:
				preludeArtifacts = nil
			}
		}

		if taskID, interrupt := shouldInterruptNonStreaming(req, event); interrupt {
			storedTask, err := taskstore.GetView(ctx, h.taskStore, taskID, view)
			if err != nil {
				return nil, fmt.Errorf("failed to load task on event processing interrupt: %w", err)
			}
			return storedTask.Task, nil
		}
		lastEvent = event
	}

	if res, ok := lastEvent.(a2a.SendMessageResult); ok {
		return res, nil
	}

	if lastEvent == nil {
		return nil, fmt.Errorf("execution finished without producing any events: %w", a2a.ErrInvalidAgentResponse)
	}

	task, err := taskstore.GetView(ctx, h.taskStore, lastEvent.TaskInfo().TaskID, view)
	if err != nil {
		return nil, fmt.Errorf("failed to load result after execution finished: %w", err)
	}

	return task.Task, nil
}

func validateSendMessageRequest(req *a2a.SendMessageRequest) error {
	if req == nil {
		return fmt.Errorf("SendMessageRequest is required: %w", a2a.ErrInvalidParams)
	}
	if req.Message == nil && len(req.ArtifactUpdates) == 0 {
		return fmt.Errorf("message is required: %w", a2a.ErrInvalidParams)
	}
	var taskID a2a.TaskID
	var contextID string
	if req.Message != nil {
		switch {
		case req.Message.ID == "":
			return fmt.Errorf("message ID is required: %w", a2a.ErrInvalidParams)
		case len(req.Message.Parts) == 0:
			return fmt.Errorf("message parts is required: %w", a2a.ErrInvalidParams)
		case req.Message.Role == "":
			return fmt.Errorf("message role is required: %w", a2a.ErrInvalidParams)
		}
		taskID = req.Message.TaskID
		contextID = req.Message.ContextID
	}
	if len(req.ArtifactUpdates) == 0 {
		return nil
	}
	if req.Message == nil {
		if req.ArtifactUpdates[0] == nil || req.ArtifactUpdates[0].TaskID == "" {
			return fmt.Errorf("message is required when creating a task: %w", a2a.ErrInvalidParams)
		}
		taskID = req.ArtifactUpdates[0].TaskID
	}
	for _, u := range req.ArtifactUpdates {
		if u == nil || u.Artifact == nil {
			return fmt.Errorf("artifact update is required: %w", a2a.ErrInvalidParams)
		}
		if u.Artifact.ID == "" {
			return fmt.Errorf("artifact ID is required: %w", a2a.ErrInvalidParams)
		}
		if len(u.Artifact.Parts) == 0 {
			return fmt.Errorf("artifact parts is required: %w", a2a.ErrInvalidParams)
		}
		for _, part := range u.Artifact.Parts {
			if part == nil {
				return fmt.Errorf("artifact part cannot be nil: %w", a2a.ErrInvalidParams)
			}
		}
		if u.TaskID != taskID {
			return fmt.Errorf("artifact update taskID %q does not match request taskID %q: %w", u.TaskID, taskID, a2a.ErrInvalidParams)
		}
		if u.ContextID != "" {
			if contextID == "" {
				contextID = u.ContextID
			} else if u.ContextID != contextID {
				return fmt.Errorf("artifact update contextID %q does not match request contextID %q: %w", u.ContextID, contextID, a2a.ErrInvalidParams)
			}
		}
	}
	return nil
}

func (h *defaultRequestHandler) handleSendMessage(ctx context.Context, req *a2a.SendMessageRequest, live bool) (taskexec.Subscription, error) {
	if req != nil && len(req.ArtifactUpdates) > 0 && h.userArtifacts == nil {
		return nil, a2a.ErrUnsupportedOperation
	}
	if err := validateSendMessageRequest(req); err != nil {
		return nil, err
	}
	if live {
		return h.execManager.SubscribeLive(ctx, &a2a.StreamRequest{Request: req}, false)
	}
	return h.execManager.Execute(ctx, req)
}

// GetTaskPushConfig implements RequestHandler.
func (h *defaultRequestHandler) GetTaskPushConfig(ctx context.Context, req *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error) {
	if err := checkPushNotificationConfigs(h); err != nil {
		return nil, err
	}
	// Authorize: only the task owner can read its push configs.
	if _, err := taskstore.GetView(ctx, h.taskStore, req.TaskID, a2a.TaskViewSummary); err != nil {
		return nil, fmt.Errorf("failed to get push config: %w", err)
	}
	config, err := h.pushConfigStore.Get(ctx, req.TaskID, req.ID)
	if errors.Is(err, push.ErrPushConfigNotFound) {
		return nil, fmt.Errorf("%w: %w", err, a2a.ErrTaskNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get push config: %w", err)
	}
	if config == nil {
		return nil, fmt.Errorf("%w: %w", push.ErrPushConfigNotFound, a2a.ErrTaskNotFound)
	}
	return config, nil
}

// ListTaskPushConfigs implements RequestHandler.
func (h *defaultRequestHandler) ListTaskPushConfigs(ctx context.Context, req *a2a.ListTaskPushConfigRequest) (*a2a.ListTaskPushConfigResponse, error) {
	if err := checkPushNotificationConfigs(h); err != nil {
		return nil, err
	}
	// Authorize: only the task owner can list its push configs.
	if _, err := taskstore.GetView(ctx, h.taskStore, req.TaskID, a2a.TaskViewSummary); err != nil {
		return nil, fmt.Errorf("failed to list push configs: %w", err)
	}
	configs, err := h.pushConfigStore.List(ctx, req.TaskID)
	if err != nil {
		return nil, fmt.Errorf("failed to list push configs: %w", err)
	}
	if configs == nil {
		return &a2a.ListTaskPushConfigResponse{Configs: []*a2a.PushConfig{}}, nil
	}
	return &a2a.ListTaskPushConfigResponse{Configs: configs}, nil
}

// CreateTaskPushConfig implements RequestHandler.
func (h *defaultRequestHandler) CreateTaskPushConfig(ctx context.Context, req *a2a.PushConfig) (*a2a.PushConfig, error) {
	if err := checkPushNotificationConfigs(h); err != nil {
		return nil, err
	}

	// Authorize: only the task owner can create push configs for it.
	if _, err := taskstore.GetView(ctx, h.taskStore, req.TaskID, a2a.TaskViewSummary); err != nil {
		return nil, fmt.Errorf("failed to create push config: %w", err)
	}

	saved, err := h.pushConfigStore.Save(ctx, req.TaskID, withCallerProtocolVersion(ctx, req))
	if err != nil {
		return nil, fmt.Errorf("failed to create push config: %w", err)
	}

	return saved, nil
}

func adaptToPushVersion(next push.DeliveryHandler) push.DeliveryHandler {
	return func(ctx context.Context, d *push.Delivery) (*push.DeliveryResult, error) {
		event, ok := compat.ToVersion(d.Event, d.Config.ProtocolVersion)
		if !ok {
			return &push.DeliveryResult{}, nil
		}
		converted := *d
		converted.Event = event
		return next(ctx, &converted)
	}
}

// withCallerProtocolVersion defaults ProtocolVersion to the caller's version. Only 1.1+ callers can set it.
func withCallerProtocolVersion(ctx context.Context, config *a2a.PushConfig) *a2a.PushConfig {
	callCtx, ok := CallContextFrom(ctx)
	if !ok {
		return config
	}
	if config.ProtocolVersion != "" && callerSupports11(ctx) {
		return config
	}
	res := *config
	res.ProtocolVersion = callCtx.ClientProtocolVersion()
	return &res
}

// callerSupports11 reports whether the caller requested A2A 1.1 or later. Calls without a CallContext are treated as 1.1+.
func callerSupports11(ctx context.Context) bool {
	callCtx, ok := CallContextFrom(ctx)
	return !ok || compat.Compare(callCtx.ClientProtocolVersion(), a2a.Version11) >= 0
}

// DeleteTaskPushConfig implements RequestHandler.
func (h *defaultRequestHandler) DeleteTaskPushConfig(ctx context.Context, req *a2a.DeleteTaskPushConfigRequest) error {
	if err := checkPushNotificationConfigs(h); err != nil {
		return err
	}
	// Authorize: only the task owner can delete its push configs.
	if _, err := taskstore.GetView(ctx, h.taskStore, req.TaskID, a2a.TaskViewSummary); err != nil {
		return fmt.Errorf("failed to delete push config: %w", err)
	}
	return h.pushConfigStore.Delete(ctx, req.TaskID, req.ID)
}

// GetExtendedAgentCard implements RequestHandler.
func (h *defaultRequestHandler) GetExtendedAgentCard(ctx context.Context, req *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
	if h.authenticatedCardProducer == nil {
		return nil, a2a.ErrExtendedCardNotConfigured
	}
	return h.authenticatedCardProducer.ExtendedCard(ctx, req)
}

func shouldInterruptNonStreaming(req *a2a.SendMessageRequest, event a2a.Event) (a2a.TaskID, bool) {
	// ReturnImmediately clients receive a result on the first task event produced by the agent
	if req.Config != nil && req.Config.ReturnImmediately {
		switch event.(type) {
		case *a2a.Message, *a2a.TaskMessageUpdateEvent:
			return "", false
		}
		taskInfo := event.TaskInfo()
		return taskInfo.TaskID, true
	}

	// Non-streaming clients need to be notified when the task is interrupted
	switch v := event.(type) {
	case *a2a.Task:
		return v.ID, v.Status.State == a2a.TaskStateAuthRequired || v.Status.State == a2a.TaskStateInputRequired
	case *a2a.TaskStatusUpdateEvent:
		return v.TaskID, v.Status.State == a2a.TaskStateAuthRequired || v.Status.State == a2a.TaskStateInputRequired
	}

	return "", false
}

func checkPushNotificationConfigs(h *defaultRequestHandler) error {
	if h.pushConfigStore == nil || h.pushSender == nil {
		return a2a.ErrPushNotificationNotSupported
	}
	return nil
}

func trimTaskHistory(task *a2a.Task, historyLength *int) *a2a.Task {
	if task == nil || historyLength == nil {
		return task
	}
	hl := *historyLength
	if hl >= len(task.History) {
		return task
	}
	trimmed := *task
	if hl <= 0 {
		trimmed.History = []*a2a.Message{}
	} else if hl < len(task.History) {
		trimmed.History = task.History[len(task.History)-hl:]
	}
	return &trimmed
}

// taskViewFor ignores the 1.1-only view for callers below 1.1.
func taskViewFor(ctx context.Context, view a2a.TaskView) a2a.TaskView {
	if !callerSupports11(ctx) {
		return a2a.TaskViewUnspecified
	}
	return view
}

func applyTaskView(task *a2a.Task, view a2a.TaskView) *a2a.Task {
	if task == nil || view != a2a.TaskViewSummary {
		return task
	}
	summary := *task
	summary.Artifacts, summary.History, summary.Timeline = nil, nil, nil
	return &summary
}
