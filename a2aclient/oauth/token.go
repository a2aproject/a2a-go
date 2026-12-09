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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/log"
)

const (
	grantTypeAuthorizationCode = "authorization_code"
	grantTypeRefreshToken      = "refresh_token"
	grantTypeDeviceCode        = "urn:ietf:params:oauth:grant-type:device_code"
	grantTypeTokenExchange     = "urn:ietf:params:oauth:grant-type:token-exchange"
	tokenTypeIDToken           = "urn:ietf:params:oauth:token-type:id_token"
	tokenTypeAccessToken       = "urn:ietf:params:oauth:token-type:access_token"

	maxResponseBytes = 1 << 20
)

type tokenResponse struct {
	AccessToken  string  `json:"access_token"`
	IDToken      string  `json:"id_token"`
	TokenType    string  `json:"token_type"`
	ExpiresIn    flexInt `json:"expires_in"`
	RefreshToken string  `json:"refresh_token"`
	Scope        string  `json:"scope"`
}

// flexInt accepts a JSON number or a numeric string; some servers send expires_in as a string.
type flexInt int64

func (n *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid number %s", b)
	}
	*n = flexInt(v)
	return nil
}

// seconds returns n seconds as a duration, capped at [maxLifetime].
func (n flexInt) seconds() time.Duration {
	if n > flexInt(maxLifetime/time.Second) {
		return maxLifetime
	}
	return time.Duration(n) * time.Second
}

type clientAuth struct {
	clientID     string
	clientSecret string
	method       ClientAuthMethod
}

func (a clientAuth) active() bool {
	return a.clientID != "" || a.clientSecret != ""
}

func (a clientAuth) apply(form url.Values, header http.Header) {
	if a.clientSecret != "" && a.method != ClientAuthPost {
		form.Del("client_id")
		form.Del("client_secret")
		creds := url.QueryEscape(a.clientID) + ":" + url.QueryEscape(a.clientSecret)
		header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(creds)))
		return
	}
	if a.clientID != "" {
		form.Set("client_id", a.clientID)
	}
	if a.clientSecret != "" {
		form.Set("client_secret", a.clientSecret)
	}
}

// postForm posts form values to an authorization server endpoint and decodes a
// JSON response into out. OAuth error responses are returned as *Error.
// Redirects are not followed: a redirected POST would resend the form, which may
// hold a refresh token, to wherever the redirect points.
func (f fetcher) postForm(ctx context.Context, endpoint string, form url.Values, out any) error {
	if err := checkSecureURL(endpoint); err != nil {
		return err
	}
	var authHeader http.Header
	if f.auth.active() {
		cloned := make(url.Values, len(form)+2)
		for k, v := range form {
			cloned[k] = slices.Clone(v)
		}
		authHeader = make(http.Header, 1)
		f.auth.apply(cloned, authHeader)
		form = cloned
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	maps.Copy(req.Header, authHeader)
	client := *f.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			log.Error(ctx, "failed to close http response body", err)
		}
	}()
	if resp.StatusCode >= 300 && resp.StatusCode <= 399 {
		return fmt.Errorf("POST %s: HTTP %d redirect not followed", endpoint, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("reading response from %s: %w", endpoint, err)
	}
	if len(body) > maxResponseBytes {
		return fmt.Errorf("response from %s is larger than %d bytes", endpoint, maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var oe Error
		if json.Unmarshal(body, &oe) == nil && oe.Code != "" {
			return &oe
		}
		return &statusError{method: http.MethodPost, url: endpoint, status: resp.StatusCode}
	}
	if out == nil {
		return nil
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return fmt.Errorf("POST %s: empty response", endpoint)
	}
	var oe Error
	if json.Unmarshal(body, &oe) == nil && oe.Code != "" {
		return &oe
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("parsing response from %s: %w", endpoint, err)
	}
	return nil
}

// token calls the token endpoint and validates the response.
func (f fetcher) token(ctx context.Context, endpoint string, form url.Values) (*tokenResponse, error) {
	var t tokenResponse
	if err := f.postForm(ctx, endpoint, form, &t); err != nil {
		return nil, err
	}
	if t.AccessToken == "" {
		return nil, fmt.Errorf("token endpoint %s returned no access_token", endpoint)
	}
	if t.TokenType != "" && !strings.EqualFold(t.TokenType, "bearer") {
		return nil, fmt.Errorf("token endpoint %s returned unsupported token type %q", endpoint, t.TokenType)
	}
	return &t, nil
}

// errNoIDToken reports that a token response omitted id_token.
var errNoIDToken = errors.New("returned no id_token")

type audClaim []string

func (a *audClaim) UnmarshalJSON(b []byte) error {
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		*a = nil
		return nil
	}
	var single string
	if err := json.Unmarshal(b, &single); err == nil {
		*a = audClaim{single}
		return nil
	}
	var multi []string
	if err := json.Unmarshal(b, &multi); err != nil {
		return err
	}
	*a = audClaim(multi)
	return nil
}

// idToken calls the token endpoint, requires an id_token, and validates its
// JWT claims per OIDC Core 1.0 §3.1.3.7.
func (f fetcher) idToken(ctx context.Context, endpoint, issuer, clientID string, now time.Time, form url.Values) (*tokenResponse, string, time.Time, error) {
	var t tokenResponse
	if err := f.postForm(ctx, endpoint, form, &t); err != nil {
		return nil, "", time.Time{}, err
	}
	if t.IDToken == "" {
		return nil, "", time.Time{}, fmt.Errorf("token endpoint %s %w", endpoint, errNoIDToken)
	}
	nonce, expiry, err := parseIDTokenClaims(t.IDToken, issuer, clientID, now)
	if err != nil {
		return nil, "", time.Time{}, fmt.Errorf("parsing id_token from %s: %w", endpoint, err)
	}
	return &t, nonce, expiry, nil
}

func parseIDTokenClaims(raw, issuer, clientID string, now time.Time) (string, time.Time, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", time.Time{}, errors.New("not a JWT")
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", time.Time{}, fmt.Errorf("decoding JWT payload: %w", err)
	}
	var payload struct {
		Iss   string   `json:"iss"`
		Aud   audClaim `json:"aud"`
		Azp   string   `json:"azp"`
		Nonce string   `json:"nonce"`
		Exp   float64  `json:"exp"`
	}
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return "", time.Time{}, fmt.Errorf("unmarshaling JWT payload: %w", err)
	}
	if issuer != "" && !sameIssuer(payload.Iss, issuer) {
		return "", time.Time{}, fmt.Errorf("id_token issuer %q does not match %q", payload.Iss, issuer)
	}
	if clientID != "" {
		if !slices.Contains(payload.Aud, clientID) {
			return "", time.Time{}, fmt.Errorf("id_token audience %v does not contain client %q", []string(payload.Aud), clientID)
		}
		if len(payload.Aud) > 1 && payload.Azp == "" {
			return "", time.Time{}, errors.New("id_token with multiple audiences is missing azp")
		}
		if payload.Azp != "" && payload.Azp != clientID {
			return "", time.Time{}, fmt.Errorf("id_token azp %q does not match client %q", payload.Azp, clientID)
		}
	}
	if payload.Exp <= 0 || math.IsNaN(payload.Exp) || math.IsInf(payload.Exp, 0) || payload.Exp > float64(1<<53) {
		return "", time.Time{}, errors.New("id_token is missing a valid exp claim")
	}
	expiry := time.Unix(int64(payload.Exp), 0).UTC()
	if !now.Before(expiry) {
		return "", time.Time{}, errors.New("id_token is expired")
	}
	return payload.Nonce, expiry, nil
}

func tokenForm(grantType, clientID, resource string) url.Values {
	form := url.Values{"grant_type": {grantType}, "client_id": {clientID}}
	if resource != "" {
		form.Set("resource", resource)
	}
	return form
}
