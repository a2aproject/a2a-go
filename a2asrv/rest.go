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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"mime"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/internal/pathtemplate"
	"github.com/a2aproject/a2a-go/v2/internal/rest"
	"github.com/a2aproject/a2a-go/v2/internal/sse"
	"github.com/a2aproject/a2a-go/v2/internal/taskexec"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
	"github.com/a2aproject/a2a-go/v2/log"
)

type restHandler struct {
	handler RequestHandler
	cfg     *TransportConfig
}

// NewRESTHandler creates an [http.Handler] which implements the HTTP+JSON A2A protocol binding.
func NewRESTHandler(handler RequestHandler, opts ...TransportOption) http.Handler {
	h := &restHandler{handler: handler, cfg: &TransportConfig{}}
	for _, option := range opts {
		option(h.cfg)
	}

	mux := http.NewServeMux()

	mux.HandleFunc("POST "+rest.MakeSendMessagePath(), h.handleSendMessage)
	mux.HandleFunc("POST "+rest.MakeStreamMessagePath(), h.handleStreamMessage)
	mux.HandleFunc("POST "+rest.MakeSendLiveMessagePath(), h.handleSendLiveMessage)
	mux.HandleFunc("GET "+rest.MakeListTasksPath(), h.handleListTasks)
	mux.HandleFunc("GET /tasks/{idAndAction}", h.handleGetOrSubscribeTask)
	mux.HandleFunc("POST /tasks/{idAndAction}", h.handleCancelOrSubscribeTask)
	mux.HandleFunc("POST "+rest.MakeCreatePushConfigPath("{id}"), h.handleCreateTaskPushConfig)
	mux.HandleFunc("GET "+rest.MakeGetPushConfigPath("{id}", "{configId}"), h.handleGetTaskPushConfig)
	mux.HandleFunc("GET "+rest.MakeListPushConfigsPath("{id}"), h.handleListTaskPushConfigs)
	mux.HandleFunc("DELETE "+rest.MakeDeletePushConfigPath("{id}", "{configId}"), h.handleDeleteTaskPushConfig)
	mux.HandleFunc("GET "+rest.MakeGetExtendedAgentCardPath(), h.handleGetExtendedAgentCard)

	return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Content-Type", negotiateContentType(req))
		ctx, callCtx := NewCallContext(req.Context(), newHTTPServiceParams(req))
		callCtx.ProtocolVersion = a2a.Version11
		mux.ServeHTTP(withActivatedExtensions(rw, callCtx), req.WithContext(ctx))
	})
}

// NewTenantRESTHandler creates an [http.Handler] which implements the HTTP+JSON A2A protocol binding.
// It extracts tenant information from the URL path based on the provided template, strips the prefix,
// and attaches the tenant ID (part inside {}) to the request context.
// Examples of templates:
// - "/{*}"
// - "/locations/*/projects/{*}"
// - "/{locations/*/projects/*}"
//
// A tenant can also be sent as a single escaped path segment, e.g. "/locations%2Fx%2Fprojects%2Fy"
// matches "/{locations/*/projects/*}" with tenant "locations/x/projects/y".
func NewTenantRESTHandler(tenantTemplate string, handler RequestHandler, opts ...TransportOption) http.Handler {
	compiledTemplate, err := pathtemplate.New(tenantTemplate)
	if err != nil {
		panic(fmt.Errorf("invalid template: %w", err))
	}
	restHandler := NewRESTHandler(handler, opts...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		matchResult, ok := compiledTemplate.MatchEscaped(r.URL.EscapedPath())
		if !ok {
			http.NotFound(w, r)
			return
		}

		path, err := url.PathUnescape(matchResult.Rest)
		if err != nil {
			http.Error(w, "invalid URL path", http.StatusBadRequest)
			return
		}

		r2 := new(http.Request)
		*r2 = *r
		r2 = r2.WithContext(attachTenant(r.Context(), matchResult.Captured))
		r2.URL = new(url.URL)
		*r2.URL = *r.URL
		r2.URL.Path = path
		r2.URL.RawPath = matchResult.Rest
		restHandler.ServeHTTP(w, r2)
	})
}

func negotiateContentType(req *http.Request) string {
	requestIsA2AJSON := isA2AJSON(req.Header.Get("Content-Type"))
	accepts := req.Header.Values("Accept")
	if len(accepts) == 0 && requestIsA2AJSON {
		return rest.ContentA2AJSON
	}
	for _, accept := range accepts {
		for mediaRange := range strings.SplitSeq(accept, ",") {
			mediaType, _, err := mime.ParseMediaType(mediaRange)
			if err != nil {
				continue
			}
			if mediaType == rest.ContentA2AJSON || (mediaType == "*/*" && requestIsA2AJSON) {
				return rest.ContentA2AJSON
			}
		}
	}
	return rest.ContentJSON
}

func isA2AJSON(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && mediaType == rest.ContentA2AJSON
}

func (h *restHandler) handleSendMessage(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	var message a2a.SendMessageRequest
	if err := utils.DecodeJSON(req.Body, &message); err != nil {
		writeRESTError(ctx, rw, a2a.ErrParseError, a2a.TaskID(""))
		return
	}
	fillTenant(ctx, &message.Tenant)

	result, err := h.handler.SendMessage(ctx, &message)

	if err != nil {
		writeRESTError(ctx, rw, err, a2a.TaskID(""))
		return
	}

	if err := json.NewEncoder(rw).Encode(a2a.StreamResponse{Event: result}); err != nil {
		log.Error(ctx, "failed to encode response", err)
	}
}

func (h *restHandler) handleStreamMessage(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	var message a2a.SendMessageRequest
	if err := utils.DecodeJSON(req.Body, &message); err != nil {
		writeRESTError(ctx, rw, a2a.ErrParseError, a2a.TaskID(""))
		return
	}
	fillTenant(ctx, &message.Tenant)
	h.handleStreamingRequest(func(ctx context.Context) iter.Seq2[a2a.Event, error] {
		return h.handler.SendStreamingMessage(ctx, &message)
	}, rw, req)
}

func (h *restHandler) handleSendLiveMessage(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	var streamReq a2a.StreamRequest
	if err := utils.DecodeJSON(req.Body, &streamReq); err != nil {
		writeRESTError(ctx, rw, a2a.ErrParseError, a2a.TaskID(""))
		return
	}
	fillTenant(ctx, &streamReq.Tenant)
	h.handleStreamingRequest(func(ctx context.Context) iter.Seq2[a2a.Event, error] {
		return h.handler.SendLiveMessage(ctx, singleRequest(&streamReq))
	}, rw, req)
}

func (h *restHandler) handleGetTask(taskID string, rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	if taskID == "" {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(""))
		return
	}

	historyLength, err := parseIntOpt(req.URL.Query(), rest.QueryHistoryLength)
	if err != nil {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(taskID))
		return
	}

	currentGeneration, err := parseGenerationOpt(req.URL.Query(), rest.QueryCurrentGeneration)
	if err != nil {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(taskID))
		return
	}

	params := &a2a.GetTaskRequest{
		ID:                a2a.TaskID(taskID),
		HistoryLength:     historyLength,
		CurrentGeneration: currentGeneration,
		View:              a2a.TaskView(req.URL.Query().Get(rest.QueryView)),
	}
	fillTenant(ctx, &params.Tenant)

	result, err := h.handler.GetTask(ctx, params)
	if err != nil {
		writeRESTError(ctx, rw, err, a2a.TaskID(taskID))
		return
	}

	if err := json.NewEncoder(rw).Encode(result); err != nil {
		log.Error(ctx, "failed to encode response", err)
	}
}

func (h *restHandler) handleListTasks(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	query := req.URL.Query()

	pageSize, err := parseInt(query, rest.QueryPageSize)
	if err != nil {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(""))
		return
	}

	includeArtifacts, err := parseBool(query, rest.QueryIncludeArtifacts)
	if err != nil {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(""))
		return
	}

	historyLength, err := parseIntOpt(query, rest.QueryHistoryLength)
	if err != nil {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(""))
		return
	}

	statusTimestampAfter, err := parseTimeOpt(query, rest.QueryStatusTimestampAfter)
	if err != nil {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(""))
		return
	}

	request := &a2a.ListTasksRequest{
		ContextID:            query.Get(rest.QueryContextID),
		Status:               a2a.TaskStateFromString(query.Get(rest.QueryStatus)),
		PageSize:             pageSize,
		PageToken:            query.Get(rest.QueryPageToken),
		HistoryLength:        historyLength,
		StatusTimestampAfter: statusTimestampAfter,
		IncludeArtifacts:     includeArtifacts,
		View:                 a2a.TaskView(query.Get(rest.QueryView)),
	}
	fillTenant(ctx, &request.Tenant)

	result, err := h.handler.ListTasks(ctx, request)
	if err != nil {
		writeRESTError(ctx, rw, err, a2a.TaskID(""))
		return
	}
	if err := json.NewEncoder(rw).Encode(result); err != nil {
		log.Error(ctx, "failed to encode response", err)
	}
}

func (h *restHandler) handleCancelOrSubscribeTask(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	idAndAction := req.PathValue("idAndAction")
	if idAndAction == "" {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(""))
		return
	}
	if before, ok := strings.CutSuffix(idAndAction, ":cancel"); ok {
		h.handleCancelTask(before, rw, req)
		return
	}
	if before, ok := strings.CutSuffix(idAndAction, ":subscribe"); ok {
		h.handleSubscribeToTask(before, rw, req)
		return
	}
	writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(""))
}

func (h *restHandler) handleGetOrSubscribeTask(rw http.ResponseWriter, req *http.Request) {
	idAndAction := req.PathValue("idAndAction")
	if before, ok := strings.CutSuffix(idAndAction, ":subscribe"); ok {
		h.handleSubscribeToTask(before, rw, req)
		return
	}
	h.handleGetTask(idAndAction, rw, req)
}

func (h *restHandler) handleSubscribeToTask(taskID string, rw http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodHead {
		rw.Header().Set("Allow", "GET, POST")
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ctx := req.Context()
	if taskID == "" {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(""))
		return
	}
	lastSeenGeneration, err := parseGenerationOpt(req.URL.Query(), rest.QueryLastSeenGeneration)
	if err != nil {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(taskID))
		return
	}
	subReq := &a2a.SubscribeToTaskRequest{ID: a2a.TaskID(taskID), LastSeenGeneration: lastSeenGeneration}
	fillTenant(ctx, &subReq.Tenant)
	h.handleStreamingRequest(func(ctx context.Context) iter.Seq2[a2a.Event, error] {
		return h.handler.SubscribeToTask(ctx, subReq)
	}, rw, req)
}

func (h *restHandler) handleCancelTask(taskID string, rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	var params a2a.CancelTaskRequest
	// io.EOF is returned for an empty body, which is a valid request without metadata.
	if err := utils.DecodeJSON(req.Body, &params); err != nil && !errors.Is(err, io.EOF) {
		writeRESTError(ctx, rw, a2a.ErrParseError, a2a.TaskID(taskID))
		return
	}
	params.ID = a2a.TaskID(taskID)
	fillTenant(ctx, &params.Tenant)

	result, err := h.handler.CancelTask(ctx, &params)

	if err != nil {
		writeRESTError(ctx, rw, err, a2a.TaskID(taskID))
		return
	}

	if err := json.NewEncoder(rw).Encode(result); err != nil {
		log.Error(ctx, "failed to encode response", err)
	}
}

func (h *restHandler) handleStreamingRequest(open func(context.Context) iter.Seq2[a2a.Event, error], rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()

	sseWriter, err := sse.NewWriter(rw)
	if err != nil {
		writeRESTError(ctx, rw, err, a2a.TaskID(""))
		return
	}

	streamStarted := false
	startStream := func() {
		if !streamStarted {
			sseWriter.WriteHeaders()
			streamStarted = true
		}
	}
	handleError := func(err error) {
		if !streamStarted && acceptsJSONContent(req.Header) {
			writeRESTError(ctx, rw, err, a2a.TaskID(""))
			return
		}
		errResp := rest.ToRESTError(err, a2a.TaskID(""))
		bytes, jErr := json.Marshal(errResp)
		if jErr != nil {
			log.Error(ctx, "failed to marshal error response", jErr)
			return
		}
		startStream()
		if err := sseWriter.WriteData(ctx, bytes); err != nil {
			log.Error(ctx, "failed to write an event", err)
		}
	}
	sseChan, panicChan := make(chan sseItem), make(chan error, 1)
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	requestCtx, streamEstablished := taskexec.WithStreamEstablished(requestCtx)

	go func() {
		defer func() {
			if r := recover(); r != nil {
				panicChan <- fmt.Errorf("%v\n%s", r, debug.Stack())
			} else {
				// Only close if not panicked, otherwise <-sseChan would compete with <-panicChan in select
				close(sseChan)
			}
		}()

		send := func(item sseItem) bool {
			select {
			case <-requestCtx.Done():
				return false
			case sseChan <- item:
				return true
			}
		}

		for event, err := range open(requestCtx) {
			if err != nil {
				send(sseItem{err: err})
				return
			}

			bytes, jErr := json.Marshal(a2a.StreamResponse{Event: event})
			if jErr != nil {
				send(sseItem{err: jErr})
				return
			}

			if !send(sseItem{data: bytes}) {
				return
			}
		}
	}()

	// Set up keep-alive ticker if enabled (interval > 0)
	var keepAliveTicker *time.Ticker
	var keepAliveChan <-chan time.Time
	if h.cfg.KeepAliveInterval > 0 {
		keepAliveTicker = time.NewTicker(h.cfg.KeepAliveInterval)
		defer keepAliveTicker.Stop()
		keepAliveChan = keepAliveTicker.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case err := <-panicChan:
			if h.cfg.PanicHandler == nil {
				panic(err)
			}
			errResp := rest.ToRESTError(h.cfg.PanicHandler(err), a2a.TaskID(""))
			data, jErr := json.Marshal(errResp)
			if jErr != nil {
				log.Error(ctx, "failed to marshal panic error response", jErr)
				return
			}
			startStream()
			if err := sseWriter.WriteData(ctx, data); err != nil {
				log.Error(ctx, "failed to write panic event", err)
			}
			// Prevent the handler from hanging
			return
		case <-streamEstablished:
			streamEstablished = nil
			startStream()
		case <-keepAliveChan:
			startStream()
			if err := sseWriter.WriteKeepAlive(ctx); err != nil {
				log.Error(ctx, "failed to write keep-alive", err)
				return
			}
		case item, ok := <-sseChan:
			if !ok {
				// A sequence that ended without yielding anything is still answered with an (empty) stream.
				startStream()
				return
			}
			if item.err != nil {
				handleError(item.err)
				return
			}
			startStream()
			if err := sseWriter.WriteData(ctx, item.data); err != nil {
				log.Error(ctx, "failed to write an event", err)
				return
			}
		}
	}
}

func acceptsJSONContent(header http.Header) bool {
	for _, value := range header.Values("Accept") {
		for mediaRange := range strings.SplitSeq(value, ",") {
			mediaType, _, err := mime.ParseMediaType(mediaRange)
			if err == nil && (mediaType == rest.ContentJSON || mediaType == rest.ContentA2AJSON) {
				return true
			}
		}
	}
	return false
}

func (h *restHandler) handleCreateTaskPushConfig(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	taskID := req.PathValue("id")
	if taskID == "" {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(taskID))
		return
	}

	request := &a2a.PushConfig{}
	if err := utils.DecodeJSON(req.Body, request); err != nil {
		writeRESTError(ctx, rw, a2a.ErrParseError, a2a.TaskID(taskID))
		return
	}

	request.TaskID = a2a.TaskID(taskID)
	fillTenant(ctx, &request.Tenant)

	result, err := h.handler.CreateTaskPushConfig(ctx, request)

	if err != nil {
		writeRESTError(ctx, rw, err, a2a.TaskID(taskID))
		return
	}

	if err := json.NewEncoder(rw).Encode(result); err != nil {
		log.Error(ctx, "failed to encode response", err)
	}
}

func (h *restHandler) handleGetTaskPushConfig(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	taskID := req.PathValue("id")
	configID := req.PathValue("configId")
	if taskID == "" || configID == "" {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(taskID))
		return
	}

	params := &a2a.GetTaskPushConfigRequest{
		TaskID: a2a.TaskID(taskID),
		ID:     configID,
	}
	fillTenant(ctx, &params.Tenant)

	result, err := h.handler.GetTaskPushConfig(ctx, params)

	if err != nil {
		writeRESTError(ctx, rw, err, a2a.TaskID(taskID))
		return
	}

	if err := json.NewEncoder(rw).Encode(result); err != nil {
		log.Error(ctx, "failed to encode response", err)
	}
}

func (h *restHandler) handleListTaskPushConfigs(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	taskID := req.PathValue("id")
	if taskID == "" {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(taskID))
		return
	}

	params := &a2a.ListTaskPushConfigRequest{
		TaskID: a2a.TaskID(taskID),
	}
	fillTenant(ctx, &params.Tenant)

	result, err := h.handler.ListTaskPushConfigs(ctx, params)

	if err != nil {
		writeRESTError(ctx, rw, err, a2a.TaskID(taskID))
		return
	}

	if err := json.NewEncoder(rw).Encode(result); err != nil {
		log.Error(ctx, "failed to encode response", err)
	}
}

func (h *restHandler) handleDeleteTaskPushConfig(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	taskID := req.PathValue("id")
	configID := req.PathValue("configId")
	if taskID == "" || configID == "" {
		writeRESTError(ctx, rw, a2a.ErrInvalidRequest, a2a.TaskID(taskID))
		return
	}

	params := &a2a.DeleteTaskPushConfigRequest{
		TaskID: a2a.TaskID(taskID),
		ID:     configID,
	}
	fillTenant(ctx, &params.Tenant)

	err := h.handler.DeleteTaskPushConfig(ctx, params)

	if err != nil {
		writeRESTError(ctx, rw, err, a2a.TaskID(taskID))
		return
	}

	if err := json.NewEncoder(rw).Encode(struct{}{}); err != nil {
		log.Error(ctx, "failed to encode response", err)
	}
}

func (h *restHandler) handleGetExtendedAgentCard(rw http.ResponseWriter, req *http.Request) {
	ctx := req.Context()
	req2 := &a2a.GetExtendedAgentCardRequest{}
	fillTenant(ctx, &req2.Tenant)
	result, err := h.handler.GetExtendedAgentCard(ctx, req2)

	if err != nil {
		writeRESTError(ctx, rw, err, a2a.TaskID(""))
		return
	}

	if err := json.NewEncoder(rw).Encode(result); err != nil {
		log.Error(ctx, "failed to encode response", err)
	}
}

func writeRESTError(ctx context.Context, rw http.ResponseWriter, err error, taskID a2a.TaskID) {
	errResp := rest.ToRESTError(err, taskID)
	rw.WriteHeader(errResp.HTTPStatus())

	if err := json.NewEncoder(rw).Encode(errResp); err != nil {
		log.Error(ctx, "failed to write error response", err)
	}
}

type tenantKeyType struct{}

func fillTenant(ctx context.Context, tenant *string) {
	if t := tenantFromContext(ctx); t != "" {
		*tenant = t
	}
}

func attachTenant(parent context.Context, tenant string) context.Context {
	return context.WithValue(parent, tenantKeyType{}, tenant)
}

func tenantFromContext(ctx context.Context) string {
	if tenant, ok := ctx.Value(tenantKeyType{}).(string); ok {
		return tenant
	}
	return ""
}

func parseIntOpt(query url.Values, key string) (*int, error) {
	val := query.Get(key)
	if val == "" {
		return nil, nil
	}
	v, err := strconv.Atoi(val)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", key, err)
	}
	return &v, nil
}

func parseGenerationOpt(query url.Values, key string) (*a2a.TaskGeneration, error) {
	val := query.Get(key)
	if val == "" {
		return nil, nil
	}
	v, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", key, err)
	}
	return new(a2a.TaskGeneration(v)), nil
}

func parseTimeOpt(query url.Values, key string) (*time.Time, error) {
	val := query.Get(key)
	if val == "" {
		return nil, nil
	}
	parsedTime, err := time.Parse(time.RFC3339, val)
	if err != nil {
		return nil, fmt.Errorf("invalid %s: %w", key, err)
	}
	return &parsedTime, nil
}

func parseInt(query url.Values, key string) (int, error) {
	val := query.Get(key)
	if val == "" {
		return 0, nil
	}
	v, err := strconv.Atoi(val)
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %w", key, err)
	}
	return v, nil
}

func parseBool(query url.Values, key string) (bool, error) {
	val := query.Get(key)
	if val == "" {
		return false, nil
	}
	v, err := strconv.ParseBool(val)
	if err != nil {
		return false, fmt.Errorf("invalid %s: %w", key, err)
	}
	return v, nil
}
