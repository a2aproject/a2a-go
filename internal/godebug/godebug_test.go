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

package godebug

import "testing"

func TestValue(t *testing.T) {
	testCases := []struct {
		env  string
		want string
	}{
		{env: "", want: ""},
		{env: "other=0", want: ""},
		{env: "key=0", want: "0"},
		{env: "other=1, key=0", want: "0"},
		{env: "key=0,key=1", want: "1"},
	}
	for _, tc := range testCases {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv("A2AGODEBUG", tc.env)
			if got := Value(t.Context(), "key"); got != tc.want {
				t.Fatalf("Value() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValue_ContextOverride(t *testing.T) {
	t.Parallel()
	ctx := WithOverride(t.Context(), "key=1")
	if got := Value(ctx, "key"); got != "1" {
		t.Fatalf("Value() = %q, want %q", got, "1")
	}
}
