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
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"sync/atomic"

	"github.com/google/uuid"
	"golang.org/x/mod/semver"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/internal/compat"
	"github.com/a2aproject/a2a-go/v2/internal/live"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
	"github.com/a2aproject/a2a-go/v2/log"
)

// InterceptedHandler implements [RequestHandler]. It can be used to attach call interceptors and initialize
// call context for every method of the wrapped handler.
type InterceptedHandler struct {
	// Handler is responsible for the actual processing of every call.
	Handler RequestHandler
	// Interceptors is a list of call interceptors which will be applied before and after each call.
	Interceptors []CallInterceptor
	// Logger is the logger which will be accessible from request scope context using log package
	// methods. Defaults to slog.Default() if not set.
	Logger *slog.Logger

	plugins []Plugin
}

var _ RequestHandler = (*InterceptedHandler)(nil)

// GetTask implements RequestHandler.
func (h *InterceptedHandler) GetTask(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	ctx, callCtx := attachMethodCallContext(ctx, "GetTask", req.Tenant)
	ctx = h.withLoggerContext(ctx, slog.String("task_id", string(req.ID)))
	return doCall(ctx, callCtx, h, req, h.Handler.GetTask)
}

// ListTasks implements RequestHandler.
func (h *InterceptedHandler) ListTasks(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	ctx, callCtx := attachMethodCallContext(ctx, "ListTasks", req.Tenant)
	ctx = h.withLoggerContext(ctx)
	return doCall(ctx, callCtx, h, req, h.Handler.ListTasks)
}

// CancelTask implements RequestHandler.
func (h *InterceptedHandler) CancelTask(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	ctx, callCtx := attachMethodCallContext(ctx, "CancelTask", req.Tenant)
	ctx = h.withLoggerContext(ctx, slog.String("task_id", string(req.ID)))
	return doCall(ctx, callCtx, h, req, h.Handler.CancelTask)
}

// SendMessage implements RequestHandler.
func (h *InterceptedHandler) SendMessage(ctx context.Context, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	ctx, callCtx := attachMethodCallContext(ctx, "SendMessage", req.Tenant)
	ctx = h.withSendRequestLoggerContext(ctx, req)
	return doCall(ctx, callCtx, h, req, h.Handler.SendMessage)
}

// SendStreamingMessage implements RequestHandler.
func (h *InterceptedHandler) SendStreamingMessage(ctx context.Context, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		ctx, callCtx := attachMethodCallContext(ctx, "SendStreamingMessage", req.Tenant)
		if err := checkProtocolVersion(callCtx); err != nil {
			yield(nil, err)
			return
		}
		ctx = h.withSendRequestLoggerContext(ctx, req)
		streamCall(ctx, callCtx, h, req, h.Handler.SendStreamingMessage, yield)
	}
}

func (h *InterceptedHandler) withSendRequestLoggerContext(ctx context.Context, req *a2a.SendMessageRequest) context.Context {
	if req == nil {
		return h.withLoggerContext(ctx)
	}
	if msg := req.Message; msg != nil {
		return h.withLoggerContext(
			ctx,
			slog.String("message_id", msg.ID),
			slog.String("task_id", string(msg.TaskID)),
			slog.String("context_id", msg.ContextID),
		)
	}
	if len(req.ArtifactUpdates) > 0 && req.ArtifactUpdates[0] != nil {
		u := req.ArtifactUpdates[0]
		return h.withLoggerContext(
			ctx,
			slog.String("task_id", string(u.TaskID)),
			slog.String("context_id", u.ContextID),
		)
	}
	return h.withLoggerContext(ctx)
}

// SubscribeToTask implements RequestHandler.
func (h *InterceptedHandler) SubscribeToTask(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		ctx, callCtx := attachMethodCallContext(ctx, "SubscribeToTask", req.Tenant)
		if err := checkProtocolVersion(callCtx); err != nil {
			yield(nil, err)
			return
		}
		ctx = h.withLoggerContext(ctx, slog.String("task_id", string(req.ID)))
		streamCall(ctx, callCtx, h, req, h.Handler.SubscribeToTask, yield)
	}
}

// SendLiveMessage implements RequestHandler. The first request is intercepted as a streaming call: plugins and
// interceptors run before it and after every output event. Every later request runs [CallInterceptor.Before]
// with the context from the opening call, and a rejection is sent to the client as an [a2a.StreamError].
func (h *InterceptedHandler) SendLiveMessage(ctx context.Context, input iter.Seq2[*a2a.StreamRequest, error]) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		ctx, callCtx := attachMethodCallContext(ctx, "SendLiveMessage", "")
		if err := checkProtocolVersion(callCtx); err != nil {
			yield(nil, err)
			return
		}

		next, stop := iter.Pull2(input)
		var started atomic.Bool
		defer func() {
			if !started.Load() {
				stop()
			}
		}()

		firstReq, firstErr, ok := next()
		if !ok {
			return
		}
		if firstErr == nil && firstReq == nil {
			firstErr = fmt.Errorf("stream request is required: %w", a2a.ErrInvalidParams)
		}
		if firstErr != nil {
			yield(nil, firstErr)
			return
		}
		if firstReq.Tenant != "" {
			ctx, callCtx = attachMethodCallContext(ctx, "SendLiveMessage", firstReq.Tenant)
		}
		if msg := firstReq.Request; msg != nil && msg.Message != nil {
			ctx = h.withLoggerContext(
				ctx,
				slog.String("message_id", msg.Message.ID),
				slog.String("task_id", string(msg.Message.TaskID)),
				slog.String("context_id", msg.Message.ContextID),
			)
		} else if firstReq.Subscribe != nil {
			ctx = h.withLoggerContext(ctx, slog.String("task_id", string(firstReq.Subscribe.ID)))
		} else {
			ctx = h.withLoggerContext(ctx)
		}
		streamCtx, cancelStream := context.WithCancel(ctx)
		defer cancelStream()
		streamCall(streamCtx, callCtx, h, firstReq, func(ctx context.Context, first *a2a.StreamRequest) iter.Seq2[a2a.Event, error] {
			// Snapshot callCtx so concurrent After interceptors mutating callCtx.User on the main goroutine
			// cannot race with follow-up interception or execution reads; activated extensions are synced back.
			handlerCallCtx := callCtx.clone()
			ctx = context.WithValue(ctx, callContextKeyType{}, handlerCallCtx)
			return h.Handler.SendLiveMessage(ctx, func(yield func(*a2a.StreamRequest, error) bool) {
				started.Store(true)
				defer stop()
				if !yield(first, nil) {
					return
				}
				for {
					if ctx.Err() != nil || streamCtx.Err() != nil {
						return
					}
					req, err, ok := next()
					if !ok || ctx.Err() != nil || streamCtx.Err() != nil {
						return
					}
					if err == nil && req != nil {
						if req, err = h.interceptRequest(ctx, handlerCallCtx, callCtx, req); req == nil && err == nil {
							continue
						}
					}
					if !yield(req, err) {
						return
					}
				}
			})
		}, yield)
	}
}

// interceptRequest runs [CallInterceptor.Before] on a stream request using a copy of handlerCallCtx,
// propagating any activated extensions back while the stream is still open. It returns (req, nil)
// to forward the request, (nil, err) to reject it with a *live.Rejection, or (nil, nil) to drop it
// when an interceptor short-circuits with a non-[a2a.StreamError] result.
func (h *InterceptedHandler) interceptRequest(ctx context.Context, handlerCallCtx, outerCallCtx *CallContext, req *a2a.StreamRequest) (*a2a.StreamRequest, error) {
	if len(h.Interceptors) == 0 {
		return req, nil
	}
	reqCallCtx := handlerCallCtx.clone()
	ctx = context.WithValue(ctx, callContextKeyType{}, reqCallCtx)
	defer func() {
		if ctx.Err() != nil {
			return
		}
		for _, uri := range reqCallCtx.Extensions().ActivatedURIs() {
			ext := &a2a.AgentExtension{URI: uri}
			handlerCallCtx.Extensions().Activate(ext)
			outerCallCtx.Extensions().Activate(ext)
		}
	}()
	r := Request{Payload: req}
	for _, interceptor := range h.Interceptors {
		localCtx, result, err := interceptor.Before(ctx, reqCallCtx, &r)
		if localCtx != nil {
			ctx = localCtx
		}
		if err != nil {
			return nil, &live.Rejection{Event: a2a.NewStreamError("", referenceID(req), err)}
		}
		if result != nil {
			if rejection, ok := result.(*a2a.StreamError); ok {
				return nil, &live.Rejection{Event: rejection}
			}
			return nil, nil
		}
	}
	accepted, err := utils.CastPayload[*a2a.StreamRequest](r.Payload)
	if err != nil {
		return nil, &live.Rejection{Event: a2a.NewStreamError("", referenceID(req), err)}
	}
	return accepted, nil
}

// GetTaskPushConfig implements RequestHandler.
func (h *InterceptedHandler) GetTaskPushConfig(ctx context.Context, req *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error) {
	ctx, callCtx := attachMethodCallContext(ctx, "GetTaskPushConfig", req.Tenant)
	ctx = h.withLoggerContext(ctx, slog.String("task_id", string(req.TaskID)))
	return doCall(ctx, callCtx, h, req, h.Handler.GetTaskPushConfig)
}

// ListTaskPushConfigs implements RequestHandler.
func (h *InterceptedHandler) ListTaskPushConfigs(ctx context.Context, req *a2a.ListTaskPushConfigRequest) (*a2a.ListTaskPushConfigResponse, error) {
	ctx, callCtx := attachMethodCallContext(ctx, "ListTaskPushConfigs", req.Tenant)
	ctx = h.withLoggerContext(ctx, slog.String("task_id", string(req.TaskID)))
	return doCall(ctx, callCtx, h, req, h.Handler.ListTaskPushConfigs)
}

// CreateTaskPushConfig implements RequestHandler.
func (h *InterceptedHandler) CreateTaskPushConfig(ctx context.Context, req *a2a.PushConfig) (*a2a.PushConfig, error) {
	ctx, callCtx := attachMethodCallContext(ctx, "CreateTaskPushConfig", req.Tenant)
	ctx = h.withLoggerContext(ctx, slog.String("task_id", string(req.TaskID)))
	return doCall(ctx, callCtx, h, req, h.Handler.CreateTaskPushConfig)
}

// DeleteTaskPushConfig implements RequestHandler.
func (h *InterceptedHandler) DeleteTaskPushConfig(ctx context.Context, req *a2a.DeleteTaskPushConfigRequest) error {
	ctx, callCtx := attachMethodCallContext(ctx, "DeleteTaskPushConfig", req.Tenant)
	ctx = h.withLoggerContext(ctx, slog.String("task_id", string(req.TaskID)))
	_, err := doCall(ctx, callCtx, h, req, func(ctx context.Context, req *a2a.DeleteTaskPushConfigRequest) (struct{}, error) {
		return struct{}{}, h.Handler.DeleteTaskPushConfig(ctx, req)
	})
	return err
}

// GetExtendedAgentCard implements RequestHandler.
func (h *InterceptedHandler) GetExtendedAgentCard(ctx context.Context, req *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
	ctx, callCtx := attachMethodCallContext(ctx, "GetExtendedAgentCard", req.Tenant)
	ctx = h.withLoggerContext(ctx)
	return doCall(ctx, callCtx, h, req, h.Handler.GetExtendedAgentCard)
}

func wrapCall(h *InterceptedHandler, next CallHandler) CallHandler {
	return adaptToClientVersion(wrapWithPlugins(interceptCalls(h, next), h.plugins, Plugin.WrapCall))
}

func adaptToClientVersion(next CallHandler) CallHandler {
	return func(ctx context.Context, callCtx *CallContext, req Request) iter.Seq2[any, error] {
		return func(yield func(any, error) bool) {
			for payload, err := range next(ctx, callCtx, req) {
				if err == nil {
					var ok bool
					if payload, ok = compat.ToVersion(payload, callCtx.ClientProtocolVersion()); !ok {
						continue
					}
				}
				if !yield(payload, err) {
					return
				}
			}
		}
	}
}

func interceptCalls(h *InterceptedHandler, next CallHandler) CallHandler {
	return func(ctx context.Context, callCtx *CallContext, req Request) iter.Seq2[any, error] {
		return func(yield func(any, error) bool) {
			ctx, req := ctx, req
			for i, interceptor := range h.Interceptors {
				localCtx, result, err := interceptor.Before(ctx, callCtx, &req)
				if localCtx != nil {
					ctx = localCtx
				}
				if err != nil || result != nil {
					yield(interceptAfter(ctx, h.Interceptors[:i+1], callCtx, result, err))
					return
				}
			}
			for payload, err := range next(ctx, callCtx, req) {
				if !yield(interceptAfter(ctx, h.Interceptors, callCtx, payload, err)) {
					return
				}
			}
		}
	}
}

func interceptAfter(ctx context.Context, interceptors []CallInterceptor, callCtx *CallContext, payload any, responseErr error) (any, error) {
	response := &Response{Payload: payload, Err: responseErr}
	for _, interceptor := range slices.Backward(interceptors) {
		if err := interceptor.After(ctx, callCtx, response); err != nil {
			return nil, err
		}
	}
	return response.Payload, response.Err
}

func unaryHandler[Req, Resp any](handlerCall func(context.Context, Req) (Resp, error)) CallHandler {
	return func(ctx context.Context, _ *CallContext, req Request) iter.Seq2[any, error] {
		return func(yield func(any, error) bool) {
			typed, err := utils.CastPayload[Req](req.Payload)
			if err != nil {
				yield(nil, err)
				return
			}
			yield(handlerCall(ctx, typed))
		}
	}
}

func streamHandler[Req any](handlerCall func(context.Context, Req) iter.Seq2[a2a.Event, error]) CallHandler {
	return func(ctx context.Context, _ *CallContext, req Request) iter.Seq2[any, error] {
		return func(yield func(any, error) bool) {
			typed, err := utils.CastPayload[Req](req.Payload)
			if err != nil {
				yield(nil, err)
				return
			}
			for event, err := range handlerCall(ctx, typed) {
				if !yield(event, err) {
					return
				}
			}
		}
	}
}

// withLoggerContext is a private utility function which attaches an slog.Logger with a2a-specific attributes
// to the provided context.
func (h *InterceptedHandler) withLoggerContext(ctx context.Context, attrs ...any) context.Context {
	logger := h.Logger
	if logger == nil {
		logger = log.LoggerFrom(ctx)
	}
	requestID := uuid.NewString()
	withAttrs := logger.WithGroup("a2a").With(attrs...).With(slog.String("request_id", requestID))
	return log.AttachLogger(ctx, withAttrs)
}

// attachMethodCallContext is a private utility function which modifies CallContext.method if a CallContext
// was passed by a transport implementation or initializes a new CallContext with the provided method.
func attachMethodCallContext(ctx context.Context, method string, tenant string) (context.Context, *CallContext) {
	// AttachTenant needed for a2aclient package, which is not aware of CallContext.
	if tenant != "" {
		ctx = a2a.AttachTenant(ctx, tenant)
	}

	callCtx, ok := CallContextFrom(ctx)
	if !ok {
		ctx, callCtx = NewCallContext(ctx, nil)
	}

	callCtx.method = method
	if tenant != "" {
		callCtx.tenant = tenant
	}
	return ctx, callCtx
}

func doCall[Req any, Resp any](
	ctx context.Context, callCtx *CallContext, h *InterceptedHandler, req Req,
	handlerCall func(context.Context, Req) (Resp, error),
) (Resp, error) {
	var zero Resp
	if err := checkProtocolVersion(callCtx); err != nil {
		return zero, err
	}
	for payload, err := range wrapCall(h, unaryHandler(handlerCall))(ctx, callCtx, Request{Payload: req}) {
		return utils.CastResult[Resp](payload, err)
	}
	return zero, fmt.Errorf("%s produced no result", callCtx.Method())
}

func streamCall[Req any](
	ctx context.Context, callCtx *CallContext, h *InterceptedHandler, req Req,
	handlerCall func(context.Context, Req) iter.Seq2[a2a.Event, error], yield func(a2a.Event, error) bool,
) {
	for payload, err := range wrapCall(h, streamHandler(handlerCall))(ctx, callCtx, Request{Payload: req}) {
		event, err := utils.CastResult[a2a.Event](payload, err)
		if err != nil {
			yield(nil, err)
			return
		}
		if !yield(event, nil) {
			return
		}
	}
}

// checkProtocolVersion checks if the client's protocol version is compatible with the server's.
// Unset or empty A2A-Version values are treated as "0.3". Only Major.Minor are compared: the major
// versions must match and the client's minor version must not be newer than the served one.
// Minor versions of 0.x are not compatible with each other and must match.
func checkProtocolVersion(callCtx *CallContext) error {
	if callCtx.ProtocolVersion == "" {
		return nil
	}
	if versions, _ := callCtx.ServiceParams().Get(a2a.SvcParamVersion); len(versions) > 1 {
		return fmt.Errorf("%w: %d protocol versions specified", a2a.ErrInvalidRequest, len(versions))
	}
	clientVersion := callCtx.ClientProtocolVersion()
	client, served := compat.MajorMinor(clientVersion), compat.MajorMinor(callCtx.ProtocolVersion)
	compatibleV0 := semver.Major(served) == "v0" && client == served
	compatibleV1Plus := semver.Major(served) != "v0" && semver.Major(client) == semver.Major(served) && semver.Compare(client, served) <= 0
	if client == "" || !(compatibleV0 || compatibleV1Plus) {
		return fmt.Errorf("%w: requested %q, served %q", a2a.ErrVersionNotSupported, clientVersion, callCtx.ProtocolVersion)
	}
	return nil
}
