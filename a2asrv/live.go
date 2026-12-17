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
	"github.com/a2aproject/a2a-go/v2/a2aevent"
	"github.com/a2aproject/a2a-go/v2/a2asrv/workqueue"
	"github.com/a2aproject/a2a-go/v2/internal/live"
	"github.com/a2aproject/a2a-go/v2/internal/taskexec"
)

var errLiveInputUnavailable = a2a.NewError(a2a.ErrUnavailable, "the agent is not accepting input at the moment")

// liveSession binds a live stream to a task. The first request opens a task-lived session; later requests
// start a new execution when idle or, with live input, are delivered to the running one.
type liveSession struct {
	h          *defaultRequestHandler
	yield      func(a2a.Event, error) bool
	sub        taskexec.LiveSubscription
	taskID     a2a.TaskID
	tenant     string
	config     *a2a.SendMessageConfig
	submitDone chan *a2a.StreamError
	submitting bool
	wg         sync.WaitGroup
}

// singleRequest is the input of a live stream over a binding which sends one request per call.
func singleRequest(req *a2a.StreamRequest) iter.Seq2[*a2a.StreamRequest, error] {
	return func(yield func(*a2a.StreamRequest, error) bool) { yield(req, nil) }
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

	sessionCtx, cancelSession := context.WithCancel(ctx)
	events, stopEvents := streamToChan(s.sub.Events(sessionCtx))
	var requests <-chan streamItem[*a2a.StreamRequest]
	var stopInput context.CancelFunc
	startInput := func() {
		if stopInput != nil {
			return
		}
		requests, stopInput = streamToChan(func(yield func(*a2a.StreamRequest, error) bool) {
			defer stopReq()
			for {
				req, err, ok := nextReq()
				if !ok || !yield(req, err) {
					return
				}
			}
		})
	}
	defer func() {
		cancelSession()
		stopEvents()
		if stopInput != nil {
			stopInput()
		} else {
			stopReq()
		}
		for range events {
		}
		s.wg.Wait()
	}()

	opened := false
	if firstReq.Subscribe != nil && firstReq.Subscribe.LastSeenGeneration != nil {
		startInput()
	}

	for {
		in := requests
		if s.submitting {
			in = nil
		}
		select {
		case item, ok := <-events:
			if !ok {
				return
			}
			if item.Err != nil {
				s.yield(nil, item.Err)
				return
			}
			event := item.Value
			if !opened {
				opened = true
				if task, ok := event.(*a2a.Task); ok && s.config != nil {
					event = applyTaskView(trimTaskHistory(task, s.config.HistoryLength), s.config.TaskView)
				}
			}
			if !s.yield(event, nil) {
				return
			}
			if stopInput == nil && !a2aevent.IsTerminal(event) {
				startInput()
			}
		case rejection := <-s.submitDone:
			s.submitting = false
			if rejection != nil && !s.yield(rejection, nil) {
				return
			}
		case item, ok := <-in:
			if !ok { // half-close ends only input; events continue until the task reaches a terminal state
				requests = nil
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
		if err := s.validateSendRequest(req.Request); err != nil {
			return err
		}
		s.config = req.Request.Config
	}
	sub, err := s.h.execManager.SubscribeLive(ctx, req)
	if err != nil {
		return mapLiveSubmitError(err)
	}
	s.sub = sub
	s.taskID = sub.TaskID()
	s.tenant = req.Tenant
	if s.tenant == "" {
		if callCtx, ok := CallContextFrom(ctx); ok {
			s.tenant = callCtx.Tenant()
		}
	}
	return nil
}

func (s *liveSession) handle(ctx context.Context, item streamItem[*a2a.StreamRequest]) bool {
	if rejection, ok := errors.AsType[*live.Rejection](item.Err); ok {
		event := *rejection.Event
		event.TaskID = s.taskID
		return s.yield(&event, nil)
	}
	if item.Err != nil {
		s.yield(nil, item.Err)
		return false
	}
	req := item.Value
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
	if sendReq != nil && len(sendReq.ArtifactUpdates) > 0 && s.h.userArtifacts == nil {
		return s.yield(s.reject(req, a2a.ErrUnsupportedOperation), nil)
	}
	var err error
	sendReq, err = bindLiveTaskID(sendReq, s.taskID)
	if err != nil {
		return s.yield(s.reject(req, err), nil)
	}
	if err := s.validateSendRequest(sendReq); err != nil {
		return s.yield(s.reject(req, err), nil)
	}

	s.submitting = true
	refID := referenceID(req)
	s.wg.Go(func() {
		var rejection *a2a.StreamError
		if err := s.sub.Submit(ctx, sendReq); err != nil {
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

func bindLiveTaskID(req *a2a.SendMessageRequest, taskID a2a.TaskID) (*a2a.SendMessageRequest, error) {
	if req == nil {
		return nil, nil
	}
	needCopyMsg := false
	if msg := req.Message; msg != nil && msg.TaskID != taskID {
		if msg.TaskID != "" {
			return nil, fmt.Errorf("the stream is bound to task %q: %w", taskID, a2a.ErrInvalidParams)
		}
		needCopyMsg = true
	}
	needCopyArtifacts := false
	for _, u := range req.ArtifactUpdates {
		if u == nil || u.TaskID == taskID {
			continue
		}
		if u.TaskID != "" {
			return nil, fmt.Errorf("the stream is bound to task %q: %w", taskID, a2a.ErrInvalidParams)
		}
		needCopyArtifacts = true
	}
	if !needCopyMsg && !needCopyArtifacts {
		return req, nil
	}
	copied := *req
	if needCopyMsg {
		withTask := *req.Message
		withTask.TaskID = taskID
		copied.Message = &withTask
	}
	if needCopyArtifacts {
		updates := make([]*a2a.TaskArtifactUpdateEvent, len(req.ArtifactUpdates))
		for i, u := range req.ArtifactUpdates {
			if u != nil && u.TaskID == "" {
				withTask := *u
				withTask.TaskID = taskID
				updates[i] = &withTask
			} else {
				updates[i] = u
			}
		}
		copied.ArtifactUpdates = updates
	}
	return &copied, nil
}

func (s *liveSession) validateSendRequest(req *a2a.SendMessageRequest) error {
	if req != nil && len(req.ArtifactUpdates) > 0 && s.h.userArtifacts == nil {
		return a2a.ErrUnsupportedOperation
	}
	if err := validateSendMessageRequest(req); err != nil {
		return err
	}
	if req.Config != nil && req.Config.PushConfig != nil && (s.h.pushConfigStore == nil || s.h.pushSender == nil) {
		return a2a.ErrPushNotificationNotSupported
	}
	return nil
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
	if req == nil || req.Request == nil {
		return ""
	}
	if req.Request.Message != nil && req.Request.Message.ID != "" {
		return req.Request.Message.ID
	}
	for _, u := range req.Request.ArtifactUpdates {
		if u != nil && u.Artifact != nil && u.Artifact.ID != "" {
			return string(u.Artifact.ID)
		}
	}
	return ""
}

type streamItem[T any] struct {
	Value T
	Err   error
}

func streamToChan[T any](seq iter.Seq2[T, error]) (<-chan streamItem[T], context.CancelFunc) {
	ch := make(chan streamItem[T])
	done := make(chan struct{})
	cancel := sync.OnceFunc(func() { close(done) })
	go func() {
		defer close(ch)
		for val, err := range seq {
			select {
			case <-done:
				return
			default:
			}
			select {
			case ch <- streamItem[T]{Value: val, Err: err}:
			case <-done:
				return
			}
		}
	}()
	return ch, cancel
}
