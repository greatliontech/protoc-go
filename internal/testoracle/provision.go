package testoracle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const (
	// SourceRepoEnvOverride allows developer provisioning to fetch the pinned
	// Protocol Buffers commit from a local mirror or alternate URL without
	// relaxing the commit or version pin.
	SourceRepoEnvOverride = "PROTOCGO_REF_REPO"

	// AbseilRepoEnvOverride allows developer provisioning to fetch the pinned
	// Abseil C++ commit from a local mirror or alternate URL without relaxing
	// the commit pin.
	AbseilRepoEnvOverride = "PROTOCGO_ABSL_REF_REPO"

	manifestFileName = ".manifest.sha256"
)

func strippedGitEnvKeys() []string {
	return []string{
		"GIT_DIR",
		"GIT_WORK_TREE",
		"GIT_INDEX_FILE",
		"GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_COMMON_DIR",
		"GIT_PREFIX",
	}
}

// ProvisionOptions configures developer-time `.ref/protobuf` + `.ref/abseil-cpp`
// source and `.ref/protoc-oracle` binary provisioning.
type ProvisionOptions struct {
	Pin              PinSpec
	LookupEnv        func(string) (string, bool)
	BootstrapGitPath string
	CMakePath        string
	Jobs             int
}

// DefaultProvisionOptions returns default provisioning settings using
// DefaultPin and host CPU parallelism.
func DefaultProvisionOptions() ProvisionOptions {
	return ProvisionOptions{
		Pin:  DefaultPin(),
		Jobs: max(runtime.NumCPU(), 1),
	}
}

func (o ProvisionOptions) effectivePin() PinSpec {
	if o.Pin.isZero() {
		return DefaultPin()
	}
	return o.Pin.Clone()
}

func (o ProvisionOptions) normalized() (PinSpec, func(string) (string, bool), string, string, int, error) {
	pin := o.effectivePin()
	lookup := o.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	gitPath := o.BootstrapGitPath
	if gitPath == "" {
		resolved, err := exec.LookPath("git")
		if err != nil {
			return PinSpec{}, nil, "", "", 0, &RefusedError{
				Pin:    pin.Summary(),
				Reason: fmt.Sprintf("bootstrap git executable not found: %v", err),
			}
		}
		gitPath = resolved
	}
	cmakePath := o.CMakePath
	jobs := o.Jobs
	if jobs <= 0 {
		jobs = max(runtime.NumCPU(), 1)
	}
	return pin, lookup, gitPath, cmakePath, jobs, nil
}

// ProvisionSource ensures `<repoRoot>/.ref/protobuf` holds an unmodified
// checkout at pin.Commit (and `<repoRoot>/.ref/abseil-cpp` holds an unmodified
// checkout at pin.AbseilCommit when configured). Clean matching checkouts are
// reused offline, while dirty or mismatched checkouts are refused rather than
// overwritten.
func ProvisionSource(ctx context.Context, repoRoot string, opts ProvisionOptions) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	effPin := opts.effectivePin()
	if repoRoot == "" {
		return "", &RefusedError{
			Pin:    effPin.Summary(),
			Reason: "repository root is required for source provisioning",
		}
	}
	pin, lookup, gitPath, _, _, err := opts.normalized()
	if err != nil {
		return "", err
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", err
	}
	unlock, err := acquireFileLock(ctx, filepath.Join(absRoot, ".ref", ".provision.lock"))
	if err != nil {
		return "", err
	}
	defer unlock()

	srcDir, _, err := provisionSourcesLocked(ctx, absRoot, pin, lookup, gitPath)
	return srcDir, err
}

func provisionSourcesLocked(
	ctx context.Context,
	absRoot string,
	pin PinSpec,
	lookup func(string) (string, bool),
	gitPath string,
) (srcDir string, abseilDir string, err error) {
	protoRepo := pin.AcquisitionRepo
	if override, ok := lookup(SourceRepoEnvOverride); ok && strings.TrimSpace(override) != "" {
		protoRepo = strings.TrimSpace(override)
	}
	srcDir = ManagedSourceDir(absRoot)
	if err := provisionSingleCheckout(ctx, absRoot, srcDir, ".protobuf-stage-*", protoRepo, pin.Commit, pin.Summary(), gitPath); err != nil {
		return "", "", err
	}

	if pin.AbseilCommit != "" {
		abslRepo := pin.AbseilRepo
		if override, ok := lookup(AbseilRepoEnvOverride); ok && strings.TrimSpace(override) != "" {
			abslRepo = strings.TrimSpace(override)
		}
		abseilDir = ManagedAbseilSourceDir(absRoot)
		if err := provisionSingleCheckout(ctx, absRoot, abseilDir, ".abseil-stage-*", abslRepo, pin.AbseilCommit, pin.Summary(), gitPath); err != nil {
			return "", "", err
		}
	}

	return srcDir, abseilDir, nil
}

func provisionSingleCheckout(
	ctx context.Context,
	absRoot string,
	targetDir string,
	stagePattern string,
	repoURL string,
	wantCommit string,
	pinSummary string,
	gitPath string,
) error {
	relLabel, relErr := filepath.Rel(absRoot, targetDir)
	if relErr != nil {
		relLabel = targetDir
	}
	relLabel = filepath.ToSlash(relLabel)

	if st, err := os.Stat(targetDir); err == nil {
		if !st.IsDir() {
			return &RefusedError{
				Binary: targetDir,
				Pin:    pinSummary,
				Reason: fmt.Sprintf("%s exists and is not a directory", relLabel),
			}
		}
		return verifyCleanCheckout(ctx, gitPath, targetDir, relLabel, wantCommit, pinSummary)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	refParent := filepath.Join(absRoot, ".ref")
	if err := os.MkdirAll(refParent, 0o755); err != nil {
		return err
	}
	stageDir, err := os.MkdirTemp(refParent, stagePattern)
	if err != nil {
		return err
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	if _, err := runTool(ctx, gitPath, stageDir, "init", "-q"); err != nil {
		return fmt.Errorf("git init in %s staging checkout: %w", relLabel, err)
	}
	if _, err := runTool(ctx, gitPath, stageDir, "fetch", "--depth", "1", repoURL, wantCommit); err != nil {
		return &RefusedError{
			Pin:    pinSummary,
			Reason: fmt.Sprintf("fetching pinned commit %s for %s from %s failed: %v", wantCommit, relLabel, repoURL, err),
		}
	}
	if _, err := runTool(ctx, gitPath, stageDir, "checkout", "-q", "FETCH_HEAD"); err != nil {
		return fmt.Errorf("git checkout FETCH_HEAD for %s: %w", relLabel, err)
	}
	if err := verifyCleanCheckout(ctx, gitPath, stageDir, relLabel, wantCommit, pinSummary); err != nil {
		return err
	}
	if err := os.Rename(stageDir, targetDir); err != nil {
		if verifyErr := verifyCleanCheckout(ctx, gitPath, targetDir, relLabel, wantCommit, pinSummary); verifyErr == nil {
			return nil
		}
		return fmt.Errorf("publishing %s checkout: %w", relLabel, err)
	}
	cleanupStage = false
	return nil
}

func verifyCleanCheckout(ctx context.Context, gitPath, dir, label, wantCommit, pinSummary string) error {
	headOut, err := runTool(ctx, gitPath, dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return &RefusedError{
			Binary: dir,
			Pin:    pinSummary,
			Reason: fmt.Sprintf("%s is not a valid git checkout: %v", label, err),
		}
	}
	gotCommit := strings.TrimSpace(headOut)
	if gotCommit != wantCommit {
		return &RefusedError{
			Binary: dir,
			Pin:    pinSummary,
			Found:  gotCommit,
			Reason: fmt.Sprintf("%s commit mismatch: expected %s", label, wantCommit),
		}
	}

	statusOut, err := runTool(ctx, gitPath, dir, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return &RefusedError{
			Binary: dir,
			Pin:    pinSummary,
			Reason: fmt.Sprintf("checking %s working tree cleanliness failed: %v", label, err),
		}
	}
	if strings.TrimSpace(statusOut) != "" {
		return &RefusedError{
			Binary: dir,
			Pin:    pinSummary,
			Found:  strings.TrimSpace(statusOut),
			Reason: fmt.Sprintf("%s contains uncommitted or untracked modifications", label),
		}
	}
	return nil
}

// ProvisionProtoc ensures `.ref/protobuf` (and `.ref/abseil-cpp` when pinned)
// are provisioned and builds/validates the managed
// `.ref/protoc-oracle/<generation>/bin/protoc` binary when not already present
// and manifest-verified.
func ProvisionProtoc(ctx context.Context, repoRoot string, opts ProvisionOptions) (AdmittedOracle, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	effPin := opts.effectivePin()
	if repoRoot == "" {
		return AdmittedOracle{}, &RefusedError{
			Pin:    effPin.Summary(),
			Reason: "repository root is required for oracle build provisioning",
		}
	}
	pin, lookup, gitPath, cmakePath, jobs, err := opts.normalized()
	if err != nil {
		return AdmittedOracle{}, err
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return AdmittedOracle{}, err
	}
	unlock, err := acquireFileLock(ctx, filepath.Join(absRoot, ".ref", ".provision.lock"))
	if err != nil {
		return AdmittedOracle{}, err
	}
	defer unlock()

	srcDir, abseilDir, err := provisionSourcesLocked(ctx, absRoot, pin, lookup, gitPath)
	if err != nil {
		return AdmittedOracle{}, err
	}

	genDir := ManagedGenerationDir(absRoot, pin)
	binPath := ManagedProtocBinaryPath(absRoot, pin)
	if _, stErr := os.Stat(genDir); stErr == nil {
		if err := verifyGenerationManifest(genDir, pin); err != nil {
			return AdmittedOracle{}, err
		}
		return AdmitBinary(ctx, binPath, pin)
	} else if !errors.Is(stErr, os.ErrNotExist) {
		return AdmittedOracle{}, stErr
	}

	if cmakePath == "" {
		resolved, lookErr := exec.LookPath("cmake")
		if lookErr != nil {
			return AdmittedOracle{}, &RefusedError{
				Pin:    pin.Summary(),
				Reason: fmt.Sprintf("cmake executable not found for building .ref/protoc-oracle: %v", lookErr),
			}
		}
		cmakePath = resolved
	}

	oracleParent := filepath.Join(absRoot, ".ref", "protoc-oracle")
	if err := os.MkdirAll(oracleParent, 0o755); err != nil {
		return AdmittedOracle{}, err
	}
	workDir, err := os.MkdirTemp(oracleParent, ".build-*")
	if err != nil {
		return AdmittedOracle{}, err
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	buildDir := filepath.Join(workDir, "build")
	stageInstallDir := filepath.Join(workDir, "install")

	cfgArgs := make([]string, 0, 8+len(pin.CMakeArgs))
	cfgArgs = append(cfgArgs,
		"-S", srcDir,
		"-B", buildDir,
		"-DCMAKE_INSTALL_PREFIX="+stageInstallDir,
	)
	if abseilDir != "" {
		cfgArgs = append(cfgArgs,
			"-DFETCHCONTENT_SOURCE_DIR_ABSL="+abseilDir,
			"-DFETCHCONTENT_FULLY_DISCONNECTED=ON",
		)
	}
	cfgArgs = append(cfgArgs, pin.CMakeArgs...)

	if _, err := runTool(ctx, cmakePath, workDir, cfgArgs...); err != nil {
		return AdmittedOracle{}, &RefusedError{
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("cmake configure failed: %v", err),
		}
	}
	if _, err := runTool(ctx, cmakePath, workDir, "--build", buildDir, "--config", "Release", "--parallel", strconv.Itoa(jobs)); err != nil {
		return AdmittedOracle{}, &RefusedError{
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("cmake build failed: %v", err),
		}
	}
	if _, err := runTool(ctx, cmakePath, workDir, "--install", buildDir, "--config", "Release", "--prefix", stageInstallDir); err != nil {
		return AdmittedOracle{}, &RefusedError{
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("cmake install failed: %v", err),
		}
	}

	stageBin := filepath.Join(stageInstallDir, "bin", protocExecutableName())
	if _, err := AdmitBinary(ctx, stageBin, pin); err != nil {
		return AdmittedOracle{}, err
	}
	if err := writeGenerationManifest(stageInstallDir, pin); err != nil {
		return AdmittedOracle{}, err
	}
	if err := os.Rename(stageInstallDir, genDir); err != nil {
		if verifyErr := verifyGenerationManifest(genDir, pin); verifyErr == nil {
			return AdmitBinary(ctx, binPath, pin)
		}
		return AdmittedOracle{}, fmt.Errorf("publishing oracle generation %s: %w", genDir, err)
	}
	return AdmitBinary(ctx, binPath, pin)
}

func collectInstalledProtoRelPaths(genDir string) ([]string, error) {
	incDir := filepath.Join(genDir, "include")
	var relPaths []string
	err := filepath.WalkDir(incDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".proto") {
			return nil
		}
		rel, err := filepath.Rel(genDir, path)
		if err != nil {
			return err
		}
		relPaths = append(relPaths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(relPaths)
	return relPaths, nil
}

func writeGenerationManifest(genDir string, pin PinSpec) error {
	binRel := "bin/" + protocExecutableName()
	binPath := filepath.Join(genDir, filepath.FromSlash(binRel))
	binSum, err := sha256File(binPath)
	if err != nil {
		return err
	}
	protoRels, err := collectInstalledProtoRelPaths(genDir)
	if err != nil {
		return &RefusedError{
			Binary: filepath.Join(genDir, "include"),
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("scanning installed include directory failed: %v", err),
		}
	}
	if !slices.Contains(protoRels, "include/google/protobuf/descriptor.proto") {
		return &RefusedError{
			Binary: filepath.Join(genDir, "include", "google", "protobuf", "descriptor.proto"),
			Pin:    pin.Summary(),
			Reason: "installed canonical descriptor.proto missing",
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n", binSum, binRel)
	for _, rel := range protoRels {
		sum, hashErr := sha256File(filepath.Join(genDir, filepath.FromSlash(rel)))
		if hashErr != nil {
			return hashErr
		}
		fmt.Fprintf(&b, "%s  %s\n", sum, rel)
	}
	return os.WriteFile(filepath.Join(genDir, manifestFileName), []byte(b.String()), 0o644)
}

func verifyGenerationManifest(genDir string, pin PinSpec) error {
	manifestPath := filepath.Join(genDir, manifestFileName)
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return &RefusedError{
			Binary: genDir,
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("oracle generation manifest missing or unreadable: %v", err),
		}
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return &RefusedError{
			Binary: genDir,
			Pin:    pin.Summary(),
			Reason: "oracle generation manifest is empty",
		}
	}

	wantBinRel := "bin/" + protocExecutableName()
	seen := make(map[string]bool)
	var manifestProtoRels []string

	for line := range strings.SplitSeq(trimmed, "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), "  ", 2)
		if len(parts) != 2 {
			return &RefusedError{
				Binary: genDir,
				Pin:    pin.Summary(),
				Found:  line,
				Reason: "malformed oracle generation manifest entry",
			}
		}
		wantSum, relPath := parts[0], parts[1]
		localRel, pathErr := validateCanonicalRelativePath(relPath)
		if pathErr != nil {
			return &RefusedError{
				Binary: genDir,
				Pin:    pin.Summary(),
				Found:  relPath,
				Reason: "non-canonical path in oracle generation manifest",
			}
		}
		if seen[relPath] {
			return &RefusedError{
				Binary: genDir,
				Pin:    pin.Summary(),
				Found:  relPath,
				Reason: "duplicate path in oracle generation manifest",
			}
		}
		seen[relPath] = true

		switch {
		case relPath == wantBinRel:
		case strings.HasPrefix(relPath, "include/") && strings.HasSuffix(relPath, ".proto"):
			manifestProtoRels = append(manifestProtoRels, relPath)
		default:
			return &RefusedError{
				Binary: genDir,
				Pin:    pin.Summary(),
				Found:  relPath,
				Reason: "unexpected file role in oracle generation manifest",
			}
		}

		gotSum, err := sha256File(filepath.Join(genDir, localRel))
		if err != nil {
			return &RefusedError{
				Binary: genDir,
				Pin:    pin.Summary(),
				Reason: fmt.Sprintf("manifest file %s unreadable: %v", relPath, err),
			}
		}
		if gotSum != wantSum {
			return &RefusedError{
				Binary: genDir,
				Pin:    pin.Summary(),
				Found:  gotSum,
				Reason: fmt.Sprintf("manifest digest mismatch for %s (expected %s)", relPath, wantSum),
			}
		}
	}

	if !seen[wantBinRel] {
		return &RefusedError{
			Binary: genDir,
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("oracle generation manifest missing %s entry", wantBinRel),
		}
	}
	if !seen["include/google/protobuf/descriptor.proto"] {
		return &RefusedError{
			Binary: genDir,
			Pin:    pin.Summary(),
			Reason: "oracle generation manifest missing include/google/protobuf/descriptor.proto",
		}
	}

	diskProtoRels, err := collectInstalledProtoRelPaths(genDir)
	if err != nil {
		return &RefusedError{
			Binary: genDir,
			Pin:    pin.Summary(),
			Reason: fmt.Sprintf("scanning installed include directory failed: %v", err),
		}
	}
	slices.Sort(manifestProtoRels)
	if !slices.Equal(manifestProtoRels, diskProtoRels) {
		return &RefusedError{
			Binary: genDir,
			Pin:    pin.Summary(),
			Found:  fmt.Sprintf("disk=%v manifest=%v", diskProtoRels, manifestProtoRels),
			Reason: "installed include .proto set differs from oracle generation manifest",
		}
	}
	return nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func sanitizedToolEnv(parentEnv []string) []string {
	stripped := strippedGitEnvKeys()
	out := make([]string, 0, len(parentEnv)+1)
	for _, kv := range parentEnv {
		key, _, _ := strings.Cut(kv, "=")
		if strings.EqualFold(key, "GIT_TERMINAL_PROMPT") ||
			slices.ContainsFunc(stripped, func(blocked string) bool { return strings.EqualFold(key, blocked) }) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "GIT_TERMINAL_PROMPT=0")
	return out
}

func runTool(ctx context.Context, binPath, dir string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	err := runRetryingTextFileBusy(ctx, func() error {
		stdout.Reset()
		stderr.Reset()
		cmd := exec.CommandContext(ctx, binPath, args...)
		cmd.Dir = dir
		cmd.Env = sanitizedToolEnv(os.Environ())
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		return cmd.Run()
	})
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return stdout.String(), fmt.Errorf("%w: %s", err, msg)
		}
		return stdout.String(), err
	}
	return stdout.String(), nil
}
