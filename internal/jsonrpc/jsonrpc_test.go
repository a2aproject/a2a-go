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

package jsonrpc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/errordetails"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

func TestJSONRPCError_RoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		checkNil     bool
		name         string
		inputError   *a2a.Error
		typedDetails []*errordetails.Typed
		wantCode     int
		want         *a2a.Error
	}{
		{
			name:     "Nil error",
			checkNil: true,
		},
		{
			name: "TaskNotFound with details and metadata",
			inputError: a2a.NewError(a2a.ErrTaskNotFound, "task not found").WithErrorInfoMeta(map[string]string{
				"foo": "bar",
			}).WithDetails(map[string]any{
				"num": float64(123),
			}),
			wantCode: -32001,
			want: &a2a.Error{
				Err:     a2a.ErrTaskNotFound,
				Message: "task not found",
				Details: map[string]any{
					"num": float64(123),
				},
				TypedDetails: []*errordetails.Typed{
					errordetails.NewErrorInfo("TASK_NOT_FOUND", a2a.ProtocolDomain, map[string]string{
						"foo": "bar",
					}),
					errordetails.NewFromStruct(map[string]any{
						"num": float64(123),
					}),
				},
			},
		},
		{
			name: "Wrapped ParseError with details and metadata",
			inputError: a2a.NewError(fmt.Errorf("wrapped error: %w", a2a.ErrParseError), "wrapped parse error").WithErrorInfoMeta(map[string]string{
				"foo": "bar",
			}).WithDetails(map[string]any{
				"num": float64(123),
			}),
			wantCode: -32700,
			want: &a2a.Error{
				Err:     a2a.ErrParseError,
				Message: "wrapped parse error",
				Details: map[string]any{
					"num": float64(123),
				},
				TypedDetails: []*errordetails.Typed{
					errordetails.NewErrorInfo("PARSE_ERROR", a2a.ProtocolDomain, map[string]string{
						"foo": "bar",
					}),
					errordetails.NewFromStruct(map[string]any{
						"num": float64(123),
					}),
				},
			},
		},
		{
			name: "InvalidParams with details and metadata",
			inputError: a2a.NewError(a2a.ErrInvalidParams, "invalid params").WithErrorInfoMeta(map[string]string{
				"foo": "bar",
			}).WithDetails(map[string]any{
				"num": float64(123),
			}),
			wantCode: -32602,
			want: &a2a.Error{
				Err:     a2a.ErrInvalidParams,
				Message: "invalid params",
				Details: map[string]any{
					"num": float64(123),
				},
				TypedDetails: []*errordetails.Typed{
					errordetails.NewErrorInfo("INVALID_PARAMS", a2a.ProtocolDomain, map[string]string{
						"foo": "bar",
					}),
					errordetails.NewFromStruct(map[string]any{
						"num": float64(123),
					}),
				},
			},
		},
		{
			name: "ExtensionSupportRequired with details, typed details and metadata",
			inputError: a2a.NewError(a2a.ErrExtensionSupportRequired, "extension support required").WithErrorInfoMeta(map[string]string{
				"foo": "bar",
			}).WithDetails(map[string]any{
				"num": float64(123),
			}),
			typedDetails: []*errordetails.Typed{
				errordetails.NewFromStruct(map[string]any{
					"extra": "should not leak into details",
				}),
			},
			wantCode: -32008,
			want: &a2a.Error{
				Err:     a2a.ErrExtensionSupportRequired,
				Message: "extension support required",
				Details: map[string]any{
					"num": float64(123),
				},
				TypedDetails: []*errordetails.Typed{
					errordetails.NewErrorInfo("EXTENSION_SUPPORT_REQUIRED", a2a.ProtocolDomain, map[string]string{
						"foo": "bar",
					}),
					errordetails.NewFromStruct(map[string]any{
						"num": float64(123),
					}),
					errordetails.NewFromStruct(map[string]any{
						"extra": "should not leak into details",
					}),
				},
			},
		},
		{
			name:       "InvalidRequest without extra details",
			inputError: a2a.NewError(a2a.ErrInvalidRequest, "invalid request"),
			wantCode:   -32600,
			want:       errorWithErrorInfo(t, "invalid request", a2a.ErrInvalidRequest, "INVALID_REQUEST"),
		},
		{
			name: "MethodNotFound with details only",
			inputError: a2a.NewError(a2a.ErrMethodNotFound, "method not found").WithDetails(map[string]any{
				"num": float64(123),
			}),
			wantCode: -32601,
			want: &a2a.Error{
				Err:     a2a.ErrMethodNotFound,
				Message: "method not found",
				Details: map[string]any{
					"num": float64(123),
				},
				TypedDetails: []*errordetails.Typed{
					errordetails.NewTyped(errordetails.ErrorInfoType, map[string]any{
						"reason":   "METHOD_NOT_FOUND",
						"domain":   a2a.ProtocolDomain,
						"metadata": map[string]string{},
					}),
					errordetails.NewFromStruct(map[string]any{
						"num": float64(123),
					}),
				},
			},
		},
		{
			name: "ServerError with ErrorInfo only",
			inputError: a2a.NewError(a2a.ErrServerError, "server error").WithErrorInfoMeta(map[string]string{
				"foo": "bar",
			}),
			wantCode: -32000,
			want: &a2a.Error{
				Err:     a2a.ErrServerError,
				Message: "server error",
				TypedDetails: []*errordetails.Typed{
					errordetails.NewErrorInfo("SERVER_ERROR", a2a.ProtocolDomain, map[string]string{
						"foo": "bar",
					}),
				},
			},
		},
		{
			name: "TaskNotCancelable ErrorInfo override",
			inputError: a2a.NewError(a2a.ErrTaskNotCancelable, "task not cancelable").WithErrorInfoMeta(map[string]string{
				"foo": "bar",
			}).WithErrorInfoMeta(map[string]string{
				"new_key": "new_value",
			}),
			wantCode: -32002,
			want: &a2a.Error{
				Err:     a2a.ErrTaskNotCancelable,
				Message: "task not cancelable",
				TypedDetails: []*errordetails.Typed{
					errordetails.NewErrorInfo("TASK_NOT_CANCELABLE", a2a.ProtocolDomain, map[string]string{
						"new_key": "new_value",
					}),
				},
			},
		},
		{
			name:       "PushNotificationNotSupported",
			inputError: a2a.NewError(a2a.ErrPushNotificationNotSupported, "push notification not supported"),
			wantCode:   -32003,
			want:       errorWithErrorInfo(t, "push notification not supported", a2a.ErrPushNotificationNotSupported, "PUSH_NOTIFICATION_NOT_SUPPORTED"),
		},
		{
			name:       "UnsupportedOperation",
			inputError: a2a.NewError(a2a.ErrUnsupportedOperation, "unsupported operation"),
			wantCode:   -32004,
			want:       errorWithErrorInfo(t, "unsupported operation", a2a.ErrUnsupportedOperation, "UNSUPPORTED_OPERATION"),
		},
		{
			name:       "UnsupportedContentType",
			inputError: a2a.NewError(a2a.ErrUnsupportedContentType, "unsupported content type"),
			wantCode:   -32005,
			want:       errorWithErrorInfo(t, "unsupported content type", a2a.ErrUnsupportedContentType, "CONTENT_TYPE_NOT_SUPPORTED"),
		},
		{
			name:       "InvalidAgentResponse",
			inputError: a2a.NewError(a2a.ErrInvalidAgentResponse, "invalid agent response"),
			wantCode:   -32006,
			want:       errorWithErrorInfo(t, "invalid agent response", a2a.ErrInvalidAgentResponse, "INVALID_AGENT_RESPONSE"),
		},
		{
			name:       "ExtendedCardNotConfigured",
			inputError: a2a.NewError(a2a.ErrExtendedCardNotConfigured, "extended card not configured"),
			wantCode:   -32007,
			want:       errorWithErrorInfo(t, "extended card not configured", a2a.ErrExtendedCardNotConfigured, "EXTENDED_AGENT_CARD_NOT_CONFIGURED"),
		},
		{
			name:       "VersionNotSupported",
			inputError: a2a.NewError(a2a.ErrVersionNotSupported, "version not supported"),
			wantCode:   -32009,
			want:       errorWithErrorInfo(t, "version not supported", a2a.ErrVersionNotSupported, "VERSION_NOT_SUPPORTED"),
		},
		{
			name:       "Unauthenticated",
			inputError: a2a.NewError(a2a.ErrUnauthenticated, "unauthenticated"),
			wantCode:   -31401,
			want:       errorWithErrorInfo(t, "unauthenticated", a2a.ErrUnauthenticated, "UNAUTHENTICATED"),
		},
		{
			name:       "Unauthorized",
			inputError: a2a.NewError(a2a.ErrUnauthorized, "unauthorized"),
			wantCode:   -31403,
			want:       errorWithErrorInfo(t, "unauthorized", a2a.ErrUnauthorized, "UNAUTHORIZED"),
		},
		{
			name:       "TaskGenerationMismatch",
			inputError: a2a.NewError(a2a.ErrTaskGenerationMismatch, "task generation mismatch"),
			wantCode:   -32010,
			want:       errorWithErrorInfo(t, "task generation mismatch", a2a.ErrTaskGenerationMismatch, "TASK_GENERATION_MISMATCH"),
		},
		{
			name:       "Unavailable",
			inputError: a2a.NewError(a2a.ErrUnavailable, "unavailable"),
			wantCode:   -31503,
			want:       errorWithErrorInfo(t, "unavailable", a2a.ErrUnavailable, "UNAVAILABLE"),
		},
		{
			name:       "InternalError",
			inputError: a2a.NewError(a2a.ErrInternalError, "internal error"),
			wantCode:   -32603,
			want:       errorWithErrorInfo(t, "internal error", a2a.ErrInternalError, "INTERNAL_ERROR"),
		},
		{
			name:       "UnknownError roundtrips to Internal",
			inputError: a2a.NewError(errors.New("unknown error"), "unknown error"),
			wantCode:   -32603,
			want:       errorWithErrorInfo(t, "unknown error", a2a.ErrInternalError, "INTERNAL_ERROR"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if tc.typedDetails != nil {
				tc.inputError.TypedDetails = append(tc.inputError.TypedDetails, tc.typedDetails...)
			}

			if tc.checkNil {
				if err := ToJSONRPCError(nil); err != nil {
					t.Errorf("ToJSONRPCError(nil) = %v, want nil", err)
				}
				return
			}

			got := ToJSONRPCError(tc.inputError)
			if got.Code != tc.wantCode {
				t.Fatalf("ToJSONRPCError() Code = %v, want %v", got.Code, tc.wantCode)
			}

			jsonBytes, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("json.Marshal() = %v, want nil", err)
			}
			var unmarshalled Error
			if err := json.Unmarshal(jsonBytes, &unmarshalled); err != nil {
				t.Fatalf("json.Unmarshal() = %v, want nil", err)
			}

			back := FromJSONRPCError(&unmarshalled)
			var a2aBack *a2a.Error
			if !errors.As(back, &a2aBack) {
				t.Fatalf("Expected *a2a.Error")
			}
			if diff := cmp.Diff(*tc.want, *a2aBack,
				cmpopts.EquateErrors(),
				cmpopts.IgnoreMapEntries(func(k string, _ string) bool {
					return k == "timestamp"
				}),
			); diff != "" {
				t.Fatalf("Round-trip error mismatch (+got, -want):\n%s", diff)
			}
		})
	}
}

func TestFromJSONRPCError_NonTypedArrayData(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name string
		data string
		want *errordetails.Typed
	}{
		{
			name: "typed",
			data: `{"@type":"type.custom.com/custom.rpc.Info","extra":"detail"}`,
			want: &errordetails.Typed{
				TypeURL: "type.custom.com/custom.rpc.Info",
				Value:   map[string]any{"extra": "detail"},
			},
		},
		{
			name: "object",
			data: `{"reason":"detail","code":42}`,
			want: &errordetails.Typed{
				TypeURL: "type.googleapis.com/google.protobuf.Struct",
				Value:   map[string]any{"reason": "detail", "code": float64(42)},
			},
		},
		{
			name: "string",
			data: `"reason"`,
		},
		{
			name: "null",
			data: "nil",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := &Error{Code: -32700, Message: "error message", Data: json.RawMessage(tc.data)}

			gotErr := FromJSONRPCError(e)
			var gotA2AErr *a2a.Error
			if !errors.As(gotErr, &gotA2AErr) {
				t.Fatalf("expected *a2a.Error, got %T", gotErr)
			}
			var want []*errordetails.Typed
			if tc.want != nil {
				want = append(want, tc.want)
			}
			if diff := cmp.Diff(want, gotA2AErr.TypedDetails); diff != "" {
				t.Errorf("unexpected details (-want +got) = %s", diff)
			}
		})
	}
}

func errorWithErrorInfo(t *testing.T, message string, err error, reason string) *a2a.Error {
	t.Helper()
	return &a2a.Error{
		Err:     err,
		Message: message,
		TypedDetails: []*errordetails.Typed{
			errordetails.NewTyped(errordetails.ErrorInfoType, map[string]any{
				"reason":   reason,
				"domain":   a2a.ProtocolDomain,
				"metadata": map[string]string{},
			}),
		},
	}
}

func TestFromErrorTransportCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		err      error
		wantCode string
	}{
		{
			name:     "JSON-RPC without ErrorInfo",
			err:      FromJSONRPCError(&Error{Code: -32001, Message: "task not found"}),
			wantCode: "-32001",
		},
		{
			name: "plain HTTP 503",
			err: FromHTTPError(&http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Status:     "503 Service Unavailable",
				Header:     http.Header{"Content-Type": {"text/plain"}},
				Body:       io.NopCloser(strings.NewReader("unavailable")),
			}),
			wantCode: "503",
		},
		{
			name: "HTTP with JSON-RPC error",
			err: FromHTTPError(&http.Response{
				StatusCode: http.StatusUnauthorized,
				Status:     "401 Unauthorized",
				Header:     http.Header{"Content-Type": {ContentJSON}},
				Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","error":{"code":-31401,"message":"unauthenticated"}}`)),
			}),
			wantCode: "-31401",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var a2aErr *a2a.Error
			if !errors.As(tc.err, &a2aErr) || a2aErr.TransportCode != tc.wantCode {
				t.Fatalf("TransportCode = %q, want %q", a2aErr.TransportCode, tc.wantCode)
			}
		})
	}
}
