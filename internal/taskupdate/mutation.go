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

package taskupdate

import (
	"slices"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// recordCreation sets the generation and timestamps of a created task and records the request message on its
// timeline.
func recordCreation(task *a2a.Task, request *a2a.Message) {
	task.Generation = 1
	task.CreatedAt = now()
	task.UpdatedAt = task.CreatedAt
	if task.Status.Timestamp == nil {
		createdAt := task.CreatedAt.Time
		task.Status.Timestamp = &createdAt
	}
	task.Timeline = nil
	if request != nil {
		task.Timeline = []*a2a.TimelineEntry{{Message: request, Generation: 1, Timestamp: task.CreatedAt}}
	}
	task.Artifacts = withArtifactGenerations(task.Artifacts, nil, 1, task.UpdatedAt)
}

// recordMutation returns a copy of the event with the generation of the mutation it causes, and the task's
// updatedAt after the mutation. The task's updatedAt never decreases.
func recordMutation(event a2a.Event, gen a2a.TaskGeneration, prev *a2a.Task) (a2a.Event, *a2a.Timestamp) {
	switch v := event.(type) {
	case *a2a.TaskStatusUpdateEvent:
		res := *v
		res.Generation = gen
		if res.Timestamp == nil && v.Status.Timestamp != nil {
			res.Timestamp = &a2a.Timestamp{Time: *v.Status.Timestamp}
		} else if res.Timestamp == nil {
			res.Timestamp = now()
		}
		// Clients use the event timestamp as the task updatedAt, so it must not be earlier than the previous one.
		res.Timestamp = laterOf(prev.UpdatedAt, res.Timestamp)
		statusTime := res.Timestamp.Time
		res.Status.Timestamp = &statusTime
		return &res, res.Timestamp

	case *a2a.TaskArtifactUpdateEvent:
		res := *v
		res.Generation = gen
		artifact := *v.Artifact
		artifact.StartGeneration, artifact.EndGeneration = 0, 0
		if !v.Append {
			artifact.StartGeneration = gen
		}
		if v.LastChunk {
			artifact.EndGeneration = gen
		}
		if artifact.UpdatedAt == nil {
			artifact.UpdatedAt = now()
		}
		artifact.UpdatedAt = laterOf(prev.UpdatedAt, artifact.UpdatedAt)
		res.Artifact = &artifact
		return &res, artifact.UpdatedAt

	case *a2a.Task:
		res := *v
		res.Generation = gen
		res.CreatedAt = prev.CreatedAt
		res.UpdatedAt = laterOf(prev.UpdatedAt, now())
		res.Timeline = prev.Timeline
		res.Status.Timestamp = prev.Status.Timestamp
		if statusChanged(prev.Status, v.Status) {
			if v.Status.Timestamp != nil {
				res.UpdatedAt = laterOf(prev.UpdatedAt, &a2a.Timestamp{Time: *v.Status.Timestamp})
			}
			statusTime := res.UpdatedAt.Time
			res.Status.Timestamp = &statusTime
			status := res.Status
			res.Timeline = append(slices.Clone(prev.Timeline), &a2a.TimelineEntry{Status: &status, Generation: gen, Timestamp: res.UpdatedAt})
		}
		res.Artifacts = withArtifactGenerations(v.Artifacts, prev.Artifacts, gen, res.UpdatedAt)
		return &res, res.UpdatedAt
	}
	return event, prev.UpdatedAt
}

func statusChanged(prev, next a2a.TaskStatus) bool {
	return prev.State != next.State || messageID(prev.Message) != messageID(next.Message)
}

func messageID(msg *a2a.Message) string {
	if msg == nil {
		return ""
	}
	return msg.ID
}

// withArtifactGenerations sets the generations of artifacts in a task snapshot. Artifacts present in prev keep
// their generations, new artifacts start at gen. Artifacts are not completed by a snapshot, because it is not known
// whether more chunks will follow.
func withArtifactGenerations(artifacts, prev []*a2a.Artifact, gen a2a.TaskGeneration, ts *a2a.Timestamp) []*a2a.Artifact {
	res := slices.Clone(artifacts)
	for i, artifact := range res {
		if artifact == nil {
			continue
		}
		filled := *artifact
		filled.StartGeneration, filled.EndGeneration = gen, 0
		if idx := slices.IndexFunc(prev, func(a *a2a.Artifact) bool { return a != nil && a.ID == artifact.ID }); idx >= 0 {
			filled.StartGeneration, filled.EndGeneration = prev[idx].StartGeneration, prev[idx].EndGeneration
		}
		if filled.UpdatedAt == nil {
			filled.UpdatedAt = ts
		}
		res[i] = &filled
	}
	return res
}

func laterOf(a, b *a2a.Timestamp) *a2a.Timestamp {
	if a != nil && (b == nil || a.After(b.Time)) {
		return a
	}
	return b
}

// now uses millisecond precision, because the spec writes timestamps with it on the wire.
func now() *a2a.Timestamp {
	return &a2a.Timestamp{Time: time.Now().UTC().Truncate(time.Millisecond)}
}
