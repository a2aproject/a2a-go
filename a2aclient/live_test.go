// Copyright 2026 The A2A Authors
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
	"sync"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

type testLiveTransport struct {
	testTransport
	SendLiveMessageFn func(context.Context, ServiceParams, *a2a.StreamRequest) (LiveConn, error)
}

func (t *testLiveTransport) SendLiveMessage(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) (LiveConn, error) {
	return t.SendLiveMessageFn(ctx, params, req)
}

type testLiveConn struct {
	ctx    context.Context
	events chan a2a.Event
	sent   []*a2a.StreamRequest
}

func (c *testLiveConn) Send(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) error {
	c.sent = append(c.sent, req)
	return nil
}

func (c *testLiveConn) CloseSend() error {
	return nil
}

func (c *testLiveConn) Events() iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		for {
			select {
			case event, ok := <-c.events:
				if !ok || !yield(event, nil) {
					return
				}
			case <-c.ctx.Done():
				yield(nil, c.ctx.Err())
				return
			}
		}
	}
}

func newTestLiveClient(t *testing.T, first a2a.Event, interceptors ...CallInterceptor) (*Client, *testLiveConn) {
	t.Helper()
	conn := &testLiveConn{events: make(chan a2a.Event, 8)}
	conn.events <- first
	transport := &testLiveTransport{SendLiveMessageFn: func(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) (LiveConn, error) {
		conn.ctx = ctx
		return conn, nil
	}}
	return &Client{transport: transport, protocolVersion: a2a.Version11, interceptors: interceptors}, conn
}

type recordingInterceptor struct {
	mu    sync.Mutex
	calls []string
}

func (r *recordingInterceptor) record(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *recordingInterceptor) Before(ctx context.Context, req *Request) (context.Context, any, error) {
	r.record(fmt.Sprintf("before %s %T", req.Method, req.Payload))
	return ctx, nil, nil
}

func (r *recordingInterceptor) After(ctx context.Context, resp *Response) error {
	r.record(fmt.Sprintf("after %s %T", resp.Method, resp.Payload))
	return nil
}

func TestClient_SendLiveMessage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	task := a2a.NewSubmittedTask(a2a.TaskInfo{TaskID: "task", ContextID: "context"}, a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")))
	interceptor := &recordingInterceptor{}
	client, conn := newTestLiveClient(t, task, interceptor)
	client.endpoint.Tenant = "endpoint-tenant"
	req := a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")))
	req.Tenant = "tenant"

	session, err := client.SendLiveMessage(ctx, req)
	if err != nil {
		t.Fatalf("client.SendLiveMessage() error = %v, want nil", err)
	}
	next, stop := iter.Pull2(session.Events())
	defer stop()
	event, err, _ := next()
	if err != nil {
		t.Fatalf("session.Events() error = %v, want nil", err)
	}
	got := []a2a.Event{event}
	followUp := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("more"))
	if err := session.Send(ctx, &a2a.SendMessageRequest{Message: followUp}); err != nil {
		t.Fatalf("session.Send() error = %v, want nil", err)
	}
	rejection := a2a.NewStreamError(task.ID, followUp.ID, a2a.ErrUnavailable)
	conn.events <- rejection
	close(conn.events)
	for event, err, ok := next(); ok; event, err, ok = next() {
		if err != nil {
			t.Fatalf("session.Events() error = %v, want nil", err)
		}
		got = append(got, event)
	}

	if diff := cmp.Diff([]a2a.Event{task, rejection}, got, cmpopts.EquateErrors()); diff != "" {
		t.Fatalf("session.Events() wrong result (-want +got) diff = %s", diff)
	}
	wantSent := []*a2a.StreamRequest{{Tenant: "tenant", Request: &a2a.SendMessageRequest{Message: followUp}}}
	if diff := cmp.Diff(wantSent, conn.sent); diff != "" {
		t.Fatalf("session.Send() wrong result (-want +got) diff = %s", diff)
	}
	wantCalls := []string{
		"before SendLiveMessage *a2a.StreamRequest",
		"after SendLiveMessage *a2a.Task",
		"before SendLiveMessage *a2a.StreamRequest",
		"after SendLiveMessage struct {}",
		"after SendLiveMessage *a2a.StreamError",
	}
	if diff := cmp.Diff(wantCalls, interceptor.calls); diff != "" {
		t.Fatalf("interceptor calls wrong result (-want +got) diff = %s", diff)
	}
}

func TestClient_SendLiveMessageTransportFails(t *testing.T) {
	t.Parallel()
	transportErr := errors.New("transport failed")
	client := &Client{protocolVersion: a2a.Version11, transport: &testLiveTransport{
		SendLiveMessageFn: func(context.Context, ServiceParams, *a2a.StreamRequest) (LiveConn, error) {
			return nil, transportErr
		},
	}}

	if _, err := client.SendLiveMessage(t.Context(), a2a.NewLiveSubscribe("task")); !errors.Is(err, transportErr) {
		t.Fatalf("client.SendLiveMessage() error = %v, want %v", err, transportErr)
	}
}

func TestClient_SendLiveMessageFirstEventMessageRejectsSend(t *testing.T) {
	t.Parallel()
	msg := a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("done"))
	client, conn := newTestLiveClient(t, msg)
	close(conn.events)

	session, err := client.SendLiveMessage(t.Context(), a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))))
	if err != nil {
		t.Fatalf("client.SendLiveMessage() error = %v, want nil", err)
	}
	defer session.Close()
	if err := session.Send(t.Context(), &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser)}); err == nil {
		t.Fatalf("session.Send() error = nil, want an error")
	}
	var got []a2a.Event
	for event, err := range session.Events() {
		if err != nil {
			t.Fatalf("session.Events() error = %v, want nil", err)
		}
		got = append(got, event)
	}
	if diff := cmp.Diff([]a2a.Event{msg}, got); diff != "" {
		t.Fatalf("session.Events() wrong result (-want +got) diff = %s", diff)
	}
}

func TestClient_SendLiveMessageLastSeenGenerationDoesNotWaitForFirstEvent(t *testing.T) {
	t.Parallel()
	conn := &testLiveConn{events: make(chan a2a.Event, 4)}
	client := &Client{protocolVersion: a2a.Version11, transport: &testLiveTransport{
		SendLiveMessageFn: func(ctx context.Context, _ ServiceParams, _ *a2a.StreamRequest) (LiveConn, error) {
			conn.ctx = ctx
			return conn, nil
		},
	}}
	gen := a2a.TaskGeneration(2)
	req := &a2a.StreamRequest{Subscribe: &a2a.SubscribeToTaskRequest{ID: "task", LastSeenGeneration: &gen}}

	session, err := client.SendLiveMessage(t.Context(), req)
	if err != nil {
		t.Fatalf("client.SendLiveMessage() error = %v, want nil", err)
	}
	defer session.Close()
	if err := session.Send(t.Context(), &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("next"))}); err != nil {
		t.Fatalf("session.Send() error = %v, want nil", err)
	}
}

func TestClient_SendLiveMessageUnsupported(t *testing.T) {
	t.Parallel()
	liveTransport := &testLiveTransport{}
	noStreaming := &Client{transport: liveTransport, protocolVersion: a2a.Version11}
	noStreaming.card.Store(&a2a.AgentCard{})
	tests := []struct {
		name   string
		client *Client
	}{
		{name: "transport does not support live", client: &Client{transport: &testTransport{}, protocolVersion: a2a.Version11}},
		{name: "protocol version below 1.1", client: &Client{transport: liveTransport, protocolVersion: a2a.Version10}},
		{name: "streaming not supported", client: noStreaming},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := tc.client.SendLiveMessage(t.Context(), a2a.NewLiveSubscribe("task")); !errors.Is(err, a2a.ErrUnsupportedOperation) {
				t.Fatalf("client.SendLiveMessage() error = %v, want %v", err, a2a.ErrUnsupportedOperation)
			}
		})
	}
}

func TestLiveSession_Send_UserArtifactsChecksAndClearsGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	task := a2a.NewSubmittedTask(a2a.TaskInfo{TaskID: "task", ContextID: "ctx"}, a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")))
	var gotOpenReq *a2a.StreamRequest
	conn := &testLiveConn{events: make(chan a2a.Event, 8)}
	conn.events <- task
	transport := &testLiveTransport{SendLiveMessageFn: func(ctx context.Context, _ ServiceParams, req *a2a.StreamRequest) (LiveConn, error) {
		conn.ctx = ctx
		gotOpenReq = req
		return conn, nil
	}}
	client := &Client{transport: transport, protocolVersion: a2a.Version11}
	client.card.Store(&a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: true, UserArtifacts: true}})

	openReq := &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
		ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
			Generation: 5,
			Artifact:   &a2a.Artifact{ID: "init", Parts: a2a.ContentParts{a2a.NewTextPart("open")}},
		}},
	}}
	session, err := client.SendLiveMessage(ctx, openReq)
	if err != nil {
		t.Fatalf("client.SendLiveMessage() error = %v, want nil", err)
	}
	next, stop := iter.Pull2(session.Events())
	defer stop()
	if _, err, _ := next(); err != nil {
		t.Fatalf("session.Events() error = %v, want nil", err)
	}
	if gotOpenReq.Request.ArtifactUpdates[0].Generation != 0 || openReq.Request.ArtifactUpdates[0].Generation != 5 {
		t.Fatalf("open request generation = (sent=%d, caller=%d), want (0, 5)", gotOpenReq.Request.ArtifactUpdates[0].Generation, openReq.Request.ArtifactUpdates[0].Generation)
	}

	artReq := &a2a.SendMessageRequest{
		ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
			Generation: 9,
			Artifact:   &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{a2a.NewTextPart("doc")}},
		}},
	}
	client.card.Store(&a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: true, UserArtifacts: false}})
	if err := session.Send(ctx, artReq); !errors.Is(err, a2a.ErrUnsupportedOperation) {
		t.Fatalf("session.Send() error = %v, want %v", err, a2a.ErrUnsupportedOperation)
	}

	client.card.Store(&a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: true, UserArtifacts: true}})
	if err := session.Send(ctx, artReq); err != nil {
		t.Fatalf("session.Send() error = %v, want nil", err)
	}
	close(conn.events)
	for _, err, ok := next(); ok; _, err, ok = next() {
		if err != nil {
			t.Fatalf("session.Events() error = %v, want nil", err)
		}
	}
	if len(conn.sent) != 1 || conn.sent[0].Request.ArtifactUpdates[0].Generation != 0 {
		t.Fatalf("conn.sent = %+v, want 1 request with cleared Generation", conn.sent)
	}
	if artReq.ArtifactUpdates[0].Generation != 9 {
		t.Fatalf("caller request was mutated: Generation = %d, want 9", artReq.ArtifactUpdates[0].Generation)
	}
}

func TestHTTPLiveConn_ArtifactUpdatesTaskBinding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	task := a2a.NewSubmittedTask(a2a.TaskInfo{TaskID: "task-1", ContextID: "ctx-1"}, a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")))
	var mu sync.Mutex
	var followUps []*a2a.StreamRequest
	openDone := make(chan struct{})
	call := func(callCtx context.Context, _ ServiceParams, req *a2a.StreamRequest) (iter.Seq2[a2a.Event, error], error) {
		return func(yield func(a2a.Event, error) bool) {
			if req.Subscribe != nil {
				if !yield(task, nil) {
					return
				}
				select {
				case <-openDone:
				case <-callCtx.Done():
				}
				return
			}
			mu.Lock()
			followUps = append(followUps, req)
			mu.Unlock()
			yield(task, nil)
		}, nil
	}

	conn, err := newHTTPLiveConn(ctx, nil, a2a.NewLiveSubscribe(task.ID), call)
	if err != nil {
		t.Fatalf("newHTTPLiveConn() error = %v, want nil", err)
	}
	next, stop := iter.Pull2(conn.Events())
	defer func() {
		close(openDone)
		stop()
	}()
	if _, err, _ := next(); err != nil {
		t.Fatalf("conn.Events() error = %v, want nil", err)
	}

	artOnly := &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
		ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
			Artifact: &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{a2a.NewTextPart("v1")}},
		}},
	}}
	if err := conn.Send(ctx, nil, artOnly); err != nil {
		t.Fatalf("conn.Send(artifact-only) error = %v, want nil", err)
	}
	if artOnly.Request.ArtifactUpdates[0].TaskID != "" {
		t.Fatalf("caller artifact update mutated: TaskID = %q, want empty", artOnly.Request.ArtifactUpdates[0].TaskID)
	}

	combined := &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("more")),
		ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
			Artifact: &a2a.Artifact{ID: "a2", Parts: a2a.ContentParts{a2a.NewTextPart("v2")}},
		}},
	}}
	if err := conn.Send(ctx, nil, combined); err != nil {
		t.Fatalf("conn.Send(combined) error = %v, want nil", err)
	}

	badCases := []*a2a.StreamRequest{
		{Request: &a2a.SendMessageRequest{}},
		{Request: &a2a.SendMessageRequest{
			ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
				TaskID:   "other-task",
				Artifact: &a2a.Artifact{ID: "a3", Parts: a2a.ContentParts{a2a.NewTextPart("bad")}},
			}},
		}},
	}
	for _, bad := range badCases {
		if err := conn.Send(ctx, nil, bad); !errors.Is(err, a2a.ErrInvalidParams) {
			t.Fatalf("conn.Send(invalid) error = %v, want %v", err, a2a.ErrInvalidParams)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(followUps) != 2 {
		t.Fatalf("followUps count = %d, want 2", len(followUps))
	}
	if followUps[0].Request.ArtifactUpdates[0].TaskID != task.ID {
		t.Fatalf("followUps[0] TaskID = %q, want %q", followUps[0].Request.ArtifactUpdates[0].TaskID, task.ID)
	}
	if followUps[1].Request.Message.TaskID != task.ID || followUps[1].Request.ArtifactUpdates[0].TaskID != task.ID {
		t.Fatalf("followUps[1] TaskIDs = (%q, %q), want (%q, %q)", followUps[1].Request.Message.TaskID, followUps[1].Request.ArtifactUpdates[0].TaskID, task.ID, task.ID)
	}
}
