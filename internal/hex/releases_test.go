package hex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/git-pkgs/registries/internal/core"
)

// hexServer stands in for hex.pm and counts the requests that it gets. The
// files in testdata were recorded from the API: the package response of plug,
// trimmed to what the adapter reads, and its releases 1.19.1 and 1.20.1, of
// which 1.20.1 is retired.
type hexServer struct {
	*httptest.Server
	mu    sync.Mutex
	paths []string
}

func newHexServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request) bool) *hexServer {
	t.Helper()
	files := map[string]string{
		"/api/packages/plug":                 "plug.package.json",
		"/api/packages/plug/releases/1.19.1": "plug-1.19.1.release.json",
		"/api/packages/plug/releases/1.20.1": "plug-1.20.1.release.json",
	}
	s := &hexServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()

		if handle != nil && handle(w, r) {
			return
		}
		file, ok := files[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *hexServer) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func rateLimited(retryAfter string) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"status":429,"message":"API rate limit exceeded for IP 203.0.113.9"}`))
		return true
	}
}

func TestFetchVersions(t *testing.T) {
	server := newHexServer(t, nil)
	reg := New(server.URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "plug")
	if err != nil {
		t.Fatalf("FetchVersions failed: %v", err)
	}
	if got := server.requests(); len(got) != 1 || got[0] != "/api/packages/plug" {
		t.Fatalf("requests = %v, want one for the package", got)
	}
	if len(versions) != 142 || versions[0].Number != "1.21.0" || versions[141].Number != "0.4.1" {
		t.Fatalf("got %d versions from %s to %s", len(versions), versions[0].Number, versions[len(versions)-1].Number)
	}

	byNumber := map[string]core.Version{}
	for _, v := range versions {
		byNumber[v.Number] = v
	}

	latest := byNumber["1.21.0"]
	wantTime := time.Date(2026, 12, 22, 10, 2, 59, 630733000, time.UTC)
	if !latest.PublishedAt.Equal(wantTime) || latest.Metadata["downloads"] != 228461 || latest.Status != core.StatusNone {
		t.Errorf("1.21.0 = %+v", latest)
	}
	if _, ok := latest.Metadata["retirement"]; ok {
		t.Errorf("1.21.0 has a retirement: %v", latest.Metadata["retirement"])
	}

	// The package response says which releases are retired, with no request for each
	retired := byNumber["1.20.1"]
	if retired.Status != core.StatusRetracted {
		t.Errorf("1.20.1 status = %q, want retracted", retired.Status)
	}
	wantRetirement := map[string]any{"reason": "invalid", "message": "Accidental breaking change on Plug.Conn.upgrade"}
	if got, _ := retired.Metadata["retirement"].(map[string]any); fmt.Sprint(got) != fmt.Sprint(wantRetirement) {
		t.Errorf("1.20.1 retirement = %v, want %v", retired.Metadata["retirement"], wantRetirement)
	}

	var retiredNumbers []string
	for _, v := range versions {
		if v.Status == core.StatusRetracted {
			retiredNumbers = append(retiredNumbers, v.Number)
		}
		// Only the response for one release has the checksum
		if v.Integrity != "" {
			t.Errorf("%s has integrity %q", v.Number, v.Integrity)
		}
	}
	if fmt.Sprint(retiredNumbers) != "[1.20.1 1.20.0 1.13.1 1.13.0]" {
		t.Errorf("retired = %v", retiredNumbers)
	}
}

// phoenixServer has a package of 192 releases and no release endpoint at all.
// Hex allows 100 requests a minute, so the releases cannot be asked for one by
// one, and a test that did that would fail here.
func phoenixServer(t *testing.T) *hexServer {
	t.Helper()
	return newHexServer(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/api/packages/phoenix":
			resp := packageResponse{Name: "phoenix", Owners: []ownerInfo{{Username: "chrismccord"}}}
			for i := 0; i < 192; i++ {
				resp.Releases = append(resp.Releases, releaseInfo{Version: fmt.Sprintf("1.%d.0", 192-i), InsertedAt: "2023-03-02T12:00:00Z"})
			}
			resp.Retirements = map[string]retirementInfo{"1.7.0": {Reason: "security", Message: "Security vulnerability"}}
			_ = json.NewEncoder(w).Encode(resp)
			return true
		case "/api/packages/phoenix/releases/1.7.0":
			_ = json.NewEncoder(w).Encode(versionResponse{Version: "1.7.0", Requirements: map[string]requirementInfo{"plug": {Requirement: "~> 1.14"}}})
			return true
		}
		return false
	})
}

func TestTheSequenceOfCallsStaysUnderTheRateLimit(t *testing.T) {
	server := phoenixServer(t)
	reg := New(server.URL, core.DefaultClient())
	ctx := context.Background()

	// The calls from the report: the versions of phoenix, its dependencies and
	// maintainers, and then another package. That was 193 requests for the
	// versions alone, against a limit of 100 for every minute.
	versions, err := reg.FetchVersions(ctx, "phoenix")
	if err != nil || len(versions) != 192 {
		t.Fatalf("FetchVersions = %d versions, %v", len(versions), err)
	}
	if _, err := reg.FetchDependencies(ctx, "phoenix", "1.7.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.FetchMaintainers(ctx, "phoenix"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.FetchPackage(ctx, "plug"); err != nil {
		t.Fatal(err)
	}

	want := []string{"/api/packages/phoenix", "/api/packages/phoenix/releases/1.7.0", "/api/packages/phoenix", "/api/packages/plug"}
	if got := server.requests(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

func TestFetchVersionsWhenRateLimited(t *testing.T) {
	// With a Retry-After the error says how long to wait, and nothing is retried
	server := newHexServer(t, rateLimited("17"))
	reg := New(server.URL, core.DefaultClient())

	versions, err := reg.FetchVersions(context.Background(), "plug")
	var limited *core.RateLimitError
	if !errors.As(err, &limited) || limited.RetryAfter != 17 {
		t.Fatalf("err = %v, want a RateLimitError with 17 seconds", err)
	}
	if versions != nil {
		t.Errorf("got %d versions with the error", len(versions))
	}
	if got := server.requests(); len(got) != 1 {
		t.Errorf("requests = %v, want one", got)
	}

	// Without one it is an HTTPError, which the client retries unless it is told not to
	server = newHexServer(t, rateLimited(""))
	reg = New(server.URL, core.NewClient(core.WithMaxRetries(0)))

	versions, err = reg.FetchVersions(context.Background(), "plug")
	var httpErr *core.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusTooManyRequests || versions != nil {
		t.Errorf("FetchVersions = %v, %v, want an HTTPError for the 429", versions, err)
	}
	if got := server.requests(); len(got) != 1 {
		t.Errorf("requests = %v, want one", got)
	}
}

func TestFetchVersion(t *testing.T) {
	server := newHexServer(t, nil)
	reg := New(server.URL, core.DefaultClient())

	v, err := reg.FetchVersion(context.Background(), "plug", "1.19.1")
	if err != nil {
		t.Fatalf("FetchVersion failed: %v", err)
	}
	if got := server.requests(); len(got) != 1 || got[0] != "/api/packages/plug/releases/1.19.1" {
		t.Fatalf("requests = %v, want one for the release", got)
	}
	wantTime := time.Date(2025, 12, 9, 7, 32, 52, 189200000, time.UTC)
	if v.Number != "1.19.1" || v.Integrity != "sha256-560a0017a8f6d5d30146916862aaf9300b7280063651dd7e532b8be168511e62" ||
		!v.PublishedAt.Equal(wantTime) || v.Metadata["downloads"] != 4377586 || v.Status != core.StatusNone {
		t.Errorf("FetchVersion = %+v", v)
	}
	if _, ok := v.Metadata["retirement"]; ok {
		t.Errorf("a release that is not retired has a retirement: %v", v.Metadata["retirement"])
	}

	v, err = reg.FetchVersion(context.Background(), "plug", "1.20.1")
	if err != nil {
		t.Fatalf("FetchVersion(1.20.1) failed: %v", err)
	}
	if v.Status != core.StatusRetracted || v.Integrity != "sha256-892d2a1a7a3f5368c5a3b9067bba1050c031495f48c430ec00b09691dbf211b7" {
		t.Errorf("FetchVersion(1.20.1) = %+v", v)
	}
	retirement, _ := v.Metadata["retirement"].(map[string]any)
	if retirement["reason"] != "invalid" || retirement["message"] != "Accidental breaking change on Plug.Conn.upgrade" {
		t.Errorf("retirement = %v", v.Metadata["retirement"])
	}
}

func TestFetchVersionErrors(t *testing.T) {
	server := newHexServer(t, nil)
	reg := New(server.URL, core.DefaultClient())

	var notFound *core.NotFoundError
	if _, err := reg.FetchVersion(context.Background(), "plug", "9.9.9"); !errors.As(err, &notFound) || notFound.Version != "9.9.9" || notFound.Name != "plug" {
		t.Errorf("err = %v, want NotFoundError for the version", err)
	}

	// A rate limit is an error, not a release without its checksum
	limited := newHexServer(t, rateLimited("30"))
	v, err := New(limited.URL, core.DefaultClient()).FetchVersion(context.Background(), "plug", "1.19.1")
	var rateErr *core.RateLimitError
	if !errors.As(err, &rateErr) || rateErr.RetryAfter != 30 || v != nil {
		t.Errorf("FetchVersion = %v, %v, want a RateLimitError", v, err)
	}
	if got := limited.requests(); len(got) != 1 {
		t.Errorf("requests = %v, want one", got)
	}
}

// FetchVersionFromPURL asks a registry for one release when it can.
var _ interface {
	FetchVersion(context.Context, string, string) (*core.Version, error)
} = (*Registry)(nil)
