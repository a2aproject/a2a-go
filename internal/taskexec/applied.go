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

// This file checks whether a client request (message and/or artifact updates) has already been
// applied to a task.
//
// In cluster mode, a frontend enqueues a follow-up request and reads from the task's event queue
// while a separate worker persists the mutations. The frontend needs to recognize its own request
// to wait for the applied opening snapshot on live streams (taskAppliedRequest), to detect whether
// its request won generation expected+1 under IfGenerationMatch (generationGuard), and to skip
// prelude client artifact events when ReturnImmediately is set (SameClientArtifactUpdate).
//
// Messages carry Message.ID, so they can be matched by ID. TaskArtifactUpdateEvent has no
// per-update idempotency ID in the A2A protocol, so matching artifact updates relies on task
// generation bounds and comparing client-authored content.

package taskexec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/taskupdate"
)

type appliedRequest struct {
	messageID      string
	artifactCount  int
	firstArtifact  *a2a.TaskArtifactUpdateEvent
	lastArtifactID a2a.ArtifactID
}

func newAppliedRequest(req *a2a.SendMessageRequest) appliedRequest {
	var ar appliedRequest
	if req == nil {
		return ar
	}
	if req.Message != nil {
		ar.messageID = req.Message.ID
	}
	if n := len(req.ArtifactUpdates); n > 0 {
		ar.artifactCount = n
		if req.ArtifactUpdates[0] != nil && req.ArtifactUpdates[0].Artifact != nil {
			ar.firstArtifact = req.ArtifactUpdates[0]
		}
		if req.ArtifactUpdates[n-1] != nil && req.ArtifactUpdates[n-1].Artifact != nil {
			ar.lastArtifactID = req.ArtifactUpdates[n-1].Artifact.ID
		}
	}
	return ar
}

func (r appliedRequest) mutationCount() a2a.TaskGeneration {
	var n a2a.TaskGeneration
	if r.messageID != "" {
		n++
	}
	return n + a2a.TaskGeneration(r.artifactCount)
}

func taskAppliedRequest(stored *taskstore.StoredTask, req appliedRequest, fromVersion taskstore.TaskVersion, fromGen a2a.TaskGeneration) bool {
	if stored == nil || stored.Task == nil {
		return false
	}
	task := stored.Task
	if req.messageID != "" {
		msgGen, ok := MessageGeneration(task, req.messageID)
		if !ok {
			return false
		}
		if req.artifactCount == 0 {
			return true
		}
		if msgGen > 0 {
			return task.Generation >= msgGen+a2a.TaskGeneration(req.artifactCount)
		}
		return slices.ContainsFunc(task.Artifacts, func(a *a2a.Artifact) bool {
			return a != nil && a.ID == req.lastArtifactID
		})
	}
	if req.lastArtifactID != "" {
		if !stored.Version.After(fromVersion) {
			return false
		}
		if fromGen > 0 && task.Generation < fromGen+req.mutationCount() {
			return false
		}
		return slices.ContainsFunc(task.Artifacts, func(a *a2a.Artifact) bool {
			return a != nil && a.ID == req.lastArtifactID && (fromGen == 0 || a.EndGeneration >= fromGen+req.mutationCount())
		})
	}
	return false
}

// CountRecordedArtifacts returns how many leading artifact updates following baseGen have already been recorded on task.
func CountRecordedArtifacts(task *a2a.Task, baseGen a2a.TaskGeneration, updates []*a2a.TaskArtifactUpdateEvent) int {
	applied := 0
	for i, u := range updates {
		if !ArtifactRecordedAt(task, baseGen+1+a2a.TaskGeneration(i), u) {
			break
		}
		applied++
	}
	return applied
}

type generationGuard struct {
	store           taskstore.Store
	tid             a2a.TaskID
	expected        a2a.TaskGeneration
	req             appliedRequest
	passed          bool
	pendingSnapshot *a2a.Task
}

func newGenerationGuard(store taskstore.Store, tid a2a.TaskID, expected a2a.TaskGeneration, req appliedRequest) *generationGuard {
	return &generationGuard{store: store, tid: tid, expected: expected, req: req}
}

func (g *generationGuard) prepare(ctx context.Context, storedTask *taskstore.StoredTask, skipActiveSnapshot, waitForAll bool) (*a2a.Task, error) {
	if storedTask == nil || storedTask.Task == nil {
		return nil, fmt.Errorf("task snapshot loading failed: %w", a2a.ErrTaskNotFound)
	}
	task := storedTask.Task
	firstTarget := g.expected + 1
	if task.Generation >= firstTarget {
		if !g.matchesFirstAt(ctx, task, firstTarget) {
			return nil, generationMismatchError(g.tid, g.expected, task.Generation)
		}
		g.passed = true
		if waitForAll && task.Generation < g.expected+g.req.mutationCount() && !task.Status.State.Terminal() {
			return nil, nil
		}
		return task, nil
	}
	if task.Status.State.Terminal() {
		return nil, fmt.Errorf("task in a terminal state %q: %w", task.Status.State, a2a.ErrUnsupportedOperation)
	}
	if !skipActiveSnapshot {
		g.pendingSnapshot = task
	}
	return nil, nil
}

func (g *generationGuard) check(ctx context.Context, event a2a.Event) (pending *a2a.Task, skip bool, err error) {
	if g.passed {
		return nil, false, nil
	}
	resolved, err := g.verifyEventGeneration(ctx, event)
	if err != nil {
		return nil, false, err
	}
	if !resolved {
		return nil, true, nil
	}
	g.passed = true
	pending, g.pendingSnapshot = g.pendingSnapshot, nil
	return pending, false, nil
}

func (g *generationGuard) verifyEventGeneration(ctx context.Context, event a2a.Event) (bool, error) {
	target := g.expected + 1
	evGen := eventGeneration(event)
	if evGen > 0 && evGen < target {
		return false, nil
	}
	if evGen == target {
		if !g.matchesFirstEvent(event) {
			return false, generationMismatchError(g.tid, g.expected, evGen)
		}
		return true, nil
	}
	current, err := g.store.Get(ctx, g.tid)
	if err != nil {
		return false, fmt.Errorf("task snapshot loading failed: %w", err)
	}
	if current == nil || current.Task == nil {
		return false, fmt.Errorf("task snapshot loading failed: %w", a2a.ErrTaskNotFound)
	}
	if (evGen > target || current.Task.Generation >= target) && !g.matchesFirstAt(ctx, current.Task, target) {
		return false, generationMismatchError(g.tid, g.expected, max(current.Task.Generation, evGen))
	}
	return true, nil
}

func (g *generationGuard) matchesFirstEvent(event a2a.Event) bool {
	if g.req.messageID != "" {
		m, ok := event.(*a2a.TaskMessageUpdateEvent)
		return ok && m.Message != nil && m.Message.ID == g.req.messageID
	}
	a, ok := event.(*a2a.TaskArtifactUpdateEvent)
	return ok && SameClientArtifactUpdate(a, g.req.firstArtifact)
}

func (g *generationGuard) matchesFirstAt(ctx context.Context, task *a2a.Task, gen a2a.TaskGeneration) bool {
	if g.req.messageID != "" {
		return taskHasMessageAt(ctx, task, gen, g.req.messageID)
	}
	return ArtifactRecordedAt(task, gen, g.req.firstArtifact)
}

// ArtifactRecordedAt reports whether want appears to have been recorded on task at gen.
func ArtifactRecordedAt(task *a2a.Task, gen a2a.TaskGeneration, want *a2a.TaskArtifactUpdateEvent) bool {
	if task == nil || task.Generation < gen || want == nil || want.Artifact == nil {
		return false
	}
	if slices.ContainsFunc(task.Timeline, func(e *a2a.TimelineEntry) bool {
		return e != nil && e.Generation == gen
	}) {
		return false
	}
	var target *a2a.Artifact
	for _, a := range task.Artifacts {
		if a == nil {
			continue
		}
		if a.ID == want.Artifact.ID {
			target = a
			continue
		}
		if a.StartGeneration == gen || a.EndGeneration == gen {
			return false
		}
	}
	if target == nil || target.EndGeneration < gen {
		return false
	}
	if !want.Append && target.StartGeneration < gen {
		return false
	}
	if want.Append && target.StartGeneration == gen {
		return false
	}
	if target.EndGeneration == gen {
		return artifactMatchesUpdate(target, want)
	}
	if !want.Append && target.StartGeneration == gen {
		return artifactMatchesCreatePrefix(target, want.Artifact)
	}
	return artifactContainsParts(target.Parts, want.Artifact.Parts)
}

func artifactContainsParts(stored, want a2a.ContentParts) bool {
	if len(want) == 0 {
		return false
	}
	for i := 0; i <= len(stored)-len(want); i++ {
		if jsonEqual(stored[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

func artifactMatchesCreatePrefix(stored, want *a2a.Artifact) bool {
	if stored.Name != want.Name || stored.Description != want.Description || !slices.Equal(stored.Extensions, want.Extensions) {
		return false
	}
	if len(stored.Parts) < len(want.Parts) {
		return false
	}
	return jsonEqual(stored.Parts[:len(want.Parts)], want.Parts)
}

// SameClientArtifactUpdate reports whether got carries the same client-authored content as want,
// ignoring server-owned fields and nil-vs-empty map/slice differences from serialization round-trips.
func SameClientArtifactUpdate(got, want *a2a.TaskArtifactUpdateEvent) bool {
	if got == nil || want == nil || got.Artifact == nil || want.Artifact == nil {
		return false
	}
	if got.Append != want.Append || got.LastChunk != want.LastChunk || !jsonEqualMap(got.Metadata, want.Metadata) {
		return false
	}
	return jsonEqual(stripServerArtifactFields(got.Artifact), stripServerArtifactFields(want.Artifact))
}

func artifactMatchesUpdate(stored *a2a.Artifact, want *a2a.TaskArtifactUpdateEvent) bool {
	if !want.Append {
		return jsonEqual(stripServerArtifactFields(stored), stripServerArtifactFields(want.Artifact))
	}
	wa := want.Artifact
	if len(stored.Parts) < len(wa.Parts) {
		return false
	}
	return jsonEqual(stored.Parts[len(stored.Parts)-len(wa.Parts):], wa.Parts)
}

func stripServerArtifactFields(a *a2a.Artifact) a2a.Artifact {
	cp := *a
	cp.Role = a2a.RoleUnspecified
	cp.StartGeneration = 0
	cp.EndGeneration = 0
	cp.UpdatedAt = nil
	return cp
}

func jsonEqualMap(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return jsonEqual(a, b)
}

func jsonEqual(a, b any) bool {
	ba, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(ba, bb)
}

func taskHasMessageAt(ctx context.Context, task *a2a.Task, gen a2a.TaskGeneration, msgID string) bool {
	if slices.ContainsFunc(task.Timeline, func(e *a2a.TimelineEntry) bool {
		return e != nil && e.Generation == gen && e.Message != nil && e.Message.ID == msgID
	}) {
		return true
	}
	return taskupdate.LegacyMessageUpdate(ctx) && slices.ContainsFunc(task.History, func(m *a2a.Message) bool {
		return m != nil && m.ID == msgID
	})
}
