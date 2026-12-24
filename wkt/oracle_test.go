//go:build protocgo_oracle

package wkt_test

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/internal/testoracle"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestOracleCanonicalIncludeBundleByteAndDescriptorParity(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)
	incDir := oracle.IncludeDir()
	if incDir == "" {
		t.Fatalf("REFUSED: oracle installation has no IncludeDir")
	}

	// 1. Discover every .proto file in the oracle's include/ directory and verify
	// 100% path set and byte-for-byte source equality with wkt.Paths() / wkt.Resolver().
	var oraclePaths []string
	err := filepath.WalkDir(incDir, func(fpath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".proto") {
			return nil
		}
		rel, err := filepath.Rel(incDir, fpath)
		if err != nil {
			return err
		}
		oraclePaths = append(oraclePaths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("walking oracle IncludeDir: %v", err)
	}
	slices.Sort(oraclePaths)

	gotPaths := wkt.Paths()
	if !slices.Equal(gotPaths, oraclePaths) {
		t.Fatalf("wkt.Paths() mismatch against oracle IncludeDir:\ngot:  %v\nwant: %v", gotPaths, oraclePaths)
	}

	res := wkt.Resolver()
	for _, p := range oraclePaths {
		gotBytes, err := res.Open(p)
		if err != nil {
			t.Fatalf("wkt.Resolver().Open(%q) error: %v", p, err)
		}
		wantBytes, err := os.ReadFile(filepath.Join(incDir, filepath.FromSlash(p)))
		if err != nil {
			t.Fatalf("reading oracle include %q: %v", p, err)
		}
		if !bytes.Equal(gotBytes, wantBytes) {
			t.Fatalf("%s: embedded .proto bytes differ from oracle include", p)
		}
	}

	// 2. Compile all 20 WKT files with the oracle and verify every pre-materialized
	// descriptor in wkt.DescriptorSet() matches the oracle's FileDescriptorProto!
	oracleFDS, stderr, err := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
		Targets:           oraclePaths,
		StandardImports:   testoracle.StandardImportsBefore,
		IncludeImports:    true,
		IncludeSourceInfo: true,
		RetainOptions:     true,
	})
	if err != nil {
		t.Fatalf("oracle.CompileDescriptorSet(wkt) error: %v (%s)", err, stderr)
	}

	hydrate := func(in *descriptorpb.FileDescriptorProto) *descriptorpb.FileDescriptorProto {
		t.Helper()
		wire, mErr := proto.MarshalOptions{Deterministic: true}.Marshal(in)
		if mErr != nil {
			t.Fatal(mErr)
		}
		out := &descriptorpb.FileDescriptorProto{}
		if uErr := (proto.UnmarshalOptions{Resolver: wkt.Types()}).Unmarshal(wire, out); uErr != nil {
			t.Fatal(uErr)
		}
		return out
	}

	for _, oracleRaw := range oracleFDS.GetFile() {
		wantFDP := hydrate(oracleRaw)
		f, ok := wkt.Lookup(wantFDP.GetName())
		if !ok {
			t.Fatalf("wkt.Lookup(%q) missing", wantFDP.GetName())
		}
		gotFDP := f.ToSourceProto()
		if !proto.Equal(gotFDP, wantFDP) {
			t.Fatalf("%s: pre-materialized descriptor mismatch against oracle:\ngot:  %v\nwant: %v", wantFDP.GetName(), gotFDP, wantFDP)
		}
	}
}
