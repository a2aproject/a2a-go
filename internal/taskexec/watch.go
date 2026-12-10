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
	"context"
	"errors"
	"fmt"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
)

// taskWatcher yields the events of a task with a generation after last.
type taskWatcher struct {
	store taskstore.Store
	tid   a2a.TaskID
	last  a2a.TaskGeneration
	yield func(a2a.Event, error) bool
	// first is the snapshot loaded when the watch was registered, so that it doesn't include the events of
	// executions started after the watch. They are delivered as events.
	first    *taskstore.StoredTask
	firstErr error
}

// newTaskWatcher loads the first snapshot. The reader or the signal used to learn about new events must be created
// before.
func newTaskWatcher(ctx context.Context, store taskstore.Store, tid a2a.TaskID, after a2a.TaskGeneration) *taskWatcher {
	w := &taskWatcher{store: store, tid: tid, last: after}
	w.first, w.firstErr = store.Get(ctx, tid)
	return w
}

// yieldSnapshot yields the stored task if it is newer than the last yielded event. The reader or the signal used
// to learn about new events must be created before, so that no event is lost between the snapshot and them.
// The snapshot is not yielded if an item is waiting in next, because the reader of an execution started after the
// last reader closed delivers all its events. It returns false if the watch must stop.
func (w *taskWatcher) yieldSnapshot(ctx context.Context, next <-chan watchItem) bool {
	stored, err := w.first, w.firstErr
	if stored == nil && err == nil {
		stored, err = w.store.Get(ctx, w.tid)
	}
	w.first = nil
	if err != nil {
		w.yield(nil, fmt.Errorf("task snapshot loading failed: %w", err))
		return false
	}
	if len(next) > 0 {
		return true
	}
	task := stored.Task
	if task.Generation > w.last {
		if !w.yield(task, nil) {
			return false
		}
		w.last = task.Generation
	}
	return !task.Status.State.Terminal()
}

// yieldQueue yields the events read from the queue. If the queue was created after events could be written to it,
// the stored task snapshot is yielded first. It returns false if the watch must stop and true if the queue was closed
// or timed out, because a task can wait for input longer than the inactivity timeout.
func (w *taskWatcher) yieldQueue(ctx context.Context, queue eventqueue.Reader, snapshot bool) bool {
	if snapshot && !w.yieldSnapshot(ctx, nil) {
		return false
	}
	for {
		msg, err := queue.Read(ctx)
		if errors.Is(err, eventqueue.ErrQueueClosed) || errors.Is(err, eventqueue.ErrInactivityTimeout) {
			return true
		}
		if err != nil {
			if ctx.Err() == nil {
				w.yield(nil, fmt.Errorf("queue read failed: %w", err))
			}
			return false
		}
		gen := eventGeneration(msg.Event)
		if gen <= w.last {
			continue
		}
		if !w.yield(msg.Event, nil) || a2aevent.IsTerminal(msg.Event) {
			return false
		}
		w.last = gen
	}
}
