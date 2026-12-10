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
	"errors"
	"slices"

	"github.com/a2aproject/a2a-go/v2/errordetails"
)

// https://a2a-protocol.org/latest/specification/#332-error-handling
var (
	// ErrParseError indicates that server received payload that was not well-formed.
	ErrParseError = errors.New("parse error")

	// ErrInvalidRequest indicates that server received a well-formed payload which was not a valid request.
	ErrInvalidRequest = errors.New("invalid request")

	// ErrMethodNotFound indicates that a method does not exist or is not supported.
	ErrMethodNotFound = errors.New("method not found")

	// ErrInvalidParams indicates that params provided for the method were invalid (e.g., wrong type, missing required field).
	ErrInvalidParams = errors.New("invalid params")

	// ErrInternalError indicates an unexpected error occurred on the server during processing.
	ErrInternalError = errors.New("internal error")

	// ErrServerError reserved for implementation-defined server-errors.
	ErrServerError = errors.New("server error")

	// ErrTaskNotFound indicates that a task with the provided ID was not found.
	ErrTaskNotFound = errors.New("task not found")

	// ErrTaskNotCancelable indicates that the task was in a state where it could not be canceled.
	ErrTaskNotCancelable = errors.New("task cannot be canceled")

	// ErrPushNotificationNotSupported indicates that the agent does not support push notifications.
	ErrPushNotificationNotSupported = errors.New("push notification not supported")

	// ErrUnsupportedOperation indicates that the requested operation is not supported by the agent.
	ErrUnsupportedOperation = errors.New("this operation is not supported")

	// ErrUnsupportedContentType indicates an incompatibility between the requested
	// content types and the agent's capabilities.
	ErrUnsupportedContentType = errors.New("incompatible content types")

	// ErrInvalidAgentResponse indicates that the agent returned a response that
	// does not conform to the specification for the current method.
	ErrInvalidAgentResponse = errors.New("invalid agent response")

	// ErrExtendedCardNotConfigured indicates that the agent does not have an Authenticated
	// Extended Card configured.
	ErrExtendedCardNotConfigured = errors.New("extended card not configured")

	// ErrExtensionSupportRequired indicates that the Client requested use of an extension marked as
	// required: true in the Agent Card but the client did not declare support for it in the request.
	ErrExtensionSupportRequired = errors.New("extension support required")

	// ErrVersionNotSupported indicates that the The A2A protocol version specified in the request
	// (via A2A-Version service parameter) is not supported by the agent.
	ErrVersionNotSupported = errors.New("this version is not supported")

	// ErrUnauthenticated indicates that the request does not have valid authentication credentials.
	ErrUnauthenticated = errors.New("unauthenticated")

	// ErrUnauthorized indicates that the caller does not have permission to execute the specified operation.
	ErrUnauthorized = errors.New("permission denied")

	// ErrTaskGenerationMismatch indicates that a conditional write failed because the task's
	// current generation did not match the expected value.
	ErrTaskGenerationMismatch = errors.New("task generation mismatch")

	// ErrUnavailable indicates that the agent can't accept the request at the moment and the caller may retry.
	ErrUnavailable = errors.New("unavailable")
)

// ErrorReason returns the reason string for an error.
func ErrorReason(err error) string {
	for sentinel, reason := range errorReason {
		if errors.Is(err, sentinel) {
			return reason
		}
	}
	return "INTERNAL_ERROR"
}

var errorReason = map[error]string{
	ErrParseError:                   "PARSE_ERROR",
	ErrInvalidRequest:               "INVALID_REQUEST",
	ErrMethodNotFound:               "METHOD_NOT_FOUND",
	ErrInvalidParams:                "INVALID_PARAMS",
	ErrInternalError:                "INTERNAL_ERROR",
	ErrServerError:                  "SERVER_ERROR",
	ErrTaskNotFound:                 "TASK_NOT_FOUND",
	ErrTaskNotCancelable:            "TASK_NOT_CANCELABLE",
	ErrPushNotificationNotSupported: "PUSH_NOTIFICATION_NOT_SUPPORTED",
	ErrUnsupportedOperation:         "UNSUPPORTED_OPERATION",
	ErrUnsupportedContentType:       "CONTENT_TYPE_NOT_SUPPORTED",
	ErrInvalidAgentResponse:         "INVALID_AGENT_RESPONSE",
	ErrExtendedCardNotConfigured:    "EXTENDED_AGENT_CARD_NOT_CONFIGURED",
	ErrExtensionSupportRequired:     "EXTENSION_SUPPORT_REQUIRED",
	ErrVersionNotSupported:          "VERSION_NOT_SUPPORTED",
	ErrUnauthenticated:              "UNAUTHENTICATED",
	ErrUnauthorized:                 "UNAUTHORIZED",
	ErrTaskGenerationMismatch:       "TASK_GENERATION_MISMATCH",
	ErrUnavailable:                  "UNAVAILABLE",
}

// Error provides control over the message and details returned to clients.
type Error struct {
	// Err is the underlying error. It will be used for transport-specific code selection.
	Err error
	// Message is a human-readable description of the error returned to clients.
	Message string
	// Details can contain additional structured information about the error.
	Details map[string]any
	// TypedDetails contains typed details about the error.
	TypedDetails []*errordetails.Typed
	// ServiceParams holds the metadata of the response that carried the error, as a
	// client transport received it: HTTP headers, or gRPC header and trailer metadata,
	// with lowercase keys. It is nil when the error was not received from a server.
	// Servers don't send it.
	ServiceParams map[string][]string
	// TransportCode holds the raw status or error code of a transport error response that
	// did not carry an A2A ErrorInfo reason (for example "503" for HTTP, "UNAVAILABLE" for
	// gRPC, or "-32001" for JSON-RPC). It is empty when the error carries an A2A error
	// reason or was not received from a server. Servers don't send it.
	TransportCode string
}

// ErrorInfo returns the ErrorInfo typed detail. If not present, it will be created.
func (e *Error) ErrorInfo() *errordetails.Typed {
	existing := slices.IndexFunc(e.TypedDetails, func(d *errordetails.Typed) bool {
		return d.TypeURL == errordetails.ErrorInfoType
	})
	if existing != -1 {
		return e.TypedDetails[existing]
	}
	reason := ErrorReason(e.Err)

	e.TypedDetails = append(e.TypedDetails, errordetails.NewErrorInfo(reason, ProtocolDomain, nil))
	return e.TypedDetails[len(e.TypedDetails)-1]
}

// Error returns the error message.
func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return "internal error"
}

// Unwrap provides access to the error cause.
func (e *Error) Unwrap() error {
	return e.Err
}

// NewError creates a new A2A Error wrapping the provided error with a custom message.
func NewError(err error, message string) *Error {
	return &Error{Err: err, Message: message}
}

// WithDetails attaches structured data to the error.
func (e *Error) WithDetails(details map[string]any) *Error {
	e.Details = details
	return e
}

// WithErrorInfoMeta adds metadata to the ErrorInfo typed detail.
func (e *Error) WithErrorInfoMeta(meta map[string]string) *Error {
	typedErr := e.ErrorInfo()
	typedErr.Value["metadata"] = meta
	return e
}

// WithTypedDetails adds typed details to the error.
func (e *Error) WithTypedDetails(details ...*errordetails.Typed) *Error {
	e.TypedDetails = append(e.TypedDetails, details...)
	return e
}
