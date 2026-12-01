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

package a2asrv

import (
	"context"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/internal/jsonrpc"
	"go.uber.org/goleak"
)

func TestSSE_PanicAfterClientDisconnectDoesNotLeak(t *testing.T) {
	testCases := []struct {
		name          string
		createHandler func(RequestHandler) http.Handler
		createRequest func(context.Context) *http.Request
	}{
		{
			name: "jsonrpc",
			createHandler: func(rh RequestHandler) http.Handler {
				return NewJSONRPCHandler(rh)
			},
			createRequest: func(ctx context.Context) *http.Request {
				body := fmt.Sprintf(`{"jsonrpc":"2.0","id":"1","method":%q,"params":{"id":"task-1"}}`, jsonrpc.MethodTasksResubscribe)
				req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(ctx)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))
				return req
			},
		},
		{
			name: "rest",
			createHandler: func(rh RequestHandler) http.Handler {
				return NewRESTHandler(rh)
			},
			createRequest: func(ctx context.Context) *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/tasks/task-1:subscribe", nil).WithContext(ctx)
				req.Header.Set(a2a.SvcParamVersion, string(a2a.Version))
				return req
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

			entered := make(chan struct{})
			release := make(chan struct{})
			mock := &mockRequestHandler{
				subscribeToTaskFunc: func(ctx context.Context, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) {
						close(entered)
						<-release // stay parked until the client has "disconnected"
						panic("boom")
					}
				},
			}
			handler := tc.createHandler(mock)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req := tc.createRequest(ctx)
			served := make(chan struct{})
			go func() {
				handler.ServeHTTP(httptest.NewRecorder(), req)
				close(served)
			}()
			select {
			case <-entered:
			case <-served:
				t.Fatal("ServeHTTP returned before subscribing to task")
			}
			cancel()       // client disconnect -> main select loop returns
			<-served       // the panicChan reader is now gone
			close(release) // the streaming goroutine panics into an unread panicChan
		})
	}
}
