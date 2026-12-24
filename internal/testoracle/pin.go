// Package testoracle owns the single authoritative upstream Protocol Buffers
// reference compiler pin, reproducible .ref/protobuf + .ref/abseil-cpp source
// and .ref/protoc-oracle build provisioning, and closed-environment
// differential conformance execution.
package testoracle

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const moduleDeclaration = "module github.com/greatliontech/protoc-go"

type sentinelError string

func (e sentinelError) Error() string { return string(e) }

// ErrRefused marks a conformance oracle refusal (missing binary, dirty or
// mismatched reference checkout, or version/manifest mismatch). Conformance
// tests fail non-zero on ErrRefused rather than skipping.
const ErrRefused sentinelError = "conformance oracle refused"

// ErrInvalidPath marks a non-canonical or traversal virtual file path supplied
// to the conformance oracle harness.
const ErrInvalidPath sentinelError = "invalid virtual file path"

// ErrInvalidRequest marks a malformed oracle invocation request (such as empty
// Targets or missing plugin directives).
const ErrInvalidRequest sentinelError = "invalid oracle compile request"

// RefusedError reports why an oracle binary or reference source checkout was
// refused, naming both the expected pin and what was observed.
type RefusedError struct {
	Binary string
	Pin    string
	Found  string
	Reason string
}

// Error implements the error interface.
func (e *RefusedError) Error() string {
	var b strings.Builder
	b.WriteString(ErrRefused.Error())
	if e.Pin != "" {
		fmt.Fprintf(&b, " (pin %s)", e.Pin)
	}
	if e.Binary != "" {
		fmt.Fprintf(&b, " [%s]", e.Binary)
	}
	if e.Reason != "" {
		fmt.Fprintf(&b, ": %s", e.Reason)
	}
	if e.Found != "" {
		fmt.Fprintf(&b, " (found %s)", e.Found)
	}
	return b.String()
}

// Unwrap returns ErrRefused so callers can match refusals via errors.Is.
func (e *RefusedError) Unwrap() error { return ErrRefused }

// PinSpec holds the single authoritative upstream reference compiler pin:
// release version, expected `--version` output line, release tag, peeled Git
// commit SHA, upstream repository URL, pinned static Abseil C++ dependency
// tag/commit/repository, and deterministic CMake configuration arguments.
type PinSpec struct {
	Version         string
	VersionLine     string
	Tag             string
	Commit          string
	AcquisitionRepo string
	AbseilTag       string
	AbseilCommit    string
	AbseilRepo      string
	CMakeArgs       []string
}

// DefaultPin returns a fresh copy of the repository's single authoritative
// Protocol Buffers reference oracle pin.
func DefaultPin() PinSpec {
	return PinSpec{
		Version:         "36.2",
		VersionLine:     "libprotoc 36.2",
		Tag:             "v36.2",
		Commit:          "2c74169b34066ceb8ddb6b882fcb3fb32d737a55",
		AcquisitionRepo: "https://github.com/protocolbuffers/protobuf.git",
		AbseilTag:       "20250512.1",
		AbseilCommit:    "76bb24329e8bf5f39704eb10d21b9a80befa7c81",
		AbseilRepo:      "https://github.com/abseil/abseil-cpp.git",
		CMakeArgs: []string{
			"-DCMAKE_BUILD_TYPE=Release",
			"-Dprotobuf_BUILD_TESTS=OFF",
			"-Dprotobuf_BUILD_CONFORMANCE=OFF",
			"-Dprotobuf_BUILD_EXAMPLES=OFF",
			"-Dprotobuf_BUILD_SHARED_LIBS=OFF",
			"-Dprotobuf_FORCE_FETCH_DEPENDENCIES=ON",
			"-Dprotobuf_WITH_ZLIB=OFF",
			"-Dprotobuf_INSTALL=ON",
		},
	}
}

// Clone returns a deep copy of p.
func (p PinSpec) Clone() PinSpec {
	p.CMakeArgs = slices.Clone(p.CMakeArgs)
	return p
}

func (p PinSpec) isZero() bool {
	return p.Version == "" &&
		p.VersionLine == "" &&
		p.Tag == "" &&
		p.Commit == "" &&
		p.AcquisitionRepo == "" &&
		p.AbseilTag == "" &&
		p.AbseilCommit == "" &&
		p.AbseilRepo == "" &&
		len(p.CMakeArgs) == 0
}

// Summary formats a human-readable identifier for p in refusal messages.
func (p PinSpec) Summary() string {
	commitPrefix := p.Commit
	if len(commitPrefix) > 12 {
		commitPrefix = commitPrefix[:12]
	}
	return fmt.Sprintf("%s@%s (%s)", p.Tag, commitPrefix, p.VersionLine)
}

// GenerationID returns the deterministic cache generation directory name for p.
// Any change to Version, VersionLine, Tag, Commit, AcquisitionRepo, Abseil
// fields, CMakeArgs, or target OS/arch produces a distinct generation directory.
func (p PinSpec) GenerationID() string {
	h := sha256.New()
	writeField := func(k, v string) {
		_, _ = fmt.Fprintf(h, "%s=%s\x00", k, v)
	}
	writeField("os", runtime.GOOS)
	writeField("arch", runtime.GOARCH)
	writeField("version", p.Version)
	writeField("version_line", p.VersionLine)
	writeField("tag", p.Tag)
	writeField("commit", p.Commit)
	writeField("repo", p.AcquisitionRepo)
	writeField("abseil_tag", p.AbseilTag)
	writeField("abseil_commit", p.AbseilCommit)
	writeField("abseil_repo", p.AbseilRepo)
	for _, arg := range p.CMakeArgs {
		writeField("cmake", arg)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	commitPrefix := p.Commit
	if len(commitPrefix) > 12 {
		commitPrefix = commitPrefix[:12]
	}
	return fmt.Sprintf("protoc-%s-%s-%s", p.Version, commitPrefix, sum[:12])
}

// ManagedSourceDir returns the `<repoRoot>/.ref/protobuf` checkout path.
func ManagedSourceDir(repoRoot string) string {
	return filepath.Join(repoRoot, ".ref", "protobuf")
}

// ManagedAbseilSourceDir returns the `<repoRoot>/.ref/abseil-cpp` checkout path.
func ManagedAbseilSourceDir(repoRoot string) string {
	return filepath.Join(repoRoot, ".ref", "abseil-cpp")
}

// ManagedGenerationDir returns the directory holding the managed oracle build
// for pin under repoRoot.
func ManagedGenerationDir(repoRoot string, pin PinSpec) string {
	return filepath.Join(repoRoot, ".ref", "protoc-oracle", pin.GenerationID())
}

// ManagedProtocBinaryPath returns the executable path inside ManagedGenerationDir.
func ManagedProtocBinaryPath(repoRoot string, pin PinSpec) string {
	return filepath.Join(ManagedGenerationDir(repoRoot, pin), "bin", protocExecutableName())
}

// ManagedIncludeDir returns the installed standard include directory inside
// ManagedGenerationDir.
func ManagedIncludeDir(repoRoot string, pin PinSpec) string {
	return filepath.Join(ManagedGenerationDir(repoRoot, pin), "include")
}

func protocExecutableName() string {
	if runtime.GOOS == "windows" {
		return "protoc.exe"
	}
	return "protoc"
}

// RepoRoot locates the `protoc-go` repository root from the current working
// directory or this source file's location.
func RepoRoot() (string, error) {
	if wd, err := os.Getwd(); err == nil {
		if root, ok := findModuleRoot(wd); ok {
			return root, nil
		}
	}
	if _, file, _, ok := runtime.Caller(0); ok {
		if root, found := findModuleRoot(filepath.Dir(file)); found {
			return root, nil
		}
	}
	return "", &RefusedError{
		Pin:    DefaultPin().Summary(),
		Reason: "cannot locate protoc-go repository root containing go.mod",
	}
}

func findModuleRoot(start string) (string, bool) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", false
	}
	for {
		gomod := filepath.Join(dir, "go.mod")
		if raw, err := os.ReadFile(gomod); err == nil {
			for line := range strings.SplitSeq(string(raw), "\n") {
				if strings.TrimSpace(line) == moduleDeclaration {
					return dir, true
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}
