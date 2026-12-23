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

package taskstore

import (
	"context"
	"errors"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// ErrTaskAlreadyExists indicates that a task with the provided ID already exists.
var ErrTaskAlreadyExists = errors.New("task already exists")

// ErrConcurrentModification indicates that optimistic concurrency control failed.
// Task store implementations MUST return it when the provided [UpdateRequest.PrevVersion]
// does not match the latest stored task version.
var ErrConcurrentModification = errors.New("concurrent modification")

// TaskVersion is a version of the task stored on the server.
type TaskVersion int64

// TaskVersionMissing is a special value used to denote that task version is not being tracked.
var TaskVersionMissing TaskVersion = 0

// After returns true if the version is greater than the other version.
// The methods consider every state "latest" if the version is not tracked (TaskVersionMissing).
// It is expected that:
//
//	v1 := TaskVersionMissing
//	v2 := TaskVersionMissing
//	v1.After(v2) == v2.After(v1)
func (v TaskVersion) After(another TaskVersion) bool {
	if another == TaskVersionMissing {
		return true
	}
	if v == TaskVersionMissing {
		return false
	}
	return another < v
}

// StoredTask represents a task stored in the task store.
type StoredTask struct {
	// Task is the stored data.
	Task *a2a.Task
	// Version is the task store version used for tracking task modifications.
	Version TaskVersion
	// User is the identity of the task owner (set by the Authenticator on Create).
	User string
}

// UpdateRequest represents a request to update a task.
type UpdateRequest struct {
	// Task represents the desired state of the task in the store. During agent execution it is the task
	// produced by [UpdateMaterializer], which might not be the full task state if a partial materializer was provided.
	// The store MUST NOT modify the task, because it can share data with the event and with the previous task state.
	Task *a2a.Task
	// Event is the event that triggered the update. When a client message is appended to an existing task, it is
	// an [a2a.TaskMessageUpdateEvent]. Setting A2AGODEBUG=nomessageupdateevent=1 restores the behavior of earlier SDK
	// versions: the event is the [a2a.Message] and the SDK doesn't broadcast it. Use it while processes built with earlier
	// SDK versions read the events (e.g. a cluster-mode rolling upgrade). This setting will be removed in a future release.
	// The store MUST NOT modify the event, because it is delivered to subscribers concurrently.
	Event a2a.Event
	// PrevTask is the previous state of the task in the store. It is passed for implementations which
	// need to understand how exactly the task was changed by event.
	PrevTask *a2a.Task
	// PrevVersion is the version of the task before the update. It is passed for detecting concurrent udpates.
	// If the provided version does not match the latest task version the update request MUST be rejected with [ErrConcurrentModification].
	PrevVersion TaskVersion
}

// Store is an interface the server stack uses for storing and retrieving tasks.
type Store interface {
	// Create creates a new task. It should return [ErrTaskAlreadyExists] if a task with the provided ID already exists.
	Create(ctx context.Context, task *a2a.Task) (TaskVersion, error)

	// Update updates the stored task. It should return [a2a.ErrTaskNotFound] if a task with the provided ID doesn't exist.
	// When a new user message gets appended to the history of an existing task, [UpdateRequest.Event] is
	// an [a2a.TaskMessageUpdateEvent] (see [UpdateRequest.Event]).
	Update(ctx context.Context, update *UpdateRequest) (TaskVersion, error)

	// Get retrieves a task by ID. If a Task doesn't exist the method should return [a2a.ErrTaskNotFound].
	// The returned task must be the full task state matching the returned version.
	Get(ctx context.Context, taskID a2a.TaskID) (*StoredTask, error)

	// List retrieves a list of tasks based on the provided request.
	// When [a2a.ListTasksRequest.View] is [a2a.TaskViewSummary] the store can skip loading the fields the view leaves out.
	List(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error)
}

// ViewGetter is an optional interface for a [Store] which can load a task without the fields left out by a view,
// for example without rebuilding artifacts and history from stored events.
// The SDK uses it for [a2a.TaskViewSummary] reads: client requests with this view and internal reads
// which only check task existence, ownership, context or state.
// Store wrappers should implement it by calling [GetView] on the wrapped store. A type which embeds a ViewGetter
// and overrides [Store.Get] must also override GetView.
type ViewGetter interface {
	// GetView retrieves a task by ID like [Store.Get]. The returned task can leave out the fields not selected by view.
	// It MUST apply the same access checks as [Store.Get], because the SDK uses it to authorize task access.
	GetView(ctx context.Context, taskID a2a.TaskID, view a2a.TaskView) (*StoredTask, error)
}

// GetView retrieves a task for a view. It uses [ViewGetter] if the store implements it and the view is
// [a2a.TaskViewSummary], otherwise it calls [Store.Get].
func GetView(ctx context.Context, store Store, taskID a2a.TaskID, view a2a.TaskView) (*StoredTask, error) {
	if vg, ok := store.(ViewGetter); ok && view == a2a.TaskViewSummary {
		return vg.GetView(ctx, taskID, view)
	}
	return store.Get(ctx, taskID)
}

// BatchUpdater is an optional interface for a [Store] that can apply multiple updates to a task atomically.
// The SDK uses it when a single client request carries more than one task mutation so a failure leaves the task unchanged.
// Store wrappers that forward to a wrapped store should implement it if the wrapped store can be a BatchUpdater.
type BatchUpdater interface {
	// UpdateBatch applies updates in order as a single atomic unit for one task, checking updates[0].PrevVersion
	// for optimistic concurrency control and returning [ErrConcurrentModification] on mismatch.
	// It returns one [TaskVersion] per update in order (strictly increasing when versions are tracked,
	// or [TaskVersionMissing] when untracked). Returning an error MUST leave the stored task unchanged.
	UpdateBatch(ctx context.Context, updates []*UpdateRequest) ([]TaskVersion, error)
}
