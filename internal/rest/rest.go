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

// Package rest provides REST protocol constants and error handling for A2A.
package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/errordetails"
	"github.com/a2aproject/a2a-go/v2/internal/eventjson"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
	"github.com/a2aproject/a2a-go/v2/log"
)

// Content-Type header values.
const (
	ContentJSON             = "application/json"
	ContentA2AJSON          = "application/a2a+json"
	ContentA2AAgentCardJSON = "application/a2a-agent-card+json"
)

// Query parameter names for the v1 HTTP+JSON binding.
const (
	QueryContextID            = "contextId"
	QueryStatus               = "status"
	QueryPageSize             = "pageSize"
	QueryPageToken            = "pageToken"
	QueryHistoryLength        = "historyLength"
	QueryStatusTimestampAfter = "statusTimestampAfter"
	QueryIncludeArtifacts     = "includeArtifacts"
	QueryCurrentGeneration    = "currentGeneration"
	QueryView                 = "view"
	QueryLastSeenGeneration   = "lastSeenGeneration"
)

// timestampLayout is the timestamp pattern of the spec, YYYY-MM-DDTHH:mm:ss.sssZ.
// It is the same pattern a2a uses for JSON timestamps.
const timestampLayout = "2006-01-02T15:04:05.000Z"

// FormatTimestamp formats t for a query parameter: in UTC, with exactly three
// fractional digits, e.g. 2026-10-01T08:30:00.000Z.
func FormatTimestamp(t time.Time) string {
	return t.UTC().Format(timestampLayout)
}

// PathBuilder constructs REST paths for A2A endpoints, optionally rooted
// under a version prefix. The zero value builds v1.0 paths (no prefix); the
// v0.3 compat binding uses NewPathBuilder("/v1") to prepend "/v1" to every
// path, matching the A2A v0.3 spec.
type PathBuilder struct {
	prefix string
}

// NewPathBuilder returns a [PathBuilder] that prepends prefix to every path.
// Pass an empty string for v1.0 (default) paths.
func NewPathBuilder(prefix string) PathBuilder {
	return PathBuilder{prefix: prefix}
}

// ListTasks returns the REST path for listing tasks.
func (p PathBuilder) ListTasks() string {
	return p.prefix + "/tasks"
}

// SendMessage returns the REST path for sending a message.
func (p PathBuilder) SendMessage() string {
	return p.prefix + "/message:send"
}

// StreamMessage returns the REST path for streaming messages.
func (p PathBuilder) StreamMessage() string {
	return p.prefix + "/message:stream"
}

// SendLiveMessage returns the REST path for sending a live message.
func (p PathBuilder) SendLiveMessage() string {
	return p.prefix + "/message:live"
}

// GetExtendedAgentCard returns the REST path for getting an extended agent card.
func (p PathBuilder) GetExtendedAgentCard() string {
	return p.prefix + "/extendedAgentCard"
}

// GetTask returns the REST path for getting a specific task.
func (p PathBuilder) GetTask(taskID string) string {
	return p.prefix + "/tasks/" + taskID
}

// CancelTask returns the REST path for cancelling a task.
func (p PathBuilder) CancelTask(taskID string) string {
	return p.prefix + "/tasks/" + taskID + ":cancel"
}

// SubscribeTask returns the REST path for subscribing to task updates.
func (p PathBuilder) SubscribeTask(taskID string) string {
	return p.prefix + "/tasks/" + taskID + ":subscribe"
}

// CreatePushConfig returns the REST path for creating a push notification config for a task.
func (p PathBuilder) CreatePushConfig(taskID string) string {
	return p.prefix + "/tasks/" + taskID + "/pushNotificationConfigs"
}

// GetPushConfig returns the REST path for getting a specific push notification config for a task.
func (p PathBuilder) GetPushConfig(taskID, configID string) string {
	return p.prefix + "/tasks/" + taskID + "/pushNotificationConfigs/" + configID
}

// ListPushConfigs returns the REST path for listing push notification configs for a task.
func (p PathBuilder) ListPushConfigs(taskID string) string {
	return p.prefix + "/tasks/" + taskID + "/pushNotificationConfigs"
}

// DeletePushConfig returns the REST path for deleting a push notification config for a task.
func (p PathBuilder) DeletePushConfig(taskID, configID string) string {
	return p.prefix + "/tasks/" + taskID + "/pushNotificationConfigs/" + configID
}

// TaskActionRoute returns the mux route pattern for handling any
// /tasks/{id}:action verb (e.g. :cancel, :subscribe).
func (p PathBuilder) TaskActionRoute() string {
	return p.prefix + "/tasks/{idAndAction}"
}

// defaultBuilder is the v1.0 (no prefix) path builder used by the package-level
// helpers below. They exist for backwards compatibility with the v1.0 handlers.
var defaultBuilder = PathBuilder{}

// MakeListTasksPath returns the REST path for listing tasks.
func MakeListTasksPath() string { return defaultBuilder.ListTasks() }

// MakeSendMessagePath returns the REST path for sending a message.
func MakeSendMessagePath() string { return defaultBuilder.SendMessage() }

// MakeStreamMessagePath returns the REST path for streaming messages.
func MakeStreamMessagePath() string { return defaultBuilder.StreamMessage() }

// MakeSendLiveMessagePath returns the REST path for sending a live message.
func MakeSendLiveMessagePath() string { return defaultBuilder.SendLiveMessage() }

// MakeGetExtendedAgentCardPath returns the REST path for getting an extended agent card.
func MakeGetExtendedAgentCardPath() string { return defaultBuilder.GetExtendedAgentCard() }

// MakeGetTaskPath returns the REST path for getting a specific task.
func MakeGetTaskPath(taskID string) string { return defaultBuilder.GetTask(taskID) }

// MakeCancelTaskPath returns the REST path for cancelling a task.
func MakeCancelTaskPath(taskID string) string { return defaultBuilder.CancelTask(taskID) }

// MakeSubscribeTaskPath returns the REST path for subscribing to task updates.
func MakeSubscribeTaskPath(taskID string) string { return defaultBuilder.SubscribeTask(taskID) }

// MakeCreatePushConfigPath returns the REST path for creating a push notification config for a task.
func MakeCreatePushConfigPath(taskID string) string { return defaultBuilder.CreatePushConfig(taskID) }

// MakeGetPushConfigPath returns the REST path for getting a specific push notification config for a task.
func MakeGetPushConfigPath(taskID, configID string) string {
	return defaultBuilder.GetPushConfig(taskID, configID)
}

// MakeListPushConfigsPath returns the REST path for listing push notification configs for a task.
func MakeListPushConfigsPath(taskID string) string { return defaultBuilder.ListPushConfigs(taskID) }

// MakeDeletePushConfigPath returns the REST path for deleting a push notification config for a task.
func MakeDeletePushConfigPath(taskID, configID string) string {
	return defaultBuilder.DeletePushConfig(taskID, configID)
}

// ErrorInfo represents a google.rpc.ErrorInfo message in the details array.
type ErrorInfo struct {
	Type     string            `json:"@type"`
	Reason   string            `json:"reason"`
	Domain   string            `json:"domain"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// StatusError represents the inner error object in a google.rpc.Status response.
type StatusError struct {
	Code    int                   `json:"code"`
	Status  string                `json:"status"`
	Message string                `json:"message"`
	Details []*errordetails.Typed `json:"details,omitempty"`
}

// Error represents a google.rpc.Status error response per AIP-193.
type Error struct {
	httpStatus int
	Err        StatusError `json:"error"`
}

// HTTPStatus returns the HTTP status code for the error.
func (e *Error) HTTPStatus() int {
	return e.httpStatus
}

var errorMappings = []struct {
	err        error
	httpStatus int
	grpcStatus string
}{
	{a2a.ErrInvalidParams, http.StatusBadRequest, "INVALID_ARGUMENT"},
	{a2a.ErrParseError, http.StatusBadRequest, "INVALID_ARGUMENT"},
	{a2a.ErrInvalidRequest, http.StatusBadRequest, "INVALID_ARGUMENT"},
	{a2a.ErrMethodNotFound, http.StatusNotImplemented, "UNIMPLEMENTED"},
	{a2a.ErrInternalError, http.StatusInternalServerError, "INTERNAL"},
	{a2a.ErrServerError, http.StatusInternalServerError, "INTERNAL"},
	{a2a.ErrTaskNotFound, http.StatusNotFound, "NOT_FOUND"},
	{a2a.ErrTaskNotCancelable, http.StatusBadRequest, "FAILED_PRECONDITION"},
	{a2a.ErrPushNotificationNotSupported, http.StatusBadRequest, "FAILED_PRECONDITION"},
	{a2a.ErrUnsupportedOperation, http.StatusBadRequest, "FAILED_PRECONDITION"},
	{a2a.ErrUnsupportedContentType, http.StatusBadRequest, "INVALID_ARGUMENT"},
	{a2a.ErrInvalidAgentResponse, http.StatusInternalServerError, "INTERNAL"},
	{a2a.ErrExtendedCardNotConfigured, http.StatusBadRequest, "FAILED_PRECONDITION"},
	{a2a.ErrExtensionSupportRequired, http.StatusBadRequest, "FAILED_PRECONDITION"},
	{a2a.ErrVersionNotSupported, http.StatusBadRequest, "FAILED_PRECONDITION"},
	{a2a.ErrUnauthenticated, http.StatusUnauthorized, "UNAUTHENTICATED"},
	{a2a.ErrUnauthorized, http.StatusForbidden, "PERMISSION_DENIED"},
	{a2a.ErrTaskGenerationMismatch, http.StatusConflict, "ABORTED"},
	{a2a.ErrUnavailable, http.StatusServiceUnavailable, "UNAVAILABLE"},

	{context.Canceled, 499, "CANCELLED"},
	{context.DeadlineExceeded, http.StatusGatewayTimeout, "DEADLINE_EXCEEDED"},
}

// ErrorBodyJSON is the JSON shape of the inner error object in a google.rpc.Status response.
type ErrorBodyJSON struct {
	Code    int               `json:"code"`
	Status  string            `json:"status"`
	Message string            `json:"message"`
	Details []json.RawMessage `json:"details"`
}

// ConvertErrorBody converts a parsed google.rpc.Status error body into an a2a error.
func ConvertErrorBody(body *ErrorBodyJSON) error {
	return convertErrorBody(body, 0)
}

func convertErrorBody(body *ErrorBodyJSON, httpStatus int) error {
	var reason string
	var typedDetails []*errordetails.Typed
	errInfoMeta := make(map[string]string)
	details := make(map[string]any)
	firstStruct := true

	for _, raw := range body.Details {
		var hint struct {
			Type string `json:"@type"`
		}
		if json.Unmarshal(raw, &hint) == nil && hint.Type == errordetails.ErrorInfoType {
			var info ErrorInfo
			if json.Unmarshal(raw, &info) != nil || info.Domain != a2a.ProtocolDomain {
				continue
			}
			reason = info.Reason
			maps.Copy(errInfoMeta, info.Metadata)
			continue
		}
		var extra errordetails.Typed
		if json.Unmarshal(raw, &extra) == nil {
			// Add the first struct to details
			if firstStruct {
				maps.Copy(details, extra.Value)
				firstStruct = false
			}
			// Add all structs to typedDetails
			typedDetails = append(typedDetails, &extra)
		}
	}

	var baseErr error
	for _, mapping := range errorMappings {
		if a2a.ErrorReason(mapping.err) == reason {
			baseErr = mapping.err
			break
		}
	}
	// Google API gateways (ESPv2, API Gateway, IAP) return google.rpc.Status bodies without an A2A ErrorInfo,
	// where code is the HTTP status code (https://google.aip.dev/193, https://cloud.google.com/apis/design/errors).
	if baseErr == nil {
		baseErr = errorFromHTTPStatus(body.Code, a2a.ErrInternalError)
	}

	out := a2a.NewError(baseErr, body.Message)
	if reason == "" {
		if code := httpStatus; code != 0 {
			out.TransportCode = strconv.Itoa(code)
		} else if body.Code != 0 {
			out.TransportCode = strconv.Itoa(body.Code)
		}
	}
	if len(errInfoMeta) > 0 {
		out = out.WithErrorInfoMeta(errInfoMeta)
	}
	if len(details) > 0 {
		out = out.WithDetails(details)
	}
	out.TypedDetails = append(out.TypedDetails, typedDetails...)
	return out
}

func isJSONErrorContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	return mediaType == "application/json" || mediaType == "application/a2a+json"
}

const (
	// maxErrorBodyReadBytes limits how much of an HTTP error response body is read.
	maxErrorBodyReadBytes = 1 << 20
	// maxErrorBodyQuoteBytes limits how much of a non-A2A error body is quoted in the error message.
	maxErrorBodyQuoteBytes = 4096
)

// FromRESTError converts an HTTP error response to an [a2a.Error] carrying the response headers as
// [a2a.Error.ServiceParams].
// Bodies in google.rpc.Status format are mapped using their ErrorInfo reason. Any other body, for example
// an auth, proxy or gateway error, is mapped using the HTTP status code and quoted in the error message.
func FromRESTError(resp *http.Response) error {
	return utils.WithServiceParams(fromRESTError(resp), utils.ServiceParamsFromHeader(resp.Header))
}

func fromRESTError(resp *http.Response) error {
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyReadBytes))
	if isJSONErrorContentType(resp.Header.Get("Content-Type")) {
		var parsed struct {
			Error *ErrorBodyJSON `json:"error"`
		}
		err := utils.DecodeJSON(bytes.NewReader(body), &parsed)
		if err == nil && parsed.Error != nil {
			return convertErrorBody(parsed.Error, resp.StatusCode)
		}
		if errors.Is(err, utils.ErrTrailingData) {
			return &a2a.Error{
				Err:           fmt.Errorf("failed to decode error response: %w: %w", err, a2a.ErrParseError),
				TransportCode: strconv.Itoa(resp.StatusCode),
			}
		}
	}
	return fromHTTPStatus(resp.StatusCode, body, readErr)
}

func errorFromHTTPStatus(statusCode int, fallback error) error {
	switch statusCode {
	case http.StatusUnauthorized:
		return a2a.ErrUnauthenticated
	case http.StatusForbidden:
		return a2a.ErrUnauthorized
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return a2a.ErrMethodNotFound
	default:
		return fallback
	}
}

func fromHTTPStatus(statusCode int, body []byte, readErr error) error {
	msg := fmt.Sprintf("unexpected HTTP status %d", statusCode)
	truncated := len(body) > maxErrorBodyQuoteBytes
	if truncated {
		body = body[:maxErrorBodyQuoteBytes]
	}
	if text := strings.TrimSpace(strings.ToValidUTF8(string(body), "")); text != "" {
		msg += ": " + text
		if truncated {
			msg += "..."
		}
	}
	if readErr != nil {
		msg += fmt.Sprintf(" (failed to read response body: %v)", readErr)
	}
	out := a2a.NewError(errorFromHTTPStatus(statusCode, a2a.ErrServerError), msg)
	out.TransportCode = strconv.Itoa(statusCode)
	return out
}

// streamResponse is the JSON shape of a REST SSE stream response.
type streamResponse struct {
	Message        *a2a.Message                 `json:"message,omitempty"`
	Task           *a2a.Task                    `json:"task,omitempty"`
	StatusUpdate   *a2a.TaskStatusUpdateEvent   `json:"statusUpdate,omitempty"`
	ArtifactUpdate *a2a.TaskArtifactUpdateEvent `json:"artifactUpdate,omitempty"`
	MessageUpdate  *a2a.TaskMessageUpdateEvent  `json:"messageUpdate,omitempty"`
	Error          *streamResponseError         `json:"error,omitempty"`
}

// streamError is the JSON shape of an [a2a.StreamError]. Code is the gRPC status name of the error.
type streamError struct {
	TaskID      a2a.TaskID     `json:"taskId,omitempty"`
	Code        string         `json:"code"`
	Message     string         `json:"message,omitempty"`
	ReferenceID string         `json:"referenceId,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// streamResponseError is the "error" of a stream response. A google.rpc.Status ends the stream and has a number
// code. A StreamError rejects a single live request and has a string code.
type streamResponseError struct {
	status *ErrorBodyJSON
	stream *a2a.StreamError
}

// UnmarshalJSON implements json.Unmarshaler.
func (e *streamResponseError) UnmarshalJSON(data []byte) error {
	var probe struct {
		Code json.RawMessage `json:"code"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	if !bytes.HasPrefix(probe.Code, []byte(`"`)) {
		e.status = &ErrorBodyJSON{}
		return json.Unmarshal(data, e.status)
	}
	var se streamError
	if err := json.Unmarshal(data, &se); err != nil {
		return err
	}
	baseErr := a2a.ErrInternalError
	if se.Code == "FAILED_PRECONDITION" {
		baseErr = a2a.ErrUnsupportedOperation
	} else {
		for _, mapping := range errorMappings {
			if mapping.grpcStatus == se.Code {
				baseErr = mapping.err
				break
			}
		}
	}
	e.stream = &a2a.StreamError{TaskID: se.TaskID, Err: baseErr, Message: se.Message, ReferenceID: se.ReferenceID, Metadata: se.Metadata}
	return nil
}

// ParseStreamError returns the [a2a.StreamError] of a stream response, or nil if it has none.
func ParseStreamError(data []byte) *a2a.StreamError {
	var wrapper struct {
		Error *streamResponseError `json:"error"`
	}
	if json.Unmarshal(data, &wrapper) != nil || wrapper.Error == nil {
		return nil
	}
	return wrapper.Error.stream
}

// ParseStreamResponse parses raw SSE stream data.
// It returns (nil, nil) for an unknown payload that the caller must skip,
// (event, nil) for known events, or (nil, err) for invalid responses and server errors.
func ParseStreamResponse(ctx context.Context, data []byte) (a2a.Event, error) {
	var wrapper streamResponse
	if err := json.Unmarshal(data, &wrapper); err != nil {
		return nil, fmt.Errorf("failed to unmarshal stream response: %w", err)
	}
	var n int
	var event a2a.Event
	var errResp error
	if wrapper.Message != nil {
		event = wrapper.Message
		n++
	}
	if wrapper.Task != nil {
		event = wrapper.Task
		n++
	}
	if wrapper.StatusUpdate != nil {
		event = wrapper.StatusUpdate
		n++
	}
	if wrapper.ArtifactUpdate != nil {
		event = wrapper.ArtifactUpdate
		n++
	}
	if wrapper.MessageUpdate != nil {
		event = wrapper.MessageUpdate
		n++
	}
	if e := wrapper.Error; e != nil {
		if e.stream != nil {
			event = e.stream
		} else {
			errResp = ConvertErrorBody(e.status)
		}
		n++
	}
	if n == 0 {
		fields, err := eventjson.NonNullFields(data)
		if err != nil {
			return nil, fmt.Errorf("failed to unmarshal stream response: %w", err)
		}
		if len(fields) == 0 {
			return nil, fmt.Errorf("stream response has no payload")
		}
		log.Debug(ctx, "skipping unknown REST stream response", "fields", fields)
		return nil, nil
	}
	if n != 1 {
		return nil, fmt.Errorf("expected exactly one stream response type, got %d", n)
	}
	if errResp != nil {
		return nil, errResp
	}
	return event, nil
}

// ToRESTError converts an error and a [a2a.TaskID] to a REST [Error] in google.rpc.Status format.
func ToRESTError(err error, taskID a2a.TaskID) *Error {
	if err == nil {
		return nil
	}
	httpStatus := http.StatusInternalServerError
	grpcStatus := "INTERNAL"
	reason := "INTERNAL_ERROR"

	for _, mapping := range errorMappings {
		if errors.Is(err, mapping.err) {
			httpStatus = mapping.httpStatus
			grpcStatus = mapping.grpcStatus
			reason = a2a.ErrorReason(mapping.err)
			break
		}
	}

	metadata := map[string]string{
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	}
	if taskID != "" {
		metadata["taskId"] = string(taskID)
	}

	var a2aErr *a2a.Error
	var details []*errordetails.Typed

	if errors.As(err, &a2aErr) {
		if len(a2aErr.Details) > 0 {
			details = append(details, errordetails.NewFromStruct(a2aErr.Details))
		}
		for _, d := range a2aErr.TypedDetails {
			if d.TypeURL == errordetails.ErrorInfoType {
				if rawMeta, ok := d.Value["metadata"]; ok {
					if m, ok := utils.ToStringMap(rawMeta); ok {
						maps.Copy(metadata, m)
					}
				}
			} else {
				details = append(details, d)
			}
		}
	}

	errorInfo := errordetails.NewErrorInfo(reason, a2a.ProtocolDomain, metadata)
	details = append(details, errorInfo)

	return &Error{
		httpStatus: httpStatus,
		Err: StatusError{
			Code:    httpStatus,
			Status:  grpcStatus,
			Message: err.Error(),
			Details: details,
		},
	}
}
