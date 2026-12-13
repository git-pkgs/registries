package oci

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/git-pkgs/registries/internal/core"
)

// get requests url with the given Accept values. A 401 with a Bearer or
// Basic challenge is answered once. The Authorization it earns is kept for
// later requests.
func (r *Registry) get(ctx context.Context, rawURL string, accept []string) ([]byte, http.Header, error) {
	headers := http.Header{"Accept": accept}
	if auth := r.authorization(); auth != "" {
		headers.Set("Authorization", auth)
	}
	body, respHeaders, err := r.client.GetBodyWithHeaders(ctx, rawURL, headers)
	if !isStatus(err, http.StatusUnauthorized) {
		return body, respHeaders, err
	}
	auth, authErr := r.authorize(ctx, respHeaders.Values("WWW-Authenticate"))
	if authErr != nil {
		return nil, respHeaders, authErr
	}
	headers.Set("Authorization", auth)
	body, respHeaders, err = r.client.GetBodyWithHeaders(ctx, rawURL, headers)
	if isStatus(err, http.StatusUnauthorized) {
		return nil, respHeaders, fmt.Errorf("%w: %s refused the credentials it asked for", ErrUnauthorized, r.host)
	}
	return body, respHeaders, err
}

func (r *Registry) authorization() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.auth
}

// authorize answers a 401 challenge: a Bearer challenge with a token from
// its realm, a Basic one with the configured credentials.
func (r *Registry) authorize(ctx context.Context, challenges []string) (string, error) {
	var basic bool
	for _, header := range challenges {
		scheme, params := parseChallenge(header)
		switch scheme {
		case "bearer":
			token, err := r.fetchToken(ctx, params)
			if err != nil {
				return "", err
			}
			return r.keep("Bearer " + token), nil
		case "basic":
			basic = true
		}
	}
	if basic && r.creds != nil {
		raw := r.creds.Username + ":" + r.creds.Password
		return r.keep("Basic " + base64.StdEncoding.EncodeToString([]byte(raw))), nil
	}
	if basic {
		return "", fmt.Errorf("%w: %s asks for credentials and none are configured", ErrUnauthorized, r.host)
	}
	return "", fmt.Errorf("%w: %s sent no Bearer or Basic challenge", ErrUnauthorized, r.host)
}

func (r *Registry) keep(auth string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.auth = auth
	return auth
}

// fetchToken asks a Bearer challenge's realm for a pull token for the
// repository. Credentials go with it only over HTTPS, or to the registry's
// own host.
func (r *Registry) fetchToken(ctx context.Context, params map[string]string) (string, error) {
	realm, err := url.Parse(params["realm"])
	if err != nil || (realm.Scheme != "https" && realm.Scheme != "http") || realm.Host == "" {
		return "", fmt.Errorf("%w: %s sent Bearer realm %q", ErrUnauthorized, r.host, params["realm"])
	}
	q := realm.Query()
	if service := params["service"]; service != "" {
		q.Set("service", service)
	}
	q.Set("scope", "repository:"+r.repository+":pull")
	realm.RawQuery = q.Encode()

	headers := http.Header{"Accept": {"application/json"}}
	if r.creds != nil && (realm.Scheme == "https" || strings.EqualFold(realm.Host, r.host)) {
		raw := r.creds.Username + ":" + r.creds.Password
		headers.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(raw)))
	}
	var resp struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"` //nolint:tagliatelle // the token API's field name
	}
	if _, err := r.client.GetJSONWithHeaders(ctx, realm.String(), headers, &resp); err != nil {
		var httpErr *core.HTTPError
		if errors.As(err, &httpErr) {
			return "", fmt.Errorf("%w: token service %s answered %d", ErrUnauthorized, realm.Host, httpErr.StatusCode)
		}
		return "", fmt.Errorf("%w: token service %s: %w", ErrUnauthorized, realm.Host, err)
	}
	token := resp.Token
	if token == "" {
		token = resp.AccessToken
	}
	if token == "" {
		return "", fmt.Errorf("%w: token service %s returned no token", ErrUnauthorized, realm.Host)
	}
	return token, nil
}

// parseChallenge reads one WWW-Authenticate challenge: a scheme, then
// comma-separated name=value parameters whose values may be quoted.
func parseChallenge(header string) (string, map[string]string) {
	header = strings.TrimSpace(header)
	scheme, rest, _ := strings.Cut(header, " ")
	params := map[string]string{}
	for rest = strings.TrimSpace(rest); rest != ""; {
		name, after, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		name = strings.ToLower(strings.TrimSpace(name))
		after = strings.TrimSpace(after)
		var value string
		if strings.HasPrefix(after, `"`) {
			var b strings.Builder
			i := 1
			for ; i < len(after) && after[i] != '"'; i++ {
				if after[i] == '\\' && i+1 < len(after) {
					i++
				}
				b.WriteByte(after[i])
			}
			value, rest = b.String(), after[min(i+1, len(after)):]
		} else {
			value, rest, _ = strings.Cut(after, ",")
			value = strings.TrimSpace(value)
			rest = "," + rest
		}
		params[name] = value
		rest = strings.TrimSpace(rest)
		rest = strings.TrimSpace(strings.TrimPrefix(rest, ","))
	}
	return strings.ToLower(scheme), params
}

// nextLink returns the next page from a Link header, resolved against the
// current page. A next page on another host is an error, so a registry
// cannot point the client elsewhere.
func (r *Registry) nextLink(current string, links []string) (string, error) {
	for _, header := range links {
		for _, link := range strings.Split(header, ",") {
			target, params, ok := strings.Cut(link, ";")
			if !ok || !hasRelNext(params) {
				continue
			}
			target = strings.TrimSpace(target)
			target = strings.TrimSuffix(strings.TrimPrefix(target, "<"), ">")
			base, err := url.Parse(current)
			if err != nil {
				return "", err
			}
			next, err := base.Parse(target)
			if err != nil || next.Scheme != base.Scheme || !strings.EqualFold(next.Host, base.Host) {
				return "", fmt.Errorf("%w: tags/list next page %q leaves %s", ErrMalformed, target, base.Host)
			}
			return next.String(), nil
		}
	}
	return "", nil
}

func hasRelNext(params string) bool {
	for _, param := range strings.Split(params, ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(param), "=")
		if ok && strings.EqualFold(strings.TrimSpace(name), "rel") {
			for _, rel := range strings.Fields(strings.Trim(strings.TrimSpace(value), `"`)) {
				if strings.EqualFold(rel, "next") {
					return true
				}
			}
		}
	}
	return false
}

func isStatus(err error, status int) bool {
	var httpErr *core.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == status
}
