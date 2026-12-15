package compile

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func TestCompileAgainstPrebuiltDescriptorSet(t *testing.T) {
	t.Parallel()

	// 1. Compile an upstream Edition 2024/2026 library (with SourceCodeInfo, real oneof,
	// ExtensionRangeOptions.declaration, custom FileOptions, and valid custom FeatureSet
	// extension) into a layered *descriptor.Set (`baseSet` -> `prebuiltSet`) so both
	// direct `FileByPath` and fallback `FindFileByPath` entries are exercised.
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
	// and WKTs strictly via `Fallback` (`FindFileByPath`, not `FileByPath`).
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
	// and strips `SourceCodeInfo` without mutating caller's `prebuiltNoFeatSet`.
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
		t.Fatal("Compile(IncludeSourceInfo=false) mutated caller prebuiltNoFeatSet SourceLocations")
	}
	compiledBaseCF, _ := noStdRes.FileByPath("vendor/v1/base.proto")
	if compiledBaseCF.SourceProto().GetSourceCodeInfo() != nil {
		t.Fatal("expected IncludeSourceInfo=false to omit SourceCodeInfo on emitted prebuilt SourceProto")
	}

	// 2b. Compile downstream .proto sources with valid custom FeatureSet extension
	// plus overriding `common/v1/shared.proto` via `Resolver`.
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

	// Verify decoded custom FileOptions (`vendor_owner`) and custom FeatureSet (`vfeat.strict` inherited=true vs overridden=false).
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
	// is overridden with an incomplete in-editor buffer.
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
	// `has_<oneof>` accessor collision checks must enforce against prebuilt descriptors.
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

	// 4. `AllowUnstable: false` must reject an `EDITION_UNSTABLE` prebuilt descriptor even on `canReuse == true`.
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
	// prebuilt (`local message Dup`) must not overwrite `cs.msgsByFull` with the unimported prebuilt symbol.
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
	// must not leak shadowed prebuilt `cyc/a.proto` into `Result.Set()` via `buildFallbackResolver`, and
	// colliding extension `FullName`s across `.proto` (first) and prebuilt (second) must not emit a
	// self-colliding `CodeExtensionDuplicate` warning.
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

	// 6. Incompatible Resolver override breaking a symbol depended on by a prebuilt file must fail.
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

	// Dedicated test where nested_bad is the first invalid tag sanitized (so nextSynNum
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

func TestPartialModeAlwaysMaterializesDescriptorAndPreservesSourceMetaRapid(t *testing.T) {
	t.Parallel()

	// Prebuilt descriptor defining `p.PrebuiltCollide` to test cross-file prebuilt vs unimported .proto collision.
	ed2024 := descriptorpb.Edition_EDITION_2024
	expVis := descriptorpb.SymbolVisibility_VISIBILITY_EXPORT
	prebuiltSet, err := descriptor.BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:    proto.String("pre/collide.proto"),
			Package: proto.String("p"),
			Syntax:  proto.String("editions"),
			Edition: &ed2024,
			MessageType: []*descriptorpb.DescriptorProto{
				{
					Name:       proto.String("PrebuiltCollide"),
					Visibility: &expVis,
				},
				{
					Name:       proto.String("PrebuiltKeep"),
					Visibility: &expVis,
				},
			},
		}},
	}, descriptor.DefaultBuildOptions())
	if err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		pkgVsSymConflict := rapid.Bool().Draw(rt, "pkgVsSymConflict")
		synEnumConflict := rapid.Bool().Draw(rt, "synEnumConflict")
		prebuiltConflict := rapid.Bool().Draw(rt, "prebuiltConflict")
		collideWKTNamespace := rapid.Bool().Draw(rt, "collideWKTNamespace")
		unsupportedEditionIdx := rapid.IntRange(0, 4).Draw(rt, "unsupportedEditionIdx")
		mapVsEnumConflict := rapid.Bool().Draw(rt, "mapVsEnumConflict")
		explicitMapEntry := rapid.Bool().Draw(rt, "explicitMapEntry")
		implicitDefault := rapid.Bool().Draw(rt, "implicitDefault")
		prunedPublicWeak := rapid.Bool().Draw(rt, "prunedPublicWeak")
		leadingDupMsg := rapid.Bool().Draw(rt, "leadingDupMsg")
		leadingDupEnum := rapid.Bool().Draw(rt, "leadingDupEnum")
		leadingDupField := rapid.Bool().Draw(rt, "leadingDupField")
		leadingDupSvc := rapid.Bool().Draw(rt, "leadingDupSvc")

		files := make(map[string][]byte, 8)
		var entries []string

		if collideWKTNamespace {
			files["a_wkt_clash.proto"] = []byte("syntax = \"proto3\";\npackage google;\nmessage protobuf {}\n")
			files["b_wkt_good.proto"] = []byte("syntax = \"proto3\";\npackage app.wkt;\nimport \"google/protobuf/timestamp.proto\";\nmessage Event { google.protobuf.Timestamp at = 1; }\n")
			entries = append(entries, "a_wkt_clash.proto", "b_wkt_good.proto")
			if rapid.Bool().Draw(rt, "directEntryWKT") {
				entries = append(entries, "google/protobuf/timestamp.proto")
			}
		}
		if unsupportedEditionIdx > 0 {
			badEd := []string{"", "UNSTABLE", "99997_TEST_ONLY", "99998_TEST_ONLY", "2022"}[unsupportedEditionIdx]
			files["unsup_ed.proto"] = []byte("edition = \"" + badEd + "\";\npackage p.unsup;\n// Doc on UnsupMsg.\nmessage UnsupMsg { int32 id = 1; }\n")
			entries = append(entries, "unsup_ed.proto")
		}
		if pkgVsSymConflict {
			files["pkg_sym_a.proto"] = []byte("edition = \"2024\";\npackage foo;\nexport message bar { int32 id = 1; }\n")
			files["pkg_sym_c.proto"] = []byte("edition = \"2024\";\npackage foo.bar_0.Baz;\nexport message Leaf { int32 id = 1; }\n")
			files["pkg_sym_b.proto"] = []byte("edition = \"2024\";\npackage foo.bar;\nimport \"pkg_sym_a.proto\";\nimport \"pkg_sym_c.proto\";\n// Doc for Baz.\nexport message Baz { Baz self = 1; }\n// Doc for KeepAfterClash.\nexport message KeepAfterClash { int32 ok = 1; }\n")
			entries = append(entries, "pkg_sym_a.proto", "pkg_sym_c.proto", "pkg_sym_b.proto")
		}
		if synEnumConflict {
			files["syn_pkg.proto"] = []byte("edition = \"2024\";\npackage synp.UNKNOWN_E_0;\nexport message NestedPkgMsg {}\n")
			files["syn_a.proto"] = []byte("edition = \"2024\";\npackage synp;\nimport \"syn_pkg.proto\";\nexport message UNKNOWN_E {}\nexport enum E {}\n")
			files["syn_b.proto"] = []byte("edition = \"2024\";\npackage synp;\nimport \"syn_a.proto\";\nexport enum E {}\n// Doc for SynSurvivor.\nexport message SynSurvivor { int32 ok = 1; }\n")
			entries = append(entries, "syn_pkg.proto", "syn_a.proto", "syn_b.proto")
		}
		if prebuiltConflict {
			files["unimp_col.proto"] = []byte("edition = \"2024\";\npackage p;\nexport message PrebuiltCollide { int32 local_id = 1; }\n")
			files["use_pre.proto"] = []byte("edition = \"2024\";\npackage consumer;\nimport \"pre/collide.proto\";\n// Doc for UsePre.\nexport message UsePre { p.PrebuiltKeep k = 1; int32 bad = -1; }\n")
			entries = append(entries, "unimp_col.proto", "use_pre.proto")
		}
		if prunedPublicWeak {
			files["valid_pub.proto"] = []byte("edition = \"2024\";\npackage p.pub;\nexport message PubMsg {}\n")
			files["valid_weak.proto"] = []byte("syntax = \"proto2\";\npackage p.wk;\nmessage WeakMsg {}\n")
		}

		var mainBuf strings.Builder
		mainBuf.WriteString("edition = \"2024\";\npackage p.main;\n")
		if prunedPublicWeak {
			mainBuf.WriteString("import public \"missing_pub.proto\";\nimport public \"valid_pub.proto\";\nimport option \"missing_opt.proto\";\n")
		}
		if leadingDupEnum {
			mainBuf.WriteString("export message EnumClash {}\n// Wrong doc on duplicate EnumClash.\nexport enum EnumClash { EC_ZERO = 0; }\n")
		}
		mainBuf.WriteString("// Right doc on KeepEnum.\nexport enum KeepEnum {\n  KEEP_ZERO = 0;\n  // Wrong doc on duplicate val.\n  KEEP_ZERO = 1;\n  // Right doc on KEEP_ONE.\n  KEEP_ONE = 2;\n}\n")
		if leadingDupMsg {
			mainBuf.WriteString("export enum Dup { DUP_ZERO = 0; }\n// Wrong doc on duplicate Dup message.\nexport message Dup { int32 wrong = 1; }\n")
		}
		if explicitMapEntry {
			mainBuf.WriteString("export message BadMapEntry { option map_entry = true; int32 only_one = 1; }\n")
		}
		mainBuf.WriteString("// Right doc on Survivor.\nexport message Survivor {\n")
		if mapVsEnumConflict {
			mainBuf.WriteString("  export enum MEntry { M_ZERO = 0; }\n  map<string, int32> m = 1;\n")
		}
		if implicitDefault {
			mainBuf.WriteString("  int32 imp_def = 2 [features.field_presence = IMPLICIT, default = 42];\n")
		}
		if leadingDupField {
			mainBuf.WriteString("  oneof dup_slot { int32 slot_a = 3; }\n  // Wrong doc on duplicate field dup_slot.\n  int32 dup_slot = 4;\n")
		}
		mainBuf.WriteString("  // Right doc on right_field.\n  int32 right_field = 5;\n}\n")
		if leadingDupSvc {
			mainBuf.WriteString("export message SvcClash {}\n// Wrong doc on duplicate SvcClash.\nservice SvcClash { rpc Ping(Survivor) returns (Survivor); }\n")
		}
		mainBuf.WriteString("// Right doc on KeepSvc.\nservice KeepSvc {\n  rpc CallA(Survivor) returns (Survivor);\n  // Wrong doc on duplicate CallA.\n  rpc CallA(Survivor) returns (Survivor);\n  // Right doc on CallB.\n  rpc CallB(Survivor) returns (Survivor);\n}\n")

		files["main.proto"] = []byte(mainBuf.String())
		entries = append(entries, "main.proto")

		var descOpt *descriptor.Set
		if prebuiltConflict {
			descOpt = prebuiltSet
		}
		res, cErr := Compile(entries, Options{
			Resolver:               source.MustNewMap(files),
			Descriptors:            descOpt,
			IncludeStandardImports: true,
			IncludeImports:         true,
			IncludeSourceInfo:      true,
			Partial:                true,
		})
		if cErr != nil {
			rt.Fatalf("Partial Compile returned unexpected error: %v", cErr)
		}

		for _, ep := range entries {
			cf, ok := res.FileByPath(ep)
			if !ok || cf == nil || cf.Descriptor() == nil {
				rt.Fatalf("Partial Compile failed to materialize non-nil *descriptor.File for %s (diags=%v)", ep, res.Diagnostics())
			}
			rawSrc := files[ep]
			if len(rawSrc) == 0 {
				rawSrc, _ = wkt.Resolver().Open(ep)
			}
			df := cf.Descriptor()
			checkSpan := func(d protoreflect.Descriptor, meta descriptor.SourceMeta) {
				if meta.NameSpan.IsEmpty() {
					return
				}
				if meta.NameSpan.Start < 0 || meta.NameSpan.End > len(rawSrc) || meta.NameSpan.Start >= meta.NameSpan.End {
					rt.Fatalf("%s (%s): out-of-bounds NameSpan %v (len=%d)", ep, d.FullName(), meta.NameSpan, len(rawSrc))
				}
				gotName := string(rawSrc[meta.NameSpan.Start:meta.NameSpan.End])
				if gotName != string(d.Name()) {
					rt.Fatalf("%s (%s): shifted SourceMeta NameSpan %v -> %q, want %q", ep, d.FullName(), meta.NameSpan, gotName, d.Name())
				}
			}
			for i := 0; i < df.Enums().Len(); i++ {
				ed := df.Enums().Get(i).(*descriptor.Enum)
				checkSpan(ed, ed.Meta())
				for j := 0; j < ed.Values().Len(); j++ {
					ev := ed.Values().Get(j).(*descriptor.EnumValue)
					checkSpan(ev, ev.Meta())
				}
			}
			var walkMsg func(md *descriptor.Message)
			walkMsg = func(md *descriptor.Message) {
				if !md.IsMapEntry() {
					checkSpan(md, md.Meta())
				}
				for j := 0; j < md.Fields().Len(); j++ {
					fld := md.Fields().Get(j).(*descriptor.Field)
					if !md.IsMapEntry() {
						checkSpan(fld, fld.Meta())
					}
				}
				for j := 0; j < md.Oneofs().Len(); j++ {
					od := md.Oneofs().Get(j).(*descriptor.Oneof)
					checkSpan(od, od.Meta())
				}
				for j := 0; j < md.Enums().Len(); j++ {
					ned := md.Enums().Get(j).(*descriptor.Enum)
					checkSpan(ned, ned.Meta())
				}
				for j := 0; j < md.Messages().Len(); j++ {
					walkMsg(md.Messages().Get(j).(*descriptor.Message))
				}
			}
			for i := 0; i < df.Messages().Len(); i++ {
				walkMsg(df.Messages().Get(i).(*descriptor.Message))
			}
			for i := 0; i < df.Services().Len(); i++ {
				sd := df.Services().Get(i).(*descriptor.Service)
				checkSpan(sd, sd.Meta())
				for j := 0; j < sd.Methods().Len(); j++ {
					mt := sd.Methods().Get(j).(*descriptor.Method)
					checkSpan(mt, mt.Meta())
				}
			}
		}

		mainDF := res.byPath["main.proto"].Descriptor()
		surv := mainDF.Messages().ByName("Survivor")
		if surv == nil {
			rt.Fatalf("Survivor missing from main.proto descriptor")
		}
		survLoc := mainDF.SourceLocations().ByDescriptor(surv)
		if !strings.Contains(survLoc.LeadingComments, "Right doc on Survivor") || strings.Contains(survLoc.LeadingComments, "Wrong doc") {
			rt.Fatalf("Survivor LeadingComments shifted: %q", survLoc.LeadingComments)
		}
		rf := surv.Fields().ByName("right_field")
		if rf == nil {
			rt.Fatalf("right_field missing from Survivor")
		}
		rfLoc := mainDF.SourceLocations().ByDescriptor(rf)
		if !strings.Contains(rfLoc.LeadingComments, "Right doc on right_field") || strings.Contains(rfLoc.LeadingComments, "Wrong doc") {
			rt.Fatalf("right_field LeadingComments shifted: %q", rfLoc.LeadingComments)
		}
		keepEnum := mainDF.Enums().ByName("KeepEnum")
		if keepEnum == nil || !strings.Contains(mainDF.SourceLocations().ByDescriptor(keepEnum).LeadingComments, "Right doc on KeepEnum") {
			rt.Fatalf("KeepEnum LeadingComments shifted")
		}
		keepOne := keepEnum.Values().ByName("KEEP_ONE")
		if keepOne == nil || !strings.Contains(mainDF.SourceLocations().ByDescriptor(keepOne).LeadingComments, "Right doc on KEEP_ONE") {
			rt.Fatalf("KEEP_ONE LeadingComments shifted")
		}
		keepSvc := mainDF.Services().ByName("KeepSvc")
		if keepSvc == nil || !strings.Contains(mainDF.SourceLocations().ByDescriptor(keepSvc).LeadingComments, "Right doc on KeepSvc") {
			rt.Fatalf("KeepSvc LeadingComments shifted")
		}
		callB := keepSvc.Methods().ByName("CallB")
		if callB == nil || !strings.Contains(mainDF.SourceLocations().ByDescriptor(callB).LeadingComments, "Right doc on CallB") {
			rt.Fatalf("CallB LeadingComments shifted")
		}
		if pkgVsSymConflict {
			pkgBDF := res.byPath["pkg_sym_b.proto"].Descriptor()
			if pkgBDF.Package() != "foo.bar" {
				rt.Fatalf("pkg_sym_b.proto Package() = %q, want authored \"foo.bar\"", pkgBDF.Package())
			}
			if d, fErr := res.Set().FindDescriptorByName("foo.bar.KeepAfterClash"); fErr != nil || d == nil {
				rt.Fatalf("FindDescriptorByName(foo.bar.KeepAfterClash) = (%v, %v), want MessageDescriptor", d, fErr)
			}
		}
		if synEnumConflict {
			d, fErr := res.Set().FindDescriptorByName("synp.UNKNOWN_E")
			if fErr != nil {
				rt.Fatalf("FindDescriptorByName(synp.UNKNOWN_E): %v", fErr)
			}
			if _, isMsg := d.(protoreflect.MessageDescriptor); !isMsg {
				rt.Fatalf("synp.UNKNOWN_E resolved to %T, want protoreflect.MessageDescriptor", d)
			}
		}
		if collideWKTNamespace {
			tsDF, hasTS := res.Set().FileByPath("google/protobuf/timestamp.proto")
			if !hasTS || tsDF == nil || tsDF.Package() != "google.protobuf" {
				rt.Fatalf("google/protobuf/timestamp.proto package mutated under colliding user file: %v", tsDF)
			}
			goodDF := res.byPath["b_wkt_good.proto"].Descriptor()
			evMD := goodDF.Messages().ByName("Event")
			if evMD == nil || evMD.Fields().ByName("at") == nil || evMD.Fields().ByName("at").Message() == nil ||
				evMD.Fields().ByName("at").Message().FullName() != "google.protobuf.Timestamp" {
				rt.Fatalf("b_wkt_good.proto Event.at degraded when sibling collided with google.protobuf: %+v", evMD)
			}
		}
		if prebuiltConflict {
			usePreDF := res.byPath["use_pre.proto"].Descriptor()
			upMD := usePreDF.Messages().ByName("UsePre")
			if upMD == nil || upMD.Fields().ByName("k") == nil || upMD.Fields().ByName("k").Message() == nil ||
				upMD.Fields().ByName("k").Message().FullName() != "p.PrebuiltKeep" {
				rt.Fatalf("use_pre.proto UsePre.k degraded when unimported sibling collided with prebuilt: %+v", upMD)
			}
		}
	})
}

func TestPartialModeSanitizationAndSourceMetaRemapRegressions(t *testing.T) {
	mainSrc := []byte(`edition = "2024";
package acme.v1;

import public "missing_pub.proto";
import public "valid_pub.proto";
import "google/protobuf/descriptor.proto";

export message ClashTop {}
// Wrong doc on duplicate ClashTop.
export message ClashTop {}

// Right doc on Survivor.
export message Survivor {
  enum ItemsEntry {
    ITEMS_ZERO = 0;
  }
  map<string, int32> items = 1;
  string implicit_with_default = 2 [features.field_presence = IMPLICIT, default = "illegal"];
  int32 dup_field = 3;
  // Wrong doc on duplicate dup_field.
  int32 dup_field = 4;
  // Right doc on right_field.
  int32 right_field = 5;

  message BadExplicitMapEntry {
    option map_entry = true;
    string only_key = 1;
  }
}
`)
	var deepBuf strings.Builder
	deepBuf.WriteString("syntax = \"proto2\";\npackage p.deep;\nmessage M1 {\n  message M2 {\n")
	for i := 1; i <= 128; i++ {
		fmt.Fprintf(&deepBuf, "    optional group G%d = 1 {\n", i)
	}
	for i := 1; i <= 128; i++ {
		deepBuf.WriteString("    }\n")
	}
	deepBuf.WriteString("  }\n}\n")

	badMapOptSrc := []byte(`syntax = "proto3";
package p.badmap;

import "google/protobuf/descriptor.proto";

message BadMapOpt {
  map<bytes, string> raw_entries = 1;
  map<UnresolvedKey, string> unres_entries = 2;
}

extend google.protobuf.MessageOptions {
  BadMapOpt opt = 50001;
}

message UseBadMapOpt {
  option (p.badmap.opt) = {
    raw_entries: { key: "k", value: "v" }
    unres_entries: { key: "u", value: "v" }
  };
}
`)
	if _, strictErr := Compile([]string{"bad_map_opt.proto"}, Options{
		Resolver:               source.MustNewMap(map[string][]byte{"bad_map_opt.proto": badMapOptSrc}),
		IncludeStandardImports: true,
	}); strictErr == nil {
		t.Fatal("expected strict Compile error on invalid map key kinds")
	}

	res, err := Compile([]string{"a_wkt_clash.proto", "a_wkt_sym_clash.proto", "b_wkt_good.proto", "google/protobuf/timestamp.proto", "google/protobuf/duration.proto", "unsup.proto", "deep.proto", "bad_map_opt.proto", "syn_pkg.proto", "syn_a.proto", "syn_b.proto", "pkg_a.proto", "pkg_b.proto", "xkind_use.proto", "main.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a_wkt_clash.proto":     []byte("syntax = \"proto3\";\npackage google;\nmessage protobuf {}\n"),
			"a_wkt_sym_clash.proto": []byte("syntax = \"proto3\";\npackage google.protobuf;\nmessage Duration { string fake = 1; }\n"),
			"b_wkt_good.proto":      []byte("syntax = \"proto3\";\npackage app;\nimport \"google/protobuf/timestamp.proto\";\nimport \"google/protobuf/duration.proto\";\nmessage Event { google.protobuf.Timestamp at = 1; google.protobuf.Duration dur = 2; }\n"),
			"unsup.proto":           []byte("edition = \"UNSTABLE\";\npackage p.unsup;\nmessage UnsupMsg { int32 x = 1; }\n"),
			"deep.proto":            []byte(deepBuf.String()),
			"bad_map_opt.proto":     badMapOptSrc,
			"syn_pkg.proto":         []byte("edition = \"2024\";\npackage synp.UNKNOWN_E_0;\nexport message M {}\n"),
			"syn_a.proto":           []byte("edition = \"2024\";\npackage synp;\nimport \"syn_pkg.proto\";\nexport message UNKNOWN_E {}\nexport enum E {}\n"),
			"syn_b.proto":           []byte("edition = \"2024\";\npackage synp;\nimport \"syn_a.proto\";\nexport enum E {}\nexport message SynSurvivor { int32 ok = 1; }\n"),
			"pkg_a.proto":           []byte("edition = \"2024\";\npackage foo;\nexport message bar {}\n"),
			"pkg_b.proto":           []byte("edition = \"2024\";\npackage foo.bar;\nimport \"pkg_a.proto\";\nexport message Baz { int32 id = 1; }\n"),
			"xkind_msg.proto":       []byte("syntax = \"proto3\";\npackage google.protobuf.Field;\nmessage Kind { int32 x = 1; }\n"),
			"xkind_enum.proto":      []byte("syntax = \"proto3\";\npackage google.protobuf.DescriptorProto;\nenum ExtensionRange { E0 = 0; }\n"),
			"xkind_use.proto":       []byte("syntax = \"proto3\";\npackage app;\nimport \"xkind_msg.proto\";\nimport \"xkind_enum.proto\";\nimport \"google/protobuf/type.proto\";\nimport \"google/protobuf/descriptor.proto\";\nmessage Use {\n  .google.protobuf.Field.Kind f_kind = 1;\n  .google.protobuf.DescriptorProto.ExtensionRange f_ext_range = 2;\n}\n"),
			"valid_pub.proto":       []byte("edition = \"2024\";\npackage acme.pub;\nexport message Pub {}\n"),
			"main.proto":            mainSrc,
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile failed: %v", err)
	}
	for _, p := range []string{"a_wkt_clash.proto", "a_wkt_sym_clash.proto", "b_wkt_good.proto", "google/protobuf/timestamp.proto", "google/protobuf/duration.proto", "unsup.proto", "deep.proto", "bad_map_opt.proto", "syn_pkg.proto", "syn_a.proto", "syn_b.proto", "pkg_a.proto", "pkg_b.proto", "xkind_msg.proto", "xkind_enum.proto", "xkind_use.proto", "main.proto"} {
		cf, ok := res.FileByPath(p)
		if !ok || cf == nil || cf.Descriptor() == nil {
			t.Fatalf("Partial Compile returned nil *descriptor.File for %s (diags=%v)", p, res.Diagnostics())
		}
	}
	pkgBDF, _ := res.FileByPath("pkg_b.proto")
	if pkgBDF.Descriptor().Package() != "foo.bar" {
		t.Fatalf("pkg_b.proto Package() = %q, want authored \"foo.bar\"", pkgBDF.Descriptor().Package())
	}
	if fd, fErr := res.Set().FindFileByPath("pkg_b.proto"); fErr != nil || fd == nil || fd.Package() != "foo.bar" {
		t.Fatalf("FindFileByPath(pkg_b.proto) = (%v, %v), want Package() == \"foo.bar\"", fd, fErr)
	}
	if d, fErr := res.Set().FindDescriptorByName("foo.bar.Baz"); fErr != nil || d == nil {
		t.Fatalf("FindDescriptorByName(foo.bar.Baz) = (%v, %v), want MessageDescriptor", d, fErr)
	}
	if d, fErr := res.Set().FindDescriptorByName("synp.UNKNOWN_E"); fErr != nil {
		t.Fatalf("FindDescriptorByName(synp.UNKNOWN_E): %v", fErr)
	} else if _, isMsg := d.(protoreflect.MessageDescriptor); !isMsg {
		t.Fatalf("synp.UNKNOWN_E resolved to %T, want protoreflect.MessageDescriptor", d)
	}
	goodDF, _ := res.FileByPath("b_wkt_good.proto")
	if atFD := goodDF.Descriptor().Messages().ByName("Event").Fields().ByName("at"); atFD == nil || atFD.Message() == nil || atFD.Message().FullName() != "google.protobuf.Timestamp" {
		t.Fatalf("b_wkt_good.proto Event.at degraded under colliding sibling: %+v", atFD)
	}
	if durFD := goodDF.Descriptor().Messages().ByName("Event").Fields().ByName("dur"); durFD == nil || durFD.Message() == nil || durFD.Message().FullName() != "google.protobuf.Duration" {
		t.Fatalf("b_wkt_good.proto Event.dur degraded under unimported colliding sibling: %+v", durFD)
	}
	durD, durErr := res.Set().FindDescriptorByName("google.protobuf.Duration")
	if durErr != nil || durD == nil || durD.ParentFile().Path() != "google/protobuf/duration.proto" {
		t.Fatalf("FindDescriptorByName(google.protobuf.Duration) = (%v, %v), want canonical google/protobuf/duration.proto", durD, durErr)
	}

	// Immutable tier protection:
	// (A) Prebuilt Options.Descriptors file whose dependency lost a referenced message must not have its
	// custom option payload stripped by an unimported workspace buffer declaring a colliding symbol.
	preBaseSrc := []byte("edition = \"2024\";\npackage base;\nexport message Deleted { int32 x = 1; }\n")
	preOptSrc := []byte("edition = \"2024\";\npackage p;\nimport \"base.proto\";\nimport \"google/protobuf/descriptor.proto\";\nexport message Dead { base.Deleted x = 1; }\nexport message OptPayload { string tag = 1; }\nextend google.protobuf.MessageOptions { OptPayload my_opt = 50001; }\n")
	preOptBuild, err := Compile([]string{"pre/opt.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"base.proto":    preBaseSrc,
			"pre/opt.proto": preOptSrc,
		}),
		IncludeStandardImports: true,
		IncludeImports:         false,
	})
	if err != nil {
		t.Fatalf("Compile(pre/opt.proto) failed: %v", err)
	}
	phase2PreRes, err := Compile([]string{"a_unimp.proto", "base.proto", "c_use.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a_unimp.proto": []byte("edition = \"2024\";\npackage p;\nexport message OptPayload {}\n"),
			"base.proto":    []byte("edition = \"2024\";\npackage base;\n"),
			"c_use.proto":   []byte("edition = \"2024\";\npackage app;\nimport \"pre/opt.proto\";\nexport message Svc { option (p.my_opt).tag = \"v1\"; }\n"),
		}),
		Descriptors:            preOptBuild.Set(),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile with prebuilt option schema failed: %v", err)
	}
	for _, dg := range phase2PreRes.Diagnostics() {
		if dg.File == "c_use.proto" {
			t.Fatalf("unexpected diagnostic on c_use.proto when unimported sibling collided with prebuilt option schema: %+v", dg)
		}
	}
	if useCF, ok := phase2PreRes.FileByPath("c_use.proto"); !ok || !slices.Contains(useCF.ReferencedSymbols(), protoreflect.FullName("p.OptPayload.tag")) {
		t.Fatalf("c_use.proto ReferencedSymbols missing p.OptPayload.tag: %v", useCF.ReferencedSymbols())
	}

	// (B) Direct-entry canonical WKT feature schema (`go_features.proto`) must not be stripped
	// by an earlier unimported buffer declaring `package pb; message GoFeatures {}`.
	goFeatRes, err := Compile([]string{"a_go_clash.proto", "google/protobuf/go_features.proto", "z_go_app.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"a_go_clash.proto": []byte("syntax = \"proto3\";\npackage pb;\nmessage GoFeatures {}\n"),
			"z_go_app.proto":   []byte("edition = \"2024\";\npackage app;\nimport \"google/protobuf/go_features.proto\";\noption features.(pb.go).api_level = API_OPAQUE;\nexport message M { string id = 1; }\n"),
		}),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile with direct-entry go_features.proto failed: %v", err)
	}
	for _, dg := range goFeatRes.Diagnostics() {
		if dg.File == "z_go_app.proto" {
			t.Fatalf("unexpected diagnostic on z_go_app.proto when unimported sibling collided with go_features.proto: %+v", dg)
		}
	}

	cf, _ := res.FileByPath("main.proto")
	df := cf.Descriptor()
	// PublicDependency[0] SourceCodeInfo `[10, 0]` must point to line 4 (`import public "valid_pub.proto"`), not pruned line 3 (`missing_pub.proto`).
	pubLoc := df.SourceLocations().ByPath(protoreflect.SourcePath{10, 0})
	if pubLoc.Path == nil || pubLoc.StartLine != 4 {
		t.Fatalf("PublicDependency[0] SourceLocation StartLine = %d (path=%v), want line 4 (valid_pub.proto)", pubLoc.StartLine, pubLoc.Path)
	}
	if staleLoc := df.SourceLocations().ByPath(protoreflect.SourcePath{10, 1}); staleLoc.Path != nil {
		t.Fatalf("stale out-of-bounds PublicDependency[1] SourceLocation survived: %+v", staleLoc)
	}
	surv := df.Messages().ByName("Survivor").(*descriptor.Message)
	if surv == nil {
		t.Fatal("Survivor missing from partial descriptor")
	}
	if got := string(mainSrc[surv.Meta().NameSpan.Start:surv.Meta().NameSpan.End]); got != "Survivor" {
		t.Fatalf("Survivor Meta().NameSpan = %q, want %q", got, "Survivor")
	}
	survDoc := df.SourceLocations().ByDescriptor(surv).LeadingComments
	if !strings.Contains(survDoc, "Right doc on Survivor") || strings.Contains(survDoc, "Wrong doc") {
		t.Fatalf("Survivor LeadingComments shifted: %q", survDoc)
	}
	rf := surv.Fields().ByName("right_field").(*descriptor.Field)
	if rf == nil {
		t.Fatal("right_field missing from Survivor")
	}
	if got := string(mainSrc[rf.Meta().NameSpan.Start:rf.Meta().NameSpan.End]); got != "right_field" {
		t.Fatalf("right_field Meta().NameSpan = %q, want %q", got, "right_field")
	}
	rfDoc := df.SourceLocations().ByDescriptor(rf).LeadingComments
	if !strings.Contains(rfDoc, "Right doc on right_field") || strings.Contains(rfDoc, "Wrong doc") {
		t.Fatalf("right_field LeadingComments shifted: %q", rfDoc)
	}
}

func TestPartialModeTruncationAndSyntheticInvariantsRapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		isProto2 := rapid.Bool().Draw(rt, "isProto2")
		hdr := `syntax = "proto3";`
		scalarFld := "int32"
		if isProto2 {
			hdr = `syntax = "proto2";`
			scalarFld = "optional int32"
		}

		hasAuthoredEntry := rapid.Bool().Draw(rt, "hasAuthoredEntry")
		dupEntryKind := rapid.IntRange(0, 4).Draw(rt, "dupEntryKind") // 0=none, 1=message, 2=enum, 3=field, 4=oneof
		dupOneofKind := rapid.IntRange(0, 3).Draw(rt, "dupOneofKind") // 0=none, 1=oneof, 2=message, 3=enum
		hasAuthoredUnderscoreOneof := rapid.Bool().Draw(rt, "hasAuthoredUnderscoreOneof")
		hasDupBaseField := rapid.Bool().Draw(rt, "hasDupBaseField")
		hasEmptyJSONField := rapid.Bool().Draw(rt, "hasEmptyJSONField")
		hasEmptyReserved := rapid.Bool().Draw(rt, "hasEmptyReserved")

		var items []string

		items = append(items, fmt.Sprintf("  %s healthy = 1;", scalarFld))
		if !isProto2 && rapid.Bool().Draw(rt, "hasHealthyP3Opt") {
			items = append(items, "  optional string healthy_opt = 2;")
		}
		if rapid.Bool().Draw(rt, "hasHealthyMap") {
			items = append(items, "  map<string, int32> healthy_map = 3;")
		}
		if hasAuthoredEntry {
			items = append(items, fmt.Sprintf("  message Entry { %s entry_id = 1; }", scalarFld))
		}
		switch dupEntryKind {
		case 1:
			items = append(items, fmt.Sprintf("  message DupEntry { %s dup_entry_id = 1; }", scalarFld))
			items = append(items, fmt.Sprintf("  %s DupEntry use_dup_entry = 25;", strings.TrimSuffix(scalarFld, "int32")))
		case 2:
			items = append(items, "  enum DupEntry { DUP_ENTRY_ZERO = 0; }")
			items = append(items, fmt.Sprintf("  %s DupEntry use_dup_entry = 25;", strings.TrimSuffix(scalarFld, "int32")))
		case 3:
			items = append(items, fmt.Sprintf("  %s DupEntry = 25;", scalarFld))
		case 4:
			items = append(items, "  oneof DupEntry { string dup_entry_branch = 25; }")
		}
		if hasAuthoredUnderscoreOneof {
			items = append(items, "  oneof _ { string under_member = 10; }")
		}
		switch dupOneofKind {
		case 1:
			items = append(items, "  oneof _dup { string dup_oneof_member = 11; }")
		case 2:
			items = append(items, fmt.Sprintf("  message _dup { %s id = 1; }", scalarFld))
		case 3:
			items = append(items, "  enum _dup { UNDER_DUP_ZERO = 0; }")
		}
		if hasDupBaseField {
			items = append(items, fmt.Sprintf("  %s dup = 12;", scalarFld))
		}
		if hasEmptyJSONField {
			items = append(items, fmt.Sprintf("  %s blank_json = 13 [json_name = \"\"];", scalarFld))
		}
		if hasEmptyReserved {
			items = append(items, "  reserved \"\";")
		}
		if rapid.Bool().Draw(rt, "injectDupProto3Optional") {
			items = append(items, "  optional int32 dup = 40;")
		}
		if rapid.Bool().Draw(rt, "injectDupMap") {
			items = append(items, "  map<string, int32> dup = 41;")
		}

		faultCount := rapid.IntRange(1, 3).Draw(rt, "faultCount")
		for range faultCount {
			switch rapid.IntRange(0, 7).Draw(rt, "faultFragment") {
			case 0:
				// Unnamed incomplete map field (no semicolon, may swallow next ident or hit `}`).
				items = append(items, "  map<string, int32>")
			case 1:
				// Genuinely unnamed map field (`fName == ""`).
				items = append(items, "  map<string, int32> = 42;")
			case 2:
				// Genuinely unnamed map field with invalid key/value types (`fName == ""`).
				items = append(items, "  map<float, MissingVal>;")
			case 3:
				// Unnamed incomplete optional field (no semicolon).
				items = append(items, "  optional int32")
			case 4:
				// Genuinely unnamed optional field (`fName == ""`).
				items = append(items, "  optional int32 = 43;")
			case 5:
				// Genuinely unnamed bare scalar field (`fName == ""`).
				items = append(items, "  string;")
			case 6:
				// Genuinely unnamed bare message-type field (`fName == ""`).
				items = append(items, "  Healthy = 44;")
			default:
				// Genuinely unnamed incomplete oneof (`oName == ""`).
				items = append(items, "  oneof {}")
			}
		}

		// Permute body items so truncated fragments appear both before and after authored declarations.
		perm := rapid.Permutation(items).Draw(rt, "perm")

		var b strings.Builder
		b.WriteString(hdr + "\npackage acme.partial;\n")
		b.WriteString("message Healthy { " + scalarFld + " v = 1; }\n")
		b.WriteString("enum E {\n  reserved 0;\n  VALID_ONE = 1;\n  TAGLESS = ;\n}\n")
		b.WriteString("message M {\n")
		for _, ln := range perm {
			b.WriteString(ln + "\n")
		}
		b.WriteString("}\n")
		src := b.String()

		res, err := Compile([]string{"dirty.proto"}, Options{
			Resolver:               source.MustNewMap(map[string][]byte{"dirty.proto": []byte(src)}),
			IncludeStandardImports: true,
			Partial:                true,
		})
		if err != nil {
			rt.Fatalf("Partial Compile returned error: %v\nsource:\n%s", err, src)
		}
		cf, ok := res.FileByPath("dirty.proto")
		if !ok || cf.Descriptor() == nil {
			rt.Fatalf("missing materialized descriptor for dirty.proto\nsource:\n%s", src)
		}
		md := cf.Descriptor().Messages().ByName("M")
		if md == nil {
			rt.Fatalf("missing message M in partial descriptor\nsource:\n%s", src)
		}

		// 1. Verify synthetic vs CST-authored oneof invariants on M.
		for i := 0; i < md.Oneofs().Len(); i++ {
			od := md.Oneofs().Get(i)
			dOd := od.(*descriptor.Oneof)
			if od.IsSynthetic() {
				if od.Fields().Len() != 1 || !od.Fields().Get(0).HasOptionalKeyword() {
					rt.Fatalf("synthetic oneof %q has %d fields, want 1 proto3_optional field\nsource:\n%s",
						od.Name(), od.Fields().Len(), src)
				}
			} else if dOd.Meta().Node.IsZero() {
				rt.Fatalf("unauthored non-synthetic oneof %q (fields=%d) with zero CST node leaked into partial descriptor\nsource:\n%s",
					od.Name(), od.Fields().Len(), src)
			}
		}

		// 2. Verify MapEntry invariants: every MapEntry nested message on M must be
		// backed by a surviving map field in M.Fields() (zero orphaned MapEntry messages),
		// and authored `message Entry` (when not swallowed as a token by an unsemicoloned
		// fragment directly preceding `message`) is never turned into a synthetic MapEntry.
		backedMapEntries := make(map[protoreflect.MessageDescriptor]bool)
		for i := 0; i < md.Fields().Len(); i++ {
			fd := md.Fields().Get(i)
			if fd.IsMap() && fd.Message() != nil {
				backedMapEntries[fd.Message()] = true
			}
		}
		for i := 0; i < md.Messages().Len(); i++ {
			nmd := md.Messages().Get(i)
			if nmd.IsMapEntry() && !backedMapEntries[nmd] {
				rt.Fatalf("orphaned MapEntry message %q (with no backing map field) leaked into partial descriptor\nsource:\n%s",
					nmd.Name(), src)
			}
		}
		if entryMD := md.Messages().ByName("Entry"); entryMD != nil && entryMD.IsMapEntry() {
			rt.Fatalf("synthetic MapEntry message named \"Entry\" leaked into partial descriptor\nsource:\n%s", src)
		}

		// When `int32 dup = 12;` preceded any duplicate `map<...> dup = 41;` / `optional int32 dup = 40;`
		// and no unsemicoloned fragment swallowed the authored `DupEntry` / `_dup` declaration,
		// cross-kind authored `DupEntry` and `_dup` declarations must NOT be dropped by orphaned syntheses.
		baseDupLine := fmt.Sprintf("  %s dup = 12;", scalarFld)
		baseDupPos := slices.Index(perm, baseDupLine)
		mapDupPos := slices.Index(perm, "  map<string, int32> dup = 41;")
		optDupPos := slices.Index(perm, "  optional int32 dup = 40;")
		hasUnswallowed := func(declLine string) bool {
			idx := slices.Index(perm, declLine)
			if idx < 0 {
				return false
			}
			if idx > 0 && !strings.HasSuffix(perm[idx-1], ";") && !strings.HasSuffix(perm[idx-1], "}") {
				return false
			}
			return true
		}
		useDupEntryLine := fmt.Sprintf("  %s DupEntry use_dup_entry = 25;", strings.TrimSuffix(scalarFld, "int32"))
		useDupEntryNotSwallowed := slices.Index(perm, useDupEntryLine) < 0 || hasUnswallowed(useDupEntryLine)
		if baseDupPos >= 0 && hasUnswallowed(baseDupLine) && useDupEntryNotSwallowed && (mapDupPos < 0 || baseDupPos < mapDupPos) {
			switch dupEntryKind {
			case 1:
				if hasUnswallowed(fmt.Sprintf("  message DupEntry { %s dup_entry_id = 1; }", scalarFld)) && md.Messages().ByName("DupEntry") == nil {
					rt.Fatalf("authored message DupEntry dropped due to orphaned duplicate map entry\nsource:\n%s", src)
				}
			case 2:
				if hasUnswallowed("  enum DupEntry { DUP_ENTRY_ZERO = 0; }") {
					if md.Enums().ByName("DupEntry") == nil {
						rt.Fatalf("authored enum DupEntry dropped due to orphaned duplicate map entry\nsource:\n%s", src)
					}
					if useFD := md.Fields().ByName("use_dup_entry"); useFD != nil && useFD.Kind() != protoreflect.EnumKind {
						rt.Fatalf("field use_dup_entry degraded to %v instead of EnumKind\nsource:\n%s", useFD.Kind(), src)
					}
				}
			case 3:
				if hasUnswallowed(fmt.Sprintf("  %s DupEntry = 25;", scalarFld)) && md.Fields().ByName("DupEntry") == nil {
					rt.Fatalf("authored field DupEntry dropped due to orphaned duplicate map entry\nsource:\n%s", src)
				}
			case 4:
				if hasUnswallowed("  oneof DupEntry { string dup_entry_branch = 25; }") && md.Oneofs().ByName("DupEntry") == nil {
					rt.Fatalf("authored oneof DupEntry dropped due to orphaned duplicate map entry\nsource:\n%s", src)
				}
			}
		}
		if baseDupPos >= 0 && hasUnswallowed(baseDupLine) && (optDupPos < 0 || baseDupPos < optDupPos) {
			switch dupOneofKind {
			case 2:
				if hasUnswallowed(fmt.Sprintf("  message _dup { %s id = 1; }", scalarFld)) && md.Messages().ByName("_dup") == nil {
					rt.Fatalf("authored message _dup dropped due to orphaned duplicate proto3_optional oneof\nsource:\n%s", src)
				}
			case 3:
				if hasUnswallowed("  enum _dup { UNDER_DUP_ZERO = 0; }") && md.Enums().ByName("_dup") == nil {
					rt.Fatalf("authored enum _dup dropped due to orphaned duplicate proto3_optional oneof\nsource:\n%s", src)
				}
			}
		}

		// 3. Verify zero phantom diagnostics from unnamed fields or tagless enum values.
		for _, d := range res.Diagnostics() {
			switch d.Code {
			case CodeJSONNameConflict:
				if strings.Contains(d.Message, `field ""`) {
					rt.Fatalf("spurious CodeJSONNameConflict from unnamed field: %+v\nsource:\n%s", d, src)
				}
			case CodeReservedConflict:
				if strings.Contains(d.Message, `Field ""`) || strings.Contains(d.Message, `reserved number 0`) {
					rt.Fatalf("spurious CodeReservedConflict on unnamed field or tagless enum: %+v\nsource:\n%s", d, src)
				}
			case CodeMapEntryConflict:
				if strings.Contains(d.Message, "Expanded map entry type Entry ") {
					rt.Fatalf("spurious CodeMapEntryConflict for unnamed map Entry: %+v\nsource:\n%s", d, src)
				}
			case CodeSymbolDuplicate:
				if strings.Contains(d.Message, `"Entry"`) || strings.Contains(d.Message, `"_"`) {
					rt.Fatalf("spurious CodeSymbolDuplicate for phantom Entry/_: %+v\nsource:\n%s", d, src)
				}
				allUnswallowedContaining := func(tok string) bool {
					for _, ln := range perm {
						if strings.Contains(ln, tok) && !hasUnswallowed(ln) {
							return false
						}
					}
					return true
				}
				if dupEntryKind > 0 && baseDupPos >= 0 && mapDupPos > baseDupPos && hasUnswallowed(baseDupLine) && allUnswallowedContaining("DupEntry") && strings.Contains(d.Message, `"DupEntry"`) {
					rt.Fatalf("spurious CodeSymbolDuplicate for orphaned duplicate map DupEntry: %+v\nsource:\n%s", d, src)
				}
				if !isProto2 && dupOneofKind >= 2 && baseDupPos >= 0 && optDupPos > baseDupPos && hasUnswallowed(baseDupLine) && allUnswallowedContaining("_dup") && strings.Contains(d.Message, `"_dup"`) {
					rt.Fatalf("spurious CodeSymbolDuplicate for orphaned duplicate proto3_optional _dup: %+v\nsource:\n%s", d, src)
				}
			}
		}
	})
}

func TestDuplicateMapAndProto3OptionalDoNotPoisonAuthoredSyntheticNamesInPartialMode(t *testing.T) {
	t.Parallel()

	src := `syntax = "proto3";
package acme.partial;

message EnumCase {
  int32 dup = 1;
  map<string, int32> dup = 2;
  enum DupEntry { DUP_ZERO = 0; }
  DupEntry use_dup_entry = 3;
}

message FieldCase {
  int32 dup = 1;
  map<string, int32> dup = 2;
  string DupEntry = 3;
}

message OneofCase {
  int32 dup = 1;
  optional int32 dup = 2;
  message _dup { int32 id = 1; }
  _dup use_under_dup = 3;
}
`
	res, err := Compile([]string{"dup_synth.proto"}, Options{
		Resolver:               source.MustNewMap(map[string][]byte{"dup_synth.proto": []byte(src)}),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile failed: %v", err)
	}
	cf, ok := res.FileByPath("dup_synth.proto")
	if !ok || cf.Descriptor() == nil {
		t.Fatal("missing partial descriptor")
	}
	fd := cf.Descriptor()

	enumCase := fd.Messages().ByName("EnumCase")
	if enumCase.Enums().ByName("DupEntry") == nil {
		t.Fatal("EnumCase missing authored enum DupEntry")
	}
	if useFld := enumCase.Fields().ByName("use_dup_entry"); useFld == nil || useFld.Kind() != protoreflect.EnumKind {
		t.Fatalf("EnumCase.use_dup_entry = %v, want EnumKind", useFld)
	}

	fieldCase := fd.Messages().ByName("FieldCase")
	if fieldCase.Fields().ByName("DupEntry") == nil {
		t.Fatal("FieldCase missing authored field DupEntry")
	}

	oneofCase := fd.Messages().ByName("OneofCase")
	if oneofCase.Messages().ByName("_dup") == nil {
		t.Fatal("OneofCase missing authored message _dup")
	}
	if useUnder := oneofCase.Fields().ByName("use_under_dup"); useUnder == nil || useUnder.Kind() != protoreflect.MessageKind {
		t.Fatalf("OneofCase.use_under_dup = %v, want MessageKind", useUnder)
	}

	for _, d := range res.Diagnostics() {
		if d.Code == CodeSymbolDuplicate && (strings.Contains(d.Message, `"DupEntry"`) || strings.Contains(d.Message, `"_dup"`)) {
			t.Fatalf("unexpected spurious duplicate diagnostic from orphaned synthetic construct: %+v", d)
		}
	}
}

func TestPartialSanitizerPreservesFieldDefaultAndPass2OnlyFieldFeatures(t *testing.T) {
	t.Parallel()

	ed23Src := []byte(`edition = "2023";
package acme.p2feat;
import "google/protobuf/descriptor.proto";

message Survivor {
  int32 with_default = 1 [
    default = 42,
    (google.protobuf.FieldOptions.features).field_presence = IMPLICIT
  ];
  Missing broken = 99;
}

extend Survivor {
  int32 ext_default = 100 [
    default = 7,
    (google.protobuf.FieldOptions.features).field_presence = IMPLICIT
  ];
}
`)

	ed24Src := []byte(`edition = "2024";
package acme.p2feat24;
import "google/protobuf/descriptor.proto";

export message Survivor24 {
  int32 pass2_unknown_feat = 1 [
    (google.protobuf.FieldOptions.features).field_presence = FIELD_PRESENCE_UNKNOWN
  ];
  repeated int32 pass1_expanded_pass2_unknown = 2 [
    features.repeated_field_encoding = EXPANDED,
    (google.protobuf.FieldOptions.features).field_presence = FIELD_PRESENCE_UNKNOWN
  ];
  Missing broken = 99;
}
`)

	p3Src := []byte(`syntax = "proto3";
package acme.p2featp3;
import "google/protobuf/descriptor.proto";

message SurvivorP3 {
  int32 pass2_empty_feat = 1 [(google.protobuf.FieldOptions.features) = {}];
  repeated int32 pass2_unknown_packed = 2 [
    packed = false,
    (google.protobuf.FieldOptions.features).field_presence = FIELD_PRESENCE_UNKNOWN
  ];
  Missing broken = 99;
}
`)

	res, err := Compile([]string{"ed23.proto", "ed24.proto", "p3.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ed23.proto": ed23Src,
			"ed24.proto": ed24Src,
			"p3.proto":   p3Src,
		}),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile failed: %v", err)
	}

	cf23, ok := res.FileByPath("ed23.proto")
	if !ok || cf23.Descriptor() == nil {
		t.Fatal("missing ed23.proto descriptor")
	}
	surv23 := cf23.Descriptor().Messages().ByName("Survivor")
	withDef := surv23.Fields().ByName("with_default")
	if !withDef.HasPresence() {
		t.Fatal("with_default lost explicit presence due to Pass-2 FieldOptions.features")
	}
	if !withDef.HasDefault() || withDef.Default().Int() != 42 {
		t.Fatalf("with_default Default = (has=%v, val=%v), want (true, 42)", withDef.HasDefault(), withDef.Default())
	}
	if gotWire := withDef.Options().(*descriptorpb.FieldOptions).GetFeatures().GetFieldPresence(); gotWire != descriptorpb.FeatureSet_IMPLICIT {
		t.Fatalf("with_default wire FieldOptions.Features.FieldPresence = %v, want IMPLICIT", gotWire)
	}
	extDef := cf23.Descriptor().Extensions().ByName("ext_default")
	if !extDef.HasDefault() || extDef.Default().Int() != 7 {
		t.Fatalf("ext_default Default = (has=%v, val=%v), want (true, 7)", extDef.HasDefault(), extDef.Default())
	}

	cf24, ok := res.FileByPath("ed24.proto")
	if !ok || cf24.Descriptor() == nil {
		t.Fatal("missing ed24.proto descriptor")
	}
	surv24 := cf24.Descriptor().Messages().ByName("Survivor24")
	unkFld := surv24.Fields().ByName("pass2_unknown_feat").(*descriptor.Field)
	if unkFld.Options().(*descriptorpb.FieldOptions).GetFeatures() == nil {
		t.Fatal("pass2_unknown_feat wire Pass-2 FieldOptions.Features was wiped nil")
	}
	if gotRes := unkFld.ResolvedFeatures().GetFieldPresence(); gotRes != descriptorpb.FeatureSet_EXPLICIT {
		t.Fatalf("pass2_unknown_feat ResolvedFeatures.FieldPresence = %v, want EXPLICIT", gotRes)
	}
	expFld := surv24.Fields().ByName("pass1_expanded_pass2_unknown")
	if expFld.IsPacked() {
		t.Fatal("pass1_expanded_pass2_unknown IsPacked() = true, want false from Pass-1 EXPANDED")
	}

	cfP3, ok := res.FileByPath("p3.proto")
	if !ok || cfP3.Descriptor() == nil {
		t.Fatal("missing p3.proto descriptor")
	}
	p3Msg := cfP3.Descriptor().Messages().ByName("SurvivorP3")
	p3Fld := p3Msg.Fields().ByName("pass2_empty_feat")
	if p3Fld.Options().(*descriptorpb.FieldOptions).Features == nil {
		t.Fatal("pass2_empty_feat proto3 wire Pass-2 FieldOptions.Features was wiped nil")
	}
	p3Packed := p3Msg.Fields().ByName("pass2_unknown_packed")
	if p3Packed.IsPacked() {
		t.Fatal("pass2_unknown_packed proto3 IsPacked() = true, want false from [packed = false]")
	}
	if p3Packed.Options().(*descriptorpb.FieldOptions).GetFeatures() == nil {
		t.Fatal("pass2_unknown_packed proto3 wire Pass-2 FieldOptions.Features was wiped nil")
	}
}

func TestUnsupportedAndMaxEditionFeatureBaselineParity(t *testing.T) {
	t.Parallel()

	futureDep := []byte("edition = \"99997_TEST_ONLY\";\npackage dep.future;\nmessage HiddenMsg {}\nenum OpenBad { FIRST_NONZERO = 1; }\n")
	futureUse := []byte("edition = \"2026\";\npackage app.future;\nimport \"dep/future.proto\";\nexport message Use { dep.future.HiddenMsg f = 1; }\n")

	maxDep := []byte("edition = \"MAX\";\npackage dep.maxed;\noption features.default_symbol_visibility = LOCAL_ALL;\nmessage ExportedByProto2Clamp {}\n")
	maxUse := []byte("edition = \"2026\";\npackage app.maxed;\nimport \"dep/max.proto\";\nexport message UseMax { dep.maxed.ExportedByProto2Clamp f = 1; }\n")

	res, err := Compile([]string{"dep/future.proto", "app/future.proto", "dep/max.proto", "app/max.proto"}, Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/future.proto": futureDep,
			"app/future.proto": futureUse,
			"dep/max.proto":    maxDep,
			"app/max.proto":    maxUse,
		}),
		IncludeStandardImports: true,
		Partial:                true,
	})
	if err != nil {
		t.Fatalf("Partial Compile failed: %v", err)
	}

	sawFutureVisErr := false
	sawFutureEnumZeroErr := false
	sawMaxFeatInvalid := false
	for _, dg := range res.Diagnostics() {
		if dg.File == "app/future.proto" && dg.Code == CodeSymbolVisibility {
			sawFutureVisErr = true
		}
		if dg.File == "dep/future.proto" && dg.Code == CodeEnumFirstZero {
			sawFutureEnumZeroErr = true
		}
		if dg.File == "dep/max.proto" && dg.Code == CodeFeatureInvalid && strings.Contains(dg.Message, "Features are only valid under editions.") {
			sawMaxFeatInvalid = true
		}
		if dg.File == "app/max.proto" && dg.Code == CodeSymbolVisibility {
			t.Fatalf("unexpected CodeSymbolVisibility on app/max.proto importing clamped Proto2 edition=MAX: %+v", dg)
		}
	}
	if !sawFutureVisErr {
		t.Fatalf("missing CodeSymbolVisibility on app/future.proto importing edition=99997_TEST_ONLY HiddenMsg (diags=%v)", res.Diagnostics())
	}
	if !sawFutureEnumZeroErr {
		t.Fatalf("missing CodeEnumFirstZero on dep/future.proto open enum under clamped Edition2026 baseline (diags=%v)", res.Diagnostics())
	}
	if !sawMaxFeatInvalid {
		t.Fatalf("missing CodeFeatureInvalid on dep/max.proto option features under non-editions EDITION_MAX (diags=%v)", res.Diagnostics())
	}

	futureCF, _ := res.FileByPath("dep/future.proto")
	if hm := futureCF.Descriptor().Messages().ByName("HiddenMsg").(*descriptor.Message); hm.EffectiveVisibility() != descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
		t.Fatalf("dep/future.proto HiddenMsg EffectiveVisibility = %v, want VISIBILITY_LOCAL", hm.EffectiveVisibility())
	}
	maxCF, _ := res.FileByPath("dep/max.proto")
	if maxCF.Descriptor().Syntax() == protoreflect.Editions {
		t.Fatalf("dep/max.proto Syntax() = %v, want Proto2 after clamping EDITION_MAX", maxCF.Descriptor().Syntax())
	}
	if em := maxCF.Descriptor().Messages().ByName("ExportedByProto2Clamp").(*descriptor.Message); em.EffectiveVisibility() != descriptorpb.SymbolVisibility_VISIBILITY_EXPORT {
		t.Fatalf("dep/max.proto ExportedByProto2Clamp EffectiveVisibility = %v, want VISIBILITY_EXPORT", em.EffectiveVisibility())
	}
}
