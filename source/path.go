package source

import (
	"io/fs"
	"strings"
)

// ValidatePath checks that p is a canonical forward-slash virtual file path.
//
// Valid paths are non-empty, contain no NUL or backslash characters, neither
// begin nor end with '/', contain no empty ('//'), '.', or '..' path segments,
// and satisfy io/fs.ValidPath while additionally rejecting the root directory
// marker ".".
func ValidatePath(p string) error {
	if p == "" {
		return &PathError{Path: p, Reason: "path must not be empty"}
	}
	if strings.IndexByte(p, 0) >= 0 {
		return &PathError{Path: p, Reason: "path must not contain NUL bytes"}
	}
	if strings.IndexByte(p, '\\') >= 0 {
		return &PathError{Path: p, Reason: "path must use forward slashes, not '\\'"}
	}
	if p[0] == '/' {
		return &PathError{Path: p, Reason: "path must not start with '/'"}
	}
	if p[len(p)-1] == '/' {
		return &PathError{Path: p, Reason: "path must not end with '/'"}
	}
	rest := p
	for {
		seg, tail, hasMore := strings.Cut(rest, "/")
		switch seg {
		case "":
			return &PathError{Path: p, Reason: "path must not contain empty '//' segments"}
		case ".":
			return &PathError{Path: p, Reason: "path must not contain '.' segments"}
		case "..":
			return &PathError{Path: p, Reason: "path must not contain '..' segments"}
		}
		if !hasMore {
			break
		}
		rest = tail
	}
	if !fs.ValidPath(p) {
		return &PathError{Path: p, Reason: "path rejected by io/fs.ValidPath"}
	}
	return nil
}
