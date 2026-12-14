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

package a2asrv

import (
	"context"
	"errors"
	"fmt"
	"iter"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/taskexec"
)

var errLiveInputUnavailable = a2a.NewError(a2a.ErrUnavailable, "the agent is not accepting input at the moment")

// liveRejection is passed to the handler in place of an uplink request rejected by a [CallInterceptor].
type liveRejection struct {
	event *a2a.StreamError
}

func (r *liveRejection) Error() string {
	return r.event.Message
}

type uplinkItem struct {
	req *a2a.StreamRequest
	err error
}

type downlinkItem struct {
	event   a2a.Event
	err     error
	opening bool // the event belongs to the execution started by the opening request
}

// liveSession binds a live stream to a task. The first request opens the stream, later requests start new
// executions of the task. Task events are delivered across executions until the task reaches a terminal state.
type liveSession struct {
	h          *defaultRequestHandler
	yield      func(a2a.Event, error) bool
	taskID     a2a.TaskID
	tenant     string
	state      a2a.TaskState
	busy       bool // a request was accepted and the agent has not reported a status since
	config     *a2a.SendMessageConfig
	rejections chan *a2a.StreamError
	// starts receives the result of starting the execution of a later request: nil or its rejection. The uplink is
	// not read while starting, and busy is restored to wasBusy if the request is rejected.
	starts   chan *a2a.StreamError
	starting bool
	wasBusy  bool
	// watching is closed once the task watch is registered, so that executions started after it are delivered in full.
	watching chan struct{}
}

// readUplink reads the uplink in a separate goroutine, so that requests are handled while events are delivered.
func readUplink(ctx context.Context, uplink iter.Seq2[*a2a.StreamRequest, error]) <-chan uplinkItem {
	requests := make(chan uplinkItem)
	go func() {
		defer close(requests)
		for req, err := range uplink {
			select {
			case requests <- uplinkItem{req: req, err: err}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return requests
}

func (s *liveSession) run(ctx context.Context, cancel context.CancelFunc, requests <-chan uplinkItem) {
	first, ok := <-requests
	if !ok {
		return
	}
	if first.err != nil {
		s.yield(nil, first.err)
		return
	}
	events, err := s.open(ctx, first.req)
	if err != nil {
		s.yield(nil, err)
		return
	}
	defer func() {
		// The pump must not create queue readers after the stream ends.
		cancel()
		for range events {
		}
	}()
	var uplink <-chan uplinkItem // later requests are handled after the opening event binds the stream
	var watching <-chan struct{} // set while a request waits for the opening execution to end
	var pending uplinkItem
	opened := false
	for {
		in := uplink
		if s.starting {
			in = nil
		}
		select {
		case item, ok := <-events:
			if !ok {
				return
			}
			if item.err != nil {
				s.yield(nil, item.err)
				return
			}
			if !s.emit(item) {
				return
			}
			if !opened {
				opened, uplink = true, requests
			}
		case rejection := <-s.rejections:
			s.busy = false
			if !s.yield(rejection, nil) {
				return
			}
		case rejection := <-s.starts:
			s.starting = false
			if rejection == nil {
				continue
			}
			s.busy = s.busy && s.wasBusy
			if !s.yield(rejection, nil) {
				return
			}
		case item, ok := <-in:
			if !ok { // a closed uplink ends only the input, events are delivered until the task ends
				uplink = nil
				continue
			}
			// A request sent in response to an interrupted state waits for the opening execution to end.
			if !s.isWatching() && s.idle() && item.err == nil {
				pending, uplink, watching = item, nil, s.watching
				continue
			}
			if !s.handle(ctx, item) {
				return
			}
		case <-watching:
			watching, uplink = nil, requests
			if !s.handle(ctx, pending) {
				return
			}
		}
	}
}

func (s *liveSession) open(ctx context.Context, req *a2a.StreamRequest) (<-chan downlinkItem, error) {
	if err := validateStreamRequest(req); err != nil {
		return nil, err
	}
	s.tenant = req.Tenant
	if req.Subscribe != nil {
		if req.Subscribe.ID == "" {
			return nil, fmt.Errorf("missing TaskID: %w", a2a.ErrInvalidParams)
		}
		s.taskID = req.Subscribe.ID
		return s.pump(ctx, nil, nil), nil
	}
	execution, err := s.h.handleSendMessage(ctx, req.Request)
	if err != nil {
		return nil, err
	}
	taskexec.SkipActiveSnapshot(execution) // the snapshot can include the request, and is ignored anyway
	s.taskID, s.busy, s.config = execution.TaskID(), true, req.Request.Config
	return s.pump(ctx, execution, req.Request), nil
}

// pump delivers the events of the opening execution, if any, and then the events of the task across executions.
func (s *liveSession) pump(ctx context.Context, execution taskexec.Subscription, req *a2a.SendMessageRequest) <-chan downlinkItem {
	events := make(chan downlinkItem)
	go func() {
		defer close(events)
		opening := execution != nil
		send := func(event a2a.Event, err error) bool {
			select {
			case events <- downlinkItem{event: event, err: err, opening: opening}:
				return err == nil
			case <-ctx.Done():
				return false
			}
		}
		last := a2a.TaskGeneration(-1) // a subscription opens with a snapshot, even of a task without a generation
		if execution != nil {
			var ok bool
			if last, ok = s.sendExecution(ctx, execution, req, send); !ok {
				return
			}
			opening = false
		}
		events := s.h.execManager.Watch(ctx, s.taskID, last)
		close(s.watching)
		for event, err := range events {
			if !send(event, err) {
				return
			}
		}
	}()
	return events
}

// sendExecution sends the events of the execution started by the opening request. A new task opens the stream with
// the agent's first event. An existing task opens it with a snapshot loaded after the first event of the execution,
// so that the snapshot includes the request. It returns the generation of the last sent event.
func (s *liveSession) sendExecution(ctx context.Context, execution taskexec.Subscription, req *a2a.SendMessageRequest, send func(a2a.Event, error) bool) (a2a.TaskGeneration, bool) {
	var last a2a.TaskGeneration
	sendSnapshot := func() bool {
		stored, err := s.h.taskStore.Get(ctx, s.taskID)
		if err != nil {
			return send(nil, fmt.Errorf("task snapshot loading failed: %w", err))
		}
		last = stored.Task.Generation
		return send(stored.Task, nil) && !stored.Task.Status.State.Terminal()
	}
	opened := req.Message.TaskID == ""
	for event, err := range execution.Events(ctx) {
		if err != nil {
			send(nil, err)
			return 0, false
		}
		if !opened {
			// A snapshot emitted before the first event is the task state from before the request.
			if _, ok := event.(*a2a.Task); ok {
				continue
			}
			opened = true
			if !sendSnapshot() {
				return 0, false
			}
		}
		if gen := eventGeneration(event); last == 0 || gen > last {
			if !send(event, nil) || a2aevent.IsTerminal(event) {
				return 0, false
			}
			last = gen
		}
		// A cluster mode subscription does not end when the execution ends, so the watch takes over on an
		// interrupted state.
		if s.h.workQueue != nil && interrupted(event) {
			return last, true
		}
	}
	if !opened && !sendSnapshot() {
		return 0, false
	}
	return last, true
}

func interrupted(event a2a.Event) bool {
	var state a2a.TaskState
	switch v := event.(type) {
	case *a2a.TaskStatusUpdateEvent:
		state = v.Status.State
	case *a2a.Task:
		state = v.Status.State
	}
	return state == a2a.TaskStateInputRequired || state == a2a.TaskStateAuthRequired
}

// emit tracks the task state and yields the event. The configuration of the opening request applies to the task
// events of its execution.
func (s *liveSession) emit(item downlinkItem) bool {
	event := item.event
	switch v := event.(type) {
	case *a2a.Task:
		// The agent's status can be stored before a snapshot is loaded, and the status event is then skipped.
		if n := len(v.Timeline); n > 0 && v.Timeline[n-1].Status != nil {
			s.busy = false
		}
		s.state = v.Status.State
		if item.opening && s.config != nil {
			event = applyTaskView(trimTaskHistory(v, s.config.HistoryLength), s.config.TaskView)
		}
	case *a2a.TaskStatusUpdateEvent:
		s.state, s.busy = v.Status.State, false
	}
	return s.yield(event, nil)
}

func (s *liveSession) isWatching() bool {
	select {
	case <-s.watching:
		return true
	default:
		return false
	}
}

// idle reports whether the task is not expected to produce events until it receives input.
func (s *liveSession) idle() bool {
	return s.state.Terminal() || !s.busy && (s.state == a2a.TaskStateInputRequired || s.state == a2a.TaskStateAuthRequired)
}

// handle starts an execution for a later request. Input is not accepted while an execution is running.
func (s *liveSession) handle(ctx context.Context, item uplinkItem) bool {
	var rejection *liveRejection
	if errors.As(item.err, &rejection) {
		event := *rejection.event
		event.TaskID = s.taskID
		return s.yield(&event, nil)
	}
	if item.err != nil {
		s.yield(nil, item.err)
		return false
	}
	req := item.req
	if err := validateStreamRequest(req); err != nil {
		return s.yield(s.reject(req, err), nil)
	}
	if req.Subscribe != nil {
		return s.yield(s.reject(req, fmt.Errorf("subscribe is only valid as the first request: %w", a2a.ErrInvalidParams)), nil)
	}
	if req.Tenant != "" && req.Tenant != s.tenant {
		return s.yield(s.reject(req, fmt.Errorf("the stream is bound to tenant %q: %w", s.tenant, a2a.ErrInvalidParams)), nil)
	}
	sendReq := req.Request
	if msg := sendReq.Message; msg != nil && msg.TaskID != s.taskID {
		if msg.TaskID != "" {
			return s.yield(s.reject(req, fmt.Errorf("the stream is bound to task %q: %w", s.taskID, a2a.ErrInvalidParams)), nil)
		}
		withTask := *msg
		withTask.TaskID = s.taskID
		copied := *sendReq
		copied.Message = &withTask
		sendReq = &copied
	}
	if !s.isWatching() { // the execution started by the opening request is running
		return s.yield(s.reject(req, errLiveInputUnavailable), nil)
	}
	s.wasBusy, s.busy, s.starting = s.busy, true, true
	go s.drain(ctx, sendReq, referenceID(req))
	return true
}

// drain starts the execution of a later request and consumes its events, which are delivered by the task watch.
// It runs outside the main loop, because starting an execution can wait for the running one to end, and the main
// loop delivers its events. An error before the request was applied is reported as a rejection of the request.
func (s *liveSession) drain(ctx context.Context, req *a2a.SendMessageRequest, referenceID string) {
	execution, err := s.h.handleSendMessage(ctx, req)
	if errors.Is(err, taskexec.ErrExecutionInProgress) || errors.Is(err, taskexec.ErrCancelationInProgress) || errors.Is(err, workqueue.ErrLeaseAlreadyTaken) {
		err = errLiveInputUnavailable
	}
	var started *a2a.StreamError
	if err != nil {
		started = a2a.NewStreamError(s.taskID, referenceID, err)
	}
	select {
	case s.starts <- started:
	case <-ctx.Done():
	}
	if err != nil {
		return
	}
	taskexec.SkipActiveSnapshot(execution) // the event of the request must not be skipped, the snapshot is ignored anyway
	for event, err := range execution.Events(ctx) {
		if err == nil {
			if _, snapshot := event.(*a2a.Task); !snapshot {
				return
			}
			continue
		}
		if ctx.Err() != nil {
			return
		}
		select {
		case s.rejections <- a2a.NewStreamError(s.taskID, referenceID, err):
		case <-ctx.Done():
		}
		return
	}
}

func (s *liveSession) reject(req *a2a.StreamRequest, err error) *a2a.StreamError {
	return a2a.NewStreamError(s.taskID, referenceID(req), err)
}

func validateStreamRequest(req *a2a.StreamRequest) error {
	if req == nil || (req.Request == nil) == (req.Subscribe == nil) {
		return fmt.Errorf("stream request must have exactly one of request and subscribe: %w", a2a.ErrInvalidParams)
	}
	return nil
}

func referenceID(req *a2a.StreamRequest) string {
	if req != nil && req.Request != nil && req.Request.Message != nil {
		return req.Request.Message.ID
	}
	return ""
}
