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
	"fmt"
	"net/url"
	"strings"
)

// ClientSource tells where the client used with an authorization server came
// from.
type ClientSource string

// Client sources recorded in [Grant.ClientSource].
const (
	// ClientSourceConfig is a configured [Registration].
	ClientSourceConfig ClientSource = "config"
	// ClientSourceCIMD is the default client: a Client ID Metadata Document URL
	// used with a server that supports them and has no registration.
	ClientSourceCIMD ClientSource = "cimd-default"
)

// ClientAuthMethod selects how [Registration.ClientSecret] is sent to the
// authorization server's token, device authorization and revocation endpoints
// (RFC 6749 §2.3.1).
type ClientAuthMethod string

const (
	// ClientAuthBasic sends client_id and client_secret in an HTTP Basic
	// Authorization header (URL-encoded per RFC 6749 §2.3.1) and omits them
	// from the form body. It is the default when ClientSecret is set and
	// ClientAuthMethod is empty.
	ClientAuthBasic ClientAuthMethod = "client_secret_basic"
	// ClientAuthPost sends client_id and client_secret in the form body.
	ClientAuthPost ClientAuthMethod = "client_secret_post"
)

// TokenExchangeTarget describes the RFC 8693 token-exchange server discovered
// for a protected resource.
type TokenExchangeTarget struct {
	// Resource is the normalized RFC 8707 resource from the target's Protected
	// Resource Metadata.
	Resource string
	// Issuer is the issuer identifier of the discovered token-exchange server.
	Issuer string
	// TokenEndpoint is the token endpoint of the discovered token-exchange
	// server.
	TokenEndpoint string
	// AuthorizationEndpoint is the authorization endpoint of the discovered
	// server when it also supports interactive authorization flows; empty for
	// token-exchange-only servers.
	AuthorizationEndpoint string
}

// TokenExchangeRequest holds the customizable parameters for an RFC 8693 token
// exchange and the preceding identity provider authorization request.
// [TokenExchangeConfig.Intercept] receives the default request by value and
// returns the request to send, or (nil, nil) to decline token exchange and
// proceed with direct sign-in at the identity provider. Modify and return the
// provided request to preserve defaults and step-up scopes.
type TokenExchangeRequest struct {
	// UseIDToken exchanges the identity provider's OpenID Connect id_token
	// rather than its access_token for this target. Initialized from
	// [Registration.UseIDToken] || [TokenExchangeConfig.UseIDToken]. When true,
	// sign-in ensures the "openid" scope is requested and verifies a JWT nonce
	// on authorization-code sign-in.
	UseIDToken bool
	// SubjectTokenType sets the RFC 8693 subject_token_type parameter when
	// non-empty (for example "urn:ietf:params:oauth:token-type:jwt"). When
	// empty, it defaults to "urn:ietf:params:oauth:token-type:id_token" when
	// UseIDToken is true and "urn:ietf:params:oauth:token-type:access_token"
	// otherwise.
	SubjectTokenType string
	// Scopes are the scopes requested on the RFC 8693 token exchange request,
	// initialized from [Requirement.ExchangeScopes].
	Scopes []string
	// Nonce is the OpenID Connect authorization request nonce sent to the
	// identity provider before token exchange, allowing the exchange server to
	// bind the ID token to the target. Leaving it empty uses a random nonce.
	// Setting a non-empty nonce requires UseIDToken to be true and the
	// authorization code flow (returning [ErrBrowserRequired] otherwise).
	Nonce string
	// AuthParams are extra query parameters appended to the identity provider's
	// authorization URL, initialized as a non-nil map from
	// [TokenExchangeConfig.AuthParams] when non-nil or [Registration.AuthParams]
	// otherwise. Reserved OAuth/OIDC parameters cannot be set here.
	AuthParams map[string]string
	// OmitResource leaves the RFC 8707 resource parameter out of the RFC 8693
	// token exchange and subsequent refresh requests. Initialized from
	// [TokenExchangeConfig.OmitResource].
	OmitResource bool
	// RequestedTokenType sets the RFC 8693 requested_token_type parameter when
	// non-empty (for example "urn:ietf:params:oauth:token-type:access_token").
	RequestedTokenType string
	// Audience sets the RFC 8693 audience parameter when non-empty.
	Audience string
	// Params are extra form parameters sent on the RFC 8693 token exchange
	// request, initialized as a non-nil map. Reserved token-exchange parameters
	// cannot be set here.
	Params map[string]string
}

// TokenExchangeConfig controls RFC 8693 token exchange when a target resource's
// Protected Resource Metadata advertises a distinct authorization server
// supporting urn:ietf:params:oauth:grant-type:token-exchange.
//
// By default, only non-interactive token-exchange servers (those omitting
// authorization_endpoint in their RFC 8414 metadata) are selected so
// alternative direct identity providers are not targeted; set
// AllowInteractiveServers to also consider dual-purpose authorization servers
// (such as Keycloak or Okta) that advertise both authorization_endpoint and
// token-exchange support.
//
// To authenticate to a confidential token-exchange server (or send a client_id
// to a public one) during token exchange, refresh, and revocation, add a
// [Registration] in [Manager.Clients] whose Authority matches the exchange
// server's issuer.
type TokenExchangeConfig struct {
	// Intercept, when set, is called after discovering a token-exchange server
	// and before starting sign-in. It receives the discovered target and the
	// default request parameters by value and returns the request to send, or
	// (nil, nil) to decline token exchange and proceed with direct sign-in at
	// the identity provider. Modify and return the provided req to preserve
	// defaults and step-up scopes.
	Intercept func(ctx context.Context, target TokenExchangeTarget, req TokenExchangeRequest) (*TokenExchangeRequest, error) `json:"-"`
	// UseIDToken exchanges the identity provider's OpenID Connect id_token
	// rather than its access_token without enabling [Registration.UseIDToken]
	// for direct calls. When set, token-exchange sign-ins ensure the "openid"
	// scope is requested and verify a JWT nonce on authorization-code sign-in.
	// Intercept may override this per target via [TokenExchangeRequest.UseIDToken].
	UseIDToken bool `json:"use_id_token,omitempty"`
	// AuthParams replaces [Registration.AuthParams] on authorization requests
	// that will be followed by token exchange, for example omitting
	// provider-specific offline-access parameters when the IdP refresh token is
	// not kept. When nil, [Registration.AuthParams] is used; set a non-nil
	// empty map to send no extra parameters.
	AuthParams map[string]string `json:"auth_params,omitzero"`
	// OmitResource leaves the RFC 8707 resource parameter out of RFC 8693 token
	// exchange requests.
	OmitResource bool `json:"omit_resource,omitempty"`
	// AllowInteractiveServers allows selecting a distinct authorization server
	// that advertises both authorization_endpoint and
	// urn:ietf:params:oauth:grant-type:token-exchange, such as Keycloak or Okta.
	// When false, servers advertising authorization_endpoint are skipped so
	// alternative direct identity providers are not mistaken for token-exchange
	// servers.
	AllowInteractiveServers bool `json:"allow_interactive_servers,omitempty"`
}

// Registration is a client registration from configuration.
type Registration struct {
	// Authority is the issuer identifier of the authorization server.
	Authority string `json:"authority"`
	// ClientID is a pre-registered client ID or a Client ID Metadata Document URL.
	ClientID string `json:"client_id"`
	// ClientSecret is the client secret sent to the token, device authorization
	// and revocation endpoints, for confidential clients and native/desktop
	// clients whose server requires one alongside PKCE (such as Google). It is
	// never written to the grant store.
	ClientSecret string `json:"client_secret,omitempty"`
	// ClientAuthMethod selects how ClientSecret is sent: [ClientAuthBasic]
	// (default) or [ClientAuthPost]. Requires ClientSecret to be set.
	ClientAuthMethod ClientAuthMethod `json:"client_auth_method,omitempty"`
	// Scopes are requested when the agent names none.
	Scopes []string `json:"scopes,omitempty"`
	// OmitResource leaves the RFC 8707 resource indicator out of the requests to
	// the authorization server, for servers that reject it, such as the
	// Microsoft identity platform when the resource is not an application ID URI.
	OmitResource bool `json:"omit_resource,omitempty"`
	// UseIDToken stores and sends the OpenID Connect id_token as the Bearer
	// token instead of access_token, ensures the "openid" scope is requested,
	// requests and verifies a nonce on authorization-code sign-in, reads expiry
	// from the JWT exp claim, and updates the token from id_token on refresh.
	UseIDToken bool `json:"use_id_token,omitempty"`
	// AuthParams are extra query parameters appended to the authorization URL,
	// for provider-specific options such as access_type=offline or
	// prompt=select_account. Reserved OAuth/OIDC parameters cannot be set here.
	AuthParams map[string]string `json:"auth_params,omitempty"`
	// TokenExchange, when non-nil, enables RFC 8693 token exchange for this
	// registration when the target resource advertises a distinct token-exchange
	// authorization server.
	TokenExchange *TokenExchangeConfig `json:"token_exchange,omitempty"`
}

// reservedAuthParams are query parameters controlled by the OAuth/OIDC flow
// itself that Registration.AuthParams may not override.
var reservedAuthParams = map[string]bool{
	"response_type":         true,
	"client_id":             true,
	"redirect_uri":          true,
	"state":                 true,
	"code_challenge":        true,
	"code_challenge_method": true,
	"scope":                 true,
	"resource":              true,
	"nonce":                 true,
}

// reservedExchangeParams are form parameters controlled by the RFC 8693 token
// exchange flow that TokenExchangeRequest.Params may not override.
var reservedExchangeParams = map[string]bool{
	"grant_type":           true,
	"subject_token":        true,
	"subject_token_type":   true,
	"requested_token_type": true,
	"resource":             true,
	"audience":             true,
	"scope":                true,
	"client_id":            true,
	"client_secret":        true,
}

// clientChoice is the client used with an authorization server.
type clientChoice struct {
	Registration
	// Source is ClientSourceConfig or ClientSourceCIMD.
	Source ClientSource
}

// Validate checks that the registration names an authority, served over https (http
// only on loopback), a client ID, a valid ClientAuthMethod, and valid AuthParams.
func (r Registration) Validate() error {
	if r.Authority == "" || r.ClientID == "" {
		return fmt.Errorf("invalid client registration (authority=%q, client_id=%q): authority and client ID are required", r.Authority, r.ClientID)
	}
	if err := checkSecureURL(r.Authority); err != nil {
		return fmt.Errorf("invalid client registration authority: %w", err)
	}
	switch r.ClientAuthMethod {
	case "":
	case ClientAuthPost, ClientAuthBasic:
		if r.ClientSecret == "" {
			return fmt.Errorf("invalid client registration for %s: client_auth_method %q requires client_secret", r.Authority, r.ClientAuthMethod)
		}
	default:
		return fmt.Errorf("invalid client registration for %s: unsupported client_auth_method %q", r.Authority, r.ClientAuthMethod)
	}
	if err := validateAuthParams(r.Authority, "auth_params", r.AuthParams); err != nil {
		return err
	}
	if r.TokenExchange != nil {
		if err := validateAuthParams(r.Authority, "token_exchange.auth_params", r.TokenExchange.AuthParams); err != nil {
			return err
		}
	}
	return nil
}

func validateAuthParams(authority, field string, params map[string]string) error {
	for k := range params {
		if k == "" {
			return fmt.Errorf("invalid client registration for %s: %s contains an empty parameter name", authority, field)
		}
		if reservedAuthParams[strings.ToLower(k)] {
			return fmt.Errorf("invalid client registration for %s: %s may not override reserved parameter %q", authority, field, k)
		}
	}
	return nil
}

func validateExchangeParams(authority string, params map[string]string) error {
	for k := range params {
		if k == "" {
			return fmt.Errorf("invalid token exchange for %s: params contains an empty parameter name", authority)
		}
		if reservedExchangeParams[strings.ToLower(k)] {
			return fmt.Errorf("invalid token exchange for %s: params may not override reserved parameter %q", authority, k)
		}
	}
	return nil
}

// clientAuthFor returns the client credentials for issuer and clientID.
func clientAuthFor(regs []Registration, issuer, clientID string) clientAuth {
	for _, r := range regs {
		if sameIssuer(r.Authority, issuer) && r.ClientID == clientID {
			return clientAuth{clientID: clientID, clientSecret: r.ClientSecret, method: r.ClientAuthMethod}
		}
	}
	return clientAuth{clientID: clientID}
}

// exchangeAuthFor returns client credentials for a token-exchange server when
// a registration matches its issuer. It returns an empty clientAuth when none
// matches, [*AmbiguousClientError] when several match, or a validation error.
func exchangeAuthFor(regs []Registration, issuer string) (clientAuth, error) {
	if issuer == "" {
		return clientAuth{}, nil
	}
	var matches []Registration
	for _, r := range regs {
		if sameIssuer(r.Authority, issuer) {
			if err := r.Validate(); err != nil {
				return clientAuth{}, err
			}
			matches = append(matches, r)
		}
	}
	switch len(matches) {
	case 0:
		return clientAuth{}, nil
	case 1:
		m := matches[0]
		return clientAuth{clientID: m.ClientID, clientSecret: m.ClientSecret, method: m.ClientAuthMethod}, nil
	default:
		ids := make([]string, len(matches))
		for i, m := range matches {
			ids[i] = m.ClientID
		}
		return clientAuth{}, &AmbiguousClientError{Issuer: issuer, ClientIDs: ids}
	}
}

// selectClient picks the registration for an authorization server, falling back
// to defaultClientID, a Client ID Metadata Document URL, when the server supports
// Client ID Metadata Documents. An empty defaultClientID disables the fallback.
// It returns [*AmbiguousClientError] when several registrations match, and
// [*NoClientError] when none can be used.
func selectClient(regs []Registration, defaultClientID string, e Endpoints) (clientChoice, error) {
	if err := checkCIMDClientID(defaultClientID); err != nil {
		return clientChoice{}, err
	}
	var matches []Registration
	for _, r := range regs {
		if err := r.Validate(); err != nil {
			return clientChoice{}, err
		}
		if sameIssuer(r.Authority, e.Issuer) {
			matches = append(matches, r)
		}
	}
	switch {
	case len(matches) == 1:
		return clientChoice{Registration: matches[0], Source: ClientSourceConfig}, nil
	case len(matches) > 1:
		ids := make([]string, len(matches))
		for i, m := range matches {
			ids[i] = m.ClientID
		}
		return clientChoice{}, &AmbiguousClientError{Issuer: e.Issuer, ClientIDs: ids}
	case e.CIMDSupported && defaultClientID != "":
		return clientChoice{Registration: Registration{Authority: e.Issuer, ClientID: defaultClientID}, Source: ClientSourceCIMD}, nil
	default:
		return clientChoice{}, &NoClientError{Issuers: []string{e.Issuer}}
	}
}

// checkCIMDClientID checks that a default client ID, when set, is a Client ID
// Metadata Document URL: https with a host.
func checkCIMDClientID(clientID string) error {
	if clientID == "" {
		return nil
	}
	u, err := url.Parse(clientID)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("invalid default client ID %q: want the https URL of a Client ID Metadata Document", clientID)
	}
	return nil
}
