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

package a2aclient

import (
	"context"
	"fmt"
	"io"
	"iter"
	"sync/atomic"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// liveCall opens a streaming call with a single live request.
type liveCall func(context.Context, ServiceParams, *a2a.StreamRequest) (iter.Seq2[a2a.Event, error], error)

// httpLiveConn is a live stream over an HTTP binding. The first call stays open as the event stream; each later
// request is sent in a separate call whose first response is read as an acknowledgement or an [*a2a.StreamError].
type httpLiveConn struct {
	ctx          context.Context
	cancel       context.CancelFunc
	call         liveCall
	inputStream  iter.Seq2[a2a.Event, error]
	streamErrors chan *a2a.StreamError
	taskID       atomic.Pointer[a2a.TaskID]
}

type liveEvent struct {
	event a2a.Event
	err   error
}

var _ LiveConn = (*httpLiveConn)(nil)

func newHTTPLiveConn(ctx context.Context, params ServiceParams, req *a2a.StreamRequest, call liveCall) (*httpLiveConn, error) {
	ctx, cancel := context.WithCancel(ctx)
	stream, err := call(ctx, params, req)
	if err != nil {
		cancel()
		return nil, err
	}
	c := &httpLiveConn{
		ctx:          ctx,
		cancel:       cancel,
		call:         call,
		inputStream:  stream,
		streamErrors: make(chan *a2a.StreamError),
	}
	if tid := requestTaskID(req); tid != "" {
		c.taskID.Store(&tid)
	}
	return c, nil
}

func requestTaskID(req *a2a.StreamRequest) a2a.TaskID {
	if req == nil {
		return ""
	}
	if req.Subscribe != nil {
		return req.Subscribe.ID
	}
	if req.Request == nil {
		return ""
	}
	if req.Request.Message != nil {
		return req.Request.Message.TaskID
	}
	if len(req.Request.ArtifactUpdates) > 0 && req.Request.ArtifactUpdates[0] != nil {
		return req.Request.ArtifactUpdates[0].TaskID
	}
	return ""
}

// Send implements [LiveConn]. It sends req in a separate call and returns once its first event arrives.
// A failed call is returned as an error; an [*a2a.StreamError] is delivered through Events.
func (c *httpLiveConn) Send(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) error {
	if c.ctx.Err() != nil {
		return io.EOF
	}
	tidPtr := c.taskID.Load()
	if tidPtr == nil {
		return fmt.Errorf("stream is not bound to a task: %w", a2a.ErrInvalidParams)
	}
	boundReq, err := bindHTTPLiveTaskID(req, *tidPtr)
	if err != nil {
		return err
	}
	req = boundReq
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	stream, err := c.call(callCtx, params, req)
	if err != nil {
		if c.ctx.Err() != nil {
			return io.EOF
		}
		return err
	}
	for event, err := range stream {
		if err != nil {
			if c.ctx.Err() != nil {
				return io.EOF
			}
			return err
		}
		if se, ok := event.(*a2a.StreamError); ok {
			go func() {
				select {
				case c.streamErrors <- se:
				case <-c.ctx.Done():
				}
			}()
		}
		return nil
	}
	return io.EOF
}

// CloseSend implements [LiveConn]. It does nothing, because every request is sent in a separate call.
func (*httpLiveConn) CloseSend() error { return nil }

func bindHTTPLiveTaskID(req *a2a.StreamRequest, taskID a2a.TaskID) (*a2a.StreamRequest, error) {
	if req == nil || req.Request == nil || (req.Request.Message == nil && len(req.Request.ArtifactUpdates) == 0) {
		return nil, fmt.Errorf("a later request must be a message or artifact update for the task %q of the stream: %w", taskID, a2a.ErrInvalidParams)
	}
	sendReq := req.Request
	needCopyMsg := false
	if msg := sendReq.Message; msg != nil && msg.TaskID != taskID {
		if msg.TaskID != "" {
			return nil, fmt.Errorf("a later request must be for the task %q of the stream: %w", taskID, a2a.ErrInvalidParams)
		}
		needCopyMsg = true
	}
	needCopyArtifacts := false
	for _, u := range sendReq.ArtifactUpdates {
		if u == nil || u.TaskID == taskID {
			continue
		}
		if u.TaskID != "" {
			return nil, fmt.Errorf("a later request must be for the task %q of the stream: %w", taskID, a2a.ErrInvalidParams)
		}
		needCopyArtifacts = true
	}
	if !needCopyMsg && !needCopyArtifacts {
		return req, nil
	}
	sr, r := *sendReq, *req
	if needCopyMsg {
		m := *sendReq.Message
		m.TaskID = taskID
		sr.Message = &m
	}
	if needCopyArtifacts {
		updates := make([]*a2a.TaskArtifactUpdateEvent, len(sendReq.ArtifactUpdates))
		for i, u := range sendReq.ArtifactUpdates {
			if u != nil && u.TaskID == "" {
				uCopy := *u
				uCopy.TaskID = taskID
				updates[i] = &uCopy
			} else {
				updates[i] = u
			}
		}
		sr.ArtifactUpdates = updates
	}
	r.Request = &sr
	return &r, nil
}

// Events implements [LiveConn].
func (c *httpLiveConn) Events() iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		defer c.cancel()
		events := make(chan liveEvent)
		go func() {
			defer close(events)
			for event, err := range c.inputStream {
				select {
				case events <- liveEvent{event: event, err: err}:
				case <-c.ctx.Done():
					return
				}
			}
		}()
		for {
			var e liveEvent
			select {
			case next, ok := <-events:
				if !ok {
					return
				}
				e = next
			case se := <-c.streamErrors:
				e = liveEvent{event: se}
			}
			if e.err == nil && c.taskID.Load() == nil {
				if tid := e.event.TaskInfo().TaskID; tid != "" {
					c.taskID.Store(&tid)
				}
			}
			if !yield(e.event, e.err) || e.err != nil {
				return
			}
		}
	}
}
