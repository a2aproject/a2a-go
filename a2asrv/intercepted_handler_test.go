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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/internal/live"
)

type mockHandler struct {
	lastCallContext        *CallContext
	resultErr              error
	GetTaskFn              func(context.Context, *a2a.GetTaskRequest) (*a2a.Task, error)
	ListTasksFn            func(context.Context, *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error)
	SendMessageFn          func(context.Context, *a2a.SendMessageRequest) (a2a.SendMessageResult, error)
	SendStreamingMessageFn func(context.Context, *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error]
	SendLiveMessageFn      func(context.Context, iter.Seq2[*a2a.StreamRequest, error]) iter.Seq2[a2a.Event, error]
}

var _ RequestHandler = (*mockHandler)(nil)

func (h *mockHandler) GetTask(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	h.lastCallContext, _ = CallContextFrom(ctx)
	if h.GetTaskFn != nil {
		return h.GetTaskFn(ctx, req)
	}
	if h.resultErr != nil {
		return nil, h.resultErr
	}
	return &a2a.Task{}, nil
}

func (h *mockHandler) ListTasks(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	h.lastCallContext, _ = CallContextFrom(ctx)
	if h.ListTasksFn != nil {
		return h.ListTasksFn(ctx, req)
	}
	if h.resultErr != nil {
		return nil, h.resultErr
	}
	return &a2a.ListTasksResponse{}, nil
}

func (h *mockHandler) CancelTask(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	h.lastCallContext, _ = CallContextFrom(ctx)
	if h.resultErr != nil {
		return nil, h.resultErr
	}
	return &a2a.Task{}, nil
}

func (h *mockHandler) SendMessage(ctx context.Context, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	h.lastCallContext, _ = CallContextFrom(ctx)
	if h.SendMessageFn != nil {
		return h.SendMessageFn(ctx, req)
	}
	if h.resultErr != nil {
		return nil, h.resultErr
	}
	return &a2a.Task{}, nil
}

func (h *mockHandler) SendLiveMessage(ctx context.Context, input iter.Seq2[*a2a.StreamRequest, error]) iter.Seq2[a2a.Event, error] {
	if h.SendLiveMessageFn != nil {
		return h.SendLiveMessageFn(ctx, input)
	}
	return func(yield func(a2a.Event, error) bool) {
		h.lastCallContext, _ = CallContextFrom(ctx)
		yield(nil, h.resultErr)
	}
}

func (h *mockHandler) SendStreamingMessage(ctx context.Context, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	if h.SendStreamingMessageFn != nil {
		return h.SendStreamingMessageFn(ctx, req)
	}
	return func(yield func(a2a.Event, error) bool) {
		h.lastCallContext, _ = CallContextFrom(ctx)
		if h.resultErr != nil {
			yield(nil, h.resultErr)
			return
		}
		yield(&a2a.Task{}, nil)
	}
}

func (h *mockHandler) SubscribeToTask(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		h.lastCallContext, _ = CallContextFrom(ctx)
		if h.resultErr != nil {
			yield(nil, h.resultErr)
			return
		}
		yield(&a2a.Task{}, nil)
	}
}

func (h *mockHandler) GetTaskPushConfig(ctx context.Context, req *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error) {
	h.lastCallContext, _ = CallContextFrom(ctx)
	if h.resultErr != nil {
		return nil, h.resultErr
	}
	return &a2a.PushConfig{}, h.resultErr
}

func (h *mockHandler) ListTaskPushConfigs(ctx context.Context, params *a2a.ListTaskPushConfigRequest) (*a2a.ListTaskPushConfigResponse, error) {
	h.lastCallContext, _ = CallContextFrom(ctx)
	if h.resultErr != nil {
		return nil, h.resultErr
	}
	return &a2a.ListTaskPushConfigResponse{Configs: []*a2a.PushConfig{}}, nil
}

func (h *mockHandler) CreateTaskPushConfig(ctx context.Context, req *a2a.PushConfig) (*a2a.PushConfig, error) {
	h.lastCallContext, _ = CallContextFrom(ctx)
	if h.resultErr != nil {
		return nil, h.resultErr
	}
	return &a2a.PushConfig{}, h.resultErr
}

func (h *mockHandler) DeleteTaskPushConfig(ctx context.Context, req *a2a.DeleteTaskPushConfigRequest) error {
	h.lastCallContext, _ = CallContextFrom(ctx)
	return h.resultErr
}

func (h *mockHandler) GetExtendedAgentCard(ctx context.Context, req *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
	h.lastCallContext, _ = CallContextFrom(ctx)
	if h.resultErr != nil {
		return nil, h.resultErr
	}
	return &a2a.AgentCard{}, nil
}

type mockInterceptor struct {
	beforeFn func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error)
	afterFn  func(ctx context.Context, callCtx *CallContext, resp *Response) error
}

func (mi *mockInterceptor) Before(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
	if mi.beforeFn != nil {
		return mi.beforeFn(ctx, callCtx, req)
	}
	return ctx, nil, nil
}

func (mi *mockInterceptor) After(ctx context.Context, callCtx *CallContext, resp *Response) error {
	if mi.afterFn != nil {
		return mi.afterFn(ctx, callCtx, resp)
	}
	return nil
}

func handleSingleItemSeq(seq iter.Seq2[a2a.Event, error]) (a2a.Event, error) {
	count := 0
	var lastEvent a2a.Event
	var lastErr error
	for ev, err := range seq {
		lastEvent, lastErr, count = ev, err, count+1
	}
	if count != 1 {
		return nil, fmt.Errorf("got %d events, want 1", count)
	}
	return lastEvent, lastErr
}

var methodCalls = []struct {
	method string
	call   func(ctx context.Context, h RequestHandler) (any, error)
}{
	{
		method: "GetTask",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return h.GetTask(ctx, &a2a.GetTaskRequest{})
		},
	},
	{
		method: "ListTasks",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return h.ListTasks(ctx, &a2a.ListTasksRequest{})
		},
	},
	{
		method: "CancelTask",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return h.CancelTask(ctx, &a2a.CancelTaskRequest{})
		},
	},
	{
		method: "SendMessage",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return h.SendMessage(ctx, &a2a.SendMessageRequest{})
		},
	},
	{
		method: "SendStreamingMessage",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return handleSingleItemSeq(h.SendStreamingMessage(ctx, &a2a.SendMessageRequest{}))
		},
	},
	{
		method: "SendLiveMessage",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			input := func(yield func(*a2a.StreamRequest, error) bool) {
				yield(a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser)), nil)
			}
			return handleSingleItemSeq(h.SendLiveMessage(ctx, input))
		},
	},
	{
		method: "SubscribeToTask",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return handleSingleItemSeq(h.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{}))
		},
	},
	{
		method: "ListTaskPushConfigs",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return h.ListTaskPushConfigs(ctx, &a2a.ListTaskPushConfigRequest{})
		},
	},
	{
		method: "CreateTaskPushConfig",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return h.CreateTaskPushConfig(ctx, &a2a.PushConfig{})
		},
	},
	{
		method: "GetTaskPushConfig",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return h.GetTaskPushConfig(ctx, &a2a.GetTaskPushConfigRequest{})
		},
	},
	{
		method: "DeleteTaskPushConfig",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return nil, h.DeleteTaskPushConfig(ctx, &a2a.DeleteTaskPushConfigRequest{})
		},
	},
	{
		method: "GetExtendedAgentCard",
		call: func(ctx context.Context, h RequestHandler) (any, error) {
			return h.GetExtendedAgentCard(ctx, &a2a.GetExtendedAgentCardRequest{})
		},
	},
}

func TestInterceptedHandler_Auth(t *testing.T) {
	ctx := t.Context()
	mockHandler, mockInterceptor := &mockHandler{}, &mockInterceptor{}
	handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{mockInterceptor}}

	var capturedCallCtx *CallContext
	mockHandler.SendMessageFn = func(ctx context.Context, params *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
		if callCtx, ok := CallContextFrom(ctx); ok {
			capturedCallCtx = callCtx
		}
		return a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hi!")), nil
	}

	mockInterceptor.beforeFn = func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
		callCtx.User = NewAuthenticatedUser("test", nil)
		return ctx, nil, nil
	}

	_, _ = handler.SendMessage(ctx, &a2a.SendMessageRequest{})

	if !capturedCallCtx.User.Authenticated {
		t.Fatal("CallContext.User.Authenticated = false, want true")
	}
	if capturedCallCtx.User.Name != "test" {
		t.Fatalf("CallContext.User.Name = %s, want test", capturedCallCtx.User.Name)
	}
}

func TestInterceptedHandler_RequestResponseModification(t *testing.T) {
	ctx := t.Context()
	mockHandler, mockInterceptor := &mockHandler{}, &mockInterceptor{}
	handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{mockInterceptor}}

	var capturedRequest *a2a.SendMessageRequest
	mockHandler.SendMessageFn = func(ctx context.Context, params *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
		capturedRequest = params
		return a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hi!")), nil
	}

	wantReqKey, wantReqVal := "reqKey", 42
	mockInterceptor.beforeFn = func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
		payload := req.Payload.(*a2a.SendMessageRequest)
		payload.Metadata = map[string]any{wantReqKey: wantReqVal}
		return ctx, nil, nil
	}

	wantRespKey, wantRespVal := "respKey", 43
	mockInterceptor.afterFn = func(ctx context.Context, callCtx *CallContext, resp *Response) error {
		payload := resp.Payload.(*a2a.Message)
		payload.Metadata = map[string]any{wantRespKey: wantRespVal}
		return nil
	}

	request := &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hello!"))}
	response, err := handler.SendMessage(ctx, request)
	if mockHandler.lastCallContext.method != "SendMessage" {
		t.Fatalf("handler.SendMessage() CallContext = %v, want method=SendMessage", mockHandler.lastCallContext)
	}
	if err != nil {
		t.Fatalf("handler.SendMessage() error = %v, want nil", err)
	}
	if capturedRequest.Metadata[wantReqKey] != wantReqVal {
		t.Fatalf("SendMessage() Request.Metadata[%q] = %v, want %d", wantReqKey, capturedRequest.Metadata[wantReqKey], wantReqVal)
	}
	responsMsg := response.(*a2a.Message)
	if responsMsg.Metadata[wantRespKey] != wantRespVal {
		t.Fatalf("SendMessage() Response.Metadata[%q] = %v, want %d", wantRespKey, responsMsg.Metadata[wantRespKey], wantRespVal)
	}
}

func TestInterceptedHandler_RequestModification(t *testing.T) {
	ctx := t.Context()
	mockHandler, mockInterceptor := &mockHandler{}, &mockInterceptor{}
	handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{mockInterceptor}}
	originalParams := &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hello!")),
	}
	var receivedParams *a2a.SendMessageRequest

	mockHandler.SendMessageFn = func(ctx context.Context, params *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
		receivedParams = params
		message := string(params.Message.Parts[0].Content.(a2a.Text))
		return a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(message)), nil
	}

	mockInterceptor.beforeFn = func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
		if _, ok := req.Payload.(*a2a.SendMessageRequest); ok {
			req.Payload = &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Modified!")),
			}
		}
		return ctx, nil, nil
	}

	resp, err := handler.SendMessage(ctx, originalParams)
	if err != nil {
		t.Fatalf("handler.SendMessage() error = %v, want nil", err)
	}
	if mockHandler.lastCallContext.method != "SendMessage" {
		t.Fatalf("handler.SendMessage() CallContext = %v, want method=SendMessage", mockHandler.lastCallContext)
	}
	if receivedParams == originalParams {
		t.Fatalf("handler.SendMessage() receivedParams = %v, want %v", receivedParams, originalParams)
	}
	reqMsg := resp.(*a2a.Message)
	if string(reqMsg.Parts[0].Content.(a2a.Text)) != "Modified!" {
		t.Fatalf("handler.SendMessage() Request.Text = %q, want %q", string(reqMsg.Parts[0].Content.(a2a.Text)), "Modified!")
	}
}

func TestInterceptedHandler_ResponseAndErrorModification(t *testing.T) {
	injectedErr := fmt.Errorf("injected error")
	handlerErr := fmt.Errorf("handler error")

	tests := []struct {
		name          string
		handlerResp   a2a.SendMessageResult
		handlerErr    error
		interceptorFn func(ctx context.Context, callCtx *CallContext, resp *Response) error
		wantErr       error
		wantRespText  string
	}{
		{
			name:        "replace response object",
			handlerResp: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Original!")),
			interceptorFn: func(ctx context.Context, callCtx *CallContext, resp *Response) error {
				resp.Payload = a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Modified!"))
				return nil
			},
			wantRespText: "Modified!",
		},
		{
			name:        "injected error: handler success, interceptor error",
			handlerResp: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Success!")),
			interceptorFn: func(ctx context.Context, callCtx *CallContext, resp *Response) error {
				resp.Err = injectedErr
				return nil
			},
			wantErr: injectedErr,
		},
		{
			name:       "injected error: handler error, interceptor success",
			handlerErr: handlerErr,
			interceptorFn: func(ctx context.Context, callCtx *CallContext, resp *Response) error {
				if resp.Err != nil {
					resp.Err = nil

					resp.Payload = a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Recovered from error!"))
				}
				return nil
			},
			wantErr:      nil,
			wantRespText: "Recovered from error!",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			mockHandler, mockInterceptor := &mockHandler{}, &mockInterceptor{}
			handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{mockInterceptor}}

			mockHandler.SendMessageFn = func(ctx context.Context, params *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
				return tt.handlerResp, tt.handlerErr
			}

			mockInterceptor.afterFn = tt.interceptorFn

			resp, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hello!")),
			})

			if !errors.Is(err, tt.wantErr) {
				t.Errorf("handler.SendMessage() error = %v, want %v", err, tt.wantErr)
			}

			if tt.wantErr == nil {
				if resp == nil {
					t.Errorf("handler.SendMessage() resp = nil, want %v", tt.wantRespText)
				}
				msg := resp.(*a2a.Message)
				if string(msg.Parts[0].Content.(a2a.Text)) != tt.wantRespText {
					t.Errorf("handler.SendMessage() resp.Text = %q, want %q", string(msg.Parts[0].Content.(a2a.Text)), tt.wantRespText)
				}
			}
		})
	}
}

func TestInterceptedHandler_TypeSafety(t *testing.T) {
	ctx := t.Context()
	mockHandler, mockInterceptor := &mockHandler{}, &mockInterceptor{}
	handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{mockInterceptor}}

	mockInterceptor.beforeFn = func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
		req.Payload = &a2a.Task{}
		return ctx, nil, nil
	}

	_, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{})

	if err == nil {
		t.Fatal("got nil error, want error due to payload type mismatch")
	}
	expectedErrorFragment := "type changed"
	if !strings.Contains(err.Error(), expectedErrorFragment) {
		t.Errorf("Error = %q, want it to contain %q", err.Error(), expectedErrorFragment)
	}
}

func TestInterceptedHandler_InterceptorOrdering(t *testing.T) {
	ctx := t.Context()
	mockHandler := &mockHandler{}

	beforeCalls := []int{}
	afterCalls := []int{}
	createInterceptor := func(pos int) *mockInterceptor {
		return &mockInterceptor{
			beforeFn: func(ctx context.Context, callCtx *CallContext, resp *Request) (context.Context, any, error) {
				beforeCalls = append(beforeCalls, pos)
				return ctx, nil, nil
			},
			afterFn: func(ctx context.Context, callCtx *CallContext, resp *Response) error {
				afterCalls = append(afterCalls, pos)
				return nil
			},
		}
	}

	interceptor1, interceptor2 := createInterceptor(1), createInterceptor(2)
	handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{interceptor1, interceptor2}}

	_, _ = handler.GetTask(ctx, &a2a.GetTaskRequest{})

	wantBefore := []int{1, 2}
	if !reflect.DeepEqual(beforeCalls, wantBefore) {
		t.Errorf("Before() invocation order = %v, want %v", beforeCalls, wantBefore)
	}
	wantAfter := []int{2, 1}
	if !reflect.DeepEqual(afterCalls, wantAfter) {
		t.Errorf("After() invocation order = %v, want %v", afterCalls, wantAfter)
	}
}

func TestInterceptedHandler_EveryStreamValueIntercepted(t *testing.T) {
	ctx := t.Context()
	mockHandler, mockInterceptor := &mockHandler{}, &mockInterceptor{}
	handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{mockInterceptor}}

	totalCount := 5
	mockHandler.SendStreamingMessageFn = func(ctx context.Context, params *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			for range totalCount {
				if !yield(&a2a.TaskStatusUpdateEvent{Metadata: map[string]any{"count": 0}}, nil) {
					return
				}
			}
		}
	}

	countKey := "count"
	afterCount := 0
	mockInterceptor.afterFn = func(ctx context.Context, callCtx *CallContext, resp *Response) error {
		ev := resp.Payload.(*a2a.TaskStatusUpdateEvent)
		ev.Metadata[countKey] = afterCount
		afterCount++
		return nil
	}

	count := 0
	request := &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hello!"))}
	for ev, err := range handler.SendStreamingMessage(ctx, request) {
		if err != nil {
			t.Fatalf("handler.SendStreamingMessage() error %v, want nil", err)
		}
		if ev.Meta()[countKey] != count {
			t.Fatalf("event.Meta()[%q] = %v, want %v", countKey, ev.Meta()[countKey], count)
		}
		count++
	}

	if count != afterCount {
		t.Fatalf("handler.SendStreamingMessage() produced %d events, want %d", count, totalCount)
	}
}

func TestInterceptedHandler_CallContextPropagation(t *testing.T) {
	for _, tc := range methodCalls {
		t.Run(tc.method, func(t *testing.T) {
			ctx := t.Context()
			mockHandler, mockInterceptor := &mockHandler{}, &mockInterceptor{}
			handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{mockInterceptor}}

			wantActiveExtension := &a2a.AgentExtension{URI: "https://test.com"}

			var beforeCallCtx *CallContext
			mockInterceptor.beforeFn = func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
				callCtx.Extensions().Activate(wantActiveExtension)
				beforeCallCtx = callCtx
				return ctx, nil, nil
			}
			var afterCallCtx *CallContext
			mockInterceptor.afterFn = func(ctx context.Context, callCtx *CallContext, resp *Response) error {
				afterCallCtx = callCtx
				return nil
			}

			key := a2a.SvcParamExtensions
			wantVal := "test"
			meta := map[string][]string{key: {wantVal}}
			ctx, callCtx := NewCallContext(ctx, NewServiceParams(meta))
			_, _ = tc.call(ctx, handler)

			if beforeCallCtx != afterCallCtx {
				t.Error("want Before() CallContext to be the same as After() CallContext")
			}
			if beforeCallCtx != callCtx {
				t.Error("want CallContext to be the same as provided by the caller")
			}
			gotVal, ok := beforeCallCtx.ServiceParams().Get(key)
			if !ok || len(gotVal) != 1 || gotVal[0] != wantVal {
				t.Errorf("%s() ServiceParams().Get(%s) = (%v, %v), want ([%q] true)", tc.method, key, gotVal, ok, wantVal)
			}
			if !callCtx.Extensions().Active(wantActiveExtension) {
				t.Errorf("%s() Extensions().Active(%q) = false, want true", tc.method, wantActiveExtension.URI)
			}
		})
	}
}

func TestInterceptedHandler_VersionNegotiation(t *testing.T) {
	tests := []struct {
		name    string
		served  a2a.ProtocolVersion
		header  []string
		wantErr error
	}{
		{name: "no served version", header: []string{"1.0"}},
		{name: "1.0 served, 1.0 header", served: a2a.Version, header: []string{"1.0"}},
		{name: "1.0 served, no header", served: a2a.Version, wantErr: a2a.ErrVersionNotSupported},
		{name: "1.0 served, 0.3 header", served: a2a.Version, header: []string{"0.3"}, wantErr: a2a.ErrVersionNotSupported},
		{name: "1.0 served, empty header", served: a2a.Version, header: []string{""}, wantErr: a2a.ErrVersionNotSupported},
		{name: "0.3 served, no header", served: "0.3"},
		{name: "0.3 served, 1.0 header", served: "0.3", header: []string{"1.0"}, wantErr: a2a.ErrVersionNotSupported},
		{name: "0.3 served, 0.3 header", served: "0.3", header: []string{"0.3"}},
		{name: "0.3 served, empty header", served: "0.3", header: []string{""}},
		{name: "0.3 served, 0.3.0 header", served: "0.3", header: []string{"0.3.0"}},
		{name: "0.3 served, 0.3.5 header", served: "0.3", header: []string{"0.3.5"}},
		{name: "1.0 served, 1.0.0 header", served: a2a.Version, header: []string{"1.0.0"}},
		{name: "1.0 served, 1 header", served: a2a.Version, header: []string{"1"}},
		{name: "1.0 served, 1.1 header", served: a2a.Version, header: []string{"1.1"}, wantErr: a2a.ErrVersionNotSupported},
		{name: "1.0 served, invalid header", served: a2a.Version, header: []string{"latest"}, wantErr: a2a.ErrVersionNotSupported},
		{name: "1.1 served, 1.0 header", served: "1.1", header: []string{"1.0"}},
		{name: "1.1 served, 1.1 header", served: "1.1", header: []string{"1.1"}},
		{name: "1.1 served, 1.2 header", served: "1.1", header: []string{"1.2"}, wantErr: a2a.ErrVersionNotSupported},
		{name: "1.1 served, 2.0 header", served: "1.1", header: []string{"2.0"}, wantErr: a2a.ErrVersionNotSupported},
		{name: "1.1 served, no header", served: "1.1", wantErr: a2a.ErrVersionNotSupported},
		{name: "0.3 served, 0.2 header", served: "0.3", header: []string{"0.2"}, wantErr: a2a.ErrVersionNotSupported},
	}
	for _, tc := range tests {
		for _, mc := range methodCalls {
			t.Run(tc.name+"/"+mc.method, func(t *testing.T) {
				t.Parallel()
				mockHandler := &mockHandler{}
				handler := &InterceptedHandler{Handler: mockHandler}
				meta := map[string][]string{}
				if tc.header != nil {
					meta[a2a.SvcParamVersion] = tc.header
				}
				ctx, callCtx := NewCallContext(t.Context(), NewServiceParams(meta))
				callCtx.ProtocolVersion = tc.served

				_, err := mc.call(ctx, handler)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("%s() error = %v, want %v", mc.method, err, tc.wantErr)
				}
				if err != nil && mockHandler.lastCallContext != nil {
					t.Fatalf("%s() lastCallContext = %v, want nil", mc.method, mockHandler.lastCallContext)
				}
			})
		}
	}
}

func TestCallContext_ClientProtocolVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		header []string
		want   a2a.ProtocolVersion
	}{
		{name: "no header", want: "0.3"},
		{name: "empty header", header: []string{""}, want: "0.3"},
		{name: "1.1 header", header: []string{"1.1"}, want: "1.1"},
		{name: "patch version is dropped", header: []string{"1.0.0"}, want: "1.0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			meta := map[string][]string{}
			if tc.header != nil {
				meta[a2a.SvcParamVersion] = tc.header
			}
			_, callCtx := NewCallContext(t.Context(), NewServiceParams(meta))
			if got := callCtx.ClientProtocolVersion(); got != tc.want {
				t.Fatalf("callCtx.ClientProtocolVersion() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInterceptedHandler_AdaptsResultsKeepsNilTasks(t *testing.T) {
	t.Parallel()
	handler := &InterceptedHandler{Handler: &mockHandler{}}

	got, err := handler.ListTasks(t.Context(), &a2a.ListTasksRequest{})
	if err != nil {
		t.Fatalf("handler.ListTasks() error = %v, want nil", err)
	}
	if got.Tasks != nil {
		t.Fatalf("handler.ListTasks() Tasks = %v, want nil", got.Tasks)
	}
}

func TestInterceptedHandler_AdaptsResultsToClientVersion(t *testing.T) {
	t.Parallel()

	ts := &a2a.Timestamp{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	status := a2a.TaskStatus{State: a2a.TaskStateWorking, Timestamp: &ts.Time}
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))
	newTask := func() *a2a.Task {
		return &a2a.Task{
			ID:         "task",
			ContextID:  "ctx",
			Status:     status,
			History:    []*a2a.Message{msg},
			Artifacts:  []*a2a.Artifact{{ID: "art", StartGeneration: 1, EndGeneration: 2, Role: a2a.RoleAgent, UpdatedAt: ts}},
			Generation: 3,
			Timeline:   []*a2a.TimelineEntry{{Message: msg, Generation: 1, Timestamp: ts}},
			CreatedAt:  ts,
			UpdatedAt:  ts,
		}
	}
	newEvents := func() []a2a.Event {
		return []a2a.Event{
			newTask(),
			&a2a.TaskStatusUpdateEvent{TaskID: "task", ContextID: "ctx", Status: status, Generation: 4, Timestamp: ts},
			&a2a.TaskArtifactUpdateEvent{TaskID: "task", ContextID: "ctx", Artifact: &a2a.Artifact{ID: "art", StartGeneration: 5, Role: a2a.RoleAgent, UpdatedAt: ts}, Generation: 5},
			&a2a.TaskMessageUpdateEvent{TaskID: "task", ContextID: "ctx", Message: msg, Generation: 6, Timestamp: ts},
			a2a.NewStreamError("task", msg.ID, a2a.ErrUnavailable),
		}
	}
	hiddenTask := &a2a.Task{ID: "task", ContextID: "ctx", Status: status, History: []*a2a.Message{msg}, Artifacts: []*a2a.Artifact{{ID: "art"}}}
	hiddenEvents := []a2a.Event{
		hiddenTask,
		&a2a.TaskStatusUpdateEvent{TaskID: "task", ContextID: "ctx", Status: status},
		&a2a.TaskArtifactUpdateEvent{TaskID: "task", ContextID: "ctx", Artifact: &a2a.Artifact{ID: "art"}},
	}

	tests := []struct {
		name       string
		header     []string
		wantTask   *a2a.Task
		wantEvents []a2a.Event
	}{
		{name: "no header", wantTask: hiddenTask, wantEvents: hiddenEvents},
		{name: "1.1 header", header: []string{"1.1"}, wantTask: newTask(), wantEvents: newEvents()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task, events := newTask(), newEvents()
			mockHandler := &mockHandler{
				GetTaskFn: func(context.Context, *a2a.GetTaskRequest) (*a2a.Task, error) {
					return task, nil
				},
				ListTasksFn: func(context.Context, *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
					return &a2a.ListTasksResponse{Tasks: []*a2a.Task{task}}, nil
				},
				SendStreamingMessageFn: func(context.Context, *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) {
						for _, event := range events {
							if !yield(event, nil) {
								return
							}
						}
					}
				},
			}
			handler := &InterceptedHandler{Handler: mockHandler}
			meta := map[string][]string{}
			if tc.header != nil {
				meta[a2a.SvcParamVersion] = tc.header
			}
			ctx, _ := NewCallContext(t.Context(), NewServiceParams(meta))

			gotTask, err := handler.GetTask(ctx, &a2a.GetTaskRequest{})
			if err != nil {
				t.Fatalf("handler.GetTask() error = %v, want nil", err)
			}
			if diff := cmp.Diff(tc.wantTask, gotTask); diff != "" {
				t.Fatalf("handler.GetTask() wrong result (-want +got) diff = %s", diff)
			}

			gotList, err := handler.ListTasks(ctx, &a2a.ListTasksRequest{})
			if err != nil {
				t.Fatalf("handler.ListTasks() error = %v, want nil", err)
			}
			if diff := cmp.Diff([]*a2a.Task{tc.wantTask}, gotList.Tasks); diff != "" {
				t.Fatalf("handler.ListTasks() wrong result (-want +got) diff = %s", diff)
			}

			var gotEvents []a2a.Event
			for event, err := range handler.SendStreamingMessage(ctx, &a2a.SendMessageRequest{}) {
				if err != nil {
					t.Fatalf("handler.SendStreamingMessage() error = %v, want nil", err)
				}
				gotEvents = append(gotEvents, event)
			}
			if diff := cmp.Diff(tc.wantEvents, gotEvents, cmpopts.EquateErrors()); diff != "" {
				t.Fatalf("handler.SendStreamingMessage() wrong result (-want +got) diff = %s", diff)
			}

			if diff := cmp.Diff(newTask(), task); diff != "" {
				t.Fatalf("handler.GetTask() modified the handler result (-want +got) diff = %s", diff)
			}
			if diff := cmp.Diff(newEvents(), events, cmpopts.EquateErrors()); diff != "" {
				t.Fatalf("handler.SendStreamingMessage() modified the handler events (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestInterceptedHandler_ContextDataPassing(t *testing.T) {
	for _, tc := range methodCalls {
		t.Run(tc.method, func(t *testing.T) {
			ctx := t.Context()
			mockHandler, mockInterceptor := &mockHandler{}, &mockInterceptor{}
			handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{mockInterceptor}}

			type contextKey struct{}
			wantVal := 42
			mockInterceptor.beforeFn = func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
				return context.WithValue(ctx, contextKey{}, wantVal), nil, nil
			}
			var gotVal any
			mockInterceptor.afterFn = func(ctx context.Context, callCtx *CallContext, resp *Response) error {
				gotVal = ctx.Value(contextKey{})
				return nil
			}
			_, _ = tc.call(ctx, handler)

			if gotVal != wantVal {
				t.Errorf("After() Context.Value() = %v, want %d", gotVal, wantVal)
			}
		})
	}
}

func TestInterceptedHandler_RejectRequest(t *testing.T) {
	for _, tc := range methodCalls {
		t.Run(tc.method, func(t *testing.T) {
			ctx := t.Context()
			mockHandler, mockInterceptor := &mockHandler{}, &mockInterceptor{}
			handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{mockInterceptor}}

			wantErr := errors.New("rejected")
			mockInterceptor.beforeFn = func(context.Context, *CallContext, *Request) (context.Context, any, error) {
				return nil, nil, wantErr
			}
			_, gotErr := tc.call(ctx, handler)

			if mockHandler.lastCallContext != nil {
				t.Error("mockHandler was invoked, want Before to reject request")
			}
			if !errors.Is(gotErr, wantErr) {
				t.Errorf("%s() error = %v, want %v", tc.method, gotErr, wantErr)
			}
		})
	}
}

func TestInterceptedHandler_RejectResponse(t *testing.T) {
	for _, tc := range methodCalls {
		t.Run(tc.method, func(t *testing.T) {
			ctx := t.Context()
			mockHandler, mockInterceptor := &mockHandler{}, &mockInterceptor{}
			handler := &InterceptedHandler{Handler: mockHandler, Interceptors: []CallInterceptor{mockInterceptor}}

			wantInterceptErr := errors.New("ignored")
			mockHandler.resultErr = wantInterceptErr

			wantErr := errors.New("rejected")
			var interceptedErr error
			mockInterceptor.afterFn = func(ctx context.Context, callCtx *CallContext, resp *Response) error {
				interceptedErr = resp.Err
				return wantErr
			}

			_, gotErr := tc.call(ctx, handler)
			if mockHandler.lastCallContext.Method() != tc.method {
				t.Errorf("%s() CallContext.Method() = %v, want %s", tc.method, mockHandler.lastCallContext.Method(), tc.method)
			}
			if !errors.Is(interceptedErr, wantInterceptErr) {
				t.Errorf("After() Response.Err = %v, want %v", interceptedErr, wantInterceptErr)
			}
			if !errors.Is(gotErr, wantErr) {
				t.Errorf("%s() error = %v, want %v", tc.method, gotErr, wantErr)
			}
		})
	}
}

func TestInterceptedHandler_EarlyReturn(t *testing.T) {
	ctx := t.Context()
	originalQuery := &a2a.GetTaskRequest{ID: "original"}
	earlyResult := &a2a.Task{ID: "early-cached-result"}

	mockHandler, interceptor1, interceptor2, interceptor3 := &mockHandler{}, &mockInterceptor{}, &mockInterceptor{}, &mockInterceptor{}

	handlerCalled := false
	mockHandler.GetTaskFn = func(ctx context.Context, query *a2a.GetTaskRequest) (*a2a.Task, error) {
		handlerCalled = true
		return nil, fmt.Errorf("handler should not be called")
	}

	var callOrder []string
	interceptor1.beforeFn = func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
		callOrder = append(callOrder, "1-Before")
		return ctx, nil, nil
	}
	interceptor1.afterFn = func(ctx context.Context, callCtx *CallContext, resp *Response) error {
		callOrder = append(callOrder, "1-After")
		return nil
	}
	// Interceptor 2 returns early result
	interceptor2.beforeFn = func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
		callOrder = append(callOrder, "2-Before")
		return ctx, earlyResult, nil
	}
	interceptor2.afterFn = func(ctx context.Context, callCtx *CallContext, resp *Response) error {
		callOrder = append(callOrder, "2-After")
		return nil
	}
	interceptor3.beforeFn = func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
		callOrder = append(callOrder, "3-Before")
		return ctx, nil, nil
	}

	handler := &InterceptedHandler{
		Handler:      mockHandler,
		Interceptors: []CallInterceptor{interceptor1, interceptor2, interceptor3},
	}

	response, err := handler.GetTask(ctx, originalQuery)
	if err != nil {
		t.Errorf("OnGetTask() error = %v, want nil", err)
	}
	if diff := cmp.Diff(earlyResult, response); diff != "" {
		t.Errorf("OnGetTask() wrong result (-want +got) diff = %s", diff)
	}
	if handlerCalled {
		t.Error("Handler.OnGetTask() was called, want it to be skipped")
	}
	wantCallOrder := []string{"1-Before", "2-Before", "2-After", "1-After"}
	if !reflect.DeepEqual(callOrder, wantCallOrder) {
		t.Errorf("Call order = %v, want %v", callOrder, wantCallOrder)
	}
}

func TestInterceptedHandler_StreamingInterceptorCachedEvents(t *testing.T) {
	t.Parallel()
	task := a2a.NewSubmittedTask(a2a.TaskInfo{TaskID: "task", ContextID: "context"}, a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("request")))
	for _, method := range []string{"SendStreamingMessage", "SubscribeToTask"} {
		for _, event := range []a2a.Event{task, a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("cached")), a2a.NewStatusUpdateEvent(task, a2a.TaskStateCompleted, nil), a2a.NewArtifactEvent(task, a2a.NewTextPart("cached"))} {
			t.Run(fmt.Sprintf("%s/%T", method, event), func(t *testing.T) {
				t.Parallel()
				delegate := &mockHandler{}
				var afterPayload any
				interceptor := &mockInterceptor{
					beforeFn: func(ctx context.Context, _ *CallContext, _ *Request) (context.Context, any, error) {
						return ctx, event, nil
					},
					afterFn: func(_ context.Context, _ *CallContext, resp *Response) error {
						afterPayload = resp.Payload
						return nil
					},
				}
				handler := &InterceptedHandler{Handler: delegate, Interceptors: []CallInterceptor{interceptor}}
				stream := handler.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{})
				if method == "SubscribeToTask" {
					stream = handler.SubscribeToTask(t.Context(), &a2a.SubscribeToTaskRequest{})
				}
				var got []a2a.Event
				for e, err := range stream {
					if err != nil {
						t.Fatalf("handler.%s() error = %v, want nil", method, err)
					}
					got = append(got, e)
				}
				if diff := cmp.Diff([]a2a.Event{event}, got); diff != "" {
					t.Fatalf("handler.%s() wrong result (-want +got) diff = %s", method, diff)
				}
				if diff := cmp.Diff(event, afterPayload); diff != "" {
					t.Fatalf("After() wrong result (-want +got) diff = %s", diff)
				}
				if delegate.lastCallContext != nil {
					t.Fatal("handler called delegate, want interceptor early return")
				}
			})
		}
	}
}

func TestInterceptedHandler_InterceptorChangesDoNotLeakIntoRetries(t *testing.T) {
	t.Parallel()

	type depthKey struct{}
	type attempt struct {
		TaskID a2a.TaskID
		Depth  int
	}

	testCases := []struct {
		name string
		run  func(handler CallHandler, ctx context.Context, callCtx *CallContext, req Request)
	}{
		{
			name: "same sequence iterated twice",
			run: func(handler CallHandler, ctx context.Context, callCtx *CallContext, req Request) {
				seq := handler(ctx, callCtx, req)
				for range 2 {
					for range seq {
					}
				}
			},
		},
		{
			name: "handler called twice with the same request",
			run: func(handler CallHandler, ctx context.Context, callCtx *CallContext, req Request) {
				for range 2 {
					for range handler(ctx, callCtx, req) {
					}
				}
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			interceptor := &mockInterceptor{
				beforeFn: func(ctx context.Context, _ *CallContext, req *Request) (context.Context, any, error) {
					req.Payload = &a2a.GetTaskRequest{ID: req.Payload.(*a2a.GetTaskRequest).ID + "!"}
					depth, _ := ctx.Value(depthKey{}).(int)
					return context.WithValue(ctx, depthKey{}, depth+1), nil, nil
				},
			}
			handler := &InterceptedHandler{Interceptors: []CallInterceptor{interceptor}}
			var got []attempt
			terminal := func(ctx context.Context, _ *CallContext, req Request) iter.Seq2[any, error] {
				return func(yield func(any, error) bool) {
					depth, _ := ctx.Value(depthKey{}).(int)
					got = append(got, attempt{TaskID: req.Payload.(*a2a.GetTaskRequest).ID, Depth: depth})
					yield(&a2a.Task{}, nil)
				}
			}

			ctx, callCtx := NewCallContext(t.Context(), nil)
			tc.run(interceptCalls(handler, terminal), ctx, callCtx, Request{Payload: &a2a.GetTaskRequest{ID: "task"}})

			want := []attempt{{TaskID: "task!", Depth: 1}, {TaskID: "task!", Depth: 1}}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("interceptCalls() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestInterceptedHandler_ShortCircuitPreservesContext(t *testing.T) {
	t.Parallel()

	type outerKey struct{}
	type innerKey struct{}
	wantErr := errors.New("rejected")
	earlyTask := &a2a.Task{ID: "cached-task"}

	testCases := []struct {
		name         string
		innerBefore  func(ctx context.Context) (context.Context, any, error)
		wantOuterVal string
		wantInnerVal string
		wantErr      error
	}{
		{
			name: "early result preserves derived context",
			innerBefore: func(ctx context.Context) (context.Context, any, error) {
				return context.WithValue(ctx, innerKey{}, "inner-val"), earlyTask, nil
			},
			wantOuterVal: "outer-val",
			wantInnerVal: "inner-val",
		},
		{
			name: "error rejection preserves derived context",
			innerBefore: func(ctx context.Context) (context.Context, any, error) {
				return context.WithValue(ctx, innerKey{}, "inner-val"), nil, wantErr
			},
			wantOuterVal: "outer-val",
			wantInnerVal: "inner-val",
			wantErr:      wantErr,
		},
		{
			name: "nil context on error keeps prior context",
			innerBefore: func(context.Context) (context.Context, any, error) {
				return nil, nil, wantErr
			},
			wantOuterVal: "outer-val",
			wantErr:      wantErr,
		},
	}

	for _, tc := range testCases {
		for _, streaming := range []bool{false, true} {
			mode := "unary"
			if streaming {
				mode = "streaming"
			}
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				var gotOuterAfter, gotInnerAfter [2]string
				outer := &mockInterceptor{
					beforeFn: func(ctx context.Context, _ *CallContext, _ *Request) (context.Context, any, error) {
						return context.WithValue(ctx, outerKey{}, "outer-val"), nil, nil
					},
					afterFn: func(ctx context.Context, _ *CallContext, _ *Response) error {
						gotOuterAfter[0], _ = ctx.Value(outerKey{}).(string)
						gotOuterAfter[1], _ = ctx.Value(innerKey{}).(string)
						return nil
					},
				}
				inner := &mockInterceptor{
					beforeFn: func(ctx context.Context, _ *CallContext, _ *Request) (context.Context, any, error) {
						return tc.innerBefore(ctx)
					},
					afterFn: func(ctx context.Context, _ *CallContext, _ *Response) error {
						gotInnerAfter[0], _ = ctx.Value(outerKey{}).(string)
						gotInnerAfter[1], _ = ctx.Value(innerKey{}).(string)
						return nil
					},
				}

				delegate := &mockHandler{}
				handler := &InterceptedHandler{
					Handler:      delegate,
					Interceptors: []CallInterceptor{outer, inner},
				}

				var err error
				if streaming {
					_, err = handleSingleItemSeq(handler.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{}))
				} else {
					_, err = handler.GetTask(t.Context(), &a2a.GetTaskRequest{ID: "task-1"})
				}
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("handler call error = %v, want %v", err, tc.wantErr)
				}
				if delegate.lastCallContext != nil {
					t.Fatalf("delegate handler was invoked on short-circuit")
				}

				want := [2]string{tc.wantOuterVal, tc.wantInnerVal}
				if diff := cmp.Diff(want, gotInnerAfter); diff != "" {
					t.Fatalf("inner After() context values wrong (-want +got) diff = %s", diff)
				}
				if diff := cmp.Diff(want, gotOuterAfter); diff != "" {
					t.Fatalf("outer After() context values wrong (-want +got) diff = %s", diff)
				}
			})
		}
	}
}

func TestInterceptedHandler_SendLiveMessage_PluginsAndContextPropagation(t *testing.T) {
	t.Parallel()

	type pluginKey struct{}
	type beforeKey struct{}

	var wrapCalls int
	var pluginYieldErrs []error
	plugin := &mockPlugin{
		wrapCallFn: func(next CallHandler) CallHandler {
			return func(ctx context.Context, callCtx *CallContext, req Request) iter.Seq2[any, error] {
				wrapCalls++
				ctx = context.WithValue(ctx, pluginKey{}, "from-plugin")
				return func(yield func(any, error) bool) {
					for payload, err := range next(ctx, callCtx, req) {
						if err != nil {
							pluginYieldErrs = append(pluginYieldErrs, err)
						}
						if !yield(payload, err) {
							return
						}
					}
				}
			}
		},
	}

	var beforeCount int
	var laterCtxValues [][2]string
	var afterPayloads []string
	interceptor := &mockInterceptor{
		beforeFn: func(ctx context.Context, _ *CallContext, req *Request) (context.Context, any, error) {
			beforeCount++
			if beforeCount == 1 {
				return context.WithValue(ctx, beforeKey{}, "from-opening-before"), nil, nil
			}
			pv, _ := ctx.Value(pluginKey{}).(string)
			bv, _ := ctx.Value(beforeKey{}).(string)
			laterCtxValues = append(laterCtxValues, [2]string{pv, bv})
			if r, ok := req.Payload.(*a2a.StreamRequest); ok && r.Request != nil && r.Request.Message.Parts[0].Text() == "reject" {
				return ctx, nil, a2a.ErrUnauthorized
			}
			return ctx, nil, nil
		},
		afterFn: func(_ context.Context, _ *CallContext, resp *Response) error {
			afterPayloads = append(afterPayloads, describeLiveEvent(resp.Payload.(a2a.Event)))
			return nil
		},
	}

	delegate := &mockHandler{
		SendLiveMessageFn: func(ctx context.Context, input iter.Seq2[*a2a.StreamRequest, error]) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				tid := a2a.NewTaskID()
				for req, err := range input {
					if rej, ok := errors.AsType[*live.Rejection](err); ok {
						ev := *rej.Event
						ev.TaskID = tid
						if !yield(&ev, nil) {
							return
						}
						continue
					}
					if err != nil {
						yield(nil, err)
						return
					}
					text := req.Request.Message.Parts[0].Text()
					if !yield(a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("echo:"+text)), nil) {
						return
					}
				}
			}
		},
	}

	handler := &InterceptedHandler{
		Handler:      delegate,
		Interceptors: []CallInterceptor{interceptor},
		plugins:      []Plugin{plugin},
	}

	input := func(yield func(*a2a.StreamRequest, error) bool) {
		for _, text := range []string{"open", "reject", "second"} {
			if !yield(a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text))), nil) {
				return
			}
		}
	}

	ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
	var gotEvents []string
	for ev, err := range handler.SendLiveMessage(ctx, input) {
		if err != nil {
			t.Fatalf("SendLiveMessage() error = %v, want nil", err)
		}
		gotEvents = append(gotEvents, describeLiveEvent(ev))
	}

	wantEvents := []string{"reply echo:open", "error UNAUTHORIZED", "reply echo:second"}
	if diff := cmp.Diff(wantEvents, gotEvents); diff != "" {
		t.Fatalf("SendLiveMessage() wrong events (-want +got) diff = %s", diff)
	}
	if wrapCalls != 1 {
		t.Fatalf("plugin.WrapCall() invocations = %d, want 1", wrapCalls)
	}
	if len(pluginYieldErrs) != 0 {
		t.Fatalf("plugin.WrapCall() saw errors = %v, want none (StreamError is in-band)", pluginYieldErrs)
	}
	if diff := cmp.Diff(wantEvents, afterPayloads); diff != "" {
		t.Fatalf("interceptor.After() payloads (-want +got) diff = %s", diff)
	}
	wantCtxValues := [][2]string{
		{"from-plugin", "from-opening-before"},
		{"from-plugin", "from-opening-before"},
	}
	if diff := cmp.Diff(wantCtxValues, laterCtxValues); diff != "" {
		t.Fatalf("later-request interceptor ctx values (-want +got) diff = %s", diff)
	}
}

func TestInterceptedHandler_SendLiveMessage_EarlyExitNoLeak(t *testing.T) {
	t.Parallel()

	ctx, callCtx := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
	callCtx.ProtocolVersion = a2a.Version11

	handler := &InterceptedHandler{
		Handler: &mockHandler{},
		Interceptors: []CallInterceptor{&mockInterceptor{
			beforeFn: func(ctx context.Context, _ *CallContext, _ *Request) (context.Context, any, error) {
				return ctx, nil, a2a.ErrUnauthorized
			},
		}},
	}

	neverClose := make(chan *a2a.StreamRequest)
	inputExited := make(chan struct{})
	input := func(yield func(*a2a.StreamRequest, error) bool) {
		defer close(inputExited)
		if !yield(a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))), nil) {
			return
		}
		<-neverClose
	}

	var gotErr error
	for _, err := range handler.SendLiveMessage(ctx, input) {
		gotErr = err
	}
	if !errors.Is(gotErr, a2a.ErrUnauthorized) {
		t.Fatalf("SendLiveMessage() error = %v, want %v", gotErr, a2a.ErrUnauthorized)
	}
	select {
	case <-inputExited:
	case <-time.After(time.Second):
		t.Fatalf("input iterator did not exit on early SendLiveMessage rejection")
	}

	v03Ctx, v03CallCtx := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"0.3"}}))
	v03CallCtx.ProtocolVersion = a2a.Version11
	gotErr = nil
	for _, err := range handler.SendLiveMessage(v03Ctx, func(yield func(*a2a.StreamRequest, error) bool) {
		t.Errorf("input iterator must not be pulled on unsupported protocol version")
	}) {
		gotErr = err
	}
	if !errors.Is(gotErr, a2a.ErrVersionNotSupported) {
		t.Fatalf("SendLiveMessage() version error = %v, want %v", gotErr, a2a.ErrVersionNotSupported)
	}
}
