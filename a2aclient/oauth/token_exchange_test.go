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
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient/oauth/oauthtest"
	"github.com/google/go-cmp/cmp"
)

func TestURLBinding(t *testing.T) {
	t.Parallel()
	const base = "https://coder.example.com"
	sum := sha256.Sum256([]byte(base))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	for _, raw := range []string{base, base + "/", "https://Coder.Example.com:443/"} {
		if got := urlBinding(raw); got != want {
			t.Fatalf("urlBinding(%q) = %q, want %q", raw, got, want)
		}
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
			name: "URL-bound nonce with UseIDToken",
			reg: Registration{
				Authority:     "https://idp.example.com",
				ClientID:      "cli",
				UseIDToken:    true,
				TokenExchange: &TokenExchangeConfig{BindNonceToResource: true, AuthParams: map[string]string{"prompt": "select_account"}},
			},
		},
		{
			name: "URL-bound nonce without UseIDToken rejected",
			reg: Registration{
				Authority:     "https://idp.example.com",
				ClientID:      "cli",
				TokenExchange: &TokenExchangeConfig{BindNonceToResource: true},
			},
			wantErr: "requires use_id_token",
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
				BindNonceToResource: true,
				AuthParams:          map[string]string{"prompt": "select_account"},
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
	if diff := cmp.Diff(&ExchangeEndpoints{Issuer: agentSrv.URL}, g.Exchange); diff != "" {
		t.Fatalf("grant.Exchange wrong result (-want +got) diff = %s", diff)
	}

	authQ := idp.LastAuthorizeQuery()
	if got, want := authQ.Get("nonce"), urlBinding(agentSrv.URL); got != want {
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
	nonce, _, err := parseIDTokenClaims(exForm.Get("subject_token"))
	if err != nil || nonce != urlBinding(agentSrv.URL) {
		t.Fatalf("exchange subject_token nonce = (%q, %v), want %q", nonce, err, urlBinding(agentSrv.URL))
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
			TokenExchange: &TokenExchangeConfig{BindNonceToResource: true},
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
	wantExchange := &ExchangeEndpoints{
		Issuer:     agentSrv.URL,
		Token:      agentSrv.URL + "/oauth/token",
		Revocation: agentSrv.URL + "/oauth/revoke",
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

	// insufficient_scope step-up puts agent scopes on ExchangeScopes rather than IdP Scopes.
	stepUpErr := rejectedGrantError(g, parseChallenges([]string{`Bearer error="insufficient_scope", scope="tasks:admin"`}), a2a.ErrUnauthorized)
	if slices.Contains(stepUpErr.Requirement.Scopes, "tasks:admin") {
		t.Fatalf("stepUpErr.Requirement.Scopes = %v, must not include agent scope tasks:admin", stepUpErr.Requirement.Scopes)
	}
	if diff := cmp.Diff([]string{"tasks:admin"}, stepUpErr.Requirement.ExchangeScopes); diff != "" {
		t.Fatalf("stepUpErr.Requirement.ExchangeScopes wrong result (-want +got) diff = %s", diff)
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
	if diff := cmp.Diff([]string{"", "tasks:admin"}, gotExScopes); diff != "" {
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
			TokenExchange: &TokenExchangeConfig{BindNonceToResource: true},
		}},
		Store: NewMemoryStore(),
	}
	req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL, PreferDevice: true}

	if _, err := m.SignIn(t.Context(), req, SignInOptions{ShowCode: func(DeviceCode) {}}); err == nil || !strings.Contains(err.Error(), "browser") {
		t.Fatalf("Manager.SignIn(device-only) error = %v, want browser-required error", err)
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
			TokenExchange: &TokenExchangeConfig{BindNonceToResource: true},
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
	} else {
		var fe *FailureError
		if !errors.As(err, &fe) {
			t.Fatalf("Manager.BeginSignIn() error = %T (%v), want *FailureError", err, err)
		}
	}

	// Canceled context must fail rather than silently downgrade.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.BeginSignIn(canceledCtx, req, testRedirectURI, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Manager.BeginSignIn(canceled) error = %v, want %v", err, context.Canceled)
	}

	// Non-default ResourceMetadataURL is followed and exchanges cleanly.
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
		nonce, _, _ := parseIDTokenClaims(r.FormValue("subject_token"))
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

	got, err := (fetcher{client: onlyIdPPRM.Client()}).tokenExchangeTarget(t.Context(), onlyIdPPRM.URL, "", idpMetaSrv.URL)
	if err != nil || got != nil {
		t.Fatalf("tokenExchangeTarget() for IdP-only PRM = (%+v, %v), want (nil, nil)", got, err)
	}

	m := &Manager{
		Clients: []Registration{{
			Authority:     idp.URL,
			ClientID:      "shared-cli",
			OmitResource:  true,
			UseIDToken:    true,
			TokenExchange: &TokenExchangeConfig{BindNonceToResource: true},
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
	if want := urlBinding(agentSrv.URL); nonce != want {
		t.Fatalf("token exchange nonce = %q, want PRM resource binding %q", nonce, want)
	}
}
