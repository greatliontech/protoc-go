package source_test

import (
	"bytes"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/source"
)

func FuzzValidatePathAndOverlay(f *testing.F) {
	f.Add("a.proto")
	f.Add("google/protobuf/descriptor.proto")
	f.Add("../escape.proto")
	f.Add("a//b.proto")
	f.Add(`a\b.proto`)
	f.Add("a\x00b.proto")
	f.Add(".")
	f.Add("unicode/αβγ.proto")
	f.Add("bad/\xff.proto")

	f.Fuzz(func(t *testing.T, p string) {
		if len(p) > 2048 {
			return
		}
		err := source.ValidatePath(p)
		wantValid := p != "" && p != "." && !strings.ContainsAny(p, "\\\x00") && fs.ValidPath(p)
		if (err == nil) != wantValid {
			t.Fatalf("ValidatePath(%q) err=%v, wantValid=%v", p, err, wantValid)
		}
		if !wantValid && !errors.Is(err, source.ErrInvalidPath) {
			t.Fatalf("ValidatePath(%q) err=%v, want ErrInvalidPath", p, err)
		}

		baseContent := []byte("syntax = \"proto3\";\n")
		overrideContent := []byte("edition = \"2024\";\n")
		ov := source.NewOverlay(source.MustNewMap(map[string][]byte{
			"base.proto": baseContent,
		}))
		ov2, ovErr := ov.WithFile(p, overrideContent)
		if !wantValid {
			if ovErr == nil || !errors.Is(ovErr, source.ErrInvalidPath) {
				t.Fatalf("Overlay.WithFile(%q) err=%v, want ErrInvalidPath", p, ovErr)
			}
			return
		}
		if ovErr != nil {
			t.Fatalf("Overlay.WithFile(%q) unexpected error: %v", p, ovErr)
		}
		if exists, exErr := ov2.Exists(p); exErr != nil || !exists {
			t.Fatalf("Overlay.Exists(%q) = (%v, %v), want (true, nil)", p, exists, exErr)
		}
		got, openErr := ov2.Open(p)
		if openErr != nil || !bytes.Equal(got, overrideContent) {
			t.Fatalf("Overlay.Open(%q) = (%q, %v), want (%q, nil)", p, got, openErr, overrideContent)
		}
		// Base overlay must remain immutable.
		baseGot, baseErr := ov.Open("base.proto")
		if baseErr != nil || !bytes.Equal(baseGot, baseContent) {
			t.Fatalf("base Overlay mutated after WithFile(%q): (%q, %v)", p, baseGot, baseErr)
		}
		ov3, delErr := ov2.WithDeleted(p)
		if delErr != nil {
			t.Fatalf("Overlay.WithDeleted(%q) unexpected error: %v", p, delErr)
		}
		if exists, exErr := ov3.Exists(p); exErr != nil || exists {
			t.Fatalf("Overlay.Exists(%q) after WithDeleted = (%v, %v), want (false, nil)", p, exists, exErr)
		}
		if _, openDelErr := ov3.Open(p); !errors.Is(openDelErr, source.ErrNotFound) {
			t.Fatalf("Overlay.Open(%q) after WithDeleted err = %v, want ErrNotFound", p, openDelErr)
		}
	})
}
