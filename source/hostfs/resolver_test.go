package hostfs

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/source"
	"pgregory.net/rapid"
)

func TestPrecedenceMappingsShadowingTraversalAndSymlinks(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	rootA := filepath.Join(tmp, "rootA")
	rootB := filepath.Join(tmp, "rootB")
	vendorDir := filepath.Join(tmp, "vendor_acme")
	outsideDir := filepath.Join(tmp, "outside_secret")

	mustWrite := func(full string, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}

	mustWrite(filepath.Join(rootA, "shared.proto"), "syntax = \"proto3\"; // from rootA\n")
	mustWrite(filepath.Join(rootB, "shared.proto"), "syntax = \"proto3\"; // shadowed in rootB\n")
	mustWrite(filepath.Join(rootB, "sub", "only_b.proto"), "syntax = \"proto3\"; // from rootB\n")
	// Directory in rootA with the same name as a regular file in rootB should fall through to rootB!
	if err := os.MkdirAll(filepath.Join(rootA, "dir_or_file.proto"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	mustWrite(filepath.Join(rootB, "dir_or_file.proto"), "syntax = \"proto3\"; // file in rootB\n")
	mustWrite(filepath.Join(vendorDir, "v1", "ext.proto"), "edition = \"2026\"; // mapped prefix\n")
	mustWrite(filepath.Join(vendorDir, "other", "x.proto"), "edition = \"2026\"; // trap if prefix boundary missing\n")
	mustWrite(filepath.Join(outsideDir, "secret.proto"), "syntax = \"proto3\"; // outside root\n")

	m1, err := ParseFlag(rootA)
	if err != nil {
		t.Fatalf("ParseFlag(rootA): %v", err)
	}
	m2, err := ParseFlag(rootB)
	if err != nil {
		t.Fatalf("ParseFlag(rootB): %v", err)
	}
	m3, err := ParseFlag("acme/vendor=" + vendorDir)
	if err != nil {
		t.Fatalf("ParseFlag(acme/vendor=...): %v", err)
	}
	nonExistent := filepath.Join(tmp, "does_not_exist")
	r, err := NewMappings(DefaultOptions(), m1, m2, m3, Mapping{DiskPath: nonExistent})
	if err != nil {
		t.Fatalf("NewMappings: %v", err)
	}
	if len(r.Mappings()) != 4 {
		t.Fatalf("Mappings() len = %d, want 4", len(r.Mappings()))
	}

	// 1. Precedence: rootA wins over rootB on shared.proto.
	gotShared, err := r.Open("shared.proto")
	if err != nil || string(gotShared) != "syntax = \"proto3\"; // from rootA\n" {
		t.Fatalf("Open(shared.proto) = (%q, %v)", gotShared, err)
	}
	// Fallback to rootB when missing or directory in rootA.
	gotOnlyB, err := r.Open("sub/only_b.proto")
	if err != nil || string(gotOnlyB) != "syntax = \"proto3\"; // from rootB\n" {
		t.Fatalf("Open(sub/only_b.proto) = (%q, %v)", gotOnlyB, err)
	}
	gotDirFallthrough, err := r.Open("dir_or_file.proto")
	if err != nil || string(gotDirFallthrough) != "syntax = \"proto3\"; // file in rootB\n" {
		t.Fatalf("Open(dir_or_file.proto) = (%q, %v)", gotDirFallthrough, err)
	}
	// Prefix mapping (`acme/vendor` -> vendorDir).
	gotVendor, err := r.Open("acme/vendor/v1/ext.proto")
	if err != nil || string(gotVendor) != "edition = \"2026\"; // mapped prefix\n" {
		t.Fatalf("Open(acme/vendor/v1/ext.proto) = (%q, %v)", gotVendor, err)
	}
	// Prefix boundary check: `acme/vendor_other/x.proto` must NOT match `acme/vendor`.
	if _, err := r.Open("acme/vendor_other/x.proto"); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("expected source.ErrNotFound on non-boundary prefix, got %v", err)
	}

	// 2. Invalid/traversal virtual paths rejected with source.ErrInvalidPath.
	for _, bad := range []string{"", "../secret.proto", "a/../../secret.proto", "/abs.proto", "a\\b.proto", "./a.proto"} {
		if _, err := r.Open(bad); !errors.Is(err, source.ErrInvalidPath) {
			t.Fatalf("Open(%q) err = %v, want source.ErrInvalidPath", bad, err)
		}
		if _, err := r.ResolveDiskPath(bad); !errors.Is(err, source.ErrInvalidPath) {
			t.Fatalf("ResolveDiskPath(%q) err = %v, want source.ErrInvalidPath", bad, err)
		}
	}

	// 3. Bidirectional ResolveDiskPath & ResolveVirtualPath + ShadowedError!
	diskShared, err := r.ResolveDiskPath("shared.proto")
	if err != nil || diskShared != filepath.Join(rootA, "shared.proto") {
		t.Fatalf("ResolveDiskPath(shared.proto) = (%q, %v)", diskShared, err)
	}
	vpA, err := r.ResolveVirtualPath(filepath.Join(rootA, "shared.proto"))
	if err != nil || vpA != "shared.proto" {
		t.Fatalf("ResolveVirtualPath(rootA/shared.proto) = (%q, %v)", vpA, err)
	}
	_, shadowErr := r.ResolveVirtualPath(filepath.Join(rootB, "shared.proto"))
	var se *ShadowedError
	if !errors.As(shadowErr, &se) || !errors.Is(shadowErr, ErrShadowed) {
		t.Fatalf("expected *ShadowedError on rootB/shared.proto, got %v", shadowErr)
	}
	if se.VirtualPath != "shared.proto" || se.ShadowingDiskPath != filepath.Join(rootA, "shared.proto") {
		t.Fatalf("unexpected ShadowedError fields: %+v", se)
	}
	vpVendor, err := r.ResolveVirtualPath(filepath.Join(vendorDir, "v1", "ext.proto"))
	if err != nil || vpVendor != "acme/vendor/v1/ext.proto" {
		t.Fatalf("ResolveVirtualPath(vendor) = (%q, %v)", vpVendor, err)
	}
	if _, err := r.ResolveVirtualPath(filepath.Join(outsideDir, "secret.proto")); !errors.Is(err, ErrUnmapped) {
		t.Fatalf("expected ErrUnmapped on outside file, got %v", err)
	}

	// 4. DiscoverProtoFiles returns sorted deduplicated visible .proto paths.
	discovered, err := r.DiscoverProtoFiles()
	if err != nil {
		t.Fatalf("DiscoverProtoFiles: %v", err)
	}
	wantDiscovered := []string{
		"acme/vendor/other/x.proto",
		"acme/vendor/v1/ext.proto",
		"dir_or_file.proto",
		"shared.proto",
		"sub/only_b.proto",
	}
	if !slices.Equal(discovered, wantDiscovered) {
		t.Fatalf("DiscoverProtoFiles = %v, want %v", discovered, wantDiscovered)
	}

	// 5. ENOTDIR ancestor-file fallthrough (rootA has regular file `pkgfile` while rootB has `pkgfile/v1/item.proto`),
	// single-root ENOTDIR returning source.ErrNotFound, and non-existent/symlinked `..` rejection in ResolveVirtualPath!
	mustWrite(filepath.Join(rootA, "pkgfile"), "not a directory\n")
	mustWrite(filepath.Join(rootB, "pkgfile", "v1", "item.proto"), "edition = \"2026\"; // behind ENOTDIR\n")
	gotENOTDIR, err := r.Open("pkgfile/v1/item.proto")
	if err != nil || string(gotENOTDIR) != "edition = \"2026\"; // behind ENOTDIR\n" {
		t.Fatalf("Open(pkgfile/v1/item.proto) across ENOTDIR ancestor = (%q, %v)", gotENOTDIR, err)
	}
	vpBehindENOTDIR, err := r.ResolveVirtualPath(filepath.Join(rootB, "pkgfile", "v1", "item.proto"))
	if err != nil || vpBehindENOTDIR != "pkgfile/v1/item.proto" {
		t.Fatalf("ResolveVirtualPath(pkgfile/v1/item.proto) = (%q, %v)", vpBehindENOTDIR, err)
	}
	singleRootA, _ := New(rootA)
	if _, err := singleRootA.Open("pkgfile/v1/item.proto"); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("single-root Open(pkgfile/v1/item.proto) = %v, want source.ErrNotFound", err)
	}
	permissiveBoth, _ := NewMappings(Options{AllowExternalSymlinks: true}, m1, m2)
	if gotPerm, err := permissiveBoth.Open("pkgfile/v1/item.proto"); err != nil || string(gotPerm) != "edition = \"2026\"; // behind ENOTDIR\n" {
		t.Fatalf("permissive Open(pkgfile/v1/item.proto) = (%q, %v)", gotPerm, err)
	}

	// Non-existent intermediate directory `does_not_exist/../shared.proto` must NOT collapse lexically to shared.proto!
	if _, err := r.ResolveVirtualPath(rootA + string(filepath.Separator) + "does_not_exist" + string(filepath.Separator) + ".." + string(filepath.Separator) + "shared.proto"); !errors.Is(err, ErrUnmapped) {
		t.Fatalf("expected ErrUnmapped on non-existent .. traversal, got %v", err)
	}

	// 6. Symlink escape confinement, fail-closed DiscoverProtoFiles precedence, and in-root symlinked directory discovery!
	if runtime.GOOS != "windows" {
		escapeLink := filepath.Join(rootA, "escaped.proto")
		mustWrite(filepath.Join(rootB, "escaped.proto"), "syntax = \"proto3\"; // shadowed behind fail-closed rootA\n")
		if symErr := os.Symlink(filepath.Join(outsideDir, "secret.proto"), escapeLink); symErr == nil {
			if _, err := r.Open("escaped.proto"); err == nil || errors.Is(err, source.ErrNotFound) {
				t.Fatalf("default confined Resolver must fail closed on escaping symlink without ErrNotFound, got %v", err)
			}
			// DiscoverProtoFiles must NOT leak rootB/escaped.proto when rootA/escaped.proto fails closed!
			discAfterSym, dErr := r.DiscoverProtoFiles()
			if dErr != nil {
				t.Fatalf("DiscoverProtoFiles after escaping symlink: %v", dErr)
			}
			if slices.Contains(discAfterSym, "escaped.proto") {
				t.Fatalf("DiscoverProtoFiles leaked shadowed lower-precedence escaped.proto: %v", discAfterSym)
			}

			permissive, err := NewMappings(Options{AllowExternalSymlinks: true}, m1)
			if err != nil {
				t.Fatalf("NewMappings(AllowExternalSymlinks): %v", err)
			}
			gotSym, err := permissive.Open("escaped.proto")
			if err != nil || string(gotSym) != "syntax = \"proto3\"; // outside root\n" {
				t.Fatalf("AllowExternalSymlinks Open(escaped.proto) = (%q, %v)", gotSym, err)
			}
		}

		// Symlinked `sym/../shared.proto` pointing outside must also be rejected in ResolveVirtualPath!
		outsideSub := filepath.Join(outsideDir, "deep")
		mustWrite(filepath.Join(outsideDir, "shared.proto"), "outside shared\n")
		_ = os.MkdirAll(outsideSub, 0o755)
		if symErr := os.Symlink(outsideSub, filepath.Join(rootA, "sym_out")); symErr == nil {
			tricky := rootA + string(filepath.Separator) + "sym_out" + string(filepath.Separator) + ".." + string(filepath.Separator) + "shared.proto"
			if _, err := permissiveBoth.ResolveVirtualPath(tricky); !errors.Is(err, ErrUnmapped) {
				t.Fatalf("expected ErrUnmapped on symlinked .. traversal, got %v", err)
			}
		}

		// Broken in-root symlink in rootA (`broken.proto -> missing.proto`) falls through to rootB (`broken.proto`)!
		mustWrite(filepath.Join(rootB, "broken.proto"), "syntax = \"proto3\"; // fallback behind broken symlink\n")
		_ = os.Symlink("missing_in_rootA.proto", filepath.Join(rootA, "broken.proto"))

		// Valid in-root directory symlink (`sub_alias -> sub` inside rootB, plus a cycle symlink `sub/loop -> ..`)
		// must be traversed cleanly by DiscoverProtoFiles without infinite recursion!
		_ = os.Symlink("sub", filepath.Join(rootB, "sub_alias"))
		_ = os.Symlink("..", filepath.Join(rootB, "sub", "loop"))
		discWithDirSym, dErr := r.DiscoverProtoFiles()
		if dErr != nil {
			t.Fatalf("DiscoverProtoFiles with in-root dir symlink + cycle: %v", dErr)
		}
		if !slices.Contains(discWithDirSym, "sub_alias/only_b.proto") {
			t.Fatalf("DiscoverProtoFiles missed in-root symlinked directory file sub_alias/only_b.proto: %v", discWithDirSym)
		}
		if !slices.Contains(discWithDirSym, "broken.proto") {
			t.Fatalf("DiscoverProtoFiles failed to fall through broken in-root symlink to rootB/broken.proto: %v", discWithDirSym)
		}
	}

	// 7. Invalid configuration checks (including embedded NUL bytes).
	if _, err := ParseFlag(""); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig on empty ParseFlag, got %v", err)
	}
	if _, err := ParseFlag("dir\x00bad"); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig on NUL in ParseFlag, got %v", err)
	}
	if _, err := ParseFlag("acme=dir\x00bad"); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig on NUL in mapped ParseFlag, got %v", err)
	}
	if _, err := ParseFlag("../bad=/tmp"); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig on non-canonical prefix, got %v", err)
	}
	if _, err := ParseFlag("acme="); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig on empty disk side, got %v", err)
	}
	if _, err := New(""); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig on empty root, got %v", err)
	}
}

func TestMultiRootPrecedenceAndRoundTripRapid(t *testing.T) {
	t.Parallel()

	baseTmp := t.TempDir()
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		caseDir := filepath.Join(baseTmp, fmt.Sprintf("case_%d", iter))
		r1 := filepath.Join(caseDir, "r1")
		r2 := filepath.Join(caseDir, "r2")
		if err := os.MkdirAll(r1, 0o755); err != nil {
			rt.Fatalf("MkdirAll(r1): %v", err)
		}
		if err := os.MkdirAll(r2, 0o755); err != nil {
			rt.Fatalf("MkdirAll(r2): %v", err)
		}

		names := []string{"a.proto", "pkg/b.proto", "pkg/v1/c.proto"}
		wantContent := make(map[string][]byte)
		wantWinnerRoot := make(map[string]string)

		for _, vp := range names {
			in1 := rapid.Bool().Draw(rt, "in1_"+vp)
			in2 := rapid.Bool().Draw(rt, "in2_"+vp)
			if in1 {
				b1 := []byte("r1:" + vp)
				full1 := filepath.Join(r1, filepath.FromSlash(vp))
				_ = os.MkdirAll(filepath.Dir(full1), 0o755)
				_ = os.WriteFile(full1, b1, 0o644)
				wantContent[vp] = b1
				wantWinnerRoot[vp] = r1
			}
			if in2 {
				b2 := []byte("r2:" + vp)
				full2 := filepath.Join(r2, filepath.FromSlash(vp))
				_ = os.MkdirAll(filepath.Dir(full2), 0o755)
				_ = os.WriteFile(full2, b2, 0o644)
				if !in1 {
					wantContent[vp] = b2
					wantWinnerRoot[vp] = r2
				}
			}
		}

		res, err := New(r1, r2)
		if err != nil {
			rt.Fatalf("New(r1, r2): %v", err)
		}

		for _, vp := range names {
			want, exists := wantContent[vp]
			got, openErr := res.Open(vp)
			if !exists {
				if !errors.Is(openErr, source.ErrNotFound) {
					rt.Fatalf("Open(%q) = %v, want ErrNotFound", vp, openErr)
				}
				continue
			}
			if openErr != nil || !bytes.Equal(got, want) {
				rt.Fatalf("Open(%q) = (%q, %v), want %q", vp, got, openErr, want)
			}
			diskWinner, dErr := res.ResolveDiskPath(vp)
			if dErr != nil {
				rt.Fatalf("ResolveDiskPath(%q): %v", vp, dErr)
			}
			roundVP, vErr := res.ResolveVirtualPath(diskWinner)
			if vErr != nil || roundVP != vp {
				rt.Fatalf("ResolveVirtualPath(%q) = (%q, %v), want %q", diskWinner, roundVP, vErr, vp)
			}
			if wantWinnerRoot[vp] == r1 {
				shadowCandidate := filepath.Join(r2, filepath.FromSlash(vp))
				if _, statErr := os.Stat(shadowCandidate); statErr == nil {
					if _, sErr := res.ResolveVirtualPath(shadowCandidate); !errors.Is(sErr, ErrShadowed) {
						rt.Fatalf("expected ErrShadowed for %q, got %v", shadowCandidate, sErr)
					}
				}
			}
		}
	})
}

func mustSymlinkOrSkipOnWindows(t *testing.T, oldname, newname string) {
	t.Helper()
	if err := os.Symlink(oldname, newname); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("skipping symlink subtest on Windows without symlink privilege: %v", err)
		}
		t.Fatalf("Symlink(%q, %q): %v", oldname, newname, err)
	}
}

func TestExactSingleFileMappingsAndSymlinkConfinement(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	realFile := filepath.Join(tmp, "real_schema.proto")
	wantBytes := []byte("edition = \"2026\";\npackage exact.v1;\n")
	if err := os.WriteFile(realFile, wantBytes, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	subDir := filepath.Join(tmp, "not_a_file")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	mExact, err := ParseFlag("virtual/exact.proto=" + realFile)
	if err != nil {
		t.Fatalf("ParseFlag: %v", err)
	}
	res, err := NewMappings(DefaultOptions(),
		mExact,
		Mapping{VirtualPrefix: "virtual/dir_target.proto", DiskPath: subDir},
		Mapping{VirtualPrefix: "virtual/missing.proto", DiskPath: filepath.Join(tmp, "does_not_exist.proto")},
	)
	if err != nil {
		t.Fatalf("NewMappings: %v", err)
	}

	got, err := res.Open("virtual/exact.proto")
	if err != nil || !bytes.Equal(got, wantBytes) {
		t.Fatalf("Open(virtual/exact.proto) = (%q, %v), want %q", got, err, wantBytes)
	}
	if _, err := res.Open("virtual/exact.proto/nested.proto"); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Open under exact file mapping = %v, want ErrNotFound", err)
	}
	if _, err := res.Open("virtual/dir_target.proto"); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Open exact mapping targeting directory = %v, want ErrNotFound", err)
	}
	if _, err := res.Open("virtual/missing.proto"); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Open missing exact mapping = %v, want ErrNotFound", err)
	}

	diskPath, err := res.ResolveDiskPath("virtual/exact.proto")
	if err != nil || diskPath != realFile {
		t.Fatalf("ResolveDiskPath = (%q, %v), want %q", diskPath, err, realFile)
	}
	vp, err := res.ResolveVirtualPath(realFile)
	if err != nil || vp != "virtual/exact.proto" {
		t.Fatalf("ResolveVirtualPath = (%q, %v), want virtual/exact.proto", vp, err)
	}
	discovered, err := res.DiscoverProtoFiles()
	if err != nil || !slices.Equal(discovered, []string{"virtual/exact.proto"}) {
		t.Fatalf("DiscoverProtoFiles = (%v, %v), want [virtual/exact.proto]", discovered, err)
	}

	t.Run("symlinks", func(t *testing.T) {
		symlinkFile := filepath.Join(tmp, "link_schema.proto")
		mustSymlinkOrSkipOnWindows(t, realFile, symlinkFile)

		// Symlink on exact-file mapping must fail closed by default and succeed when AllowExternalSymlinks is true.
		resStrictLink, err := NewMappings(DefaultOptions(), Mapping{VirtualPrefix: "virtual/link.proto", DiskPath: symlinkFile})
		if err != nil {
			t.Fatalf("NewMappings(strict link): %v", err)
		}
		if _, err := resStrictLink.Open("virtual/link.proto"); err == nil || errors.Is(err, source.ErrNotFound) {
			t.Fatalf("expected symlink rejection error on Open, got %v", err)
		}
		if _, err := resStrictLink.ResolveDiskPath("virtual/link.proto"); err == nil || errors.Is(err, source.ErrNotFound) {
			t.Fatalf("expected symlink rejection error on ResolveDiskPath, got %v", err)
		}
		if strictDisc, err := resStrictLink.DiscoverProtoFiles(); err != nil || len(strictDisc) != 0 {
			t.Fatalf("DiscoverProtoFiles(strict link) = (%v, %v), want ([], nil)", strictDisc, err)
		}

		resAllowLink, err := NewMappings(Options{AllowExternalSymlinks: true}, Mapping{VirtualPrefix: "virtual/link.proto", DiskPath: symlinkFile})
		if err != nil {
			t.Fatalf("NewMappings(allow link): %v", err)
		}
		if gotLink, err := resAllowLink.Open("virtual/link.proto"); err != nil || !bytes.Equal(gotLink, wantBytes) {
			t.Fatalf("Open(virtual/link.proto with AllowExternalSymlinks) = (%q, %v)", gotLink, err)
		}
		if allowDisc, err := resAllowLink.DiscoverProtoFiles(); err != nil || !slices.Equal(allowDisc, []string{"virtual/link.proto"}) {
			t.Fatalf("DiscoverProtoFiles(allow link) = (%v, %v), want [virtual/link.proto]", allowDisc, err)
		}

		// Prefix directory mapping whose root DiskPath is itself a symlink to a directory:
		// Open and DiscoverProtoFiles must both admit interior files confined to that directory,
		// while failing closed on interior symlinks escaping the root without falling through to a fallback root.
		realVendorDir := filepath.Join(tmp, "real_vendor")
		outsideSecret := filepath.Join(tmp, "outside_secret.proto")
		fallbackRoot := filepath.Join(tmp, "fallback_root")
		if err := os.MkdirAll(realVendorDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(fallbackRoot, "vendor"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(realVendorDir, "good.proto"), wantBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outsideSecret, []byte("syntax = \"proto3\";\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustSymlinkOrSkipOnWindows(t, outsideSecret, filepath.Join(realVendorDir, "escape.proto"))
		if err := os.WriteFile(filepath.Join(fallbackRoot, "vendor", "escape.proto"), []byte("syntax = \"proto3\";\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fallbackRoot, "fallback_only.proto"), wantBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		symlinkVendorDir := filepath.Join(tmp, "vendor_dir_link")
		mustSymlinkOrSkipOnWindows(t, realVendorDir, symlinkVendorDir)

		resPrefixedDirLink, err := NewMappings(
			DefaultOptions(),
			Mapping{VirtualPrefix: "vendor", DiskPath: symlinkVendorDir},
			Mapping{VirtualPrefix: "", DiskPath: fallbackRoot},
		)
		if err != nil {
			t.Fatalf("NewMappings(prefixed symlink dir): %v", err)
		}
		if gotGood, err := resPrefixedDirLink.Open("vendor/good.proto"); err != nil || !bytes.Equal(gotGood, wantBytes) {
			t.Fatalf("Open(vendor/good.proto) = (%q, %v), want %q", gotGood, err, wantBytes)
		}
		if _, err := resPrefixedDirLink.Open("vendor/escape.proto"); err == nil || errors.Is(err, source.ErrNotFound) {
			t.Fatalf("Open(vendor/escape.proto) = %v, want fail-closed confinement error without fallback", err)
		}
		prefixedDisc, err := resPrefixedDirLink.DiscoverProtoFiles()
		if err != nil || !slices.Equal(prefixedDisc, []string{"fallback_only.proto", "vendor/good.proto"}) {
			t.Fatalf("DiscoverProtoFiles(prefixed symlink dir) = (%v, %v), want [fallback_only.proto vendor/good.proto]", prefixedDisc, err)
		}
	})
}

func TestDiscoverProtoFilesBoundsSymlinkDAGAndRejectsNonRegularFiles(t *testing.T) {
	t.Parallel()

	t.Run("symlink_dag_bounded", func(t *testing.T) {
		tmp := t.TempDir()
		const levels = 20
		for i := 0; i <= levels; i++ {
			if err := os.MkdirAll(filepath.Join(tmp, fmt.Sprintf("d%02d", i)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(tmp, fmt.Sprintf("d%02d", levels), "leaf.proto"), []byte("syntax = \"proto3\";\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for i := range levels {
			parent := filepath.Join(tmp, fmt.Sprintf("d%02d", i))
			target := filepath.Join("..", fmt.Sprintf("d%02d", i+1))
			mustSymlinkOrSkipOnWindows(t, target, filepath.Join(parent, "a"))
			mustSymlinkOrSkipOnWindows(t, target, filepath.Join(parent, "b"))
		}
		res, err := New(tmp)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := res.DiscoverProtoFiles(); err == nil {
			t.Fatal("expected DiscoverProtoFiles to abort exponential symlink DAG with traversal limit error")
		}
	})

	t.Run("non_regular_files_rejected", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX device/FIFO checks apply to Unix hosts")
		}
		// Exact mapping to character device /dev/null must be rejected as non-regular.
		devRes, err := NewMappings(Options{AllowExternalSymlinks: true}, Mapping{
			VirtualPrefix: "dev.proto",
			DiskPath:      "/dev/null",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := devRes.Open("dev.proto"); !errors.Is(err, source.ErrNotFound) {
			t.Fatalf("Open(/dev/null) = %v, want ErrNotFound", err)
		}
		if _, err := devRes.ResolveDiskPath("dev.proto"); !errors.Is(err, source.ErrNotFound) {
			t.Fatalf("ResolveDiskPath(/dev/null) = %v, want ErrNotFound", err)
		}
		if _, err := devRes.ResolveVirtualPath("/dev/null"); !errors.Is(err, source.ErrNotFound) {
			t.Fatalf("ResolveVirtualPath(/dev/null) = %v, want ErrNotFound", err)
		}
		if disc, err := devRes.DiscoverProtoFiles(); err != nil || len(disc) != 0 {
			t.Fatalf("DiscoverProtoFiles(/dev/null) = (%v, %v), want ([], nil)", disc, err)
		}

		// Named pipe (FIFO) must be skipped by DiscoverProtoFiles and rejected by Open without blocking.
		tmp := t.TempDir()
		fifoPath := filepath.Join(tmp, "hang.proto")
		if out, err := exec.Command("mkfifo", fifoPath).CombinedOutput(); err != nil {
			if errors.Is(err, exec.ErrNotFound) {
				t.Skip("mkfifo not available")
			}
			t.Fatalf("mkfifo failed: %v (%s)", err, out)
		}
		res, err := New(tmp)
		if err != nil {
			t.Fatal(err)
		}
		if disc, err := res.DiscoverProtoFiles(); err != nil || len(disc) != 0 {
			t.Fatalf("DiscoverProtoFiles(FIFO) = (%v, %v), want ([], nil)", disc, err)
		}
		if _, err := res.Open("hang.proto"); !errors.Is(err, source.ErrNotFound) {
			t.Fatalf("Open(FIFO) = %v, want ErrNotFound", err)
		}
		if _, err := res.ResolveDiskPath("hang.proto"); !errors.Is(err, source.ErrNotFound) {
			t.Fatalf("ResolveDiskPath(FIFO) = %v, want ErrNotFound", err)
		}
		if _, err := res.ResolveVirtualPath(fifoPath); !errors.Is(err, source.ErrNotFound) {
			t.Fatalf("ResolveVirtualPath(FIFO) = %v, want ErrNotFound", err)
		}
	})
}

func BenchmarkDiscoverProtoFiles(b *testing.B) {
	tmp := b.TempDir()
	primaryRoot := filepath.Join(tmp, "proto")
	vendorRoot := filepath.Join(tmp, "vendor")
	for pkgIdx := range 10 {
		for fileIdx := range 10 {
			p1 := filepath.Join(primaryRoot, fmt.Sprintf("acme/svc_%02d/v1/msg_%02d.proto", pkgIdx, fileIdx))
			if err := os.MkdirAll(filepath.Dir(p1), 0o755); err != nil {
				b.Fatal(err)
			}
			if err := os.WriteFile(p1, []byte("edition = \"2024\";\n"), 0o644); err != nil {
				b.Fatal(err)
			}
		}
		p2 := filepath.Join(vendorRoot, fmt.Sprintf("dep/lib_%02d/v1/ext.proto", pkgIdx))
		if err := os.MkdirAll(filepath.Dir(p2), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(p2, []byte("edition = \"2024\";\n"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	res, err := New(primaryRoot, vendorRoot)
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	for b.Loop() {
		files, err := res.DiscoverProtoFiles()
		if err != nil || len(files) != 110 {
			b.Fatalf("DiscoverProtoFiles = (%d, %v), want 110 files", len(files), err)
		}
		runtime.KeepAlive(files)
	}
}
