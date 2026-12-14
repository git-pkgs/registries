package oci

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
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
	// Kept only once the registry has accepted it.
	r.keep(auth)
	return body, respHeaders, err
}

func (r *Registry) authorization() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.auth
}

// authorize answers a 401 challenge: a Bearer challenge with a token from
// its realm, a Basic one with the configured credentials. Bearer is
// preferred wherever it is listed. The caller keeps the result once the
// registry accepts it.
func (r *Registry) authorize(ctx context.Context, headers []string) (string, error) {
	var bearer map[string]string
	var basic bool
	for _, header := range headers {
		for _, c := range parseChallenges(header) {
			switch {
			case c.scheme == "bearer" && bearer == nil:
				bearer = c.params
			case c.scheme == "basic":
				basic = true
			}
		}
	}
	if bearer != nil {
		token, err := r.fetchToken(ctx, bearer)
		if err != nil {
			return "", err
		}
		return "Bearer " + token, nil
	}
	if basic && r.creds != nil {
		if !r.transportTrusted() {
			return "", fmt.Errorf("%w: refusing to send credentials over plain HTTP to %s", ErrUnauthorized, r.host)
		}
		raw := r.creds.Username + ":" + r.creds.Password
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(raw)), nil
	}
	if basic {
		return "", fmt.Errorf("%w: %s asks for credentials and none are configured", ErrUnauthorized, r.host)
	}
	return "", fmt.Errorf("%w: %s sent no Bearer or Basic challenge", ErrUnauthorized, r.host)
}

func (r *Registry) keep(auth string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.auth = auth
}

// fetchToken asks a Bearer challenge's realm for a pull token for the
// repository, sending the credentials where credentialsAllowed permits.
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
	if r.creds != nil && r.credentialsAllowed(realm) {
		raw := r.creds.Username + ":" + r.creds.Password
		headers.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(raw)))
	}
	var resp struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"` //nolint:tagliatelle // the token API's field name
	}
	if _, err := r.client.GetJSONWithHeaders(ctx, realm.String(), headers, &resp); err != nil {
		if isStatus(err, http.StatusUnauthorized) || isStatus(err, http.StatusForbidden) {
			return "", fmt.Errorf("%w: token service %s refused the request", ErrUnauthorized, realm.Host)
		}
		// An outage or rate limit stays an *HTTPError or *RateLimitError.
		return "", fmt.Errorf("token service %s: %w", realm.Host, err)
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

// transportTrusted reports whether the registry's own responses can be
// trusted not to be rewritten on the way: it is HTTPS or a loopback
// address. A plain HTTP challenge from anywhere else could name any realm.
func (r *Registry) transportTrusted() bool {
	return strings.HasPrefix(r.baseURL, "https://") || isLoopback(r.host)
}

// credentialsAllowed reports whether credentials may go to a token realm.
// A registry reached over plain HTTP on a remote host gets an anonymous
// token request for every realm, since its challenge may have been
// rewritten. Otherwise the realm must be HTTPS, or the loopback registry's
// own host over plain HTTP.
func (r *Registry) credentialsAllowed(realm *url.URL) bool {
	if !r.transportTrusted() {
		return false
	}
	if realm.Scheme == "https" {
		return true
	}
	return strings.HasPrefix(r.baseURL, "http://") && strings.EqualFold(realm.Host, r.host)
}

// isLoopback reports whether host, with an optional port, is localhost or a
// loopback address.
func isLoopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type challenge struct {
	scheme string
	params map[string]string
}

// parseChallenges reads the challenges of one WWW-Authenticate field. A
// field may list several, such as Basic and Bearer: a token followed by "="
// is a parameter of the current challenge. Any other token starts a new
// one. Quoted values may hold commas and escaped quotes.
func parseChallenges(field string) []challenge {
	var out []challenge
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' }
	for i := 0; i < len(field); {
		for i < len(field) && (isSpace(field[i]) || field[i] == ',') {
			i++
		}
		start := i
		for i < len(field) && !isSpace(field[i]) && field[i] != ',' && field[i] != '=' {
			i++
		}
		token := field[start:i]
		if token == "" {
			i++ // a stray "="
			continue
		}
		j := i
		for j < len(field) && isSpace(field[j]) {
			j++
		}
		if j < len(field) && field[j] == '=' && len(out) > 0 {
			i = j + 1
			for i < len(field) && isSpace(field[i]) {
				i++
			}
			var value string
			value, i = readParamValue(field, i)
			out[len(out)-1].params[strings.ToLower(token)] = value
			continue
		}
		out = append(out, challenge{scheme: strings.ToLower(token), params: map[string]string{}})
	}
	return out
}

// readParamValue reads a quoted string or a token starting at i. It
// returns the value with the index after it.
func readParamValue(field string, i int) (string, int) {
	if i < len(field) && field[i] == '"' {
		var b strings.Builder
		for i++; i < len(field) && field[i] != '"'; i++ {
			if field[i] == '\\' && i+1 < len(field) {
				i++
			}
			b.WriteByte(field[i])
		}
		return b.String(), i + 1
	}
	start := i
	for i < len(field) && field[i] != ',' {
		i++
	}
	return strings.TrimSpace(field[start:i]), i
}

// nextLink returns the next page from a Link header, resolved against the
// current page. A next page on another host is an error, so a registry
// cannot point the client elsewhere.
func (r *Registry) nextLink(current string, fields []string) (string, error) {
	for _, field := range fields {
		for _, l := range parseLinks(field) {
			if !hasRelNext(l.params) {
				continue
			}
			base, err := url.Parse(current)
			if err != nil {
				return "", err
			}
			next, err := base.Parse(l.target)
			if err != nil || next.Scheme != base.Scheme || !strings.EqualFold(next.Host, base.Host) {
				return "", fmt.Errorf("%w: tags/list next page %q leaves %s", ErrMalformed, l.target, base.Host)
			}
			return next.String(), nil
		}
	}
	return "", nil
}

type link struct {
	target string
	params map[string]string
}

// parseLinks reads a Link field: <target> entries with ;-separated
// parameters, split at commas outside the target and quoted values.
func parseLinks(field string) []link {
	var out []link
	for i := 0; i < len(field); {
		open := strings.IndexByte(field[i:], '<')
		if open < 0 {
			break
		}
		i += open + 1
		closing := strings.IndexByte(field[i:], '>')
		if closing < 0 {
			break
		}
		l := link{target: field[i : i+closing], params: map[string]string{}}
		i += closing + 1
		for i < len(field) && field[i] != ',' {
			if field[i] != ';' {
				i++
				continue
			}
			i++
			start := i
			for i < len(field) && field[i] != '=' && field[i] != ';' && field[i] != ',' {
				i++
			}
			name := strings.ToLower(strings.TrimSpace(field[start:i]))
			value := ""
			if i < len(field) && field[i] == '=' {
				i++
				for i < len(field) && field[i] == ' ' {
					i++
				}
				if i < len(field) && field[i] == '"' {
					value, i = readParamValue(field, i)
				} else {
					start := i
					for i < len(field) && field[i] != ';' && field[i] != ',' {
						i++
					}
					value = strings.TrimSpace(field[start:i])
				}
			}
			l.params[name] = value
		}
		out = append(out, l)
	}
	return out
}

func hasRelNext(params map[string]string) bool {
	for _, rel := range strings.Fields(params["rel"]) {
		if strings.EqualFold(rel, "next") {
			return true
		}
	}
	return false
}

func isStatus(err error, status int) bool {
	var httpErr *core.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == status
}
