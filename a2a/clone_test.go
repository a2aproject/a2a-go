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

package a2a

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func cloneTestTask() *Task {
	ts := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	statusMsg := NewMessage(MessageRoleAgent, NewTextPart("working"))
	statusMsg.ID = "msg-status"
	return &Task{
		ID:        "task-1",
		ContextID: "ctx-1",
		Artifacts: []*Artifact{
			{
				ID:          "art-1",
				Name:        "result",
				Description: "desc",
				Extensions:  []string{"ext-uri"},
				Metadata:    map[string]any{"nested": map[string]any{"k": "v"}},
				Parts: ContentParts{
					NewTextPart("hello"),
					NewRawPart([]byte{1, 2, 3}),
					NewDataPart(map[string]any{"count": 1}),
					NewFileURLPart("https://example.com/f", "application/octet-stream"),
				},
			},
		},
		History: []*Message{
			{
				ID:             "msg-1",
				Role:           MessageRoleUser,
				ContextID:      "ctx-1",
				TaskID:         "task-1",
				Extensions:     []string{"ext-uri"},
				ReferenceTasks: []TaskID{"task-0"},
				Metadata:       map[string]any{"k": "v"},
				Parts:          ContentParts{NewTextPart("hi")},
			},
		},
		Metadata: map[string]any{"nested": map[string]any{"k": "v"}},
		Status: TaskStatus{
			State:     TaskStateWorking,
			Message:   statusMsg,
			Timestamp: &ts,
		},
	}
}

func TestTaskCloneEqual(t *testing.T) {
	t.Parallel()
	task := cloneTestTask()
	got, err := task.Clone()
	if err != nil {
		t.Fatalf("Task.Clone() error = %v, want nil", err)
	}
	if diff := cmp.Diff(task, got); diff != "" {
		t.Fatalf("Task.Clone() wrong result (-want +got) diff = %s", diff)
	}
}

func TestTaskCloneIsolation(t *testing.T) {
	t.Parallel()
	task := cloneTestTask()
	clone, err := task.Clone()
	if err != nil {
		t.Fatalf("Task.Clone() error = %v, want nil", err)
	}

	clone.ID = "task-2"
	clone.Artifacts = append(clone.Artifacts, &Artifact{ID: "art-2"})
	clone.Artifacts[0].Parts = append(clone.Artifacts[0].Parts, NewTextPart("extra"))
	clone.Artifacts[0].Parts[0] = NewTextPart("changed")
	clone.Artifacts[0].Parts[1].Raw()[0] = 99
	clone.Artifacts[0].Parts[2].Data().(map[string]any)["count"] = 2
	clone.Artifacts[0].Metadata["nested"].(map[string]any)["k"] = "changed"
	clone.Artifacts[0].Extensions[0] = "changed"
	clone.History = append(clone.History, NewMessage(MessageRoleUser, NewTextPart("extra")))
	clone.History[0].Parts[0] = NewTextPart("changed")
	clone.History[0].Metadata["k"] = "changed"
	clone.History[0].Extensions[0] = "changed"
	clone.History[0].ReferenceTasks[0] = "changed"
	clone.Metadata["nested"].(map[string]any)["k"] = "changed"
	clone.Status.State = TaskStateFailed
	clone.Status.Message.Parts[0] = NewTextPart("changed")
	*clone.Status.Timestamp = time.Time{}

	if diff := cmp.Diff(cloneTestTask(), task); diff != "" {
		t.Fatalf("Task.Clone() shares memory with original, original mutated (-want +got) diff = %s", diff)
	}
}

func TestMessageClone(t *testing.T) {
	t.Parallel()
	msg := &Message{
		ID:             "msg-1",
		Role:           MessageRoleUser,
		Extensions:     []string{"ext-uri"},
		ReferenceTasks: []TaskID{"task-0"},
		Metadata:       map[string]any{"nested": map[string]any{"k": "v"}},
		Parts:          ContentParts{NewTextPart("hi"), NewRawPart([]byte{1})},
	}
	want := &Message{
		ID:             "msg-1",
		Role:           MessageRoleUser,
		Extensions:     []string{"ext-uri"},
		ReferenceTasks: []TaskID{"task-0"},
		Metadata:       map[string]any{"nested": map[string]any{"k": "v"}},
		Parts:          ContentParts{NewTextPart("hi"), NewRawPart([]byte{1})},
	}
	got, err := msg.Clone()
	if err != nil {
		t.Fatalf("Message.Clone() error = %v, want nil", err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("Message.Clone() wrong result (-want +got) diff = %s", diff)
	}

	got.Parts[0] = NewTextPart("changed")
	got.Parts[1].Raw()[0] = 99
	got.Metadata["nested"].(map[string]any)["k"] = "changed"
	got.Extensions[0] = "changed"
	got.ReferenceTasks[0] = "changed"
	if diff := cmp.Diff(want, msg); diff != "" {
		t.Fatalf("Message.Clone() shares memory with original, original mutated (-want +got) diff = %s", diff)
	}
}

func TestArtifactClone(t *testing.T) {
	t.Parallel()
	art := &Artifact{
		ID:          "art-1",
		Name:        "result",
		Description: "desc",
		Extensions:  []string{"ext-uri"},
		Metadata:    map[string]any{"nested": map[string]any{"k": "v"}},
		Parts:       ContentParts{NewTextPart("hello"), NewRawPart([]byte{1})},
	}
	want := &Artifact{
		ID:          "art-1",
		Name:        "result",
		Description: "desc",
		Extensions:  []string{"ext-uri"},
		Metadata:    map[string]any{"nested": map[string]any{"k": "v"}},
		Parts:       ContentParts{NewTextPart("hello"), NewRawPart([]byte{1})},
	}
	got, err := art.Clone()
	if err != nil {
		t.Fatalf("Artifact.Clone() error = %v, want nil", err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("Artifact.Clone() wrong result (-want +got) diff = %s", diff)
	}

	got.Parts[0] = NewTextPart("changed")
	got.Parts[1].Raw()[0] = 99
	got.Metadata["nested"].(map[string]any)["k"] = "changed"
	got.Extensions[0] = "changed"
	if diff := cmp.Diff(want, art); diff != "" {
		t.Fatalf("Artifact.Clone() shares memory with original, original mutated (-want +got) diff = %s", diff)
	}
}

func TestPartClone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		part *Part
	}{
		{"text", NewTextPart("hello")},
		{"raw", NewRawPart([]byte{1, 2, 3})},
		{"nil raw", NewRawPart(nil)},
		{"url", NewFileURLPart("https://example.com/f", "text/plain")},
		{"data", NewDataPart(map[string]any{"n": 1})},
		{"nil data", NewDataPart(nil)},
		{"metadata", &Part{Content: Text("x"), Filename: "f", MediaType: "text/plain", Metadata: map[string]any{"k": "v"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.part.Clone()
			if err != nil {
				t.Fatalf("Part.Clone() error = %v, want nil", err)
			}
			if diff := cmp.Diff(tc.part, got); diff != "" {
				t.Fatalf("Part.Clone() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestPartCloneRawIsolation(t *testing.T) {
	t.Parallel()
	part := NewRawPart([]byte{1, 2, 3})
	got, err := part.Clone()
	if err != nil {
		t.Fatalf("Part.Clone() error = %v, want nil", err)
	}
	got.Raw()[0] = 99
	if diff := cmp.Diff([]byte{1, 2, 3}, part.Raw()); diff != "" {
		t.Fatalf("Part.Clone() shares raw bytes with original (-want +got) diff = %s", diff)
	}
}

func TestCloneDataValue(t *testing.T) {
	t.Parallel()
	type custom struct {
		A int
	}
	ts := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name    string
		val     any
		want    any
		wantErr bool
	}{
		{"nested map", map[string]any{"m": map[string]any{"n": 1}}, map[string]any{"m": map[string]any{"n": 1}}, false},
		{"slice", []any{1, "a", map[string]any{"n": 1}}, []any{1, "a", map[string]any{"n": 1}}, false},
		{"string map", map[string]string{"a": "b"}, map[string]string{"a": "b"}, false},
		{"bytes", []byte{1, 2}, []byte{1, 2}, false},
		{"strings", []string{"a"}, []string{"a"}, false},
		{"time", ts, ts, false},
		{"int", 42, 42, false},
		{"unknown struct falls back to JSON", custom{A: 1}, map[string]any{"A": float64(1)}, false},
		{"unmarshalable", make(chan int), nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			part := NewDataPart(tc.val)
			got, err := part.Clone()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Part.Clone() error = nil, want error for %T", tc.val)
				}
				return
			}
			if err != nil {
				t.Fatalf("Part.Clone() error = %v, want nil", err)
			}
			if diff := cmp.Diff(tc.want, got.Data()); diff != "" {
				t.Fatalf("Part.Clone() wrong data (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestClonePreservesEmptySlices(t *testing.T) {
	t.Parallel()
	task := &Task{
		ID:        "task-1",
		ContextID: "ctx-1",
		Artifacts: []*Artifact{},
		History:   []*Message{},
		Metadata:  map[string]any{},
		Status: TaskStatus{
			State: TaskStateSubmitted,
			Message: &Message{
				Extensions:     []string{},
				ReferenceTasks: []TaskID{},
				Metadata:       map[string]any{},
				Parts:          ContentParts{},
			},
		},
	}
	gotTask, err := task.Clone()
	if err != nil {
		t.Fatalf("Task.Clone() error = %v, want nil", err)
	}
	if diff := cmp.Diff(task, gotTask); diff != "" {
		t.Fatalf("Task.Clone() lost empty slices (-want +got) diff = %s", diff)
	}

	art := &Artifact{Extensions: []string{}, Metadata: map[string]any{}, Parts: ContentParts{}}
	gotArt, err := art.Clone()
	if err != nil {
		t.Fatalf("Artifact.Clone() error = %v, want nil", err)
	}
	if diff := cmp.Diff(art, gotArt); diff != "" {
		t.Fatalf("Artifact.Clone() lost empty slices (-want +got) diff = %s", diff)
	}

	for _, val := range []any{[]any{}, map[string]any{}, []byte{}, []string{}, map[string]string{}} {
		part := NewDataPart(val)
		gotPart, err := part.Clone()
		if err != nil {
			t.Fatalf("Part.Clone() error = %v, want nil", err)
		}
		if diff := cmp.Diff(part, gotPart); diff != "" {
			t.Fatalf("Part.Clone() lost empty data value %T (-want +got) diff = %s", val, diff)
		}
	}
}

func TestClonePreservesNil(t *testing.T) {
	t.Parallel()
	task := &Task{ID: "task-1", ContextID: "ctx-1", Status: TaskStatus{State: TaskStateSubmitted}}
	got, err := task.Clone()
	if err != nil {
		t.Fatalf("Task.Clone() error = %v, want nil", err)
	}
	if diff := cmp.Diff(task, got); diff != "" {
		t.Fatalf("Task.Clone() turned nil fields non-nil (-want +got) diff = %s", diff)
	}
}

func TestCloneNilReceivers(t *testing.T) {
	t.Parallel()
	var task *Task
	gotTask, err := task.Clone()
	if err != nil || gotTask != nil {
		t.Fatalf("(*Task)(nil).Clone() = %v, %v, want nil, nil", gotTask, err)
	}
	var msg *Message
	gotMsg, err := msg.Clone()
	if err != nil || gotMsg != nil {
		t.Fatalf("(*Message)(nil).Clone() = %v, %v, want nil, nil", gotMsg, err)
	}
	var art *Artifact
	gotArt, err := art.Clone()
	if err != nil || gotArt != nil {
		t.Fatalf("(*Artifact)(nil).Clone() = %v, %v, want nil, nil", gotArt, err)
	}
	var part *Part
	gotPart, err := part.Clone()
	if err != nil || gotPart != nil {
		t.Fatalf("(*Part)(nil).Clone() = %v, %v, want nil, nil", gotPart, err)
	}
	var cfg *PushConfig
	gotCfg, err := cfg.Clone()
	if err != nil || gotCfg != nil {
		t.Fatalf("(*PushConfig)(nil).Clone() = %v, %v, want nil, nil", gotCfg, err)
	}
}

func TestCloneCircularMetadata(t *testing.T) {
	t.Parallel()
	selfMap := map[string]any{}
	selfMap["self"] = selfMap
	selfSlice := make([]any, 1)
	selfSlice[0] = selfSlice
	tests := []struct {
		name string
		task *Task
	}{
		{"map", &Task{Metadata: selfMap}},
		{"slice", &Task{Metadata: map[string]any{"a": selfSlice}}},
		{"data value", &Task{Artifacts: []*Artifact{{Parts: ContentParts{NewDataPart(selfMap)}}}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := tc.task.Clone(); err == nil {
				t.Fatalf("Task.Clone() error = nil, want circular reference error")
			}
		})
	}
}

func TestPushConfigClone(t *testing.T) {
	t.Parallel()
	cfg := &PushConfig{
		TaskID: "task-1",
		ID:     "cfg-1",
		URL:    "https://example.com/hook",
		Token:  "tok",
		Auth:   &PushAuthInfo{Scheme: "Bearer", Credentials: "secret"},
	}
	got, err := cfg.Clone()
	if err != nil {
		t.Fatalf("PushConfig.Clone() error = %v, want nil", err)
	}
	if diff := cmp.Diff(cfg, got); diff != "" {
		t.Fatalf("PushConfig.Clone() wrong result (-want +got) diff = %s", diff)
	}

	got.Auth.Scheme = "Basic"
	got.Auth.Credentials = "changed"
	if cfg.Auth.Scheme != "Bearer" || cfg.Auth.Credentials != "secret" {
		t.Fatalf("PushConfig.Clone() shares Auth with original, got %+v", cfg.Auth)
	}
}
