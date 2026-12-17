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
	"fmt"
	"slices"
	"strconv"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// RequestTaskID returns the task ID referenced by req (from Message or ArtifactUpdates), or empty for a new task.
func RequestTaskID(req *a2a.SendMessageRequest) a2a.TaskID {
	if req == nil {
		return ""
	}
	if req.Message != nil {
		return req.Message.TaskID
	}
	if len(req.ArtifactUpdates) > 0 && req.ArtifactUpdates[0] != nil {
		return req.ArtifactUpdates[0].TaskID
	}
	return ""
}

// RequestContextID returns the first non-empty context ID referenced by req, or empty if omitted.
func RequestContextID(req *a2a.SendMessageRequest) string {
	if req == nil {
		return ""
	}
	if req.Message != nil && req.Message.ContextID != "" {
		return req.Message.ContextID
	}
	for _, u := range req.ArtifactUpdates {
		if u != nil && u.ContextID != "" {
			return u.ContextID
		}
	}
	return ""
}

// MessageGeneration returns the timeline generation of msgID if recorded on task, and whether it was found
// in the timeline or history.
func MessageGeneration(task *a2a.Task, msgID string) (a2a.TaskGeneration, bool) {
	if task == nil || msgID == "" {
		return 0, false
	}
	for _, e := range task.Timeline {
		if e != nil && e.Message != nil && e.Message.ID == msgID {
			return e.Generation, true
		}
	}
	if slices.ContainsFunc(task.History, func(m *a2a.Message) bool { return m != nil && m.ID == msgID }) {
		return 0, true
	}
	return 0, false
}

// CountRecordedArtifacts returns how many leading artifact updates following msgGen have already been recorded on task.
func CountRecordedArtifacts(task *a2a.Task, msgGen a2a.TaskGeneration, updates []*a2a.TaskArtifactUpdateEvent) int {
	applied := 0
	for i, u := range updates {
		gen := msgGen + 1 + a2a.TaskGeneration(i)
		if task.Generation < gen || u == nil || u.Artifact == nil {
			break
		}
		if slices.ContainsFunc(task.Timeline, func(e *a2a.TimelineEntry) bool { return e != nil && e.Generation == gen }) {
			break
		}
		found := false
		for _, a := range task.Artifacts {
			if a == nil {
				continue
			}
			if a.ID == u.Artifact.ID {
				found = a.EndGeneration >= gen
			} else if a.StartGeneration == gen || a.EndGeneration == gen {
				return applied
			}
		}
		if !found {
			break
		}
		applied++
	}
	return applied
}

// CheckGeneration validates req.Config.IfGenerationMatch against current.
// It returns nil if IfGenerationMatch is not set or matches current.
func CheckGeneration(tid a2a.TaskID, req *a2a.SendMessageRequest, current a2a.TaskGeneration) error {
	if req == nil || req.Config == nil || req.Config.IfGenerationMatch == nil || *req.Config.IfGenerationMatch == current {
		return nil
	}
	return generationMismatchError(tid, *req.Config.IfGenerationMatch, current)
}

func generationMismatchError(tid a2a.TaskID, expected, current a2a.TaskGeneration) error {
	meta := map[string]string{
		"expectedGeneration": strconv.FormatInt(int64(expected), 10),
		"currentGeneration":  strconv.FormatInt(int64(current), 10),
	}
	if tid != "" {
		meta["taskId"] = string(tid)
	}
	return a2a.NewError(
		a2a.ErrTaskGenerationMismatch,
		fmt.Sprintf("Task generation mismatch: expected %d but current generation is %d", expected, current),
	).WithErrorInfoMeta(meta)
}

func eventGeneration(event a2a.Event) a2a.TaskGeneration {
	switch v := event.(type) {
	case *a2a.Task:
		return v.Generation
	case *a2a.TaskStatusUpdateEvent:
		return v.Generation
	case *a2a.TaskArtifactUpdateEvent:
		return v.Generation
	case *a2a.TaskMessageUpdateEvent:
		return v.Generation
	default:
		return 0
	}
}
