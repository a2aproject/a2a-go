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

package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/errordetails"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

func TestPathBuilder(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		builder PathBuilder
		got     string
		want    string
	}{
		{"v1 ListTasks", PathBuilder{}, PathBuilder{}.ListTasks(), "/tasks"},
		{"v1 SendMessage", PathBuilder{}, PathBuilder{}.SendMessage(), "/message:send"},
		{"v1 StreamMessage", PathBuilder{}, PathBuilder{}.StreamMessage(), "/message:stream"},
		{"v1 GetTask", PathBuilder{}, PathBuilder{}.GetTask("t1"), "/tasks/t1"},
		{"v1 CancelTask", PathBuilder{}, PathBuilder{}.CancelTask("t1"), "/tasks/t1:cancel"},
		{"v1 SubscribeTask", PathBuilder{}, PathBuilder{}.SubscribeTask("t1"), "/tasks/t1:subscribe"},
		{"v1 CreatePushConfig", PathBuilder{}, PathBuilder{}.CreatePushConfig("t1"), "/tasks/t1/pushNotificationConfigs"},
		{"v1 GetPushConfig", PathBuilder{}, PathBuilder{}.GetPushConfig("t1", "c1"), "/tasks/t1/pushNotificationConfigs/c1"},
		{"v1 ListPushConfigs", PathBuilder{}, PathBuilder{}.ListPushConfigs("t1"), "/tasks/t1/pushNotificationConfigs"},
		{"v1 DeletePushConfig", PathBuilder{}, PathBuilder{}.DeletePushConfig("t1", "c1"), "/tasks/t1/pushNotificationConfigs/c1"},
		{"v1 GetExtendedAgentCard", PathBuilder{}, PathBuilder{}.GetExtendedAgentCard(), "/extendedAgentCard"},
		{"v1 TaskActionRoute", PathBuilder{}, PathBuilder{}.TaskActionRoute(), "/tasks/{idAndAction}"},

		{"v03 ListTasks", NewPathBuilder("/v1"), NewPathBuilder("/v1").ListTasks(), "/v1/tasks"},
		{"v03 SendMessage", NewPathBuilder("/v1"), NewPathBuilder("/v1").SendMessage(), "/v1/message:send"},
		{"v03 StreamMessage", NewPathBuilder("/v1"), NewPathBuilder("/v1").StreamMessage(), "/v1/message:stream"},
		{"v03 GetTask", NewPathBuilder("/v1"), NewPathBuilder("/v1").GetTask("t1"), "/v1/tasks/t1"},
		{"v03 CancelTask", NewPathBuilder("/v1"), NewPathBuilder("/v1").CancelTask("t1"), "/v1/tasks/t1:cancel"},
		{"v03 SubscribeTask", NewPathBuilder("/v1"), NewPathBuilder("/v1").SubscribeTask("t1"), "/v1/tasks/t1:subscribe"},
		{"v03 CreatePushConfig", NewPathBuilder("/v1"), NewPathBuilder("/v1").CreatePushConfig("t1"), "/v1/tasks/t1/pushNotificationConfigs"},
		{"v03 GetPushConfig", NewPathBuilder("/v1"), NewPathBuilder("/v1").GetPushConfig("t1", "c1"), "/v1/tasks/t1/pushNotificationConfigs/c1"},
		{"v03 ListPushConfigs", NewPathBuilder("/v1"), NewPathBuilder("/v1").ListPushConfigs("t1"), "/v1/tasks/t1/pushNotificationConfigs"},
		{"v03 DeletePushConfig", NewPathBuilder("/v1"), NewPathBuilder("/v1").DeletePushConfig("t1", "c1"), "/v1/tasks/t1/pushNotificationConfigs/c1"},
		{"v03 GetExtendedAgentCard", NewPathBuilder("/v1"), NewPathBuilder("/v1").GetExtendedAgentCard(), "/v1/extendedAgentCard"},
		{"v03 TaskActionRoute", NewPathBuilder("/v1"), NewPathBuilder("/v1").TaskActionRoute(), "/v1/tasks/{idAndAction}"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.got != tc.want {
				t.Fatalf("PathBuilder path = %q, want %q", tc.got, tc.want)
			}
		})
	}
}

// v03PathPrefix is duplicated from a2acompat/a2av0 to avoid an import cycle;
// this ensures the compat client/server default matches the A2A v0.3 REST spec.
const v03PathPrefix = "/v1"

func TestPathBuilder_V03SendMessagePathMatchesSpec(t *testing.T) {
	t.Parallel()
	got := NewPathBuilder(v03PathPrefix).SendMessage()
	want := "/v1/message:send"
	if got != want {
		t.Fatalf("v0.3 SendMessage path = %q, want %q", got, want)
	}
}

func TestRESTError_RoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		inputError     *a2a.Error
		taskID         a2a.TaskID
		typedDetails   []*errordetails.Typed
		wantHTTPStatus int
		wantGRPCStatus string
		want           *a2a.Error
	}{
		{
			name: "TaskNotFound with details and metadata",
			inputError: a2a.NewError(a2a.ErrTaskNotFound, "not found").WithErrorInfoMeta(map[string]string{
				"foo": "bar",
			}).WithDetails(map[string]any{
				"num": float64(123),
			}),
			wantHTTPStatus: http.StatusNotFound,
			wantGRPCStatus: "NOT_FOUND",
			want: &a2a.Error{
				Err:     a2a.ErrTaskNotFound,
				Message: "not found",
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
			wantHTTPStatus: http.StatusBadRequest,
			wantGRPCStatus: "INVALID_ARGUMENT",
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
			wantHTTPStatus: http.StatusBadRequest,
			wantGRPCStatus: "INVALID_ARGUMENT",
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
			wantHTTPStatus: http.StatusBadRequest,
			wantGRPCStatus: "FAILED_PRECONDITION",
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
			name:           "InvalidRequest without extra details",
			inputError:     a2a.NewError(a2a.ErrInvalidRequest, "invalid request"),
			wantHTTPStatus: http.StatusBadRequest,
			wantGRPCStatus: "INVALID_ARGUMENT",
			want:           errorWithErrorInfo(t, "invalid request", a2a.ErrInvalidRequest, "INVALID_REQUEST"),
		},
		{
			name: "MethodNotFound with details only",
			inputError: a2a.NewError(a2a.ErrMethodNotFound, "method not found").WithDetails(map[string]any{
				"num": float64(123),
			}),
			wantHTTPStatus: http.StatusNotImplemented,
			wantGRPCStatus: "UNIMPLEMENTED",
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
			wantHTTPStatus: http.StatusInternalServerError,
			wantGRPCStatus: "INTERNAL",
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
			wantHTTPStatus: http.StatusBadRequest,
			wantGRPCStatus: "FAILED_PRECONDITION",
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
			name:           "PushNotificationNotSupported with task id",
			inputError:     a2a.NewError(a2a.ErrPushNotificationNotSupported, "push notification not supported"),
			taskID:         a2a.TaskID("task-id"),
			wantHTTPStatus: http.StatusBadRequest,
			wantGRPCStatus: "FAILED_PRECONDITION",
			want: &a2a.Error{
				Err:     a2a.ErrPushNotificationNotSupported,
				Message: "push notification not supported",
				TypedDetails: []*errordetails.Typed{
					errordetails.NewErrorInfo("PUSH_NOTIFICATION_NOT_SUPPORTED", a2a.ProtocolDomain, map[string]string{
						"taskId": "task-id",
					}),
				},
			},
		},
		{
			name:           "UnsupportedOperation",
			inputError:     a2a.NewError(a2a.ErrUnsupportedOperation, "unsupported operation"),
			wantHTTPStatus: http.StatusBadRequest,
			wantGRPCStatus: "FAILED_PRECONDITION",
			want:           errorWithErrorInfo(t, "unsupported operation", a2a.ErrUnsupportedOperation, "UNSUPPORTED_OPERATION"),
		},
		{
			name:           "UnsupportedContentType",
			inputError:     a2a.NewError(a2a.ErrUnsupportedContentType, "unsupported content type"),
			wantHTTPStatus: http.StatusBadRequest,
			wantGRPCStatus: "INVALID_ARGUMENT",
			want:           errorWithErrorInfo(t, "unsupported content type", a2a.ErrUnsupportedContentType, "CONTENT_TYPE_NOT_SUPPORTED"),
		},
		{
			name:           "InvalidAgentResponse",
			inputError:     a2a.NewError(a2a.ErrInvalidAgentResponse, "invalid agent response"),
			wantHTTPStatus: http.StatusInternalServerError,
			wantGRPCStatus: "INTERNAL",
			want:           errorWithErrorInfo(t, "invalid agent response", a2a.ErrInvalidAgentResponse, "INVALID_AGENT_RESPONSE"),
		},
		{
			name:           "ExtendedCardNotConfigured",
			inputError:     a2a.NewError(a2a.ErrExtendedCardNotConfigured, "extended card not configured"),
			wantHTTPStatus: http.StatusBadRequest,
			wantGRPCStatus: "FAILED_PRECONDITION",
			want:           errorWithErrorInfo(t, "extended card not configured", a2a.ErrExtendedCardNotConfigured, "EXTENDED_AGENT_CARD_NOT_CONFIGURED"),
		},
		{
			name:           "VersionNotSupported",
			inputError:     a2a.NewError(a2a.ErrVersionNotSupported, "version not supported"),
			wantHTTPStatus: http.StatusBadRequest,
			wantGRPCStatus: "FAILED_PRECONDITION",
			want:           errorWithErrorInfo(t, "version not supported", a2a.ErrVersionNotSupported, "VERSION_NOT_SUPPORTED"),
		},
		{
			name:           "Unauthenticated",
			inputError:     a2a.NewError(a2a.ErrUnauthenticated, "unauthenticated"),
			wantHTTPStatus: http.StatusUnauthorized,
			wantGRPCStatus: "UNAUTHENTICATED",
			want:           errorWithErrorInfo(t, "unauthenticated", a2a.ErrUnauthenticated, "UNAUTHENTICATED"),
		},
		{
			name:           "Unauthorized",
			inputError:     a2a.NewError(a2a.ErrUnauthorized, "unauthorized"),
			wantHTTPStatus: http.StatusForbidden,
			wantGRPCStatus: "PERMISSION_DENIED",
			want:           errorWithErrorInfo(t, "unauthorized", a2a.ErrUnauthorized, "UNAUTHORIZED"),
		},
		{
			name:           "TaskGenerationMismatch",
			inputError:     a2a.NewError(a2a.ErrTaskGenerationMismatch, "task generation mismatch"),
			wantHTTPStatus: http.StatusConflict,
			wantGRPCStatus: "ABORTED",
			want:           errorWithErrorInfo(t, "task generation mismatch", a2a.ErrTaskGenerationMismatch, "TASK_GENERATION_MISMATCH"),
		},
		{
			name:           "Unavailable",
			inputError:     a2a.NewError(a2a.ErrUnavailable, "unavailable"),
			wantHTTPStatus: http.StatusServiceUnavailable,
			wantGRPCStatus: "UNAVAILABLE",
			want:           errorWithErrorInfo(t, "unavailable", a2a.ErrUnavailable, "UNAVAILABLE"),
		},
		{
			name:           "InternalError",
			inputError:     a2a.NewError(a2a.ErrInternalError, "internal error"),
			wantHTTPStatus: http.StatusInternalServerError,
			wantGRPCStatus: "INTERNAL",
			want:           errorWithErrorInfo(t, "internal error", a2a.ErrInternalError, "INTERNAL_ERROR"),
		},
		{
			name:           "UnknownError roundtrips to Internal",
			inputError:     a2a.NewError(errors.New("unknown error"), "unknown error"),
			wantHTTPStatus: http.StatusInternalServerError,
			wantGRPCStatus: "INTERNAL",
			want:           errorWithErrorInfo(t, "unknown error", a2a.ErrInternalError, "INTERNAL_ERROR"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if tc.typedDetails != nil {
				tc.inputError.TypedDetails = append(tc.inputError.TypedDetails, tc.typedDetails...)
			}

			restErr := ToRESTError(tc.inputError, tc.taskID)
			if restErr.HTTPStatus() != tc.wantHTTPStatus {
				t.Fatalf("ToRESTError() HTTPStatus = %v, want %v", restErr.HTTPStatus(), tc.wantHTTPStatus)
			}
			if restErr.Err.Code != tc.wantHTTPStatus {
				t.Fatalf("ToRESTError() Err.Code = %v, want %v", restErr.Err.Code, tc.wantHTTPStatus)
			}
			if restErr.Err.Status != tc.wantGRPCStatus {
				t.Fatalf("ToRESTError() Err.Status = %v, want %v", restErr.Err.Status, tc.wantGRPCStatus)
			}

			jsonBytes, err := json.Marshal(restErr)
			if err != nil {
				t.Fatalf("json.Marshal() = %v, want nil", err)
			}
			var unmarshalled Error
			if err := json.Unmarshal(jsonBytes, &unmarshalled); err != nil {
				t.Fatalf("json.Unmarshal() = %v, want nil", err)
			}

			restResp := toHTTPResponse(t, &unmarshalled)
			back := FromRESTError(restResp)

			var a2aBack *a2a.Error
			if !errors.As(back, &a2aBack) {
				t.Fatalf("Expected *a2a.Error")
			}
			if diff := cmp.Diff(*tc.want, *a2aBack,
				cmpopts.EquateErrors(),
				// ServiceParams holds the response headers, covered by TestFromRESTErrorServiceParams.
				cmpopts.IgnoreFields(a2a.Error{}, "ServiceParams"),
				cmpopts.IgnoreMapEntries(func(k string, _ string) bool {
					return k == "timestamp"
				}),
			); diff != "" {
				t.Fatalf("Round-trip error mismatch (+got, -want):\n%s", diff)
			}
		})
	}
}

func TestFromRESTErrorEdgeCases(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		contentType  string
		responseBody string
		wantError    error
		wantMessage  string
	}{
		{
			name:         "Invalid Content-Type",
			contentType:  "text/plain",
			responseBody: `not json`,
			wantError:    a2a.ErrServerError,
		},
		{
			name:         "Invalid JSON without status falls back to server error",
			contentType:  "application/json",
			responseBody: `not json`,
			wantError:    a2a.ErrServerError,
			wantMessage:  "not json",
		},
		{
			name:         "application/a2a+json is decoded",
			contentType:  "application/a2a+json",
			responseBody: `{"error":{"code":404,"status":"NOT_FOUND","message":"no such task","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TASK_NOT_FOUND","domain":"a2a-protocol.org"}]}}`,
			wantError:    a2a.ErrTaskNotFound,
			wantMessage:  "no such task",
		},
		{
			name:         "application/json with parameters is decoded",
			contentType:  "application/json; charset=utf-8",
			responseBody: `{"error":{"code":404,"status":"NOT_FOUND","message":"no such task","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TASK_NOT_FOUND","domain":"a2a-protocol.org"}]}}`,
			wantError:    a2a.ErrTaskNotFound,
		},
		{
			name:         "Trailing data after error body",
			contentType:  "application/json",
			responseBody: makeStatusBody(t, 400, "INVALID_ARGUMENT", "bad request", "INVALID_PARAMS") + "TRAILING_GARBAGE",
			wantError:    a2a.ErrParseError,
			wantMessage:  utils.ErrTrailingData.Error(),
		},
		{
			name:         "Concatenated error bodies",
			contentType:  "application/json",
			responseBody: makeStatusBody(t, 400, "INVALID_ARGUMENT", "bad request", "INVALID_PARAMS") + makeStatusBody(t, 400, "INVALID_ARGUMENT", "bad request", "INVALID_PARAMS"),
			wantError:    a2a.ErrParseError,
			wantMessage:  utils.ErrTrailingData.Error(),
		},
		{
			name:         "Trailing whitespace after error body",
			contentType:  "application/json",
			responseBody: makeStatusBody(t, 400, "INVALID_ARGUMENT", "bad request", "INVALID_PARAMS") + "\n\t ",
			wantError:    a2a.ErrInvalidParams,
			wantMessage:  "bad request",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			resp := &http.Response{
				Header: http.Header{"Content-Type": []string{tt.contentType}},
				Body:   io.NopCloser(bytes.NewBufferString(tt.responseBody)),
			}

			gotErr := FromRESTError(resp)

			if !errors.Is(gotErr, tt.wantError) {
				t.Fatalf("FromRESTError() error = %v, want %v", gotErr, tt.wantError)
			}

			if tt.wantMessage != "" {
				if !strings.Contains(gotErr.Error(), tt.wantMessage) {
					t.Fatalf("FromRESTError() error message %q does not contain %q", gotErr.Error(), tt.wantMessage)
				}
			}
		})
	}
}

func TestFromRESTErrorHTTPStatusFallback(t *testing.T) {
	t.Parallel()

	a2aBody := `{"error":{"code":404,"status":"NOT_FOUND","message":"no such task","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TASK_NOT_FOUND","domain":"a2a-protocol.org"}]}}`

	tests := []struct {
		name         string
		statusCode   int
		contentType  string
		responseBody string
		wantError    error
		wantMessage  string
	}{
		{
			name:         "401 with OAuth error object",
			statusCode:   http.StatusUnauthorized,
			contentType:  "application/json",
			responseBody: `{"error":"invalid_token"}`,
			wantError:    a2a.ErrUnauthenticated,
			wantMessage:  "invalid_token",
		},
		{
			name:         "502 with JSON string",
			statusCode:   http.StatusBadGateway,
			contentType:  "application/json",
			responseBody: `"Bad Gateway"`,
			wantError:    a2a.ErrServerError,
			wantMessage:  "Bad Gateway",
		},
		{
			name:         "401 with HTML body",
			statusCode:   http.StatusUnauthorized,
			contentType:  "text/html; charset=utf-8",
			responseBody: `<html><body>Please sign in</body></html>`,
			wantError:    a2a.ErrUnauthenticated,
			wantMessage:  "Please sign in",
		},
		{
			name:         "404 with text body",
			statusCode:   http.StatusNotFound,
			contentType:  "text/plain",
			responseBody: "page not found",
			wantError:    a2a.ErrMethodNotFound,
			wantMessage:  "page not found",
		},
		{
			name:         "403 with JSON array",
			statusCode:   http.StatusForbidden,
			contentType:  "application/json",
			responseBody: `["forbidden"]`,
			wantError:    a2a.ErrUnauthorized,
			wantMessage:  "forbidden",
		},
		{
			name:         "503 with null body",
			statusCode:   http.StatusServiceUnavailable,
			contentType:  "application/json",
			responseBody: `null`,
			wantError:    a2a.ErrServerError,
		},
		{
			name:         "500 with JSON object without error field",
			statusCode:   http.StatusInternalServerError,
			contentType:  "application/json",
			responseBody: `{"message":"boom"}`,
			wantError:    a2a.ErrServerError,
			wantMessage:  "boom",
		},
		{
			name:         "502 with empty body",
			statusCode:   http.StatusBadGateway,
			contentType:  "",
			responseBody: "",
			wantError:    a2a.ErrServerError,
			wantMessage:  "502",
		},
		{
			name:         "valid A2A error body is still mapped by reason",
			statusCode:   http.StatusNotFound,
			contentType:  "application/json",
			responseBody: a2aBody,
			wantError:    a2a.ErrTaskNotFound,
			wantMessage:  "no such task",
		},
		{
			name:         "valid A2A error body with a2a+json content type is still mapped by reason",
			statusCode:   http.StatusNotFound,
			contentType:  "application/a2a+json",
			responseBody: a2aBody,
			wantError:    a2a.ErrTaskNotFound,
			wantMessage:  "no such task",
		},
		{
			name:         "405 with text body",
			statusCode:   http.StatusMethodNotAllowed,
			contentType:  "text/plain",
			responseBody: "Method Not Allowed",
			wantError:    a2a.ErrMethodNotFound,
			wantMessage:  "Method Not Allowed",
		},
		{
			name:         "501 with text body",
			statusCode:   http.StatusNotImplemented,
			contentType:  "text/plain",
			responseBody: "not implemented",
			wantError:    a2a.ErrMethodNotFound,
			wantMessage:  "not implemented",
		},
		{
			name:         "401 with Google gateway status body",
			statusCode:   http.StatusUnauthorized,
			contentType:  "application/json",
			responseBody: `{"error":{"code":401,"status":"UNAUTHENTICATED","message":"Jwt is missing"}}`,
			wantError:    a2a.ErrUnauthenticated,
			wantMessage:  "Jwt is missing",
		},
		{
			name:         "403 with Google gateway status body and non-A2A ErrorInfo",
			statusCode:   http.StatusForbidden,
			contentType:  "application/json",
			responseBody: `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"denied","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"IAM_PERMISSION_DENIED","domain":"googleapis.com"}]}}`,
			wantError:    a2a.ErrUnauthorized,
			wantMessage:  "denied",
		},
		{
			name:         "500 with Google status body without ErrorInfo",
			statusCode:   http.StatusInternalServerError,
			contentType:  "application/json",
			responseBody: `{"error":{"code":500,"status":"INTERNAL","message":"boom"}}`,
			wantError:    a2a.ErrInternalError,
			wantMessage:  "boom",
		},
		{
			name:         "valid A2A error body is not remapped by HTTP status",
			statusCode:   http.StatusUnauthorized,
			contentType:  "application/json",
			responseBody: a2aBody,
			wantError:    a2a.ErrTaskNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			resp := &http.Response{
				StatusCode: tt.statusCode,
				Header:     http.Header{"Content-Type": []string{tt.contentType}},
				Body:       io.NopCloser(bytes.NewBufferString(tt.responseBody)),
			}

			gotErr := FromRESTError(resp)

			if !errors.Is(gotErr, tt.wantError) {
				t.Fatalf("FromRESTError() error = %v, want %v", gotErr, tt.wantError)
			}
			if errors.Is(gotErr, a2a.ErrParseError) {
				t.Fatalf("FromRESTError() error = %v, want no %v", gotErr, a2a.ErrParseError)
			}
			if tt.wantMessage != "" && !strings.Contains(gotErr.Error(), tt.wantMessage) {
				t.Fatalf("FromRESTError() error message %q does not contain %q", gotErr.Error(), tt.wantMessage)
			}
		})
	}
}

func TestFromRESTErrorServiceParams(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		statusCode   int
		contentType  string
		responseBody string
		wantError    error
	}{
		{
			name:         "google.rpc.Status body",
			statusCode:   http.StatusUnauthorized,
			contentType:  "application/json",
			responseBody: makeStatusBody(t, 401, "UNAUTHENTICATED", "token expired", "UNAUTHENTICATED"),
			wantError:    a2a.ErrUnauthenticated,
		},
		{
			name:         "plain text body",
			statusCode:   http.StatusUnauthorized,
			contentType:  "text/plain",
			responseBody: "unauthorized",
			wantError:    a2a.ErrUnauthenticated,
		},
		{
			name:         "trailing data after error body",
			statusCode:   http.StatusBadRequest,
			contentType:  "application/json",
			responseBody: makeStatusBody(t, 400, "INVALID_ARGUMENT", "bad request", "INVALID_PARAMS") + "TRAILING_GARBAGE",
			wantError:    a2a.ErrParseError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			resp := &http.Response{
				StatusCode: tt.statusCode,
				Header: http.Header{
					"Content-Type":     []string{tt.contentType},
					"Www-Authenticate": []string{`Bearer resource_metadata="x"`},
				},
				Body: io.NopCloser(bytes.NewBufferString(tt.responseBody)),
			}

			gotErr := FromRESTError(resp)

			if !errors.Is(gotErr, tt.wantError) {
				t.Fatalf("FromRESTError() error = %v, want %v", gotErr, tt.wantError)
			}
			var a2aErr *a2a.Error
			if !errors.As(gotErr, &a2aErr) {
				t.Fatalf("FromRESTError() error = %T, want *a2a.Error", gotErr)
			}
			want := map[string][]string{
				"content-type":     {tt.contentType},
				"www-authenticate": {`Bearer resource_metadata="x"`},
			}
			if diff := cmp.Diff(want, a2aErr.ServiceParams); diff != "" {
				t.Fatalf("FromRESTError() ServiceParams wrong (-want +got):\n%s", diff)
			}
			resp.Header.Set("Www-Authenticate", "changed")
			if got := a2aErr.ServiceParams["www-authenticate"][0]; got != `Bearer resource_metadata="x"` {
				t.Fatalf("FromRESTError() ServiceParams share values with the response headers, got %q", got)
			}
		})
	}
}

func TestFromRESTErrorTruncatesLongBody(t *testing.T) {
	t.Parallel()

	resp := &http.Response{
		StatusCode: http.StatusBadGateway,
		Header:     http.Header{"Content-Type": []string{"text/html"}},
		Body:       io.NopCloser(strings.NewReader(strings.Repeat("x", 100000))),
	}

	gotErr := FromRESTError(resp)

	if !errors.Is(gotErr, a2a.ErrServerError) {
		t.Fatalf("FromRESTError() error = %v, want %v", gotErr, a2a.ErrServerError)
	}
	if len(gotErr.Error()) > 5000 {
		t.Fatalf("len(FromRESTError().Error()) = %d, want <= 5000", len(gotErr.Error()))
	}
}

func TestFromRESTErrorTruncatesOnRuneBoundary(t *testing.T) {
	t.Parallel()

	resp := &http.Response{
		StatusCode: http.StatusBadGateway,
		Header:     http.Header{"Content-Type": []string{"text/plain"}},
		Body:       io.NopCloser(strings.NewReader("x" + strings.Repeat("é", 4096))),
	}

	gotErr := FromRESTError(resp)

	if !utf8.ValidString(gotErr.Error()) {
		t.Fatalf("FromRESTError() error = %q, want valid UTF-8", gotErr.Error())
	}
	if !strings.HasSuffix(gotErr.Error(), "é...") {
		t.Fatalf("FromRESTError() error = %q, want suffix %q", gotErr.Error(), "é...")
	}
}

func TestFromRESTErrorLargeA2ABody(t *testing.T) {
	t.Parallel()

	body := makeStatusBody(t, 400, "INVALID_ARGUMENT", strings.Repeat("m", 20000), "INVALID_PARAMS")
	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	gotErr := FromRESTError(resp)

	if !errors.Is(gotErr, a2a.ErrInvalidParams) {
		t.Fatalf("FromRESTError() error = %v, want %v", gotErr, a2a.ErrInvalidParams)
	}
}

func TestToRESTErrorEdgeCases(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		err     error
		want    *Error
		wantNil bool
	}{
		{
			name:    "nil error",
			err:     nil,
			wantNil: true,
		},
		{
			name: "plain sentinel error",
			err:  a2a.ErrTaskNotFound,
			want: &Error{httpStatus: http.StatusNotFound, Err: StatusError{Code: http.StatusNotFound, Status: "NOT_FOUND", Message: "task not found"}},
		},
		{
			name: "wrapped sentinel error",
			err:  fmt.Errorf("wrapping: %w", a2a.ErrParseError),
			want: &Error{httpStatus: http.StatusBadRequest, Err: StatusError{Code: http.StatusBadRequest, Status: "INVALID_ARGUMENT", Message: "wrapping: parse error"}},
		},
		{
			name: "context canceled",
			err:  context.Canceled,
			want: &Error{httpStatus: 499, Err: StatusError{Code: 499, Status: "CANCELLED", Message: "context canceled"}},
		},
		{
			name: "context deadline exceeded",
			err:  context.DeadlineExceeded,
			want: &Error{httpStatus: http.StatusGatewayTimeout, Err: StatusError{Code: http.StatusGatewayTimeout, Status: "DEADLINE_EXCEEDED", Message: "context deadline exceeded"}},
		},
		{
			name: "unknown error",
			err:  errors.New("some unknown error"),
			want: &Error{httpStatus: http.StatusInternalServerError, Err: StatusError{Code: http.StatusInternalServerError, Status: "INTERNAL", Message: "some unknown error"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := ToRESTError(tt.err, "")
			if tt.wantNil {
				if got != nil {
					t.Fatalf("ToRESTError() = %v, want nil", got)
				}
				return
			}

			if got.HTTPStatus() != tt.want.HTTPStatus() {
				t.Fatalf("ToRESTError() HTTPStatus() = %v, want %v", got.HTTPStatus(), tt.want.HTTPStatus())
			}
			if got.Err.Code != tt.want.Err.Code {
				t.Fatalf("ToRESTError() Err.Code = %v, want %v", got.Err.Code, tt.want.Err.Code)
			}
			if got.Err.Status != tt.want.Err.Status {
				t.Fatalf("ToRESTError() Err.Status = %v, want %v", got.Err.Status, tt.want.Err.Status)
			}
			if got.Err.Message != tt.want.Err.Message {
				t.Fatalf("ToRESTError() Err.Message = %v, want %v", got.Err.Message, tt.want.Err.Message)
			}
		})
	}
}

func TestParseStreamResponse(t *testing.T) {
	t.Parallel()

	t.Run("task event", func(t *testing.T) {
		data := []byte(`{"task":{"id":"task-123","contextId":"ctx-123","status":{"state":"TASK_STATE_WORKING"}}}`)
		event, err := ParseStreamResponse(t.Context(), data)
		if err != nil {
			t.Fatalf("ParseStreamResponse() error = %v, want nil", err)
		}
		task, ok := event.(*a2a.Task)
		if !ok {
			t.Fatalf("got event type %T, want *a2a.Task", event)
		}
		if task.ID != "task-123" {
			t.Fatalf("got task ID %s, want task-123", task.ID)
		}
	})

	t.Run("message event", func(t *testing.T) {
		data := []byte(`{"message":{"messageId":"msg-1","role":"ROLE_AGENT","parts":[{"text":"hi"}]}}`)
		event, err := ParseStreamResponse(t.Context(), data)
		if err != nil {
			t.Fatalf("ParseStreamResponse() error = %v, want nil", err)
		}
		if _, ok := event.(*a2a.Message); !ok {
			t.Fatalf("got event type %T, want *a2a.Message", event)
		}
	})

	t.Run("status update event", func(t *testing.T) {
		data := []byte(`{"statusUpdate":{"taskId":"task-123","contextId":"ctx-123","final":false,"status":{"state":"TASK_STATE_COMPLETED"}}}`)
		event, err := ParseStreamResponse(t.Context(), data)
		if err != nil {
			t.Fatalf("ParseStreamResponse() error = %v, want nil", err)
		}
		if _, ok := event.(*a2a.TaskStatusUpdateEvent); !ok {
			t.Fatalf("got event type %T, want *a2a.TaskStatusUpdateEvent", event)
		}
	})

	t.Run("artifact update event", func(t *testing.T) {
		data := []byte(`{"artifactUpdate":{"taskId":"task-123","contextId":"ctx-123","artifact":{"artifactId":"art-1","parts":[{"text":"x"}]}}}`)
		event, err := ParseStreamResponse(t.Context(), data)
		if err != nil {
			t.Fatalf("ParseStreamResponse() error = %v, want nil", err)
		}
		if _, ok := event.(*a2a.TaskArtifactUpdateEvent); !ok {
			t.Fatalf("got event type %T, want *a2a.TaskArtifactUpdateEvent", event)
		}
	})

	t.Run("message update event", func(t *testing.T) {
		data := []byte(`{"messageUpdate":{"taskId":"task-123","contextId":"ctx-123","message":{"messageId":"m1","role":"ROLE_USER","parts":[{"text":"hi"}]}}}`)
		event, err := ParseStreamResponse(t.Context(), data)
		if err != nil {
			t.Fatalf("ParseStreamResponse() error = %v, want nil", err)
		}
		if _, ok := event.(*a2a.TaskMessageUpdateEvent); !ok {
			t.Fatalf("got event type %T, want *a2a.TaskMessageUpdateEvent", event)
		}
	})

	t.Run("error event", func(t *testing.T) {
		data := []byte(makeStatusBody(t, 400, "INVALID_ARGUMENT", "bad request", "INVALID_REQUEST"))
		event, err := ParseStreamResponse(t.Context(), data)
		if event != nil {
			t.Fatalf("got event %v, want nil", event)
		}
		if !errors.Is(err, a2a.ErrInvalidRequest) {
			t.Fatalf("got error %v, want %v", err, a2a.ErrInvalidRequest)
		}
		if got := ParseStreamError(data); got != nil {
			t.Fatalf("ParseStreamError() = %v, want nil", got)
		}
	})

	t.Run("multiple discriminators", func(t *testing.T) {
		data := []byte(`{"task":{"id":"t1","contextId":"c1","status":{"state":"TASK_STATE_WORKING"}},"message":{"messageId":"m1","role":"ROLE_AGENT","parts":[{"text":"hi"}]}}`)
		event, err := ParseStreamResponse(t.Context(), data)
		if event != nil {
			t.Fatalf("got event %v, want nil", event)
		}
		if err == nil {
			t.Fatal("ParseStreamResponse() returned nil error, want error")
		}
	})

	t.Run("invalid JSON", func(t *testing.T) {
		event, err := ParseStreamResponse(t.Context(), []byte(`not json`))
		if event != nil {
			t.Fatalf("got event %v, want nil", event)
		}
		if err == nil {
			t.Fatal("ParseStreamResponse() returned nil error, want error")
		}
	})
}

func TestParseStreamError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		json string
		want *a2a.StreamError
	}{
		{
			name: "unavailable",
			json: `{"error":{"taskId":"t1","code":"UNAVAILABLE","message":"busy","referenceId":"m1","metadata":{"k":"v"}}}`,
			want: &a2a.StreamError{TaskID: "t1", Err: a2a.ErrUnavailable, Message: "busy", ReferenceID: "m1", Metadata: map[string]any{"k": "v"}},
		},
		{
			name: "invalid params",
			json: `{"error":{"code":"INVALID_ARGUMENT","message":"invalid params","referenceId":"m1"}}`,
			want: &a2a.StreamError{Err: a2a.ErrInvalidParams, Message: "invalid params", ReferenceID: "m1"},
		},
		{
			name: "unsupported operation",
			json: `{"error":{"code":"FAILED_PRECONDITION","message":"unsupported","referenceId":"a1"}}`,
			want: &a2a.StreamError{Err: a2a.ErrUnsupportedOperation, Message: "unsupported", ReferenceID: "a1"},
		},
		{
			name: "unknown error",
			json: `{"error":{"code":"INTERNAL","message":"boom"}}`,
			want: &a2a.StreamError{Err: a2a.ErrInternalError, Message: "boom"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := []byte(tc.json)
			event, err := ParseStreamResponse(t.Context(), data)
			if err != nil {
				t.Fatalf("ParseStreamResponse() error = %v, want nil", err)
			}
			opts := cmp.Comparer(func(a, b error) bool { return a == b })
			if diff := cmp.Diff(tc.want, event, opts); diff != "" {
				t.Fatalf("ParseStreamResponse() wrong result (-want +got) diff = %s", diff)
			}
			if diff := cmp.Diff(tc.want, ParseStreamError(data), opts); diff != "" {
				t.Fatalf("ParseStreamError() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func toHTTPResponse(t *testing.T, restErr *Error) *http.Response {
	t.Helper()
	body, err := json.Marshal(restErr)
	if err != nil {
		t.Fatalf("failed to marshal RESTError: %v", err)
	}
	return &http.Response{
		StatusCode: restErr.HTTPStatus(),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewBuffer(body)),
	}
}

func makeStatusBody(t *testing.T, code int, status, message, reason string) string {
	t.Helper()
	return fmt.Sprintf(`{
		"error": {
			"code": %d,
			"status": %q,
			"message": %s,
			"details": [
				{
					"@type": "type.googleapis.com/google.rpc.ErrorInfo",
					"reason": %q,
					"domain": "a2a-protocol.org"
				}
			]
		}
	}`, code, status, mustJSON(t, message), reason)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("failed to marshal: %v", err)
	}
	return string(b)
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

func TestFromRESTErrorTransportCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		statusCode  int
		contentType string
		body        string
		wantCode    string
	}{
		{name: "plain HTTP 503", statusCode: http.StatusServiceUnavailable, contentType: "text/plain", body: "unavailable", wantCode: "503"},
		{name: "gateway JSON without A2A ErrorInfo", statusCode: http.StatusUnauthorized, contentType: ContentJSON, body: `{"error":{"code":401,"message":"denied"}}`, wantCode: "401"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp := &http.Response{
				StatusCode: tc.statusCode,
				Header:     http.Header{"Content-Type": {tc.contentType}},
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}
			var a2aErr *a2a.Error
			if got := FromRESTError(resp); !errors.As(got, &a2aErr) || a2aErr.TransportCode != tc.wantCode {
				t.Fatalf("FromRESTError() TransportCode = %q, want %q", a2aErr.TransportCode, tc.wantCode)
			}
		})
	}
}

func TestParseStreamResponse_UnknownPayload(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		data          string
		wantErr       string
		wantErrPrefix string
	}{
		{name: "unknown object", data: `{"futureEvent":{"taskId":"t1"}}`},
		{name: "unknown zero", data: `{"futureEvent":0}`},
		{name: "unknown false", data: `{"futureEvent":false}`},
		{name: "unknown array", data: `{"futureEvent":[1,2]}`},
		{name: "unknown string", data: `{"foo":"bar"}`},
		{name: "unknown empty object", data: `{"futureEvent":{}}`},
		{
			name: "unknown with extra fields",
			data: `{"futureEvent":{},"metadata":{},"optional":null}`,
		},
		{
			name:    "empty object",
			data:    `{}`,
			wantErr: "stream response has no payload",
		},
		{
			name:    "null wrapper",
			data:    `null`,
			wantErr: "stream response has no payload",
		},
		{
			name:    "unknown null",
			data:    `{"futureEvent":null}`,
			wantErr: "stream response has no payload",
		},
		{
			name: "all known fields null",
			data: `{"task":null,"message":null,"statusUpdate":null,` +
				`"artifactUpdate":null,"error":null}`,
			wantErr: "stream response has no payload",
		},
		{
			name: "known null with unknown",
			data: `{"task":null,"futureEvent":{}}`,
		},
		{
			name: "case insensitive known null with unknown",
			data: `{"TASK":null,"futureEvent":{}}`,
		},
		{
			name: "unicode case insensitive known null with unknown",
			data: `{"taſk":null,"futureEvent":{}}`,
		},
		{
			name:    "case insensitive null fields",
			data:    `{"StatusUpdate":null,"ſtatusUpdate":null}`,
			wantErr: "stream response has no payload",
		},
		{
			name:          "malformed known with unknown",
			data:          `{"statusUpdate":{"status":42},"futureEvent":{}}`,
			wantErrPrefix: "failed to unmarshal stream response: ",
		},
		{
			name:          "invalid JSON",
			data:          `{"futureEvent":`,
			wantErrPrefix: "failed to unmarshal stream response: ",
		},
		{
			name:          "trailing JSON",
			data:          `{"futureEvent":{}} {}`,
			wantErrPrefix: "failed to unmarshal stream response: ",
		},
		{
			name:          "non-object array",
			data:          `[]`,
			wantErrPrefix: "failed to unmarshal stream response: ",
		},
		{
			name:          "non-object number",
			data:          `42`,
			wantErrPrefix: "failed to unmarshal stream response: ",
		},
		{
			name:          "non-object string",
			data:          `"futureEvent"`,
			wantErrPrefix: "failed to unmarshal stream response: ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			event, err := ParseStreamResponse(t.Context(), []byte(tt.data))
			switch {
			case tt.wantErr != "":
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("ParseStreamResponse() error = %v, want %q", err, tt.wantErr)
				}
			case tt.wantErrPrefix != "":
				if err == nil || !strings.HasPrefix(err.Error(), tt.wantErrPrefix) {
					t.Fatalf("ParseStreamResponse() error = %v, want prefix %q", err, tt.wantErrPrefix)
				}
			default:
				if err != nil {
					t.Fatalf("ParseStreamResponse() error = %v, want nil", err)
				}
			}
			if event != nil {
				t.Fatalf("ParseStreamResponse() = %v, want nil", event)
			}
		})
	}
}
