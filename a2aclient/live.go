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
	"errors"
	"io"
	"iter"
	"sync"
	"sync/atomic"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aevent"
)

type liveFollowUpKeyType struct{}

// IsLiveFollowUp reports whether ctx belongs to a follow-up [LiveSession.Send] call.
func IsLiveFollowUp(ctx context.Context) bool {
	v, _ := ctx.Value(liveFollowUpKeyType{}).(bool)
	return v
}

type liveConnState struct {
	conn   LiveConn
	tenant string
}

// LiveSession is a live stream bound to a task.
type LiveSession struct {
	ctx           context.Context
	cancel        context.CancelFunc
	client        *Client
	state         atomic.Pointer[liveConnState]
	first         a2a.Event
	next          func() (a2a.Event, error, bool)
	stop          func()
	eventsStarted atomic.Bool
}

func openLiveSession(ctx context.Context, c *Client, transport LiveTransport, req *a2a.StreamRequest) (*LiveSession, error) {
	liveCtx, cancel := context.WithCancel(ctx)
	s := &LiveSession{ctx: liveCtx, cancel: cancel, client: c}

	opened := make(chan struct{})
	var openOnce sync.Once
	handler := streamHandler(func(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			conn, err := transport.SendLiveMessage(ctx, params, req)
			if err != nil {
				yield(nil, err)
				return
			}
			s.state.Store(&liveConnState{conn: conn, tenant: req.Tenant})
			openOnce.Do(func() { close(opened) })
			conn.Events()(yield)
		}
	})
	next, stop := iter.Pull2(func(yield func(a2a.Event, error) bool) {
		streamCall(liveCtx, c, "SendLiveMessage", req, handler, yield)
	})
	s.next, s.stop = next, stop

	var first a2a.Event
	var err error
	var ok bool
	if req != nil && req.Subscribe != nil && req.Subscribe.LastSeenGeneration != nil {
		done := make(chan struct{})
		go func() {
			first, err, ok = next()
			close(done)
		}()
		select {
		case <-opened:
		case <-done:
		}
		select {
		case <-done:
		default:
			s.next = func() (a2a.Event, error, bool) {
				if done != nil {
					<-done
					done = nil
					return first, err, ok
				}
				return next()
			}
			s.stop = func() {
				if done != nil {
					<-done
				}
				stop()
			}
			return s, nil
		}
	} else {
		first, err, ok = next()
	}

	if err != nil || !ok {
		stop()
		cancel()
		return nil, cmp.Or(err, io.EOF)
	}
	if a2aevent.IsTerminal(first) {
		s.state.Store(nil)
	}
	s.first = first
	return s, nil
}

// Events yields the stream's events until it ends. It must be iterated once.
func (s *LiveSession) Events() iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if s.eventsStarted.Swap(true) {
			return
		}
		defer s.cancel()
		defer s.stop()

		if s.first != nil && !yield(s.first, nil) {
			return
		}
		for event, err, ok := s.next(); ok; event, err, ok = s.next() {
			if !yield(event, err) {
				return
			}
		}
	}
}

func (s *LiveSession) connState() (*liveConnState, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if state := s.state.Load(); state != nil {
		return state, nil
	}
	return nil, errors.New("live stream is not open for sending")
}

// Send sends a later request on the stream.
func (s *LiveSession) Send(ctx context.Context, req *a2a.SendMessageRequest) error {
	prepared, err := s.client.prepareSendRequest(req)
	if err != nil {
		return err
	}
	state, err := s.connState()
	if err != nil {
		return err
	}
	streamReq := &a2a.StreamRequest{Tenant: state.tenant, Request: prepared}
	ctx = context.WithValue(ctx, liveFollowUpKeyType{}, true)
	_, err = doCall(ctx, s.client, "SendLiveMessage", streamReq, func(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) (struct{}, error) {
		return struct{}{}, state.conn.Send(ctx, params, req)
	})
	return err
}

// CloseSend tells the server that no more requests will be sent; it does not close the stream (use Close).
func (s *LiveSession) CloseSend() error {
	state, err := s.connState()
	if err != nil {
		return err
	}
	return state.conn.CloseSend()
}

// Close shuts down the live session and releases its resources. It does not cancel the task.
func (s *LiveSession) Close() {
	s.cancel()
	if !s.eventsStarted.Swap(true) {
		s.stop()
	}
}
