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

package a2acrypto

import (
	"math"
	"testing"
)

// RFC 8785 3.2.2.3: number data must be expressible as IEEE 754 doubles, and
// Infinity MUST end with an error. A token outside the binary64 range denotes
// Infinity, so a canonicalizer that returns it has produced a document that is
// not JCS — and, for a signer, has made every spelling of Infinity a valid
// signing input.
func TestCanonicalizeJSONRejectsNumbersOutsideBinary64(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
	}{
		{"positive overflow", `{"n":1e400}`},
		{"negative overflow", `{"n":-1e400}`},
		{"smallest overflow", `{"n":1e309}`},
		{"nested overflow", `{"a":{"b":[1,2,{"c":1e400}]}}`},
		{"overflow beside valid numbers", `{"ok":1,"bad":1e400}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := canonicalizeJSON([]byte(tc.in))
			if err == nil {
				t.Fatalf("canonicalizeJSON(%s) = %s, want an error", tc.in, got)
			}
		})
	}
}

// The same value reached as a float64 rather than as a json.Number must also be
// refused: jcsMarshal is reachable with a hand-built tree, and formatting it
// would emit "+Inf", which is not JSON at all.
func TestJCSMarshalRefusesNonFiniteFloat(t *testing.T) {
	t.Parallel()

	for _, f := range []float64{math.Inf(1), math.Inf(-1), math.NaN()} {
		if got, err := jcsMarshal(map[string]any{"n": f}); err == nil {
			t.Errorf("jcsMarshal(n=%v) = %s, want an error", f, got)
		}
	}
	if got, err := jcsMarshal(map[string]any{"n": math.MaxFloat64}); err != nil || string(got) == "" {
		t.Errorf("jcsMarshal(MaxFloat64) = %s, %v; a representable number must still format", got, err)
	}
}

// In-range integers keep the RFC 3.2.2.3 behaviour: serialized from the binary64
// value, so 2^53+1 is the same number as 2^53. This mirrors the existing
// canonicalNumber table and guards the fix from widening into a rejection.
func TestCanonicalizeJSONKeepsBinary64Rounding(t *testing.T) {
	t.Parallel()

	got, err := canonicalizeJSON([]byte(`{"n":9007199254740993}`))
	if err != nil {
		t.Fatalf("canonicalizeJSON: %v", err)
	}
	if want := `{"n":9007199254740992}`; string(got) != want {
		t.Errorf("canonicalizeJSON = %s, want %s", got, want)
	}
}
