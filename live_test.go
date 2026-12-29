package registries_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/git-pkgs/registries"
	_ "github.com/git-pkgs/registries/all"
	"github.com/git-pkgs/registries/internal/oci"
)

const (
	// liveEnv turns TestLive on. liveEnv, an underscore and an ecosystem in
	// upper case, with _ for -, replaces that ecosystem's check with
	// "URL package release", then the name the adapter reports for the
	// package if that differs.
	liveEnv = "REGISTRIES_LIVE"

	// liveReportEnv names a file for the results, which the weekly workflow
	// reads.
	liveReportEnv = "REGISTRIES_LIVE_REPORT"

	// liveTokenEnv is a token for the GitHub API. It raises the limit of 60
	// requests an hour that an IP address shares.
	liveTokenEnv = "GITHUB_TOKEN"

	// liveMaxRequests bounds the requests for one registry, including retries
	// and redirects.
	liveMaxRequests = 40
	liveTimeout     = 90 * time.Second
)

// liveCheck is a package looked up on a real registry. Its release is one
// that should stay listed: an old one, or for an index that lists only current
// packages, one in an archived index or of a dormant project.
type liveCheck struct {
	ecosystem  string
	url        string // "" for the default registry
	name       string
	identity   string // Package.Name, if not name
	release    string
	dependency string // a dependency of release, "" to leave them unchecked
}

var liveChecks = []liveCheck{
	{ecosystem: "alpm", url: "https://archive.archlinux.org/repos/2024/01/01/core/os/x86_64/core.db", name: "zlib", release: "1:1.3-2", dependency: "glibc"},
	{ecosystem: "apk", url: "https://dl-cdn.alpinelinux.org/alpine/v3.12/main/x86_64", name: "curl", release: "7.79.1-r1", dependency: "libcurl"},
	{ecosystem: "apm"}, // no public registry
	{ecosystem: "brew", name: "figlet", release: "2.2.5"},
	{ecosystem: "cargo", name: "serde_json", release: "1.0.100", dependency: "itoa"},
	{ecosystem: "chef", name: "seven_zip", release: "3.1.2", dependency: "windows"},
	{ecosystem: "clojars", name: "ring/ring-core", release: "1.9.0", dependency: "ring/ring-codec"},
	{ecosystem: "cocoapods", name: "AFNetworking", release: "4.0.1"},
	{ecosystem: "composer", name: "monolog/monolog", release: "3.0.0", dependency: "psr/log"},
	{ecosystem: "conda", name: "conda-forge/six", identity: "six", release: "1.16.0", dependency: "python"},
	{ecosystem: "cpan", name: "Try-Tiny", release: "0.31", dependency: "ExtUtils::MakeMaker"},
	{ecosystem: "cran", name: "ggplot2", release: "3.4.0", dependency: "gtable"},
	{ecosystem: "deb", url: "https://download.docker.com/linux/debian?suites=bookworm&components=stable&architectures=amd64", name: "docker-ce", release: "5:24.0.0-1~debian.12~bookworm", dependency: "containerd.io"},
	{ecosystem: "deno", name: "oak", release: "v12.0.0"},
	{ecosystem: "dub", name: "vibe-core", release: "2.0.0", dependency: "eventcore"},
	{ecosystem: "elm", name: "elm/json", release: "1.1.3", dependency: "elm/core"},
	{ecosystem: "gem", name: "rack-test", release: "2.1.0", dependency: "rack"},
	{ecosystem: "githubactions", name: "actions/checkout", release: "v4.0.0"},
	{ecosystem: "golang", name: "github.com/spf13/cobra", release: "v1.8.0", dependency: "github.com/spf13/pflag"},
	{ecosystem: "hackage", name: "StateVar", release: "1.2.2", dependency: "stm"},
	{ecosystem: "haxelib", name: "actuate", release: "1.9.0"},
	{ecosystem: "helm", url: "https://kubernetes.github.io/ingress-nginx", name: "ingress-nginx", release: "4.8.0"},
	{ecosystem: "hex", name: "plug", release: "1.15.0", dependency: "mime"},
	{ecosystem: "julia", name: "JSON", release: "0.21.4", dependency: "Parsers"},
	{ecosystem: "luarocks", name: "luasec", release: "1.3.1-1", dependency: "luasocket"},
	{ecosystem: "maven", name: "junit:junit", release: "4.13.2", dependency: "org.hamcrest:hamcrest-core"},
	{ecosystem: "nimble", name: "jester", release: "0.5.0"},
	{ecosystem: "npm", name: "debug", release: "4.3.4", dependency: "ms"},
	{ecosystem: "nuget", name: "Common.Logging", release: "3.4.1", dependency: "Microsoft.CSharp"},
	{ecosystem: "oci", url: "us-docker.pkg.dev/google-samples/containers/gke/hello-app", name: "google-samples/containers/gke/hello-app", release: "sha256:649188051906c9df7f87fb2ef04a21acbdb009c0877fa67b3132b83230411f6e"},
	{ecosystem: "pub", name: "http", release: "1.0.0", dependency: "async"},
	{ecosystem: "pypi", name: "requests", release: "2.31.0", dependency: "idna"},
	{ecosystem: "rpm", url: "https://download.docker.com/linux/centos/9/x86_64/stable", name: "docker-ce", release: "24.0.0-1.el9", dependency: "containerd.io"},
	{ecosystem: "swift", url: "https://registry.tuist.dev/swift", name: "pointfreeco.swift-tagged", release: "0.10.0"},
	{ecosystem: "terraform", name: "hashicorp/consul/aws", release: "0.11.0"},
	{ecosystem: "vagrant", name: "hashicorp/bionic64", release: "1.0.282"},
	{ecosystem: "vscode-extension", name: "vscjava/vscode-java-pack", release: "0.25.0", dependency: "redhat/java"},
}

// liveOutcome says whose fault a failed check is.
type liveOutcome string

const (
	liveRateLimited liveOutcome = "rate limited"
	liveOutage      liveOutcome = "outage"
	liveAuth        liveOutcome = "authentication failure"
	liveTooMany     liveOutcome = "too many requests"
	liveUnexpected  liveOutcome = "unexpected response"

	livePassed     liveOutcome = "passed"
	liveNoRegistry liveOutcome = "no public registry"
	liveInvalid    liveOutcome = "invalid override"
)

// skips reports whether an outcome says nothing about the adapter.
func (o liveOutcome) skips() bool {
	return o == liveRateLimited || o == liveOutage || o == liveNoRegistry
}

// liveResult is an entry in the report.
type liveResult struct {
	Ecosystem string      `json:"ecosystem"`
	Status    string      `json:"status"` // passed, failed or skipped
	Outcome   liveOutcome `json:"outcome"`
	Detail    string      `json:"detail,omitempty"`
}

// liveReport collects the results of checks that run in parallel.
type liveReport struct {
	mu      sync.Mutex
	results []liveResult
}

func (r *liveReport) add(ecosystem string, outcome liveOutcome, err error) {
	result := liveResult{Ecosystem: ecosystem, Status: "failed", Outcome: outcome}
	switch {
	case outcome == livePassed:
		result.Status = "passed"
	case outcome.skips():
		result.Status = "skipped"
	}
	if err != nil {
		result.Detail = err.Error()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.results = append(r.results, result)
}

// checked reports whether any registry passed or failed.
func (r *liveReport) checked() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.results, func(result liveResult) bool { return !result.Outcome.skips() })
}

// write saves the results to path in order of ecosystem.
func (r *liveReport) write(path string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	slices.SortFunc(r.results, func(a, b liveResult) int { return strings.Compare(a.Ecosystem, b.Ecosystem) })
	data, err := json.MarshalIndent(r.results, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

// TestLive looks up one package per registry through the production client.
// It needs REGISTRIES_LIVE=1. Rate limits and outages skip a registry, since
// they say nothing about its adapter.
func TestLive(t *testing.T) {
	if os.Getenv(liveEnv) != "1" {
		t.Skipf("set %s=1 to query the real registries", liveEnv)
	}
	var report liveReport
	t.Cleanup(func() {
		if !report.checked() {
			t.Error("no registry could be checked")
		}
		if path := os.Getenv(liveReportEnv); path != "" {
			if err := report.write(path); err != nil {
				t.Errorf("writing the report: %v", err)
			}
		}
	})
	for _, check := range liveChecks {
		t.Run(check.ecosystem, func(t *testing.T) {
			t.Parallel()
			check, err := check.override(os.Getenv(check.env()))
			if err != nil {
				report.add(check.ecosystem, liveInvalid, err)
				t.Fatal(err)
			}
			if check.name == "" {
				report.add(check.ecosystem, liveNoRegistry, nil)
				t.Skipf("no public registry: set %s to \"URL package release\"", check.env())
			}
			ctx, cancel := context.WithTimeout(t.Context(), liveTimeout)
			defer cancel()

			transport := &liveTransport{base: http.DefaultTransport}
			if check.ecosystem == "githubactions" {
				transport.token = os.Getenv(liveTokenEnv)
			}
			err = check.run(ctx, transport)
			t.Logf("responses: %s", transport)
			if err == nil {
				report.add(check.ecosystem, livePassed, nil)
				return
			}
			outcome := classifyLive(err)
			report.add(check.ecosystem, outcome, err)
			if outcome.skips() {
				t.Skipf("%s: %v", outcome, err)
			}
			t.Errorf("%s: %v", outcome, err)
		})
	}
}

func (c liveCheck) env() string {
	return liveEnv + "_" + strings.ToUpper(strings.ReplaceAll(c.ecosystem, "-", "_"))
}

// override returns the check value describes, or c if it is empty.
func (c liveCheck) override(value string) (liveCheck, error) {
	if value == "" {
		return c, nil
	}
	fields := strings.Fields(value)
	if len(fields) != 3 && len(fields) != 4 { //nolint:mnd // the last is optional
		return c, fmt.Errorf("%s = %q, want \"URL package release [name]\"", c.env(), value)
	}
	got := liveCheck{ecosystem: c.ecosystem, url: fields[0], name: fields[1], release: fields[2]}
	if len(fields) == 4 { //nolint:mnd
		got.identity = fields[3]
	} else if got.name == c.name {
		got.identity = c.identity
	}
	return got, nil
}

func (c liveCheck) run(ctx context.Context, transport *liveTransport, opts ...registries.Option) error {
	client := registries.NewClient(append(opts, registries.WithTransport(transport))...)
	return transport.explain(c.lookup(ctx, client))
}

// liveMismatch is an error for a result that lacks what the check expects.
type liveMismatch struct{ error }

func mismatchf(format string, args ...any) error {
	return liveMismatch{fmt.Errorf(format, args...)}
}

func (c liveCheck) lookup(ctx context.Context, client *registries.Client) error {
	reg, err := registries.New(c.ecosystem, c.url, client)
	if err != nil {
		return err
	}

	pkg, err := reg.FetchPackage(ctx, c.name)
	if err != nil {
		return fmt.Errorf("FetchPackage(%s): %w", c.name, err)
	}
	identity := c.identity
	if identity == "" {
		identity = c.name
	}
	if pkg == nil || pkg.Name != identity {
		return mismatchf("FetchPackage(%s) = %+v, want the name %s", c.name, pkg, identity)
	}

	versions, err := reg.FetchVersions(ctx, c.name)
	if err != nil {
		return fmt.Errorf("FetchVersions(%s): %w", c.name, err)
	}
	if !slices.ContainsFunc(versions, func(v registries.Version) bool { return v.Number == c.release }) {
		return mismatchf("FetchVersions(%s) has no %s among %d versions", c.name, c.release, len(versions))
	}

	if c.dependency == "" {
		return nil
	}
	dependencies, err := reg.FetchDependencies(ctx, c.name, c.release)
	if err != nil {
		return fmt.Errorf("FetchDependencies(%s, %s): %w", c.name, c.release, err)
	}
	if !slices.ContainsFunc(dependencies, func(d registries.Dependency) bool { return d.Name == c.dependency }) {
		return mismatchf("FetchDependencies(%s, %s) has no %s among %d dependencies", c.name, c.release, c.dependency, len(dependencies))
	}
	return nil
}

var errLiveRequestLimit = fmt.Errorf("more than %d requests", liveMaxRequests)

// liveTransportError marks an error from the network, as an adapter's own
// refusal to follow a redirect also reaches it as a *url.Error.
type liveTransportError struct{ error }

func (e liveTransportError) Unwrap() error { return e.error }

// liveTransport enforces liveMaxRequests and records the responses.
type liveTransport struct {
	base  http.RoundTripper
	token string // for api.github.com, "" for none

	mu        sync.Mutex
	requests  int
	responses []string
	failures  map[string]error // by URL, for those whose last attempt failed
}

func (l *liveTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if s := req.URL.Scheme; s != "http" && s != "https" {
		return nil, fmt.Errorf("unsupported URL scheme %q", s)
	}
	l.mu.Lock()
	l.requests++
	over := l.requests > liveMaxRequests
	l.mu.Unlock()
	if over {
		return nil, errLiveRequestLimit
	}

	// A redirect counts towards the URL first asked for, as a retry may be
	// redirected elsewhere.
	first := req
	for first.Response != nil && first.Response.Request != nil {
		first = first.Response.Request
	}
	url := first.URL.String()

	if l.token != "" && req.URL.Scheme == "https" && req.URL.Host == "api.github.com" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+l.token)
	}
	resp, err := l.base.RoundTrip(req)
	result, failure := "no response", error(nil)
	if err == nil {
		result = fmt.Sprint(resp.StatusCode)
		resp.Body = liveBody{resp.Body, func(err error) { l.record(url, err) }}
		failure = liveFailure(resp)
	} else {
		err = liveTransportError{err}
		failure = err
	}
	l.record(url, failure)
	l.mu.Lock()
	defer l.mu.Unlock()
	// The query is left out: a redirect may carry a signature in it.
	l.responses = append(l.responses, fmt.Sprintf("%s %s://%s%s", result, req.URL.Scheme, req.URL.Host, req.URL.Path))
	return resp, err
}

// record notes how the last attempt at url failed, nil if it did not.
func (l *liveTransport) record(url string, failure error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failures == nil {
		l.failures = map[string]error{}
	}
	l.failures[url] = failure
}

// liveFailure returns an error for a response that says nothing about the
// adapter, nil for any other.
func liveFailure(resp *http.Response) error {
	if resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		return &registries.RateLimitError{}
	}
	err := &registries.HTTPError{StatusCode: resp.StatusCode}
	if classifyLive(err) == liveUnexpected {
		return nil
	}
	return err
}

// explain returns err, or what caused it if an adapter ignored that: going
// over the request limit, or for a mismatch a request that failed.
func (l *liveTransport) explain(err error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.requests > liveMaxRequests {
		return errLiveRequestLimit
	}
	var mismatch liveMismatch
	if !errors.As(err, &mismatch) {
		return err
	}
	for _, outcome := range []liveOutcome{liveRateLimited, liveOutage, liveAuth} {
		for _, failure := range l.failures {
			if failure != nil && classifyLive(failure) == outcome {
				return fmt.Errorf("%w after a failed request: %w", err, failure)
			}
		}
	}
	return err
}

func (l *liveTransport) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return fmt.Sprintf("%d\n%s", len(l.responses), strings.Join(l.responses, "\n"))
}

// liveBody marks a response cut short as a network error.
type liveBody struct {
	io.ReadCloser
	failed func(error)
}

func (b liveBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		err = liveTransportError{err}
		b.failed(err)
	}
	return n, err
}

func classifyLive(err error) liveOutcome {
	var rateErr *registries.RateLimitError
	var httpErr *registries.HTTPError
	var transportErr liveTransportError
	var netErr net.Error
	switch {
	case errors.Is(err, errLiveRequestLimit):
		return liveTooMany
	case errors.As(err, &rateErr):
		return liveRateLimited
	case errors.As(err, &httpErr):
		switch status := httpErr.StatusCode; {
		case status == http.StatusTooManyRequests,
			// GitHub's answer once the hourly limit is used up.
			status == http.StatusForbidden && strings.Contains(strings.ToLower(httpErr.Body), "rate limit"):
			return liveRateLimited
		case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusProxyAuthRequired:
			return liveAuth
		case status == http.StatusRequestTimeout, status >= http.StatusInternalServerError:
			return liveOutage
		}
	case errors.Is(err, oci.ErrUnauthorized):
		return liveAuth
	case errors.As(err, &transportErr),
		errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &netErr) && netErr.Timeout():
		return liveOutage
	}
	return liveUnexpected
}

func TestLiveChecksCoverEcosystems(t *testing.T) {
	var covered []string
	for _, check := range liveChecks {
		covered = append(covered, check.ecosystem)
	}
	want := registries.SupportedEcosystems()
	slices.Sort(want)
	if !slices.Equal(covered, want) {
		t.Errorf("liveChecks cover %v, want each of %v once and in order", covered, want)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestLiveOutcomes runs every check against a registry that fails one way, so
// an adapter that hides the cause of an error is caught offline.
func TestLiveOutcomes(t *testing.T) {
	respond := func(status int, body string) roundTripFunc {
		return func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: status, Header: http.Header{}, Request: req,
				Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)),
			}, nil
		}
	}
	for _, tt := range []struct {
		name     string
		registry roundTripFunc
		want     liveOutcome
	}{
		{"rate limit", respond(http.StatusTooManyRequests, ""), liveRateLimited},
		{"rate limit with a delay", func(req *http.Request) (*http.Response, error) {
			resp, err := respond(http.StatusTooManyRequests, "")(req)
			resp.Header.Set("Retry-After", "60")
			return resp, err
		}, liveRateLimited},
		{"unauthorized", respond(http.StatusUnauthorized, ""), liveAuth},
		{"unavailable", respond(http.StatusServiceUnavailable, ""), liveOutage},
		{"connection refused", func(*http.Request) (*http.Response, error) {
			return nil, &net.OpError{Op: "dial", Err: errors.New("connection refused")}
		}, liveOutage},
		{"cut short", func(req *http.Request) (*http.Response, error) {
			resp, err := respond(http.StatusOK, "")(req)
			resp.Body = io.NopCloser(io.MultiReader(strings.NewReader("{"), errReader{}))
			return resp, err
		}, liveOutage},
		{"HTML page", respond(http.StatusOK, "<!DOCTYPE html><html><body>Hello</body></html>"), liveUnexpected},
		{"empty object", respond(http.StatusOK, "{}"), liveUnexpected},
		{"not found", respond(http.StatusNotFound, ""), liveUnexpected},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, check := range liveChecks {
				if check.name == "" {
					check.url, check.name, check.release = "https://registry.example.com", "acme/widget", "1.0.0"
				}
				transport := &liveTransport{base: tt.registry}
				err := check.run(t.Context(), transport, registries.WithMaxRetries(0))
				if err == nil {
					t.Errorf("%s: no error", check.ecosystem)
				} else if got := classifyLive(err); got != tt.want {
					t.Errorf("%s: %s, want %s: %v", check.ecosystem, got, tt.want, err)
				}
			}
		})
	}
}

func TestLiveMismatches(t *testing.T) {
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		const body = `{"_id": "widget", "name": "widget", "dist-tags": {"latest": "1.0.0"}, "versions": {"1.0.0": {"name": "widget", "version": "1.0.0", "dependencies": {"gear": "^1.0.0"}}}}`
		return &http.Response{StatusCode: http.StatusOK, Request: req, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for _, tt := range []struct {
		check liveCheck
		want  string // in the error, "" for none
	}{
		{liveCheck{name: "widget", release: "1.0.0", dependency: "gear"}, ""},
		{liveCheck{name: "alias", identity: "widget", release: "1.0.0"}, ""},
		{liveCheck{name: "other", release: "1.0.0"}, "want the name other"},
		{liveCheck{name: "widget", release: "2.0.0"}, "has no 2.0.0 among 1 versions"},
		{liveCheck{name: "widget", release: "1.0.0", dependency: "cog"}, "has no cog among 1 dependencies"},
	} {
		tt.check.ecosystem = "npm"
		err := tt.check.run(t.Context(), &liveTransport{base: transport})
		if tt.want == "" {
			if err != nil {
				t.Errorf("%+v: %v", tt.check, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tt.want) || classifyLive(err) != liveUnexpected {
			t.Errorf("%+v: err = %v, want %q", tt.check, err, tt.want)
		}
	}
}

// TestLiveIgnoredFailure covers a failure the adapter ignores: CRAN lists only
// the current version if its archive can't be read.
func TestLiveIgnoredFailure(t *testing.T) {
	const listing = `<a href="widget_1.0.0.tar.gz">widget_1.0.0.tar.gz</a>`
	check := liveCheck{ecosystem: "cran", url: "https://cran.example.com", name: "widget", release: "1.0.0"}
	for _, tt := range []struct {
		name   string
		status []int // of each archive request, the last one repeats
		header http.Header
		body   io.Reader // "" if nil
		want   liveOutcome
	}{
		{name: "read", status: []int{http.StatusOK}, body: strings.NewReader(listing)},
		{name: "rate limit", status: []int{http.StatusTooManyRequests}, want: liveRateLimited},
		{name: "used up limit", status: []int{http.StatusForbidden}, header: http.Header{"X-Ratelimit-Remaining": {"0"}}, want: liveRateLimited},
		{name: "unavailable", status: []int{http.StatusServiceUnavailable}, want: liveOutage},
		{name: "cut short", status: []int{http.StatusOK}, body: errReader{}, want: liveOutage},
		{name: "forbidden", status: []int{http.StatusForbidden}, want: liveAuth},
		{name: "not found", status: []int{http.StatusNotFound}, want: liveUnexpected},
		{name: "recovered", status: []int{http.StatusServiceUnavailable, http.StatusOK}, want: liveUnexpected},
	} {
		t.Run(tt.name, func(t *testing.T) {
			archive := 0
			transport := &liveTransport{base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: req}
				if !strings.Contains(req.URL.Path, "/Archive/") {
					resp.Body = io.NopCloser(strings.NewReader("Package: widget\nVersion: 2.0.0\n"))
					return resp, nil
				}
				resp.StatusCode = tt.status[min(archive, len(tt.status)-1)]
				archive++
				resp.Body = http.NoBody
				if tt.header != nil {
					resp.Header = tt.header
				}
				if tt.body != nil {
					resp.Body = io.NopCloser(tt.body)
				}
				return resp, nil
			})}
			err := check.run(t.Context(), transport, registries.WithMaxRetries(len(tt.status)-1))
			if tt.want == "" {
				if err != nil {
					t.Error(err)
				}
			} else if err == nil || classifyLive(err) != tt.want {
				t.Errorf("err = %v, want %s", err, tt.want)
			}
		})
	}
}

func TestLiveUnsupportedScheme(t *testing.T) {
	check := liveCheck{ecosystem: "npm", url: "htps://registry.example.com", name: "widget", release: "1.0.0"}
	err := check.run(t.Context(), &liveTransport{base: http.DefaultTransport}, registries.WithMaxRetries(0))
	if err == nil || classifyLive(err) != liveUnexpected || !strings.Contains(err.Error(), "htps") {
		t.Errorf("err = %v", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestClassifyLive(t *testing.T) {
	limited := &registries.HTTPError{StatusCode: http.StatusForbidden, Body: `{"message": "API rate limit exceeded for 192.0.2.1."}`}
	for _, tt := range []struct {
		err  error
		want liveOutcome
	}{
		{limited, liveRateLimited},
		{&registries.HTTPError{StatusCode: http.StatusForbidden}, liveAuth},
		{&registries.HTTPError{StatusCode: http.StatusBadRequest}, liveUnexpected},
		{fmt.Errorf("fetching: %w", context.DeadlineExceeded), liveOutage},
		{&registries.NotFoundError{}, liveUnexpected},
		{errors.New("no such release"), liveUnexpected},
	} {
		if got := classifyLive(tt.err); got != tt.want {
			t.Errorf("%v = %s, want %s", tt.err, got, tt.want)
		}
	}
}

func TestLiveRequestLimit(t *testing.T) {
	sent := 0
	transport := &liveTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		sent++
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	})}
	client := registries.NewClient(registries.WithTransport(transport), registries.WithMaxRetries(0))
	var err error
	for range liveMaxRequests + 5 {
		_, err = client.GetBody(t.Context(), "https://example.com")
	}
	if sent != liveMaxRequests || classifyLive(err) != liveTooMany {
		t.Errorf("sent %d requests, last error %v", sent, err)
	}
}

// The Go adapter ignores a failed .info request, so only the transport knows
// that this went over the limit.
func TestLiveRequestLimitIgnored(t *testing.T) {
	transport := &liveTransport{base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body := `{"Version": "v1.0.0"}`
		if strings.HasSuffix(req.URL.Path, "/list") {
			body = strings.Repeat("v1.0.0\n", liveMaxRequests)
		}
		return &http.Response{StatusCode: http.StatusOK, Request: req, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	check := liveCheck{ecosystem: "golang", url: "https://proxy.example.com", name: "example.com/widget", release: "v1.0.0"}
	if err := check.run(t.Context(), transport, registries.WithMaxRetries(0)); classifyLive(err) != liveTooMany {
		t.Errorf("err = %v, want %s", err, liveTooMany)
	}
}

// The token must not reach another host, not even through a redirect.
func TestLiveToken(t *testing.T) {
	for _, tt := range []struct {
		url  string
		want []string // the Authorization header of each request
	}{
		{"https://api.github.com/repos/actions/checkout", []string{"Bearer secret"}},
		{"https://api.github.com/redirect", []string{"Bearer secret", ""}},
		{"http://api.github.com/repos/actions/checkout", []string{""}},
		{"https://api.github.com.example.com/repos/actions/checkout", []string{""}},
		{"https://ghes.example.com/api/v3/repos/actions/checkout", []string{""}},
	} {
		var got []string
		transport := &liveTransport{token: "secret", base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			got = append(got, req.Header.Get("Authorization"))
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: req}
			if req.URL.Path == "/redirect" {
				resp.StatusCode = http.StatusFound
				resp.Header.Set("Location", "https://example.com/")
			}
			return resp, nil
		})}
		client := registries.NewClient(registries.WithTransport(transport), registries.WithMaxRetries(0))
		if _, err := client.GetBody(t.Context(), tt.url); err != nil {
			t.Errorf("%s: %v", tt.url, err)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: Authorization = %q, want %q", tt.url, got, tt.want)
		}
		if strings.Contains(transport.String(), "secret") {
			t.Errorf("%s: the token is in the log", tt.url)
		}
	}
}

func TestLiveReport(t *testing.T) {
	var report liveReport
	report.add("npm", liveOutage, errors.New("HTTP 503"))
	report.add("apm", liveNoRegistry, nil)
	if report.checked() {
		t.Error("a run with only skips counts as checked")
	}
	report.add("hackage", liveUnexpected, errors.New("no name"))
	report.add("cargo", livePassed, nil)
	if !report.checked() {
		t.Error("a run with a pass and a failure does not count as checked")
	}

	path := filepath.Join(t.TempDir(), "report.json")
	if err := report.write(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []liveResult
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []liveResult{
		{"apm", "skipped", liveNoRegistry, ""},
		{"cargo", "passed", livePassed, ""},
		{"hackage", "failed", liveUnexpected, "no name"},
		{"npm", "skipped", liveOutage, "HTTP 503"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("report = %+v, want %+v", got, want)
	}
}

func TestLiveOverride(t *testing.T) {
	check := liveCheck{ecosystem: "vscode-extension", name: "a", dependency: "b"}
	if check.env() != "REGISTRIES_LIVE_VSCODE_EXTENSION" {
		t.Errorf("env = %s", check.env())
	}
	if got, err := check.override(""); err != nil || got != check {
		t.Errorf("no override = %+v, %v", got, err)
	}
	want := liveCheck{ecosystem: "vscode-extension", url: "https://example.com", name: "acme/x", release: "1.0"}
	if got, err := check.override("https://example.com acme/x 1.0"); err != nil || got != want {
		t.Errorf("override = %+v, %v", got, err)
	}
	if _, err := check.override("https://example.com acme/x"); err == nil {
		t.Error("an override without a release was accepted")
	}

	conda := liveCheck{ecosystem: "conda", name: "conda-forge/six", identity: "six"}
	for value, identity := range map[string]string{
		"https://example.com conda-forge/six 1.16.0":         "six",
		"https://example.com bioconda/samtools 1.0":          "",
		"https://example.com bioconda/samtools 1.0 samtools": "samtools",
	} {
		if got, err := conda.override(value); err != nil || got.identity != identity {
			t.Errorf("override(%s) = %+v, %v, want the identity %q", value, got, err, identity)
		}
	}
}
