package testoracle

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestDefaultPinCloneIsolation(t *testing.T) {
	t.Parallel()

	p1 := DefaultPin()
	if p1.Version == "" || p1.VersionLine == "" || p1.Tag == "" || len(p1.Commit) != 40 || p1.AcquisitionRepo == "" ||
		p1.AbseilTag == "" || len(p1.AbseilCommit) != 40 || p1.AbseilRepo == "" || len(p1.CMakeArgs) == 0 {
		t.Fatalf("DefaultPin() has unset fields: %+v", p1)
	}

	origArg := p1.CMakeArgs[0]
	p1.CMakeArgs[0] = "-DMUTATED=ON"

	p2 := DefaultPin()
	if p2.CMakeArgs[0] != origArg {
		t.Fatalf("DefaultPin() aliased backing slice: got %q, want %q", p2.CMakeArgs[0], origArg)
	}

	cloned := p2.Clone()
	cloned.CMakeArgs[0] = "-DCLONED=ON"
	if p2.CMakeArgs[0] != origArg {
		t.Fatalf("Clone() aliased CMakeArgs: got %q, want %q", p2.CMakeArgs[0], origArg)
	}
}

func TestPinGenerationIDSensitivity(t *testing.T) {
	t.Parallel()

	base := DefaultPin()
	baseID := base.GenerationID()
	if !strings.HasPrefix(baseID, "protoc-"+base.Version+"-"+base.Commit[:12]+"-") {
		t.Fatalf("unexpected GenerationID format: %q", baseID)
	}

	mutations := []struct {
		name   string
		mutate func(*PinSpec)
	}{
		{"version", func(p *PinSpec) { p.Version = p.Version + ".1" }},
		{"version_line", func(p *PinSpec) { p.VersionLine = p.VersionLine + "-alt" }},
		{"tag", func(p *PinSpec) { p.Tag = p.Tag + "-rc1" }},
		{"commit", func(p *PinSpec) { p.Commit = strings.Repeat("a", 40) }},
		{"repo", func(p *PinSpec) { p.AcquisitionRepo = "https://example.invalid/protobuf.git" }},
		{"abseil_tag", func(p *PinSpec) { p.AbseilTag = "20990101.0" }},
		{"abseil_commit", func(p *PinSpec) { p.AbseilCommit = strings.Repeat("b", 40) }},
		{"abseil_repo", func(p *PinSpec) { p.AbseilRepo = "https://example.invalid/abseil.git" }},
		{"cmake_arg_change", func(p *PinSpec) { p.CMakeArgs[0] = "-DCMAKE_BUILD_TYPE=RelWithDebInfo" }},
		{"cmake_arg_append", func(p *PinSpec) { p.CMakeArgs = append(p.CMakeArgs, "-DEXTRA=1") }},
		{"short_commit", func(p *PinSpec) { p.Commit = "deadbeef" }},
	}

	seen := map[string]string{"base": baseID}
	for _, tc := range mutations {
		cand := base.Clone()
		tc.mutate(&cand)
		got := cand.GenerationID()
		if prev, exists := seen[got]; exists {
			t.Fatalf("mutation %q collided with %q on GenerationID %q", tc.name, prev, got)
		}
		seen[got] = tc.name
	}

	rapid.Check(t, func(rt *rapid.T) {
		p := PinSpec{
			Version:         rapid.StringMatching(`[0-9]{1,3}\.[0-9]{1,3}`).Draw(rt, "version"),
			VersionLine:     rapid.StringMatching(`libprotoc [0-9]+\.[0-9]+`).Draw(rt, "versionLine"),
			Tag:             rapid.StringMatching(`v[0-9]+\.[0-9]+`).Draw(rt, "tag"),
			Commit:          rapid.StringMatching(`[0-9a-f]{4,40}`).Draw(rt, "commit"),
			AcquisitionRepo: rapid.StringMatching(`https://example\.com/[a-z]{1,8}\.git`).Draw(rt, "repo"),
			AbseilTag:       rapid.StringMatching(`[0-9]{8}\.[0-9]`).Draw(rt, "abslTag"),
			AbseilCommit:    rapid.StringMatching(`[0-9a-f]{4,40}`).Draw(rt, "abslCommit"),
			AbseilRepo:      rapid.StringMatching(`https://example\.com/[a-z]{1,8}\.git`).Draw(rt, "abslRepo"),
			CMakeArgs:       rapid.SliceOfN(rapid.StringMatching(`-D[A-Z_]{1,8}=[A-Z0-9]{1,6}`), 0, 5).Draw(rt, "cmake"),
		}
		if p.GenerationID() != p.Clone().GenerationID() {
			rt.Fatalf("GenerationID is non-deterministic for %+v", p)
		}
		pAlt := p.Clone()
		pAlt.CMakeArgs = append(pAlt.CMakeArgs, "-DDIFF=1")
		if p.GenerationID() == pAlt.GenerationID() {
			rt.Fatalf("GenerationID insensitive to appended CMake arg: %+v", p)
		}
	})
}

func TestRefusedErrorFormattingAndUnwrap(t *testing.T) {
	t.Parallel()

	err := &RefusedError{
		Binary: "/nonexistent/protoc",
		Pin:    "v0.0@deadbeef",
		Found:  "libprotoc 0.1",
		Reason: "version mismatch",
	}
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("errors.Is(RefusedError, ErrRefused) = false, want true")
	}
	msg := err.Error()
	for _, sub := range []string{"conformance oracle refused", "v0.0@deadbeef", "/nonexistent/protoc", "version mismatch", "libprotoc 0.1"} {
		if !strings.Contains(msg, sub) {
			t.Fatalf("RefusedError.Error() = %q, missing %q", msg, sub)
		}
	}
}

func TestManagedPathsAndRepoRoot(t *testing.T) {
	t.Parallel()

	root, err := RepoRoot()
	if err != nil {
		t.Fatalf("RepoRoot() error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("RepoRoot() %q missing go.mod: %v", root, err)
	}

	pin := DefaultPin()
	if got, want := ManagedSourceDir(root), filepath.Join(root, ".ref", "protobuf"); got != want {
		t.Fatalf("ManagedSourceDir = %q, want %q", got, want)
	}
	if got, want := ManagedAbseilSourceDir(root), filepath.Join(root, ".ref", "abseil-cpp"); got != want {
		t.Fatalf("ManagedAbseilSourceDir = %q, want %q", got, want)
	}
	genDir := ManagedGenerationDir(root, pin)
	if got, want := ManagedProtocBinaryPath(root, pin), filepath.Join(genDir, "bin", protocExecutableName()); got != want {
		t.Fatalf("ManagedProtocBinaryPath = %q, want %q", got, want)
	}
	if got, want := ManagedIncludeDir(root, pin), filepath.Join(genDir, "include"); got != want {
		t.Fatalf("ManagedIncludeDir = %q, want %q", got, want)
	}
}
