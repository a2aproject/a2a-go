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
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/oauth/oauthtest"
	"github.com/google/go-cmp/cmp"
)

func testResourceNoncer(resource string) string {
	sum := sha256.Sum256([]byte(NormalizeResource(resource)))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func testResourceNonceIntercept(_ context.Context, target TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
	req.Nonce = testResourceNoncer(target.Resource)
	return &req, nil
}

func TestTokenExchangeConfigAuthParamsJSONRoundTrip(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  TokenExchangeConfig
	}{
		{name: "nil auth_params stays nil", cfg: TokenExchangeConfig{}},
		{name: "empty map auth_params stays non-nil empty", cfg: TokenExchangeConfig{AuthParams: map[string]string{}}},
		{name: "non-empty auth_params preserved", cfg: TokenExchangeConfig{AuthParams: map[string]string{"prompt": "select_account"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data, err := json.Marshal(tc.cfg)
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}
			var got TokenExchangeConfig
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("json.Unmarshal() error = %v", err)
			}
			if (got.AuthParams == nil) != (tc.cfg.AuthParams == nil) {
				t.Fatalf("TokenExchangeConfig.AuthParams nil = %v, want %v (json=%s)", got.AuthParams == nil, tc.cfg.AuthParams == nil, data)
			}
			if diff := cmp.Diff(tc.cfg.AuthParams, got.AuthParams); diff != "" {
				t.Fatalf("TokenExchangeConfig.AuthParams wrong result (-want +got) diff = %s", diff)
			}
		})
	}
}

func TestRegistrationTokenExchangeValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		reg     Registration
		wantErr string
	}{
		{
			name: "standard token exchange without UseIDToken",
			reg: Registration{
				Authority:     "https://idp.example.com",
				ClientID:      "cli",
				TokenExchange: &TokenExchangeConfig{},
			},
		},
		{
			name: "Intercept with UseIDToken",
			reg: Registration{
				Authority:     "https://idp.example.com",
				ClientID:      "cli",
				UseIDToken:    true,
				TokenExchange: &TokenExchangeConfig{Intercept: testResourceNonceIntercept, AuthParams: map[string]string{"prompt": "select_account"}},
			},
		},
		{
			name: "Intercept without UseIDToken allowed",
			reg: Registration{
				Authority: "https://idp.example.com",
				ClientID:  "cli",
				TokenExchange: &TokenExchangeConfig{Intercept: func(_ context.Context, _ TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
					return &req, nil
				}},
			},
		},
		{
			name: "reserved param in token_exchange.auth_params rejected",
			reg: Registration{
				Authority:     "https://idp.example.com",
				ClientID:      "cli",
				TokenExchange: &TokenExchangeConfig{AuthParams: map[string]string{"nonce": "x"}},
			},
			wantErr: "reserved parameter",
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

func TestTokenExchangeSignIn(t *testing.T) {
	t.Parallel()
	const idpSecret = "idp-desktop-secret"
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{
		OIDCOnly:     true,
		ClientSecret: idpSecret,
		IDTokens:     true,
	})

	var (
		mu          sync.Mutex
		gotExchange url.Values
		agentSrv    *httptest.Server
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		gotExchange = r.PostForm
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token":      "a2p_agent-token",
			"token_type":        "Bearer",
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		}); err != nil {
			t.Errorf("encoding exchange response: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	m := &Manager{
		Clients: []Registration{{
			Authority:    idp.URL,
			ClientID:     "shared-cli",
			ClientSecret: idpSecret,
			Scopes:       []string{"openid", "email"},
			OmitResource: true,
			UseIDToken:   true,
			AuthParams: map[string]string{
				"access_type": "offline",
				"prompt":      "select_account",
			},
			TokenExchange: &TokenExchangeConfig{
				Intercept:  testResourceNonceIntercept,
				AuthParams: map[string]string{"prompt": "select_account"},
			},
		}},
		Store: NewMemoryStore(),
	}

	req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL}
	g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() error = %v, want nil", err)
	}
	if g.AccessToken != "a2p_agent-token" || g.Exchange == nil || g.UseIDToken {
		t.Fatalf("Manager.SignIn() grant = (token=%q, Exchange=%+v, UseIDToken=%v), want exchanged access token", g.AccessToken, g.Exchange, g.UseIDToken)
	}
	if g.Endpoints.Token != idp.URL+"/token" {
		t.Fatalf("grant.Endpoints.Token = %q, want IdP token endpoint %q", g.Endpoints.Token, idp.URL+"/token")
	}
	if diff := cmp.Diff(&GrantExchange{Issuer: agentSrv.URL, Resource: agentSrv.URL}, g.Exchange); diff != "" {
		t.Fatalf("grant.Exchange wrong result (-want +got) diff = %s", diff)
	}

	authQ := idp.LastAuthorizeQuery()
	if got, want := authQ.Get("nonce"), testResourceNoncer(agentSrv.URL); got != want {
		t.Fatalf("IdP authorize nonce = %q, want %q", got, want)
	}
	if authQ.Get("access_type") != "" {
		t.Fatalf("IdP authorize access_type = %q, want empty for token exchange", authQ.Get("access_type"))
	}
	if got := authQ.Get("prompt"); got != "select_account" {
		t.Fatalf("IdP authorize prompt = %q, want %q", got, "select_account")
	}

	mu.Lock()
	exForm := gotExchange
	mu.Unlock()
	if got := exForm.Get("grant_type"); got != grantTypeTokenExchange {
		t.Fatalf("exchange grant_type = %q, want %q", got, grantTypeTokenExchange)
	}
	if got := exForm.Get("subject_token_type"); got != tokenTypeIDToken {
		t.Fatalf("exchange subject_token_type = %q, want %q", got, tokenTypeIDToken)
	}
	if got := exForm.Get("resource"); got != agentSrv.URL {
		t.Fatalf("exchange resource = %q, want %q", got, agentSrv.URL)
	}
	nonce, _, err := parseIDTokenClaims(exForm.Get("subject_token"), idp.URL, "shared-cli", time.Now())
	if err != nil || nonce != testResourceNoncer(agentSrv.URL) {
		t.Fatalf("exchange subject_token nonce = (%q, %v), want %q", nonce, err, testResourceNoncer(agentSrv.URL))
	}

	err = m.Revoke(t.Context(), *g)
	if !errors.Is(err, ErrNoRevocationEndpoint) || !strings.Contains(err.Error(), agentSrv.URL) {
		t.Fatalf("Manager.Revoke() error = %v, want %v naming exchange issuer %q", err, ErrNoRevocationEndpoint, agentSrv.URL)
	}
	if got := idp.Revoked(); len(got) != 0 {
		t.Fatalf("IdP revoked tokens = %v, want none", got)
	}
}

func TestTokenExchangeRefreshRevokeScopesAndReSignIn(t *testing.T) {
	t.Parallel()
	const idpSecret = "idp-secret-must-not-leak"
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{
		OIDCOnly:     true,
		ClientSecret: idpSecret,
		IDTokens:     true,
	})

	var (
		mu             sync.Mutex
		refreshForm    url.Values
		revokeForm     url.Values
		exchangeScopes []string
		refreshCalls   int
		rejectRefresh  bool
		dropExchange   bool
		agentSawCode   bool
		agentSawRevoke bool
		agentSrv       *httptest.Server
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		drop := dropExchange
		mu.Unlock()
		if drop {
			http.NotFound(w, nil)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"revocation_endpoint":   agentSrv.URL + "/oauth/revoke",
			"grant_types_supported": []string{grantTypeTokenExchange, grantTypeRefreshToken},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	mux.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		agentSawRevoke = true
		revokeForm = r.PostForm
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.FormValue("grant_type") {
		case grantTypeAuthorizationCode:
			mu.Lock()
			agentSawCode = true
			mu.Unlock()
			http.Error(w, "unexpected authorization_code", http.StatusBadRequest)
		case grantTypeTokenExchange:
			mu.Lock()
			exchangeScopes = append(exchangeScopes, r.FormValue("scope"))
			mu.Unlock()
			if err := json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "agent-at-1",
				"refresh_token": "agent-rt-1",
				"token_type":    "Bearer",
				"scope":         "tasks:read",
				"expires_in":    3600,
			}); err != nil {
				t.Errorf("encoding exchange response: %v", err)
			}
		case grantTypeRefreshToken:
			mu.Lock()
			refreshCalls++
			refreshForm = r.PostForm
			reject := rejectRefresh
			mu.Unlock()
			if reject {
				w.WriteHeader(http.StatusBadRequest)
				if err := json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"}); err != nil {
					t.Errorf("encoding error: %v", err)
				}
				return
			}
			if err := json.NewEncoder(w).Encode(map[string]any{
				"access_token": "agent-at-2",
				"token_type":   "Bearer",
				"scope":        "tasks:read",
				"expires_in":   3600,
			}); err != nil {
				t.Errorf("encoding refresh response: %v", err)
			}
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	now := time.Now()
	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			ClientSecret:  idpSecret,
			Scopes:        []string{"openid", "email"},
			OmitResource:  true,
			UseIDToken:    true,
			TokenExchange: &TokenExchangeConfig{Intercept: testResourceNonceIntercept},
		}},
		Store: NewMemoryStore(),
		now:   func() time.Time { return now },
	}

	req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL}
	g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() error = %v", err)
	}
	if g.Endpoints.Token != idp.URL+"/token" {
		t.Fatalf("grant.Endpoints.Token = %q, want IdP token endpoint %q", g.Endpoints.Token, idp.URL+"/token")
	}
	wantExchange := &GrantExchange{
		Issuer:        agentSrv.URL,
		Token:         agentSrv.URL + "/oauth/token",
		Revocation:    agentSrv.URL + "/oauth/revoke",
		Resource:      agentSrv.URL,
		GrantedScopes: []string{"tasks:read"},
	}
	if diff := cmp.Diff(wantExchange, g.Exchange); diff != "" {
		t.Fatalf("grant.Exchange wrong result (-want +got) diff = %s", diff)
	}

	// Agent-domain scope ("tasks:read") must not break subpath lookup by IdP scopes.
	subReq := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL + "/a2a", Scopes: []string{"openid", "email"}}
	subGrant, err := m.grantForRequirement(t.Context(), subReq)
	if err != nil || subGrant == nil || subGrant.AccessToken != "agent-at-1" {
		t.Fatalf("Manager.grantForRequirement(subpath) = (%v, %v), want stored exchanged grant", subGrant, err)
	}

	// grantForRequirement must not return the tasks:read grant when tasks:admin is required.
	missingScopeReq := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL, Scopes: []string{"openid", "email"}, ExchangeScopes: []string{"tasks:admin"}}
	if got, err := m.grantForRequirement(t.Context(), missingScopeReq); err != nil || got != nil {
		t.Fatalf("Manager.grantForRequirement(missing exchange scope) = (%v, %v), want (nil, nil)", got, err)
	}

	// insufficient_scope step-up preserves prior exchange scopes and puts agent scopes on ExchangeScopes rather than IdP Scopes.
	stepUpErr := rejectedGrantError(g, g.Resource, parseChallenges([]string{`Bearer error="insufficient_scope", scope="tasks:admin"`}), a2a.ErrUnauthorized)
	if slices.Contains(stepUpErr.Requirement.Scopes, "tasks:admin") {
		t.Fatalf("stepUpErr.Requirement.Scopes = %v, must not include agent scope tasks:admin", stepUpErr.Requirement.Scopes)
	}
	if diff := cmp.Diff([]string{"tasks:admin", "tasks:read"}, stepUpErr.Requirement.ExchangeScopes); diff != "" {
		t.Fatalf("stepUpErr.Requirement.ExchangeScopes wrong result (-want +got) diff = %s", diff)
	}
	if !strings.Contains(stepUpErr.Error(), "tasks:admin") {
		t.Fatalf("SignInRequiredError.Error() = %q, want containing tasks:admin", stepUpErr.Error())
	}
	if _, err := m.SignIn(t.Context(), stepUpErr.Requirement, SignInOptions{ShowURL: oauthtest.Browser(t)}); err != nil {
		t.Fatalf("Manager.SignIn(step-up) error = %v", err)
	}
	if strings.Contains(idp.LastAuthorizeQuery().Get("scope"), "tasks:admin") {
		t.Fatalf("IdP authorize scope leaked agent scope: %q", idp.LastAuthorizeQuery().Get("scope"))
	}
	mu.Lock()
	gotExScopes := slices.Clone(exchangeScopes)
	mu.Unlock()
	if diff := cmp.Diff([]string{"", "tasks:admin tasks:read"}, gotExScopes); diff != "" {
		t.Fatalf("exchange request scopes wrong result (-want +got) diff = %s", diff)
	}

	now = now.Add(59*time.Minute + 30*time.Second)
	tok, err := m.Token(t.Context(), agentSrv.URL)
	if err != nil {
		t.Fatalf("Manager.Token() refresh error = %v", err)
	}
	if tok != "agent-at-2" {
		t.Fatalf("Manager.Token() = %q, want %q", tok, "agent-at-2")
	}
	mu.Lock()
	gotRefresh, gotCalls := refreshForm, refreshCalls
	mu.Unlock()
	if gotCalls != 1 || gotRefresh.Has("client_secret") || gotRefresh.Has("client_id") {
		t.Fatalf("agent refresh (calls=%d, form=%v), want 1 call without IdP client_id/client_secret", gotCalls, gotRefresh)
	}
	if got := gotRefresh.Get("resource"); got != agentSrv.URL {
		t.Fatalf("agent refresh resource = %q, want %q", got, agentSrv.URL)
	}

	if err := m.Revoke(t.Context(), *g); err != nil {
		t.Fatalf("Manager.Revoke(exchanged) error = %v", err)
	}
	mu.Lock()
	gotRevoke := revokeForm
	agentSawRevoke = false
	rejectRefresh = true
	dropExchange = true
	mu.Unlock()
	if gotRevoke.Has("client_secret") || gotRevoke.Has("client_id") {
		t.Fatalf("agent revoke form leaked IdP credentials: %v", gotRevoke)
	}

	reSignInReq := g.requirement()
	g2, err := m.SignIn(t.Context(), reSignInReq, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() re-sign-in after agent drops token exchange error = %v", err)
	}
	if g2.Exchange != nil || !g2.UseIDToken {
		t.Fatalf("re-sign-in grant = (Exchange=%+v, UseIDToken=%v), want direct IdP ID token grant", g2.Exchange, g2.UseIDToken)
	}
	if err := m.Revoke(t.Context(), *g2); err != nil {
		t.Fatalf("Manager.Revoke() on direct re-signed-in grant error = %v", err)
	}
	mu.Lock()
	sawCode, sawRevoke := agentSawCode, agentSawRevoke
	mu.Unlock()
	if sawCode || sawRevoke {
		t.Fatalf("agent received IdP credentials on re-sign-in/revoke: sawCode=%v, sawRevoke=%v", sawCode, sawRevoke)
	}
	if got := idp.Revoked(); len(got) != 1 || got[0] != g2.RefreshToken {
		t.Fatalf("IdP revoked tokens = %v, want [%q]", got, g2.RefreshToken)
	}
}

func TestTokenExchangeAccessTokenAndDeviceFlow(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{})

	var (
		mu          sync.Mutex
		subjectType string
		agentSrv    *httptest.Server
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		subjectType = r.FormValue("subject_token_type")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token": "device-exchanged-token",
			"token_type":   "Bearer",
		}); err != nil {
			t.Errorf("encoding exchange response: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			TokenExchange: &TokenExchangeConfig{},
		}},
		Store: NewMemoryStore(),
		sleep: func(context.Context, time.Duration) error { return nil },
	}
	req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL}

	g, err := m.SignIn(t.Context(), req, SignInOptions{
		ShowCode: func(dc DeviceCode) { oauthtest.Browser(t)(dc.VerificationURIComplete) },
	})
	if err != nil {
		t.Fatalf("Manager.SignIn(device access_token exchange) error = %v, want nil", err)
	}
	if g.AccessToken != "device-exchanged-token" || g.Exchange == nil {
		t.Fatalf("Manager.SignIn(device) grant = (token=%q, Exchange=%+v), want exchanged token", g.AccessToken, g.Exchange)
	}
	mu.Lock()
	gotType := subjectType
	mu.Unlock()
	if gotType != tokenTypeAccessToken {
		t.Fatalf("exchange subject_token_type = %q, want %q", gotType, tokenTypeAccessToken)
	}
}

func TestTokenExchangeDeviceFlowFallbackAndDeniedError(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})
	var (
		mu       sync.Mutex
		deny     bool
		agentSrv *httptest.Server
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		shouldDeny := deny
		mu.Unlock()
		if shouldDeny {
			w.WriteHeader(http.StatusForbidden)
			if err := json.NewEncoder(w).Encode(map[string]string{
				"error":             "access_denied",
				"error_description": "email not allowed",
			}); err != nil {
				t.Errorf("encoding error: %v", err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token": "browser-fallback-token",
			"token_type":   "Bearer",
		}); err != nil {
			t.Errorf("encoding token: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			OmitResource:  true,
			UseIDToken:    true,
			TokenExchange: &TokenExchangeConfig{Intercept: testResourceNonceIntercept},
		}},
		Store: NewMemoryStore(),
	}
	req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL, PreferDevice: true}

	if _, err := m.SignIn(t.Context(), req, SignInOptions{ShowCode: func(DeviceCode) {}}); !errors.Is(err, ErrBrowserRequired) {
		t.Fatalf("Manager.SignIn(device-only) error = %v, want %v", err, ErrBrowserRequired)
	}

	g, err := m.SignIn(t.Context(), req, SignInOptions{
		ShowURL:  oauthtest.Browser(t),
		ShowCode: func(DeviceCode) { t.Errorf("ShowCode called when browser fallback was available") },
	})
	if err != nil || g.AccessToken != "browser-fallback-token" {
		t.Fatalf("Manager.SignIn(ShowURL+ShowCode, PreferDevice) = (%v, %v), want browser fallback success", g, err)
	}

	mu.Lock()
	deny = true
	mu.Unlock()
	_, err = m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
	var oe *Error
	if !errors.As(err, &oe) || oe.Code != "access_denied" {
		t.Fatalf("Manager.SignIn() denied exchange error = %v, want *oauth.Error access_denied", err)
	}
}

func TestTokenExchangeDiscoveryErrorsAndExplicitResourceMetadata(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})

	var (
		mu       sync.Mutex
		failAS   bool
		agentSrv *httptest.Server
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /custom/prm", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		shouldFail := failAS
		mu.Unlock()
		if shouldFail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token": "custom-prm-token",
			"token_type":   "Bearer",
		}); err != nil {
			t.Errorf("encoding token: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			OmitResource:  true,
			UseIDToken:    true,
			TokenExchange: &TokenExchangeConfig{Intercept: testResourceNonceIntercept},
		}},
		Store: NewMemoryStore(),
	}
	req := &Requirement{
		Endpoints:           testEndpoints(idp),
		Resource:            agentSrv.URL,
		ResourceMetadataURL: agentSrv.URL + "/custom/prm",
	}

	// Transient 503 on AS metadata must fail rather than silently downgrade to direct sign-in.
	mu.Lock()
	failAS = true
	mu.Unlock()
	if _, err := m.BeginSignIn(t.Context(), req, testRedirectURI, nil); err == nil {
		t.Fatalf("Manager.BeginSignIn() with 503 AS metadata error = nil, want FailureError")
	} else if _, ok := errors.AsType[*FailureError](err); !ok {
		t.Fatalf("Manager.BeginSignIn() error = %T (%v), want *FailureError", err, err)
	}

	// Canceled context must fail rather than silently downgrade.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.BeginSignIn(canceledCtx, req, testRedirectURI, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Manager.BeginSignIn(canceled) error = %v, want %v", err, context.Canceled)
	}

	// Non-default ResourceMetadataURL is followed, preserved on Grant.Exchange, and propagated on rejectedGrantError.
	mu.Lock()
	failAS = false
	mu.Unlock()
	g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn(explicit ResourceMetadataURL) error = %v, want nil", err)
	}
	if g.AccessToken != "custom-prm-token" {
		t.Fatalf("Manager.SignIn() AccessToken = %q, want %q", g.AccessToken, "custom-prm-token")
	}
	if g.Exchange == nil || g.Exchange.ResourceMetadataURL != req.ResourceMetadataURL {
		t.Fatalf("Grant.Exchange.ResourceMetadataURL = %+v, want %q", g.Exchange, req.ResourceMetadataURL)
	}
	rej := rejectedGrantError(g, g.Resource, parseChallenges([]string{`Bearer error="invalid_token"`}), a2a.ErrUnauthenticated)
	if rej.Requirement.ResourceMetadataURL != req.ResourceMetadataURL {
		t.Fatalf("rejectedGrantError ResourceMetadataURL = %q, want %q", rej.Requirement.ResourceMetadataURL, req.ResourceMetadataURL)
	}
	rejOverride := rejectedGrantError(g, g.Resource, parseChallenges([]string{`Bearer error="invalid_token", resource_metadata="https://agent.example.com/new/prm"`}), a2a.ErrUnauthenticated)
	if rejOverride.Requirement.ResourceMetadataURL != "https://agent.example.com/new/prm" {
		t.Fatalf("rejectedGrantError override ResourceMetadataURL = %q, want %q", rejOverride.Requirement.ResourceMetadataURL, "https://agent.example.com/new/prm")
	}
}

func TestTokenExchangeSkipsIdPAndUsesPRMResourceForNonce(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})

	var (
		mu       sync.Mutex
		agentSrv *httptest.Server
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{idp.URL, agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	var gotNonce string
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		nonce, _, _ := parseIDTokenClaims(r.FormValue("subject_token"), idp.URL, "shared-cli", time.Now())
		mu.Lock()
		gotNonce = nonce
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token": "subpath-agent-token",
			"token_type":   "Bearer",
		}); err != nil {
			t.Errorf("encoding exchange response: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	var idpMetaSrv *httptest.Server
	idpMetaMux := http.NewServeMux()
	idpMetaMux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                idpMetaSrv.URL,
			"token_endpoint":        idpMetaSrv.URL + "/token",
			"grant_types_supported": []string{grantTypeAuthorizationCode, grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding IdP metadata: %v", err)
		}
	})
	idpMetaSrv = httptest.NewServer(idpMetaMux)
	t.Cleanup(idpMetaSrv.Close)

	var onlyIdPPRM *httptest.Server
	onlyIdPPRMMux := http.NewServeMux()
	onlyIdPPRMMux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              onlyIdPPRM.URL,
			"authorization_servers": []string{idpMetaSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	onlyIdPPRM = httptest.NewServer(onlyIdPPRMMux)
	t.Cleanup(onlyIdPPRM.Close)

	got, err := (fetcher{client: onlyIdPPRM.Client()}).tokenExchangeTarget(t.Context(), onlyIdPPRM.URL, "", idpMetaSrv.URL, false)
	if err != nil || got != nil {
		t.Fatalf("tokenExchangeTarget() for IdP-only PRM = (%+v, %v), want (nil, nil)", got, err)
	}
	// Non-HTTPS resource returns (nil, nil) instead of failing sign-in.
	if got, err := (fetcher{client: onlyIdPPRM.Client()}).tokenExchangeTarget(t.Context(), "grpc://agent.example.com:443", "", idpMetaSrv.URL, false); err != nil || got != nil {
		t.Fatalf("tokenExchangeTarget(non-HTTPS) = (%+v, %v), want (nil, nil)", got, err)
	}

	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			OmitResource:  true,
			UseIDToken:    true,
			TokenExchange: &TokenExchangeConfig{Intercept: testResourceNonceIntercept},
		}},
		Store: NewMemoryStore(),
	}
	req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL + "/a2a"}
	g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() subpath resource error = %v", err)
	}
	if g.AccessToken != "subpath-agent-token" {
		t.Fatalf("Manager.SignIn() AccessToken = %q, want %q", g.AccessToken, "subpath-agent-token")
	}
	mu.Lock()
	nonce := gotNonce
	mu.Unlock()
	if want := testResourceNoncer(agentSrv.URL); nonce != want {
		t.Fatalf("token exchange nonce = %q, want PRM resource binding %q", nonce, want)
	}
}

func TestTokenExchangeClientAuthAndAmbiguousRegistration(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})
	const exClientID = "exchange-client"
	const exSecret = "exchange-secret"

	var (
		mu       sync.Mutex
		gotAuth  []string
		agentSrv *httptest.Server
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"revocation_endpoint":   agentSrv.URL + "/oauth/revoke",
			"grant_types_supported": []string{grantTypeTokenExchange, grantTypeRefreshToken},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "authed-exchanged-token",
			"refresh_token": "authed-exchanged-rt",
			"token_type":    "Bearer",
			"expires_in":    3600,
		}); err != nil {
			t.Errorf("encoding token: %v", err)
		}
	})
	mux.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	now := time.Now()
	m := &Manager{
		Clients: []Registration{
			{
				Authority:     idp.URL,
				ClientID:      "idp-client",
				UseIDToken:    true,
				TokenExchange: &TokenExchangeConfig{},
			},
			{
				Authority:    agentSrv.URL,
				ClientID:     exClientID,
				ClientSecret: exSecret,
			},
		},
		Store: NewMemoryStore(),
		now:   func() time.Time { return now },
	}
	req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL}
	g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() error = %v, want nil", err)
	}
	now = now.Add(59*time.Minute + 30*time.Second)
	if _, err := m.Token(t.Context(), agentSrv.URL); err != nil {
		t.Fatalf("Manager.Token(refresh) error = %v, want nil", err)
	}
	if err := m.Revoke(t.Context(), *g); err != nil {
		t.Fatalf("Manager.Revoke() error = %v, want nil", err)
	}

	wantBasic := "Basic " + base64.StdEncoding.EncodeToString([]byte(exClientID+":"+exSecret))
	mu.Lock()
	authHeaders := slices.Clone(gotAuth)
	mu.Unlock()
	if diff := cmp.Diff([]string{wantBasic, wantBasic, wantBasic}, authHeaders); diff != "" {
		t.Fatalf("exchange Authorization headers wrong result (-want +got) diff = %s", diff)
	}

	ambig := &Manager{
		Clients: []Registration{
			{Authority: idp.URL, ClientID: "idp-client", UseIDToken: true, TokenExchange: &TokenExchangeConfig{}},
			{Authority: agentSrv.URL, ClientID: "ex-1"},
			{Authority: agentSrv.URL, ClientID: "ex-2"},
		},
		Store: NewMemoryStore(),
	}
	_, err = ambig.BeginSignIn(t.Context(), req, testRedirectURI, nil)
	if _, ok := errors.AsType[*AmbiguousClientError](err); !ok {
		t.Fatalf("Manager.BeginSignIn(ambiguous exchange client) error = %v, want *AmbiguousClientError", err)
	}
}

func TestTokenExchangeChallengeRoutesScopesToExchangeScopes(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})

	var agentSrv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /prm", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{idp.URL, agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /agent", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+agentSrv.URL+`/prm", scope="tasks:read tasks:write"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			UseIDToken:    true,
			TokenExchange: &TokenExchangeConfig{},
		}},
		Store: NewMemoryStore(),
	}
	got, err := m.Discover(t.Context(), agentSrv.URL+"/agent", nil)
	if err != nil {
		t.Fatalf("Manager.Discover() error = %v, want nil", err)
	}
	if got == nil {
		t.Fatalf("Manager.Discover() = nil, want requirement")
	}
	if len(got.Scopes) != 0 {
		t.Fatalf("Requirement.Scopes = %v, want empty (agent scopes must go to ExchangeScopes)", got.Scopes)
	}
	if diff := cmp.Diff([]string{"tasks:read", "tasks:write"}, got.ExchangeScopes); diff != "" {
		t.Fatalf("Requirement.ExchangeScopes wrong result (-want +got) diff = %s", diff)
	}
	if want := agentSrv.URL + "/prm"; got.ResourceMetadataURL != want {
		t.Fatalf("Requirement.ResourceMetadataURL = %q, want %q", got.ResourceMetadataURL, want)
	}
}

func TestTokenExchangeRejectsUnusableAuthorizationServers(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})

	var agentSrv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{"http://insecure.example.com"},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			UseIDToken:    true,
			TokenExchange: &TokenExchangeConfig{},
		}},
		Store: NewMemoryStore(),
	}
	req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL}
	if _, err := m.BeginSignIn(t.Context(), req, testRedirectURI, nil); err == nil {
		t.Fatalf("Manager.BeginSignIn() with unusable PRM authorization_servers error = nil, want *FailureError")
	} else if _, ok := errors.AsType[*FailureError](err); !ok {
		t.Fatalf("Manager.BeginSignIn() error = %T (%v), want *FailureError", err, err)
	}
}

func TestTokenExchangeCardFallbackOn401RoutesMetadataAndScopes(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})

	var (
		mu             sync.Mutex
		exchangeScopes string
		agentSrv       *httptest.Server
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /custom/prm", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		exchangeScopes = r.FormValue("scope")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token": "fallback-exchanged-token",
			"token_type":   "Bearer",
			"scope":        r.FormValue("scope"),
		}); err != nil {
			t.Errorf("encoding exchange response: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	card := &a2a.AgentCard{
		Name: "optional-oidc-exchange",
		SecuritySchemes: a2a.NamedSecuritySchemes{
			"pairing": a2a.HTTPAuthSecurityScheme{Scheme: "Bearer"},
			"oidc":    a2a.OpenIDConnectSecurityScheme{OpenIDConnectURL: idp.URL + wellKnownOpenIDConfig},
		},
		SecurityRequirements: a2a.SecurityRequirementsOptions{{"pairing": nil}, {"oidc": {"email"}}},
	}
	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			OmitResource:  true,
			UseIDToken:    true,
			TokenExchange: &TokenExchangeConfig{Intercept: testResourceNonceIntercept},
		}},
		Store: NewMemoryStore(),
	}
	req := a2aclient.Request{
		BaseURL:         agentSrv.URL,
		ProtocolBinding: a2a.TransportProtocolJSONRPC,
		Card:            card,
		ServiceParams:   a2aclient.ServiceParams{},
	}
	challenge := `Bearer realm="a2a", resource_metadata="` + agentSrv.URL + `/custom/prm", scope="tasks:read tasks:write"`
	_, err := runPlugin(t.Context(), m, req, unauthenticated(challenge))
	var sr *SignInRequiredError
	if !errors.As(err, &sr) {
		t.Fatalf("Plugin.WrapCall() error = %v, want *SignInRequiredError", err)
	}
	if want := agentSrv.URL + "/custom/prm"; sr.Requirement.ResourceMetadataURL != want {
		t.Fatalf("SignInRequiredError.Requirement.ResourceMetadataURL = %q, want %q", sr.Requirement.ResourceMetadataURL, want)
	}
	if diff := cmp.Diff([]string{"email"}, sr.Requirement.Scopes); diff != "" {
		t.Fatalf("SignInRequiredError.Requirement.Scopes wrong result (-want +got) diff = %s", diff)
	}
	if diff := cmp.Diff([]string{"tasks:read", "tasks:write"}, sr.Requirement.ExchangeScopes); diff != "" {
		t.Fatalf("SignInRequiredError.Requirement.ExchangeScopes wrong result (-want +got) diff = %s", diff)
	}

	g, err := m.SignIn(t.Context(), sr.Requirement, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() error = %v, want nil", err)
	}
	if g.AccessToken != "fallback-exchanged-token" || g.Exchange == nil {
		t.Fatalf("Manager.SignIn() grant = (token=%q, Exchange=%+v), want exchanged token", g.AccessToken, g.Exchange)
	}
	idpScopes := strings.Fields(idp.LastAuthorizeQuery().Get("scope"))
	if slices.Contains(idpScopes, "tasks:read") || slices.Contains(idpScopes, "tasks:write") {
		t.Fatalf("IdP authorize scope = %v, must not contain agent exchange scopes", idpScopes)
	}
	mu.Lock()
	gotExchangeScopes := exchangeScopes
	mu.Unlock()
	if gotExchangeScopes != "tasks:read tasks:write" {
		t.Fatalf("exchange scope = %q, want %q", gotExchangeScopes, "tasks:read tasks:write")
	}
}

func TestTokenExchangeIntercept(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})

	var (
		mu          sync.Mutex
		gotExchange url.Values
		gotRefresh  url.Values
		gotTarget   TokenExchangeTarget
		agentSrv    *httptest.Server
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		if r.FormValue("grant_type") == grantTypeRefreshToken {
			gotRefresh = r.PostForm
		} else {
			gotExchange = r.PostForm
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "sts-access-token-" + r.FormValue("grant_type"),
			"token_type":    "Bearer",
			"expires_in":    600,
			"refresh_token": "sts-refresh-token",
		}); err != nil {
			t.Errorf("encoding token response: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	const tokenTypeJWT = "urn:ietf:params:oauth:token-type:jwt"
	regAuthParams := map[string]string{"access_type": "offline", "prompt": "consent"}
	now := time.Now()
	m := &Manager{
		Clients: []Registration{{
			Authority:    idp.URL,
			ClientID:     "shared-cli",
			OmitResource: true,
			UseIDToken:   true,
			AuthParams:   regAuthParams,
			TokenExchange: &TokenExchangeConfig{
				Intercept: func(_ context.Context, target TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
					mu.Lock()
					gotTarget = target
					mu.Unlock()
					req.Nonce = "custom-nonce-" + target.Issuer
					req.SubjectTokenType = tokenTypeJWT
					delete(req.AuthParams, "access_type")
					req.AuthParams["login_hint"] = "user@example.com"
					req.OmitResource = true
					req.RequestedTokenType = tokenTypeAccessToken
					req.Audience = "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/p/providers/g"
					req.Params = map[string]string{"options": `{"userProject":"123"}`}
					return &req, nil
				},
			},
		}},
		Store: NewMemoryStore(),
		now:   func() time.Time { return now },
	}

	g, err := m.SignIn(t.Context(), &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL}, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() error = %v, want nil", err)
	}
	wantTarget := TokenExchangeTarget{
		Resource:      agentSrv.URL,
		Issuer:        agentSrv.URL,
		TokenEndpoint: agentSrv.URL + "/oauth/token",
	}
	if diff := cmp.Diff(wantTarget, gotTarget); diff != "" {
		t.Fatalf("TokenExchangeTarget wrong result (-want +got) diff = %s", diff)
	}
	if diff := cmp.Diff(map[string]string{"access_type": "offline", "prompt": "consent"}, regAuthParams); diff != "" {
		t.Fatalf("Registration.AuthParams was mutated (-want +got) diff = %s", diff)
	}

	authQ := idp.LastAuthorizeQuery()
	if authQ.Get("access_type") != "" || authQ.Get("prompt") != "consent" || authQ.Get("login_hint") != "user@example.com" {
		t.Fatalf("IdP authorize query = %v, want prompt=consent, login_hint=user@example.com, no access_type", authQ)
	}

	mu.Lock()
	exForm := gotExchange
	mu.Unlock()
	if exForm.Has("resource") {
		t.Fatalf("exchange form included resource %q, want omitted", exForm.Get("resource"))
	}
	if got := exForm.Get("subject_token_type"); got != tokenTypeJWT {
		t.Fatalf("exchange subject_token_type = %q, want %q", got, tokenTypeJWT)
	}
	if got := exForm.Get("requested_token_type"); got != tokenTypeAccessToken {
		t.Fatalf("exchange requested_token_type = %q, want %q", got, tokenTypeAccessToken)
	}
	if want := "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/p/providers/g"; exForm.Get("audience") != want {
		t.Fatalf("exchange audience = %q, want %q", exForm.Get("audience"), want)
	}
	if want := `{"userProject":"123"}`; exForm.Get("options") != want {
		t.Fatalf("exchange options = %q, want %q", exForm.Get("options"), want)
	}
	if g.Exchange == nil || !g.Exchange.OmitResource || g.Exchange.Issuer != agentSrv.URL {
		t.Fatalf("Grant.Exchange = %+v, want OmitResource=true and Issuer %q", g.Exchange, agentSrv.URL)
	}

	now = g.ExpiresAt.Add(-30 * time.Second)
	if _, err := m.Token(t.Context(), agentSrv.URL); err != nil {
		t.Fatalf("Manager.Token(refresh) error = %v, want nil", err)
	}
	mu.Lock()
	refForm := gotRefresh
	mu.Unlock()
	if refForm.Has("resource") {
		t.Fatalf("refresh form included resource %q, want omitted", refForm.Get("resource"))
	}
}

func TestTokenExchangeInterceptErrors(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})

	var agentSrv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding resource metadata: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding server metadata: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	errSentinel := errors.New("exchange rejected by policy")
	tests := []struct {
		name       string
		useIDToken bool
		intercept  func(context.Context, TokenExchangeTarget, TokenExchangeRequest) (*TokenExchangeRequest, error)
		wantErr    error
		wantSubstr string
	}{
		{
			name:       "intercept error returned directly",
			useIDToken: true,
			intercept: func(context.Context, TokenExchangeTarget, TokenExchangeRequest) (*TokenExchangeRequest, error) {
				return nil, errSentinel
			},
			wantErr: errSentinel,
		},
		{
			name:       "nonce without UseIDToken rejected",
			useIDToken: false,
			intercept: func(_ context.Context, _ TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
				req.Nonce = "bound"
				return &req, nil
			},
			wantSubstr: "requires use_id_token",
		},
		{
			name:       "nonce when Intercept clears UseIDToken rejected",
			useIDToken: true,
			intercept: func(_ context.Context, _ TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
				req.UseIDToken = false
				req.Nonce = "bound"
				return &req, nil
			},
			wantSubstr: "requires use_id_token",
		},
		{
			name:       "reserved auth param rejected",
			useIDToken: true,
			intercept: func(_ context.Context, _ TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
				req.AuthParams = map[string]string{"client_id": "hijack"}
				return &req, nil
			},
			wantSubstr: "reserved parameter",
		},
		{
			name:       "reserved exchange param rejected",
			useIDToken: true,
			intercept: func(_ context.Context, _ TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
				req.Params = map[string]string{"subject_token": "hijack"}
				return &req, nil
			},
			wantSubstr: "reserved parameter",
		},
		{
			name:       "empty exchange param name rejected",
			useIDToken: true,
			intercept: func(_ context.Context, _ TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
				req.Params = map[string]string{"": "v"}
				return &req, nil
			},
			wantSubstr: "empty parameter name",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := &Manager{
				Clients: []Registration{{
					Authority:     idp.URL,
					ClientID:      "shared-cli",
					UseIDToken:    tc.useIDToken,
					TokenExchange: &TokenExchangeConfig{Intercept: tc.intercept},
				}},
				Store: NewMemoryStore(),
			}
			_, err := m.BeginSignIn(t.Context(), &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL}, testRedirectURI, nil)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Manager.BeginSignIn() error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("Manager.BeginSignIn() error = %v, want containing %q", err, tc.wantSubstr)
			}
		})
	}
}

func TestTokenExchangeInteractiveServers(t *testing.T) {
	t.Parallel()

	newInteractiveAS := func(t *testing.T) (*httptest.Server, *atomic.Bool) {
		t.Helper()
		var (
			srv    *httptest.Server
			called atomic.Bool
		)
		mux := http.NewServeMux()
		mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 srv.URL,
				"authorization_endpoint": srv.URL + "/authorize",
				"token_endpoint":         srv.URL + "/token",
				"grant_types_supported":  []string{grantTypeAuthorizationCode, grantTypeTokenExchange},
			}); err != nil {
				t.Errorf("encoding interactive AS metadata: %v", err)
			}
		})
		mux.HandleFunc("POST /token", func(w http.ResponseWriter, _ *http.Request) {
			called.Store(true)
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"access_token": "interactive-sts-token",
				"token_type":   "Bearer",
				"expires_in":   3600,
			}); err != nil {
				t.Errorf("encoding token response: %v", err)
			}
		})
		srv = httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		return srv, &called
	}

	tests := []struct {
		name             string
		includeIdPInPRM  bool
		allowInteractive bool
		wantExchanged    bool
	}{
		{
			name:             "default skips interactive AS when IdP is in PRM",
			includeIdPInPRM:  true,
			allowInteractive: false,
			wantExchanged:    false,
		},
		{
			name:             "default skips interactive AS when IdP is only in card",
			includeIdPInPRM:  false,
			allowInteractive: false,
			wantExchanged:    false,
		},
		{
			name:             "AllowInteractiveServers enables exchange when IdP is in PRM",
			includeIdPInPRM:  true,
			allowInteractive: true,
			wantExchanged:    true,
		},
		{
			name:             "AllowInteractiveServers enables exchange when IdP is only in card",
			includeIdPInPRM:  false,
			allowInteractive: true,
			wantExchanged:    true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})
			altAS, altTokenCalled := newInteractiveAS(t)

			var agentSrv *httptest.Server
			agentMux := http.NewServeMux()
			agentMux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
				servers := []string{altAS.URL}
				if tc.includeIdPInPRM {
					servers = []string{idp.URL, altAS.URL}
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{
					"resource":              agentSrv.URL,
					"authorization_servers": servers,
				}); err != nil {
					t.Errorf("encoding PRM: %v", err)
				}
			})
			agentSrv = httptest.NewServer(agentMux)
			t.Cleanup(agentSrv.Close)

			var (
				mu        sync.Mutex
				gotTarget TokenExchangeTarget
			)
			m := &Manager{
				Clients: []Registration{{
					Authority:  idp.URL,
					ClientID:   "shared-cli",
					UseIDToken: true,
					TokenExchange: &TokenExchangeConfig{
						AllowInteractiveServers: tc.allowInteractive,
						Intercept: func(_ context.Context, target TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
							mu.Lock()
							gotTarget = target
							mu.Unlock()
							return &req, nil
						},
					},
				}},
				Store: NewMemoryStore(),
			}
			g, err := m.SignIn(t.Context(), &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL}, SignInOptions{ShowURL: oauthtest.Browser(t)})
			if err != nil {
				t.Fatalf("Manager.SignIn() error = %v, want nil", err)
			}
			if !tc.wantExchanged {
				if altTokenCalled.Load() {
					t.Fatalf("interactive AS token endpoint was called; credential leaked")
				}
				if g.Exchange != nil {
					t.Fatalf("Grant.Exchange = %+v, want nil for direct IdP sign-in", g.Exchange)
				}
				return
			}
			if !altTokenCalled.Load() || g.Exchange == nil || g.AccessToken != "interactive-sts-token" {
				t.Fatalf("Manager.SignIn() = (token=%q, Exchange=%+v, called=%v), want exchanged grant", g.AccessToken, g.Exchange, altTokenCalled.Load())
			}
			mu.Lock()
			target := gotTarget
			mu.Unlock()
			if want := altAS.URL + "/authorize"; target.AuthorizationEndpoint != want {
				t.Fatalf("TokenExchangeTarget.AuthorizationEndpoint = %q, want %q", target.AuthorizationEndpoint, want)
			}
		})
	}
}

func TestTokenExchangeInterceptSkipMapsScopesAndPerExchangeIDToken(t *testing.T) {
	t.Parallel()
	newExchangePair := func(t *testing.T) (*oauthtest.AuthServer, *httptest.Server, *atomic.Int32, func() url.Values) {
		t.Helper()
		idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})
		var (
			mu       sync.Mutex
			exForm   url.Values
			exCalled atomic.Int32
			agentSrv *httptest.Server
		)
		mux := http.NewServeMux()
		mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"resource":              agentSrv.URL,
				"authorization_servers": []string{idp.URL, agentSrv.URL},
			}); err != nil {
				t.Errorf("encoding PRM: %v", err)
			}
		})
		mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"issuer":                agentSrv.URL,
				"token_endpoint":        agentSrv.URL + "/oauth/token",
				"grant_types_supported": []string{grantTypeTokenExchange},
			}); err != nil {
				t.Errorf("encoding AS metadata: %v", err)
			}
		})
		mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
			exCalled.Add(1)
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			exForm = r.PostForm
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(map[string]any{
				"access_token": "exchanged-token",
				"token_type":   "Bearer",
				"expires_in":   3600,
				"scope":        r.FormValue("scope"),
			}); err != nil {
				t.Errorf("encoding exchange response: %v", err)
			}
		})
		mux.HandleFunc("GET /agent", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+agentSrv.URL+wellKnownResourceMetadata+`", scope="tasks:read tasks:write"`)
			w.WriteHeader(http.StatusUnauthorized)
		})
		agentSrv = httptest.NewServer(mux)
		t.Cleanup(agentSrv.Close)
		return idp, agentSrv, &exCalled, func() url.Values {
			mu.Lock()
			defer mu.Unlock()
			return exForm
		}
	}

	t.Run("returning nil declines exchange, folds challenge scopes, and reuses direct grant", func(t *testing.T) {
		t.Parallel()
		idp, agentSrv, exCalled, _ := newExchangePair(t)
		m := &Manager{
			Clients: []Registration{{
				Authority: idp.URL,
				ClientID:  "shared-cli",
				Scopes:    []string{"fallback"},
				TokenExchange: &TokenExchangeConfig{
					Intercept: func(_ context.Context, _ TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
						if req.AuthParams == nil || req.Params == nil {
							t.Errorf("TokenExchangeRequest maps = (%v, %v), want non-nil", req.AuthParams, req.Params)
						}
						return nil, nil
					},
				},
			}},
			Store: NewMemoryStore(),
		}
		req, err := m.Discover(t.Context(), agentSrv.URL+"/agent", nil)
		if err != nil {
			t.Fatalf("Manager.Discover() error = %v, want nil", err)
		}
		if diff := cmp.Diff([]string{"tasks:read", "tasks:write"}, req.ExchangeScopes); diff != "" {
			t.Fatalf("Requirement.ExchangeScopes wrong result (-want +got) diff = %s", diff)
		}
		g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
		if err != nil {
			t.Fatalf("Manager.SignIn() error = %v, want nil", err)
		}
		if g.Exchange != nil || exCalled.Load() != 0 {
			t.Fatalf("Grant.Exchange = %+v, exchange calls = %d, want direct sign-in", g.Exchange, exCalled.Load())
		}
		if diff := cmp.Diff([]string{"tasks:read", "tasks:write"}, strings.Fields(idp.LastAuthorizeQuery().Get("scope"))); diff != "" {
			t.Fatalf("IdP authorize scopes after nil skip wrong result (-want +got) diff = %s", diff)
		}
		reused, err := m.grantForRequirement(t.Context(), req)
		if err != nil {
			t.Fatalf("Manager.grantForRequirement() error = %v, want nil", err)
		}
		if reused == nil || reused.AccessToken != g.AccessToken {
			t.Fatalf("Manager.grantForRequirement() = %+v, want reused direct grant %q", reused, g.AccessToken)
		}
	})

	t.Run("per-target UseIDToken override in both directions, pre-initialized maps, and IdP resource omission", func(t *testing.T) {
		t.Parallel()
		idp, agentSrv, _, getExForm := newExchangePair(t)
		m := &Manager{
			Clients: []Registration{{
				Authority:    idp.URL,
				ClientID:     "shared-cli",
				OmitResource: false,
				UseIDToken:   false,
				TokenExchange: &TokenExchangeConfig{
					UseIDToken: false,
					Intercept: func(_ context.Context, target TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
						req.UseIDToken = true
						req.AuthParams["prompt"] = "select_account"
						req.Params["actor_token"] = "act-1"
						req.Scopes = append(req.Scopes, "offline_access")
						req.Nonce = testResourceNoncer(target.Resource)
						return &req, nil
					},
				},
			}},
			Store: NewMemoryStore(),
		}
		req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL, ExchangeScopes: []string{"tasks:read"}}
		g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
		if err != nil {
			t.Fatalf("Manager.SignIn() error = %v, want nil", err)
		}
		if g.AccessToken != "exchanged-token" || g.Exchange == nil {
			t.Fatalf("Manager.SignIn() = %+v, want exchanged grant", g)
		}
		authQ := idp.LastAuthorizeQuery()
		if got := authQ.Get("resource"); got != "" {
			t.Fatalf("IdP authorize resource = %q, want empty during token exchange", got)
		}
		if got := idp.LastForm("/token").Get("resource"); got != "" {
			t.Fatalf("IdP token resource = %q, want empty during token exchange", got)
		}
		if got := authQ.Get("prompt"); got != "select_account" {
			t.Fatalf("IdP authorize prompt = %q, want select_account", got)
		}
		if !slices.Contains(strings.Fields(authQ.Get("scope")), "openid") {
			t.Fatalf("IdP authorize scope = %q, want containing openid", authQ.Get("scope"))
		}
		gotForm := getExForm()
		if got := gotForm.Get("subject_token_type"); got != tokenTypeIDToken {
			t.Fatalf("exchange subject_token_type = %q, want %q", got, tokenTypeIDToken)
		}
		if got := gotForm.Get("actor_token"); got != "act-1" {
			t.Fatalf("exchange actor_token = %q, want act-1", got)
		}
		if diff := cmp.Diff([]string{"offline_access", "tasks:read"}, strings.Fields(gotForm.Get("scope"))); diff != "" {
			t.Fatalf("exchange scope wrong result (-want +got) diff = %s", diff)
		}
		if diff := cmp.Diff([]string{"offline_access", "tasks:read"}, g.Exchange.Scopes); diff != "" {
			t.Fatalf("Grant.Exchange.Scopes wrong result (-want +got) diff = %s", diff)
		}

		idp2, agentSrv2, _, getExForm2 := newExchangePair(t)
		m2 := &Manager{
			Clients: []Registration{{
				Authority:  idp2.URL,
				ClientID:   "shared-cli",
				UseIDToken: true,
				TokenExchange: &TokenExchangeConfig{
					UseIDToken: true,
					Intercept: func(_ context.Context, _ TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) {
						req.UseIDToken = false
						return &req, nil
					},
				},
			}},
			Store: NewMemoryStore(),
		}
		g2, err := m2.SignIn(t.Context(), &Requirement{Endpoints: testEndpoints(idp2), Resource: agentSrv2.URL}, SignInOptions{ShowURL: oauthtest.Browser(t)})
		if err != nil {
			t.Fatalf("Manager.SignIn(override UseIDToken=false) error = %v, want nil", err)
		}
		if g2.AccessToken != "exchanged-token" || g2.Exchange == nil {
			t.Fatalf("Manager.SignIn(override UseIDToken=false) = %+v, want exchanged grant", g2)
		}
		if got := getExForm2().Get("subject_token_type"); got != tokenTypeAccessToken {
			t.Fatalf("exchange subject_token_type = %q, want %q", got, tokenTypeAccessToken)
		}
	})
}

func TestTokenExchangeGrantIDAndPruningByExchangeScopes(t *testing.T) {
	t.Parallel()
	ep := Endpoints{Issuer: "https://idp.example.com", Authorization: "https://idp.example.com/auth", Token: "https://idp.example.com/token"}
	base := Grant{
		Issuer:      ep.Issuer,
		ClientID:    "cli",
		Resource:    "https://agent.example.com",
		Scopes:      []string{"openid"},
		AccessToken: "tok",
		Endpoints:   ep,
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	gCal := *base.clone()
	gCal.AccessToken = "tok-cal"
	gCal.Exchange = &GrantExchange{Issuer: "https://sts.example.com", Scopes: []string{"calendar:read"}}

	gMail := *base.clone()
	gMail.AccessToken = "tok-mail"
	gMail.Exchange = &GrantExchange{Issuer: "https://sts.example.com", Scopes: []string{"mail:read"}}

	if gCal.ID() == gMail.ID() {
		t.Fatalf("disjoint exchange scopes produced identical Grant.ID() = %q", gCal.ID())
	}

	m := &Manager{
		Clients: []Registration{{Authority: ep.Issuer, ClientID: "cli"}},
		Store:   NewMemoryStore(),
	}
	if err := m.save(t.Context(), &gCal); err != nil {
		t.Fatalf("Manager.save(gCal) error = %v", err)
	}
	if err := m.save(t.Context(), &gMail); err != nil {
		t.Fatalf("Manager.save(gMail) error = %v", err)
	}
	grants, err := m.grants().List(t.Context())
	if err != nil {
		t.Fatalf("Store.List() error = %v", err)
	}
	if len(grants) != 2 {
		t.Fatalf("Store.List() len = %d, want 2 (disjoint exchange grants must coexist)", len(grants))
	}

	gNarrowExWiderIdP := *base.clone()
	gNarrowExWiderIdP.Scopes = []string{"email", "openid"}
	gNarrowExWiderIdP.AccessToken = "tok-narrow-ex"
	gNarrowExWiderIdP.Exchange = &GrantExchange{Issuer: "https://sts.example.com", Scopes: []string{"read"}}

	gWideEx := *base.clone()
	gWideEx.AccessToken = "tok-wide-ex"
	gWideEx.Exchange = &GrantExchange{Issuer: "https://sts.example.com", Scopes: []string{"admin", "read"}}

	m2 := &Manager{
		Clients: []Registration{{Authority: ep.Issuer, ClientID: "cli"}},
		Store:   NewMemoryStore(),
	}
	if err := m2.save(t.Context(), &gWideEx); err != nil {
		t.Fatalf("Manager.save(gWideEx) error = %v", err)
	}
	if err := m2.save(t.Context(), &gNarrowExWiderIdP); err != nil {
		t.Fatalf("Manager.save(gNarrowExWiderIdP) error = %v", err)
	}
	if _, err := m2.grants().Get(t.Context(), gWideEx.ID()); err != nil {
		t.Fatalf("Store.Get(gWideEx) error = %v, want wider exchange grant preserved", err)
	}

	gSuperset := *base.clone()
	gSuperset.Scopes = []string{"email", "openid"}
	gSuperset.AccessToken = "tok-superset"
	gSuperset.Exchange = &GrantExchange{Issuer: "https://sts.example.com", Scopes: []string{"admin", "read"}}
	if err := m2.save(t.Context(), &gSuperset); err != nil {
		t.Fatalf("Manager.save(gSuperset) error = %v", err)
	}
	remaining, err := m2.grants().List(t.Context())
	if err != nil {
		t.Fatalf("Store.List() error = %v", err)
	}
	if len(remaining) != 1 || remaining[0].ID() != gSuperset.ID() {
		t.Fatalf("Store.List() after superset save = %+v, want only gSuperset", remaining)
	}
}

func TestRejectedGrantErrorUpdatesResourceForSubpathMetadata(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})

	var agentSrv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/sub", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL + "/sub",
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding subpath PRM: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding AS metadata: %v", err)
		}
	})
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token": "subpath-token",
			"token_type":   "Bearer",
			"expires_in":   3600,
		}); err != nil {
			t.Errorf("encoding exchange response: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	parentGrant := &Grant{
		Issuer:      idp.URL,
		ClientID:    "shared-cli",
		Resource:    agentSrv.URL,
		Scopes:      []string{"openid"},
		AccessToken: "parent-tok",
		Endpoints:   testEndpoints(idp),
		ExpiresAt:   time.Now().Add(time.Hour),
		Exchange:    &GrantExchange{Issuer: agentSrv.URL, Scopes: []string{"root:read"}},
	}
	subURL := agentSrv.URL + "/sub/agent"
	prmURL := agentSrv.URL + "/.well-known/oauth-protected-resource/sub"
	stepUp := rejectedGrantError(
		parentGrant,
		subURL,
		parseChallenges([]string{`Bearer error="insufficient_scope", scope="sub:write", resource_metadata="` + prmURL + `"`}),
		a2a.ErrUnauthorized,
	)
	if stepUp.Requirement.Resource != subURL {
		t.Fatalf("rejectedGrantError Requirement.Resource = %q, want %q", stepUp.Requirement.Resource, subURL)
	}
	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			UseIDToken:    true,
			TokenExchange: &TokenExchangeConfig{},
		}},
		Store: NewMemoryStore(),
	}
	g, err := m.SignIn(t.Context(), stepUp.Requirement, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn(subpath step-up) error = %v, want nil", err)
	}
	if g.AccessToken != "subpath-token" {
		t.Fatalf("Manager.SignIn() AccessToken = %q, want subpath-token", g.AccessToken)
	}
}

func TestRejectedGrantErrorPreservesResourceWhenMetadataUnchanged(t *testing.T) {
	t.Parallel()
	const (
		rootURL = "https://agent.example.com"
		subURL  = "https://agent.example.com/a2a/v1/rpc"
		rootPRM = "https://agent.example.com/.well-known/oauth-protected-resource"
		subPRM  = "https://agent.example.com/.well-known/oauth-protected-resource/a2a/v1"
	)
	ep := Endpoints{
		Issuer:        "https://idp.example.com",
		Authorization: "https://idp.example.com/auth",
		Token:         "https://idp.example.com/token",
	}
	baseGrant := func() *Grant {
		return &Grant{
			Issuer:      ep.Issuer,
			ClientID:    "cli",
			Resource:    rootURL,
			Scopes:      []string{"openid"},
			AccessToken: "tok",
			Endpoints:   ep,
		}
	}

	tests := []struct {
		name         string
		grant        func() *Grant
		metaURL      string
		wantResource string
	}{
		{
			name:         "non-exchange grant preserves root resource",
			grant:        baseGrant,
			metaURL:      rootPRM,
			wantResource: rootURL,
		},
		{
			name: "exchanged grant with matching resource_metadata preserves root resource",
			grant: func() *Grant {
				g := baseGrant()
				g.Exchange = &GrantExchange{
					Issuer:              "https://sts.example.com",
					Resource:            rootURL,
					ResourceMetadataURL: rootPRM,
					Scopes:              []string{"tasks:read"},
				}
				return g
			},
			metaURL:      rootPRM,
			wantResource: rootURL,
		},
		{
			name: "exchanged grant without stored metadata URL preserves root resource for root well-known",
			grant: func() *Grant {
				g := baseGrant()
				g.Exchange = &GrantExchange{
					Issuer:   "https://sts.example.com",
					Resource: rootURL,
					Scopes:   []string{"tasks:read"},
				}
				return g
			},
			metaURL:      rootPRM,
			wantResource: rootURL,
		},
		{
			name: "exchanged grant with new subpath resource_metadata updates resource to target",
			grant: func() *Grant {
				g := baseGrant()
				g.Exchange = &GrantExchange{
					Issuer:              "https://sts.example.com",
					Resource:            rootURL,
					ResourceMetadataURL: rootPRM,
					Scopes:              []string{"tasks:read"},
				}
				return g
			},
			metaURL:      subPRM,
			wantResource: subURL,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chs := parseChallenges([]string{`Bearer error="insufficient_scope", scope="tasks:write", resource_metadata="` + tc.metaURL + `"`})
			got := rejectedGrantError(tc.grant(), subURL, chs, a2a.ErrUnauthorized)
			if got.Requirement.Resource != tc.wantResource {
				t.Fatalf("rejectedGrantError().Requirement.Resource = %q, want %q", got.Requirement.Resource, tc.wantResource)
			}
			if got.Requirement.ResourceMetadataURL != tc.metaURL {
				t.Fatalf("rejectedGrantError().Requirement.ResourceMetadataURL = %q, want %q", got.Requirement.ResourceMetadataURL, tc.metaURL)
			}
		})
	}
}

func TestPluginCardFallbackReusesPRMWithoutRefetch(t *testing.T) {
	t.Parallel()
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{OIDCOnly: true, IDTokens: true})

	var (
		prmHits  atomic.Int32
		asHits   atomic.Int32
		agentSrv *httptest.Server
	)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		prmHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"resource":              agentSrv.URL,
			"authorization_servers": []string{agentSrv.URL},
		}); err != nil {
			t.Errorf("encoding PRM: %v", err)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		asHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issuer":                agentSrv.URL,
			"token_endpoint":        agentSrv.URL + "/oauth/token",
			"grant_types_supported": []string{grantTypeTokenExchange},
		}); err != nil {
			t.Errorf("encoding AS metadata: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	card := &a2a.AgentCard{
		Name: "optional-oidc",
		SecuritySchemes: a2a.NamedSecuritySchemes{
			"pairing": a2a.HTTPAuthSecurityScheme{Scheme: "Bearer"},
			"oidc":    a2a.OpenIDConnectSecurityScheme{OpenIDConnectURL: idp.URL + wellKnownOpenIDConfig},
		},
		SecurityRequirements: a2a.SecurityRequirementsOptions{{"pairing": nil}, {"oidc": nil}},
	}
	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			UseIDToken:    true,
			TokenExchange: &TokenExchangeConfig{},
		}},
		Store: NewMemoryStore(),
	}
	req := a2aclient.Request{
		BaseURL:         agentSrv.URL,
		ProtocolBinding: a2a.TransportProtocolJSONRPC,
		Card:            card,
		ServiceParams:   a2aclient.ServiceParams{},
	}
	challenge := `Bearer realm="a2a", resource_metadata="` + agentSrv.URL + wellKnownResourceMetadata + `", scope="tasks:read"`
	_, err := runPlugin(t.Context(), m, req, unauthenticated(challenge))
	sr, ok := errors.AsType[*SignInRequiredError](err)
	if !ok {
		t.Fatalf("Plugin.WrapCall() error = %v, want *SignInRequiredError", err)
	}
	if diff := cmp.Diff([]string{"tasks:read"}, sr.Requirement.ExchangeScopes); diff != "" {
		t.Fatalf("Requirement.ExchangeScopes wrong result (-want +got) diff = %s", diff)
	}
	if prmHits.Load() != 1 || asHits.Load() != 1 {
		t.Fatalf("metadata fetch counts = (prm=%d, as=%d), want (1, 1)", prmHits.Load(), asHits.Load())
	}
}
