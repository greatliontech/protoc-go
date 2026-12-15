package descriptor

import (
	"bytes"
	"math"
	"runtime"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func TestBuildFileDescriptorSetTopologicalOrderFallbackAndDefaults(t *testing.T) {
	t.Parallel()

	// Provide base.proto via FallbackResolver while supplying mid.proto and leaf.proto
	// in reverse topological order inside FileDescriptorSet!
	baseFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("common/base.proto"),
		Package: proto.String("common"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Tag"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:         proto.String("raw"),
						Number:       proto.Int32(1),
						Label:        descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:         descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum(),
						DefaultValue: proto.String(`\000\n\r\t\"\'\\\377hi`),
					},
					{
						Name:         proto.String("ratio"),
						Number:       proto.Int32(2),
						Label:        descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:         descriptorpb.FieldDescriptorProto_TYPE_DOUBLE.Enum(),
						DefaultValue: proto.String("-inf"),
					},
				},
			},
		},
	}
	baseSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{baseFDP},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(base) error: %v", err)
	}

	leafFDP := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("app/leaf.proto"),
		Package:    proto.String("app"),
		Dependency: []string{"app/mid.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Leaf"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("mid"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".app.Mid"),
					},
				},
			},
		},
	}
	midFDP := &descriptorpb.FileDescriptorProto{
		Name:             proto.String("app/mid.proto"),
		Package:          proto.String("app"),
		Dependency:       []string{"common/base.proto"},
		PublicDependency: []int32{0},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Mid"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("tag"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".common.Tag"),
					},
				},
			},
		},
	}

	// Supply leaf BEFORE mid to verify automatic topological ordering!
	appSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{leafFDP, midFDP},
	}, BuildOptions{Fallback: baseSet})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(leaf, mid) error: %v", err)
	}
	files := appSet.Files()
	if len(files) != 2 || files[0].Path() != "app/mid.proto" || files[1].Path() != "app/leaf.proto" {
		t.Fatalf("unexpected topological order: %v", files)
	}

	// Verify C-escaped bytes default value decoding & mutation isolation!
	baseFile, _ := baseSet.FileByPath("common/base.proto")
	rawField := baseFile.Messages().ByName("Tag").Fields().ByName("raw")
	wantBytes := []byte{0x00, '\n', '\r', '\t', '"', '\'', '\\', 0xff, 'h', 'i'}
	gotBytes := rawField.Default().Bytes()
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("bytes Default() = %x, want %x", gotBytes, wantBytes)
	}
	gotBytes[0] = 0xAA // mutate caller buffer
	if !bytes.Equal(rawField.Default().Bytes(), wantBytes) {
		t.Fatalf("mutating Default().Bytes() corrupted descriptor default")
	}

	ratioField := baseFile.Messages().ByName("Tag").Fields().ByName("ratio")
	if !math.IsInf(ratioField.Default().Float(), -1) {
		t.Fatalf("double -inf Default() = %v, want -Inf", ratioField.Default().Float())
	}

	// Verify import cycle detection!
	cycA := &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), Dependency: []string{"b.proto"}}
	cycB := &descriptorpb.FileDescriptorProto{Name: proto.String("b.proto"), Dependency: []string{"a.proto"}}
	if _, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{cycA, cycB}}, DefaultBuildOptions()); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got %v", err)
	}
}

func TestBytesDefaultRoundTripRapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.SliceOf(rapid.Byte()).Draw(rt, "raw")
		escaped := token.CEscapeBytes(raw)
		fdp := &descriptorpb.FileDescriptorProto{
			Name: proto.String("bytes_def.proto"),
			MessageType: []*descriptorpb.DescriptorProto{
				{
					Name: proto.String("B"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{
							Name:         proto.String("data"),
							Number:       proto.Int32(1),
							Label:        descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
							Type:         descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum(),
							DefaultValue: proto.String(escaped),
						},
					},
				},
			},
		}
		f, err := BuildFile(fdp, nil, DefaultBuildOptions(), nil)
		if err != nil {
			rt.Fatalf("BuildFile(%q) error: %v", escaped, err)
		}
		got := f.Messages().Get(0).Fields().Get(0).Default().Bytes()
		if !bytes.Equal(got, raw) {
			rt.Fatalf("Default().Bytes() mismatch:\ngot:  %x\nwant: %x", got, raw)
		}
		formatted := FormatDefaultValue(protoreflect.ValueOfBytes(raw), nil, protoreflect.BytesKind)
		if formatted != escaped {
			rt.Fatalf("FormatDefaultValue(BytesKind) = %q, want %q", formatted, escaped)
		}
	})

	for _, invalid := range []string{`\`, `\777`, `\x`, `\xZZ`, `\x100`, `\u12`, `\uD800`, `\q`} {
		badFDP := &descriptorpb.FileDescriptorProto{
			Name: proto.String("bad.proto"),
			MessageType: []*descriptorpb.DescriptorProto{
				{
					Name: proto.String("B"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{
							Name:         proto.String("data"),
							Number:       proto.Int32(1),
							Label:        descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
							Type:         descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum(),
							DefaultValue: proto.String(invalid),
						},
					},
				},
			},
		}
		if _, err := BuildFile(badFDP, nil, DefaultBuildOptions(), nil); err == nil {
			t.Errorf("BuildFile(default=%q) succeeded, want error", invalid)
		}
	}

	// Reject Go-only numeric syntax (+1, 1_000, 0b101, 0x, Infinity, NaN, 1.5f, 0x1p2) in int/float defaults!
	for _, badInt := range []string{"+1", "1_000", "0b101", "0x", "-0x"} {
		badFDP := &descriptorpb.FileDescriptorProto{
			Name: proto.String("bad_int.proto"),
			MessageType: []*descriptorpb.DescriptorProto{
				{Name: proto.String("M"), Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("x"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), DefaultValue: proto.String(badInt)},
				}},
			},
		}
		if _, err := BuildFile(badFDP, nil, DefaultBuildOptions(), nil); err == nil {
			t.Errorf("BuildFile(int32 default=%q) succeeded, want error", badInt)
		}
	}
	for _, badFloat := range []string{"+1.0", "1_000.5", "Infinity", "NaN", "1.5f", "0x1p2", "0x10", "-0x10", "1e"} {
		badFDP := &descriptorpb.FileDescriptorProto{
			Name: proto.String("bad_flt.proto"),
			MessageType: []*descriptorpb.DescriptorProto{
				{Name: proto.String("M"), Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("x"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_DOUBLE.Enum(), DefaultValue: proto.String(badFloat)},
				}},
			},
		}
		if _, err := BuildFile(badFDP, nil, DefaultBuildOptions(), nil); err == nil {
			t.Errorf("BuildFile(double default=%q) succeeded, want error", badFloat)
		}
	}

	// Leading-zero float/double defaults ("010") parse as decimal 10.0, never octal 8.0.
	decFloatFDP := &descriptorpb.FileDescriptorProto{
		Name: proto.String("dec_flt.proto"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("M"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("f"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_FLOAT.Enum(), DefaultValue: proto.String("010")},
					{Name: proto.String("d"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_DOUBLE.Enum(), DefaultValue: proto.String("-010")},
				},
			},
		},
	}
	decFloatFile, err := BuildFile(decFloatFDP, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(dec_flt) error: %v", err)
	}
	if got := decFloatFile.Messages().Get(0).Fields().ByName("f").Default().Float(); got != 10.0 {
		t.Fatalf("float default \"010\" = %v, want 10.0", got)
	}
	if got := decFloatFile.Messages().Get(0).Fields().ByName("d").Default().Float(); got != -10.0 {
		t.Fatalf("double default \"-010\" = %v, want -10.0", got)
	}

	// Reject out-of-bounds public_dependency / weak_dependency indices!
	if _, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:             proto.String("bad_pub.proto"),
		PublicDependency: []int32{0},
	}, nil, DefaultBuildOptions(), nil); err == nil {
		t.Fatalf("out-of-bounds public_dependency accepted")
	}

	// Verify nested FileOptions.Features and ResolvedFeatures() hydrate language/custom extensions
	// even when outer FileOptions has zero unknown fields!
	rawFeat := &descriptorpb.FeatureSet{}
	// Write (pb.cpp).string_type = CORD into raw unknown wire bytes on FeatureSet.
	rawFeat.ProtoReflect().SetUnknown([]byte{0xc2, 0x3e, 0x02, 0x10, 0x02})
	featFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("feat_hydrate.proto"),
		Syntax:  proto.String("editions"),
		Edition: descriptorpb.Edition_EDITION_2026.Enum(),
		Options: &descriptorpb.FileOptions{Features: rawFeat},
	}
	hf, err := BuildFile(featFDP, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(feat_hydrate) error: %v", err)
	}
	cppExt, _ := hf.extResolver.FindExtensionByNumber("google.protobuf.FeatureSet", 1000)
	if !hf.Options().(*descriptorpb.FileOptions).GetFeatures().ProtoReflect().Has(cppExt.TypeDescriptor()) {
		t.Fatalf("FileOptions.Features extension 1000 was not hydrated when outer FileOptions had empty unknown")
	}
	if !hf.ResolvedFeatures().ProtoReflect().Has(cppExt.TypeDescriptor()) {
		t.Fatalf("File.ResolvedFeatures() extension 1000 was not hydrated")
	}

	// Verify MapEntry linking (IsMap, MapKey, MapValue).
	mapFDP := &descriptorpb.FileDescriptorProto{
		Name:   proto.String("map.proto"),
		Syntax: proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Holder"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("labels"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".Holder.LabelsEntry"),
					},
				},
				NestedType: []*descriptorpb.DescriptorProto{
					{
						Name:    proto.String("LabelsEntry"),
						Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
						Field: []*descriptorpb.FieldDescriptorProto{
							{Name: proto.String("key"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
							{Name: proto.String("value"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum()},
						},
					},
				},
			},
		},
	}
	mf, err := BuildFile(mapFDP, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(map) error: %v", err)
	}
	labels := mf.Messages().ByName("Holder").Fields().ByName("labels")
	if !labels.IsMap() || labels.IsList() || labels.MapKey().Kind() != protoreflect.StringKind || labels.MapValue().Kind() != protoreflect.Int32Kind {
		t.Fatalf("map field reflection mismatch: IsMap=%v IsList=%v", labels.IsMap(), labels.IsList())
	}
}

func TestBuildImportVisibilityPlaceholderAndScoping(t *testing.T) {
	t.Parallel()
	// 1. Omitted option_dependency builds cleanly with placeholder FileDescriptor
	// when options are already interpreted, and fails if uninterpreted_option remains.
	omittedOptSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:             proto.String("app.proto"),
				Syntax:           proto.String("editions"),
				Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
				OptionDependency: []string{"opts/stripped.proto"},
				MessageType: []*descriptorpb.DescriptorProto{
					{Name: proto.String("App")},
				},
			},
		},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(omitted option_dependency) error: %v", err)
	}
	appFile, ok := omittedOptSet.FileByPath("app.proto")
	if !ok || appFile.OptionImports().Len() != 1 || !appFile.OptionImports().Get(0).IsPlaceholder() || appFile.OptionImports().Get(0).Path() != "opts/stripped.proto" {
		t.Fatalf("OptionImports placeholder mismatch: %+v", appFile.OptionImports().Get(0))
	}

	if _, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:             proto.String("uninterpreted.proto"),
		Syntax:           proto.String("editions"),
		Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
		OptionDependency: []string{"opts/missing.proto"},
		Options: &descriptorpb.FileOptions{
			UninterpretedOption: []*descriptorpb.UninterpretedOption{
				{Name: []*descriptorpb.UninterpretedOption_NamePart{{NamePart: proto.String("foo"), IsExtension: proto.Bool(true)}}},
			},
		},
	}, nil, DefaultBuildOptions(), nil); err == nil {
		t.Fatalf("missing option_dependency with uninterpreted_option succeeded, want error")
	}

	// 2. Symbols from private transitive imports and option_dependency must NOT be
	// visible for field/RPC linking, whereas public_dependency re-exports ARE visible.
	privLeaf := &descriptorpb.FileDescriptorProto{
		Name:        proto.String("priv_leaf.proto"),
		Package:     proto.String("leaf"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Secret")}},
	}
	pubLeaf := &descriptorpb.FileDescriptorProto{
		Name:        proto.String("pub_leaf.proto"),
		Package:     proto.String("pub"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Exported")}},
	}
	optLeaf := &descriptorpb.FileDescriptorProto{
		Name:        proto.String("opt_leaf.proto"),
		Package:     proto.String("optpkg"),
		Syntax:      proto.String("editions"),
		Edition:     descriptorpb.Edition_EDITION_2024.Enum(),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("OptOnly")}},
	}
	mid := &descriptorpb.FileDescriptorProto{
		Name:             proto.String("mid.proto"),
		Package:          proto.String("mid"),
		Dependency:       []string{"priv_leaf.proto", "pub_leaf.proto"},
		PublicDependency: []int32{1}, // only pub_leaf.proto is public!
	}

	if _, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			privLeaf, pubLeaf, mid,
			{
				Name:       proto.String("ok_consumer.proto"),
				Dependency: []string{"mid.proto"},
				MessageType: []*descriptorpb.DescriptorProto{
					{Name: proto.String("UsePub"), Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("x"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".pub.Exported")},
					}},
				},
			},
		},
	}, DefaultBuildOptions()); err != nil {
		t.Fatalf("transitive public_dependency should be visible: %v", err)
	}

	if _, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			privLeaf, pubLeaf, mid,
			{
				Name:       proto.String("bad_priv_consumer.proto"),
				Dependency: []string{"mid.proto"},
				MessageType: []*descriptorpb.DescriptorProto{
					{Name: proto.String("UsePriv"), Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("x"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".leaf.Secret")},
					}},
				},
			},
		},
	}, DefaultBuildOptions()); err == nil {
		t.Fatalf("private transitive import type should be rejected")
	}

	if _, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			optLeaf,
			{
				Name:             proto.String("bad_opt_consumer.proto"),
				Syntax:           proto.String("editions"),
				Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
				OptionDependency: []string{"opt_leaf.proto"},
				MessageType: []*descriptorpb.DescriptorProto{
					{Name: proto.String("UseOpt"), Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("x"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".optpkg.OptOnly")},
					}},
				},
			},
		},
	}, DefaultBuildOptions()); err == nil {
		t.Fatalf("option_dependency type should be rejected for runtime field linking")
	}

	// 3. C++ non-backtracking relative symbol lookup (`type-only` on type_name vs
	// `unrestricted` on extendee / RPC types).
	relFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("rel.proto"),
		Package: proto.String("pkg"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Bar"),
				NestedType: []*descriptorpb.DescriptorProto{
					{Name: proto.String("Baz")},
				},
			},
			{
				Name: proto.String("Foo"),
				Field: []*descriptorpb.FieldDescriptorProto{
					// Same-named field "Bar" is skipped by type-only lookup, resolving to pkg.Bar!
					{Name: proto.String("Bar"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String("Bar")},
					// Non-aggregate field "Bar" is skipped on compound "Bar.Baz", resolving to pkg.Bar.Baz!
					{Name: proto.String("baz"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String("Bar.Baz")},
				},
			},
		},
	}
	relFile, err := BuildFile(relFDP, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(rel.proto) error: %v", err)
	}
	foo := relFile.Messages().ByName("Foo")
	if got := foo.Fields().ByName("Bar").Message().FullName(); got != "pkg.Bar" {
		t.Fatalf("Foo.Bar resolved to %s, want pkg.Bar", got)
	}
	if got := foo.Fields().ByName("baz").Message().FullName(); got != "pkg.Bar.Baz" {
		t.Fatalf("Foo.baz resolved to %s, want pkg.Bar.Baz", got)
	}

	// Aggregate shadowing without backtracking: nested empty `message Bar {}` inside
	// `Shadow` locks onto `pkg.Shadow.Bar` and rejects `Bar.Baz` without falling back to `pkg.Bar.Baz`.
	if _, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("shadow.proto"),
		Package: proto.String("pkg"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("Bar"), NestedType: []*descriptorpb.DescriptorProto{{Name: proto.String("Baz")}}},
			{
				Name:       proto.String("Shadow"),
				NestedType: []*descriptorpb.DescriptorProto{{Name: proto.String("Bar")}},
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("x"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String("Bar.Baz")},
				},
			},
		},
	}, nil, DefaultBuildOptions(), nil); err == nil {
		t.Fatalf("shadowed aggregate Bar.Baz should fail without backtracking")
	}

	// Unrestricted lookup on `extendee` hits same-named extension `Target` in `Outer`
	// and rejects it as a non-message rather than backtracking to `pkg.Target`.
	if _, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("ext_shadow.proto"),
		Package: proto.String("pkg"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:           proto.String("Target"),
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1), End: proto.Int32(200)}},
			},
			{
				Name: proto.String("Outer"),
				Extension: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("Target"), Number: proto.Int32(100), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), Extendee: proto.String("Target")},
				},
			},
		},
	}, nil, DefaultBuildOptions(), nil); err == nil {
		t.Fatalf("unrestricted extendee lookup should hit Outer.Target and fail")
	}
}

func TestExplicitDefaultValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		fdp  *descriptorpb.FileDescriptorProto
	}{
		{
			name: "repeated_default",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("rep.proto"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("xs"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), DefaultValue: proto.String("1")},
					},
				}},
			},
		},
		{
			name: "message_default",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("msg_def.proto"),
				MessageType: []*descriptorpb.DescriptorProto{
					{Name: proto.String("Sub")},
					{
						Name: proto.String("M"),
						Field: []*descriptorpb.FieldDescriptorProto{
							{Name: proto.String("sub"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".Sub"), DefaultValue: proto.String("")},
						},
					},
				},
			},
		},
		{
			name: "proto3_explicit_default",
			fdp: &descriptorpb.FileDescriptorProto{
				Name:   proto.String("p3_def.proto"),
				Syntax: proto.String("proto3"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name:      proto.String("M"),
					OneofDecl: []*descriptorpb.OneofDescriptorProto{{Name: proto.String("_x")}},
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("x"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), Proto3Optional: proto.Bool(true), OneofIndex: proto.Int32(0), DefaultValue: proto.String("5")},
					},
				}},
			},
		},
		{
			name: "editions_implicit_presence_default",
			fdp: &descriptorpb.FileDescriptorProto{
				Name:    proto.String("ed_imp_def.proto"),
				Syntax:  proto.String("editions"),
				Edition: descriptorpb.Edition_EDITION_2023.Enum(),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					Field: []*descriptorpb.FieldDescriptorProto{{
						Name:         proto.String("x"),
						Number:       proto.Int32(1),
						Label:        descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:         descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
						DefaultValue: proto.String("5"),
						Options: &descriptorpb.FieldOptions{
							Features: &descriptorpb.FeatureSet{
								FieldPresence: descriptorpb.FeatureSet_IMPLICIT.Enum(),
							},
						},
					}},
				}},
			},
		},
		{
			name: "empty_enum",
			fdp: &descriptorpb.FileDescriptorProto{
				Name:     proto.String("empty_enum.proto"),
				EnumType: []*descriptorpb.EnumDescriptorProto{{Name: proto.String("Empty")}},
			},
		},
		{
			name: "invalid_field_label",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("bad_lbl.proto"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("x"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_Label(99).Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum()},
					},
				}},
			},
		},
		{
			name: "invalid_field_type",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("bad_typ.proto"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("x"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_Type(99).Enum()},
					},
				}},
			},
		},
		{
			name: "primitive_with_type_name",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("prim_tn.proto"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("x"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), TypeName: proto.String(".Foo")},
					},
				}},
			},
		},
		{
			name: "malformed_map_entry_missing_value",
			fdp: &descriptorpb.FileDescriptorProto{
				Name:   proto.String("bad_map.proto"),
				Syntax: proto.String("proto3"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("Holder"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("m"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".Holder.MEntry")},
					},
					NestedType: []*descriptorpb.DescriptorProto{{
						Name:    proto.String("MEntry"),
						Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
						Field: []*descriptorpb.FieldDescriptorProto{
							{Name: proto.String("key"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
						},
					}},
				}},
			},
		},
		{
			name: "malformed_map_entry_bytes_key",
			fdp: &descriptorpb.FileDescriptorProto{
				Name:   proto.String("bad_map_key.proto"),
				Syntax: proto.String("proto3"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("Holder"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("m"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".Holder.MEntry")},
					},
					NestedType: []*descriptorpb.DescriptorProto{{
						Name:    proto.String("MEntry"),
						Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
						Field: []*descriptorpb.FieldDescriptorProto{
							{Name: proto.String("key"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum()},
							{Name: proto.String("value"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
						},
					}},
				}},
			},
		},
		{
			name: "malformed_map_entry_group_value",
			fdp: &descriptorpb.FileDescriptorProto{
				Name:   proto.String("bad_map_group_val.proto"),
				Syntax: proto.String("proto2"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("Holder"),
					NestedType: []*descriptorpb.DescriptorProto{{
						Name:    proto.String("MEntry"),
						Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
						Field: []*descriptorpb.FieldDescriptorProto{
							{Name: proto.String("key"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
							{Name: proto.String("value"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_GROUP.Enum(), TypeName: proto.String(".Holder.MEntry.Value")},
						},
						NestedType: []*descriptorpb.DescriptorProto{{
							Name: proto.String("Value"),
						}},
					}},
				}},
			},
		},
	}
	for _, tc := range cases {
		if _, err := BuildFile(tc.fdp, nil, DefaultBuildOptions(), nil); err == nil {
			t.Errorf("%s: BuildFile succeeded, want error", tc.name)
		}
	}

	// Unlinked FileDescriptorProto with Type == nil infers MessageKind/EnumKind from TypeName!
	unlinkedFile, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("unlinked.proto"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("Sub")},
			{
				Name: proto.String("Holder"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("sub"), Number: proto.Int32(1), TypeName: proto.String("Sub")},
				},
			},
		},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(unlinked Type==nil) error: %v", err)
	}
	if got := unlinkedFile.Messages().ByName("Holder").Fields().ByName("sub").Kind(); got != protoreflect.MessageKind {
		t.Fatalf("unlinked field Kind() = %v, want MessageKind", got)
	}

	// Verify FallbackFunc adapter (including nil FallbackFunc) and uninterpreted options rejection on enums / enum values.
	var nilFB FallbackFunc
	if _, err := nilFB.FindFileByPath("unlinked.proto"); err == nil {
		t.Fatalf("nil FallbackFunc.FindFileByPath succeeded")
	}
	fbCalled := false
	fbOpts := BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			if path == "unlinked.proto" {
				fbCalled = true
				return unlinkedFile, nil
			}
			return nil, nil
		}),
	}
	if _, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:       proto.String("use_fb.proto"),
			Dependency: []string{"unlinked.proto"},
		}},
	}, fbOpts); err != nil || !fbCalled {
		t.Fatalf("FallbackResolverFunc BuildFileDescriptorSet = %v (called=%v)", err, fbCalled)
	}

	uninterpOpt := []*descriptorpb.UninterpretedOption{{
		Name: []*descriptorpb.UninterpretedOption_NamePart{{NamePart: proto.String("foo"), IsExtension: proto.Bool(false)}},
	}}
	for _, enumFDP := range []*descriptorpb.FileDescriptorProto{
		{
			Name:             proto.String("enum_opt_uninterp.proto"),
			Syntax:           proto.String("editions"),
			Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
			OptionDependency: []string{"missing_opt.proto"},
			EnumType: []*descriptorpb.EnumDescriptorProto{{
				Name:    proto.String("E"),
				Options: &descriptorpb.EnumOptions{UninterpretedOption: uninterpOpt},
				Value:   []*descriptorpb.EnumValueDescriptorProto{{Name: proto.String("Z"), Number: proto.Int32(0)}},
			}},
		},
		{
			Name:             proto.String("enum_val_uninterp.proto"),
			Syntax:           proto.String("editions"),
			Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
			OptionDependency: []string{"missing_opt.proto"},
			EnumType: []*descriptorpb.EnumDescriptorProto{{
				Name: proto.String("E"),
				Value: []*descriptorpb.EnumValueDescriptorProto{{
					Name:    proto.String("Z"),
					Number:  proto.Int32(0),
					Options: &descriptorpb.EnumValueOptions{UninterpretedOption: uninterpOpt},
				}},
			}},
		},
	} {
		if _, err := BuildFile(enumFDP, nil, DefaultBuildOptions(), nil); err == nil {
			t.Fatalf("expected BuildFile(%s) to reject uninterpreted enum options", enumFDP.GetName())
		}
	}
}

func TestCyclicFileDescriptorNilElementsAndDepthLimit(t *testing.T) {
	t.Parallel()

	// 1. Cyclic pre-built *File graph must return an explicit cycle error in NewSet & Fallback.
	fA := &File{path: "cyc_a.proto"}
	fB := &File{path: "cyc_b.proto"}
	fA.imports = fileImports{items: []protoreflect.FileImport{{FileDescriptor: fB}}}
	fB.imports = fileImports{items: []protoreflect.FileImport{{FileDescriptor: fA}}}
	if _, err := NewSet(fA); err == nil {
		t.Fatal("NewSet on cyclic FileDescriptor graph succeeded, want cycle error")
	}
	fbOpts := BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			if path == "cyc_a.proto" {
				return fA, nil
			}
			return nil, nil
		}),
	}
	if _, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:       proto.String("importer.proto"),
			Dependency: []string{"cyc_a.proto"},
		}},
	}, fbOpts); err == nil {
		t.Fatal("BuildFileDescriptorSet with cyclic Fallback succeeded, want cycle error")
	}

	// 2. Nil slice elements in untrusted FileDescriptorProto inputs must return errors instead of panicking.
	nilCases := []struct {
		name string
		fdp  *descriptorpb.FileDescriptorProto
	}{
		{name: "nil_enum", fdp: &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), EnumType: []*descriptorpb.EnumDescriptorProto{nil}}},
		{name: "nil_enum_val", fdp: &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), EnumType: []*descriptorpb.EnumDescriptorProto{{Name: proto.String("E"), Value: []*descriptorpb.EnumValueDescriptorProto{nil}}}}},
		{name: "nil_msg", fdp: &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), MessageType: []*descriptorpb.DescriptorProto{nil}}},
		{name: "nil_nested_msg", fdp: &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("M"), NestedType: []*descriptorpb.DescriptorProto{nil}}}}},
		{name: "nil_field", fdp: &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("M"), Field: []*descriptorpb.FieldDescriptorProto{nil}}}}},
		{name: "nil_oneof", fdp: &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("M"), OneofDecl: []*descriptorpb.OneofDescriptorProto{nil}}}}},
		{name: "nil_ext_range", fdp: &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("M"), ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{nil}}}}},
		{name: "nil_extension", fdp: &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), Extension: []*descriptorpb.FieldDescriptorProto{nil}}},
		{name: "nil_service", fdp: &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), Service: []*descriptorpb.ServiceDescriptorProto{nil}}},
		{name: "nil_method", fdp: &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), Service: []*descriptorpb.ServiceDescriptorProto{{Name: proto.String("S"), Method: []*descriptorpb.MethodDescriptorProto{nil}}}}},
	}
	for _, tc := range nilCases {
		if _, err := BuildFile(tc.fdp, nil, DefaultBuildOptions(), nil); err == nil {
			t.Errorf("%s: BuildFile succeeded on nil element, want error", tc.name)
		}
	}

	// 3. Message nesting depth exceeding maxDescriptorMessageDepth returns an error without stack overflow.
	rootMsg := &descriptorpb.DescriptorProto{Name: proto.String("M0")}
	cur := rootMsg
	for i := 1; i <= maxDescriptorMessageDepth+5; i++ {
		next := &descriptorpb.DescriptorProto{Name: proto.String("M")}
		cur.NestedType = []*descriptorpb.DescriptorProto{next}
		cur = next
	}
	deepFDP := &descriptorpb.FileDescriptorProto{
		Name:        proto.String("deep.proto"),
		MessageType: []*descriptorpb.DescriptorProto{rootMsg},
	}
	if _, err := BuildFile(deepFDP, nil, DefaultBuildOptions(), nil); err == nil {
		t.Fatal("BuildFile succeeded on excessively nested message graph, want depth error")
	}
	HydrateOptions(deepFDP, nil)

	// 4. Cross-file colliding extension FullNames on distinct (extendee, field_number) pairs
	// and MessageSet type extensions must index each distinct (extendee, number) and bind each
	// MessageSet message's own ExtensionType in NewTypes / NewPartialSet.
	baseFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("base.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto2"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:           proto.String("TargetA"),
				Options:        &descriptorpb.MessageOptions{MessageSetWireFormat: proto.Bool(true)},
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(100), End: proto.Int32(200)}},
			},
			{
				Name:           proto.String("TargetB"),
				Options:        &descriptorpb.MessageOptions{MessageSetWireFormat: proto.Bool(true)},
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(100), End: proto.Int32(200)}},
			},
		},
	}
	setA, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			baseFDP,
			{
				Name:       proto.String("ext_a.proto"),
				Package:    proto.String("acme"),
				Syntax:     proto.String("proto2"),
				Dependency: []string{"base.proto"},
				Extension: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("shared_ext"),
					Extendee: proto.String(".acme.TargetA"),
					Number:   proto.Int32(101),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
				}},
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("Carrier"),
					Extension: []*descriptorpb.FieldDescriptorProto{{
						Name:     proto.String("message_set_extension"),
						Extendee: proto.String(".acme.TargetA"),
						Number:   proto.Int32(111),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".acme.Carrier"),
					}},
				}},
			},
		},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatal(err)
	}
	setB, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			baseFDP,
			{
				Name:       proto.String("ext_b.proto"),
				Package:    proto.String("acme"),
				Syntax:     proto.String("proto2"),
				Dependency: []string{"base.proto"},
				Extension: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("shared_ext"),
					Extendee: proto.String(".acme.TargetB"),
					Number:   proto.Int32(102),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				}},
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("Carrier"),
					Extension: []*descriptorpb.FieldDescriptorProto{{
						Name:     proto.String("message_set_extension"),
						Extendee: proto.String(".acme.TargetB"),
						Number:   proto.Int32(112),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".acme.Carrier"),
					}},
				}},
			},
		},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatal(err)
	}
	baseF, _ := setA.FileByPath("base.proto")
	extFileA, _ := setA.FileByPath("ext_a.proto")
	extFileB, _ := setB.FileByPath("ext_b.proto")
	typesReg, err := NewTypes(baseF, extFileA, extFileB)
	if err != nil {
		t.Fatal(err)
	}
	xtB, err := typesReg.FindExtensionByNumber("acme.TargetB", 102)
	if err != nil || xtB == nil || xtB.TypeDescriptor().ParentFile().Path() != "ext_b.proto" {
		t.Fatalf("FindExtensionByNumber(acme.TargetB, 102) = (%v, %v), want ext_b.proto extension", xtB, err)
	}
	msXT, err := typesReg.FindMessageSetExtension("acme.TargetB", "acme.Carrier")
	if err != nil || msXT == nil || msXT.TypeDescriptor().ParentFile().Path() != "ext_b.proto" || msXT.TypeDescriptor().Number() != 112 {
		t.Fatalf("FindMessageSetExtension(acme.TargetB, acme.Carrier) = (%v, %v), want ext_b.proto #112", msXT, err)
	}

	// 5. BuildFile / ToRuntimeProto must prioritize self and visible RuntimeDeps ∪ OptionDeps
	// over private non-public transitive dependencies (and ignore transitive OptionImports).
	rawOpt := protowire.AppendTag(nil, 50001, protowire.BytesType)
	rawOpt = protowire.AppendString(rawOpt, "SECRET_SRC_PAYLOAD")
	appMsgOpts := &descriptorpb.MessageOptions{}
	appMsgOpts.ProtoReflect().SetUnknown(rawOpt)

	prioSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:    proto.String("google/protobuf/descriptor.proto"),
				Package: proto.String("google.protobuf"),
				Syntax:  proto.String("proto2"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name:           proto.String("MessageOptions"),
					ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1000), End: proto.Int32(536870912)}},
				}},
			},
			{
				Name:       proto.String("priv_ext.proto"),
				Package:    proto.String("acme.priv"),
				Syntax:     proto.String("editions"),
				Edition:    descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency: []string{"google/protobuf/descriptor.proto"},
				Extension: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("rt_tag"),
					Extendee: proto.String(".google.protobuf.MessageOptions"),
					Number:   proto.Int32(50001),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				}},
			},
			{
				Name:       proto.String("mid.proto"),
				Package:    proto.String("acme.mid"),
				Syntax:     proto.String("editions"),
				Edition:    descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency: []string{"priv_ext.proto"},
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("MidMsg"),
				}},
			},
			{
				Name:       proto.String("real_ext.proto"),
				Package:    proto.String("acme.real"),
				Syntax:     proto.String("editions"),
				Edition:    descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency: []string{"google/protobuf/descriptor.proto"},
				Extension: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("src_tag"),
					Extendee: proto.String(".google.protobuf.MessageOptions"),
					Number:   proto.Int32(50001),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
					Options:  &descriptorpb.FieldOptions{Retention: descriptorpb.FieldOptions_RETENTION_SOURCE.Enum()},
				}},
			},
			{
				Name:             proto.String("app.proto"),
				Package:          proto.String("acme.app"),
				Syntax:           proto.String("editions"),
				Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency:       []string{"mid.proto"},
				OptionDependency: []string{"real_ext.proto"},
				MessageType: []*descriptorpb.DescriptorProto{{
					Name:    proto.String("AppMsg"),
					Options: appMsgOpts,
				}},
			},
		},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatal(err)
	}
	appFile, _ := prioSet.FileByPath("app.proto")
	rtAppBytes, err := proto.Marshal(appFile.ToRuntimeProto())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rtAppBytes), "SECRET_SRC_PAYLOAD") {
		t.Fatalf("app.proto ToRuntimeProto() leaked RETENTION_SOURCE option due to private transitive #50001 hijack")
	}
}

func BenchmarkBuildFileDescriptorSet(b *testing.B) {
	fds := &descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:    proto.String("acme/common.proto"),
				Package: proto.String("acme.common"),
				Syntax:  proto.String("editions"),
				Edition: descriptorpb.Edition_EDITION_2024.Enum(),
				EnumType: []*descriptorpb.EnumDescriptorProto{{
					Name: proto.String("Status"),
					Value: []*descriptorpb.EnumValueDescriptorProto{
						{Name: proto.String("STATUS_UNSPECIFIED"), Number: proto.Int32(0)},
						{Name: proto.String("STATUS_ACTIVE"), Number: proto.Int32(1)},
					},
				}},
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("Tag"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("key"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
						{Name: proto.String("value"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
					},
				}},
			},
			{
				Name:       proto.String("acme/item.proto"),
				Package:    proto.String("acme.item"),
				Syntax:     proto.String("editions"),
				Edition:    descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency: []string{"acme/common.proto"},
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("Item"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{Name: proto.String("id"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()},
						{Name: proto.String("status"), Number: proto.Int32(2), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(), TypeName: proto.String(".acme.common.Status")},
						{Name: proto.String("tags"), Number: proto.Int32(3), Label: descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(), Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".acme.common.Tag")},
					},
				}},
			},
			{
				Name:       proto.String("acme/service.proto"),
				Package:    proto.String("acme.svc"),
				Syntax:     proto.String("editions"),
				Edition:    descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency: []string{"acme/item.proto"},
				Service: []*descriptorpb.ServiceDescriptorProto{{
					Name: proto.String("ItemService"),
					Method: []*descriptorpb.MethodDescriptorProto{{
						Name:       proto.String("GetItem"),
						InputType:  proto.String(".acme.item.Item"),
						OutputType: proto.String(".acme.item.Item"),
					}},
				}},
			},
		},
	}
	opts := DefaultBuildOptions()
	b.ReportAllocs()
	for b.Loop() {
		set, err := BuildFileDescriptorSet(fds, opts)
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(set)
	}
}
