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

package live

import (
	"fmt"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// BindTaskID validates that req targets taskID (or leaves TaskID empty) and returns a copy with
// any empty TaskID fields on Message and ArtifactUpdates populated with taskID.
func BindTaskID(req *a2a.SendMessageRequest, taskID a2a.TaskID) (*a2a.SendMessageRequest, error) {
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
