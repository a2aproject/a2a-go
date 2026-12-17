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
	"iter"
	"net"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	a2agrpc "github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/testutil/testexecutor"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

type v11RequestHandler struct {
	a2asrv.RequestHandler
}

func (h v11RequestHandler) setV11(ctx context.Context) context.Context {
	if callCtx, ok := a2asrv.CallContextFrom(ctx); ok {
		callCtx.ProtocolVersion = a2a.Version11
	}
	return ctx
}

func (h v11RequestHandler) GetTask(ctx context.Context, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	return h.RequestHandler.GetTask(h.setV11(ctx), req)
}

func (h v11RequestHandler) ListTasks(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	return h.RequestHandler.ListTasks(h.setV11(ctx), req)
}

func (h v11RequestHandler) SendMessage(ctx context.Context, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	return h.RequestHandler.SendMessage(h.setV11(ctx), req)
}

func (h v11RequestHandler) SendStreamingMessage(ctx context.Context, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	return h.RequestHandler.SendStreamingMessage(h.setV11(ctx), req)
}

func (h v11RequestHandler) SendLiveMessage(ctx context.Context, input iter.Seq2[*a2a.StreamRequest, error]) iter.Seq2[a2a.Event, error] {
	return h.RequestHandler.SendLiveMessage(h.setV11(ctx), input)
}

func startV11Server(t *testing.T, handler a2asrv.RequestHandler, transport a2a.TransportProtocol, caps a2a.AgentCapabilities) (*a2aclient.Client, *a2a.AgentInterface, []a2aclient.FactoryOption) {
	t.Helper()
	ctx := t.Context()
	wrapped := v11RequestHandler{handler}
	var iface *a2a.AgentInterface
	var opts []a2aclient.FactoryOption

	switch transport {
	case a2a.TransportProtocolHTTPJSON:
		server := httptest.NewServer(a2asrv.NewRESTHandler(wrapped))
		t.Cleanup(server.Close)
		iface = &a2a.AgentInterface{URL: server.URL, ProtocolBinding: a2a.TransportProtocolHTTPJSON, ProtocolVersion: a2a.Version11}
		opts = append(opts, a2aclient.WithCompatTransport(a2a.Version11, a2a.TransportProtocolHTTPJSON, a2aclient.TransportFactoryFn(func(_ context.Context, _ *a2a.AgentCard, ep *a2a.AgentInterface) (a2aclient.Transport, error) {
			u, err := url.Parse(ep.URL)
			if err != nil {
				return nil, err
			}
			return a2aclient.NewRESTTransport(u, nil), nil
		})))
	case a2a.TransportProtocolJSONRPC:
		server := httptest.NewServer(a2asrv.NewJSONRPCHandler(wrapped))
		t.Cleanup(server.Close)
		iface = &a2a.AgentInterface{URL: server.URL, ProtocolBinding: a2a.TransportProtocolJSONRPC, ProtocolVersion: a2a.Version11}
		opts = append(opts, a2aclient.WithCompatTransport(a2a.Version11, a2a.TransportProtocolJSONRPC, a2aclient.TransportFactoryFn(func(_ context.Context, _ *a2a.AgentCard, ep *a2a.AgentInterface) (a2aclient.Transport, error) {
			return a2aclient.NewJSONRPCTransport(ep.URL, nil), nil
		})))
	case a2a.TransportProtocolGRPC:
		lis := bufconn.Listen(1024 * 1024)
		s := grpc.NewServer()
		a2agrpc.NewHandler(wrapped).RegisterWith(s)
		go func() {
			if err := s.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
				t.Errorf("gRPC server error = %v", err)
			}
		}()
		t.Cleanup(s.Stop)
		iface = &a2a.AgentInterface{URL: "passthrough:///bufnet", ProtocolBinding: a2a.TransportProtocolGRPC, ProtocolVersion: a2a.Version11}
		dialOpts := []grpc.DialOption{
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.Dial() }),
		}
		opts = append(opts,
			a2agrpc.WithGRPCTransport(dialOpts...),
			a2aclient.WithCompatTransport(a2a.Version11, a2a.TransportProtocolGRPC, a2aclient.TransportFactoryFn(func(_ context.Context, _ *a2a.AgentCard, ep *a2a.AgentInterface) (a2aclient.Transport, error) {
				conn, err := grpc.NewClient(ep.URL, dialOpts...)
				if err != nil {
					return nil, err
				}
				return a2agrpc.NewGRPCTransport(conn), nil
			})),
		)
	default:
		t.Fatalf("unsupported transport: %v", transport)
	}

	card := &a2a.AgentCard{
		SupportedInterfaces: []*a2a.AgentInterface{iface},
		Capabilities:        caps,
	}
	client, err := a2aclient.NewFromCard(ctx, card, opts...)
	if err != nil {
		t.Fatalf("a2aclient.NewFromCard() error = %v", err)
	}
	t.Cleanup(func() {
		if err := client.Destroy(); err != nil {
			t.Errorf("client.Destroy() error = %v", err)
		}
	})
	return client, iface, opts
}

func TestUserArtifacts_E2E(t *testing.T) {
	t.Parallel()
	transports := []a2a.TransportProtocol{
		a2a.TransportProtocolJSONRPC,
		a2a.TransportProtocolHTTPJSON,
		a2a.TransportProtocolGRPC,
	}
	caps := a2a.AgentCapabilities{Streaming: true, UserArtifacts: true}

	for _, transport := range transports {
		t.Run(string(transport)+"/create_chunk_collaborate_and_compat", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := taskstore.NewInMemory(&taskstore.InMemoryStoreConfig{
				Authenticator: func(context.Context) (string, error) { return "test", nil },
			})
			executor := &testexecutor.TestAgentExecutor{
				ExecuteFn: func(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) {
						if execCtx.Message != nil && execCtx.Message.Parts[0].Text() == "direct" {
							yield(a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("direct-reply")), nil)
							return
						}
						if execCtx.StoredTask == nil {
							if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
								return
							}
							agentArt := a2a.NewArtifactUpdateEvent(execCtx, "agent-doc", a2a.NewTextPart("draft"))
							agentArt.Append = false
							if !yield(agentArt, nil) {
								return
							}
						}
						yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, nil), nil)
					}
				},
			}
			handler := a2asrv.NewHandler(executor, a2asrv.WithTaskStore(store), a2asrv.WithUserArtifacts(a2asrv.UserArtifactsConfig{}))
			client, iface, opts := startV11Server(t, handler, transport, caps)

			directResp, err := client.SendMessage(ctx, &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("direct")),
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
					Generation: 99,
					Artifact:   &a2a.Artifact{ID: "ephemeral", Parts: a2a.ContentParts{a2a.NewTextPart("tmp")}},
				}},
			})
			if err != nil {
				t.Fatalf("client.SendMessage(direct) error = %v, want nil", err)
			}
			if _, ok := directResp.(*a2a.Message); !ok {
				t.Fatalf("directResp = %T, want *a2a.Message", directResp)
			}
			listed, err := client.ListTasks(ctx, &a2a.ListTasksRequest{})
			if err != nil {
				t.Fatalf("client.ListTasks() error = %v, want nil", err)
			}
			if len(listed.Tasks) != 0 {
				t.Fatalf("client.ListTasks() = %d tasks, want 0 tasks for direct message", len(listed.Tasks))
			}

			created, err := client.SendMessage(ctx, &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("start")),
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
					Generation: 42,
					Artifact:   &a2a.Artifact{ID: "user-doc", Parts: a2a.ContentParts{a2a.NewTextPart("part1")}},
				}},
			})
			if err != nil {
				t.Fatalf("client.SendMessage(create) error = %v, want nil", err)
			}
			task, ok := created.(*a2a.Task)
			if !ok {
				t.Fatalf("created = %T, want *a2a.Task", created)
			}
			if len(task.Artifacts) != 2 {
				t.Fatalf("len(task.Artifacts) = %d, want 2", len(task.Artifacts))
			}
			if task.Artifacts[0].ID != "user-doc" || task.Artifacts[0].Role != a2a.RoleUser || task.Artifacts[0].StartGeneration == 0 || task.Artifacts[0].UpdatedAt == nil {
				t.Fatalf("task.Artifacts[0] = %+v, want user-doc ROLE_USER with generation and timestamp", task.Artifacts[0])
			}
			if task.Artifacts[1].ID != "agent-doc" || task.Artifacts[1].Role != a2a.RoleAgent {
				t.Fatalf("task.Artifacts[1] = %+v, want agent-doc ROLE_AGENT", task.Artifacts[1])
			}

			var streamEvents []a2a.Event
			for ev, err := range client.SendStreamingMessage(ctx, &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
					{
						TaskID:    task.ID,
						Append:    true,
						LastChunk: true,
						Artifact:  &a2a.Artifact{ID: "user-doc", Parts: a2a.ContentParts{a2a.NewTextPart("part2")}},
					},
					{
						TaskID:   task.ID,
						Append:   false,
						Artifact: &a2a.Artifact{ID: "agent-doc", Parts: a2a.ContentParts{a2a.NewTextPart("edited-by-user")}},
					},
				},
			}) {
				if err != nil {
					t.Fatalf("client.SendStreamingMessage() error = %v, want nil", err)
				}
				streamEvents = append(streamEvents, ev)
			}
			var gotArtifacts []*a2a.TaskArtifactUpdateEvent
			for _, ev := range streamEvents {
				if art, ok := ev.(*a2a.TaskArtifactUpdateEvent); ok {
					gotArtifacts = append(gotArtifacts, art)
				}
			}
			if len(gotArtifacts) != 2 {
				t.Fatalf("streamed artifact events = %d, want 2", len(gotArtifacts))
			}
			if gotArtifacts[0].Artifact.Role != a2a.RoleUser || gotArtifacts[1].Artifact.Role != a2a.RoleAgent {
				t.Fatalf("streamed roles = (%v, %v), want (ROLE_USER, ROLE_AGENT)", gotArtifacts[0].Artifact.Role, gotArtifacts[1].Artifact.Role)
			}

			updated, err := client.GetTask(ctx, &a2a.GetTaskRequest{ID: task.ID})
			if err != nil {
				t.Fatalf("client.GetTask() error = %v, want nil", err)
			}
			if updated.Artifacts[0].EndGeneration <= updated.Artifacts[0].StartGeneration {
				t.Fatalf("user-doc generations = (%d..%d), want EndGeneration > StartGeneration", updated.Artifacts[0].StartGeneration, updated.Artifacts[0].EndGeneration)
			}
			wantUserParts := a2a.ContentParts{a2a.NewTextPart("part1"), a2a.NewTextPart("part2")}
			if diff := cmp.Diff(wantUserParts, updated.Artifacts[0].Parts); diff != "" {
				t.Fatalf("user-doc parts wrong result (-want +got) diff = %s", diff)
			}
			if updated.Artifacts[1].Role != a2a.RoleAgent || updated.Artifacts[1].Parts[0].Text() != "edited-by-user" {
				t.Fatalf("agent-doc after replacement = %+v, want ROLE_AGENT with replaced parts", updated.Artifacts[1])
			}

			v10Iface := &a2a.AgentInterface{URL: iface.URL, ProtocolBinding: iface.ProtocolBinding, ProtocolVersion: a2a.Version10}
			v10Client, err := a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{v10Iface}, opts...)
			if err != nil {
				t.Fatalf("a2aclient.NewFromEndpoints(v1.0) error = %v", err)
			}
			t.Cleanup(func() {
				if err := v10Client.Destroy(); err != nil {
					t.Errorf("v10Client.Destroy() error = %v", err)
				}
			})
			v10Task, err := v10Client.GetTask(ctx, &a2a.GetTaskRequest{ID: task.ID})
			if err != nil {
				t.Fatalf("v10Client.GetTask() error = %v, want nil", err)
			}
			for i, a := range v10Task.Artifacts {
				if a.Role != a2a.RoleUnspecified {
					t.Fatalf("v10Task.Artifacts[%d].Role = %q, want empty", i, a.Role)
				}
			}
		})

		t.Run(string(transport)+"/disallow_collaboration_and_disabled", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			executor := &testexecutor.TestAgentExecutor{
				ExecuteFn: func(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) {
						if execCtx.StoredTask == nil {
							if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
								return
							}
							art := a2a.NewArtifactUpdateEvent(execCtx, "agent-doc", a2a.NewTextPart("v1"))
							art.Append = false
							if !yield(art, nil) {
								return
							}
						}
						yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, nil), nil)
					}
				},
			}
			handler := a2asrv.NewHandler(executor, a2asrv.WithUserArtifacts(a2asrv.UserArtifactsConfig{DisallowCollaboration: true}))
			client, _, _ := startV11Server(t, handler, transport, caps)

			res, err := client.SendMessage(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))})
			if err != nil {
				t.Fatalf("client.SendMessage() error = %v, want nil", err)
			}
			task := res.(*a2a.Task)
			_, err = client.SendMessage(ctx, &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
					TaskID:   task.ID,
					Artifact: &a2a.Artifact{ID: "agent-doc", Parts: a2a.ContentParts{a2a.NewTextPart("edit")}},
				}},
			})
			if !errors.Is(err, a2a.ErrInvalidParams) {
				t.Fatalf("client.SendMessage(collab disallowed) error = %v, want %v", err, a2a.ErrInvalidParams)
			}

			disabledHandler := a2asrv.NewHandler(executor)
			_, disabledIface, disabledOpts := startV11Server(t, disabledHandler, transport, a2a.AgentCapabilities{Streaming: true})
			endpointClient, err := a2aclient.NewFromEndpoints(ctx, []*a2a.AgentInterface{disabledIface}, disabledOpts...)
			if err != nil {
				t.Fatalf("a2aclient.NewFromEndpoints() error = %v", err)
			}
			t.Cleanup(func() {
				if err := endpointClient.Destroy(); err != nil {
					t.Errorf("endpointClient.Destroy() error = %v", err)
				}
			})
			_, err = endpointClient.SendMessage(ctx, &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
					Artifact: &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{a2a.NewTextPart("x")}},
				}},
			})
			if !errors.Is(err, a2a.ErrUnsupportedOperation) {
				t.Fatalf("endpointClient.SendMessage(disabled) error = %v, want %v", err, a2a.ErrUnsupportedOperation)
			}

			if transport == a2a.TransportProtocolGRPC {
				liveSession, err := endpointClient.SendLiveMessage(ctx, a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))))
				if err != nil {
					t.Fatalf("endpointClient.SendLiveMessage() error = %v, want nil", err)
				}
				defer liveSession.Close()
				next, stop := iter.Pull2(liveSession.Events())
				defer stop()
				for range 3 {
					if _, evErr, ok := next(); evErr != nil || !ok {
						t.Fatalf("liveSession.Events() error = (%v, %v), want opening events", evErr, ok)
					}
				}
				if err := liveSession.Send(ctx, &a2a.SendMessageRequest{
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
						Artifact: &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{a2a.NewTextPart("x")}},
					}},
				}); err != nil {
					t.Fatalf("liveSession.Send(disabled) error = %v, want nil", err)
				}
				seEv, seErr, seOK := next()
				if seErr != nil || !seOK {
					t.Fatalf("liveSession.Events() stream error = (%v, %v, %v), want *a2a.StreamError", seEv, seErr, seOK)
				}
				se, ok := seEv.(*a2a.StreamError)
				if !ok || !errors.Is(se.Err, a2a.ErrUnsupportedOperation) || se.ReferenceID != "a1" {
					t.Fatalf("liveSession stream error = %+v, want ErrUnsupportedOperation with ReferenceID %q", seEv, "a1")
				}
			}
		})

		t.Run(string(transport)+"/live_and_live_input", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var mu sync.Mutex
			var gotInputArtifacts []*a2a.TaskArtifactUpdateEvent
			executor := &testexecutor.TestAgentExecutor{
				ExecuteFn: func(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) {
						if execCtx.StoredTask == nil {
							if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
								return
							}
						}
						if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
							return
						}
						for in := range execCtx.Inputs.All(ctx) {
							mu.Lock()
							gotInputArtifacts = append(gotInputArtifacts, in.ArtifactUpdates...)
							mu.Unlock()
							yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
							return
						}
					}
				},
			}
			handler := a2asrv.NewHandler(executor, a2asrv.WithLiveInput(), a2asrv.WithUserArtifacts(a2asrv.UserArtifactsConfig{}))
			client, _, _ := startV11Server(t, handler, transport, caps)

			session, err := client.SendLiveMessage(ctx, &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("start")),
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
					Artifact: &a2a.Artifact{ID: "init-doc", Parts: a2a.ContentParts{a2a.NewTextPart("v1")}},
				}},
			}})
			if err != nil {
				t.Fatalf("client.SendLiveMessage() error = %v, want nil", err)
			}
			defer session.Close()

			next, stop := iter.Pull2(session.Events())
			defer stop()

			first, err, ok := next()
			if err != nil || !ok {
				t.Fatalf("session.Events() first = (%v, %v, %v), want Task", first, err, ok)
			}
			task, ok := first.(*a2a.Task)
			if !ok || len(task.Artifacts) != 1 || task.Artifacts[0].ID != "init-doc" || task.Artifacts[0].Role != a2a.RoleUser {
				t.Fatalf("opening event = %+v, want Task with init-doc ROLE_USER", first)
			}

			ev, err, ok := next()
			if err != nil || !ok {
				t.Fatalf("session.Events() working = (%v, %v, %v), want working status", ev, err, ok)
			}

			badReq := &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
					Append:   true,
					Artifact: &a2a.Artifact{ID: "missing-doc", Parts: a2a.ContentParts{a2a.NewTextPart("bad")}},
				}},
			}
			if transport == a2a.TransportProtocolGRPC {
				if err := session.Send(ctx, badReq); err != nil {
					t.Fatalf("session.Send(invalid) error = %v, want nil (in-band StreamError)", err)
				}
				seEv, seErr, seOK := next()
				if seErr != nil || !seOK {
					t.Fatalf("session.Events() stream error = (%v, %v, %v), want *a2a.StreamError", seEv, seErr, seOK)
				}
				se, ok := seEv.(*a2a.StreamError)
				if !ok || !errors.Is(se.Err, a2a.ErrInvalidParams) || se.ReferenceID != "missing-doc" {
					t.Fatalf("stream error = %+v, want ErrInvalidParams with ReferenceID %q", seEv, "missing-doc")
				}
			} else {
				if err := session.Send(ctx, badReq); !errors.Is(err, a2a.ErrInvalidParams) {
					t.Fatalf("session.Send(invalid) error = %v, want %v", err, a2a.ErrInvalidParams)
				}
			}

			if err := session.Send(ctx, &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
					Append:    true,
					LastChunk: true,
					Artifact:  &a2a.Artifact{ID: "init-doc", Parts: a2a.ContentParts{a2a.NewTextPart("v2")}},
				}},
			}); err != nil {
				t.Fatalf("session.Send() error = %v, want nil", err)
			}

			var rest []string
			for ev, err, ok := next(); ok; ev, err, ok = next() {
				if err != nil {
					t.Fatalf("session.Events() error = %v, want nil", err)
				}
				switch v := ev.(type) {
				case *a2a.TaskArtifactUpdateEvent:
					rest = append(rest, string(v.Artifact.ID)+":"+string(v.Artifact.Role)+":"+v.Artifact.Parts[0].Text())
				case *a2a.TaskStatusUpdateEvent:
					rest = append(rest, string(v.Status.State))
				}
			}
			want := []string{"init-doc:ROLE_USER:v2", "TASK_STATE_COMPLETED"}
			if diff := cmp.Diff(want, rest); diff != "" {
				t.Fatalf("live events wrong result (-want +got) diff = %s", diff)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(gotInputArtifacts) != 1 || gotInputArtifacts[0].Artifact.ID != "init-doc" || gotInputArtifacts[0].Artifact.Role != a2a.RoleUser || gotInputArtifacts[0].Generation == 0 {
				t.Fatalf("gotInputArtifacts = %+v, want [init-doc ROLE_USER stamped]", gotInputArtifacts)
			}
		})
	}
}
