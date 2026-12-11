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

// MessageRecorded reports whether the message is in the history or the timeline of the task.
func MessageRecorded(task *a2a.Task, msgID string) bool {
	return slices.ContainsFunc(task.History, func(m *a2a.Message) bool { return m != nil && m.ID == msgID }) ||
		slices.ContainsFunc(task.Timeline, func(e *a2a.TimelineEntry) bool { return e != nil && e.Message != nil && e.Message.ID == msgID })
}
