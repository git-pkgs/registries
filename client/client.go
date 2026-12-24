// Package client provides an HTTP client with retry logic for registry APIs.
package client

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/git-pkgs/registries/safehttp"
)

const (
	defaultTimeout    = 30 * time.Second
	defaultMaxRetries = 5
	defaultBaseDelay  = 50 * time.Millisecond
	backoffBase       = 2
	jitterFactor      = 0.1

	// maxResponseSize is the default limit for buffered response bodies.
	maxResponseSize = 10 << 20
	// maxStreamSize is the default limit for streamed bodies. The largest npm
	// packuments are around 100 MB.
	maxStreamSize = 512 << 20
)

// RateLimiter controls request pacing.
type RateLimiter interface {
	Wait(ctx context.Context) error
}

// Client is an HTTP client with retry logic for registry APIs.
type Client struct {
	HTTPClient  *http.Client
	UserAgent   string
	MaxRetries  int
	BaseDelay   time.Duration
	RateLimiter RateLimiter
	// MaxResponseSize limits buffered bodies; zero means 10 MiB.
	MaxResponseSize int64
	// MaxStreamSize limits bodies read through Stream and StreamJSON; zero
	// means 512 MiB.
	MaxStreamSize int64
	// DebianKeyrings maps a Debian archive root to the OpenPGP keyring,
	// armored or binary, its Release files must be signed with. See
	// WithDebianKeyring.
	DebianKeyrings map[string][]byte
	// OCICredentials maps an OCI registry host, such as ghcr.io or
	// registry.example.com:5000, to the credentials its token service or
	// Basic challenge is answered with. See WithOCICredentials.
	OCICredentials map[string]OCICredential
}

// OCICredential is a username and password, or a username and access
// token, for an OCI registry.
type OCICredential struct {
	Username string
	Password string
}

// DefaultClient returns a client with sensible defaults.
func DefaultClient() *Client {
	return &Client{
		HTTPClient: &http.Client{
			Timeout: defaultTimeout,
		},
		UserAgent:  "registries",
		MaxRetries: defaultMaxRetries,
		BaseDelay:  defaultBaseDelay,
	}
}

// GetJSON fetches a URL and decodes the JSON response into v.
func (c *Client) GetJSON(ctx context.Context, url string, v any) error {
	_, err := c.GetJSONWithHeaders(ctx, url, nil, v)
	return err
}

// GetJSONWithHeaders sends request headers and returns response headers.
// It uses the same retry and rate-limit policy as GetJSON.
func (c *Client) GetJSONWithHeaders(ctx context.Context, url string, headers http.Header, v any) (http.Header, error) {
	body, responseHeaders, err := c.getBody(ctx, url, headers)
	if err != nil {
		return responseHeaders, err
	}
	return responseHeaders, json.Unmarshal(body, v)
}

// GetJSONWithFinalURL is GetJSON that also returns the URL the response came
// from, after redirects, for documents whose relative URLs resolve against
// it.
func (c *Client) GetJSONWithFinalURL(ctx context.Context, rawURL string, v any) (*url.URL, error) {
	var body []byte
	var final *url.URL
	_, _, err := c.open(ctx, http.MethodGet, rawURL, nil, func(resp *http.Response) error {
		defer func() { _ = resp.Body.Close() }()
		if resp.Request != nil {
			final = resp.Request.URL
		}
		var err error
		body, err = readLimited(resp.Body, rawURL, c.maxResponseSize())
		return err
	})
	if err != nil {
		return nil, err
	}
	if final == nil {
		if final, err = url.Parse(rawURL); err != nil {
			return nil, err
		}
	}
	return final, json.Unmarshal(body, v)
}

// GetBody fetches a URL and returns the response body. A body larger than
// the client's MaxResponseSize fails with ErrResponseTooLarge.
func (c *Client) GetBody(ctx context.Context, url string) ([]byte, error) {
	body, _, err := c.getBody(ctx, url, nil)
	return body, err
}

// GetBodyWithHeaders sends request headers, which replace the default
// Accept, then returns the response body and headers. It uses the same
// retry, rate-limit and size policy as GetBody. On failure it returns the
// headers of the last response received, such as a 401's
// WWW-Authenticate, with an *HTTPError carrying the status. A 429 with a
// Retry-After is a *RateLimitError instead. If the context ends or the
// rate limiter refuses a retry, that error comes with the last response's
// headers, or nil headers when no response arrived.
func (c *Client) GetBodyWithHeaders(ctx context.Context, url string, headers http.Header) ([]byte, http.Header, error) {
	return c.getBody(ctx, url, headers)
}

// HeadWithHeaders sends a HEAD request with extra request headers and
// returns the response headers, with the same retry policy as
// GetBodyWithHeaders. An error status is returned as an *HTTPError, along
// with the headers of that response. A 429 with a Retry-After is a
// *RateLimitError instead.
func (c *Client) HeadWithHeaders(ctx context.Context, url string, headers http.Header) (http.Header, error) {
	resp, responseHeaders, err := c.open(ctx, http.MethodHead, url, headers, func(resp *http.Response) error {
		return resp.Body.Close()
	})
	if err != nil {
		return responseHeaders, err
	}
	return resp.Header, nil
}

func (c *Client) getBody(ctx context.Context, url string, headers http.Header) ([]byte, http.Header, error) {
	var body []byte
	resp, responseHeaders, err := c.open(ctx, http.MethodGet, url, headers, func(resp *http.Response) error {
		defer func() { _ = resp.Body.Close() }()
		var err error
		body, err = readLimited(resp.Body, url, c.maxResponseSize())
		return err
	})
	if err != nil {
		return nil, responseHeaders, err
	}
	return body, resp.Header, nil
}

// StreamJSON fetches a URL and passes a decoder over the response body to fn,
// so large documents can be decoded without holding them in memory. Bodies
// are limited to MaxStreamSize. Retries cover getting a response; an error
// while fn reads the body is returned as is. fn must consume the complete
// JSON document; trailing data and body read errors are rejected.
func (c *Client) StreamJSON(ctx context.Context, url string, fn func(*json.Decoder) error) error {
	resp, _, err := c.open(ctx, http.MethodGet, url, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	limit := c.maxStreamSize()
	dec := json.NewDecoder(&limitedReader{r: resp.Body, remaining: limit, limit: limit, url: url})
	if err := fn(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("unexpected data after JSON document")
	}
	return nil
}

// StreamJSONText is StreamJSON with a jsontext.Decoder, which can skip a
// value without allocating for its contents. The decoder uses the v1
// options of encoding/json. fn must consume the complete JSON document;
// trailing data and body read errors are rejected.
func (c *Client) StreamJSONText(ctx context.Context, url string, fn func(*jsontext.Decoder) error) error {
	return c.StreamJSONTextWithHeaders(ctx, url, nil, fn)
}

// StreamJSONTextWithHeaders is StreamJSONText with extra request headers.
func (c *Client) StreamJSONTextWithHeaders(ctx context.Context, url string, headers http.Header, fn func(*jsontext.Decoder) error) error {
	resp, _, err := c.open(ctx, http.MethodGet, url, headers, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	limit := c.maxStreamSize()
	dec := jsontext.NewDecoder(&limitedReader{r: resp.Body, remaining: limit, limit: limit, url: url}, json.DefaultOptionsV1())
	if err := fn(dec); err != nil {
		return err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("unexpected data after JSON document")
	}
	return nil
}

// Stream fetches a URL and passes the response body to fn, for large bodies
// that are not JSON, such as compressed indexes. Bodies are limited to
// MaxStreamSize: reading past it fails with ErrResponseTooLarge. Retries
// cover getting a response; an error from fn is returned as is.
func (c *Client) Stream(ctx context.Context, url string, fn func(io.Reader) error) error {
	resp, _, err := c.open(ctx, http.MethodGet, url, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	limit := c.maxStreamSize()
	return fn(&limitedReader{r: resp.Body, remaining: limit, limit: limit, url: url})
}

func (c *Client) maxResponseSize() int64 {
	if c.MaxResponseSize > 0 {
		return c.MaxResponseSize
	}
	return maxResponseSize
}

func (c *Client) maxStreamSize() int64 {
	if c.MaxStreamSize > 0 {
		return c.MaxStreamSize
	}
	return maxStreamSize
}

func readLimited(r io.Reader, url string, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, tooLarge(url, limit)
	}
	return body, nil
}

func tooLarge(url string, limit int64) error {
	return fmt.Errorf("%w: response body for %s exceeds %d bytes", ErrResponseTooLarge, url, limit)
}

// limitedReader fails once more than limit bytes have been read, where
// io.LimitReader would end the stream early and look like a complete body.
type limitedReader struct {
	r         io.Reader
	remaining int64
	limit     int64
	url       string
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.remaining < 0 {
		return 0, tooLarge(l.url, l.limit)
	}
	if int64(len(p)) > l.remaining+1 {
		p = p[:l.remaining+1]
	}
	n, err := l.r.Read(p)
	if int64(n) > l.remaining {
		n = int(l.remaining)
		l.remaining = -1
		return n, tooLarge(l.url, l.limit)
	}
	l.remaining -= int64(n)
	return n, err
}

// open retries requests and optional body reads within one retry budget.
// read must close the body; a nil read leaves it open for the caller. On
// failure it returns the headers of the last response received, if any.
func (c *Client) open(ctx context.Context, method, url string, headers http.Header, read func(*http.Response) error) (*http.Response, http.Header, error) {
	var lastErr error
	var lastHeaders http.Header

	for attempt := 0; attempt <= max(c.MaxRetries, 0); attempt++ {
		if attempt > 0 {
			delay := c.BaseDelay * time.Duration(math.Pow(backoffBase, float64(attempt-1)))
			jitter := time.Duration(float64(delay) * (rand.Float64() * jitterFactor))
			delay += jitter

			select {
			case <-ctx.Done():
				return nil, lastHeaders, ctx.Err()
			case <-time.After(delay):
			}
		}

		if c.RateLimiter != nil {
			if err := c.RateLimiter.Wait(ctx); err != nil {
				return nil, lastHeaders, err
			}
		}

		resp, responseHeaders, err := c.doRequest(ctx, method, url, headers)
		if err == nil && read != nil {
			err = read(resp)
		}
		if err == nil {
			return resp, responseHeaders, nil
		}

		lastErr = err
		lastHeaders = responseHeaders
		if errors.Is(err, ErrUpstreamHeld) || errors.Is(err, ErrResponseTooLarge) {
			return nil, responseHeaders, err
		}
		var rateErr *RateLimitError
		if errors.As(err, &rateErr) {
			return nil, responseHeaders, err
		}

		var httpErr *HTTPError
		if ok := isHTTPError(err, &httpErr); ok {
			if httpErr.StatusCode == http.StatusNotFound {
				return nil, responseHeaders, err
			}
			if httpErr.StatusCode == http.StatusTooManyRequests || httpErr.StatusCode >= http.StatusInternalServerError {
				continue
			}
			return nil, responseHeaders, err
		}
	}

	return nil, lastHeaders, lastErr
}

func (c *Client) doRequest(ctx context.Context, method, url string, headers http.Header) (*http.Response, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, nil, err
	}

	req.Header.Set("User-Agent", c.UserAgent)
	req.Header.Set("Accept", "application/json")
	for key, values := range headers {
		req.Header.Del(key)
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode < http.StatusBadRequest {
		return resp, resp.Header, nil
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return nil, resp.Header, err
	}
	httpErr := &HTTPError{
		StatusCode: resp.StatusCode,
		URL:        url,
		Body:       string(body),
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		if delay, ok := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()); ok {
			seconds := delay / time.Second
			if delay%time.Second != 0 {
				seconds++
			}
			return nil, resp.Header, &RateLimitError{RetryAfter: int(seconds)}
		}
	}
	return nil, resp.Header, httpErr
}

func isHTTPError(err error, target **HTTPError) bool {
	if httpErr, ok := err.(*HTTPError); ok {
		*target = httpErr
		return true
	}
	return false
}

// GetText fetches a URL and returns the response body as a string.
func (c *Client) GetText(ctx context.Context, url string) (string, error) {
	body, err := c.GetBody(ctx, url)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// Head sends a HEAD request and returns the status code, with the same retry
// and rate-limit policy as GetBody. An HTTP error status is returned as the
// status code, not an error.
func (c *Client) Head(ctx context.Context, url string) (int, error) {
	resp, _, err := c.open(ctx, http.MethodHead, url, nil, func(resp *http.Response) error {
		return resp.Body.Close()
	})
	if err == nil {
		return resp.StatusCode, nil
	}
	var httpErr *HTTPError
	if isHTTPError(err, &httpErr) {
		return httpErr.StatusCode, nil
	}
	return 0, err
}

// WithRateLimiter returns a copy of the client with the given rate limiter.
func (c *Client) WithRateLimiter(rl RateLimiter) *Client {
	copy := *c
	copy.RateLimiter = rl
	return &copy
}

// WithUserAgent returns a copy of the client with the given user agent.
func (c *Client) WithUserAgent(ua string) *Client {
	copy := *c
	copy.UserAgent = ua
	return &copy
}

// Option configures a Client.
type Option func(*Client)

// WithTimeout sets the HTTP client timeout.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		c.HTTPClient.Timeout = d
	}
}

// WithMaxRetries sets the maximum number of retries.
func WithMaxRetries(n int) Option {
	return func(c *Client) {
		c.MaxRetries = n
	}
}

// WithMaxResponseSize sets the limit for buffered response bodies.
func WithMaxResponseSize(n int64) Option {
	return func(c *Client) {
		c.MaxResponseSize = n
	}
}

// WithMaxStreamSize sets the limit for bodies read through Stream and
// StreamJSON.
func WithMaxStreamSize(n int64) Option {
	return func(c *Client) {
		c.MaxStreamSize = n
	}
}

// WithDebianKeyring makes the deb registry for archiveURL, the archive
// root such as https://deb.debian.org/debian, check its Release files
// against keyring, a binary OpenPGP keyring or one or more armored
// blocks. InRelease must then carry a valid signature by one of its keys,
// a Release without InRelease a valid Release.gpg, and a suite without
// either, or a Release whose Valid-Until has passed, is refused.
// Archives without a keyring are read without checking signatures.
func WithDebianKeyring(archiveURL string, keyring []byte) Option {
	return func(c *Client) {
		keyrings := make(map[string][]byte, len(c.DebianKeyrings)+1)
		for k, v := range c.DebianKeyrings {
			keyrings[k] = v
		}
		keyrings[archiveURL] = keyring
		c.DebianKeyrings = keyrings
	}
}

// WithOCICredentials makes the oci registry send username and password
// to the token service of the registry at host (such as ghcr.io), or to
// the registry itself when it asks for Basic authentication. They are sent
// only when the registry is HTTPS or a loopback address such as
// http://localhost:5000. Over HTTPS they go only to an HTTPS token service.
// They never appear in returned metadata. Registries without credentials
// are read anonymously.
func WithOCICredentials(host, username, password string) Option {
	return func(c *Client) {
		creds := make(map[string]OCICredential, len(c.OCICredentials)+1)
		for k, v := range c.OCICredentials {
			creds[k] = v
		}
		creds[strings.ToLower(host)] = OCICredential{Username: username, Password: password}
		c.OCICredentials = creds
	}
}

// NewClient creates a new client with the given options.
func NewClient(opts ...Option) *Client {
	c := DefaultClient()
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// WithHTTPClient swaps in a caller-supplied *http.Client. Use this
// when the application has its own connection pool, mTLS config, or
// auth-injecting transport that other Options like WithTimeout can't
// express. The supplied client's Timeout, Jar, and Transport are
// preserved as-is.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		c.HTTPClient = h
	}
}

// WithTransport replaces the underlying http.RoundTripper without
// touching the Client's other settings (timeout, jar, etc.). Useful
// for wrapping the transport in middleware (auth, logging, retry,
// rate-limit) while keeping the rest of the configured shape intact.
func WithTransport(rt http.RoundTripper) Option {
	return func(c *Client) {
		if c.HTTPClient == nil {
			c.HTTPClient = &http.Client{Timeout: defaultTimeout}
		}
		c.HTTPClient.Transport = rt
	}
}

// WithSafeHTTP wraps the client's underlying *http.Client with the
// safehttp transport: dial-time IP gate (rejects loopback, RFC1918,
// CGNAT, link-local, multicast, unspecified), redirect chain capped
// at 10, non-http(s) schemes rejected on redirect. DNS is resolved at
// dial time and the connection dials the resolved IP directly so a
// rebind between resolve and connect cannot escape the gate. Suitable
// for any code path that fetches from URLs an attacker might control
// (a malicious registry response, a manifest-supplied URL, a redirect
// target).
func WithSafeHTTP() Option {
	return func(c *Client) {
		c.HTTPClient = safehttp.New(c.HTTPClient, safehttp.Options{})
	}
}
