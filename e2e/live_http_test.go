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

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
	"github.com/a2aproject/a2a-go/v2/internal/testutil/testexecutor"
)

type httpLiveV11Handler struct {
	a2asrv.RequestHandler
}

func (h httpLiveV11Handler) SendLiveMessage(ctx context.Context, input iter.Seq2[*a2a.StreamRequest, error]) iter.Seq2[a2a.Event, error] {
	if callCtx, ok := a2asrv.CallContextFrom(ctx); ok {
		callCtx.ProtocolVersion = a2a.Version11
	}
	return h.RequestHandler.SendLiveMessage(ctx, input)
}

func newHTTPLiveHandler(cluster bool) a2asrv.RequestHandler {
	executor := testexecutor.FromFunction(func(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			if execCtx.StoredTask == nil && !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
				return
			}
			state := a2a.TaskStateInputRequired
			if execCtx.Message.Parts[0].Text() == "done" {
				state = a2a.TaskStateCompleted
			}
			yield(a2a.NewStatusUpdateEvent(execCtx, state, nil), nil)
		}
	})
	opts := []a2asrv.RequestHandlerOption{}
	if cluster {
		opts = append(opts, a2asrv.WithClusterMode(a2asrv.ClusterConfig{
			QueueManager: eventqueue.NewInMemoryManager(),
			WorkQueue:    workqueue.NewInMemory(nil),
			TaskStore:    testutil.NewTestTaskStore(),
		}))
	}
	return httpLiveV11Handler{a2asrv.NewHandler(executor, opts...)}
}

func TestSendLiveMessage_HTTP(t *testing.T) {
	t.Parallel()
	bindings := map[a2a.TransportProtocol]struct {
		server func(a2asrv.RequestHandler, ...a2asrv.TransportOption) http.Handler
		client func(serverURL string) (a2aclient.Transport, error)
	}{
		a2a.TransportProtocolJSONRPC: {a2asrv.NewJSONRPCHandler, func(u string) (a2aclient.Transport, error) { return a2aclient.NewJSONRPCTransport(u, nil), nil }},
		a2a.TransportProtocolHTTPJSON: {a2asrv.NewRESTHandler, func(u string) (a2aclient.Transport, error) {
			parsed, err := url.Parse(u)
			return a2aclient.NewRESTTransport(parsed, nil), err
		}},
	}
	for binding, transport := range bindings {
		for _, cluster := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s cluster=%v", binding, cluster), func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				server := httptest.NewServer(transport.server(newHTTPLiveHandler(cluster)))
				t.Cleanup(server.Close)
				card := &a2a.AgentCard{
					SupportedInterfaces: []*a2a.AgentInterface{{URL: server.URL, ProtocolBinding: binding, ProtocolVersion: a2a.Version11}},
					Capabilities:        a2a.AgentCapabilities{Streaming: true},
				}
				factory := a2aclient.TransportFactoryFn(func(ctx context.Context, card *a2a.AgentCard, iface *a2a.AgentInterface) (a2aclient.Transport, error) {
					return transport.client(iface.URL)
				})
				client, err := a2aclient.NewFromCard(ctx, card, a2aclient.WithCompatTransport(a2a.Version11, binding, factory))
				if err != nil {
					t.Fatalf("a2aclient.NewFromCard() error = %v", err)
				}

				session, err := client.SendLiveMessage(ctx, a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))))
				if err != nil {
					t.Fatalf("client.SendLiveMessage() error = %v, want nil", err)
				}
				next, stop := iter.Pull2(session.Events())
				defer stop()
				var got []string
				var last a2a.TaskGeneration
				var taskID a2a.TaskID
				recv := func() string {
					t.Helper()
					event, err, ok := next()
					if err != nil || !ok {
						t.Fatalf("session.Events() = (%v, %v, %v), want an event", event, err, ok)
					}
					if taskID == "" {
						taskID = event.TaskInfo().TaskID
					}
					if gen := httpLiveEventGeneration(event); gen != 0 {
						if gen <= last {
							t.Fatalf("session.Events() generation = %d after %d, want increasing", gen, last)
						}
						last = gen
					}
					got = append(got, describeHTTPLiveEvent(event))
					return got[len(got)-1]
				}
				recvUntil := func(state a2a.TaskState) {
					t.Helper()
					for got := recv(); !strings.HasSuffix(got, string(state)); got = recv() {
						if strings.HasPrefix(got, "error") {
							t.Fatalf("session.Events() = %q, want %s", got, state)
						}
					}
				}

				recvUntil(a2a.TaskStateInputRequired)
				otherTask := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("other"))
				otherTask.TaskID = "other-task"
				if err := session.Send(ctx, &a2a.SendMessageRequest{Message: otherTask}); !errors.Is(err, a2a.ErrInvalidParams) {
					t.Fatalf("session.Send() error = %v, want %v", err, a2a.ErrInvalidParams)
				}
				stale := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("stale"))
				stale.ID = "m2"
				staleReq := &a2a.SendMessageRequest{Message: stale, Config: &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(100))}}
				if err := session.Send(ctx, staleReq); !errors.Is(err, a2a.ErrTaskGenerationMismatch) {
					t.Fatalf("session.Send() error = %v, want %v", err, a2a.ErrTaskGenerationMismatch)
				}
				staleOpen := *stale
				staleOpen.TaskID = taskID
				staleOpenReq := &a2a.StreamRequest{Request: &a2a.SendMessageRequest{Message: &staleOpen, Config: staleReq.Config}}
				staleSession, err := client.SendLiveMessage(ctx, staleOpenReq)
				if err != nil {
					t.Fatalf("client.SendLiveMessage() error = %v, want nil", err)
				}
				var staleErr error
				for event, err := range staleSession.Events() {
					if err == nil {
						t.Fatalf("staleSession.Events() = (%v, nil), want error %v", event, a2a.ErrTaskGenerationMismatch)
					}
					staleErr = err
				}
				if !errors.Is(staleErr, a2a.ErrTaskGenerationMismatch) {
					t.Fatalf("staleSession.Events() error = %v, want %v", staleErr, a2a.ErrTaskGenerationMismatch)
				}
				if err := session.Send(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done"))}); err != nil {
					t.Fatalf("session.Send() error = %v, want nil", err)
				}
				recvUntil(a2a.TaskStateCompleted)
				if event, err, ok := next(); ok {
					t.Fatalf("session.Events() = (%v, %v), want the stream to end after %v", event, err, got)
				}
			})
		}
	}
}

func httpLiveEventGeneration(event a2a.Event) a2a.TaskGeneration {
	switch e := event.(type) {
	case *a2a.Task:
		return e.Generation
	case *a2a.TaskStatusUpdateEvent:
		return e.Generation
	case *a2a.TaskArtifactUpdateEvent:
		return e.Generation
	case *a2a.TaskMessageUpdateEvent:
		return e.Generation
	}
	return 0
}

func describeHTTPLiveEvent(event a2a.Event) string {
	switch e := event.(type) {
	case *a2a.Task:
		return "task " + string(e.Status.State)
	case *a2a.TaskStatusUpdateEvent:
		return "status " + string(e.Status.State)
	case *a2a.TaskMessageUpdateEvent:
		return "message " + e.Message.Parts[0].Text()
	case *a2a.StreamError:
		if errors.Is(e.Err, a2a.ErrInvalidParams) {
			return "error " + e.ReferenceID + " invalid params"
		}
		return fmt.Sprintf("error %s %v", e.ReferenceID, e.Err)
	default:
		return fmt.Sprintf("%T", e)
	}
}
