package hostfs_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/source/hostfs"
)

func FuzzHostFSParseFlagAndPathConfinement(f *testing.F) {
	rootDir := f.TempDir()
	fixture := []byte("syntax = \"proto3\";\npackage acme;\n")
	if err := os.MkdirAll(filepath.Join(rootDir, "sub"), 0o755); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "a.proto"), fixture, 0o644); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "sub", "b.proto"), fixture, 0o644); err != nil {
		f.Fatal(err)
	}
	r, err := hostfs.New(rootDir)
	if err != nil {
		f.Fatal(err)
	}

	f.Add("sub=pkg", "sub/b.proto", "sub/b.proto")
	f.Add("/tmp/root", "../escape.proto", "../../etc/passwd")
	f.Add("=bad", `a\b.proto`, "a.proto")
	f.Add("a=b=c", "a\x00b.proto", "sub/../a.proto")

	f.Fuzz(func(t *testing.T, flagSpec, vpath, relDisk string) {
		if len(flagSpec) > 512 || len(vpath) > 512 || len(relDisk) > 512 {
			return
		}
		if m, err := hostfs.ParseFlag(flagSpec); err == nil {
			if m.DiskPath == "" {
				t.Fatalf("ParseFlag(%q) returned empty DiskPath without error", flagSpec)
			}
			if m.VirtualPrefix != "" {
				if err := source.ValidatePath(m.VirtualPrefix); err != nil {
					t.Fatalf("ParseFlag(%q) returned invalid VirtualPrefix %q: %v", flagSpec, m.VirtualPrefix, err)
				}
			}
		}

		wantValidVPath := source.ValidatePath(vpath) == nil
		data, openErr := r.Open(vpath)
		if !wantValidVPath {
			if !errors.Is(openErr, source.ErrInvalidPath) {
				t.Fatalf("Open(%q) err = %v, want ErrInvalidPath", vpath, openErr)
			}
		} else if openErr == nil {
			if !bytes.Equal(data, fixture) {
				t.Fatalf("Open(%q) returned unexpected content outside root fixture", vpath)
			}
			diskPath, rdErr := r.ResolveDiskPath(vpath)
			if rdErr != nil {
				t.Fatalf("ResolveDiskPath(%q) failed after Open succeeded: %v", vpath, rdErr)
			}
			backVirt, rvErr := r.ResolveVirtualPath(diskPath)
			if rvErr != nil || backVirt != vpath {
				t.Fatalf("ResolveVirtualPath(%q) = (%q, %v), want (%q, nil)", diskPath, backVirt, rvErr, vpath)
			}
		}

		checkResolvedVirtual := func(input, backVirt string) {
			t.Helper()
			if err := source.ValidatePath(backVirt); err != nil {
				t.Fatalf("ResolveVirtualPath(%q) returned non-canonical virtual path %q: %v", input, backVirt, err)
			}
			got, err := r.Open(backVirt)
			if err != nil || !bytes.Equal(got, fixture) {
				t.Fatalf("Open(%q) after ResolveVirtualPath(%q) = (%d bytes, %v), want fixture", backVirt, input, len(got), err)
			}
		}

		// Preserve raw `..` segments rather than letting filepath.Join clean them away.
		uncleaned := rootDir + string(filepath.Separator) + relDisk
		if backVirt, rvErr := r.ResolveVirtualPath(uncleaned); rvErr == nil {
			checkResolvedVirtual(uncleaned, backVirt)
		}
		if backVirt, rvErr := r.ResolveVirtualPath(relDisk); rvErr == nil {
			checkResolvedVirtual(relDisk, backVirt)
		}
	})
}
