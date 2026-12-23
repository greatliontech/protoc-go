package testoracle

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func initOriginRepoForTest(t *testing.T, files map[string]string) (repoDir string, commit string) {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git required for test: %v", err)
	}
	repoDir = filepath.Join(t.TempDir(), "origin")
	for rel, content := range files {
		full := filepath.Join(repoDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
		{"config", "commit.gpgsign", "false"},
		{"add", "."},
		{"commit", "-q", "-m", "initial"},
	} {
		if _, err := runTool(ctx, gitPath, repoDir, args...); err != nil {
			t.Fatalf("git %v failed: %v", args, err)
		}
	}
	out, err := runTool(ctx, gitPath, repoDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return repoDir, strings.TrimSpace(out)
}

func TestSanitizedToolEnvStripsAmbientGitHooksVars(t *testing.T) {
	t.Parallel()

	raw := []string{
		"PATH=/usr/bin",
		"GIT_DIR=/evil/.git",
		"GIT_WORK_TREE=/evil",
		"GIT_INDEX_FILE=/evil/index",
		"GIT_OBJECT_DIRECTORY=/evil/objects",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=/evil/alt",
		"GIT_COMMON_DIR=/evil/common",
		"GIT_PREFIX=sub/",
		"Git_Dir=/evil/mixed-case",
		"git_work_tree=/evil/lower-case",
		"GIT_TERMINAL_PROMPT=1",
		"git_terminal_prompt=1",
		"HOME=/tmp/home",
	}
	got := sanitizedToolEnv(raw)
	for _, kv := range got {
		key, val, _ := strings.Cut(kv, "=")
		for _, forbidden := range strippedGitEnvKeys() {
			if strings.EqualFold(key, forbidden) {
				t.Fatalf("sanitizedToolEnv leaked %s in %q", forbidden, kv)
			}
		}
		if strings.EqualFold(key, "GIT_TERMINAL_PROMPT") && val != "0" {
			t.Fatalf("sanitizedToolEnv left %q", kv)
		}
	}
	if !strings.Contains(strings.Join(got, "\n"), "GIT_TERMINAL_PROMPT=0") {
		t.Fatalf("sanitizedToolEnv did not set GIT_TERMINAL_PROMPT=0: %v", got)
	}
}

func TestProvisionSourceReusePinReportingAndRefusalCases(t *testing.T) {
	// Poison GIT_DIR / GIT_WORK_TREE to prove ProvisionSource strips hook env vars!
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "bogus-git-dir"))
	t.Setenv("GIT_WORK_TREE", filepath.Join(t.TempDir(), "bogus-work-tree"))

	originDir, commit := initOriginRepoForTest(t, map[string]string{
		"src/google/protobuf/descriptor.proto": "syntax = \"proto2\";\npackage google.protobuf;\n",
		"src/google/protobuf/timestamp.proto":  "syntax = \"proto3\";\npackage google.protobuf;\n",
	})
	abslOriginDir, abslCommit := initOriginRepoForTest(t, map[string]string{
		"CMakeLists.txt": "# fake abseil\n",
	})

	pin := PinSpec{
		Version:         "99.0",
		VersionLine:     "libprotoc 99.0",
		Tag:             "v99.0",
		Commit:          commit,
		AcquisitionRepo: originDir,
		AbseilTag:       "20990101.0",
		AbseilCommit:    abslCommit,
		AbseilRepo:      abslOriginDir,
		CMakeArgs:       []string{"-DCMAKE_BUILD_TYPE=Release"},
	}

	// Empty repoRoot must report custom pin (not DefaultPin) in RefusedError!
	_, emptyErr := ProvisionSource(t.Context(), "", ProvisionOptions{Pin: pin})
	var refErr *RefusedError
	if !errors.Is(emptyErr, ErrRefused) || !errors.As(emptyErr, &refErr) || refErr.Pin != pin.Summary() {
		t.Fatalf("empty repoRoot error = %v, want *RefusedError with Pin %q", emptyErr, pin.Summary())
	}

	workRoot := t.TempDir()
	srcDir, err := ProvisionSource(t.Context(), workRoot, ProvisionOptions{
		Pin: pin,
		LookupEnv: func(string) (string, bool) {
			return "", false
		},
	})
	if err != nil {
		t.Fatalf("ProvisionSource initial clone failed: %v", err)
	}
	if want := ManagedSourceDir(workRoot); srcDir != want {
		t.Fatalf("srcDir = %q, want %q", srcDir, want)
	}
	if _, err := os.Stat(filepath.Join(ManagedAbseilSourceDir(workRoot), "CMakeLists.txt")); err != nil {
		t.Fatalf("ManagedAbseilSourceDir missing CMakeLists.txt: %v", err)
	}

	// Second call reuses offline even if both origins disappear!
	if err := os.RemoveAll(originDir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(abslOriginDir); err != nil {
		t.Fatal(err)
	}
	reusedDir, err := ProvisionSource(t.Context(), workRoot, ProvisionOptions{Pin: pin})
	if err != nil || reusedDir != srcDir {
		t.Fatalf("ProvisionSource offline reuse = (%q, %v), want (%q, nil)", reusedDir, err, srcDir)
	}

	// Wrong Abseil commit pin must be refused.
	wrongAbsl := pin.Clone()
	wrongAbsl.AbseilCommit = strings.Repeat("e", 40)
	if _, err := ProvisionSource(t.Context(), workRoot, ProvisionOptions{Pin: wrongAbsl}); !errors.Is(err, ErrRefused) {
		t.Fatalf("abseil commit mismatch error = %v, want ErrRefused", err)
	}

	// Wrong protobuf commit pin must be refused.
	wrongPin := pin.Clone()
	wrongPin.Commit = strings.Repeat("f", 40)
	if _, err := ProvisionSource(t.Context(), workRoot, ProvisionOptions{Pin: wrongPin}); !errors.Is(err, ErrRefused) {
		t.Fatalf("commit mismatch error = %v, want ErrRefused", err)
	}

	// Untracked/dirty file inside `.ref/protobuf` must be refused.
	dirtyFile := filepath.Join(srcDir, "UNTRACKED.txt")
	if err := os.WriteFile(dirtyFile, []byte("dirty"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ProvisionSource(t.Context(), workRoot, ProvisionOptions{Pin: pin}); !errors.Is(err, ErrRefused) {
		t.Fatalf("dirty checkout error = %v, want ErrRefused", err)
	}
}

func TestProvisionProtocManifestIntegrityAcrossAllInstalledProtos(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub cmake is unix-only")
	}

	originDir, commit := initOriginRepoForTest(t, map[string]string{
		"src/google/protobuf/descriptor.proto": "syntax = \"proto2\";\npackage google.protobuf;\n",
		"src/google/protobuf/timestamp.proto":  "syntax = \"proto3\";\npackage google.protobuf;\n",
	})
	abslOriginDir, abslCommit := initOriginRepoForTest(t, map[string]string{
		"CMakeLists.txt": "# fake abseil\n",
	})

	pin := PinSpec{
		Version:         "99.1",
		VersionLine:     "libprotoc 99.1",
		Tag:             "v99.1",
		Commit:          commit,
		AcquisitionRepo: "https://invalid.example/unused.git",
		AbseilTag:       "20990101.0",
		AbseilCommit:    abslCommit,
		AbseilRepo:      "https://invalid.example/unused-absl.git",
		CMakeArgs:       []string{"-DCMAKE_BUILD_TYPE=Release"},
	}

	_, emptyErr := ProvisionProtoc(t.Context(), "", ProvisionOptions{Pin: pin})
	var refErr *RefusedError
	if !errors.Is(emptyErr, ErrRefused) || !errors.As(emptyErr, &refErr) || refErr.Pin != pin.Summary() {
		t.Fatalf("empty repoRoot ProvisionProtoc error = %v, want *RefusedError with Pin %q", emptyErr, pin.Summary())
	}

	stubDir := t.TempDir()
	fakeCMake := filepath.Join(stubDir, "cmake")
	cmakeScript := `#!/bin/sh
set -eu
mode="configure"
build_dir=""
prefix=""
src_dir=""
config=""
has_absl_dir=0
prev=""
for arg in "$@"; do
  case "$prev" in
    -S) src_dir="$arg"; prev=""; continue ;;
    -B) build_dir="$arg"; prev=""; continue ;;
    --build) mode="build"; build_dir="$arg"; prev=""; continue ;;
    --install) mode="install"; build_dir="$arg"; prev=""; continue ;;
    --config) config="$arg"; prev=""; continue ;;
    --prefix) prefix="$arg"; prev=""; continue ;;
  esac
  case "$arg" in
    -S|-B|--build|--install|--config|--prefix) prev="$arg" ;;
    -DCMAKE_INSTALL_PREFIX=*) prefix="${arg#-DCMAKE_INSTALL_PREFIX=}" ;;
    -DFETCHCONTENT_SOURCE_DIR_ABSL=*) has_absl_dir=1 ;;
  esac
done
if [ "$mode" = "configure" ]; then
  if [ "$has_absl_dir" -ne 1 ]; then
    echo "missing -DFETCHCONTENT_SOURCE_DIR_ABSL" >&2
    exit 2
  fi
  mkdir -p "$build_dir"
  printf '%s' "$src_dir" > "$build_dir/src_dir.txt"
  exit 0
fi
if [ "$mode" = "build" ]; then
  if [ "$config" != "Release" ]; then
    echo "missing --config Release on --build" >&2
    exit 3
  fi
  touch "$build_dir/built.ok"
  exit 0
fi
if [ "$mode" = "install" ]; then
  if [ "$config" != "Release" ]; then
    echo "missing --config Release on --install" >&2
    exit 4
  fi
  src_dir="$(cat "$build_dir/src_dir.txt")"
  mkdir -p "$prefix/bin" "$prefix/include/google/protobuf"
  cp "$src_dir/src/google/protobuf/descriptor.proto" "$prefix/include/google/protobuf/descriptor.proto"
  cp "$src_dir/src/google/protobuf/timestamp.proto" "$prefix/include/google/protobuf/timestamp.proto"
  cat > "$prefix/bin/protoc" <<'EOF'
#!/bin/sh
if [ "${1:-}" = "--version" ]; then
  echo "libprotoc 99.1"
  exit 0
fi
exit 1
EOF
  chmod +x "$prefix/bin/protoc"
  exit 0
fi
exit 1
`
	if err := os.WriteFile(fakeCMake, []byte(cmakeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	workRoot := t.TempDir()
	opts := ProvisionOptions{
		Pin:       pin,
		CMakePath: fakeCMake,
		Jobs:      2,
		LookupEnv: func(k string) (string, bool) {
			switch k {
			case SourceRepoEnvOverride:
				return originDir, true
			case AbseilRepoEnvOverride:
				return abslOriginDir, true
			default:
				return "", false
			}
		},
	}

	admitted, err := ProvisionProtoc(t.Context(), workRoot, opts)
	if err != nil {
		t.Fatalf("ProvisionProtoc failed: %v", err)
	}
	if want := ManagedProtocBinaryPath(workRoot, pin); admitted.Binary != want {
		t.Fatalf("admitted.Binary = %q, want %q", admitted.Binary, want)
	}

	// Cached second invocation succeeds even if fakeCMake is removed.
	if err := os.Remove(fakeCMake); err != nil {
		t.Fatal(err)
	}
	reused, err := ProvisionProtoc(t.Context(), workRoot, opts)
	if err != nil || reused.Binary != admitted.Binary {
		t.Fatalf("ProvisionProtoc cached reuse = (%+v, %v)", reused, err)
	}

	genDir := ManagedGenerationDir(workRoot, pin)
	incDir := ManagedIncludeDir(workRoot, pin)

	// 1. Tampering with a non-descriptor WKT (`timestamp.proto`) must be refused!
	tsPath := filepath.Join(incDir, "google", "protobuf", "timestamp.proto")
	origTS, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tsPath, []byte("// tampered timestamp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ProvisionProtoc(t.Context(), workRoot, opts); !errors.Is(err, ErrRefused) {
		t.Fatalf("tampered timestamp.proto error = %v, want ErrRefused", err)
	}
	// Restore timestamp.proto.
	if err := os.WriteFile(tsPath, origTS, 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Injecting an extra unlisted `.proto` file into `include/` must be refused!
	rogueProto := filepath.Join(incDir, "google", "protobuf", "rogue.proto")
	if err := os.WriteFile(rogueProto, []byte("syntax = \"proto3\";\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ProvisionProtoc(t.Context(), workRoot, opts); !errors.Is(err, ErrRefused) {
		t.Fatalf("injected rogue.proto error = %v, want ErrRefused", err)
	}
	_ = os.Remove(rogueProto)

	// 3. Path-traversal or missing-bin manifest must be refused!
	manifestPath := filepath.Join(genDir, manifestFileName)
	if err := os.WriteFile(manifestPath, []byte("deadbeef  ../../README.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ProvisionProtoc(t.Context(), workRoot, opts); !errors.Is(err, ErrRefused) {
		t.Fatalf("path-traversal manifest error = %v, want ErrRefused", err)
	}

	// 4. Empty manifest must be refused!
	if err := os.WriteFile(manifestPath, []byte("   \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ProvisionProtoc(t.Context(), workRoot, opts); !errors.Is(err, ErrRefused) {
		t.Fatalf("empty manifest error = %v, want ErrRefused", err)
	}
}
