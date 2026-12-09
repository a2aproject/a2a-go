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

package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/oauth/oauthtest"
	"github.com/google/go-cmp/cmp"
)

func TestRegistrationAuthParamsValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		params  map[string]string
		wantErr string
	}{
		{name: "valid provider params", params: map[string]string{"access_type": "offline", "prompt": "select_account"}},
		{name: "empty key rejected", params: map[string]string{"": "v"}, wantErr: "empty parameter name"},
		{name: "reserved client_id rejected", params: map[string]string{"client_id": "x"}, wantErr: "reserved parameter"},
		{name: "reserved nonce rejected case-insensitively", params: map[string]string{"NONCE": "x"}, wantErr: "reserved parameter"},
		{name: "reserved state rejected", params: map[string]string{"state": "x"}, wantErr: "reserved parameter"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := Registration{
				Authority:  "https://accounts.example.com",
				ClientID:   "cli",
				AuthParams: tc.params,
			}
			err := r.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Registration.Validate() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Registration.Validate() error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestRegistrationValidateDoesNotLeakClientSecret(t *testing.T) {
	t.Parallel()
	const secret = "super-secret-client-credential"
	tests := []struct {
		name string
		reg  Registration
	}{
		{name: "missing authority", reg: Registration{ClientID: "cli", ClientSecret: secret}},
		{name: "missing client ID", reg: Registration{Authority: "https://accounts.example.com", ClientSecret: secret}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.reg.Validate()
			if err == nil {
				t.Fatalf("Registration.Validate() error = nil, want non-nil")
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("Registration.Validate() error leaked client_secret: %v", err)
			}
		})
	}
}

func TestClientSecretAndOIDCIDTokenFlow(t *testing.T) {
	t.Parallel()
	const secret = "test-desktop-secret"
	as := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{
		OIDCOnly:     true,
		ClientSecret: secret,
		IDTokens:     true,
	})
	const resource = "https://agent.example.com"
	now := time.Now()
	m := &Manager{
		Clients: []Registration{{
			Authority:    as.URL,
			ClientID:     "test-client",
			ClientSecret: secret,
			Scopes:       []string{"openid", "email"},
			OmitResource: true,
			UseIDToken:   true,
			AuthParams: map[string]string{
				"access_type": "offline",
				"prompt":      "consent select_account",
			},
		}},
		Store: NewMemoryStore(),
		now:   func() time.Time { return now },
	}

	req := &Requirement{Endpoints: testEndpoints(as), Resource: resource}
	g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() error = %v, want nil", err)
	}
	if !g.UseIDToken || strings.Count(g.AccessToken, ".") != 2 {
		t.Fatalf("Manager.SignIn() grant = (UseIDToken=%v, token=%q), want UseIDToken=true with JWT", g.UseIDToken, g.AccessToken)
	}

	rawGrant, err := json.Marshal(g)
	if err != nil {
		t.Fatalf("json.Marshal(Grant) error = %v", err)
	}
	if strings.Contains(string(rawGrant), secret) {
		t.Fatalf("marshaled Grant leaked client_secret: %s", rawGrant)
	}

	authQ := as.LastAuthorizeQuery()
	if got, want := authQ.Get("access_type"), "offline"; got != want {
		t.Fatalf("authorization query access_type = %q, want %q", got, want)
	}
	if got, want := authQ.Get("prompt"), "consent select_account"; got != want {
		t.Fatalf("authorization query prompt = %q, want %q", got, want)
	}
	if authQ.Get("nonce") == "" {
		t.Fatalf("authorization query nonce = empty, want non-empty")
	}
	if authQ.Get("resource") != "" {
		t.Fatalf("authorization query resource = %q, want empty", authQ.Get("resource"))
	}

	now = g.ExpiresAt.Add(-30 * time.Second)
	refreshedTok, err := m.Token(t.Context(), resource)
	if err != nil {
		t.Fatalf("Manager.Token() refresh error = %v, want nil", err)
	}
	if refreshedTok == g.AccessToken || strings.Count(refreshedTok, ".") != 2 {
		t.Fatalf("Manager.Token() refreshed = %q, want new JWT id_token", refreshedTok)
	}

	if err := m.Revoke(t.Context(), *g); err != nil {
		t.Fatalf("Manager.Revoke() error = %v, want nil", err)
	}
	if got := as.Revoked(); len(got) != 1 || got[0] != g.RefreshToken {
		t.Fatalf("AuthServer.Revoked() = %v, want [%q]", got, g.RefreshToken)
	}
}

func TestDeviceFlowWithClientSecretAndIDToken(t *testing.T) {
	t.Parallel()
	const secret = "device-client-secret"
	as := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{
		ClientSecret:     secret,
		ClientAuthMethod: string(ClientAuthBasic),
		IDTokens:         true,
	})
	m := &Manager{
		Clients: []Registration{{
			Authority:    as.URL,
			ClientID:     "device-client",
			ClientSecret: secret,
			UseIDToken:   true,
		}},
		Store: NewMemoryStore(),
		sleep: func(context.Context, time.Duration) error { return nil },
	}
	req := &Requirement{Endpoints: testEndpoints(as), Resource: "https://agent.example.com"}
	g, err := m.SignIn(t.Context(), req, SignInOptions{
		ShowCode: func(dc DeviceCode) { oauthtest.Browser(t)(dc.VerificationURIComplete) },
	})
	if err != nil {
		t.Fatalf("Manager.SignIn(device) error = %v, want nil", err)
	}
	if !g.UseIDToken || strings.Count(g.AccessToken, ".") != 2 {
		t.Fatalf("Manager.SignIn(device) grant = (UseIDToken=%v, token=%q), want JWT id_token", g.UseIDToken, g.AccessToken)
	}
	if form := as.LastForm("/device"); form.Has("client_id") || form.Has("client_secret") {
		t.Fatalf("/device form leaked basic credentials: %v", form)
	}
}

func TestExchangeCodeIDTokenValidation(t *testing.T) {
	t.Parallel()
	makeJWT := func(claims map[string]any) string {
		h, _ := json.Marshal(map[string]string{"alg": "RS256"})
		p, _ := json.Marshal(claims)
		return base64.RawURLEncoding.EncodeToString(h) + "." +
			base64.RawURLEncoding.EncodeToString(p) + "." +
			base64.RawURLEncoding.EncodeToString([]byte("sig"))
	}
	futureExp := time.Now().Add(time.Hour).Unix()

	tests := []struct {
		name     string
		response func(issuer, nonce string) map[string]any
		wantErr  string
	}{
		{
			name: "missing id_token",
			response: func(string, string) map[string]any {
				return map[string]any{"access_token": "at", "token_type": "Bearer"}
			},
			wantErr: "returned no id_token",
		},
		{
			name: "non-JWT id_token",
			response: func(string, string) map[string]any {
				return map[string]any{"id_token": "not-a-jwt"}
			},
			wantErr: "not a JWT",
		},
		{
			name: "issuer mismatch",
			response: func(_, nonce string) map[string]any {
				return map[string]any{"id_token": makeJWT(map[string]any{"iss": "https://other.example.com", "aud": "c", "nonce": nonce, "exp": futureExp})}
			},
			wantErr: "issuer",
		},
		{
			name: "audience mismatch",
			response: func(issuer, nonce string) map[string]any {
				return map[string]any{"id_token": makeJWT(map[string]any{"iss": issuer, "aud": "other-client", "nonce": nonce, "exp": futureExp})}
			},
			wantErr: "audience",
		},
		{
			name: "multi-audience without azp rejected",
			response: func(issuer, nonce string) map[string]any {
				return map[string]any{"id_token": makeJWT(map[string]any{"iss": issuer, "aud": []string{"c", "other"}, "nonce": nonce, "exp": futureExp})}
			},
			wantErr: "missing azp",
		},
		{
			name: "azp mismatch rejected",
			response: func(issuer, nonce string) map[string]any {
				return map[string]any{"id_token": makeJWT(map[string]any{"iss": issuer, "aud": []string{"c", "other"}, "azp": "other", "nonce": nonce, "exp": futureExp})}
			},
			wantErr: "azp",
		},
		{
			name: "multi-audience with matching azp accepted",
			response: func(issuer, nonce string) map[string]any {
				return map[string]any{"id_token": makeJWT(map[string]any{"iss": issuer, "aud": []string{"c", "other"}, "azp": "c", "nonce": nonce, "exp": futureExp})}
			},
		},
		{
			name: "missing exp rejected",
			response: func(issuer, nonce string) map[string]any {
				return map[string]any{"id_token": makeJWT(map[string]any{"iss": issuer, "aud": "c", "nonce": nonce})}
			},
			wantErr: "valid exp",
		},
		{
			name: "overflowing exp rejected",
			response: func(issuer, nonce string) map[string]any {
				return map[string]any{"id_token": makeJWT(map[string]any{"iss": issuer, "aud": "c", "nonce": nonce, "exp": 1e30})}
			},
			wantErr: "valid exp",
		},
		{
			name: "expired id_token rejected",
			response: func(issuer, nonce string) map[string]any {
				return map[string]any{"id_token": makeJWT(map[string]any{"iss": issuer, "aud": "c", "nonce": nonce, "exp": time.Now().Add(-time.Minute).Unix()})}
			},
			wantErr: "expired",
		},
		{
			name: "nonce mismatch",
			response: func(issuer, _ string) map[string]any {
				return map[string]any{"id_token": makeJWT(map[string]any{"iss": issuer, "aud": "c", "nonce": "wrong", "exp": futureExp})}
			},
			wantErr: "nonce does not match",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var (
				srv   *httptest.Server
				nonce string
			)
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(tc.response(srv.URL, nonce)); err != nil {
					t.Errorf("encoding response: %v", err)
				}
			}))
			t.Cleanup(srv.Close)

			e := Endpoints{Issuer: srv.URL, Authorization: srv.URL + "/auth", Token: srv.URL + "/token"}
			ar, err := newAuthorizationRequestWithOptions(e, newGrantKey(srv.URL, "c", "https://agent.example.com", nil), testRedirectURI, authRequestOptions{
				UseIDToken: true,
			})
			if err != nil {
				t.Fatalf("newAuthorizationRequestWithOptions() error = %v", err)
			}
			nonce = ar.Nonce
			_, err = (tokenClient{httpClient: srv.Client()}).ExchangeCode(t.Context(), ar, "code")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("tokenClient.ExchangeCode() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("tokenClient.ExchangeCode() error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestGrantUseIDTokenJSONRoundTrip(t *testing.T) {
	t.Parallel()
	want := Grant{
		Issuer:       "https://accounts.example.com",
		ClientID:     "cli",
		Resource:     "https://agent.example.com",
		AccessToken:  "hdr.pay.sig",
		RefreshToken: "rt",
		Refreshable:  true,
		UseIDToken:   true,
	}
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	var got Grant
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("Grant JSON round-trip wrong result (-want +got) diff = %s", diff)
	}
}

func TestAuthParamsDeterministicAndNonOverriding(t *testing.T) {
	t.Parallel()
	e := Endpoints{Issuer: "https://as.example.com", Authorization: "https://as.example.com/auth", Token: "https://as.example.com/token"}
	ar, err := newAuthorizationRequestWithOptions(e, newGrantKey(e.Issuer, "cli", "https://agent.example.com", []string{"openid"}), testRedirectURI, authRequestOptions{
		OmitResource: true,
		AuthParams:   map[string]string{"prompt": "select_account", "access_type": "offline", "client_id": "hijack"},
	})
	if err != nil {
		t.Fatalf("newAuthorizationRequestWithOptions() error = %v", err)
	}
	u, err := url.Parse(ar.URL)
	if err != nil {
		t.Fatalf("url.Parse() error = %v", err)
	}
	if got := u.Query().Get("client_id"); got != "cli" {
		t.Fatalf("auth URL client_id = %q, want %q", got, "cli")
	}
	if got := u.Query().Get("prompt"); got != "select_account" {
		t.Fatalf("auth URL prompt = %q, want %q", got, "select_account")
	}
	if got := u.Query().Get("access_type"); got != "offline" {
		t.Fatalf("auth URL access_type = %q, want %q", got, "offline")
	}
}

func TestRegistrationClientAuthMethodValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		reg     Registration
		wantErr string
	}{
		{
			name: "client_secret_basic with secret",
			reg:  Registration{Authority: "https://as.example.com", ClientID: "cli", ClientSecret: "sec", ClientAuthMethod: ClientAuthBasic},
		},
		{
			name: "client_secret_post with secret",
			reg:  Registration{Authority: "https://as.example.com", ClientID: "cli", ClientSecret: "sec", ClientAuthMethod: ClientAuthPost},
		},
		{
			name:    "method without secret rejected",
			reg:     Registration{Authority: "https://as.example.com", ClientID: "cli", ClientAuthMethod: ClientAuthBasic},
			wantErr: "requires client_secret",
		},
		{
			name:    "unsupported method rejected",
			reg:     Registration{Authority: "https://as.example.com", ClientID: "cli", ClientSecret: "sec", ClientAuthMethod: "private_key_jwt"},
			wantErr: "unsupported client_auth_method",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.reg.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Registration.Validate() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Registration.Validate() error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestClientAuthMethodFlows(t *testing.T) {
	t.Parallel()
	const (
		clientID = "client+id:1"
		secret   = "sec+ret/with:chars%20"
		resource = "https://agent.example.com"
	)
	tests := []struct {
		name       string
		method     ClientAuthMethod
		wantMethod ClientAuthMethod
	}{
		{name: "default uses client_secret_basic", method: "", wantMethod: ClientAuthBasic},
		{name: "explicit client_secret_basic", method: ClientAuthBasic, wantMethod: ClientAuthBasic},
		{name: "explicit client_secret_post", method: ClientAuthPost, wantMethod: ClientAuthPost},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			as := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{
				ClientSecret:     secret,
				ClientAuthMethod: string(tc.wantMethod),
			})
			now := time.Now()
			m := &Manager{
				Clients: []Registration{{
					Authority:        as.URL,
					ClientID:         clientID,
					ClientSecret:     secret,
					ClientAuthMethod: tc.method,
				}},
				Store: NewMemoryStore(),
				now:   func() time.Time { return now },
				sleep: func(context.Context, time.Duration) error { return nil },
			}
			req := &Requirement{Endpoints: testEndpoints(as), Resource: resource}

			g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
			if err != nil {
				t.Fatalf("Manager.SignIn() error = %v, want nil", err)
			}
			if tc.wantMethod == ClientAuthBasic {
				if form := as.LastForm("/token"); form.Has("client_id") || form.Has("client_secret") {
					t.Fatalf("/token form leaked basic credentials: %v", form)
				}
			} else if got := as.LastForm("/token").Get("client_secret"); got != secret {
				t.Fatalf("/token client_secret = %q, want %q", got, secret)
			}

			now = g.ExpiresAt.Add(-30 * time.Second)
			if _, err := m.Token(t.Context(), resource); err != nil {
				t.Fatalf("Manager.Token(refresh) error = %v, want nil", err)
			}
			if err := m.Revoke(t.Context(), *g); err != nil {
				t.Fatalf("Manager.Revoke() error = %v, want nil", err)
			}
			if got := as.Revoked(); len(got) != 1 || got[0] != g.RefreshToken {
				t.Fatalf("AuthServer.Revoked() = %v, want [%q]", got, g.RefreshToken)
			}

			dg, err := m.SignIn(t.Context(), req, SignInOptions{
				ShowCode: func(dc DeviceCode) { oauthtest.Browser(t)(dc.VerificationURIComplete) },
			})
			if err != nil {
				t.Fatalf("Manager.SignIn(device) error = %v, want nil", err)
			}
			if dg.AccessToken == "" {
				t.Fatalf("Manager.SignIn(device) returned empty AccessToken")
			}
			if tc.wantMethod == ClientAuthBasic {
				if form := as.LastForm("/device"); form.Has("client_id") || form.Has("client_secret") {
					t.Fatalf("/device form leaked basic credentials: %v", form)
				}
			} else if got := as.LastForm("/device").Get("client_secret"); got != secret {
				t.Fatalf("/device client_secret = %q, want %q", got, secret)
			}
		})
	}
}

func TestUseIDTokenEnsuresOpenIDScope(t *testing.T) {
	t.Parallel()
	as := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{
		OIDCOnly: true,
		IDTokens: true,
	})
	const resource = "https://agent.example.com"
	m := &Manager{
		Clients: []Registration{{
			Authority:    as.URL,
			ClientID:     "test-client",
			Scopes:       []string{"openid", "email"},
			OmitResource: true,
			UseIDToken:   true,
		}},
		Store: NewMemoryStore(),
	}
	req := &Requirement{Endpoints: testEndpoints(as), Resource: resource, Scopes: []string{"email"}}

	g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() error = %v, want nil", err)
	}
	if got := strings.Fields(as.LastAuthorizeQuery().Get("scope")); !slices.Contains(got, "openid") || !slices.Contains(got, "email") {
		t.Fatalf("authorization scope = %v, want containing openid and email", got)
	}
	stored, err := m.grantForRequirement(t.Context(), req)
	if err != nil {
		t.Fatalf("Manager.grantForRequirement() error = %v, want nil", err)
	}
	if stored == nil || stored.AccessToken != g.AccessToken {
		t.Fatalf("Manager.grantForRequirement() = %v, want stored ID-token grant", stored)
	}
}

func TestRevokeIDTokenOnlyGrantSkipsEndpoint(t *testing.T) {
	t.Parallel()
	revokeCalled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		revokeCalled = true
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)

	store := NewMemoryStore()
	g := Grant{
		Issuer:      srv.URL,
		ClientID:    "cli",
		Resource:    "https://agent.example.com",
		AccessToken: "hdr.pay.sig",
		UseIDToken:  true,
		Endpoints: Endpoints{
			Issuer:        srv.URL,
			Authorization: srv.URL + "/auth",
			Token:         srv.URL + "/token",
			Revocation:    srv.URL + "/revoke",
		},
	}
	if err := store.Put(t.Context(), g); err != nil {
		t.Fatalf("Store.Put() error = %v", err)
	}
	m := &Manager{Store: store, HTTPClient: srv.Client()}
	if err := m.Revoke(t.Context(), g); err != nil {
		t.Fatalf("Manager.Revoke(id_token only) error = %v, want nil", err)
	}
	if revokeCalled {
		t.Fatalf("revocation endpoint was called for an ID-token-only grant")
	}
	if _, err := store.Get(t.Context(), g.ID()); !errors.Is(err, ErrGrantNotFound) {
		t.Fatalf("Store.Get() after Revoke error = %v, want %v", err, ErrGrantNotFound)
	}
}

func TestUseIDTokenRefreshWithoutIDToken(t *testing.T) {
	t.Parallel()
	const resource = "https://agent.example.com"
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name          string
		now           time.Time
		viaPlugin401  bool
		wantToken     string
		wantSignIn    bool
		wantGrantKept bool
	}{
		{
			name:          "proactive refresh within skew keeps still-valid id_token",
			now:           base.Add(-30 * time.Second),
			wantToken:     "hdr.pay.sig",
			wantGrantKept: true,
		},
		{
			name:       "expired grant requires sign-in and deletes grant",
			now:        base.Add(time.Minute),
			wantSignIn: true,
		},
		{
			name:         "rejected grant on 401 requires sign-in and deletes grant",
			now:          base.Add(-5 * time.Minute),
			viaPlugin401: true,
			wantSignIn:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "new-access-token",
					"token_type":    "Bearer",
					"expires_in":    3600,
					"refresh_token": "rotated-rt",
				}); err != nil {
					t.Errorf("encoding refresh response: %v", err)
				}
			}))
			t.Cleanup(srv.Close)

			store := NewMemoryStore()
			g := Grant{
				Issuer:       srv.URL,
				ClientID:     "cli",
				Resource:     resource,
				Scopes:       []string{"openid"},
				AccessToken:  "hdr.pay.sig",
				RefreshToken: "rt-1",
				Refreshable:  true,
				TokenType:    "Bearer",
				ExpiresAt:    base,
				UseIDToken:   true,
				Endpoints: Endpoints{
					Issuer:        srv.URL,
					Authorization: srv.URL + "/auth",
					Token:         srv.URL + "/token",
				},
			}
			if err := store.Put(t.Context(), g); err != nil {
				t.Fatalf("Store.Put() error = %v", err)
			}

			m := &Manager{
				Clients:    []Registration{{Authority: srv.URL, ClientID: "cli", UseIDToken: true}},
				Store:      store,
				HTTPClient: srv.Client(),
				now:        func() time.Time { return tc.now },
			}

			var (
				gotToken string
				err      error
			)
			if tc.viaPlugin401 {
				req := a2aclient.Request{
					BaseURL:         resource,
					ProtocolBinding: a2a.TransportProtocolJSONRPC,
					ServiceParams:   a2aclient.ServiceParams{},
				}
				_, err = runPlugin(t.Context(), m, req, unauthenticated(`Bearer error="invalid_token"`))
			} else {
				gotToken, err = m.Token(t.Context(), resource)
			}

			if tc.wantSignIn {
				if _, ok := errors.AsType[*SignInRequiredError](err); !ok {
					t.Fatalf("refresh without id_token error = %v, want *SignInRequiredError", err)
				}
				if tc.viaPlugin401 && !errors.Is(err, a2a.ErrUnauthenticated) {
					t.Fatalf("Plugin.WrapCall() error = %v, want wrapping %v", err, a2a.ErrUnauthenticated)
				}
			} else {
				if err != nil {
					t.Fatalf("Manager.Token() error = %v, want nil", err)
				}
				if gotToken != tc.wantToken {
					t.Fatalf("Manager.Token() = %q, want %q", gotToken, tc.wantToken)
				}
			}

			_, getErr := store.Get(t.Context(), g.ID())
			if tc.wantGrantKept {
				if getErr != nil {
					t.Fatalf("Store.Get() error = %v, want nil", getErr)
				}
			} else if !errors.Is(getErr, ErrGrantNotFound) {
				t.Fatalf("Store.Get() error = %v, want %v", getErr, ErrGrantNotFound)
			}
		})
	}
}
