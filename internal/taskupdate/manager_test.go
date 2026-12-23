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

package taskupdate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

func newSubmittedTask() *a2a.Task {
	return &a2a.Task{
		ID:        a2a.NewTaskID(),
		ContextID: a2a.NewContextID(),
		Status:    a2a.TaskStatus{State: a2a.TaskStateSubmitted},
	}
}

func getText(m *a2a.Message) string {
	return m.Parts[0].Text()
}

func makeTextParts(texts ...string) a2a.ContentParts {
	result := make(a2a.ContentParts, len(texts))
	for i, text := range texts {
		result[i] = a2a.NewTextPart(text)
	}
	return result
}

func newUpdater(t *testing.T, task *a2a.Task) (*Manager, *testutil.TestTaskStore) {
	t.Helper()
	saver := testutil.NewTestTaskStore()
	m, err := NewManager(saver, task.TaskInfo(), nil, nil, taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate))
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	return m, saver
}

func newUpdaterWithStoredTask(t *testing.T, task *a2a.Task) (*Manager, *testutil.TestTaskStore) {
	t.Helper()
	saver := testutil.NewTestTaskStore().WithTasks(t, task)
	m, err := NewManager(saver, task.TaskInfo(), saver.MustGet(t, task.ID), nil, taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate))
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	return m, saver
}

// withEventFolding makes the store build tasks from the events of update requests, like a store used with a partial
// materializer.
func withEventFolding(store *testutil.TestTaskStore) *testutil.TestTaskStore {
	store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		stored, err := store.InMemory.Get(ctx, req.Task.ID)
		if err != nil {
			return taskstore.TaskVersionMissing, err
		}
		folded, err := a2aevent.ApplyUpdate(stored.Task, req.Event)
		if err != nil {
			return taskstore.TaskVersionMissing, err
		}
		return store.InMemory.Update(ctx, &taskstore.UpdateRequest{Task: folded, Event: req.Event, PrevVersion: req.PrevVersion})
	}
	return store
}

func mustProcess(t *testing.T, m *Manager, e a2a.Event) taskstore.TaskVersion {
	t.Helper()
	_, version, err := m.Process(t.Context(), e)
	if err != nil {
		t.Fatalf("m.Process() failed to save task: %v", err)
	}
	return version
}

func TestManager_TaskSaved(t *testing.T) {
	ctx := t.Context()

	task := newSubmittedTask()
	m, saver := newUpdater(t, task)
	if _, err := saver.Get(ctx, task.ID); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("saver.Get() error = %v, want %v", err, a2a.ErrTaskNotFound)
	}

	version := mustProcess(t, m, task)

	stored := saver.MustGet(t, task.ID)
	ignoreServerFields := []cmp.Option{
		cmpopts.IgnoreFields(a2a.Task{}, "Generation", "UpdatedAt", "CreatedAt"),
		cmpopts.IgnoreFields(a2a.TaskStatus{}, "Timestamp"),
	}
	if diff := cmp.Diff(stored.Task, task, ignoreServerFields...); diff != "" {
		t.Fatalf("wrong saved task state (-want +got):\n%s", diff)
	}
	if stored.Version != version {
		t.Fatalf("got wrong version %v, want %v", version, stored.Version)
	}
}

func TestManager_TaskImmutableAfterSave(t *testing.T) {
	task := newSubmittedTask()
	m, _ := newUpdater(t, task)

	_ = mustProcess(t, m, task)
	_ = mustProcess(t, m, a2a.NewArtifactEvent(task, a2a.NewTextPart("foo")))
	event := a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, nil)
	event.Metadata = map[string]any{"foo": "bar"}
	_ = mustProcess(t, m, event)

	if task.Status.State != a2a.TaskStateSubmitted {
		t.Fatalf("task state = %v, want %v", task.Status.State, a2a.TaskStateSubmitted)
	}
	if len(task.Artifacts) != 0 {
		t.Fatalf("task artifact length = %d, want empty", len(task.Artifacts))
	}
	if len(task.Metadata) != 0 {
		t.Fatalf("task metadata length = %d, want empty", len(task.Metadata))
	}
}

func TestManager_StatusUpdateImmutableAfterSave(t *testing.T) {
	key := "foo"
	task := newSubmittedTask()
	m, _ := newUpdaterWithStoredTask(t, task)

	event := a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, nil)
	event.Metadata = map[string]any{key: "bar"}
	_ = mustProcess(t, m, event)

	event2 := a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, nil)
	event2.Metadata = map[string]any{key: "baz"}
	_ = mustProcess(t, m, event2)

	if v := event.Metadata[key]; v != "bar" {
		t.Fatalf("event.Metadata changed got %q, want %q", v, "bar")
	}
}

func TestManager_ArtifactImmutableAfterSave(t *testing.T) {
	task := newSubmittedTask()
	m, _ := newUpdaterWithStoredTask(t, task)

	event := a2a.NewArtifactEvent(task, a2a.NewTextPart("hello"))
	_ = mustProcess(t, m, event)

	event2 := a2a.NewArtifactUpdateEvent(task, event.Artifact.ID, a2a.NewTextPart("world"))
	event2.Artifact.Metadata = map[string]any{"foo": "bar"}
	_ = mustProcess(t, m, event2)

	if l := len(event.Artifact.Parts); l != 1 {
		t.Fatalf("len(event.Artifact.Parts) = %d, want 1", l)
	}
	if l := len(event.Artifact.Metadata); l != 0 {
		t.Fatalf("len(event.Artifact.Metadata) = %d, want 0", l)
	}
}

func TestManager_SaverError(t *testing.T) {
	task := newSubmittedTask()

	m, saver := newUpdater(t, task)
	wantCreateErr := errors.New("create failed")
	saver.CreateFunc = func(ctx context.Context, task *a2a.Task) (taskstore.TaskVersion, error) {
		return taskstore.TaskVersionMissing, wantCreateErr
	}
	if _, _, err := m.Process(t.Context(), task); !errors.Is(err, wantCreateErr) {
		t.Fatalf("m.Process() = %v, want %v", err, wantCreateErr)
	}

	m, saver = newUpdaterWithStoredTask(t, task)
	wantUpdateErr := errors.New("update failed")
	saver.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		return taskstore.TaskVersionMissing, wantUpdateErr
	}
	if _, _, err := m.Process(t.Context(), task); !errors.Is(err, wantUpdateErr) {
		t.Fatalf("m.Process() = %v, want %v", err, wantUpdateErr)
	}
}

func TestManager_StatusUpdate_StateChanges(t *testing.T) {
	task := newSubmittedTask()
	m, saver := newUpdaterWithStoredTask(t, task)

	states := []a2a.TaskState{a2a.TaskStateWorking, a2a.TaskStateCompleted}
	for _, state := range states {
		_ = mustProcess(t, m, a2a.NewStatusUpdateEvent(task, state, nil))
		stored := saver.MustGet(t, task.ID)
		if stored.Task.Status.State != state {
			t.Fatalf("task state not updated: got = %v, want = %v", stored.Task.Status.State, state)
		}
	}
}

func TestManager_StatusUpdate_CurrentStatusBecomesHistory(t *testing.T) {
	task := newSubmittedTask()
	m, saver := newUpdaterWithStoredTask(t, task)

	messages := []string{"hello", "world", "foo", "bar"}
	for _, msg := range messages {
		event := a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart(msg)))
		_ = mustProcess(t, m, event)
	}

	stored := saver.MustGet(t, task.ID)
	status := getText(stored.Task.Status.Message)
	if status != messages[len(messages)-1] {
		t.Fatalf("wrong status text: got = %q, want = %q", status, messages[len(messages)-1])
	}
	if len(stored.Task.History) != len(messages)-1 {
		t.Fatalf("wrong history length: got = %d, want = %d", len(stored.Task.History), len(messages)-1)
	}
	for i, msg := range stored.Task.History {
		if getText(msg) != messages[i] {
			t.Fatalf("wrong history text: got = %q, want = %q", getText(msg), messages[i])
		}
	}
}

func TestManager_StatusUpdate_MetadataUpdated(t *testing.T) {
	task := newSubmittedTask()
	m, saver := newUpdaterWithStoredTask(t, task)

	updates := []map[string]any{
		{"foo": "bar"},
		{"foo": "bar2", "hello": "world"},
		{"one": "two"},
	}

	for _, metadata := range updates {
		event := a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, nil)
		event.Metadata = metadata
		_ = mustProcess(t, m, event)
	}

	stored := saver.MustGet(t, task.ID)
	got := stored.Task.Metadata
	want := map[string]any{"foo": "bar2", "one": "two", "hello": "world"}
	if len(got) != len(want) {
		t.Fatalf("wrong metadata size: got = %d, want = %d", len(got), len(want))
	}
	for k, v := range got {
		if v != want[k] {
			t.Fatalf("wrong metadata kv: got = %s=%s, want %s=%s", k, v, k, want[k])
		}
	}
}

func TestManager_ArtifactUpdates(t *testing.T) {
	ctxid, tid, aid := a2a.NewContextID(), a2a.NewTaskID(), a2a.NewArtifactID()

	testCases := []struct {
		name    string
		events  []*a2a.TaskArtifactUpdateEvent
		want    []*a2a.Artifact
		wantErr bool
	}{
		{
			name: "create an artifact",
			events: []*a2a.TaskArtifactUpdateEvent{
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts("Hello")},
				},
			},
			want: []*a2a.Artifact{{ID: aid, Parts: makeTextParts("Hello")}},
		},
		{
			name: "create multiple artifacts",
			events: []*a2a.TaskArtifactUpdateEvent{
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts("Hello")},
				},
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid + "2", Parts: makeTextParts("World")},
				},
			},
			want: []*a2a.Artifact{
				{ID: aid, Parts: makeTextParts("Hello")},
				{ID: aid + "2", Parts: makeTextParts("World")},
			},
		},
		{
			name: "replace existing artifact",
			events: []*a2a.TaskArtifactUpdateEvent{
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts("Hello")},
				},
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts("World")},
				},
			},
			want: []*a2a.Artifact{{ID: aid, Parts: makeTextParts("World")}},
		},
		{
			name: "update existing artifact",
			events: []*a2a.TaskArtifactUpdateEvent{
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts("Hello")},
				},
				{
					Append: true,
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts(", world!")},
				},
			},
			want: []*a2a.Artifact{{ID: aid, Parts: makeTextParts("Hello", ", world!")}},
		},
		{
			name: "update artifact metadata",
			events: []*a2a.TaskArtifactUpdateEvent{
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts("Hel")},
				},
				{
					Append: true,
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts("lo"), Metadata: map[string]any{"foo": "bar"}},
				},
			},
			want: []*a2a.Artifact{{ID: aid, Parts: makeTextParts("Hel", "lo"), Metadata: map[string]any{"foo": "bar"}}},
		},
		{
			name: "artifact updates metadata merged",
			events: []*a2a.TaskArtifactUpdateEvent{
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{
						ID: aid, Parts: makeTextParts("Hel"),
						Metadata: map[string]any{"hello": "world", "1": "2"},
					},
				},
				{
					Append: true,
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{
						ID: aid, Parts: makeTextParts("lo"),
						Metadata: map[string]any{"foo": "bar", "1": "3"},
					},
				},
			},
			want: []*a2a.Artifact{{
				ID: aid, Parts: makeTextParts("Hel", "lo"),
				Metadata: map[string]any{"hello": "world", "foo": "bar", "1": "3"},
			}},
		},
		{
			name: "multiple parts in an update",
			events: []*a2a.TaskArtifactUpdateEvent{
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: a2a.ContentParts{
						a2a.NewTextPart("1"),
						a2a.NewTextPart("2"),
					}},
				},
				{
					Append: true,
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: a2a.ContentParts{
						a2a.NewFileURLPart(a2a.URL("ftp://..."), ""),
						a2a.NewDataPart(map[string]any{"meta": 42}),
					}},
				},
			},
			want: []*a2a.Artifact{{ID: aid, Parts: a2a.ContentParts{
				a2a.NewTextPart("1"),
				a2a.NewTextPart("2"),
				a2a.NewFileURLPart(a2a.URL("ftp://..."), ""),
				a2a.NewDataPart(map[string]any{"meta": 42}),
			}}},
		},
		{
			name: "multiple artifact updates",
			events: []*a2a.TaskArtifactUpdateEvent{
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts("Hello")},
				},
				{
					Append: true,
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts(", world!")},
				},
				{
					Append: true,
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts("42")},
				},
			},
			want: []*a2a.Artifact{{ID: aid, Parts: makeTextParts("Hello", ", world!", "42")}},
		},
		{
			name: "interleaved artifact updates",
			events: []*a2a.TaskArtifactUpdateEvent{
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts("Hello")},
				},
				{
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid + "2", Parts: makeTextParts("Foo")},
				},
				{
					Append: true,
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid, Parts: makeTextParts(", world!")},
				},
				{
					Append: true,
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{ID: aid + "2", Parts: makeTextParts("Bar")},
				},
			},
			want: []*a2a.Artifact{
				{ID: aid, Parts: makeTextParts("Hello", ", world!")},
				{ID: aid + "2", Parts: makeTextParts("Foo", "Bar")},
			},
		},
		{
			name: "fail on update of non-existent Artifact",
			events: []*a2a.TaskArtifactUpdateEvent{
				{
					Append: true,
					TaskID: tid, ContextID: ctxid,
					Artifact: &a2a.Artifact{Parts: makeTextParts("Hello")},
				},
			},
			wantErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			task := &a2a.Task{ID: tid, ContextID: ctxid}
			m, saver := newUpdaterWithStoredTask(t, task)

			var gotErr error
			var lastVersion taskstore.TaskVersion
			for _, ev := range tc.events {
				_, version, err := m.Process(t.Context(), ev)
				if err != nil {
					gotErr = err
					break
				}
				if !version.After(lastVersion) {
					t.Fatalf("event.version <= prevEvent.version, want increasing, got %v, want %v", version, lastVersion)
				}
				lastVersion = version
			}
			if tc.wantErr != (gotErr != nil) {
				t.Errorf("error = %v, want error = %v", gotErr, tc.wantErr)
			}
			if tc.wantErr {
				return
			}

			got := saver.MustGet(t, task.ID).Task.Artifacts
			ignoreGeneration := cmpopts.IgnoreFields(a2a.Artifact{}, "StartGeneration", "EndGeneration", "Role", "UpdatedAt")
			if diff := cmp.Diff(tc.want, got, ignoreGeneration); diff != "" {
				t.Errorf("wrong artifacts saved (-want +got)\ngot = %v\nwant = %v\ndiff=%s", got, tc.want, diff)
			}
		})
	}
}

func TestManager_IDValidationFailure(t *testing.T) {
	task := newSubmittedTask()
	m, _ := newUpdater(t, task)

	testCases := []a2a.Event{
		&a2a.Task{ID: task.ID + "1", ContextID: task.ContextID},
		&a2a.Task{ID: task.ID, ContextID: task.ContextID + "1"},
		&a2a.Task{ID: "", ContextID: task.ContextID},
		&a2a.Task{ID: task.ID, ContextID: ""},

		&a2a.TaskStatusUpdateEvent{TaskID: task.ID + "1", ContextID: task.ContextID},
		&a2a.TaskStatusUpdateEvent{TaskID: task.ID, ContextID: task.ContextID + "1"},
		&a2a.TaskStatusUpdateEvent{TaskID: "", ContextID: task.ContextID},
		&a2a.TaskStatusUpdateEvent{TaskID: task.ID, ContextID: ""},

		&a2a.TaskArtifactUpdateEvent{TaskID: task.ID + "1", ContextID: task.ContextID},
		&a2a.TaskArtifactUpdateEvent{TaskID: task.ID, ContextID: task.ContextID + "1"},
		&a2a.TaskArtifactUpdateEvent{TaskID: "", ContextID: task.ContextID},
		&a2a.TaskArtifactUpdateEvent{TaskID: task.ID, ContextID: ""},
	}

	for i, event := range testCases {
		if _, _, err := m.Process(t.Context(), event); err == nil {
			t.Fatalf("want ID validation to fail for %d-th event: %+v", i, event)
		}
	}
}

func TestManager_InvalidAgentResponse(t *testing.T) {
	taskID, contextID := a2a.NewTaskID(), a2a.NewContextID()
	taskInfo := a2a.TaskInfo{TaskID: taskID, ContextID: contextID}
	testCases := []struct {
		name            string
		storedTask      bool
		storedTaskState a2a.TaskState
		event           a2a.Event
		wantErrContain  string
	}{
		{
			name:           "artifact update before task snapshot",
			storedTask:     false,
			event:          a2a.NewArtifactEvent(taskInfo, a2a.NewTextPart("hi")),
			wantErrContain: "first event must be a Task or a message",
		},
		{
			name:           "status update before task snapshot",
			storedTask:     false,
			event:          a2a.NewStatusUpdateEvent(taskInfo, a2a.TaskStateSubmitted, nil),
			wantErrContain: "first event must be a Task or a message",
		},
		{
			name:           "artifact with empty part",
			storedTask:     true,
			event:          a2a.NewArtifactEvent(taskInfo),
			wantErrContain: "artifact cannot be empty",
		},
		{
			name:           "message in the task lifecycle",
			storedTask:     true,
			event:          a2a.NewMessageForTask(a2a.MessageRoleAgent, taskInfo),
			wantErrContain: "message not allowed after task was stored",
		},
		{
			name:            "completed task update not allowed",
			storedTask:      true,
			storedTaskState: a2a.TaskStateCompleted,
			event:           a2a.NewArtifactEvent(taskInfo, a2a.NewTextPart("hi")),
			wantErrContain:  fmt.Sprintf("%q task state updates are not allowed", a2a.TaskStateCompleted),
		},
		{
			name:            "canceled task update not allowed",
			storedTask:      true,
			storedTaskState: a2a.TaskStateCanceled,
			event:           a2a.NewArtifactEvent(taskInfo, a2a.NewTextPart("hi")),
			wantErrContain:  fmt.Sprintf("%q task state updates are not allowed", a2a.TaskStateCanceled),
		},
		{
			name:            "failed task update not allowed",
			storedTask:      true,
			storedTaskState: a2a.TaskStateFailed,
			event:           a2a.NewArtifactEvent(taskInfo, a2a.NewTextPart("hi")),
			wantErrContain:  fmt.Sprintf("%q task state updates are not allowed", a2a.TaskStateFailed),
		},
		{
			name:            "rejected task update not allowed",
			storedTask:      true,
			storedTaskState: a2a.TaskStateRejected,
			event:           a2a.NewArtifactEvent(taskInfo, a2a.NewTextPart("hi")),
			wantErrContain:  fmt.Sprintf("%q task state updates are not allowed", a2a.TaskStateRejected),
		},
		{
			name:           "stream error",
			storedTask:     true,
			event:          a2a.NewStreamError(taskID, "", a2a.ErrUnavailable),
			wantErrContain: "unexpected event type",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			task := &a2a.Task{ID: taskID, ContextID: contextID, Status: a2a.TaskStatus{State: tc.storedTaskState}}
			var manager *Manager
			if tc.storedTask {
				manager, _ = newUpdaterWithStoredTask(t, task)
			} else {
				manager, _ = newUpdater(t, task)
			}
			_, _, err := manager.Process(t.Context(), tc.event)
			if err == nil {
				t.Fatal("manager.Process() error = nil, want non-nil")
			}
			if !errors.Is(err, a2a.ErrInvalidAgentResponse) {
				t.Fatalf("manager.Process() error = %q, want %q", err, a2a.ErrInvalidAgentResponse)
			}
			if !strings.Contains(err.Error(), tc.wantErrContain) {
				t.Fatalf("manager.Process() error = %q, want to contain %q", err.Error(), tc.wantErrContain)
			}
		})
	}
}

func TestManager_SetTaskFailedAfterInvalidUpdate(t *testing.T) {
	seedTask := newSubmittedTask()
	invalidMeta := map[string]any{"invalid": func() {}}

	testCases := []struct {
		name          string
		invalidUpdate a2a.Event
	}{
		{
			name: "task update",
			invalidUpdate: &a2a.Task{
				ID:        seedTask.ID,
				ContextID: seedTask.ContextID,
				Metadata:  invalidMeta,
			},
		},
		{
			name: "artifact update",
			invalidUpdate: &a2a.TaskArtifactUpdateEvent{
				TaskID:    seedTask.ID,
				ContextID: seedTask.ContextID,
				Artifact: &a2a.Artifact{
					ID:       a2a.NewArtifactID(),
					Parts:    []*a2a.Part{a2a.NewTextPart("hi")},
					Metadata: invalidMeta,
				},
			},
		},
		{
			name: "task status update",
			invalidUpdate: &a2a.TaskStatusUpdateEvent{
				TaskID:    seedTask.ID,
				ContextID: seedTask.ContextID,
				Status:    a2a.TaskStatus{State: a2a.TaskStateCompleted},
				Metadata:  invalidMeta,
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()

			m, store := newUpdaterWithStoredTask(t, seedTask)

			_, _, err := m.Process(ctx, tc.invalidUpdate)
			if err == nil {
				t.Fatalf("m.Process() error = nil, expected serialization failure")
			}
			if err := m.SetTaskFailed(ctx); err != nil {
				t.Fatalf("m.SetTaskFailed() error = %v, want nil", err)
			}

			stored := store.MustGet(t, seedTask.ID)
			if stored.Task.Status.State != a2a.TaskStateFailed {
				t.Errorf("task.Status.State = %q, want %q", stored.Task.Status.State, a2a.TaskStateFailed)
			}
		})
	}
}

func TestManager_PartialMaterializer_TerminalStateUpdateNotAllowed(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name          string
		terminalEvent func(task *a2a.Task) a2a.Event
	}{
		{
			name: "status update",
			terminalEvent: func(task *a2a.Task) a2a.Event {
				return a2a.NewStatusUpdateEvent(task, a2a.TaskStateCompleted, nil)
			},
		},
		{
			name: "task snapshot",
			terminalEvent: func(task *a2a.Task) a2a.Event {
				return &a2a.Task{ID: task.ID, ContextID: task.ContextID, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task := newSubmittedTask()
			store := testutil.NewTestTaskStore().WithTasks(t, task)
			m, err := NewManager(store, task.TaskInfo(), store.MustGet(t, task.ID), nil, taskstore.NewNoOpUpdateMaterializer())
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}
			mustProcess(t, m, tc.terminalEvent(task))

			_, _, err = m.Process(t.Context(), a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, nil))
			if !errors.Is(err, a2a.ErrInvalidAgentResponse) {
				t.Fatalf("m.Process() error = %v, want %v", err, a2a.ErrInvalidAgentResponse)
			}
		})
	}
}

func TestManager_PartialMaterializer_SetTaskFailedUsesTaskInfo(t *testing.T) {
	t.Parallel()
	task := newSubmittedTask()
	store := testutil.NewTestTaskStore()
	var gotEvent a2a.Event
	store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		gotEvent = req.Event
		return req.PrevVersion + 1, nil
	}
	emptyTask := func(*a2a.Task, a2a.Event) (*a2a.Task, error) { return &a2a.Task{}, nil }
	m, err := NewManager(store, task.TaskInfo(), nil, nil, taskstore.NewPartialUpdateMaterializer(emptyTask))
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	mustProcess(t, m, task)
	mustProcess(t, m, a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, nil))

	if err := m.SetTaskFailed(t.Context()); err != nil {
		t.Fatalf("m.SetTaskFailed() error = %v", err)
	}

	event, ok := gotEvent.(*a2a.TaskStatusUpdateEvent)
	if !ok {
		t.Fatalf("store.Update() event = %T, want *a2a.TaskStatusUpdateEvent", gotEvent)
	}
	if diff := cmp.Diff(task.TaskInfo(), event.TaskInfo()); diff != "" {
		t.Fatalf("m.SetTaskFailed() wrong event task info (-want +got) diff = %s", diff)
	}
	if event.Status.State != a2a.TaskStateFailed {
		t.Fatalf("m.SetTaskFailed() event state = %q, want %q", event.Status.State, a2a.TaskStateFailed)
	}
}

func TestManager_CancelationStatusUpdate_RetryOnConcurrentModification(t *testing.T) {
	tid, ctxID := a2a.NewTaskID(), a2a.NewContextID()
	taskInfo := a2a.TaskInfo{TaskID: tid, ContextID: ctxID}
	testCases := []struct {
		name           string
		initialState   taskstore.StoredTask
		statusUpdate   *a2a.TaskStatusUpdateEvent
		firstUpdateErr error
		getResult      *a2a.Task
		wantResult     *taskstore.StoredTask
		wantErrContain string
	}{
		{
			name: "concurrent update and task is non-terminal - retry succeeds",
			initialState: taskstore.StoredTask{
				Task:    &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
				Version: 1,
			},
			statusUpdate: &a2a.TaskStatusUpdateEvent{
				TaskID: tid, ContextID: ctxID,
				Status:   a2a.TaskStatus{State: a2a.TaskStateCanceled},
				Metadata: map[string]any{"hello": "world"},
			},
			firstUpdateErr: taskstore.ErrConcurrentModification,
			getResult: &a2a.Task{
				Status:   a2a.TaskStatus{State: a2a.TaskStateWorking},
				Metadata: map[string]any{"foo": "bar"},
			},
			wantResult: &taskstore.StoredTask{
				Task: &a2a.Task{
					Status:   a2a.TaskStatus{State: a2a.TaskStateCanceled},
					Metadata: map[string]any{"foo": "bar", "hello": "world"},
				},
				Version: 3,
			},
		},
		{
			name:         "not concurrent update error - cancel fails",
			statusUpdate: a2a.NewStatusUpdateEvent(taskInfo, a2a.TaskStateCanceled, nil),
			initialState: taskstore.StoredTask{
				Task:    &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
				Version: 1,
			},
			firstUpdateErr: errors.New("db error"),
			getResult: &a2a.Task{
				Status: a2a.TaskStatus{State: a2a.TaskStateWorking},
			},
			wantErrContain: "db error",
		},
		{
			name:         "not cancelation - update fails",
			statusUpdate: a2a.NewStatusUpdateEvent(taskInfo, a2a.TaskStateWorking, nil),
			initialState: taskstore.StoredTask{
				Task:    &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
				Version: 1,
			},
			firstUpdateErr: taskstore.ErrConcurrentModification,
			wantErrContain: taskstore.ErrConcurrentModification.Error(),
		},
		{
			name:         "concurrent update and task is canceled - task returned as result",
			statusUpdate: a2a.NewStatusUpdateEvent(taskInfo, a2a.TaskStateCanceled, nil),
			initialState: taskstore.StoredTask{
				Task:    &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
				Version: 1,
			},
			firstUpdateErr: taskstore.ErrConcurrentModification,
			getResult: &a2a.Task{
				Status: a2a.TaskStatus{State: a2a.TaskStateCanceled},
			},
			wantResult: &taskstore.StoredTask{
				Task:    &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
				Version: 2,
			},
		},
		{
			name:         "concurrent update and task in terminal state - fail",
			statusUpdate: a2a.NewStatusUpdateEvent(taskInfo, a2a.TaskStateCanceled, nil),
			initialState: taskstore.StoredTask{
				Task:    &a2a.Task{Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
				Version: 1,
			},
			firstUpdateErr: taskstore.ErrConcurrentModification,
			getResult: &a2a.Task{
				Status: a2a.TaskStatus{State: a2a.TaskStateCompleted},
			},
			wantErrContain: fmt.Sprintf("task moved to %q before it could be cancelled", a2a.TaskStateCompleted),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task := *tc.initialState.Task
			task.ID = tid
			task.ContextID = ctxID

			m, saver := newUpdaterWithStoredTask(t, &task)

			if stored := saver.MustGet(t, task.ID); stored.Version != tc.initialState.Version {
				t.Fatalf("storedVersion = %v, want %v", stored.Version, tc.initialState.Version)
			}

			if tc.firstUpdateErr != nil {
				returned := false
				saver.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
					if returned {
						return saver.InMemory.Update(ctx, req)
					}
					returned = true
					if tc.getResult != nil {
						updated, _ := utils.DeepCopy(&task)
						updated.Status = tc.getResult.Status
						_, _ = saver.InMemory.Update(t.Context(), &taskstore.UpdateRequest{Task: updated})
					}
					return taskstore.TaskVersionMissing, tc.firstUpdateErr
				}
			}

			emitted, _, err := m.Process(t.Context(), tc.statusUpdate)
			if tc.wantErrContain != "" {
				if err == nil {
					t.Fatalf("m.Process() expected error, got nil")
				}
				if !strings.Contains(err.Error(), tc.wantErrContain) {
					t.Fatalf("got error %q, want contain %q", err.Error(), tc.wantErrContain)
				}
				return
			}
			if err != nil {
				t.Fatalf("m.Process() unexpected error: %v", err)
			}

			if tc.wantResult != nil {
				stored := saver.MustGet(t, task.ID)
				if stored.Version != tc.wantResult.Version {
					t.Errorf("got version %d, want %d", stored.Version, tc.wantResult.Version)
				}
				if stored.Task.Status.State != tc.wantResult.Task.Status.State {
					t.Errorf("got state %q, want %q", stored.Task.Status.State, tc.wantResult.Task.Status.State)
				}
				if tc.getResult != nil && tc.getResult.Status.State == a2a.TaskStateCanceled {
					if diff := cmp.Diff(stored.Task, emitted); diff != "" {
						t.Errorf("m.Process() wrong emitted event (-want +got) diff = %s", diff)
					}
				}
			}
		})
	}
}

func TestManager_CancelationStatusUpdate_RetriesExhausted(t *testing.T) {
	t.Parallel()
	task := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID(), Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	m, saver := newUpdaterWithStoredTask(t, task)
	saver.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		return taskstore.TaskVersionMissing, taskstore.ErrConcurrentModification
	}

	_, _, err := m.Process(t.Context(), a2a.NewStatusUpdateEvent(task, a2a.TaskStateCanceled, nil))

	if !errors.Is(err, taskstore.ErrConcurrentModification) {
		t.Fatalf("m.Process() error = %v, want %v", err, taskstore.ErrConcurrentModification)
	}
}

func TestManager_SetTaskFailedAfterTerminalState(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name         string
		materializer taskstore.UpdateMaterializer
	}{
		{name: "full materializer", materializer: taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate)},
		{name: "partial materializer", materializer: taskstore.NewNoOpUpdateMaterializer()},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task := newSubmittedTask()
			store := testutil.NewTestTaskStore().WithTasks(t, task)
			m, err := NewManager(store, task.TaskInfo(), store.MustGet(t, task.ID), nil, tc.materializer)
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}
			wantVersion := mustProcess(t, m, a2a.NewStatusUpdateEvent(task, a2a.TaskStateCompleted, nil))

			if err := m.SetTaskFailed(t.Context()); err == nil {
				t.Fatalf("m.SetTaskFailed() error = nil, want error")
			}

			stored := store.MustGet(t, task.ID)
			if stored.Version != wantVersion {
				t.Fatalf("store.Get() version = %v, want %v", stored.Version, wantVersion)
			}
		})
	}
}

func TestManager_UpdateRequestPrevTask(t *testing.T) {
	t.Parallel()
	task := newSubmittedTask()
	task.Metadata = map[string]any{"foo": "bar"}
	store := testutil.NewTestTaskStore().WithTasks(t, task)
	var requests []*taskstore.UpdateRequest
	store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		requests = append(requests, req)
		return store.InMemory.Update(ctx, req)
	}
	idOnly := func(task *a2a.Task, event a2a.Event) (*a2a.Task, error) {
		return &a2a.Task{ID: task.ID, ContextID: task.ContextID}, nil
	}
	m, err := NewManager(store, task.TaskInfo(), store.MustGet(t, task.ID), nil, taskstore.NewPartialUpdateMaterializer(idOnly))
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}

	mustProcess(t, m, a2a.NewArtifactEvent(task, a2a.NewTextPart("foo")))
	mustProcess(t, m, a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, nil))
	mustProcess(t, m, a2a.NewStatusUpdateEvent(task, a2a.TaskStateCompleted, nil))

	if len(requests) != 3 {
		t.Fatalf("store.Update() called %d times, want 3", len(requests))
	}
	if diff := cmp.Diff(task, requests[0].PrevTask); diff != "" {
		t.Fatalf("store.Update() wrong first PrevTask (-want +got) diff = %s", diff)
	}
	for i := 1; i < len(requests); i++ {
		if requests[i].PrevTask != requests[i-1].Task {
			t.Fatalf("store.Update() PrevTask = %v, want previous update Task %v", requests[i].PrevTask, requests[i-1].Task)
		}
	}
}

func TestManager_PartialMaterializer_CancelationRetryUsesStoredTask(t *testing.T) {
	t.Parallel()
	task := newSubmittedTask()
	store := testutil.NewTestTaskStore().WithTasks(t, task)
	var inputs []*a2a.Task
	idOnly := func(task *a2a.Task, event a2a.Event) (*a2a.Task, error) {
		inputs = append(inputs, task)
		return &a2a.Task{ID: task.ID, ContextID: task.ContextID}, nil
	}
	m, err := NewManager(store, task.TaskInfo(), store.MustGet(t, task.ID), nil, taskstore.NewPartialUpdateMaterializer(idOnly))
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	concurrentTask := &a2a.Task{
		ID:         task.ID,
		ContextID:  task.ContextID,
		Status:     a2a.TaskStatus{State: a2a.TaskStateWorking},
		Metadata:   map[string]any{"foo": "bar"},
		Generation: 7,
	}
	conflicted := false
	store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
		if conflicted {
			return store.InMemory.Update(ctx, req)
		}
		conflicted = true
		if _, err := store.InMemory.Update(ctx, &taskstore.UpdateRequest{Task: concurrentTask}); err != nil {
			return taskstore.TaskVersionMissing, err
		}
		return taskstore.TaskVersionMissing, taskstore.ErrConcurrentModification
	}

	mustProcess(t, m, a2a.NewStatusUpdateEvent(task, a2a.TaskStateCanceled, nil))

	wantInputs := []*a2a.Task{task, concurrentTask}
	if diff := cmp.Diff(wantInputs, inputs); diff != "" {
		t.Fatalf("materializer.ApplyUpdate() wrong input tasks (-want +got) diff = %s", diff)
	}
	if got := store.MustGet(t, task.ID).Task.Generation; got != concurrentTask.Generation+1 {
		t.Fatalf("store.Get() Generation = %d, want %d", got, concurrentTask.Generation+1)
	}
}

func generationOf(event a2a.Event) a2a.TaskGeneration {
	switch v := event.(type) {
	case *a2a.Task:
		return v.Generation
	case *a2a.TaskStatusUpdateEvent:
		return v.Generation
	case *a2a.TaskArtifactUpdateEvent:
		return v.Generation
	}
	return 0
}

func TestManager_AssignsGenerations(t *testing.T) {
	t.Parallel()
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))
	task := newSubmittedTask()
	task.History = []*a2a.Message{msg}
	store := testutil.NewTestTaskStore()
	m, err := NewManager(store, task.TaskInfo(), nil, msg, taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate))
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	artifact := a2a.NewArtifactEvent(task, a2a.NewTextPart("foo"))
	chunk := a2a.NewArtifactUpdateEvent(task, artifact.Artifact.ID, a2a.NewTextPart("bar"))
	chunk.LastChunk = true
	events := []a2a.Event{
		task,
		a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, nil),
		artifact,
		chunk,
		a2a.NewStatusUpdateEvent(task, a2a.TaskStateCompleted, nil),
	}

	var got []a2a.TaskGeneration
	for _, event := range events {
		emitted, _, err := m.Process(t.Context(), event)
		if err != nil {
			t.Fatalf("m.Process() error = %v, want nil", err)
		}
		got = append(got, generationOf(emitted))
	}

	if diff := cmp.Diff([]a2a.TaskGeneration{1, 2, 3, 4, 5}, got); diff != "" {
		t.Fatalf("m.Process() wrong event generations (-want +got) diff = %s", diff)
	}
	for _, event := range events[1:] {
		if generationOf(event) != 0 {
			t.Fatalf("m.Process() modified the agent event %v", event)
		}
	}
	want := &a2a.Task{
		ID:        task.ID,
		ContextID: task.ContextID,
		Status:    a2a.TaskStatus{State: a2a.TaskStateCompleted},
		History:   []*a2a.Message{msg},
		Artifacts: []*a2a.Artifact{
			{ID: artifact.Artifact.ID, Parts: makeTextParts("foo", "bar"), StartGeneration: 3, EndGeneration: 4, Role: a2a.RoleAgent},
		},
		Generation: 5,
		Timeline: []*a2a.TimelineEntry{
			{Message: msg, Generation: 1},
			{Status: &a2a.TaskStatus{State: a2a.TaskStateWorking}, Generation: 2},
			{Status: &a2a.TaskStatus{State: a2a.TaskStateCompleted}, Generation: 5},
		},
	}
	ignoreTime := []cmp.Option{
		cmpopts.IgnoreFields(a2a.Task{}, "UpdatedAt", "CreatedAt"),
		cmpopts.IgnoreFields(a2a.Artifact{}, "UpdatedAt"),
		cmpopts.IgnoreFields(a2a.TimelineEntry{}, "Timestamp"),
		cmpopts.IgnoreFields(a2a.TaskStatus{}, "Timestamp"),
	}
	if diff := cmp.Diff(want, store.MustGet(t, task.ID).Task, ignoreTime...); diff != "" {
		t.Fatalf("store.Get() wrong task (-want +got) diff = %s", diff)
	}
}

func TestManager_ArtifactReplacementPreservesStartGeneration(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name         string
		materializer taskstore.UpdateMaterializer
		client       bool
	}{
		{name: "agent, full materializer", materializer: taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate)},
		{name: "agent, no-op materializer", materializer: taskstore.NewNoOpUpdateMaterializer()},
		{name: "client batch, no-op materializer", materializer: taskstore.NewNoOpUpdateMaterializer(), client: true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task := newSubmittedTask()
			store := testutil.NewTestTaskStore().WithTasks(t, task)
			var stored a2a.Event
			store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
				stored = req.Event
				return store.InMemory.Update(ctx, req)
			}
			store.UpdateBatchFunc = func(ctx context.Context, reqs []*taskstore.UpdateRequest) ([]taskstore.TaskVersion, error) {
				stored = reqs[len(reqs)-1].Event
				return store.InMemory.UpdateBatch(ctx, reqs)
			}
			m, err := NewManager(store, task.TaskInfo(), store.MustGet(t, task.ID), nil, tc.materializer)
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}
			created := a2a.NewArtifactEvent(task, a2a.NewTextPart("v1"))
			mustProcess(t, m, created)

			update := &a2a.TaskArtifactUpdateEvent{
				TaskID:    task.ID,
				ContextID: task.ContextID,
				Artifact:  &a2a.Artifact{ID: created.Artifact.ID, Parts: makeTextParts("v2")},
			}
			var emitted a2a.Event
			if tc.client {
				var recorded []RecordedUpdate
				recorded, err = m.AppendClientInput(t.Context(), a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")), []*a2a.TaskArtifactUpdateEvent{update})
				if err == nil {
					emitted = recorded[len(recorded)-1].Event
				}
			} else {
				emitted, _, err = m.Process(t.Context(), update)
			}
			if err != nil {
				t.Fatalf("replace error = %v, want nil", err)
			}

			for name, ev := range map[string]a2a.Event{"emitted": emitted, "UpdateRequest.Event": stored} {
				got := ev.(*a2a.TaskArtifactUpdateEvent)
				if got.Artifact.StartGeneration != 1 || got.Artifact.EndGeneration != got.Generation {
					t.Fatalf("%s artifact generations = (%d, %d), want (1, %d)", name, got.Artifact.StartGeneration, got.Artifact.EndGeneration, got.Generation)
				}
			}
		})
	}
}

func TestManager_Timestamps(t *testing.T) {
	t.Parallel()
	task := newSubmittedTask()
	m, store := newUpdater(t, task)

	created, _, err := m.Process(t.Context(), task)
	if err != nil {
		t.Fatalf("m.Process() error = %v, want nil", err)
	}
	createdAt := created.(*a2a.Task).CreatedAt
	if createdAt == nil {
		t.Fatal("m.Process() CreatedAt = nil, want set")
	}

	agentTime := createdAt.Add(-time.Hour)
	emitted, _, err := m.Process(t.Context(), &a2a.TaskStatusUpdateEvent{
		TaskID: task.ID, ContextID: task.ContextID,
		Status: a2a.TaskStatus{State: a2a.TaskStateWorking, Timestamp: &agentTime},
	})
	if err != nil {
		t.Fatalf("m.Process() error = %v, want nil", err)
	}
	if diff := cmp.Diff(createdAt, emitted.(*a2a.TaskStatusUpdateEvent).Timestamp); diff != "" {
		t.Fatalf("m.Process() event Timestamp earlier than task UpdatedAt (-want +got) diff = %s", diff)
	}
	if diff := cmp.Diff(createdAt, store.MustGet(t, task.ID).Task.UpdatedAt); diff != "" {
		t.Fatalf("store.Get() UpdatedAt decreased (-want +got) diff = %s", diff)
	}

	emitted, _, err = m.Process(t.Context(), &a2a.TaskStatusUpdateEvent{
		TaskID: task.ID, ContextID: task.ContextID,
		Status: a2a.TaskStatus{State: a2a.TaskStateWorking},
	})
	if err != nil {
		t.Fatalf("m.Process() error = %v, want nil", err)
	}
	status := emitted.(*a2a.TaskStatusUpdateEvent)
	if status.Timestamp == nil || status.Status.Timestamp == nil || !status.Status.Timestamp.Equal(status.Timestamp.Time) {
		t.Fatalf("m.Process() Timestamp = %v, Status.Timestamp = %v, want set and equal", status.Timestamp, status.Status.Timestamp)
	}
	if diff := cmp.Diff(status.Timestamp, store.MustGet(t, task.ID).Task.UpdatedAt); diff != "" {
		t.Fatalf("store.Get() wrong UpdatedAt (-want +got) diff = %s", diff)
	}

	eventTime := &a2a.Timestamp{Time: status.Timestamp.Add(time.Second)}
	emitted, _, err = m.Process(t.Context(), &a2a.TaskStatusUpdateEvent{
		TaskID: task.ID, ContextID: task.ContextID,
		Status:    a2a.TaskStatus{State: a2a.TaskStateWorking, Timestamp: &agentTime},
		Timestamp: eventTime,
	})
	if err != nil {
		t.Fatalf("m.Process() error = %v, want nil", err)
	}
	status = emitted.(*a2a.TaskStatusUpdateEvent)
	if diff := cmp.Diff(eventTime, status.Timestamp); diff != "" {
		t.Fatalf("m.Process() wrong event Timestamp (-want +got) diff = %s", diff)
	}
	if diff := cmp.Diff(&eventTime.Time, status.Status.Timestamp); diff != "" {
		t.Fatalf("m.Process() wrong Status.Timestamp (-want +got) diff = %s", diff)
	}

	emitted, _, err = m.Process(t.Context(), &a2a.TaskArtifactUpdateEvent{
		TaskID: task.ID, ContextID: task.ContextID,
		Artifact: &a2a.Artifact{ID: "a", Parts: makeTextParts("x"), UpdatedAt: &a2a.Timestamp{Time: agentTime}},
	})
	if err != nil {
		t.Fatalf("m.Process() error = %v, want nil", err)
	}
	if diff := cmp.Diff(eventTime, emitted.(*a2a.TaskArtifactUpdateEvent).Artifact.UpdatedAt); diff != "" {
		t.Fatalf("m.Process() artifact UpdatedAt earlier than task UpdatedAt (-want +got) diff = %s", diff)
	}
	if diff := cmp.Diff(eventTime, store.MustGet(t, task.ID).Task.UpdatedAt); diff != "" {
		t.Fatalf("store.Get() wrong UpdatedAt (-want +got) diff = %s", diff)
	}
}

func TestManager_TaskSnapshotGenerations(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name         string
		store        *testutil.TestTaskStore
		materializer taskstore.UpdateMaterializer
	}{
		{
			name:         "full materializer",
			store:        testutil.NewTestTaskStore(),
			materializer: taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate),
		},
		{
			name:         "partial materializer",
			store:        withEventFolding(testutil.NewTestTaskStore()),
			materializer: taskstore.NewNoOpUpdateMaterializer(),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task := newSubmittedTask()
			agentTime := &a2a.Timestamp{Time: time.Now().Add(-time.Hour)}
			task.CreatedAt, task.UpdatedAt = agentTime, agentTime
			task.Status.Message = a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("on it"))
			task.Artifacts = []*a2a.Artifact{{ID: "a", Parts: makeTextParts("x"), StartGeneration: 7, EndGeneration: 7}}
			request := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))
			m, err := NewManager(tc.store, task.TaskInfo(), nil, request, tc.materializer)
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}

			created, _, err := m.Process(t.Context(), task)
			if err != nil {
				t.Fatalf("m.Process() error = %v, want nil", err)
			}
			createdTask := created.(*a2a.Task)
			if !createdTask.CreatedAt.After(agentTime.Time) || !createdTask.UpdatedAt.Equal(*createdTask.CreatedAt) || !createdTask.Status.Timestamp.Equal(createdTask.CreatedAt.Time) {
				t.Fatalf("m.Process() CreatedAt = %v, UpdatedAt = %v, Status.Timestamp = %v, want server time", createdTask.CreatedAt, createdTask.UpdatedAt, createdTask.Status.Timestamp)
			}
			wantArtifacts := []*a2a.Artifact{{ID: "a", Parts: makeTextParts("x"), StartGeneration: 1, EndGeneration: 1, Role: a2a.RoleAgent}}
			if diff := cmp.Diff(wantArtifacts, createdTask.Artifacts, cmpopts.IgnoreFields(a2a.Artifact{}, "UpdatedAt")); diff != "" {
				t.Fatalf("m.Process() wrong Artifacts (-want +got) diff = %s", diff)
			}

			followUp, err := NewManager(tc.store, task.TaskInfo(), tc.store.MustGet(t, task.ID), nil, tc.materializer)
			if err != nil {
				t.Fatalf("NewManager() error = %v", err)
			}
			replacement := *task
			replacement.Status = a2a.TaskStatus{State: a2a.TaskStateCompleted}
			replacement.Timeline = nil
			emitted, _, err := followUp.Process(t.Context(), &replacement)
			if err != nil {
				t.Fatalf("m.Process() error = %v, want nil", err)
			}
			got := tc.store.MustGet(t, task.ID).Task
			if diff := cmp.Diff(got, emitted); diff != "" {
				t.Fatalf("m.Process() emitted task differs from stored (-stored +emitted) diff = %s", diff)
			}
			if got.Generation != 2 {
				t.Fatalf("store.Get() Generation = %d, want 2", got.Generation)
			}
			if diff := cmp.Diff(createdTask.Timeline, got.Timeline); diff != "" {
				t.Fatalf("store.Get() wrong Timeline (-want +got) diff = %s", diff)
			}
			if diff := cmp.Diff(createdTask.CreatedAt, got.CreatedAt); diff != "" {
				t.Fatalf("store.Get() CreatedAt changed (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestManager_AppendMessage(t *testing.T) {
	testCases := []struct {
		name    string
		godebug string
	}{
		{name: "message update event"},
		{name: "message for nomessageupdateevent=1", godebug: "nomessageupdateevent=1"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("A2AGODEBUG", tc.godebug)
			task := newSubmittedTask()
			task.Generation, task.UpdatedAt = 1, &a2a.Timestamp{Time: time.Now().Add(time.Hour).UTC()}
			m, store := newUpdaterWithStoredTask(t, task)
			var gotStoreEvent a2a.Event
			store.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
				gotStoreEvent = req.Event
				return store.InMemory.Update(ctx, req)
			}
			msg := a2a.NewMessageForTask(a2a.MessageRoleUser, task, a2a.NewTextPart("hi"))

			emitted, _, err := m.AppendMessage(t.Context(), msg)
			if err != nil {
				t.Fatalf("m.AppendMessage() error = %v, want nil", err)
			}

			wantEvent := &a2a.TaskMessageUpdateEvent{TaskID: task.ID, ContextID: task.ContextID, Message: msg, Generation: 2, Timestamp: task.UpdatedAt}
			if diff := cmp.Diff(wantEvent, emitted); diff != "" {
				t.Fatalf("m.AppendMessage() wrong result (-want +got) diff = %s", diff)
			}
			var wantStoreEvent a2a.Event = wantEvent
			if tc.godebug != "" {
				wantStoreEvent = msg
			}
			if diff := cmp.Diff(wantStoreEvent, gotStoreEvent); diff != "" {
				t.Fatalf("store.Update() wrong event (-want +got) diff = %s", diff)
			}
			want := *task
			want.History = []*a2a.Message{msg}
			want.Generation = 2
			want.Timeline = []*a2a.TimelineEntry{{Message: msg, Generation: 2, Timestamp: task.UpdatedAt}}
			if diff := cmp.Diff(&want, store.MustGet(t, task.ID).Task); diff != "" {
				t.Fatalf("store.Get() wrong task (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestManager_MidStreamTask(t *testing.T) {
	testCases := []struct {
		name    string
		godebug string
		first   bool
		state   a2a.TaskState
		wantErr error
	}{
		{name: "first event", first: true},
		{name: "after first event", wantErr: a2a.ErrInvalidAgentResponse},
		{name: "canceled task after first event", state: a2a.TaskStateCanceled},
		{name: "after first event for midstreamtask=1", godebug: "midstreamtask=1"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("A2AGODEBUG", tc.godebug)
			task := newSubmittedTask()
			m, _ := newUpdaterWithStoredTask(t, task)
			if !tc.first {
				mustProcess(t, m, a2a.NewStatusUpdateEvent(task, a2a.TaskStateWorking, nil))
			}

			next := *task
			if tc.state != "" {
				next.Status.State = tc.state
			}
			_, _, err := m.Process(t.Context(), &next)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("m.Process() error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestManager_ArtifactRole(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name        string
		initialRole a2a.Role
		append      bool
		wantRole    a2a.Role
	}{
		{name: "new agent artifact", wantRole: a2a.RoleAgent},
		{name: "append preserves user role", initialRole: a2a.RoleUser, append: true, wantRole: a2a.RoleUser},
		{name: "replace preserves user role", initialRole: a2a.RoleUser, append: false, wantRole: a2a.RoleUser},
		{name: "append upgrades unspecified role to agent", initialRole: a2a.RoleUnspecified, append: true, wantRole: a2a.RoleAgent},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			task := newSubmittedTask()
			if tc.name != "new agent artifact" {
				task.Artifacts = []*a2a.Artifact{{ID: "a", Parts: makeTextParts("x"), Role: tc.initialRole}}
			}
			m, store := newUpdaterWithStoredTask(t, task)

			emitted, _, err := m.Process(t.Context(), &a2a.TaskArtifactUpdateEvent{
				TaskID:    task.ID,
				ContextID: task.ContextID,
				Append:    tc.append,
				Artifact:  &a2a.Artifact{ID: "a", Parts: makeTextParts("y")},
			})
			if err != nil {
				t.Fatalf("m.Process() error = %v, want nil", err)
			}
			gotEmitted := emitted.(*a2a.TaskArtifactUpdateEvent).Artifact.Role
			if gotEmitted != tc.wantRole {
				t.Fatalf("emitted Artifact.Role = %q, want %q", gotEmitted, tc.wantRole)
			}
			gotStored := store.MustGet(t, task.ID).Task.Artifacts[0].Role
			if gotStored != tc.wantRole {
				t.Fatalf("stored Artifact.Role = %q, want %q", gotStored, tc.wantRole)
			}
		})
	}
}

func TestManager_InitialClientArtifacts(t *testing.T) {
	t.Parallel()

	for _, terminal := range []bool{false, true} {
		name := "submitted"
		if terminal {
			name = "terminal on creation"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			task := newSubmittedTask()
			if terminal {
				task.Status.State = a2a.TaskStateCompleted
			}
			msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))
			initial := []*a2a.TaskArtifactUpdateEvent{
				{Artifact: &a2a.Artifact{ID: "u1", Parts: makeTextParts("a")}, Generation: 99},
				{Append: true, LastChunk: true, Artifact: &a2a.Artifact{ID: "u1", Parts: makeTextParts("b")}, Generation: 100},
			}
			store := testutil.NewTestTaskStore()
			m, err := NewManager(store, task.TaskInfo(), nil, msg, taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate), WithInitialArtifacts(initial))
			if err != nil {
				t.Fatalf("NewManager() error = %v, want nil", err)
			}

			emitted, _, err := m.Process(t.Context(), task)
			if err != nil {
				t.Fatalf("m.Process() error = %v, want nil", err)
			}
			got := emitted.(*a2a.Task)
			if got.Generation != 3 {
				t.Fatalf("created Task.Generation = %d, want 3", got.Generation)
			}
			wantArtifacts := []*a2a.Artifact{{ID: "u1", Parts: makeTextParts("a", "b"), StartGeneration: 2, EndGeneration: 3, Role: a2a.RoleUser}}
			if diff := cmp.Diff(wantArtifacts, got.Artifacts, cmpopts.IgnoreFields(a2a.Artifact{}, "UpdatedAt")); diff != "" {
				t.Fatalf("created Task.Artifacts mismatch (-want +got) diff = %s", diff)
			}
			if got.Artifacts[0].UpdatedAt == nil {
				t.Fatal("created Task.Artifacts[0].UpdatedAt = nil, want non-nil")
			}
		})
	}

	t.Run("agent initial artifact colliding with user artifact respects collaboration policy", func(t *testing.T) {
		t.Parallel()
		for _, disallow := range []bool{false, true} {
			task := newSubmittedTask()
			task.Artifacts = []*a2a.Artifact{{ID: "u1", Parts: makeTextParts("agent-edit")}}
			initial := []*a2a.TaskArtifactUpdateEvent{{Artifact: &a2a.Artifact{ID: "u1", Parts: makeTextParts("user-init")}}}
			m, err := NewManager(testutil.NewTestTaskStore(), task.TaskInfo(), nil, nil, taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate), WithInitialArtifacts(initial), WithDisallowCollaboration(disallow))
			if err != nil {
				t.Fatalf("NewManager() error = %v, want nil", err)
			}
			emitted, _, err := m.Process(t.Context(), task)
			if disallow {
				if !errors.Is(err, a2a.ErrInvalidAgentResponse) {
					t.Fatalf("m.Process(disallow=true) error = %v, want %v", err, a2a.ErrInvalidAgentResponse)
				}
				continue
			}
			if err != nil {
				t.Fatalf("m.Process(disallow=false) error = %v, want nil", err)
			}
			got := emitted.(*a2a.Task)
			if got.Generation != 3 || got.Artifacts[0].Role != a2a.RoleUser {
				t.Fatalf("created task gen=%d role=%q, want gen=3 role=ROLE_USER", got.Generation, got.Artifacts[0].Role)
			}
		}
	})
}

func TestManager_ArtifactCollaboration(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name         string
		disallow     bool
		clientUpdate bool
		initialRole  a2a.Role
		append       bool
		materializer func() taskstore.UpdateMaterializer
		wantErr      error
		wantRole     a2a.Role
	}{
		{
			name:         "client replaces agent artifact when allowed",
			clientUpdate: true,
			initialRole:  a2a.RoleAgent,
			materializer: func() taskstore.UpdateMaterializer {
				return taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate)
			},
			wantRole: a2a.RoleAgent,
		},
		{
			name:         "client update to agent artifact rejected when disallowed",
			disallow:     true,
			clientUpdate: true,
			initialRole:  a2a.RoleAgent,
			materializer: func() taskstore.UpdateMaterializer { return taskstore.NewNoOpUpdateMaterializer() },
			wantErr:      a2a.ErrInvalidParams,
		},
		{
			name:         "agent update to user artifact rejected when disallowed",
			disallow:     true,
			clientUpdate: false,
			initialRole:  a2a.RoleUser,
			materializer: func() taskstore.UpdateMaterializer { return taskstore.NewNoOpUpdateMaterializer() },
			wantErr:      a2a.ErrInvalidAgentResponse,
		},
		{
			name:         "client appends to missing artifact returns ErrInvalidParams",
			clientUpdate: true,
			append:       true,
			materializer: func() taskstore.UpdateMaterializer {
				return taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate)
			},
			wantErr: a2a.ErrInvalidParams,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			task := newSubmittedTask()
			if tc.initialRole != "" {
				task.Artifacts = []*a2a.Artifact{{ID: "a1", Parts: makeTextParts("x"), Role: tc.initialRole}}
			}
			store := testutil.NewTestTaskStore().WithTasks(t, task)
			m, err := NewManager(store, task.TaskInfo(), store.MustGet(t, task.ID), nil, tc.materializer(), WithDisallowCollaboration(tc.disallow))
			if err != nil {
				t.Fatalf("NewManager() error = %v, want nil", err)
			}

			ev := &a2a.TaskArtifactUpdateEvent{
				TaskID:    task.ID,
				ContextID: task.ContextID,
				Append:    tc.append,
				Artifact:  &a2a.Artifact{ID: "a1", Parts: makeTextParts("y")},
			}
			var emitted *a2a.TaskArtifactUpdateEvent
			if tc.clientUpdate {
				emitted, _, err = m.AppendArtifactUpdate(t.Context(), ev)
			} else {
				var raw a2a.Event
				raw, _, err = m.Process(t.Context(), ev)
				if raw != nil {
					emitted = raw.(*a2a.TaskArtifactUpdateEvent)
				}
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("update error = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && emitted.Artifact.Role != tc.wantRole {
				t.Fatalf("emitted Artifact.Role = %q, want %q", emitted.Artifact.Role, tc.wantRole)
			}
		})
	}
}

func TestValidateClientArtifacts(t *testing.T) {
	t.Parallel()

	existing := &a2a.Task{Artifacts: []*a2a.Artifact{{ID: "agent-art", Parts: makeTextParts("x"), Role: a2a.RoleAgent}}}
	tests := []struct {
		name     string
		task     *a2a.Task
		updates  []*a2a.TaskArtifactUpdateEvent
		disallow bool
		wantErr  error
	}{
		{
			name: "create then append in same batch on new task",
			updates: []*a2a.TaskArtifactUpdateEvent{
				{Artifact: &a2a.Artifact{ID: "u1", Parts: makeTextParts("a")}},
				{Append: true, Artifact: &a2a.Artifact{ID: "u1", Parts: makeTextParts("b")}},
			},
		},
		{
			name:    "append to missing artifact on new task",
			updates: []*a2a.TaskArtifactUpdateEvent{{Append: true, Artifact: &a2a.Artifact{ID: "u1", Parts: makeTextParts("a")}}},
			wantErr: a2a.ErrInvalidParams,
		},
		{
			name:     "disallowed update to agent artifact fails batch",
			task:     existing,
			disallow: true,
			updates: []*a2a.TaskArtifactUpdateEvent{
				{Artifact: &a2a.Artifact{ID: "u1", Parts: makeTextParts("ok")}},
				{Artifact: &a2a.Artifact{ID: "agent-art", Parts: makeTextParts("bad")}},
			},
			wantErr: a2a.ErrInvalidParams,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := ValidateClientArtifacts(tc.task, tc.updates, tc.disallow); !errors.Is(err, tc.wantErr) {
				t.Fatalf("ValidateClientArtifacts() error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestManager_AppendClientInput(t *testing.T) {
	t.Parallel()
	fullMat := func() taskstore.UpdateMaterializer {
		return taskstore.NewFullUpdateMaterializer(a2aevent.ApplyShallowUpdate)
	}

	tests := []struct {
		name         string
		materializer func() taskstore.UpdateMaterializer
		plainStore   bool
		batchErr     error
		wantBatch    bool
	}{
		{name: "full materializer batch", materializer: fullMat, wantBatch: true},
		{name: "noop materializer batch", materializer: taskstore.NewNoOpUpdateMaterializer, wantBatch: true},
		{name: "batch error keeps manager unchanged", materializer: fullMat, batchErr: taskstore.ErrConcurrentModification, wantBatch: true},
		{name: "non-BatchUpdater falls back to Update", materializer: fullMat, plainStore: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task := newSubmittedTask()
			task.Generation = 1
			inner := testutil.NewTestTaskStore().WithTasks(t, task)
			var batchReqs []*taskstore.UpdateRequest
			var updateCalls int
			inner.UpdateFunc = func(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
				updateCalls++
				return inner.InMemory.Update(ctx, req)
			}
			inner.UpdateBatchFunc = func(ctx context.Context, updates []*taskstore.UpdateRequest) ([]taskstore.TaskVersion, error) {
				batchReqs = updates
				if tc.batchErr != nil {
					return nil, tc.batchErr
				}
				return inner.InMemory.UpdateBatch(ctx, updates)
			}

			var store taskstore.Store = inner
			if tc.plainStore {
				store = struct{ taskstore.Store }{inner}
			}
			m, err := NewManager(store, task.TaskInfo(), inner.MustGet(t, task.ID), nil, tc.materializer())
			if err != nil {
				t.Fatalf("NewManager() error = %v, want nil", err)
			}
			msg := a2a.NewMessageForTask(a2a.MessageRoleUser, task, a2a.NewTextPart("hi"))
			art := &a2a.TaskArtifactUpdateEvent{Artifact: &a2a.Artifact{ID: "a1", Parts: makeTextParts("chunk")}}
			recorded, err := m.AppendClientInput(t.Context(), msg, []*a2a.TaskArtifactUpdateEvent{art})
			if !errors.Is(err, tc.batchErr) {
				t.Fatalf("Manager.AppendClientInput() error = %v, want %v", err, tc.batchErr)
			}
			if tc.batchErr != nil {
				snap, ok := m.InMemorySnapshot()
				if !ok || snap.Task.Generation != 1 || len(snap.Task.Artifacts) != 0 {
					t.Fatalf("InMemorySnapshot() = (%+v, %v), want gen=1 and 0 artifacts", snap, ok)
				}
				if _, _, err := m.AppendArtifactUpdate(t.Context(), &a2a.TaskArtifactUpdateEvent{Append: true, Artifact: &a2a.Artifact{ID: "a1", Parts: makeTextParts("more")}}); !errors.Is(err, a2a.ErrInvalidParams) {
					t.Fatalf("Manager.AppendArtifactUpdate(append=true) error = %v, want %v", err, a2a.ErrInvalidParams)
				}
				return
			}
			if len(recorded) != 2 || recorded[0].Version >= recorded[1].Version {
				t.Fatalf("recorded = %+v, want 2 updates with increasing versions", recorded)
			}
			if tc.wantBatch {
				if len(batchReqs) != 2 || batchReqs[0].PrevVersion == taskstore.TaskVersionMissing || batchReqs[1].PrevVersion != taskstore.TaskVersionMissing || batchReqs[1].PrevTask != batchReqs[0].Task {
					t.Fatalf("unexpected batchReqs = %+v", batchReqs)
				}
			} else if updateCalls != 2 {
				t.Fatalf("updateCalls = %d, want 2", updateCalls)
			}
		})
	}
}
