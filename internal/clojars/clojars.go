// Package clojars provides a registry client for clojars.org (Clojure).
package clojars

import (
	"context"
	"encoding/xml"
	"fmt"
	neturl "net/url"
	"strings"

	"github.com/git-pkgs/registries/internal/core"
	"github.com/git-pkgs/registries/internal/urlparser"
)

const (
	DefaultURL = "https://clojars.org"
	// DefaultRepoURL is where the files of the releases are, such as the POM.
	DefaultRepoURL = "https://repo.clojars.org"
	ecosystem      = "clojars"
)

func init() {
	core.Register(ecosystem, DefaultURL, func(baseURL string, client *core.Client) core.Registry {
		return New(baseURL, client)
	})
}

type Registry struct {
	baseURL string
	// repoURL is the repository with the files of the releases. For the real
	// registry that is another host. A registry at any other address, such as
	// a mirror, is taken to serve both.
	repoURL string
	client  *core.Client
	urls    *URLs
}

func New(baseURL string, client *core.Client) *Registry {
	if baseURL == "" {
		baseURL = DefaultURL
	}
	r := &Registry{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		client:  client,
	}
	r.repoURL = r.baseURL
	if r.baseURL == DefaultURL {
		r.repoURL = DefaultRepoURL
	}
	r.urls = &URLs{baseURL: r.baseURL}
	return r
}

func (r *Registry) Ecosystem() string {
	return ecosystem
}

func (r *Registry) URLs() core.URLBuilder { //nolint:ireturn
	return r.urls
}

// artifactResponse is /api/artifacts/{group}/{artifact}. It describes the
// artifact as of its latest version, and lists the versions.
type artifactResponse struct {
	GroupName      string        `json:"group_name"`
	JarName        string        `json:"jar_name"`
	Description    string        `json:"description"`
	Homepage       string        `json:"homepage"`
	LatestVersion  string        `json:"latest_version"`
	SCM            scmInfo       `json:"scm"`
	Licenses       []licenseInfo `json:"licenses"`
	RecentVersions []versionInfo `json:"recent_versions"`
}

type versionInfo struct {
	Version   string `json:"version"`
	Downloads int    `json:"downloads"`
}

type licenseInfo struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type scmInfo struct {
	URL        string `json:"url"`
	Tag        string `json:"tag"`
	Connection string `json:"connection"`
}

// pomProject is the part of a POM that holds the dependencies of a release.
type pomProject struct {
	Dependencies struct {
		Dependency []pomDependency `xml:"dependency"`
	} `xml:"dependencies"`
}

type pomDependency struct {
	GroupID    string `xml:"groupId"`
	ArtifactID string `xml:"artifactId"`
	Version    string `xml:"version"`
	Scope      string `xml:"scope"`
	Optional   string `xml:"optional"`
}

// ParseCoordinates parses a Clojars coordinate string (group/artifact or just artifact)
// If no group is specified, the artifact name is used as both group and artifact
func ParseCoordinates(name string) (group, artifact string) {
	if before, after, found := strings.Cut(name, "/"); found {
		return before, after
	}
	// Single name means group == artifact
	return name, name
}

func formatName(group, artifact string) string {
	if group == artifact {
		return artifact
	}
	return fmt.Sprintf("%s/%s", group, artifact)
}

// fetchArtifact downloads the description of an artifact.
func (r *Registry) fetchArtifact(ctx context.Context, name string) (*artifactResponse, error) {
	group, artifact := ParseCoordinates(name)
	endpoint := fmt.Sprintf("%s/api/artifacts/%s/%s", r.baseURL, neturl.PathEscape(group), neturl.PathEscape(artifact))

	var resp artifactResponse
	if err := r.client.GetJSON(ctx, endpoint, &resp); err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name}
		}
		return nil, err
	}
	return &resp, nil
}

// repository returns the address of the source repository, from the scm
// information of the artifact.
func (s scmInfo) repository() string {
	if s.URL != "" {
		return strings.TrimSuffix(s.URL, ".git")
	}
	// scm:git:git://github.com/owner/name.git
	if parts := strings.SplitN(s.Connection, ":", 3); len(parts) == 3 && parts[0] == "scm" {
		return urlparser.Parse(parts[2])
	}
	return ""
}

func (r *Registry) FetchPackage(ctx context.Context, name string) (*core.Package, error) {
	resp, err := r.fetchArtifact(ctx, name)
	if err != nil {
		return nil, err
	}

	var licenses []string
	for _, l := range resp.Licenses {
		switch {
		case l.Name != "":
			licenses = append(licenses, l.Name)
		case l.URL != "":
			licenses = append(licenses, l.URL)
		}
	}

	return &core.Package{
		Name:          formatName(resp.GroupName, resp.JarName),
		Description:   resp.Description,
		Homepage:      resp.Homepage,
		Repository:    resp.SCM.repository(),
		Licenses:      strings.Join(licenses, ","),
		Namespace:     resp.GroupName,
		LatestVersion: resp.LatestVersion,
		Metadata: map[string]any{
			"group_name": resp.GroupName,
			"jar_name":   resp.JarName,
		},
	}, nil
}

// FetchVersions lists the versions of the artifact. Clojars has no API for the
// date or the license of a single version, so neither is set.
func (r *Registry) FetchVersions(ctx context.Context, name string) ([]core.Version, error) {
	resp, err := r.fetchArtifact(ctx, name)
	if err != nil {
		return nil, err
	}

	versions := make([]core.Version, len(resp.RecentVersions))
	for i, v := range resp.RecentVersions {
		versions[i] = core.Version{
			Number: v.Version,
			Metadata: map[string]any{
				"downloads": v.Downloads,
			},
		}
	}

	return versions, nil
}

// pomURL is the address of the POM of a release in the repository.
func (r *Registry) pomURL(group, artifact, version string) string {
	segments := []string{r.repoURL}
	for _, part := range strings.Split(group, ".") {
		segments = append(segments, neturl.PathEscape(part))
	}
	artifact, version = neturl.PathEscape(artifact), neturl.PathEscape(version)
	segments = append(segments, artifact, version, artifact+"-"+version+".pom")
	return strings.Join(segments, "/")
}

// FetchDependencies reads the POM of the release, so that every version gets
// its own dependencies. The artifact response only has those of the latest.
func (r *Registry) FetchDependencies(ctx context.Context, name, version string) ([]core.Dependency, error) {
	group, artifact := ParseCoordinates(name)

	body, err := r.client.GetBody(ctx, r.pomURL(group, artifact, version))
	if err != nil {
		if httpErr, ok := err.(*core.HTTPError); ok && httpErr.IsNotFound() {
			return nil, &core.NotFoundError{Ecosystem: ecosystem, Name: name, Version: version}
		}
		return nil, err
	}

	var pom pomProject
	if err := xml.Unmarshal(body, &pom); err != nil {
		return nil, fmt.Errorf("reading the POM of %s %s: %w", name, version, err)
	}

	deps := make([]core.Dependency, len(pom.Dependencies.Dependency))
	for i, d := range pom.Dependencies.Dependency {
		deps[i] = core.Dependency{
			Name:         formatName(strings.TrimSpace(d.GroupID), strings.TrimSpace(d.ArtifactID)),
			Requirements: strings.TrimSpace(d.Version),
			Scope:        mapScope(strings.TrimSpace(d.Scope)),
			Optional:     strings.EqualFold(strings.TrimSpace(d.Optional), "true"),
		}
	}

	return deps, nil
}

func mapScope(scope string) core.Scope {
	switch strings.ToLower(scope) {
	case "compile", "runtime", "":
		return core.Runtime
	case "test":
		return core.Test
	case "provided":
		return core.Build
	default:
		return core.Runtime
	}
}

func (r *Registry) FetchMaintainers(ctx context.Context, name string) ([]core.Maintainer, error) {
	// Clojars API doesn't expose maintainers directly
	return nil, nil
}

type URLs struct {
	baseURL string
}

func (u *URLs) Registry(name, version string) string {
	group, artifact := ParseCoordinates(name)
	if group == artifact {
		if version != "" {
			return fmt.Sprintf("%s/%s/versions/%s", u.baseURL, artifact, version)
		}
		return fmt.Sprintf("%s/%s", u.baseURL, artifact)
	}
	if version != "" {
		return fmt.Sprintf("%s/%s/%s/versions/%s", u.baseURL, group, artifact, version)
	}
	return fmt.Sprintf("%s/%s/%s", u.baseURL, group, artifact)
}

func (u *URLs) Download(name, version string) string {
	if version == "" {
		return ""
	}
	group, artifact := ParseCoordinates(name)
	groupPath := strings.ReplaceAll(group, ".", "/")
	return fmt.Sprintf("https://repo.clojars.org/%s/%s/%s/%s-%s.jar", groupPath, artifact, version, artifact, version)
}

func (u *URLs) Documentation(name, version string) string {
	group, artifact := ParseCoordinates(name)
	if group == artifact {
		return fmt.Sprintf("https://cljdoc.org/d/%s/CURRENT", artifact)
	}
	return fmt.Sprintf("https://cljdoc.org/d/%s/%s/CURRENT", group, artifact)
}

func (u *URLs) PURL(name, version string) string {
	group, artifact := ParseCoordinates(name)
	if version != "" {
		return fmt.Sprintf("pkg:clojars/%s/%s@%s", group, artifact, version)
	}
	return fmt.Sprintf("pkg:clojars/%s/%s", group, artifact)
}
