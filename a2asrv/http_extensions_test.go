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
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

func TestHTTP_ActivatedExtensions(t *testing.T) {
	t.Parallel()
	transports := []struct {
		name       string
		handler    func(RequestHandler, ...TransportOption) http.Handler
		unaryPath  string
		unaryBody  string
		streamPath string
		streamBody string
	}{
		{"JSONRPC", NewJSONRPCHandler, "/", `{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"task"}}`, "/", `{"jsonrpc":"2.0","id":1,"method":"SendStreamingMessage","params":{"message":{"messageId":"one","role":"ROLE_USER","parts":[{"text":"hi"}]}}}`},
		{"REST", NewRESTHandler, "/tasks/task", "", "/message:stream", `{"message":{"messageId":"one","role":"ROLE_USER","parts":[{"text":"hi"}]}}`},
	}
	for _, transport := range transports {
		for _, mode := range []string{"unary", "stream", "error"} {
			for _, activate := range []bool{false, true} {
				name := transport.name + "/" + mode + "/ignored"
				if activate {
					name = transport.name + "/" + mode + "/activated"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					mark := func(ctx context.Context) {
						if activate {
							extensions, ok := ExtensionsFrom(ctx)
							if !ok {
								t.Fatal("ExtensionsFrom() = _, false, want true")
							}
							for _, uri := range []string{"urn:one", "urn:two", "urn:one"} {
								extensions.Activate(&a2a.AgentExtension{URI: uri})
							}
						}
					}
					handler := &mockHandler{
						GetTaskFn: func(ctx context.Context, _ *a2a.GetTaskRequest) (*a2a.Task, error) {
							mark(ctx)
							if mode == "error" {
								return nil, a2a.ErrTaskNotFound
							}
							return &a2a.Task{ID: "task"}, nil
						},
						SendStreamingMessageFn: func(ctx context.Context, _ *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
							return func(yield func(a2a.Event, error) bool) {
								mark(ctx)
								yield(a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("done")), nil)
							}
						},
					}
					method, path, body := http.MethodPost, transport.unaryPath, transport.unaryBody
					if transport.name == "REST" {
						method = http.MethodGet
					}
					if mode == "stream" {
						method, path, body = http.MethodPost, transport.streamPath, transport.streamBody
					}
					request := httptest.NewRequest(method, path, strings.NewReader(body))
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set(a2a.SvcParamExtensions, "urn:one,urn:two,urn:ignored")
					recorder := httptest.NewRecorder()
					transport.handler(handler).ServeHTTP(recorder, request)
					response := recorder.Result()
					if err := response.Body.Close(); err != nil {
						t.Fatalf("response.Body.Close() error = %v", err)
					}
					want := ""
					if activate {
						want = "urn:one,urn:two"
					}
					if got := response.Header.Get(a2a.SvcParamExtensions); got != want {
						t.Fatalf("response.Header.Get(A2A-Extensions) = %q, want %q; body = %s", got, want, recorder.Body.String())
					}
					if mode == "stream" && !strings.Contains(recorder.Body.String(), "done") {
						t.Fatalf("stream response = %q, want a done message", recorder.Body.String())
					}
				})
			}
		}
	}
}
