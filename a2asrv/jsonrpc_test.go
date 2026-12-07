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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/jsonrpc"
	"github.com/a2aproject/a2a-go/v2/internal/sse"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

func TestJSONRPCHandler_InvalidEnvelope(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name    string
		body    string
		code    int
		message string
	}{
		{name: "empty array", body: `[]`, code: -32600, message: "invalid request"},
		{name: "batch", body: `[{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"task"}}]`, code: -32600, message: "invalid request"},
		{name: "string", body: `"GetTask"`, code: -32600, message: "invalid request"},
		{name: "number", body: `42`, code: -32600, message: "invalid request"},
		{name: "boolean", body: `true`, code: -32600, message: "invalid request"},
		{name: "null", body: `null`, code: -32600, message: "invalid request"},
		{name: "empty object", body: `{}`, code: -32600, message: "invalid request"},
		{name: "numeric version", body: `{"jsonrpc":2,"id":1,"method":"GetTask"}`, code: -32600, message: "invalid request"},
		{name: "numeric method", body: `{"jsonrpc":"2.0","id":1,"method":42}`, code: -32600, message: "invalid request"},
		{name: "empty body", code: -32700, message: "parse error"},
		{name: "malformed JSON", body: `{"jsonrpc":`, code: -32700, message: "parse error"},
		{name: "trailing garbage", body: `{"jsonrpc":"2.0","id":1,"method":"GetTask"} x`, code: -32700, message: "parse error"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(tc.body))
			rw := httptest.NewRecorder()
			NewJSONRPCHandler(nil).ServeHTTP(rw, req)
			var got jsonrpc.ServerResponse
			if err := json.Unmarshal(rw.Body.Bytes(), &got); err != nil {
				t.Fatalf("json.Unmarshal() error = %v, want nil", err)
			}
			want := jsonrpc.ServerResponse{
				JSONRPC: "2.0",
				Error:   &jsonrpc.Error{Code: tc.code, Message: tc.message},
			}
			if diff := cmp.Diff(want, got, cmpopts.IgnoreFields(jsonrpc.Error{}, "Data")); diff != "" {
				t.Fatalf("ServeHTTP() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestJSONRPC_RequestRouting(t *testing.T) {
	testCases := []struct {
		method string
		call   func(ctx context.Context, client *a2aclient.Client) (any, error)
	}{
		{
			method: "GetTask",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.GetTask(ctx, &a2a.GetTaskRequest{})
			},
		},
		{
			method: "ListTasks",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.ListTasks(ctx, &a2a.ListTasksRequest{})
			},
		},
		{
			method: "CancelTask",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.CancelTask(ctx, &a2a.CancelTaskRequest{})
			},
		},
		{
			method: "SendMessage",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.SendMessage(ctx, &a2a.SendMessageRequest{})
			},
		},
		{
			method: "SendStreamingMessage",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return handleSingleItemSeq(client.SendStreamingMessage(ctx, &a2a.SendMessageRequest{}))
			},
		},
		{
			method: "SubscribeToTask",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return handleSingleItemSeq(client.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{}))
			},
		},
		{
			method: "ListTaskPushConfigs",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.ListTaskPushConfigs(ctx, &a2a.ListTaskPushConfigRequest{})
			},
		},
		{
			method: "CreateTaskPushConfig",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.CreateTaskPushConfig(ctx, &a2a.PushConfig{})
			},
		},
		{
			method: "GetTaskPushConfig",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.GetTaskPushConfig(ctx, &a2a.GetTaskPushConfigRequest{})
			},
		},
		{
			method: "DeleteTaskPushConfig",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return nil, client.DeleteTaskPushConfig(ctx, &a2a.DeleteTaskPushConfigRequest{})
			},
		},
		{
			method: "GetExtendedAgentCard",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.GetExtendedAgentCard(ctx, &a2a.GetExtendedAgentCardRequest{})
			},
		},
	}

	ctx := t.Context()
	lastCalledMethod := make(chan string, 1)
	interceptor := &mockInterceptor{
		beforeFn: func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
			lastCalledMethod <- callCtx.Method()
			return ctx, nil, nil
		},
	}
	reqHandler := NewHandler(
		&mockAgentExecutor{},
		WithCallInterceptors(interceptor),
		WithExtendedAgentCard(&a2a.AgentCard{}),
	)
	server := httptest.NewServer(NewJSONRPCHandler(reqHandler))
	t.Cleanup(server.Close)

	client, err := a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{
		a2a.NewAgentInterface(server.URL, a2a.TransportProtocolJSONRPC),
	})
	if err != nil {
		t.Fatalf("a2aclient.NewFromEndpoints() error = %v", err)
	}

	for _, tc := range testCases {
		t.Run(tc.method, func(t *testing.T) {
			_, _ = tc.call(ctx, client)
			select {
			case calledMethod := <-lastCalledMethod:
				if calledMethod != tc.method {
					t.Fatalf("wrong method called: got %q, want %q", calledMethod, tc.method)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("method %q not called", tc.method)
			}
		})
	}
}

func TestJSONRPC_Validations(t *testing.T) {
	taskID := a2a.NewTaskID()
	query := json.RawMessage(fmt.Sprintf(`{"id": %q}`, taskID))
	task := &a2a.Task{ID: taskID}
	want := mustUnmarshal(t, mustMarshal(t, task))
	listResponse := &a2a.ListTasksResponse{Tasks: []*a2a.Task{task}, TotalSize: 1, PageSize: 3}
	listTasksWant := mustUnmarshal(t, mustMarshal(t, listResponse))
	auth := func(ctx context.Context) (string, error) { return "TestUser", nil }

	testCases := []struct {
		name        string
		method      string
		request     []byte
		wantErr     error
		want        any
		omitVersion bool
		urlQuery    string
	}{
		{
			name:    "success",
			method:  "POST",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query, ID: "123"}),
			want:    want,
		},
		{
			name:    "success with number ID",
			method:  "POST",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query, ID: 123}),
			want:    want,
		},
		{
			name:    "success with nil ID",
			method:  "POST",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query, ID: nil}),
			want:    want,
		},
		{
			name:    "success tasks/list",
			method:  "POST",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksList, Params: json.RawMessage(`{"pageSize": 3}`), ID: "123"}),
			want:    listTasksWant,
		},
		{
			name:    "tasks/list with invalid page size",
			method:  "POST",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksList, Params: json.RawMessage(`{"pageSize": 125}`), ID: "123"}),
			wantErr: a2a.ErrInvalidRequest,
		},
		{
			name:    "invalid ID",
			method:  "POST",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query, ID: false}),
			wantErr: a2a.ErrInvalidRequest,
		},
		{
			name:    "http get",
			method:  "GET",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query}),
			wantErr: a2a.ErrInvalidRequest,
		},
		{
			name:    "http delete",
			method:  "DELETE",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query}),
			wantErr: a2a.ErrInvalidRequest,
		},
		{
			name:    "http put",
			method:  "PUT",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query}),
			wantErr: a2a.ErrInvalidRequest,
		},
		{
			name:    "http patch",
			method:  "PATCH",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query}),
			wantErr: a2a.ErrInvalidRequest,
		},
		{
			name:    "wrong version",
			method:  "POST",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "99", Method: jsonrpc.MethodTasksGet, Params: query}),
			wantErr: a2a.ErrInvalidRequest,
		},
		{
			name:    "invalid method",
			method:  "POST",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: "calculate", Params: query}),
			wantErr: a2a.ErrMethodNotFound,
		},
		{
			name:    "no method in jsonrpcRequest",
			method:  "POST",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Params: query}),
			wantErr: a2a.ErrInvalidRequest,
		},
		{
			name:    "invalid params error",
			method:  "POST",
			request: mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: json.RawMessage("[]")}),
			wantErr: a2a.ErrInvalidParams,
		},
		{
			name:        "no version header",
			method:      "POST",
			request:     mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query}),
			wantErr:     a2a.ErrVersionNotSupported,
			omitVersion: true,
		},
		{
			name:        "version query parameter",
			method:      "POST",
			request:     mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query}),
			want:        want,
			omitVersion: true,
			urlQuery:    "?A2A-Version=1.0",
		},
		{
			name:    "trailing data after request",
			method:  "POST",
			request: append(mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query, ID: "123"}), []byte("TRAILING_GARBAGE")...),
			wantErr: a2a.ErrParseError,
		},
		{
			name:    "concatenated requests",
			method:  "POST",
			request: append(mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query, ID: "123"}), mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query, ID: "124"})...),
			wantErr: a2a.ErrParseError,
		},
		{
			name:    "trailing whitespace is accepted",
			method:  "POST",
			request: append(mustMarshal(t, jsonrpc.ServerRequest{JSONRPC: "2.0", Method: jsonrpc.MethodTasksGet, Params: query, ID: "123"}), []byte("\n\t ")...),
			want:    want,
		},
	}

	store := testutil.NewTestTaskStoreWithConfig(&taskstore.InMemoryStoreConfig{
		Authenticator: auth,
	}).WithTasks(t, task)
	reqHandler := NewHandler(&mockAgentExecutor{}, WithTaskStore(store))
	server := httptest.NewServer(NewJSONRPCHandler(reqHandler))
	t.Cleanup(server.Close)

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			req, err := http.NewRequestWithContext(ctx, tc.method, server.URL+tc.urlQuery, bytes.NewBuffer(tc.request))
			if err != nil {
				t.Errorf("http.NewRequestWithContext() error = %v", err)
			}
			if !tc.omitVersion {
				req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))
			}
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("client.Do() error = %v", err)
			}
			defer func() {
				if err := resp.Body.Close(); err != nil {
					t.Errorf("resp.Body.Close() error = %v", err)
				}
			}()
			if resp.StatusCode != 200 {
				t.Errorf("resp.StatusCode = %d, want 200", resp.StatusCode)
			}
			var payload jsonrpc.ServerResponse
			if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
				t.Errorf("decoder.Decode() error = %v", err)
			}
			if tc.wantErr != nil {
				if payload.Error == nil {
					t.Errorf("payload.Error = nil, want %v", tc.wantErr)
				}
				if !errors.Is(jsonrpc.FromJSONRPCError(payload.Error), tc.wantErr) {
					t.Errorf("payload.Error = %v, want %v", jsonrpc.FromJSONRPCError(payload.Error), tc.wantErr)
				}
			} else {
				if payload.Error != nil {
					t.Errorf("payload.Error = %v, want nil", jsonrpc.FromJSONRPCError(payload.Error))
				}
				if diff := cmp.Diff(tc.want, payload.Result); diff != "" {
					t.Errorf("payload.Result = %v, want %v", payload.Result, tc.want)
				}
			}
		})
	}
}

func TestJSONRPC_StreamingKeepAlive(t *testing.T) {
	agentTimeout := 20 * time.Millisecond
	testCases := []struct {
		name        string
		option      TransportOption
		wantEnabled bool
	}{
		{
			name:   "default disabled", // TODO: change default for 1.0
			option: nil,
		},
		{
			name:   "zero for disabled",
			option: WithTransportKeepAlive(0),
		},
		{
			name:   "negative for disabled",
			option: WithTransportKeepAlive(-1),
		},
		{
			name:        "positive for enabled",
			option:      WithTransportKeepAlive(5 * time.Millisecond),
			wantEnabled: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()

			mockExecutor := &mockAgentExecutor{
				ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) {
						time.Sleep(agentTimeout)
						if !yield(a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("test message")), nil) {
							return
						}
					}
				},
			}

			opts := []TransportOption{}
			if tc.option != nil {
				opts = append(opts, tc.option)
			}
			reqHandler := NewHandler(mockExecutor)
			server := httptest.NewServer(NewJSONRPCHandler(reqHandler, opts...))
			defer server.Close()

			request := jsonrpc.ServerRequest{
				JSONRPC: "2.0",
				Method:  jsonrpc.MethodMessageStream,
				Params: mustMarshal(t, &a2a.SendMessageRequest{
					Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hello")),
				}),
				ID: 1,
			}

			req, err := http.NewRequestWithContext(ctx, "POST", server.URL, bytes.NewBuffer(mustMarshal(t, request)))
			if err != nil {
				t.Fatalf("http.NewRequestWithContext() error = %v", err)
			}
			req.Header.Set("Accept", sse.ContentEventStream)
			req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("client.Do() error = %v", err)
			}
			defer func() { _ = resp.Body.Close() }()

			scanner := bufio.NewScanner(resp.Body)
			var keepAlives int16
			for scanner.Scan() {
				line := scanner.Bytes()
				if string(line) == ": keep-alive" {
					keepAlives++
					break
				}
			}
			if err := scanner.Err(); err != nil {
				t.Fatalf("scanner.Err() = %v, want nil", err)
			}
			if tc.wantEnabled && keepAlives == 0 {
				t.Error("keep-alive enabled but none received")
			}
			if !tc.wantEnabled && keepAlives > 0 {
				t.Errorf("keep-alive disabled but received %d", keepAlives)
			}
		})
	}
}

func TestJSONRPC_DeletePushConfigResponse(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name      string
		deleteErr error
		want      jsonrpc.ServerResponse
	}{
		{
			name: "success",
			want: jsonrpc.ServerResponse{JSONRPC: "2.0", ID: "delete-1", Result: struct{}{}},
		},
		{
			name:      "delete error",
			deleteErr: a2a.ErrInternalError,
			want:      jsonrpc.ServerResponse{JSONRPC: "2.0", ID: "delete-1", Error: jsonrpc.ToJSONRPCError(a2a.ErrInternalError)},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			taskID := a2a.NewTaskID()
			config := &a2a.PushConfig{ID: "config-1", URL: "https://example.com/push"}
			store := testutil.NewTestTaskStore().WithTasks(t, &a2a.Task{ID: taskID})
			pushStore := testutil.NewTestPushConfigStore().WithConfigs(t, taskID, config)
			if tc.deleteErr != nil {
				pushStore.SetDeleteError(tc.deleteErr)
			}
			pushSender := testutil.NewTestPushSender(t).SetSendPushError(nil)
			reqHandler := NewHandler(
				&mockAgentExecutor{},
				WithTaskStore(store),
				WithPushNotifications(pushStore, pushSender),
			)
			handler := NewJSONRPCHandler(reqHandler)

			params := mustMarshal(t, &a2a.DeleteTaskPushConfigRequest{TaskID: taskID, ID: config.ID})
			request := jsonrpc.ServerRequest{
				JSONRPC: "2.0",
				Method:  jsonrpc.MethodPushConfigDelete,
				Params:  params,
				ID:      "delete-1",
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", bytes.NewReader(mustMarshal(t, request)))
			req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))
			rw := httptest.NewRecorder()
			handler.ServeHTTP(rw, req)

			want := mustUnmarshal(t, mustMarshal(t, tc.want))
			got := mustUnmarshal(t, rw.Body.Bytes())
			ignoreTimestamp := cmpopts.IgnoreMapEntries(func(k string, _ any) bool {
				return k == "timestamp"
			})
			if diff := cmp.Diff(want, got, ignoreTimestamp); diff != "" {
				t.Fatalf("handler.ServeHTTP() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestJSONRPC_StreamingErrors(t *testing.T) {
	t.Parallel()
	msg := a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("first"))

	testCases := []struct {
		name            string
		events          iter.Seq2[a2a.Event, error]
		acceptHeader    string
		wantContentType string
		wantEvents      []a2a.Event
		wantErr         error
	}{
		{
			name: "error before first event",
			events: func(yield func(a2a.Event, error) bool) {
				yield(nil, a2a.ErrUnsupportedOperation)
			},
			acceptHeader:    "text/event-stream, application/json",
			wantContentType: "application/json",
			wantErr:         a2a.ErrUnsupportedOperation,
		},
		{
			name: "error before first event but json not accepted",
			events: func(yield func(a2a.Event, error) bool) {
				yield(nil, a2a.ErrUnsupportedOperation)
			},
			acceptHeader:    "text/event-stream",
			wantContentType: sse.ContentEventStream,
			wantErr:         a2a.ErrUnsupportedOperation,
		},
		{
			name: "error after first event",
			events: func(yield func(a2a.Event, error) bool) {
				if !yield(msg, nil) {
					return
				}
				yield(nil, a2a.ErrTaskNotFound)
			},
			acceptHeader:    "application/json, text/event-stream",
			wantContentType: sse.ContentEventStream,
			wantEvents:      []a2a.Event{msg},
			wantErr:         a2a.ErrTaskNotFound,
		},
		{
			name:            "no events",
			events:          func(yield func(a2a.Event, error) bool) {},
			acceptHeader:    "application/json, text/event-stream",
			wantContentType: sse.ContentEventStream,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()

			mockHandler := &mockRequestHandler{
				subscribeToTaskFunc: func(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
					return tc.events
				},
			}
			server := httptest.NewServer(NewJSONRPCHandler(mockHandler))
			defer server.Close()

			request := jsonrpc.ServerRequest{
				JSONRPC: "2.0",
				Method:  jsonrpc.MethodTasksResubscribe,
				Params: mustMarshal(t, &a2a.SubscribeToTaskRequest{
					ID: "task-123",
				}),
				ID: "1",
			}

			req, err := http.NewRequestWithContext(ctx, "POST", server.URL, bytes.NewBuffer(mustMarshal(t, request)))
			if err != nil {
				t.Fatalf("http.NewRequestWithContext() error = %v", err)
			}
			req.Header.Set("Accept", tc.acceptHeader)
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("client.Do() error = %v", err)
			}
			defer func() {
				if err := resp.Body.Close(); err != nil {
					t.Errorf("resp.Body.Close() error = %v", err)
				}
			}()

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("resp.StatusCode = %d, want %d", resp.StatusCode, http.StatusOK)
			}
			if resp.Header.Get("Content-Type") != tc.wantContentType {
				t.Fatalf("resp.Header.Get(\"Content-Type\") = %q, want %q", resp.Header.Get("Content-Type"), tc.wantContentType)
			}

			if tc.wantContentType != sse.ContentEventStream {
				var payload jsonrpc.ClientResponse
				if err := utils.DecodeJSON(resp.Body, &payload); err != nil {
					t.Fatalf("utils.DecodeJSON() error = %v, want valid JSON-RPC response", err)
				}
				if err := jsonrpc.FromJSONRPCError(payload.Error); !errors.Is(err, tc.wantErr) {
					t.Fatalf("jsonrpc.FromJSONRPCError(payload.Error) = %v, want %v", jsonrpc.FromJSONRPCError(payload.Error), tc.wantErr)
				}
				return
			}

			var gotEvents []a2a.Event
			var gotErr error
			for data, err := range sse.ParseDataStream(resp.Body) {
				if err != nil {
					t.Fatalf("sse.ParseDataStream() error = %v, want valid SSE stream", err)
				}
				var payload jsonrpc.ClientResponse
				if err := json.Unmarshal(data, &payload); err != nil {
					t.Fatalf("json.Unmarshal() error = %v, want valid JSON-RPC response", err)
				}
				if err := jsonrpc.FromJSONRPCError(payload.Error); err != nil {
					gotErr = err
					continue
				}
				var sr a2a.StreamResponse
				if err := json.Unmarshal(payload.Result, &sr); err != nil {
					t.Fatalf("json.Unmarshal() error = %v, want valid JSON-RPC response", err)
				}
				gotEvents = append(gotEvents, sr.Event)
			}
			if diff := cmp.Diff(tc.wantEvents, gotEvents); diff != "" {
				t.Fatalf("SubscribeToTasks() wrong result (-want +got)\n%s", diff)
			}
			if !errors.Is(gotErr, tc.wantErr) {
				t.Fatalf("SubscribeToTasks() wrong error = %v, want %v", gotErr, tc.wantErr)
			}
		})
	}
}

func mustMarshal(t *testing.T, data any) []byte {
	t.Helper()
	body, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	return body
}

func mustUnmarshal(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	return result
}

func TestJSONRPC_ListTasksFilterValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		params     string
		wantStatus a2a.TaskState
		wantErr    bool
	}{
		{name: "unknown status", params: `{"status":"BOGUS"}`, wantErr: true},
		{name: "lowercase status", params: `{"status":"task_state_working"}`, wantErr: true},
		{name: "negative history length", params: `{"historyLength":-5}`, wantErr: true},
		{name: "omitted filters", params: `{}`},
		{name: "explicit unspecified status", params: `{"status":"TASK_STATE_UNSPECIFIED"}`},
		{name: "known status and zero history length", params: `{"status":"TASK_STATE_WORKING","historyLength":0}`, wantStatus: a2a.TaskStateWorking},
		{name: "known status and positive history length", params: `{"status":"TASK_STATE_COMPLETED","historyLength":5}`, wantStatus: a2a.TaskStateCompleted},
		{name: "other filters preserved", params: `{"tenant":"tenant","contextId":"context","status":"TASK_STATE_WORKING","pageSize":5,"pageToken":"next","historyLength":2,"statusTimestampAfter":"2026-11-14T00:00:00Z","includeArtifacts":true}`, wantStatus: a2a.TaskStateWorking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var captured *a2a.ListTasksRequest
			handler := NewJSONRPCHandler(&mockRequestHandler{
				listTasksFunc: func(_ context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
					captured = req
					return &a2a.ListTasksResponse{}, nil
				},
			})
			req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"jsonrpc":"2.0","id":"test","method":"ListTasks","params":`+tc.params+`}`))
			req.Header.Set("Content-Type", "application/json")
			rw := httptest.NewRecorder()
			handler.ServeHTTP(rw, req)
			var response jsonrpc.ClientResponse
			if err := json.Unmarshal(rw.Body.Bytes(), &response); err != nil {
				t.Fatalf("json.Unmarshal() error = %v, want nil", err)
			}
			if tc.wantErr {
				if got := jsonrpc.FromJSONRPCError(response.Error); !errors.Is(got, a2a.ErrInvalidParams) {
					t.Fatalf("handler.ServeHTTP() error = %v, want %v", got, a2a.ErrInvalidParams)
				}
				if captured != nil {
					t.Fatal("handler.ListTasks() called for invalid filters")
				}
				return
			}
			if response.Error != nil {
				t.Fatalf("handler.ServeHTTP() error = %v, want nil", response.Error)
			}
			var want a2a.ListTasksRequest
			if err := json.Unmarshal([]byte(tc.params), &want); err != nil {
				t.Fatalf("json.Unmarshal() error = %v, want nil", err)
			}
			want.Status = tc.wantStatus
			if diff := cmp.Diff(&want, captured); diff != "" {
				t.Fatalf("handler.ListTasks() wrong request (-want +got) diff = %s", diff)
			}
		})
	}
}
