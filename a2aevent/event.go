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

// Package a2aevent contains utilities for working with [a2a.Event] types.
package a2aevent

import (
	"fmt"
	"maps"
	"slices"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
)

// ApplyUpdate returns a new [a2a.Task] produced by applying the event to the provided task.
// An [a2a.Message] is appended to the task history and must have [a2a.MessageRoleUser] role.
// The message of an [a2a.TaskMessageUpdateEvent] is appended to the history the same way.
// Status and message updates which carry a generation are recorded on the task timeline. Updates which carry
// a generation set the task generation and updatedAt.
// The input task is never modified, the output task does not share any mutable structs with inputs.
func ApplyUpdate(task *a2a.Task, event a2a.Event) (*a2a.Task, error) {
	return deepCopyResult(ApplyShallowUpdate(task, event))
}

// ApplyShallowUpdate returns a new [a2a.Task] produced by applying the event to the provided task.
// An [a2a.Message] is appended to the task history and must have [a2a.MessageRoleUser] role.
// The message of an [a2a.TaskMessageUpdateEvent] is appended to the history the same way.
// Status and message updates which carry a generation are recorded on the task timeline. Updates which carry
// a generation set the task generation and updatedAt.
// The input task is never modified. The output task shares mutable structs with inputs.
func ApplyShallowUpdate(task *a2a.Task, event a2a.Event) (*a2a.Task, error) {
	if err := validateUpdate(task, event); err != nil {
		return nil, err
	}
	switch v := event.(type) {
	case *a2a.Task:
		shallow := *v
		shallow.Artifacts = slices.Clone(v.Artifacts)
		shallow.Metadata = maps.Clone(v.Metadata)
		return &shallow, nil
	case *a2a.Message:
		return applyShallowHistoryUpdate(task, v), nil
	case *a2a.TaskMessageUpdateEvent:
		res := applyShallowHistoryUpdate(task, v.Message)
		recordTimelineEntry(res, &a2a.TimelineEntry{Message: v.Message, Generation: v.Generation, Timestamp: v.Timestamp})
		return res, nil
	case *a2a.TaskArtifactUpdateEvent:
		return applyShallowArtifactUpdate(task, v)
	case *a2a.TaskStatusUpdateEvent:
		return applyShallowStatusUpdate(task, v), nil
	default:
		return nil, fmt.Errorf("unexpected event type %T", v)
	}
}

// ApplyArtifactUpdate returns a new [a2a.Task] with the event's artifact applied to the provided task.
// The input task is never modified, the output task does not share any mutable structs with inputs.
func ApplyArtifactUpdate(task *a2a.Task, event *a2a.TaskArtifactUpdateEvent) (*a2a.Task, error) {
	return ApplyUpdate(task, event)
}

// ApplyStatusUpdate returns a new [a2a.Task] with the event's status applied to the provided task.
// The input task is never modified, the output task does not share any mutable structs with inputs.
func ApplyStatusUpdate(task *a2a.Task, event *a2a.TaskStatusUpdateEvent) (*a2a.Task, error) {
	return ApplyUpdate(task, event)
}

// deepCopyResult is used to perform a single deep copy of a shallow update result instead of
// copying the task and the event separately before applying the update.
func deepCopyResult(task *a2a.Task, err error) (*a2a.Task, error) {
	if err != nil {
		return nil, err
	}
	return utils.DeepCopy(task)
}

func applyShallowArtifactUpdate(src *a2a.Task, event *a2a.TaskArtifactUpdateEvent) (*a2a.Task, error) {
	if len(event.Artifact.Parts) == 0 {
		return nil, fmt.Errorf("artifact cannot be empty")
	}

	task := *src
	if event.Generation != 0 {
		task.Generation = event.Generation
		if event.Artifact.UpdatedAt != nil {
			task.UpdatedAt = event.Artifact.UpdatedAt
		}
	}

	artifact := event.Artifact
	updateIdx := slices.IndexFunc(task.Artifacts, func(a *a2a.Artifact) bool {
		return a.ID == artifact.ID
	})
	if updateIdx < 0 && event.Append {
		return nil, fmt.Errorf("no artifact found for update")
	}
	task.Artifacts = slices.Clone(src.Artifacts)

	if updateIdx < 0 {
		task.Artifacts = append(task.Artifacts, artifact)
		return &task, nil
	}

	existing := task.Artifacts[updateIdx]
	if !event.Append {
		replaced := *artifact
		if existing.Role != a2a.RoleUnspecified && replaced.Role != existing.Role {
			replaced.Role = existing.Role
		}
		if existing.StartGeneration != 0 {
			replaced.StartGeneration = existing.StartGeneration
		}
		task.Artifacts[updateIdx] = &replaced
		return &task, nil
	}

	toUpdate := *existing
	if toUpdate.Role == a2a.RoleUnspecified && artifact.Role != a2a.RoleUnspecified {
		toUpdate.Role = artifact.Role
	}
	toUpdate.Parts = slices.Clone(toUpdate.Parts)
	toUpdate.Parts = append(toUpdate.Parts, artifact.Parts...)
	if artifact.EndGeneration != 0 {
		toUpdate.EndGeneration = artifact.EndGeneration
	}
	if artifact.UpdatedAt != nil {
		toUpdate.UpdatedAt = artifact.UpdatedAt
	}
	task.Artifacts[updateIdx] = &toUpdate

	if artifact.Metadata != nil {
		if toUpdate.Metadata == nil {
			toUpdate.Metadata = make(map[string]any, len(artifact.Metadata))
		} else {
			toUpdate.Metadata = maps.Clone(toUpdate.Metadata)
		}
		maps.Copy(toUpdate.Metadata, artifact.Metadata)
	}
	return &task, nil
}

func applyShallowStatusUpdate(src *a2a.Task, event *a2a.TaskStatusUpdateEvent) *a2a.Task {
	task := *src
	if task.Status.Message != nil && !statusMessageInHistory(&task) {
		task.History = slices.Clone(task.History)
		task.History = append(task.History, task.Status.Message)
	}
	if event.Metadata != nil {
		if task.Metadata == nil {
			task.Metadata = make(map[string]any, len(event.Metadata))
		} else {
			task.Metadata = maps.Clone(src.Metadata)
		}
		maps.Copy(task.Metadata, event.Metadata)
	}
	task.Status = event.Status
	status := event.Status
	recordTimelineEntry(&task, &a2a.TimelineEntry{Status: &status, Generation: event.Generation, Timestamp: event.Timestamp})
	return &task
}

// recordTimelineEntry appends the entry to the task timeline and sets the task generation and updatedAt from it.
// Events without a generation were not assigned one by the server, so they don't produce timeline entries.
func recordTimelineEntry(task *a2a.Task, entry *a2a.TimelineEntry) {
	if entry.Generation == 0 {
		return
	}
	task.Generation = entry.Generation
	if entry.Timestamp != nil {
		task.UpdatedAt = entry.Timestamp
	}
	task.Timeline = append(slices.Clone(task.Timeline), entry)
}

func applyShallowHistoryUpdate(src *a2a.Task, msg *a2a.Message) *a2a.Task {
	task := *src
	task.History = slices.Clone(src.History)
	if task.Status.Message != nil && !statusMessageInHistory(&task) {
		task.History = append(task.History, task.Status.Message)
	}
	task.History = append(task.History, msg)
	return &task
}

func statusMessageInHistory(task *a2a.Task) bool {
	if task.Status.Message.ID == "" {
		return false
	}
	return slices.ContainsFunc(task.History, func(msg *a2a.Message) bool {
		return msg != nil && msg.ID == task.Status.Message.ID
	})
}

func validateUpdate(task *a2a.Task, event a2a.Event) error {
	msg, isMsg := event.(*a2a.Message)
	if isMsg && msg.Role != a2a.MessageRoleUser {
		return fmt.Errorf("only user messages can be applied to the task state, got %q", msg.Role)
	}
	if v, ok := event.(*a2a.TaskMessageUpdateEvent); ok && (v.Message == nil || v.Message.Role != a2a.MessageRoleUser) {
		return fmt.Errorf("only user messages can be applied to the task state")
	}
	if task.Status.State.Terminal() {
		return fmt.Errorf("%q task state updates are not allowed", task.Status.State)
	}
	ti1, ti2 := task.TaskInfo(), event.TaskInfo()
	if ti1.TaskID != ti2.TaskID {
		if !(isMsg && msg.TaskID == "") {
			return fmt.Errorf("task IDs don't match: %s != %s", ti1.TaskID, ti2.TaskID)
		}
	}
	if ti1.ContextID != ti2.ContextID {
		if !(isMsg && msg.ContextID == "") {
			return fmt.Errorf("context IDs don't match: %s != %s", ti1.ContextID, ti2.ContextID)
		}
	}
	return nil
}

// IsFinal returns true for events after which the agent is expected to stop the execution:
// the events reported by [IsTerminal] and events in [a2a.TaskStateInputRequired] state.
func IsFinal(event a2a.Event) bool {
	return IsTerminal(event) || taskState(event) == a2a.TaskStateInputRequired
}

// IsTerminal returns true for events which end the agent execution: an [a2a.Message] or
// a task event in a terminal state.
func IsTerminal(event a2a.Event) bool {
	if _, ok := event.(*a2a.Message); ok {
		return true
	}
	return taskState(event).Terminal()
}

func taskState(event a2a.Event) a2a.TaskState {
	switch v := event.(type) {
	case *a2a.TaskStatusUpdateEvent:
		return v.Status.State
	case *a2a.Task:
		return v.Status.State
	default:
		return a2a.TaskStateUnspecified
	}
}
