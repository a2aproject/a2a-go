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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/limiter"
	"github.com/a2aproject/a2a-go/v2/a2asrv/push"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/jsonrpc"
	"github.com/a2aproject/a2a-go/v2/internal/sse"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
	"github.com/google/go-cmp/cmp"
)

// newLiveAgent replies to "done" with a completed state and to any other message with an input-required state.
func newLiveAgent() *mockAgentExecutor {
	return &mockAgentExecutor{CancelFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCanceled, nil), nil)
		}
	}, ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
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
	}}
}

func newLiveHandler(t *testing.T, executor AgentExecutor, cluster bool, store taskstore.Store, opts ...RequestHandlerOption) RequestHandler {
	t.Helper()
	if cluster {
		opts = append(opts, WithClusterMode(ClusterConfig{
			QueueManager: newCleanableQueueManager(t),
			WorkQueue:    testutil.NewInMemoryWorkQueue(),
			TaskStore:    store,
		}))
	} else {
		opts = append(opts, WithTaskStore(store))
	}
	return NewHandler(executor, opts...)
}

type liveCluster string

const (
	noCluster        liveCluster = "local"
	inProcessCluster liveCluster = "in-process cluster"
	pullCluster      liveCluster = "pull cluster"
	pushCluster      liveCluster = "push cluster"
)

func newLiveInputHandler(t *testing.T, executor AgentExecutor, cluster liveCluster, store *testutil.TestTaskStore, opts ...RequestHandlerOption) RequestHandler {
	t.Helper()
	opts = append(opts, WithLiveInput())
	queues := newCleanableQueueManager(t)
	withQueue := func(queue workqueue.Queue) []RequestHandlerOption {
		return append(slices.Clone(opts), WithClusterMode(ClusterConfig{QueueManager: queues, WorkQueue: queue, TaskStore: store}))
	}
	switch cluster {
	case inProcessCluster:
		return NewHandler(executor, withQueue(workqueue.NewInMemory(nil))...)
	case pullCluster:
		inputs := testutil.NewInputQueue()
		t.Cleanup(inputs.Close)
		NewHandler(executor, withQueue(workqueue.NewPullQueue(inputs, nil))...)
		return NewHandler(executor, withQueue(workqueue.NewPullQueue(inputs.WriteOnly(), nil))...)
	case pushCluster:
		var pushFn workqueue.HandlerFn
		var wg sync.WaitGroup
		t.Cleanup(wg.Wait)
		writer := workqueue.WriterFunc(func(ctx context.Context, p *workqueue.Payload) (a2a.TaskID, error) {
			wg.Add(1)
			go func(ctx context.Context) {
				defer wg.Done()
				for {
					if _, err := pushFn(ctx, p); !errors.Is(err, workqueue.ErrConcurrencyLimitExceeded) {
						return
					}
					select {
					case <-time.After(time.Millisecond):
					case <-ctx.Done():
						return
					}
				}
			}(context.WithoutCancel(ctx))
			return p.TaskID, nil
		})
		var workerQueue workqueue.Queue
		workerQueue, pushFn = workqueue.NewPushQueueWithConfig(writer, &workqueue.PushQueueConfig{RoutedInput: true})
		NewHandler(executor, withQueue(workerQueue)...)
		frontendQueue, _ := workqueue.NewPushQueueWithConfig(writer, &workqueue.PushQueueConfig{RoutedInput: true})
		return NewHandler(executor, withQueue(frontendQueue)...)
	default:
		return newLiveHandler(t, executor, false, store, opts...)
	}
}

// liveStream sends requests to SendLiveMessage and reads its events one at a time.
type liveStream struct {
	t        *testing.T
	callCtx  *CallContext
	requests chan *a2a.StreamRequest
	next     func() (a2a.Event, error, bool)
}

func openLiveStream(t *testing.T, handler RequestHandler, first *a2a.StreamRequest) *liveStream {
	t.Helper()
	return openLiveStreamWithContext(t, t.Context(), handler, first)
}

func openLiveStreamWithContext(t *testing.T, ctx context.Context, handler RequestHandler, first *a2a.StreamRequest) *liveStream {
	t.Helper()
	ctx, callCtx := NewCallContext(ctx, NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
	requests := make(chan *a2a.StreamRequest, 8)
	requests <- first
	input := func(yield func(*a2a.StreamRequest, error) bool) {
		for {
			select {
			case req, ok := <-requests:
				if !ok || !yield(req, nil) {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}
	next, stop := iter.Pull2(handler.SendLiveMessage(ctx, input))
	t.Cleanup(stop)
	return &liveStream{t: t, callCtx: callCtx, requests: requests, next: next}
}

// read returns the descriptions of the next n events.
func (s *liveStream) read(n int) []string {
	s.t.Helper()
	var got []string
	for range n {
		event, err, ok := s.next()
		if err != nil || !ok {
			s.t.Fatalf("SendLiveMessage() = (%v, %v, %v), want an event", event, err, ok)
		}
		got = append(got, describeLiveEvent(event))
	}
	return got
}

// opening reads events until the agent reports state and returns the first event.
func (s *liveStream) opening(state a2a.TaskState) a2a.Event {
	s.t.Helper()
	first, err, ok := s.next()
	for event := first; !strings.HasSuffix(describeLiveEvent(event), string(state)); event, err, ok = s.next() {
		if err != nil || !ok {
			s.t.Fatalf("SendLiveMessage() = (%v, %v, %v), want an event", event, err, ok)
		}
	}
	return first
}

// end checks that the stream ends without an error.
func (s *liveStream) end() {
	s.t.Helper()
	if event, err, ok := s.next(); ok {
		s.t.Fatalf("SendLiveMessage() = (%v, %v), want the stream to end", event, err)
	}
}

func describeLiveEvent(event a2a.Event) string {
	switch v := event.(type) {
	case *a2a.Task:
		return "task " + string(v.Status.State)
	case *a2a.TaskStatusUpdateEvent:
		return "status " + string(v.Status.State)
	case *a2a.TaskMessageUpdateEvent:
		return "message " + v.Message.Parts[0].Text()
	case *a2a.TaskArtifactUpdateEvent:
		return "artifact " + string(v.Artifact.ID) + " " + v.Artifact.Parts[0].Text()
	case *a2a.StreamError:
		return "error " + a2a.ErrorReason(v.Err)
	case *a2a.Message:
		return "reply " + v.Parts[0].Text()
	default:
		return fmt.Sprintf("%T", event)
	}
}

func liveRequest(task *a2a.Task, text string) *a2a.StreamRequest {
	if task == nil {
		return a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text)))
	}
	return a2a.NewLiveMessage(newUserMessage(task, text))
}

func TestRequestHandler_SendLiveMessage(t *testing.T) {
	t.Parallel()
	for _, cluster := range []bool{false, true} {
		t.Run(fmt.Sprintf("cluster=%v", cluster), func(t *testing.T) {
			t.Parallel()

			t.Run("new task keeps the stream open across executions", func(t *testing.T) {
				t.Parallel()
				handler := newLiveHandler(t, newLiveAgent(), cluster, testutil.NewTestTaskStore())
				stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
				stream.opening(a2a.TaskStateInputRequired)

				stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("again")))
				want := []string{"message again", "status TASK_STATE_INPUT_REQUIRED"}
				if diff := cmp.Diff(want, stream.read(2)); diff != "" {
					t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
				}
				stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")))
				close(stream.requests)
				want = []string{"message done", "status TASK_STATE_COMPLETED"}
				if diff := cmp.Diff(want, stream.read(2)); diff != "" {
					t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
				}
				stream.end()
			})

			t.Run("existing task opens with a snapshot which includes the request", func(t *testing.T) {
				t.Parallel()
				task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
				task.History = []*a2a.Message{newUserMessage(task, "hi")}
				store := testutil.NewTestTaskStore().WithTasks(t, task)
				release := make(chan struct{})
				executor := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) {
						select {
						case <-release:
						case <-ctx.Done():
							return
						}
						yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
					}
				}}
				handler := newLiveHandler(t, executor, cluster, store)
				req := liveRequest(task, "done")
				req.Request.Config = &a2a.SendMessageConfig{HistoryLength: new(int)}
				stream := openLiveStream(t, handler, req)
				close(stream.requests)

				event, err, _ := stream.next()
				close(release)
				snapshot, ok := event.(*a2a.Task)
				if err != nil || !ok {
					t.Fatalf("SendLiveMessage() = (%v, %v), want a task snapshot", event, err)
				}
				if last := snapshot.Timeline[len(snapshot.Timeline)-1]; last.Message == nil || last.Message.ID != req.Request.Message.ID {
					t.Fatalf("SendLiveMessage() snapshot timeline = %v, want the request message last", snapshot.Timeline)
				}
				if len(snapshot.History) != 0 {
					t.Fatalf("SendLiveMessage() snapshot history = %v, want trimmed to 0", snapshot.History)
				}
				if diff := cmp.Diff([]string{"status TASK_STATE_COMPLETED"}, stream.read(1)); diff != "" {
					t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
				}
				stream.end()
			})

			t.Run("half-closed subscribe delivers executions started by other callers", func(t *testing.T) {
				t.Parallel()
				task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
				store := testutil.NewTestTaskStore().WithTasks(t, task)
				handler := newLiveHandler(t, newLiveAgent(), cluster, store)
				stream := openLiveStream(t, handler, a2a.NewLiveSubscribe(task.ID))
				close(stream.requests)

				if diff := cmp.Diff([]string{"task TASK_STATE_INPUT_REQUIRED"}, stream.read(1)); diff != "" {
					t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
				}
				if _, err := handler.SendMessage(t.Context(), &a2a.SendMessageRequest{Message: newUserMessage(task, "done")}); err != nil {
					t.Fatalf("handler.SendMessage() error = %v, want nil", err)
				}
				want := []string{"message done", "status TASK_STATE_COMPLETED"}
				if diff := cmp.Diff(want, stream.read(2)); diff != "" {
					t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
				}
				stream.end()
			})

			t.Run("subscribe ends when the task is canceled", func(t *testing.T) {
				t.Parallel()
				task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
				store := testutil.NewTestTaskStore().WithTasks(t, task)
				handler := newLiveHandler(t, newLiveAgent(), cluster, store)
				stream := openLiveStream(t, handler, a2a.NewLiveSubscribe(task.ID))
				stream.read(1)

				if _, err := handler.CancelTask(t.Context(), &a2a.CancelTaskRequest{ID: task.ID}); err != nil {
					t.Fatalf("handler.CancelTask() error = %v, want nil", err)
				}
				if got := stream.read(1)[0]; !strings.HasSuffix(got, string(a2a.TaskStateCanceled)) {
					t.Fatalf("SendLiveMessage() = %q, want a canceled state", got)
				}
				stream.end()
			})

			t.Run("failure ends live stream", func(t *testing.T) {
				t.Parallel()
				agent := newLiveAgent()
				execute := agent.ExecuteFunc
				agent.ExecuteFunc = func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
					if execCtx.Message.Parts[0].Text() == "fail" {
						return func(yield func(a2a.Event, error) bool) {
							yield(nil, errors.New("agent exploded"))
						}
					}
					return execute(ctx, execCtx)
				}
				handler := newLiveHandler(t, agent, cluster, ctxCheckedStore{testutil.NewTestTaskStore()})
				stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
				stream.opening(a2a.TaskStateInputRequired)

				stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("fail")))
				close(stream.requests)
				var got []string
				for {
					ev, err, ok := stream.next()
					if err != nil {
						t.Fatalf("SendLiveMessage() error = %v, want nil", err)
					}
					if !ok {
						break
					}
					got = append(got, describeLiveEvent(ev))
				}
				if len(got) == 0 || got[len(got)-1] != "task TASK_STATE_FAILED" {
					t.Fatalf("SendLiveMessage() = %v, want last event %q", got, "task TASK_STATE_FAILED")
				}
			})

			t.Run("subscribe with lastSeenGeneration", func(t *testing.T) {
				t.Parallel()
				task := &a2a.Task{
					ID:         a2a.NewTaskID(),
					ContextID:  a2a.NewContextID(),
					Generation: 2,
					Status:     a2a.TaskStatus{State: a2a.TaskStateInputRequired},
				}
				store := testutil.NewTestTaskStore().WithTasks(t, task)
				handler := newLiveHandler(t, newLiveAgent(), cluster, store)
				subReq := a2a.NewLiveSubscribe(task.ID)
				gen := task.Generation
				subReq.Subscribe.LastSeenGeneration = &gen

				stream := openLiveStream(t, handler, subReq)
				stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")))
				close(stream.requests)

				want := []string{"message done", "status TASK_STATE_COMPLETED"}
				if diff := cmp.Diff(want, stream.read(2)); diff != "" {
					t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
				}
				stream.end()
			})
		})
	}
}

func TestRequestHandler_SendLiveMessage_Rejections(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	executor := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			if yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
				<-release
			}
		}
	}}
	task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
	other := &a2a.Task{ID: a2a.NewTaskID(), ContextID: task.ContextID}
	handler := newLiveHandler(t, executor, false, testutil.NewTestTaskStore().WithTasks(t, task))
	stream := openLiveStream(t, handler, liveRequest(task, "work"))
	stream.opening(a2a.TaskStateWorking)

	tests := []struct {
		name string
		req  *a2a.StreamRequest
		want string
	}{
		{name: "input while an execution is running", req: liveRequest(task, "more"), want: "error UNAVAILABLE"},
		{name: "subscribe after the first request", req: a2a.NewLiveSubscribe(task.ID), want: "error INVALID_PARAMS"},
		{name: "request for another task", req: liveRequest(other, "hi"), want: "error INVALID_PARAMS"},
		{name: "request for another tenant", req: &a2a.StreamRequest{Tenant: "other", Request: liveRequest(task, "hi").Request}, want: "error INVALID_PARAMS"},
		{name: "no payload", req: &a2a.StreamRequest{}, want: "error INVALID_PARAMS"},
	}
	for _, tc := range tests {
		stream.requests <- tc.req
		if diff := cmp.Diff([]string{tc.want}, stream.read(1)); diff != "" {
			t.Fatalf("%s: SendLiveMessage() wrong result (-want +got) diff = %s", tc.name, diff)
		}
	}
}

func TestRequestHandler_SendLiveMessage_RejectedOpeningRequest(t *testing.T) {
	t.Parallel()
	for _, cluster := range []bool{false, true} {
		t.Run(fmt.Sprintf("cluster=%v", cluster), func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			executor := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					if yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
						<-release
					}
				}
			}}
			task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
			idle := &a2a.Task{ID: a2a.NewTaskID(), ContextID: task.ContextID, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
			store := testutil.NewTestTaskStore().WithTasks(t, task, idle)
			opts := []RequestHandlerOption{WithTaskStore(store)}
			if cluster {
				opts = []RequestHandlerOption{WithClusterMode(ClusterConfig{QueueManager: newCleanableQueueManager(t), WorkQueue: workqueue.NewInMemory(nil), TaskStore: store})}
			}
			handler := NewHandler(executor, opts...)
			openLiveStream(t, handler, liveRequest(task, "work")).opening(a2a.TaskStateWorking)

			mismatch := liveRequest(idle, "hi")
			mismatch.Request.Config = &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(5))}
			tests := []struct {
				name    string
				req     *a2a.StreamRequest
				wantErr error
			}{
				{name: "execution in progress", req: liveRequest(task, "more"), wantErr: a2a.ErrUnavailable},
				{name: "generation mismatch", req: mismatch, wantErr: a2a.ErrTaskGenerationMismatch},
			}
			for _, tc := range tests {
				ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {string(a2a.Version11)}}))
				input := func(yield func(*a2a.StreamRequest, error) bool) { yield(tc.req, nil) }
				var gotErr error
				for event, err := range handler.SendLiveMessage(ctx, input) {
					if err == nil {
						t.Fatalf("%s: SendLiveMessage() = (%v, nil), want error %v", tc.name, event, tc.wantErr)
					}
					gotErr = err
				}
				if !errors.Is(gotErr, tc.wantErr) {
					t.Fatalf("%s: SendLiveMessage() error = %v, want %v", tc.name, gotErr, tc.wantErr)
				}
			}
		})
	}
}

func TestRequestHandler_SendLiveMessage_Interceptors(t *testing.T) {
	t.Parallel()
	var befores, afters atomic.Int32
	interceptor := &mockInterceptor{
		beforeFn: func(ctx context.Context, callCtx *CallContext, req *Request) (context.Context, any, error) {
			befores.Add(1)
			callCtx.User = NewAuthenticatedUser("user", nil)
			if r, ok := req.Payload.(*a2a.StreamRequest); ok && r.Request != nil {
				switch r.Request.Message.Parts[0].Text() {
				case "forbidden":
					return ctx, nil, a2a.ErrUnauthorized
				case "again":
					callCtx.Extensions().Activate(&a2a.AgentExtension{URI: "ext"})
				}
			}
			return ctx, nil, nil
		},
		afterFn: func(ctx context.Context, callCtx *CallContext, resp *Response) error {
			if callCtx.User.Name == "user" {
				afters.Add(1)
			}
			return nil
		},
	}
	store := testutil.NewTestTaskStoreWithConfig(&taskstore.InMemoryStoreConfig{Authenticator: NewTaskStoreAuthenticator()})
	handler := newLiveHandler(t, newLiveAgent(), false, store, WithCallInterceptors(interceptor))
	stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
	stream.read(2)

	stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("again")))
	stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("forbidden")))
	got := stream.read(3)
	slices.Sort(got)
	want := []string{"error UNAUTHORIZED", "message again", "status TASK_STATE_INPUT_REQUIRED"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
	stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")))
	want = []string{"message done", "status TASK_STATE_COMPLETED"}
	if diff := cmp.Diff(want, stream.read(2)); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
	stream.end()

	if got := befores.Load(); got != 4 {
		t.Fatalf("interceptor.Before() calls = %d, want 4", got)
	}
	if got := afters.Load(); got != 7 {
		t.Fatalf("interceptor.After() calls = %d, want 7", got)
	}
	if diff := cmp.Diff([]string{"ext"}, stream.callCtx.Extensions().ActivatedURIs()); diff != "" {
		t.Fatalf("callCtx.Extensions().ActivatedURIs() wrong result (-want +got) diff = %s", diff)
	}
}

func TestRequestHandler_SendLiveMessage_Errors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		version string
		first   *a2a.StreamRequest
		opts    []RequestHandlerOption
		wantErr error
	}{
		{name: "caller below 1.1", version: "1.0", first: liveRequest(nil, "hi"), wantErr: a2a.ErrVersionNotSupported},
		{name: "both payloads", version: "1.1", first: &a2a.StreamRequest{Request: liveRequest(nil, "hi").Request, Subscribe: &a2a.SubscribeToTaskRequest{ID: "t"}}, wantErr: a2a.ErrInvalidParams},
		{name: "unknown task", version: "1.1", first: a2a.NewLiveSubscribe(a2a.NewTaskID()), wantErr: a2a.ErrTaskNotFound},
		{name: "request for unknown task", version: "1.1", first: liveRequest(&a2a.Task{ID: a2a.NewTaskID()}, "hi"), wantErr: a2a.ErrTaskNotFound},
		{
			name:    "streaming not supported",
			version: "1.1",
			first:   liveRequest(nil, "hi"),
			opts:    []RequestHandlerOption{withAgentCardEnforcer(t, &a2a.AgentCard{})},
			wantErr: a2a.ErrUnsupportedOperation,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler := newLiveHandler(t, newLiveAgent(), false, testutil.NewTestTaskStore(), tc.opts...)
			ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {tc.version}}))
			input := func(yield func(*a2a.StreamRequest, error) bool) { yield(tc.first, nil) }
			for event, err := range handler.SendLiveMessage(ctx, input) {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("handler.SendLiveMessage() = (%v, %v), want error %v", event, err, tc.wantErr)
				}
				return
			}
			t.Fatalf("handler.SendLiveMessage() ended without an error, want %v", tc.wantErr)
		})
	}
}

// inactivityTimeoutQueueManager creates readers which fail a read without events within 100ms, like the pull queue reader.
type inactivityTimeoutQueueManager struct{ eventqueue.Manager }

func (m inactivityTimeoutQueueManager) CreateReader(ctx context.Context, taskID a2a.TaskID) (eventqueue.Reader, error) {
	reader, err := m.Manager.CreateReader(ctx, taskID)
	if err != nil {
		return nil, err
	}
	return inactivityTimeoutReader{Reader: reader}, nil
}

type inactivityTimeoutReader struct{ eventqueue.Reader }

func (r inactivityTimeoutReader) Read(ctx context.Context) (*eventqueue.Message, error) {
	readCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	msg, err := r.Reader.Read(readCtx)
	if err != nil && ctx.Err() == nil && readCtx.Err() != nil {
		return nil, eventqueue.ErrInactivityTimeout
	}
	return msg, err
}

func TestRequestHandler_SendLiveMessage_ClusterReaderInactivityTimeout(t *testing.T) {
	t.Parallel()
	handler := NewHandler(newLiveAgent(), WithClusterMode(ClusterConfig{
		QueueManager: inactivityTimeoutQueueManager{newCleanableQueueManager(t)},
		WorkQueue:    testutil.NewInMemoryWorkQueue(),
		TaskStore:    testutil.NewTestTaskStore(),
	}))
	stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
	stream.opening(a2a.TaskStateInputRequired)

	_, err, ok := stream.next()
	if !ok || !errors.Is(err, eventqueue.ErrInactivityTimeout) {
		t.Fatalf("SendLiveMessage() = (_, %v, %v), want error %v", err, ok, eventqueue.ErrInactivityTimeout)
	}
}

func TestRequestHandler_SendLiveMessage_SubscribeAfterInterruptedExecutionContinues(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	executor := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) || !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, nil), nil) {
				return
			}
			<-release
			yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
		}
	}}
	handler := newLiveHandler(t, executor, false, testutil.NewTestTaskStore())
	var taskID a2a.TaskID
	for event, err := range handler.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))}) {
		if err != nil {
			t.Fatalf("handler.SendStreamingMessage() error = %v, want nil", err)
		}
		if taskID = event.TaskInfo().TaskID; a2aevent.IsFinal(event) {
			break
		}
	}
	stream := openLiveStream(t, handler, a2a.NewLiveSubscribe(taskID))
	stream.read(1)

	close(release)
	if diff := cmp.Diff([]string{"status TASK_STATE_COMPLETED"}, stream.read(1)); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
	stream.end()
}

func TestRequestHandler_SendLiveMessage_InputWhileInterruptedExecutionContinues(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	agent := newLiveAgent()
	execute := agent.ExecuteFunc
	agent.ExecuteFunc = func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
		if execCtx.Message.Parts[0].Text() != "again" {
			return execute(ctx, execCtx)
		}
		return func(yield func(a2a.Event, error) bool) {
			if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, nil), nil) {
				return
			}
			<-release
			for range 100 {
				if !yield(a2a.NewArtifactEvent(execCtx, a2a.NewTextPart("chunk")), nil) {
					return
				}
			}
		}
	}
	handler := newLiveHandler(t, agent, false, testutil.NewTestTaskStore())
	stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
	stream.read(2)
	stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("again")))
	stream.read(2)

	stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")))
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(release)
	}()
	want := []string{"message done", "status TASK_STATE_COMPLETED"}
	if diff := cmp.Diff(want, stream.read(102)[100:]); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
	stream.end()
}

func TestRequestHandler_SendLiveMessage_ReplyToAuthRequired(t *testing.T) {
	t.Parallel()
	for _, cluster := range []bool{false, true} {
		t.Run(fmt.Sprintf("cluster=%v", cluster), func(t *testing.T) {
			t.Parallel()
			agent := newLiveAgent()
			execute := agent.ExecuteFunc
			agent.ExecuteFunc = func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
				if execCtx.StoredTask != nil {
					return execute(ctx, execCtx)
				}
				return func(yield func(a2a.Event, error) bool) {
					if yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
						yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateAuthRequired, nil), nil)
					}
				}
			}
			handler := newLiveHandler(t, agent, cluster, testutil.NewTestTaskStore())
			stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
			stream.opening(a2a.TaskStateAuthRequired)

			stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")))
			want := []string{"message done", "status TASK_STATE_COMPLETED"}
			if diff := cmp.Diff(want, stream.read(2)); diff != "" {
				t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
			}
			stream.end()
		})
	}
}

type syncOnMessageWorkQueue struct {
	workqueue.Queue
	waitText string
	waitCh   <-chan struct{}
}

func (q *syncOnMessageWorkQueue) Write(ctx context.Context, payload *workqueue.Payload) (a2a.TaskID, error) {
	tid, err := q.Queue.Write(ctx, payload)
	if err != nil {
		return tid, err
	}
	if payload.ExecuteRequest != nil && payload.ExecuteRequest.Message != nil &&
		len(payload.ExecuteRequest.Message.Parts) > 0 && payload.ExecuteRequest.Message.Parts[0].Text() == q.waitText {
		select {
		case <-q.waitCh:
		case <-ctx.Done():
			return tid, ctx.Err()
		}
	}
	return tid, nil
}

func TestRequestHandler_SendLiveMessage_ClusterOpenExistingWithGenerationMatchFastWorker(t *testing.T) {
	t.Parallel()
	task := &a2a.Task{
		ID:         a2a.NewTaskID(),
		ContextID:  a2a.NewContextID(),
		Generation: 1,
		Status:     a2a.TaskStatus{State: a2a.TaskStateInputRequired},
	}
	store := testutil.NewTestTaskStore().WithTasks(t, task)
	firstDone := make(chan struct{})
	var closeOnce sync.Once
	agent := newLiveAgent()
	agent.CleanupFn = func(context.Context, a2a.SendMessageResult, error) {
		closeOnce.Do(func() { close(firstDone) })
	}
	wq := &syncOnMessageWorkQueue{
		Queue:    testutil.NewInMemoryWorkQueue(),
		waitText: "fast",
		waitCh:   firstDone,
	}
	handler := NewHandler(agent, WithClusterMode(ClusterConfig{
		QueueManager: newCleanableQueueManager(t),
		WorkQueue:    wq,
		TaskStore:    store,
	}))

	req := liveRequest(task, "fast")
	gen := task.Generation
	req.Request.Config = &a2a.SendMessageConfig{IfGenerationMatch: &gen}
	stream := openLiveStream(t, handler, req)

	event, err, ok := stream.next()
	if err != nil || !ok {
		t.Fatalf("SendLiveMessage() = (%v, %v, %v), want opening snapshot", event, err, ok)
	}
	snapshot, ok := event.(*a2a.Task)
	if !ok {
		t.Fatalf("SendLiveMessage() first event = %T, want *a2a.Task", event)
	}
	if snapshot.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("opening snapshot state = %v, want %v", snapshot.Status.State, a2a.TaskStateInputRequired)
	}

	stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")))
	close(stream.requests)
	want := []string{"message done", "status TASK_STATE_COMPLETED"}
	if diff := cmp.Diff(want, stream.read(2)); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
	stream.end()
}

type ctxCheckedStore struct {
	taskstore.Store
}

func (s ctxCheckedStore) Update(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
	if err := ctx.Err(); err != nil {
		return taskstore.TaskVersionMissing, err
	}
	return s.Store.Update(ctx, req)
}

// newInputAgent creates a task in a working state if there is none. It reports a working state for every input it reads
// until it reads "done", and sends the inputs to seen if it is not nil.
func newInputAgent(seen chan<- *ClientInput) *mockAgentExecutor {
	return &mockAgentExecutor{CancelFunc: newLiveAgent().CancelFunc, ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			if execCtx.StoredTask == nil && (!yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) || !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil)) {
				return
			}
			for input := range execCtx.Inputs.All(ctx) {
				if seen != nil {
					seen <- input
				}
				state := a2a.TaskStateWorking
				if input.Message.Parts[0].Text() == "done" {
					state = a2a.TaskStateCompleted
				}
				if !yield(a2a.NewStatusUpdateEvent(execCtx, state, nil), nil) || state.Terminal() {
					return
				}
			}
		}
	}}
}

// newBlockingAgent creates a task, reports a working state and ends with the provided state once released.
// It doesn't read inputs. A follow-up execution reports the request and the queued inputs and completes the task.
func newBlockingAgent(release <-chan struct{}, final a2a.TaskState, followUps chan<- []string) *mockAgentExecutor {
	return &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			if execCtx.StoredTask != nil {
				got := []string{execCtx.Message.Parts[0].Text()}
				for _, input := range execCtx.Inputs.Pending() {
					got = append(got, input.Message.Parts[0].Text())
				}
				followUps <- got
				yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
				return
			}
			if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) || !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			yield(a2a.NewStatusUpdateEvent(execCtx, final, nil), nil)
		}
	}}
}

func TestRequestHandler_SendLiveMessage_LiveInput(t *testing.T) {
	t.Parallel()
	for _, cluster := range []liveCluster{noCluster, inProcessCluster, pullCluster, pushCluster} {
		t.Run(string(cluster), func(t *testing.T) {
			t.Parallel()
			testLiveInput(t, cluster)
		})
	}
}

func testLiveInput(t *testing.T, cluster liveCluster) {
	t.Run("input is delivered to the running execution", func(t *testing.T) {
		t.Parallel()
		var executions atomic.Int32
		seen := make(chan *ClientInput, 2)
		agent := newInputAgent(seen)
		execute := agent.ExecuteFunc
		agent.ExecuteFunc = func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			executions.Add(1)
			return execute(ctx, execCtx)
		}
		handler := newLiveInputHandler(t, agent, cluster, testutil.NewTestTaskStore(), WithConcurrencyConfig(limiter.ConcurrencyConfig{MaxExecutions: 1}))
		stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
		stream.opening(a2a.TaskStateWorking)

		req := liveRequest(nil, "more")
		req.Request.Metadata = map[string]any{"key": "value"}
		stream.requests <- req
		event, err, _ := stream.next()
		recorded, ok := event.(*a2a.TaskMessageUpdateEvent)
		if err != nil || !ok {
			t.Fatalf("SendLiveMessage() = (%v, %v), want the recorded message", event, err)
		}
		if diff := cmp.Diff([]string{"status TASK_STATE_WORKING"}, stream.read(1)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		stream.requests <- liveRequest(nil, "done")
		if diff := cmp.Diff([]string{"message done", "status TASK_STATE_COMPLETED"}, stream.read(2)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		stream.end()
		if got := executions.Load(); got != 1 {
			t.Fatalf("agent.Execute() calls = %d, want 1", got)
		}
		input := <-seen
		want := &ClientInput{Message: recorded.Message, Metadata: req.Request.Metadata, Generation: recorded.Generation}
		if diff := cmp.Diff(want, &ClientInput{Message: input.Message, Metadata: input.Metadata, Generation: input.Generation}); diff != "" {
			t.Fatalf("ExecutorContext.Inputs wrong input (-want +got) diff = %s", diff)
		}
	})

	t.Run("input with a different generation is rejected", func(t *testing.T) {
		t.Parallel()
		handler := newLiveInputHandler(t, newInputAgent(nil), cluster, testutil.NewTestTaskStore())
		stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
		stream.opening(a2a.TaskStateWorking)

		req := liveRequest(nil, "more")
		generation := a2a.TaskGeneration(100)
		req.Request.Config = &a2a.SendMessageConfig{IfGenerationMatch: &generation}
		stream.requests <- req
		if diff := cmp.Diff([]string{"error " + a2a.ErrorReason(a2a.ErrTaskGenerationMismatch)}, stream.read(1)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		stream.requests <- liveRequest(nil, "done")
		if diff := cmp.Diff([]string{"message done", "status TASK_STATE_COMPLETED"}, stream.read(2)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		stream.end()
	})

	t.Run("a cancelation ends an execution waiting for input", func(t *testing.T) {
		t.Parallel()
		exited := make(chan struct{})
		agent := newInputAgent(nil)
		execute := agent.ExecuteFunc
		agent.ExecuteFunc = func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				defer close(exited)
				execute(ctx, execCtx)(yield)
			}
		}
		handler := newLiveInputHandler(t, agent, cluster, testutil.NewTestTaskStore())
		stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
		event := stream.opening(a2a.TaskStateWorking)

		if _, err := handler.CancelTask(t.Context(), &a2a.CancelTaskRequest{ID: event.TaskInfo().TaskID}); err != nil {
			t.Fatalf("handler.CancelTask() error = %v, want nil", err)
		}
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Fatalf("agent.Execute() still runs after the task was canceled")
		}
	})

	t.Run("unread input starts the next execution", func(t *testing.T) {
		t.Parallel()
		release, followUps, completed := make(chan struct{}), make(chan []string, 1), make(chan struct{})
		req := liveRequest(nil, "a")
		req.Request.Config = &a2a.SendMessageConfig{PushConfig: &a2a.PushConfig{URL: "https://example.com/push"}}
		pushStore, sender, pushed := push.NewInMemoryStore(), testutil.NewTestPushSender(t), make(chan struct{})
		sender.SendPushFunc = func(ctx context.Context, config *a2a.PushConfig, event a2a.Event) error {
			if update, ok := event.(*a2a.TaskMessageUpdateEvent); ok && update.Message.ID == req.Request.Message.ID {
				close(pushed)
			}
			return nil
		}
		agent := newBlockingAgent(release, a2a.TaskStateInputRequired, followUps)
		agent.CleanupFn = func(ctx context.Context, result a2a.SendMessageResult, err error) {
			if task, ok := result.(*a2a.Task); ok && task.Status.State == a2a.TaskStateCompleted {
				close(completed)
			}
		}
		handler := newLiveInputHandler(t, agent, cluster, testutil.NewTestTaskStore(), WithPushNotifications(pushStore, sender))
		stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
		event := stream.opening(a2a.TaskStateWorking)

		stream.requests <- req
		if diff := cmp.Diff([]string{"message a"}, stream.read(1)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		stream.requests <- liveRequest(nil, "b")
		if diff := cmp.Diff([]string{"message b"}, stream.read(1)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		close(release)
		got := stream.read(2)
		if got[0] != "status TASK_STATE_INPUT_REQUIRED" || !strings.HasSuffix(got[1], string(a2a.TaskStateCompleted)) {
			t.Fatalf("SendLiveMessage() = %q, want an input-required and a completed state", got)
		}
		stream.end()
		if diff := cmp.Diff([]string{"a", "b"}, <-followUps); diff != "" {
			t.Fatalf("agent.Execute() wrong follow-up inputs (-want +got) diff = %s", diff)
		}
		// The push config of the request which starts the next execution is saved once, when it is recorded.
		configs, err := pushStore.List(t.Context(), event.TaskInfo().TaskID)
		if err != nil || len(configs) != 1 {
			t.Fatalf("pushStore.List() = (%v, %v), want one config", configs, err)
		}
		select {
		case <-pushed:
		default:
			t.Fatalf("sender.SendPush() was not called for the recorded input")
		}
		<-completed
	})

	t.Run("the request which started the execution is recorded before an input delivered to it", func(t *testing.T) {
		t.Parallel()
		task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
		agent := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				for input := range execCtx.Inputs.All(ctx) {
					if input.Message.Parts[0].Text() == "2" {
						yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
						return
					}
				}
			}
		}}
		store := testutil.NewTestTaskStore().WithTasks(t, task)
		recordedFirst := make(chan struct{}, 1)
		store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
			v, err := store.InMemory.Update(ctx, req)
			if event, ok := req.Event.(*a2a.TaskMessageUpdateEvent); ok && event.Message.Parts[0].Text() == "1" {
				select {
				case recordedFirst <- struct{}{}:
				default:
				}
			}
			return v, err
		}
		handler := newLiveInputHandler(t, agent, cluster, store)
		stream := openLiveStream(t, handler, a2a.NewLiveSubscribe(task.ID))
		stream.read(1)

		stream.requests <- liveRequest(task, "1")
		go func() {
			select {
			case <-recordedFirst:
				stream.requests <- liveRequest(task, "2")
			case <-t.Context().Done():
			}
		}()
		want := []string{"message 1", "message 2", "status TASK_STATE_COMPLETED"}
		if diff := cmp.Diff(want, stream.read(3)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		stream.end()
	})

	t.Run("a stream opened with a request delivers it to the running execution", func(t *testing.T) {
		t.Parallel()
		task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
		handler := newLiveInputHandler(t, newInputAgent(nil), cluster, testutil.NewTestTaskStore().WithTasks(t, task))
		first := openLiveStream(t, handler, liveRequest(task, "a"))
		if diff := cmp.Diff([]string{"task TASK_STATE_INPUT_REQUIRED"}, first.read(1)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}

		req := liveRequest(task, "b")
		second := openLiveStream(t, handler, req)
		event, err, _ := second.next()
		snapshot, ok := event.(*a2a.Task)
		if err != nil || !ok {
			t.Fatalf("SendLiveMessage() = (%v, %v), want a task snapshot", event, err)
		}
		if !slices.ContainsFunc(snapshot.Timeline, func(e *a2a.TimelineEntry) bool { return e.Message != nil && e.Message.ID == req.Request.Message.ID }) {
			t.Fatalf("SendLiveMessage() snapshot timeline = %v, want the request message", snapshot.Timeline)
		}
		if diff := cmp.Diff([]string{"message b", "status TASK_STATE_WORKING"}, first.read(2)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		first.requests <- liveRequest(task, "done")
		if diff := cmp.Diff([]string{"message done", "status TASK_STATE_COMPLETED"}, first.read(2)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		first.end()
	})

	t.Run("opening a stream with live input does not deadlock on a full event queue", func(t *testing.T) {
		t.Parallel()
		task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
		burst, flooded := make(chan struct{}), make(chan struct{})
		agent := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				<-burst
				yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil)
				yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil)
				for range execCtx.Inputs.All(ctx) {
					yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
					return
				}
			}
		}}
		store := testutil.NewTestTaskStore().WithTasks(t, task)
		var updates atomic.Int32
		store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
			v, err := store.InMemory.Update(ctx, req)
			if _, ok := req.Event.(*a2a.TaskStatusUpdateEvent); ok && updates.Add(1) == 2 {
				close(flooded)
			}
			return v, err
		}
		var arm atomic.Bool
		var once sync.Once
		store.GetFunc = func(ctx context.Context, tid a2a.TaskID) (*taskstore.StoredTask, error) {
			if arm.Load() {
				once.Do(func() {
					close(burst)
					select {
					case <-flooded:
					case <-ctx.Done():
					}
				})
			}
			return store.InMemory.Get(ctx, tid)
		}
		handler := newLiveHandler(t, agent, false, store, WithLiveInput(), WithEventQueueManager(eventqueue.NewInMemoryManager(eventqueue.WithQueueBufferSize(1))))
		first := openLiveStream(t, handler, liveRequest(task, "a"))
		first.read(1)
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			for _, _, ok := first.next(); ok; _, _, ok = first.next() {
			}
		}()

		arm.Store(true)
		second := openLiveStream(t, handler, liveRequest(task, "b"))
		for _, err, ok := second.next(); ok; _, err, ok = second.next() {
			if err != nil {
				t.Fatalf("SendLiveMessage() error = %v, want nil", err)
			}
		}
		<-drained
	})

	t.Run("a message sent again is accepted without being recorded or delivered again", func(t *testing.T) {
		t.Parallel()
		handler := newLiveInputHandler(t, newInputAgent(nil), cluster, testutil.NewTestTaskStore())
		stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
		stream.opening(a2a.TaskStateWorking)

		req := liveRequest(nil, "more")
		stream.requests <- req
		if diff := cmp.Diff([]string{"message more", "status TASK_STATE_WORKING"}, stream.read(2)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		stream.requests <- req
		stream.requests <- liveRequest(nil, "done")
		if diff := cmp.Diff([]string{"message done", "status TASK_STATE_COMPLETED"}, stream.read(2)); diff != "" {
			t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
		}
		stream.end()
	})

	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprintf("a stream closed after input waits for its result, ended=%v", ended), func(t *testing.T) {
			t.Parallel()
			interrupt, finish, blocked, unblock := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			wait := func(ctx context.Context, ch <-chan struct{}) bool {
				select {
				case <-ch:
					return true
				case <-ctx.Done():
					return false
				}
			}
			agent := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					if execCtx.StoredTask != nil {
						yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
						return
					}
					if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) || !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) || !wait(ctx, interrupt) {
						return
					}
					if yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, nil), nil) {
						wait(ctx, finish)
					}
				}
			}}
			store := testutil.NewTestTaskStore()
			store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
				if event, ok := req.Event.(*a2a.TaskStatusUpdateEvent); ok && event.Status.State == a2a.TaskStateInputRequired {
					close(blocked)
					<-unblock
				}
				return store.InMemory.Update(ctx, req)
			}
			handler := newLiveInputHandler(t, agent, cluster, store)
			stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
			stream.opening(a2a.TaskStateWorking)

			if ended { // the input is offered after the execution ended, and starts the next one
				close(finish)
			}
			close(interrupt)
			<-blocked
			stream.requests <- liveRequest(nil, "a")
			close(stream.requests)
			close(unblock)
			if !ended {
				close(finish)
			}
			var got []string
			for event, err, ok := stream.next(); ok; event, err, ok = stream.next() {
				if err != nil {
					t.Fatalf("SendLiveMessage() error = %v, want nil", err)
				}
				got = append(got, describeLiveEvent(event))
			}
			if len(got) < 2 || got[0] != "status TASK_STATE_INPUT_REQUIRED" || !strings.HasSuffix(got[len(got)-1], string(a2a.TaskStateCompleted)) {
				t.Fatalf("SendLiveMessage() = %q, want an input-required state and the completed state of the input", got)
			}
		})
	}
}

func TestRequestHandler_SendLiveMessage_ClusterQueueWithoutLiveInputSupportRejectsInput(t *testing.T) {
	t.Parallel()
	queues := map[string]func(*testing.T) workqueue.Queue{
		"custom queue": func(*testing.T) workqueue.Queue {
			return struct{ workqueue.Queue }{workqueue.NewInMemory(nil)}
		},
		"in-memory queue with a custom lease manager": func(*testing.T) workqueue.Queue {
			return workqueue.NewInMemory(&workqueue.InMemoryQueueConfig{LeaseManager: struct{ workqueue.LeaseManager }{workqueue.NewInMemoryLeaseManager()}})
		},
		"push queue without routed input": func(t *testing.T) workqueue.Queue {
			var pushFn workqueue.HandlerFn
			var wg sync.WaitGroup
			t.Cleanup(wg.Wait)
			leases := workqueue.NewInMemoryLeaseManager()
			q, fn := workqueue.NewPushQueue(workqueue.WriterFunc(func(ctx context.Context, p *workqueue.Payload) (a2a.TaskID, error) {
				lease, err := leases.Acquire(ctx, p)
				if err != nil {
					return "", err
				}
				wg.Add(1)
				go func(ctx context.Context) {
					defer wg.Done()
					defer lease.Release(ctx)
					if _, err := pushFn(ctx, p); err != nil {
						t.Errorf("pushFn() error = %v, want nil", err)
					}
				}(context.WithoutCancel(ctx))
				return lease.TaskID(), nil
			}))
			pushFn = fn
			return q
		},
	}
	for name, queue := range queues {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{})
			handler := NewHandler(newBlockingAgent(release, a2a.TaskStateCompleted, nil), WithLiveInput(), WithClusterMode(ClusterConfig{
				QueueManager: newCleanableQueueManager(t),
				WorkQueue:    queue(t),
				TaskStore:    testutil.NewTestTaskStore(),
			}))
			stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
			stream.read(1)

			stream.requests <- liveRequest(nil, "more")
			got := stream.read(1)[0]
			for ; !strings.HasPrefix(got, "error"); got = stream.read(1)[0] {
			}
			if got != "error UNAVAILABLE" {
				t.Fatalf("SendLiveMessage() = %q, want error UNAVAILABLE", got)
			}
			close(release)
			for _, err, ok := stream.next(); ok; _, err, ok = stream.next() {
				if err != nil {
					t.Fatalf("SendLiveMessage() error = %v, want nil", err)
				}
			}
		})
	}
}

func TestRequestHandler_SendLiveMessage_ClusterInputAfterCancelIsRejected(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	agent := &mockAgentExecutor{CancelFunc: newLiveAgent().CancelFunc, ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			if yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) && yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
				<-release
			}
		}
	}}
	handler := newLiveInputHandler(t, agent, inProcessCluster, testutil.NewTestTaskStore())
	stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
	task := stream.opening(a2a.TaskStateWorking).(*a2a.Task)
	if _, err := handler.CancelTask(t.Context(), &a2a.CancelTaskRequest{ID: task.ID}); err != nil {
		t.Fatalf("handler.CancelTask() error = %v, want nil", err)
	}

	late := openLiveStream(t, handler, liveRequest(task, "late"))
	if _, err, _ := late.next(); !errors.Is(err, a2a.ErrUnsupportedOperation) {
		t.Fatalf("SendLiveMessage() error = %v, want %v", err, a2a.ErrUnsupportedOperation)
	}
	close(release)
}

type frontendCtxKey struct{}

// delayFrontendSnapshots delays frontend store reads until ready returns true (up to 200ms).
func delayFrontendSnapshots(store *testutil.TestTaskStore, ready func(*a2a.Task) bool) {
	store.GetFunc = func(ctx context.Context, tid a2a.TaskID) (*taskstore.StoredTask, error) {
		for deadline := time.Now().Add(200 * time.Millisecond); ctx.Value(frontendCtxKey{}) != nil && ctx.Done() != nil && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if stored, err := store.InMemory.Get(ctx, tid); err != nil || ready(stored.Task) {
				return stored, err
			}
		}
		return store.InMemory.Get(ctx, tid)
	}
}

func TestRequestHandler_SendLiveMessage_ClusterOpeningRequestStoredBeforeSnapshot(t *testing.T) {
	t.Parallel()
	task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}, Generation: 3}
	store := testutil.NewTestTaskStore().WithTasks(t, task)
	delayFrontendSnapshots(store, func(task *a2a.Task) bool { return task.Generation >= 5 })
	handler := newLiveHandler(t, newLiveAgent(), true, store)
	stream := openLiveStreamWithContext(t, context.WithValue(t.Context(), frontendCtxKey{}, true), handler, liveRequest(task, "a"))
	if diff := cmp.Diff([]string{"task TASK_STATE_INPUT_REQUIRED"}, stream.read(1)); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
}

func TestRequestHandler_SendLiveMessage_ClusterLaterRequestStoredBeforeSnapshot(t *testing.T) {
	t.Parallel()
	task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
	agent := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			for input := range execCtx.Inputs.All(ctx) {
				if input.Message.Parts[0].Text() == "2" {
					yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
					return
				}
			}
		}
	}}
	store := testutil.NewTestTaskStore().WithTasks(t, task)
	delayFrontendSnapshots(store, func(task *a2a.Task) bool { return len(task.Timeline) > 0 })
	handler := newLiveInputHandler(t, agent, inProcessCluster, store)
	stream := openLiveStreamWithContext(t, context.WithValue(t.Context(), frontendCtxKey{}, true), handler, a2a.NewLiveSubscribe(task.ID))
	stream.read(1)

	stream.requests <- liveRequest(task, "1")
	stream.requests <- liveRequest(task, "2")
	for got := stream.read(1)[0]; !strings.HasSuffix(got, string(a2a.TaskStateCompleted)); got = stream.read(1)[0] {
	}
	stream.end()
}

func TestNewClientInputPipe(t *testing.T) {
	t.Parallel()
	write, inputs := NewClientInputPipe()
	ctx, cancel := inputs.CancelOnInput(t.Context())
	defer cancel()

	first, second, third := &ClientInput{Generation: 1}, &ClientInput{Generation: 2}, &ClientInput{Generation: 3}
	write(first)
	if cause := context.Cause(ctx); !errors.Is(cause, ErrInputArrived) {
		t.Fatalf("context.Cause() = %v, want %v", cause, ErrInputArrived)
	}
	write(second)
	if diff := cmp.Diff([]*ClientInput{first, second}, inputs.Pending()); diff != "" {
		t.Fatalf("inputs.Pending() wrong result (-want +got) diff = %s", diff)
	}
	write(third)
	readCtx, stop := context.WithCancel(t.Context())
	defer stop()
	var got []*ClientInput
	for input := range inputs.All(readCtx) {
		got = append(got, input)
		stop()
	}
	if diff := cmp.Diff([]*ClientInput{third}, got); diff != "" {
		t.Fatalf("inputs.All() wrong result (-want +got) diff = %s", diff)
	}
}

type v11LiveHandler struct{ RequestHandler }

func (h v11LiveHandler) SendLiveMessage(ctx context.Context, uplink iter.Seq2[*a2a.StreamRequest, error]) iter.Seq2[a2a.Event, error] {
	if callCtx, ok := CallContextFrom(ctx); ok {
		callCtx.ProtocolVersion = a2a.Version11
	}
	return h.RequestHandler.SendLiveMessage(ctx, uplink)
}

func TestSendLiveMessage_HTTPFlushesHeadersWhenSnapshotSkipped(t *testing.T) {
	t.Parallel()
	task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}, Generation: 2}
	gen := task.Generation
	subReq := &a2a.StreamRequest{Subscribe: &a2a.SubscribeToTaskRequest{ID: task.ID, LastSeenGeneration: &gen}}

	tests := []struct {
		name    string
		handler func(RequestHandler) http.Handler
		path    string
		body    any
	}{
		{
			name:    "REST",
			handler: func(h RequestHandler) http.Handler { return NewRESTHandler(h) },
			path:    "/message:live",
			body:    subReq,
		},
		{
			name:    "JSON-RPC",
			handler: func(h RequestHandler) http.Handler { return NewJSONRPCHandler(h) },
			path:    "/",
			body:    map[string]any{"jsonrpc": "2.0", "id": 1, "method": jsonrpc.MethodSendLiveMessage, "params": subReq},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reqHandler := v11LiveHandler{NewHandler(newLiveAgent(), WithTaskStore(testutil.NewTestTaskStore().WithTasks(t, task)))}
			srv := httptest.NewServer(tc.handler(reqHandler))
			t.Cleanup(srv.Close)

			payload, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+tc.path, bytes.NewReader(payload))
			if err != nil {
				t.Fatalf("http.NewRequestWithContext() error = %v", err)
			}
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Accept", sse.ContentEventStream+", application/json")
			httpReq.Header.Set(a2a.SvcParamVersion, string(a2a.Version11))

			resp, err := srv.Client().Do(httpReq)
			if err != nil {
				t.Fatalf("client.Do() error = %v, want 200 OK SSE headers", err)
			}
			cancel()
			if err := resp.Body.Close(); err != nil {
				t.Fatalf("resp.Body.Close() error = %v", err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("resp.StatusCode = %d, want %d", resp.StatusCode, http.StatusOK)
			}
			if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, sse.ContentEventStream) {
				t.Fatalf("Content-Type = %q, want prefix %q", got, sse.ContentEventStream)
			}
		})
	}
}

func liveArtifactUpdate(tid a2a.TaskID, id a2a.ArtifactID, text string, appendChunk bool) *a2a.TaskArtifactUpdateEvent {
	return &a2a.TaskArtifactUpdateEvent{
		TaskID:   tid,
		Append:   appendChunk,
		Artifact: &a2a.Artifact{ID: id, Parts: a2a.ContentParts{a2a.NewTextPart(text)}},
	}
}

func TestRequestHandler_SendLiveMessage_UserArtifacts(t *testing.T) {
	t.Parallel()
	for _, cluster := range []bool{false, true} {
		t.Run(fmt.Sprintf("cluster=%v", cluster), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var seen []*ExecutorContext
			agent := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					mu.Lock()
					seen = append(seen, execCtx)
					mu.Unlock()
					if execCtx.StoredTask == nil && !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
						return
					}
					state := a2a.TaskStateInputRequired
					if execCtx.Message != nil && execCtx.Message.Parts[0].Text() == "done" {
						state = a2a.TaskStateCompleted
					}
					yield(a2a.NewStatusUpdateEvent(execCtx, state, nil), nil)
				}
			}}
			store := testutil.NewTestTaskStore()
			handler := newLiveHandler(t, agent, cluster, store, WithUserArtifacts(UserArtifactsConfig{}))

			openReq := &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				Message:         a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("start")),
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{liveArtifactUpdate("", "a1", "v1", false)},
			}}
			stream := openLiveStream(t, handler, openReq)
			task := stream.opening(a2a.TaskStateInputRequired).(*a2a.Task)
			if len(task.Artifacts) != 1 || task.Artifacts[0].ID != "a1" || task.Artifacts[0].Role != a2a.RoleUser {
				t.Fatalf("opening task artifacts = %+v, want [a1 ROLE_USER]", task.Artifacts)
			}

			stream.requests <- &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{liveArtifactUpdate("", "a1", "-v2", true)},
			}}
			if diff := cmp.Diff([]string{"artifact a1 -v2", "status TASK_STATE_INPUT_REQUIRED"}, stream.read(2)); diff != "" {
				t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
			}

			stream.requests <- &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				Message:         a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")),
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{liveArtifactUpdate("", "a2", "final", false)},
			}}
			close(stream.requests)
			if diff := cmp.Diff([]string{"message done", "artifact a2 final", "status TASK_STATE_COMPLETED"}, stream.read(3)); diff != "" {
				t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
			}
			stream.end()

			mu.Lock()
			defer mu.Unlock()
			if len(seen) != 3 {
				t.Fatalf("agent executions = %d, want 3", len(seen))
			}
			if seen[1].Message != nil {
				t.Fatalf("seen[1].Message = %v, want nil", seen[1].Message)
			}
			if len(seen[1].ArtifactUpdates) != 1 || seen[1].ArtifactUpdates[0].Artifact.Role != a2a.RoleUser || seen[1].ArtifactUpdates[0].Generation == 0 {
				t.Fatalf("seen[1].ArtifactUpdates = %+v, want stamped ROLE_USER update", seen[1].ArtifactUpdates)
			}
		})
	}
}

func TestRequestHandler_SendLiveMessage_UserArtifacts_OpenExistingArtifactOnly(t *testing.T) {
	t.Parallel()
	for _, cluster := range []bool{false, true} {
		t.Run(fmt.Sprintf("cluster=%v", cluster), func(t *testing.T) {
			t.Parallel()
			task := &a2a.Task{
				ID:         a2a.NewTaskID(),
				ContextID:  a2a.NewContextID(),
				Status:     a2a.TaskStatus{State: a2a.TaskStateInputRequired},
				Generation: 2,
			}
			store := testutil.NewTestTaskStore().WithTasks(t, task)
			agent := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
				}
			}}
			handler := newLiveHandler(t, agent, cluster, store, WithUserArtifacts(UserArtifactsConfig{}))
			stream := openLiveStream(t, handler, &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{liveArtifactUpdate(task.ID, "a1", "doc", false)},
			}})
			opened := stream.opening(a2a.TaskStateCompleted).(*a2a.Task)
			stream.end()
			if len(opened.Artifacts) != 1 || opened.Artifacts[0].ID != "a1" || opened.Artifacts[0].Role != a2a.RoleUser {
				t.Fatalf("opened task artifacts = %+v, want [a1 ROLE_USER]", opened.Artifacts)
			}
		})
	}
}

func TestRequestHandler_SendLiveMessage_UserArtifacts_LiveInput(t *testing.T) {
	t.Parallel()
	for _, cluster := range []liveCluster{noCluster, inProcessCluster, pullCluster, pushCluster} {
		t.Run(string(cluster), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var gotInputs []*ClientInput
			agent := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					if execCtx.StoredTask == nil && !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
						return
					}
					if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
						return
					}
					for in := range execCtx.Inputs.All(ctx) {
						mu.Lock()
						gotInputs = append(gotInputs, in)
						count := len(gotInputs)
						mu.Unlock()
						if count == 2 {
							yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
							return
						}
					}
				}
			}}
			store := testutil.NewTestTaskStore()
			handler := newLiveInputHandler(t, agent, cluster, store, WithUserArtifacts(UserArtifactsConfig{}))

			stream := openLiveStream(t, handler, liveRequest(nil, "start"))
			stream.opening(a2a.TaskStateWorking)

			stream.requests <- &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{liveArtifactUpdate("", "a1", "chunk1", false)},
			}}
			if diff := cmp.Diff([]string{"artifact a1 chunk1"}, stream.read(1)); diff != "" {
				t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
			}

			stream.requests <- &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("finish")),
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
					liveArtifactUpdate("", "a1", "chunk2", true),
					liveArtifactUpdate("", "a2", "other", false),
				},
			}}
			close(stream.requests)
			want := []string{"message finish", "artifact a1 chunk2", "artifact a2 other", "status TASK_STATE_COMPLETED"}
			if diff := cmp.Diff(want, stream.read(4)); diff != "" {
				t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
			}
			stream.end()

			mu.Lock()
			defer mu.Unlock()
			if len(gotInputs) != 2 {
				t.Fatalf("inputs count = %d, want 2", len(gotInputs))
			}
			if gotInputs[0].Message != nil || len(gotInputs[0].ArtifactUpdates) != 1 {
				t.Fatalf("gotInputs[0] = %+v, want nil Message and 1 artifact", gotInputs[0])
			}
			if gotInputs[0].ArtifactUpdates[0].Artifact.Role != a2a.RoleUser || gotInputs[0].Generation != gotInputs[0].ArtifactUpdates[0].Generation {
				t.Fatalf("gotInputs[0] role/gen = (%v, %d), want (ROLE_USER, %d)", gotInputs[0].ArtifactUpdates[0].Artifact.Role, gotInputs[0].Generation, gotInputs[0].ArtifactUpdates[0].Generation)
			}
			if gotInputs[1].Message == nil || len(gotInputs[1].ArtifactUpdates) != 2 {
				t.Fatalf("gotInputs[1] = %+v, want Message and 2 artifacts", gotInputs[1])
			}
			if gotInputs[1].Generation != gotInputs[1].ArtifactUpdates[1].Generation {
				t.Fatalf("gotInputs[1].Generation = %d, want %d", gotInputs[1].Generation, gotInputs[1].ArtifactUpdates[1].Generation)
			}
		})
	}
}

func TestRequestHandler_SendLiveMessage_UserArtifacts_UnreadInput(t *testing.T) {
	t.Parallel()
	for _, cluster := range []liveCluster{noCluster, inProcessCluster} {
		t.Run(string(cluster), func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{})
			var mu sync.Mutex
			var calls []*ExecutorContext
			agent := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					mu.Lock()
					calls = append(calls, execCtx)
					callNum := len(calls)
					mu.Unlock()
					if callNum == 1 {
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
						yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, nil), nil)
						return
					}
					yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
				}
			}}
			store := testutil.NewTestTaskStore()
			handler := newLiveInputHandler(t, agent, cluster, store, WithUserArtifacts(UserArtifactsConfig{}))

			stream := openLiveStream(t, handler, liveRequest(nil, "start"))
			task := stream.opening(a2a.TaskStateWorking).(*a2a.Task)
			curGen := a2a.TaskGeneration(2)

			stream.requests <- &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{liveArtifactUpdate("", "a1", "unread", false)},
				Config:          &a2a.SendMessageConfig{IfGenerationMatch: new(curGen)},
			}}
			close(stream.requests)
			if diff := cmp.Diff([]string{"artifact a1 unread"}, stream.read(1)); diff != "" {
				t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
			}
			close(release)
			if diff := cmp.Diff([]string{"status TASK_STATE_INPUT_REQUIRED", "status TASK_STATE_COMPLETED"}, stream.read(2)); diff != "" {
				t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
			}
			stream.end()

			mu.Lock()
			defer mu.Unlock()
			if len(calls) != 2 {
				t.Fatalf("agent calls = %d, want 2", len(calls))
			}
			if calls[1].Message != nil {
				t.Fatalf("calls[1].Message = %v, want nil", calls[1].Message)
			}
			if len(calls[1].ArtifactUpdates) != 1 || calls[1].ArtifactUpdates[0].Artifact.ID != "a1" || calls[1].ArtifactUpdates[0].Generation != 3 {
				t.Fatalf("calls[1].ArtifactUpdates = %+v, want [a1 gen=3]", calls[1].ArtifactUpdates)
			}
			stored, err := store.Get(t.Context(), task.ID)
			if err != nil {
				t.Fatalf("store.Get() error = %v, want nil", err)
			}
			// 1:submitted, 2:working, 3:artifact, 4:input-required, 5:completed (no double recording)
			if stored.Task.Generation != 5 {
				t.Fatalf("task.Generation = %d, want 5", stored.Task.Generation)
			}
		})
	}
}

func TestRequestHandler_SendLiveMessage_UserArtifacts_StreamErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		opts      []RequestHandlerOption
		req       *a2a.StreamRequest
		wantErr   error
		wantRefID string
	}{
		{
			name: "user artifacts disabled",
			req: &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{liveArtifactUpdate("", "art-1", "x", false)},
			}},
			wantErr:   a2a.ErrUnsupportedOperation,
			wantRefID: "art-1",
		},
		{
			name: "disallow collaboration on agent artifact",
			opts: []RequestHandlerOption{WithUserArtifacts(UserArtifactsConfig{DisallowCollaboration: true})},
			req: &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{liveArtifactUpdate("", "agent-art", "edit", false)},
			}},
			wantErr:   a2a.ErrInvalidParams,
			wantRefID: "agent-art",
		},
		{
			name: "append to missing artifact",
			opts: []RequestHandlerOption{WithUserArtifacts(UserArtifactsConfig{})},
			req: &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{liveArtifactUpdate("", "missing-art", "chunk", true)},
			}},
			wantErr:   a2a.ErrInvalidParams,
			wantRefID: "missing-art",
		},
		{
			name: "wrong task ID on artifact update",
			opts: []RequestHandlerOption{WithUserArtifacts(UserArtifactsConfig{})},
			req: &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
				ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{liveArtifactUpdate("other-task", "art-2", "x", false)},
			}},
			wantErr:   a2a.ErrInvalidParams,
			wantRefID: "art-2",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			agent := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					if execCtx.StoredTask == nil {
						if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
							return
						}
						art := a2a.NewArtifactUpdateEvent(execCtx, "agent-art", a2a.NewTextPart("from-agent"))
						art.Append = false
						if !yield(art, nil) {
							return
						}
						yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, nil), nil)
						return
					}
					yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
				}
			}}
			store := testutil.NewTestTaskStore()
			handler := newLiveHandler(t, agent, false, store, tc.opts...)
			stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
			task := stream.opening(a2a.TaskStateInputRequired).(*a2a.Task)
			before, err := store.Get(t.Context(), task.ID)
			if err != nil {
				t.Fatalf("store.Get() error = %v, want nil", err)
			}

			stream.requests <- tc.req
			ev, err, ok := stream.next()
			if err != nil || !ok {
				t.Fatalf("SendLiveMessage() = (%v, %v, %v), want StreamError", ev, err, ok)
			}
			streamErr, ok := ev.(*a2a.StreamError)
			if !ok {
				t.Fatalf("event = %T, want *a2a.StreamError", ev)
			}
			if !errors.Is(streamErr.Err, tc.wantErr) {
				t.Fatalf("StreamError.Err = %v, want %v", streamErr.Err, tc.wantErr)
			}
			if streamErr.ReferenceID != tc.wantRefID {
				t.Fatalf("StreamError.ReferenceID = %q, want %q", streamErr.ReferenceID, tc.wantRefID)
			}

			after, err := store.Get(t.Context(), task.ID)
			if err != nil {
				t.Fatalf("store.Get() error = %v, want nil", err)
			}
			if after.Task.Generation != before.Task.Generation {
				t.Fatalf("task.Generation mutated on StreamError: got %d, want %d", after.Task.Generation, before.Task.Generation)
			}

			stream.requests <- liveRequest(task, "done")
			close(stream.requests)
			if diff := cmp.Diff([]string{"message done", "status TASK_STATE_COMPLETED"}, stream.read(2)); diff != "" {
				t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
			}
			stream.end()
		})
	}
}
