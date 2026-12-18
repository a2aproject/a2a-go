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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/jsonrpc"
	"github.com/a2aproject/a2a-go/v2/internal/rest"
	"github.com/a2aproject/a2a-go/v2/internal/sse"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
	"github.com/a2aproject/a2a-go/v2/log"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

func TestREST_SubscribeHead(t *testing.T) {
	t.Parallel()
	for _, tenant := range []string{"", "my-tenant"} {
		t.Run(tenant, func(t *testing.T) {
			t.Parallel()
			subscribed := false
			mock := &mockRequestHandler{
				subscribeToTaskFunc: func(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
					subscribed = true
					return func(yield func(a2a.Event, error) bool) {}
				},
			}
			handler := NewRESTHandler(mock)
			prefix := ""
			if tenant != "" {
				handler = NewTenantRESTHandler("/{*}", mock)
				prefix = "/" + tenant
			}
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodHead, prefix+"/tasks/test-id:subscribe", nil)
			handler.ServeHTTP(recorder, request)
			if subscribed {
				t.Fatal("SubscribeToTask() called for HEAD, want no subscription")
			}
			if got := recorder.Code; got != http.StatusMethodNotAllowed {
				t.Fatalf("HEAD status = %d, want %d", got, http.StatusMethodNotAllowed)
			}
			if got := recorder.Header().Get("Allow"); got != "GET, POST" {
				t.Fatalf("HEAD Allow = %q, want GET, POST", got)
			}
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				subscribed = false
				recorder = httptest.NewRecorder()
				handler.ServeHTTP(recorder, httptest.NewRequest(method, prefix+"/tasks/test-id:subscribe", nil))
				if !subscribed || recorder.Code != http.StatusOK {
					t.Fatalf("%s subscription = %v, status = %d, want true and 200", method, subscribed, recorder.Code)
				}
			}
			recorder = httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodHead, prefix+"/tasks/test-id", nil))
			if got := recorder.Code; got != http.StatusOK {
				t.Fatalf("HEAD task status = %d, want %d", got, http.StatusOK)
			}
		})
	}
}

func TestREST_RequestRouting(t *testing.T) {
	testCases := []struct {
		method string
		call   func(ctx context.Context, client *a2aclient.Client) (any, error)
	}{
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
			method: "GetTask",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.GetTask(ctx, &a2a.GetTaskRequest{ID: "test-id"})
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
				return client.CancelTask(ctx, &a2a.CancelTaskRequest{ID: "test-id"})
			},
		},
		{
			method: "SubscribeToTask",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return handleSingleItemSeq(client.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: "test-id"}))
			},
		},
		{
			method: "CreateTaskPushConfig",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.CreateTaskPushConfig(ctx, &a2a.PushConfig{TaskID: a2a.TaskID("test-id")})
			},
		},
		{
			method: "GetTaskPushConfig",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.GetTaskPushConfig(ctx, &a2a.GetTaskPushConfigRequest{TaskID: a2a.TaskID("test-id"), ID: "test-config-id"})
			},
		},
		{
			method: "ListTaskPushConfigs",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return client.ListTaskPushConfigs(ctx, &a2a.ListTaskPushConfigRequest{TaskID: a2a.TaskID("test-id")})
			},
		},
		{
			method: "DeleteTaskPushConfig",
			call: func(ctx context.Context, client *a2aclient.Client) (any, error) {
				return nil, client.DeleteTaskPushConfig(ctx, &a2a.DeleteTaskPushConfigRequest{TaskID: a2a.TaskID("test-id"), ID: "test-config-id"})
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
	lastCallCtx := make(chan *CallContext, 1)
	interceptor := &mockInterceptor{
		beforeFn: func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
			lastCallCtx <- callCtx
			return ctx, nil, nil
		},
	}

	reqHandler := NewHandler(
		&mockAgentExecutor{},
		WithCallInterceptors(interceptor),
		WithExtendedAgentCard(&a2a.AgentCard{}),
	)

	for _, tenant := range []string{"", "my-tenant"} {
		var transport http.Handler
		if tenant == "" {
			transport = NewRESTHandler(reqHandler)
		} else {
			transport = NewTenantRESTHandler("/{*}", reqHandler)
		}
		server := httptest.NewServer(transport)
		t.Cleanup(server.Close)

		for _, tc := range testCases {
			name := tc.method
			if tenant != "" {
				name += " (with tenant)"
			}
			t.Run(name, func(t *testing.T) {
				iface := a2a.NewAgentInterface(server.URL, a2a.TransportProtocolHTTPJSON)
				if tenant != "" {
					iface.Tenant = tenant
				}
				client, err := a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{iface})
				if err != nil {
					t.Fatalf("a2aclient.NewFromEndpoints() error = %v", err)
				}
				_, _ = tc.call(ctx, client)
				select {
				case callCtx := <-lastCallCtx:
					if callCtx.Tenant() != tenant {
						t.Fatalf("callCtx.Tenant() = %q, want %q", callCtx.Tenant(), tenant)
					}
					if callCtx.Method() != tc.method {
						t.Fatalf("callCtx.Method() = %q, want %q", callCtx.Method(), tc.method)
					}
				case <-time.After(1 * time.Second):
					t.Fatalf("Routing failed")
				}
			})
		}
	}
}

func TestREST_Validations(t *testing.T) {
	taskID := a2a.NewTaskID()
	config := a2a.PushConfig{
		ID:  "test-config-id",
		URL: "https://example.com/push",
	}
	task := &a2a.Task{ID: taskID}

	authenticator := func(ctx context.Context) (string, error) {
		return "TestUser", nil
	}

	methods := []string{"POST", "GET", "PUT", "DELETE", "PATCH"}

	testCases := []struct {
		name    string
		methods []string
		path    string
		body    any
	}{
		{
			name:    "SendMessage",
			methods: []string{http.MethodPost},
			path:    "/message:send",
			body:    a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("test"))},
		},
		{
			name:    "SendMessageStream",
			methods: []string{http.MethodPost},
			path:    "/message:stream",
			body:    a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("test"))},
		},
		{
			name:    "GetTask",
			methods: []string{http.MethodGet},
			path:    "/tasks/" + string(taskID),
		},
		{
			name:    "ListTasks",
			methods: []string{http.MethodGet},
			path:    "/tasks",
		},
		{
			name:    "ResubscribeToTask",
			methods: []string{http.MethodGet, http.MethodPost},
			path:    "/tasks/" + string(taskID) + ":subscribe",
		},
		{
			name:    "CancelTask",
			methods: []string{http.MethodPost},
			path:    "/tasks/" + string(taskID) + ":cancel",
		},
		{
			name:    "CreateAndListTaskPushConfig",
			methods: []string{http.MethodGet, http.MethodPost},
			path:    "/tasks/" + string(taskID) + "/pushNotificationConfigs",
			body:    &a2a.PushConfig{ID: "test-config-id", TaskID: taskID, URL: "https://example.com/push"},
		},
		{
			name:    "GetAndDeleteTaskPushConfig",
			methods: []string{http.MethodGet, http.MethodDelete},
			path:    "/tasks/" + string(taskID) + "/pushNotificationConfigs/" + config.ID,
		},
		{
			name:    "GetExtendedAgentCard",
			methods: []string{http.MethodGet},
			path:    "/extendedAgentCard",
		},
	}
	store := testutil.NewTestTaskStoreWithConfig(&taskstore.InMemoryStoreConfig{
		Authenticator: authenticator,
	}).WithTasks(t, task)
	pushstore := testutil.NewTestPushConfigStore()
	pushsender := testutil.NewTestPushSender(t).SetSendPushError(nil)
	mock := &mockAgentExecutor{
		ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				yield(a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("test message")), nil)
			}
		},
		CancelFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				yield(&a2a.Task{
					ID:     taskID,
					Status: a2a.TaskStatus{State: a2a.TaskStateCanceled},
				}, nil)
			}
		},
	}

	reqHandler := NewHandler(
		mock,
		WithTaskStore(store),
		WithPushNotifications(pushstore, pushsender),
		WithExtendedAgentCard(&a2a.AgentCard{}),
	)
	server := httptest.NewServer(NewRESTHandler(reqHandler))
	defer server.Close()

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range methods {
				t.Run(method, func(t *testing.T) {
					ctx := t.Context()
					var bodyBytes []byte
					if tc.body != nil {
						bodyBytes, _ = json.Marshal(tc.body)
					} else {
						bodyBytes = []byte("{}")
					}

					req, err := http.NewRequestWithContext(ctx, method, server.URL+tc.path, bytes.NewBuffer(bodyBytes))
					if err != nil {
						t.Fatalf("failed to create request: %v", err)
					}

					req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))

					resp, err := server.Client().Do(req)
					if err != nil {
						t.Fatalf("request failed: %v", err)
					}

					defer func() {
						if err := resp.Body.Close(); err != nil {
							t.Error(ctx, "failed to close http response body", err)
						}
					}()

					if slices.Contains(tc.methods, method) {
						// HAPPY PATH
						if resp.StatusCode != http.StatusOK {
							errBody, _ := io.ReadAll(resp.Body)
							t.Errorf("got %d want 200 OK for correct method %s. \nServer error details: %s", resp.StatusCode, method, string(errBody))
						}
					} else {
						// SAD PATH
						if resp.StatusCode == http.StatusOK {
							t.Errorf("got %v want non OK for wrong method %s, ", resp.StatusCode, method)
						}
					}
				})
			}
		})
	}
}

func TestREST_InvalidPayloads(t *testing.T) {
	method := http.MethodPost
	expectedErr := a2a.ErrParseError
	taskID := a2a.NewTaskID()
	// Without the trailing check these bodies reach the handler and fail there with another error.
	emptyRequest := `{}`

	testCases := []struct {
		name    string
		path    string
		payload string
	}{
		{
			name:    "SendMessage with invalid payload",
			path:    "/message:send",
			payload: "[]",
		},
		{
			name:    "SendMessageStream with invalid payload",
			path:    "/message:stream",
			payload: "[]",
		},
		{
			name:    "CreateTaskPushConfig with invalid payload",
			path:    "/tasks/" + string(taskID) + "/pushNotificationConfigs",
			payload: "[]",
		},
		{
			name:    "SendMessage with trailing data",
			path:    "/message:send",
			payload: emptyRequest + "TRAILING_GARBAGE",
		},
		{
			name:    "SendMessage with concatenated payloads",
			path:    "/message:send",
			payload: emptyRequest + emptyRequest,
		},
		{
			name:    "SendMessageStream with trailing data",
			path:    "/message:stream",
			payload: emptyRequest + "TRAILING_GARBAGE",
		},
		{
			name:    "SendMessageStream with concatenated payloads",
			path:    "/message:stream",
			payload: emptyRequest + emptyRequest,
		},
		{
			name:    "CreateTaskPushConfig with trailing data",
			path:    "/tasks/" + string(taskID) + "/pushNotificationConfigs",
			payload: `{"url":"https://example.com/push"}}`,
		},
		{
			name:    "CancelTask with invalid payload",
			path:    "/tasks/" + string(taskID) + ":cancel",
			payload: "[]",
		},
		{
			name:    "CancelTask with trailing data",
			path:    "/tasks/" + string(taskID) + ":cancel",
			payload: emptyRequest + "TRAILING_GARBAGE",
		},
	}

	reqHandler := NewHandler(&mockAgentExecutor{})
	server := httptest.NewServer(NewRESTHandler(reqHandler))
	defer server.Close()

	ctx := t.Context()
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(ctx, method, server.URL+tc.path, bytes.NewBufferString(tc.payload))
			if err != nil {
				t.Fatalf("failed to create request: %v", err)
			}
			req.Header.Set("Content-Type", "application/json")

			resp, err := server.Client().Do(req)

			if err != nil {
				t.Fatalf("request failed: %v", err)
			}

			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("got %d, want 400 Bad Request", resp.StatusCode)
			}

			if contentType := resp.Header.Get("Content-Type"); contentType != "application/json" {
				t.Errorf("got Content-Type %q, want application/json", contentType)
			}

			gotErr := rest.FromRESTError(resp)

			if !errors.Is(gotErr, expectedErr) {
				t.Errorf("got error %v, want %v", gotErr, expectedErr)
			}
		})
	}
}

func TestREST_ListTasksParseErrors(t *testing.T) {
	tests := []struct {
		name  string
		query string
	}{
		{
			name:  "invalid pageSize",
			query: "?pageSize=abc",
		},
		{
			name:  "invalid includeArtifacts",
			query: "?includeArtifacts=notbool",
		},
		{
			name:  "multiple invalid params",
			query: "?pageSize=abc&includeArtifacts=notbool",
		},
		{
			name:  "invalid historyLength",
			query: "?historyLength=not-an-int",
		},
		{
			name:  "invalid statusTimestampAfter",
			query: "?statusTimestampAfter=2024/01/01",
		},
	}

	auth := func(ctx context.Context) (string, error) { return "TestUser", nil }
	store := testutil.NewTestTaskStoreWithConfig(&taskstore.InMemoryStoreConfig{
		Authenticator: auth,
	})
	reqHandler := NewHandler(&mockAgentExecutor{}, WithTaskStore(store))
	server := httptest.NewServer(NewRESTHandler(reqHandler))
	t.Cleanup(server.Close)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()

			req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/tasks"+tc.query, nil)
			if err != nil {
				t.Fatalf("http.NewRequestWithContext() error = %v", err)
			}

			req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("server.Client().Do() error = %v", err)
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode == http.StatusOK {
				t.Fatalf("resp.StatusCode = %d, want non-200 for invalid query params", resp.StatusCode)
			}

			gotErr := rest.FromRESTError(resp)
			if !errors.Is(gotErr, a2a.ErrInvalidRequest) {
				t.Fatalf("rest.FromRESTError() = %v, want %v", gotErr, a2a.ErrInvalidRequest)
			}
		})
	}
}

func TestRESTTenantEscapedIdentifiers(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, template, path, tenant, taskID string
	}{
		{"task slash", "/{*}", "/tenant/tasks/task%2Fid", "tenant", "task/id"},
		{"tenant slash", "/{*}", "/tenant%2Fid/tasks/task", "tenant/id", "task"},
		{"escaped percent", "/{*}", "/tenant%252Fid/tasks/task%252Fid", "tenant%2Fid", "task%2Fid"},
		{"literal prefix", "/my location/{*}", "/my%20location/tenant/tasks/task%2Fid", "tenant", "task/id"},
		{"multi-segment tenant", "/{locations/*/projects/*}", "/locations/us%2Feast/projects/project/tasks/task%2Fid", "locations/us/east/projects/project", "task/id"},
		{"multi-segment tenant escaped as single segment", "/{locations/*/projects/*}", "/locations%2Fus%2Fprojects%2Fproject/tasks/task%2Fid", "locations/us/projects/project", "task/id"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got *a2a.GetTaskRequest
			handler := &mockRequestHandler{
				getTaskFunc: func(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
					got = req
					return &a2a.Task{ID: req.ID}, nil
				},
			}
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			originalURL := *req.URL
			recorder := httptest.NewRecorder()
			NewTenantRESTHandler(tt.template, handler).ServeHTTP(recorder, req)
			if recorder.Code != http.StatusOK {
				t.Fatalf("GetTask() status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body)
			}
			want := &a2a.GetTaskRequest{ID: a2a.TaskID(tt.taskID), Tenant: tt.tenant}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("GetTask() wrong request (-want +got) diff = %s", diff)
			}
			if diff := cmp.Diff(originalURL, *req.URL); diff != "" {
				t.Fatalf("request URL changed (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestRESTTenant(t *testing.T) {
	tid := a2a.NewTaskID()
	tests := []struct {
		name       string
		template   string
		path       string
		wantTenant string
		wantErr    bool
	}{
		{
			name:       "simple",
			template:   "/{*}",
			path:       "/my-tenant/tasks/" + string(tid),
			wantTenant: "my-tenant",
		},
		{
			name:       "complex with tenant",
			template:   "/locations/*/projects/{*}",
			path:       "/locations/us-central1/projects/my-project/tasks/" + string(tid),
			wantTenant: "my-project",
		},
		{
			name:       "multi-segment capture",
			template:   "{/locations/*/projects/*}",
			path:       "/locations/us-central1/projects/my-project/tasks/" + string(tid),
			wantTenant: "locations/us-central1/projects/my-project",
		},
		{
			name:       "trailing slash",
			template:   "/{*}",
			path:       "/my-tenant/tasks/" + string(tid),
			wantTenant: "my-tenant",
		},
		{
			name:     "no match",
			template: "/fixed/{*}",
			path:     "/other/my-tenant/tasks/" + string(tid),
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			gotTenant := ""
			task := &a2a.Task{ID: tid, ContextID: a2a.NewContextID()}
			store := testutil.NewTestTaskStore().WithTasks(t, task)
			interceptor := &testInterceptor{
				BeforeFn: func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
					gotTenant = callCtx.Tenant()
					return ctx, nil, nil
				},
			}
			handler := NewHandler(&mockAgentExecutor{}, WithTaskStore(store), WithCallInterceptors(interceptor))
			server := httptest.NewServer(NewTenantRESTHandler(tt.template, handler))
			defer server.Close()

			req, err := http.NewRequestWithContext(ctx, "GET", server.URL+tt.path, nil)
			if err != nil {
				t.Fatalf("http.NewRequestWithContext() error = %v", err)
			}

			req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("server.Client().Do() error = %v", err)
			}
			defer func() {
				if err := resp.Body.Close(); err != nil {
					t.Errorf("resp.Body.Close() error = %v", err)
				}
			}()

			if tt.wantErr && resp.StatusCode == http.StatusOK {
				t.Fatal("GetTask() error = nil, want to fail")
			}
			if tt.wantErr {
				return
			}
			if resp.StatusCode != http.StatusOK {
				errBody, _ := io.ReadAll(resp.Body)
				t.Errorf("got %d, want 200 OK. Error: %s", resp.StatusCode, string(errBody))
			}
			if gotTenant != tt.wantTenant {
				t.Errorf("got tenant %q, want %q", gotTenant, tt.wantTenant)
			}
		})
	}
}

type testInterceptor struct {
	PassthroughCallInterceptor
	BeforeFn func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error)
}

func TestREST_ServiceParams(t *testing.T) {
	ctx := t.Context()
	var gotAuth []string
	interceptor := &testInterceptor{
		BeforeFn: func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
			gotAuth, _ = callCtx.ServiceParams().Get("authorization")
			return ctx, nil, nil
		},
	}

	handler := NewHandler(&mockAgentExecutor{}, WithCallInterceptors(interceptor))
	server := httptest.NewServer(NewRESTHandler(handler))
	defer server.Close()

	req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/tasks/test-task", nil)
	if err != nil {
		t.Fatalf("http.NewRequestWithContext() error = %v", err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("server.Client().Do() error = %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			log.Error(ctx, "failed to close http response body", err)
		}
	}()

	if len(gotAuth) == 0 || gotAuth[0] != "Bearer test-token" {
		t.Errorf("ServiceParams[authorization] = %v, want [Bearer test-token]", gotAuth)
	}
}

func (i *testInterceptor) Before(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
	if i.BeforeFn != nil {
		return i.BeforeFn(ctx, callCtx, req)
	}
	return ctx, nil, nil
}

type mockRequestHandler struct {
	RequestHandler
	listTasksFunc       func(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error)
	getTaskFunc         func(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error)
	cancelTaskFunc      func(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error)
	subscribeToTaskFunc func(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error]
}

func (m *mockRequestHandler) ListTasks(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	if m.listTasksFunc != nil {
		return m.listTasksFunc(ctx, req)
	}
	return &a2a.ListTasksResponse{}, nil
}

func (m *mockRequestHandler) GetTask(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	if m.getTaskFunc != nil {
		return m.getTaskFunc(ctx, req)
	}
	return &a2a.Task{ID: req.ID}, nil
}

func (m *mockRequestHandler) CancelTask(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	if m.cancelTaskFunc != nil {
		return m.cancelTaskFunc(ctx, req)
	}
	return &a2a.Task{ID: req.ID, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}}, nil
}

func (m *mockRequestHandler) SubscribeToTask(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	if m.subscribeToTaskFunc != nil {
		return m.subscribeToTaskFunc(ctx, req)
	}
	return func(yield func(a2a.Event, error) bool) {
		yield(&a2a.Task{ID: req.ID}, nil)
	}
}

func TestREST_ListTasks_Success(t *testing.T) {
	var capturedReq *a2a.ListTasksRequest

	mock := &mockRequestHandler{
		listTasksFunc: func(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
			capturedReq = req
			return &a2a.ListTasksResponse{}, nil
		},
	}
	handler := NewRESTHandler(mock)

	testTime := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	endpoint := rest.MakeListTasksPath()

	query := url.Values{}
	query.Set("contextId", "ctx-999")
	query.Set("status", "TASK_STATE_WORKING")
	query.Set("pageSize", "50")
	query.Set("pageToken", "next-page-token")
	query.Set("historyLength", "100")
	query.Set("statusTimestampAfter", testTime.Format(time.RFC3339))
	query.Set("includeArtifacts", "true")

	reqUrl := endpoint + "?" + query.Encode()
	req := httptest.NewRequest(http.MethodGet, reqUrl, nil)
	rw := httptest.NewRecorder()

	handler.ServeHTTP(rw, req)

	if rw.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d. body: %s", rw.Code, rw.Body.String())
	}

	if capturedReq == nil {
		t.Fatal("expected request to be captured, but got nil")
	}

	intPtr := func(i int) *int { return &i }
	want := &a2a.ListTasksRequest{
		ContextID:            "ctx-999",
		Status:               a2a.TaskStateWorking,
		PageSize:             50,
		PageToken:            "next-page-token",
		IncludeArtifacts:     true,
		HistoryLength:        intPtr(100),
		StatusTimestampAfter: &testTime,
	}

	if diff := cmp.Diff(want, capturedReq); diff != "" {
		t.Fatalf("listTasks request mismatch (-want +got):\n%s", diff)
	}
}

func TestREST_ListTasks_ClientRoundtrip(t *testing.T) {
	t.Parallel()

	var capturedReq *a2a.ListTasksRequest
	mock := &mockRequestHandler{
		listTasksFunc: func(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
			capturedReq = req
			return &a2a.ListTasksResponse{}, nil
		},
	}
	server := httptest.NewServer(NewRESTHandler(mock))
	t.Cleanup(server.Close)

	iface := a2a.NewAgentInterface(server.URL, a2a.TransportProtocolHTTPJSON)
	client, err := a2aclient.NewFromEndpoints(t.Context(), []*a2a.AgentInterface{iface})
	if err != nil {
		t.Fatalf("a2aclient.NewFromEndpoints() error = %v, want nil", err)
	}

	cutoff := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	historyLength := 100
	req := &a2a.ListTasksRequest{
		ContextID:            "ctx-999",
		Status:               a2a.TaskStateWorking,
		PageSize:             50,
		PageToken:            "next-page-token",
		HistoryLength:        &historyLength,
		StatusTimestampAfter: &cutoff,
		IncludeArtifacts:     true,
	}
	if _, err := client.ListTasks(t.Context(), req); err != nil {
		t.Fatalf("client.ListTasks() error = %v, want nil", err)
	}
	if capturedReq == nil {
		t.Fatal("expected request to be captured, but got nil")
	}
	if diff := cmp.Diff(req, capturedReq); diff != "" {
		t.Fatalf("ListTasks() wrong result (-want +got) diff = %s", diff)
	}
}

func TestREST_GenerationAndView_ClientRoundtrip(t *testing.T) {
	t.Parallel()

	var gotGet *a2a.GetTaskRequest
	var gotList *a2a.ListTasksRequest
	var gotSub *a2a.SubscribeToTaskRequest
	task := &a2a.Task{ID: "task-1", ContextID: "ctx-1", Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}
	mock := &mockRequestHandler{
		getTaskFunc: func(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			gotGet = req
			return task, nil
		},
		listTasksFunc: func(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
			gotList = req
			return &a2a.ListTasksResponse{}, nil
		},
		subscribeToTaskFunc: func(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
			gotSub = req
			return func(yield func(a2a.Event, error) bool) { yield(task, nil) }
		},
	}
	server := httptest.NewServer(NewRESTHandler(mock))
	t.Cleanup(server.Close)

	iface := a2a.NewAgentInterface(server.URL, a2a.TransportProtocolHTTPJSON)
	client, err := a2aclient.NewFromEndpoints(t.Context(), []*a2a.AgentInterface{iface})
	if err != nil {
		t.Fatalf("a2aclient.NewFromEndpoints() error = %v, want nil", err)
	}

	getReq := &a2a.GetTaskRequest{ID: "task-1", CurrentGeneration: new(a2a.TaskGeneration(5)), View: a2a.TaskViewSummary}
	if _, err := client.GetTask(t.Context(), getReq); err != nil {
		t.Fatalf("client.GetTask() error = %v, want nil", err)
	}
	if diff := cmp.Diff(getReq, gotGet); diff != "" {
		t.Fatalf("GetTask() wrong result (-want +got) diff = %s", diff)
	}

	listReq := &a2a.ListTasksRequest{View: a2a.TaskViewFull}
	if _, err := client.ListTasks(t.Context(), listReq); err != nil {
		t.Fatalf("client.ListTasks() error = %v, want nil", err)
	}
	if diff := cmp.Diff(listReq, gotList); diff != "" {
		t.Fatalf("ListTasks() wrong result (-want +got) diff = %s", diff)
	}

	subReq := &a2a.SubscribeToTaskRequest{ID: "task-1", LastSeenGeneration: new(a2a.TaskGeneration(0))}
	for _, err := range client.SubscribeToTask(t.Context(), subReq) {
		if err != nil {
			t.Fatalf("client.SubscribeToTask() error = %v, want nil", err)
		}
	}
	if diff := cmp.Diff(subReq, gotSub); diff != "" {
		t.Fatalf("SubscribeToTask() wrong result (-want +got) diff = %s", diff)
	}
}

func TestREST_CancelTask_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		tenant  string
		body    string
		wantReq *a2a.CancelTaskRequest
	}{
		{
			name:    "empty body",
			wantReq: &a2a.CancelTaskRequest{ID: "task-123"},
		},
		{
			name:    "null body",
			body:    "null",
			wantReq: &a2a.CancelTaskRequest{ID: "task-123"},
		},
		{
			name:    "empty object",
			body:    "{}",
			wantReq: &a2a.CancelTaskRequest{ID: "task-123"},
		},
		{
			name:    "metadata",
			body:    `{"metadata":{"reason":"rest"}}`,
			wantReq: &a2a.CancelTaskRequest{ID: "task-123", Metadata: map[string]any{"reason": "rest"}},
		},
		{
			name:    "id from path wins",
			body:    `{"id":"task-456","metadata":{"reason":"rest"}}`,
			wantReq: &a2a.CancelTaskRequest{ID: "task-123", Metadata: map[string]any{"reason": "rest"}},
		},
		{
			name:    "tenant from path wins",
			tenant:  "my-tenant",
			body:    `{"tenant":"other-tenant","metadata":{"reason":"rest"}}`,
			wantReq: &a2a.CancelTaskRequest{ID: "task-123", Tenant: "my-tenant", Metadata: map[string]any{"reason": "rest"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var capturedReq *a2a.CancelTaskRequest
			mock := &mockRequestHandler{
				cancelTaskFunc: func(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
					capturedReq = req
					return &a2a.Task{ID: req.ID, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}}, nil
				},
			}
			handler, path := NewRESTHandler(mock), rest.MakeCancelTaskPath("task-123")
			if tc.tenant != "" {
				handler, path = NewTenantRESTHandler("/{*}", mock), "/"+tc.tenant+path
			}

			req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(tc.body))
			rw := httptest.NewRecorder()
			handler.ServeHTTP(rw, req)

			if rw.Code != http.StatusOK {
				t.Fatalf("POST %s status = %d, want %d, body: %s", path, rw.Code, http.StatusOK, rw.Body.String())
			}
			if diff := cmp.Diff(tc.wantReq, capturedReq); diff != "" {
				t.Fatalf("CancelTask() wrong request (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestREST_CancelTask_ClientRoundtrip(t *testing.T) {
	t.Parallel()

	var capturedReq *a2a.CancelTaskRequest
	mock := &mockRequestHandler{
		cancelTaskFunc: func(ctx context.Context, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
			capturedReq = req
			return &a2a.Task{ID: req.ID, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}}, nil
		},
	}
	server := httptest.NewServer(NewRESTHandler(mock))
	t.Cleanup(server.Close)

	iface := a2a.NewAgentInterface(server.URL, a2a.TransportProtocolHTTPJSON)
	client, err := a2aclient.NewFromEndpoints(t.Context(), []*a2a.AgentInterface{iface})
	if err != nil {
		t.Fatalf("a2aclient.NewFromEndpoints() error = %v, want nil", err)
	}

	req := &a2a.CancelTaskRequest{ID: "task-123", Metadata: map[string]any{"reason": "rest"}}
	if _, err := client.CancelTask(t.Context(), req); err != nil {
		t.Fatalf("client.CancelTask() error = %v, want nil", err)
	}
	if diff := cmp.Diff(req, capturedReq); diff != "" {
		t.Fatalf("CancelTask() wrong result (-want +got) diff = %s", diff)
	}
}

func TestREST_DeletePushConfigResponse(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name       string
		deleteErr  error
		wantStatus int
	}{
		{
			name:       "success",
			wantStatus: http.StatusOK,
		},
		{
			name:       "delete error",
			deleteErr:  a2a.ErrInternalError,
			wantStatus: http.StatusInternalServerError,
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
			handler := NewRESTHandler(reqHandler)

			path := rest.MakeDeletePushConfigPath(string(taskID), config.ID)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, path, nil)
			req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))
			rw := httptest.NewRecorder()
			handler.ServeHTTP(rw, req)

			if rw.Code != tc.wantStatus {
				t.Fatalf("DELETE %s status = %d, want %d, body: %s", path, rw.Code, tc.wantStatus, rw.Body.String())
			}
			var wantBody any = struct{}{}
			if tc.deleteErr != nil {
				wantBody = rest.ToRESTError(tc.deleteErr, taskID)
			}
			want := mustUnmarshal(t, mustMarshal(t, wantBody))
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

func TestREST_GetTask_Success(t *testing.T) {
	var capturedReq *a2a.GetTaskRequest

	mock := &mockRequestHandler{
		getTaskFunc: func(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			capturedReq = req
			return &a2a.Task{ID: req.ID}, nil
		},
	}

	server := httptest.NewServer(NewRESTHandler(mock))
	t.Cleanup(server.Close)

	intPtr := func(i int) *int { return &i }

	tests := []struct {
		name    string
		path    string
		wantReq *a2a.GetTaskRequest
	}{
		{
			name: "without historyLength",
			path: "/tasks/task-123",
			wantReq: &a2a.GetTaskRequest{
				ID:            "task-123",
				HistoryLength: nil,
			},
		},
		{
			name: "with historyLength",
			path: "/tasks/task-456?historyLength=50",
			wantReq: &a2a.GetTaskRequest{
				ID:            "task-456",
				HistoryLength: intPtr(50),
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			capturedReq = nil
			ctx := t.Context()

			req, err := http.NewRequestWithContext(ctx, "GET", server.URL+tc.path, nil)
			if err != nil {
				t.Fatalf("http.NewRequestWithContext() error = %v", err)
			}

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("server.Client().Do() error = %v", err)
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("expected HTTP 200, got %d", resp.StatusCode)
			}

			if capturedReq == nil {
				t.Fatal("expected request to be captured, but got nil")
			}

			if diff := cmp.Diff(tc.wantReq, capturedReq); diff != "" {
				t.Fatalf("getTask request mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestREST_ListTasks_StatusMapping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		status     string
		wantStatus a2a.TaskState
	}{
		{name: "known status", status: "TASK_STATE_WORKING", wantStatus: a2a.TaskStateWorking},
		{name: "unknown status", status: "BOGUS_STATE", wantStatus: a2a.TaskStateUnspecified},
		{name: "lowercase known status", status: "task_state_working", wantStatus: a2a.TaskStateUnspecified},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var capturedReq *a2a.ListTasksRequest
			mock := &mockRequestHandler{
				listTasksFunc: func(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
					capturedReq = req
					return &a2a.ListTasksResponse{}, nil
				},
			}
			handler := NewRESTHandler(mock)

			req := httptest.NewRequest(http.MethodGet, rest.MakeListTasksPath()+"?status="+tc.status, nil)
			rw := httptest.NewRecorder()
			handler.ServeHTTP(rw, req)

			if rw.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d. body: %s", rw.Code, http.StatusOK, rw.Body.String())
			}
			if capturedReq == nil {
				t.Fatal("capturedReq = nil, want non-nil")
			}
			if capturedReq.Status != tc.wantStatus {
				t.Fatalf("listTasks status = %q, want %q", capturedReq.Status, tc.wantStatus)
			}
		})
	}
}

func TestREST_VersionNegotiation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		header   string
		urlQuery string
		wantErr  error
	}{
		{name: "supported version header", header: "1.0"},
		{name: "no header", wantErr: a2a.ErrVersionNotSupported},
		{name: "unsupported version header", header: "99.0", wantErr: a2a.ErrVersionNotSupported},
		{name: "supported version query parameter", urlQuery: "?A2A-Version=1.0"},
		{name: "unsupported version query parameter", urlQuery: "?A2A-Version=99.0", wantErr: a2a.ErrVersionNotSupported},
		{name: "header takes precedence over query parameter", header: "99.0", urlQuery: "?A2A-Version=1.0", wantErr: a2a.ErrVersionNotSupported},
	}

	handler := &InterceptedHandler{Handler: &mockRequestHandler{}}
	server := httptest.NewServer(NewRESTHandler(handler))
	t.Cleanup(server.Close)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()

			req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+rest.MakeGetTaskPath("task-id")+tc.urlQuery, nil)
			if err != nil {
				t.Fatalf("http.NewRequestWithContext() error = %v", err)
			}
			if tc.header != "" {
				req.Header.Set(a2a.SvcParamVersion, tc.header)
			}

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("server.Client().Do() error = %v", err)
			}
			defer func() {
				if err := resp.Body.Close(); err != nil {
					t.Errorf("resp.Body.Close() error = %v", err)
				}
			}()
			if tc.wantErr == nil {
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
				}
			} else {
				if resp.StatusCode != http.StatusBadRequest {
					t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusBadRequest)
				}
				if err := rest.FromRESTError(resp); !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
			}
		})
	}
}

func TestREST_StreamingErrors(t *testing.T) {
	t.Parallel()
	msg := a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("first"))

	testCases := []struct {
		name            string
		events          iter.Seq2[a2a.Event, error]
		acceptHeader    string
		wantStatus      int
		wantContentType string
		wantEvents      []a2a.Event
		wantErr         error
	}{
		{
			name: "error before first event",
			events: func(yield func(a2a.Event, error) bool) {
				yield(nil, a2a.ErrTaskNotFound)
			},
			acceptHeader:    "text/event-stream, application/a2a+json",
			wantStatus:      http.StatusNotFound,
			wantContentType: "application/a2a+json",
			wantErr:         a2a.ErrTaskNotFound,
		},
		{
			name: "error before first event (accepts text/event-stream)",
			events: func(yield func(a2a.Event, error) bool) {
				yield(nil, a2a.ErrTaskNotFound)
			},
			acceptHeader:    sse.ContentEventStream,
			wantStatus:      http.StatusOK,
			wantContentType: sse.ContentEventStream,
			wantErr:         a2a.ErrTaskNotFound,
		},
		{
			name: "error after first event",
			events: func(yield func(a2a.Event, error) bool) {
				if !yield(msg, nil) {
					return
				}
				yield(nil, a2a.ErrTaskNotFound)
			},
			wantStatus:      http.StatusOK,
			wantContentType: sse.ContentEventStream,
			wantEvents:      []a2a.Event{msg},
			wantErr:         a2a.ErrTaskNotFound,
		},
		{
			name:            "no events",
			events:          func(yield func(a2a.Event, error) bool) {},
			wantStatus:      http.StatusOK,
			wantContentType: sse.ContentEventStream,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()

			mock := &mockRequestHandler{
				subscribeToTaskFunc: func(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
					return tc.events
				},
			}
			server := httptest.NewServer(NewRESTHandler(mock))
			t.Cleanup(server.Close)

			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+rest.MakeSubscribeTaskPath("test-id"), nil)
			if err != nil {
				t.Fatalf("http.NewRequestWithContext() error = %v", err)
			}
			req.Header.Set("Accept", tc.acceptHeader)

			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("server.Client().Do() error = %v", err)
			}
			defer func() {
				if err := resp.Body.Close(); err != nil {
					t.Errorf("resp.Body.Close() error = %v", err)
				}
			}()

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("resp.StatusCode = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			if got := resp.Header.Get("Content-Type"); got != tc.wantContentType {
				t.Fatalf("resp.Header.Get(\"Content-Type\") = %q, want %q", got, tc.wantContentType)
			}

			if tc.wantContentType != sse.ContentEventStream {
				if err := rest.FromRESTError(resp); !errors.Is(err, tc.wantErr) {
					t.Fatalf("rest.FromRESTError() error = %v, want %v", err, tc.wantErr)
				}
				return
			}

			var gotEvents []a2a.Event
			var gotErr error
			for data, err := range sse.ParseDataStream(resp.Body) {
				if err != nil {
					t.Fatalf("sse.ParseDataStream() error = %v", err)
				}
				event, err := rest.ParseStreamResponse(t.Context(), data)
				if err != nil {
					gotErr = err
					continue
				}
				gotEvents = append(gotEvents, event)
			}
			if diff := cmp.Diff(tc.wantEvents, gotEvents); diff != "" {
				t.Fatalf("rest.ParseStreamResponse() wrong result (-want +got) diff = %s", diff)
			}
			if !errors.Is(gotErr, tc.wantErr) {
				t.Fatalf("rest.ParseStreamResponse() error = %v, want %v", gotErr, tc.wantErr)
			}
		})
	}
}

func TestREST_NegotiateContentType(t *testing.T) {
	t.Parallel()

	mock := &mockRequestHandler{
		getTaskFunc: func(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
			if req.ID != "existing-task" {
				return nil, a2a.ErrTaskNotFound
			}
			return &a2a.Task{ID: req.ID}, nil
		},
	}

	server := httptest.NewServer(NewRESTHandler(mock))
	t.Cleanup(server.Close)

	tests := []struct {
		name            string
		path            string
		contentType     string
		accept          string
		wantContentType string
		wantStatus      int
	}{
		{
			name:            "empty Accept header",
			path:            "/tasks/existing-task",
			accept:          "",
			wantContentType: "application/json",
			wantStatus:      http.StatusOK,
		},
		{
			name:            "empty content-type header",
			path:            "/tasks/existing-task",
			accept:          "*/*",
			contentType:     "",
			wantContentType: "application/json",
			wantStatus:      http.StatusOK,
		},
		{
			name:            "json only",
			path:            "/tasks/existing-task",
			accept:          "application/json",
			wantContentType: "application/json",
			wantStatus:      http.StatusOK,
		},
		{
			name:            "a2a+json only",
			path:            "/tasks/existing-task",
			accept:          "application/a2a+json",
			wantContentType: "application/a2a+json",
			wantStatus:      http.StatusOK,
		},
		{
			name:            "a2a+json preferred",
			path:            "/tasks/existing-task",
			accept:          "application/a2a+json, application/json",
			wantContentType: "application/a2a+json",
			wantStatus:      http.StatusOK,
		},
		{
			name:            "fallback to json",
			path:            "/tasks/existing-task",
			accept:          "text/plain",
			wantContentType: "application/json",
			wantStatus:      http.StatusOK,
		},
		{
			name:            "*/* accept header",
			path:            "/tasks/existing-task",
			accept:          "*/*",
			wantContentType: "application/json",
			wantStatus:      http.StatusOK,
		},
		{
			name:            "empty accept with content-type",
			path:            "/tasks/existing-task",
			accept:          "",
			contentType:     "application/a2a+json",
			wantContentType: "application/a2a+json",
			wantStatus:      http.StatusOK,
		},
		{
			name:            "*/* accept with content-type",
			path:            "/tasks/existing-task",
			accept:          "*/*",
			contentType:     "application/a2a+json",
			wantContentType: "application/a2a+json",
			wantStatus:      http.StatusOK,
		},
		{
			name:            "text/event-stream accept header",
			path:            "/tasks/existing-task",
			accept:          "text/event-stream",
			wantContentType: "application/json",
			wantStatus:      http.StatusOK,
		},
		{
			name:            "error response a2a+json",
			path:            "/tasks/non-existing-task",
			accept:          "application/a2a+json, application/json, text/plain",
			wantContentType: "application/a2a+json",
			wantStatus:      http.StatusNotFound,
		},
		{
			name:            "error response json",
			path:            "/tasks/non-existing-task",
			accept:          "application/json",
			wantContentType: "application/json",
			wantStatus:      http.StatusNotFound,
		},
		{
			name:            "error response text plain",
			path:            "/tasks/non-existing-task",
			accept:          "text/plain",
			wantContentType: "application/json",
			wantStatus:      http.StatusNotFound,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()

			req, err := http.NewRequestWithContext(ctx, "GET", server.URL+tc.path, nil)
			if err != nil {
				t.Fatalf("http.NewRequestWithContext() error = %v", err)
			}
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("server.Client().Do() error = %v", err)
			}
			defer func() {
				if err := resp.Body.Close(); err != nil {
					t.Fatalf("resp.Body.Close() error = %v", err)
				}
			}()

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}

			if resp.Header.Get("Content-Type") != tc.wantContentType {
				t.Fatalf("response Content-Type = %q, want %q", resp.Header.Get("Content-Type"), tc.wantContentType)
			}
		})
	}
}

type v11SubscribeHandler struct{ RequestHandler }

func (h v11SubscribeHandler) SubscribeToTask(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	if callCtx, ok := CallContextFrom(ctx); ok {
		callCtx.ProtocolVersion = a2a.Version11
	}
	return h.RequestHandler.SubscribeToTask(ctx, req)
}

func TestSubscribeToTask_HTTPFlushesHeadersWhenSnapshotSkipped(t *testing.T) {
	t.Parallel()
	bindings := []struct {
		name       string
		newHandler func(RequestHandler) http.Handler
		newRequest func(ctx context.Context, baseURL string, taskID a2a.TaskID, gen a2a.TaskGeneration) (*http.Request, error)
	}{
		{
			name:       "REST",
			newHandler: func(h RequestHandler) http.Handler { return NewRESTHandler(h) },
			newRequest: func(ctx context.Context, baseURL string, taskID a2a.TaskID, gen a2a.TaskGeneration) (*http.Request, error) {
				u := fmt.Sprintf("%s/tasks/%s:subscribe?%s=%d", baseURL, taskID, rest.QueryLastSeenGeneration, gen)
				return http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			},
		},
		{
			name:       "JSON-RPC",
			newHandler: func(h RequestHandler) http.Handler { return NewJSONRPCHandler(h) },
			newRequest: func(ctx context.Context, baseURL string, taskID a2a.TaskID, gen a2a.TaskGeneration) (*http.Request, error) {
				body, err := json.Marshal(map[string]any{
					"jsonrpc": jsonrpc.Version,
					"id":      1,
					"method":  jsonrpc.MethodTasksResubscribe,
					"params":  &a2a.SubscribeToTaskRequest{ID: taskID, LastSeenGeneration: &gen},
				})
				if err != nil {
					return nil, err
				}
				return http.NewRequestWithContext(ctx, http.MethodPost, baseURL, bytes.NewReader(body))
			},
		},
	}

	for _, b := range bindings {
		for _, mode := range []struct {
			name    string
			cluster bool
		}{{name: "local"}, {name: "cluster", cluster: true}} {
			t.Run(b.name+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				release := make(chan struct{})
				executor := &mockAgentExecutor{
					ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
						return func(yield func(a2a.Event, error) bool) {
							if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
								return
							}
							if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
								return
							}
							select {
							case <-release:
							case <-ctx.Done():
								return
							}
							yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
						}
					},
				}

				store := testutil.NewTestTaskStore()
				handler := newLiveHandler(t, executor, mode.cluster, store)
				next, stop := iter.Pull2(handler.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{
					Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
				}))
				defer func() {
					close(release)
					for {
						if _, _, ok := next(); !ok {
							break
						}
					}
					stop()
				}()

				firstEv, err, ok := next()
				if !ok || err != nil {
					t.Fatalf("SendStreamingMessage() first event = (%v, %v, %v), want task", firstEv, err, ok)
				}
				taskID := firstEv.TaskInfo().TaskID
				if _, err, ok := next(); !ok || err != nil {
					t.Fatalf("SendStreamingMessage() working event = (%v, %v), want nil error", err, ok)
				}
				stored, err := store.Get(t.Context(), taskID)
				if err != nil {
					t.Fatalf("store.Get() error = %v, want nil", err)
				}

				srv := httptest.NewServer(b.newHandler(v11SubscribeHandler{handler}))
				defer srv.Close()

				reqCtx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
				defer cancel()

				httpReq, err := b.newRequest(reqCtx, srv.URL, taskID, stored.Task.Generation)
				if err != nil {
					t.Fatalf("newRequest() error = %v, want nil", err)
				}
				httpReq.Header.Set(a2a.SvcParamVersion, string(a2a.Version11))
				httpReq.Header.Set("Accept", sse.ContentEventStream+", "+rest.ContentJSON)

				resp, err := srv.Client().Do(httpReq)
				if err != nil {
					t.Fatalf("client.Do() error = %v, want nil", err)
				}
				defer func() {
					if err := resp.Body.Close(); err != nil {
						t.Errorf("resp.Body.Close() error = %v", err)
					}
				}()

				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
				}
				if got := resp.Header.Get("Content-Type"); got != sse.ContentEventStream {
					t.Fatalf("Content-Type = %q, want %q", got, sse.ContentEventStream)
				}
			})
		}
	}
}
