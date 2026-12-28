# registries

Go library for fetching package metadata from registry APIs. Supports 30 ecosystems with a unified interface. Also provides sub-packages for HTTP client usage (`client/`), streaming artifact downloads (`fetch/`) and registry change feeds (`changes/`).

## Installation

```bash
go get github.com/git-pkgs/registries
```

## Usage with PURLs

The simplest way to use this library is with Package URLs (PURLs). Pass a PURL string and get back package metadata.

```go
package main

import (
    "context"
    "fmt"
    "log"

    "github.com/git-pkgs/registries"
    _ "github.com/git-pkgs/registries/all"
)

func main() {
    ctx := context.Background()

    // Fetch package info from a PURL
    pkg, err := registries.FetchPackageFromPURL(ctx, "pkg:cargo/serde@1.0.0", nil)
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(pkg.Name)       // serde
    fmt.Println(pkg.Repository) // https://github.com/serde-rs/serde
    fmt.Println(pkg.Licenses)   // MIT OR Apache-2.0
}
```

### PURL Functions

```go
// Fetch package metadata (works with or without version)
pkg, err := registries.FetchPackageFromPURL(ctx, "pkg:npm/lodash", nil)
pkg, err := registries.FetchPackageFromPURL(ctx, "pkg:npm/lodash@4.17.21", nil)

// Fetch specific version info (requires version in PURL)
version, err := registries.FetchVersionFromPURL(ctx, "pkg:cargo/serde@1.0.0", nil)
fmt.Println(version.PublishedAt)
fmt.Println(version.Licenses)

// Fetch dependencies for a version (requires version in PURL)
deps, err := registries.FetchDependenciesFromPURL(ctx, "pkg:npm/express@4.19.0", nil)
for _, d := range deps {
    fmt.Printf("%s %s\n", d.Name, d.Requirements)
}

// Fetch maintainers
maintainers, err := registries.FetchMaintainersFromPURL(ctx, "pkg:gem/rails", nil)
for _, m := range maintainers {
    fmt.Printf("%s <%s>\n", m.Login, m.Email)
}

// Fetch the registry-advertised latest version, with an active-release fallback
latest, err := registries.FetchLatestVersionFromPURL(ctx, "pkg:cargo/serde", nil)
fmt.Println(latest.Number)      // e.g., "1.0.197"
fmt.Println(latest.PublishedAt)

// Discover the attestation evidence a registry advertises, then fetch it.
// Nothing is verified; the bundles are returned as published.
refs, err := registries.DiscoverAttestationsFromPURL(ctx, "pkg:npm/sigstore@2.3.0", nil)
if errors.Is(err, registries.ErrAttestationsUnsupported) {
    // discovery is not implemented for this ecosystem
}
for _, ref := range refs {
    evidence, err := registries.FetchAttestation(ctx, ref, nil)
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(ref.Filename, ref.Kind, len(evidence.Bundles))
}

// Apply the same policy to versions fetched elsewhere
cargoPackage, err := registries.FetchPackageFromPURL(ctx, "pkg:cargo/serde", nil)
cargoRegistry, cargoName, _, err := registries.NewFromPURL("pkg:cargo/serde", nil)
cargoVersions, err := cargoRegistry.FetchVersions(ctx, cargoName)
latest = registries.SelectLatestVersion(cargoVersions, cargoRegistry.Ecosystem(), cargoPackage.LatestVersion)

// Parse a PURL to get the registry client
reg, name, version, err := registries.NewFromPURL("pkg:pypi/requests@2.31.0", nil)
// reg is a Registry for pypi
// name is "requests"
// version is "2.31.0"

// Parse a PURL to inspect its components
purl, err := registries.ParsePURL("pkg:maven/org.apache.commons/commons-lang3@3.12.0")
fmt.Println(purl.Type)      // maven
fmt.Println(purl.Namespace) // org.apache.commons
fmt.Println(purl.Name)      // commons-lang3
fmt.Println(purl.Version)   // 3.12.0
fmt.Println(purl.FullName()) // org.apache.commons:commons-lang3
```

### Bulk Operations

Fetch multiple packages in parallel (default concurrency: 15):

```go
purls := []string{
    "pkg:npm/lodash@4.17.21",
    "pkg:npm/express@4.19.0",
    "pkg:cargo/serde@1.0.0",
    "pkg:pypi/requests@2.31.0",
}

// Fetch all packages in parallel
packages := registries.BulkFetchPackages(ctx, purls, nil)
for purl, pkg := range packages {
    fmt.Printf("%s: %s\n", purl, pkg.Licenses)
}

// Fetch specific versions in parallel
versions := registries.BulkFetchVersions(ctx, purls, nil)
for purl, v := range versions {
    fmt.Printf("%s: published %s\n", purl, v.PublishedAt)
}

// Fetch latest versions in parallel
latest := registries.BulkFetchLatestVersions(ctx, purls, nil)
for purl, v := range latest {
    fmt.Printf("%s: latest is %s\n", purl, v.Number)
}

// Custom concurrency limit
packages = registries.BulkFetchPackagesWithConcurrency(ctx, purls, nil, 5)
```

### PURL Format Examples

| Ecosystem | PURL Example |
|-----------|-------------|
| Cargo | `pkg:cargo/serde@1.0.0` |
| npm | `pkg:npm/lodash@4.17.21` |
| npm (scoped) | `pkg:npm/%40babel/core@7.24.0` |
| PyPI | `pkg:pypi/requests@2.31.0` |
| Go | `pkg:golang/github.com/gorilla/mux@v1.8.0` |
| Maven | `pkg:maven/org.apache.commons/commons-lang3@3.12.0` |
| RubyGems | `pkg:gem/rails@7.1.0` |
| Terraform | `pkg:terraform/hashicorp/consul/aws@0.11.0` (module), `pkg:terraform/hashicorp/random@3.6.0` (provider) |
| GitHub Actions | `pkg:githubactions/actions/checkout@v4` |
| VS Code extension | `pkg:vscode-extension/redhat/vscode-yaml@1.15.0` |
| Arch Linux | `pkg:alpm/arch/pacman@7.1.0.r9.g54d9411-4?arch=x86_64&repository_url=https://geo.mirror.pkgbuild.com/core/os/x86_64/core.db` |
| Alpine | `pkg:apk/alpine/curl@8.22.0-r0?arch=x86_64&repository_url=https://dl-cdn.alpinelinux.org/alpine/v3.23/main/x86_64` |
| Debian | `pkg:deb/debian/curl@7.88.1-10+deb12u14?arch=amd64&distro=bookworm&repository_url=https://deb.debian.org/debian%3Fsuites%3Dbookworm%2Cbookworm-updates%26architectures%3Damd64` |
| RPM | `pkg:rpm/fedora/curl@8.15.0-4.fc43?arch=x86_64&distro=fedora-43&repository_url=https://dl.fedoraproject.org/pub/fedora/linux/releases/43/Everything/x86_64/os%3Fdistro%3Dfedora-43` |

## Direct Registry Usage

You can also create registry clients directly by ecosystem name.

```go
import (
    "github.com/git-pkgs/registries"
    _ "github.com/git-pkgs/registries/internal/cargo"
)

reg, err := registries.New("cargo", "", nil)
if err != nil {
    log.Fatal(err)
}

pkg, err := reg.FetchPackage(ctx, "serde")
versions, err := reg.FetchVersions(ctx, "serde")
deps, err := reg.FetchDependencies(ctx, "serde", "1.0.0")
maintainers, err := reg.FetchMaintainers(ctx, "serde")
```

Import all ecosystems at once:

```go
import _ "github.com/git-pkgs/registries/all"
```

## Supported Ecosystems

| Ecosystem | PURL Type | Default Registry |
|-----------|-----------|------------------|
| Cargo | `cargo` | https://crates.io |
| npm | `npm` | https://registry.npmjs.org |
| RubyGems | `gem` | https://rubygems.org |
| PyPI | `pypi` | https://pypi.org |
| Go | `golang` | https://proxy.golang.org |
| Maven | `maven` | https://repo1.maven.org/maven2 |
| NuGet | `nuget` | https://api.nuget.org/v3 |
| Packagist | `composer` | https://packagist.org |
| Hex | `hex` | https://hex.pm |
| Pub | `pub` | https://pub.dev |
| CocoaPods | `cocoapods` | https://trunk.cocoapods.org |
| Clojars | `clojars` | https://clojars.org |
| CPAN | `cpan` | https://fastapi.metacpan.org |
| Hackage | `hackage` | https://hackage.haskell.org |
| CRAN | `cran` | https://cran.r-project.org |
| Conda | `conda` | https://api.anaconda.org |
| Julia | `julia` | https://raw.githubusercontent.com/JuliaRegistries/General/master |
| Elm | `elm` | https://package.elm-lang.org |
| Dub | `dub` | https://code.dlang.org |
| LuaRocks | `luarocks` | https://luarocks.org |
| Nimble | `nimble` | https://nimble.directory |
| Haxelib | `haxelib` | https://lib.haxe.org |
| Helm | `helm` | URL required |
| Homebrew | `brew` | https://formulae.brew.sh |
| Deno | `deno` | https://cdn.deno.land |
| Terraform | `terraform` | https://registry.terraform.io |
| Swift | `swift` | URL required |
| Arch Linux | `alpm` | URL required |
| Alpine | `apk` | URL required |
| Debian | `deb` | URL required |
| RPM | `rpm` | URL required |
| OCI | `oci` | URL required |
| GitHub Actions | `githubactions` | https://api.github.com |
| VS Code extension | `vscode-extension` | https://open-vsx.org |
| APM | None | URL required |
| Chef Supermarket | None | https://supermarket.chef.io |
| Vagrant | None | https://vagrantcloud.com |

The Arch Linux URL is one pacman sync database, such as `https://geo.mirror.pkgbuild.com/core/os/x86_64/core.db`, which names the repository and architecture; the client doesn't pick either from a mirror root. It reads the database's tar compressed with gzip, zstd or xz, or uncompressed, telling them apart by their first bytes, and caps it at 1 GiB decompressed. A path that is absolute, climbs out with `..` or nests below a package's directory, a `NAME` or `VERSION` that disagrees with the directory name, or a `FILENAME` holding a path makes the whole database an error. Each version's artifact is its `FILENAME` beside the database, with `SHA256SUM` as integrity (`sha256-...`), `CSIZE` as size and the metadata `arch` (`x86_64`, `any`, …), so `URLs().Download` is empty and `fetch.Resolver` reads the database. Versions keep their epoch and package release (`1:1.4-1`) and compare with the `alpm` scheme. `DEPENDS` are runtime dependencies and `OPTDEPENDS` optional ones, without their descriptions. A name another package provides, such as `libcurl.so=4-64`, is listed as that package, the first by name of those whose provided version meets the constraint; one nothing in the database satisfies is kept as written. Make, check, conflict, replace and provide relations, groups, the base package and the packager are in the version's metadata. `FetchMaintainers` reads `PACKAGER`, splitting `Name <email>`. Through a PURL, the `arch` namespace is kept as `Package.Namespace`.

The Alpine URL is one repository architecture directory, such as `https://dl-cdn.alpinelinux.org/alpine/v3.23/main/x86_64`, or the exact URL of an `APKINDEX.tar.gz` or `*.adb` index. The client doesn't pick a release, component or architecture from a mirror root. For a directory it reads the v3 `Packages.adb`, or the v2 `APKINDEX.tar.gz` when there is no v3 index. Signatures are not verified. Packages are beside the index unless a v3 index has a `pkgname-spec`, which is resolved as in apk-tools: from the parent of the architecture directory, or from the index's own directory for an exact index URL. An exact URL inside an architecture directory that the spec starts with also uses the parent. `URLs().Download` doesn't fetch the index, so until one is loaded it assumes packages are beside it. For an exact `*.adb` URL it returns an empty string until then. The URL in a version's artifacts always follows the index. Package hashes are in the version metadata as `checksum_algorithm`, `checksum_hex` and `checksum_covers`. They cover a package's control section or metadata, not the whole file, so `Integrity` is empty.

The Debian URL is an archive root with the suites, components and architectures to read as query parameters, which archives don't use: `https://deb.debian.org/debian?suites=bookworm,bookworm-updates&components=main&architectures=amd64`. `components` defaults to `main`. An archive under another root, such as `https://deb.debian.org/debian-security` with suite `bookworm-security`, is a registry of its own. The client reads `dists/<suite>/InRelease`, falling back to `Release`, and checks each `Packages` index against its SHA256 there; without a keyring (below), a suite with neither is read unchecked. It tries `Packages.xz`, `Packages.gz` and `Packages` in that order, of those the Release lists, and decodes them as a stream. Signatures are checked only for an archive given a keyring with `registries.WithDebianKeyring(archiveURL, keyring)`, a binary OpenPGP keyring such as `/usr/share/keyrings/debian-archive-keyring.gpg`, or one or more armored blocks: `InRelease` must then be clearsigned by one of its keys, a `Release` without `InRelease` needs a valid `Release.gpg`, and a suite with neither, or with a signed Release that lists no SHA256 sums or whose `Valid-Until` has passed, is refused. Of several signatures, one that verifies is enough, as in apt. Only the signed text is read. Without a keyring, nothing is verified, so the SHA256 checks only catch indexes that don't match the Release served with them. Each artifact records `arch` and `distro`, the suite's codename without `-updates` or `-security`, for the `arch` and `distro` PURL qualifiers. Versions keep their epoch (`1:9.2p1-2+deb12u3`) and compare with the `deb` scheme. `fetch.Resolver` also takes a `distro` given as the release, as trivy and syft write it (`debian-12`, `debian-12.4`, `ubuntu-22.04`), and a version without its epoch, or with trivy's `epoch` qualifier; a number listed with two epochs needs the epoch, and is otherwise refused with `fetch.ErrAmbiguousVersion`. Source packages (`architectures=source`) are not supported. In a PURL, `repository_url` is this whole URL, query included, so its `?`, `=`, `&` and `,` are percent-encoded.

`https://snapshot.debian.org?architectures=amd64` reads [snapshot.debian.org](https://snapshot.debian.org)'s API instead of an archive's indexes, so it finds versions that have left the archive; it takes architectures but no suites or components. It is Debian only, and nothing falls back to it when a version is missing from another archive. `FetchVersions` lists a binary package's versions without artifacts, since each version's files take another request; `FetchArtifacts` (or `FetchVersion`) lists them for one version, and `fetch.Resolver` does that for the version it picks. An artifact's URL is `https://snapshot.debian.org/file/<sha1>` and its integrity is that `sha1-` hash, which snapshot.debian.org names the file by, not a SHA256 checked against a signed index. Artifacts record `arch`, the `archive` the file was first seen in (`debian`, `debian-security`, …) and `first_seen`, but no `distro`. `FetchDependencies` and `FetchMaintainers` return errors wrapping `errors.ErrUnsupported`, since the API lists neither. A dated archive under it, such as `https://snapshot.debian.org/archive/debian/20240101T000000Z?suites=bookworm&architectures=amd64`, is an ordinary archive.

The RPM URL is one repository, the directory that holds `repodata/`, such as `https://dl.fedoraproject.org/pub/fedora/linux/releases/43/Everything/x86_64/os`. The client doesn't pick a release, variant or architecture from a mirror root, and doesn't follow mirror lists or metalinks. It reads `repodata/repomd.xml`, follows its `primary` entry, checks that file against the checksum and size listed there, and decodes `.zst`, `.xz`, `.gz` or plain XML as a stream. Repository metadata doesn't name its distribution, so the `distro` to record on artifacts is given as a query parameter: `.../x86_64/os?distro=fedora-43`. Each artifact records `arch`, `epoch` and that `distro`, with the package's own checksum as integrity (`sha256-...`). The version number is `version-release`, as in the `rpm` PURL type, where the epoch is a qualifier; versions are ordered by epoch, version and release. Dependencies are the requirements that name packages, leaving out file paths, sonames and capabilities in parentheses such as `rpmlib(...)`; a constraint on a package is listed once per distinct constraint. A virtual capability such as `webserver` can't be told from a package name and is listed as one. In a PURL, `repository_url` is the whole URL, `distro` parameter included, so its `?` and `=` are percent-encoded.

The RPM URL can also be an apt-rpm repository, as ALT Linux publishes them: the directory that holds `base/`, such as `https://mirror.yandex.ru/altlinux/p10/branch/x86_64`. When `repodata/repomd.xml` is not found, the client reads `base/release` and the `base/pkglist.<component>.xz` of every component listed there, and checks each against its BLAKE2b checksum, or MD5 for the older branches that list nothing else. These indexes leave out the license and URL of a package, so `FetchPackage` and `FetchVersions` read them from the header at the start of the package file, without downloading the rest of it. The integrity of an artifact is `blake2b-<hex>`, or `md5-<hex>` on the older branches that list only MD5.

The OCI URL names one repository on a registry that implements the [OCI Distribution Specification](https://github.com/opencontainers/distribution-spec), with or without a scheme (`https` is assumed): `ghcr.io/acme/widget`, `https://registry.example.com:5000/team/app` or `docker.io/library/alpine`, which is read from `registry-1.docker.io`. There is no default registry. This is an `oci` PURL's `repository_url`. The PURL's name is the repository's last segment. `FetchVersions` lists the tags (following `Link` pagination), resolves each tag to a digest with a `HEAD` request, then fetches each distinct manifest once by digest. Docker Hub does not count a `HEAD` as a pull, so a listing costs one pull per distinct manifest rather than one per tag. A registry that sends no `Docker-Content-Digest` on `HEAD` gets a `GET` by tag instead. Manifest requests ask for OCI image manifests and indexes and Docker schema 2 manifests and manifest lists. A manifest served under another media type, or declaring a different one, is refused, as are bytes that don't match `Docker-Content-Digest` or the digest they were requested by; a registry that omits the header has the digest computed from the bytes. A version is a manifest digest (`sha256:...`), with `Integrity` in `sha256-<base64>` form. Tags are mutable aliases, so tags that resolve to one digest are one version listing every tag in its `tags` metadata. No tag is chosen as `LatestVersion`. A version's metadata keeps the media type, artifact type, annotations, subject, config and layer descriptors, plus an index's platform manifests, so Helm charts and other artifacts are read like images. `org.opencontainers.image.created` becomes `PublishedAt` and `licenses` the version's `Licenses`; the package takes the description, source, URL, licenses and authors annotations that all its versions agree on. `FetchVersion` takes a digest, or a tag for the version it points at now. `FetchDependencies` returns none, since descriptors link content rather than declare dependencies. `FetchMaintainers` returns the agreed authors annotation as one unstructured name. A `401` with a Bearer challenge is answered with a pull token from its realm; a Basic one is answered with credentials. Credentials for a private registry are set per host with `registries.WithOCICredentials("ghcr.io", username, token)`. They are sent only when the registry is HTTPS or a loopback address such as `http://localhost:5000`; a remote plain HTTP registry gets anonymous token requests only, since its challenge could be rewritten on the way. A challenge that comes from another host after a redirect is not answered. While credentials are attached, a redirect to another scheme, host or port is refused. They never appear in metadata. A token service outage or other HTTP failure wraps `registries.ErrTokenService`, so its `404` is never read as a missing tag. A token service `401` or `403`, or a response with no token, is an authorization failure instead and does not wrap `ErrTokenService`. A registry `HEAD` that names a digest gone by the time of the `GET` falls back to a `GET` by tag. Manifests over 4 MiB are refused, as are descriptors without a media type, digest or size. `FetchVersions` returns `registries.ErrTooLarge` for a repository with more than 1,000 distinct tags or more than 64 MiB of manifest documents. `FetchPackage` and `FetchMaintainers` use the same listing, so the limits apply to them too. `FetchVersion` looks up a known tag or digest without listing the repository.

GitHub Actions are git repositories, so `FetchPackage` reads `/repos/{owner}/{repo}` and `FetchVersions` lists tags from the GitHub REST API. Unauthenticated requests are limited to 60 per hour. A subdirectory action such as `pkg:githubactions/github/codeql-action/init@v3` resolves to the `github/codeql-action` repository. `URLs().Download` returns the `/archive/{ref}.tar.gz` source tarball for any tag, branch or commit SHA. GitHub doesn't guarantee these tarballs are byte-stable, so versions carry no `Integrity`. Dependencies and maintainers return an error wrapping `errors.ErrUnsupported`. For GitHub Enterprise Server, pass the `/api/v3` API root as the base URL.

The Terraform URL is a module and provider registry, such as `https://registry.opentofu.org`. The client reads the registry's service discovery document, `/.well-known/terraform.json` on its host, once, and sends module and provider requests to the `modules.v1` and `providers.v1` URLs it names. A registry that has no document (a 4xx other than 429, or a body that isn't JSON), or no entry for a service, is read at `{URL}/v1/modules/` and `{URL}/v1/providers/`, and registry.terraform.io is always read there without asking. `URLs().Download` builds a module's download URL from the base URL without reading the document.

VS Code extensions are read from [Open VSX](https://open-vsx.org), or from a self-hosted Open VSX server given as the base URL. The purl spec makes the Visual Studio Marketplace the default for `vscode-extension`, but the client has no Marketplace support, so a PURL without `repository_url` also resolves to Open VSX. `URLs().PURL` always adds the registry as `repository_url`. Names are `publisher/name` or VS Code's `publisher.name`. An extension can publish a separate build for each target platform, such as `linux-x64` or `darwin-arm64`. Each version from `FetchVersions` and `FetchVersion` carries one artifact per build, with `platform`, `signature` (the `.sigzip`) and `sha256` (the URL of the checksum file) in its metadata. `URLs().Download` returns the universal build, which a version built only for specific platforms doesn't have; the `platform` qualifier, as in `pkg:vscode-extension/muhammad-sammy/csharp@2.160.9?platform=linux-x64`, makes `fetch.Resolver` pick the build for that platform, or the universal one when there is none. `FetchDependencies` lists both the extensions a version depends on and the ones it bundles as an extension pack. `FetchMaintainers` returns the user who published the latest version.

### Swift registries

Swift lookups require an explicit registry URL and a registry identity:

```go
reg, err := registries.New("swift", "https://registry.example.com", nil)
// Handle err before using reg.
pkg, err := reg.FetchPackage(ctx, "scope.package-name")
versions, err := reg.FetchVersions(ctx, "scope.package-name")
```

Import `registries/all` to register the adapter. Identities are case-insensitive.
Source coordinates such as `github.com/owner/repo` are rejected; the adapter does
not infer registry identities from repository names. `URLs().PURL` returns
registry PURLs such as `pkg:swift/scope/package-name@1.0.0`. PURL-based lookups
require a `repository_url` qualifier with the registry URL. Swift source-based
PURLs cannot drive these lookups.

`FetchPackage` reads metadata from the release named by the registry's
`latest-version` link, falling back to the highest available stable release and
then the highest prerelease. Pagination and release metadata URLs must stay on
the registry's origin.
`FetchVersions` follows pagination and fetches each available release
for its publication time, source archive URL and SHA256 checksum. A release
reported with a protocol `problem` is returned as `retracted`, with the problem
retained in its metadata. Other fetch or decoding failures return an error rather
than a partial version list.

Release metadata retains fields such as `licenseURL`, `author` and
`repositoryURLs`. A license URL is not converted into an SPDX expression, and an
author is not treated as a maintainer. Original publication time takes precedence
over registry publication time. Archive signatures are retained in artifact
metadata but are not verified.

`FetchDependencies` and `FetchMaintainers` return errors wrapping
`errors.ErrUnsupported`. The registry protocol supplies executable Swift
manifests rather than structured dependency data, and has no maintainer endpoint.
The adapter does not execute Swift or download archives. Authentication can be
provided through the shared client's HTTP transport.

### APM registries

[APM](https://github.com/microsoft/apm) registry lookups use its experimental
registry API and require an explicit registry URL. Package IDs are `owner/repo`:

```go
reg, err := registries.New("apm", "https://registry.example.com/api/apm", nil)
// Handle err before using reg.
versions, err := reg.FetchVersions(ctx, "acme/web-skills")
```

`FetchVersions` reads `GET /v1/packages/{owner}/{repo}/versions` and returns
versions newest first by `published_at`. Each version's `digest` becomes its
`Integrity`, and its single artifact points at
`/v1/packages/{owner}/{repo}/versions/{version}/download`. Malformed digests,
timestamps or duplicate versions return an error. In a longer ID such as
`group/subgroup/repo`, every segment before the last forms the owner, which is
sent as one percent-encoded segment as APM's client does.

`FetchPackage` reports the name, the owner as `Namespace` and the newest version.
An `owner/repo` ID does not establish a GitHub source, so `Repository` stays
empty and `URLs().PURL` returns an empty string. `FetchDependencies` and
`FetchMaintainers` return errors wrapping `errors.ErrUnsupported`. MCP server
discovery uses a separate API and is not covered. Authentication can be provided
through the shared client's HTTP transport.

### Chef Supermarket

Chef cookbooks are read from [Supermarket](https://supermarket.chef.io), or
from a private Supermarket server given as the base URL. Package URL has no Chef
type yet, so the ecosystem is named `chef` and `URLs().PURL` returns an empty
string:

```go
reg, err := registries.New("chef", "", nil)
// Handle err before using reg.
versions, err := reg.FetchVersions(ctx, "nginx")
```

`FetchPackage` reads `/api/v1/cookbooks/{name}` for the description, source URL,
latest version and owner. Its category, issues URL, timestamps, deprecation,
replacement cookbook, adoption flag and download, follower and collaborator
counts go in the package metadata. `FetchVersions` lists the version URLs that
document returns, newest first, then reads each version document for its
license, publication time, tarball size, download URL and supported platforms.
Version strings are kept exactly as published. The client follows the version
URLs the server lists instead of building routes from version numbers. Those
URLs must stay on the registry's origin or the one that served the listing, as
must any redirect from them. A listed version whose document returns 404, such as
one published with a trailing newline, is returned with its number alone. Any
other failure, such as a server error or a malformed document, fails the whole
call. Every version of a deprecated cookbook is `deprecated`. `FetchVersion`
reads the listed URL that names the version. A URL that names it another way,
such as `1_0_0`, which Supermarket reads as `1.0.0`, is matched by the version
its document publishes.

`FetchDependencies` reads `/universe`, Supermarket's whole dependency graph,
once per registry and keeps it, so walking a dependency tree costs one large
request. Its body is limited by the client's `MaxStreamSize`: a larger one fails
with `ErrResponseTooLarge` and a truncated one fails to decode, so a partial
graph is never kept. Concurrent calls share one download and its error, unless
the call downloading it gave up. A call waiting on it returns when its own
context ends. A failed read is retried on the next call. A cookbook or version
missing from the cached universe, such as one published after it was read, is
looked up through its version document instead. Package and version
metadata always come from the cookbook and version documents, never the
universe. All dependencies are runtime ones. `FetchMaintainers` returns the
cookbook's owner. Authentication for a private server can be provided through
the shared client's HTTP transport, which also carries it through redirects.

### Vagrant

Vagrant boxes are read from [Vagrant Cloud](https://vagrantcloud.com), a
compatible server or the exact URL of one box's catalog. Package URL has no
Vagrant type yet, so the ecosystem is named `vagrant` and `URLs().PURL` returns
an empty string:

```go
reg, err := registries.New("vagrant", "", nil)
// Handle err before using reg.
versions, err := reg.FetchVersions(ctx, "bento/ubuntu-24.04")

// A self-hosted catalog, which describes one box.
reg, err = registries.New("vagrant", "https://example.com/boxes/base/metadata.json", nil)
```

A base URL with a path or query is read as a catalog, whatever its extension. A
server under a path needs a trailing slash, such as
`https://example.com/vagrant/`. On a server, names are `owner/box`: the client
reads `/api/v2/box/{owner}/{box}` and falls back to
`/api/v2/vagrant/{owner}/{box}` on a 404. The name asked for must be the one an
exact catalog gives. Catalogs have no timestamps, so `PublishedAt` is zero for
them.

Versions are ordered newest first, compared as Vagrant does. Revoked ones are
`yanked`, any other inactive one has the server's status, such as `unreleased`.
The original status is also in `Metadata["status"]`. `LatestVersion` is the
highest active version. `Metadata["providers"]` lists every provider and
architecture with its URL and checksum. An architecture the server leaves out is
`unknown`. `Integrity` and `Artifacts` are set only for a version with a single
provider entry, because the client can't tell which of several is wanted. For
the others `fetch.Resolver` returns `ErrNoDownloadURL` and callers choose from the
metadata.

Boxes have no dependencies or maintainers. Pass an access token through the
shared client's HTTP transport. Redirects are followed to any host and the
transport runs for each of them, so it must add the token only to requests for
hosts trusted with it. User info and `access_token` parameters are removed from
the URLs and errors the client returns.

## Types

### Package

```go
type Package struct {
    Name          string
    Description   string
    Homepage      string
    Repository    string
    Licenses      string
    Keywords      []string
    Namespace     string         // @scope for npm, groupId for maven
    LatestVersion string         // latest version (populated by some registries)
    Metadata      map[string]any // registry-specific data
    Maintainers   []Maintainer   // populated when the package endpoint includes them
    FundingLinks  []string       // funding or sponsorship URLs
}
```

Some registries (npm, pub, deno, conda) populate `LatestVersion` directly. For others, use `FetchLatestVersionFromPURL`.

`Maintainers` is filled in by npm and hex, whose package endpoints already return maintainer data. Other registries leave it nil; use `FetchMaintainers` for those. `FundingLinks` is filled in from npm `funding`, RubyGems `funding_uri`, Hex links and PyPI `project_urls` whose labels mention funding, sponsoring or donating.

### Version

```go
type Version struct {
    Number      string
    PublishedAt time.Time
    Licenses    string
    Integrity   string        // sha256-..., sha512-...
    Status      VersionStatus // "", "yanked", "deprecated", "retracted", or a registry's own such as "unreleased"
    Metadata    map[string]any
}
```

### Dependency

```go
type Dependency struct {
    Name         string
    Requirements string
    Scope        Scope // runtime, development, test, build, optional
    Optional     bool
}
```

### Maintainer

```go
type Maintainer struct {
    UUID  string
    Login string
    Name  string
    Email string
    URL   string
    Role  string
}
```

## URL Builder

Each registry can generate URLs for packages:

```go
reg, _, _, _ := registries.NewFromPURL("pkg:cargo/serde@1.0.0", nil)
urls := reg.URLs()

urls.Registry("serde", "1.0.0")      // https://crates.io/crates/serde/1.0.0
urls.Download("serde", "1.0.0")      // https://static.crates.io/crates/serde/serde-1.0.0.crate
urls.Documentation("serde", "1.0.0") // https://docs.rs/serde/1.0.0
urls.PURL("serde", "1.0.0")          // pkg:cargo/serde@1.0.0
```

`BuildURLs` collects all non-empty URLs into a map:

```go
allURLs := registries.BuildURLs(urls, "serde", "1.0.0")
// map[string]string{
//   "registry": "https://crates.io/crates/serde/1.0.0",
//   "download": "https://static.crates.io/crates/serde/serde-1.0.0.crate",
//   "docs":     "https://docs.rs/serde/1.0.0",
//   "purl":     "pkg:cargo/serde@1.0.0",
// }
```

## Error Handling

```go
pkg, err := registries.FetchPackageFromPURL(ctx, "pkg:cargo/nonexistent", nil)
if err != nil {
    var notFound *registries.NotFoundError
    if errors.As(err, &notFound) {
        fmt.Printf("Package %s not found in %s\n", notFound.Name, notFound.Ecosystem)
    }
}
```

## HTTP Client (`client/`)

The `client` sub-package provides an HTTP client with retry logic, error types, and URL building. You can use it through the top-level `registries` package or import it directly.

The default client includes:

- 30 second timeout
- 5 retries with exponential backoff (50ms base, 10% jitter)
- Automatic retry on 429 without a usable Retry-After and on 5xx responses
- Buffered response bodies limited to 10 MiB and streamed bodies to 512 MiB; a larger body fails with `ErrResponseTooLarge` (change with `WithMaxResponseSize` and `WithMaxStreamSize`)

Custom client via the top-level package:

```go
c := registries.NewClient(
    registries.WithTimeout(60 * time.Second),
    registries.WithMaxRetries(3),
)
pkg, err := registries.FetchPackageFromPURL(ctx, "pkg:npm/lodash", c)
```

Or import the sub-package directly:

```go
import "github.com/git-pkgs/registries/client"

c := client.NewClient(
    client.WithTimeout(60 * time.Second),
    client.WithMaxRetries(3),
)

// JSON decoding
var data map[string]any
err := c.GetJSON(ctx, "https://registry.npmjs.org/lodash", &data)

// Raw body
body, err := c.GetBody(ctx, "https://crates.io/api/v1/crates/serde")

// Streamed JSON, for documents too large to buffer
err = c.StreamJSON(ctx, "https://registry.npmjs.org/renovate", func(dec *json.Decoder) error {
    return dec.Decode(&data)
})

// HEAD request
statusCode, err := c.Head(ctx, "https://registry.npmjs.org/lodash")
```

`client.NewRateLimitGate(transport)` optionally holds requests by host after a
429, or a 503 with Retry-After. The first response passes through; later requests
fail locally with `*client.HeldError`, matching `client.ErrUpstreamHeld`.
`Held(url)` supports prechecks and `Holds()` reports active holds. Share one gate
between metadata and artifact HTTP clients to apply the same holds to both.

The gate accepts delay seconds and HTTP dates, caps header delays at one hour,
and doubles missing or unusable delays from one minute up to fifteen minutes.
`OnHold` and `OnRelease` callbacks support caller-owned logging and metrics;
configure them before concurrent use. Metadata clients return held errors and
429 responses with usable Retry-After immediately. `RateLimitError.RetryAfter`
reports seconds, rounded up for HTTP dates and capped to fit a 32-bit integer.

## Artifact Downloads (`fetch/`)

The `fetch` sub-package provides streaming artifact downloads with retry, circuit breaking, DNS caching, and URL resolution.

Under TinyGo, pass a host-compatible `*http.Client` through `fetch.WithHTTPClient`; the default fetch transport returns `errors.ErrUnsupported`. Registry API clients also accept a supplied client through `registries.WithHTTPClient`. The host must enforce address and redirect restrictions. `safehttp.New` and `WithSafeHTTP` return clients whose requests fail with `errors.ErrUnsupported`, since TinyGo transports bypass their dial-time address checks. The standalone IP-checking functions remain available. Native Go retains DNS caching and transport protection.

### Fetching artifacts

```go
import "github.com/git-pkgs/registries/fetch"

f := fetch.NewFetcher(
    fetch.WithMaxRetries(3),
    fetch.WithBaseDelay(500 * time.Millisecond),
    fetch.WithUserAgent("my-app/1.0"),
)

artifact, err := f.Fetch(ctx, "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz")
if err != nil {
    log.Fatal(err)
}
defer artifact.Body.Close()

// artifact.Body is an io.ReadCloser
// artifact.Size is the content length (-1 if unknown)
// artifact.ContentType and artifact.ETag are also available
io.Copy(dst, artifact.Body)
```

The fetcher uses DNS caching (5-minute refresh), connection pooling, and a 5-minute timeout suited for large artifacts. It retries on rate limits and server errors with exponential backoff and jitter.

Use `fetch.WithMaxArtifactSize(bytes)` to reject oversized declared bodies before
reading and enforce the same limit while streaming unknown-length bodies. Errors
match `fetch.ErrArtifactTooLarge`. Bodies exactly at the limit are accepted;
detecting overflow consumes at most one extra byte. Zero or negative limits leave
downloads unlimited. The option also covers observed fetches: rejected bodies
never produce a completed observation or content digests. HEAD requests still
report the upstream size, and size rejections do not trip the circuit breaker.

### Observing artifact responses

Use `FetchObserved` when the response metadata and downloaded content digests need to be retained:

```go
artifact, err := f.FetchObserved(ctx, url)
if err != nil {
    log.Fatal(err)
}
defer artifact.Body.Close()

if _, err := io.Copy(dst, artifact.Body); err != nil {
    log.Fatal(err)
}
if !artifact.Observation.Complete {
    log.Fatal("artifact body did not reach EOF")
}

sharedArtifact, err := artifact.Observation.Artifact(
    "pkg:npm/lodash@4.17.21",
    "lodash-4.17.21.tgz",
)
if err != nil {
    log.Fatal(err)
}

fmt.Println(artifact.Observation.RequestedURL)
fmt.Println(artifact.Observation.FinalURL)
fmt.Println(artifact.Observation.ByteCount)
fmt.Println(artifact.Observation.Digests["sha256"])
fmt.Println(sharedArtifact.PURL)
fmt.Println(sharedArtifact.Digest)
```

The observation includes the time to receive the final response headers, status, declared size, media type, and an allow-list of response headers: `Accept-Ranges`, `Cache-Control`, `Content-Disposition`, `Content-Encoding`, `Content-Length`, `Content-Range`, `Digest`, `ETag`, `Expires`, and `Last-Modified`. SHA-256 and SHA-512 digests use lowercase hexadecimal encoding. Byte counts and digests remain unset until the stream reaches EOF, so a partial download cannot appear complete. Request and authentication headers are not copied into the observation.

After EOF, `FetchObservation.Artifact` converts the SHA-256 digest, byte count, and media type into an `artifacts.Artifact`. The caller supplies the package URL and filename. The conversion rejects incomplete observations and missing or malformed SHA-256 digests.

### Per-request headers

Use `FetchWithHeaders` to pass HTTP headers for a single request. This is useful when the auth token varies per request or is obtained dynamically (e.g. Docker Hub token exchange):

```go
headers := http.Header{"Authorization": {"Bearer " + token}}
artifact, err := f.FetchWithHeaders(ctx, url, headers)
```

### Authentication

For static credentials that apply to all requests matching a URL pattern, pass a function at construction time:

```go
f := fetch.NewFetcher(
    fetch.WithAuthFunc(func(url string) (string, string) {
        if strings.Contains(url, "npm.pkg.github.com") {
            return "Authorization", "Bearer " + token
        }
        return "", ""
    }),
)
```

When both `WithAuthFunc` and `FetchWithHeaders` set the same header, `WithAuthFunc` takes precedence.

### Circuit breaker

Wrap a fetcher with per-host circuit breakers to avoid hammering a failing registry. The breaker trips once 5 failures land inside its rolling 10 second failure window, then retries with exponential backoff (30s initial, 5min max). While it is open, one request per backoff interval is let through as a probe and the rest fail with `ErrUpstreamDown` without contacting the registry; a probe that succeeds closes the breaker again. Retries never give up, so a breaker recovers no matter how long the registry stayed down.

A registry that answers is up, whatever it answered: a 4xx response such as a 404, a 403 policy denial or a 409 does not count as a failure, so a run of refused downloads cannot open the breaker. Only transport errors, rate limiting and 5xx responses count.

```go
f := fetch.NewFetcher()
cbf := fetch.NewCircuitBreakerFetcher(f)

// Same interface as Fetcher
artifact, err := cbf.Fetch(ctx, url)

// Check breaker states for health monitoring
states := cbf.GetBreakerState()
// map[string]string{"registry.npmjs.org": "closed", "crates.io": "open"}
```

### URL resolution

The resolver maps ecosystem/name/version to download URLs and filenames. It uses each registry's `URLBuilder` when available, and falls back to hardcoded URL patterns for common ecosystems (npm, cargo, gem, golang, hex, pub, maven, nuget). For ecosystems with dynamic URLs (like PyPI), it fetches version metadata to find the download link.

```go
resolver := fetch.NewResolver()

// Register a registry for URL building and metadata fallback
reg, _ := registries.New("cargo", "", nil)
resolver.RegisterRegistry(reg)

info, err := resolver.Resolve(ctx, "cargo", "serde", "1.0.0")
// info.URL      = "https://static.crates.io/crates/serde/serde-1.0.0.crate"
// info.Filename = "serde-1.0.0.crate"
// info.Integrity may be populated for metadata-resolved URLs
```

When a version has several files, `ResolveWithOptions` picks one by PURL qualifiers. `arch`, `distro`, `subdir`, `build` and `platform` are matched against artifact metadata, and an artifact that doesn't record a qualifier isn't ruled out by it. An artifact whose `platform` is `universal` matches any requested platform, after one built for that platform. When a registry lists no artifacts for the version, or doesn't list the version, the URL from `URLs().Download` is returned. `repository_url` and `channel` are ignored: register a registry for that URL instead.

```go
info, err := resolver.ResolveWithOptions(ctx, "conda", "zlib", "1.3.1", fetch.ResolveOptions{
	Qualifiers: map[string]string{"subdir": "osx-arm64"},
})
```

The resolver also works without a registered registry for ecosystems with predictable URL patterns:

```go
resolver := fetch.NewResolver()
info, _ := resolver.Resolve(ctx, "npm", "lodash", "4.17.21")
// info.URL = "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz"
```

`WithBaseURLs` points those patterns at a mirror instead of the public host. Ecosystems left out of the map keep their defaults:

```go
resolver := fetch.NewResolver(fetch.WithBaseURLs(map[string]string{
	"npm":   "https://npm.mycompany.com",
	"cargo": "https://crates.mycompany.com/crates",
}))
```

Download URLs taken from registry metadata must use https, and their host must not resolve to a loopback, private, link-local or other internal address. `WithAddressPolicy` relaxes that with the same `safehttp.Options` as the client that downloads them, for example when a private Composer repository points at an internal GitLab:

```go
opts := safehttp.Options{AllowPrivateHosts: []string{"gitlab.internal"}}
resolver := fetch.NewResolver(fetch.WithAddressPolicy(opts))
client := safehttp.New(nil, opts)
```

## Change Feeds (`changes/`)

Some registries publish a feed of the packages that changed since a given point. `changes` reads them for npm (`replicate.npmjs.com`) and Packagist (`metadata/changes.json`), so a cache or mirror can refresh just those packages.

Feeds are stateless: the caller keeps the cursor, and moves on to the one `Changes` returns only after acting on the changes, so a failure leaves them to be read again. A `Cursor` is a string and can be stored across restarts.

```go
feed := changes.NewNPM() // or changes.NewPackagist(changes.WithURL(...))

cursor, err := feed.Start(ctx)
// later, repeatedly:
c, next, err := feed.Changes(ctx, cursor)
if err != nil {
    return err // cursor stays where it was
}
if c.All {
    // the feed lost track; treat every package as changed
}
refresh(c.Names)
cursor = next
```

Both take `changes.WithClient` for a configured `*client.Client` and `changes.WithURL` for a registry other than the public one. Packagist names the metadata files that changed (`vendor/pkg`, `vendor/pkg~dev`); a deleted package is reported as both.

## Repository Indexes (`repoindex/`)

`repoindex` reads the top-level index of a Debian or RPM repository from bytes the caller already has. It fetches nothing, so a cache or mirror keeps its own compression preference and cache lifetime while using the same parsing as the `deb` and `rpm` registry clients.

```go
rel, err := repoindex.ParseDebianRelease(inRelease) // Release or InRelease; the signature is not checked
for _, f := range rel.SHA256 {
    fmt.Println(f.Path, f.SHA256, f.Size)
}
entry, ok := rel.File("main/binary-amd64/Packages.xz")

md, err := repoindex.ParseRepomd(repomdXML)
primary, ok := md.ByType("primary")
listed, ok := md.ByHref("repodata/abcd-filelists.xml.zst")
fmt.Println(listed.Type, listed.ChecksumType, listed.Checksum)
```

`RepomdData.Href` is returned as written: check that it stays inside the repository before fetching it.

## Private Registries

PURLs with a `repository_url` qualifier automatically use that URL:

```go
// This queries https://npm.mycompany.com instead of npmjs.org
purl := "pkg:npm/%40mycompany/utils@1.0.0?repository_url=https://npm.mycompany.com"
pkg, err := registries.FetchPackageFromPURL(ctx, purl, nil)

// Works with all PURL functions
versions := registries.BulkFetchPackages(ctx, []string{
    "pkg:npm/lodash@4.17.21",                                              // public
    "pkg:npm/%40internal/lib@1.0.0?repository_url=https://npm.internal",   // private
}, nil)
```

Or create a registry directly:

```go
reg, err := registries.New("npm", "https://npm.pkg.github.com", client)
```

### Limitations

The library makes direct HTTP requests to registry APIs. It doesn't read package manager config files (`.npmrc`, `.pypirc`, `pip.conf`, etc.) for registry URLs or credentials. To use a private registry, you must either:

1. Include the `repository_url` qualifier in the PURL
2. Pass the URL explicitly when creating a registry client

Authentication for private registries isn't currently supported, except for OCI registries through `registries.WithOCICredentials`. Unauthenticated endpoints work, but other registries requiring tokens or credentials will fail.

## License

[MIT](LICENSE).
