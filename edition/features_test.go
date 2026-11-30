package edition

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func TestEnforceProtoLimitsAndCppStringTypeWireRoundTrip(t *testing.T) {
	t.Parallel()

	if v, ok := GetEnforceProtoLimits(nil); ok || v != ProtoLimitsUnknown {
		t.Fatalf("GetEnforceProtoLimits(nil) = (%v, %v), want (0, false)", v, ok)
	}

	fs := &descriptorpb.FeatureSet{
		FieldPresence: descriptorpb.FeatureSet_EXPLICIT.Enum(),
	}
	// Add unrelated unknown tag 9998 to ensure Set/Clear preserves sibling unknown fields.
	var other []byte
	other = protowire.AppendTag(other, 9998, protowire.VarintType)
	other = protowire.AppendVarint(other, 42)
	fs.ProtoReflect().SetUnknown(other)

	SetEnforceProtoLimits(fs, ProtoLimits2026)
	if got, ok := GetEnforceProtoLimits(fs); !ok || got != ProtoLimits2026 {
		t.Fatalf("GetEnforceProtoLimits = (%v, %v), want (ProtoLimits2026, true)", got, ok)
	}
	SetEnforceProtoLimits(fs, LegacyNoExplicitLimits)
	if got, ok := GetEnforceProtoLimits(fs); !ok || got != LegacyNoExplicitLimits {
		t.Fatalf("GetEnforceProtoLimits overwrite = (%v, %v), want (LegacyNoExplicitLimits, true)", got, ok)
	}
	ClearEnforceProtoLimits(fs)
	if _, ok := GetEnforceProtoLimits(fs); ok {
		t.Fatalf("GetEnforceProtoLimits after Clear = true, want false")
	}
	if len(fs.ProtoReflect().GetUnknown()) == 0 {
		t.Fatalf("ClearEnforceProtoLimits stripped unrelated unknown tag 9998")
	}

	// Test CppStringType get/set on both raw unknown bytes and hydrated known extension.
	SetCppStringType(fs, CppStringTypeCord)
	if got, ok := GetCppStringType(fs); !ok || got != CppStringTypeCord {
		t.Fatalf("GetCppStringType = (%v, %v), want (CORD, true)", got, ok)
	}
	SetCppStringType(fs, CppStringTypeView)
	if got, ok := GetCppStringType(fs); !ok || got != CppStringTypeView {
		t.Fatalf("GetCppStringType overwrite = (%v, %v), want (VIEW, true)", got, ok)
	}

	exts := BuiltInFeatureExtensions()
	if len(exts) != 4 {
		t.Fatalf("len(BuiltInFeatureExtensions()) = %d, want 4", len(exts))
	}
	wantNames := []string{"pb.cpp", "pb.java", "pb.go", "pb.csharp"}
	for i, want := range wantNames {
		if got := string(exts[i].FullName()); got != want {
			t.Fatalf("BuiltInFeatureExtensions()[%d] = %q, want %q", i, got, want)
		}
	}
	if _, err := BuiltInExtensionResolver().FindExtensionByNumber("google.protobuf.FeatureSet", ExtNumberGo); err != nil {
		t.Fatalf("BuiltInExtensionResolver missing pb.go (1002): %v", err)
	}
	if _, mutable := BuiltInExtensionResolver().(*protoregistry.Types); mutable {
		t.Fatalf("BuiltInExtensionResolver exposed mutable *protoregistry.Types singleton")
	}

	// Verify negative enum values encode as 10-byte sign-extended varints and round-trip cleanly.
	SetEnforceProtoLimits(fs, EnforceProtoLimits(-2))
	if got, ok := GetEnforceProtoLimits(fs); !ok || got != EnforceProtoLimits(-2) {
		t.Fatalf("negative EnforceProtoLimits round-trip = (%d, %v), want (-2, true)", got, ok)
	}
	SetCppStringType(fs, CppStringType(-3))
	if got, ok := GetCppStringType(fs); !ok || got != CppStringType(-3) {
		t.Fatalf("negative CppStringType round-trip = (%d, %v), want (-3, true)", got, ok)
	}

	rapid.Check(t, func(rt *rapid.T) {
		f := &descriptorpb.FeatureSet{}
		steps := rapid.IntRange(1, 10).Draw(rt, "steps")
		var wantLimits EnforceProtoLimits
		var hasLimits bool
		for range steps {
			if rapid.Bool().Draw(rt, "set") {
				v := EnforceProtoLimits(rapid.SampledFrom([]int32{0, 1, 2}).Draw(rt, "val"))
				SetEnforceProtoLimits(f, v)
				wantLimits = v
				hasLimits = true
			} else {
				ClearEnforceProtoLimits(f)
				wantLimits = ProtoLimitsUnknown
				hasLimits = false
			}
		}
		got, ok := GetEnforceProtoLimits(f)
		if ok != hasLimits || got != wantLimits {
			rt.Fatalf("got (%v, %v), want (%v, %v)", got, ok, wantLimits, hasLimits)
		}
	})
}

func TestIsBuiltInFeatureSchemaFile(t *testing.T) {
	t.Parallel()

	builtIn := []string{
		"google/protobuf/descriptor.proto",
		"google/protobuf/cpp_features.proto",
		"google/protobuf/java_features.proto",
		"google/protobuf/go_features.proto",
		"google/protobuf/c_sharp_features.proto",
	}
	for _, p := range builtIn {
		if !IsBuiltInFeatureSchemaFile(p) {
			t.Errorf("IsBuiltInFeatureSchemaFile(%q) = false, want true", p)
		}
	}
	nonBuiltIn := []string{
		"",
		"google/protobuf/timestamp.proto",
		"google/protobuf/any.proto",
		"acme/custom_features.proto",
	}
	for _, p := range nonBuiltIn {
		if IsBuiltInFeatureSchemaFile(p) {
			t.Errorf("IsBuiltInFeatureSchemaFile(%q) = true, want false", p)
		}
	}
}
