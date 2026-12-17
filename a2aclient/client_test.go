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

package a2aclient

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/internal/testutil/testexecutor"
	"github.com/google/go-cmp/cmp"
)

type testTransport struct {
	GetTaskFn              func(context.Context, ServiceParams, *a2a.GetTaskRequest) (*a2a.Task, error)
	ListTasksFn            func(context.Context, ServiceParams, *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error)
	CancelTaskFn           func(context.Context, ServiceParams, *a2a.CancelTaskRequest) (*a2a.Task, error)
	SendMessageFn          func(context.Context, ServiceParams, *a2a.SendMessageRequest) (a2a.SendMessageResult, error)
	SubscribeToTaskFn      func(context.Context, ServiceParams, *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error]
	SendStreamingMessageFn func(context.Context, ServiceParams, *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error]
	GetTaskPushConfigFn    func(context.Context, ServiceParams, *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error)
	ListTaskPushConfigFn   func(context.Context, ServiceParams, *a2a.ListTaskPushConfigRequest) ([]*a2a.PushConfig, error)
	CreateTaskPushConfigFn func(context.Context, ServiceParams, *a2a.PushConfig) (*a2a.PushConfig, error)
	DeleteTaskPushConfigFn func(context.Context, ServiceParams, *a2a.DeleteTaskPushConfigRequest) error
	GetExtendedAgentCardFn func(context.Context, ServiceParams, *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error)
}

var _ Transport = (*testTransport)(nil)

func (t *testTransport) GetTask(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	return t.GetTaskFn(ctx, params, req)
}

func (t *testTransport) ListTasks(ctx context.Context, params ServiceParams, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	return t.ListTasksFn(ctx, params, req)
}

func (t *testTransport) CancelTask(ctx context.Context, params ServiceParams, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	return t.CancelTaskFn(ctx, params, req)
}

func (t *testTransport) SendMessage(ctx context.Context, params ServiceParams, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	return t.SendMessageFn(ctx, params, req)
}

func (t *testTransport) SubscribeToTask(ctx context.Context, params ServiceParams, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	return t.SubscribeToTaskFn(ctx, params, req)
}

func (t *testTransport) SendStreamingMessage(ctx context.Context, params ServiceParams, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	return t.SendStreamingMessageFn(ctx, params, req)
}

func (t *testTransport) GetTaskPushConfig(ctx context.Context, sParams ServiceParams, req *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error) {
	return t.GetTaskPushConfigFn(ctx, sParams, req)
}

func (t *testTransport) ListTaskPushConfigs(ctx context.Context, sParams ServiceParams, params *a2a.ListTaskPushConfigRequest) ([]*a2a.PushConfig, error) {
	return t.ListTaskPushConfigFn(ctx, sParams, params)
}

func (t *testTransport) CreateTaskPushConfig(ctx context.Context, sParams ServiceParams, req *a2a.PushConfig) (*a2a.PushConfig, error) {
	return t.CreateTaskPushConfigFn(ctx, sParams, req)
}

func (t *testTransport) DeleteTaskPushConfig(ctx context.Context, sParams ServiceParams, req *a2a.DeleteTaskPushConfigRequest) error {
	return t.DeleteTaskPushConfigFn(ctx, sParams, req)
}

func (t *testTransport) GetExtendedAgentCard(ctx context.Context, sParams ServiceParams, req *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
	return t.GetExtendedAgentCardFn(ctx, sParams, req)
}

func (t *testTransport) Destroy() error {
	return nil
}

func makeEventSeq2(events []a2a.Event) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		for _, event := range events {
			if !yield(event, nil) {
				break
			}
		}
	}
}

type testInterceptor struct {
	lastReq  *Request
	lastResp *Response
	BeforeFn func(context.Context, *Request) (context.Context, any, error)
	AfterFn  func(context.Context, *Response) error
}

var _ CallInterceptor = (*testInterceptor)(nil)

func (ti *testInterceptor) Before(ctx context.Context, req *Request) (context.Context, any, error) {
	ti.lastReq = req
	if ti.BeforeFn != nil {
		return ti.BeforeFn(ctx, req)
	}
	return ctx, nil, nil
}

func (ti *testInterceptor) After(ctx context.Context, resp *Response) error {
	ti.lastResp = resp
	if ti.AfterFn != nil {
		return ti.AfterFn(ctx, resp)
	}
	return nil
}

func newTestClient(transport Transport, interceptors ...CallInterceptor) *Client {
	return &Client{transport: transport, interceptors: interceptors}
}

func TestClient_CallFails(t *testing.T) {
	ctx := t.Context()
	wantErr := errors.New("call failed")

	transport := &testTransport{
		GetTaskFn: func(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			return nil, wantErr
		},
	}
	client := newTestClient(transport)

	if _, err := client.GetTask(ctx, &a2a.GetTaskRequest{}); !errors.Is(err, wantErr) {
		t.Fatalf("client.GetTask() error = %v, want %v", err, wantErr)
	}
}

func TestClient_InterceptorModifiesRequest(t *testing.T) {
	ctx := t.Context()
	var receivedMeta map[string]any
	transport := &testTransport{
		SendMessageFn: func(ctx context.Context, params ServiceParams, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
			receivedMeta = req.Metadata
			return a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Hi!")), nil
		},
	}
	metaKey, metaVal := "answer", 42
	interceptor := &testInterceptor{
		BeforeFn: func(ctx context.Context, r *Request) (context.Context, any, error) {
			typed := r.Payload.(*a2a.SendMessageRequest)
			typed.Metadata = map[string]any{metaKey: metaVal}
			return ctx, nil, nil
		},
	}

	client := newTestClient(transport, interceptor)
	if _, err := client.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hello!")),
	}); err != nil {
		t.Fatalf("client.SendMessage() error = %v, want nil", err)
	}
	if receivedMeta[metaKey] != metaVal {
		t.Fatalf("client.SendMessage() meta[%s]=%v, want %v", metaKey, receivedMeta[metaKey], metaVal)
	}
}

func TestClient_DefaultSendMessageConfig(t *testing.T) {
	ctx := t.Context()
	task := &a2a.Task{}
	acceptedModes := []string{"text/plain"}
	pushConfig := &a2a.PushConfig{URL: "https://push.com", Token: "secret"}
	transport := &testTransport{
		SendMessageFn: func(ctx context.Context, sParams ServiceParams, params *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
			return task, nil
		},
	}
	interceptor := &testInterceptor{}
	client := &Client{
		config:       Config{PushConfig: pushConfig, AcceptedOutputModes: acceptedModes},
		transport:    transport,
		interceptors: []CallInterceptor{interceptor},
	}
	for _, req := range []*a2a.SendMessageRequest{{}, {Config: &a2a.SendMessageConfig{}}} {
		wantNilConfigAfter := req.Config == nil

		_, err := client.SendMessage(ctx, req)
		if err != nil {
			t.Fatalf("client.SendMessage() error = %v", err)
		}
		want := &a2a.SendMessageRequest{
			Config: &a2a.SendMessageConfig{AcceptedOutputModes: acceptedModes, PushConfig: pushConfig, ReturnImmediately: false},
		}
		if diff := cmp.Diff(want, interceptor.lastReq.Payload); diff != "" {
			t.Fatalf("client.SendMessage() wrong result (-want +got) diff = %s", diff)
		}
		wantReq := &a2a.SendMessageRequest{Config: &a2a.SendMessageConfig{}}
		if wantNilConfigAfter {
			wantReq = &a2a.SendMessageRequest{}
		}
		if diff := cmp.Diff(wantReq, req); diff != "" {
			t.Fatalf("client.SendMessage() modified params (-want +got) diff = %s", diff)
		}
	}
}

func TestClient_DefaultSendStreamingMessageConfig(t *testing.T) {
	ctx := t.Context()
	task := &a2a.Task{}
	acceptedModes := []string{"text/plain"}
	pushConfig := &a2a.PushConfig{URL: "https://push.com", Token: "secret"}
	transport := &testTransport{
		SendStreamingMessageFn: func(ctx context.Context, sParams ServiceParams, params *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) { yield(task, nil) }
		},
	}
	interceptor := &testInterceptor{}
	client := &Client{
		config:       Config{PushConfig: pushConfig, AcceptedOutputModes: acceptedModes},
		transport:    transport,
		interceptors: []CallInterceptor{interceptor},
	}
	req := &a2a.SendMessageRequest{}
	for _, err := range client.SendStreamingMessage(ctx, req) {
		if err != nil {
			t.Fatalf("client.SendStreamingMessage() error = %v", err)
		}
	}
	want := &a2a.SendMessageRequest{
		Config: &a2a.SendMessageConfig{AcceptedOutputModes: acceptedModes, PushConfig: pushConfig, ReturnImmediately: false},
	}
	if diff := cmp.Diff(want, interceptor.lastReq.Payload); diff != "" {
		t.Fatalf("client.SendStreamingMessage() wrong result (-want +got) diff = %s", diff)
	}
	if diff := cmp.Diff(&a2a.SendMessageRequest{}, req); diff != "" {
		t.Fatalf("client.SendStreamingMessage() modified params (-want +got) diff = %s", diff)
	}
}

func TestClient_InterceptorsAttachServiceParams(t *testing.T) {
	ctx := t.Context()

	var receivedParams ServiceParams
	transport := &testTransport{
		GetTaskFn: func(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			receivedParams = params
			return &a2a.Task{}, nil
		},
	}

	k1, v1, k2, v2 := "Authorization", "Basic ABCD", "X-Custom", "test"
	interceptor1 := &testInterceptor{
		BeforeFn: func(ctx context.Context, r *Request) (context.Context, any, error) {
			r.ServiceParams[k1] = []string{v1}
			return ctx, nil, nil
		},
	}
	interceptor2 := &testInterceptor{
		BeforeFn: func(ctx context.Context, r *Request) (context.Context, any, error) {
			r.ServiceParams[k2] = []string{v2}
			return ctx, nil, nil
		},
	}

	client := newTestClient(transport, interceptor1, interceptor2)
	if _, err := client.GetTask(ctx, &a2a.GetTaskRequest{}); err != nil {
		t.Fatalf("client.GetTask() error = %v, want nil", err)
	}
	wantParams := ServiceParams{k1: []string{v1}, k2: []string{v2}, "a2a-version": []string{string(client.endpoint.ProtocolVersion)}}
	if !reflect.DeepEqual(receivedParams, wantParams) {
		t.Fatalf("client.GetTask() meta = %v, want %v", receivedParams, wantParams)
	}
}

func TestClient_InterceptorsSeeProtocolVersion(t *testing.T) {
	ctx := t.Context()
	transport := &testTransport{
		GetTaskFn: func(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			return &a2a.Task{}, nil
		},
	}

	var got []string
	interceptor := &testInterceptor{
		BeforeFn: func(ctx context.Context, r *Request) (context.Context, any, error) {
			got = r.ServiceParams.Get(a2a.SvcParamVersion)
			return ctx, nil, nil
		},
	}

	client := newTestClient(transport, interceptor)
	client.protocolVersion = a2a.Version
	if _, err := client.GetTask(ctx, &a2a.GetTaskRequest{}); err != nil {
		t.Fatalf("client.GetTask() error = %v, want nil", err)
	}
	if diff := cmp.Diff([]string{string(a2a.Version)}, got); diff != "" {
		t.Fatalf("ServiceParams.Get(%q) wrong result (-want +got) diff = %s", a2a.SvcParamVersion, diff)
	}
}

func TestClient_AttachedProtocolVersionIsSentOnce(t *testing.T) {
	ctx := t.Context()
	executor := testexecutor.FromFunction(func(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			yield(a2a.NewMessage(a2a.MessageRoleAgent), nil)
		}
	})
	server := startJSONRPCTestServer(t, a2asrv.NewHandler(executor))
	card := &a2a.AgentCard{
		SupportedInterfaces: []*a2a.AgentInterface{
			{
				ProtocolBinding: a2a.TransportProtocolJSONRPC,
				ProtocolVersion: a2a.Version,
				URL:             server.URL,
			},
		},
	}
	client, err := NewFromCard(ctx, card, withTestJSONRPCTransport())
	if err != nil {
		t.Fatalf("a2aclient.NewFromCard() error = %v", err)
	}

	ctx = AttachServiceParams(ctx, ServiceParams{a2a.SvcParamVersion: []string{string(a2a.Version)}})
	_, err = client.SendMessage(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("test"))})
	if err != nil {
		t.Fatalf("client.SendMessage() error = %v, want nil", err)
	}
}

func TestClient_InterceptorModifiesResponse(t *testing.T) {
	ctx := t.Context()
	task := &a2a.Task{}
	transport := &testTransport{
		GetTaskFn: func(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			return task, nil
		},
	}
	metaKey, metaVal := "answer", 42
	interceptor := &testInterceptor{
		AfterFn: func(ctx context.Context, r *Response) error {
			typed := r.Payload.(*a2a.Task)
			typed.Metadata = map[string]any{metaKey: metaVal}
			return nil
		},
	}

	client := newTestClient(transport, interceptor)
	task, err := client.GetTask(ctx, &a2a.GetTaskRequest{})
	if err != nil {
		t.Fatalf("client.GetTask() error = %v, want nil", err)
	}
	if task.Metadata[metaKey] != metaVal {
		t.Fatalf("client.GetTask() meta[%s]=%v, want %v", metaKey, task.Metadata[metaKey], metaVal)
	}
}

func TestClient_InterceptorRejectsRequest(t *testing.T) {
	ctx := t.Context()
	called := false
	transport := &testTransport{
		GetTaskFn: func(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			called = true
			return &a2a.Task{}, nil
		},
	}
	wantErr := errors.New("failed")
	interceptor := &testInterceptor{
		BeforeFn: func(ctx context.Context, r *Request) (context.Context, any, error) {
			return ctx, nil, wantErr
		},
	}

	client := newTestClient(transport, interceptor)
	if task, err := client.GetTask(ctx, &a2a.GetTaskRequest{}); !errors.Is(err, wantErr) {
		t.Fatalf("client.GetTask() = (%v, %v), want error %v", task, err, wantErr)
	}
	if called {
		t.Fatal("expected transport to not be called")
	}
}

func TestClient_InterceptorRejectsResponse(t *testing.T) {
	ctx := t.Context()
	called := false
	transport := &testTransport{
		GetTaskFn: func(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			called = true
			return &a2a.Task{}, nil
		},
	}
	wantErr := errors.New("failed")
	interceptor := &testInterceptor{
		AfterFn: func(ctx context.Context, r *Response) error {
			return wantErr
		},
	}

	client := newTestClient(transport, interceptor)
	if task, err := client.GetTask(ctx, &a2a.GetTaskRequest{}); !errors.Is(err, wantErr) {
		t.Fatalf("client.GetTask() = (%v, %v), want error %v", task, err, wantErr)
	}
	if !called {
		t.Fatal("expected transport to be called")
	}
}

func TestClient_InterceptorMethodsDataSharing(t *testing.T) {
	ctx := t.Context()
	transport := &testTransport{
		GetTaskFn: func(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			return &a2a.Task{}, nil
		},
	}
	type ctxKey struct{}
	val := 42
	var receivedVal int
	interceptor := &testInterceptor{
		BeforeFn: func(ctx context.Context, r *Request) (context.Context, any, error) {
			return context.WithValue(ctx, ctxKey{}, val), nil, nil
		},
		AfterFn: func(ctx context.Context, r *Response) error {
			receivedVal = ctx.Value(ctxKey{}).(int)
			return nil
		},
	}

	client := newTestClient(transport, interceptor)
	if _, err := client.GetTask(ctx, &a2a.GetTaskRequest{}); err != nil {
		t.Fatalf("client.GetTask() error = %v, want nil", err)
	}

	if receivedVal != val {
		t.Fatal("expected transport to not be called")
	}
}

func TestClient_GetExtendedAgentCard(t *testing.T) {
	ctx := t.Context()
	want := &a2a.AgentCard{Name: "test", Capabilities: a2a.AgentCapabilities{ExtendedAgentCard: true}}
	extendedCard := &a2a.AgentCard{Name: "test", Description: "secret"}
	transport := &testTransport{
		GetExtendedAgentCardFn: func(ctx context.Context, params ServiceParams, req *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
			return extendedCard, nil
		},
	}
	interceptor := &testInterceptor{}
	client := &Client{transport: transport, interceptors: []CallInterceptor{interceptor}}
	client.card.Store(want)
	got, err := client.GetExtendedAgentCard(ctx, &a2a.GetExtendedAgentCardRequest{})
	if err != nil {
		t.Fatalf("client.GetExtendedAgentCard() error = %v, want nil", err)
	}
	if interceptor.lastReq == nil {
		t.Fatal("lastReq = nil, want GetExtendedAgentCard")
	}
	if diff := cmp.Diff(extendedCard, got); diff != "" {
		t.Fatalf("client.SendStreamingMessage() modified params (-want +got) diff = %s", diff)
	}
}

func TestClient_UpdateAgentCard(t *testing.T) {
	ctx := t.Context()
	publicCard := &a2a.AgentCard{Name: "test"}
	extendedCard := &a2a.AgentCard{
		Name:         "test",
		Description:  "secret",
		Capabilities: a2a.AgentCapabilities{ExtendedAgentCard: true},
	}
	transport := &testTransport{
		GetExtendedAgentCardFn: func(ctx context.Context, params ServiceParams, req *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
			return extendedCard, nil
		},
	}
	interceptor := &testInterceptor{}
	endpoint := a2a.AgentInterface{URL: "example", ProtocolBinding: a2a.TransportProtocolGRPC}
	client := &Client{transport: transport, endpoint: endpoint, interceptors: []CallInterceptor{interceptor}}

	// Card must still contain the interface from which the client was created
	err := client.UpdateCard(publicCard)
	wantErrContain := "client needs to be recreated"
	if err == nil || !strings.Contains(err.Error(), wantErrContain) {
		t.Fatalf("client.UpdateCard() error = %v, want = %s", err, wantErrContain)
	}

	publicCard.SupportedInterfaces = append(publicCard.SupportedInterfaces, &endpoint)
	err = client.UpdateCard(publicCard)
	if err != nil {
		t.Fatalf("client.UpdateCard() error = %v, want nil", err)
	}

	// Card must list extended agent card in capabilities
	_, err = client.GetExtendedAgentCard(ctx, &a2a.GetExtendedAgentCardRequest{})
	if !errors.Is(err, a2a.ErrExtendedCardNotConfigured) {
		t.Fatalf("client.GetExtendedAgentCard() error = %v, want = %v", err, a2a.ErrExtendedCardNotConfigured)
	}
	publicCard.Capabilities.ExtendedAgentCard = true
	err = client.UpdateCard(publicCard)
	if err != nil {
		t.Fatalf("client.UpdateCard() error = %v, want nil", err)
	}

	card, err := client.GetExtendedAgentCard(ctx, &a2a.GetExtendedAgentCardRequest{})
	if err != nil {
		t.Fatalf("client.GetAgentCard() error = %v, want nil", err)
	}
	if diff := cmp.Diff(publicCard, interceptor.lastReq.Card); diff != "" {
		t.Fatalf("wrong interceptor.lastReq.Card (-want +got) diff = %s", diff)
	}
	if diff := cmp.Diff(publicCard, interceptor.lastResp.Card); diff != "" {
		t.Fatalf("wrong interceptor.lastResp.Card (-want +got) diff = %s", diff)
	}
	if diff := cmp.Diff(extendedCard, card); diff != "" {
		t.Fatalf("wrong client.GetExtendedAgentCard() (-want +got) diff = %s", diff)
	}
}

func TestClient_GetExtendedAgentCardSkippedIfNotSupported(t *testing.T) {
	ctx := t.Context()
	want := &a2a.AgentCard{Name: "test", Capabilities: a2a.AgentCapabilities{ExtendedAgentCard: false}}
	interceptor := &testInterceptor{}
	client := &Client{interceptors: []CallInterceptor{interceptor}}
	client.card.Store(want)
	_, err := client.GetExtendedAgentCard(ctx, &a2a.GetExtendedAgentCardRequest{})
	if !errors.Is(err, a2a.ErrExtendedCardNotConfigured) {
		t.Fatalf("client.GetExtendedAgentCard() error = %v, want = %v", err, a2a.ErrExtendedCardNotConfigured)
	}
	if interceptor.lastReq != nil {
		t.Fatalf("lastReq = %v, want nil", interceptor.lastReq)
	}
}

func TestClient_FallbackToNonStreamingSend(t *testing.T) {
	ctx := t.Context()
	want := a2a.NewMessage(a2a.MessageRoleAgent)
	transport := &testTransport{
		SendMessageFn: func(ctx context.Context, params ServiceParams, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
			return want, nil
		},
	}
	interceptor := &testInterceptor{}
	client := &Client{transport: transport, interceptors: []CallInterceptor{interceptor}}
	client.card.Store(&a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: false}})

	eventCount := 0
	for got, err := range client.SendStreamingMessage(ctx, &a2a.SendMessageRequest{}) {
		if err != nil {
			t.Fatalf("client.GetAgentCard() error = %v, want nil", err)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Fatalf("client.SendStreamingMessage() wrong result (-want +got) diff = %s", diff)
		}
		eventCount++
	}
	if eventCount != 1 {
		t.Fatalf("client.SendStreamingMessage() got %d events, want 1", eventCount)
	}
}

func TestClient_InterceptGetTask(t *testing.T) {
	ctx := t.Context()
	task := &a2a.Task{}
	transport := &testTransport{
		GetTaskFn: func(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			return task, nil
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	req := &a2a.GetTaskRequest{}
	resp, err := client.GetTask(ctx, req)
	if interceptor.lastReq.Method != "GetTask" {
		t.Fatalf("lastReq.Method = %v, want GetTask", interceptor.lastReq.Method)
	}
	if interceptor.lastResp.Method != "GetTask" {
		t.Fatalf("lastResp.Method = %v, want GetTask", interceptor.lastResp.Method)
	}
	if err != nil || resp != task {
		t.Fatalf("client.GetTask() = (%v, %v), want %v", resp, err, task)
	}
	if interceptor.lastReq.Payload != req {
		t.Fatalf("interceptor.Before() payload = %v, want %v", interceptor.lastReq.Payload, req)
	}
	if interceptor.lastResp.Payload != task {
		t.Fatalf("interceptor.After() payload = %v, want %v", interceptor.lastResp.Payload, task)
	}
}

func TestClient_InterceptListTasks(t *testing.T) {
	ctx := t.Context()
	task := &a2a.Task{}
	response := &a2a.ListTasksResponse{Tasks: []*a2a.Task{task}}
	transport := &testTransport{
		ListTasksFn: func(ctx context.Context, params ServiceParams, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
			return response, nil
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	req := &a2a.ListTasksRequest{}
	resp, err := client.ListTasks(ctx, req)
	if interceptor.lastReq.Method != "ListTasks" {
		t.Fatalf("lastReq.Method = %v, want ListTasks", interceptor.lastReq.Method)
	}
	if interceptor.lastResp.Method != "ListTasks" {
		t.Fatalf("lastResp.Method = %v, want ListTasks", interceptor.lastResp.Method)
	}
	if err != nil || resp.Tasks[0] != task {
		t.Fatalf("client.ListTasks() = (%v, %v), want %v", resp, err, task)
	}
	if interceptor.lastReq.Payload != req {
		t.Fatalf("interceptor.Before() payload = %v, want %v", interceptor.lastReq.Payload, req)
	}
	if interceptor.lastResp.Payload != response {
		t.Fatalf("interceptor.After() payload = %v, want %v", interceptor.lastResp.Payload, response)
	}
}

func TestClient_InterceptCancelTask(t *testing.T) {
	ctx := t.Context()
	task := &a2a.Task{}
	transport := &testTransport{
		CancelTaskFn: func(ctx context.Context, params ServiceParams, id *a2a.CancelTaskRequest) (*a2a.Task, error) {
			return task, nil
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	req := &a2a.CancelTaskRequest{}
	resp, err := client.CancelTask(ctx, req)
	if interceptor.lastReq.Method != "CancelTask" {
		t.Fatalf("lastReq.Method = %v, want CancelTask", interceptor.lastReq.Method)
	}
	if interceptor.lastResp.Method != "CancelTask" {
		t.Fatalf("lastResp.Method = %v, want CancelTask", interceptor.lastResp.Method)
	}
	if err != nil || resp != task {
		t.Fatalf("client.CancelTask() = (%v, %v), want %v", resp, err, task)
	}
	if interceptor.lastReq.Payload != req {
		t.Fatalf("interceptor.Before() payload = %v, want %v", interceptor.lastReq.Payload, req)
	}
	if interceptor.lastResp.Payload != task {
		t.Fatalf("interceptor.After() payload = %v, want %v", interceptor.lastResp.Payload, task)
	}
}

func TestClient_InterceptSendMessage(t *testing.T) {
	ctx := t.Context()
	task := &a2a.Task{}
	transport := &testTransport{
		SendMessageFn: func(ctx context.Context, params ServiceParams, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
			return task, nil
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	req := &a2a.SendMessageRequest{}
	resp, err := client.SendMessage(ctx, req)
	if interceptor.lastReq.Method != "SendMessage" {
		t.Fatalf("lastReq.Method = %v, want SendMessage", interceptor.lastReq.Method)
	}
	if interceptor.lastResp.Method != "SendMessage" {
		t.Fatalf("lastResp.Method = %v, want SendMessage", interceptor.lastResp.Method)
	}
	if err != nil || resp != task {
		t.Fatalf("client.SendMessage() = (%v, %v), want %v", resp, err, task)
	}
	if diff := cmp.Diff(req, interceptor.lastReq.Payload); diff != "" {
		t.Fatalf("wrong interceptor.lastReq.Payload (-want +got) diff = %s", diff)
	}
	if diff := cmp.Diff(task, interceptor.lastResp.Payload); diff != "" {
		t.Fatalf("wrong interceptor.lastResp.Payload (-want +got) diff = %s", diff)
	}
}

func TestClient_InterceptSubscribeToTask(t *testing.T) {
	ctx := t.Context()
	events := []a2a.Event{
		&a2a.TaskStatusUpdateEvent{Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
		&a2a.TaskStatusUpdateEvent{Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
		&a2a.TaskStatusUpdateEvent{Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
	}
	transport := &testTransport{
		SubscribeToTaskFn: func(ctx context.Context, params ServiceParams, ti *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
			return makeEventSeq2(events)
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	req := &a2a.SubscribeToTaskRequest{}
	eventI := 0
	for resp, err := range client.SubscribeToTask(ctx, req) {
		if err != nil || resp != events[eventI] {
			t.Fatalf("client.SubscribeToTask()[%d] = (%v, %v), want %v", eventI, resp, err, events[eventI])
		}
		if interceptor.lastResp.Payload != events[eventI] {
			t.Fatalf("interceptor.After %d-th payload = %v, want %v", eventI, interceptor.lastResp.Payload, events[eventI])
		}
		eventI += 1
	}
	if interceptor.lastReq.Method != "SubscribeToTask" {
		t.Fatalf("lastReq.Method = %v, want SubscribeToTask", interceptor.lastReq.Method)
	}
	if interceptor.lastResp.Method != "SubscribeToTask" {
		t.Fatalf("lastResp.Method = %v, want SubscribeToTask", interceptor.lastResp.Method)
	}
	if interceptor.lastReq.Payload != req {
		t.Fatalf("interceptor.Before payload = %v, want %v", interceptor.lastReq.Payload, req)
	}
}

func TestClient_InterceptSendStreamingMessage(t *testing.T) {
	ctx := t.Context()
	events := []a2a.Event{
		&a2a.TaskStatusUpdateEvent{Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
		&a2a.TaskStatusUpdateEvent{Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
		&a2a.TaskStatusUpdateEvent{Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
	}
	transport := &testTransport{
		SendStreamingMessageFn: func(ctx context.Context, params ServiceParams, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
			return makeEventSeq2(events)
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	req := &a2a.SendMessageRequest{}
	eventI := 0
	for resp, err := range client.SendStreamingMessage(ctx, req) {
		if err != nil || resp != events[eventI] {
			t.Fatalf("client.SendStreamingMessage()[%d] = (%v, %v), want %v", eventI, resp, err, events[eventI])
		}
		if interceptor.lastResp.Payload != events[eventI] {
			t.Fatalf("interceptor.After %d-th payload = %v, want %v", eventI, interceptor.lastResp.Payload, events[eventI])
		}
		eventI += 1
	}
	if eventI != len(events) {
		t.Fatalf("client.SendStreamingMessage() event count = %d, want %d", eventI, len(events))
	}
	if interceptor.lastReq.Method != "SendStreamingMessage" {
		t.Fatalf("lastReq.Method = %v, want SendStreamingMessage", interceptor.lastReq.Method)
	}
	if interceptor.lastResp.Method != "SendStreamingMessage" {
		t.Fatalf("lastResp.Method = %v, want SendStreamingMessage", interceptor.lastResp.Method)
	}
	if diff := cmp.Diff(req, interceptor.lastReq.Payload); diff != "" {
		t.Fatalf("wrong interceptor.lastReq.Payload (-want +got) diff = %s", diff)
	}
}

func TestClient_InterceptGetTaskPushConfig(t *testing.T) {
	ctx := t.Context()
	config := &a2a.PushConfig{}
	transport := &testTransport{
		GetTaskPushConfigFn: func(ctx context.Context, params ServiceParams, req *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error) {
			return config, nil
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	req := &a2a.GetTaskPushConfigRequest{}
	resp, err := client.GetTaskPushConfig(ctx, req)
	if interceptor.lastReq.Method != "GetTaskPushConfig" {
		t.Fatalf("lastReq.Method = %v, want GetTaskPushConfig", interceptor.lastReq.Method)
	}
	if interceptor.lastResp.Method != "GetTaskPushConfig" {
		t.Fatalf("lastResp.Method = %v, want GetTaskPushConfig", interceptor.lastResp.Method)
	}
	if err != nil || resp != config {
		t.Fatalf("client.GetTaskPushConfig() = (%v, %v), want %v", resp, err, config)
	}
	if interceptor.lastReq.Payload != req {
		t.Fatalf("interceptor.Before payload = %v, want %v", interceptor.lastReq.Payload, req)
	}
	if interceptor.lastResp.Payload != config {
		t.Fatalf("interceptor.After payload = %v, want %v", interceptor.lastResp.Payload, config)
	}
}

func TestClient_InterceptListTaskPushConfigs(t *testing.T) {
	ctx := t.Context()
	config := &a2a.PushConfig{}
	transport := &testTransport{
		ListTaskPushConfigFn: func(ctx context.Context, params ServiceParams, req *a2a.ListTaskPushConfigRequest) ([]*a2a.PushConfig, error) {
			return []*a2a.PushConfig{config}, nil
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	req := &a2a.ListTaskPushConfigRequest{}
	resp, err := client.ListTaskPushConfigs(ctx, req)
	if interceptor.lastReq.Method != "ListTaskPushConfigs" {
		t.Fatalf("lastReq.Method = %v, want ListTaskPushConfigs", interceptor.lastReq.Method)
	}
	if interceptor.lastResp.Method != "ListTaskPushConfigs" {
		t.Fatalf("lastResp.Method = %v, want ListTaskPushConfigs", interceptor.lastResp.Method)
	}
	if err != nil || len(resp) != 1 || resp[0] != config {
		t.Fatalf("client.ListTaskPushConfigs() = (%v, %v), want %v", resp, err, config)
	}
	if interceptor.lastReq.Payload != req {
		t.Fatalf("interceptor.Before payload = %v, want %v", interceptor.lastReq.Payload, req)
	}
	if interceptor.lastResp.Payload.([]*a2a.PushConfig)[0] != config {
		t.Fatalf("interceptor.After payload = %v, want %v", interceptor.lastResp.Payload, config)
	}
}

func TestClient_InterceptCreateTaskPushConfigFn(t *testing.T) {
	ctx := t.Context()
	config := &a2a.PushConfig{}
	transport := &testTransport{
		CreateTaskPushConfigFn: func(ctx context.Context, params ServiceParams, req *a2a.PushConfig) (*a2a.PushConfig, error) {
			return config, nil
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	req := &a2a.PushConfig{}
	resp, err := client.CreateTaskPushConfig(ctx, req)
	if interceptor.lastReq.Method != "CreateTaskPushConfig" {
		t.Fatalf("lastReq.Method = %v, want CreateTaskPushConfig", interceptor.lastReq.Method)
	}
	if interceptor.lastResp.Method != "CreateTaskPushConfig" {
		t.Fatalf("lastResp.Method = %v, want CreateTaskPushConfig", interceptor.lastResp.Method)
	}
	if err != nil || resp != config {
		t.Fatalf("client.CreateTaskPushConfig() = (%v, %v), want %v", resp, err, config)
	}
	if interceptor.lastReq.Payload != req {
		t.Fatalf("interceptor.Before payload = %v, want %v", interceptor.lastReq.Payload, req)
	}
	if interceptor.lastResp.Payload != config {
		t.Fatalf("interceptor.After payload = %v, want %v", interceptor.lastResp.Payload, config)
	}
}

func TestClient_InterceptDeleteTaskPushConfig(t *testing.T) {
	ctx := t.Context()
	transport := &testTransport{
		DeleteTaskPushConfigFn: func(ctx context.Context, params ServiceParams, dtpcp *a2a.DeleteTaskPushConfigRequest) error {
			return nil
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	req := &a2a.DeleteTaskPushConfigRequest{}
	err := client.DeleteTaskPushConfig(ctx, req)
	if interceptor.lastReq.Method != "DeleteTaskPushConfig" {
		t.Fatalf("lastReq.Method = %v, want DeleteTaskPushConfig", interceptor.lastReq.Method)
	}
	if interceptor.lastResp.Method != "DeleteTaskPushConfig" {
		t.Fatalf("lastResp.Method = %v, want DeleteTaskPushConfig", interceptor.lastResp.Method)
	}
	if err != nil {
		t.Fatalf("client.DeleteTaskPushConfig() error = %v, want nil", err)
	}
	if interceptor.lastReq.Payload != req {
		t.Fatalf("interceptor.Before payload = %v, want %v", interceptor.lastReq.Payload, req)
	}
	if _, ok := interceptor.lastResp.Payload.(struct{}); !ok {
		t.Fatalf("interceptor.After payload = %v, want struct{}", interceptor.lastResp.Payload)
	}
}

func TestClient_InterceptGetExtendedAgentCard(t *testing.T) {
	ctx := t.Context()
	card := &a2a.AgentCard{}
	transport := &testTransport{
		GetExtendedAgentCardFn: func(ctx context.Context, params ServiceParams, req *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
			return card, nil
		},
	}
	interceptor := &testInterceptor{}
	client := newTestClient(transport, interceptor)
	client.endpoint.URL = "https://base.com"
	resp, err := client.GetExtendedAgentCard(ctx, &a2a.GetExtendedAgentCardRequest{})
	if interceptor.lastReq.Method != "GetExtendedAgentCard" {
		t.Fatalf("lastReq.Method = %v, want GetExtendedAgentCard", interceptor.lastReq.Method)
	}
	if interceptor.lastReq.BaseURL != client.endpoint.URL {
		t.Fatalf("lastReq.BaseURL = %q, want %q", interceptor.lastReq.BaseURL, client.endpoint.URL)
	}
	if interceptor.lastResp.Method != "GetExtendedAgentCard" {
		t.Fatalf("lastResp.Method = %v, want GetExtendedAgentCard", interceptor.lastResp.Method)
	}
	if interceptor.lastResp.BaseURL != client.endpoint.URL {
		t.Fatalf("lastResp.BaseURL = %q, want %q", interceptor.lastResp.BaseURL, client.endpoint.URL)
	}
	if err != nil {
		t.Fatalf("client.GetExtendedAgentCard() error = %v, want nil", err)
	}
	if payload, ok := interceptor.lastReq.Payload.(*a2a.GetExtendedAgentCardRequest); !ok || payload == nil {
		t.Fatalf("interceptor.Before payload = %v, want *a2a.GetExtendedAgentCardRequest", interceptor.lastReq.Payload)
	}
	if interceptor.lastResp.Payload != resp {
		t.Fatalf("interceptor.After payload = %v, want %v", interceptor.lastResp.Payload, resp)
	}
}

func TestClient_Intercept_RequestModification(t *testing.T) {
	ctx := t.Context()
	originalParams := &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hello!")),
	}
	modifiedParams := &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Modified")),
	}
	var receivedParams *a2a.SendMessageRequest
	transport := &testTransport{
		SendMessageFn: func(ctx context.Context, params ServiceParams, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
			receivedParams = req
			message := req.Message.Parts[0].Text()
			return a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(message)), nil
		},
	}

	interceptor := &testInterceptor{
		BeforeFn: func(ctx context.Context, req *Request) (context.Context, any, error) {
			req.Payload = modifiedParams
			return ctx, nil, nil
		},
	}

	client := newTestClient(transport, interceptor)
	resp, err := client.SendMessage(ctx, originalParams)
	if err != nil {
		t.Fatalf("client.SendMessage() error = %v, want nil", err)
	}
	if receivedParams == originalParams {
		t.Fatalf("receivedParams = %v, want %v", receivedParams, modifiedParams)
	}
	reqMsg := resp.(*a2a.Message).Parts[0].Text()
	if reqMsg != "Modified" {
		t.Fatalf("reqMsg = %q, want %q", reqMsg, "Modified")
	}
}

func TestClient_Intercept_ResponseAndErrorModification(t *testing.T) {
	injectedErr := errors.New("injected error")
	transportErr := errors.New("transport error")

	tests := []struct {
		name          string
		transportResp a2a.SendMessageResult
		transportErr  error
		interceptorFn func(ctx context.Context, resp *Response) error
		wantErr       error
		wantRespText  string
	}{
		{
			name:          "response modification",
			transportResp: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Original")),
			interceptorFn: func(ctx context.Context, resp *Response) error {
				resp.Payload = a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Modified"))
				return nil
			},
			wantRespText: "Modified",
		},
		{
			name:          "injected error: transport success, interceptor error",
			transportResp: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Success")),
			interceptorFn: func(ctx context.Context, resp *Response) error {
				resp.Err = injectedErr
				return nil
			},
			wantErr: injectedErr,
		},
		{
			name:         "injected error: transport error, interceptor success",
			transportErr: transportErr,
			interceptorFn: func(ctx context.Context, resp *Response) error {
				if resp.Err != nil {
					resp.Err = nil
					resp.Payload = a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Recovered from error"))
				}
				return nil
			},
			wantRespText: "Recovered from error",
		},
		{
			name:         "injected error: transport error, interceptor error",
			transportErr: transportErr,
			interceptorFn: func(ctx context.Context, resp *Response) error {
				if resp.Err != nil {
					resp.Err = injectedErr
				}
				return nil
			},
			wantErr: injectedErr,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			transport := &testTransport{
				SendMessageFn: func(ctx context.Context, params ServiceParams, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
					return tt.transportResp, tt.transportErr
				},
			}
			interceptor := &testInterceptor{
				AfterFn: tt.interceptorFn,
			}
			client := newTestClient(transport, interceptor)
			resp, err := client.SendMessage(ctx, &a2a.SendMessageRequest{})

			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("client.SendMessage() error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil {
				if resp == nil {
					t.Fatalf("client.SendMessage() resp = %v, want %v", resp, tt.wantRespText)
				}
				if msg, ok := resp.(*a2a.Message); ok {
					if msg.Parts[0].Text() != tt.wantRespText {
						t.Fatalf("client.SendMessage() resp = %v, want %v", resp, tt.wantRespText)
					}
				}
			}
		})
	}
}

func TestClient_intercept_EarlyReturn(t *testing.T) {
	ctx := t.Context()
	originalQuery := &a2a.GetTaskRequest{ID: "original"}
	earlyResult := &a2a.Task{ID: "early-cached-result"}

	transport := &testTransport{}
	interceptor1, interceptor2, interceptor3 := &testInterceptor{}, &testInterceptor{}, &testInterceptor{}

	transportMethodCalled := false
	transport.GetTaskFn = func(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
		transportMethodCalled = true
		return nil, errors.New("transport method should not be called")
	}

	var callOrder []string
	interceptor1.BeforeFn = func(ctx context.Context, req *Request) (context.Context, any, error) {
		callOrder = append(callOrder, "1-Before")
		return ctx, nil, nil
	}
	interceptor1.AfterFn = func(ctx context.Context, resp *Response) error {
		callOrder = append(callOrder, "1-After")
		return nil
	}
	//interceptor2 returns early result
	interceptor2.BeforeFn = func(ctx context.Context, req *Request) (context.Context, any, error) {
		callOrder = append(callOrder, "2-Before")
		return ctx, earlyResult, nil
	}
	interceptor2.AfterFn = func(ctx context.Context, resp *Response) error {
		callOrder = append(callOrder, "2-After")
		return nil
	}
	//interceptor3 should not be called
	interceptor3.BeforeFn = func(ctx context.Context, req *Request) (context.Context, any, error) {
		callOrder = append(callOrder, "3-Before")
		return ctx, nil, nil
	}

	client := &Client{
		interceptors: []CallInterceptor{interceptor1, interceptor2, interceptor3},
		transport:    transport,
	}

	task, err := client.GetTask(ctx, originalQuery)
	if err != nil {
		t.Fatalf("client.GetTask() error = %v, want nil", err)
	}
	if task != earlyResult {
		t.Fatalf("client.GetTask() task = %v, want %v", task, earlyResult)
	}
	if transportMethodCalled {
		t.Fatalf("transport method should not be called")
	}
	wantCallOrder := []string{"1-Before", "2-Before", "2-After", "1-After"}
	if !reflect.DeepEqual(callOrder, wantCallOrder) {
		t.Fatalf("callOrder = %v, want %v", callOrder, wantCallOrder)
	}
}

func TestClient_StreamingInterceptorCachedEvents(t *testing.T) {
	t.Parallel()
	task := a2a.NewSubmittedTask(a2a.TaskInfo{TaskID: "task", ContextID: "context"}, a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("request")))
	for _, method := range []string{"SendStreamingMessage", "SubscribeToTask"} {
		for _, event := range []a2a.Event{task, a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("cached")), a2a.NewStatusUpdateEvent(task, a2a.TaskStateCompleted, nil), a2a.NewArtifactEvent(task, a2a.NewTextPart("cached"))} {
			t.Run(fmt.Sprintf("%s/%T", method, event), func(t *testing.T) {
				t.Parallel()
				interceptor := &testInterceptor{BeforeFn: func(ctx context.Context, req *Request) (context.Context, any, error) { return ctx, event, nil }}
				client := newTestClient(&testTransport{}, interceptor)
				stream := client.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{})
				if method == "SubscribeToTask" {
					stream = client.SubscribeToTask(t.Context(), &a2a.SubscribeToTaskRequest{})
				}
				var got []a2a.Event
				for e, err := range stream {
					if err != nil {
						t.Fatalf("client.%s() error = %v, want nil", method, err)
					}
					got = append(got, e)
				}
				if diff := cmp.Diff([]a2a.Event{event}, got); diff != "" {
					t.Fatalf("client.%s() wrong result (-want +got) diff = %s", method, diff)
				}
			})
		}
	}
}

func TestClient_StreamingInterceptorErrorRecovery(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"SendStreamingMessage", "SubscribeToTask"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			transportErr := errors.New("transport failed")
			fallback := a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("fallback"))
			transport := &testTransport{
				SendStreamingMessageFn: func(context.Context, ServiceParams, *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) { yield(nil, transportErr) }
				},
				SubscribeToTaskFn: func(context.Context, ServiceParams, *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) { yield(nil, transportErr) }
				},
			}
			interceptor := &testInterceptor{AfterFn: func(ctx context.Context, resp *Response) error {
				if !errors.Is(resp.Err, transportErr) {
					t.Fatalf("Response.Err = %v, want %v", resp.Err, transportErr)
				}
				resp.Err = nil
				resp.Payload = fallback
				return nil
			}}
			client := newTestClient(transport, interceptor)
			stream := client.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{})
			if method == "SubscribeToTask" {
				stream = client.SubscribeToTask(t.Context(), &a2a.SubscribeToTaskRequest{})
			}
			var got []a2a.Event
			for event, err := range stream {
				if err != nil {
					t.Fatalf("client.%s() error = %v, want nil", method, err)
				}
				got = append(got, event)
			}
			if diff := cmp.Diff([]a2a.Event{fallback}, got); diff != "" {
				t.Fatalf("client.%s() wrong result (-want +got) diff = %s", method, diff)
			}
		})
	}
}

func TestClient_InterceptorChangesDoNotLeakIntoRetries(t *testing.T) {
	t.Parallel()

	type depthKey struct{}
	type attempt struct {
		RequestIDs []string
		TaskID     a2a.TaskID
		Depth      int
	}

	testCases := []struct {
		name string
		run  func(handler CallHandler, ctx context.Context, req Request)
	}{
		{
			name: "same sequence iterated twice",
			run: func(handler CallHandler, ctx context.Context, req Request) {
				seq := handler(ctx, req)
				for range 2 {
					for range seq {
					}
				}
			},
		},
		{
			name: "handler called twice with the same request",
			run: func(handler CallHandler, ctx context.Context, req Request) {
				for range 2 {
					for range handler(ctx, req) {
					}
				}
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requests := 0
			interceptor := &testInterceptor{
				BeforeFn: func(ctx context.Context, req *Request) (context.Context, any, error) {
					requests++
					req.ServiceParams.Append("x-request-id", fmt.Sprintf("id-%d", requests))
					req.Payload = &a2a.GetTaskRequest{ID: req.Payload.(*a2a.GetTaskRequest).ID + "!"}
					depth, _ := ctx.Value(depthKey{}).(int)
					return context.WithValue(ctx, depthKey{}, depth+1), nil, nil
				},
			}
			client := &Client{interceptors: []CallInterceptor{interceptor}}
			var got []attempt
			terminal := func(ctx context.Context, req Request) iter.Seq2[any, error] {
				return func(yield func(any, error) bool) {
					depth, _ := ctx.Value(depthKey{}).(int)
					got = append(got, attempt{
						RequestIDs: req.ServiceParams.Get("x-request-id"),
						TaskID:     req.Payload.(*a2a.GetTaskRequest).ID,
						Depth:      depth,
					})
					yield(&a2a.Task{}, nil)
				}
			}

			ctx := t.Context()
			tc.run(interceptCalls(client, terminal), ctx, client.newRequest(ctx, "GetTask", &a2a.GetTaskRequest{ID: "task"}))

			want := []attempt{
				{RequestIDs: []string{"id-1"}, TaskID: "task!", Depth: 1},
				{RequestIDs: []string{"id-2"}, TaskID: "task!", Depth: 1},
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("interceptCalls() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestClient_UserArtifacts_Unsupported(t *testing.T) {
	t.Parallel()
	newArtifactReq := func() *a2a.SendMessageRequest {
		return &a2a.SendMessageRequest{
			Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
			ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
				Artifact: &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{a2a.NewTextPart("doc")}},
			}},
		}
	}
	noUserArtifactsCard := &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: true, UserArtifacts: false}}
	userArtifactsCard := &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: true, UserArtifacts: true}}

	tests := []struct {
		name    string
		version a2a.ProtocolVersion
		card    *a2a.AgentCard
	}{
		{name: "card disables user artifacts", version: a2a.Version11, card: noUserArtifactsCard},
		{name: "protocol version below 1.1 with card", version: a2a.Version10, card: userArtifactsCard},
		{name: "protocol version below 1.1 without card", version: a2a.Version10, card: nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			transport := &testLiveTransport{
				testTransport: testTransport{
					SendMessageFn: func(context.Context, ServiceParams, *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
						t.Fatalf("transport.SendMessage should not be called")
						return nil, nil
					},
					SendStreamingMessageFn: func(context.Context, ServiceParams, *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
						t.Fatalf("transport.SendStreamingMessage should not be called")
						return nil
					},
				},
				SendLiveMessageFn: func(context.Context, ServiceParams, *a2a.StreamRequest) (LiveConn, error) {
					t.Fatalf("transport.SendLiveMessage should not be called")
					return nil, nil
				},
			}
			client := &Client{transport: transport, protocolVersion: tc.version}
			if tc.card != nil {
				client.card.Store(tc.card)
			}

			if _, err := client.SendMessage(t.Context(), newArtifactReq()); !errors.Is(err, a2a.ErrUnsupportedOperation) {
				t.Fatalf("client.SendMessage() error = %v, want %v", err, a2a.ErrUnsupportedOperation)
			}
			var streamErr error
			for _, err := range client.SendStreamingMessage(t.Context(), newArtifactReq()) {
				streamErr = err
			}
			if !errors.Is(streamErr, a2a.ErrUnsupportedOperation) {
				t.Fatalf("client.SendStreamingMessage() error = %v, want %v", streamErr, a2a.ErrUnsupportedOperation)
			}
			if _, err := client.SendLiveMessage(t.Context(), &a2a.StreamRequest{Request: newArtifactReq()}); !errors.Is(err, a2a.ErrUnsupportedOperation) {
				t.Fatalf("client.SendLiveMessage() error = %v, want %v", err, a2a.ErrUnsupportedOperation)
			}
		})
	}
}

func TestClient_UserArtifacts_ClearsGeneration(t *testing.T) {
	t.Parallel()
	newReq := func() *a2a.SendMessageRequest {
		return &a2a.SendMessageRequest{
			Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
			ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
				{Generation: 7, Artifact: &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{a2a.NewTextPart("v1")}}},
				{Generation: 0, Artifact: &a2a.Artifact{ID: "a2", Parts: a2a.ContentParts{a2a.NewTextPart("v2")}}},
			},
		}
	}
	assertCleared := func(t *testing.T, orig, got *a2a.SendMessageRequest) {
		t.Helper()
		if got.ArtifactUpdates[0].Generation != 0 || got.ArtifactUpdates[1].Generation != 0 {
			t.Fatalf("outgoing generations = (%d, %d), want (0, 0)", got.ArtifactUpdates[0].Generation, got.ArtifactUpdates[1].Generation)
		}
		if orig.ArtifactUpdates[0].Generation != 7 {
			t.Fatalf("caller request was mutated: Generation = %d, want 7", orig.ArtifactUpdates[0].Generation)
		}
	}

	var gotUnary, gotStream *a2a.SendMessageRequest
	transport := &testTransport{
		SendMessageFn: func(_ context.Context, _ ServiceParams, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
			gotUnary = req
			return a2a.NewMessage(a2a.MessageRoleAgent), nil
		},
		SendStreamingMessageFn: func(_ context.Context, _ ServiceParams, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
			gotStream = req
			return func(yield func(a2a.Event, error) bool) { yield(a2a.NewMessage(a2a.MessageRoleAgent), nil) }
		},
	}
	client := &Client{transport: transport, protocolVersion: a2a.Version11}
	client.card.Store(&a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: true, UserArtifacts: true}})

	origUnary := newReq()
	if _, err := client.SendMessage(t.Context(), origUnary); err != nil {
		t.Fatalf("client.SendMessage() error = %v, want nil", err)
	}
	assertCleared(t, origUnary, gotUnary)

	origStream := newReq()
	for _, err := range client.SendStreamingMessage(t.Context(), origStream) {
		if err != nil {
			t.Fatalf("client.SendStreamingMessage() error = %v, want nil", err)
		}
	}
	assertCleared(t, origStream, gotStream)
}
