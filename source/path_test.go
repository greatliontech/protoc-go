package source

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestValidatePathBoundaryMatrix(t *testing.T) {
	t.Parallel()

	valid := []string{
		"a.proto",
		"foo/bar/baz.proto",
		"google/protobuf/descriptor.proto",
		".hidden/file.proto",
		"dir/.../triple_dot.proto",
		"a..b/c.d.proto",
		"unicode/αβγ.proto",
	}
	for _, p := range valid {
		if err := ValidatePath(p); err != nil {
			t.Errorf("ValidatePath(%q) unexpected error: %v", p, err)
		}
		if !fs.ValidPath(p) {
			t.Errorf("fs.ValidPath(%q) = false on path accepted by ValidatePath", p)
		}
	}

	invalid := []string{
		"",
		".",
		"..",
		"/",
		"/a.proto",
		"a.proto/",
		"a//b.proto",
		"a/./b.proto",
		"a/../b.proto",
		"./a.proto",
		"../a.proto",
		"a/.",
		"a/..",
		`a\b.proto`,
		"a\x00b.proto",
		"a/\xff.proto",
		"\xfe\xff/bad_utf8.proto",
	}
	for _, p := range invalid {
		err := ValidatePath(p)
		if !errors.Is(err, ErrInvalidPath) {
			t.Errorf("ValidatePath(%q) = %v, want error wrapping ErrInvalidPath", p, err)
		}
		var pe *PathError
		if !errors.As(err, &pe) || pe.Path != p {
			t.Errorf("ValidatePath(%q) did not produce *PathError with Path=%q: %v", p, p, err)
		}
	}
}

func TestValidatePathRapidProperties(t *testing.T) {
	t.Parallel()

	pathGen := rapid.OneOf(
		rapid.StringOf(rapid.OneOf(
			rapid.RuneFrom([]rune("abc./\\\x00-_01")),
			rapid.Rune(),
		)),
		rapid.Map(rapid.SliceOf(rapid.Byte()), func(b []byte) string { return string(b) }),
	)

	rapid.Check(t, func(rt *rapid.T) {
		s := pathGen.Draw(rt, "path")

		err := ValidatePath(s)
		if err == nil {
			if s == "" || s == "." {
				rt.Fatalf("ValidatePath(%q) accepted empty or root marker", s)
			}
			if !fs.ValidPath(s) {
				rt.Fatalf("ValidatePath(%q) accepted path rejected by fs.ValidPath", s)
			}
			if strings.ContainsAny(s, "\\\x00") {
				rt.Fatalf("ValidatePath(%q) accepted backslash or NUL", s)
			}
			if strings.HasPrefix(s, "/") || strings.HasSuffix(s, "/") || strings.Contains(s, "//") {
				rt.Fatalf("ValidatePath(%q) accepted non-canonical slash boundary", s)
			}
		} else {
			if !errors.Is(err, ErrInvalidPath) {
				rt.Fatalf("ValidatePath(%q) error %v does not wrap ErrInvalidPath", s, err)
			}
			var pe *PathError
			if !errors.As(err, &pe) || pe.Path != s {
				rt.Fatalf("ValidatePath(%q) error %v did not populate *PathError.Path", s, err)
			}
		}
	})
}
