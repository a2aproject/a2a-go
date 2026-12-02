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
// Like GODEBUG, it is a comma-separated list of key=value pairs, for example A2AGODEBUG=messageupdateevent=0.
package godebug

import (
	"os"
	"strings"
)

// Value returns the value of the named setting, or "" if it is not set. If a setting is listed more than once,
// the last value is used.
func Value(name string) string {
	var res string
	for _, kv := range strings.Split(os.Getenv("A2AGODEBUG"), ",") {
		if k, v, ok := strings.Cut(strings.TrimSpace(kv), "="); ok && k == name {
			res = v
		}
	}
	return res
}
