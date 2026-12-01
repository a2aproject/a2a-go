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

// recordCreation sets the generation of a created task and fills the timestamps the agent left unset.
func recordCreation(task *a2a.Task) {
	task.Generation = 1
	if task.CreatedAt == nil {
		task.CreatedAt = now()
	}
	if task.UpdatedAt == nil {
		task.UpdatedAt = task.CreatedAt
	}
	task.Artifacts = withArtifactGeneration(task.Artifacts, 1, task.UpdatedAt)
}

// recordMutation returns a copy of the event with the generation of the mutation it causes, and the task's
// updatedAt after the mutation. Times set by the agent are kept, the task's updatedAt never decreases.
func recordMutation(event a2a.Event, gen a2a.TaskGeneration, prevUpdatedAt *a2a.Timestamp) (a2a.Event, *a2a.Timestamp) {
	switch v := event.(type) {
	case *a2a.TaskStatusUpdateEvent:
		res := *v
		res.Generation = gen
		if v.Status.Timestamp != nil {
			res.Timestamp = &a2a.Timestamp{Time: *v.Status.Timestamp}
		} else if v.Timestamp == nil {
			res.Timestamp = now()
		}
		return &res, laterOf(prevUpdatedAt, res.Timestamp)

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
		res.Artifact = &artifact
		return &res, laterOf(prevUpdatedAt, artifact.UpdatedAt)

	case *a2a.Task:
		res := *v
		res.Generation = gen
		if res.UpdatedAt == nil {
			res.UpdatedAt = now()
		}
		res.UpdatedAt = laterOf(prevUpdatedAt, res.UpdatedAt)
		res.Artifacts = withArtifactGeneration(v.Artifacts, gen, res.UpdatedAt)
		return &res, res.UpdatedAt
	}
	return event, prevUpdatedAt
}

func withArtifactGeneration(artifacts []*a2a.Artifact, gen a2a.TaskGeneration, ts *a2a.Timestamp) []*a2a.Artifact {
	res := slices.Clone(artifacts)
	for i, artifact := range res {
		if artifact == nil || (artifact.StartGeneration != 0 && artifact.UpdatedAt != nil) {
			continue
		}
		filled := *artifact
		if filled.StartGeneration == 0 {
			filled.StartGeneration = gen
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
