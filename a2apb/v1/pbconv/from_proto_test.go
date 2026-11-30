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
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2apb/v1"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestFromProtoSendMessageRequest_DataPartJSONValues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		value *structpb.Value
		want  any
	}{
		{name: "object", value: structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{"key": structpb.NewStringValue("value")}}), want: map[string]any{"key": "value"}},
		{name: "boolean", value: structpb.NewBoolValue(true), want: true},
		{name: "false", value: structpb.NewBoolValue(false), want: false},
		{name: "string", value: structpb.NewStringValue("value"), want: "value"},
		{name: "empty string", value: structpb.NewStringValue(""), want: ""},
		{name: "number", value: structpb.NewNumberValue(3.25), want: float64(3.25)},
		{name: "array", value: structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{structpb.NewStringValue("value"), structpb.NewNumberValue(2), structpb.NewBoolValue(false), structpb.NewNullValue()}}), want: []any{"value", float64(2), false, nil}},
		{name: "empty array", value: structpb.NewListValue(&structpb.ListValue{}), want: []any{}},
		{name: "null", value: structpb.NewNullValue(), want: nil},
		{name: "nested object", value: structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{"items": structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{structpb.NewBoolValue(true), structpb.NewNullValue()}})}}), want: map[string]any{"items": []any{true, nil}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			partMetadata := map[string]any{"part": "metadata"}
			messageMetadata := map[string]any{"message": "metadata"}
			requestMetadata := map[string]any{"request": "metadata"}
			req := &a2apb.SendMessageRequest{
				Tenant: "tenant",
				Message: &a2apb.Message{
					MessageId: "message-id", Role: a2apb.Role_ROLE_USER,
					Parts:    []*a2apb.Part{{Content: &a2apb.Part_Data{Data: tt.value}, Metadata: mustMakeProtoMetadata(t, partMetadata)}},
					Metadata: mustMakeProtoMetadata(t, messageMetadata),
				},
				Metadata: mustMakeProtoMetadata(t, requestMetadata),
			}
			got, err := FromProtoSendMessageRequest(req)
			if err != nil {
				t.Fatalf("FromProtoSendMessageRequest() error = %v, want nil", err)
			}
			part := a2a.NewDataPart(tt.want)
			part.Metadata = partMetadata
			message := a2a.NewMessage(a2a.MessageRoleUser, part)
			message.ID = "message-id"
			message.Metadata = messageMetadata
			want := &a2a.SendMessageRequest{Tenant: "tenant", Message: message, Metadata: requestMetadata}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("FromProtoSendMessageRequest() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestFromProto_fromProtoPart(t *testing.T) {
	pData, _ := structpb.NewValue(map[string]any{"key": "value"})
	tests := []struct {
		name    string
		p       *a2apb.Part
		want    a2a.Part
		wantErr bool
	}{
		{
			name: "text",
			p:    &a2apb.Part{Content: &a2apb.Part_Text{Text: "hello"}},
			want: *a2a.NewTextPart("hello"),
		},
		{
			name: "data",
			p:    &a2apb.Part{Content: &a2apb.Part_Data{Data: pData}},
			want: *a2a.NewDataPart(map[string]any{"key": "value"}),
		},
		{
			name: "file with bytes",
			p:    &a2apb.Part{Content: &a2apb.Part_Raw{Raw: []byte("content")}, MediaType: "text/plain", Filename: "Test File"},
			want: a2a.Part{
				Content:   a2a.Raw([]byte("content")),
				Filename:  "Test File",
				MediaType: "text/plain",
			},
		},
		{
			name: "file with uri",
			p: &a2apb.Part{Content: &a2apb.Part_Url{Url: "http://example.com/file"},
				Filename:  "example",
				MediaType: "text/plain",
			},
			want: a2a.Part{
				Content:   a2a.URL("http://example.com/file"),
				Filename:  "example",
				MediaType: "text/plain",
			},
		},
		{
			name:    "unsupported",
			p:       &a2apb.Part{Content: nil},
			wantErr: true,
		},
		{
			name: "text with meta",
			p: &a2apb.Part{
				Content:  &a2apb.Part_Text{Text: "hello"},
				Metadata: mustMakeProtoMetadata(t, map[string]any{"hello": "world"}),
			},
			want: a2a.Part{Content: a2a.Text("hello"), Metadata: map[string]any{"hello": "world"}},
		},
		{
			name: "data with meta",
			p: &a2apb.Part{
				Content:  &a2apb.Part_Data{Data: pData},
				Metadata: mustMakeProtoMetadata(t, map[string]any{"hello": "world"}),
			},
			want: a2a.Part{Content: a2a.Data{Value: map[string]any{"key": "value"}}, Metadata: map[string]any{"hello": "world"}},
		},
		{
			name: "file with meta",
			p: &a2apb.Part{
				Content:   &a2apb.Part_Raw{Raw: []byte("content")},
				Filename:  "Test File",
				MediaType: "text/plain",
				Metadata:  mustMakeProtoMetadata(t, map[string]any{"hello": "world"}),
			},
			want: a2a.Part{Content: a2a.Raw([]byte("content")), Filename: "Test File", MediaType: "text/plain", Metadata: map[string]any{"hello": "world"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := fromProtoPart(tt.p)
			if (err != nil) != tt.wantErr {
				t.Errorf("fromProtoPart() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("fromProtoPart() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFromProto_fromProtoRole(t *testing.T) {
	tests := []struct {
		name string
		in   a2apb.Role
		want a2a.MessageRole
	}{
		{
			name: "user",
			in:   a2apb.Role_ROLE_USER,
			want: a2a.MessageRoleUser,
		},
		{
			name: "agent",
			in:   a2apb.Role_ROLE_AGENT,
			want: a2a.MessageRoleAgent,
		},
		{
			name: "unspecified",
			in:   a2apb.Role_ROLE_UNSPECIFIED,
			want: "",
		},
		{
			name: "invalid",
			in:   99,
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fromProtoRole(tt.in); got != tt.want {
				t.Errorf("fromProtoRole() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFromProto_fromProtoSendMessageConfig(t *testing.T) {
	historyLen := int32(10)
	zeroHistoryLen := int32(0)
	a2aHistoryLen := int(historyLen)
	a2aZeroHistoryLen := int(zeroHistoryLen)

	tests := []struct {
		name    string
		in      *a2apb.SendMessageConfiguration
		want    *a2a.SendMessageConfig
		wantErr bool
	}{
		{
			name: "full config",
			in: &a2apb.SendMessageConfiguration{
				AcceptedOutputModes: []string{"text/plain"},
				ReturnImmediately:   true,
				HistoryLength:       &historyLen,
				TaskPushNotificationConfig: &a2apb.TaskPushNotificationConfig{
					Id:    "test-push-config",
					Url:   "http://example.com/hook",
					Token: "secret",
					Authentication: &a2apb.AuthenticationInfo{
						Scheme:      "Bearer",
						Credentials: "token",
					},
				},
			},
			want: &a2a.SendMessageConfig{
				AcceptedOutputModes: []string{"text/plain"},
				ReturnImmediately:   true,
				HistoryLength:       &a2aHistoryLen,
				PushConfig: &a2a.PushConfig{
					ID:    "test-push-config",
					URL:   "http://example.com/hook",
					Token: "secret",
					Auth: &a2a.PushAuthInfo{
						Scheme:      "Bearer",
						Credentials: "token",
					},
				},
			},
		},
		{
			name: "config with unlimited history only",
			in:   &a2apb.SendMessageConfiguration{},
			want: &a2a.SendMessageConfig{HistoryLength: nil},
		},
		{
			name: "config with zero history",
			in: &a2apb.SendMessageConfiguration{
				HistoryLength: &zeroHistoryLen,
			},
			want: &a2a.SendMessageConfig{HistoryLength: &a2aZeroHistoryLen},
		},
		{
			name: "config with no push notification",
			in: &a2apb.SendMessageConfiguration{
				TaskPushNotificationConfig: nil,
			},
			want: &a2a.SendMessageConfig{},
		},
		{
			name: "nil config",
			in:   nil,
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := fromProtoSendMessageConfig(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("fromProtoSendMessageConfig() error = %v", err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("fromProtoSendMessageConfig() wrong result (-want +got)\ngot = %v\n want %v\ndiff = %s", got, tt.want, diff)
			}
		})
	}
}

func TestFromProto_fromProtoSendMessageRequest(t *testing.T) {
	pMsg := &a2apb.Message{
		MessageId: "test-msg",
		TaskId:    "test-task",
		Role:      a2apb.Role_ROLE_USER,
		Parts: []*a2apb.Part{
			{Content: &a2apb.Part_Text{Text: "hello"}},
		},
	}
	a2aMsg := a2a.Message{
		ID:     "test-msg",
		TaskID: "test-task",
		Role:   a2a.MessageRoleUser,
		Parts:  a2a.ContentParts{{Content: a2a.Text("hello")}},
	}
	historyLen := int32(10)
	a2aHistoryLen := int(historyLen)

	pConf := &a2apb.SendMessageConfiguration{
		ReturnImmediately: true,
		HistoryLength:     &historyLen,
		TaskPushNotificationConfig: &a2apb.TaskPushNotificationConfig{
			Id:              "push-config",
			Url:             "http://example.com/hook",
			Token:           "secret",
			ProtocolVersion: "1.1",
		},
	}
	a2aConf := &a2a.SendMessageConfig{
		ReturnImmediately: true,
		HistoryLength:     &a2aHistoryLen,
		PushConfig: &a2a.PushConfig{
			ID:              "push-config",
			URL:             "http://example.com/hook",
			Token:           "secret",
			ProtocolVersion: "1.1",
		},
	}

	pMeta, _ := structpb.NewStruct(map[string]any{"meta_key": "meta_val"})
	a2aMeta := map[string]any{"meta_key": "meta_val"}

	tests := []struct {
		name    string
		req     *a2apb.SendMessageRequest
		want    *a2a.SendMessageRequest
		wantErr bool
	}{
		{
			name: "full request",
			req: &a2apb.SendMessageRequest{
				Message:       pMsg,
				Configuration: pConf,
				Metadata:      pMeta,
			},
			want: &a2a.SendMessageRequest{
				Message:  &a2aMsg,
				Config:   a2aConf,
				Metadata: a2aMeta,
			},
		},
		{
			name: "missing metadata",
			req:  &a2apb.SendMessageRequest{Message: pMsg, Configuration: pConf},
			want: &a2a.SendMessageRequest{Message: &a2aMsg, Config: a2aConf},
		},
		{
			name: "missing config",
			req:  &a2apb.SendMessageRequest{Message: pMsg, Metadata: pMeta},
			want: &a2a.SendMessageRequest{Message: &a2aMsg, Metadata: a2aMeta},
		},
		{
			name:    "nil request message",
			req:     &a2apb.SendMessageRequest{},
			wantErr: true,
		},
		{
			name: "nil part in message",
			req: &a2apb.SendMessageRequest{
				Message: &a2apb.Message{
					Parts: []*a2apb.Part{nil}},
			},
			wantErr: true,
		},
		{
			name: "config with missing id",
			req: &a2apb.SendMessageRequest{
				Message: pMsg,
				Configuration: &a2apb.SendMessageConfiguration{
					TaskPushNotificationConfig: &a2apb.TaskPushNotificationConfig{
						Url: "http://example.com/hook",
					},
				},
			},
			want: &a2a.SendMessageRequest{
				Message: &a2aMsg,
				Config:  &a2a.SendMessageConfig{PushConfig: &a2a.PushConfig{URL: "http://example.com/hook"}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromProtoSendMessageRequest(tt.req)
			if (err != nil) != tt.wantErr {
				t.Errorf("fromProtoSendMessageRequest() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("fromProtoSendMessageRequest() = %v, want %v", got, tt.want)
				return
			}

			gotBack, err := ToProtoSendMessageRequest(got)
			if err != nil {
				t.Errorf("ToProtoSendMessageRequest() error = %v", err)
				return
			}
			if !reflect.DeepEqual(gotBack, tt.req) {
				t.Errorf("ToProtoSendMessageRequest() = %v, want %v", gotBack, tt.req)
			}
		})
	}
}

func TestFromProto_fromProtoGetTaskRequest(t *testing.T) {
	historyLen := int(10)
	tests := []struct {
		name    string
		req     *a2apb.GetTaskRequest
		want    *a2a.GetTaskRequest
		wantErr bool
	}{
		{
			name: "with history",
			req:  &a2apb.GetTaskRequest{Id: "test", HistoryLength: new(int32(historyLen))},
			want: &a2a.GetTaskRequest{ID: "test", HistoryLength: &historyLen},
		},
		{
			name: "without history",
			req:  &a2apb.GetTaskRequest{Id: "test"},
			want: &a2a.GetTaskRequest{ID: "test"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromProtoGetTaskRequest(tt.req)
			if (err != nil) != tt.wantErr {
				t.Errorf("fromProtoGetTaskRequest() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("fromProtoGetTaskRequest() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFromProto_fromProtoListTasksRequest(t *testing.T) {
	cutOffTime := time.Date(2025, 12, 15, 13, 17, 22, 0, time.UTC)
	tests := []struct {
		name string
		req  *a2apb.ListTasksRequest
		want *a2a.ListTasksRequest
	}{
		{
			name: "with pageSize",
			req:  &a2apb.ListTasksRequest{PageSize: proto.Int32(10)},
			want: &a2a.ListTasksRequest{PageSize: 10},
		},
		{
			name: "with pageToken",
			req:  &a2apb.ListTasksRequest{PageToken: "test"},
			want: &a2a.ListTasksRequest{PageToken: "test"},
		},
		{
			name: "with historyLength",
			req:  &a2apb.ListTasksRequest{HistoryLength: new(int32(10))},
			want: &a2a.ListTasksRequest{HistoryLength: new(10)},
		},
		{
			name: "with 0 historyLength",
			req:  &a2apb.ListTasksRequest{HistoryLength: new(int32(0))},
			want: &a2a.ListTasksRequest{HistoryLength: new(0)},
		},
		{
			name: "with lastUpdatedAfter",
			req:  &a2apb.ListTasksRequest{StatusTimestampAfter: timestamppb.New(cutOffTime)},
			want: &a2a.ListTasksRequest{StatusTimestampAfter: &cutOffTime},
		},
		{
			name: "with includeArtifacts",
			req:  &a2apb.ListTasksRequest{IncludeArtifacts: new(true)},
			want: &a2a.ListTasksRequest{IncludeArtifacts: true},
		},
		{
			name: "with all filters",
			req: &a2apb.ListTasksRequest{
				PageSize:             proto.Int32(10),
				PageToken:            "test",
				HistoryLength:        proto.Int32(10),
				IncludeArtifacts:     new(true),
				StatusTimestampAfter: timestamppb.New(cutOffTime),
			},
			want: &a2a.ListTasksRequest{
				PageSize:             10,
				PageToken:            "test",
				HistoryLength:        new(10),
				IncludeArtifacts:     true,
				StatusTimestampAfter: &cutOffTime,
			},
		},
		{
			name: "without filters",
			req:  &a2apb.ListTasksRequest{},
			want: &a2a.ListTasksRequest{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromProtoListTasksRequest(tt.req)
			if err != nil {
				t.Errorf("fromProtoListTasksRequest() error = %v", err)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("fromProtoListTasksRequest() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFromProto_fromProtoListTasksResponse(t *testing.T) {
	taskID := a2a.NewTaskID()
	tests := []struct {
		name string
		req  *a2apb.ListTasksResponse
		want *a2a.ListTasksResponse
	}{
		{
			name: "success",
			req: &a2apb.ListTasksResponse{
				Tasks: []*a2apb.Task{
					{
						Id:        string(taskID),
						ContextId: "test-context",
						Status:    &a2apb.TaskStatus{State: a2apb.TaskState_TASK_STATE_WORKING},
					},
				},
				TotalSize:     1,
				PageSize:      1,
				NextPageToken: "test",
			},
			want: &a2a.ListTasksResponse{
				Tasks: []*a2a.Task{
					{
						ID:        taskID,
						Status:    a2a.TaskStatus{State: a2a.TaskStateWorking},
						History:   []*a2a.Message{},
						Artifacts: []*a2a.Artifact{},
						ContextID: "test-context",
					},
				},
				TotalSize:     1,
				PageSize:      1,
				NextPageToken: "test",
			},
		},
		{
			name: "empty",
			req: &a2apb.ListTasksResponse{
				Tasks:     []*a2apb.Task{},
				TotalSize: 0,
			},
			want: &a2a.ListTasksResponse{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromProtoListTasksResponse(tt.req)
			if err != nil {
				t.Errorf("fromProtoListTasksResponse() error = %v", err)
				return
			}
			if diff := cmp.Diff(got, tt.want); diff != "" {
				t.Errorf("fromProtoListTasksResponse() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFromProto_fromProtoGetTaskPushConfigRequest(t *testing.T) {
	tests := []struct {
		name    string
		req     *a2apb.GetTaskPushNotificationConfigRequest
		want    *a2a.GetTaskPushConfigRequest
		wantErr bool
	}{
		{
			name: "success",
			req: &a2apb.GetTaskPushNotificationConfigRequest{
				TaskId: "test-task",
				Id:     "test-config",
			},
			want: &a2a.GetTaskPushConfigRequest{
				TaskID: "test-task",
				ID:     "test-config",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromProtoGetTaskPushConfigRequest(tt.req)
			if (err != nil) != tt.wantErr {
				t.Errorf("fromProtoGetTaskPushConfigRequest() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("fromProtoGetTaskPushConfigRequest() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFromProto_fromProtoDeleteTaskPushConfigRequest(t *testing.T) {
	tests := []struct {
		name    string
		req     *a2apb.DeleteTaskPushNotificationConfigRequest
		want    *a2a.DeleteTaskPushConfigRequest
		wantErr bool
	}{
		{
			name: "success",
			req: &a2apb.DeleteTaskPushNotificationConfigRequest{
				TaskId: "test-task",
				Id:     "test-config",
			},
			want: &a2a.DeleteTaskPushConfigRequest{
				TaskID: "test-task",
				ID:     "test-config",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FromProtoDeleteTaskPushConfigRequest(tt.req)
			if (err != nil) != tt.wantErr {
				t.Errorf("fromProtoDeleteTaskPushConfigRequest() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("fromProtoDeleteTaskPushConfigRequest() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFromProto_OAuth2SecuritySchemeJSON(t *testing.T) {
	t.Parallel()

	scopes := map[string]string{"read": "read data"}
	tests := []struct {
		name  string
		flows *a2apb.OAuthFlows
		want  string
	}{
		{
			name: "authorization code",
			flows: &a2apb.OAuthFlows{Flow: &a2apb.OAuthFlows_AuthorizationCode{AuthorizationCode: &a2apb.AuthorizationCodeOAuthFlow{
				AuthorizationUrl: "auth", TokenUrl: "token", Scopes: scopes, PkceRequired: true,
			}}},
			want: `{"authorizationCode":{"authorizationUrl":"auth","tokenUrl":"token","scopes":{"read":"read data"},"pkceRequired":true}}`,
		},
		{
			name: "client credentials",
			flows: &a2apb.OAuthFlows{Flow: &a2apb.OAuthFlows_ClientCredentials{ClientCredentials: &a2apb.ClientCredentialsOAuthFlow{
				TokenUrl: "token", Scopes: scopes,
			}}},
			want: `{"clientCredentials":{"tokenUrl":"token","scopes":{"read":"read data"}}}`,
		},
		{
			name: "implicit",
			flows: &a2apb.OAuthFlows{Flow: &a2apb.OAuthFlows_Implicit{Implicit: &a2apb.ImplicitOAuthFlow{
				AuthorizationUrl: "auth", Scopes: scopes,
			}}},
			want: `{"implicit":{"authorizationUrl":"auth","scopes":{"read":"read data"}}}`,
		},
		{
			name: "password",
			flows: &a2apb.OAuthFlows{Flow: &a2apb.OAuthFlows_Password{Password: &a2apb.PasswordOAuthFlow{
				TokenUrl: "token", Scopes: scopes,
			}}},
			want: `{"password":{"tokenUrl":"token","scopes":{"read":"read data"}}}`,
		},
		{
			name: "device code",
			flows: &a2apb.OAuthFlows{Flow: &a2apb.OAuthFlows_DeviceCode{DeviceCode: &a2apb.DeviceCodeOAuthFlow{
				DeviceAuthorizationUrl: "device", TokenUrl: "token", Scopes: scopes,
			}}},
			want: `{"deviceCode":{"deviceAuthorizationUrl":"device","tokenUrl":"token","scopes":{"read":"read data"}}}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			scheme, err := fromProtoSecurityScheme(&a2apb.SecurityScheme{Scheme: &a2apb.SecurityScheme_Oauth2SecurityScheme{
				Oauth2SecurityScheme: &a2apb.OAuth2SecurityScheme{Flows: tc.flows},
			}})
			if err != nil {
				t.Fatalf("fromProtoSecurityScheme() error = %v", err)
			}
			got, err := json.Marshal(scheme)
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}
			var gotJSON, wantJSON any
			if err := json.Unmarshal(got, &gotJSON); err != nil {
				t.Fatalf("json.Unmarshal() error = %v", err)
			}
			if err := json.Unmarshal([]byte(`{"flows":`+tc.want+`}`), &wantJSON); err != nil {
				t.Fatalf("json.Unmarshal() error = %v", err)
			}
			if diff := cmp.Diff(wantJSON, gotJSON); diff != "" {
				t.Fatalf("json.Marshal() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}
