package testoracle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

// EnvOverrideVar names the environment variable supplying an explicit absolute
// reference `protoc` binary path (verified against DefaultPin with zero
// fallback or PATH search).
const EnvOverrideVar = "PROTOCGO_ORACLE_PROTOC"

// AdmittedOracle represents a reference compiler executable verified against Pin.
type AdmittedOracle struct {
	Binary     string
	IncludeDir string
	Pin        PinSpec
}

// Oracle wraps an AdmittedOracle with closed-environment execution helpers for
// differential conformance tests.
type Oracle struct {
	admitted AdmittedOracle
}

// NewOracle constructs an Oracle from an already admitted executable.
func NewOracle(admitted AdmittedOracle) *Oracle {
	return &Oracle{
		admitted: AdmittedOracle{
			Binary:     admitted.Binary,
			IncludeDir: admitted.IncludeDir,
			Pin:        admitted.Pin.Clone(),
		},
	}
}

// Binary returns the verified executable path.
func (o *Oracle) Binary() string { return o.admitted.Binary }

// IncludeDir returns the installed standard-include directory associated with
// the admitted executable, or empty if none is present adjacent to it.
func (o *Oracle) IncludeDir() string { return o.admitted.IncludeDir }

// Pin returns a defensive copy of the verified PinSpec.
func (o *Oracle) Pin() PinSpec { return o.admitted.Pin.Clone() }

// ResolveBinaryPath resolves the candidate oracle executable path without ever
// consulting PATH. When PROTOCGO_ORACLE_PROTOC is set in lookupEnv, its value
// must be a non-empty absolute path. Otherwise ManagedProtocBinaryPath is used.
func ResolveBinaryPath(repoRoot string, pin PinSpec, lookupEnv func(string) (string, bool)) (string, error) {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}
	if raw, ok := lookupEnv(EnvOverrideVar); ok {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return "", &RefusedError{
				Pin:    pin.Summary(),
				Reason: fmt.Sprintf("%s is set but empty", EnvOverrideVar),
			}
		}
		if !filepath.IsAbs(trimmed) {
			return "", &RefusedError{
				Binary: trimmed,
				Pin:    pin.Summary(),
				Reason: fmt.Sprintf("%s must be an absolute path", EnvOverrideVar),
			}
		}
		return filepath.Clean(trimmed), nil
	}
	if repoRoot == "" {
		return "", &RefusedError{
			Pin:    pin.Summary(),
			Reason: "repository root is required when PROTOCGO_ORACLE_PROTOC is unset",
		}
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", err
	}
	return ManagedProtocBinaryPath(absRoot, pin), nil
}

// AdmitBinary verifies that binaryPath exists, is a regular executable file,
// runs in a closed environment without PATH lookup, and reports exact
// pin.VersionLine on `--version`.
func AdmitBinary(ctx context.Context, binaryPath string, pin PinSpec) (AdmittedOracle, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if binaryPath == "" || !filepath.IsAbs(binaryPath) {
		return AdmittedOracle{}, &RefusedError{
			Binary: binaryPath,
			Pin:    pin.Summary(),
			Reason: "oracle executable path must be a non-empty absolute path",
		}
	}
	info, err := os.Stat(binaryPath)
	if err != nil {
		return AdmittedOracle{}, &RefusedError{
			Binary: binaryPath,
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("oracle executable unavailable (%v); run `task ref:protobuf:build`", err),
		}
	}
	if !info.Mode().IsRegular() {
		return AdmittedOracle{}, &RefusedError{
			Binary: binaryPath,
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("oracle executable path is not a regular file (mode %s)", info.Mode()),
		}
	}

	var stdout, stderr bytes.Buffer
	err = runRetryingTextFileBusy(ctx, func() error {
		stdout.Reset()
		stderr.Reset()
		cmd := exec.CommandContext(ctx, binaryPath, "--version")
		cmd.Path = binaryPath
		cmd.Env = closedOracleEnv(os.TempDir())
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		return cmd.Run()
	})
	if err != nil {
		found := strings.TrimSpace(stderr.String())
		if found == "" {
			found = err.Error()
		}
		return AdmittedOracle{}, &RefusedError{
			Binary: binaryPath,
			Pin:    pin.Summary(),
			Found:  found,
			Reason: "executing `--version` failed",
		}
	}

	got := strings.TrimSpace(stdout.String())
	if got != pin.VersionLine {
		return AdmittedOracle{}, &RefusedError{
			Binary: binaryPath,
			Pin:    pin.Summary(),
			Found:  got,
			Reason: fmt.Sprintf("version mismatch: expected %q", pin.VersionLine),
		}
	}

	return AdmittedOracle{
		Binary:     binaryPath,
		IncludeDir: discoverAdjacentIncludeDir(binaryPath),
		Pin:        pin.Clone(),
	}, nil
}

func discoverAdjacentIncludeDir(binaryPath string) string {
	prefix := filepath.Dir(filepath.Dir(binaryPath))
	for _, sub := range []string{"include", "src"} {
		cand := filepath.Join(prefix, sub)
		if st, err := os.Stat(filepath.Join(cand, "google", "protobuf", "descriptor.proto")); err == nil && st.Mode().IsRegular() {
			return cand
		}
	}
	return ""
}

func closedOracleEnv(tempDir string) []string {
	env := []string{
		"LC_ALL=C",
		"LANG=C",
		"TZ=UTC",
		"HOME=/nonexistent",
		"TMPDIR=" + tempDir,
	}
	if runtime.GOOS == "windows" {
		env = append(env,
			"TEMP="+tempDir,
			"TMP="+tempDir,
			"USERPROFILE="+tempDir,
		)
		for _, key := range []string{"SystemRoot", "WINDIR"} {
			if val, ok := os.LookupEnv(key); ok && val != "" {
				env = append(env, key+"="+val)
			}
		}
	}
	return env
}

// AdmitSource verifies that `<repoRoot>/.ref/protobuf` exists and is a clean
// git checkout at pin.Commit without modifying disk or fetching over the
// network.
func AdmitSource(ctx context.Context, repoRoot string, pin PinSpec) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if repoRoot == "" {
		return "", &RefusedError{
			Pin:    pin.Summary(),
			Reason: "repository root is required for source admission",
		}
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", err
	}
	srcDir := ManagedSourceDir(absRoot)
	st, err := os.Stat(srcDir)
	if err != nil {
		return "", &RefusedError{
			Binary: srcDir,
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("reference source checkout unavailable (%v); run `task ref:protobuf`", err),
		}
	}
	if !st.IsDir() {
		return "", &RefusedError{
			Binary: srcDir,
			Pin:    pin.Summary(),
			Reason: ".ref/protobuf exists and is not a directory",
		}
	}
	gitPath, lookErr := exec.LookPath("git")
	if lookErr != nil {
		return "", &RefusedError{
			Binary: srcDir,
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("git executable not found to verify .ref/protobuf: %v", lookErr),
		}
	}
	if err := verifyCleanCheckout(ctx, gitPath, srcDir, ".ref/protobuf", pin.Commit, pin.Summary()); err != nil {
		return "", err
	}
	return srcDir, nil
}

// RequireSource resolves and verifies `<repoRoot>/.ref/protobuf` at
// DefaultPin().Commit, failing immediately with `REFUSED:` (never skipping)
// when absent, dirty, or mismatched.
func RequireSource(tb testing.TB) string {
	tb.Helper()
	repoRoot, err := RepoRoot()
	if err != nil {
		tb.Fatalf("REFUSED: %v", err)
	}
	srcDir, err := AdmitSource(tb.Context(), repoRoot, DefaultPin())
	if err != nil {
		tb.Fatalf("REFUSED: %v", err)
	}
	return srcDir
}

func isSameFilePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	fiA, errA := os.Stat(a)
	if errA != nil {
		return false
	}
	fiB, errB := os.Stat(b)
	if errB != nil {
		return false
	}
	return os.SameFile(fiA, fiB)
}

func admitResolvedBinary(ctx context.Context, repoRoot, binPath string, pin PinSpec) (AdmittedOracle, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if repoRoot != "" {
		if absRoot, err := filepath.Abs(repoRoot); err == nil {
			managedBin := ManagedProtocBinaryPath(absRoot, pin)
			if isSameFilePath(binPath, managedBin) {
				if err := verifyGenerationManifest(ManagedGenerationDir(absRoot, pin), pin); err != nil {
					return AdmittedOracle{}, err
				}
			}
		}
	}
	return AdmitBinary(ctx, binPath, pin)
}

// Require resolves and admits the pinned reference `protoc` oracle for tb,
// failing immediately with `REFUSED:` (never skipping) when unavailable or
// mismatched.
func Require(tb testing.TB) *Oracle {
	tb.Helper()
	repoRoot, err := RepoRoot()
	if err != nil {
		tb.Fatalf("REFUSED: %v", err)
	}
	pin := DefaultPin()
	binPath, err := ResolveBinaryPath(repoRoot, pin, os.LookupEnv)
	if err != nil {
		tb.Fatalf("REFUSED: %v", err)
	}
	admitted, err := admitResolvedBinary(tb.Context(), repoRoot, binPath, pin)
	if err != nil {
		tb.Fatalf("REFUSED: %v", err)
	}
	return NewOracle(admitted)
}

// StandardImportsMode controls placement of the oracle's own installed
// `include/` directory (the 20 reference `google/protobuf/*.proto` files) on
// the `-I` search path. Note that even under StandardImportsOmit, native
// `protoc` may still fall back to searching `../include` relative to its own
// executable after explicit `-I` roots.
type StandardImportsMode uint8

const (
	// StandardImportsBefore places `-I<oracle.IncludeDir>` before caller
	// Files and IncludeDirs so installed `google/protobuf/*.proto` files
	// resolve first and cannot be shadowed.
	StandardImportsBefore StandardImportsMode = iota

	// StandardImportsAfter appends `-I<oracle.IncludeDir>` after caller Files
	// and IncludeDirs.
	StandardImportsAfter

	// StandardImportsOmit omits `-I<oracle.IncludeDir>` from explicit `-I`
	// flags.
	StandardImportsOmit
)

// CompileRequest configures a closed-environment `protoc --descriptor_set_out`
// invocation against an admitted Oracle.
type CompileRequest struct {
	// Files optionally materializes an isolated in-memory tree of canonical
	// slash-separated relative `.proto` paths before invoking `protoc`.
	Files map[string][]byte

	// IncludeDirs lists explicit `-I` roots in precedence order (after the
	// materialized Files root when Files is non-empty).
	IncludeDirs []string

	// Targets lists the entry `.proto` logical paths passed to `protoc`.
	Targets []string

	// StandardImports controls `-I` placement of the oracle's installed
	// standard include directory.
	StandardImports StandardImportsMode

	IncludeImports    bool
	IncludeSourceInfo bool
	RetainOptions     bool
}

// DefaultCompileRequest returns standard differential-comparison flags:
// unshadowable reference standard includes (`StandardImportsBefore`),
// transitive imports included, full SourceCodeInfo, and source-retention
// options preserved.
func DefaultCompileRequest() CompileRequest {
	return CompileRequest{
		StandardImports:   StandardImportsBefore,
		IncludeImports:    true,
		IncludeSourceInfo: true,
		RetainOptions:     true,
	}
}

// CompileError reports a non-zero exit from `protoc` during descriptor
// compilation along with its captured stderr diagnostics.
type CompileError struct {
	ExitCode int
	Stderr   string
	Err      error
}

func (e *CompileError) Error() string {
	if e.Stderr != "" {
		return fmt.Sprintf("protoc exited %d: %s", e.ExitCode, strings.TrimSpace(e.Stderr))
	}
	return fmt.Sprintf("protoc exited %d: %v", e.ExitCode, e.Err)
}

func (e *CompileError) Unwrap() error { return e.Err }

func validateCanonicalRelativePath(rel string) (string, error) {
	if rel == "" || rel == "." || strings.ContainsRune(rel, '\\') || strings.ContainsRune(rel, 0) || !fs.ValidPath(rel) {
		return "", fmt.Errorf("testoracle: non-canonical virtual file path %q: %w", rel, ErrInvalidPath)
	}
	localRel, err := filepath.Localize(rel)
	if err != nil {
		return "", fmt.Errorf("testoracle: invalid virtual file path %q: %w: %w", rel, ErrInvalidPath, err)
	}
	return localRel, nil
}

func (o *Oracle) prepareIncludeArgs(
	workDir string,
	files map[string][]byte,
	includeDirs []string,
	stdMode StandardImportsMode,
) ([]string, error) {
	var args []string
	addStandardInclude := func() error {
		if o.admitted.IncludeDir == "" {
			return &RefusedError{
				Binary: o.admitted.Binary,
				Pin:    o.admitted.Pin.Summary(),
				Reason: "StandardImports requested but oracle installation has no adjacent include directory",
			}
		}
		args = append(args, "-I"+o.admitted.IncludeDir)
		return nil
	}

	switch stdMode {
	case StandardImportsBefore:
		if err := addStandardInclude(); err != nil {
			return nil, err
		}
	case StandardImportsAfter, StandardImportsOmit:
	default:
		return nil, fmt.Errorf("testoracle: unknown StandardImportsMode %d", stdMode)
	}

	if len(files) > 0 {
		srcRoot := filepath.Join(workDir, "src")
		if err := os.MkdirAll(srcRoot, 0o755); err != nil {
			return nil, err
		}
		for _, rel := range sortedKeys(files) {
			localRel, pathErr := validateCanonicalRelativePath(rel)
			if pathErr != nil {
				return nil, pathErr
			}
			full := filepath.Join(srcRoot, localRel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(full, files[rel], 0o644); err != nil {
				return nil, err
			}
		}
		args = append(args, "-I"+srcRoot)
	}

	for _, dir := range includeDirs {
		args = append(args, "-I"+dir)
	}

	if stdMode == StandardImportsAfter {
		if err := addStandardInclude(); err != nil {
			return nil, err
		}
	}
	return args, nil
}

func (o *Oracle) execProtoc(ctx context.Context, workDir string, stdin []byte, args []string) ([]byte, string, error) {
	return o.execProtocWithEnv(ctx, workDir, nil, stdin, args)
}

func (o *Oracle) execProtocWithEnv(ctx context.Context, workDir string, extraEnv []string, stdin []byte, args []string) ([]byte, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var stdout, stderr bytes.Buffer
	runErr := runRetryingTextFileBusy(ctx, func() error {
		stdout.Reset()
		stderr.Reset()
		cmd := exec.CommandContext(ctx, o.admitted.Binary, args...)
		cmd.Path = o.admitted.Binary
		cmd.Dir = workDir
		cmd.Env = append(closedOracleEnv(workDir), extraEnv...)
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin)
		}
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		return cmd.Run()
	})
	if runErr != nil {
		code := -1
		if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok {
			code = exitErr.ExitCode()
		}
		return nil, stderr.String(), &CompileError{
			ExitCode: code,
			Stderr:   stderr.String(),
			Err:      runErr,
		}
	}
	return stdout.Bytes(), stderr.String(), nil
}

// CompileDescriptorSet invokes the admitted `protoc` binary in an isolated
// temporary directory with closed environment variables and unmarshals the
// resulting FileDescriptorSet.
func (o *Oracle) CompileDescriptorSet(ctx context.Context, req CompileRequest) (*descriptorpb.FileDescriptorSet, string, error) {
	if len(req.Targets) == 0 {
		return nil, "", fmt.Errorf("testoracle: %w: CompileRequest.Targets must not be empty", ErrInvalidRequest)
	}
	workDir, err := os.MkdirTemp("", "protocgo-oracle-*")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	outPath := filepath.Join(workDir, "out.binpb")
	args, err := o.prepareIncludeArgs(workDir, req.Files, req.IncludeDirs, req.StandardImports)
	if err != nil {
		return nil, "", err
	}
	args = append(args, "--descriptor_set_out="+outPath)
	if req.IncludeImports {
		args = append(args, "--include_imports")
	}
	if req.IncludeSourceInfo {
		args = append(args, "--include_source_info")
	}
	if req.RetainOptions {
		args = append(args, "--retain_options")
	}
	args = append(args, req.Targets...)

	_, stderr, err := o.execProtoc(ctx, workDir, nil, args)
	if err != nil {
		return nil, stderr, err
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		return nil, stderr, fmt.Errorf("reading protoc descriptor output: %w", err)
	}
	fds := &descriptorpb.FileDescriptorSet{}
	// Pass an explicit empty *protoregistry.Types so unmarshaling the oracle's
	// FileDescriptorSet never falls back to protoregistry.GlobalTypes.
	unmarshalOpts := proto.UnmarshalOptions{
		Resolver: new(protoregistry.Types),
	}
	if err := unmarshalOpts.Unmarshal(raw, fds); err != nil {
		return nil, stderr, fmt.Errorf("unmarshaling protoc descriptor output: %w", err)
	}
	return fds, stderr, nil
}

// EditionDefaultsRequest configures a closed-environment `protoc --edition_defaults_out`
// invocation against an admitted Oracle.
type EditionDefaultsRequest struct {
	Files           map[string][]byte
	IncludeDirs     []string
	Targets         []string
	StandardImports StandardImportsMode
	MinimumEdition  string
	MaximumEdition  string
}

// CompileEditionDefaults invokes `protoc --edition_defaults_out` in a closed
// environment and unmarshals the resulting FeatureSetDefaults with an isolated
// empty extension registry.
func (o *Oracle) CompileEditionDefaults(ctx context.Context, req EditionDefaultsRequest) (*descriptorpb.FeatureSetDefaults, string, error) {
	if len(req.Targets) == 0 {
		return nil, "", fmt.Errorf("testoracle: %w: EditionDefaultsRequest.Targets must not be empty", ErrInvalidRequest)
	}
	workDir, err := os.MkdirTemp("", "protocgo-oracle-defaults-*")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	outPath := filepath.Join(workDir, "defaults.binpb")
	args, err := o.prepareIncludeArgs(workDir, req.Files, req.IncludeDirs, req.StandardImports)
	if err != nil {
		return nil, "", err
	}
	args = append(args, "--edition_defaults_out="+outPath)
	if req.MinimumEdition != "" {
		args = append(args, "--edition_defaults_minimum="+req.MinimumEdition)
	}
	if req.MaximumEdition != "" {
		args = append(args, "--edition_defaults_maximum="+req.MaximumEdition)
	}
	args = append(args, req.Targets...)

	_, stderr, err := o.execProtoc(ctx, workDir, nil, args)
	if err != nil {
		return nil, stderr, err
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		return nil, stderr, fmt.Errorf("reading protoc edition_defaults output: %w", err)
	}
	defs := &descriptorpb.FeatureSetDefaults{}
	unmarshalOpts := proto.UnmarshalOptions{
		Resolver: new(protoregistry.Types),
	}
	if err := unmarshalOpts.Unmarshal(raw, defs); err != nil {
		return nil, stderr, fmt.Errorf("unmarshaling protoc edition_defaults output: %w", err)
	}
	return defs, stderr, nil
}

// EncodeMessage invokes `protoc --encode=<messageFullName>` over textformat stdin
// and returns the serialized wire bytes.
func (o *Oracle) EncodeMessage(ctx context.Context, req CompileRequest, messageFullName string, textproto []byte) ([]byte, string, error) {
	if len(req.Targets) == 0 {
		return nil, "", fmt.Errorf("testoracle: %w: CompileRequest.Targets must not be empty", ErrInvalidRequest)
	}
	workDir, err := os.MkdirTemp("", "protocgo-oracle-encode-*")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	args, err := o.prepareIncludeArgs(workDir, req.Files, req.IncludeDirs, req.StandardImports)
	if err != nil {
		return nil, "", err
	}
	args = append(args, "--encode="+messageFullName)
	args = append(args, req.Targets...)
	return o.execProtoc(ctx, workDir, textproto, args)
}

// DecodeMessage invokes `protoc --decode=<messageFullName>` over wire stdin and
// returns the formatted textformat output.
func (o *Oracle) DecodeMessage(ctx context.Context, req CompileRequest, messageFullName string, wire []byte) ([]byte, string, error) {
	if len(req.Targets) == 0 {
		return nil, "", fmt.Errorf("testoracle: %w: CompileRequest.Targets must not be empty", ErrInvalidRequest)
	}
	workDir, err := os.MkdirTemp("", "protocgo-oracle-decode-*")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	args, err := o.prepareIncludeArgs(workDir, req.Files, req.IncludeDirs, req.StandardImports)
	if err != nil {
		return nil, "", err
	}
	args = append(args, "--decode="+messageFullName)
	args = append(args, req.Targets...)
	return o.execProtoc(ctx, workDir, wire, args)
}

// PluginDirective configures one `--plugin=protoc-gen-<Name>=<PluginPath>` and
// `--<Name>_out=<outDir>` directive for Oracle.RunPlugins.
type PluginDirective struct {
	// Name is the short plugin suffix (for example "probe", mapping to
	// `protoc-gen-probe` and `--probe_out`).
	Name string

	// PluginPath is the absolute path to the plugin executable. When empty,
	// RunPlugins uses os.Executable() (allowing a Go test binary to act as a
	// hermetic plugin subprocess via TestMain).
	PluginPath string

	// Parameter is the optional `--<Name>_opt=<Parameter>` string.
	Parameter string
}

// PluginRequest configures a closed-environment `protoc --plugin=...` run.
type PluginRequest struct {
	Files           map[string][]byte
	IncludeDirs     []string
	Targets         []string
	StandardImports StandardImportsMode
	Plugins         []PluginDirective
	ExtraEnv        []string
}

// RunPlugins executes the admitted `protoc` binary with explicit `--plugin`
// directives (never searching PATH) into an isolated temporary output directory
// and returns all generated files keyed by canonical forward-slash relative path.
func (o *Oracle) RunPlugins(ctx context.Context, req PluginRequest) (map[string][]byte, string, error) {
	if len(req.Targets) == 0 {
		return nil, "", fmt.Errorf("testoracle: %w: PluginRequest.Targets must not be empty", ErrInvalidRequest)
	}
	if len(req.Plugins) == 0 {
		return nil, "", fmt.Errorf("testoracle: %w: PluginRequest.Plugins must not be empty", ErrInvalidRequest)
	}

	workDir, err := os.MkdirTemp("", "protocgo-oracle-plugin-*")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	outDir := filepath.Join(workDir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, "", err
	}

	args, err := o.prepareIncludeArgs(workDir, req.Files, req.IncludeDirs, req.StandardImports)
	if err != nil {
		return nil, "", err
	}

	var selfExe string
	for _, pd := range req.Plugins {
		if pd.Name == "" {
			return nil, "", fmt.Errorf("testoracle: %w: PluginDirective.Name must not be empty", ErrInvalidRequest)
		}
		exe := pd.PluginPath
		if exe == "" {
			if selfExe == "" {
				resolved, exeErr := os.Executable()
				if exeErr != nil {
					return nil, "", exeErr
				}
				selfExe = resolved
			}
			exe = selfExe
		}
		if !filepath.IsAbs(exe) {
			return nil, "", fmt.Errorf("testoracle: %w: PluginPath %q must be absolute", ErrInvalidRequest, exe)
		}
		args = append(args, fmt.Sprintf("--plugin=protoc-gen-%s=%s", pd.Name, exe))
		args = append(args, fmt.Sprintf("--%s_out=%s", pd.Name, outDir))
		if pd.Parameter != "" {
			args = append(args, fmt.Sprintf("--%s_opt=%s", pd.Name, pd.Parameter))
		}
	}
	args = append(args, req.Targets...)

	_, stderr, err := o.execProtocWithEnv(ctx, workDir, req.ExtraEnv, nil, args)
	if err != nil {
		return nil, stderr, err
	}

	outputs := make(map[string][]byte)
	walkErr := filepath.WalkDir(outDir, func(full string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			return nil
		}
		rel, rErr := filepath.Rel(outDir, full)
		if rErr != nil {
			return rErr
		}
		data, rdErr := os.ReadFile(full)
		if rdErr != nil {
			return rdErr
		}
		outputs[filepath.ToSlash(rel)] = data
		return nil
	})
	if walkErr != nil {
		return nil, stderr, walkErr
	}
	return outputs, stderr, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// runRetryingTextFileBusy retries fn when spawning a freshly written executable
// hits a transient kernel ETXTBSY race caused by a concurrent fork/exec in
// another goroutine before its child closes O_CLOEXEC descriptors on execve.
func runRetryingTextFileBusy(ctx context.Context, fn func() error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	delay := time.Millisecond
	for attempt := 0; ; attempt++ {
		err := fn()
		if err == nil || !isTextFileBusy(err) || attempt >= 10 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, 50*time.Millisecond)
	}
}
