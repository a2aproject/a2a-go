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
		lastSeen          *a2a.TaskGeneration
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
			name: "input-required task event does not end subscription",
			events: []a2a.Event{
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			wantEvents: []a2a.Event{
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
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
			events: []a2a.Event{
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
			},
			eventVersions: []taskstore.TaskVersion{taskstore.TaskVersion(3), taskstore.TaskVersion(4)},
			wantEvents: []a2a.Event{
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
			},
		},
		{
			name:       "cancel subscription emits terminal snapshot",
			snapshot:   &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}},
			cancel:     true,
			events:     []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateFailed}}}, // not received
			wantEvents: []a2a.Event{&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCanceled}}},
		},
		{
			name:            "snapshot at last seen generation is skipped",
			snapshot:        &a2a.Task{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
			snapshotVersion: taskstore.TaskVersion(2),
			lastSeen:        new(a2a.TaskGeneration(2)),
			events: []a2a.Event{
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
			eventVersions: []taskstore.TaskVersion{taskstore.TaskVersion(2), taskstore.TaskVersion(3)},
			wantEvents:    []a2a.Event{&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}},
		},
		{
			name:     "snapshot without generation is emitted",
			snapshot: &a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
			lastSeen: new(a2a.TaskGeneration(0)),
			events:   []a2a.Event{&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}},
			wantEvents: []a2a.Event{
				&a2a.Task{ID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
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
			sub.lastSeenGen = tc.lastSeen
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

	taskAt := func(gen a2a.TaskGeneration, state a2a.TaskState, timeline ...*a2a.TimelineEntry) *a2a.Task {
		return &a2a.Task{ID: tid, Generation: gen, Status: a2a.TaskStatus{State: state}, Timeline: timeline}
	}
	statusEv := func(gen a2a.TaskGeneration, state a2a.TaskState) a2a.Event {
		return &a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: gen, Status: a2a.TaskStatus{State: state}}
	}
	msgEv := func(gen a2a.TaskGeneration, msg *a2a.Message) a2a.Event {
		return &a2a.TaskMessageUpdateEvent{TaskID: tid, Generation: gen, Message: msg}
	}

	initSnap := taskAt(2, a2a.TaskStateInputRequired)
	ownTargetSnap := taskAt(3, a2a.TaskStateWorking, &a2a.TimelineEntry{Message: ownMsg, Generation: 3})
	ownDoneSnap := taskAt(4, a2a.TaskStateCompleted, &a2a.TimelineEntry{Message: ownMsg, Generation: 3})
	otherDoneSnap := taskAt(4, a2a.TaskStateCompleted, &a2a.TimelineEntry{Message: otherMsg, Generation: 3})
	doneEv := statusEv(4, a2a.TaskStateCompleted)

	tests := []struct {
		name      string
		snapshots []*a2a.Task
		events    []a2a.Event
		wantErr   error
	}{
		{
			name:      "snapshot at target with own message continues",
			snapshots: []*a2a.Task{ownTargetSnap},
			events:    []a2a.Event{doneEv},
		},
		{
			name:      "snapshot past target with own message and terminal state",
			snapshots: []*a2a.Task{ownDoneSnap},
		},
		{
			name:      "snapshot at target with other message mismatches",
			snapshots: []*a2a.Task{taskAt(3, a2a.TaskStateWorking, &a2a.TimelineEntry{Message: otherMsg, Generation: 3})},
			wantErr:   a2a.ErrTaskGenerationMismatch,
		},
		{
			name:      "queue event at target with own message accepted",
			snapshots: []*a2a.Task{initSnap},
			events:    []a2a.Event{msgEv(3, ownMsg), doneEv},
		},
		{
			name:      "queue event at target with other message mismatches",
			snapshots: []*a2a.Task{initSnap},
			events:    []a2a.Event{msgEv(3, otherMsg)},
			wantErr:   a2a.ErrTaskGenerationMismatch,
		},
		{
			name:      "queue event at target with status update mismatches",
			snapshots: []*a2a.Task{initSnap},
			events:    []a2a.Event{statusEv(3, a2a.TaskStateCanceled)},
			wantErr:   a2a.ErrTaskGenerationMismatch,
		},
		{
			name:      "queue event past target checks store and accepts own message",
			snapshots: []*a2a.Task{initSnap, ownDoneSnap},
			events:    []a2a.Event{doneEv},
		},
		{
			name:      "queue event past target checks store and rejects other message",
			snapshots: []*a2a.Task{initSnap, otherDoneSnap},
			events:    []a2a.Event{doneEv},
			wantErr:   a2a.ErrTaskGenerationMismatch,
		},
		{
			name:      "queue event past target with stale store read mismatches",
			snapshots: []*a2a.Task{initSnap, initSnap},
			events:    []a2a.Event{doneEv},
			wantErr:   a2a.ErrTaskGenerationMismatch,
		},
		{
			name:      "terminal snapshot below target fails without hanging",
			snapshots: []*a2a.Task{taskAt(2, a2a.TaskStateCompleted)},
			wantErr:   a2a.ErrUnsupportedOperation,
		},
		{
			name:      "zero-generation events release guard and stream normally",
			snapshots: []*a2a.Task{initSnap, taskAt(2, a2a.TaskStateWorking)},
			events:    []a2a.Event{statusEv(0, a2a.TaskStateWorking), statusEv(0, a2a.TaskStateCompleted)},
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
			sub.genGuard = newGenerationGuard(store, tid, 2, appliedRequest{messageID: ownMsg.ID})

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
			var wantEvents []a2a.Event
			if tc.wantErr == nil {
				wantEvents = append([]a2a.Event{tc.snapshots[0]}, tc.events...)
			}
			if diff := cmp.Diff(wantEvents, gotEvents); diff != "" {
				t.Fatalf("sub.Events() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestRemoteSubscription_GenerationGuardPassedSkipsActiveSnapshot(t *testing.T) {
	t.Parallel()
	tid := a2a.NewTaskID()
	ownMsg := &a2a.Message{ID: "msg-own", Role: a2a.MessageRoleUser}
	events := []a2a.Event{
		&a2a.TaskMessageUpdateEvent{TaskID: tid, Generation: 3, Message: ownMsg},
		&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}},
		&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 5, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
	}
	snapshot := &a2a.Task{ID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateWorking}, Timeline: []*a2a.TimelineEntry{{Message: ownMsg, Generation: 3}}}
	store := testutil.NewTestTaskStore()
	store.GetFunc = func(context.Context, a2a.TaskID) (*taskstore.StoredTask, error) {
		return &taskstore.StoredTask{Task: snapshot, Version: 4}, nil
	}
	queue := testutil.NewTestEventQueue()
	read := 0
	queue.ReadFunc = func(context.Context) (*eventqueue.Message, error) {
		if read == len(events) {
			return nil, fmt.Errorf("unexpected queue read")
		}
		read++
		return &eventqueue.Message{Event: events[read-1], TaskVersion: taskstore.TaskVersion(read + 2)}, nil
	}
	sub := newRemoteFollowUpSubscription(queue, store, tid, 2)
	sub.genGuard = newGenerationGuard(store, tid, 2, appliedRequest{messageID: ownMsg.ID})
	SkipActiveSnapshot(sub)

	var got []a2a.Event
	for ev, err := range sub.Events(t.Context()) {
		if err != nil {
			t.Fatalf("sub.Events() error = %v, want nil", err)
		}
		got = append(got, ev)
	}
	if diff := cmp.Diff(events, got); diff != "" {
		t.Fatalf("sub.Events() wrong result (-want +got) diff = %s", diff)
	}
}

func TestRemoteSubscription_GenerationGuard_LegacyMessageUpdate(t *testing.T) {
	t.Setenv("A2AGODEBUG", "nomessageupdateevent=1")

	tid := a2a.NewTaskID()
	ownMsg := &a2a.Message{ID: "msg-own", Role: a2a.MessageRoleUser}
	snap := &a2a.Task{ID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}, History: []*a2a.Message{ownMsg}}

	store := testutil.NewTestTaskStore().WithTasks(t, snap)
	sub := newRemoteSubscription(testutil.NewTestEventQueue(), store, tid)
	sub.genGuard = newGenerationGuard(store, tid, 2, appliedRequest{messageID: ownMsg.ID})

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

func TestRemoteSubscription_GenerationGuard_ArtifactOnly(t *testing.T) {
	t.Parallel()

	tid := a2a.NewTaskID()
	req := &a2a.SendMessageRequest{
		ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
			{TaskID: tid, Artifact: &a2a.Artifact{ID: "art-own", Parts: a2a.ContentParts{a2a.NewTextPart("x")}}},
		},
	}

	tests := []struct {
		name    string
		events  []a2a.Event
		wantErr error
	}{
		{
			name: "matching artifact at target generation passes",
			events: []a2a.Event{
				&a2a.TaskArtifactUpdateEvent{TaskID: tid, Generation: 3, Artifact: &a2a.Artifact{ID: "art-own", Parts: a2a.ContentParts{a2a.NewTextPart("x")}, Role: a2a.RoleUser}},
				&a2a.TaskStatusUpdateEvent{TaskID: tid, Generation: 4, Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}},
			},
		},
		{
			name: "same artifact ID with different content mismatches",
			events: []a2a.Event{
				&a2a.TaskArtifactUpdateEvent{TaskID: tid, Generation: 3, Artifact: &a2a.Artifact{ID: "art-own", Parts: a2a.ContentParts{a2a.NewTextPart("other")}, Role: a2a.RoleUser}},
			},
			wantErr: a2a.ErrTaskGenerationMismatch,
		},
		{
			name: "other artifact at target generation mismatches",
			events: []a2a.Event{
				&a2a.TaskArtifactUpdateEvent{TaskID: tid, Generation: 3, Artifact: &a2a.Artifact{ID: "art-other", Parts: a2a.ContentParts{a2a.NewTextPart("x")}, Role: a2a.RoleUser}},
			},
			wantErr: a2a.ErrTaskGenerationMismatch,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			snap := &a2a.Task{ID: tid, Generation: 2, Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}
			store := testutil.NewTestTaskStore().WithTasks(t, snap)
			queue := testutil.NewTestEventQueue()
			events := tc.events
			queue.ReadFunc = func(context.Context) (*eventqueue.Message, error) {
				if len(events) == 0 {
					return nil, fmt.Errorf("unexpected queue read")
				}
				ev := events[0]
				events = events[1:]
				return &eventqueue.Message{Event: ev, TaskVersion: taskstore.TaskVersion(10 - len(events))}, nil
			}
			sub := newRemoteFollowUpSubscription(queue, store, tid, 1)
			sub.genGuard = newGenerationGuard(store, tid, 2, newAppliedRequest(req))
			SkipActiveSnapshot(sub)

			var got []a2a.Event
			var gotErr error
			for ev, err := range sub.Events(t.Context()) {
				if err != nil {
					gotErr = err
					break
				}
				got = append(got, ev)
			}
			if !errors.Is(gotErr, tc.wantErr) {
				t.Fatalf("sub.Events() error = %v, want %v", gotErr, tc.wantErr)
			}
			if tc.wantErr == nil {
				if diff := cmp.Diff(tc.events, got); diff != "" {
					t.Fatalf("sub.Events() wrong result (-want +got) diff = %s", diff)
				}
			}
		})
	}
}

func TestRemoteSubscription_GenerationGuard_ArtifactSnapshotMismatch(t *testing.T) {
	t.Parallel()

	tid := a2a.NewTaskID()
	req := &a2a.SendMessageRequest{
		ArtifactUpdates: []*a2a.TaskArtifactUpdateEvent{
			{TaskID: tid, Artifact: &a2a.Artifact{ID: "doc", Parts: a2a.ContentParts{a2a.NewTextPart("A")}}},
		},
	}
	snap := &a2a.Task{
		ID:         tid,
		Generation: 4,
		Status:     a2a.TaskStatus{State: a2a.TaskStateCompleted},
		Artifacts: []*a2a.Artifact{
			{ID: "doc", Parts: a2a.ContentParts{a2a.NewTextPart("B1"), a2a.NewTextPart("B2")}, StartGeneration: 3, EndGeneration: 4, Role: a2a.RoleUser},
		},
	}
	store := testutil.NewTestTaskStore().WithTasks(t, snap)
	sub := newRemoteSubscription(testutil.NewTestEventQueue(), store, tid)
	sub.genGuard = newGenerationGuard(store, tid, 2, newAppliedRequest(req))

	var gotErr error
	for _, err := range sub.Events(t.Context()) {
		if err != nil {
			gotErr = err
			break
		}
	}
	if !errors.Is(gotErr, a2a.ErrTaskGenerationMismatch) {
		t.Fatalf("sub.Events() error = %v, want %v", gotErr, a2a.ErrTaskGenerationMismatch)
	}
}
