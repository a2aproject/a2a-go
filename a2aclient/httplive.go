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
	"cmp"
	"context"
	"fmt"
	"io"
	"iter"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// liveCall makes a streaming call with a single live request.
type liveCall func(context.Context, ServiceParams, *a2a.StreamRequest) iter.Seq2[a2a.Event, error]

// httpLiveConn is a live stream over an HTTP binding. The first call stays open as the event stream; each later
// request is sent in a separate call whose first response is read as an acknowledgement or an [*a2a.StreamError].
type httpLiveConn struct {
	ctx          context.Context
	cancel       context.CancelFunc
	call         liveCall
	inputStream  iter.Seq2[a2a.Event, error]
	streamErrors chan *a2a.StreamError
	bound        chan struct{} // closed by Events once taskID is set
	taskID       a2a.TaskID
}

type liveEvent struct {
	event a2a.Event
	err   error
}

var _ LiveConn = (*httpLiveConn)(nil)

func newHTTPLiveConn(ctx context.Context, params ServiceParams, req *a2a.StreamRequest, call liveCall) *httpLiveConn {
	ctx, cancel := context.WithCancel(ctx)
	return &httpLiveConn{
		ctx:          ctx,
		cancel:       cancel,
		call:         call,
		inputStream:  call(ctx, params, req),
		streamErrors: make(chan *a2a.StreamError),
		bound:        make(chan struct{}),
	}
}

// Send implements [LiveConn]. It waits until the task of the stream is known, sends req in a separate call and
// returns once its first event arrives. A failed call is returned as an error; an [*a2a.StreamError] is delivered
// through Events.
func (c *httpLiveConn) Send(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) error {
	if c.ctx.Err() != nil {
		return io.EOF
	}
	select {
	case <-c.bound:
	case <-c.ctx.Done():
		return io.EOF
	case <-ctx.Done():
		return ctx.Err()
	}
	if req.Request == nil || req.Request.Message == nil || cmp.Or(req.Request.Message.TaskID, c.taskID) != c.taskID {
		return fmt.Errorf("a later request must be a message for the task %q of the stream: %w", c.taskID, a2a.ErrInvalidParams)
	}
	if msg := req.Request.Message; msg.TaskID == "" {
		m, sr, r := *msg, *req.Request, *req
		m.TaskID, sr.Message, r.Request = c.taskID, &m, &sr
		req = &r
	}
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	for event, err := range c.call(callCtx, params, req) {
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
			if c.taskID == "" && e.err == nil && e.event.TaskInfo().TaskID != "" {
				c.taskID = e.event.TaskInfo().TaskID
				close(c.bound)
			}
			if !yield(e.event, e.err) || e.err != nil {
				return
			}
		}
	}
}
