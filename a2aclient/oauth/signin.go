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
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/log"
)

// defaultRedirectPath is the path of the loopback redirect URI when
// SignInOptions.RedirectPath is empty.
const defaultRedirectPath = "/callback"

// SignInOptions control how [Manager.SignIn] asks the user to authorize. Set
// ShowURL, ShowCode or both: they choose the flows SignIn may use.
type SignInOptions struct {
	// Scopes replace the scopes of the requirement and of the client
	// registration.
	Scopes []string
	// ShowURL enables the authorization code flow with PKCE (RFC 7636) and a
	// loopback redirect (RFC 8252). It is called with the authorization URL the
	// user has to open in a browser on this machine, for example by printing it
	// or opening a browser.
	ShowURL func(authURL string)
	// ShowCode enables the device authorization grant (RFC 8628), for machines
	// without a browser. It is called with the code the user enters on another
	// device and where to enter it.
	ShowCode func(DeviceCode)
	// RedirectPath is the path of the loopback redirect URI, which is
	// http://127.0.0.1:<port><RedirectPath> on a port of the system's choosing.
	// Defaults to /callback. A client identified by a Client ID Metadata Document
	// must use a path the document lists.
	RedirectPath string
}

// DeviceCode is what the user needs to approve a device authorization grant.
type DeviceCode struct {
	// UserCode is the code the user enters at VerificationURI.
	UserCode string
	// VerificationURI is where the user enters UserCode.
	VerificationURI string
	// VerificationURIComplete, if the server gave one, includes the user code,
	// so the user only has to open it.
	VerificationURIComplete string
	// ExpiresAt is when the code expires; zero when the server named no
	// lifetime.
	ExpiresAt time.Time
}

// SignIn obtains a grant for req interactively and stores it. It uses the device
// authorization grant when only ShowCode is set, or when both are set and the
// card prefers the device flow or the server has no authorization endpoint; it
// uses the authorization code flow otherwise. When [TokenExchangeConfig.Intercept]
// sets a non-empty nonce for a discovered token-exchange target, the
// authorization code flow is required: SignIn falls back to ShowURL when both
// ShowURL and an authorization endpoint are available, and returns
// [ErrBrowserRequired] otherwise. With the authorization code flow it listens
// on a loopback address for the redirect until ctx is done. It returns
// [ErrNoAuthorizationEndpoint], [ErrNoDeviceAuthorizationEndpoint], or
// [ErrBrowserRequired] when the server or configuration does not allow the flow
// opts permit, an [*Error] when the authorization server reports one, such as
// access_denied, and the errors of [Manager] otherwise.
func (m *Manager) SignIn(ctx context.Context, req *Requirement, opts SignInOptions) (*Grant, error) {
	switch {
	case req == nil:
		return nil, errors.New("SignIn needs a Requirement")
	case opts.ShowURL == nil && opts.ShowCode == nil:
		return nil, errors.New("SignInOptions sets neither ShowURL nor ShowCode")
	case opts.ShowCode != nil && (opts.ShowURL == nil || req.PreferDevice || req.Endpoints.Authorization == ""):
		key, choice, err := m.key(req, opts.Scopes)
		if err != nil {
			return nil, err
		}
		target, skipped, err := m.resolveTokenExchange(ctx, req, choice)
		if err != nil {
			return nil, err
		}
		if skipped {
			key, choice, err = m.keyAfterSkippedExchange(req, opts.Scopes, key, choice)
			if err != nil {
				return nil, err
			}
		}
		key = ensureOpenIDScope(key, target)
		if target != nil && target.Nonce != "" {
			if opts.ShowURL != nil && req.Endpoints.Authorization != "" {
				return m.signInWithBrowserFunc(ctx, opts, func(redirectURI string) (*PendingSignIn, error) {
					return m.beginSignInWithTarget(ctx, req, redirectURI, key, choice, target)
				})
			}
			return nil, fmt.Errorf("%w: device authorization grant cannot be used with a resource-bound OpenID Connect token exchange nonce", ErrBrowserRequired)
		}
		return m.signInWithDevice(ctx, req, opts, key, choice, target)
	default:
		return m.signInWithBrowserFunc(ctx, opts, func(redirectURI string) (*PendingSignIn, error) {
			return m.BeginSignIn(ctx, req, redirectURI, opts.Scopes)
		})
	}
}

type redirectResult struct {
	code string
	err  error
}

// signInWithBrowserFunc runs the authorization code flow with a loopback redirect.
func (m *Manager) signInWithBrowserFunc(ctx context.Context, opts SignInOptions, begin func(redirectURI string) (*PendingSignIn, error)) (*Grant, error) {
	path := opts.RedirectPath
	if path == "" {
		path = defaultRedirectPath
	}
	if err := checkRedirectPath(path); err != nil {
		return nil, err
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("starting the loopback listener: %w", err)
	}
	p, err := begin(fmt.Sprintf("http://%s%s", lis.Addr(), path))
	if err != nil {
		_ = lis.Close()
		return nil, err
	}

	results := make(chan redirectResult, 1)
	var once sync.Once
	deliver := func(r redirectResult) { once.Do(func() { results <- r }) }
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		code, err := p.ar.parseRedirect(r.URL.Query())
		var oe *Error
		switch {
		case errors.As(err, &oe):
			deliver(redirectResult{err: err})
			http.Error(w, "Authorization was not granted. You can close this tab.", http.StatusForbidden)
		case err != nil:
			// Not the redirect for this request; keep waiting for it.
			http.Error(w, fmt.Sprintf("Authorization failed: %v. You can close this tab.", err), http.StatusBadRequest)
		default:
			deliver(redirectResult{code: code})
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, "Authorized. You can close this tab.\n")
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(lis) }()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	opts.ShowURL(p.URL)
	var res redirectResult
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for authorization: %w", ctx.Err())
	case res = <-results:
	}
	if res.err != nil {
		return nil, res.err
	}
	return m.exchange(ctx, p.ar, res.code)
}

// signInWithDevice runs the device authorization grant.
func (m *Manager) signInWithDevice(ctx context.Context, req *Requirement, opts SignInOptions, key grantKey, choice clientChoice, target *tokenExchangeTarget) (*Grant, error) {
	log.Debug(ctx, "starting the device authorization grant", "resource", req.Resource, "issuer", req.Endpoints.Issuer, "client_id", key.ClientID)
	var exchangeIssuer string
	if target != nil {
		exchangeIssuer = target.Issuer
	}
	tc, err := m.tokensForExchange(key.Issuer, key.ClientID, exchangeIssuer)
	if err != nil {
		return nil, err
	}
	omitResource := choice.OmitResource || target != nil
	da, err := tc.StartDeviceAuthorization(ctx, req.Endpoints, key, omitResource)
	if err != nil {
		return nil, err
	}
	da.UseIDToken = choice.UseIDToken
	if target != nil {
		da.UseIDToken = target.UseIDToken
	}
	da.ExchangeTarget = target
	opts.ShowCode(DeviceCode{
		UserCode:                da.UserCode,
		VerificationURI:         da.VerificationURI,
		VerificationURIComplete: da.VerificationURIComplete,
		ExpiresAt:               da.ExpiresAt,
	})
	g, err := tc.PollDeviceAuthorization(ctx, da)
	if err != nil {
		return nil, err
	}
	if err := m.save(ctx, g); err != nil {
		return nil, err
	}
	return g, nil
}

// PendingSignIn is an authorization code request started by
// [Manager.BeginSignIn], for applications that receive the redirect
// themselves. Keep it, in the process that started it, until the redirect comes
// back, and pass it to [Manager.CompleteSignIn].
type PendingSignIn struct {
	// URL is the authorization URL to send the user to.
	URL string
	// State is the state parameter the redirect carries back, to find the
	// pending sign-in it answers.
	State string

	ar *authorizationRequest
}

// BeginSignIn starts the authorization code flow with PKCE for req, with the
// redirect URI the application receives the user at, and returns the pending
// sign-in to complete with [Manager.CompleteSignIn]. Scopes replace those of the
// requirement and the client registration. Native applications should use a
// loopback redirect URI with a port of their choosing (RFC 8252); [Manager.SignIn]
// does that for them. It returns [ErrNoAuthorizationEndpoint] when the server
// only offers the device authorization grant.
func (m *Manager) BeginSignIn(ctx context.Context, req *Requirement, redirectURI string, scopes []string) (*PendingSignIn, error) {
	if req == nil {
		return nil, errors.New("BeginSignIn needs a Requirement")
	}
	key, choice, err := m.key(req, scopes)
	if err != nil {
		return nil, err
	}
	target, skipped, err := m.resolveTokenExchange(ctx, req, choice)
	if err != nil {
		return nil, err
	}
	if skipped {
		key, choice, err = m.keyAfterSkippedExchange(req, scopes, key, choice)
		if err != nil {
			return nil, err
		}
	}
	key = ensureOpenIDScope(key, target)
	return m.beginSignInWithTarget(ctx, req, redirectURI, key, choice, target)
}

func (m *Manager) keyAfterSkippedExchange(req *Requirement, override []string, key grantKey, choice clientChoice) (grantKey, clientChoice, error) {
	if len(override) > 0 || len(req.ExchangeScopes) == 0 {
		return key, choice, nil
	}
	directReq := req.clone()
	directReq.Scopes = normalizeScopes(slices.Concat(directReq.Scopes, directReq.ExchangeScopes))
	directReq.ExchangeScopes = nil
	return m.key(directReq, nil)
}

func ensureOpenIDScope(key grantKey, target *tokenExchangeTarget) grantKey {
	if target == nil || !target.UseIDToken || slices.Contains(key.Scopes, "openid") {
		return key
	}
	scopes := append(slices.Clone(key.Scopes), "openid")
	return newGrantKey(key.Issuer, key.ClientID, key.Resource, scopes)
}

func (m *Manager) beginSignInWithTarget(ctx context.Context, req *Requirement, redirectURI string, key grantKey, choice clientChoice, target *tokenExchangeTarget) (*PendingSignIn, error) {
	log.Debug(ctx, "starting the authorization code flow", "resource", req.Resource, "issuer", req.Endpoints.Issuer, "client_id", key.ClientID)
	useIDToken := choice.UseIDToken
	if target != nil {
		useIDToken = target.UseIDToken
	}
	reqOpts := authRequestOptions{
		OmitResource: choice.OmitResource || target != nil,
		UseIDToken:   useIDToken,
		AuthParams:   choice.AuthParams,
	}
	if target != nil {
		reqOpts.ExchangeTarget = target
		reqOpts.Nonce = target.Nonce
		if target.AuthParams != nil {
			reqOpts.AuthParams = target.AuthParams
		}
	}
	ar, err := newAuthorizationRequestWithOptions(req.Endpoints, key, redirectURI, reqOpts)
	if err != nil {
		return nil, err
	}
	return &PendingSignIn{URL: ar.URL, State: ar.State, ar: ar}, nil
}

func (m *Manager) resolveTokenExchange(ctx context.Context, req *Requirement, choice clientChoice) (*tokenExchangeTarget, bool, error) {
	if choice.TokenExchange == nil || req.Resource == "" {
		return nil, false, nil
	}
	target, err := m.fetcher().tokenExchangeTarget(ctx, req.Resource, req.ResourceMetadataURL, req.Endpoints.Issuer, choice.TokenExchange.AllowInteractiveServers)
	if err != nil {
		return nil, false, failure("discovering token exchange for %s: %w", redactURL(req.Resource), err)
	}
	if target == nil {
		return nil, false, nil
	}
	useIDToken := choice.UseIDToken || choice.TokenExchange.UseIDToken
	authParams := choice.AuthParams
	if choice.TokenExchange.AuthParams != nil {
		authParams = choice.TokenExchange.AuthParams
	}
	target.UseIDToken = useIDToken
	target.OmitResource = choice.TokenExchange.OmitResource
	target.Scopes = slices.Clone(req.ExchangeScopes)
	target.AuthParams = maps.Clone(authParams)
	if choice.TokenExchange.Intercept != nil {
		exAuthParams := maps.Clone(authParams)
		if exAuthParams == nil {
			exAuthParams = map[string]string{}
		}
		exTarget := TokenExchangeTarget{
			Resource:              target.Resource,
			Issuer:                target.Issuer,
			TokenEndpoint:         target.TokenEndpoint,
			AuthorizationEndpoint: target.AuthorizationEndpoint,
		}
		exReq := TokenExchangeRequest{
			UseIDToken:   target.UseIDToken,
			Scopes:       slices.Clone(target.Scopes),
			AuthParams:   exAuthParams,
			OmitResource: target.OmitResource,
			Params:       map[string]string{},
		}
		res, err := choice.TokenExchange.Intercept(ctx, exTarget, exReq)
		if err != nil {
			return nil, false, err
		}
		if res == nil {
			return nil, true, nil
		}
		if res.Nonce != "" && !res.UseIDToken {
			return nil, false, failure("invalid token exchange for %s: nonce requires use_id_token", choice.Authority)
		}
		if err := validateAuthParams(choice.Authority, "token_exchange.auth_params", res.AuthParams); err != nil {
			return nil, false, failure("%w", err)
		}
		if err := validateExchangeParams(choice.Authority, res.Params); err != nil {
			return nil, false, failure("%w", err)
		}
		target.UseIDToken = res.UseIDToken
		target.SubjectTokenType = res.SubjectTokenType
		target.Scopes = normalizeScopes(res.Scopes)
		target.Nonce = res.Nonce
		target.OmitResource = res.OmitResource
		target.RequestedTokenType = res.RequestedTokenType
		target.Audience = res.Audience
		target.Params = maps.Clone(res.Params)
		if res.AuthParams != nil {
			target.AuthParams = maps.Clone(res.AuthParams)
		} else {
			target.AuthParams = map[string]string{}
		}
	}
	if _, err := exchangeAuthFor(m.Clients, target.Issuer); err != nil {
		return nil, false, clientError(err)
	}
	return target, false, nil
}

// CompleteSignIn checks the query of the request that came back to the redirect
// URI of p, exchanges its authorization code for a grant and stores it. It fails
// when the state does not match, or when the response names another issuer than
// the server's or names none although the server promised to (RFC 9207). It
// returns an [*Error] when the authorization server reported one, such as
// access_denied.
func (m *Manager) CompleteSignIn(ctx context.Context, p *PendingSignIn, redirect url.Values) (*Grant, error) {
	if p == nil || p.ar == nil {
		return nil, errors.New("CompleteSignIn needs a PendingSignIn from BeginSignIn")
	}
	code, err := p.ar.parseRedirect(redirect)
	if err != nil {
		return nil, err
	}
	return m.exchange(ctx, p.ar, code)
}

// checkRedirectPath checks that path is an absolute URL path the loopback
// listener can serve: no query, fragment, wildcard or space.
func checkRedirectPath(path string) error {
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("redirect path %q does not start with a slash", path)
	}
	if strings.ContainsAny(path, "?#{} \t") || (&url.URL{Path: path}).EscapedPath() != path {
		return fmt.Errorf("redirect path %q is not a plain URL path", path)
	}
	return nil
}

// exchange exchanges an authorization code for a grant and stores it.
func (m *Manager) exchange(ctx context.Context, ar *authorizationRequest, code string) (*Grant, error) {
	var exchangeIssuer string
	if ar.ExchangeTarget != nil {
		exchangeIssuer = ar.ExchangeTarget.Issuer
	}
	tc, err := m.tokensForExchange(ar.Key.Issuer, ar.Key.ClientID, exchangeIssuer)
	if err != nil {
		return nil, err
	}
	g, err := tc.ExchangeCode(ctx, ar, code)
	if err != nil {
		return nil, err
	}
	if err := m.save(ctx, g); err != nil {
		return nil, err
	}
	return g, nil
}
