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

package a2av0

import (
	"context"
	"errors"
	"testing"

	a2alegacy "github.com/a2aproject/a2a-go/a2a"
	legacyclient "github.com/a2aproject/a2a-go/a2aclient"
	legacysrv "github.com/a2aproject/a2a-go/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

func TestToV1Payload(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   any
		want    any
		wantErr bool
	}{
		{
			name:  "nil",
			input: nil,
			want:  nil,
		},
		{
			name:  "TaskQueryParams",
			input: &a2alegacy.TaskQueryParams{ID: "t1", HistoryLength: new(5)},
			want:  &a2a.GetTaskRequest{ID: "t1", HistoryLength: new(5)},
		},
		{
			name:  "ListTasksRequest",
			input: &a2alegacy.ListTasksRequest{ContextID: "ctx1", PageSize: 10},
			want: &a2a.ListTasksRequest{
				ContextID:     "ctx1",
				PageSize:      10,
				HistoryLength: new(0),
			},
		},
		{
			name:  "TaskIDParams",
			input: &a2alegacy.TaskIDParams{ID: "t2"},
			want:  &a2a.CancelTaskRequest{ID: "t2"},
		},
		{
			name:  "MessageSendParams",
			input: &a2alegacy.MessageSendParams{Message: &a2alegacy.Message{ID: "m1", Role: a2alegacy.MessageRoleUser}},
			want:  &a2a.SendMessageRequest{Message: &a2a.Message{ID: "m1", Role: a2a.MessageRoleUser}},
		},
		{
			name:  "GetTaskPushConfigParams",
			input: &a2alegacy.GetTaskPushConfigParams{TaskID: "t1", ConfigID: "c1"},
			want:  &a2a.GetTaskPushConfigRequest{TaskID: "t1", ID: "c1"},
		},
		{
			name:  "ListTaskPushConfigParams",
			input: &a2alegacy.ListTaskPushConfigParams{TaskID: "t1"},
			want:  &a2a.ListTaskPushConfigRequest{TaskID: "t1"},
		},
		{
			name:  "DeleteTaskPushConfigParams",
			input: &a2alegacy.DeleteTaskPushConfigParams{TaskID: "t1", ConfigID: "c1"},
			want:  &a2a.DeleteTaskPushConfigRequest{TaskID: "t1", ID: "c1"},
		},
		{
			name: "TaskPushConfig",
			input: &a2alegacy.TaskPushConfig{
				TaskID: "t1",
				Config: a2alegacy.PushConfig{ID: "p1", URL: "http://example.com"},
			},
			want: &a2a.TaskPushConfig{
				TaskID: "t1",
				ID:     "p1",
				URL:    "http://example.com",
			},
		},
		{
			name: "TaskPushConfig slice",
			input: []*a2alegacy.TaskPushConfig{
				{TaskID: "t1", Config: a2alegacy.PushConfig{ID: "p1"}},
				{TaskID: "t2", Config: a2alegacy.PushConfig{ID: "p2"}},
			},
			want: []*a2a.TaskPushConfig{
				{TaskID: "t1", ID: "p1"},
				{TaskID: "t2", ID: "p2"},
			},
		},
		{
			name: "ListTasksResponse",
			input: &a2alegacy.ListTasksResponse{
				Tasks:     []*a2alegacy.Task{{ID: "t1", Status: a2alegacy.TaskStatus{State: a2alegacy.TaskStateCompleted}}},
				TotalSize: 1,
			},
			want: &a2a.ListTasksResponse{
				Tasks:     []*a2a.Task{{ID: "t1", Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}},
				TotalSize: 1,
			},
		},
		{
			name:  "AgentCard",
			input: &a2alegacy.AgentCard{Name: "agent1", Description: "desc"},
			want:  &a2a.AgentCard{Name: "agent1", Description: "desc"},
		},
		{
			name:  "struct{} passthrough",
			input: struct{}{},
			want:  struct{}{},
		},
		{
			name:  "Event - Task",
			input: &a2alegacy.Task{ID: "t1", Status: a2alegacy.TaskStatus{State: a2alegacy.TaskStateWorking}},
			want:  &a2a.Task{ID: "t1", Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
		},
		{
			name:    "unsupported type errors",
			input:   "unexpected string",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := toV1Payload(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("toV1Payload() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("toV1Payload() error = %v, want nil", err)
			}
			if diff := cmp.Diff(tc.want, got, cmpopts.EquateEmpty()); diff != "" {
				t.Fatalf("toV1Payload() wrong result (+got,-want) diff = %s", diff)
			}
		})
	}
}

func TestFromV1Payload(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   any
		want    any
		wantErr bool
	}{
		{
			name:  "nil",
			input: nil,
			want:  nil,
		},
		{
			name:  "GetTaskRequest",
			input: &a2a.GetTaskRequest{ID: "t1", HistoryLength: new(5)},
			want:  &a2alegacy.TaskQueryParams{ID: "t1", HistoryLength: new(5)},
		},
		{
			name:  "ListTasksRequest",
			input: &a2a.ListTasksRequest{ContextID: "ctx1", PageSize: 10, HistoryLength: new(3)},
			want:  &a2alegacy.ListTasksRequest{ContextID: "ctx1", PageSize: 10, HistoryLength: 3},
		},
		{
			name:  "CancelTaskRequest",
			input: &a2a.CancelTaskRequest{ID: "t2"},
			want:  &a2alegacy.TaskIDParams{ID: "t2"},
		},
		{
			name:  "SubscribeToTaskRequest",
			input: &a2a.SubscribeToTaskRequest{ID: "t3"},
			want:  &a2alegacy.TaskIDParams{ID: "t3"},
		},
		{
			name:  "SendMessageRequest",
			input: &a2a.SendMessageRequest{Message: &a2a.Message{ID: "m1", Role: a2a.MessageRoleUser}},
			want:  &a2alegacy.MessageSendParams{Message: &a2alegacy.Message{ID: "m1", Role: a2alegacy.MessageRoleUser}},
		},
		{
			name:  "GetExtendedAgentCardRequest returns nil",
			input: &a2a.GetExtendedAgentCardRequest{},
			want:  nil,
		},
		{
			name:  "GetTaskPushConfigRequest",
			input: &a2a.GetTaskPushConfigRequest{TaskID: "t1", ID: "c1"},
			want:  &a2alegacy.GetTaskPushConfigParams{TaskID: "t1", ConfigID: "c1"},
		},
		{
			name:  "ListTaskPushConfigRequest",
			input: &a2a.ListTaskPushConfigRequest{TaskID: "t1"},
			want:  &a2alegacy.ListTaskPushConfigParams{TaskID: "t1"},
		},
		{
			name:  "DeleteTaskPushConfigRequest",
			input: &a2a.DeleteTaskPushConfigRequest{TaskID: "t1", ID: "c1"},
			want:  &a2alegacy.DeleteTaskPushConfigParams{TaskID: "t1", ConfigID: "c1"},
		},
		{
			name:  "CreateTaskPushConfigRequest",
			input: &a2a.PushConfig{TaskID: "t1", ID: "p1", URL: "http://example.com"},
			want: &a2alegacy.TaskPushConfig{
				TaskID: "t1",
				Config: a2alegacy.PushConfig{ID: "p1", URL: "http://example.com"},
			},
		},
		{
			name: "TaskPushConfig",
			input: &a2a.TaskPushConfig{
				TaskID: "t1",
				ID:     "p1",
				URL:    "http://example.com",
			},
			want: &a2alegacy.TaskPushConfig{
				TaskID: "t1",
				Config: a2alegacy.PushConfig{ID: "p1", URL: "http://example.com"},
			},
		},
		{
			name: "TaskPushConfig slice",
			input: []*a2a.TaskPushConfig{
				{TaskID: "t1", ID: "p1"},
				{TaskID: "t2", ID: "p2"},
			},
			want: []*a2alegacy.TaskPushConfig{
				{TaskID: "t1", Config: a2alegacy.PushConfig{ID: "p1"}},
				{TaskID: "t2", Config: a2alegacy.PushConfig{ID: "p2"}},
			},
		},
		{
			name: "ListTasksResponse",
			input: &a2a.ListTasksResponse{
				Tasks:     []*a2a.Task{{ID: "t1", Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}},
				TotalSize: 1,
			},
			want: &a2alegacy.ListTasksResponse{
				Tasks:     []*a2alegacy.Task{{ID: "t1", Status: a2alegacy.TaskStatus{State: a2alegacy.TaskStateCompleted}}},
				TotalSize: 1,
			},
		},
		{
			name:  "AgentCard",
			input: &a2a.AgentCard{Name: "agent1", Description: "desc"},
			want:  &a2alegacy.AgentCard{Name: "agent1", Description: "desc"},
		},
		{
			name: "ListTaskPushConfigResponse",
			input: &a2a.ListTaskPushConfigResponse{
				Configs:       []*a2a.PushConfig{{TaskID: "t1", ID: "p1", URL: "http://example.com"}},
				NextPageToken: "next",
			},
			want: []*a2alegacy.TaskPushConfig{
				{TaskID: "t1", Config: a2alegacy.PushConfig{ID: "p1", URL: "http://example.com"}},
			},
		},
		{
			name:  "struct{} passthrough",
			input: struct{}{},
			want:  struct{}{},
		},
		{
			name:  "Event - Task",
			input: &a2a.Task{ID: "t1", Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
			want:  &a2alegacy.Task{ID: "t1", Status: a2alegacy.TaskStatus{State: a2alegacy.TaskStateWorking}},
		},
		{
			name:    "unsupported type errors",
			input:   "unexpected string",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := fromV1Payload(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("fromV1Payload() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("fromV1Payload() error = %v, want nil", err)
			}
			if diff := cmp.Diff(tc.want, got, cmpopts.EquateEmpty()); diff != "" {
				t.Fatalf("fromV1Payload() wrong result (+got,-want) diff = %s", diff)
			}
		})
	}
}

func TestServerInterceptor_ListTasksHistoryLength(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		req  *a2a.ListTasksRequest
	}{
		{
			name: "unset",
			req:  &a2a.ListTasksRequest{ContextID: "ctx1"},
		},
		{
			name: "explicit zero",
			req:  &a2a.ListTasksRequest{ContextID: "ctx1", HistoryLength: new(0)},
		},
		{
			name: "positive",
			req:  &a2a.ListTasksRequest{ContextID: "ctx1", HistoryLength: new(3)},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			interceptor := NewServerInterceptor(legacysrv.PassthroughCallInterceptor{})
			req := &a2asrv.Request{Payload: tc.req}
			if _, _, err := interceptor.Before(t.Context(), nil, req); err != nil {
				t.Fatalf("interceptor.Before() error = %v, want nil", err)
			}
			if diff := cmp.Diff(tc.req, req.Payload); diff != "" {
				t.Fatalf("interceptor.Before() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestClientInterceptor_ListTasksHistoryLength(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		req  *a2a.ListTasksRequest
	}{
		{
			name: "unset",
			req:  &a2a.ListTasksRequest{ContextID: "ctx1"},
		},
		{
			name: "explicit zero",
			req:  &a2a.ListTasksRequest{ContextID: "ctx1", HistoryLength: new(0)},
		},
		{
			name: "positive",
			req:  &a2a.ListTasksRequest{ContextID: "ctx1", HistoryLength: new(3)},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			interceptor := NewClientInterceptor(legacyclient.PassthroughInterceptor{})
			req := &a2aclient.Request{Payload: tc.req}
			if _, _, err := interceptor.Before(t.Context(), req); err != nil {
				t.Fatalf("interceptor.Before() error = %v, want nil", err)
			}
			if diff := cmp.Diff(tc.req, req.Payload); diff != "" {
				t.Fatalf("interceptor.Before() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

type redactTokenServerInterceptor struct {
	legacysrv.PassthroughCallInterceptor
}

func (redactTokenServerInterceptor) After(ctx context.Context, callCtx *legacysrv.CallContext, resp *legacysrv.Response) error {
	for _, config := range resp.Payload.([]*a2alegacy.TaskPushConfig) {
		config.Config.Token = ""
	}
	return nil
}

func TestInterceptors_PushConfigResponses(t *testing.T) {
	t.Parallel()

	newListResponse := func() *a2a.ListTaskPushConfigResponse {
		return &a2a.ListTaskPushConfigResponse{
			Configs:       []*a2a.PushConfig{{Tenant: "tenant", TaskID: "t1", ID: "p1", URL: "http://example.com", Token: "secret"}},
			NextPageToken: "next",
		}
	}
	serverAfter := func(interceptor legacysrv.CallInterceptor, payload any) (any, error) {
		resp := &a2asrv.Response{Payload: payload}
		err := NewServerInterceptor(interceptor).After(t.Context(), &a2asrv.CallContext{}, resp)
		return resp.Payload, err
	}

	tests := []struct {
		name  string
		after func() (any, error)
		want  any
	}{
		{
			name: "server delete",
			after: func() (any, error) {
				return serverAfter(legacysrv.PassthroughCallInterceptor{}, struct{}{})
			},
			want: struct{}{},
		},
		{
			name: "client delete",
			after: func() (any, error) {
				resp := &a2aclient.Response{Payload: struct{}{}, ServiceParams: a2aclient.ServiceParams{}}
				err := NewClientInterceptor(legacyclient.PassthroughInterceptor{}).After(t.Context(), resp)
				return resp.Payload, err
			},
			want: struct{}{},
		},
		{
			name: "server list without changes",
			after: func() (any, error) {
				return serverAfter(legacysrv.PassthroughCallInterceptor{}, newListResponse())
			},
			want: newListResponse(),
		},
		{
			name: "server list modified by the interceptor",
			after: func() (any, error) {
				return serverAfter(redactTokenServerInterceptor{}, newListResponse())
			},
			want: &a2a.ListTaskPushConfigResponse{
				Configs:       []*a2a.PushConfig{{Tenant: "tenant", TaskID: "t1", ID: "p1", URL: "http://example.com"}},
				NextPageToken: "next",
			},
		},
		{
			name: "server list error",
			after: func() (any, error) {
				return serverAfter(legacysrv.PassthroughCallInterceptor{}, (*a2a.ListTaskPushConfigResponse)(nil))
			},
			want: (*a2a.ListTaskPushConfigResponse)(nil),
		},
		{
			name: "client list error",
			after: func() (any, error) {
				resp := &a2aclient.Response{Payload: (*a2a.ListTaskPushConfigResponse)(nil), ServiceParams: a2aclient.ServiceParams{}}
				err := NewClientInterceptor(legacyclient.PassthroughInterceptor{}).After(t.Context(), resp)
				return resp.Payload, err
			},
			want: (*a2a.ListTaskPushConfigResponse)(nil),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.after()
			if err != nil {
				t.Fatalf("After() error = %v, want nil", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("After() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestServerInterceptor_ListTaskPushConfigsError(t *testing.T) {
	t.Parallel()

	// Without a push config store the handler fails and returns a nil *a2a.ListTaskPushConfigResponse.
	handler := a2asrv.NewHandler(&replyingExecutor{}, a2asrv.WithCallInterceptors(NewServerInterceptor(legacysrv.PassthroughCallInterceptor{})))
	resp, err := handler.ListTaskPushConfigs(t.Context(), &a2a.ListTaskPushConfigRequest{TaskID: "t1"})
	if !errors.Is(err, a2a.ErrPushNotificationNotSupported) {
		t.Fatalf("ListTaskPushConfigs() error = %v, want %v", err, a2a.ErrPushNotificationNotSupported)
	}
	if resp != nil {
		t.Fatalf("ListTaskPushConfigs() = %v, want nil", resp)
	}
}

func TestInterceptors_SkipMessageUpdateEvent(t *testing.T) {
	t.Parallel()
	event := a2a.NewMessageUpdateEvent(a2a.TaskInfo{TaskID: "t1", ContextID: "c1"}, a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")))

	if err := NewServerInterceptor(legacysrv.PassthroughCallInterceptor{}).After(t.Context(), nil, &a2asrv.Response{Payload: event}); err != nil {
		t.Fatalf("serverInterceptor.After() error = %v, want nil", err)
	}
	if err := NewClientInterceptor(legacyclient.PassthroughInterceptor{}).After(t.Context(), &a2aclient.Response{Payload: event}); err != nil {
		t.Fatalf("clientInterceptor.After() error = %v, want nil", err)
	}
}

type eventRecordingTaskStore struct {
	legacysrv.TaskStore
	event a2alegacy.Event
}

func (s *eventRecordingTaskStore) Save(ctx context.Context, task *a2alegacy.Task, event a2alegacy.Event, prev *a2alegacy.Task, prevVersion a2alegacy.TaskVersion) (a2alegacy.TaskVersion, error) {
	s.event = event
	return prevVersion + 1, nil
}

func TestTaskStore_UpdateWithMessageUpdateEvent(t *testing.T) {
	t.Parallel()
	legacyStore := &eventRecordingTaskStore{}
	task := &a2a.Task{ID: "t1", ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	msg := a2a.NewMessageForTask(a2a.MessageRoleUser, task, a2a.NewTextPart("hi"))

	req := &taskstore.UpdateRequest{Task: task, Event: a2a.NewMessageUpdateEvent(task, msg), PrevTask: task, PrevVersion: 1}
	if _, err := NewTaskStore(legacyStore).Update(t.Context(), req); err != nil {
		t.Fatalf("store.Update() error = %v, want nil", err)
	}

	if diff := cmp.Diff(a2alegacy.Event(FromV1Message(msg)), legacyStore.event); diff != "" {
		t.Fatalf("legacyStore.Save() wrong event (-want +got) diff = %s", diff)
	}
}
