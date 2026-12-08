package compile

import (
	"runtime"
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
	_, badOuterOK := partRes2.Symbols().LookupByFullName("app..Outer")
	_, goodOuterOK := partRes2.Symbols().LookupByFullName("app.Outer")
	if badOuterOK || !goodOuterOK {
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

func TestCompileAgainstPrebuiltDescriptorSet(t *testing.T) {
	t.Parallel()

	// 1. Compile an upstream Edition 2024/2026 library (with SourceCodeInfo, real oneof,
	// ExtensionRangeOptions.declaration, custom FileOptions, and valid custom FeatureSet
	// extension) into a layered *descriptor.Set (`baseSet` -> `prebuiltSet`) so both
	// direct `FileByPath` and fallback `FindFileByPath` entries are exercised!
	upstreamRes, err := Compile([]string{"vendor/v1/reexport.proto", "vendor/v1/feat.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"common/v1/shared.proto": []byte(`edition = "2024";
package common.v1;

export message SharedTag {
  int64 code = 1;
}
`),
			"vendor/v1/base.proto": []byte(`edition = "2026";
package vendor.v1;

import "common/v1/shared.proto";
import "google/protobuf/descriptor.proto";
import "google/protobuf/timestamp.proto";

export enum Tier {
  TIER_UNSPECIFIED = 0;
  TIER_PRO = 1;
}

local message InternalSecret {
  string raw = 1;
}

export message VendorPayload {
  string id = 1;
  Tier tier = 2;
  common.v1.SharedTag shared = 3;
  google.protobuf.Timestamp created_at = 4;
  oneof item {
    string item_text = 5;
  }
  extensions 100 to 200 [
    declaration = {
      number: 100,
      full_name: ".app.v1.payload_ext",
      type: "string"
    },
    declaration = {
      number: 101,
      full_name: ".app.v1.has_item",
      type: "int32"
    }
  ];
}

extend google.protobuf.FileOptions {
  string vendor_owner = 50021;
}
`),
			"vendor/v1/reexport.proto": []byte(`edition = "2026";
package vendor.v1;
import public "vendor/v1/base.proto";
`),
			"vendor/v1/feat.proto": []byte(`edition = "2024";
package vendor.v1;
import "google/protobuf/descriptor.proto";

export message VendorFeatures {
  bool strict = 1 [
    retention = RETENTION_RUNTIME,
    targets = TARGET_TYPE_FIELD,
    targets = TARGET_TYPE_FILE,
    feature_support = { edition_introduced: EDITION_2024 },
    edition_defaults = { edition: EDITION_LEGACY, value: "false" },
    edition_defaults = { edition: EDITION_2024, value: "true" }
  ];
}

extend google.protobuf.FeatureSet {
  VendorFeatures vfeat = 9991;
}
`),
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("upstream Compile: %v", err)
	}

	rawFDS := upstreamRes.DescriptorSet()
	var sharedFDP []*descriptorpb.FileDescriptorProto
	var vendorFDPs []*descriptorpb.FileDescriptorProto
	var vendorNoFeatFDPs []*descriptorpb.FileDescriptorProto
	for _, fdp := range rawFDS.File {
		if wkt.Contains(fdp.GetName()) {
			continue
		}
		if fdp.GetName() == "vendor/v1/base.proto" {
			fdp.OptionDependency = append(fdp.OptionDependency, "stripped/source_only_opts.proto")
		}
		if fdp.GetName() == "common/v1/shared.proto" {
			sharedFDP = append(sharedFDP, fdp)
			continue
		}
		vendorFDPs = append(vendorFDPs, fdp)
		if fdp.GetName() != "vendor/v1/feat.proto" {
			vendorNoFeatFDPs = append(vendorNoFeatFDPs, proto.Clone(fdp).(*descriptorpb.FileDescriptorProto))
		}
	}

	// Build layered Fallback sets: `baseSet` holds `common/v1/shared.proto` + WKTs,
	// while `prebuiltSet` and `prebuiltNoFeatSet` resolve `common/v1/shared.proto`
	// and WKTs strictly via `Fallback` (`FindFileByPath`, not `FileByPath`)!
	baseSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{File: sharedFDP}, descriptor.BuildOptions{
		Fallback: wkt.FallbackResolver(),
	})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(baseSet): %v", err)
	}
	chainedFB := descriptor.FallbackFunc(func(p string) (protoreflect.FileDescriptor, error) {
		if fd, err := baseSet.FindFileByPath(p); err == nil {
			return fd, nil
		}
		return wkt.FallbackResolver().FindFileByPath(p)
	})
	prebuiltSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{File: vendorFDPs}, descriptor.BuildOptions{
		Fallback: chainedFB,
	})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(prebuiltSet): %v", err)
	}
	prebuiltNoFeatSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{File: vendorNoFeatFDPs}, descriptor.BuildOptions{
		Fallback: chainedFB,
	})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(prebuiltNoFeatSet): %v", err)
	}

	// 2a. Verify `IncludeStandardImports: false` + `canReuseBuilt == true` (`len(customFeatureExts) == 0`)
	// resolves layered fallback imports (`common/v1/shared.proto` and WKTs) via `FindFileByPath`
	// AND strips `SourceCodeInfo` without mutating caller's `prebuiltNoFeatSet`!
	noStdRes, err := Compile([]string{"app/v1/light.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"app/v1/light.proto": []byte(`edition = "2026";
package app.v1;
import "vendor/v1/reexport.proto";
option (vendor.v1.vendor_owner) = "core-team";
export message Light {
  vendor.v1.VendorPayload payload = 1;
}
`),
		}),
		Descriptors:            prebuiltNoFeatSet,
		IncludeStandardImports: false,
		IncludeImports:         true,
		IncludeSourceInfo:      false,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("Compile with IncludeStandardImports=false against layered prebuiltNoFeatSet failed: %v", err)
	}
	origBaseDF, _ := prebuiltNoFeatSet.FileByPath("vendor/v1/base.proto")
	if origBaseDF.SourceLocations().Len() == 0 {
		t.Fatal("Compile(IncludeSourceInfo=false) mutated caller prebuiltNoFeatSet SourceLocations!")
	}
	compiledBaseCF, _ := noStdRes.FileByPath("vendor/v1/base.proto")
	if compiledBaseCF.SourceProto().GetSourceCodeInfo() != nil {
		t.Fatal("expected IncludeSourceInfo=false to omit SourceCodeInfo on emitted prebuilt SourceProto")
	}

	// 2b. Compile downstream .proto sources with valid custom FeatureSet extension (`len(customFeatureExts) > 0`,
	// exercising both inherited `true` on `default_file.proto` and overridden `false` on `consumer.proto`)
	// plus overriding `common/v1/shared.proto` via `Resolver`!
	downstreamRes, err := Compile([]string{"app/v1/consumer.proto", "app/v1/default_feat.proto", "vendor/v1/reexport.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"common/v1/shared.proto": []byte(`edition = "2024";
package common.v1;

export message SharedTag {
  int64 code = 1;
}
`),
			"app/v1/consumer.proto": []byte(`edition = "2026";
package app.v1;

import "common/v1/shared.proto";
import "vendor/v1/reexport.proto";
import option "vendor/v1/feat.proto";

option (vendor.v1.vendor_owner) = "billing-team";
option features.(vendor.v1.vfeat).strict = false;

extend vendor.v1.VendorPayload {
  string payload_ext = 100;
}

export message Consumer {
  vendor.v1.VendorPayload payload = 1;
  vendor.v1.Tier tier = 2;
  common.v1.SharedTag shared = 3;
}
`),
			"app/v1/default_feat.proto": []byte(`edition = "2026";
package app.v1;
import option "vendor/v1/feat.proto";
export message UsesDefaultFeat {
  string id = 1;
}
`),
		}),
		Descriptors:            prebuiltSet,
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("downstream Compile against prebuiltSet failed: %v", err)
	}

	consDF, ok := downstreamRes.Set().FileByPath("app/v1/consumer.proto")
	if !ok {
		t.Fatal("missing app/v1/consumer.proto in downstream Result.Set()")
	}
	defFeatDF, ok := downstreamRes.Set().FileByPath("app/v1/default_feat.proto")
	if !ok {
		t.Fatal("missing app/v1/default_feat.proto in downstream Result.Set()")
	}
	baseDF, ok := downstreamRes.Set().FileByPath("vendor/v1/base.proto")
	if !ok {
		t.Fatal("missing vendor/v1/base.proto in downstream Result.Set()")
	}
	consSharedMD := consDF.Messages().ByName("Consumer").Fields().ByName("shared").Message()
	baseSharedMD := baseDF.Messages().ByName("VendorPayload").Fields().ByName("shared").Message()
	if consSharedMD != baseSharedMD {
		t.Fatalf("canonical pointer identity broken between .proto and rebuilt prebuilt descriptor: %p != %p", consSharedMD, baseSharedMD)
	}

	// Verify decoded custom FileOptions (`vendor_owner`) AND custom FeatureSet (`vfeat.strict` inherited=true vs overridden=false)!
	ownerXT, err := downstreamRes.Set().Types().FindExtensionByName("vendor.v1.vendor_owner")
	if err != nil {
		t.Fatalf("FindExtensionByName(vendor.v1.vendor_owner): %v", err)
	}
	if gotOwner := consDF.Options().ProtoReflect().Get(ownerXT.TypeDescriptor()).String(); gotOwner != "billing-team" {
		t.Fatalf("decoded (vendor.v1.vendor_owner) = %q, want \"billing-team\"", gotOwner)
	}
	vfeatXT, err := downstreamRes.Set().Types().FindExtensionByName("vendor.v1.vfeat")
	if err != nil {
		t.Fatalf("FindExtensionByName(vendor.v1.vfeat): %v", err)
	}
	strictFD := vfeatXT.TypeDescriptor().Message().Fields().ByName("strict")
	if gotOverridden := consDF.ResolvedFeatures().ProtoReflect().Get(vfeatXT.TypeDescriptor()).Message().Get(strictFD).Bool(); gotOverridden {
		t.Fatalf("expected overridden vfeat.strict = false on consumer.proto, got true")
	}
	if gotInherited := defFeatDF.ResolvedFeatures().ProtoReflect().Get(vfeatXT.TypeDescriptor()).Message().Get(strictFD).Bool(); !gotInherited {
		t.Fatalf("expected inherited EDITION_2024 default vfeat.strict = true on default_feat.proto, got false")
	}

	// 2c. Verify `Partial: true` mode preserves canonical pointer identity when `common/v1/shared.proto`
	// is overridden with an incomplete in-editor buffer!
	partRes, err := Compile([]string{"app/v1/consumer.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"common/v1/shared.proto": []byte(`edition = "2024";
package common.v1;
export message SharedTag {
  int64 code = 1;
  string
}
`),
			"app/v1/consumer.proto": []byte(`edition = "2026";
package app.v1;
import "common/v1/shared.proto";
import "vendor/v1/reexport.proto";
export message Consumer {
  vendor.v1.VendorPayload payload = 1;
  common.v1.SharedTag shared = 2;
}
`),
		}),
		Descriptors:            prebuiltNoFeatSet,
		IncludeStandardImports: true,
		IncludeSourceInfo:      true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile failed: %v", err)
	}
	partSharedDF, _ := partRes.Set().FileByPath("common/v1/shared.proto")
	partConsDF, _ := partRes.Set().FileByPath("app/v1/consumer.proto")
	partBaseDF, _ := partRes.Set().FileByPath("vendor/v1/base.proto")
	if partSharedDF == nil || partConsDF == nil || partBaseDF == nil {
		t.Fatalf("Partial Compile missing descriptors: shared=%v cons=%v base=%v", partSharedDF, partConsDF, partBaseDF)
	}
	partSharedMD := partSharedDF.Messages().ByName("SharedTag")
	if p1, p2 := partConsDF.Messages().ByName("Consumer").Fields().ByName("shared").Message(), partBaseDF.Messages().ByName("VendorPayload").Fields().ByName("shared").Message(); partSharedMD == nil || p1 != partSharedMD || p2 != partSharedMD {
		t.Fatalf("Partial mode broke canonical pointer identity across prebuilt rebuild: shared=%p cons=%p base=%p", partSharedMD, p1, p2)
	}

	// 3. Cross-file Edition 2026 `local` visibility, extension declaration type, and `STYLE2026`
	// `has_<oneof>` accessor collision checks MUST enforce against prebuilt descriptors!
	_, visErr := Compile([]string{"app/v1/bad_local.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"app/v1/bad_local.proto": []byte(`edition = "2026";
package app.v1;
import "vendor/v1/base.proto";
export message Bad {
  vendor.v1.InternalSecret leaked = 1;
}
`),
		}),
		Descriptors:            prebuiltSet,
		IncludeStandardImports: true,
	})
	if visErr == nil || !strings.Contains(visErr.Error(), "InternalSecret") {
		t.Fatalf("expected local visibility rejection against prebuilt descriptor, got %v", visErr)
	}

	_, declErr := Compile([]string{"app/v1/bad_ext.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"app/v1/bad_ext.proto": []byte(`edition = "2026";
package app.v1;
import "vendor/v1/base.proto";
extend vendor.v1.VendorPayload {
  int32 payload_ext = 100;
}
`),
		}),
		Descriptors:            prebuiltSet,
		IncludeStandardImports: true,
	})
	if declErr == nil || !strings.Contains(declErr.Error(), "expected to be type") {
		t.Fatalf("expected extension declaration type rejection against prebuilt descriptor, got %v", declErr)
	}

	_, oneofCollErr := Compile([]string{"app/v1/bad_oneof_ext.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"app/v1/bad_oneof_ext.proto": []byte(`edition = "2026";
package app.v1;
import "vendor/v1/base.proto";
extend vendor.v1.VendorPayload {
  int32 has_item = 101;
}
`),
		}),
		Descriptors:            prebuiltSet,
		IncludeStandardImports: true,
	})
	if oneofCollErr == nil || !strings.Contains(oneofCollErr.Error(), "has_item") {
		t.Fatalf("expected STYLE2026 oneof accessor collision rejection against prebuilt extendee, got %v", oneofCollErr)
	}

	// 4. `AllowUnstable: false` MUST reject an `EDITION_UNSTABLE` prebuilt descriptor even on `canReuse == true`!
	unstableEd := descriptorpb.Edition_EDITION_UNSTABLE
	unstableSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:    proto.String("unstable/v1/u.proto"),
			Package: proto.String("unstable.v1"),
			Syntax:  proto.String("editions"),
			Edition: &unstableEd,
		}},
	}, descriptor.BuildOptions{AllowUnstable: true})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(unstableSet): %v", err)
	}
	if _, uErr := Compile([]string{"unstable/v1/u.proto"}, Options{
		Descriptors:   unstableSet,
		AllowUnstable: false,
	}); uErr == nil || !strings.Contains(uErr.Error(), "UNSTABLE") {
		t.Fatalf("expected AllowUnstable=false to reject EDITION_UNSTABLE prebuilt descriptor, got %v", uErr)
	}

	// 5. Duplicate symbol collision in `Partial: true` mode between `.proto` (`export message Dup`) and
	// prebuilt (`local message Dup`) MUST NOT overwrite `cs.msgsByFull` with the unimported prebuilt symbol!
	localVis := descriptorpb.SymbolVisibility_VISIBILITY_LOCAL
	ed2026 := descriptorpb.Edition_EDITION_2026
	dupPrebuiltSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:    proto.String("prebuilt/dup.proto"),
			Package: proto.String("dup.v1"),
			Syntax:  proto.String("editions"),
			Edition: &ed2026,
			MessageType: []*descriptorpb.DescriptorProto{{
				Name:       proto.String("Dup"),
				Visibility: &localVis,
			}},
		}},
	}, descriptor.DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(dupPrebuiltSet): %v", err)
	}
	dupPartRes, err := Compile([]string{"src/a.proto", "src/c.proto", "prebuilt/dup.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"src/a.proto": []byte("edition = \"2026\";\npackage dup.v1;\nexport message Dup {}\n"),
			"src/c.proto": []byte("edition = \"2026\";\npackage consumer.v1;\nimport \"src/a.proto\";\nexport message Use { dup.v1.Dup d = 1; }\n"),
		}),
		Descriptors: dupPrebuiltSet,
		Partial:     true,
	})
	if err != nil {
		t.Fatalf("Partial Compile(dup): %v", err)
	}
	for _, d := range dupPartRes.Diagnostics() {
		if d.File == "src/c.proto" {
			t.Fatalf("unexpected false visibility diagnostic on src/c.proto from colliding prebuilt symbol: %v", d)
		}
	}

	// 5b. Cyclic Resolver override (`cyc/a.proto -> cyc/b.proto (prebuilt) -> cyc/a.proto`) in `Partial: true`
	// MUST NOT leak shadowed prebuilt `cyc/a.proto` into `Result.Set()` via `buildFallbackResolver`, and
	// colliding extension `FullName`s across `.proto` (first) and prebuilt (second) MUST NOT emit a
	// self-colliding `CodeExtensionDuplicate` warning!
	cycUpstream, err := Compile([]string{"cyc/b.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"cyc/a.proto": []byte("syntax = \"proto2\";\npackage cyc;\nmessage A { optional int32 x = 1; extensions 100 to 199; }\n"),
			"cyc/b.proto": []byte("syntax = \"proto2\";\npackage cyc;\nimport \"cyc/a.proto\";\nmessage B { optional A a = 1; }\nextend A { optional int32 dup_ext = 100; }\n"),
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
	})
	if err != nil {
		t.Fatalf("Compile(cycUpstream): %v", err)
	}
	cycPartRes, err := Compile([]string{"cyc/a.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"cyc/a.proto": []byte("syntax = \"proto2\";\npackage cyc;\nimport \"cyc/b.proto\";\nmessage A { optional int32 x = 1; optional int32 y = 2; extensions 100 to 199; }\n"),
		}),
		Descriptors:            cycUpstream.Set(),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile(cycPartRes): %v", err)
	}
	byPathA, _ := cycPartRes.Set().FileByPath("cyc/a.proto")
	findByPathA, _ := cycPartRes.Set().FindFileByPath("cyc/a.proto")
	if byPathA == nil || findByPathA != byPathA {
		t.Fatalf("cyclic Resolver override leaked shadowed prebuilt file into Set(): byPath=%p findByPath=%p", byPathA, findByPathA)
	}
	if byPathA.Messages().ByName("A").Fields().ByName("y") == nil {
		t.Fatal("expected overridden A.y in cycPartRes.Set()")
	}

	extCollRes, err := Compile([]string{"cyc/ext_first.proto", "cyc/b.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"cyc/ext_first.proto": []byte("syntax = \"proto2\";\npackage cyc;\nimport \"cyc/a.proto\";\nextend A { optional int32 dup_ext = 100; }\n"),
		}),
		Descriptors:            cycUpstream.Set(),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile(extCollRes): %v", err)
	}
	for _, d := range extCollRes.Diagnostics() {
		if d.Code == CodeExtensionDuplicate {
			t.Fatalf("unexpected spurious CodeExtensionDuplicate on duplicate extension symbol: %v", d)
		}
	}

	// 6. Incompatible Resolver override breaking a symbol depended on by a prebuilt file MUST fail!
	_, brokenErr := Compile([]string{"app/v1/consumer.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"common/v1/shared.proto": []byte(`edition = "2024";
package common.v1;
export message RenamedAway {}
`),
			"app/v1/consumer.proto": []byte(`edition = "2026";
package app.v1;
import "vendor/v1/reexport.proto";
export message Consumer {
  vendor.v1.VendorPayload payload = 1;
}
`),
		}),
		Descriptors:            prebuiltSet,
		IncludeStandardImports: true,
	})
	if brokenErr == nil {
		t.Fatal("expected incompatible Resolver override of prebuilt dependency to fail")
	}
}

func TestPartialModeSanitizeAvoidsMaxFieldCollisionAndPreservesMessageSetExtension(t *testing.T) {
	t.Parallel()

	res, err := Compile([]string{"partial_edge.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"partial_edge.proto": []byte(`syntax = "proto2";
package edge;
message M {
  optional int32 max_field = 536870911;
  optional int32 bad_zero = 0;
  optional MissingType broken_ref = 2;
  extensions 100 to max;
}
message ExtHolder {
  extend M {
    optional int32 nested_bad = 0;
  }
}
extend M {
  optional int32 top_max_ext = 536870911;
}
message MS {
  option message_set_wire_format = true;
  extensions 4 to max;
}
message Payload {
  optional int32 v = 1;
}
extend MS {
  optional Payload high_ext = 600000000;
}
`),
		}),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile error: %v", err)
	}
	cf := res.DirectFiles()[0]
	fd := cf.Descriptor()
	if fd == nil {
		t.Fatal("expected Partial mode to produce non-nil Descriptor() despite maxNormalFieldNumber collision")
	}
	mDesc := fd.Messages().ByName("M")
	if mDesc == nil {
		t.Fatal("missing message M in partial descriptor")
	}
	if mDesc.Fields().ByName("max_field").Number() != 536870911 {
		t.Fatalf("max_field number = %d, want 536870911", mDesc.Fields().ByName("max_field").Number())
	}
	if mDesc.Fields().ByName("bad_zero").Number() == 536870911 {
		t.Fatalf("bad_zero synthetic number collided with 536870911")
	}
	if nestedExt := fd.Messages().ByName("ExtHolder").Extensions().ByName("nested_bad"); nestedExt == nil || nestedExt.Number() == 536870911 {
		t.Fatalf("nested_bad extension collided with top_max_ext 536870911: %v", nestedExt)
	}
	if topExt := fd.Extensions().ByName("top_max_ext"); topExt == nil || topExt.Number() != 536870911 {
		t.Fatalf("top_max_ext = %v, want 536870911", topExt)
	}
	extDesc := fd.Extensions().ByName("high_ext")
	if extDesc == nil || extDesc.Number() != 600000000 {
		t.Fatalf("MessageSet extension high_ext = %v (num=%v), want 600000000", extDesc, func() any {
			if extDesc == nil {
				return nil
			}
			return extDesc.Number()
		}())
	}

	// Dedicated test where nested_bad is the VERY FIRST invalid tag sanitized (so nextSynNum
	// starts at 536870911) and must not collide with the file-level top_max_ext = 536870911.
	extOnlyRes, err := Compile([]string{"ext_order.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ext_order.proto": []byte(`syntax = "proto2";
package extorder;
message ExtHolder {
  extend Target {
    optional int32 nested_bad = 0;
  }
}
message Target {
  extensions 100 to max;
}
extend Target {
  optional int32 top_max_ext = 536870911;
}
`),
		}),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile(ext_order.proto): %v", err)
	}
	extOnlyFD := extOnlyRes.DirectFiles()[0].Descriptor()
	if extOnlyFD == nil {
		t.Fatal("expected non-nil partial Descriptor() when nested_bad is sanitized before top_max_ext")
	}
	if nb := extOnlyFD.Messages().ByName("ExtHolder").Extensions().ByName("nested_bad"); nb == nil || nb.Number() == 536870911 {
		t.Fatalf("nested_bad collided with file-level top_max_ext=536870911: %v", nb)
	}
	if tm := extOnlyFD.Extensions().ByName("top_max_ext"); tm == nil || tm.Number() != 536870911 {
		t.Fatalf("top_max_ext = %v, want 536870911", tm)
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

func TestPrebuiltDescriptorAtWKTPathNotOverwrittenByCanonicalBundle(t *testing.T) {
	t.Parallel()

	// Build a custom prebuilt descriptor set containing a non-standard file at a WKT path.
	customTSRes, err := Compile([]string{"google/protobuf/timestamp.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"google/protobuf/timestamp.proto": []byte(`edition = "2024";
package google.protobuf;
export message Timestamp {
  int64 custom_epoch_millis = 42;
}
`),
		}),
		IncludeStandardImports: false,
		IncludeImports:         true,
		IncludeSourceInfo:      false,
	})
	if err != nil {
		t.Fatalf("Compile(custom timestamp): %v", err)
	}

	appRes, err := Compile([]string{"acme/app.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/app.proto": []byte(`edition = "2024";
package acme;
import "google/protobuf/timestamp.proto";
export message Event {
  google.protobuf.Timestamp at = 1;
}
`),
		}),
		Descriptors:            customTSRes.Set(),
		IncludeStandardImports: false,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
	})
	if err != nil {
		t.Fatalf("Compile(app against prebuilt WKT path): %v", err)
	}

	tsCF, ok := appRes.FileByPath("google/protobuf/timestamp.proto")
	if !ok || tsCF == nil {
		t.Fatalf("missing google/protobuf/timestamp.proto in result")
	}
	checkFDP := func(label string, fdp *descriptorpb.FileDescriptorProto) {
		t.Helper()
		if fdp == nil {
			t.Fatalf("%s: nil FileDescriptorProto", label)
		}
		if fdp.GetEdition() != descriptorpb.Edition_EDITION_2024 {
			t.Fatalf("%s: edition = %v, want EDITION_2024 (canonical WKT overwrote prebuilt)", label, fdp.GetEdition())
		}
		if len(fdp.GetMessageType()) != 1 || len(fdp.GetMessageType()[0].GetField()) != 1 ||
			fdp.GetMessageType()[0].GetField()[0].GetName() != "custom_epoch_millis" {
			t.Fatalf("%s: unexpected Timestamp fields %v (canonical WKT overwrote prebuilt)", label, fdp.GetMessageType())
		}
		if fdp.GetSourceCodeInfo() != nil {
			t.Fatalf("%s: unexpected SourceCodeInfo from built-in WKT bundle", label)
		}
	}
	checkFDP("SourceProto", tsCF.SourceProto())
	checkFDP("RuntimeProto", tsCF.RuntimeProto())
	for _, fdp := range appRes.DescriptorSet().GetFile() {
		if fdp.GetName() == "google/protobuf/timestamp.proto" {
			checkFDP("DescriptorSet", fdp)
		}
	}
}
