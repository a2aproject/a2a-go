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
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2aclient/oauth/oauthtest"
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
		}},
		Store: NewMemoryStore(),
	}

	req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL}
	g, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() error = %v, want nil", err)
	}
	if g.AccessToken != "a2p_agent-token" || !g.Exchanged || g.UseIDToken {
		t.Fatalf("Manager.SignIn() grant = (token=%q, Exchanged=%v, UseIDToken=%v), want exchanged access token", g.AccessToken, g.Exchanged, g.UseIDToken)
	}
	if g.Endpoints.Token != idp.URL+"/token" {
		t.Fatalf("grant.Endpoints.Token = %q, want IdP token endpoint %q", g.Endpoints.Token, idp.URL+"/token")
	}
	if g.ExchangeRevocationEndpoint != "" {
		t.Fatalf("grant.ExchangeRevocationEndpoint = %q, want empty", g.ExchangeRevocationEndpoint)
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
	nonce, _, err := parseIDTokenClaims(exForm.Get("subject_token"))
	if err != nil || nonce != urlBinding(agentSrv.URL) {
		t.Fatalf("exchange subject_token nonce = (%q, %v), want %q", nonce, err, urlBinding(agentSrv.URL))
	}

	if err := m.Revoke(t.Context(), *g); !errors.Is(err, ErrNoRevocationEndpoint) {
		t.Fatalf("Manager.Revoke() error = %v, want %v", err, ErrNoRevocationEndpoint)
	}
	if got := idp.Revoked(); len(got) != 0 {
		t.Fatalf("IdP revoked tokens = %v, want none", got)
	}
}

func TestTokenExchangeRefreshableGrantDoesNotLeakClientSecret(t *testing.T) {
	t.Parallel()
	const idpSecret = "idp-secret-must-not-leak"
	idp := oauthtest.NewAuthServer(t, oauthtest.ServerOptions{
		OIDCOnly:     true,
		ClientSecret: idpSecret,
		IDTokens:     true,
	})

	var (
		mu             sync.Mutex
		refreshSecret  string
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
	mux.HandleFunc("POST /oauth/revoke", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		agentSawRevoke = true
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
			if err := json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "agent-at-1",
				"refresh_token": "agent-rt-1",
				"token_type":    "Bearer",
				"expires_in":    3600,
			}); err != nil {
				t.Errorf("encoding exchange response: %v", err)
			}
		case grantTypeRefreshToken:
			mu.Lock()
			refreshCalls++
			refreshSecret = r.FormValue("client_secret")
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
			Authority:    idp.URL,
			ClientID:     "shared-cli",
			ClientSecret: idpSecret,
			OmitResource: true,
			UseIDToken:   true,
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
	if g.ExchangeTokenEndpoint != agentSrv.URL+"/oauth/token" {
		t.Fatalf("grant.ExchangeTokenEndpoint = %q, want agent token endpoint", g.ExchangeTokenEndpoint)
	}
	if g.ExchangeRevocationEndpoint != agentSrv.URL+"/oauth/revoke" {
		t.Fatalf("grant.ExchangeRevocationEndpoint = %q, want agent revocation endpoint", g.ExchangeRevocationEndpoint)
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
	gotSecret, gotCalls := refreshSecret, refreshCalls
	rejectRefresh = true
	dropExchange = true
	mu.Unlock()
	if gotCalls != 1 || gotSecret != "" {
		t.Fatalf("agent refresh (calls=%d, client_secret=%q), want (1, empty)", gotCalls, gotSecret)
	}

	reSignInReq := g.requirement()
	g2, err := m.SignIn(t.Context(), reSignInReq, SignInOptions{ShowURL: oauthtest.Browser(t)})
	if err != nil {
		t.Fatalf("Manager.SignIn() re-sign-in after agent drops token exchange error = %v", err)
	}
	if g2.Exchanged || !g2.UseIDToken {
		t.Fatalf("re-sign-in grant = (Exchanged=%v, UseIDToken=%v), want direct IdP ID token grant", g2.Exchanged, g2.UseIDToken)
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

func TestTokenExchangeDeviceFlowAndDeniedError(t *testing.T) {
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
	mux.HandleFunc("POST /oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		if err := json.NewEncoder(w).Encode(map[string]string{
			"error":             "access_denied",
			"error_description": "email not allowed",
		}); err != nil {
			t.Errorf("encoding error: %v", err)
		}
	})
	agentSrv = httptest.NewServer(mux)
	t.Cleanup(agentSrv.Close)

	m := &Manager{
		Clients: []Registration{{
			Authority:    idp.URL,
			ClientID:     "shared-cli",
			OmitResource: true,
			UseIDToken:   true,
		}},
		Store: NewMemoryStore(),
	}
	req := &Requirement{Endpoints: testEndpoints(idp), Resource: agentSrv.URL}

	if _, err := m.SignIn(t.Context(), req, SignInOptions{ShowCode: func(DeviceCode) {}}); err == nil || !strings.Contains(err.Error(), "browser") {
		t.Fatalf("Manager.SignIn(device) error = %v, want browser-required error", err)
	}
	_, err := m.SignIn(t.Context(), req, SignInOptions{ShowURL: oauthtest.Browser(t)})
	var oe *Error
	if !errors.As(err, &oe) || oe.Code != "access_denied" {
		t.Fatalf("Manager.SignIn() denied exchange error = %v, want *oauth.Error access_denied", err)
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

	if got := (fetcher{client: onlyIdPPRM.Client()}).tokenExchangeTarget(t.Context(), onlyIdPPRM.URL, idpMetaSrv.URL); got != nil {
		t.Fatalf("tokenExchangeTarget() for IdP-only PRM = %+v, want nil", got)
	}

	m := &Manager{
		Clients: []Registration{{
			Authority:    idp.URL,
			ClientID:     "shared-cli",
			OmitResource: true,
			UseIDToken:   true,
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
