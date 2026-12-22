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
	"log/slog"
	"runtime/debug"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/eventqueue"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/eventpipe"
	"github.com/a2aproject/a2a-go/v2/log"
)

const errorRecoveryTimeout = 5 * time.Second

type executionHandler struct {
	agentEvents       eventpipe.Reader
	handledEventQueue eventqueue.Writer
	handleEventFn     func(context.Context, a2a.Event) (*ProcessorResult, error)
	handleErrorFn     func(context.Context, error) (*ProcessorResult, error)
}

func (h *executionHandler) processEvents(ctx context.Context) (a2a.SendMessageResult, error) {
	for {
		event, err := h.agentEvents.Read(ctx)
		if err != nil && ctx.Err() != nil {
			return h.handleError(ctx, fmt.Errorf("context canceled: %w", context.Cause(ctx)), true)
		}

		if err != nil {
			return h.handleError(ctx, fmt.Errorf("queue read failed: %w", err), true)
		}

		if log.Enabled(ctx, slog.LevelDebug) {
			log.Debug(ctx, "processing event", "event_type", fmt.Sprintf("%T", event))
		}

		processResult, err := h.handleEventFn(ctx, event)
		if err != nil {
			return nil, fmt.Errorf("processor error: %w", err)
		}

		if h.handledEventQueue != nil {
			msgs := processResult.BroadcastEvents
			if len(msgs) == 0 {
				toEmit := event
				if processResult.EventOverride != nil {
					if processResult.ExecutionFailureCause != nil {
						log.Debug(ctx, "event overridden by processor", "cause", processResult.ExecutionFailureCause)
					}
					toEmit = processResult.EventOverride
				}
				// An input is broadcast only through BroadcastEvents or EventOverride which recorded it.
				if _, input := toEmit.(*Input); input {
					continue
				}
				msgs = []*eventqueue.Message{{Event: toEmit, TaskVersion: processResult.TaskVersion}}
			}
			for _, msg := range msgs {
				if err := h.handledEventQueue.Write(ctx, msg); err != nil {
					if ctx.Err() != nil {
						return h.handleError(ctx, fmt.Errorf("context canceled on event broadcast: %w", context.Cause(ctx)), true)
					}
					return h.handleError(ctx, fmt.Errorf("event broadcast failed: %w", err), false)
				}
			}
		}

		if processResult.ExecutionResult != nil {
			// If ExecutionResult is not nil it will be received by blocking clients, not the failure cause.
			// The failure cause gets delivered to execution goroutine.
			return processResult.ExecutionResult, processResult.ExecutionFailureCause
		}
	}
}

func (h *executionHandler) handleError(ctx context.Context, cause error, broadcast bool) (a2a.SendMessageResult, error) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), errorRecoveryTimeout)
	defer cancel()
	res, err := h.handleErrorFn(rctx, cause)
	if err != nil || res == nil {
		return nil, err
	}
	if broadcast && res.EventOverride != nil && h.handledEventQueue != nil {
		msg := &eventqueue.Message{Event: res.EventOverride, TaskVersion: res.TaskVersion}
		if writeErr := h.handledEventQueue.Write(rctx, msg); writeErr != nil {
			log.Warn(rctx, "failed to broadcast error recovery event", "error", writeErr)
		}
	}
	return res.ExecutionResult, nil
}

// preludeReader returns the prelude events of a [Processor] before the events of the pipe.
type preludeReader struct {
	eventpipe.Reader
	prelude []a2a.Event
}

func (r *preludeReader) Read(ctx context.Context) (a2a.Event, error) {
	if len(r.prelude) > 0 {
		event := r.prelude[0]
		r.prelude = r.prelude[1:]
		return event, nil
	}
	return r.Reader.Read(ctx)
}

type eventProducerFn func(context.Context) error
type eventConsumerFn func(context.Context) (a2a.SendMessageResult, error)

// inactivityTracker bundles the inactivity watcher's configuration with the
// activity-recording channel. Callers obtain one via [newInactivityTracker]
// (returns nil when disabled), wrap the producer's writer with
// [newActivityTrackingWriter], and pass the tracker to [runProducerConsumer]
// to start the watcher. A nil tracker disables tracking end-to-end: the writer
// wrapper is a no-op and the watcher goroutine is not started.
type inactivityTracker struct {
	config        inactivityConfig
	writeRecorded chan struct{}
}

// newInactivityTracker returns a tracker for the given timeout. A non-positive
// timeout returns nil, disabling inactivity tracking.
func newInactivityTracker(timeout time.Duration) *inactivityTracker {
	if timeout <= 0 {
		return nil
	}
	signal := make(chan struct{}, 1)
	return &inactivityTracker{
		config:        inactivityConfig{timeout: timeout},
		writeRecorded: signal,
	}
}

// record signals that a producer write just succeeded. Non-blocking: the
// watcher only needs an "activity happened" hint, so a full channel is fine.
func (t *inactivityTracker) record() {
	if t == nil {
		return
	}
	select {
	case t.writeRecorded <- struct{}{}:
	default:
	}
}

// newActivityTrackingWriter wraps an [eventpipe.Writer] so each successful
// write signals the provided tracker. A nil tracker returns the writer
// unchanged so callers without an inactivity timeout configured pay no cost.
func newActivityTrackingWriter(inner eventpipe.Writer, tracker *inactivityTracker) eventpipe.Writer {
	if tracker == nil {
		return inner
	}
	return &activityTrackingWriter{inner: inner, tracker: tracker}
}

type activityTrackingWriter struct {
	inner   eventpipe.Writer
	tracker *inactivityTracker
}

func (w *activityTrackingWriter) Write(ctx context.Context, event a2a.Event) error {
	if err := w.inner.Write(ctx, event); err != nil {
		return err
	}
	w.tracker.record()
	return nil
}

// inactivityConfig configures the inactivity watcher started by
// [runProducerConsumer]. A zero or negative timeout disables the watcher.
type inactivityConfig struct {
	timeout time.Duration
}

// runProducerConsumer starts producer and consumer goroutines in an error group and waits
// for both of them to finish or one of them to fail. If both complete successfuly and consumer produces a result,
// the result is returned, otherwise an error is returned.
func runProducerConsumer(
	ctx context.Context,
	producer eventProducerFn,
	consumer eventConsumerFn,
	heartbeater workqueue.Heartbeater,
	panicHandler PanicHandlerFn,
	inactivity *inactivityTracker,
) (a2a.SendMessageResult, error) {
	group, ctx := errgroup.WithContext(ctx)

	if inactivity != nil && inactivity.config.timeout > 0 && inactivity.writeRecorded != nil {
		cfg := inactivity.config
		group.Go(func() error {
			timer := time.NewTimer(cfg.timeout)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-inactivity.writeRecorded:
					timer.Reset(cfg.timeout)
				case <-timer.C:
					return ErrAgentInactivityTimeout
				}
			}
		})
	}

	var heartbeatInterval time.Duration
	if heartbeater != nil {
		heartbeatInterval = heartbeater.HeartbeatInterval()
	}
	if heartbeatInterval > 0 {
		group.Go(func() error {
			timer := time.NewTicker(heartbeatInterval)
			for {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-timer.C:
					if err := heartbeater.Heartbeat(ctx); err != nil {
						return fmt.Errorf("heartbeat failure: %w", err)
					}
				}
			}
		})
	}

	group.Go(func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				if panicHandler != nil {
					err = panicHandler(r)
				} else {
					err = fmt.Errorf("event producer panic: %v\n%s", r, debug.Stack())
					log.Warn(ctx, "event producer panicked", "error", err)
				}
			}
		}()

		log.Debug(ctx, "event producer started")
		err = producer(ctx)
		log.Debug(ctx, "event producer stopped", "error", err)
		return
	})

	// The error is returned to cancel producer context when consumer decides to return a result and stop processing events.
	errConsumerStopped := errors.New("consumer stopped")

	var processorResult a2a.SendMessageResult
	group.Go(func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				if panicHandler != nil {
					err = panicHandler(r)
				} else {
					err = fmt.Errorf("event consumer panic: %v\n%s", r, debug.Stack())
					log.Warn(ctx, "event consumer panicked", "error", err)
				}
			}
		}()

		log.Debug(ctx, "event consumer started")
		localResult, err := consumer(ctx)
		log.Debug(ctx, "event consumer stopped", "has_result", localResult != nil, "error", err)

		processorResult = localResult
		if err == nil {
			// We do this to cancel producer context. There's no point for it to continue, as there will be no consumer to process events.
			err = errConsumerStopped
		}
		return
	})

	groupErr := group.Wait()

	// process the result first, because consumer can override an error with "failed" result
	if processorResult != nil {
		return processorResult, nil
	}

	// errConsumerStopped is just a way to cancel producer context
	if groupErr != nil && !errors.Is(groupErr, errConsumerStopped) {
		return nil, groupErr
	}

	return nil, fmt.Errorf("bug: consumer stopped, but result unset: %w", groupErr)
}
