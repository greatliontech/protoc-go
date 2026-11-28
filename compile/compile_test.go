package compile

import (
	"runtime"
	"testing"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/source"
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
	if !ok || invMsg.Meta().Span.IsEmpty() || invMsg.Meta().NameSpan.IsEmpty() || invMsg.Meta().Node == nil {
		t.Fatalf("Invoice descriptor missing CST SourceMeta spans or Node: %+v", invDesc)
	}
	refs := billingCF.ReferencedSymbols()
	if len(refs) < 2 {
		t.Fatalf("ReferencedSymbols = %v, want Money and Timestamp", refs)
	}

	// Cross-file duplicate extension number emits a WARNING (not an error!).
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

	// Partial mode Case 1: missing import ONLY (no broken field types in editor.proto) —
	// BOTH dep.proto AND editor.proto must materialize non-nil *descriptor.File!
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

	// Partial mode Case 2: broken dependency + healthy sibling + incomplete `package app.` + unnamed field `Inner ` inside `Outer`!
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
	if partRes2.Symbols().LookupByFullName("app..Outer") != nil || partRes2.Symbols().LookupByFullName("app.Outer") == nil {
		t.Fatalf("trailing dot on `package app.` produced corrupt symbol names: %+v", partRes2.Symbols().AllSymbols())
	}
	// Verify unnamed field `Inner ` inside `Outer` resolved `app.Outer.Inner` rather than dropping `Outer` scope!
	for _, d := range partRes2.Diagnostics() {
		if d.Code == CodeSymbolUndefined && d.File == "app.proto" {
			t.Fatalf("unnamed field `Inner ` inside Outer failed to search Outer scope: %v", d)
		}
	}

	// Partial mode Case 3: `package app.` with NO semicolon swallowing the following line —
	// both healthy.proto and app.proto still materialize non-nil *descriptor.File!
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

	// Nil *CompiledFile receiver safety!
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
