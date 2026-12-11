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

package testutil

import (
	"context"
	"slices"
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
)

// InputQueue is an in-memory [workqueue.InputReadWriter] which can be shared by the handlers of a test cluster. While a
// payload of a task returned by Read is not settled, Read returns no payload of the task and ReadInput returns its
// input and cancel payloads.
type InputQueue struct {
	mu      sync.Mutex
	pending []*workqueue.Payload
	running map[a2a.TaskID]bool
	closed  bool
	changed chan struct{}
}

// NewInputQueue creates an [InputQueue]. Close must be called to stop the readers.
func NewInputQueue() *InputQueue {
	return &InputQueue{running: make(map[a2a.TaskID]bool), changed: make(chan struct{})}
}

// Write implements [workqueue.Writer].
func (q *InputQueue) Write(ctx context.Context, p *workqueue.Payload) (a2a.TaskID, error) {
	q.push(p)
	return p.TaskID, nil
}

// Read implements [workqueue.ReadWriter].
func (q *InputQueue) Read(ctx context.Context) (workqueue.Message, error) {
	return q.take(ctx, func(p *workqueue.Payload) bool { return !q.running[p.TaskID] }, true)
}

// ReadInput implements [workqueue.InputReadWriter].
func (q *InputQueue) ReadInput(ctx context.Context, tid a2a.TaskID) (workqueue.Message, error) {
	return q.take(ctx, func(p *workqueue.Payload) bool {
		return p.TaskID == tid && q.running[tid] && p.Type != workqueue.PayloadTypeExecute
	}, false)
}

// WriteOnly returns a view of the queue whose Read returns only after the queue is closed, for a handler which must
// not run executions.
func (q *InputQueue) WriteOnly() workqueue.InputReadWriter {
	return writeOnlyInputQueue{q}
}

// Close makes the readers return [workqueue.ErrQueueClosed].
func (q *InputQueue) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.signalLocked()
}

func (q *InputQueue) push(p *workqueue.Payload) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending = append(q.pending, p)
	q.signalLocked()
}

func (q *InputQueue) signalLocked() {
	close(q.changed)
	q.changed = make(chan struct{})
}

func (q *InputQueue) take(ctx context.Context, match func(*workqueue.Payload) bool, run bool) (workqueue.Message, error) {
	for {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return nil, workqueue.ErrQueueClosed
		}
		if i := slices.IndexFunc(q.pending, match); i >= 0 {
			p := q.pending[i]
			q.pending = slices.Delete(q.pending, i, i+1)
			if run {
				q.running[p.TaskID] = true
			}
			q.mu.Unlock()
			return &inputQueueMessage{q: q, payload: p, run: run}, nil
		}
		changed := q.changed
		q.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

type inputQueueMessage struct {
	q       *InputQueue
	payload *workqueue.Payload
	run     bool
}

func (m *inputQueueMessage) Payload() *workqueue.Payload {
	return m.payload
}

func (m *inputQueueMessage) Complete(context.Context) error {
	m.settle(false)
	return nil
}

func (m *inputQueueMessage) Return(context.Context, error) error {
	m.settle(true)
	return nil
}

func (m *inputQueueMessage) settle(requeue bool) {
	m.q.mu.Lock()
	defer m.q.mu.Unlock()
	if m.run {
		delete(m.q.running, m.payload.TaskID)
	}
	if requeue {
		m.q.pending = append(m.q.pending, m.payload)
	}
	m.q.signalLocked()
}

type writeOnlyInputQueue struct {
	*InputQueue
}

func (q writeOnlyInputQueue) Read(ctx context.Context) (workqueue.Message, error) {
	return q.take(ctx, func(*workqueue.Payload) bool { return false }, false)
}
