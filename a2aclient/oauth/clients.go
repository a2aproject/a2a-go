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
	// Scopes are requested when the agent names none.
	Scopes []string `json:"scopes,omitempty"`
	// OmitResource leaves the RFC 8707 resource indicator out of the requests to
	// the authorization server, for servers that reject it, such as the
	// Microsoft identity platform when the resource is not an application ID URI.
	OmitResource bool `json:"omit_resource,omitempty"`
	// UseIDToken stores and sends the OpenID Connect id_token as the Bearer
	// token instead of access_token, requests and verifies a nonce on
	// authorization-code sign-in, reads expiry from the JWT exp claim, and
	// updates the token from id_token on refresh.
	UseIDToken bool `json:"use_id_token,omitempty"`
	// AuthParams are extra query parameters appended to the authorization URL,
	// for provider-specific options such as access_type=offline or
	// prompt=select_account. Reserved OAuth/OIDC parameters cannot be set here.
	AuthParams map[string]string `json:"auth_params,omitempty"`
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

// clientChoice is the client used with an authorization server.
type clientChoice struct {
	Registration
	// Source is ClientSourceConfig or ClientSourceCIMD.
	Source ClientSource
}

// Validate checks that the registration names an authority, served over https (http
// only on loopback), a client ID, and valid AuthParams.
func (r Registration) Validate() error {
	if r.Authority == "" || r.ClientID == "" {
		return fmt.Errorf("invalid client registration (authority=%q, client_id=%q): authority and client ID are required", r.Authority, r.ClientID)
	}
	if err := checkSecureURL(r.Authority); err != nil {
		return fmt.Errorf("invalid client registration authority: %w", err)
	}
	for k := range r.AuthParams {
		if k == "" {
			return fmt.Errorf("invalid client registration for %s: auth_params contains an empty parameter name", r.Authority)
		}
		if reservedAuthParams[strings.ToLower(k)] {
			return fmt.Errorf("invalid client registration for %s: auth_params may not override reserved parameter %q", r.Authority, k)
		}
	}
	return nil
}

// clientSecretFor returns the configured client secret for issuer and clientID,
// or "" when none is configured.
func clientSecretFor(regs []Registration, issuer, clientID string) string {
	for _, r := range regs {
		if sameIssuer(r.Authority, issuer) && r.ClientID == clientID {
			return r.ClientSecret
		}
	}
	return ""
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
