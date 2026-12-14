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

package workqueue

import (
	"context"
	"errors"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// ErrConcurrencyLimitExceeded is returned new work acceptance violates the configured concurrency limit.
var ErrConcurrencyLimitExceeded = errors.New("concurrency limit exceeded")

// PushQueueConfig configures the push [Queue] implementation.
type PushQueueConfig struct {
	// RoutedInput declares that the backend routes [PayloadTypeInput] and [PayloadTypeCancel] to the process running the task.
	RoutedInput bool
}

type pushQueue struct {
	Writer
	pushConfig       PushQueueConfig
	config           HandlerConfig
	handlerFn        HandlerFn
	inputHandlerFn   InputHandlerFn
	concurrencyQuota *semaphore
}

var _ LiveInputQueue = (*pushQueue)(nil)

// NewPushQueue creates a [Queue] implementation through which SDK submits work to the queue backend.
// The returned [HandlerFn] is expected to be invoked in a separate goroutine by the caller when
// work is assigned to the node.
func NewPushQueue(writer Writer) (Queue, HandlerFn) {
	return NewPushQueueWithConfig(writer, nil)
}

// NewPushQueueWithConfig creates a push [Queue] with the provided configuration.
func NewPushQueueWithConfig(writer Writer, cfg *PushQueueConfig) (Queue, HandlerFn) {
	if cfg == nil {
		cfg = &PushQueueConfig{}
	}
	queue := &pushQueue{Writer: writer, pushConfig: *cfg}
	handler := HandlerFn(func(ctx context.Context, p *Payload) (a2a.SendMessageResult, error) {
		if p != nil && (p.Type == PayloadTypeInput || p.Type == PayloadTypeCancel) && queue.inputHandlerFn != nil {
			if handled, err := queue.inputHandlerFn(ctx, p); handled {
				return nil, err
			}
		}
		if !queue.concurrencyQuota.tryAcquire() {
			return nil, ErrConcurrencyLimitExceeded
		}
		defer queue.concurrencyQuota.release()
		return queue.handlerFn(ctx, p)
	})
	return queue, handler
}

// RegisterInputHandler implements [LiveInputQueue].
func (q *pushQueue) RegisterInputHandler(fn InputHandlerFn) bool {
	if !q.pushConfig.RoutedInput {
		return false
	}
	q.inputHandlerFn = fn
	return true
}

// RegisterHandler implements [Queue].
func (q *pushQueue) RegisterHandler(cfg HandlerConfig, handlerFn HandlerFn) {
	q.config = cfg
	q.concurrencyQuota = newSemaphore(cfg.Limiter.MaxExecutions)
	q.handlerFn = handlerFn
}
