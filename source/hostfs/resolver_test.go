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
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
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
			var pathErr *os.PathError
			if _, err := r.Open("escaped.proto"); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &pathErr) {
				t.Fatalf("Open(escaped.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
			}
			pathErr = nil
			if _, err := r.ResolveDiskPath("escaped.proto"); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &pathErr) {
				t.Fatalf("ResolveDiskPath(escaped.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
			}
			pathErr = nil
			if _, err := r.ResolveVirtualPath(filepath.Join(rootA, "escaped.proto")); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &pathErr) {
				t.Fatalf("ResolveVirtualPath(rootA/escaped.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
			}
			pathErr = nil
			if _, err := r.ResolveVirtualPath(filepath.Join(rootB, "escaped.proto")); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &pathErr) {
				t.Fatalf("ResolveVirtualPath(rootB/escaped.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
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

		// Symlinked directory escaping root (`sym_out -> outsideDir/deep`) and symlinked `sym_out/../shared.proto` traversal!
		outsideSub := filepath.Join(outsideDir, "deep")
		mustWrite(filepath.Join(outsideDir, "shared.proto"), "outside shared\n")
		mustWrite(filepath.Join(outsideSub, "outside_dir.proto"), "syntax = \"proto3\"; // outside dir symlink\n")
		mustWrite(filepath.Join(rootB, "sym_out", "outside_dir.proto"), "syntax = \"proto3\"; // shadowed behind fail-closed dir symlink\n")
		if symErr := os.Symlink(outsideSub, filepath.Join(rootA, "sym_out")); symErr == nil {
			tricky := rootA + string(filepath.Separator) + "sym_out" + string(filepath.Separator) + ".." + string(filepath.Separator) + "shared.proto"
			if _, err := permissiveBoth.ResolveVirtualPath(tricky); !errors.Is(err, ErrUnmapped) {
				t.Fatalf("expected ErrUnmapped on symlinked .. traversal, got %v", err)
			}
			var pathErr *os.PathError
			if _, err := r.Open("sym_out/outside_dir.proto"); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &pathErr) {
				t.Fatalf("Open(sym_out/outside_dir.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
			}
			pathErr = nil
			if _, err := r.ResolveDiskPath("sym_out/outside_dir.proto"); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &pathErr) {
				t.Fatalf("ResolveDiskPath(sym_out/outside_dir.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
			}
			pathErr = nil
			if _, err := r.ResolveVirtualPath(filepath.Join(rootA, "sym_out", "outside_dir.proto")); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &pathErr) {
				t.Fatalf("ResolveVirtualPath(rootA/sym_out/outside_dir.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
			}
			pathErr = nil
			if _, err := r.ResolveVirtualPath(filepath.Join(rootB, "sym_out", "outside_dir.proto")); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &pathErr) {
				t.Fatalf("ResolveVirtualPath(rootB/sym_out/outside_dir.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
			}

			// Verify DiscoverProtoFiles helpers (`probePrepared`, `readDirEntries`, and `walkMappingDir`
			// on an escaping directory symlink) wrap *os.Root escape refusals in ErrExternalSymlink!
			pms, pErr := r.prepareMappings()
			if pErr != nil {
				t.Fatalf("prepareMappings: %v", pErr)
			}
			pathErr = nil
			if _, prErr := r.probePrepared(pms[0], "sym_out/outside_dir.proto"); !errors.Is(prErr, ErrExternalSymlink) || !errors.As(prErr, &pathErr) {
				closePreparedMappings(pms)
				t.Fatalf("probePrepared(sym_out/outside_dir.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", prErr)
			}
			pathErr = nil
			if _, rdErr := readDirEntries(pms[0].root, "sym_out", filepath.Join(rootA, "sym_out")); !errors.Is(rdErr, ErrExternalSymlink) || !errors.As(rdErr, &pathErr) {
				closePreparedMappings(pms)
				t.Fatalf("readDirEntries(sym_out) = %v, want ErrExternalSymlink wrapping *os.PathError", rdErr)
			}
			pathErr = nil
			if wErr := r.walkMappingDir(
				0, pms[0].mapping, pms[0].root, "sym_out", filepath.Join(rootA, "sym_out"),
				[]os.FileInfo{pms[0].info}, 1, true, &walkBudget{}, func(int, string) {},
			); !errors.Is(wErr, ErrExternalSymlink) || !errors.As(wErr, &pathErr) {
				closePreparedMappings(pms)
				t.Fatalf("walkMappingDir(sym_out) = %v, want ErrExternalSymlink wrapping *os.PathError", wErr)
			}
			closePreparedMappings(pms)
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
		if slices.Contains(discWithDirSym, "sym_out/outside_dir.proto") {
			t.Fatalf("DiscoverProtoFiles leaked shadowed or external sym_out/outside_dir.proto: %v", discWithDirSym)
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

type hostfsRelFilePlan struct {
	relPath string
	tag     string
}

type hostfsLayerPlan struct {
	isExactFile   bool
	virtualPrefix string
	exactPath     string
	exactTag      string
	files         []hostfsRelFilePlan
}

func TestMultiRootPrecedenceAndRoundTripRapid(t *testing.T) {
	t.Parallel()

	baseTmp := t.TempDir()
	iter := 0

	segGen := protogen.IdentGen("")
	vpathGen := rapid.Custom(func(rt *rapid.T) string {
		segs := rapid.SliceOfN(segGen, 1, 3).Draw(rt, "vp_segs")
		return strings.Join(segs, "/") + ".proto"
	})
	relFileGen := rapid.Custom(func(rt *rapid.T) hostfsRelFilePlan {
		return hostfsRelFilePlan{
			relPath: vpathGen.Draw(rt, "rel_path"),
			tag:     segGen.Draw(rt, "tag"),
		}
	})
	dirLayerGen := rapid.Custom(func(rt *rapid.T) hostfsLayerPlan {
		prefixSegs := rapid.SliceOfN(segGen, 0, 2).Draw(rt, "prefix_segs")
		return hostfsLayerPlan{
			virtualPrefix: strings.Join(prefixSegs, "/"),
			files:         rapid.SliceOfN(relFileGen, 0, 4).Draw(rt, "dir_files"),
		}
	})
	exactLayerGen := rapid.Custom(func(rt *rapid.T) hostfsLayerPlan {
		return hostfsLayerPlan{
			isExactFile: true,
			exactPath:   vpathGen.Draw(rt, "exact_path"),
			exactTag:    segGen.Draw(rt, "exact_tag"),
		}
	})
	layerGen := rapid.OneOf(dirLayerGen, exactLayerGen)

	type diskEntry struct {
		layerIdx int
		diskPath string
		content  []byte
	}

	rapid.Check(t, func(rt *rapid.T) {
		layers := rapid.SliceOfN(layerGen, 1, 4).Draw(rt, "layers")
		queries := rapid.SliceOfN(vpathGen, 1, 4).Draw(rt, "queries")

		iter++
		caseDir := filepath.Join(baseTmp, fmt.Sprintf("case_%d", iter))
		if err := os.MkdirAll(caseDir, 0o755); err != nil {
			rt.Fatalf("MkdirAll(caseDir): %v", err)
		}

		mappings := make([]Mapping, 0, len(layers))
		entriesByVP := make(map[string][]diskEntry)

		for idx, layer := range layers {
			if layer.isExactFile {
				diskFile := filepath.Join(caseDir, fmt.Sprintf("exact_%d.proto", idx))
				body := fmt.Appendf(nil, "layer=%d vp=%s tag=%s\n", idx, layer.exactPath, layer.exactTag)
				if err := os.WriteFile(diskFile, body, 0o644); err != nil {
					rt.Fatalf("WriteFile(exact): %v", err)
				}
				m, err := ParseFlag(layer.exactPath + "=" + diskFile)
				if err != nil {
					rt.Fatalf("ParseFlag(exact): %v", err)
				}
				mappings = append(mappings, m)
				entriesByVP[layer.exactPath] = append(entriesByVP[layer.exactPath], diskEntry{
					layerIdx: idx,
					diskPath: diskFile,
					content:  body,
				})
				continue
			}

			diskDir := filepath.Join(caseDir, fmt.Sprintf("dir_%d", idx))
			if err := os.MkdirAll(diskDir, 0o755); err != nil {
				rt.Fatalf("MkdirAll(diskDir): %v", err)
			}
			flagSpec := diskDir
			if layer.virtualPrefix != "" {
				flagSpec = layer.virtualPrefix + "=" + diskDir
			}
			m, err := ParseFlag(flagSpec)
			if err != nil {
				rt.Fatalf("ParseFlag(%q): %v", flagSpec, err)
			}
			mappings = append(mappings, m)

			seenInLayer := make(map[string]bool, len(layer.files))
			for _, f := range layer.files {
				if seenInLayer[f.relPath] {
					continue
				}
				seenInLayer[f.relPath] = true
				vp := joinVirtualPrefix(layer.virtualPrefix, f.relPath)
				fullDisk := filepath.Join(diskDir, filepath.FromSlash(f.relPath))
				if err := os.MkdirAll(filepath.Dir(fullDisk), 0o755); err != nil {
					rt.Fatalf("MkdirAll(parent): %v", err)
				}
				body := fmt.Appendf(nil, "layer=%d vp=%s tag=%s\n", idx, vp, f.tag)
				if err := os.WriteFile(fullDisk, body, 0o644); err != nil {
					rt.Fatalf("WriteFile(%q): %v", fullDisk, err)
				}
				entriesByVP[vp] = append(entriesByVP[vp], diskEntry{
					layerIdx: idx,
					diskPath: fullDisk,
					content:  body,
				})
			}
		}

		res, err := NewMappings(DefaultOptions(), mappings...)
		if err != nil {
			rt.Fatalf("NewMappings: %v", err)
		}

		wantDiscovered := make([]string, 0, len(entriesByVP))
		for vp := range entriesByVP {
			wantDiscovered = append(wantDiscovered, vp)
		}
		slices.Sort(wantDiscovered)

		gotDiscovered, err := res.DiscoverProtoFiles()
		if err != nil {
			rt.Fatalf("DiscoverProtoFiles: %v", err)
		}
		if !slices.Equal(gotDiscovered, wantDiscovered) {
			rt.Fatalf("DiscoverProtoFiles = %v, want %v", gotDiscovered, wantDiscovered)
		}

		for _, vp := range wantDiscovered {
			candidates := entriesByVP[vp]
			winner := candidates[0]

			got, openErr := res.Open(vp)
			if openErr != nil || !bytes.Equal(got, winner.content) {
				rt.Fatalf("Open(%q) = (%q, %v), want %q", vp, got, openErr, winner.content)
			}
			diskWinner, dErr := res.ResolveDiskPath(vp)
			if dErr != nil || diskWinner != winner.diskPath {
				rt.Fatalf("ResolveDiskPath(%q) = (%q, %v), want %q", vp, diskWinner, dErr, winner.diskPath)
			}
			roundVP, vErr := res.ResolveVirtualPath(diskWinner)
			if vErr != nil || roundVP != vp {
				rt.Fatalf("ResolveVirtualPath(%q) = (%q, %v), want %q", diskWinner, roundVP, vErr, vp)
			}
			for _, shadowed := range candidates[1:] {
				_, sErr := res.ResolveVirtualPath(shadowed.diskPath)
				var se *ShadowedError
				if !errors.Is(sErr, ErrShadowed) || !errors.As(sErr, &se) {
					rt.Fatalf("ResolveVirtualPath(%q) = %v, want *ShadowedError", shadowed.diskPath, sErr)
				}
				if se.VirtualPath != vp || se.ShadowingDiskPath != winner.diskPath {
					rt.Fatalf("ShadowedError = %+v, want vp=%q shadowing=%q", se, vp, winner.diskPath)
				}
			}
		}

		for _, q := range queries {
			if _, ok := entriesByVP[q]; ok {
				continue
			}
			if _, openErr := res.Open(q); !errors.Is(openErr, source.ErrNotFound) {
				rt.Fatalf("Open(missing %q) = %v, want source.ErrNotFound", q, openErr)
			}
			if _, dErr := res.ResolveDiskPath(q); !errors.Is(dErr, source.ErrNotFound) {
				rt.Fatalf("ResolveDiskPath(missing %q) = %v, want source.ErrNotFound", q, dErr)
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

		// Symlink on exact-file mapping must fail closed by default with ErrExternalSymlink
		// and succeed when AllowExternalSymlinks is true.
		resStrictLink, err := NewMappings(DefaultOptions(), Mapping{VirtualPrefix: "virtual/link.proto", DiskPath: symlinkFile})
		if err != nil {
			t.Fatalf("NewMappings(strict link): %v", err)
		}
		if _, err := resStrictLink.Open("virtual/link.proto"); !errors.Is(err, ErrExternalSymlink) {
			t.Fatalf("Open(strict exact symlink) = %v, want ErrExternalSymlink", err)
		}
		if _, err := resStrictLink.ResolveDiskPath("virtual/link.proto"); !errors.Is(err, ErrExternalSymlink) {
			t.Fatalf("ResolveDiskPath(strict exact symlink) = %v, want ErrExternalSymlink", err)
		}
		if _, err := resStrictLink.ResolveVirtualPath(symlinkFile); !errors.Is(err, ErrExternalSymlink) {
			t.Fatalf("ResolveVirtualPath(strict exact symlink) = %v, want ErrExternalSymlink", err)
		}
		if strictDisc, err := resStrictLink.DiscoverProtoFiles(); err != nil || len(strictDisc) != 0 {
			t.Fatalf("DiscoverProtoFiles(strict link) = (%v, %v), want ([], nil)", strictDisc, err)
		}
		strictPMs, err := resStrictLink.prepareMappings()
		if err != nil {
			t.Fatalf("prepareMappings(strict link): %v", err)
		}
		defer closePreparedMappings(strictPMs)
		if _, pErr := resStrictLink.probePrepared(strictPMs[0], "virtual/link.proto"); !errors.Is(pErr, ErrExternalSymlink) {
			t.Fatalf("probePrepared(strict exact symlink) = %v, want ErrExternalSymlink", pErr)
		}

		// Lower-precedence regular file behind a fail-closed exact-file symlink mapping must NOT leak in DiscoverProtoFiles.
		fallbackExactDir := filepath.Join(tmp, "fallback_exact_dir")
		if err := os.MkdirAll(filepath.Join(fallbackExactDir, "virtual"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fallbackExactDir, "virtual", "link.proto"), wantBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		resStrictWithFallback, err := NewMappings(
			DefaultOptions(),
			Mapping{VirtualPrefix: "virtual/link.proto", DiskPath: symlinkFile},
			Mapping{DiskPath: fallbackExactDir},
		)
		if err != nil {
			t.Fatal(err)
		}
		if disc, err := resStrictWithFallback.DiscoverProtoFiles(); err != nil || len(disc) != 0 {
			t.Fatalf("DiscoverProtoFiles(strict exact symlink shadowing fallback) = (%v, %v), want ([], nil)", disc, err)
		}

		// Mid-open file identity mismatch fails closed with ErrExternalSymlink.
		otherFile := filepath.Join(tmp, "other_schema.proto")
		if err := os.WriteFile(otherFile, []byte("syntax = \"proto3\";\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		infoReal, err := os.Stat(realFile)
		if err != nil {
			t.Fatal(err)
		}
		infoOther, err := os.Stat(otherFile)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkConfinedFileIdentity(realFile, infoReal, infoReal); err != nil {
			t.Fatalf("checkConfinedFileIdentity(same file) = %v, want nil", err)
		}
		if err := checkConfinedFileIdentity(realFile, infoReal, infoOther); !errors.Is(err, ErrExternalSymlink) {
			t.Fatalf("checkConfinedFileIdentity(swapped file) = %v, want ErrExternalSymlink", err)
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
		var vendorPathErr *os.PathError
		if _, err := resPrefixedDirLink.Open("vendor/escape.proto"); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &vendorPathErr) {
			t.Fatalf("Open(vendor/escape.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
		}
		vendorPathErr = nil
		if _, err := resPrefixedDirLink.ResolveDiskPath("vendor/escape.proto"); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &vendorPathErr) {
			t.Fatalf("ResolveDiskPath(vendor/escape.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
		}
		vendorPathErr = nil
		if _, err := resPrefixedDirLink.ResolveVirtualPath(filepath.Join(symlinkVendorDir, "escape.proto")); !errors.Is(err, ErrExternalSymlink) || !errors.As(err, &vendorPathErr) {
			t.Fatalf("ResolveVirtualPath(vendor/escape.proto) = %v, want ErrExternalSymlink wrapping *os.PathError", err)
		}
		prefixedDisc, err := resPrefixedDirLink.DiscoverProtoFiles()
		if err != nil || !slices.Equal(prefixedDisc, []string{"fallback_only.proto", "vendor/good.proto"}) {
			t.Fatalf("DiscoverProtoFiles(prefixed symlink dir) = (%v, %v), want [fallback_only.proto vendor/good.proto]", prefixedDisc, err)
		}

		// Direct boundary checks on wrapRootEscapeError (nil root, nil err, non-escape err, closed root, escape err).
		openRoot, err := os.OpenRoot(realVendorDir)
		if err != nil {
			t.Fatalf("os.OpenRoot: %v", err)
		}
		defer openRoot.Close()
		if got := wrapRootEscapeError(openRoot, nil); got != nil {
			t.Fatalf("wrapRootEscapeError(openRoot, nil) = %v, want nil", got)
		}
		if got := wrapRootEscapeError(nil, os.ErrPermission); !errors.Is(got, os.ErrPermission) || errors.Is(got, ErrExternalSymlink) {
			t.Fatalf("wrapRootEscapeError(nil, ErrPermission) = %v, want untouched ErrPermission", got)
		}
		if got := wrapRootEscapeError(openRoot, os.ErrPermission); !errors.Is(got, os.ErrPermission) || errors.Is(got, ErrExternalSymlink) {
			t.Fatalf("wrapRootEscapeError(openRoot, ErrPermission) = %v, want untouched ErrPermission", got)
		}
		_, rawEscErr := openRoot.Stat("..")
		var wrappedPathErr *os.PathError
		if got := wrapRootEscapeError(openRoot, rawEscErr); !errors.Is(got, ErrExternalSymlink) || !errors.As(got, &wrappedPathErr) {
			t.Fatalf("wrapRootEscapeError(openRoot, rawEscErr) = %v, want ErrExternalSymlink wrapping *os.PathError", got)
		}
		closedRoot, err := os.OpenRoot(realVendorDir)
		if err != nil {
			t.Fatalf("os.OpenRoot(closedRoot): %v", err)
		}
		_ = closedRoot.Close()
		_, closedErr := closedRoot.Open(".")
		if got := wrapRootEscapeError(closedRoot, closedErr); !errors.Is(got, os.ErrClosed) || errors.Is(got, ErrExternalSymlink) {
			t.Fatalf("wrapRootEscapeError(closedRoot, closedErr) = %v, want untouched os.ErrClosed", got)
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
		if _, err := res.DiscoverProtoFiles(); !errors.Is(err, ErrSymlinkLimit) {
			t.Fatalf("DiscoverProtoFiles(exponential symlink DAG) = %v, want ErrSymlinkLimit", err)
		}

		leafDir := filepath.Join(tmp, fmt.Sprintf("d%02d", levels))
		leafDirInfo, err := os.Stat(leafDir)
		if err != nil {
			t.Fatal(err)
		}
		var atLimit []string
		if err := res.walkMappingDir(
			0, Mapping{DiskPath: tmp}, nil, "", leafDir,
			[]os.FileInfo{leafDirInfo}, 1, true, &walkBudget{symlinkDirVisits: maxSymlinkDirVisits - 1},
			func(_ int, vp string) { atLimit = append(atLimit, vp) },
		); err != nil || !slices.Equal(atLimit, []string{"leaf.proto"}) {
			t.Fatalf("walkMappingDir at maxSymlinkDirVisits = (%v, %v), want ([leaf.proto], nil)", atLimit, err)
		}
		if err := res.walkMappingDir(
			0, Mapping{DiskPath: tmp}, nil, "", leafDir,
			[]os.FileInfo{leafDirInfo}, 1, true, &walkBudget{symlinkDirVisits: maxSymlinkDirVisits},
			func(int, string) {},
		); !errors.Is(err, ErrSymlinkLimit) {
			t.Fatalf("walkMappingDir above maxSymlinkDirVisits = %v, want ErrSymlinkLimit", err)
		}
	})

	t.Run("symlink_depth_bounded", func(t *testing.T) {
		tmp := t.TempDir()
		hop0 := filepath.Join(tmp, "hop_00")
		hop1 := filepath.Join(tmp, "hop_01")
		for _, dir := range []string{hop0, hop1} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(hop1, "leaf.proto"), []byte("syntax = \"proto3\";\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustSymlinkOrSkipOnWindows(t, filepath.Join("..", "hop_01"), filepath.Join(hop0, "next"))

		res, err := NewMappings(Options{AllowExternalSymlinks: true}, Mapping{DiskPath: tmp})
		if err != nil {
			t.Fatal(err)
		}
		hop0Info, err := os.Stat(hop0)
		if err != nil {
			t.Fatal(err)
		}
		// Exact boundary: symlinkDepth == maxSymlinkDirDepth-1 admits the final hop,
		// whereas symlinkDepth == maxSymlinkDirDepth rejects it with ErrSymlinkLimit.
		var visited []string
		if err := res.walkMappingDir(
			0, Mapping{DiskPath: tmp}, nil, "hop_00", hop0,
			[]os.FileInfo{hop0Info}, maxSymlinkDirDepth-1, true, &walkBudget{},
			func(_ int, vp string) { visited = append(visited, vp) },
		); err != nil || !slices.Equal(visited, []string{"hop_00/next/leaf.proto"}) {
			t.Fatalf("walkMappingDir at maxSymlinkDirDepth-1 = (%v, %v), want ([hop_00/next/leaf.proto], nil)", visited, err)
		}
		if err := res.walkMappingDir(
			0, Mapping{DiskPath: tmp}, nil, "hop_00", hop0,
			[]os.FileInfo{hop0Info}, maxSymlinkDirDepth, true, &walkBudget{},
			func(int, string) {},
		); !errors.Is(err, ErrSymlinkLimit) {
			t.Fatalf("walkMappingDir at maxSymlinkDirDepth = %v, want ErrSymlinkLimit", err)
		}

		if runtime.GOOS == "linux" {
			// Linux MAXSYMLINKS (40) exceeds maxSymlinkDirDepth (32), allowing an
			// end-to-end 33-hop chain through DiscoverProtoFiles without ELOOP.
			chainTmp := t.TempDir()
			const chainDepth = maxSymlinkDirDepth + 1
			for i := 0; i <= chainDepth; i++ {
				if err := os.MkdirAll(filepath.Join(chainTmp, fmt.Sprintf("hop_%02d", i)), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(chainTmp, fmt.Sprintf("hop_%02d", chainDepth), "leaf.proto"), []byte("syntax = \"proto3\";\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			for i := range chainDepth {
				parent := filepath.Join(chainTmp, fmt.Sprintf("hop_%02d", i))
				target := filepath.Join("..", fmt.Sprintf("hop_%02d", i+1))
				mustSymlinkOrSkipOnWindows(t, target, filepath.Join(parent, "next"))
			}
			chainRes, err := NewMappings(Options{AllowExternalSymlinks: true}, Mapping{DiskPath: chainTmp})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := chainRes.DiscoverProtoFiles(); !errors.Is(err, ErrSymlinkLimit) {
				t.Fatalf("DiscoverProtoFiles(deep symlink chain) = %v, want ErrSymlinkLimit", err)
			}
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
