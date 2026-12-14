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
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/taskexec"
)

var errLiveInputUnavailable = a2a.NewError(a2a.ErrUnavailable, "the agent is not accepting input at the moment")

// liveRejection is passed to the handler in place of an input request rejected by a [CallInterceptor].
type liveRejection struct {
	event *a2a.StreamError
}

func (r *liveRejection) Error() string {
	return r.event.Message
}

type inputItem struct {
	req *a2a.StreamRequest
	err error
}

type outputItem struct {
	event a2a.Event
	err   error
}

// liveSession binds a live stream to a task. The first request opens a task-lived session,
// and subsequent requests are submitted to that task while events flow until a terminal state.
type liveSession struct {
	h          *defaultRequestHandler
	yield      func(a2a.Event, error) bool
	session    taskexec.LiveSession
	taskID     a2a.TaskID
	tenant     string
	openConfig *a2a.SendMessageConfig
	submitDone chan *a2a.StreamError
	submitting bool
	wg         sync.WaitGroup
}

func (s *liveSession) run(ctx context.Context, input iter.Seq2[*a2a.StreamRequest, error]) {
	nextReq, stopReq := iter.Pull2(input)
	firstReq, firstErr, ok := nextReq()
	if !ok {
		stopReq()
		return
	}
	if firstErr != nil {
		stopReq()
		s.yield(nil, firstErr)
		return
	}
	if err := s.open(ctx, firstReq); err != nil {
		stopReq()
		s.yield(nil, err)
		return
	}

	sessionCtx, cancel := context.WithCancel(ctx)
	events := s.pumpEvents(sessionCtx)
	requests, inputDone := readRemainingInput(sessionCtx, nextReq, stopReq)
	inputClosed := false
	defer func() {
		cancel()
		s.wg.Wait()
		if inputClosed {
			<-inputDone
		}
	}()

	opened := false
	var activeInput <-chan inputItem
	if firstReq.Subscribe != nil && firstReq.Subscribe.LastSeenGeneration != nil {
		activeInput = requests
	}

	for {
		in := activeInput
		if s.submitting {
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
			event := item.event
			if !opened {
				opened = true
				activeInput = requests
				if task, ok := event.(*a2a.Task); ok && s.openConfig != nil {
					event = applyTaskView(trimTaskHistory(task, s.openConfig.HistoryLength), s.openConfig.TaskView)
				}
			}
			if !s.yield(event, nil) {
				return
			}
		case rejection := <-s.submitDone:
			s.submitting = false
			if rejection != nil && !s.yield(rejection, nil) {
				return
			}
		case item, ok := <-in:
			if !ok { // half-close ends only input; events continue until the task reaches a terminal state
				inputClosed = true
				requests, activeInput = nil, nil
				continue
			}
			if !s.handle(sessionCtx, item) {
				return
			}
		}
	}
}

func (s *liveSession) open(ctx context.Context, req *a2a.StreamRequest) error {
	if err := validateStreamRequest(req); err != nil {
		return err
	}
	if req.Subscribe != nil {
		if req.Subscribe.ID == "" {
			return fmt.Errorf("missing TaskID: %w", a2a.ErrInvalidParams)
		}
	} else {
		if err := validateSendMessageRequest(req.Request); err != nil {
			return err
		}
		s.openConfig = req.Request.Config
	}
	session, err := s.h.execManager.OpenLive(ctx, req)
	if err != nil {
		return err
	}
	s.session = session
	s.taskID = session.TaskID()
	s.tenant = req.Tenant
	return nil
}

func (s *liveSession) pumpEvents(ctx context.Context) <-chan outputItem {
	events := make(chan outputItem)
	s.wg.Go(func() {
		defer close(events)
		for event, err := range s.session.Events(ctx) {
			select {
			case events <- outputItem{event: event, err: err}:
				if err != nil {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	})
	return events
}

func readRemainingInput(ctx context.Context, next func() (*a2a.StreamRequest, error, bool), stop func()) (<-chan inputItem, <-chan struct{}) {
	requests := make(chan inputItem)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(requests)
		defer stop()
		for {
			if ctx.Err() != nil {
				return
			}
			req, err, ok := next()
			if !ok {
				return
			}
			select {
			case requests <- inputItem{req: req, err: err}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return requests, done
}

func (s *liveSession) handle(ctx context.Context, item inputItem) bool {
	if rejection, ok := errors.AsType[*liveRejection](item.err); ok {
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
	if err := validateSendMessageRequest(sendReq); err != nil {
		return s.yield(s.reject(req, err), nil)
	}
	if sendReq.Message.TaskID != s.taskID {
		if sendReq.Message.TaskID != "" {
			return s.yield(s.reject(req, fmt.Errorf("the stream is bound to task %q: %w", s.taskID, a2a.ErrInvalidParams)), nil)
		}
		withTask := *sendReq.Message
		withTask.TaskID = s.taskID
		copied := *sendReq
		copied.Message = &withTask
		sendReq = &copied
	}

	s.submitting = true
	refID := referenceID(req)
	s.wg.Go(func() {
		var rejection *a2a.StreamError
		if err := s.session.Submit(ctx, sendReq); err != nil {
			if ctx.Err() != nil {
				return
			}
			rejection = a2a.NewStreamError(s.taskID, refID, mapLiveSubmitError(err))
		}
		select {
		case s.submitDone <- rejection:
		case <-ctx.Done():
		}
	})
	return true
}

func (s *liveSession) reject(req *a2a.StreamRequest, err error) *a2a.StreamError {
	return a2a.NewStreamError(s.taskID, referenceID(req), err)
}

func mapLiveSubmitError(err error) error {
	if errors.Is(err, taskexec.ErrExecutionInProgress) || errors.Is(err, taskexec.ErrCancelationInProgress) || errors.Is(err, workqueue.ErrLeaseAlreadyTaken) {
		return errLiveInputUnavailable
	}
	return err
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
