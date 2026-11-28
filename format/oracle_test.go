//go:build protocgo_oracle

package format_test

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/format"
	"github.com/greatliontech/protoc-go/internal/testoracle"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func normalizeDescriptorForFormatEquivalence(fd *descriptorpb.FileDescriptorProto) *descriptorpb.FileDescriptorProto {
	clone := proto.Clone(fd).(*descriptorpb.FileDescriptorProto)
	clone.SourceCodeInfo = nil

	pubSet := make(map[string]bool, len(clone.PublicDependency))
	for _, idx := range clone.PublicDependency {
		if int(idx) >= 0 && int(idx) < len(clone.Dependency) {
			pubSet[clone.Dependency[idx]] = true
		}
	}
	weakSet := make(map[string]bool, len(clone.WeakDependency))
	for _, idx := range clone.WeakDependency {
		if int(idx) >= 0 && int(idx) < len(clone.Dependency) {
			weakSet[clone.Dependency[idx]] = true
		}
	}

	deps := slices.Clone(clone.Dependency)
	sort.Strings(deps)
	deps = slices.Compact(deps)
	clone.Dependency = deps
	clone.PublicDependency = nil
	clone.WeakDependency = nil
	for i, dep := range deps {
		if pubSet[dep] {
			clone.PublicDependency = append(clone.PublicDependency, int32(i))
		}
		if weakSet[dep] {
			clone.WeakDependency = append(clone.WeakDependency, int32(i))
		}
	}

	optDeps := slices.Clone(clone.OptionDependency)
	sort.Strings(optDeps)
	optDeps = slices.Compact(optDeps)
	clone.OptionDependency = optDeps
	return clone
}

func compileTargetDescriptor(
	ctx context.Context,
	oracle *testoracle.Oracle,
	files map[string][]byte,
	target string,
	stdMode testoracle.StandardImportsMode,
) (*descriptorpb.FileDescriptorProto, error) {
	req := testoracle.DefaultCompileRequest()
	req.Files = files
	req.Targets = []string{target}
	req.StandardImports = stdMode
	req.IncludeSourceInfo = false
	fds, _, err := oracle.CompileDescriptorSet(ctx, req)
	if err != nil {
		return nil, err
	}
	for _, fd := range fds.GetFile() {
		if fd.GetName() == target {
			return normalizeDescriptorForFormatEquivalence(fd), nil
		}
	}
	return nil, os.ErrNotExist
}

func TestOracleSemanticDescriptorEquivalenceAcrossEditions(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)

	supportFiles := map[string][]byte{
		"defs/options.proto": []byte(`syntax = "proto2";
package defs;
import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";

message Config {
  repeated string tags = 1;
  optional int32 retries = 2;
  optional Sub sub = 3;
  optional google.protobuf.Any detail = 4;
  extensions 100 to 199;
}

message Sub {
  optional int32 x = 1;
  optional string label = 2;
}

extend Config {
  optional int32 ext_flag = 100;
}

extend google.protobuf.FileOptions {
  optional Config file_cfg = 50001;
  repeated string file_tag = 50003;
}

extend google.protobuf.FieldOptions {
  optional Sub field_sub = 50002;
}
`),
		"defs/pub.proto": []byte(`edition = "2024";
package defs;
export message SharedPub {
  string id = 1;
}
`),
		"defs/base.proto": []byte(`edition = "2024";
package defs;
export message SharedBase {
  int32 count = 1;
}
`),
	}

	targets := map[string][]byte{
		"app/proto2_target.proto": []byte("\xEF\xBB\xBF" + `// Copyright 2026
// Preamble comment

import "google/protobuf/any.proto";
import "defs/options.proto";
// Preserved order of repeated custom options!
option (defs.file_tag) = "z_first";
option (defs.file_tag) = "a_second";
option (defs.file_cfg) = - /* minus */ {
  tags: [ "second", "third" ] ;
  retries: 3 ,
  sub < x: 7, label: "ab"   "cd" > ;
  [defs.ext_flag]: -9
};
package app.p2;

message Holder {
  optional group Inner = 1 {
    required string key = 1 [default = "k"];
  }; // group-semi
  optional int32 val = 2 [(defs.field_sub) = { x: 10, label: "ok" }];
  optional google.protobuf.Any payload = 3;
}
`),
		"app/proto3_target.proto": []byte(`syntax = "proto3";
import "defs/options.proto";
import "defs/base.proto";
package app.p3;

message Envelope // mid-line comment
{
  map < string , defs.SharedBase > entries = 1;
  oneof pick {
    string label = 2;
    int32 code = 3 [(defs.field_sub) = // keep */ tail
    {
      x: 1
      label: "two"
    }];
  }; // semi-after-oneof
}

service Api {
  rpc Call ( Envelope ) returns ( Envelope ) ;
  rpc Stream ( stream Envelope ) returns ( stream Envelope ) { ; }
}
`),
		"app/edition2023_target.proto": []byte(`// Edition 2023 schema with delimited message encoding, closed enum, and bare reserved
edition = "2023";
import "defs/options.proto";
package app.e23;

option features.enum_type = CLOSED;

message Framed {
  int32 id = 1 [default = 7];
  Framed child = 2 [
    features.message_encoding = DELIMITED,
    (defs.field_sub) = { x: 3, label: "del" }
  ];
  reserved legacy_name, another_legacy;
}

enum Status {
  STATUS_ZERO = 0;
  STATUS_ONE = 1;
}
`),
		"app/edition2024_target.proto": []byte(`// Edition 2024 schema with option import, export/local visibility, and go_features
edition = "2024";
import "defs/base.proto";
import option "defs/options.proto";
import option "google/protobuf/go_features.proto";
package app.e24;

option features.(pb.go).api_level = API_OPAQUE;
option (defs.file_tag) = "first_2024";
option (defs.file_tag) = "second_2024";

export message Widget2024 {
  defs.SharedBase base = 1;
  local message Hidden2024 {
    string detail = 1;
  }
  Hidden2024 hidden = 2;
  reserved old_slot;
}
`),
		"app/edition2026_target.proto": []byte(`// Edition 2026 schema with visibility, import option, Any, and bare reserved
edition = "2026";
package app.e26;
import "defs/base.proto";
import public "defs/pub.proto";
import "google/protobuf/any.proto";
import option "defs/options.proto";

option (defs.file_cfg) = {
  detail: {
    [type.googleapis.com/defs.SharedBase] <
      count: 42
    >
  }
};

export message ApiRecord {
  defs.SharedBase base = 1 [
    features.field_presence = EXPLICIT
  ];
  local enum InternalKind {
    INTERNAL_KIND_UNSPECIFIED = 0;
    INTERNAL_KIND_ACTIVE = 1;
  }
  .app.e26.LocalHelper helper = 2;
  reserved old_helper, retired_field;
}

local message LocalHelper {
  string note = 1;
}
`),
	}

	for target, raw := range targets {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			formatted, err := format.FormatWithOptions(raw, format.Options{File: target})
			if err != nil {
				t.Fatalf("Format(%s) error: %v", target, err)
			}
			again, err := format.FormatWithOptions(formatted, format.Options{File: target})
			if err != nil || !bytes.Equal(again, formatted) {
				t.Fatalf("Format(%s) not idempotent: %v", target, err)
			}
			if a, b := extractComments(raw), extractComments(formatted); !slices.Equal(a, b) {
				t.Fatalf("Format(%s) comments differ:\n  in:  %q\n  out: %q", target, a, b)
			}

			beforeFiles := make(map[string][]byte, len(supportFiles)+1)
			afterFiles := make(map[string][]byte, len(supportFiles)+1)
			for k, v := range supportFiles {
				beforeFiles[k] = v
				afterFiles[k] = v
			}
			beforeFiles[target] = raw
			afterFiles[target] = formatted

			beforeFD, err := compileTargetDescriptor(t.Context(), oracle, beforeFiles, target, testoracle.StandardImportsBefore)
			if err != nil {
				t.Fatalf("oracle compile raw %s failed: %v", target, err)
			}
			afterFD, err := compileTargetDescriptor(t.Context(), oracle, afterFiles, target, testoracle.StandardImportsBefore)
			if err != nil {
				t.Fatalf("oracle compile formatted %s failed: %v\nformatted:\n%s", target, err, formatted)
			}
			if !proto.Equal(beforeFD, afterFD) {
				t.Fatalf("%s compiled FileDescriptorProto changed after Format!\nbefore: %v\nafter:  %v", target, beforeFD, afterFD)
			}
		})
	}
}

func TestOracleStandardIncludeCorpusRoundtrip(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)
	incDir := oracle.IncludeDir()
	if incDir == "" {
		t.Fatalf("REFUSED: admitted oracle missing IncludeDir")
	}

	var relPaths []string
	err := filepath.WalkDir(incDir, func(fpath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(fpath, ".proto") {
			return walkErr
		}
		rel, err := filepath.Rel(incDir, fpath)
		if err != nil {
			return err
		}
		relPaths = append(relPaths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("walking oracle include dir: %v", err)
	}
	if len(relPaths) != 20 {
		t.Fatalf("expected exact 20 standard WKT .proto files, got %d (%v)", len(relPaths), relPaths)
	}
	sort.Strings(relPaths)

	for _, rel := range relPaths {
		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			fullPath := filepath.Join(incDir, filepath.FromSlash(rel))
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				t.Fatalf("reading %s: %v", fullPath, err)
			}
			formatted, err := format.FormatWithOptions(raw, format.Options{File: rel})
			if err != nil {
				t.Fatalf("Format(%s) failed: %v", rel, err)
			}
			again, err := format.FormatWithOptions(formatted, format.Options{File: rel})
			if err != nil || !bytes.Equal(again, formatted) {
				t.Fatalf("Format(%s) not idempotent: %v\n%s", rel, err, firstDiff(again, formatted))
			}
			if a, b := extractComments(raw), extractComments(formatted); !slices.Equal(a, b) {
				t.Fatalf("Format(%s) comments not conserved:\n  in:  %q\n  out: %q", rel, a, b)
			}

			beforeFD, err := compileTargetDescriptor(
				t.Context(),
				oracle,
				map[string][]byte{rel: raw},
				rel,
				testoracle.StandardImportsAfter,
			)
			if err != nil {
				t.Fatalf("oracle compile raw %s failed: %v", rel, err)
			}
			afterFD, err := compileTargetDescriptor(
				t.Context(),
				oracle,
				map[string][]byte{rel: formatted},
				rel,
				testoracle.StandardImportsAfter,
			)
			if err != nil {
				t.Fatalf("oracle compile formatted %s failed: %v", rel, err)
			}
			if !proto.Equal(beforeFD, afterFD) {
				t.Fatalf("Format(%s) altered compiled FileDescriptorProto!", rel)
			}
		})
	}
}

func FuzzFormatIdempotenceAndCommentConservation(f *testing.F) {
	f.Add([]byte("// Header\nedition = \"2026\";\npackage acme;\nexport message Item {\n  string id = 1; // inline\n}\n"))
	f.Add([]byte("syntax = \"proto2\";\nmessage Legacy { optional group G = 1 { optional int32 a = 2 [default = 7]; } }\n"))
	f.Add([]byte("edition = \"2024\";\nimport \"a.proto\";\nimport option \"b.proto\";\nmessage M { option (x) = < a: 1 >; reserved foo, bar; }\n"))
	f.Add([]byte("syntax = \"proto3\";\nmessage M ///*\n{}\n"))

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 8192 {
			return
		}
		formatted, err := format.FormatWithOptions(raw, format.Options{File: "fuzz.proto"})
		if err != nil {
			return
		}
		again, err := format.FormatWithOptions(formatted, format.Options{File: "fuzz.proto"})
		if err != nil || !bytes.Equal(again, formatted) {
			t.Fatalf("Format non-idempotent: err=%v\n%s", err, firstDiff(again, formatted))
		}
		if a, b := extractComments(raw), extractComments(formatted); !slices.Equal(a, b) {
			t.Fatalf("Format failed comment conservation:\nin:  %q\nout: %q", a, b)
		}
	})
}
