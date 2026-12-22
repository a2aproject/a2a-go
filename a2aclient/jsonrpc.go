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

package a2aclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"mime"
	"net/http"
	"net/url"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/internal/eventjson"
	"github.com/a2aproject/a2a-go/v2/internal/jsonrpc"
	"github.com/a2aproject/a2a-go/v2/internal/rest"
	"github.com/a2aproject/a2a-go/v2/internal/sse"
	"github.com/a2aproject/a2a-go/v2/internal/utils"
	"github.com/a2aproject/a2a-go/v2/log"
	"github.com/google/uuid"
)

// JSONRPCOption configures optional parameters for the JSONRPC transport.
// Options are applied during NewJSONRPCTransport initialization.
type JSONRPCOption func(*jsonrpcTransport)

// WithJSONRPCTransport returns a Client factory option that enables JSON-RPC transport support.
// When applied, the client will use JSON-RPC 2.0 over HTTP for all A2A protocol communication
// as defined in the A2A specification §7.
func WithJSONRPCTransport(client *http.Client) FactoryOption {
	return WithCompatTransport(
		a2a.Version11,
		a2a.TransportProtocolJSONRPC,
		TransportFactoryFn(func(ctx context.Context, card *a2a.AgentCard, iface *a2a.AgentInterface) (Transport, error) {
			return NewJSONRPCTransport(iface.URL, client), nil
		}),
	)
}

// NewJSONRPCTransport creates a new JSON-RPC transport for A2A protocol communication.
// For production deployments, provide a client with appropriate timeout, retry policy,
// and connection pooling configured for your requirements.
//
// To create an A2A client with custom HTTP client use WithJSONRPCTransport option:
//
//	httpClient := &http.Client{Timeout: 5 * time.Minute}
//	client := NewFromCard(ctx, card, WithJSONRPCTransport(httpClient))
func NewJSONRPCTransport(serverURL string, client *http.Client) Transport {
	t := &jsonrpcTransport{
		url:        serverURL,
		httpClient: client,
	}

	if t.httpClient == nil {
		t.httpClient = &http.Client{Timeout: defaultRequestTimeout}
	}

	return t
}

// jsonrpcTransport implements Transport using JSON-RPC 2.0 over HTTP.
type jsonrpcTransport struct {
	url        string
	httpClient *http.Client
}

var _ LiveTransport = (*jsonrpcTransport)(nil)

func (t *jsonrpcTransport) newHTTPRequest(ctx context.Context, method string, params ServiceParams, payload any) (*http.Request, error) {
	req := jsonrpc.ClientRequest{
		JSONRPC: jsonrpc.Version,
		Method:  method,
		Params:  payload,
		ID:      uuid.NewString(),
	}

	reqBody, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	requestURL := t.url
	if extraQuery := HTTPQueryParamsFrom(ctx); len(extraQuery) > 0 {
		u, err := url.Parse(t.url)
		if err != nil {
			return nil, fmt.Errorf("failed to parse endpoint URL: %w", err)
		}
		query := u.Query()
		utils.MergeQueryParams(query, extraQuery)
		u.RawQuery = query.Encode()
		requestURL = u.String()
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", requestURL, bytes.NewBuffer(reqBody))
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %w", utils.RedactURLError(err))
	}

	httpReq.Header.Set("Content-Type", jsonrpc.ContentJSON)

	for k, vals := range params {
		for _, v := range vals {
			httpReq.Header.Add(k, v)
		}
	}

	return httpReq, nil
}

// sendRequest sends a non-streaming JSON-RPC request and returns the response.
func (t *jsonrpcTransport) sendRequest(ctx context.Context, method string, params ServiceParams, req any) (json.RawMessage, error) {
	httpReq, err := t.newHTTPRequest(ctx, method, params, req)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}

	httpResp, err := t.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send HTTP request: %w", utils.RedactURLError(err))
	}
	defer func() {
		if err := httpResp.Body.Close(); err != nil {
			log.Error(ctx, "failed to close http response body", err)
		}
	}()

	if httpResp.StatusCode != http.StatusOK {
		return nil, jsonrpc.FromHTTPError(httpResp)
	}

	var resp jsonrpc.ClientResponse
	if err := utils.DecodeJSON(httpResp.Body, &resp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	if resp.Error != nil {
		return nil, utils.WithServiceParams(jsonrpc.FromJSONRPCError(resp.Error), utils.ServiceParamsFromHeader(httpResp.Header))
	}

	return resp.Result, nil
}

// sendStreamingRequest sends a streaming JSON-RPC request and returns an SSE stream with the
// response headers.
func (t *jsonrpcTransport) sendStreamingRequest(ctx context.Context, method string, params ServiceParams, req any) (io.ReadCloser, http.Header, error) {
	httpReq, err := t.newHTTPRequest(ctx, method, params, req)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}
	httpReq.Header.Set("Accept", sse.ContentEventStream+", "+jsonrpc.ContentJSON)

	httpResp, err := t.httpClient.Do(httpReq)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to send HTTP request: %w", utils.RedactURLError(err))
	}

	if httpResp.StatusCode != http.StatusOK {
		statusErr := jsonrpc.FromHTTPError(httpResp)
		if err := httpResp.Body.Close(); err != nil {
			log.Error(ctx, "failed to close http response body", err)
		}
		return nil, nil, statusErr
	}
	// The server may refuse a streaming call before opening a stream (e.g. task in a terminal
	// state) and answer with a plain JSON-RPC error instead of SSE.
	mediaType, _, err := mime.ParseMediaType(httpResp.Header.Get("Content-Type"))
	if err != nil || mediaType == sse.ContentEventStream {
		return httpResp.Body, httpResp.Header, nil
	}
	defer func() {
		if err := httpResp.Body.Close(); err != nil {
			log.Error(ctx, "failed to close http response body", err)
		}
	}()
	if mediaType == jsonrpc.ContentJSON {
		var resp jsonrpc.ClientResponse
		if err := utils.DecodeJSON(httpResp.Body, &resp); err != nil {
			return nil, nil, fmt.Errorf("failed to decode non-streaming response: %w", err)
		}
		if resp.Error != nil {
			return nil, nil, utils.WithServiceParams(jsonrpc.FromJSONRPCError(resp.Error), utils.ServiceParamsFromHeader(httpResp.Header))
		}
		return nil, nil, fmt.Errorf("expected %s, got a non-error %s response", sse.ContentEventStream, mediaType)
	}
	return nil, nil, fmt.Errorf("unexpected Content-Type %q", mediaType)
}

// parseSSEStream parses Server-Sent Events and yields JSON-RPC responses.
func parseSSEStream(body io.Reader) iter.Seq2[json.RawMessage, error] {
	return func(yield func(json.RawMessage, error) bool) {
		for data, err := range sse.ParseDataStream(body) {
			if err != nil {
				yield(nil, err)
				return
			}
			var resp jsonrpc.ClientResponse
			if err := json.Unmarshal(data, &resp); err != nil {
				yield(nil, fmt.Errorf("failed to parse SSE data: %w", err))
				return
			}
			if resp.Error != nil {
				yield(nil, jsonrpc.FromJSONRPCError(resp.Error))
				return
			}
			if !yield(resp.Result, nil) {
				return
			}
		}
	}
}

// SendMessage implements [a2a.Transport].
func (t *jsonrpcTransport) SendMessage(ctx context.Context, params ServiceParams, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	result, err := t.sendRequest(ctx, jsonrpc.MethodMessageSend, params, req)
	if err != nil {
		return nil, err
	}

	var sr a2a.StreamResponse
	if err := json.Unmarshal(result, &sr); err != nil {
		return nil, fmt.Errorf("result violates A2A spec - could not determine type: %w; data: %s", err, string(result))
	}
	event := sr.Event

	// SendMessage can return either a Task or a Message
	switch e := event.(type) {
	case *a2a.Task:
		return e, nil
	case *a2a.Message:
		return e, nil
	default:
		return nil, fmt.Errorf("result violates A2A spec - expected Task or Message, got %T: %s", event, string(result))
	}
}

// streamRequestToEvents handles SSE streaming for JSON-RPC methods.
// It converts the SSE stream into a sequence of A2A events.
func (t *jsonrpcTransport) streamRequestToEvents(ctx context.Context, method string, params ServiceParams, req any) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		stream, err := t.openStream(ctx, method, params, req)
		if err != nil {
			yield(nil, err)
			return
		}
		stream(yield)
	}
}

func (t *jsonrpcTransport) openStream(ctx context.Context, method string, params ServiceParams, req any) (iter.Seq2[a2a.Event, error], error) {
	body, header, err := t.sendStreamingRequest(ctx, method, params, req)
	if err != nil {
		return nil, err
	}
	return func(yield func(a2a.Event, error) bool) {
		defer func() {
			if err := body.Close(); err != nil {
				log.Error(ctx, "failed to close http response body", err)
			}
		}()

		for result, err := range parseSSEStream(body) {
			if err != nil {
				yield(nil, utils.WithServiceParams(err, utils.ServiceParamsFromHeader(header)))
				return
			}

			var sr a2a.StreamResponse
			if err := json.Unmarshal(result, &sr); err != nil {
				if !errors.Is(err, eventjson.ErrUnknownEventType) {
					yield(nil, err)
					return
				}
				if streamErr := rest.ParseStreamError(result); streamErr != nil {
					if !yield(streamErr, nil) {
						return
					}
					continue
				}
				fields, err := eventjson.NonNullFields(result)
				if err != nil {
					yield(nil, err)
					return
				}
				if len(fields) == 0 {
					yield(nil, fmt.Errorf("stream response has no payload"))
					return
				}
				log.Debug(ctx, "skipping unknown JSON-RPC stream response", "fields", fields)
				continue
			}
			event := sr.Event

			if !yield(event, nil) {
				return
			}
		}
	}, nil
}

// SendStreamingMessage implements [a2a.Transport].
func (t *jsonrpcTransport) SendStreamingMessage(ctx context.Context, params ServiceParams, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	return t.streamRequestToEvents(ctx, jsonrpc.MethodMessageStream, params, req)
}

// SendLiveMessage implements [LiveTransport]. Every request is sent in a separate streaming call.
func (t *jsonrpcTransport) SendLiveMessage(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) (LiveConn, error) {
	return newHTTPLiveConn(ctx, params, req, func(ctx context.Context, params ServiceParams, req *a2a.StreamRequest) (iter.Seq2[a2a.Event, error], error) {
		return t.openStream(ctx, jsonrpc.MethodSendLiveMessage, params, req)
	})
}

// GetTask implements [a2a.Transport].
func (t *jsonrpcTransport) GetTask(ctx context.Context, params ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	result, err := t.sendRequest(ctx, jsonrpc.MethodTasksGet, params, req)
	if err != nil {
		return nil, err
	}

	var task a2a.Task
	if err := json.Unmarshal(result, &task); err != nil {
		return nil, fmt.Errorf("failed to unmarshal task: %w", err)
	}

	return &task, nil
}

// ListTasks implements [a2a.Transport].
func (t *jsonrpcTransport) ListTasks(ctx context.Context, params ServiceParams, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	result, err := t.sendRequest(ctx, jsonrpc.MethodTasksList, params, req)
	if err != nil {
		return nil, err
	}

	var response a2a.ListTasksResponse
	if err := json.Unmarshal(result, &response); err != nil {
		return nil, fmt.Errorf("failed to unmarshal response: %w", err)
	}

	return &response, nil
}

// CancelTask implements [a2a.Transport].
func (t *jsonrpcTransport) CancelTask(ctx context.Context, params ServiceParams, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	result, err := t.sendRequest(ctx, jsonrpc.MethodTasksCancel, params, req)
	if err != nil {
		return nil, err
	}

	var task a2a.Task
	if err := json.Unmarshal(result, &task); err != nil {
		return nil, fmt.Errorf("failed to unmarshal task: %w", err)
	}

	return &task, nil
}

// SubscribeToTask implements [a2a.Transport].
func (t *jsonrpcTransport) SubscribeToTask(ctx context.Context, params ServiceParams, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	return t.streamRequestToEvents(ctx, jsonrpc.MethodTasksResubscribe, params, req)
}

// GetTaskPushConfig implements [a2a.Transport].
func (t *jsonrpcTransport) GetTaskPushConfig(ctx context.Context, params ServiceParams, req *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error) {
	result, err := t.sendRequest(ctx, jsonrpc.MethodPushConfigGet, params, req)
	if err != nil {
		return nil, err
	}

	var config a2a.PushConfig
	if err := json.Unmarshal(result, &config); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	return &config, nil
}

// ListTaskPushConfig implements [a2a.Transport].
func (t *jsonrpcTransport) ListTaskPushConfigs(ctx context.Context, params ServiceParams, req *a2a.ListTaskPushConfigRequest) ([]*a2a.PushConfig, error) {
	result, err := t.sendRequest(ctx, jsonrpc.MethodPushConfigList, params, req)
	if err != nil {
		return nil, err
	}

	var resp a2a.ListTaskPushConfigResponse
	if err := json.Unmarshal(result, &resp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal configs: %w", err)
	}

	return resp.Configs, nil
}

// CreateTaskPushConfig implements [a2a.Transport].
func (t *jsonrpcTransport) CreateTaskPushConfig(ctx context.Context, params ServiceParams, req *a2a.PushConfig) (*a2a.PushConfig, error) {
	result, err := t.sendRequest(ctx, jsonrpc.MethodPushConfigSet, params, req)
	if err != nil {
		return nil, err
	}

	var config a2a.PushConfig
	if err := json.Unmarshal(result, &config); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	return &config, nil
}

// DeleteTaskPushConfig implements [a2a.Transport].
func (t *jsonrpcTransport) DeleteTaskPushConfig(ctx context.Context, params ServiceParams, req *a2a.DeleteTaskPushConfigRequest) error {
	_, err := t.sendRequest(ctx, jsonrpc.MethodPushConfigDelete, params, req)
	return err
}

// GetExtendedAgentCard implements [a2a.Transport].
func (t *jsonrpcTransport) GetExtendedAgentCard(ctx context.Context, params ServiceParams, req *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
	result, err := t.sendRequest(ctx, jsonrpc.MethodGetExtendedAgentCard, params, req)
	if err != nil {
		return nil, err
	}

	var card a2a.AgentCard
	if err := json.Unmarshal(result, &card); err != nil {
		return nil, fmt.Errorf("failed to unmarshal agent card: %w", err)
	}
	return &card, nil
}

// Destroy implements [a2a.Transport].
func (t *jsonrpcTransport) Destroy() error {
	// HTTP client doesn't need explicit cleanup in most cases
	// If a custom client with cleanup is needed, implement via options
	return nil
}
