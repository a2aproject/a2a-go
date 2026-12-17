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
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func mustMarshal(t *testing.T, data any) string {
	t.Helper()
	bytes, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("Marshal() failed with: %v", err)
	}
	return string(bytes)
}

func mustUnmarshal(t *testing.T, data []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(data, out); err != nil {
		t.Fatalf("Unmarshal() failed with: %v", err)
	}
}

func TestContentPartsJSONCodec(t *testing.T) {
	parts := ContentParts{
		NewTextPart("hello, world"),
		NewDataPart(map[string]any{"foo": "bar"}),
		{Content: URL("https://cats.com/1.png"), Filename: "foo"},
		{Content: Raw([]byte{0xFF, 0xFE}), Filename: "foo", MediaType: "image/png"},
		{Content: Text("42"), Metadata: map[string]any{"foo": "bar"}},
	}

	jsons := []string{
		`{"text":"hello, world"}`,
		`{"data":{"foo":"bar"}}`,
		`{"url":"https://cats.com/1.png","filename":"foo"}`,
		`{"raw":"//4=","filename":"foo","mediaType":"image/png"}`,
		`{"text":"42","metadata":{"foo":"bar"}}`,
	}

	wantJSON := fmt.Sprintf("[%s]", strings.Join(jsons, ","))
	if got := mustMarshal(t, parts); got != wantJSON {
		t.Fatalf("Marshal() failed:\ngot: %s \nwant: %s", got, wantJSON)
	}

	var got ContentParts
	mustUnmarshal(t, []byte(wantJSON), &got)
	if !reflect.DeepEqual(got, parts) {
		t.Fatalf("Unmarshal() failed:\ngot: %#v \nwant: %#v", got, parts)
	}
}

func TestContentPartsJSONCodecUnknownType(t *testing.T) {
	wrongJSON := `[{"unknown":"hello, world"}]`
	var gotWrong ContentParts
	err := json.Unmarshal([]byte(wrongJSON), &gotWrong)
	if err == nil {
		t.Fatalf("Unmarshal() should have failed with unknown part content type")
	}
	if err.Error() != "unknown part content type: [unknown]" {
		t.Fatalf("got: %v, want: %v", err, "unknown part content type: [unknown]")
	}
}

func TestPartJSONCodecEmptyContent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		part *Part
		json string
		want *Part
	}{
		{name: "null data", part: NewDataPart(nil), json: `{"data":null}`, want: NewDataPart(nil)},
		{name: "null data with metadata", part: &Part{Content: Data{}, Metadata: map[string]any{"k": "v"}}, json: `{"data":null,"metadata":{"k":"v"}}`, want: &Part{Content: Data{}, Metadata: map[string]any{"k": "v"}}},
		{name: "false data", part: NewDataPart(false), json: `{"data":false}`, want: NewDataPart(false)},
		{name: "zero number data", part: NewDataPart(float64(0)), json: `{"data":0}`, want: NewDataPart(float64(0))},
		{name: "empty string data", part: NewDataPart(""), json: `{"data":""}`, want: NewDataPart("")},
		{name: "empty array data", part: NewDataPart([]any{}), json: `{"data":[]}`, want: NewDataPart([]any{})},
		{name: "empty object data", part: NewDataPart(map[string]any{}), json: `{"data":{}}`, want: NewDataPart(map[string]any{})},
		{name: "nil raw", part: NewRawPart(nil), json: `{"raw":""}`, want: NewRawPart([]byte{})},
		{name: "empty raw", part: NewRawPart([]byte{}), json: `{"raw":""}`, want: NewRawPart([]byte{})},
		{name: "empty text", part: NewTextPart(""), json: `{"text":""}`, want: NewTextPart("")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := mustMarshal(t, tc.part); got != tc.json {
				t.Fatalf("json.Marshal() = %s, want %s", got, tc.json)
			}
			var got Part
			if err := json.Unmarshal([]byte(tc.json), &got); err != nil {
				t.Fatalf("json.Unmarshal(%s) error = %v, want nil", tc.json, err)
			}
			if diff := cmp.Diff(tc.want, &got); diff != "" {
				t.Fatalf("json.Unmarshal(%s) wrong result (-want +got) diff = %s", tc.json, diff)
			}
		})
	}
}

func TestPartJSONUnmarshalNullContentFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		json    string
		want    *Part
		wantErr string
	}{
		{name: "text with null data", json: `{"text":"hello","data":null}`, want: NewTextPart("hello")},
		{name: "raw with null data", json: `{"raw":"//4=","data":null}`, want: NewRawPart([]byte{0xFF, 0xFE})},
		{name: "url with null data", json: `{"url":"https://cats.com/1.png","data":null}`, want: NewFileURLPart("https://cats.com/1.png", "")},
		{name: "url with null data and null text", json: `{"url":"https://cats.com/1.png","data":null,"text":null}`, want: NewFileURLPart("https://cats.com/1.png", "")},
		{name: "text with null data and metadata", json: `{"text":"hello","data":null,"metadata":{"k":"v"}}`, want: &Part{Content: Text("hello"), Metadata: map[string]any{"k": "v"}}},
		{name: "data with null text", json: `{"data":{"a":1},"text":null}`, want: NewDataPart(map[string]any{"a": float64(1)})},
		{name: "data with null raw", json: `{"data":{"a":1},"raw":null}`, want: NewDataPart(map[string]any{"a": float64(1)})},
		{name: "data with null url", json: `{"data":{"a":1},"url":null}`, want: NewDataPart(map[string]any{"a": float64(1)})},
		{name: "text with null raw and url", json: `{"text":"hello","raw":null,"url":null}`, want: NewTextPart("hello")},
		{name: "raw with null text", json: `{"raw":"//4=","text":null}`, want: NewRawPart([]byte{0xFF, 0xFE})},
		{name: "null data with null text", json: `{"data":null,"text":null}`, want: NewDataPart(nil)},
		{name: "null data with null raw and url", json: `{"data":null,"raw":null,"url":null}`, want: NewDataPart(nil)},
		{name: "only null text", json: `{"text":null}`, wantErr: "unknown part content type: [text]"},
		{name: "text with non-null data", json: `{"text":"hello","data":{"a":1}}`, wantErr: "expected exactly one of text, raw, data, or url, got 2"},
		{name: "text with raw and null data", json: `{"text":"hello","raw":"//4=","data":null}`, wantErr: "expected exactly one of text, raw, data, or url, got 2"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got Part
			err := json.Unmarshal([]byte(tc.json), &got)
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("json.Unmarshal(%s) error = %v, want %v", tc.json, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("json.Unmarshal(%s) error = %v, want nil", tc.json, err)
			}
			if diff := cmp.Diff(tc.want, &got); diff != "" {
				t.Fatalf("json.Unmarshal(%s) wrong result (-want +got) diff = %s", tc.json, diff)
			}
		})
	}
}

func TestSecuritySchemeJSONCodec(t *testing.T) {
	schemes := NamedSecuritySchemes{
		"name1": APIKeySecurityScheme{Name: "abc", Location: APIKeySecuritySchemeLocationCookie},
		"name2": OpenIDConnectSecurityScheme{OpenIDConnectURL: "url"},
		"name3": MutualTLSSecurityScheme{Description: "optional"},
		"name4": HTTPAuthSecurityScheme{Scheme: "Bearer", BearerFormat: "JWT"},
		"name5": OAuth2SecurityScheme{
			Oauth2MetadataURL: "https://test.com",
			Description:       "test",
			Flows: PasswordOAuthFlow{
				TokenURL: "url",
				Scopes:   map[string]string{"email": "read user emails"},
			},
		},
	}

	entriesJSON := []string{
		`"name1":{"apiKeySecurityScheme":{"location":"cookie","name":"abc"}}`,
		`"name2":{"openIdConnectSecurityScheme":{"openIdConnectUrl":"url"}}`,
		`"name3":{"mtlsSecurityScheme":{"description":"optional"}}`,
		`"name4":{"httpAuthSecurityScheme":{"bearerFormat":"JWT","scheme":"Bearer"}}`,
		`"name5":{"oauth2SecurityScheme":{"oauth2MetadataUrl": "https://test.com", "description": "test","flows":{"password":{"scopes":{"email":"read user emails"},"tokenUrl":"url"}}}}`,
	}
	wantJSON := fmt.Sprintf("{%s}", strings.Join(entriesJSON, ","))

	var decodedJSON NamedSecuritySchemes
	mustUnmarshal(t, []byte(wantJSON), &decodedJSON)
	if !reflect.DeepEqual(decodedJSON, schemes) {
		t.Fatalf("Unmarshal() failed:\ngot: %s \nwant: %s", decodedJSON, schemes)
	}

	encodedSchemes := mustMarshal(t, &schemes)
	var decodedBack NamedSecuritySchemes
	mustUnmarshal(t, []byte(encodedSchemes), &decodedBack)
	if !reflect.DeepEqual(decodedJSON, decodedBack) {
		t.Fatalf("Decoding back failed:\ngot: %s \nwant: %s", decodedBack, decodedJSON)
	}
}

func TestOAuth2SecuritySchemeJSONMarshalPointerFlows(t *testing.T) {
	t.Parallel()

	scopes := map[string]string{"read": "read data"}
	tests := []struct {
		name  string
		flows OAuthFlows
		want  string
	}{
		{
			name:  "authorization code",
			flows: &AuthorizationCodeOAuthFlow{AuthorizationURL: "auth", TokenURL: "token", Scopes: scopes, PKCERequired: true},
			want:  `{"flows":{"authorizationCode":{"authorizationUrl":"auth","tokenUrl":"token","scopes":{"read":"read data"},"pkceRequired":true}}}`,
		},
		{
			name:  "client credentials",
			flows: &ClientCredentialsOAuthFlow{TokenURL: "token", Scopes: scopes},
			want:  `{"flows":{"clientCredentials":{"tokenUrl":"token","scopes":{"read":"read data"}}}}`,
		},
		{
			name:  "implicit",
			flows: &ImplicitOAuthFlow{AuthorizationURL: "auth", Scopes: scopes},
			want:  `{"flows":{"implicit":{"authorizationUrl":"auth","scopes":{"read":"read data"}}}}`,
		},
		{
			name:  "password",
			flows: &PasswordOAuthFlow{TokenURL: "token", Scopes: scopes},
			want:  `{"flows":{"password":{"tokenUrl":"token","scopes":{"read":"read data"}}}}`,
		},
		{
			name:  "device code",
			flows: &DeviceCodeOAuthFlow{DeviceAuthorizationURL: "device", TokenURL: "token", Scopes: scopes},
			want:  `{"flows":{"deviceCode":{"deviceAuthorizationUrl":"device","tokenUrl":"token","scopes":{"read":"read data"}}}}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := mustMarshal(t, OAuth2SecurityScheme{Flows: tc.flows})
			if diff := cmp.Diff(mustDecodeJSON(t, tc.want), mustDecodeJSON(t, got)); diff != "" {
				t.Fatalf("json.Marshal() wrong result (-want +got) diff = %s", diff)
			}

			var decoded OAuth2SecurityScheme
			mustUnmarshal(t, []byte(got), &decoded)
			valueFlows := reflect.ValueOf(tc.flows).Elem().Interface()
			if diff := cmp.Diff(valueFlows, decoded.Flows); diff != "" {
				t.Fatalf("json.Unmarshal() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestOAuth2SecuritySchemeJSONMarshalNilFlows(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		flows OAuthFlows
	}{
		{name: "nil", flows: nil},
		{name: "nil authorization code pointer", flows: (*AuthorizationCodeOAuthFlow)(nil)},
		{name: "nil client credentials pointer", flows: (*ClientCredentialsOAuthFlow)(nil)},
		{name: "nil implicit pointer", flows: (*ImplicitOAuthFlow)(nil)},
		{name: "nil password pointer", flows: (*PasswordOAuthFlow)(nil)},
		{name: "nil device code pointer", flows: (*DeviceCodeOAuthFlow)(nil)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got, err := json.Marshal(OAuth2SecurityScheme{Flows: tc.flows}); err == nil {
				t.Fatalf("json.Marshal() = %s, want error", got)
			}
		})
	}
}

func mustDecodeJSON(t *testing.T, s string) any {
	t.Helper()
	var v any
	mustUnmarshal(t, []byte(s), &v)
	return v
}

func TestSecurityRequirementsJSONMarshal(t *testing.T) {
	tests := []struct {
		name string
		in   SecurityRequirementsOptions
		want string
	}{
		{
			name: "populated scopes",
			in: SecurityRequirementsOptions{
				{"oauth2": {"read"}},
			},
			want: `[{"schemes":{"oauth2":{"list":["read"]}}}]`,
		},
		{
			name: "empty scopes",
			in: SecurityRequirementsOptions{
				{"bearer": {}},
			},
			want: `[{"schemes":{"bearer":{}}}]`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := mustMarshal(t, tc.in); got != tc.want {
				t.Fatalf("Marshal() = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestSecurityRequirementsJSONUnmarshal(t *testing.T) {
	tests := []struct {
		name string
		json string
		want SecurityRequirementsOptions
	}{
		{
			name: "canonical populated scopes",
			json: `[{"schemes":{"oauth2":{"list":["openid","profile"]}}}]`,
			want: SecurityRequirementsOptions{
				{"oauth2": {"openid", "profile"}},
			},
		},
		{
			name: "canonical empty scopes",
			json: `[{"schemes":{"bearer":{}}}]`,
			want: SecurityRequirementsOptions{
				{"bearer": {}},
			},
		},
		{
			name: "legacy array scopes",
			json: `[{"schemes":{"oauth2":["openid","profile"]}}]`,
			want: SecurityRequirementsOptions{
				{"oauth2": {"openid", "profile"}},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got SecurityRequirementsOptions
			mustUnmarshal(t, []byte(tc.json), &got)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("Unmarshal() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestSecurityRequirementsJSONRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		json string
	}{
		{
			name: "empty scopes",
			json: `[{"schemes":{"bearer":{}}}]`,
		},
		{
			name: "populated scopes",
			json: `[{"schemes":{"oauth2":{"list":["openid","profile"]}}}]`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got SecurityRequirementsOptions
			mustUnmarshal(t, []byte(tc.json), &got)
			if remarshalled := mustMarshal(t, got); remarshalled != tc.json {
				t.Fatalf("RoundTrip() = %v, want %v", remarshalled, tc.json)
			}
		})
	}
}

func TestSecurityRequirementsJSONUnmarshalError(t *testing.T) {
	tests := []struct {
		name      string
		json      string
		wantError string
	}{
		{
			name:      "string scopes",
			json:      `[{"schemes":{"oauth2":"openid"}}]`,
			wantError: `cannot unmarshal`,
		},
		{
			name:      "number scopes",
			json:      `[{"schemes":{"oauth2":42}}]`,
			wantError: `cannot unmarshal`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got SecurityRequirementsOptions
			err := json.Unmarshal([]byte(tc.json), &got)
			if err == nil {
				t.Fatalf("Unmarshal() error = %v, want %v", err, tc.wantError)
			}
			if !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("Unmarshal() error = %v, want %v", err, tc.wantError)
			}
		})
	}
}

func TestSecuritySchemeJSONUnmarshalUnknownType(t *testing.T) {
	tests := []struct {
		name      string
		json      string
		wantError string
	}{
		{
			name:      "unknown security scheme type",
			json:      `{"name1":{"unknown":"abc"}}`,
			wantError: "unknown security scheme type for name1: [unknown]",
		},
		{
			name:      "unknown oauth flow type",
			json:      `{"name2":{"oauth2SecurityScheme":{"oauth2MetadataUrl": "https://test.com", "description": "test","flows":{"unknown":{"scopes":{"email":"read user emails"},"tokenUrl":"url"}}}}}`,
			wantError: "unknown OAuth flow type: [unknown]",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotWrong NamedSecuritySchemes
			err := json.Unmarshal([]byte(tc.json), &gotWrong)
			if err == nil {
				t.Fatalf("Unmarshal() should have failed with %s", tc.name)
			}
			if err.Error() != tc.wantError {
				t.Fatalf("got: %v, want: %v", err, tc.wantError)
			}
		})
	}
}

func TestAgentCardParsing(t *testing.T) {
	cardJSONTemplate := `
{
  "name": "GeoSpatial Route Planner Agent",
  "description": "Provides advanced route planning, traffic analysis, and custom map generation services. This agent can calculate optimal routes, estimate travel times considering real-time traffic, and create personalized maps with points of interest.",
  "supportedInterfaces" : [
    {"url": "https://georoute-agent.example.com/a2a/v1", "protocolBinding": "JSONRPC", "protocolVersion": "1.0"},
    {"url": "https://georoute-agent.example.com/a2a/grpc", "protocolBinding": "GRPC", "protocolVersion": "1.0"},
    {"url": "https://georoute-agent.example.com/a2a/json", "protocolBinding": "HTTP+JSON", "protocolVersion": "1.0"}
  ],
  "provider": {
    "organization": "Example Geo Services Inc.",
    "url": "https://www.examplegeoservices.com"
  },
  "iconUrl": "https://georoute-agent.example.com/icon.png",
  "version": "1.2.0",
  "documentationUrl": "https://docs.examplegeoservices.com/georoute-agent/api",
  "capabilities": {
    "streaming": true,
    "pushNotifications": true,
    "extendedAgentCard": true
  },
  "securitySchemes": {
    "google": {
      "openIdConnectSecurityScheme": {
        "openIdConnectUrl": "https://accounts.google.com/.well-known/openid-configuration"
      }
    }
  },
  "securityRequirements": [{ "schemes": { "google": %s } }],
  "defaultInputModes": ["application/json", "text/plain"],
  "defaultOutputModes": ["application/json", "image/png"],
  "skills": [
    {
      "id": "route-optimizer-traffic",
      "name": "Traffic-Aware Route Optimizer",
      "description": "Calculates the optimal driving route between two or more locations, taking into account real-time traffic conditions, road closures, and user preferences (e.g., avoid tolls, prefer highways).",
      "tags": ["maps", "routing", "navigation", "directions", "traffic"],
      "examples": [
        "Plan a route from '1600 Amphitheatre Parkway, Mountain View, CA' to 'San Francisco International Airport' avoiding tolls.",
        "{\"origin\": {\"lat\": 37.422, \"lng\": -122.084}, \"destination\": {\"lat\": 37.7749, \"lng\": -122.4194}, \"preferences\": [\"avoid_ferries\"]}"
      ],
      "inputModes": ["application/json", "text/plain"],
      "outputModes": [
        "application/json",
        "application/vnd.geo+json",
        "text/html"
      ],
      "securityRequirements": [{ "schemes": { "google": %s } }]
    },
    {
      "id": "custom-map-generator",
      "name": "Personalized Map Generator",
      "description": "Creates custom map images or interactive map views based on user-defined points of interest, routes, and style preferences. Can overlay data layers.",
      "tags": ["maps", "customization", "visualization", "cartography"],
      "examples": [
        "Generate a map of my upcoming road trip with all planned stops highlighted.",
        "Show me a map visualizing all coffee shops within a 1-mile radius of my current location."
      ],
      "inputModes": ["application/json"],
      "outputModes": [
        "image/png",
        "image/jpeg",
        "application/json",
        "text/html"
      ]
    }
  ],
  "signatures": [
    {
      "protected": "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpPU0UiLCJraWQiOiJrZXktMSIsImprdSI6Imh0dHBzOi8vZXhhbXBsZS5jb20vYWdlbnQvandrcy5qc29uIn0",
      "signature": "QFdkNLNszlGj3z3u0YQGt_T9LixY3qtdQpZmsTdDHDe3fXV9y9-B3m2-XgCpzuhiLt8E0tV6HXoZKHv4GtHgKQ"
    }
  ]
}
`
	want := AgentCard{
		Name:        "GeoSpatial Route Planner Agent",
		Description: "Provides advanced route planning, traffic analysis, and custom map generation services. This agent can calculate optimal routes, estimate travel times considering real-time traffic, and create personalized maps with points of interest.",
		SupportedInterfaces: []*AgentInterface{
			{URL: "https://georoute-agent.example.com/a2a/v1", ProtocolBinding: TransportProtocolJSONRPC, ProtocolVersion: Version},
			{URL: "https://georoute-agent.example.com/a2a/grpc", ProtocolBinding: TransportProtocolGRPC, ProtocolVersion: Version},
			{URL: "https://georoute-agent.example.com/a2a/json", ProtocolBinding: TransportProtocolHTTPJSON, ProtocolVersion: Version},
		},
		Provider: &AgentProvider{
			Org: "Example Geo Services Inc.",
			URL: "https://www.examplegeoservices.com",
		},
		IconURL:          "https://georoute-agent.example.com/icon.png",
		Version:          "1.2.0",
		DocumentationURL: "https://docs.examplegeoservices.com/georoute-agent/api",
		Capabilities: AgentCapabilities{
			Streaming:         true,
			PushNotifications: true,
			ExtendedAgentCard: true,
		},
		SecuritySchemes: NamedSecuritySchemes{
			SecuritySchemeName("google"): OpenIDConnectSecurityScheme{
				OpenIDConnectURL: "https://accounts.google.com/.well-known/openid-configuration",
			},
		},
		SecurityRequirements: SecurityRequirementsOptions{
			{
				SecuritySchemeName("google"): []string{"openid", "profile", "email"},
			},
		},
		DefaultInputModes:  []string{"application/json", "text/plain"},
		DefaultOutputModes: []string{"application/json", "image/png"},
		Skills: []AgentSkill{
			{
				ID:          "route-optimizer-traffic",
				Name:        "Traffic-Aware Route Optimizer",
				Description: "Calculates the optimal driving route between two or more locations, taking into account real-time traffic conditions, road closures, and user preferences (e.g., avoid tolls, prefer highways).",
				Tags:        []string{"maps", "routing", "navigation", "directions", "traffic"},
				Examples: []string{
					"Plan a route from '1600 Amphitheatre Parkway, Mountain View, CA' to 'San Francisco International Airport' avoiding tolls.",
					`{"origin": {"lat": 37.422, "lng": -122.084}, "destination": {"lat": 37.7749, "lng": -122.4194}, "preferences": ["avoid_ferries"]}`,
				},
				InputModes:  []string{"application/json", "text/plain"},
				OutputModes: []string{"application/json", "application/vnd.geo+json", "text/html"},
				SecurityRequirements: SecurityRequirementsOptions{
					{
						SecuritySchemeName("google"): []string{"https://www.googleapis.com/auth/maps"},
					},
				},
			},
			{
				ID:          "custom-map-generator",
				Name:        "Personalized Map Generator",
				Description: "Creates custom map images or interactive map views based on user-defined points of interest, routes, and style preferences. Can overlay data layers.",
				Tags:        []string{"maps", "customization", "visualization", "cartography"},
				Examples: []string{
					"Generate a map of my upcoming road trip with all planned stops highlighted.",
					"Show me a map visualizing all coffee shops within a 1-mile radius of my current location.",
				},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"image/png", "image/jpeg", "application/json", "text/html"},
			},
		},
		Signatures: []AgentCardSignature{
			{
				Protected: "eyJhbGciOiJFUzI1NiIsInR5cCI6IkpPU0UiLCJraWQiOiJrZXktMSIsImprdSI6Imh0dHBzOi8vZXhhbXBsZS5jb20vYWdlbnQvandrcy5qc29uIn0",
				Signature: "QFdkNLNszlGj3z3u0YQGt_T9LixY3qtdQpZmsTdDHDe3fXV9y9-B3m2-XgCpzuhiLt8E0tV6HXoZKHv4GtHgKQ",
			},
		},
	}

	tests := []struct {
		name        string
		cardScopes  string
		skillScopes string
	}{
		{
			name:        "protojson scopes",
			cardScopes:  `{"list": ["openid", "profile", "email"]}`,
			skillScopes: `{"list": ["https://www.googleapis.com/auth/maps"]}`,
		},
		{
			name:        "legacy array scopes",
			cardScopes:  `["openid", "profile", "email"]`,
			skillScopes: `["https://www.googleapis.com/auth/maps"]`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cardJSON := fmt.Sprintf(cardJSONTemplate, tc.cardScopes, tc.skillScopes)
			var got AgentCard
			if err := json.Unmarshal([]byte(cardJSON), &got); err != nil {
				t.Fatalf("AgentCard parsing failed: %v", err)
			}

			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("AgentCard codec diff(-want +got):\n%v", diff)
			}
		})
	}
}

func TestTaskState_Codec(t *testing.T) {
	stateToLabel := map[TaskState]string{
		TaskStateUnspecified:   "TASK_STATE_UNSPECIFIED",
		TaskStateAuthRequired:  "TASK_STATE_AUTH_REQUIRED",
		TaskStateCanceled:      "TASK_STATE_CANCELED",
		TaskStateCompleted:     "TASK_STATE_COMPLETED",
		TaskStateFailed:        "TASK_STATE_FAILED",
		TaskStateInputRequired: "TASK_STATE_INPUT_REQUIRED",
		TaskStateRejected:      "TASK_STATE_REJECTED",
		TaskStateSubmitted:     "TASK_STATE_SUBMITTED",
		TaskStateWorking:       "TASK_STATE_WORKING",
	}

	for state, label := range stateToLabel {
		bytes, err := json.Marshal(state)
		if err != nil {
			t.Fatalf("failed to marshal: %v", err)
		}
		expectedJSON := `"` + label + `"`
		if string(bytes) != expectedJSON {
			t.Errorf("got %s, want %s", bytes, expectedJSON)
		}

		var got TaskState
		if err := json.Unmarshal([]byte(expectedJSON), &got); err != nil {
			t.Fatalf("failed to unmarshal: %v", err)
		}
		if got != state {
			t.Errorf("got %s, want %s", got, state)
		}
	}
}

func TestMessageRole_Codec(t *testing.T) {
	roleToLabel := map[MessageRole]string{
		MessageRoleUnspecified: "ROLE_UNSPECIFIED",
		MessageRoleAgent:       "ROLE_AGENT",
		MessageRoleUser:        "ROLE_USER",
	}

	for role, label := range roleToLabel {
		bytes, err := json.Marshal(role)
		if err != nil {
			t.Fatalf("failed to marshal: %v", err)
		}
		expectedJSON := `"` + label + `"`
		if string(bytes) != expectedJSON {
			t.Errorf("got %s, want %s", bytes, expectedJSON)
		}

		var got MessageRole
		if err := json.Unmarshal([]byte(expectedJSON), &got); err != nil {
			t.Fatalf("failed to unmarshal: %v", err)
		}
		if got != role {
			t.Errorf("got %s, want %s", got, role)
		}
	}
}

func TestTaskView_Codec(t *testing.T) {
	t.Parallel()

	tests := []struct {
		view  TaskView
		label string
	}{
		{TaskViewUnspecified, "TASK_VIEW_UNSPECIFIED"},
		{TaskViewFull, "TASK_VIEW_FULL"},
		{TaskViewSummary, "TASK_VIEW_SUMMARY"},
	}

	for _, tc := range tests {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()

			wantJSON := `"` + tc.label + `"`
			if got := mustMarshal(t, tc.view); got != wantJSON {
				t.Fatalf("json.Marshal() = %v, want %v", got, wantJSON)
			}
			var got TaskView
			mustUnmarshal(t, []byte(wantJSON), &got)
			if got != tc.view {
				t.Fatalf("json.Unmarshal() = %v, want %v", got, tc.view)
			}
		})
	}
}

func TestTaskStateUnmarshalJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		json string
		want TaskState
	}{
		{name: "unspecified", json: `"TASK_STATE_UNSPECIFIED"`, want: TaskStateUnspecified},
		{name: "auth required", json: `"TASK_STATE_AUTH_REQUIRED"`, want: TaskStateAuthRequired},
		{name: "canceled", json: `"TASK_STATE_CANCELED"`, want: TaskStateCanceled},
		{name: "completed", json: `"TASK_STATE_COMPLETED"`, want: TaskStateCompleted},
		{name: "failed", json: `"TASK_STATE_FAILED"`, want: TaskStateFailed},
		{name: "input required", json: `"TASK_STATE_INPUT_REQUIRED"`, want: TaskStateInputRequired},
		{name: "rejected", json: `"TASK_STATE_REJECTED"`, want: TaskStateRejected},
		{name: "submitted", json: `"TASK_STATE_SUBMITTED"`, want: TaskStateSubmitted},
		{name: "working", json: `"TASK_STATE_WORKING"`, want: TaskStateWorking},

		{name: "empty string", json: `""`, want: TaskStateUnspecified},
		{name: "unknown token", json: `"BOGUS_STATE"`, want: TaskStateUnspecified},
		{name: "lowercase known token", json: `"task_state_completed"`, want: TaskStateUnspecified},
		{name: "truncated token", json: `"TASK_STATE_"`, want: TaskStateUnspecified},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got TaskState
			if err := json.Unmarshal([]byte(tc.json), &got); err != nil {
				t.Fatalf("UnmarshalJSON(%s) error = %v, want nil", tc.json, err)
			}
			if got != tc.want {
				t.Fatalf("UnmarshalJSON(%s) = %q, want %q", tc.json, got, tc.want)
			}
		})
	}
}

func TestTimestampJSONMarshal(t *testing.T) {
	t.Parallel()

	utcPlus2 := time.FixedZone("UTC+2", 2*60*60)
	wholeSecond := time.Date(2026, 10, 1, 10, 30, 0, 0, utcPlus2)
	millis := time.Date(2026, 10, 1, 10, 30, 0, 142000000, utcPlus2)
	nanos := time.Date(2026, 10, 1, 6, 10, 55, 114002345, time.UTC)

	tests := []struct {
		name string
		in   any
		want string
	}{
		{
			name: "whole second",
			in:   TaskStatus{State: TaskStateWorking, Timestamp: &wholeSecond},
			want: `{"state":"TASK_STATE_WORKING","timestamp":"2026-10-01T08:30:00.000Z"}`,
		},
		{
			name: "milliseconds",
			in:   TaskStatus{State: TaskStateWorking, Timestamp: &millis},
			want: `{"state":"TASK_STATE_WORKING","timestamp":"2026-10-01T08:30:00.142Z"}`,
		},
		{
			name: "nanoseconds truncated",
			in:   &TaskStatus{State: TaskStateWorking, Timestamp: &nanos},
			want: `{"state":"TASK_STATE_WORKING","timestamp":"2026-10-01T06:10:55.114Z"}`,
		},
		{
			name: "nil timestamp omitted",
			in:   TaskStatus{State: TaskStateWorking},
			want: `{"state":"TASK_STATE_WORKING"}`,
		},
		{
			name: "status inside task",
			in:   &Task{ID: "task-1", ContextID: "ctx-1", Status: TaskStatus{State: TaskStateWorking, Timestamp: &wholeSecond}},
			want: `{"id":"task-1","contextId":"ctx-1","status":{"state":"TASK_STATE_WORKING","timestamp":"2026-10-01T08:30:00.000Z"}}`,
		},
		{
			name: "list tasks request",
			in:   &ListTasksRequest{ContextID: "ctx-1", StatusTimestampAfter: &nanos},
			want: `{"contextId":"ctx-1","statusTimestampAfter":"2026-10-01T06:10:55.114Z"}`,
		},
		{
			name: "list tasks request nil timestamp omitted",
			in:   ListTasksRequest{ContextID: "ctx-1"},
			want: `{"contextId":"ctx-1"}`,
		},
		{
			name: "task created and updated",
			in:   &Task{ID: "task-1", ContextID: "ctx-1", Status: TaskStatus{State: TaskStateWorking}, UpdatedAt: &Timestamp{Time: nanos}, CreatedAt: &Timestamp{Time: wholeSecond}},
			want: `{"id":"task-1","contextId":"ctx-1","status":{"state":"TASK_STATE_WORKING"},"updatedAt":"2026-10-01T06:10:55.114Z","createdAt":"2026-10-01T08:30:00.000Z"}`,
		},
		{
			name: "timeline entry inside task",
			in:   &Task{ID: "task-1", ContextID: "ctx-1", Status: TaskStatus{State: TaskStateWorking}, Timeline: []*TimelineEntry{{Generation: 1, Timestamp: &Timestamp{Time: nanos}}}},
			want: `{"id":"task-1","contextId":"ctx-1","status":{"state":"TASK_STATE_WORKING"},"timeline":[{"generation":"1","timestamp":"2026-10-01T06:10:55.114Z"}]}`,
		},
		{
			name: "artifact",
			in:   &Artifact{ID: "a1", Parts: ContentParts{NewTextPart("out")}, UpdatedAt: &Timestamp{Time: nanos}},
			want: `{"artifactId":"a1","parts":[{"text":"out"}],"updatedAt":"2026-10-01T06:10:55.114Z"}`,
		},
		{
			name: "status update event",
			in:   &TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1", Status: TaskStatus{State: TaskStateWorking, Timestamp: &nanos}, Timestamp: &Timestamp{Time: nanos}},
			want: `{"contextId":"c1","status":{"state":"TASK_STATE_WORKING","timestamp":"2026-10-01T06:10:55.114Z"},"taskId":"t1","timestamp":"2026-10-01T06:10:55.114Z"}`,
		},
		{
			name: "message update event",
			in:   &TaskMessageUpdateEvent{TaskID: "t1", ContextID: "c1", Message: &Message{ID: "m1", Role: MessageRoleUser, Parts: ContentParts{NewTextPart("hi")}}, Timestamp: &Timestamp{Time: nanos}},
			want: `{"contextId":"c1","taskId":"t1","message":{"messageId":"m1","parts":[{"text":"hi"}],"role":"ROLE_USER"},"timestamp":"2026-10-01T06:10:55.114Z"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := mustMarshal(t, tc.in); got != tc.want {
				t.Fatalf("Marshal() = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestTimestampJSONUnmarshal(t *testing.T) {
	t.Parallel()

	noFraction := time.Date(2026, 10, 1, 8, 30, 0, 0, time.UTC)
	threeDigits := noFraction.Add(123 * time.Millisecond)
	sixDigits := noFraction.Add(123456 * time.Microsecond)
	nineDigits := noFraction.Add(123456789 * time.Nanosecond)

	tests := []struct {
		name string
		json string
		want TaskStatus
	}{
		{
			name: "no fraction",
			json: `{"state":"TASK_STATE_COMPLETED","timestamp":"2026-10-01T08:30:00Z"}`,
			want: TaskStatus{State: TaskStateCompleted, Timestamp: &noFraction},
		},
		{
			name: "3 digits",
			json: `{"state":"TASK_STATE_COMPLETED","timestamp":"2026-10-01T08:30:00.123Z"}`,
			want: TaskStatus{State: TaskStateCompleted, Timestamp: &threeDigits},
		},
		{
			name: "6 digits",
			json: `{"state":"TASK_STATE_COMPLETED","timestamp":"2026-10-01T08:30:00.123456Z"}`,
			want: TaskStatus{State: TaskStateCompleted, Timestamp: &sixDigits},
		},
		{
			name: "9 digits",
			json: `{"state":"TASK_STATE_COMPLETED","timestamp":"2026-10-01T08:30:00.123456789Z"}`,
			want: TaskStatus{State: TaskStateCompleted, Timestamp: &nineDigits},
		},
		{
			name: "no timestamp",
			json: `{"state":"TASK_STATE_COMPLETED"}`,
			want: TaskStatus{State: TaskStateCompleted},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got TaskStatus
			mustUnmarshal(t, []byte(tc.json), &got)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Fatalf("Unmarshal() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestTimestampTypeJSONUnmarshal(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 10, 1, 8, 30, 0, 123456789, time.UTC)
	raw := `{"contextId":"c1","status":{"state":"TASK_STATE_WORKING"},"taskId":"t1","timestamp":"2026-10-01T08:30:00.123456789Z"}`
	want := &TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1", Status: TaskStatus{State: TaskStateWorking}, Timestamp: &Timestamp{Time: ts}}

	got := &TaskStatusUpdateEvent{}
	mustUnmarshal(t, []byte(raw), got)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("Unmarshal() wrong result (-want +got) diff = %s", diff)
	}
}

func TestInt64FieldsJSONCodec(t *testing.T) {
	t.Parallel()

	gen0 := TaskGeneration(0)
	gen5 := TaskGeneration(5)
	msg := &Message{ID: "m1", Role: MessageRoleUser, Parts: ContentParts{NewTextPart("hi")}}

	tests := []struct {
		name       string
		in         any
		wantJSON   string
		numberJSON string
		newOut     func() any
	}{
		{
			name: "Task with generation and timeline",
			in: &Task{
				ID:         "t1",
				ContextID:  "c1",
				Status:     TaskStatus{State: TaskStateWorking},
				Generation: 5,
				Timeline: []*TimelineEntry{
					{Message: msg, Generation: 1},
					{Status: &TaskStatus{State: TaskStateWorking}, Generation: 2},
					{Generation: 3},
				},
			},
			wantJSON:   `{"id":"t1","contextId":"c1","status":{"state":"TASK_STATE_WORKING"},"generation":"5","timeline":[{"message":{"messageId":"m1","parts":[{"text":"hi"}],"role":"ROLE_USER"},"generation":"1"},{"status":{"state":"TASK_STATE_WORKING"},"generation":"2"},{"generation":"3"}]}`,
			numberJSON: `{"id":"t1","contextId":"c1","status":{"state":"TASK_STATE_WORKING"},"generation":5,"timeline":[{"message":{"messageId":"m1","parts":[{"text":"hi"}],"role":"ROLE_USER"},"generation":1},{"status":{"state":"TASK_STATE_WORKING"},"generation":2},{"futureEntry":{},"generation":3}]}`,
			newOut:     func() any { return &Task{} },
		},
		{
			name: "Artifact start and end generation",
			in: &Artifact{
				ID:              "a1",
				Parts:           ContentParts{NewTextPart("out")},
				StartGeneration: 2,
				EndGeneration:   4,
			},
			wantJSON:   `{"artifactId":"a1","parts":[{"text":"out"}],"startGeneration":"2","endGeneration":"4"}`,
			numberJSON: `{"artifactId":"a1","parts":[{"text":"out"}],"startGeneration":2,"endGeneration":4}`,
			newOut:     func() any { return &Artifact{} },
		},
		{
			name: "TaskStatusUpdateEvent generation",
			in: &TaskStatusUpdateEvent{
				TaskID:     "t1",
				ContextID:  "c1",
				Status:     TaskStatus{State: TaskStateWorking},
				Generation: 7,
			},
			wantJSON:   `{"contextId":"c1","status":{"state":"TASK_STATE_WORKING"},"taskId":"t1","generation":"7"}`,
			numberJSON: `{"contextId":"c1","status":{"state":"TASK_STATE_WORKING"},"taskId":"t1","generation":7}`,
			newOut:     func() any { return &TaskStatusUpdateEvent{} },
		},
		{
			name: "TaskArtifactUpdateEvent generation",
			in: &TaskArtifactUpdateEvent{
				TaskID:     "t1",
				ContextID:  "c1",
				Artifact:   &Artifact{ID: "a1", Parts: ContentParts{NewTextPart("out")}},
				Generation: 8,
			},
			wantJSON:   `{"artifact":{"artifactId":"a1","parts":[{"text":"out"}]},"contextId":"c1","taskId":"t1","generation":"8"}`,
			numberJSON: `{"artifact":{"artifactId":"a1","parts":[{"text":"out"}]},"contextId":"c1","taskId":"t1","generation":8}`,
			newOut:     func() any { return &TaskArtifactUpdateEvent{} },
		},
		{
			name: "TaskMessageUpdateEvent generation",
			in: &TaskMessageUpdateEvent{
				TaskID:     "t1",
				ContextID:  "c1",
				Message:    msg,
				Generation: 9,
			},
			wantJSON:   `{"contextId":"c1","taskId":"t1","message":{"messageId":"m1","parts":[{"text":"hi"}],"role":"ROLE_USER"},"generation":"9"}`,
			numberJSON: `{"contextId":"c1","taskId":"t1","message":{"messageId":"m1","parts":[{"text":"hi"}],"role":"ROLE_USER"},"generation":9}`,
			newOut:     func() any { return &TaskMessageUpdateEvent{} },
		},
		{
			name:       "SendMessageConfig IfGenerationMatch zero",
			in:         &SendMessageConfig{IfGenerationMatch: &gen0},
			wantJSON:   `{"ifGenerationMatch":"0"}`,
			numberJSON: `{"ifGenerationMatch":0}`,
			newOut:     func() any { return &SendMessageConfig{} },
		},
		{
			name:       "GetTaskRequest CurrentGeneration and View",
			in:         &GetTaskRequest{ID: "t1", CurrentGeneration: &gen5, View: TaskViewSummary},
			wantJSON:   `{"id":"t1","currentGeneration":"5","view":"TASK_VIEW_SUMMARY"}`,
			numberJSON: `{"id":"t1","currentGeneration":5,"view":"TASK_VIEW_SUMMARY"}`,
			newOut:     func() any { return &GetTaskRequest{} },
		},
		{
			name:       "SendMessageConfig IfGenerationMatch and TaskView",
			in:         &SendMessageConfig{IfGenerationMatch: &gen5, TaskView: TaskViewSummary},
			wantJSON:   `{"ifGenerationMatch":"5","taskView":"TASK_VIEW_SUMMARY"}`,
			numberJSON: `{"ifGenerationMatch":5,"taskView":"TASK_VIEW_SUMMARY"}`,
			newOut:     func() any { return &SendMessageConfig{} },
		},
		{
			name:       "SubscribeToTaskRequest LastSeenGeneration",
			in:         &SubscribeToTaskRequest{ID: "t1", LastSeenGeneration: &gen5},
			wantJSON:   `{"id":"t1","lastSeenGeneration":"5"}`,
			numberJSON: `{"id":"t1","lastSeenGeneration":5}`,
			newOut:     func() any { return &SubscribeToTaskRequest{} },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gotJSON := mustMarshal(t, tc.in)
			if gotJSON != tc.wantJSON {
				t.Fatalf("json.Marshal() = %s, want %s", gotJSON, tc.wantJSON)
			}

			for _, raw := range []string{tc.wantJSON, tc.numberJSON} {
				out := tc.newOut()
				mustUnmarshal(t, []byte(raw), out)
				if diff := cmp.Diff(tc.in, out); diff != "" {
					t.Fatalf("json.Unmarshal(%s) wrong result (-want +got) diff = %s", raw, diff)
				}
			}
		})
	}
}

func TestUserArtifactsJSON(t *testing.T) {
	t.Parallel()

	update := &TaskArtifactUpdateEvent{
		TaskID:    "t1",
		ContextID: "c1",
		Artifact:  &Artifact{ID: "a1", Parts: ContentParts{NewTextPart("doc")}, Role: RoleUser},
	}
	tests := []struct {
		name     string
		in       any
		wantJSON string
		newOut   func() any
	}{
		{
			name:     "artifact role omitted when unspecified",
			in:       &Artifact{ID: "a1", Parts: ContentParts{NewTextPart("doc")}},
			wantJSON: `{"artifactId":"a1","parts":[{"text":"doc"}]}`,
			newOut:   func() any { return &Artifact{} },
		},
		{
			name:     "artifact role set",
			in:       &Artifact{ID: "a1", Parts: ContentParts{NewTextPart("doc")}, Role: RoleUser},
			wantJSON: `{"artifactId":"a1","parts":[{"text":"doc"}],"role":"ROLE_USER"}`,
			newOut:   func() any { return &Artifact{} },
		},
		{
			name:     "send message request with artifact updates only",
			in:       &SendMessageRequest{ArtifactUpdates: []*TaskArtifactUpdateEvent{update}},
			wantJSON: `{"artifactUpdates":[{"artifact":{"artifactId":"a1","parts":[{"text":"doc"}],"role":"ROLE_USER"},"contextId":"c1","taskId":"t1"}]}`,
			newOut:   func() any { return &SendMessageRequest{} },
		},
		{
			name:     "capabilities userArtifacts true",
			in:       &AgentCapabilities{UserArtifacts: true},
			wantJSON: `{"pushNotifications":false,"streaming":false,"userArtifacts":true}`,
			newOut:   func() any { return &AgentCapabilities{} },
		},
		{
			name:     "capabilities userArtifacts false omitted",
			in:       &AgentCapabilities{},
			wantJSON: `{"pushNotifications":false,"streaming":false}`,
			newOut:   func() any { return &AgentCapabilities{} },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gotJSON := mustMarshal(t, tc.in)
			if gotJSON != tc.wantJSON {
				t.Fatalf("json.Marshal() = %s, want %s", gotJSON, tc.wantJSON)
			}
			out := tc.newOut()
			mustUnmarshal(t, []byte(gotJSON), out)
			if diff := cmp.Diff(tc.in, out); diff != "" {
				t.Fatalf("json.Unmarshal() wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}
