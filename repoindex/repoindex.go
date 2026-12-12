// Package repoindex reads the top-level indexes of Debian and RPM
// repositories from a document the caller already has: a Debian Release or
// InRelease file, and an RPM repomd.xml. It fetches nothing and leaves
// compression preference and caching to the caller. The Debian and RPM
// registry clients use the same readers.
package repoindex

import "errors"

// ErrMalformed is returned for an index that cannot be read.
var ErrMalformed = errors.New("malformed repository index")
