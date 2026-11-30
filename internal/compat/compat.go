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

// Package compat converts A2A data for peers which use other protocol versions.
package compat

import (
	"strings"

	"golang.org/x/mod/semver"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// Compare compares protocol versions by major and minor version. The result is 0 if a == b, -1 if a < b,
// and +1 if a > b. Empty and invalid versions are lower than valid ones.
func Compare(a, b a2a.ProtocolVersion) int {
	return semver.Compare(MajorMinor(a), MajorMinor(b))
}

// ToVersion returns v converted to the protocol version, or false if v doesn't exist in that version.
// A copy is returned if v needs changes.
func ToVersion[T any](v T, version a2a.ProtocolVersion) (T, bool) {
	if Compare(version, a2a.Version11) >= 0 {
		return v, true
	}
	var res any
	switch p := any(v).(type) {
	case *a2a.Task:
		res = stripTask(p)
	case *a2a.ListTasksResponse:
		if p == nil {
			return v, true
		}
		resp := *p
		resp.Tasks = mapSlice(p.Tasks, stripTask)
		res = &resp
	case *a2a.TaskStatusUpdateEvent:
		event := *p
		event.Generation, event.Timestamp = 0, nil
		res = &event
	case *a2a.TaskArtifactUpdateEvent:
		event := *p
		event.Generation, event.Artifact = 0, stripArtifact(p.Artifact)
		res = &event
	case *a2a.TaskMessageUpdateEvent:
		var zero T
		return zero, false
	case *a2a.PushConfig:
		res = stripPushConfig(p)
	case *a2a.ListTaskPushConfigResponse:
		if p == nil {
			return v, true
		}
		resp := *p
		resp.Configs = mapSlice(p.Configs, stripPushConfig)
		res = &resp
	default:
		return v, true
	}
	return res.(T), true
}

func stripTask(task *a2a.Task) *a2a.Task {
	if task == nil {
		return nil
	}
	res := *task
	res.Generation, res.Timeline, res.CreatedAt, res.UpdatedAt = 0, nil, nil, nil
	res.Artifacts = mapSlice(task.Artifacts, stripArtifact)
	return &res
}

func stripArtifact(artifact *a2a.Artifact) *a2a.Artifact {
	if artifact == nil {
		return nil
	}
	res := *artifact
	res.StartGeneration, res.EndGeneration, res.UpdatedAt = 0, 0, nil
	return &res
}

func stripPushConfig(config *a2a.PushConfig) *a2a.PushConfig {
	if config == nil {
		return nil
	}
	res := *config
	res.ProtocolVersion = ""
	return &res
}

func mapSlice[T any](s []T, f func(T) T) []T {
	if s == nil {
		return nil
	}
	res := make([]T, len(s))
	for i, v := range s {
		res[i] = f(v)
	}
	return res
}

// MajorMinor returns the "vMAJOR.MINOR" prefix of v, or "" if v is invalid.
func MajorMinor(v a2a.ProtocolVersion) string {
	s := string(v)
	if !strings.HasPrefix(s, "v") {
		s = "v" + s
	}
	return semver.MajorMinor(s)
}
