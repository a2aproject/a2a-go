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

package a2asrv

import (
	"context"
	"slices"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// Extensions provides utility methods for accessing extensions requested by the client and keeping track of extensions
// activated during request processing.
type Extensions struct {
	callCtx *CallContext
}

// ExtensionsFrom is a helper function for quick access to Extensions in the current CallContext.
func ExtensionsFrom(ctx context.Context) (*Extensions, bool) {
	serverCallCtx, ok := CallContextFrom(ctx)
	if !ok {
		return nil, false
	}
	return serverCallCtx.Extensions(), true
}

// Active returns true if an extension has already been activated in the current CallContext using ExtensionContext.Activate.
func (e *Extensions) Active(extension *a2a.AgentExtension) bool {
	e.callCtx.extensionsMu.RLock()
	defer e.callCtx.extensionsMu.RUnlock()
	return slices.Contains(e.callCtx.activatedExtensions, extension.URI)
}

// Activate marks extension as activated in the current CallContext. A list of activated extensions might be attached as
// response metadata by a transport implementation.
func (e *Extensions) Activate(extension *a2a.AgentExtension) {
	e.callCtx.extensionsMu.Lock()
	defer e.callCtx.extensionsMu.Unlock()
	if slices.Contains(e.callCtx.activatedExtensions, extension.URI) {
		return
	}
	e.callCtx.activatedExtensions = append(e.callCtx.activatedExtensions, extension.URI)
}

// ActivatedURIs returns URIs of all extensions activated during call processing.
func (e *Extensions) ActivatedURIs() []string {
	e.callCtx.extensionsMu.RLock()
	defer e.callCtx.extensionsMu.RUnlock()
	return slices.Clone(e.callCtx.activatedExtensions)
}

// Requested returns true if the provided extension was requested by the client.
func (e *Extensions) Requested(extension *a2a.AgentExtension) bool {
	return slices.Contains(e.RequestedURIs(), extension.URI)
}

// RequestedURIs returns URIs of all extensions requested by the client.
// Each [a2a.SvcParamExtensions] value is treated as a comma-separated list of URIs.
func (e *Extensions) RequestedURIs() []string {
	values, ok := e.callCtx.ServiceParams().Get(a2a.SvcParamExtensions)
	if !ok {
		return []string{}
	}
	uris := make([]string, 0, len(values))
	for _, value := range values {
		for uri := range strings.SplitSeq(value, ",") {
			if uri = strings.Trim(uri, " \t"); uri != "" {
				uris = append(uris, uri)
			}
		}
	}
	return uris
}
