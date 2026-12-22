package edition

import (
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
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

	seedGen := rapid.OneOf(
		rapid.Just[*descriptorpb.FeatureSet](nil),
		rapid.Map(protogen.EditionGen(), func(ed descriptorpb.Edition) *descriptorpb.FeatureSet {
			res, err := NewDefaultResolver(FromProto(ed))
			if err != nil {
				panic(err)
			}
			return res.Baseline()
		}),
	)
	limitsGen := rapid.SampledFrom([]EnforceProtoLimits{
		ProtoLimitsUnknown,
		LegacyNoExplicitLimits,
		ProtoLimits2026,
		EnforceProtoLimits(-2),
	})
	cppStrGen := rapid.SampledFrom([]CppStringType{
		CppStringTypeUnknown,
		CppStringTypeView,
		CppStringTypeCord,
		CppStringTypeString,
		CppStringType(-3),
	})
	presenceGen := rapid.SampledFrom([]descriptorpb.FeatureSet_FieldPresence{
		descriptorpb.FeatureSet_EXPLICIT,
		descriptorpb.FeatureSet_IMPLICIT,
		descriptorpb.FeatureSet_LEGACY_REQUIRED,
	})

	rapid.Check(t, func(rt *rapid.T) {
		seed := seedGen.Draw(rt, "seed")
		withUnknown9998 := rapid.Bool().Draw(rt, "with_unknown_9998")

		f := &descriptorpb.FeatureSet{}
		if seed != nil {
			f = proto.Clone(seed).(*descriptorpb.FeatureSet)
		}
		if withUnknown9998 {
			raw := append([]byte(nil), f.ProtoReflect().GetUnknown()...)
			raw = protowire.AppendTag(raw, 9998, protowire.VarintType)
			raw = protowire.AppendVarint(raw, 77)
			f.ProtoReflect().SetUnknown(raw)
		}

		wantLimits, hasLimits := GetEnforceProtoLimits(f)
		wantCpp, hasCpp := GetCppStringType(f)
		hasPresence := f.FieldPresence != nil
		wantPresence := f.GetFieldPresence()

		hasTag9998 := func(cur *descriptorpb.FeatureSet) bool {
			raw := cur.ProtoReflect().GetUnknown()
			for len(raw) > 0 {
				num, wtyp, tagLen := protowire.ConsumeTag(raw)
				if tagLen < 0 {
					return false
				}
				valLen := protowire.ConsumeFieldValue(num, wtyp, raw[tagLen:])
				if valLen < 0 {
					return false
				}
				if num == 9998 && wtyp == protowire.VarintType {
					v, _ := protowire.ConsumeVarint(raw[tagLen:])
					if v == 77 {
						return true
					}
				}
				raw = raw[tagLen+valLen:]
			}
			return false
		}

		protogen.RepeatActions(rt, func(checkT *rapid.T) {
			gotLim, okLim := GetEnforceProtoLimits(f)
			if okLim != hasLimits || gotLim != wantLimits {
				checkT.Fatalf("GetEnforceProtoLimits = (%v, %v), want (%v, %v)", gotLim, okLim, wantLimits, hasLimits)
			}
			if EffectiveProtoLimits(f) != wantLimits {
				checkT.Fatalf("EffectiveProtoLimits = %v, want %v", EffectiveProtoLimits(f), wantLimits)
			}
			gotCpp, okCpp := GetCppStringType(f)
			if okCpp != hasCpp || gotCpp != wantCpp {
				checkT.Fatalf("GetCppStringType = (%v, %v), want (%v, %v)", gotCpp, okCpp, wantCpp, hasCpp)
			}
			if (f.FieldPresence != nil) != hasPresence || f.GetFieldPresence() != wantPresence {
				checkT.Fatalf("FieldPresence = (%v, %v), want (%v, %v)", f.GetFieldPresence(), f.FieldPresence != nil, wantPresence, hasPresence)
			}
			if withUnknown9998 && !hasTag9998(f) {
				checkT.Fatalf("unrelated unknown tag 9998 dropped")
			}
		}, map[string]func(*rapid.T){
			"set_limits": func(stepT *rapid.T) {
				v := limitsGen.Draw(stepT, "limits")
				SetEnforceProtoLimits(f, v)
				wantLimits = v
				hasLimits = true
			},
			"clear_limits": func(*rapid.T) {
				ClearEnforceProtoLimits(f)
				wantLimits = ProtoLimitsUnknown
				hasLimits = false
			},
			"set_cpp_string_type": func(stepT *rapid.T) {
				v := cppStrGen.Draw(stepT, "cpp_string_type")
				SetCppStringType(f, v)
				wantCpp = v
				hasCpp = true
			},
			"set_field_presence": func(stepT *rapid.T) {
				fp := presenceGen.Draw(stepT, "field_presence")
				f.FieldPresence = fp.Enum()
				wantPresence = fp
				hasPresence = true
			},
			"roundtrip_wire": func(stepT *rapid.T) {
				hydrateBuiltIn := rapid.Bool().Draw(stepT, "hydrate_builtin")
				wire, err := (proto.MarshalOptions{AllowPartial: true, Deterministic: true}).Marshal(f)
				if err != nil {
					stepT.Fatalf("Marshal: %v", err)
				}
				var extRes protoregistry.ExtensionTypeResolver = new(protoregistry.Types)
				if hydrateBuiltIn {
					extRes = BuiltInExtensionResolver()
				}
				next := &descriptorpb.FeatureSet{}
				if err := (proto.UnmarshalOptions{AllowPartial: true, Resolver: extRes}).Unmarshal(wire, next); err != nil {
					stepT.Fatalf("Unmarshal: %v", err)
				}
				f = next
			},
		})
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
