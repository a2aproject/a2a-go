// Copyright 2025 The A2A Authors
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

package a2a

import (
	"encoding/json"
	"fmt"
	"maps"
	"time"
)

// Clone returns a deep copy of the task, or nil for a nil receiver. Values of types
// outside the protocol data model are copied via a JSON roundtrip. It returns an
// error for circular references or values that cannot be marshaled to JSON.
func (t *Task) Clone() (*Task, error) {
	if t == nil {
		return nil, nil
	}
	return t.clone(&cloneState{})
}

// Clone returns a deep copy of the artifact, or nil for a nil receiver.
// See [Task.Clone] for how arbitrary metadata and data values are copied.
func (a *Artifact) Clone() (*Artifact, error) {
	if a == nil {
		return nil, nil
	}
	return a.clone(&cloneState{})
}

// Clone returns a deep copy of the message, or nil for a nil receiver.
// See [Task.Clone] for how arbitrary metadata and data values are copied.
func (m *Message) Clone() (*Message, error) {
	if m == nil {
		return nil, nil
	}
	return m.clone(&cloneState{})
}

// Clone returns a deep copy of the part, or nil for a nil receiver.
// See [Task.Clone] for how arbitrary metadata and data values are copied.
func (p *Part) Clone() (*Part, error) {
	if p == nil {
		return nil, nil
	}
	return p.clone(&cloneState{})
}

// Clone returns a deep copy of the push notification config, or nil for a nil receiver.
func (c *PushConfig) Clone() (*PushConfig, error) {
	if c == nil {
		return nil, nil
	}
	cp := *c
	if c.Auth != nil {
		auth := *c.Auth
		cp.Auth = &auth
	}
	return &cp, nil
}

// cloneState tracks containers on the current recursion path to reject circular references.
type cloneState struct {
	visiting map[string]struct{}
}

func (s *cloneState) enter(v any) error {
	key := fmt.Sprintf("%p", v)
	if _, ok := s.visiting[key]; ok {
		return fmt.Errorf("circular reference in %T", v)
	}
	if s.visiting == nil {
		s.visiting = make(map[string]struct{})
	}
	s.visiting[key] = struct{}{}
	return nil
}

func (s *cloneState) leave(v any) {
	delete(s.visiting, fmt.Sprintf("%p", v))
}

func (t *Task) clone(s *cloneState) (*Task, error) {
	c := *t
	var err error
	if c.Artifacts, err = cloneEach(s, t.Artifacts, (*Artifact).clone); err != nil {
		return nil, err
	}
	if c.History, err = cloneEach(s, t.History, (*Message).clone); err != nil {
		return nil, err
	}
	if c.Metadata, err = cloneMeta(s, t.Metadata); err != nil {
		return nil, err
	}
	if c.Status, err = cloneStatus(s, t.Status); err != nil {
		return nil, err
	}
	return &c, nil
}

func (a *Artifact) clone(s *cloneState) (*Artifact, error) {
	if a == nil {
		return nil, nil
	}
	c := *a
	var err error
	c.Extensions = cloneSlice(a.Extensions)
	if c.Metadata, err = cloneMeta(s, a.Metadata); err != nil {
		return nil, err
	}
	parts, err := cloneEach(s, a.Parts, (*Part).clone)
	if err != nil {
		return nil, err
	}
	c.Parts = parts
	return &c, nil
}

func (m *Message) clone(s *cloneState) (*Message, error) {
	if m == nil {
		return nil, nil
	}
	c := *m
	var err error
	c.Extensions = cloneSlice(m.Extensions)
	c.ReferenceTasks = cloneSlice(m.ReferenceTasks)
	if c.Metadata, err = cloneMeta(s, m.Metadata); err != nil {
		return nil, err
	}
	parts, err := cloneEach(s, m.Parts, (*Part).clone)
	if err != nil {
		return nil, err
	}
	c.Parts = parts
	return &c, nil
}

func (p *Part) clone(s *cloneState) (*Part, error) {
	if p == nil {
		return nil, nil
	}
	c := *p
	var err error
	if c.Metadata, err = cloneMeta(s, p.Metadata); err != nil {
		return nil, err
	}
	switch v := p.Content.(type) {
	case Raw:
		c.Content = Raw(cloneSlice(v))
	case Data:
		cv, err := cloneAny(s, v.Value)
		if err != nil {
			return nil, err
		}
		c.Content = Data{Value: cv}
	}
	return &c, nil
}

func cloneStatus(s *cloneState, st TaskStatus) (TaskStatus, error) {
	msg, err := st.Message.clone(s)
	if err != nil {
		return TaskStatus{}, err
	}
	st.Message = msg
	if st.Timestamp != nil {
		ts := *st.Timestamp
		st.Timestamp = &ts
	}
	return st, nil
}

func cloneEach[E any](s *cloneState, in []E, clone func(E, *cloneState) (E, error)) ([]E, error) {
	if in == nil {
		return nil, nil
	}
	out := make([]E, len(in))
	for i, e := range in {
		ce, err := clone(e, s)
		if err != nil {
			return nil, err
		}
		out[i] = ce
	}
	return out, nil
}

// cloneSlice copies elements into a right-sized slice, preserving nil and empty slices.
func cloneSlice[E any](in []E) []E {
	if in == nil {
		return nil
	}
	out := make([]E, len(in))
	copy(out, in)
	return out
}

func cloneMeta(s *cloneState, m map[string]any) (map[string]any, error) {
	if m == nil {
		return nil, nil
	}
	if len(m) == 0 {
		return make(map[string]any), nil
	}
	if err := s.enter(m); err != nil {
		return nil, err
	}
	defer s.leave(m)
	out := make(map[string]any, len(m))
	for k, v := range m {
		cv, err := cloneAny(s, v)
		if err != nil {
			return nil, err
		}
		out[k] = cv
	}
	return out, nil
}

func cloneAny(s *cloneState, v any) (any, error) {
	switch val := v.(type) {
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64,
		float32, float64, complex64, complex128, string, Text, URL, time.Time:
		return v, nil
	case Raw:
		return Raw(cloneSlice(val)), nil
	case []byte:
		return cloneSlice(val), nil
	case []string:
		return cloneSlice(val), nil
	case map[string]string:
		return maps.Clone(val), nil
	case []any:
		return cloneAnySlice(s, val)
	case map[string]any:
		return cloneMeta(s, val)
	default:
		return cloneViaJSON(v)
	}
}

func cloneAnySlice(s *cloneState, in []any) ([]any, error) {
	if in == nil {
		return nil, nil
	}
	if len(in) == 0 {
		return []any{}, nil
	}
	if err := s.enter(in); err != nil {
		return nil, err
	}
	defer s.leave(in)
	out := make([]any, len(in))
	for i, v := range in {
		cv, err := cloneAny(s, v)
		if err != nil {
			return nil, err
		}
		out[i] = cv
	}
	return out, nil
}

func cloneViaJSON(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("failed to clone %T: %w", v, err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("failed to clone %T: %w", v, err)
	}
	return out, nil
}
