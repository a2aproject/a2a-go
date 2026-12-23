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
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
)

// recordCreation sets the generation and timestamps of a created task, records the request message on its
// timeline, and applies any initial client-written artifact updates in order.
func recordCreation(task *a2a.Task, request *a2a.Message, requestArtifacts []*a2a.TaskArtifactUpdateEvent, disallowCollaboration bool) error {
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
	if len(requestArtifacts) == 0 {
		task.Artifacts = withArtifactGenerations(task.Artifacts, task.UpdatedAt)
		return nil
	}

	agentArtifacts := task.Artifacts
	finalStatus := task.Status
	task.Artifacts = nil
	task.Status = a2a.TaskStatus{State: a2a.TaskStateSubmitted}
	cur := task
	artifacts := make(map[a2a.ArtifactID]trackedArtifact)
	applyInitial := func(ev *a2a.TaskArtifactUpdateEvent, role a2a.Role, wrapErr error) error {
		gen := cur.Generation + 1
		stamped, updatedAt := recordMutation(ev, gen, cur, role, artifacts)
		trackArtifact(artifacts, stamped)
		next, err := a2aevent.ApplyShallowUpdate(cur, stamped)
		if err != nil {
			return fmt.Errorf("apply initial artifact: %w: %w", err, wrapErr)
		}
		next.Generation, next.UpdatedAt = gen, updatedAt
		cur = next
		return nil
	}
	for _, u := range requestArtifacts {
		if err := applyInitial(normalizeClientUpdate(cur.TaskInfo(), u), a2a.RoleUser, a2a.ErrInvalidParams); err != nil {
			return err
		}
	}
	for _, a := range agentArtifacts {
		if a == nil {
			continue
		}
		role := a2a.RoleAgent
		if idx := slices.IndexFunc(cur.Artifacts, func(existing *a2a.Artifact) bool { return existing != nil && existing.ID == a.ID }); idx >= 0 {
			existingRole := effectiveRole(cur.Artifacts[idx].Role)
			if disallowCollaboration && existingRole != a2a.RoleAgent {
				return fmt.Errorf("artifact %q was created with role %s and cannot be updated by %s: %w", a.ID, existingRole, a2a.RoleAgent, a2a.ErrInvalidAgentResponse)
			}
			role = existingRole
		}
		ev := &a2a.TaskArtifactUpdateEvent{TaskID: cur.ID, ContextID: cur.ContextID, Artifact: a}
		if err := applyInitial(ev, role, a2a.ErrInvalidAgentResponse); err != nil {
			return err
		}
	}
	cur.Status = finalStatus
	*task = *cur
	return nil
}

func normalizeClientUpdate(info a2a.TaskInfo, update *a2a.TaskArtifactUpdateEvent) *a2a.TaskArtifactUpdateEvent {
	normalized := *update
	normalized.TaskID = info.TaskID
	normalized.ContextID = info.ContextID
	normalized.Generation = 0
	artifactCopy := *update.Artifact
	artifactCopy.UpdatedAt = nil
	normalized.Artifact = &artifactCopy
	return &normalized
}

// trackedArtifact holds the artifact fields the manager needs to stamp later updates of the artifact.
type trackedArtifact struct {
	role            a2a.Role
	startGeneration a2a.TaskGeneration
}

// trackArtifact records the role and start generation of the artifact updated by a stamped event.
func trackArtifact(artifacts map[a2a.ArtifactID]trackedArtifact, event a2a.Event) {
	v, ok := event.(*a2a.TaskArtifactUpdateEvent)
	if !ok || v.Artifact == nil {
		return
	}
	tracked := artifacts[v.Artifact.ID]
	tracked.role = effectiveRole(v.Artifact.Role)
	if !v.Append {
		tracked.startGeneration = v.Artifact.StartGeneration
	}
	artifacts[v.Artifact.ID] = tracked
}

// recordMutation returns a copy of the event with the generation of the mutation it causes, and the task's
// updatedAt after the mutation. The task's updatedAt never decreases.
func recordMutation(event a2a.Event, gen a2a.TaskGeneration, prev *a2a.Task, artifactRole a2a.Role, artifacts map[a2a.ArtifactID]trackedArtifact) (a2a.Event, *a2a.Timestamp) {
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
		artifact.StartGeneration, artifact.EndGeneration = 0, gen
		if !v.Append {
			artifact.StartGeneration = cmp.Or(artifacts[artifact.ID].startGeneration, gen)
		}
		artifact.Role = effectiveRole(artifactRole)
		if artifact.UpdatedAt == nil {
			artifact.UpdatedAt = now()
		}
		artifact.UpdatedAt = laterOf(prev.UpdatedAt, artifact.UpdatedAt)
		res.Artifact = &artifact
		return &res, artifact.UpdatedAt

	case *a2a.TaskMessageUpdateEvent:
		res := *v
		res.Generation = gen
		res.Timestamp = laterOf(prev.UpdatedAt, now())
		return &res, res.Timestamp

	case *a2a.Task:
		res := *v
		res.Generation = gen
		res.CreatedAt, res.Timeline = prev.CreatedAt, prev.Timeline
		res.UpdatedAt = laterOf(prev.UpdatedAt, now())
		return &res, res.UpdatedAt
	}
	return event, prev.UpdatedAt
}

func effectiveRole(role a2a.Role) a2a.Role {
	if role == a2a.RoleUnspecified {
		return a2a.RoleAgent
	}
	return role
}

func withArtifactGenerations(artifacts []*a2a.Artifact, ts *a2a.Timestamp) []*a2a.Artifact {
	res := slices.Clone(artifacts)
	for i, artifact := range res {
		if artifact == nil {
			continue
		}
		filled := *artifact
		filled.StartGeneration, filled.EndGeneration = 1, 1
		filled.Role = a2a.RoleAgent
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
