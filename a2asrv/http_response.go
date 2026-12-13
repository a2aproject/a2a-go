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

package a2asrv

import (
	"net/http"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

type extensionResponseWriter struct {
	http.ResponseWriter
	callCtx     *CallContext
	wroteHeader bool
}

func withActivatedExtensions(writer http.ResponseWriter, callCtx *CallContext) http.ResponseWriter {
	wrapped := &extensionResponseWriter{ResponseWriter: writer, callCtx: callCtx}
	if flusher, ok := writer.(http.Flusher); ok {
		return &extensionResponseFlusher{extensionResponseWriter: wrapped, flusher: flusher}
	}
	return wrapped
}

func (w *extensionResponseWriter) WriteHeader(status int) {
	if !w.wroteHeader && status >= http.StatusOK {
		if activated := w.callCtx.Extensions().ActivatedURIs(); len(activated) > 0 {
			w.Header().Set(a2a.SvcParamExtensions, strings.Join(activated, ","))
		}
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *extensionResponseWriter) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func (w *extensionResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

type extensionResponseFlusher struct {
	*extensionResponseWriter
	flusher http.Flusher
}

func (w *extensionResponseFlusher) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	w.flusher.Flush()
}
