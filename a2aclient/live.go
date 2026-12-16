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
	"errors"
	"iter"
	"sync"
	"sync/atomic"

	"github.com/a2aproject/a2a-go/v2/a2a"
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
	ctx       context.Context
	cancel    context.CancelFunc
	client    *Client
	transport LiveTransport
	req       *a2a.StreamRequest
	openOnce  sync.Once
	opened    chan struct{}
	state     atomic.Pointer[liveConnState]
}

// Events opens the stream and yields its events until it ends. It must be iterated once.
func (s *LiveSession) Events() iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		defer s.cancel()
		defer s.markOpened()
		streamCall(s.ctx, s.client, "SendLiveMessage", s.req, streamHandler(s.open), yield)
	}
}

func (s *LiveSession) open(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		conn, err := s.transport.SendLiveMessage(ctx, params, req)
		if err != nil {
			yield(nil, err)
			return
		}
		s.state.Store(&liveConnState{conn: conn, tenant: req.Tenant})
		s.markOpened()
		conn.Events()(yield)
	}
}

func (s *LiveSession) markOpened() {
	s.openOnce.Do(func() { close(s.opened) })
}

func (s *LiveSession) openedConn(ctx context.Context) (*liveConnState, error) {
	select {
	case <-s.opened:
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	state := s.state.Load()
	if state == nil {
		return nil, errors.New("live stream failed to open")
	}
	return state, nil
}

// Send sends a later request on the stream. It waits until Events opens the stream.
func (s *LiveSession) Send(ctx context.Context, req *a2a.SendMessageRequest) error {
	state, err := s.openedConn(ctx)
	if err != nil {
		return err
	}
	streamReq := &a2a.StreamRequest{Tenant: state.tenant, Request: s.client.withDefaultSendConfig(req)}
	ctx = context.WithValue(ctx, liveFollowUpKeyType{}, true)
	_, err = doCall(ctx, s.client, "SendLiveMessage", streamReq, func(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) (struct{}, error) {
		return struct{}{}, state.conn.Send(ctx, params, req)
	})
	return err
}

// CloseSend tells the server that no more requests will be sent; it does not close the stream (use Close).
func (s *LiveSession) CloseSend() error {
	state, err := s.openedConn(s.ctx)
	if err != nil {
		return err
	}
	return state.conn.CloseSend()
}

// Close shuts down the live session and releases its resources. It does not cancel the task.
func (s *LiveSession) Close() {
	s.cancel()
}
