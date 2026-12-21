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

package pbconv

import (
	"fmt"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/a2aproject/a2a-go/v2/internal/grpcutil"
	rpccode "google.golang.org/genproto/googleapis/rpc/code"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func toProtoMap(meta map[string]any) (*structpb.Struct, error) {
	if meta == nil {
		return nil, nil
	}
	s, err := structpb.NewStruct(meta)
	if err != nil {
		return nil, fmt.Errorf("failed to convert metadata to proto struct: %w", err)
	}
	return s, nil
}

// ToProtoSendMessageRequest converts a [a2a.SendMessageRequest] to a [a2apb.SendMessageRequest].
func ToProtoSendMessageRequest(req *a2a.SendMessageRequest) (*a2apb.SendMessageRequest, error) {
	// TODO: add validation
	if req == nil {
		return nil, nil
	}

	pMsg, err := toProtoMessage(req.Message)
	if err != nil {
		return nil, err
	}

	pConf, err := toProtoSendMessageConfig(req.Config)
	if err != nil {
		return nil, err
	}

	pMeta, err := toProtoMap(req.Metadata)
	if err != nil {
		return nil, fmt.Errorf("failed to convert metadata to proto struct: %w", err)
	}

	pArtifactUpdates, err := toProtoTaskArtifactUpdateEvents(req.ArtifactUpdates)
	if err != nil {
		return nil, err
	}

	return &a2apb.SendMessageRequest{
		Tenant:          req.Tenant,
		Message:         pMsg,
		Configuration:   pConf,
		Metadata:        pMeta,
		ArtifactUpdates: pArtifactUpdates,
	}, nil
}

func toProtoAuthenticationInfo(auth *a2a.PushAuthInfo) (*a2apb.AuthenticationInfo, error) {
	// TODO: add validation
	if auth == nil {
		return nil, nil
	}
	return &a2apb.AuthenticationInfo{
		Scheme:      auth.Scheme,
		Credentials: auth.Credentials,
	}, nil
}

func toProtoSendMessageConfig(config *a2a.SendMessageConfig) (*a2apb.SendMessageConfiguration, error) {
	if config == nil {
		return nil, nil
	}

	pushConf, err := ToProtoTaskPushConfig(config.PushConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to convert push config: %w", err)
	}

	pConf := &a2apb.SendMessageConfiguration{
		AcceptedOutputModes:        config.AcceptedOutputModes,
		TaskPushNotificationConfig: pushConf,
		ReturnImmediately:          config.ReturnImmediately,
		IfGenerationMatch:          toProtoGeneration(config.IfGenerationMatch),
		TaskView:                   toProtoTaskView(config.TaskView),
	}
	if config.HistoryLength != nil {
		pConf.HistoryLength = new(int32(*config.HistoryLength))
	}
	return pConf, nil
}

// ToProtoGetTaskRequest converts a [a2a.GetTaskRequest] to a [a2apb.GetTaskRequest].
func ToProtoGetTaskRequest(req *a2a.GetTaskRequest) (*a2apb.GetTaskRequest, error) {
	// TODO: add validation
	if req == nil {
		return nil, nil
	}

	result := &a2apb.GetTaskRequest{
		Tenant:            req.Tenant,
		Id:                string(req.ID),
		CurrentGeneration: toProtoGeneration(req.CurrentGeneration),
		View:              toProtoTaskView(req.View),
	}

	if req.HistoryLength != nil {
		result.HistoryLength = new(int32(*req.HistoryLength))
	}

	return result, nil
}

// ToProtoCancelTaskRequest converts a [a2a.CancelTaskRequest] to a [a2apb.CancelTaskRequest].
func ToProtoCancelTaskRequest(req *a2a.CancelTaskRequest) (*a2apb.CancelTaskRequest, error) {
	// TODO: add validation
	if req == nil {
		return nil, nil
	}
	metadata, err := toProtoMap(req.Metadata)
	if err != nil {
		return nil, err
	}
	return &a2apb.CancelTaskRequest{
		Tenant:   req.Tenant,
		Id:       string(req.ID),
		Metadata: metadata,
	}, nil
}

// ToProtoSubscribeToTaskRequest converts a [a2a.SubscribeToTaskRequest] to a [a2apb.SubscribeToTaskRequest].
func ToProtoSubscribeToTaskRequest(req *a2a.SubscribeToTaskRequest) (*a2apb.SubscribeToTaskRequest, error) {
	// TODO: add validation
	if req == nil {
		return nil, nil
	}
	return &a2apb.SubscribeToTaskRequest{
		Tenant:             req.Tenant,
		Id:                 string(req.ID),
		LastSeenGeneration: toProtoGeneration(req.LastSeenGeneration),
	}, nil
}

// ToProtoGetTaskPushConfigRequest converts a [a2a.GetTaskPushConfigRequest] to a [a2apb.GetTaskPushNotificationConfigRequest].
func ToProtoGetTaskPushConfigRequest(req *a2a.GetTaskPushConfigRequest) (*a2apb.GetTaskPushNotificationConfigRequest, error) {
	// TODO: add validation
	if req == nil {
		return nil, nil
	}
	return &a2apb.GetTaskPushNotificationConfigRequest{
		Tenant: req.Tenant,
		TaskId: string(req.TaskID),
		Id:     req.ID,
	}, nil
}

// ToProtoDeleteTaskPushConfigRequest converts a [a2a.DeleteTaskPushConfigRequest] to a [a2apb.DeleteTaskPushNotificationConfigRequest].
func ToProtoDeleteTaskPushConfigRequest(req *a2a.DeleteTaskPushConfigRequest) (*a2apb.DeleteTaskPushNotificationConfigRequest, error) {
	// TODO: add validation
	if req == nil {
		return nil, nil
	}
	return &a2apb.DeleteTaskPushNotificationConfigRequest{
		Tenant: req.Tenant,
		TaskId: string(req.TaskID),
		Id:     req.ID,
	}, nil
}

// ToProtoSendMessageResponse converts a [a2a.SendMessageResult] to a [a2apb.SendMessageResponse].
func ToProtoSendMessageResponse(result a2a.SendMessageResult) (*a2apb.SendMessageResponse, error) {
	resp := &a2apb.SendMessageResponse{}
	switch r := result.(type) {
	case *a2a.Message:
		pMsg, err := toProtoMessage(r)
		if err != nil {
			return nil, err
		}
		resp.Payload = &a2apb.SendMessageResponse_Message{Message: pMsg}
	case *a2a.Task:
		pTask, err := ToProtoTask(r)
		if err != nil {
			return nil, err
		}
		resp.Payload = &a2apb.SendMessageResponse_Task{Task: pTask}
	default:
		return nil, fmt.Errorf("unsupported SendMessageResult type: %T", result)
	}
	return resp, nil
}

// ToProtoStreamResponse converts a [a2a.Event] to a [a2apb.StreamResponse].
func ToProtoStreamResponse(event a2a.Event) (*a2apb.StreamResponse, error) {
	resp := &a2apb.StreamResponse{}
	switch e := event.(type) {
	case *a2a.Message:
		pMsg, err := toProtoMessage(e)
		if err != nil {
			return nil, err
		}
		resp.Payload = &a2apb.StreamResponse_Message{Message: pMsg}
	case *a2a.Task:
		pTask, err := ToProtoTask(e)
		if err != nil {
			return nil, err
		}
		resp.Payload = &a2apb.StreamResponse_Task{Task: pTask}
	case *a2a.TaskStatusUpdateEvent:
		pStatus, err := toProtoTaskStatus(e.Status)
		if err != nil {
			return nil, err
		}
		metadata, err := toProtoMap(e.Metadata)
		if err != nil {
			return nil, err
		}
		resp.Payload = &a2apb.StreamResponse_StatusUpdate{StatusUpdate: &a2apb.TaskStatusUpdateEvent{
			ContextId:  e.ContextID,
			Status:     pStatus,
			TaskId:     string(e.TaskID),
			Metadata:   metadata,
			Generation: int64(e.Generation),
			Timestamp:  toProtoTimestamp(e.Timestamp),
		}}
	case *a2a.TaskArtifactUpdateEvent:
		pUpdate, err := toProtoTaskArtifactUpdateEvent(e)
		if err != nil {
			return nil, err
		}
		resp.Payload = &a2apb.StreamResponse_ArtifactUpdate{
			ArtifactUpdate: pUpdate,
		}
	case *a2a.TaskMessageUpdateEvent:
		pMsg, err := toProtoMessage(e.Message)
		if err != nil {
			return nil, err
		}
		metadata, err := toProtoMap(e.Metadata)
		if err != nil {
			return nil, err
		}
		resp.Payload = &a2apb.StreamResponse_MessageUpdate{
			MessageUpdate: &a2apb.TaskMessageUpdateEvent{
				TaskId:     string(e.TaskID),
				ContextId:  e.ContextID,
				Message:    pMsg,
				Metadata:   metadata,
				Generation: int64(e.Generation),
				Timestamp:  toProtoTimestamp(e.Timestamp),
			}}
	case *a2a.StreamError:
		metadata, err := toProtoMap(e.Metadata)
		if err != nil {
			return nil, err
		}
		resp.Payload = &a2apb.StreamResponse_Error{Error: &a2apb.StreamError{
			TaskId:      string(e.TaskID),
			Code:        rpccode.Code(grpcutil.CodeFromError(e.Err)).String(),
			Message:     e.Message,
			ReferenceId: e.ReferenceID,
			Metadata:    metadata,
		}}
	default:
		return nil, fmt.Errorf("unsupported Event type: %T", event)
	}
	return resp, nil
}

// ToProtoStreamRequest converts a [a2a.StreamRequest] to a [a2apb.StreamRequest].
func ToProtoStreamRequest(req *a2a.StreamRequest) (*a2apb.StreamRequest, error) {
	if req == nil {
		return nil, nil
	}
	result := &a2apb.StreamRequest{Tenant: req.Tenant}
	switch {
	case req.Request != nil && req.Subscribe != nil:
		return nil, fmt.Errorf("stream request must have exactly one payload")
	case req.Request != nil:
		pReq, err := ToProtoSendMessageRequest(req.Request)
		if err != nil {
			return nil, err
		}
		result.Payload = &a2apb.StreamRequest_Request{Request: pReq}
	case req.Subscribe != nil:
		pReq, err := ToProtoSubscribeToTaskRequest(req.Subscribe)
		if err != nil {
			return nil, err
		}
		result.Payload = &a2apb.StreamRequest_Subscribe{Subscribe: pReq}
	}
	return result, nil
}

func toProtoMessage(msg *a2a.Message) (*a2apb.Message, error) {
	// TODO: add validation
	if msg == nil {
		return nil, nil
	}

	parts, err := toProtoParts(msg.Parts)
	if err != nil {
		return nil, fmt.Errorf("failed to convert parts: %w", err)
	}

	pMetadata, err := toProtoMap(msg.Metadata)
	if err != nil {
		return nil, fmt.Errorf("failed to convert metadata to proto struct: %w", err)
	}
	var taskIDs []string
	if msg.ReferenceTasks != nil {
		taskIDs = make([]string, len(msg.ReferenceTasks))
		for i, tid := range msg.ReferenceTasks {
			taskIDs[i] = string(tid)
		}
	}

	return &a2apb.Message{
		MessageId:        msg.ID,
		ContextId:        msg.ContextID,
		Extensions:       msg.Extensions,
		Parts:            parts,
		Role:             toProtoRole(msg.Role),
		TaskId:           string(msg.TaskID),
		Metadata:         pMetadata,
		ReferenceTaskIds: taskIDs,
	}, nil
}

func toProtoMessages(msgs []*a2a.Message) ([]*a2apb.Message, error) {
	pMsgs := make([]*a2apb.Message, len(msgs))
	for i, msg := range msgs {
		pMsg, err := toProtoMessage(msg)
		if err != nil {
			return nil, fmt.Errorf("failed to convert message: %w", err)
		}
		pMsgs[i] = pMsg
	}
	return pMsgs, nil
}

func toProtoDataPart(part a2a.Data) (*a2apb.Part_Data, error) {
	value, err := structpb.NewValue(part.Value)
	if err != nil {
		return nil, fmt.Errorf("failed to convert data to proto value: %w", err)
	}
	return &a2apb.Part_Data{Data: value}, nil
}

func toProtoPart(part a2a.Part) (*a2apb.Part, error) {
	// TODO: add validation
	meta, err := toProtoMap(part.Metadata)
	if err != nil {
		return nil, fmt.Errorf("failed to convert metadata to proto struct: %w", err)
	}

	pPart := &a2apb.Part{
		Metadata:  meta,
		Filename:  part.Filename,
		MediaType: part.MediaType,
	}

	switch content := part.Content.(type) {
	case a2a.Text:
		pPart.Content = &a2apb.Part_Text{Text: string(content)}
	case a2a.Raw:
		pPart.Content = &a2apb.Part_Raw{Raw: content}
	case a2a.Data:
		pPart.Content, err = toProtoDataPart(content)
		if err != nil {
			return nil, fmt.Errorf("failed to convert data to proto value: %w", err)
		}
	case a2a.URL:
		pPart.Content = &a2apb.Part_Url{Url: string(content)}
	default:
		return nil, fmt.Errorf("unsupported part type: %T", content)
	}
	return pPart, nil
}

func toProtoParts(parts a2a.ContentParts) ([]*a2apb.Part, error) {
	pParts := make([]*a2apb.Part, len(parts))
	for i, part := range parts {
		pPart, err := toProtoPart(*part)
		if err != nil {
			return nil, fmt.Errorf("failed to convert part: %w", err)
		}
		pParts[i] = pPart
	}
	return pParts, nil
}

func toProtoRole(role a2a.MessageRole) a2apb.Role {
	switch role {
	case a2a.MessageRoleUser:
		return a2apb.Role_ROLE_USER
	case a2a.MessageRoleAgent:
		return a2apb.Role_ROLE_AGENT
	default:
		return a2apb.Role_ROLE_UNSPECIFIED
	}
}

func toProtoTaskState(state a2a.TaskState) a2apb.TaskState {
	if code, ok := a2apb.TaskState_value[string(state)]; ok {
		return a2apb.TaskState(code)
	}
	return a2apb.TaskState_TASK_STATE_UNSPECIFIED
}

func toProtoTaskView(view a2a.TaskView) a2apb.TaskView {
	return a2apb.TaskView(a2apb.TaskView_value[string(view)])
}

func toProtoTimestamp(t *a2a.Timestamp) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(t.Time)
}

func toProtoGeneration(g *a2a.TaskGeneration) *int64 {
	if g == nil {
		return nil
	}
	return new(int64(*g))
}

func toProtoTimeline(entries []*a2a.TimelineEntry) ([]*a2apb.TimelineEntry, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	result := make([]*a2apb.TimelineEntry, len(entries))
	for i, entry := range entries {
		pEntry := &a2apb.TimelineEntry{Generation: int64(entry.Generation), Timestamp: toProtoTimestamp(entry.Timestamp)}
		switch {
		case entry.Message != nil:
			pMsg, err := toProtoMessage(entry.Message)
			if err != nil {
				return nil, fmt.Errorf("failed to convert timeline message: %w", err)
			}
			pEntry.Entry = &a2apb.TimelineEntry_Message{Message: pMsg}
		case entry.Status != nil:
			pStatus, err := toProtoTaskStatus(*entry.Status)
			if err != nil {
				return nil, fmt.Errorf("failed to convert timeline status: %w", err)
			}
			pEntry.Entry = &a2apb.TimelineEntry_Status{Status: pStatus}
		}
		result[i] = pEntry
	}
	return result, nil
}

func toProtoTaskStatus(status a2a.TaskStatus) (*a2apb.TaskStatus, error) {
	message, err := toProtoMessage(status.Message)
	if err != nil {
		return nil, fmt.Errorf("failed to convert message for task status: %w", err)
	}

	pStatus := &a2apb.TaskStatus{
		State:   toProtoTaskState(status.State),
		Message: message,
	}
	if status.Timestamp != nil {
		pStatus.Timestamp = timestamppb.New(*status.Timestamp)
	}

	return pStatus, nil
}

func toProtoArtifact(artifact *a2a.Artifact) (*a2apb.Artifact, error) {
	// TODO: add validation
	if artifact == nil {
		return nil, nil
	}

	metadata, err := toProtoMap(artifact.Metadata)
	if err != nil {
		return nil, fmt.Errorf("failed to convert metadata to proto struct: %w", err)
	}

	parts, err := toProtoParts(artifact.Parts)
	if err != nil {
		return nil, fmt.Errorf("failed to convert to proto parts: %w", err)
	}

	return &a2apb.Artifact{
		ArtifactId:      string(artifact.ID),
		Name:            artifact.Name,
		Description:     artifact.Description,
		Parts:           parts,
		Metadata:        metadata,
		Extensions:      artifact.Extensions,
		StartGeneration: int64(artifact.StartGeneration),
		EndGeneration:   int64(artifact.EndGeneration),
		Role:            toProtoRole(artifact.Role),
		UpdatedAt:       toProtoTimestamp(artifact.UpdatedAt),
	}, nil
}

func toProtoTaskArtifactUpdateEvent(e *a2a.TaskArtifactUpdateEvent) (*a2apb.TaskArtifactUpdateEvent, error) {
	if e == nil {
		return nil, nil
	}
	pArtifact, err := toProtoArtifact(e.Artifact)
	if err != nil {
		return nil, err
	}
	metadata, err := toProtoMap(e.Metadata)
	if err != nil {
		return nil, err
	}
	return &a2apb.TaskArtifactUpdateEvent{
		Append:     e.Append,
		Artifact:   pArtifact,
		ContextId:  e.ContextID,
		LastChunk:  e.LastChunk,
		TaskId:     string(e.TaskID),
		Metadata:   metadata,
		Generation: int64(e.Generation),
	}, nil
}

func toProtoTaskArtifactUpdateEvents(events []*a2a.TaskArtifactUpdateEvent) ([]*a2apb.TaskArtifactUpdateEvent, error) {
	if len(events) == 0 {
		return nil, nil
	}
	result := make([]*a2apb.TaskArtifactUpdateEvent, len(events))
	for i, e := range events {
		pEvent, err := toProtoTaskArtifactUpdateEvent(e)
		if err != nil {
			return nil, fmt.Errorf("failed to convert artifact update: %w", err)
		}
		result[i] = pEvent
	}
	return result, nil
}

func toProtoArtifacts(artifacts []*a2a.Artifact) ([]*a2apb.Artifact, error) {
	result := make([]*a2apb.Artifact, len(artifacts))
	for i, artifact := range artifacts {
		pArtifact, err := toProtoArtifact(artifact)
		if err != nil {
			return nil, fmt.Errorf("failed to convert artifact: %w", err)
		}
		if pArtifact != nil {
			result[i] = pArtifact
		}
	}
	return result, nil
}

// ToProtoTask converts a [a2a.Task] to a [a2apb.Task].
func ToProtoTask(task *a2a.Task) (*a2apb.Task, error) {
	// TODO: add validation
	if task == nil {
		return nil, nil
	}

	status, err := toProtoTaskStatus(task.Status)
	if err != nil {
		return nil, fmt.Errorf("failed to convert status: %w", err)
	}

	artifacts, err := toProtoArtifacts(task.Artifacts)
	if err != nil {
		return nil, fmt.Errorf("failed to convert artifacts: %w", err)
	}

	history, err := toProtoMessages(task.History)
	if err != nil {
		return nil, fmt.Errorf("failed to convert history: %w", err)
	}

	metadata, err := toProtoMap(task.Metadata)
	if err != nil {
		return nil, fmt.Errorf("failed to convert metadata to proto struct: %w", err)
	}

	timeline, err := toProtoTimeline(task.Timeline)
	if err != nil {
		return nil, fmt.Errorf("failed to convert timeline: %w", err)
	}

	result := &a2apb.Task{
		Id:         string(task.ID),
		ContextId:  task.ContextID,
		Status:     status,
		Artifacts:  artifacts,
		History:    history,
		Metadata:   metadata,
		Generation: int64(task.Generation),
		Timeline:   timeline,
		UpdatedAt:  toProtoTimestamp(task.UpdatedAt),
		CreatedAt:  toProtoTimestamp(task.CreatedAt),
	}
	return result, nil
}

// ToProtoListTasksRequest converts a [a2a.ListTasksRequest] to a [a2apb.ListTasksRequest].
func ToProtoListTasksRequest(request *a2a.ListTasksRequest) (*a2apb.ListTasksRequest, error) {
	if request == nil {
		return nil, nil
	}

	var lastUpdatedAfter *timestamppb.Timestamp
	if request.StatusTimestampAfter != nil {
		lastUpdatedAfter = timestamppb.New(*request.StatusTimestampAfter)
	}
	pbReq := &a2apb.ListTasksRequest{
		Tenant:               request.Tenant,
		ContextId:            request.ContextID,
		Status:               toProtoTaskState(request.Status),
		PageToken:            request.PageToken,
		StatusTimestampAfter: lastUpdatedAfter,
		IncludeArtifacts:     new(request.IncludeArtifacts),
		View:                 toProtoTaskView(request.View),
	}
	if request.PageSize != 0 {
		pbReq.PageSize = new(int32(request.PageSize))
	}
	if request.HistoryLength != nil {
		pbReq.HistoryLength = new(int32(*request.HistoryLength))
	}
	return pbReq, nil
}

// ToProtoListTasksResponse converts a [a2a.ListTasksResponse] to a [a2apb.ListTasksResponse].
func ToProtoListTasksResponse(response *a2a.ListTasksResponse) (*a2apb.ListTasksResponse, error) {
	// TODO: add validation
	if response == nil {
		return nil, nil
	}
	tasks := make([]*a2apb.Task, len(response.Tasks))
	for i, task := range response.Tasks {
		taskProto, err := ToProtoTask(task)
		if err != nil {
			return nil, fmt.Errorf("failed to convert task: %w", err)
		}
		tasks[i] = taskProto
	}

	result := &a2apb.ListTasksResponse{
		Tasks:         tasks,
		TotalSize:     int32(response.TotalSize),
		PageSize:      int32(response.PageSize),
		NextPageToken: response.NextPageToken,
	}
	return result, nil
}

// ToProtoTaskPushConfig converts a [a2a.PushConfig] to a [a2apb.TaskPushNotificationConfig].
func ToProtoTaskPushConfig(config *a2a.PushConfig) (*a2apb.TaskPushNotificationConfig, error) {
	// TODO: add validation
	if config == nil {
		return nil, nil
	}

	auth, err := toProtoAuthenticationInfo(config.Auth)
	if err != nil {
		return nil, fmt.Errorf("failed to convert authentication info: %w", err)
	}

	pConf := &a2apb.TaskPushNotificationConfig{
		Tenant:          config.Tenant,
		TaskId:          string(config.TaskID),
		Id:              config.ID,
		Url:             config.URL,
		Token:           config.Token,
		Authentication:  auth,
		ProtocolVersion: string(config.ProtocolVersion),
	}

	return pConf, nil
}

// ToProtoListTaskPushConfigResponse converts a [a2a.ListTaskPushConfigResponse] to a [a2apb.ListTaskPushNotificationConfigResponse].
func ToProtoListTaskPushConfigResponse(req *a2a.ListTaskPushConfigResponse) (*a2apb.ListTaskPushNotificationConfigsResponse, error) {
	if req == nil {
		return nil, nil
	}
	configs := make([]*a2apb.TaskPushNotificationConfig, len(req.Configs))
	for i, config := range req.Configs {
		configProto, err := ToProtoTaskPushConfig(config)
		if err != nil {
			return nil, fmt.Errorf("failed to convert config: %w", err)
		}
		configs[i] = configProto
	}
	return &a2apb.ListTaskPushNotificationConfigsResponse{
		Configs:       configs,
		NextPageToken: req.NextPageToken,
	}, nil
}

// ToProtoListTaskPushConfigRequest converts a [a2a.ListTaskPushConfigRequest] to a [a2apb.ListTaskPushNotificationConfigRequest].
func ToProtoListTaskPushConfigRequest(req *a2a.ListTaskPushConfigRequest) (*a2apb.ListTaskPushNotificationConfigsRequest, error) {
	// TODO: add validation
	if req == nil {
		return nil, nil
	}
	return &a2apb.ListTaskPushNotificationConfigsRequest{
		Tenant:    req.Tenant,
		TaskId:    string(req.TaskID),
		PageSize:  int32(req.PageSize),
		PageToken: req.PageToken,
	}, nil
}

func toProtoSupportedInterfaces(interfaces []*a2a.AgentInterface) []*a2apb.AgentInterface {
	// TODO: add validation
	pInterfaces := make([]*a2apb.AgentInterface, len(interfaces))
	for i, iface := range interfaces {
		pInterfaces[i] = &a2apb.AgentInterface{
			Url:             iface.URL,
			ProtocolBinding: string(iface.ProtocolBinding),
			Tenant:          iface.Tenant,
			ProtocolVersion: string(iface.ProtocolVersion),
		}
	}
	return pInterfaces
}

func toProtoAgentProvider(provider *a2a.AgentProvider) *a2apb.AgentProvider {
	// TODO: add validation
	if provider == nil {
		return nil
	}
	return &a2apb.AgentProvider{Organization: provider.Org, Url: provider.URL}
}

func toProtoAgentExtensions(extensions []a2a.AgentExtension) ([]*a2apb.AgentExtension, error) {
	pExtensions := make([]*a2apb.AgentExtension, len(extensions))
	for i, ext := range extensions {
		params, err := toProtoMap(ext.Params)
		if err != nil {
			return nil, fmt.Errorf("failed to convert extension params: %w", err)
		}
		pExtensions[i] = &a2apb.AgentExtension{
			Uri:         ext.URI,
			Description: ext.Description,
			Required:    ext.Required,
			Params:      params,
		}
	}
	return pExtensions, nil
}

func toProtoCapabilities(capabilities a2a.AgentCapabilities) (*a2apb.AgentCapabilities, error) {
	// TODO: add validation
	extensions, err := toProtoAgentExtensions(capabilities.Extensions)
	if err != nil {
		return nil, fmt.Errorf("failed to convert extensions: %w", err)
	}

	result := &a2apb.AgentCapabilities{
		Streaming:         new(capabilities.Streaming),
		PushNotifications: new(capabilities.PushNotifications),
		Extensions:        extensions,
		ExtendedAgentCard: new(capabilities.ExtendedAgentCard),
	}
	if capabilities.UserArtifacts {
		result.UserArtifacts = new(true)
	}
	return result, nil
}

func toProtoAuthzOAuthCodeFlow(f *a2a.AuthorizationCodeOAuthFlow) *a2apb.OAuthFlows {
	return &a2apb.OAuthFlows{
		Flow: &a2apb.OAuthFlows_AuthorizationCode{
			AuthorizationCode: &a2apb.AuthorizationCodeOAuthFlow{
				AuthorizationUrl: f.AuthorizationURL,
				TokenUrl:         f.TokenURL,
				RefreshUrl:       f.RefreshURL,
				Scopes:           f.Scopes,
				PkceRequired:     f.PKCERequired,
			},
		},
	}
}

func toProtoCredentialsOAuthFlow(f *a2a.ClientCredentialsOAuthFlow) *a2apb.OAuthFlows {
	return &a2apb.OAuthFlows{
		Flow: &a2apb.OAuthFlows_ClientCredentials{
			ClientCredentials: &a2apb.ClientCredentialsOAuthFlow{
				TokenUrl:   f.TokenURL,
				RefreshUrl: f.RefreshURL,
				Scopes:     f.Scopes,
			},
		},
	}
}

func toProtoImplicitOAuthFlow(f *a2a.ImplicitOAuthFlow) *a2apb.OAuthFlows {
	return &a2apb.OAuthFlows{
		Flow: &a2apb.OAuthFlows_Implicit{
			Implicit: &a2apb.ImplicitOAuthFlow{
				AuthorizationUrl: f.AuthorizationURL,
				RefreshUrl:       f.RefreshURL,
				Scopes:           f.Scopes,
			},
		},
	}
}

func toProtoPasswordOAuthFlows(f *a2a.PasswordOAuthFlow) *a2apb.OAuthFlows {
	return &a2apb.OAuthFlows{
		Flow: &a2apb.OAuthFlows_Password{
			Password: &a2apb.PasswordOAuthFlow{
				TokenUrl:   f.TokenURL,
				RefreshUrl: f.RefreshURL,
				Scopes:     f.Scopes,
			},
		},
	}
}

func toProtoDeviceCodeOAuthFlow(f *a2a.DeviceCodeOAuthFlow) *a2apb.OAuthFlows {
	return &a2apb.OAuthFlows{
		Flow: &a2apb.OAuthFlows_DeviceCode{
			DeviceCode: &a2apb.DeviceCodeOAuthFlow{
				DeviceAuthorizationUrl: f.DeviceAuthorizationURL,
				TokenUrl:               f.TokenURL,
				RefreshUrl:             f.RefreshURL,
				Scopes:                 f.Scopes,
			},
		},
	}
}

func toProtoOAuthFlows(flows a2a.OAuthFlows) (*a2apb.OAuthFlows, error) {
	var result []*a2apb.OAuthFlows
	switch f := flows.(type) {
	case a2a.AuthorizationCodeOAuthFlow:
		result = append(result, toProtoAuthzOAuthCodeFlow(&f))
	case *a2a.AuthorizationCodeOAuthFlow:
		if f != nil {
			result = append(result, toProtoAuthzOAuthCodeFlow(f))
		}
	case a2a.ClientCredentialsOAuthFlow:
		result = append(result, toProtoCredentialsOAuthFlow(&f))
	case *a2a.ClientCredentialsOAuthFlow:
		if f != nil {
			result = append(result, toProtoCredentialsOAuthFlow(f))
		}
	case a2a.ImplicitOAuthFlow:
		result = append(result, toProtoImplicitOAuthFlow(&f))
	case *a2a.ImplicitOAuthFlow:
		if f != nil {
			result = append(result, toProtoImplicitOAuthFlow(f))
		}
	case a2a.PasswordOAuthFlow:
		result = append(result, toProtoPasswordOAuthFlows(&f))
	case *a2a.PasswordOAuthFlow:
		if f != nil {
			result = append(result, toProtoPasswordOAuthFlows(f))
		}
	case a2a.DeviceCodeOAuthFlow:
		result = append(result, toProtoDeviceCodeOAuthFlow(&f))
	case *a2a.DeviceCodeOAuthFlow:
		if f != nil {
			result = append(result, toProtoDeviceCodeOAuthFlow(f))
		}
	default:
		return nil, fmt.Errorf("unsupported OAuthFlows type: %T", f)
	}

	if len(result) == 0 {
		return nil, fmt.Errorf("no OAuthFlows found")
	}

	if len(result) > 1 {
		return nil, fmt.Errorf("only one OAuthFlow is allowed")
	}

	return result[0], nil
}

func toProtoSecurityScheme(scheme a2a.SecurityScheme) (*a2apb.SecurityScheme, error) {
	switch s := scheme.(type) {
	case a2a.APIKeySecurityScheme:
		return &a2apb.SecurityScheme{
			Scheme: &a2apb.SecurityScheme_ApiKeySecurityScheme{
				ApiKeySecurityScheme: &a2apb.APIKeySecurityScheme{
					Name:        s.Name,
					Location:    string(s.Location),
					Description: s.Description,
				},
			},
		}, nil
	case a2a.HTTPAuthSecurityScheme:
		return &a2apb.SecurityScheme{
			Scheme: &a2apb.SecurityScheme_HttpAuthSecurityScheme{
				HttpAuthSecurityScheme: &a2apb.HTTPAuthSecurityScheme{
					Scheme:       s.Scheme,
					Description:  s.Description,
					BearerFormat: s.BearerFormat,
				},
			},
		}, nil
	case a2a.OpenIDConnectSecurityScheme:
		return &a2apb.SecurityScheme{
			Scheme: &a2apb.SecurityScheme_OpenIdConnectSecurityScheme{
				OpenIdConnectSecurityScheme: &a2apb.OpenIdConnectSecurityScheme{
					OpenIdConnectUrl: s.OpenIDConnectURL,
					Description:      s.Description,
				},
			},
		}, nil
	case a2a.MutualTLSSecurityScheme:
		return &a2apb.SecurityScheme{
			Scheme: &a2apb.SecurityScheme_MtlsSecurityScheme{
				MtlsSecurityScheme: &a2apb.MutualTlsSecurityScheme{
					Description: s.Description,
				},
			},
		}, nil
	case a2a.OAuth2SecurityScheme:
		var pFlows *a2apb.OAuthFlows
		var err error
		pFlows, err = toProtoOAuthFlows(s.Flows)
		if err != nil {
			return nil, fmt.Errorf("failed to convert OAuth flows: %w", err)
		}
		return &a2apb.SecurityScheme{
			Scheme: &a2apb.SecurityScheme_Oauth2SecurityScheme{
				Oauth2SecurityScheme: &a2apb.OAuth2SecurityScheme{
					Description:       s.Description,
					Flows:             pFlows,
					Oauth2MetadataUrl: s.Oauth2MetadataURL,
				},
			},
		}, nil
	default:
		return nil, fmt.Errorf("unsupported security scheme type: %T", s)
	}
}

func toProtoSecuritySchemes(schemes a2a.NamedSecuritySchemes) (map[string]*a2apb.SecurityScheme, error) {
	pSchemes := make(map[string]*a2apb.SecurityScheme, len(schemes))
	for name, scheme := range schemes {
		pScheme, err := toProtoSecurityScheme(scheme)
		if err != nil {
			return nil, fmt.Errorf("failed to convert security scheme: %w", err)
		}
		if pScheme != nil {
			pSchemes[string(name)] = pScheme
		}
	}
	return pSchemes, nil
}

func toProtoSecurity(security a2a.SecurityRequirementsOptions) []*a2apb.SecurityRequirement {
	pSecurity := make([]*a2apb.SecurityRequirement, len(security))
	for i, sec := range security {
		pSchemes := make(map[string]*a2apb.StringList)
		for name, scopes := range sec {
			pSchemes[string(name)] = &a2apb.StringList{List: scopes}
		}
		pSecurity[i] = &a2apb.SecurityRequirement{Schemes: pSchemes}
	}
	return pSecurity
}

func toProtoSkills(skills []a2a.AgentSkill) []*a2apb.AgentSkill {
	// TODO: add validation
	pSkills := make([]*a2apb.AgentSkill, len(skills))
	for i, skill := range skills {
		pSkills[i] = &a2apb.AgentSkill{
			Id:                   skill.ID,
			Name:                 skill.Name,
			Description:          skill.Description,
			Tags:                 skill.Tags,
			Examples:             skill.Examples,
			InputModes:           skill.InputModes,
			OutputModes:          skill.OutputModes,
			SecurityRequirements: toProtoSecurity(skill.SecurityRequirements),
		}
	}
	return pSkills
}

func toProtoAgentCardSignatures(in []a2a.AgentCardSignature) ([]*a2apb.AgentCardSignature, error) {
	// TODO: add validation
	if in == nil {
		return nil, nil
	}
	out := make([]*a2apb.AgentCardSignature, len(in))
	for i, v := range in {
		header, err := toProtoMap(v.Header)
		if err != nil {
			return nil, err
		}
		out[i] = &a2apb.AgentCardSignature{
			Protected: v.Protected,
			Signature: v.Signature,
			Header:    header,
		}
	}
	return out, nil
}

// ToProtoAgentCard converts a [a2a.AgentCard] to a [a2apb.AgentCard].
func ToProtoAgentCard(card *a2a.AgentCard) (*a2apb.AgentCard, error) {
	// TODO: add validation
	if card == nil {
		return nil, nil
	}

	capabilities, err := toProtoCapabilities(card.Capabilities)
	if err != nil {
		return nil, fmt.Errorf("failed to convert agent capabilities: %w", err)
	}

	schemes, err := toProtoSecuritySchemes(card.SecuritySchemes)
	if err != nil {
		return nil, fmt.Errorf("failed to convert security schemes: %w", err)
	}

	signatures, err := toProtoAgentCardSignatures(card.Signatures)
	if err != nil {
		return nil, fmt.Errorf("failed to convert signatures: %w", err)
	}

	result := &a2apb.AgentCard{
		Name:                 card.Name,
		Description:          card.Description,
		SupportedInterfaces:  toProtoSupportedInterfaces(card.SupportedInterfaces),
		Provider:             toProtoAgentProvider(card.Provider),
		Version:              card.Version,
		DocumentationUrl:     &card.DocumentationURL,
		Capabilities:         capabilities,
		SecuritySchemes:      schemes,
		SecurityRequirements: toProtoSecurity(card.SecurityRequirements),
		DefaultInputModes:    card.DefaultInputModes,
		DefaultOutputModes:   card.DefaultOutputModes,
		Skills:               toProtoSkills(card.Skills),
		Signatures:           signatures,
		IconUrl:              &card.IconURL,
	}

	return result, nil
}

// ToProtoGetExtendedAgentCardRequest converts a [a2a.GetExtendedAgentCardRequest] to a [a2apb.GetExtendedAgentCardRequest].
func ToProtoGetExtendedAgentCardRequest(req *a2a.GetExtendedAgentCardRequest) (*a2apb.GetExtendedAgentCardRequest, error) {
	if req == nil {
		return nil, nil
	}

	return &a2apb.GetExtendedAgentCardRequest{
		Tenant: req.Tenant,
	}, nil
}
