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
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
	"github.com/google/go-cmp/cmp"
)

func TestClusterFrontend_GetExecution(t *testing.T) {
	taskSeed := &a2a.Task{ID: a2a.NewTaskID()}

	tests := []struct {
		name        string
		taskID      a2a.TaskID
		getTaskErr  error
		wantSuccess bool
		wantErr     bool
	}{
		{
			name:        "task exists",
			taskID:      taskSeed.ID,
			wantSuccess: true,
		},
		{
			name:        "task does not exist",
			taskID:      a2a.NewTaskID(),
			wantSuccess: false,
		},
		{
			name:        "store error",
			getTaskErr:  fmt.Errorf("store failed"),
			wantSuccess: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
			store.GetFunc = func(ctx context.Context, tid a2a.TaskID) (*taskstore.StoredTask, error) {
				if tc.getTaskErr != nil {
					return nil, tc.getTaskErr
				}
				return store.InMemory.Get(ctx, tid)
			}

			frontend := NewDistributedManager(DistributedManagerConfig{
				TaskStore:    store,
				QueueManager: testutil.NewTestQueueManager(),
				WorkQueue:    testutil.NewTestWorkQueue(),
			})

			_, err := frontend.Resubscribe(t.Context(), &a2a.SubscribeToTaskRequest{ID: tc.taskID})
			if err != nil && tc.wantSuccess {
				t.Errorf("GetExecution() error = %v, want %v", err, tc.wantSuccess)
			}
		})
	}
}

func TestClusterFrontend_Execute(t *testing.T) {
	taskSeed := &a2a.Task{ID: a2a.NewTaskID()}
	genTaskSeed := &a2a.Task{ID: a2a.NewTaskID(), Generation: 4}
	terminalStateTaskSeed := &a2a.Task{ID: a2a.NewTaskID(), Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}

	tests := []struct {
		name           string
		req            *a2a.SendMessageRequest
		storedTask     *a2a.Task
		getTaskErr     error
		getQueueErr    error
		writeQueueErr  error
		queueClosed    bool
		wantTaskID     a2a.TaskID
		wantQueueWrite *workqueue.Payload
		wantErr        error
	}{
		{
			name: "execute new task",
			req:  &a2a.SendMessageRequest{Message: &a2a.Message{Role: a2a.MessageRoleUser}},
			wantQueueWrite: &workqueue.Payload{
				Type: workqueue.PayloadTypeExecute,
				ExecuteRequest: &a2a.SendMessageRequest{
					Message: &a2a.Message{Role: a2a.MessageRoleUser},
				},
			},
		},
		{
			name: "execute existing task",
			req:  &a2a.SendMessageRequest{Message: &a2a.Message{TaskID: taskSeed.ID, Role: a2a.MessageRoleUser}},
			wantQueueWrite: &workqueue.Payload{
				TaskID: taskSeed.ID,
				Type:   workqueue.PayloadTypeExecute,
				ExecuteRequest: &a2a.SendMessageRequest{
					Message: &a2a.Message{TaskID: taskSeed.ID, Role: a2a.MessageRoleUser},
				},
			},
		},
		{
			name: "ifGenerationMatch mismatch rejected before enqueue",
			req: &a2a.SendMessageRequest{
				Message: &a2a.Message{TaskID: genTaskSeed.ID, Role: a2a.MessageRoleUser},
				Config:  &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(2))},
			},
			wantErr: a2a.ErrTaskGenerationMismatch,
		},
		{
			name: "ifGenerationMatch matching enqueues",
			req: &a2a.SendMessageRequest{
				Message: &a2a.Message{TaskID: genTaskSeed.ID, Role: a2a.MessageRoleUser},
				Config:  &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(4))},
			},
			wantQueueWrite: &workqueue.Payload{
				TaskID: genTaskSeed.ID,
				Type:   workqueue.PayloadTypeExecute,
				ExecuteRequest: &a2a.SendMessageRequest{
					Message: &a2a.Message{TaskID: genTaskSeed.ID, Role: a2a.MessageRoleUser},
					Config:  &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(4))},
				},
			},
		},
		{
			name: "ifGenerationMatch ignored for new task",
			req: &a2a.SendMessageRequest{
				Message: &a2a.Message{Role: a2a.MessageRoleUser},
				Config:  &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(9))},
			},
			wantQueueWrite: &workqueue.Payload{
				Type: workqueue.PayloadTypeExecute,
				ExecuteRequest: &a2a.SendMessageRequest{
					Message: &a2a.Message{Role: a2a.MessageRoleUser},
					Config:  &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(9))},
				},
			},
		},
		{
			name:    "nil request",
			wantErr: a2a.ErrInvalidParams,
		},
		{
			name:    "nil message field",
			req:     &a2a.SendMessageRequest{},
			wantErr: a2a.ErrInvalidParams,
		},
		{
			name:       "task not found",
			req:        &a2a.SendMessageRequest{Message: &a2a.Message{TaskID: a2a.NewTaskID()}},
			getTaskErr: a2a.ErrTaskNotFound,
			wantErr:    a2a.ErrTaskNotFound,
		},
		{
			name:       "store error",
			req:        &a2a.SendMessageRequest{Message: &a2a.Message{TaskID: taskSeed.ID}},
			getTaskErr: fmt.Errorf("store failed"),
			wantErr:    fmt.Errorf("store failed"),
		},
		{
			name: "context ID mismatch",
			req: &a2a.SendMessageRequest{
				Message: &a2a.Message{TaskID: taskSeed.ID, ContextID: "not-" + taskSeed.ContextID},
			},
			wantErr: a2a.ErrInvalidParams,
		},
		{
			name:    "task in terminal state",
			req:     &a2a.SendMessageRequest{Message: &a2a.Message{TaskID: terminalStateTaskSeed.ID}},
			wantErr: a2a.ErrUnsupportedOperation,
		},
		{
			name:        "queue creation error",
			req:         &a2a.SendMessageRequest{Message: &a2a.Message{Role: a2a.MessageRoleUser}},
			getQueueErr: fmt.Errorf("queue failed"),
			wantErr:     fmt.Errorf("queue failed"),
		},
		{
			name:          "work queue write error",
			req:           &a2a.SendMessageRequest{Message: &a2a.Message{Role: a2a.MessageRoleUser}},
			writeQueueErr: fmt.Errorf("write failed"),
			wantErr:       fmt.Errorf("write failed"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := testutil.NewTestTaskStore().WithTasks(t, taskSeed, genTaskSeed, terminalStateTaskSeed)
			store.GetFunc = func(ctx context.Context, tid a2a.TaskID) (*taskstore.StoredTask, error) {
				if tc.getTaskErr != nil {
					return nil, tc.getTaskErr
				}
				return store.InMemory.Get(ctx, tid)
			}

			queue := testutil.NewTestEventQueue()
			queueClosed := false
			queue.CloseFunc = func() error {
				queueClosed = true
				return nil
			}
			qm := testutil.NewTestQueueManager()
			if tc.getQueueErr != nil {
				qm.SetError(tc.getQueueErr)
			} else {
				qm.SetQueue(queue)
			}

			wq := testutil.NewTestWorkQueue()
			wq.WriteErr = tc.writeQueueErr
			frontend := NewDistributedManager(DistributedManagerConfig{
				TaskStore:    store,
				QueueManager: qm,
				WorkQueue:    wq,
			})

			sub, err := frontend.Execute(ctx, tc.req)
			if err != nil {
				if tc.wantErr == nil {
					t.Fatalf("Execute() error = %v, want nil", err)
				}
				if !errors.Is(err, tc.wantErr) && !strings.Contains(err.Error(), tc.wantErr.Error()) {
					t.Fatalf("Execute() error = %v, want %v", err, tc.wantErr)
				}
				if tc.queueClosed && !queueClosed {
					t.Error("queue was not closed on write error")
				}
				return
			}

			if tc.wantErr != nil {
				t.Fatalf("Execute() error = nil, want %v", tc.wantErr)
			}
			if sub == nil {
				t.Error("Execute() returned nil execution or subscription")
			}
			if tc.wantQueueWrite != nil && len(wq.Payloads) != 1 {
				t.Errorf("Execute() wrote %d payloads, want %v", len(wq.Payloads), *tc.wantQueueWrite)
			}
			if queueClosed {
				t.Error("Execute() success, but queue was closed")
			}
			if tc.wantQueueWrite != nil {
				if tc.wantQueueWrite.TaskID == "" { // check task ID was generated
					if wq.Payloads[0].TaskID == "" {
						t.Fatalf("Execute() wrote payload without taskID")
					}
					tc.wantQueueWrite.TaskID = wq.Payloads[0].TaskID
				}
				if diff := cmp.Diff(tc.wantQueueWrite, wq.Payloads[0]); diff != "" {
					t.Errorf("Execute() payload mismatch (-want +got):\n%s", diff)
				}
			}
		})
	}
}

func TestClusterFrontend_SummaryReads(t *testing.T) {
	t.Parallel()
	taskSeed := &a2a.Task{ID: a2a.NewTaskID()}

	tests := []struct {
		name string
		call func(ctx context.Context, m Manager) error
	}{
		{
			name: "Resubscribe",
			call: func(ctx context.Context, m Manager) error {
				_, err := m.Resubscribe(ctx, &a2a.SubscribeToTaskRequest{ID: taskSeed.ID})
				return err
			},
		},
		{
			name: "Execute existing task",
			call: func(ctx context.Context, m Manager) error {
				_, err := m.Execute(ctx, &a2a.SendMessageRequest{Message: &a2a.Message{TaskID: taskSeed.ID, Role: a2a.MessageRoleUser}})
				return err
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotViews []a2a.TaskView
			store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
			store.GetViewFunc = func(ctx context.Context, tid a2a.TaskID, view a2a.TaskView) (*taskstore.StoredTask, error) {
				gotViews = append(gotViews, view)
				return store.InMemory.Get(ctx, tid)
			}
			frontend := NewDistributedManager(DistributedManagerConfig{
				TaskStore:    store,
				QueueManager: testutil.NewTestQueueManager(),
				WorkQueue:    testutil.NewTestWorkQueue(),
			})

			if err := tc.call(t.Context(), frontend); err != nil {
				t.Fatalf("%s() error = %v, want nil", tc.name, err)
			}
			if diff := cmp.Diff([]a2a.TaskView{a2a.TaskViewSummary}, gotViews); diff != "" {
				t.Fatalf("store.GetView() wrong views (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestClusterFrontend_EncodeContextError(t *testing.T) {
	t.Parallel()

	codec := &testContextCodec{encodeErr: fmt.Errorf("encode failed")}

	t.Run("execute", func(t *testing.T) {
		t.Parallel()

		frontend := NewDistributedManager(DistributedManagerConfig{
			TaskStore:    testutil.NewTestTaskStore(),
			QueueManager: testutil.NewTestQueueManager(),
			WorkQueue:    testutil.NewTestWorkQueue(),
			ContextCodec: codec,
		})

		_, err := frontend.Execute(t.Context(), &a2a.SendMessageRequest{
			Message: &a2a.Message{Role: a2a.MessageRoleUser},
		})
		if err == nil || !strings.Contains(err.Error(), "encode failed") {
			t.Fatalf("Execute() error = %v, want to contain %q", err, "encode failed")
		}
	})

	t.Run("cancel", func(t *testing.T) {
		t.Parallel()

		tid := a2a.NewTaskID()
		store := testutil.NewTestTaskStore().WithTasks(t,
			&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
		)

		frontend := NewDistributedManager(DistributedManagerConfig{
			TaskStore:    store,
			QueueManager: testutil.NewTestQueueManager(),
			WorkQueue:    testutil.NewTestWorkQueue(),
			ContextCodec: codec,
		})

		_, err := frontend.Cancel(t.Context(), &a2a.CancelTaskRequest{ID: tid})
		if err == nil || !strings.Contains(err.Error(), "encode failed") {
			t.Fatalf("Cancel() error = %v, want to contain %q", err, "encode failed")
		}
	})
}

func TestClusterFrontend_Cancel_EncodeContextErrorClosesQueue(t *testing.T) {
	t.Parallel()

	tid := a2a.NewTaskID()
	store := testutil.NewTestTaskStore()
	store.GetFunc = func(ctx context.Context, taskID a2a.TaskID) (*taskstore.StoredTask, error) {
		return &taskstore.StoredTask{Task: &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}}, nil
	}

	queue := testutil.NewTestEventQueue()
	queueClosed := false
	queue.CloseFunc = func() error {
		queueClosed = true
		return nil
	}
	qm := testutil.NewTestQueueManager()
	qm.SetQueue(queue)

	frontend := NewDistributedManager(DistributedManagerConfig{
		TaskStore:    store,
		QueueManager: qm,
		WorkQueue:    testutil.NewTestWorkQueue(),
		ContextCodec: &testContextCodec{encodeErr: fmt.Errorf("encode failed")},
	})

	_, err := frontend.Cancel(t.Context(), &a2a.CancelTaskRequest{ID: tid})
	if err == nil || !strings.Contains(err.Error(), "encode failed") {
		t.Fatalf("Cancel() error = %v, want to contain %q", err, "encode failed")
	}
	if !queueClosed {
		t.Fatal("Cancel() must close the event-queue reader when context encoding fails")
	}
}

type testContextCodec struct {
	encodeErr error
	decodeErr error
}

func (c *testContextCodec) Encode(ctx context.Context) (map[string]any, error) {
	return nil, c.encodeErr
}

func (c *testContextCodec) Decode(ctx context.Context, data map[string]any) (context.Context, error) {
	return ctx, c.decodeErr
}

func TestClusterFrontend_Cancel(t *testing.T) {
	tid := a2a.NewTaskID()

	tests := []struct {
		name           string
		getTaskResults []*a2a.Task
		getTaskErr     error
		writeQueueErr  error
		events         []a2a.Event
		wantQueueWrite *workqueue.Payload
		wantResult     *a2a.Task
		wantErrContain string
	}{
		{
			name: "cancel running task",
			getTaskResults: []*a2a.Task{
				{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
			},
			wantQueueWrite: &workqueue.Payload{
				Type:          workqueue.PayloadTypeCancel,
				TaskID:        tid,
				CancelRequest: &a2a.CancelTaskRequest{ID: tid},
			},
			wantResult: &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
		},
		{
			name: "cancel input-required task",
			getTaskResults: []*a2a.Task{
				{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
			},
			events: []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}}},
			wantQueueWrite: &workqueue.Payload{
				Type:          workqueue.PayloadTypeCancel,
				TaskID:        tid,
				CancelRequest: &a2a.CancelTaskRequest{ID: tid},
			},
			wantResult: &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
		},
		{
			name: "input-required task cancelation refused",
			getTaskResults: []*a2a.Task{
				{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
			},
			events: []a2a.Event{&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}},
			wantQueueWrite: &workqueue.Payload{
				Type:          workqueue.PayloadTypeCancel,
				TaskID:        tid,
				CancelRequest: &a2a.CancelTaskRequest{ID: tid},
			},
			wantErrContain: a2a.ErrTaskNotCancelable.Error(),
		},
		{
			name: "failed to cancel task",
			getTaskResults: []*a2a.Task{
				{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			wantQueueWrite: &workqueue.Payload{
				Type:          workqueue.PayloadTypeCancel,
				TaskID:        tid,
				CancelRequest: &a2a.CancelTaskRequest{ID: tid},
			},
			wantErrContain: a2a.ErrTaskNotCancelable.Error(),
		},
		{
			name:           "already canceled",
			getTaskResults: []*a2a.Task{{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}}},
			wantResult:     &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
		},
		{
			name:           "non-cancelable state",
			getTaskResults: []*a2a.Task{{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}},
			wantErrContain: a2a.ErrTaskNotCancelable.Error(),
		},
		{
			name:           "task not found",
			getTaskErr:     a2a.ErrTaskNotFound,
			wantErrContain: a2a.ErrTaskNotFound.Error(),
		},
		{
			name:           "store error",
			getTaskErr:     fmt.Errorf("store failed"),
			wantErrContain: "store failed",
		},
		{
			name:           "work queue write error",
			getTaskResults: []*a2a.Task{{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}},
			writeQueueErr:  fmt.Errorf("write failed"),
			wantErrContain: "write failed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := testutil.NewTestTaskStore()
			getResults := tc.getTaskResults
			store.GetFunc = func(ctx context.Context, taskID a2a.TaskID) (*taskstore.StoredTask, error) {
				if len(getResults) == 0 && tc.getTaskErr != nil {
					return nil, tc.getTaskErr
				}
				if len(getResults) == 0 {
					return nil, a2a.ErrTaskNotFound
				}
				result := getResults[0]
				getResults = getResults[1:]
				return &taskstore.StoredTask{Task: result}, nil
			}

			wq := testutil.NewTestWorkQueue()
			wq.WriteErr = tc.writeQueueErr

			qm := testutil.NewTestQueueManager()
			if tc.events != nil {
				queue := testutil.NewTestEventQueue()
				events := tc.events
				queue.ReadFunc = func(ctx context.Context) (*eventqueue.Message, error) {
					if len(events) == 0 {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					event := events[0]
					events = events[1:]
					return &eventqueue.Message{Event: event}, nil
				}
				qm.SetQueue(queue)
			}

			frontend := NewDistributedManager(DistributedManagerConfig{
				TaskStore:    store,
				QueueManager: qm,
				WorkQueue:    wq,
			})

			gotTask, err := frontend.Cancel(t.Context(), &a2a.CancelTaskRequest{ID: tid})
			if err != nil {
				if tc.wantErrContain == "" {
					t.Fatalf("Cancel() error = %v, want nil", err)
				}
				if !strings.Contains(err.Error(), tc.wantErrContain) {
					t.Fatalf("Cancel() error = %v, want %v", err, tc.wantErrContain)
				}
				return
			}
			if tc.wantErrContain != "" {
				t.Fatalf("Cancel() error = nil, want %v", tc.wantErrContain)
			}
			if tc.wantQueueWrite == nil && len(wq.Payloads) != 0 {
				t.Fatalf("Cancel() wrote %d payloads, want 0", len(wq.Payloads))
			}
			if tc.wantQueueWrite != nil && len(wq.Payloads) != 1 {
				t.Fatalf("Cancel() wrote %d payloads, want %v", len(wq.Payloads), tc.wantQueueWrite)
			}
			if tc.wantQueueWrite != nil {
				if diff := cmp.Diff(tc.wantQueueWrite, wq.Payloads[0]); diff != "" {
					t.Errorf("Cancel() payload mismatch (-want +got):\n%s", diff)
				}
			}
			if diff := cmp.Diff(tc.wantResult, gotTask); diff != "" {
				t.Errorf("Cancel() result mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

type liveTestWorkQueue struct {
	workqueue.Queue
}

func (liveTestWorkQueue) GetCapabilities() workqueue.Capabilities {
	return workqueue.Capabilities{LiveInput: true}
}

func TestClusterFrontend_SubmitLeaseRetry(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		failures   int
		wantWrites int
		wantErr    error
	}{
		{name: "lease released", failures: 2, wantWrites: 3},
		{name: "lease held", failures: leaseAttempts, wantWrites: leaseAttempts, wantErr: workqueue.ErrLeaseAlreadyTaken},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
			writes := 0
			queue := testutil.NewTestWorkQueue()
			queue.WriteFunc = func(ctx context.Context, p *workqueue.Payload) (a2a.TaskID, error) {
				if writes++; writes <= tc.failures {
					return "", workqueue.ErrLeaseAlreadyTaken
				}
				return p.TaskID, nil
			}
			frontend := NewDistributedManager(DistributedManagerConfig{
				TaskStore:    testutil.NewTestTaskStore().WithTasks(t, task),
				QueueManager: testutil.NewTestQueueManager(),
				WorkQueue:    liveTestWorkQueue{queue},
				LiveInput:    true,
			})

			liveSub, err := frontend.SubscribeLive(t.Context(), a2a.NewLiveSubscribe(task.ID), true)
			if err != nil {
				t.Fatalf("SubscribeLive() error = %v, want nil", err)
			}
			err = liveSub.Submit(t.Context(), &a2a.SendMessageRequest{Message: a2a.NewMessageForTask(a2a.MessageRoleUser, task, a2a.NewTextPart("input"))})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Submit() error = %v, want %v", err, tc.wantErr)
			}
			if writes != tc.wantWrites {
				t.Fatalf("WorkQueue.Write() calls = %d, want %d", writes, tc.wantWrites)
			}
		})
	}
}
