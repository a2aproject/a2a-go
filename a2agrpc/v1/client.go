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

package a2agrpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"strings"
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1/pbconv"
	"github.com/a2aproject/a2a-go/v2/internal/grpcutil"
	"github.com/a2aproject/a2a-go/v2/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protowire"
)

// WithGRPCTransport create a gRPC transport implementation which will use the provided [grpc.DialOption]s during connection establishment.
func WithGRPCTransport(opts ...grpc.DialOption) a2aclient.FactoryOption {
	return a2aclient.WithCompatTransport(
		a2a.Version11,
		a2a.TransportProtocolGRPC,
		a2aclient.TransportFactoryFn(func(ctx context.Context, card *a2a.AgentCard, iface *a2a.AgentInterface) (a2aclient.Transport, error) {
			conn, err := grpc.NewClient(iface.URL, opts...)
			if err != nil {
				return nil, err
			}
			return NewGRPCTransport(conn), nil
		}),
	)
}

// NewGRPCTransport exposes a method for direct A2A gRPC protocol handler.
func NewGRPCTransport(conn *grpc.ClientConn) a2aclient.Transport {
	return &grpcTransport{
		client:      a2apb.NewA2AServiceClient(conn),
		closeConnFn: func() error { return conn.Close() },
	}
}

// NewGRPCTransportFromClient creates a gRPC transport where the connection is managed
// externally and encapsulated in the service client. The transport's Destroy method is a no-op.
func NewGRPCTransportFromClient(client a2apb.A2AServiceClient) a2aclient.Transport {
	return &grpcTransport{
		client:      client,
		closeConnFn: func() error { return nil },
	}
}

// grpcTransport implements Transport by delegating to a2apb.A2AServiceClient.
type grpcTransport struct {
	client      a2apb.A2AServiceClient
	closeConnFn func() error
}

var _ a2aclient.LiveTransport = (*grpcTransport)(nil)

// A2A protocol methods

func (c *grpcTransport) GetTask(ctx context.Context, params a2aclient.ServiceParams, req *a2a.GetTaskRequest) (*a2a.Task, error) {
	pbReq, err := pbconv.ToProtoGetTaskRequest(req)
	if err != nil {
		return nil, err
	}

	var md grpcutil.CallMetadata
	pbTask, err := c.client.GetTask(withGRPCMetadata(ctx, params), pbReq, md.CallOptions()...)
	if err != nil {
		return nil, md.FromGRPCError(err)
	}

	return pbconv.FromProtoTask(pbTask)
}

func (c *grpcTransport) ListTasks(ctx context.Context, params a2aclient.ServiceParams, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	pbReq, err := pbconv.ToProtoListTasksRequest(req)
	if err != nil {
		return nil, err
	}

	var md grpcutil.CallMetadata
	pbResp, err := c.client.ListTasks(withGRPCMetadata(ctx, params), pbReq, md.CallOptions()...)
	if err != nil {
		return nil, md.FromGRPCError(err)
	}

	return pbconv.FromProtoListTasksResponse(pbResp)
}

func (c *grpcTransport) CancelTask(ctx context.Context, params a2aclient.ServiceParams, req *a2a.CancelTaskRequest) (*a2a.Task, error) {
	pbReq, err := pbconv.ToProtoCancelTaskRequest(req)
	if err != nil {
		return nil, err
	}

	var md grpcutil.CallMetadata
	pbTask, err := c.client.CancelTask(withGRPCMetadata(ctx, params), pbReq, md.CallOptions()...)
	if err != nil {
		return nil, md.FromGRPCError(err)
	}

	return pbconv.FromProtoTask(pbTask)
}

func (c *grpcTransport) SendMessage(ctx context.Context, params a2aclient.ServiceParams, req *a2a.SendMessageRequest) (a2a.SendMessageResult, error) {
	pbReq, err := pbconv.ToProtoSendMessageRequest(req)
	if err != nil {
		return nil, err
	}

	var md grpcutil.CallMetadata
	pbResp, err := c.client.SendMessage(withGRPCMetadata(ctx, params), pbReq, md.CallOptions()...)
	if err != nil {
		return nil, md.FromGRPCError(err)
	}

	return pbconv.FromProtoSendMessageResponse(pbResp)
}

func (c *grpcTransport) SubscribeToTask(ctx context.Context, params a2aclient.ServiceParams, req *a2a.SubscribeToTaskRequest) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		pbReq, err := pbconv.ToProtoSubscribeToTaskRequest(req)
		if err != nil {
			yield(nil, err)
			return
		}

		var md grpcutil.CallMetadata
		stream, err := c.client.SubscribeToTask(withGRPCMetadata(ctx, params), pbReq, md.CallOptions()...)
		if err != nil {
			yield(nil, md.FromGRPCError(err))
			return
		}

		drainEventStream(stream, yield)
	}
}

func (c *grpcTransport) SendStreamingMessage(ctx context.Context, params a2aclient.ServiceParams, req *a2a.SendMessageRequest) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		pbReq, err := pbconv.ToProtoSendMessageRequest(req)
		if err != nil {
			yield(nil, err)
			return
		}

		var md grpcutil.CallMetadata
		stream, err := c.client.SendStreamingMessage(withGRPCMetadata(ctx, params), pbReq, md.CallOptions()...)
		if err != nil {
			yield(nil, md.FromGRPCError(err))
			return
		}

		drainEventStream(stream, yield)
	}
}

func (c *grpcTransport) SendLiveMessage(ctx context.Context, params a2aclient.ServiceParams, req *a2a.StreamRequest) (a2aclient.LiveConn, error) {
	pbReq, err := pbconv.ToProtoStreamRequest(req)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	var md grpcutil.CallMetadata
	stream, err := c.client.SendLiveMessage(withGRPCMetadata(ctx, params), md.CallOptions()...)
	if err != nil {
		cancel()
		return nil, md.FromGRPCError(err)
	}
	// io.EOF means the server ended the stream. Its status is returned by Events.
	if err := stream.Send(pbReq); err != nil && !errors.Is(err, io.EOF) {
		cancel()
		return nil, grpcutil.FromGRPCError(err)
	}
	return &grpcLiveConn{stream: stream, cancel: cancel}, nil
}

type grpcLiveConn struct {
	mu     sync.Mutex
	stream grpc.BidiStreamingClient[a2apb.StreamRequest, a2apb.StreamResponse]
	cancel context.CancelFunc
}

// Send ignores params because gRPC sends service parameters only when the stream opens.
func (c *grpcLiveConn) Send(ctx context.Context, params a2aclient.ServiceParams, req *a2a.StreamRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pbReq, err := pbconv.ToProtoStreamRequest(req)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return grpcutil.FromGRPCError(c.stream.Send(pbReq))
}

func (c *grpcLiveConn) CloseSend() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stream.CloseSend()
}

func (c *grpcLiveConn) Events() iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		defer c.cancel()
		drainEventStream(c.stream, yield)
	}
}

func drainEventStream(stream grpc.ServerStreamingClient[a2apb.StreamResponse], yield func(a2a.Event, error) bool) {
	for {
		pResp, err := stream.Recv()
		if err == io.EOF {
			return
		}
		if err != nil {
			yield(nil, grpcutil.FromGRPCErrorWithMetadata(err, grpcutil.StreamMetadata(stream)...))
			return
		}

		resp, err := pbconv.FromProtoStreamResponse(pResp)
		if errors.Is(err, pbconv.ErrUnsupportedStreamResponse) {
			var fields []protowire.Number
			for data := pResp.ProtoReflect().GetUnknown(); len(data) > 0; {
				number, _, n := protowire.ConsumeField(data)
				if n < 0 {
					break
				}
				fields = append(fields, number)
				data = data[n:]
			}
			log.Debug(stream.Context(), "skipping unsupported gRPC stream response", "payload_type", fmt.Sprintf("%T", pResp.Payload), "unknown_fields", fields)
			continue
		}
		if err != nil {
			yield(nil, err)
			return
		}

		if !yield(resp, nil) {
			return
		}
	}
}

func (c *grpcTransport) GetTaskPushConfig(ctx context.Context, params a2aclient.ServiceParams, req *a2a.GetTaskPushConfigRequest) (*a2a.PushConfig, error) {
	pbReq, err := pbconv.ToProtoGetTaskPushConfigRequest(req)
	if err != nil {
		return nil, err
	}

	var md grpcutil.CallMetadata
	pbConfig, err := c.client.GetTaskPushNotificationConfig(withGRPCMetadata(ctx, params), pbReq, md.CallOptions()...)
	if err != nil {
		return nil, md.FromGRPCError(err)
	}

	return pbconv.FromProtoTaskPushConfig(pbConfig)
}

func (c *grpcTransport) ListTaskPushConfigs(ctx context.Context, params a2aclient.ServiceParams, req *a2a.ListTaskPushConfigRequest) ([]*a2a.PushConfig, error) {
	pbReq, err := pbconv.ToProtoListTaskPushConfigRequest(req)
	if err != nil {
		return nil, err
	}

	var md grpcutil.CallMetadata
	pbResp, err := c.client.ListTaskPushNotificationConfigs(withGRPCMetadata(ctx, params), pbReq, md.CallOptions()...)
	if err != nil {
		return nil, md.FromGRPCError(err)
	}
	resp, err := pbconv.FromProtoListTaskPushConfigResponse(pbResp)
	if err != nil {
		return nil, err
	}

	return resp.Configs, nil
}

func (c *grpcTransport) CreateTaskPushConfig(ctx context.Context, params a2aclient.ServiceParams, req *a2a.PushConfig) (*a2a.PushConfig, error) {
	pbReq, err := pbconv.ToProtoTaskPushConfig(req)
	if err != nil {
		return nil, err
	}

	var md grpcutil.CallMetadata
	pbConfig, err := c.client.CreateTaskPushNotificationConfig(withGRPCMetadata(ctx, params), pbReq, md.CallOptions()...)
	if err != nil {
		return nil, md.FromGRPCError(err)
	}

	return pbconv.FromProtoTaskPushConfig(pbConfig)
}

func (c *grpcTransport) DeleteTaskPushConfig(ctx context.Context, params a2aclient.ServiceParams, req *a2a.DeleteTaskPushConfigRequest) error {
	pbReq, err := pbconv.ToProtoDeleteTaskPushConfigRequest(req)
	if err != nil {
		return err
	}

	var md grpcutil.CallMetadata
	_, err = c.client.DeleteTaskPushNotificationConfig(withGRPCMetadata(ctx, params), pbReq, md.CallOptions()...)

	return md.FromGRPCError(err)
}

func (c *grpcTransport) GetExtendedAgentCard(ctx context.Context, params a2aclient.ServiceParams, req *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
	pReq, err := pbconv.ToProtoGetExtendedAgentCardRequest(req)
	if err != nil {
		return nil, err
	}

	var md grpcutil.CallMetadata
	pCard, err := c.client.GetExtendedAgentCard(withGRPCMetadata(ctx, params), pReq, md.CallOptions()...)
	if err != nil {
		return nil, md.FromGRPCError(err)
	}

	return pbconv.FromProtoAgentCard(pCard)
}

func (c *grpcTransport) Destroy() error {
	return c.closeConnFn()
}

func withGRPCMetadata(ctx context.Context, params a2aclient.ServiceParams) context.Context {
	if len(params) == 0 {
		return ctx
	}
	meta, ok := metadata.FromOutgoingContext(ctx)
	if !ok {
		meta = metadata.MD{}
	}
	for k, vals := range params {
		meta[strings.ToLower(k)] = vals
	}
	return metadata.NewOutgoingContext(ctx, meta)
}
