//go:build protocgo_oracle

package syntax_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/internal/testoracle"
	"github.com/greatliontech/protoc-go/syntax"
)

func TestOracleIncludeProtoCorpusLosslessAndCleanParse(t *testing.T) {
	oracle := testoracle.Require(t)
	incDir := oracle.IncludeDir()

	var count int
	err := filepath.WalkDir(incDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".proto") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(incDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		tr := syntax.Parse(raw, syntax.Options{File: rel})
		if tr.HasErrors() {
			t.Fatalf("%s: unexpected parse errors: %v", rel, tr.Diagnostics())
		}
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatalf("%s: lossless CST roundtrip mismatch", rel)
		}
		count++
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(%s): %v", incDir, err)
	}
	if count < 20 {
		t.Fatalf("expected >= 20 installed well-known .proto files, parsed %d", count)
	}

	// Also walk the entire pinned `.ref/protobuf` repository corpus (~468 .proto
	// files, verified fail-closed via RequireSource) and assert 100% lossless
	// CST byte roundtrip across every single file!
	refDir := testoracle.RequireSource(t)
	var refCount int
	err = filepath.WalkDir(refDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".proto") {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		rel, relErr := filepath.Rel(refDir, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		tr := syntax.Parse(raw, syntax.Options{File: rel})
		if !bytes.Equal(tr.Green().Bytes(), raw) {
			t.Fatalf(".ref/protobuf/%s: lossless CST roundtrip mismatch", rel)
		}
		refCount++
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(%s): %v", refDir, err)
	}
	if refCount < 400 {
		t.Fatalf("expected >= 400 .proto files in .ref/protobuf, parsed %d", refCount)
	}
}

func TestOracleDifferentialSyntaxAcceptanceAndRejection(t *testing.T) {
	oracle := testoracle.Require(t)

	cases := []struct {
		name      string
		files     map[string][]byte
		entry     string
		wantValid bool
	}{
		{
			name:  "edition_2026_visibility_disambiguation_valid",
			entry: "test.proto",
			files: map[string][]byte{
				"dep.proto": []byte(`edition = "2026";
export message DepMsg { int32 v = 1; }
`),
				"opt.proto": []byte(`edition = "2026";
import "google/protobuf/descriptor.proto";
extend google.protobuf.FileOptions { string tag = 50000; }
`),
				"test.proto": []byte(`edition = "2026";
import "dep.proto";
import option "opt.proto";
option features.enforce_naming_style = STYLE_LEGACY;
option (tag) = "ok";

local message local { int32 x = 1; }
export message export {
  .local a = 1;
  repeated local b = 2;
  map<int32, local> c = 3;
  int32 export = 4;
  oneof local {
    local d = 5;
  }
  reserved old_name, max, to;
}
`),
			},
			wantValid: true,
		},
		{
			name:  "edition_2026_unlabeled_local_field_rejected",
			entry: "bad.proto",
			files: map[string][]byte{
				"bad.proto": []byte(`edition = "2026";
option features.enforce_naming_style = STYLE_LEGACY;
local message local { int32 x = 1; }
export message M {
  local f = 1;
}
`),
			},
			wantValid: false,
		},
		{
			name:  "edition_2023_unlabeled_local_field_valid",
			entry: "ok2023.proto",
			files: map[string][]byte{
				"ok2023.proto": []byte(`edition = "2023";
message local { int32 x = 1; }
message M {
  local local = 1;
}
`),
			},
			wantValid: true,
		},
		{
			name:  "edition_2024_import_after_option_import_rejected",
			entry: "bad_imp.proto",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2024";`),
				"b.proto": []byte(`edition = "2024";`),
				"bad_imp.proto": []byte(`edition = "2024";
import option "a.proto";
import "b.proto";
`),
			},
			wantValid: false,
		},
		{
			name:  "map_dotted_without_leading_dot_rejected",
			entry: "bad_map.proto",
			files: map[string][]byte{
				"bad_map.proto": []byte(`edition = "2023";
message map { message Sub { int32 x = 1; } }
message M {
  map.Sub s = 1;
}
`),
			},
			wantValid: false,
		},
		{
			name:  "map_dotted_with_leading_dot_valid",
			entry: "ok_map.proto",
			files: map[string][]byte{
				"ok_map.proto": []byte(`edition = "2023";
message map { message Sub { int32 x = 1; } }
message M {
  .map.Sub s = 1;
  map m = 2;
  map<int32, map.Sub> mp = 3;
}
`),
			},
			wantValid: true,
		},
		{
			name:  "31_message_declarations_valid",
			entry: "nest31.proto",
			files: map[string][]byte{
				"nest31.proto": []byte("syntax = \"proto3\";\n" + strings.Repeat("message M { ", 31) + strings.Repeat("} ", 31)),
			},
			wantValid: true,
		},
		{
			name:  "32_message_declarations_rejected",
			entry: "nest32.proto",
			files: map[string][]byte{
				"nest32.proto": []byte("syntax = \"proto3\";\n" + strings.Repeat("message M { ", 32) + strings.Repeat("} ", 32)),
			},
			wantValid: false,
		},
		{
			name:  "multiline_labeled_contextual_keyword_qualified_types_valid",
			entry: "labeled_ctx.proto",
			files: map[string][]byte{
				"labeled_ctx.proto": []byte(`syntax = "proto2";
message local { message Sub { optional int32 id = 1; } }
message option { message Sub { optional int32 id = 1; } }
message message { message Sub { optional int32 id = 1; } }
message Holder {
  repeated
    local.Sub items = 1;
  optional
    option.Sub f = 2;
  repeated
    message.Sub f2 = 3;
}
`),
			},
			wantValid: true,
		},
		{
			name:  "multiline_dotted_scalar_and_option_named_message_types_valid",
			entry: "dotted_scalar.proto",
			files: map[string][]byte{
				"root_string.proto": []byte(`syntax = "proto3";
message string { int32 v = 1; }
`),
				"dotted_scalar.proto": []byte(`syntax = "proto3";
package acme;
import "root_string.proto";
message string { int32 v = 1; }
message option { int32 v = 1; }
message Holder {
  .acme.
    string a = 1;
  acme.
    option b = 2;
  .
    string c = 3;
}
`),
			},
			wantValid: true,
		},
		{
			name:  "multiline_dotted_optional_package_segment_type_valid",
			entry: "dotted_opt_seg.proto",
			files: map[string][]byte{
				"dotted_opt_seg.proto": []byte(`edition = "2023";
package acme.optional;
message Item {
  int32 id = 1;
}
message Holder {
  .acme.
    optional
    .Item x = 1;
}
`),
			},
			wantValid: true,
		},
		{
			name:  "multiline_leading_dot_package_option_extend_map_field_and_rpc_valid",
			entry: "leading_dot.proto",
			files: map[string][]byte{
				"leading_dot.proto": []byte(`syntax = "proto2";
package a
  .b;
import "google/protobuf/descriptor.proto";

message SubOpt {
  optional string c = 1;
}
extend google.protobuf.MessageOptions {
  optional SubOpt opt_holder = 50001;
}
message Payload {
  extensions 100 to 110;
  option (a
    .b.opt_holder)
    .c = "ok";
  map<string, .a
    .b.Payload> mp = 1;
  repeated .a
    .b.Payload items = 2;
}
extend .a
  .b.Payload {
  optional int32 ext_id = 100;
}
service Svc {
  rpc Call(.a
    .b.Payload) returns (.a
    .b.Payload);
}
`),
			},
			wantValid: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, stderr, oracleErr := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
				Files:   tc.files,
				Targets: []string{tc.entry},
			})
			if tc.wantValid {
				if oracleErr != nil {
					t.Fatalf("oracle unexpectedly failed: %v (stderr=%q)", oracleErr, stderr)
				}
			} else {
				var oracleCompErr *testoracle.CompileError
				if !errors.As(oracleErr, &oracleCompErr) {
					t.Fatalf("oracle err = %v (stderr=%q), want *testoracle.CompileError", oracleErr, stderr)
				}
			}

			tr := syntax.Parse(tc.files[tc.entry], syntax.Options{File: tc.entry})
			ourValid := !tr.HasErrors()
			if ourValid != tc.wantValid {
				t.Fatalf("syntax.Parse validity = %v (diags=%v), want %v (oracle err=%v stderr=%q)",
					ourValid, tr.Diagnostics(), tc.wantValid, oracleErr, stderr)
			}
		})
	}
}
