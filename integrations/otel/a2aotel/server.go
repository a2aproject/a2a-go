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

package a2aotel

import (
	"context"
	"errors"
	"iter"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aplugin"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
)

// NewServerPlugin returns an [a2asrv.Plugin] which traces every call handled by the server.
//
// When the call is handled within a local HTTP or gRPC server span, for example one created by otelhttp
// or otelgrpc, the plugin adds the A2A attributes to that span instead of creating a nested one. HTTP
// server spans are renamed to the A2A method name, gRPC server spans keep their name. Otherwise, the plugin
// creates an A2A server span, using the trace context received in the call service parameters as its parent
// when the context doesn't carry a span. The agent runs in the same trace context, also on cluster mode workers,
// which receive the call service parameters but not the context of the call.
func NewServerPlugin(opts ...ServerOption) a2asrv.Plugin {
	cfg := newServerConfig(opts)
	if !cfg.enabled {
		return a2aplugin.Server(pluginName, a2aplugin.ServerHooks{})
	}
	s := &serverInstrumentation{
		tracer:          cfg.tracer(),
		propagators:     cfg.propagators,
		agentAttributes: agentAttributes(cfg.agentCard),
		publicEndpoint:  cfg.publicEndpoint,
	}
	return a2aplugin.Server(pluginName, a2aplugin.ServerHooks{WrapCall: s.wrapCall, BeforeExecute: s.beforeExecute})
}

type serverInstrumentation struct {
	tracer          trace.Tracer
	propagators     propagation.TextMapPropagator
	agentAttributes []attribute.KeyValue
	publicEndpoint  bool
}

func (s *serverInstrumentation) wrapCall(next a2asrv.CallHandler) a2asrv.CallHandler {
	return func(ctx context.Context, callCtx *a2asrv.CallContext, req a2asrv.Request) iter.Seq2[any, error] {
		return func(yield func(any, error) bool) {
			method := methodName(callCtx.Method())
			spanCtx, span, owned := s.startSpan(ctx, callCtx, method, s.requestAttributes(callCtx, method, req))
			observer := newCallObserver(req.Payload)
			defer func() {
				finishSpan(span, observer, a2a.ErrorReason)
				if owned {
					span.End()
				}
			}()

			for payload, err := range next(spanCtx, callCtx, req) {
				observedErr := err
				if errors.Is(err, context.Canceled) && errors.Is(ctx.Err(), context.Canceled) {
					observedErr = nil
				}
				observer.observe(payload, observedErr)
				if !yield(payload, err) {
					return
				}
			}
		}
	}
}

// startSpan returns the span describing the call and whether the plugin owns it and must end it.
func (s *serverInstrumentation) startSpan(ctx context.Context, callCtx *a2asrv.CallContext, method string, attrs []attribute.KeyValue) (context.Context, trace.Span, bool) {
	current := trace.SpanFromContext(ctx)
	switch detectTransportSpan(current) {
	case transportSpanHTTP:
		current.SetName(method)
		current.SetAttributes(attrs...)
		return ctx, current, false
	case transportSpanGRPC:
		current.SetAttributes(attrs...)
		return ctx, current, false
	}

	spanOpts := []trace.SpanStartOption{
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attrs...),
	}
	if !trace.SpanContextFromContext(ctx).IsValid() {
		extracted := s.propagators.Extract(ctx, serverParamsCarrier{params: callCtx.ServiceParams()})
		if s.publicEndpoint {
			spanOpts = append(spanOpts, trace.WithNewRoot())
			if remote := trace.SpanContextFromContext(extracted); remote.IsValid() {
				spanOpts = append(spanOpts, trace.WithLinks(trace.Link{SpanContext: remote}))
			}
		} else {
			ctx = extracted
		}
	}
	spanCtx, span := s.tracer.Start(ctx, method, spanOpts...)
	return spanCtx, span, true
}

// beforeExecute restores the trace context received in the call service parameters when the execution context
// doesn't carry a span, as on cluster mode workers.
func (s *serverInstrumentation) beforeExecute(ctx context.Context, _ *a2asrv.ExecutorContext) (context.Context, error) {
	if s.publicEndpoint || trace.SpanContextFromContext(ctx).IsValid() {
		return ctx, nil
	}
	callCtx, ok := a2asrv.CallContextFrom(ctx)
	if !ok {
		return ctx, nil
	}
	return s.propagators.Extract(ctx, serverParamsCarrier{params: callCtx.ServiceParams()}), nil
}

func (s *serverInstrumentation) requestAttributes(callCtx *a2asrv.CallContext, method string, req a2asrv.Request) []attribute.KeyValue {
	attrs := requestAttributes(method, req.Payload)
	if version := serverProtocolVersion(callCtx); version != "" {
		attrs = append(attrs, a2aProtocolVersionKey.String(version))
	}
	if tenant := callCtx.Tenant(); tenant != "" {
		attrs = append(attrs, a2aTenantKey.String(tenant))
	}
	return append(attrs, s.agentAttributes...)
}

// serverProtocolVersion returns the version served by the transport. Transports which don't declare it
// accept any version, so the version requested by the client is the one used.
func serverProtocolVersion(callCtx *a2asrv.CallContext) string {
	if callCtx.ProtocolVersion != "" {
		return string(callCtx.ProtocolVersion)
	}
	if versions, ok := callCtx.ServiceParams().Get(a2a.SvcParamVersion); ok && len(versions) == 1 {
		return versions[0]
	}
	return ""
}
