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
	"iter"
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// ErrInputArrived is the cause of a context returned by [Inbox.CancelOnInput] canceled by an input.
var ErrInputArrived = errors.New("client input arrived")

// Input is a client request offered to a running execution. It is written to the event pipe of the execution, so
// that the processor, the only writer of the task, records it.
type Input struct {
	a2a.Event
	// Ctx is the detached context of the request.
	Ctx     context.Context
	Request *a2a.SendMessageRequest
	// Generation is the task generation after the input was recorded, or 0 if it was recorded before.
	Generation a2a.TaskGeneration
	// ArtifactUpdates holds the server-stamped artifact updates recorded for the input.
	ArtifactUpdates []*a2a.TaskArtifactUpdateEvent

	err  error
	done chan struct{}
}

// TaskInfo implements [a2a.TaskInfoProvider] safely even when the input has no message.
func (in *Input) TaskInfo() a2a.TaskInfo {
	return a2a.TaskInfo{
		TaskID:    RequestTaskID(in.Request),
		ContextID: RequestContextID(in.Request),
	}
}

type recordedInputKey struct{}

type recordedInputValue struct {
	tid       a2a.TaskID
	req       *a2a.SendMessageRequest
	artifacts []*a2a.TaskArtifactUpdateEvent
}

// WithRecordedInput marks ctx as carrying an unread live input for (tid, req) whose message and artifact updates
// were already persisted to the task store and broadcast.
func WithRecordedInput(ctx context.Context, tid a2a.TaskID, req *a2a.SendMessageRequest, artifacts []*a2a.TaskArtifactUpdateEvent) context.Context {
	return context.WithValue(ctx, recordedInputKey{}, recordedInputValue{tid: tid, req: req, artifacts: artifacts})
}

// RecordedInputFrom reports whether ctx carries an unread live input matching (tid, req) that was already recorded,
// returning its server-stamped artifact updates.
func RecordedInputFrom(ctx context.Context, tid a2a.TaskID, req *a2a.SendMessageRequest) ([]*a2a.TaskArtifactUpdateEvent, bool) {
	v, ok := ctx.Value(recordedInputKey{}).(recordedInputValue)
	if !ok || v.tid != tid || v.req != req {
		return nil, false
	}
	return v.artifacts, true
}

// Accept reports to the sender that the input was accepted.
func (in *Input) Accept() {
	close(in.done)
}

// Reject reports to the sender that the input was not recorded.
func (in *Input) Reject(err error) {
	in.err = err
	close(in.done)
}

// Inbox is a queue of client inputs read by an agent.
type Inbox[T any] struct {
	mu      sync.Mutex
	items   []T
	closed  bool
	changed chan struct{} // closed and replaced when an item is queued or the inbox is closed
	cancels map[int]context.CancelCauseFunc
	nextID  int
}

// NewInbox creates an inbox with the provided items queued.
func NewInbox[T any](items ...T) *Inbox[T] {
	return &Inbox[T]{items: items, changed: make(chan struct{}), cancels: make(map[int]context.CancelCauseFunc)}
}

// Write queues an item.
func (b *Inbox[T]) Write(item T) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.items = append(b.items, item)
	for _, cancel := range b.cancels {
		cancel(ErrInputArrived)
	}
	clear(b.cancels)
	b.signalLocked()
}

func (b *Inbox[T]) signalLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

// Pending removes and returns the queued items without waiting.
func (b *Inbox[T]) Pending() []T {
	b.mu.Lock()
	defer b.mu.Unlock()
	items := b.items
	b.items = nil
	return items
}

// All removes and yields items as they are queued. It ends when no item is queued and ctx is done or the inbox is
// closed.
func (b *Inbox[T]) All(ctx context.Context) iter.Seq[T] {
	return func(yield func(T) bool) {
		for {
			b.mu.Lock()
			if len(b.items) > 0 {
				item := b.items[0]
				b.items = b.items[1:]
				b.mu.Unlock()
				if !yield(item) {
					return
				}
				continue
			}
			closed, changed := b.closed, b.changed
			b.mu.Unlock()
			if closed {
				return
			}
			select {
			case <-changed:
			case <-ctx.Done():
				return
			}
		}
	}
}

// CancelOnInput returns a context canceled with the [ErrInputArrived] cause once an item is queued, or right away if
// one is queued already. The item stays queued.
func (b *Inbox[T]) CancelOnInput(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.items) > 0 {
		cancel(ErrInputArrived)
	}
	if len(b.items) > 0 || b.closed {
		return ctx, func() { cancel(nil) }
	}
	id := b.nextID
	b.nextID++
	b.cancels[id] = cancel
	return ctx, func() {
		b.mu.Lock()
		delete(b.cancels, id)
		b.mu.Unlock()
		cancel(nil)
	}
}

// Close makes All end once the queued items are read. The SDK closes the inbox of an execution when it ends.
func (b *Inbox[T]) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.closed = true
		b.signalLocked()
	}
}
