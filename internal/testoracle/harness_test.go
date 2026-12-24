package testoracle

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func writeFakeOracleScript(t *testing.T, dir, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub helper is unix-only")
	}
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(binDir, "protoc")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return binPath
}

func TestResolveBinaryPathNeverSearchesPATH(t *testing.T) {
	pin := DefaultPin()
	repoRoot := t.TempDir()

	// Poison PATH with a fake `protoc` and unset PROTOCGO_ORACLE_PROTOC, then
	// exercise nil lookupEnv (which uses real os.LookupEnv) to prove PATH is ignored.
	poisonDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(poisonDir, protocExecutableName()), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	t.Setenv("PATH", poisonDir)
	t.Setenv(EnvOverrideVar, "")
	_ = os.Unsetenv(EnvOverrideVar)

	got, err := ResolveBinaryPath(repoRoot, pin, nil)
	if err != nil {
		t.Fatalf("ResolveBinaryPath(nil lookupEnv) error: %v", err)
	}
	if want := ManagedProtocBinaryPath(repoRoot, pin); got != want {
		t.Fatalf("ResolveBinaryPath = %q, want %q", got, want)
	}

	// Empty override must be refused.
	t.Setenv(EnvOverrideVar, "   ")
	if _, err := ResolveBinaryPath(repoRoot, pin, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("empty %s error = %v, want ErrRefused", EnvOverrideVar, err)
	}

	// Relative override must be refused.
	t.Setenv(EnvOverrideVar, "relative/bin/protoc")
	if _, err := ResolveBinaryPath(repoRoot, pin, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("relative %s error = %v, want ErrRefused", EnvOverrideVar, err)
	}

	// Explicit absolute override is returned cleaned.
	absOverride := filepath.Join(repoRoot, "custom", "..", "custom", protocExecutableName())
	t.Setenv(EnvOverrideVar, absOverride)
	gotOverride, err := ResolveBinaryPath("", pin, nil)
	if err != nil {
		t.Fatalf("absolute override error: %v", err)
	}
	if want := filepath.Clean(absOverride); gotOverride != want {
		t.Fatalf("ResolveBinaryPath override = %q, want %q", gotOverride, want)
	}

	// Empty repoRoot without override must be refused.
	_ = os.Unsetenv(EnvOverrideVar)
	if _, err := ResolveBinaryPath("", pin, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("empty repoRoot error = %v, want ErrRefused", err)
	}
}

func TestAdmitBinaryAndClosedEnvironment(t *testing.T) {
	t.Parallel()

	pin := DefaultPin()
	root := t.TempDir()

	// Relative path refused.
	if _, err := AdmitBinary(t.Context(), "protoc", pin); !errors.Is(err, ErrRefused) {
		t.Fatalf("relative path error = %v, want ErrRefused", err)
	}
	// Missing file refused.
	if _, err := AdmitBinary(t.Context(), filepath.Join(root, "missing"), pin); !errors.Is(err, ErrRefused) {
		t.Fatalf("missing binary error = %v, want ErrRefused", err)
	}
	// Directory refused.
	if _, err := AdmitBinary(t.Context(), root, pin); !errors.Is(err, ErrRefused) {
		t.Fatalf("directory binary error = %v, want ErrRefused", err)
	}
	// Non-regular character device refused on Unix.
	if runtime.GOOS != "windows" {
		if _, err := AdmitBinary(t.Context(), "/dev/null", pin); !errors.Is(err, ErrRefused) {
			t.Fatalf("/dev/null binary error = %v, want ErrRefused", err)
		}
	}

	// Wrong version refused.
	wrongDir := filepath.Join(root, "wrong")
	wrongBin := writeFakeOracleScript(t, wrongDir, `echo "libprotoc 0.0-wrong"`)
	if _, err := AdmitBinary(t.Context(), wrongBin, pin); !errors.Is(err, ErrRefused) {
		t.Fatalf("wrong version error = %v, want ErrRefused", err)
	}

	// Non-zero exit on --version refused.
	crashDir := filepath.Join(root, "crash")
	crashBin := writeFakeOracleScript(t, crashDir, `echo "fatal boom" >&2; exit 3`)
	if _, err := AdmitBinary(t.Context(), crashBin, pin); !errors.Is(err, ErrRefused) {
		t.Fatalf("failing --version error = %v, want ErrRefused", err)
	}

	// Valid version + adjacent include directory admitted, and closed env sets LC_ALL/TZ/TMPDIR while omitting PATH.
	goodDir := filepath.Join(root, "good")
	wktPath := filepath.Join(goodDir, "include", "google", "protobuf", "descriptor.proto")
	if err := os.MkdirAll(filepath.Dir(wktPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wktPath, []byte(`syntax = "proto2";`), 0o644); err != nil {
		t.Fatal(err)
	}
	goodBin := writeFakeOracleScript(t, goodDir, `
if [ "${1:-}" = "--version" ]; then
  if [ "${LC_ALL:-}" != "C" ] || [ "${TZ:-}" != "UTC" ] || [ -z "${TMPDIR:-}" ]; then
    echo "unexpected locale/tz/tmpdir" >&2
    exit 2
  fi
  echo "`+pin.VersionLine+`"
  exit 0
fi
exit 1
`)
	admitted, err := AdmitBinary(t.Context(), goodBin, pin)
	if err != nil {
		t.Fatalf("AdmitBinary valid script failed: %v", err)
	}
	if admitted.IncludeDir != filepath.Join(goodDir, "include") {
		t.Fatalf("IncludeDir = %q, want %q", admitted.IncludeDir, filepath.Join(goodDir, "include"))
	}

	oracle := NewOracle(admitted)
	if oracle.Binary() != goodBin || oracle.IncludeDir() != admitted.IncludeDir {
		t.Fatalf("Oracle accessors mismatch: bin=%q inc=%q", oracle.Binary(), oracle.IncludeDir())
	}
	pCopy := oracle.Pin()
	pCopy.CMakeArgs[0] = "-DMUTATED=1"
	if oracle.Pin().CMakeArgs[0] == "-DMUTATED=1" {
		t.Fatalf("Oracle.Pin() did not return a defensive clone")
	}
}

func TestRequireWithOverrideAndCompileErrorFormatting(t *testing.T) {
	pin := DefaultPin()
	goodDir := t.TempDir()
	goodBin := writeFakeOracleScript(t, goodDir, `
if [ "${1:-}" = "--version" ]; then
  echo "`+pin.VersionLine+`"
  exit 0
fi
exit 1
`)
	t.Setenv(EnvOverrideVar, goodBin)
	oracle := Require(t)
	if oracle.Binary() != goodBin {
		t.Fatalf("Require() Binary() = %q, want %q", oracle.Binary(), goodBin)
	}
	if oracle.IncludeDir() != "" {
		t.Fatalf("IncludeDir() = %q, want empty when no adjacent include exists", oracle.IncludeDir())
	}

	// StandardImportsBefore must refuse when IncludeDir is absent.
	req := DefaultCompileRequest()
	req.Targets = []string{"a.proto"}
	if _, _, err := oracle.CompileDescriptorSet(t.Context(), req); !errors.Is(err, ErrRefused) {
		t.Fatalf("missing IncludeDir error = %v, want ErrRefused", err)
	}

	// CompileError formatting with non-empty and empty Stderr.
	ceWithStderr := &CompileError{ExitCode: 1, Stderr: "bad syntax\n", Err: errors.New("exit 1")}
	if !strings.Contains(ceWithStderr.Error(), "bad syntax") || !errors.Is(ceWithStderr, ceWithStderr.Err) {
		t.Fatalf("unexpected CompileError with stderr: %q", ceWithStderr.Error())
	}
	ceNoStderr := &CompileError{ExitCode: 2, Err: errors.New("signal killed")}
	if !strings.Contains(ceNoStderr.Error(), "signal killed") {
		t.Fatalf("unexpected CompileError without stderr: %q", ceNoStderr.Error())
	}
}

func TestOracleCompileDescriptorSetFlagsMaterializationAndTraversalRejection(t *testing.T) {
	t.Parallel()

	pin := DefaultPin()
	installDir := t.TempDir()
	wktDir := filepath.Join(installDir, "include")
	wktPath := filepath.Join(wktDir, "google", "protobuf", "descriptor.proto")
	if err := os.MkdirAll(filepath.Dir(wktPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wktPath, []byte(`syntax = "proto2";`), 0o644); err != nil {
		t.Fatal(err)
	}

	extraInc := filepath.Join(installDir, "extra-inc")
	if err := os.MkdirAll(extraInc, 0o755); err != nil {
		t.Fatal(err)
	}

	wantFDS := &descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:    proto.String("acme/v1/item.proto"),
				Package: proto.String("acme.v1"),
				Syntax:  proto.String("editions"),
				Edition: descriptorpb.Edition_EDITION_2026.Enum(),
			},
		},
	}
	encoded, err := proto.Marshal(wantFDS)
	if err != nil {
		t.Fatal(err)
	}
	payloadFile := filepath.Join(installDir, "fixture.binpb")
	if err := os.WriteFile(payloadFile, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	argsLog := filepath.Join(installDir, "last_args.txt")

	// Stub verifies materialized source content AND records exact CLI flags!
	binPath := writeFakeOracleScript(t, installDir, `
if [ "${1:-}" = "--version" ]; then
  echo "`+pin.VersionLine+`"
  exit 0
fi
printf '%s\n' "$@" > "`+argsLog+`"
out=""
src_dir=""
for arg in "$@"; do
  case "$arg" in
    --descriptor_set_out=*) out="${arg#--descriptor_set_out=}" ;;
    -I*/src) src_dir="${arg#-I}" ;;
    fail.proto) echo "fail.proto:1:1: synthetic syntax error" >&2; exit 1 ;;
  esac
done
if [ -n "$src_dir" ]; then
  grep -q 'package acme.v1;' "$src_dir/acme/v1/item.proto"
fi
cp "`+payloadFile+`" "$out"
`)

	admitted, err := AdmitBinary(t.Context(), binPath, pin)
	if err != nil {
		t.Fatal(err)
	}
	oracle := NewOracle(admitted)

	// Empty Targets must fail with ErrInvalidRequest.
	if _, _, err := oracle.CompileDescriptorSet(t.Context(), CompileRequest{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty Targets err = %v, want ErrInvalidRequest", err)
	}

	// Non-canonical / path-traversal Files keys must be rejected before writing disk!
	for _, badKey := range []string{
		"",
		".",
		"/abs.proto",
		"../escape.proto",
		"//../../escape.proto",
		"a/../b.proto",
		"a//b.proto",
		`a\b.proto`,
		"a\x00b.proto",
	} {
		badReq := DefaultCompileRequest()
		badReq.Files = map[string][]byte{badKey: []byte("edition = \"2026\";")}
		badReq.Targets = []string{"ok.proto"}
		if _, _, err := oracle.CompileDescriptorSet(t.Context(), badReq); !errors.Is(err, ErrInvalidPath) || errors.Is(err, ErrRefused) {
			t.Fatalf("bad Files key %q err = %v, want ErrInvalidPath (and not ErrRefused)", badKey, err)
		}
	}

	// 1. StandardImportsBefore + all boolean flags true.
	req := DefaultCompileRequest()
	req.Files = map[string][]byte{
		"acme/v1/item.proto": []byte("edition = \"2026\";\npackage acme.v1;\n"),
	}
	req.IncludeDirs = []string{extraInc}
	req.Targets = []string{"acme/v1/item.proto"}

	gotFDS, _, err := oracle.CompileDescriptorSet(t.Context(), req)
	if err != nil {
		t.Fatalf("CompileDescriptorSet(StandardImportsBefore) failed: %v", err)
	}
	if !proto.Equal(gotFDS, wantFDS) {
		t.Fatalf("CompileDescriptorSet mismatch: got %v, want %v", gotFDS, wantFDS)
	}
	loggedRaw, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	logged := strings.Split(strings.TrimSpace(string(loggedRaw)), "\n")
	if len(logged) < 8 || logged[0] != "-I"+wktDir || !strings.HasSuffix(logged[1], "/src") || logged[2] != "-I"+extraInc {
		t.Fatalf("unexpected StandardImportsBefore -I order: %v", logged)
	}
	for _, flag := range []string{"--include_imports", "--include_source_info", "--retain_options", "acme/v1/item.proto"} {
		if !strings.Contains(string(loggedRaw), flag) {
			t.Fatalf("missing flag %q in %v", flag, logged)
		}
	}

	// 2. StandardImportsAfter + all boolean flags false.
	reqAfter := CompileRequest{
		IncludeDirs:     []string{extraInc},
		Targets:         []string{"acme/v1/item.proto"},
		StandardImports: StandardImportsAfter,
	}
	if _, _, err := oracle.CompileDescriptorSet(t.Context(), reqAfter); err != nil {
		t.Fatalf("CompileDescriptorSet(StandardImportsAfter) failed: %v", err)
	}
	loggedAfterRaw, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	loggedAfter := strings.Split(strings.TrimSpace(string(loggedAfterRaw)), "\n")
	if len(loggedAfter) != 4 || loggedAfter[0] != "-I"+extraInc || loggedAfter[1] != "-I"+wktDir {
		t.Fatalf("unexpected StandardImportsAfter args: %v", loggedAfter)
	}
	for _, omitted := range []string{"--include_imports", "--include_source_info", "--retain_options"} {
		if strings.Contains(string(loggedAfterRaw), omitted) {
			t.Fatalf("unexpected flag %q when false: %v", omitted, loggedAfter)
		}
	}

	// 3. StandardImportsOmit omits -I<wktDir>.
	reqOmit := CompileRequest{
		IncludeDirs:     []string{extraInc},
		Targets:         []string{"acme/v1/item.proto"},
		StandardImports: StandardImportsOmit,
	}
	if _, _, err := oracle.CompileDescriptorSet(t.Context(), reqOmit); err != nil {
		t.Fatalf("CompileDescriptorSet(StandardImportsOmit) failed: %v", err)
	}
	loggedOmitRaw, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(loggedOmitRaw), "-I"+wktDir) {
		t.Fatalf("StandardImportsOmit still passed -I<wktDir>: %s", loggedOmitRaw)
	}

	// 4. Failure stderr & exit code propagation.
	failReq := DefaultCompileRequest()
	failReq.Targets = []string{"fail.proto"}
	_, stderr, err := oracle.CompileDescriptorSet(t.Context(), failReq)
	var compErr *CompileError
	if !errors.As(err, &compErr) || compErr.ExitCode != 1 || !strings.Contains(stderr, "synthetic syntax error") {
		t.Fatalf("CompileError mismatch: err=%v stderr=%q", err, stderr)
	}
}

func TestAdmitSourceRefusesMissingAndNonDirectory(t *testing.T) {
	t.Parallel()

	pin := DefaultPin()
	var refErr *RefusedError
	if _, err := AdmitSource(t.Context(), "", pin); !errors.As(err, &refErr) {
		t.Fatalf("expected *RefusedError on empty repoRoot, got %v", err)
	}

	tmp := t.TempDir()
	refErr = nil
	if _, err := AdmitSource(t.Context(), tmp, pin); !errors.As(err, &refErr) {
		t.Fatalf("expected *RefusedError on missing .ref/protobuf, got %v", err)
	}

	if err := os.MkdirAll(filepath.Join(tmp, ".ref"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, ".ref", "protobuf"), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	refErr = nil
	if _, err := AdmitSource(t.Context(), tmp, pin); !errors.As(err, &refErr) {
		t.Fatalf("expected *RefusedError when .ref/protobuf is a regular file, got %v", err)
	}

	originDir, commit := initOriginRepoForTest(t, map[string]string{
		"src/google/protobuf/descriptor.proto": "syntax = \"proto2\";\n",
	})
	repoRoot := t.TempDir()
	testPin := PinSpec{
		Version:         "1.0",
		VersionLine:     "libprotoc 1.0",
		Tag:             "v1.0",
		Commit:          commit,
		AcquisitionRepo: originDir,
	}
	provDir, err := ProvisionSource(t.Context(), repoRoot, ProvisionOptions{Pin: testPin})
	if err != nil {
		t.Fatalf("ProvisionSource: %v", err)
	}
	admittedDir, err := AdmitSource(t.Context(), repoRoot, testPin)
	if err != nil || admittedDir != provDir {
		t.Fatalf("AdmitSource = (%q, %v), want (%q, nil)", admittedDir, err, provDir)
	}

	mismatchedPin := testPin
	mismatchedPin.Commit = strings.Repeat("0", 40)
	refErr = nil
	if _, err := AdmitSource(t.Context(), repoRoot, mismatchedPin); !errors.As(err, &refErr) {
		t.Fatalf("expected *RefusedError on commit mismatch, got %v", err)
	}
}

func TestRunRetryingTextFileBusy(t *testing.T) {
	t.Parallel()

	calls := 0
	sentinel := errors.New("non-etxtbsy failure")
	if err := runRetryingTextFileBusy(t.Context(), func() error {
		calls++
		return sentinel
	}); !errors.Is(err, sentinel) || calls != 1 {
		t.Fatalf("non-ETXTBSY retried unexpectedly: calls=%d err=%v", calls, err)
	}

	calls = 0
	if err := runRetryingTextFileBusy(t.Context(), func() error {
		calls++
		return nil
	}); err != nil || calls != 1 {
		t.Fatalf("nil error mismatch: calls=%d err=%v", calls, err)
	}
}

func TestCompileEditionDefaultsAndEncodeDecode(t *testing.T) {
	if runtime.GOOS == "windows" {
		return
	}
	t.Parallel()

	pin := DefaultPin()
	installDir := t.TempDir()
	wktDir := filepath.Join(installDir, "include", "google", "protobuf")
	if err := os.MkdirAll(wktDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wktDir, "descriptor.proto"), []byte("syntax = \"proto2\";\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wantDefs := &descriptorpb.FeatureSetDefaults{
		MinimumEdition: descriptorpb.Edition_EDITION_PROTO2.Enum(),
		MaximumEdition: descriptorpb.Edition_EDITION_2026.Enum(),
	}
	defsBytes, err := proto.Marshal(wantDefs)
	if err != nil {
		t.Fatal(err)
	}
	defsFile := filepath.Join(installDir, "defs.binpb")
	if err := os.WriteFile(defsFile, defsBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	binPath := writeFakeOracleScript(t, installDir, `
if [ "${1:-}" = "--version" ]; then
  echo "`+pin.VersionLine+`"
  exit 0
fi
for arg in "$@"; do
  case "$arg" in
    --edition_defaults_out=*) cp "`+defsFile+`" "${arg#--edition_defaults_out=}"; exit 0 ;;
    --encode=*) cat; exit 0 ;;
    --decode=*) cat; exit 0 ;;
  esac
done
exit 1
`)
	admitted, err := AdmitBinary(t.Context(), binPath, pin)
	if err != nil {
		t.Fatal(err)
	}
	oracle := NewOracle(admitted)

	if _, _, err := oracle.CompileEditionDefaults(t.Context(), EditionDefaultsRequest{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty Targets on CompileEditionDefaults err = %v, want ErrInvalidRequest", err)
	}
	gotDefs, _, err := oracle.CompileEditionDefaults(t.Context(), EditionDefaultsRequest{
		StandardImports: StandardImportsBefore,
		Targets:         []string{"google/protobuf/descriptor.proto"},
		MinimumEdition:  "PROTO2",
		MaximumEdition:  "2026",
	})
	if err != nil || !proto.Equal(gotDefs, wantDefs) {
		t.Fatalf("CompileEditionDefaults = (%v, %v), want (%v, nil)", gotDefs, err, wantDefs)
	}

	if _, _, err := oracle.EncodeMessage(t.Context(), CompileRequest{}, "acme.Msg", nil); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty Targets on EncodeMessage err = %v, want ErrInvalidRequest", err)
	}
	if _, _, err := oracle.DecodeMessage(t.Context(), CompileRequest{}, "acme.Msg", nil); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty Targets on DecodeMessage err = %v, want ErrInvalidRequest", err)
	}
	req := CompileRequest{Targets: []string{"google/protobuf/descriptor.proto"}, StandardImports: StandardImportsBefore}
	enc, _, err := oracle.EncodeMessage(t.Context(), req, "acme.Msg", []byte("wire-in"))
	if err != nil || string(enc) != "wire-in" {
		t.Fatalf("EncodeMessage = (%q, %v), want wire-in", enc, err)
	}
	dec, _, err := oracle.DecodeMessage(t.Context(), req, "acme.Msg", []byte("text-out"))
	if err != nil || string(dec) != "text-out" {
		t.Fatalf("DecodeMessage = (%q, %v), want text-out", dec, err)
	}

	pluginBin := writeFakeOracleScript(t, installDir, `exit 0`)
	pluginFake := writeFakeOracleScript(t, installDir, `
if [ "${1:-}" = "--version" ]; then
  echo "`+pin.VersionLine+`"
  exit 0
fi
for arg in "$@"; do
  case "$arg" in
    --probe_out=*)
      outdir="${arg#--probe_out=}"
      mkdir -p "$outdir/sub"
      printf "generated" > "$outdir/sub/out.txt"
      exit 0
      ;;
  esac
done
exit 1
`)
	admittedPlug, err := AdmitBinary(t.Context(), pluginFake, pin)
	if err != nil {
		t.Fatal(err)
	}
	oraclePlug := NewOracle(admittedPlug)
	for _, badPlugReq := range []PluginRequest{
		{},
		{Targets: []string{"google/protobuf/descriptor.proto"}},
		{Targets: []string{"google/protobuf/descriptor.proto"}, Plugins: []PluginDirective{{PluginPath: pluginBin}}},
		{Targets: []string{"google/protobuf/descriptor.proto"}, Plugins: []PluginDirective{{Name: "probe", PluginPath: "rel/protoc-gen-probe"}}},
	} {
		if _, _, pErr := oraclePlug.RunPlugins(t.Context(), badPlugReq); !errors.Is(pErr, ErrInvalidRequest) {
			t.Fatalf("RunPlugins(%+v) err = %v, want ErrInvalidRequest", badPlugReq, pErr)
		}
	}
	outs, _, err := oraclePlug.RunPlugins(t.Context(), PluginRequest{
		StandardImports: StandardImportsBefore,
		Targets:         []string{"google/protobuf/descriptor.proto"},
		Plugins: []PluginDirective{{
			Name:       "probe",
			PluginPath: pluginBin,
			Parameter:  "k=v",
		}},
	})
	if err != nil || string(outs["sub/out.txt"]) != "generated" {
		t.Fatalf("RunPlugins = (%v, %v), want sub/out.txt=generated", outs, err)
	}
}

func TestNilContextGuardsAndManagedManifestRefusal(t *testing.T) {
	t.Parallel()

	pin := DefaultPin()
	// Nil context must not panic across admission and lock helpers.
	//nolint:staticcheck // intentionally testing nil context resilience
	if _, err := AdmitBinary(nil, "relative/protoc", pin); !errors.Is(err, ErrRefused) {
		t.Fatalf("AdmitBinary(nil ctx) err = %v, want ErrRefused", err)
	}
	//nolint:staticcheck // intentionally testing nil context resilience
	if _, err := AdmitSource(nil, "", pin); !errors.Is(err, ErrRefused) {
		t.Fatalf("AdmitSource(nil ctx) err = %v, want ErrRefused", err)
	}
	//nolint:staticcheck // intentionally testing nil context resilience
	if err := runRetryingTextFileBusy(nil, func() error { return nil }); err != nil {
		t.Fatalf("runRetryingTextFileBusy(nil ctx) err = %v", err)
	}
	lockPath := filepath.Join(t.TempDir(), "test.lock")
	//nolint:staticcheck // intentionally testing nil context resilience
	unlock, err := acquireFileLock(nil, lockPath)
	if err != nil {
		t.Fatalf("acquireFileLock(nil ctx) err = %v", err)
	}
	unlock()

	// Managed oracle binary without a valid generation manifest must be refused by admitResolvedBinary,
	// including when accessed through a symlink alias.
	if runtime.GOOS != "windows" {
		repoRoot := t.TempDir()
		genDir := ManagedGenerationDir(repoRoot, pin)
		binPath := writeFakeOracleScript(t, genDir, `if [ "${1:-}" = "--version" ]; then echo "`+pin.VersionLine+`"; exit 0; fi; exit 1`)
		if _, err := admitResolvedBinary(t.Context(), repoRoot, binPath, pin); !errors.Is(err, ErrRefused) {
			t.Fatalf("admitResolvedBinary without manifest err = %v, want ErrRefused", err)
		}
		symlinkBin := filepath.Join(t.TempDir(), "protoc-link")
		if err := os.Symlink(binPath, symlinkBin); err != nil {
			t.Fatal(err)
		}
		if _, err := admitResolvedBinary(t.Context(), repoRoot, symlinkBin, pin); !errors.Is(err, ErrRefused) {
			t.Fatalf("admitResolvedBinary via symlink without manifest err = %v, want ErrRefused", err)
		}
	}
}
