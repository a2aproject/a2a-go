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
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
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

// liveStream sends requests to SendLiveMessage and reads its events one at a time.
type liveStream struct {
	t        *testing.T
	callCtx  *CallContext
	requests chan *a2a.StreamRequest
	next     func() (a2a.Event, error, bool)
}

func openLiveStream(t *testing.T, handler RequestHandler, first *a2a.StreamRequest) *liveStream {
	t.Helper()
	ctx, callCtx := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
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

// opening reads the events of the execution started by the opening request until the agent reports the provided
// state. The agent's events can be merged into the opening snapshot.
func (s *liveStream) opening(state a2a.TaskState) {
	s.t.Helper()
	for got := ""; !strings.HasSuffix(got, string(state)); got = s.read(1)[0] {
	}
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

			t.Run("context deadline ends stream with error", func(t *testing.T) {
				t.Parallel()
				handler := newLiveHandler(t, newLiveAgent(), cluster, testutil.NewTestTaskStore())
				ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
				defer cancel()
				ctx, _ = NewCallContext(ctx, NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
				input := func(yield func(*a2a.StreamRequest, error) bool) {
					if !yield(liveRequest(nil, "hi"), nil) {
						return
					}
					<-ctx.Done()
				}
				var gotErr error
				for _, err := range handler.SendLiveMessage(ctx, input) {
					if err != nil {
						gotErr = err
					}
				}
				if !errors.Is(gotErr, context.DeadlineExceeded) {
					t.Fatalf("SendLiveMessage() error = %v, want %v", gotErr, context.DeadlineExceeded)
				}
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

type readerTrackingQueueManager struct {
	eventqueue.Manager
	openReaders atomic.Int32
}

func (m *readerTrackingQueueManager) CreateReader(ctx context.Context, taskID a2a.TaskID) (eventqueue.Reader, error) {
	reader, err := m.Manager.CreateReader(ctx, taskID)
	if err != nil {
		return nil, err
	}
	m.openReaders.Add(1)
	return &readerTrackingReader{Reader: reader, openReaders: &m.openReaders}, nil
}

type readerTrackingReader struct {
	eventqueue.Reader
	openReaders *atomic.Int32
	closed      atomic.Bool
}

func (r *readerTrackingReader) Close() error {
	if r.closed.CompareAndSwap(false, true) {
		r.openReaders.Add(-1)
	}
	return r.Reader.Close()
}

func TestRequestHandler_SendLiveMessage_ClusterSingleReaderForFollowUps(t *testing.T) {
	t.Parallel()
	qm := &readerTrackingQueueManager{Manager: newCleanableQueueManager(t)}
	handler := NewHandler(newLiveAgent(), WithClusterMode(ClusterConfig{
		QueueManager: qm,
		WorkQueue:    testutil.NewInMemoryWorkQueue(),
		TaskStore:    testutil.NewTestTaskStore(),
	}))

	stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
	stream.opening(a2a.TaskStateInputRequired)

	stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("again")))
	want := []string{"message again", "status TASK_STATE_INPUT_REQUIRED"}
	if diff := cmp.Diff(want, stream.read(2)); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
	if got := qm.openReaders.Load(); got != 1 {
		t.Fatalf("open eventqueue readers during session = %d, want 1", got)
	}

	stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")))
	close(stream.requests)
	want = []string{"message done", "status TASK_STATE_COMPLETED"}
	if diff := cmp.Diff(want, stream.read(2)); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
	stream.end()

	if got := qm.openReaders.Load(); got != 0 {
		t.Fatalf("open eventqueue readers = %d, want 0", got)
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

type strictCtxQueueManager struct{ eventqueue.Manager }

func (m strictCtxQueueManager) CreateReader(ctx context.Context, taskID a2a.TaskID) (eventqueue.Reader, error) {
	r, err := m.Manager.CreateReader(ctx, taskID)
	if err != nil {
		return nil, err
	}
	return strictCtxReader{r}, nil
}

type strictCtxReader struct{ eventqueue.Reader }

func (r strictCtxReader) Read(ctx context.Context) (*eventqueue.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r.Reader.Read(ctx)
}

func TestRequestHandler_SendLiveMessage_LocalConcurrentSendStreamingDrainsCustomQueue(t *testing.T) {
	t.Parallel()
	store := testutil.NewTestTaskStore()
	handler := NewHandler(
		newLiveAgent(),
		WithTaskStore(store),
		WithEventQueueManager(strictCtxQueueManager{newCleanableQueueManager(t)}),
	)

	stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
	first, err, ok := stream.next()
	if err != nil || !ok {
		t.Fatalf("SendLiveMessage() = (%v, %v, %v), want opening event", first, err, ok)
	}
	if !strings.HasSuffix(describeLiveEvent(first), string(a2a.TaskStateInputRequired)) {
		stream.opening(a2a.TaskStateInputRequired)
	}
	tid := first.TaskInfo().TaskID

	ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("again"))
	msg.TaskID = tid
	var got []string
	for ev, err := range handler.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: msg}) {
		if err != nil {
			t.Fatalf("SendStreamingMessage() error = %v, want nil", err)
		}
		got = append(got, describeLiveEvent(ev))
	}
	want := []string{"message again", "status TASK_STATE_INPUT_REQUIRED"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("SendStreamingMessage() wrong result (-want +got) diff = %s", diff)
	}

	if diff := cmp.Diff(want, stream.read(2)); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
	stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")))
	close(stream.requests)
	wantDone := []string{"message done", "status TASK_STATE_COMPLETED"}
	if diff := cmp.Diff(wantDone, stream.read(2)); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
	stream.end()
}

func TestRequestHandler_SendLiveMessage_LocalFailedSendStreamingDoesNotLeakNextExec(t *testing.T) {
	t.Parallel()
	handler := newLiveHandler(t, newLiveAgent(), false, testutil.NewTestTaskStore())

	stream := openLiveStream(t, handler, liveRequest(nil, "hi"))
	first, err, ok := stream.next()
	if err != nil || !ok {
		t.Fatalf("SendLiveMessage() = (%v, %v, %v), want opening event", first, err, ok)
	}
	if !strings.HasSuffix(describeLiveEvent(first), string(a2a.TaskStateInputRequired)) {
		stream.opening(a2a.TaskStateInputRequired)
	}
	tid := first.TaskInfo().TaskID

	ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
	badMsg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("bad"))
	badMsg.TaskID = tid
	badMsg.ContextID = "wrong-context"
	subIter := handler.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: badMsg})

	stream.requests <- a2a.NewLiveMessage(a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("done")))
	close(stream.requests)
	wantDone := []string{"message done", "status TASK_STATE_COMPLETED"}
	if diff := cmp.Diff(wantDone, stream.read(2)); diff != "" {
		t.Fatalf("SendLiveMessage() wrong result (-want +got) diff = %s", diff)
	}
	stream.end()

	var gotErr error
	for ev, err := range subIter {
		if err != nil {
			gotErr = err
			break
		}
		t.Fatalf("SendStreamingMessage() yielded unexpected event %T, want error %v", ev, a2a.ErrInvalidParams)
	}
	if !errors.Is(gotErr, a2a.ErrInvalidParams) {
		t.Fatalf("SendStreamingMessage() error = %v, want %v", gotErr, a2a.ErrInvalidParams)
	}
}
