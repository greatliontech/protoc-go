// Package arch holds mechanical structural proofs over protoc-go's package
// dependency DAG, internal-package confinement, zero-CGO / zero-ambient-I/O
// purity boundaries, zero global protoregistry touch, and single-place
// reference oracle pin hygiene.
package arch

import (
	"bytes"
	"context"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go"
	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/internal/testoracle"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/workspace"
	"github.com/greatliontech/stipulator/stipulate/structural"
)

const modulePrefix = "github.com/greatliontech/protoc-go"

var allowedInternalPackages = []string{
	"internal/arch",
	"internal/protogen",
	"internal/testoracle",
	"internal/testoracle/provision",
}

var forbiddenAmbientIOPackages = []string{
	"io/ioutil",
	"os",
	"os/exec",
	"os/signal",
	"os/user",
	"path/filepath",
	"syscall",
}

var (
	docCPPFilenameRe = regexp.MustCompile(`\b[A-Za-z0-9_/-]+\.(?:cc|h|hpp)\b`)
	goCPPFilenameRe  = regexp.MustCompile(`(?:[A-Za-z0-9_-]+/[A-Za-z0-9_/-]*|[A-Za-z0-9]+_[A-Za-z0-9_]*|\b(?:descriptor|parser|tokenizer|importer|text_format|feature_resolver|retention|wire_format|extension_set|message_lite|generated_message|plugin|subprocess|versions))\.(?:cc|h|hpp)\b`)
	protoFenceRe     = regexp.MustCompile("(?s)```proto(?:buf)?\\b.*?```")
)

func isForbiddenAmbientImport(impPath string) bool {
	if slices.Contains(forbiddenAmbientIOPackages, impPath) {
		return true
	}
	return impPath == "golang.org/x/sys" || strings.HasPrefix(impPath, "golang.org/x/sys/")
}

func TestPackageDependencyGraph(t *testing.T) {
	t.Parallel()

	structural.NoImport(t, modulePrefix+"/...", "C")
	structural.NoImport(t, modulePrefix, modulePrefix+"/source/hostfs")
	for _, noProtoPkg := range []string{
		modulePrefix + "/span",
		modulePrefix + "/diag",
		modulePrefix + "/token",
		modulePrefix + "/cst",
		modulePrefix + "/syntax",
		modulePrefix + "/format",
		modulePrefix + "/source",
		modulePrefix + "/source/hostfs",
	} {
		structural.NoImport(t, noProtoPkg, "google.golang.org/protobuf/...")
	}
	structural.ImportAllowlist(t, modulePrefix+"/...", map[string]structural.ImportRule{
		modulePrefix: {
			Internal: []string{
				modulePrefix + "/compile",
				modulePrefix + "/format",
				modulePrefix + "/source",
				modulePrefix + "/syntax",
				modulePrefix + "/workspace",
			},
		},
		modulePrefix + "/span": {},
		modulePrefix + "/diag": {
			Internal: []string{
				modulePrefix + "/span",
			},
		},
		modulePrefix + "/token": {
			Internal: []string{
				modulePrefix + "/diag",
				modulePrefix + "/span",
			},
		},
		modulePrefix + "/cst": {
			Internal: []string{
				modulePrefix + "/span",
				modulePrefix + "/token",
			},
		},
		modulePrefix + "/syntax": {
			Internal: []string{
				modulePrefix + "/cst",
				modulePrefix + "/diag",
				modulePrefix + "/span",
				modulePrefix + "/token",
			},
		},
		modulePrefix + "/format": {
			Internal: []string{
				modulePrefix + "/cst",
				modulePrefix + "/diag",
				modulePrefix + "/span",
				modulePrefix + "/syntax",
				modulePrefix + "/token",
			},
		},
		modulePrefix + "/source": {},
		modulePrefix + "/source/hostfs": {
			Internal: []string{
				modulePrefix + "/source",
			},
		},
		modulePrefix + "/edition": {
			Internal: []string{
				modulePrefix + "/syntax",
				modulePrefix + "/token",
			},
			ThirdParty: []string{
				"google.golang.org/protobuf/encoding/protowire",
				"google.golang.org/protobuf/proto",
				"google.golang.org/protobuf/reflect/protodesc",
				"google.golang.org/protobuf/reflect/protoreflect",
				"google.golang.org/protobuf/reflect/protoregistry",
				"google.golang.org/protobuf/types/descriptorpb",
				"google.golang.org/protobuf/types/dynamicpb",
			},
		},
		modulePrefix + "/descriptor": {
			Internal: []string{
				modulePrefix + "/cst",
				modulePrefix + "/edition",
				modulePrefix + "/span",
				modulePrefix + "/token",
			},
			ThirdParty: []string{
				"google.golang.org/protobuf/encoding/protowire",
				"google.golang.org/protobuf/proto",
				"google.golang.org/protobuf/reflect/protoreflect",
				"google.golang.org/protobuf/reflect/protoregistry",
				"google.golang.org/protobuf/runtime/protoiface",
				"google.golang.org/protobuf/runtime/protoimpl",
				"google.golang.org/protobuf/types/descriptorpb",
				"google.golang.org/protobuf/types/dynamicpb",
			},
		},
		modulePrefix + "/wkt": {
			Internal: []string{
				modulePrefix + "/descriptor",
				modulePrefix + "/source",
			},
			ThirdParty: []string{
				"google.golang.org/protobuf/proto",
				"google.golang.org/protobuf/reflect/protoreflect",
				"google.golang.org/protobuf/reflect/protoregistry",
				"google.golang.org/protobuf/types/descriptorpb",
			},
		},
		modulePrefix + "/compile": {
			Internal: []string{
				modulePrefix + "/cst",
				modulePrefix + "/descriptor",
				modulePrefix + "/diag",
				modulePrefix + "/edition",
				modulePrefix + "/source",
				modulePrefix + "/span",
				modulePrefix + "/syntax",
				modulePrefix + "/token",
				modulePrefix + "/wkt",
			},
			ThirdParty: []string{
				"google.golang.org/protobuf/encoding/protowire",
				"google.golang.org/protobuf/proto",
				"google.golang.org/protobuf/reflect/protoreflect",
				"google.golang.org/protobuf/reflect/protoregistry",
				"google.golang.org/protobuf/types/descriptorpb",
				"google.golang.org/protobuf/types/dynamicpb",
			},
		},
		modulePrefix + "/workspace": {
			Internal: []string{
				modulePrefix + "/compile",
				modulePrefix + "/cst",
				modulePrefix + "/descriptor",
				modulePrefix + "/diag",
				modulePrefix + "/edition",
				modulePrefix + "/source",
				modulePrefix + "/span",
				modulePrefix + "/syntax",
				modulePrefix + "/token",
				modulePrefix + "/wkt",
			},
			ThirdParty: []string{
				"google.golang.org/protobuf/proto",
				"google.golang.org/protobuf/reflect/protoreflect",
				"google.golang.org/protobuf/types/descriptorpb",
			},
		},
		modulePrefix + "/plugin": {
			Internal: []string{
				modulePrefix + "/compile",
				modulePrefix + "/descriptor",
				modulePrefix + "/edition",
				modulePrefix + "/source",
				modulePrefix + "/span",
				modulePrefix + "/wkt",
			},
			ThirdParty: []string{
				"google.golang.org/protobuf/encoding/prototext",
				"google.golang.org/protobuf/proto",
				"google.golang.org/protobuf/reflect/protoreflect",
				"google.golang.org/protobuf/reflect/protoregistry",
				"google.golang.org/protobuf/types/descriptorpb",
				"google.golang.org/protobuf/types/pluginpb",
			},
		},
		modulePrefix + "/internal/protogen": {
			ThirdParty: []string{
				"google.golang.org/protobuf/proto",
				"google.golang.org/protobuf/types/descriptorpb",
				"pgregory.net/rapid",
			},
		},
		modulePrefix + "/internal/testoracle": {
			ThirdParty: []string{
				"golang.org/x/sys/unix",
				"golang.org/x/sys/windows",
				"google.golang.org/protobuf/proto",
				"google.golang.org/protobuf/reflect/protoregistry",
				"google.golang.org/protobuf/types/descriptorpb",
			},
		},
		modulePrefix + "/internal/testoracle/provision": {
			Internal: []string{
				modulePrefix + "/internal/testoracle",
			},
		},
	})
}

func TestInternalPackageConfinement(t *testing.T) {
	t.Parallel()

	structural.NoImport(t, modulePrefix+"/internal/testoracle", modulePrefix+"/internal/arch")
	structural.NoImport(t, modulePrefix+"/internal/testoracle/...", modulePrefix+"/internal/protogen")
	structural.NoImport(t, modulePrefix+"/internal/protogen", modulePrefix+"/internal/arch", modulePrefix+"/internal/testoracle/...")

	root, err := testoracle.RepoRoot()
	if err != nil {
		t.Fatalf("RepoRoot() error: %v", err)
	}
	nonInternalProdPkgs := make(map[string]struct{})
	err = walkAllRepoFiles(root, func(relSlash, _ string) error {
		segments := strings.Split(relSlash, "/")
		if !slices.Contains(segments, "internal") {
			if strings.HasSuffix(relSlash, ".go") && !strings.HasSuffix(relSlash, "_test.go") {
				dir := path.Dir(relSlash)
				if dir == "." {
					nonInternalProdPkgs[modulePrefix] = struct{}{}
				} else {
					nonInternalProdPkgs[modulePrefix+"/"+dir] = struct{}{}
				}
			}
			return nil
		}
		pkgDir := path.Dir(relSlash)
		if !slices.Contains(allowedInternalPackages, pkgDir) {
			t.Errorf("unapproved internal file %q in package directory %q (AGENTS.md reserves internal/* strictly for internal/arch, internal/protogen, and internal/testoracle)", relSlash, pkgDir)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scanning repository for internal/* confinement: %v", err)
	}
	if len(nonInternalProdPkgs) == 0 {
		t.Fatalf("discovered zero non-internal production packages")
	}
	pkgs := make([]string, 0, len(nonInternalProdPkgs))
	for pkg := range nonInternalProdPkgs {
		pkgs = append(pkgs, pkg)
	}
	slices.Sort(pkgs)
	for _, pkg := range pkgs {
		structural.NoImport(t, pkg, modulePrefix+"/internal/protogen")
	}
}

func TestAmbientOSIOConfinement(t *testing.T) {
	t.Parallel()

	// No package anywhere in the module may transitively import net/http.
	structural.NoImport(t, modulePrefix+"/...", "net/http")

	root, err := testoracle.RepoRoot()
	if err != nil {
		t.Fatalf("RepoRoot() error: %v", err)
	}

	nonOraclePkgs := make(map[string]struct{})
	fset := token.NewFileSet()
	err = walkProductionGoFiles(root, func(relSlash string, fullPath string) error {
		isTestOracle := strings.HasPrefix(relSlash, "internal/testoracle/")
		isHostFS := strings.HasPrefix(relSlash, "source/hostfs/")
		if !isTestOracle {
			dir := path.Dir(relSlash)
			if dir == "." {
				nonOraclePkgs[modulePrefix] = struct{}{}
			} else {
				nonOraclePkgs[modulePrefix+"/"+dir] = struct{}{}
			}
		}
		fileAST, parseErr := parser.ParseFile(fset, fullPath, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("parsing %s: %v", relSlash, parseErr)
			return nil
		}
		for _, imp := range fileAST.Imports {
			impPath, unqErr := strconv.Unquote(imp.Path.Value)
			if unqErr != nil {
				t.Errorf("unquoting import %s in %s: %v", imp.Path.Value, relSlash, unqErr)
				continue
			}
			if isTestOracle {
				// internal/testoracle is exempted from ambient OS I/O confinement and
				// transitively pulls net on Windows via golang.org/x/sys/windows, but
				// must never directly import net or net/http.
				if impPath == "net" || impPath == "net/http" {
					t.Errorf("%s directly imports %q", relSlash, impPath)
				}
				continue
			}
			if !isForbiddenAmbientImport(impPath) {
				continue
			}
			if isHostFS && (impPath == "os" || impPath == "path/filepath") {
				continue
			}
			t.Errorf("%s imports ambient OS package %q; confine host filesystem I/O strictly to os and path/filepath in source/hostfs (and internal/testoracle)", relSlash, impPath)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scanning production Go files: %v", err)
	}
	if len(nonOraclePkgs) == 0 {
		t.Fatalf("discovered zero non-oracle production packages")
	}
	pkgs := make([]string, 0, len(nonOraclePkgs))
	for pkg := range nonOraclePkgs {
		pkgs = append(pkgs, pkg)
	}
	slices.Sort(pkgs)
	for _, pkg := range pkgs {
		structural.NoImport(t, pkg, "net")
	}
}

func TestZeroGlobalRegistryTouch(t *testing.T) {
	t.Parallel()

	structural.NoImport(t, modulePrefix+"/...", "github.com/bufbuild/protocompile/...")

	root, err := testoracle.RepoRoot()
	if err != nil {
		t.Fatalf("RepoRoot() error: %v", err)
	}

	fset := token.NewFileSet()
	err = walkProductionGoFiles(root, func(relSlash string, fullPath string) error {
		fileAST, parseErr := parser.ParseFile(fset, fullPath, nil, 0)
		if parseErr != nil {
			t.Errorf("parsing %s: %v", relSlash, parseErr)
			return nil
		}
		protoregAliases := map[string]bool{"protoregistry": true}
		protoAliases := map[string]bool{"proto": true}
		prototextAliases := map[string]bool{"prototext": true}
		protojsonAliases := map[string]bool{"protojson": true}
		for _, imp := range fileAST.Imports {
			impPath, unqErr := strconv.Unquote(imp.Path.Value)
			if unqErr != nil {
				t.Errorf("unquoting import %s in %s: %v", imp.Path.Value, relSlash, unqErr)
				continue
			}
			if impPath == "unsafe" {
				t.Errorf("%s directly imports unsafe; protoc-go packages must remain 100%% safe pure Go", relSlash)
			}
			recordAlias := func(dst map[string]bool) {
				t.Helper()
				if imp.Name == nil {
					return
				}
				if imp.Name.Name == "." {
					t.Errorf("%s dot-imports %s; dot imports are forbidden", relSlash, impPath)
				} else if imp.Name.Name != "_" {
					dst[imp.Name.Name] = true
				}
			}
			switch impPath {
			case "google.golang.org/protobuf/reflect/protoregistry":
				recordAlias(protoregAliases)
			case "google.golang.org/protobuf/proto":
				recordAlias(protoAliases)
			case "google.golang.org/protobuf/encoding/prototext":
				recordAlias(prototextAliases)
			case "google.golang.org/protobuf/encoding/protojson":
				recordAlias(protojsonAliases)
			}
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				pkgIdent, ok := node.X.(*ast.Ident)
				if !ok {
					return true
				}
				sel := node.Sel.Name
				if protoregAliases[pkgIdent.Name] && (sel == "GlobalFiles" || sel == "GlobalTypes") {
					pos := fset.Position(node.Pos())
					t.Errorf("%s:%d:%d accesses %s.%s (forbidden by REQ-arch-registry-isolation)",
						relSlash, pos.Line, pos.Column, pkgIdent.Name, sel)
				}
				if protoAliases[pkgIdent.Name] && sel == "Unmarshal" {
					pos := fset.Position(node.Pos())
					t.Errorf("%s:%d:%d references bare %s.Unmarshal which defaults to GlobalTypes; use UnmarshalOptions{Resolver: ...}",
						relSlash, pos.Line, pos.Column, pkgIdent.Name)
				}
				if (prototextAliases[pkgIdent.Name] || protojsonAliases[pkgIdent.Name]) &&
					(sel == "Marshal" || sel == "Unmarshal" || sel == "Format") {
					pos := fset.Position(node.Pos())
					t.Errorf("%s:%d:%d references bare %s.%s which defaults to GlobalTypes; use MarshalOptions/UnmarshalOptions{Resolver: ...}",
						relSlash, pos.Line, pos.Column, pkgIdent.Name, sel)
				}
			case *ast.CompositeLit:
				selExpr, ok := node.Type.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkgIdent, ok := selExpr.X.(*ast.Ident)
				if !ok {
					return true
				}
				typeName := selExpr.Sel.Name
				needsResolver := (protoAliases[pkgIdent.Name] && typeName == "UnmarshalOptions") ||
					((prototextAliases[pkgIdent.Name] || protojsonAliases[pkgIdent.Name]) &&
						(typeName == "MarshalOptions" || typeName == "UnmarshalOptions"))
				if !needsResolver {
					return true
				}
				hasResolver := false
				for _, elt := range node.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok {
						if kIdent, ok := kv.Key.(*ast.Ident); ok && kIdent.Name == "Resolver" {
							if vIdent, isIdent := kv.Value.(*ast.Ident); isIdent && vIdent.Name == "nil" {
								pos := fset.Position(kv.Value.Pos())
								t.Errorf("%s:%d:%d %s.%s literal sets Resolver: nil (falls back to GlobalTypes; forbidden by REQ-arch-registry-isolation)",
									relSlash, pos.Line, pos.Column, pkgIdent.Name, typeName)
							}
							hasResolver = true
							break
						}
					}
				}
				if !hasResolver {
					pos := fset.Position(node.Pos())
					t.Errorf("%s:%d:%d %s.%s literal omits explicit Resolver field (defaults to GlobalTypes; forbidden by REQ-arch-registry-isolation)",
						relSlash, pos.Line, pos.Column, pkgIdent.Name, typeName)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("scanning production Go files for GlobalFiles/GlobalTypes: %v", err)
	}
}

func TestRootFacadeSurfaceAndPurity(t *testing.T) {
	t.Parallel()

	structural.NoImport(t, modulePrefix, modulePrefix+"/source/hostfs")

	structural.FunctionSignature[func(context.Context, []string, protoc.CompileOptions) (*compile.Result, error)](t, protoc.Compile)
	structural.FunctionSignature[func([]byte, protoc.ParseOptions) *syntax.Tree](t, protoc.Parse)
	structural.FunctionSignature[func([]byte) ([]byte, error)](t, protoc.Format)
	structural.FunctionSignature[func(protoc.WorkspaceOptions) (*workspace.Workspace, error)](t, protoc.NewWorkspace)
	structural.FunctionSignature[func() protoc.CompileOptions](t, protoc.DefaultCompileOptions)
	structural.FunctionSignature[func() protoc.ParseOptions](t, protoc.DefaultParseOptions)
	structural.FunctionSignature[func() protoc.WorkspaceOptions](t, protoc.DefaultWorkspaceOptions)

	structural.ExportedData[protoc.CompileOptions](t,
		structural.FieldOf[source.Resolver]("Resolver"),
		structural.FieldOf[bool]("IncludeStandardImports"),
		structural.FieldOf[bool]("IncludeImports"),
		structural.FieldOf[bool]("IncludeSourceInfo"),
		structural.FieldOf[bool]("RetainSourceOptions"),
		structural.FieldOf[bool]("RequireSyntaxIdentifier"),
		structural.FieldOf[bool]("AllowUnstable"),
		structural.FieldOf[bool]("StrictUnusedImports"),
		structural.FieldOf[bool]("Partial"),
	)
	structural.ExportedData[protoc.ParseOptions](t,
		structural.FieldOf[string]("File"),
		structural.FieldOf[bool]("RequireSyntaxIdentifier"),
	)
	structural.ExportedData[protoc.WorkspaceOptions](t,
		structural.FieldOf[source.Resolver]("Resolver"),
		structural.FieldOf[[]string]("Files"),
		structural.FieldOf[[]string]("ReadOnlyFiles"),
		structural.FieldOf[bool]("IncludeStandardImports"),
		structural.FieldOf[bool]("RequireSyntaxIdentifier"),
		structural.FieldOf[bool]("AllowUnstable"),
		structural.FieldOf[bool]("StrictUnusedImports"),
	)

	allowedRootExports := map[string]bool{
		"Compile":                 true,
		"Parse":                   true,
		"Format":                  true,
		"NewWorkspace":            true,
		"CompileOptions":          true,
		"DefaultCompileOptions":   true,
		"ParseOptions":            true,
		"DefaultParseOptions":     true,
		"WorkspaceOptions":        true,
		"DefaultWorkspaceOptions": true,
	}

	root, err := testoracle.RepoRoot()
	if err != nil {
		t.Fatalf("RepoRoot() error: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("ReadDir(root): %v", err)
	}

	fset := token.NewFileSet()
	foundProdFiles := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		foundProdFiles++
		full := filepath.Join(root, name)
		fileAST, parseErr := parser.ParseFile(fset, full, nil, 0)
		if parseErr != nil {
			t.Fatalf("parsing %s: %v", name, parseErr)
		}
		if fileAST.Name.Name != "protoc" {
			t.Errorf("%s declares package %q, want \"protoc\"", name, fileAST.Name.Name)
		}
		for _, decl := range fileAST.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.IsExported() && !allowedRootExports[d.Name.Name] {
					t.Errorf("%s exports unapproved root function %q (violates REQ-workspace-root-facade)", name, d.Name.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if s.Assign.IsValid() {
							t.Errorf("%s declares type alias %q; grab-bag type-alias re-exports are forbidden by REQ-workspace-root-facade", name, s.Name.Name)
						}
						if s.Name.IsExported() && !allowedRootExports[s.Name.Name] {
							t.Errorf("%s exports unapproved root type %q (violates REQ-workspace-root-facade)", name, s.Name.Name)
						}
					case *ast.ValueSpec:
						for _, id := range s.Names {
							if id.IsExported() && !allowedRootExports[id.Name] {
								t.Errorf("%s exports unapproved root var/const %q (violates REQ-workspace-root-facade)", name, id.Name)
							}
						}
					}
				}
			}
		}
	}
	if foundProdFiles == 0 {
		t.Fatalf("found zero production Go files in module root")
	}

	// Verify 1:1 <unit>.go <-> <unit>_test.go pairing and zero grab-bag types.go / rapid_test.go across all public packages and internal/protogen.
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"protoc.go", true},
		{"token/lexer.go", true},
		{"internal/protogen/ast.go", true},
		{"internal/protogen/trivia_test.go", true},
		{"internal/arch/arch_test.go", false},
		{"internal/testoracle/pin.go", false},
		{"docs/architecture.md", false},
		{"internal/protogen/README.md", false},
	} {
		if got := isPairedRepoGoFile(tc.path); got != tc.want {
			t.Fatalf("isPairedRepoGoFile(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}

	prodByDir := make(map[string]map[string]bool)
	testByDir := make(map[string]map[string]bool)
	if err := walkAllRepoFiles(root, func(relSlash, _ string) error {
		if !isPairedRepoGoFile(relSlash) {
			return nil
		}
		dir := path.Dir(relSlash)
		base := path.Base(relSlash)
		if base == "types.go" || base == "rapid_test.go" {
			t.Errorf("%s violates AGENTS.md file-organization law (no grab-bag %s)", relSlash, base)
		}
		if base == "oracle_test.go" || base == "fuzz_test.go" || base == "doc.go" || base == "example_test.go" {
			return nil
		}
		if strings.HasSuffix(base, "_test.go") {
			if testByDir[dir] == nil {
				testByDir[dir] = make(map[string]bool)
			}
			testByDir[dir][strings.TrimSuffix(base, "_test.go")] = true
		} else {
			if prodByDir[dir] == nil {
				prodByDir[dir] = make(map[string]bool)
			}
			prodByDir[dir][strings.TrimSuffix(base, ".go")] = true
		}
		return nil
	}); err != nil {
		t.Fatalf("walking repo for 1:1 test pairing: %v", err)
	}
	for dir, units := range prodByDir {
		for unit := range units {
			if !testByDir[dir][unit] {
				t.Errorf("production file %s/%s.go is missing paired %s/%s_test.go", dir, unit, dir, unit)
			}
		}
	}
	for dir, units := range testByDir {
		for unit := range units {
			if !prodByDir[dir][unit] {
				t.Errorf("test file %s/%s_test.go has no paired %s/%s.go", dir, unit, dir, unit)
			}
		}
	}
}

func TestOracleStructuralContracts(t *testing.T) {
	t.Parallel()

	structural.FunctionSignature[func() testoracle.PinSpec](t, testoracle.DefaultPin)
	structural.FunctionSignature[func(string, testoracle.PinSpec, func(string) (string, bool)) (string, error)](t, testoracle.ResolveBinaryPath)
	structural.FunctionSignature[func(context.Context, string, testoracle.PinSpec) (testoracle.AdmittedOracle, error)](t, testoracle.AdmitBinary)
	structural.FunctionSignature[func(testing.TB) *testoracle.Oracle](t, testoracle.Require)
	structural.FunctionSignature[func(context.Context, string, testoracle.ProvisionOptions) (string, error)](t, testoracle.ProvisionSource)
	structural.FunctionSignature[func(context.Context, string, testoracle.ProvisionOptions) (testoracle.AdmittedOracle, error)](t, testoracle.ProvisionProtoc)
	structural.ExportedData[testoracle.AdmittedOracle](t,
		structural.FieldOf[string]("Binary"),
		structural.FieldOf[string]("IncludeDir"),
		structural.FieldOf[testoracle.PinSpec]("Pin"),
	)

	root, err := testoracle.RepoRoot()
	if err != nil {
		t.Fatalf("RepoRoot() error: %v", err)
	}
	pin := testoracle.DefaultPin()
	forbiddenPinLiterals := []string{
		pin.Version,
		pin.VersionLine,
		pin.Tag,
		pin.Commit,
		pin.Commit[:7],
		pin.AbseilTag,
		pin.AbseilCommit,
		pin.AbseilCommit[:7],
	}

	fset := token.NewFileSet()
	err = walkAllRepoFiles(root, func(relSlash string, fullPath string) error {
		raw, readErr := os.ReadFile(fullPath)
		if readErr != nil {
			return readErr
		}

		var fileAST *ast.File
		if strings.HasSuffix(relSlash, ".go") {
			var parseErr error
			fileAST, parseErr = parser.ParseFile(fset, fullPath, raw, parser.ParseComments)
			if parseErr != nil {
				t.Errorf("parsing %s: %v", relSlash, parseErr)
				return nil
			}
			isOracleTest := strings.HasSuffix(relSlash, "oracle_test.go")
			requiresOracleTag := requiresBuildTag(fileAST, "protocgo_oracle")
			if isOracleTest && !requiresOracleTag {
				t.Errorf("%s is named *oracle_test.go but does not positively require `//go:build protocgo_oracle`", relSlash)
			}
			if !isOracleTest && requiresOracleTag {
				t.Errorf("%s positively requires `protocgo_oracle` build tag; move differential oracle tests into oracle_test.go", relSlash)
			}

			inTestOracle := strings.HasPrefix(relSlash, "internal/testoracle/")
			ast.Inspect(fileAST, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CallExpr:
					if sel, ok := node.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "LookPath" {
						allowed := false
						if inTestOracle && len(node.Args) == 1 {
							if lit, ok := node.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								if unq, err := strconv.Unquote(lit.Value); err == nil && (unq == "git" || unq == "cmake") {
									allowed = true
								}
							}
						}
						if !allowed {
							pos := fset.Position(node.Pos())
							t.Errorf("%s:%d:%d calls LookPath outside permitted bootstrap (git/cmake in internal/testoracle); protoc must never be resolved via PATH",
								relSlash, pos.Line, pos.Column)
						}
					}
				case *ast.SelectorExpr:
					if isOracleTest && (node.Sel.Name == "Skip" || node.Sel.Name == "Skipf" || node.Sel.Name == "SkipNow") {
						pos := fset.Position(node.Pos())
						t.Errorf("%s:%d:%d references %s in oracle_test.go; oracle tests must fail with REFUSED rather than skipping",
							relSlash, pos.Line, pos.Column, node.Sel.Name)
					}
				}
				return true
			})
		}

		// Enforce single-place oracle pin and zero C++ filename leakage outside
		// internal/testoracle (and internal/arch's own rules).
		if strings.HasPrefix(relSlash, "internal/testoracle/") ||
			strings.HasPrefix(relSlash, "internal/arch/") ||
			relSlash == "go.mod" ||
			relSlash == "go.sum" ||
			strings.HasPrefix(relSlash, ".stipulator/") {
			return nil
		}

		checkDoc := strings.HasPrefix(relSlash, "docs/specs/") ||
			relSlash == "docs/architecture.md" ||
			relSlash == "AGENTS.md" ||
			relSlash == "CONTRIBUTING.md" ||
			relSlash == "SECURITY.md" ||
			relSlash == "Taskfile.yml" ||
			relSlash == "README.md"
		isGo := strings.HasSuffix(relSlash, ".go")
		if !checkDoc && !isGo {
			return nil
		}

		text := string(raw)
		for _, lit := range forbiddenPinLiterals {
			if lit != "" && strings.Contains(text, lit) {
				t.Errorf("%s contains literal oracle pin string %q; keep pin literals exclusively in internal/testoracle", relSlash, lit)
			}
		}

		if isGo && fileAST != nil {
			for _, cg := range fileAST.Comments {
				for _, c := range cg.List {
					for _, match := range goCPPFilenameRe.FindAllString(c.Text, -1) {
						pos := fset.Position(c.Pos())
						t.Errorf("%s:%d:%d comment references C++ filename %q; state rules in standalone domain terms", relSlash, pos.Line, pos.Column, match)
					}
				}
			}
			ast.Inspect(fileAST, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				for _, match := range goCPPFilenameRe.FindAllString(val, -1) {
					pos := fset.Position(lit.Pos())
					t.Errorf("%s:%d:%d string literal references C++ filename %q; state rules in standalone domain terms", relSlash, pos.Line, pos.Column, match)
				}
				return true
			})
			return nil
		}

		scanText := protoFenceRe.ReplaceAllString(text, "")
		if relSlash == "AGENTS.md" {
			scanText = strings.ReplaceAll(scanText, "`.cc`", "")
			scanText = strings.ReplaceAll(scanText, "`.h`", "")
		}
		for _, match := range docCPPFilenameRe.FindAllString(scanText, -1) {
			t.Errorf("%s references C++ source/header filename %q; state rules in standalone domain terms", relSlash, match)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking repository files: %v", err)
	}
}

func isPairedRepoGoFile(relSlash string) bool {
	if !strings.HasSuffix(relSlash, ".go") {
		return false
	}
	return !strings.HasPrefix(relSlash, "internal/") || strings.HasPrefix(relSlash, "internal/protogen/")
}

func requiresBuildTag(fileAST *ast.File, tag string) bool {
	for _, cg := range fileAST.Comments {
		if cg.Pos() > fileAST.Package {
			break
		}
		for _, c := range cg.List {
			if !constraint.IsGoBuild(c.Text) {
				continue
			}
			expr, err := constraint.Parse(c.Text)
			if err != nil {
				continue
			}
			withTag := expr.Eval(func(string) bool { return true })
			withoutTag := expr.Eval(func(tok string) bool { return tok != tag })
			if withTag && !withoutTag {
				return true
			}
		}
	}
	return false
}

func walkProductionGoFiles(root string, visit func(relSlash, fullPath string) error) error {
	return walkAllRepoFiles(root, func(relSlash, fullPath string) error {
		if !strings.HasSuffix(relSlash, ".go") || strings.HasSuffix(relSlash, "_test.go") {
			return nil
		}
		return visit(relSlash, fullPath)
	})
}

func walkAllRepoFiles(root string, visit func(relSlash, fullPath string) error) error {
	return filepath.WalkDir(root, func(fpath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if fpath == root {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == ".ref" || name == "benchmarks" || name == ".gomutant" {
				return filepath.SkipDir
			}
			return nil
		}
		if bytes.HasPrefix([]byte(name), []byte(".#")) {
			return nil
		}
		rel, err := filepath.Rel(root, fpath)
		if err != nil {
			return err
		}
		return visit(filepath.ToSlash(rel), fpath)
	})
}
