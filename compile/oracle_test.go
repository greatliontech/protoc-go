//go:build protocgo_oracle

package compile_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/internal/testoracle"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func hydrateFDS(
	t *testing.T,
	fds *descriptorpb.FileDescriptorSet,
	resolver protoregistry.ExtensionTypeResolver,
) *descriptorpb.FileDescriptorSet {
	t.Helper()
	out := &descriptorpb.FileDescriptorSet{
		File: make([]*descriptorpb.FileDescriptorProto, len(fds.GetFile())),
	}
	for i, fdp := range fds.GetFile() {
		wire, err := proto.MarshalOptions{Deterministic: true}.Marshal(fdp)
		if err != nil {
			t.Fatalf("Marshal(%s): %v", fdp.GetName(), err)
		}
		hydrated := &descriptorpb.FileDescriptorProto{}
		if err := (proto.UnmarshalOptions{Resolver: resolver}).Unmarshal(wire, hydrated); err != nil {
			t.Fatalf("Unmarshal(%s): %v", fdp.GetName(), err)
		}
		out.File[i] = hydrated
	}
	return out
}

func assertDescriptorSetsEqual(
	t *testing.T,
	label string,
	gotRaw *descriptorpb.FileDescriptorSet,
	wantRaw *descriptorpb.FileDescriptorSet,
	resolver protoregistry.ExtensionTypeResolver,
) {
	t.Helper()
	got := hydrateFDS(t, gotRaw, resolver)
	want := hydrateFDS(t, wantRaw, resolver)
	if len(got.GetFile()) != len(want.GetFile()) {
		var gotNames, wantNames []string
		for _, f := range got.GetFile() {
			gotNames = append(gotNames, f.GetName())
		}
		for _, f := range want.GetFile() {
			wantNames = append(wantNames, f.GetName())
		}
		t.Fatalf("%s: file count/order mismatch:\ngot:  %v\nwant: %v", label, gotNames, wantNames)
	}
	for i := range got.GetFile() {
		gf := got.GetFile()[i]
		wf := want.GetFile()[i]
		if gf.GetName() != wf.GetName() {
			t.Fatalf("%s: file[%d] name = %q, want %q", label, i, gf.GetName(), wf.GetName())
		}
		// Compare non-SourceCodeInfo fields first for pinpoint diagnostics.
		gfNoSCI := proto.Clone(gf).(*descriptorpb.FileDescriptorProto)
		wfNoSCI := proto.Clone(wf).(*descriptorpb.FileDescriptorProto)
		gfNoSCI.SourceCodeInfo = nil
		wfNoSCI.SourceCodeInfo = nil
		if !proto.Equal(gfNoSCI, wfNoSCI) {
			t.Fatalf("%s (%s): FileDescriptorProto (excluding SourceCodeInfo) mismatch:\ngot:  %v\nwant: %v", label, gf.GetName(), gfNoSCI, wfNoSCI)
		}
		if !proto.Equal(gf.GetSourceCodeInfo(), wf.GetSourceCodeInfo()) {
			gLocs := gf.GetSourceCodeInfo().GetLocation()
			wLocs := wf.GetSourceCodeInfo().GetLocation()
			limit := min(len(gLocs), len(wLocs))
			for j := range limit {
				if !proto.Equal(gLocs[j], wLocs[j]) {
					t.Fatalf(
						"%s (%s): SourceCodeInfo.Location[%d] mismatch (got %d locs, want %d locs):\ngot:  %v\nwant: %v",
						label, gf.GetName(), j, len(gLocs), len(wLocs), gLocs[j], wLocs[j],
					)
				}
			}
			t.Fatalf(
				"%s (%s): SourceCodeInfo location count mismatch: got %d, want %d",
				label, gf.GetName(), len(gLocs), len(wLocs),
			)
		}
	}
}

func TestOracleAll20WKTFullSourceAndRuntimeParity(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)
	targets := wkt.Paths()

	for _, retain := range []bool{true, false} {
		label := fmt.Sprintf("wkt-20(retain=%v)", retain)
		res, err := compile.Compile(targets, compile.Options{
			Resolver:               wkt.Resolver(),
			IncludeStandardImports: false,
			IncludeImports:         true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    retain,
		})
		if err != nil {
			t.Fatalf("%s: compile.Compile error: %v", label, err)
		}
		oracleFDS, stderr, err := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
			Targets:           targets,
			StandardImports:   testoracle.StandardImportsBefore,
			IncludeImports:    true,
			IncludeSourceInfo: true,
			RetainOptions:     retain,
		})
		if err != nil {
			t.Fatalf("%s: oracle compile error: %v (%s)", label, err, stderr)
		}
		assertDescriptorSetsEqual(t, label, res.DescriptorSet(), oracleFDS, res.Set().Types())
	}
}

func TestOracleMultiEditionOptionsAggregatesAnyMessageSetVisibilityAndRetention(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)

	files := map[string][]byte{
		"acme/feat.proto": []byte(`edition = "2024";
package acme.feat;

import "google/protobuf/descriptor.proto";

export message CustomFeatures {
  bool strict_audit = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    targets = TARGET_TYPE_MESSAGE,
    targets = TARGET_TYPE_FIELD,
    feature_support = {
      edition_introduced: EDITION_2024
    },
    edition_defaults = { edition: EDITION_LEGACY, value: "false" },
    edition_defaults = { edition: EDITION_2024, value: "true" }
  ];
  bool source_hint = 2 [
    retention = RETENTION_SOURCE,
    targets = TARGET_TYPE_FILE,
    targets = TARGET_TYPE_MESSAGE,
    feature_support = {
      edition_introduced: EDITION_2024
    },
    edition_defaults = { edition: EDITION_LEGACY, value: "false" }
  ];
}

extend google.protobuf.FeatureSet {
  CustomFeatures acme_feat = 9995;
}
`),
		"acme/opts.proto": []byte(`edition = "2024";
package acme.opts;

import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";

export enum Tier {
  TIER_UNSPECIFIED = 0;
  TIER_GOLD = 1;
  TIER_SILVER = 2;
}

export message WireSet {
  option message_set_wire_format = true;
  extensions 4 to max;
}

export message WireItem {
  string tag = 1;
  int32 weight = 2;
  extend WireSet {
    WireItem wire_ext = 1000000;
  }
}

export message ComplexOpt {
  reserved old_removed_field;
  string title = 1;
  repeated int32 codes = 2;
  map<string, int32> scores = 3;
  Tier tier = 4;
  float ratio = 5;
  google.protobuf.Any detail = 6;
  google.protobuf.Any prod_detail = 7;
  WireSet wire_set = 8;
  string secret_doc = 9 [retention = RETENTION_SOURCE];
  extensions 100 to 200;
}

extend ComplexOpt {
  string nested_note = 100;
}

extend google.protobuf.MessageOptions {
  ComplexOpt complex = 50001;
  repeated string tags = 50002;
  string only_source = 50003 [retention = RETENTION_SOURCE];
}
`),
		"acme/legacy_p2.proto": []byte(`// Detached preamble for proto2
// second line

// Leading syntax comment
syntax = "proto2"; // trailing syntax comment

package acme.p2;

import "google/protobuf/descriptor.proto";

// Leading Holder comment
message Holder { // trailing Holder brace comment
  optional string label = 1 [default = "hello\nworld"];
  optional bytes raw = 2 [default = "\x00\x01\xffabc\n"];
  optional double rate = 3 [default = -0.0];
  optional float inf_val = 4 [default = -inf];
  optional int32 hex_def = 5 [default = -0x2a, json_name = "hexDefCustom"];

  // Group comment attaches to synthetic message, not field!
  optional group Details = 6 {
    required int32 count = 1 [default = 7];
  }

  extensions 100 [
    declaration = {
      number: 100
      full_name: ".acme.p2.declared_ext"
      type: "string"
    }
  ];
  extensions 200 to 250 [
    declaration = {
      number: 200
      reserved: true
    }
  ];
  extensions 300, 310 to 320 [verification = UNVERIFIED];

  reserved 50, 60 to 70;
  reserved "legacy_a", "legacy_b";
}

extend Holder {
  optional string declared_ext = 100;
}

enum ClosedCode {
  FIRST_NONZERO = 5;
  SECOND_VAL = -3;
  reserved -5;
  reserved -20 to -10;
  reserved "OLD_ENUM";
}
`),
		"acme/payload.proto": []byte(`syntax = "proto3";
package acme.payload;

message EventPayload {
  string event_name = 1;
  optional int32 _underscore = 2;
  optional int32 plain = 3;
  string X_underscore = 4;
}
`),
		"acme/app2026.proto": []byte(`edition = "2026";
package acme.app;

import "acme/legacy_p2.proto";
import "acme/opts.proto";
import "acme/payload.proto";
import "google/protobuf/json_enumvalue_options.proto";
import option "acme/feat.proto";

option features.(acme.feat.acme_feat).strict_audit = false;
option features.(acme.feat.acme_feat).source_hint = true;

local message StatusSpace {
  export enum Status {
    STATUS_UNSPECIFIED = 0;
    STATUS_ACTIVE = 1 [(pb.enumvalue.json).string = "active"];
  }
  reserved 1 to max;
}

export message OnlySourceMsg {
  option (acme.opts.only_source) = "ephemeral";
  string id = 1;
}

export message ServiceEnvelope {
  option (acme.opts.tags) = "alpha";
  option (acme.opts.tags) = "beta";
  option (acme.opts.complex) = {
    # textproto hash comment inside .proto aggregate!
    /* proto block comment inside aggregate */
    old_removed_field: "silently skipped reserved name!"
    title: "envelope" " " "v1"
    codes: [10, 20, 30]
    scores: { key: "z" value: 1 }
    scores: { key: "a" value: 2 }
    scores: { key: "z" value: 99 }
    tier: TIER_GOLD
    ratio: 1.5
    secret_doc: "strip-me"
    [acme.opts.nested_note]: "ext-inside-aggregate"
    detail: {
      [type.googleapis.com/acme.payload.EventPayload] {
        event_name: "clicked"
        plain: 42
      }
    }
    prod_detail <
      [type.googleprod.com/acme.payload.EventPayload]: <
        event_name: "prod_clicked"
      >
    >
    wire_set {
      [acme.opts.WireItem] {
        tag: "mset-item"
        weight: 7
      }
    }
  };

  StatusSpace.Status status = 1;
  acme.p2.Holder legacy = 2 [features.message_encoding = DELIMITED];
  map<string, acme.payload.EventPayload> events = 3 [features.utf8_validation = VERIFY];
}

service AppService {
  rpc Dispatch(stream ServiceEnvelope) returns (OnlySourceMsg) {
    option deprecated = true;
  }
}
`),
	}

	targets := []string{"acme/app2026.proto"}

	for _, includeImports := range []bool{true, false} {
		for _, retain := range []bool{true, false} {
			label := fmt.Sprintf("app2026(imports=%v,retain=%v)", includeImports, retain)
			res, err := compile.Compile(targets, compile.Options{
				Resolver:               source.MustNewMap(files),
				IncludeStandardImports: true,
				IncludeImports:         includeImports,
				IncludeSourceInfo:      true,
				RetainSourceOptions:    retain,
			})
			if err != nil {
				t.Fatalf("%s: compile.Compile error: %v", label, err)
			}

			oracleFDS, stderr, err := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
				Files:             files,
				Targets:           targets,
				StandardImports:   testoracle.StandardImportsBefore,
				IncludeImports:    includeImports,
				IncludeSourceInfo: true,
				RetainOptions:     retain,
			})
			if err != nil {
				t.Fatalf("%s: oracle compile error: %v (%s)", label, err, stderr)
			}

			assertDescriptorSetsEqual(t, label, res.DescriptorSet(), oracleFDS, res.Set().Types())
		}
	}

	// Verify exact raw UnknownFields wire parity (WITHOUT dynamicpb re-marshaling)
	// on proto3 explicit-zero subfield options (`option (raw.q).a = 0;`)!
	rawWireFiles := map[string][]byte{
		"raw_wire.proto": []byte(`syntax = "proto3";
package raw;
import "google/protobuf/descriptor.proto";

message Sub {
  int32 a = 1;
  string b = 2;
}

extend google.protobuf.MessageOptions {
  Sub q = 50000;
}

message Carrier {
  option (raw.q).a = 0;
  option (raw.q).b = "hi";
}
`),
	}
	gotWireRes, err := compile.Compile([]string{"raw_wire.proto"}, compile.Options{
		Resolver:               source.MustNewMap(rawWireFiles),
		IncludeStandardImports: true,
		IncludeImports:         false,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("compile.Compile(raw_wire.proto): %v", err)
	}
	wantWireFDS, stderr, err := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
		Files:           rawWireFiles,
		Targets:         []string{"raw_wire.proto"},
		StandardImports: testoracle.StandardImportsBefore,
		IncludeImports:  false,
		RetainOptions:   true,
	})
	if err != nil {
		t.Fatalf("oracle(raw_wire.proto): %v (%s)", err, stderr)
	}
	gotUnknown := gotWireRes.DescriptorSet().GetFile()[0].GetMessageType()[1].GetOptions().ProtoReflect().GetUnknown()
	wantUnknown := wantWireFDS.GetFile()[0].GetMessageType()[1].GetOptions().ProtoReflect().GetUnknown()
	if !bytes.Equal(gotUnknown, wantUnknown) {
		t.Fatalf("raw MessageOptions UnknownFields wire mismatch:\ngot:  %x\nwant: %x", gotUnknown, wantUnknown)
	}

	// Verify non-entry imported OptionTargetType (`targets`) parity with the reference compiler!
	nonEntryTargetFiles := map[string][]byte{
		"dep.proto": []byte(`edition = "2024";
package dep;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  string field_only_opt = 50000 [targets = TARGET_TYPE_FIELD];
}
export message DepMsg {
  option (dep.field_only_opt) = "non-entry-import";
}
`),
		"main.proto": []byte(`edition = "2024";
package app;
import "dep.proto";
export message MainMsg {
  dep.DepMsg d = 1;
}
`),
	}
	gotDepRes, err := compile.Compile([]string{"main.proto"}, compile.Options{
		Resolver:               source.MustNewMap(nonEntryTargetFiles),
		IncludeStandardImports: true,
		IncludeImports:         true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("compile.Compile(non-entry targets): %v", err)
	}
	wantDepFDS, stderr, err := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
		Files:           nonEntryTargetFiles,
		Targets:         []string{"main.proto"},
		StandardImports: testoracle.StandardImportsBefore,
		IncludeImports:  true,
		RetainOptions:   true,
	})
	if err != nil {
		t.Fatalf("oracle(non-entry targets): %v (%s)", err, stderr)
	}
	assertDescriptorSetsEqual(t, "non_entry_targets", gotDepRes.DescriptorSet(), wantDepFDS, gotDepRes.Set().Types())
}

func TestOracleDiagnosticRejectionParity(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)

	cases := []struct {
		name    string
		files   map[string][]byte
		targets []string
	}{
		{
			name: "any_payload_from_option_dependency_rejected",
			files: map[string][]byte{
				"opt_payload.proto": []byte(`edition = "2024";
package p;
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";
export message HiddenPayload { string x = 1; }
extend google.protobuf.MessageOptions {
  google.protobuf.Any any_opt = 50000;
}
`),
				"main.proto": []byte(`edition = "2024";
package p;
import option "opt_payload.proto";
message M {
  option (p.any_opt) = {
    [type.googleapis.com/p.HiddenPayload] { x: "nope" }
  };
}
`),
			},
			targets: []string{"main.proto"},
		},
		{
			name: "messageset_typename_from_option_dependency_rejected",
			files: map[string][]byte{
				"mset.proto": []byte(`edition = "2024";
package p;
import "google/protobuf/descriptor.proto";
export message Bus {
  option message_set_wire_format = true;
  extensions 4 to max;
}
extend google.protobuf.MessageOptions {
  Bus bus_opt = 50000;
}
`),
				"item_opt.proto": []byte(`edition = "2024";
package p;
import "mset.proto";
export message Item {
  string s = 1;
  extend Bus { Item ext = 100; }
}
`),
				"main.proto": []byte(`edition = "2024";
package p;
import "mset.proto";
import option "item_opt.proto";
message M {
  option (p.bus_opt) = {
    [p.Item] { s: "nope" }
  };
}
`),
			},
			targets: []string{"main.proto"},
		},
		{
			name: "option_dependency_enum_value_debug_redact_rejected",
			files: map[string][]byte{
				"redact_opt.proto": []byte(`edition = "2024";
package p;
import "google/protobuf/descriptor.proto";
export enum Kind {
  K_NONE = 0;
  K_SECRET = 1 [debug_redact = true];
}
extend google.protobuf.FieldOptions {
  Kind kind_opt = 50000;
}
`),
				"main.proto": []byte(`edition = "2024";
package p;
import option "redact_opt.proto";
export message M {
  string s = 1 [(p.kind_opt) = K_SECRET];
}
`),
			},
			targets: []string{"main.proto"},
		},
		{
			name: "same_file_custom_feature_rejected",
			files: map[string][]byte{
				"same.proto": []byte(`edition = "2024";
package p;
import "google/protobuf/descriptor.proto";
message Feat {
  bool f = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    feature_support = { edition_introduced: EDITION_2024 },
    edition_defaults = { edition: EDITION_LEGACY, value: "false" }
  ];
}
extend google.protobuf.FeatureSet {
  Feat feat = 9995;
}
option features.(p.feat).f = true;
`),
			},
			targets: []string{"same.proto"},
		},
		{
			name: "dotted_then_aggregate_option_duplicate_rejected",
			files: map[string][]byte{
				"dup.proto": []byte(`syntax = "proto3";
package p;
import "google/protobuf/descriptor.proto";
message Sub { int32 a = 1; int32 b = 2; }
extend google.protobuf.MessageOptions { Sub sub = 50000; }
message M {
  option (sub).a = 1;
  option (sub) = { b: 2 };
}
`),
			},
			targets: []string{"dup.proto"},
		},
		{
			name: "missing_required_field_in_aggregate_rejected",
			files: map[string][]byte{
				"req.proto": []byte(`edition = "2024";
package p;
import "google/protobuf/descriptor.proto";
message ReqOpt {
  int32 must_set = 1 [features.field_presence = LEGACY_REQUIRED];
}
extend google.protobuf.MessageOptions { ReqOpt opt = 50000; }
message M {
  option (opt) = {};
}
`),
			},
			targets: []string{"req.proto"},
		},
		{
			name: "strict_nested_export_message_rejected_in_2026",
			files: map[string][]byte{
				"vis.proto": []byte(`edition = "2026";
package p;
export message Outer {
  export message Inner {}
}
`),
			},
			targets: []string{"vis.proto"},
		},
		{
			name: "cross_file_local_same_package_rejected",
			files: map[string][]byte{
				"a.proto": []byte(`edition = "2026";
package samepkg;
message DefaultLocal { string x = 1; }
`),
				"b.proto": []byte(`edition = "2026";
package samepkg;
import "a.proto";
export message Use { DefaultLocal d = 1; }
`),
			},
			targets: []string{"b.proto"},
		},
		{
			name: "style2026_accessor_collision_rejected",
			files: map[string][]byte{
				"style.proto": []byte(`edition = "2026";
package p;
export message M {
  int32 count = 1;
  bool has_count = 2;
}
`),
			},
			targets: []string{"style.proto"},
		},
		{
			name: "option_target_mismatch_enforce_proto_limits_on_file_rejected",
			files: map[string][]byte{
				"lim.proto": []byte(`edition = "2026";
package p;
option features.enforce_proto_limits = LEGACY_NO_EXPLICIT_LIMITS;
export message M { int32 x = 1; }
`),
			},
			targets: []string{"lim.proto"},
		},
		{
			name: "removed_option_cc_enable_arenas_in_2026_rejected",
			files: map[string][]byte{
				"rem.proto": []byte(`edition = "2026";
package p;
option cc_enable_arenas = true;
export message M { int32 x = 1; }
`),
			},
			targets: []string{"rem.proto"},
		},
		{
			name: "undeclared_extension_in_declared_range_rejected",
			files: map[string][]byte{
				"decl.proto": []byte(`syntax = "proto2";
package p;
message Base {
  extensions 100 to 200 [
    declaration = {
      number: 100
      full_name: ".p.ext_a"
      type: "int32"
    }
  ];
}
extend Base {
  optional int32 ext_a = 100;
  optional int32 undeclared_b = 101;
}
`),
			},
			targets: []string{"decl.proto"},
		},
		{
			name: "jstype_on_int32_rejected",
			files: map[string][]byte{
				"jst.proto": []byte(`syntax = "proto3"; package p; message M { int32 bad = 1 [jstype = JS_STRING]; }`),
			},
			targets: []string{"jst.proto"},
		},
		{
			name: "delimited_suboption_feature_support_rejected",
			files: map[string][]byte{
				"opt.proto": []byte(`edition = "2024";
package opt;
import "google/protobuf/descriptor.proto";
option features.message_encoding = DELIMITED;
export message SubOpt {
  string future_flag = 1 [feature_support = { edition_introduced: EDITION_2026 }];
}
extend google.protobuf.MessageOptions {
  SubOpt sub_opt = 50000;
}
`),
				"main.proto": []byte(`edition = "2024";
package p;
import "opt.proto";
export message M {
  option (opt.sub_opt).future_flag = "early";
}
`),
			},
			targets: []string{"main.proto"},
		},
		{
			name: "enum_custom_json_whitespace_integer_rejected",
			files: map[string][]byte{
				"ej.proto": []byte(`edition = "2026";
package p;
import "google/protobuf/json_enumvalue_options.proto";
export enum Code {
  CODE_ZERO = 0;
  CODE_ONE = 1 [(pb.enumvalue.json).string = " 99 "];
}
`),
			},
			targets: []string{"ej.proto"},
		},
		{
			name: "parenthesized_uninterpreted_option_rejected",
			files: map[string][]byte{
				"uo.proto": []byte(`syntax = "proto2";
package p;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  optional int32 uninterpreted_option = 50099;
}
message M { option (uninterpreted_option) = 1; }
`),
			},
			targets: []string{"uo.proto"},
		},
		{
			name: "map_enum_suboption_feature_support_rejected",
			files: map[string][]byte{
				"opt.proto": []byte(`edition = "2024";
package opt;
import "google/protobuf/descriptor.proto";
export enum Mode {
  MODE_ZERO = 0;
  MODE_FUTURE = 1 [feature_support = { edition_introduced: EDITION_2026 }];
}
export message MapOpt {
  map<string, Mode> modes = 1;
}
extend google.protobuf.MessageOptions {
  MapOpt map_opt = 50000;
}
`),
				"main.proto": []byte(`edition = "2024";
package app;
import "opt.proto";
export message M {
  option (opt.map_opt) = {
    modes: { key: "k", value: MODE_FUTURE }
  };
}
`),
			},
			targets: []string{"main.proto"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, gotErr := compile.Compile(tc.targets, compile.Options{
				Resolver:               source.MustNewMap(tc.files),
				IncludeStandardImports: true,
				IncludeImports:         true,
			})
			if gotErr == nil {
				t.Fatalf("compile.Compile unexpectedly succeeded; want error")
			}

			_, stderr, oracleErr := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
				Files:           tc.files,
				Targets:         tc.targets,
				StandardImports: testoracle.StandardImportsBefore,
				IncludeImports:  true,
			})
			if oracleErr == nil {
				t.Fatalf("oracle unexpectedly succeeded (stderr=%s); protoc-go failed with: %v", stderr, gotErr)
			}
		})
	}
}

func TestOracleDifferentialRapidSchemas(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)

	headers := []struct {
		header     string
		isEditions bool
		is2024Plus bool
		isProto2   bool
		isProto3   bool
	}{
		{`syntax = "proto2";`, false, false, true, false},
		{`syntax = "proto3";`, false, false, false, true},
		{`edition = "2023";`, true, false, false, false},
		{`edition = "2024";`, true, true, false, false},
		{`edition = "2026";`, true, true, false, false},
	}

	scalars := []string{"int32", "int64", "uint32", "string", "bytes", "bool", "double"}

	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom(headers).Draw(rt, "mode")
		var sb strings.Builder

		if rapid.Bool().Draw(rt, "preamble") {
			sb.WriteString("// File preamble comment\n\n")
		}
		if rapid.Bool().Draw(rt, "lead_header") {
			sb.WriteString("/* header block comment */\n")
		}
		sb.WriteString(mode.header + "\n\n")
		sb.WriteString("package gen.v1;\n\n")

		if rapid.Bool().Draw(rt, "file_opt") {
			sb.WriteString("// File option doc\n")
			sb.WriteString("option go_package = \"example.com/gen/v1\"; // inline opt\n\n")
		}

		visPrefix := ""
		if mode.is2024Plus && rapid.Bool().Draw(rt, "export_top") {
			visPrefix = "export "
		}

		sb.WriteString("// Status enum comment\n")
		sb.WriteString(visPrefix + "enum Status {\n")
		sb.WriteString("\tSTATUS_UNSPECIFIED = 0; // zero val\n")
		valCount := rapid.IntRange(1, 3).Draw(rt, "enum_vals")
		for i := 1; i <= valCount; i++ {
			fmt.Fprintf(&sb, "  STATUS_KIND_%c = %d;\n", 'A'+i-1, i)
		}
		if mode.isEditions {
			sb.WriteString("  reserved OLD_STATUS;\n")
		} else {
			sb.WriteString("  reserved \"OLD_STATUS\";\n")
		}
		sb.WriteString("}\n\n")

		msgCount := rapid.IntRange(1, 2).Draw(rt, "msg_count")
		for m := 0; m < msgCount; m++ {
			msgName := fmt.Sprintf("Record%c", 'A'+m)
			if rapid.Bool().Draw(rt, fmt.Sprintf("msg_doc_%d", m)) {
				fmt.Fprintf(&sb, "// Doc for %s\n", msgName)
			}
			fmt.Fprintf(&sb, "%smessage %s {\n", visPrefix, msgName)
			fCount := rapid.IntRange(1, 4).Draw(rt, fmt.Sprintf("f_count_%d", m))
			tag := 1
			for f := 0; f < fCount; f++ {
				sc := rapid.SampledFrom(scalars).Draw(rt, fmt.Sprintf("sc_%d_%d", m, f))
				fName := fmt.Sprintf("field_%c", 'a'+f)
				lbl := ""
				if mode.isProto2 {
					lbl = rapid.SampledFrom([]string{"optional ", "repeated "}).Draw(rt, fmt.Sprintf("lbl2_%d_%d", m, f))
				} else if mode.isProto3 {
					lbl = rapid.SampledFrom([]string{"", "optional ", "repeated "}).Draw(rt, fmt.Sprintf("lbl3_%d_%d", m, f))
				} else if rapid.Bool().Draw(rt, fmt.Sprintf("rep_ed_%d_%d", m, f)) {
					lbl = "repeated "
				}
				fmt.Fprintf(&sb, "  %s%s %s = %d;\n", lbl, sc, fName, tag)
				tag++
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("use_enum_%d", m)) {
				lbl := ""
				if mode.isProto2 {
					lbl = "optional "
				}
				fmt.Fprintf(&sb, "  %sStatus status = %d;\n", lbl, tag)
				tag++
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("use_map_%d", m)) {
				fmt.Fprintf(&sb, "  map<string, int32> attrs = %d;\n", tag)
				tag++
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("use_oneof_%d", m)) {
				sb.WriteString("  oneof choice {\n")
				fmt.Fprintf(&sb, "    string choice_text = %d;\n", tag)
				tag++
				fmt.Fprintf(&sb, "    int32 choice_num = %d;\n", tag)
				tag++
				sb.WriteString("  }\n")
			}
			sb.WriteString("}\n\n")
		}

		if rapid.Bool().Draw(rt, "has_svc") {
			sb.WriteString("service GenService {\n")
			sb.WriteString("  // Call RPC comment\n")
			sb.WriteString("  rpc Call(RecordA) returns (RecordA);\n")
			sb.WriteString("}\n")
		}

		files := map[string][]byte{
			"gen/schema.proto": []byte(sb.String()),
		}
		res, err := compile.Compile([]string{"gen/schema.proto"}, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeImports:         false,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    false,
		})
		if err != nil {
			rt.Fatalf("compile.Compile failed on generated schema:\n%s\nerr: %v", sb.String(), err)
		}

		oracleFDS, stderr, err := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
			Files:             files,
			Targets:           []string{"gen/schema.proto"},
			StandardImports:   testoracle.StandardImportsBefore,
			IncludeImports:    false,
			IncludeSourceInfo: true,
			RetainOptions:     false,
		})
		if err != nil {
			rt.Fatalf("oracle failed on generated schema:\n%s\nerr: %v (%s)", sb.String(), err, stderr)
		}

		assertDescriptorSetsEqual(t, "rapid-schema", res.DescriptorSet(), oracleFDS, res.Set().Types())
	})
}

func FuzzDifferentialCompileOracleParity(f *testing.F) {
	oracle := testoracle.Require(f)

	f.Add([]byte("edition = \"2026\";\npackage acme.v1;\nexport message Account {\n  string id = 1;\n}\n"))
	f.Add([]byte("edition = \"2024\";\npackage p;\nexport enum Kind { KIND_UNSPECIFIED = 0; KIND_ACTIVE = 1; }\nexport message Box { Kind k = 1; }\n"))
	f.Add([]byte("syntax = \"proto3\";\npackage p3;\nmessage Item { optional string tag = 1; map<string, int64> counts = 2; }\n"))
	f.Add([]byte("syntax = \"proto2\";\npackage p2;\nmessage Envelope { optional group Payload = 1 { required int32 code = 2 [default = 42]; } }\n"))

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 4096 {
			return
		}
		files := map[string][]byte{"fuzz.proto": raw}

		// Resilient Partial mode must never panic on any byte sequence.
		_, _ = compile.Compile([]string{"fuzz.proto"}, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeImports:         false,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
			Partial:                true,
		})

		gotRes, gotErr := compile.Compile([]string{"fuzz.proto"}, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeImports:         false,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
		})
		oracleFDS, stderr, oracleErr := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
			Files:             files,
			Targets:           []string{"fuzz.proto"},
			StandardImports:   testoracle.StandardImportsBefore,
			IncludeImports:    false,
			IncludeSourceInfo: true,
			RetainOptions:     true,
		})

		if (gotErr == nil) != (oracleErr == nil) {
			t.Fatalf("validity mismatch on fuzzed schema:\n%q\nprotoc-go err: %v\noracle err: %v (stderr: %s)",
				raw, gotErr, oracleErr, stderr)
		}
		if gotErr == nil {
			assertDescriptorSetsEqual(t, "fuzz-schema", gotRes.DescriptorSet(), oracleFDS, gotRes.Set().Types())
		}
	})
}

func TestOracleUpstreamProtobufUnittestCorpusParity(t *testing.T) {
	t.Parallel()
	oracle := testoracle.Require(t)
	repoRoot, err := testoracle.RepoRoot()
	if err != nil {
		t.Fatalf("RepoRoot: %v", err)
	}
	refRoot := filepath.Join(repoRoot, ".ref", "protobuf")
	srcRoot := filepath.Join(refRoot, "src")
	if _, statErr := os.Stat(srcRoot); statErr != nil {
		t.Fatalf("REFUSED: missing pinned reference source checkout at %s: %v", srcRoot, statErr)
	}

	baseChain := source.NewChain(
		source.NewFS(os.DirFS(srcRoot)),
		source.NewFS(os.DirFS(refRoot)),
	)
	resolver := source.ResolverFunc(func(path string) ([]byte, error) {
		if wkt.Contains(path) {
			return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
		}
		return baseChain.Open(path)
	})

	var targets []string
	gpDir := filepath.Join(srcRoot, "google", "protobuf")
	gpEntries, err := os.ReadDir(gpDir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", gpDir, err)
	}
	for _, e := range gpEntries {
		name := e.Name()
		if !e.IsDir() && strings.HasSuffix(name, ".proto") && strings.Contains(name, "unittest") {
			targets = append(targets, "google/protobuf/"+name)
		}
	}
	edGoldenDir := filepath.Join(refRoot, "editions", "golden")
	if edEntries, edErr := os.ReadDir(edGoldenDir); edErr == nil {
		for _, e := range edEntries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".proto") {
				targets = append(targets, "editions/golden/"+e.Name())
			}
		}
	}
	edCodegenDir := filepath.Join(refRoot, "editions", "codegen_tests")
	if cgEntries, cgErr := os.ReadDir(edCodegenDir); cgErr == nil {
		for _, e := range cgEntries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".proto") {
				targets = append(targets, "editions/codegen_tests/"+e.Name())
			}
		}
	}
	utilDir := filepath.Join(srcRoot, "google", "protobuf", "util")
	if uEntries, uErr := os.ReadDir(utilDir); uErr == nil {
		for _, e := range uEntries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".proto") {
				targets = append(targets, "google/protobuf/util/"+e.Name())
			}
		}
	}
	for _, extra := range []string{
		"conformance/conformance.proto",
		"conformance/test_protos/test_messages_edition2023.proto",
	} {
		if _, sErr := os.Stat(filepath.Join(refRoot, filepath.FromSlash(extra))); sErr == nil {
			targets = append(targets, extra)
		}
	}
	slices.Sort(targets)
	if len(targets) < 100 {
		t.Fatalf("expected >= 100 upstream unittest/editions/conformance .proto files, found %d", len(targets))
	}

	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			oracleFDS, stderr, oracleErr := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
				IncludeDirs:       []string{srcRoot, refRoot},
				Targets:           []string{target},
				StandardImports:   testoracle.StandardImportsBefore,
				IncludeImports:    false,
				IncludeSourceInfo: true,
				RetainOptions:     true,
			})
			gotRes, gotErr := compile.Compile([]string{target}, compile.Options{
				Resolver:               resolver,
				IncludeStandardImports: true,
				IncludeImports:         false,
				IncludeSourceInfo:      true,
				RetainSourceOptions:    true,
			})
			if (gotErr == nil) != (oracleErr == nil) {
				t.Fatalf("validity mismatch on %s:\nprotoc-go err: %v\noracle err: %v\nstderr:\n%s",
					target, gotErr, oracleErr, stderr)
			}
			if gotErr == nil {
				assertDescriptorSetsEqual(t, target+" (source)", gotRes.DescriptorSet(), oracleFDS, gotRes.Set().Types())

				// Also verify runtime-retention parity!
				oracleRtFDS, rtStderr, rtOracleErr := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
					IncludeDirs:       []string{srcRoot, refRoot},
					Targets:           []string{target},
					StandardImports:   testoracle.StandardImportsBefore,
					IncludeImports:    false,
					IncludeSourceInfo: true,
					RetainOptions:     false,
				})
				if rtOracleErr != nil {
					t.Fatalf("oracle runtime compile failed on %s: %v (%s)", target, rtOracleErr, rtStderr)
				}
				gotRtRes, gotRtErr := compile.Compile([]string{target}, compile.Options{
					Resolver:               resolver,
					IncludeStandardImports: true,
					IncludeImports:         false,
					IncludeSourceInfo:      true,
					RetainSourceOptions:    false,
				})
				if gotRtErr != nil {
					t.Fatalf("protoc-go runtime compile failed on %s: %v", target, gotRtErr)
				}
				assertDescriptorSetsEqual(t, target+" (runtime)", gotRtRes.DescriptorSet(), oracleRtFDS, gotRtRes.Set().Types())
			}
		})
	}
}

func TestOracleParenthesizedRegularOptionFieldsAndFeatureContainerParity(t *testing.T) {
	t.Parallel()

	oracle := testoracle.Require(t)
	cases := []struct {
		name    string
		files   map[string][]byte
		wantErr bool
	}{
		{
			name: "valid_parenthesized_standard_and_custom_subfields",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.java_package) = "com.acme.demo";
option features.(google.protobuf.FeatureSet.field_presence) = IMPLICIT;
message Sub { int32 val = 1; }
extend google.protobuf.MessageOptions { Sub cfg = 50001; }
enum Kind {
  option (google.protobuf.EnumOptions.allow_alias) = true;
  KIND_ZERO = 0;
  KIND_ALIAS = 0;
}
message Item {
  option (acme.cfg).(acme.Sub.val) = 77;
  int32 id = 1 [(google.protobuf.FieldOptions.deprecated) = true];
  map<string, string> kv = 2 [features.(google.protobuf.FeatureSet.utf8_validation) = NONE];
}
`)},
			wantErr: false,
		},
		{
			name: "cross_pass_unparen_then_paren_singular_overwrites",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
option java_package = "com.acme.first";
option (google.protobuf.FileOptions.java_package) = "com.acme.second";
message Item { int32 id = 1; }
`)},
			wantErr: false,
		},
		{
			name: "cross_pass_paren_then_unparen_pass2_wins",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.java_package) = "com.acme.pass2";
option java_package = "com.acme.pass1";
message Item { int32 id = 1; }
`)},
			wantErr: false,
		},
		{
			name: "intra_pass2_duplicate_paren_singular_rejected",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.java_package) = "com.acme.a";
option (google.protobuf.FileOptions.java_package) = "com.acme.b";
`)},
			wantErr: true,
		},
		{
			name: "paren_uninterpreted_option_accepted",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.uninterpreted_option) = {};
message Item { int32 id = 1; }
`)},
			wantErr: false,
		},
		{
			name: "unparen_uninterpreted_option_rejected",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
option uninterpreted_option = {};
`)},
			wantErr: true,
		},
		{
			name: "same_file_feature_unparen_dotted_rejected",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
extend google.protobuf.FeatureSet {
  int32 my_feat = 9999 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    feature_support = { edition_introduced: EDITION_2023 },
    edition_defaults = { edition: EDITION_2023, value: "0" }
  ];
}
option features.(my_feat) = 1;
`)},
			wantErr: true,
		},
		{
			name: "same_file_feature_paren_root_and_aggregate_accepted",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
extend google.protobuf.FeatureSet {
  int32 my_feat = 9998 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    feature_support = { edition_introduced: EDITION_2023 },
    edition_defaults = { edition: EDITION_2023, value: "0" }
  ];
  int32 my_feat2 = 9999 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    feature_support = { edition_introduced: EDITION_2023 },
    edition_defaults = { edition: EDITION_2023, value: "0" }
  ];
}
option (google.protobuf.FileOptions.features).(my_feat) = 1;
option features = { [acme.my_feat2]: 2 };
`)},
			wantErr: false,
		},
		{
			name: "paren_message_set_wire_format_does_not_expand_max_range",
			files: map[string][]byte{"main.proto": []byte(`syntax = "proto2";
package acme;
import "google/protobuf/descriptor.proto";
message WireSet {
  option (google.protobuf.MessageOptions.message_set_wire_format) = true;
  extensions 4 to max;
}
extend WireSet {
  optional WireSet ext = 1000000000;
}
`)},
			wantErr: true,
		},
		{
			name: "paren_message_set_wire_format_rejects_scalar_extension",
			files: map[string][]byte{"main.proto": []byte(`syntax = "proto2";
package acme;
import "google/protobuf/descriptor.proto";
message WireSet {
  option (google.protobuf.MessageOptions.message_set_wire_format) = true;
  extensions 4 to 100;
}
extend WireSet {
  optional int32 bad_scalar = 10;
}
`)},
			wantErr: true,
		},
		{
			name: "paren_map_field_options_features_not_cloned_onto_entry_fields",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
message M {
  map<string, string> kv = 1 [(google.protobuf.FieldOptions.features).utf8_validation = NONE];
}
`)},
			wantErr: false,
		},
		{
			name: "pass2_paren_features_validates_edition_lifetime_in_proto3",
			files: map[string][]byte{"main.proto": []byte(`syntax = "proto3";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).field_presence = IMPLICIT;
message M { int32 x = 1; }
`)},
			wantErr: true,
		},
		{
			name: "pass2_paren_features_does_not_re_resolve_naming_style",
			files: map[string][]byte{"main.proto": []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).enforce_naming_style = STYLE_LEGACY;
export message bad_lower {}
`)},
			wantErr: true,
		},
		{
			name: "import_option_package_qualified_and_non_shadowing_containers",
			files: map[string][]byte{
				"item_opt.proto": []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
export message outer {
  string decoy = 1;
}
export message RelHolder {
  string s = 1;
  extend google.protobuf.MessageOptions {
    RelHolder rel_ext = 50055;
  }
}
`),
				"outer_rt.proto": []byte(`edition = "2024";
package outer;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  int32 ok_ext = 50056;
}
`),
				"main.proto": []byte(`edition = "2024";
package acme;
import "outer_rt.proto";
import option "item_opt.proto";
export message Item {
  option (acme.RelHolder.rel_ext).(acme.RelHolder.s) = "ok";
  option (outer.ok_ext) = 7;
}
`),
			},
			wantErr: false,
		},
		{
			name: "import_option_unprefixed_message_container_rejected",
			files: map[string][]byte{
				"item_opt.proto": []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
export message RelHolder {
  string s = 1;
  extend google.protobuf.MessageOptions {
    RelHolder rel_ext = 50055;
  }
}
`),
				"main.proto": []byte(`edition = "2024";
package acme;
import option "item_opt.proto";
export message Item {
  option (RelHolder.rel_ext).s = "no";
}
`),
			},
			wantErr: true,
		},
		{
			name: "pass1_features_snapshot_restores_over_pass2_and_suppresses_target_error",
			files: map[string][]byte{"main.proto": []byte(`edition = "2024";
package acme;
import option "google/protobuf/descriptor.proto";
option features.default_symbol_visibility = EXPORT_ALL;
option (google.protobuf.FileOptions.features).utf8_validation = NONE;
export message M1 {
  string a = 1 [
    features.field_presence = EXPLICIT,
    (google.protobuf.FieldOptions.features).default_symbol_visibility = LOCAL_ALL
  ];
}
`)},
			wantErr: false,
		},
		{
			name: "pass1_features_still_validates_pass2_feature_lifecycle",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
option features.field_presence = EXPLICIT;
option (google.protobuf.FileOptions.features).enforce_naming_style = STYLE2024;
`)},
			wantErr: true,
		},
		{
			name: "pass2_unknown_sentinel_and_default_with_pass2_implicit_accepted",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).field_presence = FIELD_PRESENCE_UNKNOWN;
message M {
  int32 x = 1 [default = 42, (google.protobuf.FieldOptions.features).field_presence = IMPLICIT];
}
`)},
			wantErr: false,
		},
		{
			name: "wrong_container_parenthesized_regular_field_rejected",
			files: map[string][]byte{"main.proto": []byte(`syntax = "proto3";
package acme;
message Foo { int32 bar = 1; }
message Use { option (Foo.bar) = 1; }
`)},
			wantErr: true,
		},
		{
			name: "wrong_container_extension_under_features_rejected",
			files: map[string][]byte{"main.proto": []byte(`edition = "2023";
package acme;
import "google/protobuf/descriptor.proto";
extend google.protobuf.FileOptions { int32 not_a_feature = 50001; }
option features.(not_a_feature) = 1;
`)},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			oracleFDS, stderr, oracleErr := oracle.CompileDescriptorSet(t.Context(), testoracle.CompileRequest{
				Files:           tc.files,
				Targets:         []string{"main.proto"},
				StandardImports: testoracle.StandardImportsBefore,
				RetainOptions:   true,
			})
			if (oracleErr != nil) != tc.wantErr {
				t.Fatalf("oracle wantErr=%v, got err=%v stderr=%s", tc.wantErr, oracleErr, stderr)
			}
			gotRes, gotErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(tc.files),
				IncludeStandardImports: true,
				RetainSourceOptions:    true,
			})
			if (gotErr != nil) != tc.wantErr {
				t.Fatalf("protoc-go wantErr=%v, got err=%v (oracle stderr: %s)", tc.wantErr, gotErr, stderr)
			}
			if !tc.wantErr {
				assertDescriptorSetsEqual(t, tc.name, gotRes.DescriptorSet(), oracleFDS, gotRes.Set().Types())
			}
		})
	}
}
