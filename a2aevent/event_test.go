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

package a2aevent_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

var modes = []struct {
	suffix      string
	applyUpdate func(*a2a.Task, a2a.Event) (*a2a.Task, error)
}{
	{suffix: "", applyUpdate: a2aevent.ApplyUpdate},
	{suffix: "_shallow", applyUpdate: a2aevent.ApplyShallowUpdate},
}

func TestApplyUpdate(t *testing.T) {
	t.Parallel()
	tip, ti := newTestTaskInfo()

	testCases := []struct {
		name           string
		base           *a2a.Task
		event          a2a.Event
		want           *a2a.Task
		wantErrContain string
	}{
		{
			name:           "message cannot be applied",
			base:           newTask(tip, a2a.TaskStateWorking),
			event:          a2a.NewMessageForTask(a2a.MessageRoleAgent, tip, a2a.NewTextPart("hi")),
			wantErrContain: "only user messages can be applied",
		},
		{
			name:           "message without role cannot be applied",
			base:           newTask(tip, a2a.TaskStateWorking),
			event:          a2a.NewMessageForTask(a2a.MessageRoleUnspecified, tip, a2a.NewTextPart("hi")),
			wantErrContain: "only user messages can be applied",
		},
		{
			name:           "agent message update cannot be applied",
			base:           newTask(tip, a2a.TaskStateWorking),
			event:          a2a.NewMessageUpdateEvent(tip, a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("hi"))),
			wantErrContain: "only user messages can be applied",
		},
		{
			name:           "completed task rejects messages",
			base:           newTask(tip, a2a.TaskStateCompleted),
			event:          a2a.NewMessageForTask(a2a.MessageRoleUser, tip, a2a.NewTextPart("hi")),
			wantErrContain: "state updates are not allowed",
		},
		{
			name: "message task ID mismatch",
			base: newTask(tip, a2a.TaskStateWorking),
			event: &a2a.Message{
				ID: "m1", Role: a2a.MessageRoleUser, Parts: makeTextParts("hi"),
				TaskID: ti.TaskID + "++", ContextID: ti.ContextID,
			},
			wantErrContain: "task IDs don't match",
		},
		{
			name: "message context ID mismatch",
			base: newTask(tip, a2a.TaskStateWorking),
			event: &a2a.Message{
				ID: "m1", Role: a2a.MessageRoleUser, Parts: makeTextParts("hi"),
				TaskID: ti.TaskID, ContextID: ti.ContextID + "++",
			},
			wantErrContain: "context IDs don't match",
		},
		{
			name:           "completed task rejects updates",
			base:           newTask(tip, a2a.TaskStateCompleted),
			event:          a2a.NewStatusUpdateEvent(tip, a2a.TaskStateWorking, nil),
			wantErrContain: "state updates are not allowed",
		},
		{
			name:           "canceled task rejects updates",
			base:           newTask(tip, a2a.TaskStateCanceled),
			event:          a2a.NewStatusUpdateEvent(tip, a2a.TaskStateWorking, nil),
			wantErrContain: "state updates are not allowed",
		},
		{
			name:           "failed task rejects updates",
			base:           newTask(tip, a2a.TaskStateFailed),
			event:          a2a.NewStatusUpdateEvent(tip, a2a.TaskStateWorking, nil),
			wantErrContain: "state updates are not allowed",
		},
		{
			name:           "rejected task rejects updates",
			base:           newTask(tip, a2a.TaskStateRejected),
			event:          a2a.NewStatusUpdateEvent(tip, a2a.TaskStateWorking, nil),
			wantErrContain: "state updates are not allowed",
		},
		{
			name: "task ID mismatch",
			base: newTask(tip, a2a.TaskStateWorking),
			event: &a2a.TaskStatusUpdateEvent{
				TaskID: ti.TaskID + "++", ContextID: ti.ContextID,
				Status: a2a.TaskStatus{State: a2a.TaskStateWorking},
			},
			wantErrContain: "task IDs don't match",
		},
		{
			name: "context ID mismatch",
			base: newTask(tip, a2a.TaskStateWorking),
			event: &a2a.TaskStatusUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID + "++",
				Status: a2a.TaskStatus{State: a2a.TaskStateWorking},
			},
			wantErrContain: "context IDs don't match",
		},
		{
			name:  "task event replaces state entirely",
			base:  newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{ID: "a1", Parts: makeTextParts("Hello")}),
			event: newTask(tip, a2a.TaskStateInputRequired, &a2a.Artifact{ID: "a2", Parts: makeTextParts("World!")}),
			want:  newTask(tip, a2a.TaskStateInputRequired, &a2a.Artifact{ID: "a2", Parts: makeTextParts("World!")}),
		},
	}

	for _, mode := range modes {
		for _, tc := range testCases {
			t.Run(tc.name+mode.suffix, func(t *testing.T) {
				t.Parallel()

				before, err := utils.DeepCopy(tc.base)
				if err != nil {
					t.Fatalf("utils.DeepCopy() error = %v, want nil", err)
				}

				got, err := mode.applyUpdate(tc.base, tc.event)
				if tc.wantErrContain != "" {
					if err == nil {
						t.Fatalf("applyUpdateFn() error = nil, want error")
					}
					if !strings.Contains(err.Error(), tc.wantErrContain) {
						t.Fatalf("applyUpdateFn() error = %v, want msg containing %q", err, tc.wantErrContain)
					}
					if diff := cmp.Diff(tc.base, before); diff != "" { // input modified
						t.Fatalf("input task was mutated (-before +after) diff = %s", diff)
					}
					return
				}

				if err != nil {
					t.Fatalf("applyUpdateFn() error = %v, want nil", err)
				}
				if diff := cmp.Diff(tc.want, got); diff != "" {
					t.Fatalf("applyUpdateFn() wrong result (-want +got) diff = %s", diff)
				}
				if diff := cmp.Diff(before, tc.base); diff != "" { // input modified
					t.Fatalf("input task was mutated (-before +after) diff = %s", diff)
				}
			})
		}
	}
}

func TestApplyUpdate_ArtifactUpdate(t *testing.T) {
	t.Parallel()

	tip, ti := newTestTaskInfo()

	testCases := []struct {
		name    string
		base    *a2a.Task
		event   *a2a.TaskArtifactUpdateEvent
		want    *a2a.Task
		wantErr bool
	}{
		{
			name: "new artifact",
			base: newTask(ti, a2a.TaskStateWorking),
			event: &a2a.TaskArtifactUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Artifact: &a2a.Artifact{ID: "a1", Parts: makeTextParts("Hello")},
			},
			want: newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{ID: "a1", Parts: makeTextParts("Hello")}),
		},
		{
			name: "append new artifacts",
			base: newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{ID: "a1", Parts: makeTextParts("Hello")}),
			event: &a2a.TaskArtifactUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Artifact: &a2a.Artifact{ID: "a2", Parts: makeTextParts("World")},
			},
			want: newTask(
				tip,
				a2a.TaskStateWorking,
				&a2a.Artifact{ID: "a1", Parts: makeTextParts("Hello")},
				&a2a.Artifact{ID: "a2", Parts: makeTextParts("World")},
			),
		},
		{
			name: "replace artifact",
			base: newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{ID: "a1", Parts: makeTextParts("Hello")}),
			event: &a2a.TaskArtifactUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Artifact: &a2a.Artifact{ID: "a1", Parts: makeTextParts("World")},
			},
			want: newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{ID: "a1", Parts: makeTextParts("World")}),
		},
		{
			name: "append parts",
			base: newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{ID: "a1", Parts: makeTextParts("Hello")}),
			event: &a2a.TaskArtifactUpdateEvent{
				Append: true,
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Artifact: &a2a.Artifact{ID: "a1", Parts: makeTextParts(", world!")},
			},
			want: newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{ID: "a1", Parts: makeTextParts("Hello", ", world!")}),
		},
		{
			name: "append metadata set",
			base: newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{ID: "a1", Parts: makeTextParts("Hel")}),
			event: &a2a.TaskArtifactUpdateEvent{
				Append: true,
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Artifact: &a2a.Artifact{ID: "a1", Parts: makeTextParts("lo"), Metadata: map[string]any{"b": "2"}},
			},
			want: newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{ID: "a1", Parts: makeTextParts("Hel", "lo"), Metadata: map[string]any{"b": "2"}}),
		},
		{
			name: "append metadata update",
			base: newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{
				ID: "a1", Parts: makeTextParts("Hel"), Metadata: map[string]any{"a": "1", "shared": "old"},
			}),
			event: &a2a.TaskArtifactUpdateEvent{
				Append: true,
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Artifact: &a2a.Artifact{ID: "a1", Parts: makeTextParts("lo"), Metadata: map[string]any{"b": "2", "shared": "new"}},
			},
			want: newTask(tip, a2a.TaskStateWorking, &a2a.Artifact{
				ID: "a1", Parts: makeTextParts("Hel", "lo"),
				Metadata: map[string]any{"a": "1", "b": "2", "shared": "new"},
			}),
		},
		{
			name: "append to non-existent artifact fails",
			base: newTask(tip, a2a.TaskStateWorking),
			event: &a2a.TaskArtifactUpdateEvent{
				Append: true,
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Artifact: &a2a.Artifact{ID: "a1", Parts: makeTextParts("Hello")},
			},
			wantErr: true,
		},
		{
			name: "empty artifact fails",
			base: newTask(tip, a2a.TaskStateWorking),
			event: &a2a.TaskArtifactUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Artifact: &a2a.Artifact{ID: "a1"},
			},
			wantErr: true,
		},
	}

	for _, mode := range modes {
		for _, tc := range testCases {
			t.Run(tc.name+mode.suffix, func(t *testing.T) {
				t.Parallel()

				before, err := utils.DeepCopy(tc.base)
				if err != nil {
					t.Fatalf("utils.DeepCopy() error = %v, want nil", err)
				}

				got, err := mode.applyUpdate(tc.base, tc.event)
				if tc.wantErr {
					if err == nil {
						t.Fatalf("applyUpdateFn() error = nil, want error")
					}
					if diff := cmp.Diff(before, tc.base); diff != "" { // input modified
						t.Fatalf("input task was mutated (-before +after) diff = %s", diff)
					}
					return
				}
				if err != nil {
					t.Fatalf("applyUpdateFn() error = %v, want nil", err)
				}
				if diff := cmp.Diff(tc.want, got); diff != "" {
					t.Fatalf("applyUpdateFn() wrong result (-want +got) diff = %s", diff)
				}
				if diff := cmp.Diff(before, tc.base); diff != "" { // input modified
					t.Fatalf("input task was mutated (-before +after) diff = %s", diff)
				}
			})
		}
	}
}

func TestApplyUpdate_StatusUpdate(t *testing.T) {
	t.Parallel()

	tip, ti := newTestTaskInfo()

	statusMessage := &a2a.Message{ID: "m1", Role: a2a.MessageRoleAgent, Parts: makeTextParts("previous")}
	newMessage := &a2a.Message{ID: "m2", Role: a2a.MessageRoleAgent, Parts: makeTextParts("current")}

	testCases := []struct {
		name  string
		base  *a2a.Task
		event *a2a.TaskStatusUpdateEvent
		want  *a2a.Task
	}{
		{
			name:  "state update",
			base:  newTask(tip, a2a.TaskStateWorking),
			event: a2a.NewStatusUpdateEvent(tip, a2a.TaskStateInputRequired, nil),
			want:  newTask(tip, a2a.TaskStateInputRequired),
		},
		{
			name: "message replaced with nil",
			base: &a2a.Task{
				ID: ti.TaskID, ContextID: ti.ContextID,
				Status: a2a.TaskStatus{State: a2a.TaskStateWorking, Message: statusMessage},
			},
			event: a2a.NewStatusUpdateEvent(tip, a2a.TaskStateWorking, nil),
			want: &a2a.Task{
				ID: ti.TaskID, ContextID: ti.ContextID,
				Status:  a2a.TaskStatus{State: a2a.TaskStateWorking},
				History: []*a2a.Message{statusMessage},
			},
		},
		{
			name: "message replaced with message",
			base: &a2a.Task{
				ID: ti.TaskID, ContextID: ti.ContextID,
				Status: a2a.TaskStatus{State: a2a.TaskStateWorking, Message: statusMessage},
			},
			event: a2a.NewStatusUpdateEvent(tip, a2a.TaskStateWorking, newMessage),
			want: &a2a.Task{
				ID: ti.TaskID, ContextID: ti.ContextID,
				Status:  a2a.TaskStatus{State: a2a.TaskStateWorking, Message: newMessage},
				History: []*a2a.Message{statusMessage},
			},
		},
		{
			name: "task metadata set",
			base: newTask(tip, a2a.TaskStateWorking),
			event: &a2a.TaskStatusUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Status:   a2a.TaskStatus{State: a2a.TaskStateWorking},
				Metadata: map[string]any{"b": "2"},
			},
			want: &a2a.Task{
				ID: ti.TaskID, ContextID: ti.ContextID,
				Status:   a2a.TaskStatus{State: a2a.TaskStateWorking},
				Metadata: map[string]any{"b": "2"},
			},
		},
		{
			name: "task metadata updated",
			base: &a2a.Task{
				ID: ti.TaskID, ContextID: ti.ContextID,
				Status:   a2a.TaskStatus{State: a2a.TaskStateWorking},
				Metadata: map[string]any{"a": "1", "shared": "old"},
			},
			event: &a2a.TaskStatusUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Status:   a2a.TaskStatus{State: a2a.TaskStateWorking},
				Metadata: map[string]any{"b": "2", "shared": "new"},
			},
			want: &a2a.Task{
				ID: ti.TaskID, ContextID: ti.ContextID,
				Status:   a2a.TaskStatus{State: a2a.TaskStateWorking},
				Metadata: map[string]any{"a": "1", "b": "2", "shared": "new"},
			},
		},
	}

	for _, mode := range modes {
		for _, tc := range testCases {
			t.Run(tc.name+mode.suffix, func(t *testing.T) {
				t.Parallel()

				before, err := utils.DeepCopy(tc.base)
				if err != nil {
					t.Fatalf("utils.DeepCopy() error = %v, want nil", err)
				}

				got, err := mode.applyUpdate(tc.base, tc.event)
				if err != nil {
					t.Fatalf("applyUpdateFn() error = %v, want nil", err)
				}
				opts := []cmp.Option{cmpopts.IgnoreFields(a2a.TaskStatus{}, "Timestamp")}
				if diff := cmp.Diff(tc.want, got, opts...); diff != "" {
					t.Fatalf("applyUpdateFn() wrong result (-want +got) diff = %s", diff)
				}
				if diff := cmp.Diff(before, tc.base, opts...); diff != "" {
					t.Fatalf("input task was mutated (-before +after) diff = %s", diff)
				}
			})
		}
	}
}

func TestApplyUpdate_GenerationFields(t *testing.T) {
	t.Parallel()

	_, ti := newTestTaskInfo()
	ts1 := &a2a.Timestamp{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	ts2 := &a2a.Timestamp{Time: ts1.Add(time.Second)}
	working := a2a.TaskStatus{State: a2a.TaskStateWorking}
	completed := a2a.TaskStatus{State: a2a.TaskStateCompleted}
	userEntry := &a2a.TimelineEntry{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")), Generation: 1, Timestamp: ts1}
	newBase := func() *a2a.Task {
		return &a2a.Task{
			ID: ti.TaskID, ContextID: ti.ContextID,
			Status:     working,
			Artifacts:  []*a2a.Artifact{{ID: "a", Parts: makeTextParts("x"), StartGeneration: 1, UpdatedAt: ts1}},
			Generation: 1,
			Timeline:   []*a2a.TimelineEntry{userEntry},
			UpdatedAt:  ts1,
			CreatedAt:  ts1,
		}
	}

	testCases := []struct {
		name  string
		event a2a.Event
		want  func(*a2a.Task) *a2a.Task
	}{
		{
			name: "new artifact sets generation",
			event: &a2a.TaskArtifactUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID, Generation: 2,
				Artifact: &a2a.Artifact{ID: "b", Parts: makeTextParts("y"), StartGeneration: 2, EndGeneration: 2, UpdatedAt: ts2},
			},
			want: func(task *a2a.Task) *a2a.Task {
				task.Artifacts = append(task.Artifacts, &a2a.Artifact{ID: "b", Parts: makeTextParts("y"), StartGeneration: 2, EndGeneration: 2, UpdatedAt: ts2})
				task.Generation, task.UpdatedAt = 2, ts2
				return task
			},
		},
		{
			name:  "status update appends timeline entry",
			event: &a2a.TaskStatusUpdateEvent{TaskID: ti.TaskID, ContextID: ti.ContextID, Status: completed, Generation: 2, Timestamp: ts2},
			want: func(task *a2a.Task) *a2a.Task {
				task.Status = completed
				task.Timeline = append(task.Timeline, &a2a.TimelineEntry{Status: &completed, Generation: 2, Timestamp: ts2})
				task.Generation, task.UpdatedAt = 2, ts2
				return task
			},
		},
		{
			name:  "message update appends history and timeline entry",
			event: &a2a.TaskMessageUpdateEvent{TaskID: ti.TaskID, ContextID: ti.ContextID, Message: userEntry.Message, Generation: 2, Timestamp: ts2},
			want: func(task *a2a.Task) *a2a.Task {
				task.History = []*a2a.Message{userEntry.Message}
				task.Timeline = append(task.Timeline, &a2a.TimelineEntry{Message: userEntry.Message, Generation: 2, Timestamp: ts2})
				task.Generation, task.UpdatedAt = 2, ts2
				return task
			},
		},
		{
			name: "artifact chunk keeps start generation",
			event: &a2a.TaskArtifactUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Append: true, LastChunk: true, Generation: 2,
				Artifact: &a2a.Artifact{ID: "a", Parts: makeTextParts("y"), EndGeneration: 2, UpdatedAt: ts2},
			},
			want: func(task *a2a.Task) *a2a.Task {
				task.Artifacts = []*a2a.Artifact{{ID: "a", Parts: makeTextParts("x", "y"), StartGeneration: 1, EndGeneration: 2, UpdatedAt: ts2}}
				task.Generation, task.UpdatedAt = 2, ts2
				return task
			},
		},
		{
			name: "artifact replacement keeps start generation",
			event: &a2a.TaskArtifactUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID, Generation: 2,
				Artifact: &a2a.Artifact{ID: "a", Parts: makeTextParts("y"), StartGeneration: 2, EndGeneration: 2, UpdatedAt: ts2},
			},
			want: func(task *a2a.Task) *a2a.Task {
				task.Artifacts = []*a2a.Artifact{{ID: "a", Parts: makeTextParts("y"), StartGeneration: 1, EndGeneration: 2, UpdatedAt: ts2}}
				task.Generation, task.UpdatedAt = 2, ts2
				return task
			},
		},
		{
			name: "artifact append upgrades unspecified role",
			event: &a2a.TaskArtifactUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID,
				Append: true, Generation: 2,
				Artifact: &a2a.Artifact{ID: "a", Parts: makeTextParts("y"), EndGeneration: 2, Role: a2a.RoleAgent, UpdatedAt: ts2},
			},
			want: func(task *a2a.Task) *a2a.Task {
				task.Artifacts = []*a2a.Artifact{{ID: "a", Parts: makeTextParts("x", "y"), StartGeneration: 1, EndGeneration: 2, Role: a2a.RoleAgent, UpdatedAt: ts2}}
				task.Generation, task.UpdatedAt = 2, ts2
				return task
			},
		},
	}

	for _, mode := range modes {
		for _, tc := range testCases {
			t.Run(tc.name+mode.suffix, func(t *testing.T) {
				t.Parallel()

				got, err := mode.applyUpdate(newBase(), tc.event)
				if err != nil {
					t.Fatalf("applyUpdateFn() error = %v, want nil", err)
				}
				if diff := cmp.Diff(tc.want(newBase()), got); diff != "" {
					t.Fatalf("applyUpdateFn() wrong result (-want +got) diff = %s", diff)
				}
			})
		}
	}
}

func TestApplyUpdate_ArtifactRolePreserved(t *testing.T) {
	t.Parallel()

	_, ti := newTestTaskInfo()
	base := func() *a2a.Task {
		return &a2a.Task{
			ID: ti.TaskID, ContextID: ti.ContextID,
			Status:    a2a.TaskStatus{State: a2a.TaskStateWorking},
			Artifacts: []*a2a.Artifact{{ID: "a", Parts: makeTextParts("x"), Role: a2a.RoleUser}},
		}
	}

	testCases := []struct {
		name      string
		append    bool
		eventRole a2a.Role
		wantParts a2a.ContentParts
	}{
		{name: "replace preserves creator role", append: false, eventRole: a2a.RoleAgent, wantParts: makeTextParts("y")},
		{name: "replace with empty role preserves creator role", append: false, eventRole: a2a.RoleUnspecified, wantParts: makeTextParts("y")},
		{name: "append preserves creator role", append: true, eventRole: a2a.RoleAgent, wantParts: makeTextParts("x", "y")},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := a2aevent.ApplyUpdate(base(), &a2a.TaskArtifactUpdateEvent{
				TaskID: ti.TaskID, ContextID: ti.ContextID, Append: tc.append,
				Artifact: &a2a.Artifact{ID: "a", Parts: makeTextParts("y"), Role: tc.eventRole},
			})
			if err != nil {
				t.Fatalf("ApplyUpdate() error = %v, want nil", err)
			}
			want := []*a2a.Artifact{{ID: "a", Parts: tc.wantParts, Role: a2a.RoleUser}}
			if diff := cmp.Diff(want, got.Artifacts); diff != "" {
				t.Fatalf("ApplyUpdate() wrong artifacts (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestApplyUpdate_UserMessage(t *testing.T) {
	t.Parallel()
	_, ti := newTestTaskInfo()
	testCases := []struct {
		name  string
		base  *a2a.Task
		event *a2a.Message
		want  *a2a.Task
	}{
		{
			name:  "first message",
			base:  &a2a.Task{ID: ti.TaskID, ContextID: ti.ContextID},
			event: &a2a.Message{ID: "m1", Role: a2a.MessageRoleUser, Parts: makeTextParts("first")},
			want: &a2a.Task{
				ID:        ti.TaskID,
				ContextID: ti.ContextID,
				History:   []*a2a.Message{{ID: "m1", Role: a2a.MessageRoleUser, Parts: makeTextParts("first")}},
			},
		},
		{
			name: "second message",
			base: &a2a.Task{
				ID: ti.TaskID, ContextID: ti.ContextID,
				History: []*a2a.Message{{ID: "m1", Role: a2a.MessageRoleUser, Parts: makeTextParts("first")}},
			},
			event: &a2a.Message{
				ID: "m2", Role: a2a.MessageRoleUser, Parts: makeTextParts("second"), TaskID: ti.TaskID,
			},
			want: &a2a.Task{
				ID:        ti.TaskID,
				ContextID: ti.ContextID,
				History: []*a2a.Message{
					{ID: "m1", Role: a2a.MessageRoleUser, Parts: makeTextParts("first")},
					{ID: "m2", Role: a2a.MessageRoleUser, Parts: makeTextParts("second"), TaskID: ti.TaskID},
				},
			},
		},
	}

	for _, mode := range modes {
		for _, tc := range testCases {
			t.Run(tc.name+mode.suffix, func(t *testing.T) {
				t.Parallel()

				before, err := utils.DeepCopy(tc.base)
				if err != nil {
					t.Fatalf("utils.DeepCopy() error = %v, want nil", err)
				}

				got, err := mode.applyUpdate(tc.base, tc.event)
				if err != nil {
					t.Fatalf("applyUpdateFn() error = %v, want nil", err)
				}
				opts := []cmp.Option{cmpopts.IgnoreFields(a2a.TaskStatus{}, "Timestamp")}
				if diff := cmp.Diff(tc.want, got, opts...); diff != "" {
					t.Fatalf("applyUpdateFn() wrong result (-want +got) diff = %s", diff)
				}
				if diff := cmp.Diff(before, tc.base, opts...); diff != "" {
					t.Fatalf("input task was mutated (-before +after) diff = %s", diff)
				}
			})
		}
	}
}

func TestApplyUpdate_InputRequiredHistoryOrder(t *testing.T) {
	t.Parallel()

	for _, mode := range modes {
		t.Run("answer before working"+mode.suffix, func(t *testing.T) {
			t.Parallel()
			tip, _ := newTestTaskInfo()
			initial := a2a.NewMessageForTask(a2a.MessageRoleUser, tip, a2a.NewTextPart("initial"))
			question := a2a.NewMessageForTask(a2a.MessageRoleAgent, tip, a2a.NewTextPart("Q"))
			answer := a2a.NewMessageForTask(a2a.MessageRoleUser, tip, a2a.NewTextPart("A"))
			base := newTask(tip, a2a.TaskStateInputRequired)
			base.Status.Message = question
			base.History = make([]*a2a.Message, 1, 4)
			base.History[0] = initial
			before, err := utils.DeepCopy(base)
			if err != nil {
				t.Fatalf("utils.DeepCopy() error = %v, want nil", err)
			}

			answered, err := mode.applyUpdate(base, answer)
			if err != nil {
				t.Fatalf("applyUpdateFn() error = %v, want nil", err)
			}
			got, err := mode.applyUpdate(answered, a2a.NewStatusUpdateEvent(tip, a2a.TaskStateWorking, nil))
			if err != nil {
				t.Fatalf("applyUpdateFn() error = %v, want nil", err)
			}
			want := newTask(tip, a2a.TaskStateWorking)
			want.History = []*a2a.Message{initial, question, answer}
			if diff := cmp.Diff(want, got, cmpopts.IgnoreFields(a2a.TaskStatus{}, "Timestamp")); diff != "" {
				t.Fatalf("applyUpdateFn() wrong result (-want +got) diff = %s", diff)
			}
			if diff := cmp.Diff(before, base); diff != "" {
				t.Fatalf("input task was mutated (-before +after) diff = %s", diff)
			}
		})
	}
}

func TestApplyUpdate_StatusMessageInHistory(t *testing.T) {
	t.Parallel()

	for _, mode := range modes {
		for _, tc := range []struct {
			name        string
			statusID    string
			historyID   string
			historyText string
			wantAppend  bool
		}{
			{name: "same ID different content", statusID: "question", historyID: "question", historyText: "earlier Q"},
			{name: "different IDs same content", statusID: "question", historyID: "earlier", historyText: "Q", wantAppend: true},
			{name: "empty history ID", statusID: "question", historyText: "Q", wantAppend: true},
			{name: "empty status ID", historyID: "earlier", historyText: "Q", wantAppend: true},
			{name: "empty IDs same content", historyText: "Q", wantAppend: true},
		} {
			for _, statusUpdate := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/statusUpdate=%t%s", tc.name, statusUpdate, mode.suffix), func(t *testing.T) {
					t.Parallel()
					tip, _ := newTestTaskInfo()
					question := a2a.NewMessageForTask(a2a.MessageRoleAgent, tip, a2a.NewTextPart("Q"))
					question.ID = tc.statusID
					history := a2a.NewMessageForTask(a2a.MessageRoleAgent, tip, a2a.NewTextPart(tc.historyText))
					history.ID = tc.historyID
					base := newTask(tip, a2a.TaskStateInputRequired)
					base.Status.Message = question
					base.History = []*a2a.Message{history}
					want := newTask(tip, a2a.TaskStateInputRequired)
					want.Status.Message = question
					want.History = []*a2a.Message{history}
					// ApplyUpdate's gob-based deep copy cannot encode nil history entries.
					if mode.suffix == "_shallow" {
						base.History = append([]*a2a.Message{nil}, base.History...)
						want.History = append([]*a2a.Message{nil}, want.History...)
					}
					if tc.wantAppend {
						want.History = append(want.History, question)
					}
					answer := a2a.NewMessageForTask(a2a.MessageRoleUser, tip, a2a.NewTextPart("A"))
					var event a2a.Event = answer
					if statusUpdate {
						event = a2a.NewStatusUpdateEvent(tip, a2a.TaskStateWorking, nil)
						want.Status = event.(*a2a.TaskStatusUpdateEvent).Status
					} else {
						want.History = append(want.History, answer)
					}
					got, err := mode.applyUpdate(base, event)
					if err != nil {
						t.Fatalf("applyUpdateFn() error = %v, want nil", err)
					}
					if diff := cmp.Diff(want, got); diff != "" {
						t.Fatalf("applyUpdateFn() wrong result (-want +got) diff = %s", diff)
					}
				})
			}
		}
	}
}

func makeTextParts(texts ...string) a2a.ContentParts {
	parts := make(a2a.ContentParts, len(texts))
	for i, text := range texts {
		parts[i] = a2a.NewTextPart(text)
	}
	return parts
}

func newTestTaskInfo() (a2a.TaskInfoProvider, a2a.TaskInfo) {
	tip := &a2a.Task{ID: a2a.NewTaskID(), ContextID: a2a.NewContextID()}
	return tip, tip.TaskInfo()
}

func newTask(tip a2a.TaskInfoProvider, state a2a.TaskState, artifacts ...*a2a.Artifact) *a2a.Task {
	return &a2a.Task{
		ID:        tip.TaskInfo().TaskID,
		ContextID: tip.TaskInfo().ContextID,
		Status:    a2a.TaskStatus{State: state},
		Artifacts: artifacts,
	}
}
