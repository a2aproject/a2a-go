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

// Package godebug reads settings which restore earlier SDK behavior from the A2AGODEBUG environment variable.
// Like GODEBUG, it is a comma-separated list of key=value pairs, for example A2AGODEBUG=nomessageupdateevent=1.
package godebug

import (
	"context"
	"os"
	"strings"
)

type ctxKey struct{}

// WithOverride returns a context that overrides the A2AGODEBUG environment variable.
func WithOverride(ctx context.Context, settings string) context.Context {
	return context.WithValue(ctx, ctxKey{}, settings)
}

// Value returns the value of the named setting, or "" if it is not set. If a setting is listed more than once,
// the last value is used.
func Value(ctx context.Context, name string) string {
	raw := os.Getenv("A2AGODEBUG")
	if ctx != nil {
		if override, ok := ctx.Value(ctxKey{}).(string); ok {
			raw = override
		}
	}
	var res string
	for kv := range strings.SplitSeq(raw, ",") {
		if k, v, ok := strings.Cut(strings.TrimSpace(kv), "="); ok && k == name {
			res = v
		}
	}
	return res
}
