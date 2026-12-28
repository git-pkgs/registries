# Ecosystem-Specific Notes

Each registry has unique API patterns and data formats. This documents the quirks.

## npm

**API:** `https://registry.npmjs.org/{name}`

**Scoped Packages:** Names like `@babel/core` use URL encoding: `@babel%2Fcore`

```go
func encodePackageName(name string) string {
    if strings.HasPrefix(name, "@") {
        return strings.Replace(name, "/", "%2F", 1)
    }
    return name
}
```

**Single Endpoint:** One request returns package info, all versions, and dependencies. No need for separate version fetches.

**Timestamps:** Version publish times are in the `time` object, keyed by version number.

## PyPI

**API:** `https://pypi.org/pypi/{name}/json`

**Name Normalization:** PEP 503 requires normalizing names:
- Lowercase
- Replace `_`, `.`, `-` with `-`
- Collapse consecutive `-`

```go
func normalizeName(name string) string {
    name = strings.ToLower(name)
    name = strings.Map(func(r rune) rune {
        if r == '_' || r == '.' {
            return '-'
        }
        return r
    }, name)
    // Collapse consecutive dashes
    for strings.Contains(name, "--") {
        name = strings.ReplaceAll(name, "--", "-")
    }
    return name
}
```

`typing-extensions`, `typing_extensions`, and `Typing-Extensions` all resolve to the same package.

**Classifiers:** License info may be in classifiers array rather than `license` field.

## Cargo

**API:** `https://crates.io/api/v1/crates/{name}`

**Clean API:** Returns structured JSON with crate info and versions array.

**Dependencies:** Requires separate request to `/versions/{id}/dependencies`.

**Yanked Versions:** Indicated by `yanked: true` in version object.

## Go

**API:** `https://proxy.golang.org/{module}/@v/list`

**Module Path Encoding:** Capital letters become `!` + lowercase:

```go
func encodePath(path string) string {
    var buf strings.Builder
    for _, r := range path {
        if 'A' <= r && r <= 'Z' {
            buf.WriteByte('!')
            buf.WriteRune(r + 32) // lowercase
        } else {
            buf.WriteRune(r)
        }
    }
    return buf.String()
}
```

`github.com/Azure/go-sdk` becomes `github.com/!azure/go-sdk`

**Module Info:** Fetch `/@v/{version}.info` for timestamp, `/@v/{version}.mod` for dependencies.

**Retracted Versions:** Indicated in go.mod with `retract` directive.

## Maven

**API:** `https://repo1.maven.org/maven2/{groupPath}/{artifactId}/maven-metadata.xml`

**Group Path:** Replace `.` with `/` in groupId: `org.apache.commons` → `org/apache/commons`

**Versions:** Listed from `maven-metadata.xml` of the configured repository, which has no publish dates. For Maven Central the dates come from `search.maven.org` (`core=gav`, the newest 200 versions); a failed search leaves them out. Other repositories get no dates, since the search only knows Central.

**POM Parsing:** Must parse XML POM files for metadata and dependencies.

**Parent POMs:** Dependencies may inherit from parent POMs, requiring recursive resolution.

**Version Ranges:** Maven uses complex version range syntax: `[1.0,2.0)`, `[1.0,]`

## NuGet

**API:** `https://api.nuget.org/v3/registration5-gz-semver2/{name}/index.json`

**Service Index:** Must first fetch service index to discover endpoints.

**Case Insensitive:** Package names are case-insensitive but preserve original casing.

**Compressed Responses:** Uses gzip compression by default.

**Pages:** A package with many releases (Serilog, AWSSDK.Core) has an index that lists its pages by `@id` and leaves out their `items`, so the releases are in the page at that address. Small packages (Azure.Core) have them inline. The releases are oldest first. The adapter reads a page when it needs it, only on the registry's own origin, and reads the last page for the newest release.

## RubyGems

**API:** `https://rubygems.org/api/v1/gems/{name}.json`

**Versions:** Separate endpoint at `/api/v1/versions/{name}.json`

**Dependencies:** Returns runtime and development dependencies separately.

## Hex

**API:** `https://hex.pm/api/packages/{name}`

**Erlang/Elixir:** Serves both Erlang and Elixir ecosystems.

**Releases:** Version info nested in `releases` array with download URLs.

**Rate limit:** 100 requests a minute for each address (`x-ratelimit-limit`, `x-ratelimit-remaining` and `x-ratelimit-reset` come with every response). A 429 has `Retry-After` in seconds, which the client returns as a `RateLimitError`.

**Versions:** `/api/packages/{name}` has every release with its date and downloads, and a `retirements` map with the reason and message of the retired ones, so `FetchVersions` makes one request. Only `/api/packages/{name}/releases/{version}` has the `checksum`, so `FetchVersions` leaves `Integrity` empty and `FetchVersion` makes the request for one release. A request for each release is more than the limit for a package with more than 99 of them (phoenix has almost 200).

## Pub

**API:** `https://pub.dev/api/packages/{name}`

**Flutter/Dart:** Serves both Flutter and Dart packages.

**Versions:** Listed in `versions` array with `pubspec` containing dependencies.

## CocoaPods

**API:** `https://trunk.cocoapods.org/api/v1/pods/{name}` has the owners and the versions, each with only a name and a date like `2015-01-09 22:10:57 UTC`. The versions are sorted as text, so the last one is not the newest.

**Podspec:** `https://trunk.cocoapods.org/api/v1/pods/{name}/specs/{version}` redirects to the podspec JSON in the CocoaPods/Specs repository. `specs/latest` gives the newest version. The summary, homepage, license, source and dependencies are in it.

**Spec Format:** Pod specs can have dependencies in various formats:
- String: `"AFNetworking"`
- Array: `["AFNetworking", ">= 2.0"]`
- Hash: `{"AFNetworking": ">= 2.0"}`

**License:** Can be string or object with `type` field.

## CRAN

**API:** No REST API. Fetch DESCRIPTION files directly.

**URL:** `https://cran.r-project.org/web/packages/{name}/DESCRIPTION`

**DCF Format:** Debian Control File format with continuation lines:

```
Package: ggplot2
Version: 3.4.4
Description: A system for 'declaratively' creating graphics,
    based on "The Grammar of Graphics".
```

**Archived Versions:** Listed in HTML directory at `/src/contrib/Archive/{name}/`

## Conda

**API:** `https://api.anaconda.org/package/{channel}/{name}`

**Channels:** Default is `conda-forge`. Can specify channel in name: `bioconda/samtools`

**Multiple Files:** Each version may have multiple files for different platforms/Python versions.

## Julia

**API:** No REST API. Fetch TOML files from GitHub.

**Registry:** `https://raw.githubusercontent.com/JuliaRegistries/General/master/{letter}/{name}/`

**Files:**
- `Package.toml` - name, uuid, repo
- `Versions.toml` - version → git-tree-sha1
- `Deps.toml` - version → dependencies

**Dependencies:** The header of each table of `Deps.toml` is a range of versions as Pkg.jl writes them: `[1]` is every 1.x release, `["0.21 - 1"]` is 0.21.0 up to the end of 1.x, `["1.4 - 1.5"]` is 1.4.0 up to the end of 1.5.x and `["0.19.1 - 1"]` starts at 0.19.1. A version has the dependencies of every table whose range has it, so JSON 1.14.0 gets the packages of `[1]`, `["0 - 1"]` and `["0.21 - 1"]`. A bound with fewer than three numbers is a prefix. The matching follows `VersionRange` in `src/Versions.jl` of Pkg.jl.

## Elm

**API:** `https://package.elm-lang.org/packages/{author}/{name}/releases.json`

**Author/Name:** All packages are namespaced: `elm/json`, `elm-community/list-extra`

**elm.json:** Per-version metadata at `/packages/{author}/{name}/{version}/elm.json`

## Clojars

**API:** `https://clojars.org/api/artifacts/{group}/{name}`

**Maven Coordinates:** Uses group/artifact pattern. Single-segment names use name as both.

**Versions:** Listed in `recent_versions` array.

**Package details:** The artifact response has the description, homepage, `scm` (with `url`), `licenses` (objects with `name` and `url`, not strings) and `latest_version` as of the latest version. It also lists the dependencies of the latest version only.

**No endpoint for a single version:** `/api/artifacts/{group}/{name}/versions/{version}` is a 404, so there is no date or license for a version.

**Dependencies:** Read from the POM of the release at `https://repo.clojars.org/{group as path}/{name}/{version}/{name}-{version}.pom`, so that every version has its own.

## CPAN

**API:** `https://fastapi.metacpan.org/v1/release/{distribution}`

**Distribution Names:** Use `-` not `::`: `Moose-2.2201` not `Moose::2.2201`

**Author:** Maintainer info via `/author/{pauseid}` endpoint.

**Package:** `/v1/release/{distribution}` is the newest release, as a flat object with the distribution name, abstract, license, resources and dependencies. The module endpoint (`/v1/module/{module}`) describes a file, with a name like `Moose.pm`, so it is only used to find the distribution of a module name such as `LWP::UserAgent` (libwww-perl).

**Older releases:** `/v1/release/{distribution}-{version}` is a 404. The release endpoint wants the author as well, and answers with the release nested in `release`. The adapter searches by distribution and version instead (`/v1/release/_search?q=distribution:"Moose" AND version:"2.4001"`), whose hit holds the dependencies, and checks the distribution and version of the hit.

## Hackage

**API:** Versions come from `https://hackage.haskell.org/package/{name}/preferred.json`, which has `normal-version` and `deprecated-version` lists. Without the `.json` the same path answers with an HTML page. Upload times are at `/package/{name}-{version}/upload-time`.

**Cabal file:** `https://hackage.haskell.org/package/{name}/{name}.cabal` for the metadata and dependencies.

**Cabal Format:** Custom format with `build-depends` for dependencies.

## Dub (D)

**API:** `https://code.dlang.org/api/packages/{name}/info`. The same path without `/info` returns 404.

**Metadata:** Description, homepage and license are on each version, so the newest release describes the package. The repository is an object with `kind`, `owner` and `project`, where `kind` is `github`, `gitlab`, `bitbucket` or `forgejo` (hosted on codeberg.org).

**Versions:** Branches appear as versions with a `~` prefix, such as `~master`.

**Dependencies:** Can be string constraints or objects with version field.

## LuaRocks

**Versions:** `https://luarocks.org/manifest.json` lists every package with its versions, as `3.1.0-1` (version and revision). The `/api/1/{name}` routes take an API key in that position, so they are not used.

**Metadata and dependencies:** `https://luarocks.org/{name}-{version}.rockspec`. A rockspec is a Lua script, so it is read as data and never run: only top-level `name = value` assignments of strings and tables of strings are read, and computed fields are skipped. Dependencies are strings in the `dependencies` table: `"lua >= 5.1"`.

## Nimble

**Metadata:** The official catalog, `https://raw.githubusercontent.com/nim-lang/packages/master/packages.json`, a JSON list of about three thousand entries. nimble.directory serves the same file at `/packages.json` but is often down, and its `/api/packages/{name}` route does not exist. A registry created with another URL reads `{url}/packages.json`. The catalog is fetched once and kept for ten minutes. Names match without case and without underscores, as Nimble does. An entry with only `name` and `alias` is a rename, and is followed to the package it names.

**Versions:** Nimble installs from Git and finds versions from the tags of the repository, so they are read from `{url}/info/refs?service=git-upload-pack`, the ref advertisement every Git server provides. Only `refs/tags/*` is kept, without the `^{}` lines of annotated tags. A tag is a release as in `isReleaseVersionTag` in Nimble's `download.nim`: an optional prefix, then `major.minor`, or a single number only after `v` or `V`. The prefix is removed from the version, and the tag is in the version metadata. Mercurial packages (`method: hg`) are not supported.

**Dependencies:** Not supported. They are the `requires` of the `.nimble` file of each version, which is a script.

## Haxelib

**API:** Haxe remoting at `https://lib.haxe.org/api/3.0/index.n`. `/api/3.0/package-info/{name}` returns 404. A call is a GET with the header `X-Haxe-Remoting: 1` and the query parameter `__x` set to the call in the Haxe serialization format, for example `ay3:apiy5:infoshay6:openflh` for `api.infos("openfl")`. The reply is `hxr` followed by the serialized result, and an unknown package comes back as an exception, `No such Project : name`.

**Versions:** `api.infos` returns the metadata, owner, contributors and the version history, oldest first, each with its date and release note.

**Dependencies:** Not part of `api.infos`. They are read from the `dependencies` object of `https://lib.haxe.org/p/{name}/{version}/raw-files/haxelib.json`, where an empty string means any version.

## Homebrew

**API:** `https://formulae.brew.sh/api/formula/{name}.json`

**Casks:** Separate endpoint at `/api/cask/{name}.json` for GUI apps.

**Dependencies:** Multiple types:
- `dependencies` - runtime
- `build_dependencies` - build time only
- `test_dependencies` - test only
- `optional_dependencies` - optional
- `recommended_dependencies` - recommended

**Versions:** Only latest version available via API. Historical versions in Git.

## Deno

**API:** `https://cdn.deno.land`. `apiland.deno.dev` no longer resolves.

**Versions:** `/{name}/meta/versions.json` has `latest` and `versions`. Some versions are written with a leading `v` and some without.

**Release metadata:** `/{name}/versions/{version}/meta/meta.json` has `uploaded_at`, `upload_options` and the file listing. There is no description anywhere on the CDN, so `Description` stays empty.

**URL Imports:** Deno uses URL imports rather than a manifest. Dependencies determined by analyzing source.

**GitHub Linked:** Most modules linked to GitHub, repository info in `upload_options` of the latest release.

## Terraform

**API:** `https://registry.terraform.io/v1/modules/{namespace}/{name}/{provider}`

**Module Names:** Three-part format: `namespace/name/provider` (e.g., `hashicorp/consul/aws`)

**Versions:** Fetch via `/versions` endpoint. Modules list in response may contain multiple entries.

**Dependencies:** Two types in version detail:
- `root.dependencies` - module dependencies
- `root.providers` - required providers with version constraints
