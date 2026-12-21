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
	"net"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2agrpc/v1"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
	"github.com/a2aproject/a2a-go/v2/internal/testutil/testexecutor"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// v11Handler serves SendLiveMessage as A2A 1.1, which the gRPC handler does not advertise yet.
type v11Handler struct {
	a2asrv.RequestHandler
}

func (h v11Handler) SendLiveMessage(ctx context.Context, uplink iter.Seq2[*a2a.StreamRequest, error]) iter.Seq2[a2a.Event, error] {
	if callCtx, ok := a2asrv.CallContextFrom(ctx); ok {
		callCtx.ProtocolVersion = a2a.Version11
	}
	return h.RequestHandler.SendLiveMessage(ctx, uplink)
}

func TestSendLiveMessage_GRPC(t *testing.T) {
	t.Parallel()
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
	for _, cluster := range []bool{false, true} {
		t.Run(fmt.Sprintf("cluster=%v", cluster), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			opts := []a2asrv.RequestHandlerOption{}
			if cluster {
				opts = append(opts, a2asrv.WithClusterMode(a2asrv.ClusterConfig{
					QueueManager: eventqueue.NewInMemoryManager(),
					WorkQueue:    workqueue.NewInMemory(nil),
					TaskStore:    testutil.NewTestTaskStore(),
				}))
			}
			client := startLiveGRPCServer(t, v11Handler{a2asrv.NewHandler(executor, opts...)})

			session, err := client.SendLiveMessage(ctx, a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))))
			if err != nil {
				t.Fatalf("client.SendLiveMessage() error = %v, want nil", err)
			}
			next, stop := iter.Pull2(session.Events())
			defer stop()
			recv := func(n int) []string {
				t.Helper()
				var got []string
				for range n {
					event, err, ok := next()
					if err != nil || !ok {
						t.Fatalf("session.Events() = (%v, %v, %v), want an event", event, err, ok)
					}
					got = append(got, describeLiveEvent(event))
				}
				return got
			}
			send := func(msg *a2a.Message) {
				t.Helper()
				if err := session.Send(ctx, &a2a.SendMessageRequest{Message: msg}); err != nil {
					t.Fatalf("session.Send() error = %v, want nil", err)
				}
			}

			if diff := cmp.Diff([]string{"task TASK_STATE_SUBMITTED", "status TASK_STATE_INPUT_REQUIRED"}, recv(2)); diff != "" {
				t.Fatalf("session.Events() wrong result (-want +got) diff = %s", diff)
			}
			otherTask := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("other"))
			otherTask.ID, otherTask.TaskID = "m2", "other-task"
			send(otherTask)
			if diff := cmp.Diff([]string{"error m2 invalid params"}, recv(1)); diff != "" {
				t.Fatalf("session.Events() wrong result (-want +got) diff = %s", diff)
			}
			send(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")))
			if diff := cmp.Diff([]string{"message done", "status TASK_STATE_COMPLETED"}, recv(2)); diff != "" {
				t.Fatalf("session.Events() wrong result (-want +got) diff = %s", diff)
			}
			if event, err, ok := next(); ok {
				t.Fatalf("session.Events() = (%v, %v), want the stream to end", event, err)
			}
		})
	}
}

func TestSendLiveMessage_GRPCCloseSend(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	release := make(chan struct{})
	executor := testexecutor.FromFunction(func(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
				return
			}
			for range execCtx.Inputs.All(ctx) {
				<-release
				yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
				return
			}
		}
	})
	client := startLiveGRPCServer(t, v11Handler{a2asrv.NewHandler(executor, a2asrv.WithLiveInput())})

	session, err := client.SendLiveMessage(ctx, a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))))
	if err != nil {
		t.Fatalf("client.SendLiveMessage() error = %v, want nil", err)
	}
	go func() {
		if err := session.Send(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done"))}); err != nil {
			t.Errorf("session.Send() error = %v, want nil", err)
		}
		if err := session.CloseSend(); err != nil {
			t.Errorf("session.CloseSend() error = %v, want nil", err)
		}
	}()

	var got []string
	for event, err := range session.Events() {
		if err != nil {
			t.Fatalf("session.Events() error = %v, want nil", err)
		}
		if got = append(got, describeLiveEvent(event)); len(got) == 2 {
			close(release)
		}
	}
	want := []string{"task TASK_STATE_SUBMITTED", "message done", "status TASK_STATE_COMPLETED"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("session.Events() wrong result (-want +got) diff = %s", diff)
	}
}

func describeLiveEvent(event a2a.Event) string {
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

func startLiveGRPCServer(t *testing.T, handler a2asrv.RequestHandler) *a2aclient.Client {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	s := grpc.NewServer()
	a2agrpc.NewHandler(handler).RegisterWith(s)
	go func() {
		if err := s.Serve(lis); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("gRPC server error = %v", err)
		}
	}()
	t.Cleanup(s.Stop)
	card := &a2a.AgentCard{
		SupportedInterfaces: []*a2a.AgentInterface{{
			URL:             "passthrough:///bufnet",
			ProtocolBinding: a2a.TransportProtocolGRPC,
			ProtocolVersion: a2a.Version11,
		}},
		Capabilities: a2a.AgentCapabilities{Streaming: true},
	}
	grpcTransport := a2aclient.TransportFactoryFn(func(ctx context.Context, card *a2a.AgentCard, iface *a2a.AgentInterface) (a2aclient.Transport, error) {
		conn, err := grpc.NewClient(iface.URL,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) { return lis.Dial() }),
		)
		if err != nil {
			return nil, err
		}
		return a2agrpc.NewGRPCTransport(conn), nil
	})
	client, err := a2aclient.NewFromCard(t.Context(), card, a2aclient.WithCompatTransport(a2a.Version11, a2a.TransportProtocolGRPC, grpcTransport))
	if err != nil {
		t.Fatalf("a2aclient.NewFromCard() error = %v", err)
	}
	t.Cleanup(func() {
		if err := client.Destroy(); err != nil {
			t.Errorf("client.Destroy() error = %v", err)
		}
	})
	return client
}
