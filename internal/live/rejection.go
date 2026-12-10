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

// Package live provides types shared by the live stream handler, its transports and work queues.
package live

import "github.com/a2aproject/a2a-go/v2/a2a"

// Rejection is an uplink error which rejects a single request. A rejection of the first request fails the call,
// a rejection of a later request is sent to the client as the [a2a.StreamError] and keeps the stream open.
type Rejection struct {
	Event *a2a.StreamError
}

func (r *Rejection) Error() string {
	return r.Event.Message
}

func (r *Rejection) Unwrap() error {
	return r.Event.Err
}
