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

package utils

import (
	"fmt"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

func benchTask(parts int) *a2a.Task {
	ps := make(a2a.ContentParts, parts)
	for i := range ps {
		ps[i] = a2a.NewTextPart("chunk")
	}
	return &a2a.Task{
		ID:        "task-1",
		ContextID: "ctx-1",
		Artifacts: []*a2a.Artifact{{ID: "art-1", Parts: ps}},
		History:   []*a2a.Message{a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))},
		Metadata:  map[string]any{"k": "v"},
		Status:    a2a.TaskStatus{State: a2a.TaskStateWorking},
	}
}

func BenchmarkTaskDeepCopyGob(b *testing.B) {
	for _, n := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("parts=%d", n), func(b *testing.B) {
			task := benchTask(n)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := DeepCopy(task); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkTaskClone(b *testing.B) {
	for _, n := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("parts=%d", n), func(b *testing.B) {
			task := benchTask(n)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := task.Clone(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
