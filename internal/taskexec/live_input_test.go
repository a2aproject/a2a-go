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

package taskexec

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/eventpipe"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
)

// liveExecution writes its interim task, if any, right away and its final task once released, and queues every input.
// interimDone is closed once the interim task is processed. Processing of the final task waits until proceed is
// closed, and ending is closed when it starts.
type liveExecution struct {
	interim, final           *a2a.Task
	inbox                    *Inbox[*Input]
	release, ending, proceed chan struct{}
	interimDone              chan struct{}
}

func (e *liveExecution) Execute(ctx context.Context, q eventpipe.Writer) error {
	if e.interim != nil {
		if err := q.Write(ctx, e.interim); err != nil {
			return err
		}
	}
	select {
	case <-e.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := q.Write(ctx, e.final); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func (e *liveExecution) Prelude() []a2a.Event {
	return nil
}

func (e *liveExecution) Process(ctx context.Context, event a2a.Event) (*ProcessorResult, error) {
	if in, ok := event.(*Input); ok {
		e.inbox.Write(in)
		in.Accept()
		return &ProcessorResult{}, nil
	}
	if event == e.interim {
		close(e.interimDone)
		return &ProcessorResult{}, nil
	}
	close(e.ending)
	<-e.proceed
	return &ProcessorResult{ExecutionResult: e.final}, nil
}

func (e *liveExecution) ProcessError(ctx context.Context, err error) (*ProcessorResult, error) {
	return nil, err
}

func (e *liveExecution) Cleanup(context.Context, a2a.SendMessageResult, error) {}

func TestManager_SubmitLiveInput(t *testing.T) {
	t.Parallel()
	for _, cluster := range []bool{false, true} {
		t.Run(fmt.Sprintf("cluster=%v", cluster), func(t *testing.T) {
			t.Parallel()
			testSubmitLiveInput(t, cluster)
		})
	}
}

func running(ctx context.Context, manager Manager, tid a2a.TaskID) bool {
	if m, ok := manager.(*distributedManager); ok {
		return m.workHandler.runningExecution(tid) != nil
	}
	_, err := manager.Resubscribe(ctx, &a2a.SubscribeToTaskRequest{ID: tid})
	return err == nil
}

func testSubmitLiveInput(t *testing.T, cluster bool) {
	errNotStarted := errors.New("not started")
	tests := []struct {
		name             string
		final            a2a.TaskState
		offerWhileEnding bool
		wantNext         bool
	}{
		{name: "unread input starts the next execution", final: a2a.TaskStateInputRequired, wantNext: true},
		{name: "unread input is dropped when the task completes", final: a2a.TaskStateCompleted},
		{name: "input offered while the execution ends is offered again", final: a2a.TaskStateCompleted, offerWhileEnding: true, wantNext: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
			execution := &liveExecution{
				final:   &a2a.Task{ID: task.ID, ContextID: task.ContextID, Status: a2a.TaskStatus{State: tc.final}},
				release: make(chan struct{}),
				ending:  make(chan struct{}),
				proceed: make(chan struct{}),
			}
			created := make(chan *a2a.SendMessageRequest, 2)
			var calls atomic.Int32
			factory := &testFactory{CreateExecutorFn: func(_ context.Context, _ a2a.TaskID, req *a2a.SendMessageRequest, inbox *Inbox[*Input]) (Executor, Processor, Cleaner, error) {
				created <- req
				if calls.Add(1) > 1 {
					return nil, nil, nil, errNotStarted
				}
				execution.inbox = inbox
				return execution, execution, execution, nil
			}}
			store := testutil.NewTestTaskStore().WithTasks(t, task)
			manager := NewLocalManager(LocalManagerConfig{Factory: factory, TaskStore: store, LiveInput: true})
			if cluster {
				manager = NewDistributedManager(DistributedManagerConfig{
					Factory: factory, TaskStore: store, QueueManager: eventqueue.NewInMemoryManager(), WorkQueue: workqueue.NewInMemory(nil), LiveInput: true,
				})
			}
			sub, err := manager.Execute(t.Context(), &a2a.SendMessageRequest{Message: a2a.NewMessageForTask(a2a.MessageRoleUser, task, a2a.NewTextPart("a"))})
			if err != nil {
				t.Fatalf("manager.Execute() error = %v, want nil", err)
			}
			<-created

			liveSub, err := manager.SubscribeLive(t.Context(), a2a.NewLiveSubscribe(task.ID), true)
			if err != nil {
				t.Fatalf("manager.SubscribeLive() error = %v, want nil", err)
			}

			input := &a2a.SendMessageRequest{Message: a2a.NewMessageForTask(a2a.MessageRoleUser, task, a2a.NewTextPart("b"))}
			if tc.offerWhileEnding {
				close(execution.release)
				<-execution.ending
				time.AfterFunc(10*time.Millisecond, func() { close(execution.proceed) })
			} else {
				close(execution.proceed)
			}
			err = liveSub.Submit(t.Context(), input)
			if tc.offerWhileEnding && !cluster {
				if !errors.Is(err, errNotStarted) {
					t.Fatalf("liveSub.Submit() error = %v, want %v", err, errNotStarted)
				}
			} else if err != nil {
				t.Fatalf("liveSub.Submit() error = %v, want nil", err)
			}
			if !tc.offerWhileEnding {
				close(execution.release)
			}

			if tc.wantNext {
				select {
				case got := <-created:
					if got.Message.ID != input.Message.ID {
						t.Fatalf("factory.CreateExecutor() message = %v, want %v", got.Message.ID, input.Message.ID)
					}
				case <-time.After(time.Second):
					t.Fatal("factory.CreateExecutor() was not called for the input")
				}
				return
			}
			for range sub.Events(t.Context()) {
			}
			for deadline := time.Now().Add(time.Second); running(t.Context(), manager, task.ID); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("execution still running, want it to end")
				}
			}
			next := &a2a.SendMessageRequest{Message: a2a.NewMessageForTask(a2a.MessageRoleUser, task, a2a.NewTextPart("c"))}
			err = liveSub.Submit(t.Context(), next)
			if !cluster && !errors.Is(err, errNotStarted) {
				t.Fatalf("liveSub.Submit() error = %v, want %v", err, errNotStarted)
			} else if cluster && err != nil {
				t.Fatalf("liveSub.Submit() error = %v, want nil", err)
			}
			if got := <-created; got.Message.ID != next.Message.ID {
				t.Fatalf("factory.CreateExecutor() message = %v, want %v", got.Message.ID, next.Message.ID)
			}
		})
	}
}

func TestManager_SubmitLiveInputKeepsFollowUpsWaiting(t *testing.T) {
	t.Parallel()
	task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	execution := &liveExecution{
		interim:     &a2a.Task{ID: task.ID, ContextID: task.ContextID, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
		final:       &a2a.Task{ID: task.ID, ContextID: task.ContextID, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
		release:     make(chan struct{}),
		ending:      make(chan struct{}),
		proceed:     make(chan struct{}),
		interimDone: make(chan struct{}),
	}
	close(execution.proceed)
	var calls atomic.Int32
	factory := &testFactory{CreateExecutorFn: func(_ context.Context, _ a2a.TaskID, _ *a2a.SendMessageRequest, inbox *Inbox[*Input]) (Executor, Processor, Cleaner, error) {
		if calls.Add(1) > 1 {
			return nil, nil, nil, fmt.Errorf("not started")
		}
		execution.inbox = inbox
		return execution, execution, execution, nil
	}}
	store := testutil.NewTestTaskStore().WithTasks(t, task)
	manager := NewLocalManager(LocalManagerConfig{Factory: factory, TaskStore: store, LiveInput: true})
	request := func(text string) *a2a.SendMessageRequest {
		return &a2a.SendMessageRequest{Message: a2a.NewMessageForTask(a2a.MessageRoleUser, task, a2a.NewTextPart(text))}
	}
	sub, err := manager.Execute(t.Context(), request("a"))
	if err != nil {
		t.Fatalf("manager.Execute() error = %v, want nil", err)
	}
	<-execution.interimDone
	liveSub, err := manager.SubscribeLive(t.Context(), a2a.NewLiveSubscribe(task.ID), true)
	if err != nil {
		t.Fatalf("manager.SubscribeLive() error = %v, want nil", err)
	}
	if err := liveSub.Submit(t.Context(), request("b")); err != nil {
		t.Fatalf("liveSub.Submit() error = %v, want nil", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := manager.Execute(ctx, request("c")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("manager.Execute() error = %v, want it to wait for the interrupted execution", err)
	}
	close(execution.release)
	for range sub.Events(t.Context()) {
	}
}

func TestInput_TaskInfo_ArtifactOnly(t *testing.T) {
	t.Parallel()
	in := &Input{
		Request: &a2a.SendMessageRequest{
			ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
				TaskID:    "t1",
				ContextID: "c1",
				Artifact:  &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{a2a.NewTextPart("x")}},
			}},
		},
	}
	want := a2a.TaskInfo{TaskID: "t1", ContextID: "c1"}
	if got := in.TaskInfo(); got != want {
		t.Fatalf("in.TaskInfo() = %+v, want %+v", got, want)
	}
}

func TestTaskAppliedRequest_ExistingArtifactRequiresUpdatedEndGeneration(t *testing.T) {
	t.Parallel()
	req := newAppliedRequest(&a2a.SendMessageRequest{
		ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{
			TaskID:   "t1",
			Append:   true,
			Artifact: &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{a2a.NewTextPart("v2")}},
		}},
	})
	beforeUpdate := &taskstore.StoredTask{
		Version: 3,
		Task: &a2a.Task{
			ID:         "t1",
			Generation: 3,
			Artifacts:  []*a2a.Artifact{{ID: "a1", StartGeneration: 2, EndGeneration: 2}},
		},
	}
	if taskAppliedRequest(beforeUpdate, req, 2, 2) {
		t.Fatalf("taskAppliedRequest() = true before artifact EndGeneration advanced, want false")
	}
	afterUpdate := &taskstore.StoredTask{
		Version: 4,
		Task: &a2a.Task{
			ID:         "t1",
			Generation: 4,
			Artifacts:  []*a2a.Artifact{{ID: "a1", StartGeneration: 2, EndGeneration: 4}},
		},
	}
	if !taskAppliedRequest(afterUpdate, req, 2, 2) {
		t.Fatalf("taskAppliedRequest() = false after artifact EndGeneration advanced, want true")
	}
}
