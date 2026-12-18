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
	"slices"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/godebug"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
)

const maxCancelationAttempts = 10

// ManagerOption configures a [Manager].
type ManagerOption func(*Manager)

// WithInitialArtifacts sets client-written artifact updates to apply when the agent creates a task.
func WithInitialArtifacts(updates []*a2a.TaskArtifactUpdateEvent) ManagerOption {
	return func(m *Manager) {
		m.requestArtifacts = updates
	}
}

// WithDisallowCollaboration rejects updates to an existing artifact whose creator role differs from the sender's.
func WithDisallowCollaboration(disallow bool) ManagerOption {
	return func(m *Manager) {
		m.disallowCollaboration = disallow
	}
}

// Manager is used for processing [a2a.Event] related to an [a2a.Task]. It updates
// the Task accordingly and uses [taskstore.Store] to store the new state.
type Manager struct {
	taskInfo     a2a.TaskInfo
	store        taskstore.Store
	materializer taskstore.UpdateMaterializer
	initTask     *taskstore.StoredTask
	// request is the client message recorded on the timeline when the agent creates a task.
	request *a2a.Message
	// requestArtifacts are client-written artifact updates applied after request when the agent creates a task.
	requestArtifacts      []*a2a.TaskArtifactUpdateEvent
	disallowCollaboration bool

	// tracked is the state produced by the materializer. It can be shared with the store and event subscribers,
	// so it must never be modified in place.
	tracked *a2a.Task
	// state is tracked separately, because custom materializers are not required to track it.
	state a2a.TaskState
	// artifactRoles tracks creator roles separately, because custom materializers are not required to track artifacts.
	artifactRoles map[a2a.ArtifactID]a2a.Role
	// version is the last known stored version.
	version taskstore.TaskVersion
	// processed is set once the first agent event was processed.
	processed bool
}

// NewManager is a [Manager] constructor function. The request is the client message which started the execution,
// it is recorded on the timeline if the execution creates a task.
func NewManager(store taskstore.Store, info a2a.TaskInfo, task *taskstore.StoredTask, request *a2a.Message, m taskstore.UpdateMaterializer, opts ...ManagerOption) (*Manager, error) {
	mgr := &Manager{
		taskInfo:      info,
		store:         store,
		materializer:  m,
		initTask:      task,
		request:       request,
		artifactRoles: make(map[a2a.ArtifactID]a2a.Role),
	}
	for _, opt := range opts {
		opt(mgr)
	}
	if mgr.materializer == nil {
		return nil, fmt.Errorf("materializer must be set")
	}
	if task != nil {
		taskCopy, err := utils.DeepCopy(task.Task)
		if err != nil {
			return nil, err
		}
		mgr.track(taskCopy, task.Version, taskCopy.Status.State)
		mgr.seedArtifactRoles(taskCopy.Artifacts)
	}
	return mgr, nil
}

// ValidateClientArtifacts verifies that all client-written artifact updates can be applied to task in order
// without mutating task. Pass a nil task when validating updates for a task-creating request.
func ValidateClientArtifacts(task *a2a.Task, updates []*a2a.TaskArtifactUpdateEvent, disallowCollaboration bool) error {
	if len(updates) == 0 {
		return nil
	}
	roles := make(map[a2a.ArtifactID]a2a.Role)
	if task != nil {
		for _, a := range task.Artifacts {
			if a != nil {
				roles[a.ID] = effectiveRole(a.Role)
			}
		}
	}
	for _, u := range updates {
		if u == nil || u.Artifact == nil {
			return fmt.Errorf("artifact update is required: %w", a2a.ErrInvalidParams)
		}
		if u.Artifact.ID == "" {
			return fmt.Errorf("artifact ID is required: %w", a2a.ErrInvalidParams)
		}
		if len(u.Artifact.Parts) == 0 {
			return fmt.Errorf("artifact parts cannot be empty: %w", a2a.ErrInvalidParams)
		}
		for _, part := range u.Artifact.Parts {
			if part == nil {
				return fmt.Errorf("artifact part cannot be nil: %w", a2a.ErrInvalidParams)
			}
		}
		existingRole, exists := roles[u.Artifact.ID]
		if !exists && u.Append {
			return fmt.Errorf("no artifact %q found for update: %w", u.Artifact.ID, a2a.ErrInvalidParams)
		}
		if exists && disallowCollaboration && existingRole != a2a.RoleUser {
			return fmt.Errorf("artifact %q was created with role %s and cannot be updated by %s: %w", u.Artifact.ID, existingRole, a2a.RoleUser, a2a.ErrInvalidParams)
		}
		if !exists {
			roles[u.Artifact.ID] = a2a.RoleUser
		}
	}
	return nil
}

// InMemorySnapshot returns the latest materialized task state if update manager has it.
func (mgr *Manager) InMemorySnapshot() (*taskstore.StoredTask, bool) {
	if mgr.tracked != nil && mgr.materializer.ReturnsFullSnapshot() {
		return &taskstore.StoredTask{Task: mgr.tracked, Version: mgr.version}, true
	}
	return nil, false
}

// SetTaskFailed attempts to move the Task to failed state. It fails if the task is already in a terminal state.
// The store receives a synthesized failed [a2a.TaskStatusUpdateEvent], so that stores which derive
// the task state from events record the failure.
func (mgr *Manager) SetTaskFailed(ctx context.Context) error {
	if mgr.tracked == nil {
		return fmt.Errorf("execution failed before a task was created")
	}
	if mgr.state.Terminal() {
		return fmt.Errorf("%q task can not be moved to failed state", mgr.state)
	}
	_, _, err := mgr.apply(ctx, a2a.NewStatusUpdateEvent(mgr.taskInfo, a2a.TaskStateFailed, nil), a2a.RoleUnspecified)
	return err
}

// AppendMessage records a client message on the task. It returns the [a2a.TaskMessageUpdateEvent] to deliver
// to subscribers.
func (mgr *Manager) AppendMessage(ctx context.Context, msg *a2a.Message) (a2a.Event, taskstore.TaskVersion, error) {
	return mgr.apply(ctx, a2a.NewMessageUpdateEvent(mgr.taskInfo, msg), a2a.RoleUnspecified)
}

// AppendArtifactUpdate records a client-written artifact update on the task. It ignores any client-supplied
// generation or updatedAt and returns the server-stamped [a2a.TaskArtifactUpdateEvent] to deliver to subscribers.
func (mgr *Manager) AppendArtifactUpdate(ctx context.Context, update *a2a.TaskArtifactUpdateEvent) (*a2a.TaskArtifactUpdateEvent, taskstore.TaskVersion, error) {
	if update == nil || update.Artifact == nil {
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("artifact update is required: %w", a2a.ErrInvalidParams)
	}
	if len(update.Artifact.Parts) == 0 {
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("artifact cannot be empty: %w", a2a.ErrInvalidParams)
	}
	emitted, version, err := mgr.applyArtifactUpdate(ctx, normalizeClientUpdate(mgr.taskInfo, update), a2a.RoleUser)
	if err != nil {
		return nil, taskstore.TaskVersionMissing, err
	}
	return emitted.(*a2a.TaskArtifactUpdateEvent), version, nil
}

// Process validates the event associated with the managed [a2a.Task] and integrates the new state into it.
// It returns the event to deliver to subscribers. For task mutations it is a copy of the event carrying the
// task generation and time of the mutation.
func (mgr *Manager) Process(ctx context.Context, event a2a.Event) (a2a.Event, taskstore.TaskVersion, error) {
	first := !mgr.processed
	mgr.processed = true

	if _, ok := event.(*a2a.Message); ok {
		if mgr.tracked != nil {
			return nil, taskstore.TaskVersionMissing, fmt.Errorf("message not allowed after task was stored: %w", a2a.ErrInvalidAgentResponse)
		}
		return event, taskstore.TaskVersionMissing, nil
	}

	if mgr.state.Terminal() {
		if v, ok := event.(*a2a.Task); ok {
			if mgr.initTask != nil && v == mgr.initTask.Task {
				return event, mgr.version, nil
			}
		}
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("%q task state updates are not allowed: %w", mgr.state, a2a.ErrInvalidAgentResponse)
	}

	if v, ok := event.(*a2a.Task); ok {
		if err := mgr.validate(v); err != nil {
			return nil, taskstore.TaskVersionMissing, err
		}
		if mgr.tracked == nil {
			return mgr.create(ctx, v)
		}
		if !first && v.Status.State != a2a.TaskStateCanceled && godebug.Value(ctx, "midstreamtask") != "1" {
			return nil, taskstore.TaskVersionMissing, fmt.Errorf("task is only allowed as the first event: %w", a2a.ErrInvalidAgentResponse)
		}
		return mgr.apply(ctx, event, a2a.RoleUnspecified)
	}

	switch v := event.(type) {
	case *a2a.TaskArtifactUpdateEvent:
		if err := mgr.validate(v); err != nil {
			return nil, taskstore.TaskVersionMissing, err
		}
		if v.Artifact == nil || len(v.Artifact.Parts) == 0 {
			return nil, taskstore.TaskVersionMissing, fmt.Errorf("artifact cannot be empty: %w", a2a.ErrInvalidAgentResponse)
		}
		return mgr.applyArtifactUpdate(ctx, v, a2a.RoleAgent)

	case *a2a.TaskStatusUpdateEvent:
		if err := mgr.validate(v); err != nil {
			return nil, taskstore.TaskVersionMissing, err
		}
		return mgr.updateStatus(ctx, v)

	default:
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("unexpected event type %T: %w", v, a2a.ErrInvalidAgentResponse)
	}
}

func (mgr *Manager) updateStatus(ctx context.Context, event *a2a.TaskStatusUpdateEvent) (a2a.Event, taskstore.TaskVersion, error) {
	for range maxCancelationAttempts {
		emitted, version, err := mgr.apply(ctx, event, a2a.RoleUnspecified)
		if err == nil {
			return emitted, version, nil
		}

		if !errors.Is(err, taskstore.ErrConcurrentModification) || event.Status.State != a2a.TaskStateCanceled {
			return nil, taskstore.TaskVersionMissing, err
		}

		storedTask, getErr := mgr.store.Get(ctx, event.TaskID)
		if getErr != nil {
			return nil, taskstore.TaskVersionMissing, fmt.Errorf("failed to get task: %w", getErr)
		}

		if storedTask.Task.Status.State.Terminal() && storedTask.Task.Status.State != a2a.TaskStateCanceled {
			return nil, taskstore.TaskVersionMissing, fmt.Errorf("task moved to %q before it could be cancelled: %w", storedTask.Task.Status.State, taskstore.ErrConcurrentModification)
		}

		mgr.track(storedTask.Task, storedTask.Version, storedTask.Task.Status.State)

		if storedTask.Task.Status.State == a2a.TaskStateCanceled {
			return storedTask.Task, mgr.version, nil
		}
	}

	return nil, taskstore.TaskVersionMissing, fmt.Errorf("max task cancelation attempts reached: %w", taskstore.ErrConcurrentModification)
}

func (mgr *Manager) create(ctx context.Context, task *a2a.Task) (a2a.Event, taskstore.TaskVersion, error) {
	recorded := *task
	if err := recordCreation(&recorded, mgr.request, mgr.requestArtifacts, mgr.disallowCollaboration); err != nil {
		return nil, taskstore.TaskVersionMissing, err
	}
	created, err := utils.DeepCopy(&recorded)
	if err != nil {
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("failed to copy task: %w", err)
	}
	version, err := mgr.store.Create(ctx, created)
	if err != nil {
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("failed to create task: %w", err)
	}
	mgr.track(created, version, created.Status.State)
	mgr.seedArtifactRoles(created.Artifacts)
	return &recorded, version, nil
}

func (mgr *Manager) applyArtifactUpdate(ctx context.Context, event *a2a.TaskArtifactUpdateEvent, senderRole a2a.Role) (a2a.Event, taskstore.TaskVersion, error) {
	if mgr.tracked == nil {
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("first event must be a Task or a message: %w", a2a.ErrInvalidAgentResponse)
	}
	role, err := mgr.resolveArtifactRole(event.Artifact.ID, senderRole, event.Append)
	if err != nil {
		return nil, taskstore.TaskVersionMissing, err
	}
	return mgr.apply(ctx, event, role)
}

func (mgr *Manager) resolveArtifactRole(id a2a.ArtifactID, senderRole a2a.Role, appendMode bool) (a2a.Role, error) {
	existingRole, exists := mgr.artifactRoles[id]
	if !exists {
		if appendMode {
			return a2a.RoleUnspecified, fmt.Errorf("no artifact %q found for update: %w", id, artifactUpdateErr(senderRole))
		}
		return senderRole, nil
	}
	if mgr.disallowCollaboration && existingRole != senderRole {
		return a2a.RoleUnspecified, fmt.Errorf("artifact %q was created with role %s and cannot be updated by %s: %w", id, existingRole, senderRole, artifactUpdateErr(senderRole))
	}
	return existingRole, nil
}

func artifactUpdateErr(senderRole a2a.Role) error {
	if senderRole == a2a.RoleUser {
		return a2a.ErrInvalidParams
	}
	return a2a.ErrInvalidAgentResponse
}

func (mgr *Manager) seedArtifactRoles(artifacts []*a2a.Artifact) {
	for _, a := range artifacts {
		if a != nil {
			mgr.artifactRoles[a.ID] = effectiveRole(a.Role)
		}
	}
}

func (mgr *Manager) apply(ctx context.Context, event a2a.Event, artifactRole a2a.Role) (a2a.Event, taskstore.TaskVersion, error) {
	if mgr.tracked == nil {
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("first event must be a Task or a message: %w", a2a.ErrInvalidAgentResponse)
	}

	prevTask := mgr.tracked
	gen := prevTask.Generation + 1
	event, updatedAt := recordMutation(event, gen, prevTask, artifactRole)
	update := event
	var downgradedMsg *a2a.TaskMessageUpdateEvent
	if v, ok := event.(*a2a.TaskMessageUpdateEvent); ok && LegacyMessageUpdate(ctx) {
		update = v.Message
		downgradedMsg = v
	}
	task, err := mgr.materializer.ApplyUpdate(ctx, prevTask, update)
	if err != nil {
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("apply event: %w", err)
	}
	if task == nil {
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("bug: task materializer returned nil task for %T", event)
	}
	// Materializers are not required to track these fields, so they're set on the result.
	withGen := *task
	withGen.Generation, withGen.UpdatedAt, withGen.CreatedAt = gen, updatedAt, prevTask.CreatedAt
	if downgradedMsg != nil {
		msgCopy, err := utils.DeepCopy(downgradedMsg.Message)
		if err != nil {
			return nil, taskstore.TaskVersionMissing, fmt.Errorf("copy message for timeline: %w", err)
		}
		withGen.Timeline = append(slices.Clone(withGen.Timeline), &a2a.TimelineEntry{
			Message:    msgCopy,
			Generation: downgradedMsg.Generation,
			Timestamp:  downgradedMsg.Timestamp,
		})
	}
	task = &withGen

	version, err := mgr.store.Update(ctx, &taskstore.UpdateRequest{
		Task:        task,
		Event:       update,
		PrevTask:    prevTask,
		PrevVersion: mgr.version,
	})
	if err != nil {
		return nil, taskstore.TaskVersionMissing, fmt.Errorf("failed to save task state: %w", err)
	}

	state := mgr.state
	switch v := event.(type) {
	case *a2a.Task:
		state = v.Status.State
		mgr.seedArtifactRoles(v.Artifacts)
	case *a2a.TaskStatusUpdateEvent:
		state = v.Status.State
	case *a2a.TaskArtifactUpdateEvent:
		if v.Artifact != nil {
			mgr.artifactRoles[v.Artifact.ID] = effectiveRole(v.Artifact.Role)
		}
	}
	mgr.track(task, version, state)

	return event, version, nil
}

// LegacyMessageUpdate reports whether A2AGODEBUG=nomessageupdateevent=1 restores the behavior of earlier SDK versions,
// where a client message appended to a task is stored as an [a2a.Message] and is not sent to subscribers.
func LegacyMessageUpdate(ctx context.Context) bool {
	return godebug.Value(ctx, "nomessageupdateevent") == "1"
}

func (mgr *Manager) track(t *a2a.Task, v taskstore.TaskVersion, state a2a.TaskState) {
	mgr.tracked = t
	mgr.version = v
	mgr.state = state
}

func (mgr *Manager) validate(provider a2a.TaskInfoProvider) error {
	info := provider.TaskInfo()
	if mgr.taskInfo.TaskID != info.TaskID {
		return fmt.Errorf("task IDs don't match: %s != %s", info.TaskID, mgr.taskInfo.TaskID)
	}
	if mgr.taskInfo.ContextID != info.ContextID {
		return fmt.Errorf("context IDs don't match: %s != %s", info.ContextID, mgr.taskInfo.ContextID)
	}
	return nil
}
