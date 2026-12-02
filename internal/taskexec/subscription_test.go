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

package taskexec

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/a2aproject/a2a-go/v2/internal/testutil"
	"github.com/google/go-cmp/cmp"
)

func TestRemoteSubscription_Events(t *testing.T) {
	tid := a2a.NewTaskID()

	tests := []struct {
		name              string
		snapshot          *a2a.Task
		snapshotVersion   taskstore.TaskVersion
		cancel            bool
		cancelFromVersion taskstore.TaskVersion
		events            []a2a.Event
		eventVersions     []taskstore.TaskVersion
		wantEvents        []a2a.Event
		getTaskErr        error
		queueReadErr      error
		wantErrContain    string
	}{
		{
			name:       "terminal task state event subscription",
			events:     []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}},
			wantEvents: []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}},
		},
		{
			name:       "input-required task event ends subscription",
			events:     []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}},
			wantEvents: []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}},
		},
		{
			name:     "task snapshot emitted before events subscription",
			snapshot: &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
			events:   []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}},
			wantEvents: []a2a.Event{
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
		},
		{
			name:       "terminal task state snapshot ends subscription",
			snapshot:   &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			events:     []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateFailed}}}, // not received
			wantEvents: []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}},
		},
		{
			name:     "final task status update event ends subscription",
			snapshot: &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
			events: []a2a.Event{
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateFailed}}, // not received
			},
			wantEvents: []a2a.Event{
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
		},
		{
			name:            "events older than snapshot are skipped",
			snapshot:        &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
			snapshotVersion: taskstore.TaskVersion(2),
			events: []a2a.Event{
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateSubmitted}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			eventVersions: []taskstore.TaskVersion{
				// older than snapshot
				taskstore.TaskVersion(1), taskstore.TaskVersion(2),
				// newer than snapshot
				taskstore.TaskVersion(3), taskstore.TaskVersion(4),
			},
			wantEvents: []a2a.Event{
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
		},
		{
			name:              "cancel subscription skips non-terminal snapshot and older events",
			snapshot:          &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
			snapshotVersion:   taskstore.TaskVersion(2),
			cancel:            true,
			cancelFromVersion: taskstore.TaskVersion(2),
			events: []a2a.Event{
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
			},
			eventVersions: []taskstore.TaskVersion{taskstore.TaskVersion(2), taskstore.TaskVersion(3)},
			wantEvents:    []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}}},
		},
		{
			name:              "cancel subscription emits refusal persisted before snapshot was loaded",
			snapshot:          &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
			snapshotVersion:   taskstore.TaskVersion(3),
			cancel:            true,
			cancelFromVersion: taskstore.TaskVersion(2),
			events:            []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}},
			eventVersions:     []taskstore.TaskVersion{taskstore.TaskVersion(3)},
			wantEvents:        []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}},
		},
		{
			name:       "cancel subscription emits terminal snapshot",
			snapshot:   &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
			cancel:     true,
			events:     []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateFailed}}}, // not received
			wantEvents: []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}}},
		},
		{
			name:     "user message from history update is skipped",
			snapshot: &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
			events: []a2a.Event{
				&a2a.Message{ID: "user-msg", TaskID: tid, Role: a2a.MessageRoleUser},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			wantEvents: []a2a.Event{
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
		},
		{
			name:       "agent message ends subscription",
			events:     []a2a.Event{&a2a.Message{ID: "agent-msg", TaskID: tid, Role: a2a.MessageRoleAgent}},
			wantEvents: []a2a.Event{&a2a.Message{ID: "agent-msg", TaskID: tid, Role: a2a.MessageRoleAgent}},
		},
		{
			name:       "queue read error ends subscription",
			snapshot:   &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			events:     []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateFailed}}}, // not received
			wantEvents: []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}},
		},
		{
			name:           "error if task loading fails",
			getTaskErr:     fmt.Errorf("db unavailable"),
			wantErrContain: "db unavailable",
		},
		{
			name:           "error if queue read fails",
			events:         []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}},
			queueReadErr:   fmt.Errorf("queue failed"),
			wantEvents:     []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}},
			wantErrContain: "queue failed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := testutil.NewTestTaskStore()
			if tc.getTaskErr != nil {
				store.GetFunc = func(context.Context, a2a.TaskID) (*taskstore.StoredTask, error) {
					return nil, tc.getTaskErr
				}
			} else if tc.snapshot != nil {
				version := taskstore.TaskVersionMissing
				if tc.snapshotVersion != taskstore.TaskVersionMissing {
					version = tc.snapshotVersion
				}
				store.GetFunc = func(context.Context, a2a.TaskID) (*taskstore.StoredTask, error) {
					return &taskstore.StoredTask{Task: tc.snapshot, Version: version}, nil
				}
			}

			queue := testutil.NewTestEventQueue()
			events, eventVersions := tc.events, tc.eventVersions
			queue.ReadFunc = func(context.Context) (*eventqueue.Message, error) {
				if len(events) == 0 {
					return nil, tc.queueReadErr
				}
				version := taskstore.TaskVersionMissing
				if len(eventVersions) > 0 {
					version = eventVersions[0]
					eventVersions = eventVersions[1:]
				}
				event := events[0]
				events = events[1:]
				return &eventqueue.Message{Event: event, TaskVersion: version}, nil
			}
			queueClosed := false
			queue.CloseFunc = func() error {
				queueClosed = true
				return nil
			}

			sub := newRemoteSubscription(queue, store, tid)
			if tc.cancel {
				sub = newRemoteCancelSubscription(queue, store, tid, tc.cancelFromVersion)
			}
			var gotEvents []a2a.Event
			var gotErr error
			for event, err := range sub.Events(t.Context()) {
				if err != nil {
					gotErr = err
					break
				}
				gotEvents = append(gotEvents, event)
			}

			if !queueClosed {
				t.Fatalf("queue was not closed by consumed subscription")
			}
			if gotErr != nil && tc.wantErrContain == "" {
				t.Fatalf("Events() error = %v, want nil", gotErr)
			}
			if gotErr == nil && tc.wantErrContain != "" {
				t.Fatalf("Events() error = nil, want %v", tc.wantErrContain)
			}
			if gotErr != nil && !strings.Contains(gotErr.Error(), tc.wantErrContain) {
				t.Fatalf("Events() error = nil, want %v", tc.wantErrContain)
			}
			if diff := cmp.Diff(tc.wantEvents, gotEvents); diff != "" {
				t.Fatalf("Events() result mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRemoteSubscription_ErrorOnDoubleConsumption(t *testing.T) {
	ctx := t.Context()
	task := &a2a.Task{ID: a2a.NewTaskID()}
	queue := testutil.NewTestEventQueue()
	store := testutil.NewTestTaskStore().WithTasks(t, task)
	sub := newRemoteSubscription(queue, store, task.ID)

	if _, err := consumeOne(sub.Events(ctx)); err != nil {
		t.Fatalf("sub.Events(ctx) failed with %v, want task snapshot", err)
	}
	if _, err := consumeOne(sub.Events(ctx)); err == nil {
		t.Fatalf("sub.Events(ctx) returned an element after double consumption, want err")
	}
}

func consumeOne(seq iter.Seq2[a2a.Event, error]) (a2a.Event, error) {
	next, stop := iter.Pull2(seq)
	event, err, _ := next()
	stop()
	return event, err
}

func TestRemoteSubscription_GenerationGuard(t *testing.T) {
	t.Parallel()
	tid := a2a.NewTaskID()
	ownMsg := &a2a.Message{ID: "msg-own", Role: a2a.MessageRoleUser}
	otherMsg := &a2a.Message{ID: "msg-other", Role: a2a.MessageRoleUser}

	tests := []struct {
		name       string
		guard      *generationGuard
		snapshots  []*a2a.Task
		events     []a2a.Event
		wantEvents []a2a.Event
		wantErr    error
	}{
		{
			name:  "snapshot at target with own message continues streaming",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{{
				ID:         tid,
				Generation: 3,
				Status:     a2a.TaskStatus{State: a2a.TaskStateWorking},
				Timeline:   []*a2a.TimelineEntry{{Message: ownMsg, Generation: 3}},
			}},
			events: []a2a.Event{
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			wantEvents: []a2a.Event{
				&a2a.Task{
					ID:         tid,
					Generation: 3,
					Status:     a2a.TaskStatus{State: a2a.TaskStateWorking},
					Timeline:   []*a2a.TimelineEntry{{Message: ownMsg, Generation: 3}},
				},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
		},
		{
			name:  "snapshot past target with own message and terminal state returns snapshot",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{{
				ID:         tid,
				Generation: 4,
				Status:     a2a.TaskStatus{State: a2a.TaskStateCompleted},
				Timeline: []*a2a.TimelineEntry{
					{Message: ownMsg, Generation: 3},
					{Status: &a2a.TaskStatus{State: a2a.TaskStateCompleted}, Generation: 4},
				},
			}},
			wantEvents: []a2a.Event{
				&a2a.Task{
					ID:         tid,
					Generation: 4,
					Status:     a2a.TaskStatus{State: a2a.TaskStateCompleted},
					Timeline: []*a2a.TimelineEntry{
						{Message: ownMsg, Generation: 3},
						{Status: &a2a.TaskStatus{State: a2a.TaskStateCompleted}, Generation: 4},
					},
				},
			},
		},
		{
			name:  "snapshot at target with different message returns mismatch",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{{
				ID:         tid,
				Generation: 3,
				Status:     a2a.TaskStatus{State: a2a.TaskStateWorking},
				Timeline:   []*a2a.TimelineEntry{{Message: otherMsg, Generation: 3}},
			}},
			wantErr: a2a.ErrTaskGenerationMismatch,
		},
		{
			name:  "snapshot at target with status change returns mismatch",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{{
				ID:         tid,
				Generation: 3,
				Status:     a2a.TaskStatus{State: a2a.TaskStateCanceled},
				Timeline:   []*a2a.TimelineEntry{{Status: &a2a.TaskStatus{State: a2a.TaskStateCanceled}, Generation: 3}},
			}},
			wantErr: a2a.ErrTaskGenerationMismatch,
		},
		{
			name:  "queue event at target with own message yields snapshot and events",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{{
				ID:         tid,
				Generation: 2,
				Status:     a2a.TaskStatus{State: a2a.TaskStateInputRequired},
			}},
			events: []a2a.Event{
				&a2a.TaskMessageUpdateEvent{TaskID: tid, Generation: 3, Message: ownMsg},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			wantEvents: []a2a.Event{
				&a2a.Task{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.TaskMessageUpdateEvent{TaskID: tid, Generation: 3, Message: ownMsg},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
		},
		{
			name:  "queue event at target with other message returns mismatch without snapshot",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{{
				ID:         tid,
				Generation: 2,
				Status:     a2a.TaskStatus{State: a2a.TaskStateInputRequired},
			}},
			events: []a2a.Event{
				&a2a.TaskMessageUpdateEvent{TaskID: tid, Generation: 3, Message: otherMsg},
			},
			wantErr: a2a.ErrTaskGenerationMismatch,
		},
		{
			name:  "queue event at target with status update returns mismatch",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{{
				ID:         tid,
				Generation: 2,
				Status:     a2a.TaskStatus{State: a2a.TaskStateInputRequired},
			}},
			events: []a2a.Event{
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 3, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
			},
			wantErr: a2a.ErrTaskGenerationMismatch,
		},
		{
			name:  "queue event past target checks store timeline and accepts own message",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{
				{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				{
					ID:         tid,
					Generation: 4,
					Status:     a2a.TaskStatus{State: a2a.TaskStateCompleted},
					Timeline: []*a2a.TimelineEntry{
						{Message: ownMsg, Generation: 3},
						{Status: &a2a.TaskStatus{State: a2a.TaskStateCompleted}, Generation: 4},
					},
				},
			},
			events: []a2a.Event{
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			wantEvents: []a2a.Event{
				&a2a.Task{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
		},
		{
			name:  "queue event past target checks store timeline and rejects other message",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{
				{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				{
					ID:         tid,
					Generation: 4,
					Status:     a2a.TaskStatus{State: a2a.TaskStateCompleted},
					Timeline: []*a2a.TimelineEntry{
						{Message: otherMsg, Generation: 3},
						{Status: &a2a.TaskStatus{State: a2a.TaskStateCompleted}, Generation: 4},
					},
				},
			},
			events: []a2a.Event{
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			wantErr: a2a.ErrTaskGenerationMismatch,
		},
		{
			name:  "terminal snapshot below target fails without hanging",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{{
				ID:         tid,
				Generation: 2,
				Status:     a2a.TaskStatus{State: a2a.TaskStateCompleted},
			}},
			wantErr: a2a.ErrUnsupportedOperation,
		},
		{
			name:  "zero-generation events release guard and stream normally",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{
				{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
			},
			events: []a2a.Event{
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			wantEvents: []a2a.Event{
				&a2a.Task{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
		},
		{
			name:  "queue event past target with stale store read returns mismatch",
			guard: &generationGuard{expected: 2, messageID: ownMsg.ID},
			snapshots: []*a2a.Task{
				{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
			},
			events: []a2a.Event{
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			wantErr: a2a.ErrTaskGenerationMismatch,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := testutil.NewTestTaskStore()
			snapIdx := 0
			store.GetFunc = func(context.Context, a2a.TaskID) (*taskstore.StoredTask, error) {
				if snapIdx >= len(tc.snapshots) {
					return nil, a2a.ErrTaskNotFound
				}
				snap := tc.snapshots[snapIdx]
				snapIdx++
				return &taskstore.StoredTask{Task: snap, Version: taskstore.TaskVersion(snapIdx)}, nil
			}

			queue := testutil.NewTestEventQueue()
			events := tc.events
			queue.ReadFunc = func(context.Context) (*eventqueue.Message, error) {
				if len(events) == 0 {
					return nil, fmt.Errorf("unexpected queue read")
				}
				ev := events[0]
				events = events[1:]
				return &eventqueue.Message{Event: ev, TaskVersion: taskstore.TaskVersion(100 - len(events))}, nil
			}

			sub := newRemoteSubscription(queue, store, tid)
			sub.genGuard = tc.guard

			var gotEvents []a2a.Event
			var gotErr error
			for ev, err := range sub.Events(t.Context()) {
				if err != nil {
					gotErr = err
					break
				}
				gotEvents = append(gotEvents, ev)
			}

			if !errors.Is(gotErr, tc.wantErr) {
				t.Fatalf("sub.Events() error = %v, want %v", gotErr, tc.wantErr)
			}
			if diff := cmp.Diff(tc.wantEvents, gotEvents); diff != "" {
				t.Fatalf("sub.Events() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestRemoteSubscription_GenerationGuard_LegacyMessageUpdate(t *testing.T) {
	t.Setenv("A2AGODEBUG", "messageupdateevent=0")

	tid := a2a.NewTaskID()
	ownMsg := &a2a.Message{ID: "msg-own", Role: a2a.MessageRoleUser}
	snap := &a2a.Task{
		ID:         tid,
		Generation: 4,
		Status:     a2a.TaskStatus{State: a2a.TaskStateCompleted},
		History:    []*a2a.Message{ownMsg},
	}

	store := testutil.NewTestTaskStore().WithTasks(t, snap)
	queue := testutil.NewTestEventQueue()
	sub := newRemoteSubscription(queue, store, tid)
	sub.genGuard = &generationGuard{expected: 2, messageID: ownMsg.ID}

	var gotEvents []a2a.Event
	for ev, err := range sub.Events(t.Context()) {
		if err != nil {
			t.Fatalf("sub.Events() error = %v, want nil", err)
		}
		gotEvents = append(gotEvents, ev)
	}
	if diff := cmp.Diff([]a2a.Event{snap}, gotEvents); diff != "" {
		t.Fatalf("sub.Events() wrong result (-want +got) diff = %s", diff)
	}
}
