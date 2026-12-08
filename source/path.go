package source

import "unicode/utf8"

// ValidatePath checks that p is a canonical forward-slash virtual file path.
//
// Valid paths are non-empty, valid UTF-8, contain no NUL or backslash
// characters, neither begin nor end with '/', contain no empty ('//'), '.', or
// '..' path segments, and satisfy io/fs.ValidPath while additionally rejecting
// the root directory marker ".".
func ValidatePath(p string) error {
	n := len(p)
	if n == 0 {
		return &PathError{Path: p, Reason: "path must not be empty"}
	}
	if p[0] == '/' {
		return &PathError{Path: p, Reason: "path must not start with '/'"}
	}
	if p[n-1] == '/' {
		return &PathError{Path: p, Reason: "path must not end with '/'"}
	}
	segStart := 0
	hasNonASCII := false
	for i := 0; i <= n; i++ {
		if i < n {
			b := p[i]
			if b != '/' {
				if b == 0 {
					return &PathError{Path: p, Reason: "path must not contain NUL bytes"}
				}
				if b == '\\' {
					return &PathError{Path: p, Reason: "path must use forward slashes, not '\\'"}
				}
				if b >= 0x80 {
					hasNonASCII = true
				}
				continue
			}
		}
		segLen := i - segStart
		switch segLen {
		case 0:
			return &PathError{Path: p, Reason: "path must not contain empty '//' segments"}
		case 1:
			if p[segStart] == '.' {
				return &PathError{Path: p, Reason: "path must not contain '.' segments"}
			}
		case 2:
			if p[segStart] == '.' && p[segStart+1] == '.' {
				return &PathError{Path: p, Reason: "path must not contain '..' segments"}
			}
		}
		segStart = i + 1
	}
	if hasNonASCII && !utf8.ValidString(p) {
		return &PathError{Path: p, Reason: "path must be valid UTF-8"}
	}
	return nil
}
