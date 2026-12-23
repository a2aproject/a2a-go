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
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/push"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
	"github.com/a2aproject/a2a-go/v2/internal/testutil/testlogger"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

// fixedTime is in the future, so the server doesn't move status timestamps forward to the task updatedAt.
var fixedTime = time.Now().Add(time.Hour)

func TestRequestHandler_SendMessage(t *testing.T) {
	artifactID := a2a.NewArtifactID()
	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	inputRequiredTaskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
	completedTaskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}
	taskStoreSeed := []*a2a.Task{taskSeed, inputRequiredTaskSeed, completedTaskSeed}

	type testCase struct {
		name        string
		input       *a2a.SendMessageRequest
		version     string
		agentEvents []a2a.Event
		wantResult  a2a.SendMessageResult
		wantErr     error
	}

	createTestCases := func() []testCase {
		return []testCase{
			{
				name:        "message returned as a result",
				input:       &a2a.SendMessageRequest{Message: a2a.NewMessageForTask(a2a.MessageRoleUser, a2a.TaskInfo{ContextID: "ctx-hello"}, a2a.NewTextPart("hi"))},
				agentEvents: []a2a.Event{newAgentReply("ctx-hello", "hello")},
				wantResult:  newAgentReply("ctx-hello", "hello"),
			},
			{
				name:        "cancelled",
				agentEvents: []a2a.Event{newTaskWithStatus(taskSeed, a2a.TaskStateCanceled, "cancelled")},
				wantResult:  newTaskWithStatus(taskSeed, a2a.TaskStateCanceled, "cancelled"),
			},
			{
				name:        "failed",
				agentEvents: []a2a.Event{newTaskWithStatus(taskSeed, a2a.TaskStateFailed, "failed")},
				wantResult:  newTaskWithStatus(taskSeed, a2a.TaskStateFailed, "failed"),
			},
			{
				name:        "rejected",
				agentEvents: []a2a.Event{newTaskWithStatus(taskSeed, a2a.TaskStateRejected, "rejected")},
				wantResult:  newTaskWithStatus(taskSeed, a2a.TaskStateRejected, "rejected"),
			},
			{
				name:        "input required",
				agentEvents: []a2a.Event{newTaskWithStatus(taskSeed, a2a.TaskStateInputRequired, "need more input")},
				wantResult:  newTaskWithStatus(taskSeed, a2a.TaskStateInputRequired, "need more input"),
			},
			{
				name:  "task status update accumulation",
				input: &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Syn")},
				agentEvents: []a2a.Event{
					newTaskStatusUpdate(taskSeed, a2a.TaskStateSubmitted, "Ack"),
					newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Working..."),
					newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
				},
				wantResult: &a2a.Task{
					ID:        taskSeed.ID,
					ContextID: taskSeed.ContextID,
					Status: a2a.TaskStatus{
						State:     a2a.TaskStateCompleted,
						Message:   newAgentMessage("Done!"),
						Timestamp: &fixedTime,
					},
					History: []*a2a.Message{
						newUserMessage(taskSeed, "Syn"),
						newAgentMessage("Ack"),
						newAgentMessage("Working..."),
					},
				},
			},
			{
				name:        "agent returns in a non-terminal state",
				input:       &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Syn")},
				agentEvents: []a2a.Event{newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Working...")},
				wantResult: &a2a.Task{
					ID:        taskSeed.ID,
					ContextID: taskSeed.ContextID,
					Status:    a2a.TaskStatus{State: a2a.TaskStateWorking, Message: newAgentMessage("Working..."), Timestamp: &fixedTime},
					History:   []*a2a.Message{newUserMessage(taskSeed, "Syn")},
				},
			},
			{
				name:  "input-required task status update",
				input: &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Syn")},
				agentEvents: []a2a.Event{
					newTaskStatusUpdate(taskSeed, a2a.TaskStateSubmitted, "Ack"),
					newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Working..."),
					newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateInputRequired, "Need more input!"),
				},
				wantResult: &a2a.Task{
					ID:        taskSeed.ID,
					ContextID: taskSeed.ContextID,
					Status: a2a.TaskStatus{
						State:     a2a.TaskStateInputRequired,
						Message:   newAgentMessage("Need more input!"),
						Timestamp: &fixedTime,
					},
					History: []*a2a.Message{
						newUserMessage(taskSeed, "Syn"),
						newAgentMessage("Ack"),
						newAgentMessage("Working..."),
					},
				},
			},
			{
				name:  "task artifact streaming",
				input: &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Syn")},
				agentEvents: []a2a.Event{
					newTaskStatusUpdate(taskSeed, a2a.TaskStateSubmitted, "Ack"),
					newArtifactEvent(taskSeed, artifactID, a2a.NewTextPart("Hello")),
					a2a.NewArtifactUpdateEvent(taskSeed, artifactID, a2a.NewTextPart(", world!")),
					newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
				},
				wantResult: &a2a.Task{
					ID:        taskSeed.ID,
					ContextID: taskSeed.ContextID,
					Status:    a2a.TaskStatus{State: a2a.TaskStateCompleted, Message: newAgentMessage("Done!"), Timestamp: &fixedTime},
					History:   []*a2a.Message{newUserMessage(taskSeed, "Syn"), newAgentMessage("Ack")},
					Artifacts: []*a2a.Artifact{
						{ID: artifactID, Parts: a2a.ContentParts{a2a.NewTextPart("Hello"), a2a.NewTextPart(", world!")}},
					},
				},
			},
			{
				name:  "task with multiple artifacts",
				input: &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Syn")},
				agentEvents: []a2a.Event{
					newTaskStatusUpdate(taskSeed, a2a.TaskStateSubmitted, "Ack"),
					newArtifactEvent(taskSeed, artifactID, a2a.NewTextPart("Hello")),
					newArtifactEvent(taskSeed, artifactID+"2", a2a.NewTextPart("World")),
					newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
				},
				wantResult: &a2a.Task{
					ID:        taskSeed.ID,
					ContextID: taskSeed.ContextID,
					Status:    a2a.TaskStatus{State: a2a.TaskStateCompleted, Message: newAgentMessage("Done!"), Timestamp: &fixedTime},
					History:   []*a2a.Message{newUserMessage(taskSeed, "Syn"), newAgentMessage("Ack")},
					Artifacts: []*a2a.Artifact{
						{ID: artifactID, Parts: a2a.ContentParts{a2a.NewTextPart("Hello")}},
						{ID: artifactID + "2", Parts: a2a.ContentParts{a2a.NewTextPart("World")}},
					},
				},
			},
			{
				name: "task continuation",
				input: &a2a.SendMessageRequest{
					Message: newUserMessage(inputRequiredTaskSeed, "continue"),
				},
				agentEvents: []a2a.Event{
					newTaskStatusUpdate(inputRequiredTaskSeed, a2a.TaskStateWorking, "Working..."),
					newFinalTaskStatusUpdate(inputRequiredTaskSeed, a2a.TaskStateCompleted, "Done!"),
				},
				wantResult: &a2a.Task{
					ID:        inputRequiredTaskSeed.ID,
					ContextID: inputRequiredTaskSeed.ContextID,
					Status: a2a.TaskStatus{
						State:     a2a.TaskStateCompleted,
						Message:   newAgentMessage("Done!"),
						Timestamp: &fixedTime,
					},
					History: []*a2a.Message{
						newUserMessage(inputRequiredTaskSeed, "continue"),
						newAgentMessage("Working..."),
					},
				},
			},
			{
				name: "0 HistoryLength config clears task history",
				input: &a2a.SendMessageRequest{
					Message: newUserMessage(taskSeed, "Syn"),
					Config:  &a2a.SendMessageConfig{HistoryLength: new(0)},
				},
				agentEvents: []a2a.Event{
					newTaskStatusUpdate(taskSeed, a2a.TaskStateSubmitted, "Ack"),
					newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Working..."),
					newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
				},
				wantResult: &a2a.Task{
					ID:        taskSeed.ID,
					ContextID: taskSeed.ContextID,
					Status: a2a.TaskStatus{
						State:     a2a.TaskStateCompleted,
						Message:   newAgentMessage("Done!"),
						Timestamp: &fixedTime,
					},
					History: []*a2a.Message{},
				},
			},
			{
				name: "HistoryLength config limits task history",
				input: &a2a.SendMessageRequest{
					Message: newUserMessage(taskSeed, "Syn"),
					Config:  &a2a.SendMessageConfig{HistoryLength: new(1)},
				},
				agentEvents: []a2a.Event{
					newTaskStatusUpdate(taskSeed, a2a.TaskStateSubmitted, "Ack"),
					newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Working..."),
					newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
				},
				wantResult: &a2a.Task{
					ID:        taskSeed.ID,
					ContextID: taskSeed.ContextID,
					Status: a2a.TaskStatus{
						State:     a2a.TaskStateCompleted,
						Message:   newAgentMessage("Done!"),
						Timestamp: &fixedTime,
					},
					History: []*a2a.Message{newAgentMessage("Working...")},
				},
			},
			{
				name: "unset HistoryLength config returns full history",
				input: &a2a.SendMessageRequest{
					Message: newUserMessage(taskSeed, "Syn"),
				},
				agentEvents: []a2a.Event{
					newTaskStatusUpdate(taskSeed, a2a.TaskStateSubmitted, "Ack"),
					newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Working..."),
					newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
				},
				wantResult: &a2a.Task{
					ID:        taskSeed.ID,
					ContextID: taskSeed.ContextID,
					Status: a2a.TaskStatus{
						State:     a2a.TaskStateCompleted,
						Message:   newAgentMessage("Done!"),
						Timestamp: &fixedTime,
					},
					History: []*a2a.Message{
						newUserMessage(taskSeed, "Syn"),
						newAgentMessage("Ack"),
						newAgentMessage("Working..."),
					},
				},
			},
			{
				name: "SUMMARY TaskView leaves out artifacts and history",
				input: &a2a.SendMessageRequest{
					Message: newUserMessage(taskSeed, "Syn"),
					Config:  &a2a.SendMessageConfig{TaskView: a2a.TaskViewSummary},
				},
				version: "1.1",
				agentEvents: []a2a.Event{
					newArtifactEvent(taskSeed, artifactID, a2a.NewTextPart("Hello")),
					newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
				},
				wantResult: &a2a.Task{
					ID:         taskSeed.ID,
					ContextID:  taskSeed.ContextID,
					Status:     a2a.TaskStatus{State: a2a.TaskStateCompleted, Message: newAgentMessage("Done!"), Timestamp: &fixedTime},
					Generation: 3,
					UpdatedAt:  &a2a.Timestamp{Time: fixedTime},
				},
			},
			{
				name:    "fails if no message",
				input:   &a2a.SendMessageRequest{},
				wantErr: fmt.Errorf("message is required: %w", a2a.ErrInvalidParams),
			},
			{
				name: "fails if no message ID",
				input: &a2a.SendMessageRequest{Message: &a2a.Message{
					Parts: a2a.ContentParts{a2a.NewTextPart("Test")},
					Role:  a2a.MessageRoleUser,
				}},
				wantErr: fmt.Errorf("message ID is required: %w", a2a.ErrInvalidParams),
			},
			{
				name: "fails if no message parts",
				input: &a2a.SendMessageRequest{Message: &a2a.Message{
					ID:   a2a.NewMessageID(),
					Role: a2a.MessageRoleUser,
				}},
				wantErr: fmt.Errorf("message parts is required: %w", a2a.ErrInvalidParams),
			},
			{
				name: "fails if no message role",
				input: &a2a.SendMessageRequest{Message: &a2a.Message{
					ID:    a2a.NewMessageID(),
					Parts: a2a.ContentParts{a2a.NewTextPart("Test")},
				}},
				wantErr: fmt.Errorf("message role is required: %w", a2a.ErrInvalidParams),
			},
			{
				name: "fails on non-existent task reference",
				input: &a2a.SendMessageRequest{
					Message: &a2a.Message{
						TaskID: "non-existent",
						ID:     "test-message",
						Parts:  a2a.ContentParts{a2a.NewTextPart("Test")},
						Role:   a2a.MessageRoleUser,
					},
				},
				wantErr: a2a.ErrTaskNotFound,
			},
			{
				name: "fails if contextID not equal to task contextID",
				input: &a2a.SendMessageRequest{
					Message: &a2a.Message{TaskID: taskSeed.ID, ContextID: taskSeed.ContextID + "1", ID: "test-message"},
				},
				wantErr: a2a.ErrInvalidParams,
			},
			{
				name: "fails if message references completed task",
				input: &a2a.SendMessageRequest{
					Message: newUserMessage(completedTaskSeed, "Test"),
				},
				wantErr: fmt.Errorf("executor setup failed: failed to load exec ctx: task in a terminal state %q: %w", a2a.TaskStateCompleted, a2a.ErrUnsupportedOperation),
			},
		}
	}

	for _, tt := range createTestCases() {
		input := &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Test")}
		if tt.input != nil {
			input = tt.input
		}

		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := testlogger.AttachToContext(t)
			if tt.version != "" {
				ctx, _ = NewCallContext(ctx, NewServiceParams(map[string][]string{a2a.SvcParamVersion: {tt.version}}))
			}
			store := testutil.NewTestTaskStore().WithTasks(t, taskStoreSeed...)
			executor := newEventReplayAgent(tt.agentEvents, nil)
			handler := NewHandler(executor, WithTaskStore(store))

			result, gotErr := handler.SendMessage(ctx, input)
			if tt.wantErr == nil {
				if gotErr != nil {
					t.Errorf("SendMessage() error = %v, wantErr nil", gotErr)
					return
				}
				if diff := cmp.Diff(tt.wantResult, result); diff != "" {
					t.Errorf("SendMessage() (-want +got):\ngot = %v\nwant %v\ndiff = %s", result, tt.wantResult, diff)
				}
			} else {
				if gotErr == nil {
					t.Errorf("SendMessage() error = nil, wantErr %q", tt.wantErr)
					return
				}
				if gotErr.Error() != tt.wantErr.Error() && !errors.Is(gotErr, tt.wantErr) {
					t.Errorf("SendMessage() error = %v, wantErr %v", gotErr, tt.wantErr)
				}
			}
		})
	}

	for _, tt := range createTestCases() {
		input := &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Test")}
		if tt.input != nil {
			input = tt.input
		}

		t.Run(tt.name+" (streaming)", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := testutil.NewTestTaskStore().WithTasks(t, taskStoreSeed...)
			executor := newEventReplayAgent(tt.agentEvents, nil)
			handler := NewHandler(executor, WithTaskStore(store))

			eventI := 0
			var streamErr error
			for got, gotErr := range handler.SendStreamingMessage(ctx, input) {
				if streamErr != nil {
					t.Errorf("handler.SendStreamingMessage() got (%v, %v) after error, want stream end", got, gotErr)
					return
				}

				if gotErr != nil && tt.wantErr == nil {
					t.Errorf("SendStreamingMessage() error = %v, wantErr nil", gotErr)
					return
				}
				if gotErr != nil {
					streamErr = gotErr
					continue
				}

				var want a2a.Event
				if eventI < len(tt.agentEvents) {
					want = tt.agentEvents[eventI]
					eventI++
				}
				if diff := cmp.Diff(want, got); diff != "" {
					t.Errorf("SendStreamingMessage() (-want +got):\ngot = %v\nwant %v\ndiff = %s", got, want, diff)
					return
				}
			}
			if tt.wantErr == nil && eventI != len(tt.agentEvents) {
				t.Errorf("SendStreamingMessage() received %d events, want %d", eventI, len(tt.agentEvents))
				return
			}
			if tt.wantErr != nil && streamErr == nil {
				t.Errorf("SendStreamingMessage() error = nil, want %v", tt.wantErr)
				return
			}
			if tt.wantErr != nil && (streamErr.Error() != tt.wantErr.Error() && !errors.Is(streamErr, tt.wantErr)) {
				t.Errorf("SendStreamingMessage() error = %v, wantErr %v", streamErr, tt.wantErr)
			}
		})
	}
}

func TestRequestHandler_SendMessage_AuthRequired(t *testing.T) {
	ctx := t.Context()
	ts := testutil.NewTestTaskStore()
	authCredentialsChan, execEndChan := make(chan struct{}), make(chan struct{})
	executor := &mockAgentExecutor{
		ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
					return
				}
				if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateAuthRequired, nil), nil) {
					return
				}
				<-authCredentialsChan
				yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
			}
		},
		CleanupFn: func(ctx context.Context, result a2a.SendMessageResult, err error) {
			close(execEndChan)
		},
	}
	handler := NewHandler(executor, WithTaskStore(ts))

	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("perform protected operation"))
	result, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg})
	if err != nil {
		t.Fatalf("SendMessage() error = %v, wantErr nil", err)
	}
	var taskID a2a.TaskID
	if task, ok := result.(*a2a.Task); ok {
		if task.Status.State != a2a.TaskStateAuthRequired {
			t.Fatalf("SendMessage() = %v, want a2a.Task in %q state", result, a2a.TaskStateAuthRequired)
		}
		msg.TaskID = task.ID
		taskID = task.ID
	} else {
		t.Fatalf("SendMessage() = %v, want a2a.Task", result)
	}

	_, err = handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg})
	if !strings.Contains(err.Error(), "execution is already in progress") {
		t.Fatalf("SendMessage() error = %v, want err to contain 'execution is already in progress'", err)
	}

	authCredentialsChan <- struct{}{}
	<-execEndChan

	task, err := handler.GetTask(ctx, &a2a.GetTaskRequest{ID: taskID})
	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("handler.GetTask() = (%v, %v), want a task in state %q", task, err, a2a.TaskStateCompleted)
	}
}

func TestRequestHandler_SendMessageStreaming_HistoryLength(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		config      *a2a.SendMessageConfig
		version     string
		wantHistory func(taskSeed *a2a.Task) []*a2a.Message
	}{
		{
			name:   "0 HistoryLength clears task event history",
			config: &a2a.SendMessageConfig{HistoryLength: new(0)},
			wantHistory: func(*a2a.Task) []*a2a.Message {
				return []*a2a.Message{}
			},
		},
		{
			name:   "HistoryLength limits task event history",
			config: &a2a.SendMessageConfig{HistoryLength: new(1)},
			wantHistory: func(*a2a.Task) []*a2a.Message {
				return []*a2a.Message{newAgentMessage("Ack")}
			},
		},
		{
			name: "nil config keeps full task event history",
			wantHistory: func(taskSeed *a2a.Task) []*a2a.Message {
				return []*a2a.Message{newUserMessage(taskSeed, "Work"), newAgentMessage("Ack")}
			},
		},
		{
			name:        "SUMMARY TaskView leaves out task event history",
			config:      &a2a.SendMessageConfig{TaskView: a2a.TaskViewSummary},
			version:     "1.1",
			wantHistory: func(*a2a.Task) []*a2a.Message { return nil },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if tt.version != "" {
				ctx, _ = NewCallContext(ctx, NewServiceParams(map[string][]string{a2a.SvcParamVersion: {tt.version}}))
			}

			taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
			taskEvent := newTaskWithStatus(taskSeed, a2a.TaskStateWorking, "Working...")
			taskEvent.History = []*a2a.Message{newUserMessage(taskSeed, "Work"), newAgentMessage("Ack")}
			finalEvent := newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!")
			executor := newEventReplayAgent([]a2a.Event{taskEvent, finalEvent}, nil)
			handler := NewHandler(executor, WithTaskStore(testutil.NewTestTaskStore().WithTasks(t, taskSeed)))

			got, err := collectEvents(handler.SendStreamingMessage(ctx, &a2a.SendMessageRequest{
				Message: newUserMessage(taskSeed, "Work"),
				Config:  tt.config,
			}))
			if err != nil {
				t.Fatalf("SendStreamingMessage() error = %v, want nil", err)
			}

			wantTask := newTaskWithStatus(taskSeed, a2a.TaskStateWorking, "Working...")
			wantTask.History = tt.wantHistory(taskSeed)
			want := []a2a.Event{wantTask, finalEvent}
			if tt.version == "1.1" {
				want = append([]a2a.Event{&a2a.Task{ID: taskSeed.ID, ContextID: taskSeed.ContextID}}, want...)
			}
			ignoreServerFields := cmp.Options{
				cmpopts.IgnoreFields(a2a.Task{}, "Generation", "UpdatedAt"),
				cmpopts.IgnoreFields(a2a.TaskStatusUpdateEvent{}, "Generation", "Timestamp"),
				cmpopts.IgnoreSliceElements(func(e a2a.Event) bool { _, ok := e.(*a2a.TaskMessageUpdateEvent); return ok }),
			}
			if diff := cmp.Diff(want, got, ignoreServerFields); diff != "" {
				t.Fatalf("SendStreamingMessage() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestRequestHandler_SendMessage_NonBlocking(t *testing.T) {
	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}

	createExecutor := func(generateEvent func(execCtx *ExecutorContext) []a2a.Event) (*mockAgentExecutor, chan struct{}) {
		waitingChan := make(chan struct{})
		return &mockAgentExecutor{
			ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					for i, event := range generateEvent(execCtx) {
						if i > 0 {
							select {
							case <-waitingChan:
							case <-ctx.Done():
								yield(nil, ctx.Err())
								return
							}
						}
						if !yield(event, nil) {
							return
						}
					}
				}
			},
		}, waitingChan
	}

	type testCase struct {
		name        string
		blocking    bool
		input       *a2a.SendMessageRequest
		agentEvents func(execCtx *ExecutorContext) []a2a.Event
		wantState   a2a.TaskState
		wantEvents  int
	}

	createTestCases := func() []testCase {
		return []testCase{
			{
				name:     "defaults to blocking",
				blocking: true,
				input:    &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Work"), Config: &a2a.SendMessageConfig{}},
				agentEvents: func(execCtx *ExecutorContext) []a2a.Event {
					return []a2a.Event{
						newTaskWithStatus(execCtx, a2a.TaskStateWorking, "Working..."),
						newFinalTaskStatusUpdate(execCtx, a2a.TaskStateCompleted, "Done"),
					}
				},
				wantState:  a2a.TaskStateCompleted,
				wantEvents: 2,
			},
			{
				name:  "non-terminal task state",
				input: &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Work"), Config: &a2a.SendMessageConfig{ReturnImmediately: true}},
				agentEvents: func(execCtx *ExecutorContext) []a2a.Event {
					return []a2a.Event{
						newTaskWithStatus(execCtx, a2a.TaskStateWorking, "Working..."),
						newFinalTaskStatusUpdate(execCtx, a2a.TaskStateCompleted, "Done"),
					}
				},
				wantState:  a2a.TaskStateWorking,
				wantEvents: 2,
			},
			{
				name:  "non-final status update",
				input: &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Work"), Config: &a2a.SendMessageConfig{ReturnImmediately: true}},
				agentEvents: func(execCtx *ExecutorContext) []a2a.Event {
					return []a2a.Event{
						newTaskStatusUpdate(execCtx, a2a.TaskStateWorking, "Working..."),
						newFinalTaskStatusUpdate(execCtx, a2a.TaskStateCompleted, "Done!"),
					}
				},
				wantState:  a2a.TaskStateWorking,
				wantEvents: 2,
			},
			{
				name:  "artifact update",
				input: &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Work"), Config: &a2a.SendMessageConfig{ReturnImmediately: true}},
				agentEvents: func(execCtx *ExecutorContext) []a2a.Event {
					return []a2a.Event{
						newArtifactEvent(execCtx, a2a.NewArtifactID(), a2a.NewTextPart("Artifact")),
						newFinalTaskStatusUpdate(execCtx, a2a.TaskStateCompleted, "Done!"),
					}
				},
				wantState:  a2a.TaskStateInputRequired,
				wantEvents: 2,
			},
			{
				name:  "message for existing task",
				input: &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Work"), Config: &a2a.SendMessageConfig{ReturnImmediately: true}},
				agentEvents: func(execCtx *ExecutorContext) []a2a.Event {
					return []a2a.Event{
						newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Working..."),
						newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
					}
				},
				wantState:  a2a.TaskStateWorking,
				wantEvents: 2,
			},
			{
				name: "message",
				input: &a2a.SendMessageRequest{
					Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
					Config:  &a2a.SendMessageConfig{ReturnImmediately: true},
				},
				agentEvents: func(execCtx *ExecutorContext) []a2a.Event {
					return []a2a.Event{
						a2a.NewMessageForTask(a2a.MessageRoleAgent, execCtx, a2a.NewTextPart("Done")),
						a2a.NewMessageForTask(a2a.MessageRoleAgent, execCtx, a2a.NewTextPart("Done-2")),
					}
				},
				wantEvents: 1, // streaming processing stops imeddiately after the first message
			},
		}
	}

	for _, tt := range createTestCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
			executor, waitingChan := createExecutor(tt.agentEvents)
			cleanedUp := make(chan struct{})
			executor.CleanupFn = func(context.Context, a2a.SendMessageResult, error) {
				close(cleanedUp)
			}
			if tt.blocking {
				close(waitingChan)
			}
			handler := NewHandler(executor, WithTaskStore(store))

			result, gotErr := handler.SendMessage(ctx, tt.input)
			if !tt.blocking {
				close(waitingChan)
			}
			<-cleanedUp
			if gotErr != nil {
				t.Errorf("SendMessage() error = %v, wantErr nil", gotErr)
				return
			}
			if tt.wantState != a2a.TaskStateUnspecified {
				task, ok := result.(*a2a.Task)
				if !ok {
					t.Errorf("SendMessage() returned %T, want a2a.Task", result)
					return
				}
				if task.Status.State != tt.wantState {
					t.Errorf("SendMessage() task.State = %v, want %v", task.Status.State, tt.wantState)
				}
			} else {
				if _, ok := result.(*a2a.Message); !ok {
					t.Errorf("SendMessage() returned %T, want a2a.Message", result)
				}
			}
		})
	}

	for _, tt := range createTestCases() {
		t.Run(tt.name+" (streaming)", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
			executor, waitingChan := createExecutor(tt.agentEvents)
			close(waitingChan)
			handler := NewHandler(executor, WithTaskStore(store))

			gotEvents := 0
			for _, gotErr := range handler.SendStreamingMessage(ctx, tt.input) {
				if gotErr != nil {
					t.Errorf("SendStreamingMessage() error = %v, wantErr nil", gotErr)
				}
				gotEvents++
			}
			if gotEvents != tt.wantEvents {
				t.Errorf("SendStreamingMessage() event count = %d, want %d", gotEvents, tt.wantEvents)
			}
		})
	}
}

func TestRequestHandler_SendMessageStreaming_AuthRequired(t *testing.T) {
	ctx := t.Context()
	ts := testutil.NewTestTaskStore()
	authCredentialsChan := make(chan struct{})
	executor := &mockAgentExecutor{
		ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
					return
				}
				if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateAuthRequired, nil), nil) {
					return
				}
				<-authCredentialsChan
				yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
			}
		},
	}
	handler := NewHandler(executor, WithTaskStore(ts))

	var lastEvent a2a.Event
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("perform protected operation"))
	for event, err := range handler.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: msg}) {
		if upd, ok := event.(*a2a.TaskStatusUpdateEvent); ok && upd.Status.State == a2a.TaskStateAuthRequired {
			go func() { authCredentialsChan <- struct{}{} }()
		}
		if err != nil {
			t.Fatalf("SendStreamingMessage() error = %v, wantErr nil", err)
		}
		lastEvent = event
	}

	if task, ok := lastEvent.(*a2a.TaskStatusUpdateEvent); ok {
		if task.Status.State != a2a.TaskStateCompleted {
			t.Fatalf("SendStreamingMessage() = %v, want status update with state %q", lastEvent, a2a.TaskStateAuthRequired)
		}
	} else {
		t.Fatalf("SendStreamingMessage() = %v, want a2a.TaskStatusUpdateEvent", lastEvent)
	}
}

func TestRequestHandler_SendMessageStreaming_InputRequiredKeepsStreamOpen(t *testing.T) {
	t.Parallel()
	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
	events := []a2a.Event{
		newTaskStatusUpdate(taskSeed, a2a.TaskStateInputRequired, "need input"),
		newTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "done"),
	}
	handler := NewHandler(newEventReplayAgent(events, nil), WithTaskStore(store))

	var got []a2a.Event
	for event, err := range handler.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "work")}) {
		if err != nil {
			t.Fatalf("SendStreamingMessage() error = %v, want nil", err)
		}
		got = append(got, event)
	}
	if diff := cmp.Diff(events, got); diff != "" {
		t.Fatalf("SendStreamingMessage() wrong result (-want +got) diff = %s", diff)
	}
}

func TestRequestHandler_SendMessageStreaming_Capabilities(t *testing.T) {
	agentEvents := []a2a.Event{newAgentReply("ctx-hello", "hello")}
	executor := newEventReplayAgent(agentEvents, nil)

	tests := []struct {
		name       string
		input      *a2a.SendMessageRequest
		wantResult a2a.SendMessageResult
		wantErr    error
		card       *a2a.AgentCard
	}{
		{
			name:       "no capability checks - success",
			input:      &a2a.SendMessageRequest{Message: a2a.NewMessageForTask(a2a.MessageRoleUser, a2a.TaskInfo{ContextID: "ctx-hello"}, a2a.NewTextPart("hi"))},
			wantResult: newAgentReply("ctx-hello", "hello"),
		},
		{
			name:       "streaming supported",
			input:      &a2a.SendMessageRequest{Message: a2a.NewMessageForTask(a2a.MessageRoleUser, a2a.TaskInfo{ContextID: "ctx-hello"}, a2a.NewTextPart("work"))},
			card:       &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: true}},
			wantResult: newAgentReply("ctx-hello", "hello"),
		},
		{
			name:    "streaming not supported",
			input:   &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("work"))},
			card:    &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: false}},
			wantErr: a2a.ErrUnsupportedOperation,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			handler := NewHandler(executor, withAgentCardEnforcer(t, tt.card))
			for event, err := range handler.SendStreamingMessage(ctx, tt.input) {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("SendStreamingMessage() error = %v, wantErr %v", err, tt.wantErr)
				}
				if tt.wantErr == nil {
					if diff := cmp.Diff(tt.wantResult, event); diff != "" {
						t.Fatalf("SendStreamingMessage() mismatch (-want +got):\n%s", diff)
					}
				}
			}
		})
	}
}

func TestRequestHandler_SendMessage_PushNotifications(t *testing.T) {
	ctx := t.Context()

	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	pushConfig := &a2a.PushConfig{URL: "https://example.com/push"}
	input := &a2a.SendMessageRequest{
		Message: newUserMessage(taskSeed, "Done"),
		Config: &a2a.SendMessageConfig{
			PushConfig: pushConfig,
		},
	}
	artifactEvent := newArtifactEvent(taskSeed, "artifact-id", a2a.NewTextPart("hello"))
	statusUpdate := newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Work")
	agentEvents := []a2a.Event{
		a2a.NewSubmittedTask(taskSeed, input.Message),
		artifactEvent,
		statusUpdate,
		newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
	}
	wantResult := newTaskWithStatus(taskSeed, a2a.TaskStateCompleted, "Done!")
	wantResult.Artifacts = []*a2a.Artifact{artifactEvent.Artifact}
	wantResult.History = []*a2a.Message{input.Message, statusUpdate.Status.Message}
	wantPushCount := len(agentEvents)

	store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
	executor := newEventReplayAgent(agentEvents, nil)
	ps := testutil.NewTestPushConfigStore()
	pn := testutil.NewTestPushSender(t).SetSendPushError(nil)
	handler := NewHandler(executor, WithTaskStore(store), WithPushNotifications(ps, pn))

	result, err := handler.SendMessage(ctx, input)

	if err != nil {
		t.Fatalf("SendMessage() failed: %v", err)
	}
	if diff := cmp.Diff(wantResult, result); diff != "" {
		t.Fatalf("SendMessage() mismatch (-want +got):\n%s", diff)
	}
	saved, err := ps.List(ctx, taskSeed.ID)
	if err != nil || len(saved) != 1 {
		t.Fatalf("expected push config to be saved, but got %v, %v", saved, err)
	}
	if len(pn.PushedConfigs) != len(agentEvents) {
		t.Fatalf("expected %d push configs, but got %d", len(agentEvents), len(pn.PushedConfigs))
	}
	if len(pn.PushedEvents) != wantPushCount {
		t.Fatalf("SendMessage() expected %d push notifications, but got %#v", wantPushCount, pn.PushedEvents)
	}

	hasArtifact, hasStatusUpdate, hasTask := false, false, false
	for _, event := range pn.PushedEvents {
		switch event.(type) {
		case *a2a.TaskArtifactUpdateEvent:
			hasArtifact = true
		case *a2a.TaskStatusUpdateEvent:
			hasStatusUpdate = true
		case *a2a.Task:
			hasTask = true
		}
	}
	if !hasArtifact || !hasStatusUpdate || !hasTask {
		t.Fatalf("SendMessage() expected artifact and status update events, but got %v", pn.PushedEvents)
	}
}

func TestRequestHandler_SendMessage_PushMessageFailure_ReturnsError(t *testing.T) {
	ctx := t.Context()

	pushConfig := &a2a.PushConfig{URL: "https://example.com/push"}
	input := &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("test message")),
		Config: &a2a.SendMessageConfig{
			PushConfig: pushConfig,
		},
	}

	pushError := errors.New("push failed")
	store := testutil.NewTestTaskStore()
	ps := testutil.NewTestPushConfigStore()
	pn := testutil.NewTestPushSender(t).SetSendPushError(pushError)

	agentMsg := newAgentMessage("test message")
	executor := newEventReplayAgent([]a2a.Event{agentMsg}, nil)
	handler := NewHandler(executor, WithTaskStore(store), WithPushNotifications(ps, pn))

	result, err := handler.SendMessage(ctx, input)
	if err == nil {
		t.Fatalf("handler.SendMessage() error = nil, want to fail")
	}
	if !errors.Is(err, pushError) {
		t.Fatalf("handler.SendMessage() error = %v, want %v", err, pushError)
	}
	if result != nil {
		t.Fatalf("handler.SendMessage() result = %v, want nil", result)
	}
}

func TestRequestHandler_TaskExecutionFailOnPush(t *testing.T) {
	ctx := t.Context()

	pushConfig := &a2a.PushConfig{URL: "http://localhost:1"}
	pushConfigStore := push.NewInMemoryStore()
	sender := push.NewHTTPPushSender(&push.HTTPSenderConfig{FailOnError: true})

	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	input := &a2a.SendMessageRequest{
		Message: newUserMessage(taskSeed, "work"),
		Config:  &a2a.SendMessageConfig{PushConfig: pushConfig},
	}
	agentEvents := []a2a.Event{
		newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Working..."),
	}
	wantResult := newTaskWithStatus(taskSeed, a2a.TaskStateWorking, "Working...")
	wantResult.History = []*a2a.Message{input.Message}

	store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
	executor := newEventReplayAgent(agentEvents, nil)
	handler := NewHandler(executor, WithTaskStore(store), WithPushNotifications(pushConfigStore, sender))

	result, err := handler.SendMessage(ctx, input)
	if err != nil {
		t.Fatalf("SendMessage() error = %v", err)
	}
	task, ok := result.(*a2a.Task)
	if !ok {
		t.Fatalf("SendMessage() result type = %T, want *a2a.Task", result)
	}
	if task.Status.State != a2a.TaskStateFailed {
		t.Fatalf("SendMessage() result = %+v, want state %q", result, a2a.TaskStateFailed)
	}
}

func TestRequestHandler_TaskExecutionFailOnPushAfterFinalEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pushConfig := &a2a.PushConfig{URL: "http://localhost:1"}
	sender := push.NewHTTPPushSender(&push.HTTPSenderConfig{FailOnError: true})
	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	input := &a2a.SendMessageRequest{
		Message: newUserMessage(taskSeed, "work"),
		Config:  &a2a.SendMessageConfig{PushConfig: pushConfig},
	}
	store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
	executor := newEventReplayAgent([]a2a.Event{newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!")}, nil)
	handler := NewHandler(executor, WithTaskStore(store), WithPushNotifications(push.NewInMemoryStore(), sender))

	if _, err := handler.SendMessage(ctx, input); err == nil {
		t.Fatalf("handler.SendMessage() error = nil, want error")
	}

	if got := store.MustGet(t, taskSeed.ID).Task.Status.State; got != a2a.TaskStateCompleted {
		t.Fatalf("store.Get() state = %q, want %q", got, a2a.TaskStateCompleted)
	}
}

func TestRequestHandler_TaskExecutionFailOnInvalidEvent(t *testing.T) {
	testCases := []struct {
		name  string
		event *a2a.Task
	}{
		{
			name:  "non-final event",
			event: &a2a.Task{ID: "wrong id", ContextID: a2a.NewContextID()},
		},
		{
			name:  "final event",
			event: &a2a.Task{ID: "wrong id", ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
		},
	}

	for _, tc := range testCases {
		for _, streaming := range []bool{false, true} {
			name := tc.name
			if streaming {
				name = name + " (streaming)"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
				input := &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "work")}

				store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
				executor := newEventReplayAgent([]a2a.Event{tc.event}, nil)
				handler := NewHandler(executor, WithTaskStore(store))

				var result a2a.Event
				if streaming {
					for event, err := range handler.SendStreamingMessage(ctx, input) {
						if err != nil {
							t.Fatalf("SendStreamingMessage() error = %v", err)
						}
						result = event
					}
				} else {
					localResult, err := handler.SendMessage(ctx, input)
					if err != nil {
						t.Fatalf("SendMessage() error = %v", err)
					}
					result = localResult
				}

				task, ok := result.(*a2a.Task)
				if !ok {
					t.Fatalf("SendMessage() result type = %T, want *a2a.Task", result)
				}
				if task.Status.State != a2a.TaskStateFailed {
					t.Fatalf("SendMessage() result = %+v, want state %q", result, a2a.TaskStateFailed)
				}
			})
		}
	}
}

func TestRequestHandler_SendMessage_FailsToStoreFailedState(t *testing.T) {
	ctx := t.Context()

	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
	store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		if req.Task.Status.State == a2a.TaskStateFailed {
			return taskstore.TaskVersionMissing, fmt.Errorf("exploded")
		}
		return store.InMemory.Update(ctx, req)
	}
	input := &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "work")}

	executor := newEventReplayAgent([]a2a.Event{&a2a.Task{ID: "wrong id", ContextID: a2a.NewContextID()}}, nil)
	handler := NewHandler(executor, WithTaskStore(store))

	wantErr := "wrong id"
	_, err := handler.SendMessage(ctx, input)
	if !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("SendMessage() err = %v, want to contain %q", err, wantErr)
	}
}

func TestRequestHandler_SendMessage_TaskVersion(t *testing.T) {
	ctx := t.Context()

	gotPrevVersions := make([]taskstore.TaskVersion, 0)
	store := testutil.NewTestTaskStore()
	store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		gotPrevVersions = append(gotPrevVersions, req.PrevVersion)
		return store.InMemory.Update(ctx, req)
	}

	statusUpdates := [][]a2a.TaskState{
		{a2a.TaskStateSubmitted, a2a.TaskStateInputRequired}, // first run
		{a2a.TaskStateWorking, a2a.TaskStateCompleted},       //second run
	}
	executor := &mockAgentExecutor{
		ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				if execCtx.StoredTask == nil {
					if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
						return
					}
				}
				events := statusUpdates[0]
				for _, state := range events {
					event := a2a.NewStatusUpdateEvent(execCtx, state, nil)
					if !yield(event, nil) {
						return
					}
				}
				statusUpdates = statusUpdates[1:]
			}
		},
	}
	handler := NewHandler(executor, WithTaskStore(store))

	wantPrevVersions := [][]taskstore.TaskVersion{
		{taskstore.TaskVersion(1), taskstore.TaskVersion(2)},                           // Save newly created task and update to input-required
		{taskstore.TaskVersion(3), taskstore.TaskVersion(4), taskstore.TaskVersion(5)}, // Update task history, move to working, move to completed
	}

	var existingTask *a2a.Task
	for _, wantPrev := range wantPrevVersions {
		var msg *a2a.Message
		if existingTask == nil {
			msg = a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hi!"))
		} else {
			msg = a2a.NewMessageForTask(a2a.MessageRoleUser, existingTask, a2a.NewTextPart("Hi!"))
		}
		res, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg})
		if err != nil {
			t.Fatalf("SendMessage() error = %v", err)
		}
		task, ok := res.(*a2a.Task)
		if !ok {
			t.Fatalf("SendMessage() returned %T, want *a2a.Task", res)
		}
		existingTask = task

		if diff := cmp.Diff(wantPrev, gotPrevVersions); diff != "" {
			t.Fatalf("Save() was called with %v, want %v", gotPrevVersions, wantPrev)
		}
		gotPrevVersions = make([]taskstore.TaskVersion, 0)
		// TODO: use cleanup callback when added
		time.Sleep(15 * time.Millisecond)
	}
}

func TestRequestHandler_SendMessage_AgentExecutorPanicFailsTask(t *testing.T) {
	ctx := t.Context()

	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
	input := &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "work")}

	executor := &mockAgentExecutor{
		ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				panic("problem")
			}
		},
	}
	handler := NewHandler(executor, WithTaskStore(store))

	result, err := handler.SendMessage(ctx, input)
	if err != nil {
		t.Fatalf("SendMessage() error = %v", err)
	}
	task, ok := result.(*a2a.Task)
	if !ok {
		t.Fatalf("SendMessage() result type = %T, want *a2a.Task", result)
	}
	if task.Status.State != a2a.TaskStateFailed {
		t.Fatalf("SendMessage() result = %+v, want state %q", result, a2a.TaskStateFailed)
	}
}

func TestAgentExecutionCleaner(t *testing.T) {
	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}

	testCases := []struct {
		name              string
		agentEvents       []a2a.Event
		executeErr        error
		storageErr        error
		wantCleanupResult a2a.SendMessageResult
		wantCleanupErr    error
	}{
		{
			name:              "successful execution",
			agentEvents:       []a2a.Event{newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "done")},
			wantCleanupResult: newTaskWithStatus(taskSeed, a2a.TaskStateCompleted, "done"),
		},
		{
			name:              "handled execution error",
			executeErr:        errors.New("execution failed"),
			wantCleanupResult: &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateFailed}},
		},
		{
			name:           "unhandled execution error",
			executeErr:     errors.New("execution failed"),
			storageErr:     errors.New("storage failed"),
			wantCleanupErr: errors.New("execution failed"),
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)

			if tt.storageErr != nil {
				store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
					if req.Task.Status.State == a2a.TaskStateFailed {
						return taskstore.TaskVersionMissing, tt.storageErr
					}
					return store.InMemory.Update(ctx, req)
				}
			}

			type cleanupResult struct {
				result a2a.SendMessageResult
				err    error
			}
			cleanupChan := make(chan cleanupResult, 1)

			agent := &cleanerAgentExecutor{
				mockAgentExecutor: mockAgentExecutor{
					ExecuteFunc: func(ctx context.Context, reqCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
						return func(yield func(a2a.Event, error) bool) {
							for _, ev := range tt.agentEvents {
								if !yield(ev, nil) {
									return
								}
							}
							yield(nil, tt.executeErr)
						}
					},
				},
				CleanupFunc: func(ctx context.Context, reqCtx *ExecutorContext, result a2a.SendMessageResult, err error) {
					cleanupChan <- cleanupResult{result: result, err: err}
				},
			}

			handler := NewHandler(agent, WithTaskStore(store))
			_, _ = handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "test")})

			select {
			case gotCleanup := <-cleanupChan:
				if (tt.wantCleanupErr == nil) != (gotCleanup.err == nil) {
					t.Errorf("Cleanup() err = %v, want %v", gotCleanup.err, tt.wantCleanupErr)
				} else if tt.wantCleanupErr != nil && tt.wantCleanupErr.Error() != gotCleanup.err.Error() {
					t.Errorf("Cleanup() err = %v, want %v", gotCleanup.err, tt.wantCleanupErr)
				}

				if tt.wantCleanupResult != nil {
					if diff := cmp.Diff(tt.wantCleanupResult, gotCleanup.result,
						cmpopts.IgnoreFields(a2a.Task{}, "ID", "ContextID", "History", "Artifacts", "Metadata", "Generation", "Timeline", "UpdatedAt"),
						cmpopts.IgnoreFields(a2a.TaskStatus{}, "Timestamp", "Message"),
					); diff != "" {
						t.Errorf("Cleanup() result mismatch (-want +got):\n%s", diff)
					}
				} else if gotCleanup.result != nil {
					t.Errorf("Cleanup() result = %v, want nil", gotCleanup.result)
				}

			case <-time.After(time.Second):
				t.Fatal("Cleanup was not called")
			}
		})
	}
}

func TestRequestHandler_GetExtendedAgentCard(t *testing.T) {
	card := &a2a.AgentCard{Name: "agent"}

	tests := []struct {
		name     string
		options  []RequestHandlerOption
		wantCard *a2a.AgentCard
		wantErr  error
	}{
		{
			name: "static",
			options: []RequestHandlerOption{
				WithExtendedAgentCard(card),
			},
			wantCard: card,
		},
		{
			name: "dynamic",
			options: []RequestHandlerOption{
				WithExtendedAgentCardProducer(ExtendedAgentCardProducerFn(func(context.Context, *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
					return card, nil
				})),
			},
			wantCard: card,
		},
		{
			name: "dynamic error",
			options: []RequestHandlerOption{
				WithExtendedAgentCardProducer(ExtendedAgentCardProducerFn(func(context.Context, *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
					return nil, fmt.Errorf("failed")
				})),
			},
			wantErr: fmt.Errorf("failed"),
		},
		{
			name: "extendedAgentCard supported but not configured",
			options: []RequestHandlerOption{
				withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{ExtendedAgentCard: true}}),
			},
			wantErr: a2a.ErrExtendedCardNotConfigured,
		},
		{
			name: "extendedAgentCard not supported",
			options: []RequestHandlerOption{
				withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{ExtendedAgentCard: false}}),
				WithExtendedAgentCard(card),
			},
			wantErr: a2a.ErrUnsupportedOperation,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			handler := newTestHandler(tt.options...)

			result, gotErr := handler.GetExtendedAgentCard(ctx, &a2a.GetExtendedAgentCardRequest{})

			if tt.wantErr == nil {
				if gotErr != nil {
					t.Errorf("GetExtendedAgentCard() error = %v, wantErr nil", gotErr)
					return
				}
				if diff := cmp.Diff(result, tt.wantCard); diff != "" {
					t.Errorf("GetExtendedAgentCard() got = %v, want %v", result, tt.wantCard)
				}
			} else {
				if gotErr == nil {
					t.Errorf("GetExtendedAgentCard() error = nil, wantErr %q", tt.wantErr)
					return
				}
				if gotErr.Error() != tt.wantErr.Error() {
					t.Errorf("GetExtendedAgentCard() error = %v, wantErr %v", gotErr, tt.wantErr)
				}
			}
		})
	}
}

func TestRequestHandler_SendMessage_QueueCreationFails(t *testing.T) {
	ctx := t.Context()
	wantErr := errors.New("failed to create a queue")
	qm := testutil.NewTestQueueManager().SetError(wantErr)
	handler := newTestHandler(WithEventQueueManager(qm))

	result, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Work")),
	})

	if result != nil || !errors.Is(err, wantErr) {
		t.Fatalf("handler.SendMessage() = (%v, %v), want error %v", result, err, wantErr)
	}
}

func TestRequestHandler_SendMessage_QueueReadFails(t *testing.T) {
	ctx := t.Context()
	wantErr := errors.New("Read() failed")
	queue := testutil.NewTestEventQueue().SetReadOverride(nil, wantErr)
	qm := testutil.NewTestQueueManager().SetQueue(queue)
	cleanedUp := make(chan struct{})
	executor := newEventReplayAgent([]a2a.Event{newAgentMessage("ok")}, nil)
	executor.CleanupFn = func(context.Context, a2a.SendMessageResult, error) {
		close(cleanedUp)
	}
	handler := NewHandler(executor, WithEventQueueManager(qm))

	result, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Work")),
	})
	<-cleanedUp
	if result != nil || !errors.Is(err, wantErr) {
		t.Fatalf("handler.SendMessage() = (%v, %v), want error %v", result, err, wantErr)
	}
}

func TestRequestHandler_SendMessage_RelatedTaskLoading(t *testing.T) {
	existingTask := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	ctx := t.Context()
	ts := testutil.NewTestTaskStore().WithTasks(t, existingTask)
	executor := newEventReplayAgent([]a2a.Event{a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Hello!"))}, nil)
	handler := NewHandler(executor, WithExecutorContextInterceptor(&ReferencedTasksLoader{Store: ts}))

	request := &a2a.SendMessageRequest{
		Message: &a2a.Message{
			ID:             a2a.NewMessageID(),
			Parts:          a2a.ContentParts{a2a.NewTextPart("Work")},
			Role:           a2a.MessageRoleUser,
			ReferenceTasks: []a2a.TaskID{a2a.NewTaskID(), existingTask.ID},
		},
	}
	_, err := handler.SendMessage(ctx, request)
	if err != nil {
		t.Fatalf("handler.SendMessage() failed: %v", err)
	}

	capturedExecContext := executor.capturedExecContext
	if len(capturedExecContext.RelatedTasks) != 1 || capturedExecContext.RelatedTasks[0].ID != existingTask.ID {
		t.Fatalf("RequestContext.RelatedTasks = %v, want [%v]", capturedExecContext.RelatedTasks, existingTask)
	}
}

func TestRequestHandler_SendMessage_AgentExecutionFails(t *testing.T) {
	ctx := t.Context()
	wantErr := errors.New("failed to create a queue")
	executor := newEventReplayAgent([]a2a.Event{}, wantErr)
	handler := NewHandler(executor)

	result, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Work")),
	})
	if result != nil || !errors.Is(err, wantErr) {
		t.Fatalf("handler.SendMessage() = (%v, %v), want error %v", result, err, wantErr)
	}
}

func TestRequestHandler_OnSendMessage_NoTaskCreated(t *testing.T) {
	for _, clusterMode := range []bool{false, true} {
		name := "local"
		if clusterMode {
			name = "cluster"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			var getCalled atomic.Int32
			savedCalled := 0
			mockStore := testutil.NewTestTaskStore()
			mockStore.GetFunc = func(ctx context.Context, taskID a2a.TaskID) (*taskstore.StoredTask, error) {
				getCalled.Add(1)
				return nil, a2a.ErrTaskNotFound
			}
			mockStore.CreateFunc = func(ctx context.Context, task *a2a.Task) (taskstore.TaskVersion, error) {
				savedCalled += 1
				return taskstore.TaskVersionMissing, nil
			}

			executor := newEventReplayAgent([]a2a.Event{newAgentMessage("hello")}, nil)
			var opts []RequestHandlerOption
			if clusterMode {
				opts = append(opts, WithClusterMode(ClusterConfig{
					QueueManager: newCleanableQueueManager(t),
					WorkQueue:    testutil.NewInMemoryWorkQueue(),
					TaskStore:    mockStore,
				}))
			} else {
				opts = append(opts, WithTaskStore(mockStore))
			}
			handler := NewHandler(executor, opts...)

			result, gotErr := handler.SendMessage(ctx, &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Work")),
			})
			if gotErr != nil {
				t.Fatalf("OnSendMessage() error = %v, wantErr nil", gotErr)
			}
			if _, ok := result.(*a2a.Message); !ok {
				t.Fatalf("OnSendMessage() = %v, want a2a.Message", result)
			}

			var wantGetCalls int32 = 0
			if clusterMode {
				// in cluster mode the first get call is performed on task submission to prevent work submission for
				// tasks in finished state.
				// the second get call is performed before starting an execution even when a message does not reference
				// a task, because workqueue implementation can support retries
				wantGetCalls = 2
			}
			if getCalled.Load() != wantGetCalls {
				t.Fatalf("OnSendMessage() TaskStore.Get called %d times, want %d", getCalled.Load(), wantGetCalls)
			}
			if savedCalled > 0 {
				t.Fatalf("OnSendMessage() TaskStore.Save called %d times, want 0", savedCalled)
			}
		})
	}
}

func TestRequestHandler_SendMessage_FollowUpToInterruptedTask(t *testing.T) {
	t.Parallel()
	for _, state := range []a2a.TaskState{a2a.TaskStateInputRequired, a2a.TaskStateAuthRequired} {
		for _, clusterMode := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/cluster=%v", state, clusterMode), func(t *testing.T) {
				t.Parallel()
				taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: state}}
				store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
				executor := newEventReplayAgent([]a2a.Event{newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!")}, nil)
				opts := []RequestHandlerOption{WithTaskStore(store)}
				if clusterMode {
					opts = []RequestHandlerOption{WithClusterMode(ClusterConfig{
						QueueManager: newCleanableQueueManager(t),
						WorkQueue:    testutil.NewInMemoryWorkQueue(),
						TaskStore:    store,
					})}
				}
				handler := NewHandler(executor, opts...)

				result, err := handler.SendMessage(t.Context(), &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "follow-up")})
				if err != nil {
					t.Fatalf("handler.SendMessage() error = %v, want nil", err)
				}
				if task, ok := result.(*a2a.Task); !ok || task.Status.State != a2a.TaskStateCompleted {
					t.Fatalf("handler.SendMessage() = %v, want a completed task", result)
				}
			})
		}
	}
}

func TestRequestHandler_SendMessage_NewTaskHistory(t *testing.T) {
	ctx := t.Context()
	ts := taskstore.NewInMemory(nil)
	executor := &mockAgentExecutor{
		ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				event := a2a.NewSubmittedTask(execCtx, execCtx.Message)
				event.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
				yield(event, nil)
			}
		},
	}
	handler := NewHandler(executor, WithTaskStore(ts))

	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Complete the task!"))
	result, gotErr := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg})
	if gotErr != nil {
		t.Fatalf("SendMessage() error = %v, wantErr nil", gotErr)
	}
	if task, ok := result.(*a2a.Task); ok {
		if diff := cmp.Diff([]*a2a.Message{msg}, task.History); diff != "" {
			t.Fatalf("SendMessage() wrong result (-want +got):\ngot = %v\nwant = %v\ndiff = %s", task.History, []*a2a.Message{msg}, diff)
		}
	} else {
		t.Fatalf("SendMessage() = %v, want a2a.Task", result)
	}
}

func TestRequestHandler_GetTask(t *testing.T) {
	ptr := func(i int) *int {
		return &i
	}

	existingTaskID := a2a.NewTaskID()
	history := []*a2a.Message{{ID: "test-message-1"}, {ID: "test-message-2"}, {ID: "test-message-3"}}

	tests := []struct {
		name    string
		query   *a2a.GetTaskRequest
		version string
		want    *a2a.Task
		wantErr error
	}{
		{
			name:  "success with TaskID and full history",
			query: &a2a.GetTaskRequest{ID: existingTaskID},
			want:  &a2a.Task{ID: existingTaskID, History: history},
		},
		{
			name:    "missing TaskID",
			query:   &a2a.GetTaskRequest{ID: ""},
			wantErr: fmt.Errorf("missing TaskID: %w", a2a.ErrInvalidParams),
		},
		{
			name:    "task not found",
			query:   &a2a.GetTaskRequest{ID: a2a.NewTaskID()},
			wantErr: fmt.Errorf("failed to get task: %w", a2a.ErrTaskNotFound),
		},
		{
			name:  "get task with limited HistoryLength",
			query: &a2a.GetTaskRequest{ID: existingTaskID, HistoryLength: ptr(len(history) - 1)},
			want:  &a2a.Task{ID: existingTaskID, History: history[1:]},
		},
		{
			name:  "get task with larger than available HistoryLength",
			query: &a2a.GetTaskRequest{ID: existingTaskID, HistoryLength: ptr(len(history) + 1)},
			want:  &a2a.Task{ID: existingTaskID, History: history},
		},
		{
			name:  "get task with zero HistoryLength",
			query: &a2a.GetTaskRequest{ID: existingTaskID, HistoryLength: ptr(0)},
			want:  &a2a.Task{ID: existingTaskID, History: make([]*a2a.Message, 0)},
		},
		{
			name:  "get task with negative HistoryLength",
			query: &a2a.GetTaskRequest{ID: existingTaskID, HistoryLength: ptr(-1)},
			want:  &a2a.Task{ID: existingTaskID, History: make([]*a2a.Message, 0)},
		},
		{
			name:    "get task with SUMMARY view",
			query:   &a2a.GetTaskRequest{ID: existingTaskID, View: a2a.TaskViewSummary},
			version: "1.1",
			want:    &a2a.Task{ID: existingTaskID},
		},
		{
			name:    "SUMMARY view is ignored for 1.0 callers",
			query:   &a2a.GetTaskRequest{ID: existingTaskID, View: a2a.TaskViewSummary},
			version: "1.0",
			want:    &a2a.Task{ID: existingTaskID, History: history},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			if tt.version != "" {
				ctx, _ = NewCallContext(ctx, NewServiceParams(map[string][]string{a2a.SvcParamVersion: {tt.version}}))
			}
			ts := testutil.NewTestTaskStore().WithTasks(t, &a2a.Task{ID: existingTaskID, History: history})
			handler := newTestHandler(WithTaskStore(ts))
			result, err := handler.GetTask(ctx, tt.query)
			if tt.wantErr == nil {
				if err != nil {
					t.Errorf("GetTask() error = %v, wantErr nil", err)
					return
				}
				if diff := cmp.Diff(result, tt.want); diff != "" {
					t.Errorf("GetTask() got = %v, want %v", result, tt.want)
				}
			} else {
				if err == nil {
					t.Errorf("GetTask() error = nil, wantErr %q", tt.wantErr)
					return
				}
				if err.Error() != tt.wantErr.Error() {
					t.Errorf("GetTask() error = %v, wantErr %v", err, tt.wantErr)
				}
			}
		})
	}
}

func TestRequestHandler_GetTask_StoreGetFails(t *testing.T) {
	ctx := t.Context()
	wantErr := errors.New("failed to get task: store get failed")
	ts := testutil.NewTestTaskStore().SetGetOverride(nil, wantErr)
	handler := newTestHandler(WithTaskStore(ts))

	result, err := handler.GetTask(ctx, &a2a.GetTaskRequest{ID: a2a.NewTaskID()})
	if result != nil || !errors.Is(err, wantErr) {
		t.Fatalf("GetTask() = (%v, %v), want error %v", result, err, wantErr)
	}
}

func TestRequestHandler_GetTask_LongPoll(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		cluster bool
		version string
		timeout time.Duration
		advance bool
	}{
		{name: "returns when generation advances", timeout: time.Minute, advance: true},
		{name: "returns immediately for 1.0 callers", version: "1.0", timeout: time.Minute, advance: true},
		{name: "returns current task on timeout", timeout: time.Millisecond},
		{name: "cluster mode returns when generation advances", cluster: true, timeout: time.Minute, advance: true},
		{name: "cluster mode returns current task on timeout", cluster: true, timeout: time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
			progress, done := make(chan struct{}), make(chan struct{})
			defer close(done)
			executor := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
				return func(yield func(a2a.Event, error) bool) {
					if !yield(newTaskWithStatus(execCtx, a2a.TaskStateWorking, "Working..."), nil) {
						return
					}
					select {
					case <-progress:
					case <-done:
						return
					}
					if yield(newTaskStatusUpdate(execCtx, a2a.TaskStateWorking, "Progress"), nil) {
						<-done
					}
				}
			}}
			opts := []RequestHandlerOption{WithLongPollTimeout(tt.timeout)}
			if tt.cluster {
				opts = append(opts, WithClusterMode(ClusterConfig{
					QueueManager: newCleanableQueueManager(t),
					WorkQueue:    testutil.NewInMemoryWorkQueue(),
					TaskStore:    testutil.NewTestTaskStore(),
				}))
			}
			handler := NewHandler(executor, opts...)
			msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Work"))
			res, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg, Config: &a2a.SendMessageConfig{ReturnImmediately: true}})
			if err != nil {
				t.Fatalf("handler.SendMessage() error = %v", err)
			}
			task := res.(*a2a.Task)
			getCtx, wantAdvanced, wantGeneration := ctx, tt.advance, task.Generation
			if tt.version != "" {
				getCtx, _ = NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {tt.version}}))
				wantAdvanced, wantGeneration = false, 0
			}
			if wantAdvanced {
				wantGeneration++
			}
			if tt.advance {
				time.AfterFunc(50*time.Millisecond, func() { close(progress) })
			}

			got, err := handler.GetTask(getCtx, &a2a.GetTaskRequest{ID: task.ID, CurrentGeneration: &task.Generation, HistoryLength: new(0)})
			if err != nil {
				t.Fatalf("handler.GetTask() error = %v", err)
			}
			gotAdvanced := got.Status.Message.ID != task.Status.Message.ID
			if gotAdvanced != wantAdvanced || got.Generation != wantGeneration || len(got.History) != 0 {
				t.Fatalf("handler.GetTask() = %v, want advanced %t, generation %d and no history", got, wantAdvanced, wantGeneration)
			}
		})
	}
}

func newInputRequiredHandler(opts ...RequestHandlerOption) RequestHandler {
	executor := &mockAgentExecutor{ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			if execCtx.StoredTask != nil {
				yield(newTaskStatusUpdate(execCtx, a2a.TaskStateCompleted, "Done"), nil)
			} else if yield(newTaskWithStatus(execCtx, a2a.TaskStateWorking, "Working..."), nil) {
				yield(newTaskStatusUpdate(execCtx, a2a.TaskStateInputRequired, "Need input"), nil)
			}
		}
	}}
	return NewHandler(executor, opts...)
}

func TestRequestHandler_GetTask_LongPollInputRequired(t *testing.T) {
	t.Parallel()
	ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
	handler := newInputRequiredHandler(WithLongPollTimeout(time.Minute))
	res, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Work"))})
	if err != nil {
		t.Fatalf("handler.SendMessage() error = %v", err)
	}
	task := res.(*a2a.Task)
	followUp := make(chan error, 1)
	time.AfterFunc(50*time.Millisecond, func() {
		_, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: newUserMessage(task, "Input")})
		followUp <- err
	})

	got, err := handler.GetTask(ctx, &a2a.GetTaskRequest{ID: task.ID, CurrentGeneration: &task.Generation})
	if err != nil || got.Generation <= task.Generation {
		t.Fatalf("handler.GetTask() = (%v, %v), want generation > %d", got, err, task.Generation)
	}
	if err := <-followUp; err != nil {
		t.Fatalf("handler.SendMessage() error = %v", err)
	}
}

func TestRequestHandler_StreamStaysOpenOnInputRequired(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		subscribe bool
		version   string
		want      []a2a.TaskState
	}{
		{name: "send", version: "1.1", want: []a2a.TaskState{a2a.TaskStateWorking, a2a.TaskStateInputRequired, a2a.TaskStateCompleted}},
		{name: "subscribe", subscribe: true, version: "1.1", want: []a2a.TaskState{a2a.TaskStateInputRequired, a2a.TaskStateCompleted}},
		{name: "send closes for 1.0 callers", version: "1.0", want: []a2a.TaskState{a2a.TaskStateWorking, a2a.TaskStateInputRequired}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			ctx, _ = NewCallContext(ctx, NewServiceParams(map[string][]string{a2a.SvcParamVersion: {tt.version}}))
			handler := newInputRequiredHandler()
			msg := &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Work"))}
			stream := handler.SendStreamingMessage(ctx, msg)
			if tt.subscribe {
				res, err := handler.SendMessage(ctx, msg)
				if err != nil {
					t.Fatalf("handler.SendMessage() error = %v", err)
				}
				stream = handler.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: res.TaskInfo().TaskID})
			}

			var got []a2a.TaskState
			var followUp chan error
			for ev, err := range stream {
				if err != nil {
					t.Fatalf("stream error = %v, states %v", err, got)
				}
				switch v := ev.(type) {
				case *a2a.Task:
					got = append(got, v.Status.State)
				case *a2a.TaskStatusUpdateEvent:
					got = append(got, v.Status.State)
				}
				if followUp == nil && slices.Contains(got, a2a.TaskStateInputRequired) {
					followUp = make(chan error, 1)
					task := &a2a.Task{ID: ev.TaskInfo().TaskID, ContextID: ev.TaskInfo().ContextID}
					go func() {
						_, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: newUserMessage(task, "Input")})
						followUp <- err
					}()
				}
			}
			if followUp != nil {
				if err := <-followUp; err != nil {
					t.Fatalf("handler.SendMessage() error = %v", err)
				}
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Fatalf("stream states wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestRequestHandler_SendStreamingMessage_RunsStoredFollowUpAfterClientLeaves(t *testing.T) {
	t.Parallel()
	ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
	store := testutil.NewTestTaskStore()
	var leaveOnUpdate atomic.Pointer[context.CancelFunc]
	store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		if leave := leaveOnUpdate.Load(); leave != nil {
			defer (*leave)()
		}
		return store.InMemory.Update(ctx, req)
	}
	store.GetFunc = func(ctx context.Context, taskID a2a.TaskID) (*taskstore.StoredTask, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return store.InMemory.Get(ctx, taskID)
	}
	handler := newInputRequiredHandler(WithTaskStore(store), WithLongPollTimeout(5*time.Second))
	res, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Work"))})
	if err != nil {
		t.Fatalf("handler.SendMessage() error = %v", err)
	}
	task := res.(*a2a.Task)

	reqCtx, leave := context.WithCancel(ctx)
	leaveOnUpdate.Store(&leave)
	for range handler.SendStreamingMessage(reqCtx, &a2a.SendMessageRequest{Message: newUserMessage(task, "Input")}) {
	}

	got, err := handler.GetTask(ctx, &a2a.GetTaskRequest{ID: task.ID, CurrentGeneration: new(task.Generation + 1)})
	if err != nil || got.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("handler.GetTask() = (%v, %v), want %v task", got, err, a2a.TaskStateCompleted)
	}
}

func TestRequestHandler_ListTasks(t *testing.T) {
	id1, id2, id3 := a2a.NewTaskID(), a2a.NewTaskID(), a2a.NewTaskID()
	startTime := time.Date(2025, time.December, 11, 14, 54, 0, 0, time.UTC)
	cutOffTime := startTime.Add(2 * time.Second)

	tests := []struct {
		name         string
		givenTasks   []*a2a.Task
		request      *a2a.ListTasksRequest
		wantResponse *a2a.ListTasksResponse
		wantErr      error
		storeConfig  *taskstore.InMemoryStoreConfig
	}{
		{
			name:         "success",
			givenTasks:   []*a2a.Task{{ID: id1}, {ID: id2}, {ID: id3}},
			request:      &a2a.ListTasksRequest{},
			wantResponse: &a2a.ListTasksResponse{Tasks: []*a2a.Task{{ID: id3}, {ID: id2}, {ID: id1}}, TotalSize: 3, PageSize: 50},
			storeConfig:  &taskstore.InMemoryStoreConfig{Authenticator: testAuthenticator()},
		},
		{
			name: "success with filters",
			givenTasks: []*a2a.Task{
				{ID: id1, Artifacts: []*a2a.Artifact{{Name: "artifact1"}}, ContextID: "context1", History: []*a2a.Message{{ID: "test-message-1"}, {ID: "test-message-2"}, {ID: "test-message-3"}}, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				{ID: id2, ContextID: "context2", History: []*a2a.Message{{ID: "test-message-4"}, {ID: "test-message-5"}}, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
				{ID: id3, Artifacts: []*a2a.Artifact{{Name: "artifact3"}}, ContextID: "context1", History: []*a2a.Message{{ID: "test-message-6"}, {ID: "test-message-7"}, {ID: "test-message-8"}, {ID: "test-message-9"}}, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			request:      &a2a.ListTasksRequest{PageSize: 2, ContextID: "context1", Status: a2a.TaskStateCompleted, HistoryLength: new(2), StatusTimestampAfter: &cutOffTime, IncludeArtifacts: true},
			wantResponse: &a2a.ListTasksResponse{Tasks: []*a2a.Task{{ID: id3, Artifacts: []*a2a.Artifact{{Name: "artifact3"}}, ContextID: "context1", History: []*a2a.Message{{ID: "test-message-8"}, {ID: "test-message-9"}}, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}}, TotalSize: 1, PageSize: 2},
			storeConfig:  &taskstore.InMemoryStoreConfig{Authenticator: testAuthenticator()},
		},
		{
			name: "with HistoryLength 0",
			givenTasks: []*a2a.Task{
				{ID: id1, History: []*a2a.Message{{ID: "test-message-1"}, {ID: "test-message-2"}, {ID: "test-message-3"}}},
				{ID: id2, History: []*a2a.Message{{ID: "test-message-4"}, {ID: "test-message-5"}}},
				{ID: id3, History: []*a2a.Message{{ID: "test-message-6"}, {ID: "test-message-7"}, {ID: "test-message-8"}, {ID: "test-message-9"}}},
			},
			request:      &a2a.ListTasksRequest{HistoryLength: new(0)},
			wantResponse: &a2a.ListTasksResponse{Tasks: []*a2a.Task{{ID: id3, History: []*a2a.Message{}}, {ID: id2, History: []*a2a.Message{}}, {ID: id1, History: []*a2a.Message{}}}, TotalSize: 3, PageSize: 50},
			storeConfig:  &taskstore.InMemoryStoreConfig{Authenticator: testAuthenticator()},
		},
		{
			name:         "timeline not returned without view",
			givenTasks:   []*a2a.Task{{ID: id1, Timeline: []*a2a.TimelineEntry{{Generation: 1}}}},
			request:      &a2a.ListTasksRequest{},
			wantResponse: &a2a.ListTasksResponse{Tasks: []*a2a.Task{{ID: id1}}, TotalSize: 1, PageSize: 50},
			storeConfig:  &taskstore.InMemoryStoreConfig{Authenticator: testAuthenticator()},
		},
		{
			name:         "FULL view returns artifacts and timeline",
			givenTasks:   []*a2a.Task{{ID: id1, Artifacts: []*a2a.Artifact{{Name: "artifact1"}}, Timeline: []*a2a.TimelineEntry{{Generation: 1}}}},
			request:      &a2a.ListTasksRequest{View: a2a.TaskViewFull},
			wantResponse: &a2a.ListTasksResponse{Tasks: []*a2a.Task{{ID: id1, Artifacts: []*a2a.Artifact{{Name: "artifact1"}}, Timeline: []*a2a.TimelineEntry{{Generation: 1}}}}, TotalSize: 1, PageSize: 50},
			storeConfig:  &taskstore.InMemoryStoreConfig{Authenticator: testAuthenticator()},
		},
		{
			name:         "SUMMARY view leaves out artifacts, history and timeline",
			givenTasks:   []*a2a.Task{{ID: id1, Artifacts: []*a2a.Artifact{{Name: "artifact1"}}, History: []*a2a.Message{{ID: "test-message-1"}}, Timeline: []*a2a.TimelineEntry{{Generation: 1}}}},
			request:      &a2a.ListTasksRequest{View: a2a.TaskViewSummary, IncludeArtifacts: true},
			wantResponse: &a2a.ListTasksResponse{Tasks: []*a2a.Task{{ID: id1}}, TotalSize: 1, PageSize: 50},
			storeConfig:  &taskstore.InMemoryStoreConfig{Authenticator: testAuthenticator()},
		},
		{
			name:         "unknown view keeps default behavior",
			givenTasks:   []*a2a.Task{{ID: id1, Artifacts: []*a2a.Artifact{{Name: "artifact1"}}, Timeline: []*a2a.TimelineEntry{{Generation: 1}}}},
			request:      &a2a.ListTasksRequest{View: "TASK_VIEW_UNSPECIFIED"},
			wantResponse: &a2a.ListTasksResponse{Tasks: []*a2a.Task{{ID: id1}}, TotalSize: 1, PageSize: 50},
			storeConfig:  &taskstore.InMemoryStoreConfig{Authenticator: testAuthenticator()},
		},
		{
			name:        "invalid pageToken",
			givenTasks:  []*a2a.Task{{ID: id1}, {ID: id2}, {ID: id3}},
			request:     &a2a.ListTasksRequest{PageToken: "invalidPageToken"},
			wantErr:     fmt.Errorf("failed to list tasks: %w", a2a.ErrParseError),
			storeConfig: &taskstore.InMemoryStoreConfig{Authenticator: testAuthenticator()},
		},
		{
			name:       "unauthorized",
			givenTasks: []*a2a.Task{{ID: id1}, {ID: id2}, {ID: id3}},
			request:    &a2a.ListTasksRequest{},
			wantErr:    fmt.Errorf("failed to list tasks: %w", a2a.ErrUnauthenticated),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
			ts := testutil.NewTestTaskStoreWithConfig(tt.storeConfig).WithTasks(t, tt.givenTasks...)
			handler := newTestHandler(WithTaskStore(ts))
			result, err := handler.ListTasks(ctx, tt.request)

			if tt.wantErr == nil {
				if err != nil {
					t.Errorf("ListTasks() error = %v, wantErr nil", err)
					return
				}
				if diff := cmp.Diff(result, tt.wantResponse); diff != "" {
					t.Errorf("ListTasks() mismatch (-want +got): %s", diff)
				}
			} else {
				if err == nil {
					t.Errorf("ListTasks() error = nil, wantErr %q", tt.wantErr)
					return
				}
				if err.Error() != tt.wantErr.Error() {
					t.Errorf("ListTasks() error = %v, wantErr %v", err, tt.wantErr)
				}
			}
		})
	}
}

func TestRequestHandler_SummaryReads(t *testing.T) {
	t.Parallel()
	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	config := &a2a.PushConfig{ID: "config-1", URL: "https://example.com/push"}
	summary := &a2a.SendMessageConfig{TaskView: a2a.TaskViewSummary}

	tests := []struct {
		name string
		call func(ctx context.Context, h RequestHandler) error
	}{
		{
			name: "GetTask",
			call: func(ctx context.Context, h RequestHandler) error {
				_, err := h.GetTask(ctx, &a2a.GetTaskRequest{ID: taskSeed.ID, View: a2a.TaskViewSummary})
				return err
			},
		},
		{
			name: "SendMessage",
			call: func(ctx context.Context, h RequestHandler) error {
				_, err := h.SendMessage(ctx, &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Work"), Config: summary})
				return err
			},
		},
		{
			name: "GetTaskPushConfig",
			call: func(ctx context.Context, h RequestHandler) error {
				_, err := h.GetTaskPushConfig(ctx, &a2a.GetTaskPushConfigRequest{TaskID: taskSeed.ID, ID: config.ID})
				return err
			},
		},
		{
			name: "ListTaskPushConfigs",
			call: func(ctx context.Context, h RequestHandler) error {
				_, err := h.ListTaskPushConfigs(ctx, &a2a.ListTaskPushConfigRequest{TaskID: taskSeed.ID})
				return err
			},
		},
		{
			name: "CreateTaskPushConfig",
			call: func(ctx context.Context, h RequestHandler) error {
				_, err := h.CreateTaskPushConfig(ctx, &a2a.PushConfig{TaskID: taskSeed.ID, URL: config.URL})
				return err
			},
		},
		{
			name: "DeleteTaskPushConfig",
			call: func(ctx context.Context, h RequestHandler) error {
				return h.DeleteTaskPushConfig(ctx, &a2a.DeleteTaskPushConfigRequest{TaskID: taskSeed.ID, ID: config.ID})
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotViews []a2a.TaskView
			store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
			store.GetViewFunc = func(ctx context.Context, taskID a2a.TaskID, view a2a.TaskView) (*taskstore.StoredTask, error) {
				gotViews = append(gotViews, view)
				return store.InMemory.Get(ctx, taskID)
			}
			executor := newEventReplayAgent([]a2a.Event{newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!")}, nil)
			ps := testutil.NewTestPushConfigStore().WithConfigs(t, taskSeed.ID, config)
			handler := NewHandler(executor, WithTaskStore(store), WithPushNotifications(ps, testutil.NewTestPushSender(t).SetSendPushError(nil)))

			ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
			if err := tc.call(ctx, handler); err != nil {
				t.Fatalf("handler.%s() error = %v, want nil", tc.name, err)
			}
			if diff := cmp.Diff([]a2a.TaskView{a2a.TaskViewSummary}, gotViews); diff != "" {
				t.Fatalf("store.GetView() wrong views (-want +got) diff = %s", diff)
			}
		})
	}
}

func testAuthenticator() func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		return "test", nil
	}
}

func TestRequestHandler_CancelTask(t *testing.T) {
	taskToCancel := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	completedTask := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}
	canceledTask := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}}

	tests := []struct {
		name    string
		params  *a2a.CancelTaskRequest
		want    *a2a.Task
		wantErr error
	}{
		{
			name:   "success",
			params: &a2a.CancelTaskRequest{ID: taskToCancel.ID},
			want:   newTaskWithStatus(taskToCancel, a2a.TaskStateCanceled, "Cancelled"),
		},
		{
			name:    "nil params",
			params:  &a2a.CancelTaskRequest{},
			wantErr: a2a.ErrInvalidParams,
		},
		{
			name:    "task not found",
			params:  &a2a.CancelTaskRequest{ID: a2a.NewTaskID()},
			wantErr: fmt.Errorf("failed to cancel: cancelation failed: canceler setup failed: failed to load a task: %w", a2a.ErrTaskNotFound),
		},
		{
			name:    "task already completed",
			params:  &a2a.CancelTaskRequest{ID: completedTask.ID},
			wantErr: fmt.Errorf("failed to cancel: cancelation failed: canceler setup failed: task in non-cancelable state %s: %w", a2a.TaskStateCompleted, a2a.ErrTaskNotCancelable),
		},
		{
			name:   "task already canceled",
			params: &a2a.CancelTaskRequest{ID: canceledTask.ID},
			want:   canceledTask,
		},
	}

	storeModes := []struct {
		suffix    string
		storeOpts func(t *testing.T, tasks ...*a2a.Task) []RequestHandlerOption
	}{
		{
			suffix: "",
			storeOpts: func(t *testing.T, tasks ...*a2a.Task) []RequestHandlerOption {
				return []RequestHandlerOption{WithTaskStore(testutil.NewTestTaskStore().WithTasks(t, tasks...))}
			},
		},
		{
			suffix: "_partial_materializer",
			storeOpts: func(t *testing.T, tasks ...*a2a.Task) []RequestHandlerOption {
				store := &eventSourcedTaskStore{InMemory: taskstore.NewInMemory(nil)}
				for _, task := range tasks {
					if _, err := store.Create(t.Context(), task); err != nil {
						t.Fatalf("store.Create() error = %v", err)
					}
				}
				return []RequestHandlerOption{WithTaskStore(store), WithUpdateMaterializer(taskstore.NewNoOpUpdateMaterializer())}
			},
		},
	}

	for _, mode := range storeModes {
		for _, tt := range tests {
			t.Run(tt.name+mode.suffix, func(t *testing.T) {
				ctx := t.Context()
				executor := &mockAgentExecutor{
					CancelFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
						return func(yield func(a2a.Event, error) bool) {
							event := newFinalTaskStatusUpdate(taskToCancel, a2a.TaskStateCanceled, "Cancelled")
							yield(event, nil)
						}
					},
				}
				handler := NewHandler(executor, mode.storeOpts(t, taskToCancel, completedTask, canceledTask)...)

				result, err := handler.CancelTask(ctx, tt.params)
				if tt.wantErr == nil {
					if err != nil {
						t.Errorf("CancelTask() error = %v, wantErr nil", err)
						return
					}
					if diff := cmp.Diff(result, tt.want); diff != "" {
						t.Errorf("CancelTask() got = %v, want %v", result, tt.want)
					}
				} else {
					if err == nil {
						t.Errorf("CancelTask() error = nil, wantErr %q", tt.wantErr)
						return
					}
					if err.Error() != tt.wantErr.Error() {
						t.Errorf("CancelTask() error = %v, wantErr %v", err, tt.wantErr)
					}
				}
			})
		}
	}
}

func TestRequestHandler_ResubscribeToTask_Success(t *testing.T) {
	ctx := t.Context()
	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	ts := testutil.NewTestTaskStore().WithTasks(t, taskSeed)

	userMsg := newUserMessage(taskSeed, "Work")
	missedStatusUpdate := newTaskStatusUpdate(taskSeed, a2a.TaskStateSubmitted, "Starting")
	executorEvents := []a2a.Event{
		missedStatusUpdate,
		newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Working..."),
		newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done"),
	}
	wantEvents := append([]a2a.Event{
		&a2a.Task{
			ID:        taskSeed.ID,
			ContextID: taskSeed.ContextID,
			History:   []*a2a.Message{userMsg},
			Status:    missedStatusUpdate.Status,
		},
	}, executorEvents[1:]...)
	executor := newEventReplayAgent(executorEvents, nil)
	handler := NewHandler(executor, WithTaskStore(ts))
	firstEventConsumed := make(chan struct{})
	subscribed := make(chan struct{})
	originalExecuteFunc := executor.ExecuteFunc
	executor.ExecuteFunc = func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			var once sync.Once
			for event, err := range originalExecuteFunc(ctx, execCtx) {
				if !yield(event, err) {
					return
				}
				once.Do(func() {
					select {
					case <-subscribed:
					case <-ctx.Done():
					}
				})
			}
		}
	}

	sendDone := make(chan struct{})
	go func() {
		defer close(sendDone)
		var once sync.Once
		for range handler.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: userMsg}) {
			once.Do(func() { close(firstEventConsumed) })
			// Events have to be consumed to prevent a deadlock.
		}
	}()
	t.Cleanup(func() { <-sendDone })

	<-firstEventConsumed

	var gotEvents []a2a.Event
	for event, err := range handler.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: taskSeed.ID}) {
		if err != nil {
			t.Fatalf("SubscribeToTask() error = %v", err)
		}
		if len(gotEvents) == 0 {
			close(subscribed)
		}
		gotEvents = append(gotEvents, event)
	}

	if diff := cmp.Diff(wantEvents, gotEvents); diff != "" {
		t.Fatalf("SubscribeToTask() events mismatch (-want +got):\n%s", diff)
	}
}

func TestRequestHandler_SubscribeToTask_LastSeenGeneration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		version      string
		wantSnapshot bool
	}{
		{name: "1.1 skips matching snapshot", version: "1.1", wantSnapshot: false},
		{name: "1.0 ignores lastSeenGeneration", version: "1.0", wantSnapshot: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			firstConsumed := make(chan a2a.TaskID, 1)
			subscribed := make(chan struct{})
			release := make(chan struct{})
			var watching atomic.Bool
			var subOnce sync.Once
			ts := testutil.NewTestTaskStore()
			ts.GetFunc = func(ctx context.Context, taskID a2a.TaskID) (*taskstore.StoredTask, error) {
				stored, err := ts.InMemory.Get(ctx, taskID)
				if watching.Load() {
					subOnce.Do(func() { close(subscribed) })
				}
				return stored, err
			}
			agent := &mockAgentExecutor{
				ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) {
						if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
							return
						}
						select {
						case <-release:
						case <-ctx.Done():
							return
						}
						yield(newFinalTaskStatusUpdate(execCtx, a2a.TaskStateCompleted, "Done!"), nil)
					}
				},
			}
			handler := NewHandler(agent, WithTaskStore(ts))

			sendDone := make(chan struct{})
			go func() {
				defer close(sendDone)
				var once sync.Once
				for ev, err := range handler.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))}) {
					if err == nil {
						once.Do(func() { firstConsumed <- ev.TaskInfo().TaskID })
					}
				}
			}()
			t.Cleanup(func() { <-sendDone })
			tid := <-firstConsumed

			ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {tc.version}}))
			gen := a2a.TaskGeneration(1)
			eventsCh := make(chan []a2a.Event, 1)
			errCh := make(chan error, 1)
			watching.Store(true)
			go func() {
				evs, err := collectEvents(handler.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: tid, LastSeenGeneration: &gen}))
				errCh <- err
				eventsCh <- evs
			}()

			<-subscribed
			close(release)
			if err := <-errCh; err != nil {
				t.Fatalf("handler.SubscribeToTask() error = %v, want nil", err)
			}
			got := <-eventsCh
			if len(got) == 0 {
				t.Fatal("handler.SubscribeToTask() returned no events")
			}
			_, gotSnapshot := got[0].(*a2a.Task)
			if gotSnapshot != tc.wantSnapshot {
				t.Fatalf("handler.SubscribeToTask() first event is *a2a.Task = %v, want %v (events: %#v)", gotSnapshot, tc.wantSnapshot, got)
			}
		})
	}
}

func TestRequestHandler_SubscribeToTask_NotFound(t *testing.T) {
	ctx := t.Context()
	taskID := a2a.NewTaskID()
	wantErr := a2a.ErrTaskNotFound
	executor := &mockAgentExecutor{}
	handler := NewHandler(executor, withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: true}}))

	result, err := collectEvents(handler.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: taskID}))

	if result != nil || !errors.Is(err, wantErr) {
		t.Fatalf("SubscribeToTask() = (%v, %v), want error %v", result, err, wantErr)
	}
}

func TestRequestHandler_SubscribeToTask_StreamingNotSupported(t *testing.T) {
	ctx := t.Context()
	taskID := a2a.NewTaskID()
	wantErr := a2a.ErrUnsupportedOperation
	executor := &mockAgentExecutor{}
	handler := NewHandler(executor, withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: false}}))

	result, err := collectEvents(handler.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: taskID}))

	if result != nil || !errors.Is(err, wantErr) {
		t.Fatalf("SubscribeToTask() = (%v, %v), want error %v", result, err, wantErr)
	}
}

func TestRequestHandler_CancelTask_AgentCancelFails(t *testing.T) {
	ctx := t.Context()
	taskToCancel := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	wantErr := fmt.Errorf("failed to cancel: cancelation failed: agent cancel error")
	store := testutil.NewTestTaskStore().WithTasks(t, taskToCancel)
	executor := &mockAgentExecutor{
		CancelFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) { yield(nil, fmt.Errorf("agent cancel error")) }
		},
	}
	handler := NewHandler(executor, WithTaskStore(store))

	result, err := handler.CancelTask(ctx, &a2a.CancelTaskRequest{ID: taskToCancel.ID})
	if result != nil || err.Error() != wantErr.Error() {
		t.Fatalf("CancelTask() error = %v, wantErr %v", err, wantErr)
	}
}

func TestRequestHandler_CancelTask_AgentReturnsInNonTerminalState(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name   string
		events func(execCtx *ExecutorContext) []a2a.Event
	}{
		{
			name: "input-required",
			events: func(execCtx *ExecutorContext) []a2a.Event {
				return []a2a.Event{a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, nil)}
			},
		},
		{
			name:   "no events",
			events: func(*ExecutorContext) []a2a.Event { return nil },
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			taskToCancel := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
			store := testutil.NewTestTaskStore().WithTasks(t, taskToCancel)
			executor := &mockAgentExecutor{
				CancelFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) {
						for _, event := range tc.events(execCtx) {
							if !yield(event, nil) {
								return
							}
						}
					}
				},
			}
			handler := NewHandler(executor, WithTaskStore(store))

			_, err := handler.CancelTask(t.Context(), &a2a.CancelTaskRequest{ID: taskToCancel.ID})
			if !errors.Is(err, a2a.ErrTaskNotCancelable) {
				t.Fatalf("CancelTask() error = %v, want %v", err, a2a.ErrTaskNotCancelable)
			}
		})
	}
}

func TestRequestHandler_CancelTask_ConcurrentModificationExhaustsRetries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	taskToCancel := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	store := testutil.NewTestTaskStore().WithTasks(t, taskToCancel)
	// Every cancelation update conflicts, as if an execution on another server kept updating the task.
	store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		if event, ok := req.Event.(*a2a.TaskStatusUpdateEvent); ok && event.Status.State == a2a.TaskStateCanceled {
			return taskstore.TaskVersionMissing, taskstore.ErrConcurrentModification
		}
		return store.InMemory.Update(ctx, req)
	}
	executor := &mockAgentExecutor{
		CancelFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCanceled, nil), nil)
			}
		},
	}
	handler := NewHandler(executor, WithTaskStore(store))

	_, err := handler.CancelTask(ctx, &a2a.CancelTaskRequest{ID: taskToCancel.ID})

	if !errors.Is(err, taskstore.ErrConcurrentModification) {
		t.Fatalf("handler.CancelTask() error = %v, want %v", err, taskstore.ErrConcurrentModification)
	}
	if got := store.MustGet(t, taskToCancel.ID).Task.Status.State; got != a2a.TaskStateWorking {
		t.Fatalf("stored task state = %v, want %v", got, a2a.TaskStateWorking)
	}
}

func TestRequestHandler_MultipleRequestContextInterceptors(t *testing.T) {
	ctx := t.Context()
	executor := newEventReplayAgent([]a2a.Event{a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Hello!"))}, nil)
	type key1Type struct{}
	key1, val1 := key1Type{}, 2
	interceptor1 := interceptExecCtxFn(func(ctx context.Context, execCtx *ExecutorContext) (context.Context, error) {
		return context.WithValue(ctx, key1, val1), nil
	})
	type key2Type struct{}
	key2, val2 := key2Type{}, 43
	interceptor2 := interceptExecCtxFn(func(ctx context.Context, execCtx *ExecutorContext) (context.Context, error) {
		return context.WithValue(ctx, key2, val2), nil
	})
	handler := NewHandler(
		executor,
		WithExecutorContextInterceptor(interceptor1),
		WithExecutorContextInterceptor(interceptor2),
	)

	_, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Work")),
	})
	if err != nil {
		t.Fatalf("handler.SendMessage() failed: %v", err)
	}

	capturedContext := executor.capturedContext
	if capturedContext.Value(key1) != val1 || capturedContext.Value(key2) != val2 {
		t.Fatalf("Execute() context = %+v, want to have interceptor attached values", capturedContext)
	}
}

func TestRequestHandler_RequestContextInterceptorRejectsRequest(t *testing.T) {
	ctx := t.Context()
	executor := newEventReplayAgent([]a2a.Event{a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Hello!"))}, nil)
	wantErr := errors.New("rejected")
	interceptor := interceptExecCtxFn(func(ctx context.Context, execCtx *ExecutorContext) (context.Context, error) {
		return ctx, wantErr
	})
	handler := NewHandler(executor, WithExecutorContextInterceptor(interceptor))

	_, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Work")),
	})

	if !errors.Is(err, wantErr) {
		t.Fatalf("handler.SendMessage() error = %v, want %v", err, wantErr)
	}
	if executor.executeCalled {
		t.Fatal("want agent executor to no be called")
	}
}

func TestRequestHandler_ExecuteRequestContextLoading(t *testing.T) {
	ctxID := a2a.NewMessageID()
	taskSeed := &a2a.Task{
		ID:        a2a.NewTaskID(),
		ContextID: a2a.NewContextID(),
		Status:    a2a.TaskStatus{State: a2a.TaskStateInputRequired},
	}
	testCases := []struct {
		name                    string
		newRequest              func() *a2a.SendMessageRequest
		wantExecCtxMeta         map[string]any
		wantStoredTask          *a2a.Task
		wantContextID           string
		wantAcceptedOutputModes []string
	}{
		{
			name: "new task",
			newRequest: func() *a2a.SendMessageRequest {
				msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hello"))
				msg.Metadata = map[string]any{"foo1": "bar1"}
				return &a2a.SendMessageRequest{
					Message:  msg,
					Metadata: map[string]any{"foo2": "bar2"},
					Config:   &a2a.SendMessageConfig{AcceptedOutputModes: []string{"text/plain", "application/json"}},
				}
			},
			wantExecCtxMeta:         map[string]any{"foo2": "bar2"},
			wantAcceptedOutputModes: []string{"text/plain", "application/json"},
		},
		{
			name: "stored tasks",
			newRequest: func() *a2a.SendMessageRequest {
				msg := a2a.NewMessageForTask(a2a.MessageRoleUser, taskSeed, a2a.NewTextPart("Hello"))
				msg.Metadata = map[string]any{"foo1": "bar1"}
				return &a2a.SendMessageRequest{
					Message:  msg,
					Metadata: map[string]any{"foo2": "bar2"},
					Config:   &a2a.SendMessageConfig{AcceptedOutputModes: []string{"text/plain", "application/json"}},
				}
			},
			wantStoredTask:          taskSeed,
			wantContextID:           taskSeed.ContextID,
			wantExecCtxMeta:         map[string]any{"foo2": "bar2"},
			wantAcceptedOutputModes: []string{"text/plain", "application/json"},
		},
		{
			name: "preserve message context",
			newRequest: func() *a2a.SendMessageRequest {
				msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("Hello"))
				msg.ContextID = ctxID
				return &a2a.SendMessageRequest{Message: msg}
			},
			wantContextID: ctxID,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			executor := newEventReplayAgent([]a2a.Event{a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Done!"))}, nil)
			var gotExecCtx *ExecutorContext
			handler := NewHandler(
				executor,
				WithTaskStore(testutil.NewTestTaskStore().WithTasks(t, taskSeed)),
				WithExecutorContextInterceptor(interceptExecCtxFn(func(ctx context.Context, execCtx *ExecutorContext) (context.Context, error) {
					gotExecCtx = execCtx
					return ctx, nil
				})),
			)
			request := tc.newRequest()
			_, err := handler.SendMessage(ctx, request)
			if err != nil {
				t.Fatalf("handler.SendMessage() error = %v, want nil", err)
			}
			opts := []cmp.Option{cmpopts.IgnoreFields(a2a.Task{}, "History", "Timeline", "Generation", "UpdatedAt")}
			if diff := cmp.Diff(tc.wantStoredTask, gotExecCtx.StoredTask, opts...); diff != "" {
				t.Fatalf("wrong request context stored task (-want +got): diff = %s", diff)
			}
			if diff := cmp.Diff(tc.wantExecCtxMeta, gotExecCtx.Metadata); diff != "" {
				t.Fatalf("wrong request context meta (-want +got): diff = %s", diff)
			}
			if diff := cmp.Diff(tc.wantAcceptedOutputModes, gotExecCtx.AcceptedOutputModes); diff != "" {
				t.Fatalf("wrong request context AcceptedOutputModes (-want +got): diff = %s", diff)
			}
			if tc.wantContextID != "" {
				if tc.wantContextID != gotExecCtx.ContextID {
					t.Fatalf("execCtx.contextID = %s, want = %s", gotExecCtx.ContextID, tc.wantContextID)
				}
			}
		})
	}
}

func TestRequestHandler_CreateTaskPushConfig(t *testing.T) {
	ctx := t.Context()
	taskID := a2a.TaskID("test-task")

	ps := testutil.NewTestPushConfigStore()
	pn := testutil.NewTestPushSender(t)

	testCases := []struct {
		name    string
		req     *a2a.PushConfig
		wantErr error
		options []RequestHandlerOption
	}{
		{
			name: "valid config with id",
			req: &a2a.PushConfig{
				TaskID: taskID,
				ID:     "config-1",
				URL:    "https://example.com/push",
			},
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
			},
		},
		{
			name: "valid config without id",
			req: &a2a.PushConfig{
				TaskID: taskID,
				URL:    "https://example.com/push-no-id",
			},
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
			},
		},
		{
			name: "invalid config - empty URL",
			req: &a2a.PushConfig{
				TaskID: taskID,
				ID:     "config-invalid",
			},
			wantErr: fmt.Errorf("failed to create push config: %w: push config endpoint cannot be empty", a2a.ErrInvalidParams),
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
			},
		},
		{
			name: "pushNotifications not supported",
			req: &a2a.PushConfig{
				TaskID: taskID,
				ID:     "config-1",
				URL:    "https://example.com/push",
			},
			wantErr: a2a.ErrPushNotificationNotSupported,
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
				withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{PushNotifications: false}}),
			},
		},
		{
			name: "without capability checks and pushNotifications not configured",
			req: &a2a.PushConfig{
				TaskID: taskID,
				ID:     "config-1",
				URL:    "https://example.com/push",
			},
			wantErr: a2a.ErrPushNotificationNotSupported,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			handler := newTestHandler(append(tc.options, withTestTask(t, taskID))...)
			got, err := handler.CreateTaskPushConfig(ctx, tc.req)

			if tc.wantErr != nil {
				if err == nil || err.Error() != tc.wantErr.Error() {
					t.Errorf("CreateTaskPushConfig() error = %v, want %v", err, tc.wantErr)
				}
				return
			}

			if err != nil {
				t.Errorf("CreateTaskPushConfig() failed: %v", err)
				return
			}

			if got.ID == "" {
				t.Errorf("CreateTaskPushConfig() expected a generated ID, but it was empty")
				return
			}

			if tc.req.ID == "" {
				got.ID = ""
			}

			want := &a2a.PushConfig{TaskID: tc.req.TaskID, ID: tc.req.ID, URL: tc.req.URL}
			if want.ID == "" {
				want.ID = got.ID
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("CreateTaskPushConfig() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRequestHandler_CreateTaskPushConfig_ProtocolVersion(t *testing.T) {
	t.Parallel()
	taskID := a2a.TaskID("test-task")

	tests := []struct {
		name       string
		header     []string
		reqVersion a2a.ProtocolVersion
		wantStored a2a.ProtocolVersion
		wantResp   a2a.ProtocolVersion
	}{
		{name: "1.0 header ignores requested version", header: []string{"1.0"}, reqVersion: "1.1", wantStored: "1.0"},
		{name: "1.1 header", header: []string{"1.1"}, wantStored: "1.1", wantResp: "1.1"},
		{name: "1.1 header keeps requested version", header: []string{"1.1"}, reqVersion: "1.0", wantStored: "1.0", wantResp: "1.0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ps := testutil.NewTestPushConfigStore()
			handler := newTestHandler(WithPushNotifications(ps, testutil.NewTestPushSender(t)), withTestTask(t, taskID))
			meta := map[string][]string{}
			if tc.header != nil {
				meta[a2a.SvcParamVersion] = tc.header
			}
			ctx, _ := NewCallContext(t.Context(), NewServiceParams(meta))
			req := &a2a.PushConfig{TaskID: taskID, ID: "config", URL: "https://example.com/push", ProtocolVersion: tc.reqVersion}

			got, err := handler.CreateTaskPushConfig(ctx, req)
			if err != nil {
				t.Fatalf("handler.CreateTaskPushConfig() error = %v, want nil", err)
			}
			if got.ProtocolVersion != tc.wantResp {
				t.Fatalf("handler.CreateTaskPushConfig() ProtocolVersion = %q, want %q", got.ProtocolVersion, tc.wantResp)
			}
			stored, err := ps.Get(ctx, taskID, req.ID)
			if err != nil {
				t.Fatalf("ps.Get() error = %v, want nil", err)
			}
			if stored.ProtocolVersion != tc.wantStored {
				t.Fatalf("ps.Get() ProtocolVersion = %q, want %q", stored.ProtocolVersion, tc.wantStored)
			}
			if req.ProtocolVersion != tc.reqVersion {
				t.Fatalf("handler.CreateTaskPushConfig() modified request ProtocolVersion = %q, want %q", req.ProtocolVersion, tc.reqVersion)
			}
		})
	}
}

func TestRequestHandler_PushNotifications_ProtocolVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	msg := newUserMessage(taskSeed, "Work")
	event := newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!")
	withGeneration := *event
	withGeneration.Generation, withGeneration.Timestamp = 2, &a2a.Timestamp{Time: *event.Status.Timestamp}
	msgEvent := &a2a.TaskMessageUpdateEvent{TaskID: taskSeed.ID, ContextID: taskSeed.ContextID, Message: msg, Generation: 1}

	ps := testutil.NewTestPushConfigStore()
	for id, version := range map[string]a2a.ProtocolVersion{"unset": "", "v11": "1.1"} {
		if _, err := ps.Save(ctx, taskSeed.ID, &a2a.PushConfig{ID: id, URL: "https://example.com/" + id, ProtocolVersion: version}); err != nil {
			t.Fatalf("ps.Save() error = %v, want nil", err)
		}
	}
	pn := testutil.NewTestPushSender(t).SetSendPushError(nil)
	pluginGot := map[string][]a2a.Event{}
	plugin := &mockPlugin{
		wrapPushFn: func(next push.DeliveryHandler) push.DeliveryHandler {
			return func(ctx context.Context, d *push.Delivery) (*push.DeliveryResult, error) {
				pluginGot[d.Config.ID] = append(pluginGot[d.Config.ID], d.Event)
				return next(ctx, d)
			}
		},
	}
	store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
	handler := NewHandler(newEventReplayAgent([]a2a.Event{event}, nil), WithTaskStore(store), WithPushNotifications(ps, pn), WithPlugins(plugin))

	if _, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg}); err != nil {
		t.Fatalf("handler.SendMessage() error = %v, want nil", err)
	}

	got := map[string][]a2a.Event{}
	for i, config := range pn.PushedConfigs {
		got[config.ID] = append(got[config.ID], pn.PushedEvents[i])
	}
	want := map[string][]a2a.Event{"unset": {event}, "v11": {msgEvent, &withGeneration}}
	ignoreMsgTS := cmpopts.IgnoreFields(a2a.TaskMessageUpdateEvent{}, "Timestamp")
	if diff := cmp.Diff(want, got, ignoreMsgTS); diff != "" {
		t.Fatalf("pushed events wrong result (-want +got) diff = %s", diff)
	}
	if diff := cmp.Diff(want, pluginGot, ignoreMsgTS); diff != "" {
		t.Fatalf("plugin pushed events wrong result (-want +got) diff = %s", diff)
	}
}

func TestRequestHandler_GetTaskPushConfig(t *testing.T) {
	ctx := t.Context()
	taskID := a2a.TaskID("test-task")
	config1 := &a2a.PushConfig{ID: "config-1", URL: "https://example.com/push1"}
	ps := testutil.NewTestPushConfigStore().WithConfigs(t, taskID, config1)
	pn := testutil.NewTestPushSender(t)

	testCases := []struct {
		name    string
		req     *a2a.GetTaskPushConfigRequest
		want    *a2a.PushConfig
		options []RequestHandlerOption
		wantErr error
	}{
		{
			name: "success",
			req:  &a2a.GetTaskPushConfigRequest{TaskID: taskID, ID: config1.ID},
			want: &a2a.PushConfig{TaskID: taskID, ID: config1.ID, URL: config1.URL},
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
				withTestTask(t, taskID),
			},
		},
		{
			name:    "non-existent config",
			req:     &a2a.GetTaskPushConfigRequest{TaskID: taskID, ID: "non-existent"},
			wantErr: a2a.ErrTaskNotFound,
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
				withTestTask(t, taskID),
			},
		},
		{
			name:    "non-existent task",
			req:     &a2a.GetTaskPushConfigRequest{TaskID: "non-existent-task", ID: config1.ID},
			wantErr: a2a.ErrTaskNotFound,
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
			},
		},
		{
			name:    "nil config without error",
			req:     &a2a.GetTaskPushConfigRequest{TaskID: taskID, ID: config1.ID},
			wantErr: a2a.ErrTaskNotFound,
			options: []RequestHandlerOption{
				WithPushNotifications(testutil.NewTestPushConfigStore().SetGetOverride(nil, nil), pn),
				withTestTask(t, taskID),
			},
		},
		{
			name: "pushNotifications not supported",
			req:  &a2a.GetTaskPushConfigRequest{TaskID: taskID, ID: config1.ID},
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
				withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{PushNotifications: false}}),
			},
			wantErr: a2a.ErrPushNotificationNotSupported,
		},
		{
			name:    "without capability checks and pushNotifications not configured",
			req:     &a2a.GetTaskPushConfigRequest{TaskID: taskID, ID: config1.ID},
			wantErr: a2a.ErrPushNotificationNotSupported,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			handler := newTestHandler(tc.options...)
			got, err := handler.GetTaskPushConfig(ctx, tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("GetTaskPushConfig() error = %v, want %v", err, tc.wantErr)
				return
			}
			if tc.wantErr == nil {
				if diff := cmp.Diff(tc.want, got); diff != "" {
					t.Errorf("GetTaskPushConfig() mismatch (-want +got):\n%s", diff)
				}
			}
		})
	}
}

func TestRequestHandler_ListTaskPushConfigs(t *testing.T) {
	ctx := t.Context()
	taskID := a2a.TaskID("test-task")
	config1 := a2a.PushConfig{ID: "config-1", URL: "https://example.com/push1"}
	config2 := a2a.PushConfig{ID: "config-2", URL: "https://example.com/push2"}
	emptyTaskID := a2a.TaskID("empty-task")

	ps := testutil.NewTestPushConfigStore().WithConfigs(t, taskID, &config1, &config2)
	pn := testutil.NewTestPushSender(t)

	if _, err := ps.Save(ctx, emptyTaskID, &config1); err != nil {
		t.Fatalf("Setup: Save() for empty task failed: %v", err)
	}
	if err := ps.DeleteAll(ctx, emptyTaskID); err != nil {
		t.Fatalf("Setup: DeleteTaskPushConfig() for empty task failed: %v", err)
	}

	testCases := []struct {
		name    string
		req     *a2a.ListTaskPushConfigRequest
		want    *a2a.ListTaskPushConfigResponse
		options []RequestHandlerOption
		wantErr error
	}{
		{
			name: "list existing",
			req:  &a2a.ListTaskPushConfigRequest{TaskID: taskID},
			want: &a2a.ListTaskPushConfigResponse{Configs: []*a2a.PushConfig{
				{TaskID: taskID, ID: config1.ID, URL: config1.URL},
				{TaskID: taskID, ID: config2.ID, URL: config2.URL},
			}},
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
				withTestTask(t, taskID),
			},
		},
		{
			name: "list with empty task",
			req:  &a2a.ListTaskPushConfigRequest{TaskID: emptyTaskID},
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
				withTestTask(t, emptyTaskID),
			},
			want: &a2a.ListTaskPushConfigResponse{Configs: []*a2a.PushConfig{}},
		},
		{
			name: "list non-existent task",
			req:  &a2a.ListTaskPushConfigRequest{TaskID: "non-existent-task"},
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
			},
			wantErr: a2a.ErrTaskNotFound,
		},
		{
			name: "pushNotifications not supported",
			req:  &a2a.ListTaskPushConfigRequest{TaskID: taskID},
			want: &a2a.ListTaskPushConfigResponse{Configs: []*a2a.PushConfig{
				{TaskID: taskID, ID: config1.ID, URL: config1.URL},
				{TaskID: taskID, ID: config2.ID, URL: config2.URL},
			}},
			options: []RequestHandlerOption{
				WithPushNotifications(ps, pn),
				withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{PushNotifications: false}}),
			},
			wantErr: a2a.ErrPushNotificationNotSupported,
		},
		{
			name: "without capability checks and pushNotifications not configured",
			req:  &a2a.ListTaskPushConfigRequest{TaskID: taskID},
			want: &a2a.ListTaskPushConfigResponse{Configs: []*a2a.PushConfig{
				{TaskID: taskID, ID: config1.ID, URL: config1.URL},
				{TaskID: taskID, ID: config2.ID, URL: config2.URL},
			}},
			wantErr: a2a.ErrPushNotificationNotSupported,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			handler := newTestHandler(tc.options...)
			got, err := handler.ListTaskPushConfigs(ctx, tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ListTaskPushConfigs() error = %v, want %v", err, tc.wantErr)
				return
			}
			if tc.wantErr == nil {
				sort.Slice(got.Configs, func(i, j int) bool { return got.Configs[i].ID < got.Configs[j].ID })
				if diff := cmp.Diff(tc.want, got); diff != "" {
					t.Errorf("ListTaskPushConfigs() mismatch (-want +got):\n%s", diff)
				}
			}
		})
	}
}

func TestRequestHandler_DeleteTaskPushConfig(t *testing.T) {
	ctx := t.Context()
	taskID := a2a.TaskID("test-task")
	config1 := a2a.PushConfig{ID: "config-1", URL: "https://example.com/push1"}
	config2 := a2a.PushConfig{ID: "config-2", URL: "https://example.com/push2"}

	testCases := []struct {
		name            string
		req             *a2a.DeleteTaskPushConfigRequest
		wantRemain      []*a2a.PushConfig
		options         []RequestHandlerOption
		withPushConfigs bool
		wantErr         error
	}{
		{
			name:            "delete existing",
			req:             &a2a.DeleteTaskPushConfigRequest{TaskID: taskID, ID: config1.ID},
			wantRemain:      []*a2a.PushConfig{{TaskID: taskID, ID: config2.ID, URL: config2.URL}},
			withPushConfigs: true,
		},
		{
			name: "delete non-existent config",
			req:  &a2a.DeleteTaskPushConfigRequest{TaskID: taskID, ID: "non-existent"},
			wantRemain: []*a2a.PushConfig{
				{TaskID: taskID, ID: config1.ID, URL: config1.URL},
				{TaskID: taskID, ID: config2.ID, URL: config2.URL},
			},
			withPushConfigs: true,
		},
		{
			name:            "delete from non-existent task",
			req:             &a2a.DeleteTaskPushConfigRequest{TaskID: "non-existent-task", ID: config1.ID},
			withPushConfigs: true,
			wantErr:         a2a.ErrTaskNotFound,
		},
		{
			name: "pushNotifications not supported",
			req:  &a2a.DeleteTaskPushConfigRequest{TaskID: taskID, ID: config1.ID},
			wantRemain: []*a2a.PushConfig{
				{TaskID: taskID, ID: config1.ID, URL: config1.URL},
				{TaskID: taskID, ID: config2.ID, URL: config2.URL},
			},
			withPushConfigs: true,
			options: []RequestHandlerOption{
				withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{PushNotifications: false}}),
			},
			wantErr: a2a.ErrPushNotificationNotSupported,
		},
		{
			name: "without capability checks and pushNotifications not configured",
			req:  &a2a.DeleteTaskPushConfigRequest{TaskID: taskID, ID: config1.ID},
			wantRemain: []*a2a.PushConfig{
				{TaskID: taskID, ID: config1.ID, URL: config1.URL},
				{TaskID: taskID, ID: config2.ID, URL: config2.URL},
			},
			wantErr: a2a.ErrPushNotificationNotSupported,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ps := testutil.NewTestPushConfigStore().WithConfigs(t, taskID, &config1, &config2)
			pn := testutil.NewTestPushSender(t)
			if tc.withPushConfigs {
				tc.options = append(tc.options, WithPushNotifications(ps, pn))
			}
			handler := newTestHandler(append(tc.options, withTestTask(t, taskID))...)
			err := handler.DeleteTaskPushConfig(ctx, tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("DeleteTaskPushConfig() error = %v, want %v", err, tc.wantErr)
				return
			}
			if tc.wantErr == nil {
				got, err := handler.ListTaskPushConfigs(ctx, &a2a.ListTaskPushConfigRequest{TaskID: taskID})
				if err != nil {
					t.Errorf("ListTaskPushConfigs() for verification failed: %v", err)
					return
				}

				sort.Slice(got.Configs, func(i, j int) bool { return got.Configs[i].ID < got.Configs[j].ID })
				if diff := cmp.Diff(tc.wantRemain, got.Configs); diff != "" {
					t.Errorf("Remaining configs mismatch (-want +got):\n%s", diff)
				}
			}
		})
	}
}

func TestNewHandler_PushNotificationsEnforcement(t *testing.T) {
	t.Parallel()
	pushEnabled := &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{PushNotifications: true}}
	tests := []struct {
		name      string
		options   []RequestHandlerOption
		wantPanic bool
	}{
		{
			name:      "panics when push is advertised but not configured",
			options:   []RequestHandlerOption{withAgentCardEnforcer(t, pushEnabled)},
			wantPanic: true,
		},
		{
			name: "accepts push advertised and configured",
			options: []RequestHandlerOption{
				withAgentCardEnforcer(t, pushEnabled),
				WithPushNotifications(testutil.NewTestPushConfigStore(), testutil.NewTestPushSender(t)),
			},
		},
		{
			name:    "accepts push neither advertised nor configured",
			options: []RequestHandlerOption{withAgentCardEnforcer(t, &a2a.AgentCard{})},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if gotPanic := recover() != nil; gotPanic != tt.wantPanic {
					t.Fatalf("NewHandler() panicked = %v, want %v", gotPanic, tt.wantPanic)
				}
			}()
			NewHandler(&mockAgentExecutor{}, tt.options...)
		})
	}
}

func TestRequestHandler_RequiredExtensions(t *testing.T) {
	ctx := t.Context()
	store := testutil.NewTestTaskStore()
	agentEvents := []a2a.Event{newAgentMessage("hello")}
	executor := newEventReplayAgent(agentEvents, nil)
	extensionURI := "example-ext"
	extensions := []a2a.AgentExtension{{URI: extensionURI, Required: true}}

	tests := []struct {
		name           string
		clientSupports []string
		wantErr        error
	}{
		{
			name:           "fails when required extension is missing",
			clientSupports: []string{"other-ext"},
			wantErr:        a2a.ErrExtensionSupportRequired,
		},
		{
			name:           "succeeds when required extension is declared",
			clientSupports: []string{extensionURI},
		},
		{
			name:           "succeeds when required extension is in a comma-separated list",
			clientSupports: []string{"other-ext, " + extensionURI},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := NewHandler(
				executor,
				WithTaskStore(store),
				withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Extensions: extensions}}),
			)

			params := NewServiceParams(map[string][]string{
				a2a.SvcParamExtensions: tt.clientSupports,
			})
			newCtx, _ := NewCallContext(ctx, params)

			_, err := handler.SendMessage(newCtx, &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("ping")),
			})

			if !errors.Is(err, tt.wantErr) {
				t.Errorf("SendMessage() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestRequestHandler_SendMessage_StoredTaskNotModifiedDuringExecution(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
	var storedTaskBefore, storedTask *a2a.Task
	executor := &mockAgentExecutor{
		ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				before, err := utils.DeepCopy(execCtx.StoredTask)
				if err != nil {
					yield(nil, err)
					return
				}
				storedTaskBefore, storedTask = before, execCtx.StoredTask
				events := []a2a.Event{
					a2a.NewArtifactEvent(execCtx, a2a.NewTextPart("foo")),
					a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, newAgentMessage("working")),
					a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil),
				}
				for _, event := range events {
					if !yield(event, nil) {
						return
					}
				}
			}
		},
	}
	handler := NewHandler(executor, WithTaskStore(testutil.NewTestTaskStore().WithTasks(t, taskSeed)))

	msg := a2a.NewMessageForTask(a2a.MessageRoleUser, taskSeed, a2a.NewTextPart("work"))
	if _, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg}); err != nil {
		t.Fatalf("handler.SendMessage() error = %v, want nil", err)
	}

	if diff := cmp.Diff(storedTaskBefore, storedTask); diff != "" {
		t.Fatalf("ExecutorContext.StoredTask modified during execution (-want +got) diff = %s", diff)
	}
}

func TestRequestHandler_SendMessage_WithMaterializer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	artifactID := a2a.NewArtifactID()
	executor := &mockAgentExecutor{
		ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			appendEvent := newArtifactEvent(execCtx, artifactID, a2a.NewTextPart(", world!"))
			appendEvent.Append = true
			return newEventReplayAgent([]a2a.Event{
				newTaskWithStatus(execCtx, a2a.TaskStateWorking, "working"),
				newArtifactEvent(execCtx, artifactID, a2a.NewTextPart("Hello")),
				appendEvent,
				newTaskStatusUpdate(execCtx, a2a.TaskStateCompleted, "done"),
			}, nil).Execute(ctx, execCtx)
		},
	}
	trackArtifactIDs := func(task *a2a.Task, event a2a.Event) (*a2a.Task, error) {
		switch v := event.(type) {
		case *a2a.Task:
			return &a2a.Task{ID: v.ID, ContextID: v.ContextID}, nil
		case *a2a.TaskArtifactUpdateEvent:
			for _, a := range task.Artifacts {
				if a.ID == v.Artifact.ID {
					return task, nil
				}
			}
			task.Artifacts = append(task.Artifacts, &a2a.Artifact{ID: v.Artifact.ID})
		}
		return task, nil
	}
	store := &eventSourcedTaskStore{InMemory: taskstore.NewInMemory(nil)}
	materializer := taskstore.NewPartialUpdateMaterializer(trackArtifactIDs)
	handler := NewHandler(executor, WithTaskStore(store), WithUpdateMaterializer(materializer))

	result, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("work"))})
	if err != nil {
		t.Fatalf("handler.SendMessage() error = %v, want nil", err)
	}

	task, ok := result.(*a2a.Task)
	if !ok {
		t.Fatalf("handler.SendMessage() = %v, want a2a.Task", result)
	}
	wantArtifacts := []*a2a.Artifact{{ID: artifactID, Parts: a2a.ContentParts{a2a.NewTextPart("Hello"), a2a.NewTextPart(", world!")}}}
	if diff := cmp.Diff(wantArtifacts, task.Artifacts); diff != "" {
		t.Fatalf("handler.SendMessage() wrong result (-want +got) diff = %s", diff)
	}
	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("handler.SendMessage() state = %q, want %q", task.Status.State, a2a.TaskStateCompleted)
	}
	wantUpdates := [][]*a2a.Artifact{
		{{ID: artifactID}},
		{{ID: artifactID}},
		{{ID: artifactID}},
	}
	if diff := cmp.Diff(wantUpdates, store.updateArtifacts); diff != "" {
		t.Fatalf("store.Update() wrong artifacts (-want +got) diff = %s", diff)
	}
}

func TestRequestHandler_SendMessage_StoredTaskIncludesMessage(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name string
		opts []RequestHandlerOption
	}{
		{name: "default materializer"},
		{name: "partial materializer", opts: []RequestHandlerOption{WithUpdateMaterializer(taskstore.NewNoOpUpdateMaterializer())}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			prevMsg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))
			taskSeed := &a2a.Task{
				ID:        a2a.NewTaskID(),
				ContextID: a2a.NewContextID(),
				Status:    a2a.TaskStatus{State: a2a.TaskStateInputRequired},
				History:   []*a2a.Message{prevMsg},
				Artifacts: []*a2a.Artifact{{ID: a2a.NewArtifactID(), Parts: a2a.ContentParts{a2a.NewTextPart("foo")}}},
				Metadata:  map[string]any{"key": "value"},
			}
			var gotStoredTask *a2a.Task
			executor := &mockAgentExecutor{
				ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
					gotStoredTask = execCtx.StoredTask
					return newEventReplayAgent([]a2a.Event{
						a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil),
					}, nil).Execute(ctx, execCtx)
				},
			}
			store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
			handler := NewHandler(executor, append(tc.opts, WithTaskStore(store))...)

			msg := a2a.NewMessageForTask(a2a.MessageRoleUser, taskSeed, a2a.NewTextPart("work"))
			if _, err := handler.SendMessage(t.Context(), &a2a.SendMessageRequest{Message: msg}); err != nil {
				t.Fatalf("handler.SendMessage() error = %v, want nil", err)
			}

			wantStoredTask := *taskSeed
			wantStoredTask.History = []*a2a.Message{prevMsg, msg}
			wantStoredTask.Generation = 1
			wantStoredTask.Timeline = []*a2a.TimelineEntry{{Message: msg, Generation: 1}}
			ignoreTime := []cmp.Option{cmpopts.IgnoreFields(a2a.Task{}, "UpdatedAt"), cmpopts.IgnoreFields(a2a.TimelineEntry{}, "Timestamp")}
			if diff := cmp.Diff(&wantStoredTask, gotStoredTask, ignoreTime...); diff != "" {
				t.Fatalf("ExecutorContext.StoredTask wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestRequestHandler_SendMessage_NoOpMaterializerKeepsGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	taskSeed := &a2a.Task{
		ID:         a2a.NewTaskID(),
		ContextID:  a2a.NewContextID(),
		Status:     a2a.TaskStatus{State: a2a.TaskStateInputRequired},
		Generation: 3,
	}
	executor := newEventReplayAgent([]a2a.Event{a2a.NewStatusUpdateEvent(taskSeed, a2a.TaskStateCompleted, nil)}, nil)
	store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
	handler := NewHandler(executor, WithTaskStore(store), WithUpdateMaterializer(taskstore.NewNoOpUpdateMaterializer()))

	msg := a2a.NewMessageForTask(a2a.MessageRoleUser, taskSeed, a2a.NewTextPart("work"))
	if _, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg}); err != nil {
		t.Fatalf("handler.SendMessage() error = %v, want nil", err)
	}

	if got := store.MustGet(t, taskSeed.ID).Task.Generation; got != 5 {
		t.Fatalf("store.Get() Generation = %d, want 5", got)
	}
}

func TestRequestHandler_SendMessage_NewTaskTimeline(t *testing.T) {
	t.Parallel()
	executor := &mockAgentExecutor{
		ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return newEventReplayAgent([]a2a.Event{a2a.NewSubmittedTask(execCtx, execCtx.Message)}, nil).Execute(ctx, execCtx)
		},
	}
	handler := NewHandler(executor)
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("work"))
	ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))

	result, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg, Config: &a2a.SendMessageConfig{ReturnImmediately: true}})
	if err != nil {
		t.Fatalf("handler.SendMessage() error = %v, want nil", err)
	}

	want := []*a2a.TimelineEntry{{Message: msg, Generation: 1}}
	if diff := cmp.Diff(want, result.(*a2a.Task).Timeline, cmpopts.IgnoreFields(a2a.TimelineEntry{}, "Timestamp")); diff != "" {
		t.Fatalf("handler.SendMessage() wrong Timeline (-want +got) diff = %s", diff)
	}
}

func TestRequestHandler_SendStreamingMessage_EventGenerations(t *testing.T) {
	t.Parallel()
	for _, clusterMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("cluster=%v", clusterMode), func(t *testing.T) {
			t.Parallel()
			taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
			executor := newEventReplayAgent([]a2a.Event{
				newTaskStatusUpdate(taskSeed, a2a.TaskStateWorking, "Working..."),
				a2a.NewArtifactEvent(taskSeed, a2a.NewTextPart("result")),
				newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
			}, nil)
			store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
			opts := []RequestHandlerOption{WithTaskStore(store)}
			if clusterMode {
				opts = []RequestHandlerOption{WithClusterMode(ClusterConfig{
					QueueManager: newCleanableQueueManager(t),
					WorkQueue:    testutil.NewInMemoryWorkQueue(),
					TaskStore:    store,
				})}
			}
			handler := NewHandler(executor, opts...)
			ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))

			var got []a2a.TaskGeneration
			msg := newUserMessage(taskSeed, "Work")
			for event, err := range handler.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: msg}) {
				if err != nil {
					t.Fatalf("handler.SendStreamingMessage() error = %v, want nil", err)
				}
				switch v := event.(type) {
				case *a2a.Task:
					got = append(got, v.Generation)
				case *a2a.TaskStatusUpdateEvent:
					got = append(got, v.Generation)
				case *a2a.TaskArtifactUpdateEvent:
					got = append(got, v.Generation)
				}
			}

			if diff := cmp.Diff([]a2a.TaskGeneration{1, 2, 3, 4}, got); diff != "" {
				t.Fatalf("handler.SendStreamingMessage() wrong event generations (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestRequestHandler_SendStreamingMessage_RetriedMessageNotAppended(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name   string
		record func(task *a2a.Task, msg *a2a.Message)
	}{
		{name: "in history", record: func(task *a2a.Task, msg *a2a.Message) { task.History = []*a2a.Message{msg} }},
		{name: "in timeline", record: func(task *a2a.Task, msg *a2a.Message) { task.Timeline = []*a2a.TimelineEntry{{Message: msg}} }},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
			msg := newUserMessage(taskSeed, "Work")
			tc.record(taskSeed, msg)
			completed := newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!")
			store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
			handler := NewHandler(newEventReplayAgent([]a2a.Event{completed}, nil), WithTaskStore(store))
			ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))

			events, err := collectEvents(handler.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: msg}))
			if err != nil {
				t.Fatalf("handler.SendStreamingMessage() error = %v, want nil", err)
			}

			wantEvent := *completed
			wantEvent.Generation, wantEvent.Timestamp = 1, &a2a.Timestamp{Time: *completed.Status.Timestamp}
			if diff := cmp.Diff([]a2a.Event{taskSeed, &wantEvent}, events); diff != "" {
				t.Fatalf("handler.SendStreamingMessage() wrong events (-want +got) diff = %s", diff)
			}
		})
	}
}

type eventSourcedTaskStore struct {
	*taskstore.InMemory
	updateArtifacts [][]*a2a.Artifact
}

func (s *eventSourcedTaskStore) Update(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
	artifacts, err := utils.DeepCopy(&req.Task.Artifacts)
	if err != nil {
		return taskstore.TaskVersionMissing, err
	}
	s.updateArtifacts = append(s.updateArtifacts, *artifacts)

	stored, err := s.InMemory.Get(ctx, req.Task.ID)
	if err != nil {
		return taskstore.TaskVersionMissing, err
	}
	task, err := a2aevent.ApplyUpdate(stored.Task, req.Event)
	if err != nil {
		return taskstore.TaskVersionMissing, err
	}
	return s.InMemory.Update(ctx, &taskstore.UpdateRequest{Task: task, Event: req.Event, PrevVersion: req.PrevVersion})
}

func (s *eventSourcedTaskStore) UpdateBatch(ctx context.Context, updates []*taskstore.UpdateRequest) ([]taskstore.TaskVersion, error) {
	if len(updates) == 0 {
		return nil, nil
	}
	stored, err := s.InMemory.Get(ctx, updates[0].Task.ID)
	if err != nil {
		return nil, err
	}
	cur := stored.Task
	applied := make([]*taskstore.UpdateRequest, len(updates))
	for i, req := range updates {
		artifacts, err := utils.DeepCopy(&req.Task.Artifacts)
		if err != nil {
			return nil, err
		}
		s.updateArtifacts = append(s.updateArtifacts, *artifacts)
		cur, err = a2aevent.ApplyUpdate(cur, req.Event)
		if err != nil {
			return nil, err
		}
		applied[i] = &taskstore.UpdateRequest{Task: cur, Event: req.Event, PrevVersion: req.PrevVersion}
	}
	return s.InMemory.UpdateBatch(ctx, applied)
}

type interceptExecCtxFn func(context.Context, *ExecutorContext) (context.Context, error)

func (fn interceptExecCtxFn) Intercept(ctx context.Context, execCtx *ExecutorContext) (context.Context, error) {
	return fn(ctx, execCtx)
}

// mockAgentExecutor is a mock of AgentExecutor.
type mockAgentExecutor struct {
	executeCalled       bool
	capturedContext     context.Context
	capturedExecContext *ExecutorContext

	ExecuteFunc func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error]
	CancelFunc  func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error]
	CleanupFn   func(ctx context.Context, result a2a.SendMessageResult, err error)
}

var _ AgentExecutor = (*mockAgentExecutor)(nil)

func (m *mockAgentExecutor) Execute(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
	m.executeCalled = true
	m.capturedContext = ctx
	m.capturedExecContext = execCtx
	if m.ExecuteFunc != nil {
		return m.ExecuteFunc(ctx, execCtx)
	}
	return func(yield func(a2a.Event, error) bool) {}
}

func (m *mockAgentExecutor) Cancel(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
	if m.CancelFunc != nil {
		return m.CancelFunc(ctx, execCtx)
	}
	return func(yield func(a2a.Event, error) bool) {
		yield(nil, errors.New("Cancel() not implemented"))
	}
}

func (m *mockAgentExecutor) Cleanup(ctx context.Context, execCtx *ExecutorContext, result a2a.SendMessageResult, err error) {
	if m.CleanupFn != nil {
		m.CleanupFn(ctx, result, err)
	}
}

func newEventReplayAgent(toSend []a2a.Event, err error) *mockAgentExecutor {
	return &mockAgentExecutor{
		ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				for _, event := range toSend {
					if !yield(event, nil) {
						return
					}
				}
				if err != nil {
					yield(nil, err)
				}
			}
		},
	}
}

func newTestHandler(opts ...RequestHandlerOption) RequestHandler {
	mockExec := newEventReplayAgent([]a2a.Event{}, nil)
	return NewHandler(mockExec, opts...)
}

func newAgentMessage(text string) *a2a.Message {
	m := a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart(text))
	m.ID = "agent-" + text
	return m
}

func newAgentReply(contextID, text string) *a2a.Message {
	m := newAgentMessage(text)
	m.ContextID = contextID
	return m
}

func newUserMessage(task *a2a.Task, text string) *a2a.Message {
	m := a2a.NewMessageForTask(a2a.MessageRoleUser, task, a2a.NewTextPart(text))
	m.ID = "user-" + text
	return m
}

func newTaskStatusUpdate(task a2a.TaskInfoProvider, state a2a.TaskState, msg string) *a2a.TaskStatusUpdateEvent {
	ue := a2a.NewStatusUpdateEvent(task, state, newAgentMessage(msg))
	ue.Status.Timestamp = &fixedTime
	return ue
}

func newFinalTaskStatusUpdate(task a2a.TaskInfoProvider, state a2a.TaskState, msg string) *a2a.TaskStatusUpdateEvent {
	return newTaskStatusUpdate(task, state, msg)
}

func newTaskWithStatus(task a2a.TaskInfoProvider, state a2a.TaskState, msg string) *a2a.Task {
	info := task.TaskInfo()
	status := a2a.TaskStatus{State: state, Message: newAgentMessage(msg)}
	status.Timestamp = &fixedTime
	return &a2a.Task{ID: info.TaskID, ContextID: info.ContextID, Status: status}
}

func newArtifactEvent(task a2a.TaskInfoProvider, aid a2a.ArtifactID, parts ...*a2a.Part) *a2a.TaskArtifactUpdateEvent {
	ev := a2a.NewArtifactEvent(task, parts...)
	ev.Artifact.ID = aid
	return ev
}

func collectEvents(seq iter.Seq2[a2a.Event, error]) ([]a2a.Event, error) {
	var events []a2a.Event
	for event, err := range seq {
		if err != nil {
			return events, err
		}
		events = append(events, event)
	}
	return events, nil
}

type cleanerAgentExecutor struct {
	mockAgentExecutor
	CleanupFunc func(ctx context.Context, execCtx *ExecutorContext, result a2a.SendMessageResult, err error)
}

func (m *cleanerAgentExecutor) Cleanup(ctx context.Context, execCtx *ExecutorContext, result a2a.SendMessageResult, err error) {
	if m.CleanupFunc != nil {
		m.CleanupFunc(ctx, execCtx, result, err)
	}
}

// TestLoadExecutionContext_EmptyTaskIDWithRetry verifies that a message
// without a TaskID is accepted by loadExecutionContext when task retry is
// enabled and the task exists in the store. Regression test for #350.
func TestLoadExecutionContext_EmptyTaskIDWithRetry(t *testing.T) {
	t.Parallel()

	store := taskstore.NewInMemory(nil)
	task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	if _, err := store.Create(t.Context(), task); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	f := &factory{
		taskStore:          store,
		taskRetrySupported: true,
		materializer:       defaultMaterializer,
	}

	// Message without TaskID, but task exists in store (retry scenario).
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("retry"))
	params := &a2a.SendMessageRequest{Message: msg}

	execCtx, err := f.loadExecutionContext(t.Context(), task.ID, params)
	if err != nil {
		t.Fatalf("loadExecutionContext() error = %v", err)
	}
	if execCtx == nil {
		t.Fatal("loadExecutionContext() returned nil")
	}
}

func TestCreateExecutor_HistoryUpdateConcurrentModification(t *testing.T) {
	t.Parallel()
	task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
	store := testutil.NewTestTaskStore().WithTasks(t, task)
	store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		return taskstore.TaskVersionMissing, taskstore.ErrConcurrentModification
	}
	f := &factory{taskStore: store, materializer: defaultMaterializer}

	msg := a2a.NewMessageForTask(a2a.MessageRoleUser, task, a2a.NewTextPart("work"))
	_, _, _, err := f.CreateExecutor(t.Context(), task.ID, &a2a.SendMessageRequest{Message: msg}, nil)
	if !errors.Is(err, taskstore.ErrConcurrentModification) {
		t.Fatalf("CreateExecutor() error = %v, want %v", err, taskstore.ErrConcurrentModification)
	}
}

// withTestTask returns a RequestHandlerOption that pre-populates the task store
// with a bare task so that push config authorization passes.
func withTestTask(t *testing.T, taskID a2a.TaskID) RequestHandlerOption {
	t.Helper()
	ts := testutil.NewTestTaskStoreWithConfig(&taskstore.InMemoryStoreConfig{
		Authenticator: testAuthenticator(),
	}).WithTasks(t, &a2a.Task{ID: taskID, ContextID: "test-context"})
	return WithTaskStore(ts)
}

func TestRequestHandler_SubscribeToTask_TerminalTask(t *testing.T) {
	completed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}
	ts := testutil.NewTestTaskStore().WithTasks(t, completed)
	handler := NewHandler(&mockAgentExecutor{}, WithTaskStore(ts), withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: true}}))

	for _, version := range []string{"0.3", "1.1"} {
		ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {version}}))
		result, err := collectEvents(handler.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: completed.ID}))

		if result != nil || !errors.Is(err, a2a.ErrUnsupportedOperation) {
			t.Fatalf("SubscribeToTask() version %s = (%v, %v), want error %v", version, result, err, a2a.ErrUnsupportedOperation)
		}
	}
}

func TestRequestHandler_SubscribeToTask_InputRequiredTaskYieldsSnapshot(t *testing.T) {
	ctx := t.Context()
	parked := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
	ts := testutil.NewTestTaskStore().WithTasks(t, parked)
	handler := NewHandler(&mockAgentExecutor{}, WithTaskStore(ts), withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{Streaming: true}}))

	gotEvents, err := collectEvents(handler.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: parked.ID}))
	if err != nil {
		t.Fatalf("SubscribeToTask() unexpected error: %v", err)
	}

	wantEvents := []a2a.Event{parked}
	if diff := cmp.Diff(wantEvents, gotEvents); diff != "" {
		t.Fatalf("SubscribeToTask() events mismatch (-want +got):\n%s", diff)
	}
}

func TestRequestHandler_SendMessage_WithInputModeChecks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		card    *a2a.AgentCard
		request *a2a.SendMessageRequest
		wantErr error
	}{
		{
			name: "accepts default input mode",
			card: &a2a.AgentCard{DefaultInputModes: []string{"image/jpeg", "text/plain"}},
			request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewFileURLPart(a2a.URL("http://example.com/image.jpg"), "image/jpeg")),
			},
		},
		{
			name: "ignores parameters and case in media type",
			card: &a2a.AgentCard{DefaultInputModes: []string{"image/jpeg", "text/plain"}},
			request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewFileURLPart(a2a.URL("http://example.com/text.txt"), "Text/Plain; charset=utf-8")),
			},
		},
		{
			name: "ignores parameters and case in card input modes",
			card: &a2a.AgentCard{DefaultInputModes: []string{"image/jpeg", "TEXT/PLAIN; charset=UTF-8"}},
			request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewFileURLPart(a2a.URL("http://example.com/text.txt"), "text/plain")),
			},
		},
		{
			name: "rejects media type not in default input modes",
			card: &a2a.AgentCard{DefaultInputModes: []string{"image/jpeg", "text/plain"}},
			request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewFileURLPart(a2a.URL("http://example.com/unsupported.unsupported"), "unsupported/unsupported")),
			},
			wantErr: a2a.ErrUnsupportedContentType,
		},
		{
			name: "accepts skill input modes",
			card: &a2a.AgentCard{
				Skills:            []a2a.AgentSkill{{Name: "test-skill", InputModes: []string{"application/custom"}}},
				DefaultInputModes: []string{"image/jpeg", "text/plain"},
			},
			request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewFileURLPart(a2a.URL("http://example.com/custom.custom"), "application/custom")),
			},
		},
		{
			name: "rejects default input mode when every skill declares input modes",
			card: &a2a.AgentCard{
				Skills:            []a2a.AgentSkill{{Name: "test-skill", InputModes: []string{"application/custom"}}},
				DefaultInputModes: []string{"image/jpeg", "text/plain"},
			},
			request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewFileURLPart(a2a.URL("http://example.com/image.jpg"), "image/jpeg")),
			},
			wantErr: a2a.ErrUnsupportedContentType,
		},
		{
			name: "accepts default input modes when a skill declares none",
			card: &a2a.AgentCard{
				Skills: []a2a.AgentSkill{
					{Name: "test-skill"},
					{Name: "test-skill-2", InputModes: []string{"application/custom"}},
					{Name: "test-skill-3", InputModes: []string{"image/png"}},
				},
				DefaultInputModes: []string{"image/jpeg", "text/plain"},
			},
			request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewFileURLPart(a2a.URL("http://example.com/image.jpg"), "image/jpeg")),
			},
		},
		{
			name: "infers text/plain for text part without media type",
			card: &a2a.AgentCard{DefaultInputModes: []string{"text/plain"}},
			request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hello")),
			},
		},
		{
			name: "infers application/json for data part without media type",
			card: &a2a.AgentCard{DefaultInputModes: []string{"text/plain"}},
			request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewDataPart([]byte("hello"))),
			},
			wantErr: a2a.ErrUnsupportedContentType,
		},
		{
			name: "infers application/octet-stream for raw part without media type",
			card: &a2a.AgentCard{DefaultInputModes: []string{"text/plain"}},
			request: &a2a.SendMessageRequest{
				Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewRawPart([]byte("hello"))),
			},
			wantErr: a2a.ErrUnsupportedContentType,
		},
		{
			name:    "rejects nil message",
			card:    &a2a.AgentCard{DefaultInputModes: []string{"text/plain"}},
			request: &a2a.SendMessageRequest{Message: nil},
			wantErr: a2a.ErrInvalidParams,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			ts := testutil.NewTestTaskStore()
			executor := newEventReplayAgent([]a2a.Event{a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Hello!"))}, nil)
			handler := NewHandler(executor, WithTaskStore(ts), withAgentCardEnforcer(t, tt.card))

			_, err := handler.SendMessage(ctx, tt.request)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("SendMessage() error = %v, want %v", err, tt.wantErr)
			}
		})
	}

	for _, tt := range tests {
		t.Run(tt.name+" (streaming)", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			ts := testutil.NewTestTaskStore()
			card := *tt.card
			card.Capabilities.Streaming = true
			executor := newEventReplayAgent([]a2a.Event{a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Hello!"))}, nil)
			handler := NewHandler(executor, WithTaskStore(ts), withAgentCardEnforcer(t, &card))

			_, err := collectEvents(handler.SendStreamingMessage(ctx, tt.request))
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("SendStreamingMessage() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestRequestHandler_SendMessage_PushConfigEnforcement(t *testing.T) {
	t.Parallel()

	pushConfig := &a2a.PushConfig{URL: "https://example.com/push"}

	tests := []struct {
		name      string
		push      bool
		config    *a2a.SendMessageConfig
		wantErr   error
		wantSaved int
	}{
		{
			name:    "rejects push config when card disables push",
			config:  &a2a.SendMessageConfig{PushConfig: pushConfig},
			wantErr: a2a.ErrPushNotificationNotSupported,
		},
		{
			name:      "accepts push config when card enables push",
			push:      true,
			config:    &a2a.SendMessageConfig{PushConfig: pushConfig},
			wantSaved: 1,
		},
		{
			name: "accepts nil config when card disables push",
		},
		{
			name:   "accepts config without push config when card disables push",
			config: &a2a.SendMessageConfig{HistoryLength: new(3)},
		},
	}
	for _, streaming := range []bool{false, true} {
		for _, tt := range tests {
			name := tt.name
			if streaming {
				name += " (streaming)"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()

				taskSeed := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
				store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
				executor := newEventReplayAgent([]a2a.Event{
					newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done!"),
				}, nil)
				ps := testutil.NewTestPushConfigStore()
				pn := testutil.NewTestPushSender(t).SetSendPushError(nil)
				card := &a2a.AgentCard{
					Capabilities: a2a.AgentCapabilities{
						PushNotifications: tt.push,
						Streaming:         streaming,
					},
				}
				handler := NewHandler(executor,
					WithTaskStore(store),
					WithPushNotifications(ps, pn),
					withAgentCardEnforcer(t, card),
				)
				req := &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "Hi"), Config: tt.config}

				var err error
				if streaming {
					_, err = collectEvents(handler.SendStreamingMessage(ctx, req))
				} else {
					_, err = handler.SendMessage(ctx, req)
				}

				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("SendMessage() error = %v, want %v", err, tt.wantErr)
				}
				if tt.wantErr != nil && executor.executeCalled {
					t.Fatal("SendMessage() executor called, want rejected before execution")
				}
				saved, err := ps.List(ctx, taskSeed.ID)
				if err != nil {
					t.Fatalf("PushConfigStore.List() err = %v", err)
				}
				if len(saved) != tt.wantSaved {
					t.Fatalf("PushConfigStore.List() = %v, want %d configs", saved, tt.wantSaved)
				}
			})
		}
	}
}

func TestRequestHandler_SendMessage_ReplyIDs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		contextID     string
		reply         func(execCtx *ExecutorContext) *a2a.Message
		wantContextID string
	}{
		{
			name: "missing context ID is set",
			reply: func(*ExecutorContext) *a2a.Message {
				return a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("hi"))
			},
		},
		{
			name:      "client context ID is kept",
			contextID: "ctx-1",
			reply: func(*ExecutorContext) *a2a.Message {
				return a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("hi"))
			},
			wantContextID: "ctx-1",
		},
		{
			name: "task ID is cleared",
			reply: func(execCtx *ExecutorContext) *a2a.Message {
				return a2a.NewMessageForTask(a2a.MessageRoleAgent, execCtx, a2a.NewTextPart("hi"))
			},
		},
		{
			name: "agent context ID is kept",
			reply: func(*ExecutorContext) *a2a.Message {
				return a2a.NewMessageForTask(a2a.MessageRoleAgent, a2a.TaskInfo{ContextID: "agent-ctx"}, a2a.NewTextPart("hi"))
			},
			wantContextID: "agent-ctx",
		},
		{
			name:      "agent context ID different from client context ID is kept",
			contextID: "ctx-1",
			reply: func(*ExecutorContext) *a2a.Message {
				return a2a.NewMessageForTask(a2a.MessageRoleAgent, a2a.TaskInfo{ContextID: "agent-ctx"}, a2a.NewTextPart("hi"))
			},
			wantContextID: "agent-ctx",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			executor := &mockAgentExecutor{
				ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) { yield(tt.reply(execCtx), nil) }
				},
			}
			req := &a2a.SendMessageRequest{Message: a2a.NewMessageForTask(a2a.MessageRoleUser, a2a.TaskInfo{ContextID: tt.contextID}, a2a.NewTextPart("hello"))}

			result, err := NewHandler(executor).SendMessage(t.Context(), req)
			if err != nil {
				t.Fatalf("handler.SendMessage() error = %v, want nil", err)
			}
			msg, ok := result.(*a2a.Message)
			if !ok {
				t.Fatalf("handler.SendMessage() = %T, want *a2a.Message", result)
			}
			wantContextID := tt.wantContextID
			if wantContextID == "" {
				wantContextID = executor.capturedExecContext.ContextID
			}
			if msg.ContextID != wantContextID || msg.TaskID != "" {
				t.Fatalf("handler.SendMessage() IDs = (%q, %q), want (%q, \"\")", msg.ContextID, msg.TaskID, wantContextID)
			}
		})
	}
}

func withAgentCardEnforcer(t *testing.T, card *a2a.AgentCard) RequestHandlerOption {
	t.Helper()
	enforcer, err := NewAgentCardEnforcer(card)
	if err != nil {
		t.Fatalf("NewAgentCardEnforcer() error = %v, wantErr nil", err)
	}
	return WithCallInterceptors(enforcer)
}

func TestRequestHandler_IfGenerationMatch(t *testing.T) {
	t.Parallel()

	newTaskAtGen := func(gen a2a.TaskGeneration) *a2a.Task {
		return &a2a.Task{
			ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(),
			Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}, Generation: gen,
		}
	}
	assertMismatch := func(t *testing.T, err error, tid a2a.TaskID, want, got a2a.TaskGeneration) {
		t.Helper()
		if !errors.Is(err, a2a.ErrTaskGenerationMismatch) {
			t.Fatalf("SendMessage() error = %v, want %v", err, a2a.ErrTaskGenerationMismatch)
		}
		var a2aErr *a2a.Error
		if !errors.As(err, &a2aErr) {
			t.Fatalf("SendMessage() error = %T, want *a2a.Error", err)
		}
		wantMeta := map[string]string{
			"taskId": string(tid), "expectedGeneration": fmt.Sprint(want), "currentGeneration": fmt.Sprint(got),
		}
		if diff := cmp.Diff(wantMeta, a2aErr.ErrorInfo().Value["metadata"]); diff != "" {
			t.Fatalf("ErrorInfo metadata wrong result (-want +got) diff = %s", diff)
		}
	}

	t.Run("basic cases", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name       string
			newTask    bool
			taskGen    a2a.TaskGeneration
			ifGenMatch *a2a.TaskGeneration
			wantErr    error
		}{
			{name: "new task ignores ifGenerationMatch", newTask: true, ifGenMatch: new(a2a.TaskGeneration(5))},
			{name: "matching generation succeeds", taskGen: 3, ifGenMatch: new(a2a.TaskGeneration(3))},
			{name: "mismatched generation rejected", taskGen: 5, ifGenMatch: new(a2a.TaskGeneration(3)), wantErr: a2a.ErrTaskGenerationMismatch},
			{name: "nil ifGenerationMatch succeeds", taskGen: 5},
		}

		for _, cluster := range []bool{false, true} {
			for _, streaming := range []bool{false, true} {
				for _, tc := range tests {
					t.Run(fmt.Sprintf("%s/cluster=%t/stream=%t", tc.name, cluster, streaming), func(t *testing.T) {
						t.Parallel()
						ctx := t.Context()

						taskSeed := newTaskAtGen(tc.taskGen)
						store := testutil.NewTestTaskStore()
						if !tc.newTask {
							store = store.WithTasks(t, taskSeed)
						}

						var execCalled atomic.Bool
						executor := AgentExecutorFunc(func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
							execCalled.Store(true)
							return func(yield func(a2a.Event, error) bool) {
								if execCtx.StoredTask == nil && !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
									return
								}
								yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
							}
						})

						opt := WithTaskStore(store)
						if cluster {
							opt = WithClusterMode(ClusterConfig{
								TaskStore: store, QueueManager: newCleanableQueueManager(t), WorkQueue: workqueue.NewInMemory(nil),
							})
						}
						handler := NewHandler(executor, opt)

						msg := newUserMessage(taskSeed, "follow-up")
						if tc.newTask {
							msg = a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))
						}
						req := &a2a.SendMessageRequest{Message: msg, Config: &a2a.SendMessageConfig{IfGenerationMatch: tc.ifGenMatch}}

						var err error
						var events []a2a.Event
						if streaming {
							events, err = collectEvents(handler.SendStreamingMessage(ctx, req))
						} else {
							_, err = handler.SendMessage(ctx, req)
						}

						if tc.wantErr != nil {
							assertMismatch(t, err, taskSeed.ID, *tc.ifGenMatch, tc.taskGen)
							if execCalled.Load() || len(events) != 0 {
								t.Fatalf("mismatch ran agent=%t or yielded %d events", execCalled.Load(), len(events))
							}
							if stored, getErr := store.Get(ctx, taskSeed.ID); getErr != nil || stored.Task.Status.State != a2a.TaskStateInputRequired || stored.Task.Generation != tc.taskGen {
								t.Fatalf("stored task modified on mismatch: %v, err=%v", stored, getErr)
							}
							return
						}
						if err != nil || !execCalled.Load() {
							t.Fatalf("SendMessage() error = %v, execCalled = %t", err, execCalled.Load())
						}
					})
				}
			}
		}
	})

	t.Run("retry dedup skips generation check", func(t *testing.T) {
		t.Parallel()
		taskSeed := newTaskAtGen(4)
		msg := newUserMessage(taskSeed, "retry-me")
		taskSeed.Timeline = []*a2a.TimelineEntry{{Message: msg, Generation: 4}}

		store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
		executor := newEventReplayAgent([]a2a.Event{newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done")}, nil)
		handler := NewHandler(executor, WithTaskStore(store))

		res, err := handler.SendMessage(t.Context(), &a2a.SendMessageRequest{
			Message: msg, Config: &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(3))},
		})
		if err != nil {
			t.Fatalf("SendMessage() error = %v, want nil", err)
		}
		if task, ok := res.(*a2a.Task); !ok || task.Status.State != a2a.TaskStateCompleted {
			t.Fatalf("SendMessage() = %v, want completed task", res)
		}
	})

	t.Run("OCC race on AppendMessage returns ErrTaskGenerationMismatch", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		taskSeed := newTaskAtGen(2)
		store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
		var raced bool
		store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
			if !raced {
				raced = true
				competing := *taskSeed
				competing.Generation = 3
				if _, err := store.InMemory.Update(ctx, &taskstore.UpdateRequest{Task: &competing, PrevVersion: req.PrevVersion}); err != nil {
					return taskstore.TaskVersionMissing, err
				}
				return taskstore.TaskVersionMissing, taskstore.ErrConcurrentModification
			}
			return store.InMemory.Update(ctx, req)
		}

		executor := newEventReplayAgent([]a2a.Event{newFinalTaskStatusUpdate(taskSeed, a2a.TaskStateCompleted, "Done")}, nil)
		handler := NewHandler(executor, WithTaskStore(store))

		_, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{
			Message: newUserMessage(taskSeed, "hi"), Config: &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(2))},
		})
		assertMismatch(t, err, taskSeed.ID, 2, 3)
		if stored, getErr := store.Get(ctx, taskSeed.ID); getErr != nil || stored.Task.Status.State != a2a.TaskStateInputRequired {
			t.Fatalf("stored task modified on OCC mismatch: %v, err=%v", stored, getErr)
		}
	})

	t.Run("cluster mode concurrent race after enqueueing", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		taskSeed := newTaskAtGen(2)
		store := testutil.NewTestTaskStore().WithTasks(t, taskSeed)
		wq := testutil.NewTestWorkQueue()
		queuedCh := make(chan *workqueue.Payload, 2)
		wq.WriteFunc = func(ctx context.Context, p *workqueue.Payload) (a2a.TaskID, error) {
			queuedCh <- p
			return p.TaskID, nil
		}

		executor := AgentExecutorFunc(func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
			return func(yield func(a2a.Event, error) bool) {
				yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
			}
		})
		handler := NewHandler(executor, WithClusterMode(ClusterConfig{
			TaskStore: store, QueueManager: newCleanableQueueManager(t), WorkQueue: wq,
		}))

		req1 := &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "winner"), Config: &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(2))}}
		req2 := &a2a.SendMessageRequest{Message: newUserMessage(taskSeed, "loser"), Config: &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(2))}}

		type result struct {
			events []a2a.Event
			err    error
		}
		run := func(req *a2a.SendMessageRequest) <-chan result {
			ch := make(chan result, 1)
			go func() {
				ev, err := collectEvents(handler.SendStreamingMessage(ctx, req))
				ch <- result{events: ev, err: err}
			}()
			return ch
		}
		res1Ch, res2Ch := run(req1), run(req2)

		p1, p2 := <-queuedCh, <-queuedCh
		if p1.ExecuteRequest.Message.ID != req1.Message.ID {
			p1, p2 = p2, p1
		}
		if _, err := wq.HandlerFn(ctx, p1); err != nil {
			t.Fatalf("worker(winner) error = %v, want nil", err)
		}
		if _, err := wq.HandlerFn(ctx, p2); err != nil {
			t.Fatalf("worker(loser) error = %v, want nil", err)
		}

		if r1 := <-res1Ch; r1.err != nil || len(r1.events) == 0 || !a2aevent.IsFinal(r1.events[len(r1.events)-1]) {
			t.Fatalf("winner subscription = (%v, %v), want final event", r1.events, r1.err)
		}
		if r2 := <-res2Ch; !errors.Is(r2.err, a2a.ErrTaskGenerationMismatch) || len(r2.events) != 0 {
			t.Fatalf("loser subscription = (%v, %v), want (nil, ErrTaskGenerationMismatch)", r2.events, r2.err)
		}
	})
}

func TestRequestHandler_UserArtifacts_CapabilityAndValidation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	artUpdate := func(tid a2a.TaskID, cid string, aid a2a.ArtifactID) *a2a.TaskArtifactUpdateEvent {
		return &a2a.TaskArtifactUpdateEvent{
			TaskID:    tid,
			ContextID: cid,
			Artifact:  &a2a.Artifact{ID: aid, Parts: a2a.ContentParts{a2a.NewTextPart("doc")}},
		}
	}

	t.Run("panics if enforcer enables UserArtifacts without WithUserArtifacts", func(t *testing.T) {
		t.Parallel()
		defer func() {
			if recover() == nil {
				t.Fatal("NewHandler() did not panic")
			}
		}()
		NewHandler(&mockAgentExecutor{}, withAgentCardEnforcer(t, &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{UserArtifacts: true}}))
	})

	t.Run("rejected without WithUserArtifacts", func(t *testing.T) {
		t.Parallel()
		handler := NewHandler(&mockAgentExecutor{})
		req := &a2a.SendMessageRequest{
			Message:         a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
			ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{artUpdate("", "", "a1")},
		}
		if _, err := handler.SendMessage(ctx, req); !errors.Is(err, a2a.ErrUnsupportedOperation) {
			t.Fatalf("SendMessage() error = %v, want %v", err, a2a.ErrUnsupportedOperation)
		}
	})

	t.Run("SendLiveMessage rejects artifact updates without WithUserArtifacts", func(t *testing.T) {
		t.Parallel()
		v11Ctx, _ := NewCallContext(ctx, NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
		handler := NewHandler(&mockAgentExecutor{})
		req := &a2a.StreamRequest{Request: &a2a.SendMessageRequest{
			Message:         a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
			ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{artUpdate("", "", "a1")},
		}}
		_, err := collectEvents(handler.SendLiveMessage(v11Ctx, func(yield func(*a2a.StreamRequest, error) bool) { yield(req, nil) }))
		if !errors.Is(err, a2a.ErrUnsupportedOperation) {
			t.Fatalf("SendLiveMessage() error = %v, want %v", err, a2a.ErrUnsupportedOperation)
		}
	})

	t.Run("enforcer rejects when card disables UserArtifacts or input mode", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name    string
			card    *a2a.AgentCard
			part    *a2a.Part
			wantErr error
		}{
			{
				name:    "capability false",
				card:    &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{UserArtifacts: false}},
				part:    a2a.NewTextPart("doc"),
				wantErr: a2a.ErrUnsupportedOperation,
			},
			{
				name:    "unsupported artifact media type",
				card:    &a2a.AgentCard{Capabilities: a2a.AgentCapabilities{UserArtifacts: true}, DefaultInputModes: []string{"text/plain"}},
				part:    &a2a.Part{Content: a2a.Raw([]byte{1, 2}), MediaType: "application/pdf"},
				wantErr: a2a.ErrUnsupportedContentType,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				handler := NewHandler(
					&mockAgentExecutor{},
					WithUserArtifacts(nil),
					withAgentCardEnforcer(t, tc.card),
				)
				req := &a2a.SendMessageRequest{
					Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
						{Artifact: &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{tc.part}}},
					},
				}
				if _, err := handler.SendMessage(ctx, req); !errors.Is(err, tc.wantErr) {
					t.Fatalf("SendMessage() error = %v, want %v", err, tc.wantErr)
				}
			})
		}
	})

	t.Run("invalid artifact update requests", func(t *testing.T) {
		t.Parallel()
		handler := NewHandler(&mockAgentExecutor{}, WithUserArtifacts(nil))
		tests := []struct {
			name string
			req  *a2a.SendMessageRequest
		}{
			{
				name: "artifact only without taskID",
				req:  &a2a.SendMessageRequest{ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{artUpdate("", "", "a1")}},
			},
			{
				name: "mismatched taskIDs across updates",
				req: &a2a.SendMessageRequest{
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{artUpdate("t1", "c1", "a1"), artUpdate("t2", "c1", "a2")},
				},
			},
			{
				name: "mismatched contextID between message and artifact",
				req: &a2a.SendMessageRequest{
					Message:         &a2a.Message{ID: "m1", Role: a2a.MessageRoleUser, ContextID: "c1", Parts: a2a.ContentParts{a2a.NewTextPart("hi")}},
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{artUpdate("", "c2", "a1")},
				},
			},
			{
				name: "empty artifact ID",
				req: &a2a.SendMessageRequest{
					Message:         a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{artUpdate("", "", "")},
				},
			},
			{
				name: "empty artifact parts",
				req: &a2a.SendMessageRequest{
					Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
						{Artifact: &a2a.Artifact{ID: "a1"}},
					},
				},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if _, err := handler.SendMessage(ctx, tc.req); !errors.Is(err, a2a.ErrInvalidParams) {
					t.Fatalf("SendMessage() error = %v, want %v", err, a2a.ErrInvalidParams)
				}
			})
		}
	})
}

func TestRequestHandler_UserArtifacts(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"local", "cluster"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			newHandler := func(t *testing.T, exec AgentExecutor, store taskstore.Store, cfg UserArtifactsConfig) RequestHandler {
				t.Helper()
				opts := []RequestHandlerOption{WithUserArtifacts(&cfg)}
				if mode == "cluster" {
					opts = append(opts, WithClusterMode(ClusterConfig{
						TaskStore:    store,
						QueueManager: newCleanableQueueManager(t),
						WorkQueue:    workqueue.NewInMemory(nil),
					}))
				} else {
					opts = append(opts, WithTaskStore(store))
				}
				return NewHandler(exec, opts...)
			}

			newV11Ctx := func(t *testing.T) context.Context {
				ctx, _ := NewCallContext(t.Context(), NewServiceParams(map[string][]string{a2a.SvcParamVersion: {"1.1"}}))
				return ctx
			}

			t.Run("create task with message and artifact updates", func(t *testing.T) {
				t.Parallel()
				ctx := newV11Ctx(t)
				store := testutil.NewTestTaskStore()
				var gotExecArtifacts []*a2a.TaskArtifactUpdateEvent
				exec := AgentExecutorFunc(func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
					gotExecArtifacts = execCtx.ArtifactUpdates
					return func(yield func(a2a.Event, error) bool) {
						if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
							return
						}
						yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
					}
				})
				handler := newHandler(t, exec, store, UserArtifactsConfig{})

				res, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{
					Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("process")),
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
						{Artifact: &a2a.Artifact{ID: "u1", Parts: a2a.ContentParts{a2a.NewTextPart("part1")}}, Generation: 77},
						{Append: true, LastChunk: true, Artifact: &a2a.Artifact{ID: "u1", Parts: a2a.ContentParts{a2a.NewTextPart("part2")}}},
					},
				})
				if err != nil {
					t.Fatalf("SendMessage() error = %v, want nil", err)
				}
				task := res.(*a2a.Task)
				if len(gotExecArtifacts) != 2 || gotExecArtifacts[0].TaskID != task.ID || gotExecArtifacts[0].ContextID != task.ContextID {
					t.Fatalf("execCtx.ArtifactUpdates = %+v, want 2 updates with task/context IDs", gotExecArtifacts)
				}
				if task.Generation != 4 {
					t.Fatalf("task.Generation = %d, want 4", task.Generation)
				}
				wantArtifacts := []*a2a.Artifact{{
					ID:              "u1",
					Parts:           a2a.ContentParts{a2a.NewTextPart("part1"), a2a.NewTextPart("part2")},
					StartGeneration: 2,
					EndGeneration:   3,
					Role:            a2a.RoleUser,
				}}
				if diff := cmp.Diff(wantArtifacts, task.Artifacts, cmpopts.IgnoreFields(a2a.Artifact{}, "UpdatedAt")); diff != "" {
					t.Fatalf("task.Artifacts mismatch (-want +got) diff = %s", diff)
				}
			})

			t.Run("direct message response persists nothing", func(t *testing.T) {
				t.Parallel()
				ctx := newV11Ctx(t)
				store := testutil.NewTestTaskStore()
				var created bool
				store.CreateFunc = func(ctx context.Context, task *a2a.Task) (taskstore.TaskVersion, error) {
					created = true
					return store.InMemory.Create(ctx, task)
				}
				exec := AgentExecutorFunc(func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
					return func(yield func(a2a.Event, error) bool) {
						yield(a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("direct")), nil)
					}
				})
				handler := newHandler(t, exec, store, UserArtifactsConfig{})

				res, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{
					Message:         a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{{Artifact: &a2a.Artifact{ID: "u1", Parts: a2a.ContentParts{a2a.NewTextPart("x")}}}},
				})
				if err != nil {
					t.Fatalf("SendMessage() error = %v, want nil", err)
				}
				if _, ok := res.(*a2a.Message); !ok {
					t.Fatalf("SendMessage() = %T, want *a2a.Message", res)
				}
				if created {
					t.Fatal("task store Create() was called for direct Message response")
				}
			})

			t.Run("artifact-only streaming follow-up with ifGenerationMatch", func(t *testing.T) {
				t.Parallel()
				ctx := newV11Ctx(t)
				seed := &a2a.Task{
					ID:         a2a.NewTaskID(),
					ContextID:  a2a.NewContextID(),
					Status:     a2a.TaskStatus{State: a2a.TaskStateInputRequired},
					Generation: 2,
				}
				store := testutil.NewTestTaskStore().WithTasks(t, seed)
				var gotMsg *a2a.Message
				var gotArtifacts []*a2a.TaskArtifactUpdateEvent
				proceed := make(chan struct{})
				exec := AgentExecutorFunc(func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
					gotMsg, gotArtifacts = execCtx.Message, execCtx.ArtifactUpdates
					return func(yield func(a2a.Event, error) bool) {
						select {
						case <-proceed:
						case <-ctx.Done():
							return
						}
						yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
					}
				})
				handler := newHandler(t, exec, store, UserArtifactsConfig{})

				badReq := &a2a.SendMessageRequest{
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
						{TaskID: seed.ID, ContextID: seed.ContextID, Artifact: &a2a.Artifact{ID: "u1", Parts: a2a.ContentParts{a2a.NewTextPart("x")}}},
					},
					Config: &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(1))},
				}
				if _, err := handler.SendMessage(ctx, badReq); !errors.Is(err, a2a.ErrTaskGenerationMismatch) {
					t.Fatalf("SendMessage(stale gen) error = %v, want %v", err, a2a.ErrTaskGenerationMismatch)
				}

				req := &a2a.SendMessageRequest{
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
						{TaskID: seed.ID, ContextID: seed.ContextID, Artifact: &a2a.Artifact{ID: "u1", Parts: a2a.ContentParts{a2a.NewTextPart("a")}}, Generation: 99},
						{TaskID: seed.ID, ContextID: seed.ContextID, Append: true, LastChunk: true, Artifact: &a2a.Artifact{ID: "u1", Parts: a2a.ContentParts{a2a.NewTextPart("b")}}},
					},
					Config: &a2a.SendMessageConfig{IfGenerationMatch: new(a2a.TaskGeneration(2))},
				}
				var events []a2a.Event
				released := false
				release := func() {
					if !released {
						released = true
						close(proceed)
					}
				}
				defer release()
				for ev, err := range handler.SendStreamingMessage(ctx, req) {
					if err != nil {
						t.Fatalf("SendStreamingMessage() error = %v, want nil", err)
					}
					events = append(events, ev)
					if v, ok := ev.(*a2a.Task); ok && v.Generation >= 4 {
						release()
					}
				}
				if gotMsg != nil {
					t.Fatalf("execCtx.Message = %v, want nil", gotMsg)
				}
				if len(gotArtifacts) != 2 || gotArtifacts[0].Generation != 3 || gotArtifacts[1].Generation != 4 {
					t.Fatalf("execCtx.ArtifactUpdates = %+v, want gens 3 and 4", gotArtifacts)
				}
				if first, ok := events[0].(*a2a.Task); !ok || first.Generation != 4 || len(first.Artifacts) != 1 || first.Artifacts[0].ID != "u1" || first.Artifacts[0].Role != a2a.RoleUser {
					t.Fatalf("first event = %#v, want a gen 4 task snapshot with the ROLE_USER artifact u1", events[0])
				}
				last := events[len(events)-1]
				if ev2, ok := last.(*a2a.TaskStatusUpdateEvent); !ok || ev2.Generation != 5 || ev2.Status.State != a2a.TaskStateCompleted {
					t.Fatalf("final event = %#v, want gen 5 COMPLETED", last)
				}
				stored := store.MustGet(t, seed.ID).Task
				wantArt := []*a2a.Artifact{{ID: "u1", Parts: a2a.ContentParts{a2a.NewTextPart("a"), a2a.NewTextPart("b")}, StartGeneration: 3, EndGeneration: 4, Role: a2a.RoleUser}}
				if diff := cmp.Diff(wantArt, stored.Artifacts, cmpopts.IgnoreFields(a2a.Artifact{}, "UpdatedAt")); diff != "" {
					t.Fatalf("stored.Artifacts mismatch (-want +got) diff = %s", diff)
				}
			})

			t.Run("return immediately waits for agent event past client prelude", func(t *testing.T) {
				t.Parallel()
				ctx := newV11Ctx(t)
				seed := &a2a.Task{
					ID:         a2a.NewTaskID(),
					ContextID:  a2a.NewContextID(),
					Status:     a2a.TaskStatus{State: a2a.TaskStateInputRequired},
					Generation: 2,
				}
				store := testutil.NewTestTaskStore().WithTasks(t, seed)
				block, cleanedUp := make(chan struct{}), make(chan struct{})
				exec := &mockAgentExecutor{
					ExecuteFunc: func(ctx context.Context, execCtx *ExecutorContext) iter.Seq2[a2a.Event, error] {
						return func(yield func(a2a.Event, error) bool) {
							if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
								return
							}
							select {
							case <-block:
							case <-ctx.Done():
							}
							yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
						}
					},
					CleanupFn: func(context.Context, a2a.SendMessageResult, error) {
						close(cleanedUp)
					},
				}
				handler := newHandler(t, exec, store, UserArtifactsConfig{})

				res, err := handler.SendMessage(ctx, &a2a.SendMessageRequest{
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
						{TaskID: seed.ID, ContextID: seed.ContextID, Artifact: &a2a.Artifact{ID: "u1", Parts: a2a.ContentParts{a2a.NewTextPart("x")}}},
					},
					Config: &a2a.SendMessageConfig{ReturnImmediately: true},
				})
				close(block)
				<-cleanedUp
				if err != nil {
					t.Fatalf("SendMessage() error = %v, want nil", err)
				}
				task := res.(*a2a.Task)
				if mode == "local" && task.Status.State != a2a.TaskStateWorking {
					t.Fatalf("SendMessage(ReturnImmediately) state = %q, want %q", task.Status.State, a2a.TaskStateWorking)
				}
			})

			t.Run("disallow collaboration rejects cross-role update without mutating task", func(t *testing.T) {
				t.Parallel()
				ctx := newV11Ctx(t)
				seed := &a2a.Task{
					ID:         a2a.NewTaskID(),
					ContextID:  a2a.NewContextID(),
					Status:     a2a.TaskStatus{State: a2a.TaskStateInputRequired},
					Generation: 2,
					Artifacts:  []*a2a.Artifact{{ID: "agent-art", Parts: a2a.ContentParts{a2a.NewTextPart("orig")}, Role: a2a.RoleAgent}},
				}
				store := testutil.NewTestTaskStore().WithTasks(t, seed)
				handler := newHandler(t, &mockAgentExecutor{}, store, UserArtifactsConfig{DisallowCollaboration: true})

				req := &a2a.SendMessageRequest{
					ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
						{TaskID: seed.ID, ContextID: seed.ContextID, Artifact: &a2a.Artifact{ID: "u-new", Parts: a2a.ContentParts{a2a.NewTextPart("ok")}}},
						{TaskID: seed.ID, ContextID: seed.ContextID, Artifact: &a2a.Artifact{ID: "agent-art", Parts: a2a.ContentParts{a2a.NewTextPart("nope")}}},
					},
				}
				if _, err := handler.SendMessage(ctx, req); !errors.Is(err, a2a.ErrInvalidParams) {
					t.Fatalf("SendMessage() error = %v, want %v", err, a2a.ErrInvalidParams)
				}
				stored := store.MustGet(t, seed.ID).Task
				if stored.Generation != 2 || len(stored.Artifacts) != 1 {
					t.Fatalf("task mutated after rejected batch: gen=%d artifacts=%d", stored.Generation, len(stored.Artifacts))
				}
			})
		})
	}
}

func TestCheckFollowUp_RetryArtifactDeduplication(t *testing.T) {
	t.Parallel()

	tid, cid := a2a.NewTaskID(), a2a.NewContextID()
	msg := &a2a.Message{ID: "m1", TaskID: tid, ContextID: cid, Role: a2a.MessageRoleUser, Parts: a2a.ContentParts{a2a.NewTextPart("hi")}}
	u1 := &a2a.TaskArtifactUpdateEvent{TaskID: tid, ContextID: cid, Artifact: &a2a.Artifact{ID: "a1", Parts: a2a.ContentParts{a2a.NewTextPart("1")}}}
	u2 := &a2a.TaskArtifactUpdateEvent{TaskID: tid, ContextID: cid, Artifact: &a2a.Artifact{ID: "a2", Parts: a2a.ContentParts{a2a.NewTextPart("2")}}}
	req := &a2a.SendMessageRequest{Message: msg, ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{u1, u2}}

	tests := []struct {
		name     string
		task     *a2a.Task
		wantLeft int
	}{
		{
			name: "partial retry skips applied u1 and keeps u2",
			task: &a2a.Task{
				ID: tid, ContextID: cid, Generation: 3,
				Timeline:  []*a2a.TimelineEntry{{Message: msg, Generation: 2}},
				Artifacts: []*a2a.Artifact{{ID: "a1", StartGeneration: 3, EndGeneration: 3, Role: a2a.RoleUser, Parts: u1.Artifact.Parts}},
			},
			wantLeft: 1,
		},
		{
			name: "full retry skips both",
			task: &a2a.Task{
				ID: tid, ContextID: cid, Generation: 4,
				Timeline: []*a2a.TimelineEntry{{Message: msg, Generation: 2}},
				Artifacts: []*a2a.Artifact{
					{ID: "a1", StartGeneration: 3, EndGeneration: 3, Role: a2a.RoleUser, Parts: u1.Artifact.Parts},
					{ID: "a2", StartGeneration: 4, EndGeneration: 4, Role: a2a.RoleUser, Parts: u2.Artifact.Parts},
				},
			},
			wantLeft: 0,
		},
		{
			name: "concurrent artifact at gen 3 prevents skipping u1",
			task: &a2a.Task{
				ID: tid, ContextID: cid, Generation: 4,
				Timeline: []*a2a.TimelineEntry{{Message: msg, Generation: 2}},
				Artifacts: []*a2a.Artifact{
					{ID: "other", StartGeneration: 3, EndGeneration: 3, Role: a2a.RoleAgent},
					{ID: "a1", StartGeneration: 4, EndGeneration: 4, Role: a2a.RoleAgent},
				},
			},
			wantLeft: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			appendMsg, appendArts, err := checkFollowUp(tc.task, req, true)
			if err != nil {
				t.Fatalf("checkFollowUp() error = %v, want nil", err)
			}
			if appendMsg {
				t.Fatal("checkFollowUp() appendMsg = true, want false")
			}
			if len(appendArts) != tc.wantLeft {
				t.Fatalf("checkFollowUp() len(appendArts) = %d, want %d", len(appendArts), tc.wantLeft)
			}
		})
	}
}

func TestNewHandler_UserArtifactsBatchUpdaterWarning(t *testing.T) {
	t.Parallel()
	plain := struct{ taskstore.Store }{testutil.NewTestTaskStore()}
	for _, tc := range []struct {
		name     string
		opts     []RequestHandlerOption
		wantWarn bool
	}{
		{"plain store with user artifacts", []RequestHandlerOption{WithTaskStore(plain), WithUserArtifacts(nil)}, true},
		{"batch store with user artifacts", []RequestHandlerOption{WithTaskStore(testutil.NewTestTaskStore()), WithUserArtifacts(nil)}, false},
		{"plain store without user artifacts", []RequestHandlerOption{WithTaskStore(plain)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			NewHandler(&mockAgentExecutor{}, append(tc.opts, WithLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))))...)
			if got := strings.Contains(buf.String(), "BatchUpdater"); got != tc.wantWarn {
				t.Fatalf("NewHandler() warning = %v (%q), want %v", got, buf.String(), tc.wantWarn)
			}
		})
	}
}
