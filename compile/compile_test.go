package compile

import (
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestCompileMultiFileEditionsAndResilientPartialMode(t *testing.T) {
	t.Parallel()

	srcMap := source.MustNewMap(map[string][]byte{
		"common/types.proto": []byte(`edition = "2026";
package acme.common;

export message Money {
  string currency_code = 1;
  int64 units = 2;
}
`),
		"common/reexport.proto": []byte(`edition = "2026";
package acme.common;

import public "common/types.proto";
`),
		"service/billing.proto": []byte(`edition = "2026";
package acme.billing;

import "common/reexport.proto";
import "google/protobuf/timestamp.proto";

export message Invoice {
  acme.common.Money total = 1;
  google.protobuf.Timestamp issued_at = 2;
}

service BillingService {
  rpc CreateInvoice(Invoice) returns (Invoice);
}
`),
	})

	opts := DefaultOptions()
	opts.Resolver = srcMap
	opts.IncludeImports = false

	res, err := Compile([]string{"service/billing.proto", "common/types.proto"}, opts)
	if err != nil {
		t.Fatalf("Compile(service/billing.proto, common/types.proto) error: %v", err)
	}
	if res.HasErrors() || len(res.DirectFiles()) != 2 {
		t.Fatalf("unexpected direct files or errors: %v", res.Diagnostics())
	}
	if got := res.Entries(); len(got) != 2 || got[0] != "service/billing.proto" || got[1] != "common/types.proto" {
		t.Fatalf("Result.Entries() = %v, want exact caller entry order", got)
	}

	fds := res.DescriptorSet()
	if len(fds.GetFile()) != 2 || fds.GetFile()[0].GetName() != "common/types.proto" || fds.GetFile()[1].GetName() != "service/billing.proto" {
		t.Fatalf("DescriptorSet(IncludeImports=false) = %d files, want 2 topologically ordered", len(fds.GetFile()))
	}

	billingCF, ok := res.FileByPath("service/billing.proto")
	if !ok || billingCF.Descriptor() == nil {
		t.Fatalf("missing materialized *descriptor.File for service/billing.proto")
	}
	invDesc := billingCF.Descriptor().Messages().ByName("Invoice")
	invMsg, ok := invDesc.(*descriptor.Message)
	if !ok || invMsg.Meta().Span.IsEmpty() || invMsg.Meta().NameSpan.IsEmpty() || invMsg.Meta().Node.IsZero() {
		t.Fatalf("Invoice descriptor missing CST SourceMeta spans or Node: %+v", invDesc)
	}
	refs := billingCF.ReferencedSymbols()
	if len(refs) < 2 {
		t.Fatalf("ReferencedSymbols = %v, want Money and Timestamp", refs)
	}

	// Cross-file duplicate extension number emits a WARNING (not an error).
	extWarnMap := source.MustNewMap(map[string][]byte{
		"base.proto": []byte(`syntax = "proto2"; package p; message Base { extensions 100 to 200; }`),
		"ext1.proto": []byte(`syntax = "proto2"; package p; import "base.proto"; extend Base { optional int32 a = 100; }`),
		"ext2.proto": []byte(`syntax = "proto2"; package p; import "base.proto"; extend Base { optional string b = 100; }`),
	})
	extRes, err := Compile([]string{"ext1.proto", "ext2.proto"}, Options{
		Resolver:       extWarnMap,
		IncludeImports: true,
	})
	if err != nil {
		t.Fatalf("cross-file duplicate extension number should warn rather than fail: %v", err)
	}
	sawExtWarn := false
	for _, d := range extRes.Diagnostics() {
		if d.Severity == diag.SeverityWarning && d.Code == CodeExtensionDuplicate {
			sawExtWarn = true
		}
	}
	if !sawExtWarn {
		t.Fatalf("expected CodeExtensionDuplicate warning, got %v", extRes.Diagnostics())
	}

	// Partial mode Case 1: missing import only (no broken field types in editor.proto) —
	// both dep.proto and editor.proto must materialize non-nil *descriptor.File.
	missingImpOnly := source.MustNewMap(map[string][]byte{
		"dep.proto":    []byte(`syntax = "proto3"; package dep; message DepMsg { int32 id = 1; }`),
		"editor.proto": []byte(`syntax = "proto3"; package app; import "dep.proto"; import "missing.proto"; message Live { dep.DepMsg ok = 1; }`),
	})
	partRes1, err := Compile([]string{"editor.proto"}, Options{
		Resolver: missingImpOnly,
		Partial:  true,
	})
	if err != nil {
		t.Fatalf("Partial mode Case 1 returned error: %v", err)
	}
	if !partRes1.HasErrors() {
		t.Fatalf("expected HasErrors() == true on missing import")
	}
	if depCF1, ok := partRes1.FileByPath("dep.proto"); !ok || depCF1.Descriptor() == nil {
		t.Fatalf("Partial mode Case 1 wiped out healthy dep.proto Descriptor()")
	}
	if edCF1, ok := partRes1.FileByPath("editor.proto"); !ok || edCF1.Descriptor() == nil {
		t.Fatalf("Partial mode Case 1 failed to materialize partial editor.proto Descriptor()")
	}

	// Partial mode Case 2: broken dependency + healthy sibling + incomplete `package app.` + unnamed field `Inner ` inside `Outer`.
	brokenGraph := source.MustNewMap(map[string][]byte{
		"bad_dep.proto": []byte(`syntax = "proto3"; package bad; message DepMsg { int32 ok = 1; Unfinished broken = 2; }`),
		"healthy.proto": []byte(`syntax = "proto3"; package healthy; message Good { string name = 1; }`),
		"app.proto": []byte(`syntax = "proto3";
package app.;
import "bad_dep.proto";
import "healthy.proto";
message Outer {
  message Inner {}
  healthy.Good g = 1;
  bad.DepMsg d = 2;
  Inner 
}
`),
	})
	partRes2, err := Compile([]string{"app.proto"}, Options{
		Resolver: brokenGraph,
		Partial:  true,
	})
	if err != nil {
		t.Fatalf("Partial mode Case 2 returned error: %v", err)
	}
	if hCF, ok := partRes2.FileByPath("healthy.proto"); !ok || hCF.Descriptor() == nil {
		t.Fatalf("Partial mode Case 2 wiped out unrelated healthy.proto Descriptor()")
	}
	if appCF, ok := partRes2.FileByPath("app.proto"); !ok || appCF.Descriptor() == nil {
		t.Fatalf("Partial mode Case 2 failed to materialize partial app.proto Descriptor()")
	}
	_, badOuterOK := partRes2.Symbols().LookupByFullName("app..Outer")
	_, goodOuterOK := partRes2.Symbols().LookupByFullName("app.Outer")
	if badOuterOK || !goodOuterOK {
		t.Fatalf("trailing dot on `package app.` produced corrupt symbol names: %+v", partRes2.Symbols().AllSymbols())
	}
	// Verify unnamed field `Inner ` inside `Outer` resolved `app.Outer.Inner` rather than dropping `Outer` scope.
	for _, d := range partRes2.Diagnostics() {
		if d.Code == CodeSymbolUndefined && d.File == "app.proto" {
			t.Fatalf("unnamed field `Inner ` inside Outer failed to search Outer scope: %v", d)
		}
	}

	// Partial mode Case 3: `package app.` with no semicolon swallowing the following line —
	// both healthy.proto and app.proto still materialize non-nil *descriptor.File.
	noSemiGraph := source.MustNewMap(map[string][]byte{
		"bad_dep.proto": []byte(`syntax = "proto3"; package bad; message DepMsg { int32 ok = 1; }`),
		"healthy.proto": []byte(`syntax = "proto3"; package healthy; message Good { string name = 1; }`),
		"app.proto": []byte(`syntax = "proto3";
package app.
import "bad_dep.proto";
import "healthy.proto";
message Outer {
  healthy.Good g = 1;
  bad.DepMsg d = 2;
}
`),
	})
	partRes3, err := Compile([]string{"app.proto"}, Options{
		Resolver: noSemiGraph,
		Partial:  true,
	})
	if err != nil {
		t.Fatalf("Partial mode Case 3 returned error: %v", err)
	}
	if hCF, ok := partRes3.FileByPath("healthy.proto"); !ok || hCF.Descriptor() == nil {
		t.Fatalf("Partial mode Case 3 wiped out healthy.proto Descriptor()")
	}
	if appCF, ok := partRes3.FileByPath("app.proto"); !ok || appCF.Descriptor() == nil {
		t.Fatalf("Partial mode Case 3 failed to materialize partial app.proto Descriptor()")
	}

	// Nil *CompiledFile receiver safety.
	var nilCF *CompiledFile
	if nilCF.Path() != "" || nilCF.IsDirectInput() || nilCF.Tree() != nil || nilCF.Summary() != nil || nilCF.Descriptor() != nil || nilCF.SourceProto() != nil || nilCF.RuntimeProto() != nil || nilCF.ReferencedSymbols() != nil {
		t.Fatalf("nil *CompiledFile accessors returned non-zero values")
	}
}

func BenchmarkCompileSingleFile(b *testing.B) {
	resolver := source.MustNewMap(map[string][]byte{
		"acme/v1/account.proto": []byte(`edition = "2024";
package acme.v1;

option go_package = "example.com/acme/v1;acmev1";

export enum Role {
  ROLE_UNSPECIFIED = 0;
  ROLE_MEMBER = 1;
  ROLE_ADMIN = 2;
}

export message Profile {
  string display_name = 1;
  string email = 2;
  map<string, string> labels = 3;
}

export message Account {
  string account_id = 1 [features.field_presence = EXPLICIT];
  Role role = 2;
  Profile profile = 3;
  repeated string scopes = 4;
}

service AccountService {
  rpc GetAccount(Account) returns (Account);
}
`),
	})
	entries := []string{"acme/v1/account.proto"}
	opts := Options{
		Resolver:               resolver,
		IncludeStandardImports: true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	}
	b.ReportAllocs()
	for b.Loop() {
		res, err := Compile(entries, opts)
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(res)
	}
}

func BenchmarkCompileMultiFileWithWKTs(b *testing.B) {
	resolver := source.MustNewMap(map[string][]byte{
		"acme/opt/annotations.proto": []byte(`edition = "2024";
package acme.opt;
import "google/protobuf/descriptor.proto";
export message AuditSpec {
  string owner = 1;
  bool pii = 2 [retention = RETENTION_SOURCE];
}
extend google.protobuf.MessageOptions {
  AuditSpec audit = 50001;
}
`),
		"acme/common/money.proto": []byte(`edition = "2024";
package acme.common;
export message Money {
  string currency = 1;
  int64 units = 2;
  int32 nanos = 3;
}
`),
		"acme/ledger/entry.proto": []byte(`edition = "2024";
package acme.ledger;
import "acme/common/money.proto";
import "google/protobuf/timestamp.proto";
import "google/protobuf/any.proto";
import option "acme/opt/annotations.proto";

export message Entry {
  option (acme.opt.audit) = { owner: "ledger", pii: true };
  string entry_id = 1;
  acme.common.Money amount = 2;
  google.protobuf.Timestamp posted_at = 3;
  google.protobuf.Any metadata = 4;
}
`),
		"acme/ledger/service.proto": []byte(`edition = "2024";
package acme.ledger;
import "acme/ledger/entry.proto";
import "google/protobuf/go_features.proto";
option features.(pb.go).api_level = API_OPAQUE;

export message ListEntriesRequest {
  int32 page_size = 1;
  string page_token = 2;
}
export message ListEntriesResponse {
  repeated Entry entries = 1;
  string next_page_token = 2;
}
service LedgerService {
  rpc ListEntries(ListEntriesRequest) returns (ListEntriesResponse);
}
`),
	})
	entries := []string{"acme/ledger/service.proto"}
	opts := Options{
		Resolver:               resolver,
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	}
	b.ReportAllocs()
	for b.Loop() {
		res, err := Compile(entries, opts)
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(res)
	}
}

func TestPerFileSymbolAndExtensionIsolation(t *testing.T) {
	t.Run("Proto2EnumDefaultDoesNotResolveAcrossUnimportedCollidingEnum", func(t *testing.T) {
		res, err := Compile([]string{"a_unimp.proto", "b_enum.proto", "c_use.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_unimp.proto": []byte("syntax = \"proto2\";\npackage acme;\nenum Color { RED = 0; }\n"),
				"b_enum.proto":  []byte("syntax = \"proto2\";\npackage acme;\nenum Color { BLUE = 0; }\n"),
				"c_use.proto":   []byte("syntax = \"proto2\";\npackage app;\nimport \"b_enum.proto\";\nmessage M {\n  optional acme.Color c = 1 [default = RED];\n}\n"),
			}),
			Partial: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		sawDefaultInvalid := false
		for _, dg := range res.Diagnostics() {
			if dg.File == "c_use.proto" && dg.Code == CodeDefaultInvalid {
				sawDefaultInvalid = true
			}
		}
		if !sawDefaultInvalid {
			t.Fatalf("expected CodeDefaultInvalid on c_use.proto for [default = RED] against b_enum.proto Color{BLUE}, got diagnostics: %+v", res.Diagnostics())
		}
		if cf, ok := res.FileByPath("c_use.proto"); ok {
			if slices.Contains(cf.ReferencedSymbols(), protoreflect.FullName("acme.RED")) {
				t.Fatalf("c_use.proto ReferencedSymbols leaked unimported a_unimp.proto enum value acme.RED: %v", cf.ReferencedSymbols())
			}
		}
	})

	t.Run("IntraFileAndPrebuiltExtensionDuplicateTagWithCollidingNonExtensionSymbol", func(t *testing.T) {
		res, err := Compile([]string{"a_msg.proto", "b_ext.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_msg.proto": []byte("syntax = \"proto2\";\npackage acme;\nmessage ext {}\n"),
				"b_ext.proto": []byte("syntax = \"proto2\";\npackage acme;\nmessage Target { extensions 100 to 200; }\nextend Target {\n  optional int32 ext = 100;\n  optional string other = 100;\n}\n"),
			}),
			Partial: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		sawIntraFileExtDupErr := false
		for _, dg := range res.Diagnostics() {
			if dg.File == "b_ext.proto" && dg.Code == CodeExtensionDuplicate && dg.Severity == diag.SeverityError {
				sawIntraFileExtDupErr = true
			}
		}
		if !sawIntraFileExtDupErr {
			t.Fatalf("expected error-severity CodeExtensionDuplicate on b_ext.proto, got: %+v", res.Diagnostics())
		}

		// Prebuilt descriptor extension tag tracking when an unimported buffer collides with a non-extension symbol:
		preRes, err := Compile([]string{"pre_ext.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"pre_ext.proto": []byte("syntax = \"proto2\";\npackage acme;\nmessage Target { extensions 100 to 200; }\nextend Target {\n  optional int32 pre_ext = 100;\n}\n"),
			}),
		})
		if err != nil {
			t.Fatal(err)
		}
		preDupRes, err := Compile([]string{"a_clash.proto", "c_ext.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_clash.proto": []byte("syntax = \"proto2\";\npackage acme;\nmessage pre_ext {}\n"),
				"c_ext.proto":   []byte("syntax = \"proto2\";\npackage app;\nimport \"pre_ext.proto\";\nextend acme.Target {\n  optional string other_ext = 100;\n}\n"),
			}),
			Descriptors: preRes.Set(),
			Partial:     true,
		})
		if err != nil {
			t.Fatal(err)
		}
		sawPrebuiltExtDupWarn := false
		for _, dg := range preDupRes.Diagnostics() {
			if dg.File == "c_ext.proto" && dg.Code == CodeExtensionDuplicate {
				sawPrebuiltExtDupWarn = true
			}
		}
		if !sawPrebuiltExtDupWarn {
			t.Fatalf("expected CodeExtensionDuplicate warning on c_ext.proto against pre_ext.proto tag 100, got: %+v", preDupRes.Diagnostics())
		}
	})

	t.Run("CustomFeatureExtensionAndOptionTargetIsolationUnderCrossFileCollision", func(t *testing.T) {
		featSrcB := `edition = "2023";
package acme.feat;
import "google/protobuf/descriptor.proto";

message MyFeatures {
  bool custom_flag = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    targets = TARGET_TYPE_MESSAGE,
    feature_support = {
      edition_introduced: EDITION_2023,
    },
    edition_defaults = { edition: EDITION_2023, value: "false" }
  ];
}

extend google.protobuf.FeatureSet {
  MyFeatures my_feat = 9991;
}
`
		// Unimported sibling collides on `acme.feat.my_feat` after `b_feat.proto` in entry order
		// and also tests option target hydration collision on `google.protobuf.MessageOptions` tag 51234.
		res, err := Compile([]string{"b_feat.proto", "z_clash.proto", "c_app.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"b_feat.proto": []byte(featSrcB + "\nextend google.protobuf.MessageOptions {\n  string msg_tag = 51234 [targets = TARGET_TYPE_MESSAGE];\n}\n"),
				"z_clash.proto": []byte(`edition = "2023";
package acme.feat;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  string my_feat = 51233;
  string wrong_target_same_num = 51234 [targets = TARGET_TYPE_SERVICE];
}
`),
				"c_app.proto": []byte(`edition = "2023";
package app;
import "b_feat.proto";
option features.(acme.feat.my_feat).custom_flag = true;
message Order {
  option (acme.feat.msg_tag) = "ok";
  string id = 1;
}
`),
			}),
			IncludeStandardImports: true,
			Partial:                true,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, dg := range res.Diagnostics() {
			if dg.File == "c_app.proto" && dg.Severity == diag.SeverityError {
				t.Fatalf("unexpected error diagnostic on c_app.proto due to unimported z_clash.proto: %+v", dg)
			}
		}
	})

	t.Run("Stage1SameFileCustomExtensionDuplicateOptionOverwrite", func(t *testing.T) {
		_, err := Compile([]string{"self.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"base.proto": []byte(`syntax = "proto2";
package base;
import "google/protobuf/descriptor.proto";
message Box { extensions 100 to 200; }
extend google.protobuf.MessageOptions { optional Box box = 50000; }
`),
				"dep.proto": []byte(`syntax = "proto2";
package dep;
import "base.proto";
extend base.Box { optional string clash_str = 100; }
`),
				"self.proto": []byte(`syntax = "proto2";
package self;
import "base.proto";
import "dep.proto";
message Sub { optional int32 x = 1; }
extend base.Box { optional Sub self_sub = 100; }
message M {
  option (base.box) = { [self.self_sub]: { x: 1 } };
  option (base.box).(self.self_sub).x = 2;
}
`),
			}),
			IncludeStandardImports: true,
		})
		compErr, ok := err.(*Error)
		if !ok {
			t.Fatalf("expected Compile error for duplicate singular-leaf option overwrite via same-file extension, got: %v", err)
		}
		sawOptDup := false
		for _, dg := range compErr.Diagnostics() {
			if dg.File == "self.proto" && dg.Code == CodeOptionDuplicate {
				sawOptDup = true
			}
		}
		if !sawOptDup {
			t.Fatalf("expected CodeOptionDuplicate on self.proto, got diagnostics: %+v", compErr.Diagnostics())
		}
	})

	t.Run("PrebuiltOptionImportEnumIsolatedFromUnimportedCollidingDebugRedact", func(t *testing.T) {
		preRes, err := Compile([]string{"pre/opt.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"pre/opt.proto": []byte(`edition = "2024";
package opt;
import "google/protobuf/descriptor.proto";
export enum Secret {
  SECRET_UNSPECIFIED = 0;
}
extend google.protobuf.FieldOptions {
  Secret my_opt = 50001;
}
`),
			}),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		res, err := Compile([]string{"0_unrelated.proto", "app.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"0_unrelated.proto": []byte(`edition = "2024";
package opt;
export enum Secret {
  SECRET_UNSPECIFIED = 0;
  REDACTED = 1 [debug_redact = true];
}
`),
				"app.proto": []byte(`edition = "2024";
package app;
import option "pre/opt.proto";
export message Box {
  string x = 1 [(opt.my_opt) = SECRET_UNSPECIFIED];
}
`),
			}),
			Descriptors:            preRes.Set(),
			IncludeStandardImports: true,
			Partial:                true,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, dg := range res.Diagnostics() {
			if dg.File == "app.proto" {
				t.Fatalf("unexpected diagnostic on app.proto leaked from unimported 0_unrelated.proto: %+v", dg)
			}
		}
	})

	t.Run("EnumValueCustomJSONCollisionAndNonMessageExtensionNeverPanic", func(t *testing.T) {
		res, err := Compile([]string{"a_clash.proto", "b_app.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_clash.proto": []byte("syntax = \"proto2\";\npackage pb.enumvalue;\nmessage M { extensions 1 to 10; }\nextend M { optional int32 json = 1; }\n"),
				"b_app.proto":   []byte("syntax = \"proto3\";\npackage app;\nenum Status { STATUS_UNSPECIFIED = 0 [deprecated = true]; }\n"),
			}),
			IncludeStandardImports: true,
		})
		if err != nil || res == nil {
			t.Fatalf("Compile(a_clash.proto, b_app.proto) failed: %v", err)
		}

		// Single-file scalar `pb.enumvalue.json` extension on EnumValueOptions must not panic.
		_, _ = Compile([]string{"scalar_json.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"scalar_json.proto": []byte("edition = \"2024\";\npackage pb.enumvalue;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.EnumValueOptions { string json = 50001; }\nexport enum Color { COLOR_UNSPECIFIED = 0 [(pb.enumvalue.json) = \"zero\"]; }\n"),
			}),
			IncludeStandardImports: true,
			Partial:                true,
		})
	})

	t.Run("UnimportedDescriptorOptionsCollisionAndBrokenImportExtensionDoNotLeak", func(t *testing.T) {
		res, err := Compile([]string{"a_clash.proto", "b_valid.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_clash.proto": []byte("syntax = \"proto3\";\npackage google.protobuf;\nmessage MessageOptions { int32 bogus = 1; }\n"),
				"b_valid.proto": []byte("edition = \"2024\";\npackage app;\noption features.field_presence = IMPLICIT;\nexport message User {\n  option deprecated = true;\n  string name = 1;\n}\n"),
			}),
			IncludeStandardImports: true,
			Partial:                true,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, dg := range res.Diagnostics() {
			if dg.File == "b_valid.proto" {
				t.Fatalf("unexpected diagnostic on b_valid.proto from unimported google.protobuf.MessageOptions clash: %+v", dg)
			}
		}

		// Imported file with unmaterialized extension (`extend MissingExtendee`) must not fall back to unimported file's same-name extension.
		brokenExtRes, err := Compile([]string{"a_unimp.proto", "b_broken.proto", "c_app.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_unimp.proto":  []byte("syntax = \"proto2\";\npackage opt;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { optional int32 my_opt = 50001; }\n"),
				"b_broken.proto": []byte("syntax = \"proto2\";\npackage opt;\nextend MissingExtendee { optional int32 my_opt = 50001; }\n"),
				"c_app.proto":    []byte("syntax = \"proto2\";\npackage app;\nimport \"b_broken.proto\";\nmessage M { option (opt.my_opt) = 42; }\n"),
			}),
			IncludeStandardImports: true,
			Partial:                true,
		})
		if err != nil {
			t.Fatal(err)
		}
		sawOptUnknown := false
		for _, dg := range brokenExtRes.Diagnostics() {
			if dg.File == "c_app.proto" && dg.Code == CodeOptionUnknown {
				sawOptUnknown = true
			}
		}
		if !sawOptUnknown {
			t.Fatalf("expected CodeOptionUnknown on c_app.proto when imported b_broken.proto extension failed to materialize, got: %+v", brokenExtRes.Diagnostics())
		}
	})

	t.Run("PerFileCustomFeatureDefaultsAndRetentionStrippingIsolation", func(t *testing.T) {
		featIsoRes, err := Compile([]string{"a_unimp_feat.proto", "b_feat.proto", "c_plain.proto", "d_good.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_unimp_feat.proto": []byte(`edition = "2023";
package rogue;
import "google/protobuf/descriptor.proto";
message RogueFeat {
  string bad_str = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    targets = TARGET_TYPE_MESSAGE,
    feature_support = { edition_introduced: EDITION_2023 },
    edition_defaults = { edition: EDITION_LEGACY, value: "'corrupted'" }
  ];
}
extend google.protobuf.FeatureSet {
  RogueFeat rogue_feat = 9991;
}
`),
				"b_feat.proto": []byte(`edition = "2023";
package good;
import "google/protobuf/descriptor.proto";
message GoodFeat {
  bool ok_flag = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FILE,
    targets = TARGET_TYPE_MESSAGE,
    feature_support = { edition_introduced: EDITION_2023 },
    edition_defaults = { edition: EDITION_LEGACY, value: "true" }
  ];
}
extend google.protobuf.FeatureSet {
  GoodFeat good_feat = 9991;
}
`),
				"c_plain.proto": []byte("edition = \"2023\";\npackage plain;\nmessage Plain { int32 x = 1; }\n"),
				"d_good.proto":  []byte("edition = \"2023\";\npackage app;\nimport \"b_feat.proto\";\nmessage Good { int32 x = 1; }\n"),
			}),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("Compile(per-file custom feature defaults isolation) failed: %v", err)
		}
		aRogueDF, _ := featIsoRes.Set().FileByPath("a_unimp_feat.proto")
		rogueXT := descriptor.NewExtensionType(aRogueDF.Extensions().ByName("rogue_feat"))
		rogueReg, _ := descriptor.NewTypes(aRogueDF)
		plainDF, _ := featIsoRes.Set().FileByPath("c_plain.proto")
		rawPlainFeats, _ := proto.Marshal(plainDF.ResolvedFeatures())
		rehydratedPlain := &descriptorpb.FeatureSet{}
		_ = (proto.UnmarshalOptions{Resolver: rogueReg}).Unmarshal(rawPlainFeats, rehydratedPlain)
		if rehydratedPlain.ProtoReflect().Has(rogueXT.TypeDescriptor()) {
			t.Fatalf("c_plain.proto ResolvedFeatures leaked unimported rogue_feat custom feature default")
		}
		bFeatDF, _ := featIsoRes.Set().FileByPath("b_feat.proto")
		dGoodDF, _ := featIsoRes.Set().FileByPath("d_good.proto")
		goodExt := bFeatDF.Extensions().ByName("good_feat")
		goodXT := descriptor.NewExtensionType(goodExt)
		dFeatsClone := proto.Clone(dGoodDF.ResolvedFeatures()).(*descriptorpb.FeatureSet)
		rawFeats, _ := proto.Marshal(dFeatsClone)
		rehydrated := &descriptorpb.FeatureSet{}
		goodReg, _ := descriptor.NewTypes(bFeatDF)
		if err := (proto.UnmarshalOptions{Resolver: goodReg}).Unmarshal(rawFeats, rehydrated); err != nil {
			t.Fatalf("unmarshaling d_good.proto ResolvedFeatures with good_feat failed (corrupted by rogue_feat): %v", err)
		}
		subMsg := rehydrated.ProtoReflect().Get(goodXT.TypeDescriptor()).Message()
		okFlagFD := subMsg.Descriptor().Fields().ByName("ok_flag")
		if !subMsg.Get(okFlagFD).Bool() {
			t.Fatalf("d_good.proto ResolvedFeatures good_feat.ok_flag = false, want true")
		}

		// Per-file RuntimeProto / DescriptorSet RETENTION_SOURCE stripping when an unimported file collides on the same tag with RETENTION_RUNTIME
		// regardless of whether the unimported colliding file appears before or after the consumer in entry order:
		for _, entries := range [][]string{
			{"a_unimp_rt.proto", "c_app_src.proto"},
			{"c_app_src.proto", "z_unimp_rt.proto"},
		} {
			stripRes, err := Compile(entries, Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"a_unimp_rt.proto": []byte("edition = \"2023\";\npackage unimp;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string keep_rt = 50000 [retention = RETENTION_RUNTIME]; }\n"),
					"z_unimp_rt.proto": []byte("edition = \"2023\";\npackage unimp;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string keep_rt = 50000 [retention = RETENTION_RUNTIME]; }\n"),
					"b_opt_src.proto":  []byte("edition = \"2023\";\npackage opt;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string secret_src = 50000 [retention = RETENTION_SOURCE]; }\n"),
					"c_app_src.proto":  []byte("edition = \"2023\";\npackage app;\nimport \"b_opt_src.proto\";\nmessage M { option (opt.secret_src) = \"SECRET_VALUE\"; }\n"),
				}),
				IncludeStandardImports: true,
				RetainSourceOptions:    false,
			})
			if err != nil {
				t.Fatalf("Compile(RETENTION_SOURCE stripping isolation %v) failed: %v", entries, err)
			}
			appCF, _ := stripRes.FileByPath("c_app_src.proto")
			rtBytes, _ := proto.Marshal(appCF.RuntimeProto())
			if strings.Contains(string(rtBytes), "SECRET_VALUE") {
				t.Fatalf("c_app_src.proto RuntimeProto leaked RETENTION_SOURCE option under entries=%v", entries)
			}
			fdsBytes, _ := proto.Marshal(stripRes.DescriptorSet())
			if strings.Contains(string(fdsBytes), "SECRET_VALUE") {
				t.Fatalf("Result.DescriptorSet() leaked RETENTION_SOURCE option under entries=%v", entries)
			}
		}

		// Visible RuntimeDeps / OptionDeps RETENTION_SOURCE option must not be hijacked by a colliding tag number
		// in a private non-public transitive import or a dependency's non-transitive `import option`.
		for _, midImport := range []string{
			"import \"priv_ext.proto\";",
			"import option \"priv_ext.proto\";",
		} {
			privStripRes, err := Compile([]string{"app.proto"}, Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"real_ext.proto": []byte("edition = \"2024\";\npackage acme.real;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string src_tag = 50001 [retention = RETENTION_SOURCE]; }\n"),
					"priv_ext.proto": []byte("edition = \"2024\";\npackage acme.priv;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string rt_tag = 50001; }\n"),
					"mid.proto":      []byte("edition = \"2024\";\npackage acme.mid;\n" + midImport + "\nexport message MidMsg {}\n"),
					"app.proto":      []byte("edition = \"2024\";\npackage acme.app;\nimport \"real_ext.proto\";\nimport \"mid.proto\";\nexport message AppMsg { option (acme.real.src_tag) = \"SECRET_VISIBLE_SRC\"; acme.mid.MidMsg m = 1; }\n"),
				}),
				IncludeStandardImports: true,
				RetainSourceOptions:    false,
			})
			if err != nil {
				t.Fatalf("Compile(private/option transitive #50001 isolation under %s) failed: %v", midImport, err)
			}
			appCF, _ := privStripRes.FileByPath("app.proto")
			rtBytes, _ := proto.Marshal(appCF.RuntimeProto())
			if strings.Contains(string(rtBytes), "SECRET_VISIBLE_SRC") {
				t.Fatalf("app.proto RuntimeProto leaked RETENTION_SOURCE option under %s", midImport)
			}
			fdsBytes, _ := proto.Marshal(privStripRes.DescriptorSet())
			if strings.Contains(string(fdsBytes), "SECRET_VISIBLE_SRC") {
				t.Fatalf("Result.DescriptorSet() leaked RETENTION_SOURCE option under %s", midImport)
			}
		}

		// Per-file target/lifetime option validation (`hydrateOptionsToDynamicForFile`) must not unmarshal
		// a visible extension tag `#50001` (`targets = TARGET_TYPE_MESSAGE`) against an unimported colliding
		// `#50001` extension (`targets = TARGET_TYPE_FILE`) built between the dependency and the consumer.
		targetIsoRes, err := Compile([]string{"b_good_target.proto", "m_unimp_bad_target.proto", "z_app.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"b_good_target.proto":      []byte("edition = \"2023\";\npackage good;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string msg_opt = 50001 [targets = TARGET_TYPE_MESSAGE]; }\n"),
				"m_unimp_bad_target.proto": []byte("edition = \"2023\";\npackage rogue;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions { string file_only_opt = 50001 [targets = TARGET_TYPE_FILE]; }\n"),
				"z_app.proto":              []byte("edition = \"2023\";\npackage app;\nimport \"b_good_target.proto\";\nmessage App { option (good.msg_opt) = \"ok\"; }\n"),
			}),
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("Compile(per-file option target validation isolation) leaked unimported #50001 targets: %v", err)
		}
		if targetIsoRes.HasErrors() {
			t.Fatalf("unexpected diagnostics on c_app.proto from unimported colliding #50001 target constraint: %+v", targetIsoRes.Diagnostics())
		}

		// Invalid custom FeatureSet extension payload (e.g. wire-encoded `#9991` bytes in
		// `fdp.Options.Features` that fail first-wins submessage wire unmarshaling during merge)
		// must be sanitized in `Partial: true` so `app.proto` still materializes its non-nil `*descriptor.File`.
		badCustomFeatRes, err := Compile([]string{"app.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"strict_feat.proto": []byte("edition = \"2023\";\npackage strict;\nimport \"google/protobuf/descriptor.proto\";\nmessage Sub {\n  int32 x = 1 [\n    retention = RETENTION_RUNTIME,\n    targets = TARGET_TYPE_FILE,\n    feature_support = { edition_introduced: EDITION_2023 },\n    edition_defaults = { edition: EDITION_LEGACY, value: \"0\" }\n  ];\n}\nmessage StrictFeat {\n  Sub sub = 1 [\n    retention = RETENTION_RUNTIME,\n    targets = TARGET_TYPE_FILE,\n    feature_support = { edition_introduced: EDITION_2023 },\n    edition_defaults = { edition: EDITION_LEGACY, value: \"{}\" }\n  ];\n}\nextend google.protobuf.FeatureSet {\n  StrictFeat sfeat = 9991;\n}\n"),
				"raw_feat.proto":    []byte("edition = \"2023\";\npackage raw;\nimport \"google/protobuf/descriptor.proto\";\nmessage RawFeat {\n  bytes raw_bytes = 1 [\n    retention = RETENTION_RUNTIME,\n    targets = TARGET_TYPE_FILE,\n    feature_support = { edition_introduced: EDITION_2023 },\n    edition_defaults = { edition: EDITION_LEGACY, value: \"''\" }\n  ];\n}\nextend google.protobuf.FeatureSet {\n  RawFeat rfeat = 9991;\n}\n"),
				"app.proto":         []byte("edition = \"2023\";\npackage app;\nimport \"strict_feat.proto\";\nimport \"raw_feat.proto\";\noption features.(raw.rfeat).raw_bytes = \"\\xff\";\nmessage Survivor {\n  int32 x = 1;\n}\n"),
			}),
			IncludeStandardImports: true,
			Partial:                true,
		})
		if err != nil {
			t.Fatalf("Partial Compile(invalid custom feature wire UTF-8 payload) returned error: %v", err)
		}
		if appCF, ok := badCustomFeatRes.FileByPath("app.proto"); !ok || appCF.Descriptor() == nil || appCF.Descriptor().Messages().ByName("Survivor") == nil {
			t.Fatalf("Partial Compile dropped app.proto Descriptor() on invalid custom feature wire payload: ok=%v cf=%v", ok, appCF)
		}

		// Sanitized `Partial: true` files (`low.hadError == true`) must still inherit valid custom
		// `FeatureSet` extension defaults via `descriptor.BuildFile`'s `ResolveImportedFeatureDefaults`.
		partialInheritRes, err := Compile([]string{"app.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"good_feat.proto": []byte("edition = \"2023\";\npackage good;\nimport \"google/protobuf/descriptor.proto\";\nmessage GoodFeat {\n  bool active = 1 [\n    retention = RETENTION_RUNTIME,\n    targets = TARGET_TYPE_FILE,\n    feature_support = { edition_introduced: EDITION_2023 },\n    edition_defaults = { edition: EDITION_LEGACY, value: \"true\" }\n  ];\n}\nextend google.protobuf.FeatureSet {\n  GoodFeat gfeat = 9993;\n}\n"),
				"app.proto":       []byte("edition = \"2023\";\npackage app;\nimport \"good_feat.proto\";\nmessage PartialMsg {\n  int32 ok_fld = 1;\n  Missing broken_fld = 2;\n}\n"),
			}),
			IncludeStandardImports: true,
			Partial:                true,
		})
		if err != nil {
			t.Fatalf("Partial Compile(custom feature default inheritance under sanitized error) failed: %v", err)
		}
		goodFeatCF, _ := partialInheritRes.FileByPath("good_feat.proto")
		partialAppCF, _ := partialInheritRes.FileByPath("app.proto")
		if goodFeatCF == nil || goodFeatCF.Descriptor() == nil || partialAppCF == nil || partialAppCF.Descriptor() == nil {
			t.Fatalf("expected non-nil descriptors for good_feat.proto and app.proto, got good=%v app=%v", goodFeatCF, partialAppCF)
		}
		gfeatXD := goodFeatCF.Descriptor().Extensions().ByName("gfeat")
		gfeatXT := descriptor.NewExtensionType(gfeatXD)
		if !partialAppCF.Descriptor().ResolvedFeatures().ProtoReflect().Has(gfeatXT.TypeDescriptor()) {
			t.Fatalf("sanitized Partial: true app.proto lost inherited custom FeatureSet extension default [good.gfeat]")
		}

		// Private non-public transitive custom FeatureSet extension defaults must not leak into downstream
		// consumers (`Compile` ResolvedFeatures must match `descriptor.BuildFileDescriptorSet` and `Partial: true`).
		privFeatRes, err := Compile([]string{"app.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"priv_feat.proto": []byte("edition = \"2023\";\npackage priv;\nimport \"google/protobuf/descriptor.proto\";\nmessage PrivFeat {\n  bool active = 1 [\n    retention = RETENTION_RUNTIME,\n    targets = TARGET_TYPE_FILE,\n    feature_support = { edition_introduced: EDITION_2023 },\n    edition_defaults = { edition: EDITION_LEGACY, value: \"true\" }\n  ];\n}\nextend google.protobuf.FeatureSet {\n  PrivFeat pfeat = 9992;\n}\n"),
				"mid.proto":       []byte("edition = \"2023\";\npackage mid;\nimport \"priv_feat.proto\";\nmessage Mid {}\n"),
				"app.proto":       []byte("edition = \"2023\";\npackage app;\nimport \"mid.proto\";\nmessage Consumer { mid.Mid m = 1; }\n"),
			}),
			IncludeStandardImports: true,
			IncludeImports:         true,
		})
		if err != nil {
			t.Fatalf("Compile(private transitive custom feature) failed: %v", err)
		}
		rebuiltFDS, err := descriptor.BuildFileDescriptorSet(privFeatRes.DescriptorSet(), descriptor.BuildOptions{
			Fallback: wkt.DescriptorSet(),
		})
		if err != nil {
			t.Fatalf("BuildFileDescriptorSet(private transitive custom feature) failed: %v", err)
		}
		appBuiltDF, _ := privFeatRes.Set().FileByPath("app.proto")
		appRebuiltDF, _ := rebuiltFDS.FileByPath("app.proto")
		if !proto.Equal(appBuiltDF.ResolvedFeatures(), appRebuiltDF.ResolvedFeatures()) {
			t.Fatalf("ResolvedFeatures mismatch between Compile and BuildFileDescriptorSet on private transitive feature:\ngot:  %v\nwant: %v", appBuiltDF.ResolvedFeatures(), appRebuiltDF.ResolvedFeatures())
		}

		// Enum-valued option sibling diagnostic must be strictly isolated from unimported workspace files:
		// (1) unimported `enum Other { TYPO = 0; }` must not append `"sibling type"` hint on `b_app.proto`;
		// (2) unimported `message TYPO {}` must not suppress `"sibling type"` hint when `b_app.proto` itself declares `enum LocalSib { TYPO = 0; }`.
		enumDiagSingle, _ := Compile([]string{"b_app.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_unimp.proto": []byte("syntax = \"proto3\";\npackage acme;\nenum Other { TYPO = 0; }\n"),
				"b_app.proto":   []byte("syntax = \"proto3\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nenum OptEnum { OPT_ZERO = 0; }\nextend google.protobuf.MessageOptions { OptEnum my_opt = 50001; }\nmessage M { option (my_opt) = TYPO; }\n"),
			}),
			IncludeStandardImports: true,
			Partial:                true,
		})
		enumDiagBatch, _ := Compile([]string{"a_unimp.proto", "b_app.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_unimp.proto": []byte("syntax = \"proto3\";\npackage acme;\nenum Other { TYPO = 0; }\n"),
				"b_app.proto":   []byte("syntax = \"proto3\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nenum OptEnum { OPT_ZERO = 0; }\nextend google.protobuf.MessageOptions { OptEnum my_opt = 50001; }\nmessage M { option (my_opt) = TYPO; }\n"),
			}),
			IncludeStandardImports: true,
			Partial:                true,
		})
		if len(enumDiagSingle.Diagnostics()) != 1 || len(enumDiagBatch.Diagnostics()) != 1 ||
			enumDiagSingle.Diagnostics()[0].Message != enumDiagBatch.Diagnostics()[0].Message ||
			strings.Contains(enumDiagBatch.Diagnostics()[0].Message, "sibling type") {
			t.Fatalf("unimported enum leaked into sibling option diagnostic:\nsingle=%+v\nbatch=%+v", enumDiagSingle.Diagnostics(), enumDiagBatch.Diagnostics())
		}

		enumDiagLocalSibBatch, _ := Compile([]string{"a_unimp_msg.proto", "b_app_sib.proto"}, Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"a_unimp_msg.proto": []byte("syntax = \"proto3\";\npackage acme;\nmessage TYPO {}\n"),
				"b_app_sib.proto":   []byte("syntax = \"proto3\";\npackage acme;\nimport \"google/protobuf/descriptor.proto\";\nenum OptEnum { OPT_ZERO = 0; }\nenum LocalSib { TYPO = 0; }\nextend google.protobuf.MessageOptions { OptEnum my_opt = 50001; }\nmessage M { option (my_opt) = TYPO; }\n"),
			}),
			IncludeStandardImports: true,
			Partial:                true,
		})
		sawSibHint := false
		for _, dg := range enumDiagLocalSibBatch.Diagnostics() {
			if dg.Code == CodeOptionType && strings.Contains(dg.Message, "sibling type") {
				sawSibHint = true
			}
		}
		if !sawSibHint {
			t.Fatalf("unimported message TYPO suppressed local sibling enum hint: %+v", enumDiagLocalSibBatch.Diagnostics())
		}

		// Custom `protoreflect.FileDescriptor` admitted via `descriptor.BuildOptions.Fallback`
		// with a cyclic `MessageDescriptor` graph must terminate cleanly across both
		// `snapshotExtResolverForFile` and `sanitizePartialFileProto` (`descriptor.ForEachMessageInFile`).
		cycFD := newCyclicTestFileDescriptor("cyclic_fb.proto", "cycpkg", "LoopMsg")
		midSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
			File: []*descriptorpb.FileDescriptorProto{{
				Name:             proto.String("mid.proto"),
				Syntax:           proto.String("proto3"),
				Package:          proto.String("mid"),
				Dependency:       []string{"cyclic_fb.proto"},
				PublicDependency: []int32{0},
			}},
		}, descriptor.BuildOptions{
			Fallback: descriptor.FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
				if path == "cyclic_fb.proto" {
					return cycFD, nil
				}
				return wkt.FallbackResolver().FindFileByPath(path)
			}),
		})
		if err != nil {
			t.Fatalf("BuildFileDescriptorSet(cyclic fallback message graph) failed: %v", err)
		}
		cycRes, err := Compile([]string{"clean_app.proto", "sanitized_app.proto"}, Options{
			Descriptors: midSet,
			Partial:     true,
			Resolver: source.MustNewMap(map[string][]byte{
				"clean_app.proto":     []byte("syntax = \"proto3\";\npackage app;\nimport \"mid.proto\";\nmessage CleanSurvivor { int32 a = 1; }\n"),
				"sanitized_app.proto": []byte("syntax = \"proto3\";\npackage app;\nimport \"mid.proto\";\nmessage SanitizedSurvivor { int32 a = 1; UnknownType bad = 2; }\n"),
			}),
		})
		if err != nil {
			t.Fatalf("Partial Compile(cyclic fallback message graph) failed: %v", err)
		}
		for _, p := range []string{"clean_app.proto", "sanitized_app.proto"} {
			if cf, ok := cycRes.FileByPath(p); !ok || cf.Descriptor() == nil {
				t.Fatalf("Partial Compile(cyclic fallback) missing descriptor for %s: ok=%v cf=%v", p, ok, cf)
			}
		}
	})
}

type cyclicTestFileDesc struct {
	protoreflect.FileDescriptor
	path string
	pkg  protoreflect.FullName
	msgs cyclicTestMsgList
}

func newCyclicTestFileDescriptor(path string, pkg, msgName protoreflect.Name) protoreflect.FileDescriptor {
	base, _ := wkt.Lookup("google/protobuf/empty.proto")
	f := &cyclicTestFileDesc{
		FileDescriptor: base,
		path:           path,
		pkg:            protoreflect.FullName(pkg),
	}
	m := &cyclicTestMsgDesc{
		MessageDescriptor: base.Messages().Get(0),
		parent:            f,
		name:              msgName,
		fullName:          protoreflect.FullName(pkg).Append(msgName),
	}
	f.msgs.self = m
	m.nested.self = m
	return f
}

func (f *cyclicTestFileDesc) Path() string                                  { return f.path }
func (f *cyclicTestFileDesc) Package() protoreflect.FullName                { return f.pkg }
func (f *cyclicTestFileDesc) FullName() protoreflect.FullName               { return f.pkg }
func (f *cyclicTestFileDesc) IsPlaceholder() bool                           { return false }
func (f *cyclicTestFileDesc) Messages() protoreflect.MessageDescriptors     { return &f.msgs }
func (f *cyclicTestFileDesc) Enums() protoreflect.EnumDescriptors           { return emptyTestEnums{} }
func (f *cyclicTestFileDesc) Extensions() protoreflect.ExtensionDescriptors { return emptyTestExts{} }
func (f *cyclicTestFileDesc) Services() protoreflect.ServiceDescriptors     { return emptyTestSvcs{} }
func (f *cyclicTestFileDesc) Imports() protoreflect.FileImports             { return emptyTestImports{} }

type cyclicTestMsgDesc struct {
	protoreflect.MessageDescriptor
	parent   protoreflect.FileDescriptor
	name     protoreflect.Name
	fullName protoreflect.FullName
	nested   cyclicTestMsgList
}

func (m *cyclicTestMsgDesc) ParentFile() protoreflect.FileDescriptor       { return m.parent }
func (m *cyclicTestMsgDesc) Name() protoreflect.Name                       { return m.name }
func (m *cyclicTestMsgDesc) FullName() protoreflect.FullName               { return m.fullName }
func (m *cyclicTestMsgDesc) Messages() protoreflect.MessageDescriptors     { return &m.nested }
func (m *cyclicTestMsgDesc) Enums() protoreflect.EnumDescriptors           { return emptyTestEnums{} }
func (m *cyclicTestMsgDesc) Extensions() protoreflect.ExtensionDescriptors { return emptyTestExts{} }

type cyclicTestMsgList struct {
	protoreflect.MessageDescriptors
	self *cyclicTestMsgDesc
}

func (l *cyclicTestMsgList) Len() int                               { return 1 }
func (l *cyclicTestMsgList) Get(int) protoreflect.MessageDescriptor { return l.self }
func (l *cyclicTestMsgList) ByName(n protoreflect.Name) protoreflect.MessageDescriptor {
	if n == l.self.name {
		return l.self
	}
	return nil
}

type emptyTestEnums struct{ protoreflect.EnumDescriptors }

func (emptyTestEnums) Len() int                                             { return 0 }
func (emptyTestEnums) ByName(protoreflect.Name) protoreflect.EnumDescriptor { return nil }

type emptyTestExts struct {
	protoreflect.ExtensionDescriptors
}

func (emptyTestExts) Len() int                                                  { return 0 }
func (emptyTestExts) ByName(protoreflect.Name) protoreflect.ExtensionDescriptor { return nil }

type emptyTestSvcs struct {
	protoreflect.ServiceDescriptors
}

func (emptyTestSvcs) Len() int                                                { return 0 }
func (emptyTestSvcs) ByName(protoreflect.Name) protoreflect.ServiceDescriptor { return nil }

type emptyTestImports struct{ protoreflect.FileImports }

func (emptyTestImports) Len() int { return 0 }
