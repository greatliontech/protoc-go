package descriptor

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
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

	// Verify import cycle detection via structured *Error!
	cycA := &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), Dependency: []string{"b.proto"}}
	cycB := &descriptorpb.FileDescriptorProto{Name: proto.String("b.proto"), Dependency: []string{"a.proto"}}
	_, cycErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{cycA, cycB}}, DefaultBuildOptions())
	assertDescErr(t, cycErr, ErrImportCycle, "b.proto", "", "a.proto")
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
		_, err := BuildFile(badFDP, nil, DefaultBuildOptions(), nil)
		assertDescErr(t, err, ErrInvalidDefault, "bad.proto", "B.data", "")
		if !errors.Is(err, token.ErrInvalidEscape) {
			t.Errorf("BuildFile(default=%q) error %v missing token.ErrInvalidEscape", invalid, err)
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
		_, err := BuildFile(badFDP, nil, DefaultBuildOptions(), nil)
		assertDescErr(t, err, ErrInvalidDefault, "bad_int.proto", "M.x", "")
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
		_, err := BuildFile(badFDP, nil, DefaultBuildOptions(), nil)
		assertDescErr(t, err, ErrInvalidDefault, "bad_flt.proto", "M.x", "")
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
	_, pubBoundsErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:             proto.String("bad_pub.proto"),
		PublicDependency: []int32{0},
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, pubBoundsErr, ErrInvalidDescriptor, "bad_pub.proto", "", "")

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

	_, uninterpErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:             proto.String("uninterpreted.proto"),
		Syntax:           proto.String("editions"),
		Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
		OptionDependency: []string{"opts/missing.proto"},
		Options: &descriptorpb.FileOptions{
			UninterpretedOption: []*descriptorpb.UninterpretedOption{
				{Name: []*descriptorpb.UninterpretedOption_NamePart{{NamePart: proto.String("foo"), IsExtension: proto.Bool(true)}}},
			},
		},
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, uninterpErr, ErrUnresolvedImport, "uninterpreted.proto", "", "opts/missing.proto")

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

	_, privConsumerErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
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
	}, DefaultBuildOptions())
	assertDescErr(t, privConsumerErr, ErrUnresolvedSymbol, "bad_priv_consumer.proto", "UsePriv.x", "")

	_, optConsumerErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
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
	}, DefaultBuildOptions())
	assertDescErr(t, optConsumerErr, ErrUnresolvedSymbol, "bad_opt_consumer.proto", "UseOpt.x", "")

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
	}, nil, DefaultBuildOptions(), nil); !errors.Is(err, ErrUnresolvedSymbol) {
		t.Fatalf("shadowed aggregate Bar.Baz err = %v, want ErrUnresolvedSymbol", err)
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
	}, nil, DefaultBuildOptions(), nil); !errors.Is(err, ErrInvalidDescriptor) {
		t.Fatalf("unrestricted extendee lookup err = %v, want ErrInvalidDescriptor", err)
	}
}

func TestExplicitDefaultValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		fdp     *descriptorpb.FileDescriptorProto
		wantErr error
	}{
		{
			name:    "repeated_default",
			wantErr: ErrInvalidDefault,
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
			name:    "message_default",
			wantErr: ErrInvalidDefault,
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
			name:    "proto3_explicit_default",
			wantErr: ErrInvalidDefault,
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
			name:    "editions_implicit_presence_default",
			wantErr: ErrInvalidDefault,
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
			name:    "empty_enum",
			wantErr: ErrInvalidDescriptor,
			fdp: &descriptorpb.FileDescriptorProto{
				Name:     proto.String("empty_enum.proto"),
				EnumType: []*descriptorpb.EnumDescriptorProto{{Name: proto.String("Empty")}},
			},
		},
		{
			name:    "invalid_field_label",
			wantErr: ErrInvalidDescriptor,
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
			name:    "invalid_field_type",
			wantErr: ErrInvalidDescriptor,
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
			name:    "primitive_with_type_name",
			wantErr: ErrInvalidDescriptor,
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
			name:    "malformed_map_entry_missing_value",
			wantErr: ErrInvalidDescriptor,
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
			name:    "malformed_map_entry_bytes_key",
			wantErr: ErrInvalidDescriptor,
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
			name:    "malformed_map_entry_group_value",
			wantErr: ErrInvalidDescriptor,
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
		_, err := BuildFile(tc.fdp, nil, DefaultBuildOptions(), nil)
		var de *Error
		if !errors.Is(err, tc.wantErr) || !errors.As(err, &de) {
			t.Errorf("%s: BuildFile err = %v, want %v (*Error)", tc.name, err, tc.wantErr)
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
	if _, err := nilFB.FindFileByPath("unlinked.proto"); !errors.Is(err, protoregistry.NotFound) {
		t.Fatalf("nil FallbackFunc.FindFileByPath err = %v, want protoregistry.NotFound", err)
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
		_, err := BuildFile(enumFDP, nil, DefaultBuildOptions(), nil)
		assertDescErr(t, err, ErrUnresolvedImport, enumFDP.GetName(), "", "missing_opt.proto")
	}
}

func TestCyclicFileDescriptorNilElementsAndDepthLimit(t *testing.T) {
	t.Parallel()

	// 1. Cyclic pre-built *File graph must return an explicit cycle error in NewSet & Fallback.
	fA := &File{path: "cyc_a.proto"}
	fB := &File{path: "cyc_b.proto"}
	fA.imports = fileImports{items: []protoreflect.FileImport{{FileDescriptor: fB}}}
	fB.imports = fileImports{items: []protoreflect.FileImport{{FileDescriptor: fA}}}
	if _, err := NewSet(fA); !errors.Is(err, ErrImportCycle) {
		t.Fatalf("NewSet on cyclic FileDescriptor graph err = %v, want ErrImportCycle", err)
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
	}, fbOpts); !errors.Is(err, ErrImportCycle) {
		t.Fatalf("BuildFileDescriptorSet with cyclic Fallback err = %v, want ErrImportCycle", err)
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
		_, err := BuildFile(tc.fdp, nil, DefaultBuildOptions(), nil)
		var de *Error
		if !errors.Is(err, ErrInvalidDescriptor) || !errors.As(err, &de) {
			t.Errorf("%s: BuildFile on nil element err = %v, want ErrInvalidDescriptor (*Error)", tc.name, err)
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
	if _, err := BuildFile(deepFDP, nil, DefaultBuildOptions(), nil); !errors.Is(err, ErrInvalidDescriptor) {
		t.Fatalf("BuildFile on excessively nested message graph err = %v, want ErrInvalidDescriptor", err)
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

type scalarDefaultRoundTripSpec struct {
	pbType     descriptorpb.FieldDescriptorProto_Type
	kind       protoreflect.Kind
	typeName   *string
	defaultStr string
	check      func(rt *rapid.T, fd protoreflect.FieldDescriptor)
}

func formatSignedHexLiteral(v int64) string {
	if v < 0 {
		var u uint64
		if v == math.MinInt64 {
			u = uint64(1) << 63
		} else {
			u = uint64(-v)
		}
		return "-0x" + strconv.FormatUint(u, 16)
	}
	return "0x" + strconv.FormatUint(uint64(v), 16)
}

func TestScalarAndEnumDefaultRoundTripRapid(t *testing.T) {
	t.Parallel()

	boolBranch := rapid.Custom(func(rt *rapid.T) scalarDefaultRoundTripSpec {
		v := rapid.Bool().Draw(rt, "bool_val")
		return scalarDefaultRoundTripSpec{
			pbType:     descriptorpb.FieldDescriptorProto_TYPE_BOOL,
			kind:       protoreflect.BoolKind,
			defaultStr: FormatDefaultValue(protoreflect.ValueOfBool(v), nil, protoreflect.BoolKind),
			check: func(rt *rapid.T, fd protoreflect.FieldDescriptor) {
				if got := fd.Default().Bool(); got != v {
					rt.Fatalf("Bool Default() = %v, want %v", got, v)
				}
			},
		}
	})

	int32Branch := rapid.Custom(func(rt *rapid.T) scalarDefaultRoundTripSpec {
		pbType := rapid.SampledFrom([]descriptorpb.FieldDescriptorProto_Type{
			descriptorpb.FieldDescriptorProto_TYPE_INT32,
			descriptorpb.FieldDescriptorProto_TYPE_SINT32,
			descriptorpb.FieldDescriptorProto_TYPE_SFIXED32,
		}).Draw(rt, "i32_type")
		kind := protoreflect.Kind(pbType)
		v := rapid.Int32().Draw(rt, "i32_val")
		defStr := rapid.SampledFrom([]string{
			FormatDefaultValue(protoreflect.ValueOfInt32(v), nil, kind),
			formatSignedHexLiteral(int64(v)),
		}).Draw(rt, "i32_repr")
		return scalarDefaultRoundTripSpec{
			pbType:     pbType,
			kind:       kind,
			defaultStr: defStr,
			check: func(rt *rapid.T, fd protoreflect.FieldDescriptor) {
				if got := fd.Default().Int(); got != int64(v) {
					rt.Fatalf("Int32 Default(%q) = %d, want %d", defStr, got, v)
				}
			},
		}
	})

	int64Branch := rapid.Custom(func(rt *rapid.T) scalarDefaultRoundTripSpec {
		pbType := rapid.SampledFrom([]descriptorpb.FieldDescriptorProto_Type{
			descriptorpb.FieldDescriptorProto_TYPE_INT64,
			descriptorpb.FieldDescriptorProto_TYPE_SINT64,
			descriptorpb.FieldDescriptorProto_TYPE_SFIXED64,
		}).Draw(rt, "i64_type")
		kind := protoreflect.Kind(pbType)
		v := rapid.Int64().Draw(rt, "i64_val")
		defStr := rapid.SampledFrom([]string{
			FormatDefaultValue(protoreflect.ValueOfInt64(v), nil, kind),
			formatSignedHexLiteral(v),
		}).Draw(rt, "i64_repr")
		return scalarDefaultRoundTripSpec{
			pbType:     pbType,
			kind:       kind,
			defaultStr: defStr,
			check: func(rt *rapid.T, fd protoreflect.FieldDescriptor) {
				if got := fd.Default().Int(); got != v {
					rt.Fatalf("Int64 Default(%q) = %d, want %d", defStr, got, v)
				}
			},
		}
	})

	uint32Branch := rapid.Custom(func(rt *rapid.T) scalarDefaultRoundTripSpec {
		pbType := rapid.SampledFrom([]descriptorpb.FieldDescriptorProto_Type{
			descriptorpb.FieldDescriptorProto_TYPE_UINT32,
			descriptorpb.FieldDescriptorProto_TYPE_FIXED32,
		}).Draw(rt, "u32_type")
		kind := protoreflect.Kind(pbType)
		v := rapid.Uint32().Draw(rt, "u32_val")
		defStr := rapid.SampledFrom([]string{
			FormatDefaultValue(protoreflect.ValueOfUint32(v), nil, kind),
			"0x" + strconv.FormatUint(uint64(v), 16),
		}).Draw(rt, "u32_repr")
		return scalarDefaultRoundTripSpec{
			pbType:     pbType,
			kind:       kind,
			defaultStr: defStr,
			check: func(rt *rapid.T, fd protoreflect.FieldDescriptor) {
				if got := fd.Default().Uint(); got != uint64(v) {
					rt.Fatalf("Uint32 Default(%q) = %d, want %d", defStr, got, v)
				}
			},
		}
	})

	uint64Branch := rapid.Custom(func(rt *rapid.T) scalarDefaultRoundTripSpec {
		pbType := rapid.SampledFrom([]descriptorpb.FieldDescriptorProto_Type{
			descriptorpb.FieldDescriptorProto_TYPE_UINT64,
			descriptorpb.FieldDescriptorProto_TYPE_FIXED64,
		}).Draw(rt, "u64_type")
		kind := protoreflect.Kind(pbType)
		v := rapid.Uint64().Draw(rt, "u64_val")
		defStr := rapid.SampledFrom([]string{
			FormatDefaultValue(protoreflect.ValueOfUint64(v), nil, kind),
			"0x" + strconv.FormatUint(v, 16),
		}).Draw(rt, "u64_repr")
		return scalarDefaultRoundTripSpec{
			pbType:     pbType,
			kind:       kind,
			defaultStr: defStr,
			check: func(rt *rapid.T, fd protoreflect.FieldDescriptor) {
				if got := fd.Default().Uint(); got != v {
					rt.Fatalf("Uint64 Default(%q) = %d, want %d", defStr, got, v)
				}
			},
		}
	})

	float32ValGen := rapid.OneOf(
		rapid.Float32(),
		rapid.SampledFrom([]float32{
			0,
			float32(math.Copysign(0, -1)),
			float32(math.Inf(1)),
			float32(math.Inf(-1)),
			float32(math.NaN()),
		}),
	)
	float32Branch := rapid.Custom(func(rt *rapid.T) scalarDefaultRoundTripSpec {
		v := float32ValGen.Draw(rt, "f32_val")
		defStr := FormatDefaultValue(protoreflect.ValueOfFloat32(v), nil, protoreflect.FloatKind)
		return scalarDefaultRoundTripSpec{
			pbType:     descriptorpb.FieldDescriptorProto_TYPE_FLOAT,
			kind:       protoreflect.FloatKind,
			defaultStr: defStr,
			check: func(rt *rapid.T, fd protoreflect.FieldDescriptor) {
				got64 := fd.Default().Float()
				got := float32(got64)
				if math.IsNaN(float64(v)) {
					if !math.IsNaN(got64) {
						rt.Fatalf("Float Default(%q) = %v, want NaN", defStr, got64)
					}
					return
				}
				if got != v || math.Signbit(got64) != math.Signbit(float64(v)) {
					rt.Fatalf("Float Default(%q) = %v (sign=%v), want %v (sign=%v)",
						defStr, got, math.Signbit(got64), v, math.Signbit(float64(v)))
				}
			},
		}
	})

	float64ValGen := rapid.OneOf(
		rapid.Float64(),
		rapid.SampledFrom([]float64{
			0,
			math.Copysign(0, -1),
			math.Inf(1),
			math.Inf(-1),
			math.NaN(),
		}),
	)
	float64Branch := rapid.Custom(func(rt *rapid.T) scalarDefaultRoundTripSpec {
		v := float64ValGen.Draw(rt, "f64_val")
		defStr := FormatDefaultValue(protoreflect.ValueOfFloat64(v), nil, protoreflect.DoubleKind)
		return scalarDefaultRoundTripSpec{
			pbType:     descriptorpb.FieldDescriptorProto_TYPE_DOUBLE,
			kind:       protoreflect.DoubleKind,
			defaultStr: defStr,
			check: func(rt *rapid.T, fd protoreflect.FieldDescriptor) {
				got := fd.Default().Float()
				if math.IsNaN(v) {
					if !math.IsNaN(got) {
						rt.Fatalf("Double Default(%q) = %v, want NaN", defStr, got)
					}
					return
				}
				if got != v || math.Signbit(got) != math.Signbit(v) {
					rt.Fatalf("Double Default(%q) = %v (sign=%v), want %v (sign=%v)",
						defStr, got, math.Signbit(got), v, math.Signbit(v))
				}
			},
		}
	})

	stringBranch := rapid.Custom(func(rt *rapid.T) scalarDefaultRoundTripSpec {
		v := rapid.String().Draw(rt, "str_val")
		return scalarDefaultRoundTripSpec{
			pbType:     descriptorpb.FieldDescriptorProto_TYPE_STRING,
			kind:       protoreflect.StringKind,
			defaultStr: FormatDefaultValue(protoreflect.ValueOfString(v), nil, protoreflect.StringKind),
			check: func(rt *rapid.T, fd protoreflect.FieldDescriptor) {
				if got := fd.Default().String(); got != v {
					rt.Fatalf("String Default() = %q, want %q", got, v)
				}
			},
		}
	})

	bytesBranch := rapid.Custom(func(rt *rapid.T) scalarDefaultRoundTripSpec {
		v := rapid.SliceOf(rapid.Byte()).Draw(rt, "bytes_val")
		return scalarDefaultRoundTripSpec{
			pbType:     descriptorpb.FieldDescriptorProto_TYPE_BYTES,
			kind:       protoreflect.BytesKind,
			defaultStr: FormatDefaultValue(protoreflect.ValueOfBytes(v), nil, protoreflect.BytesKind),
			check: func(rt *rapid.T, fd protoreflect.FieldDescriptor) {
				if got := fd.Default().Bytes(); !bytes.Equal(got, v) {
					rt.Fatalf("Bytes Default() = %x, want %x", got, v)
				}
			},
		}
	})

	type enumSample struct {
		name string
		num  protoreflect.EnumNumber
	}
	enumBranch := rapid.Custom(func(rt *rapid.T) scalarDefaultRoundTripSpec {
		ev := rapid.SampledFrom([]enumSample{
			{name: "E_ZERO", num: 0},
			{name: "E_NEG", num: -7},
			{name: "E_HIGH", num: 9999},
		}).Draw(rt, "enum_val")
		return scalarDefaultRoundTripSpec{
			pbType:     descriptorpb.FieldDescriptorProto_TYPE_ENUM,
			kind:       protoreflect.EnumKind,
			typeName:   proto.String(".acme.SampleEnum"),
			defaultStr: ev.name,
			check: func(rt *rapid.T, fd protoreflect.FieldDescriptor) {
				if fd.Default().Enum() != ev.num || fd.DefaultEnumValue() == nil || string(fd.DefaultEnumValue().Name()) != ev.name {
					rt.Fatalf("Enum Default() = (%d, %v), want (%d, %s)", fd.Default().Enum(), fd.DefaultEnumValue(), ev.num, ev.name)
				}
				if gotFmt := FormatDefaultValue(fd.Default(), fd.DefaultEnumValue(), protoreflect.EnumKind); gotFmt != ev.name {
					rt.Fatalf("FormatDefaultValue(EnumKind) = %q, want %q", gotFmt, ev.name)
				}
			},
		}
	})

	specGen := rapid.OneOf(
		boolBranch,
		int32Branch,
		int64Branch,
		uint32Branch,
		uint64Branch,
		float32Branch,
		float64Branch,
		stringBranch,
		bytesBranch,
		enumBranch,
	)

	rapid.Check(t, func(rt *rapid.T) {
		spec := specGen.Draw(rt, "spec")
		fdp := &descriptorpb.FileDescriptorProto{
			Name:    proto.String("scalar_def.proto"),
			Package: proto.String("acme"),
			Syntax:  proto.String("proto2"),
			EnumType: []*descriptorpb.EnumDescriptorProto{{
				Name: proto.String("SampleEnum"),
				Value: []*descriptorpb.EnumValueDescriptorProto{
					{Name: proto.String("E_ZERO"), Number: proto.Int32(0)},
					{Name: proto.String("E_NEG"), Number: proto.Int32(-7)},
					{Name: proto.String("E_HIGH"), Number: proto.Int32(9999)},
				},
			}},
			MessageType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("Holder"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:         proto.String("val"),
					Number:       proto.Int32(1),
					Label:        descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:         spec.pbType.Enum(),
					TypeName:     spec.typeName,
					DefaultValue: proto.String(spec.defaultStr),
				}},
			}},
		}
		f, err := BuildFile(fdp, nil, DefaultBuildOptions(), nil)
		if err != nil {
			rt.Fatalf("BuildFile(%v, default=%q) error: %v", spec.pbType, spec.defaultStr, err)
		}
		fd := f.Messages().Get(0).Fields().Get(0)
		if !fd.HasDefault() || fd.Kind() != spec.kind {
			rt.Fatalf("HasDefault=%v Kind=%v, want (true, %v)", fd.HasDefault(), fd.Kind(), spec.kind)
		}
		spec.check(rt, fd)

		// Round-trip through ToSourceProto() -> BuildFile() and verify identical Default!
		rtFile, err := BuildFile(f.ToSourceProto(), nil, DefaultBuildOptions(), nil)
		if err != nil {
			rt.Fatalf("second BuildFile(ToSourceProto) error: %v", err)
		}
		spec.check(rt, rtFile.Messages().Get(0).Fields().Get(0))
	})
}

func TestSetBuilderCrossBoundaryPartialSetAndDiamondLadder(t *testing.T) {
	t.Parallel()

	// 1. Cross-boundary raw -> Fallback -> raw override ordering, bottom-up re-materialization,
	// canonical pointer identity (dynamicpb), and placeholder OptionImports resolution.
	leafV1, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String("shared/leaf.proto"),
		Package:     proto.String("shared"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("LeafMsg")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	depReg := new(protoregistry.Files)
	if err := depReg.RegisterFile(leafV1); err != nil {
		t.Fatal(err)
	}
	fbMid, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:             proto.String("shared/mid.proto"),
		Package:          proto.String("shared"),
		Syntax:           proto.String("editions"),
		Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
		Dependency:       []string{"shared/leaf.proto"},
		PublicDependency: []int32{0},
		OptionDependency: []string{"shared/raw_opt.proto"}, // omitted when building fbMid -> placeholder!
		MessageType:      []*descriptorpb.DescriptorProto{{Name: proto.String("MidMsg")}},
	}, depReg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := depReg.RegisterFile(fbMid); err != nil {
		t.Fatal(err)
	}
	fbOuterMid, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:             proto.String("shared/outer_mid.proto"),
		Package:          proto.String("shared"),
		Syntax:           proto.String("editions"),
		Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
		Dependency:       []string{"shared/mid.proto"},
		PublicDependency: []int32{0},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("OuterMidMsg"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name: proto.String("leaf"), Number: proto.Int32(1),
				Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".shared.LeafMsg"),
			}},
		}},
	}, depReg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	fallbackMidAndOuter := FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
		switch path {
		case "shared/mid.proto":
			return fbMid, nil
		case "shared/outer_mid.proto":
			return fbOuterMid, nil
		default:
			return nil, protoregistry.NotFound
		}
	})

	crossSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:       proto.String("app/top.proto"),
				Package:    proto.String("app"),
				Dependency: []string{"shared/outer_mid.proto"},
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("Top"),
					Field: []*descriptorpb.FieldDescriptorProto{
						{
							Name: proto.String("leaf"), Number: proto.Int32(1),
							Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".shared.LeafMsg"),
						},
						{
							Name: proto.String("extra"), Number: proto.Int32(2),
							Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".shared.RawOverrideExtra"),
						},
					},
				}},
			},
			{
				Name:    proto.String("shared/leaf.proto"),
				Package: proto.String("shared"),
				MessageType: []*descriptorpb.DescriptorProto{
					{Name: proto.String("LeafMsg")},
					{Name: proto.String("RawOverrideExtra")},
				},
			},
			{
				Name:        proto.String("shared/raw_opt.proto"),
				Package:     proto.String("shared.opt"),
				Syntax:      proto.String("editions"),
				Edition:     descriptorpb.Edition_EDITION_2024.Enum(),
				MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("OptPayload")}},
			},
		},
	}, BuildOptions{Fallback: fallbackMidAndOuter})
	if err != nil {
		t.Fatalf("cross-boundary BuildFileDescriptorSet error: %v", err)
	}
	var builtPaths []string
	for _, f := range crossSet.Files() {
		builtPaths = append(builtPaths, f.Path())
	}
	// Files() must contain ONLY the 3 raw fds files (never Fallback files), with dependencies before importer.
	if len(builtPaths) != 3 ||
		slices.Contains(builtPaths, "shared/mid.proto") ||
		slices.Contains(builtPaths, "shared/outer_mid.proto") ||
		slices.Index(builtPaths, "shared/leaf.proto") > slices.Index(builtPaths, "app/top.proto") ||
		slices.Index(builtPaths, "shared/raw_opt.proto") > slices.Index(builtPaths, "app/top.proto") {
		t.Fatalf("cross-boundary Files() or build order violated contract: %v", builtPaths)
	}
	if _, inDirect := crossSet.FileByPath("shared/mid.proto"); inDirect {
		t.Fatal("re-materialized Fallback file leaked into Set.FileByPath")
	}
	gotLeaf, ok := crossSet.FileByPath("shared/leaf.proto")
	if !ok || gotLeaf.Messages().ByName("RawOverrideExtra") == nil {
		t.Fatalf("expected raw fds shared/leaf.proto to override Fallback leafV1, got %v", gotLeaf)
	}
	gotRawOpt, ok := crossSet.FileByPath("shared/raw_opt.proto")
	if !ok {
		t.Fatal("missing shared/raw_opt.proto in crossSet")
	}
	topFile, ok := crossSet.FileByPath("app/top.proto")
	if !ok {
		t.Fatal("missing app/top.proto in crossSet")
	}
	topDesc := topFile.Messages().ByName("Top")
	leafFD := topDesc.Fields().ByName("leaf")
	extraFD := topDesc.Fields().ByName("extra")
	if leafFD.Message().ParentFile() != gotLeaf || extraFD.Message().ParentFile() != gotLeaf {
		t.Fatalf("Top fields linked to wrong ParentFile: leaf=%p extra=%p, want gotLeaf=%p",
			leafFD.Message().ParentFile(), extraFD.Message().ParentFile(), gotLeaf)
	}
	// Verify dynamicpb runtime message assignment succeeds without descriptor mismatch panic!
	topMsg := dynamicpb.NewMessage(topDesc).ProtoReflect()
	leafMsg := dynamicpb.NewMessage(gotLeaf.Messages().ByName("LeafMsg")).ProtoReflect()
	extraMsg := dynamicpb.NewMessage(gotLeaf.Messages().ByName("RawOverrideExtra")).ProtoReflect()
	topMsg.Set(leafFD, protoreflect.ValueOfMessage(leafMsg))
	topMsg.Set(extraFD, protoreflect.ValueOfMessage(extraMsg))

	// Both fbMid and fbOuterMid must be re-materialized bottom-up in crossSet with resolved OptionImports and canonical pointers!
	resolvedMid, err := crossSet.FindFileByPath("shared/mid.proto")
	if err != nil || resolvedMid == fbMid || resolvedMid.Imports().Get(0).FileDescriptor != gotLeaf {
		t.Fatalf("FindFileByPath(shared/mid.proto) = (%v, %v), want re-materialized descriptor linked to gotLeaf", resolvedMid, err)
	}
	if OptionImports(resolvedMid).Len() != 1 || OptionImports(resolvedMid).Get(0).IsPlaceholder() || OptionImports(resolvedMid).Get(0).FileDescriptor != gotRawOpt {
		t.Fatalf("OptionImports(resolvedMid) = %v, want resolved gotRawOpt", OptionImports(resolvedMid))
	}
	resolvedOuterMid, err := crossSet.FindFileByPath("shared/outer_mid.proto")
	if err != nil || resolvedOuterMid == fbOuterMid || resolvedOuterMid.Imports().Get(0).FileDescriptor != resolvedMid {
		t.Fatalf("FindFileByPath(shared/outer_mid.proto) = (%v, %v), want re-materialized descriptor linked to resolvedMid", resolvedOuterMid, err)
	}
	if resolvedOuterMid.Messages().ByName("OuterMidMsg").Fields().ByName("leaf").Message().ParentFile() != gotLeaf {
		t.Fatal("OuterMidMsg.leaf was not re-linked to gotLeaf")
	}

	// Consistency across NewSet and TopologicalClosure on the re-materialized closure and direct root OptionImports upgrade.
	if _, err := NewSet(topFile, gotLeaf, gotRawOpt); err != nil {
		t.Fatalf("NewSet on crossSet files failed: %v", err)
	}
	upgradedOptSet, err := NewSet(fbMid, gotRawOpt)
	if err != nil {
		t.Fatalf("NewSet(fbMid, gotRawOpt) failed: %v", err)
	}
	upgradedMidDirect, ok := upgradedOptSet.FileByPath("shared/mid.proto")
	upgradedMidFound, findErr := upgradedOptSet.FindFileByPath("shared/mid.proto")
	if !ok || findErr != nil || upgradedMidDirect == fbMid || upgradedMidDirect != upgradedMidFound ||
		upgradedMidDirect.OptionImports().Get(0).IsPlaceholder() || upgradedMidDirect.OptionImports().Get(0).FileDescriptor != gotRawOpt {
		t.Fatalf("NewSet(fbMid, gotRawOpt) failed to upgrade direct root OptionImports consistently: direct=%p found=%p", upgradedMidDirect, upgradedMidFound)
	}
	topClosure := TopologicalClosure([]protoreflect.FileDescriptor{topFile}, nil)
	if !slices.Contains(topClosure, protoreflect.FileDescriptor(gotLeaf)) ||
		!slices.Contains(topClosure, protoreflect.FileDescriptor(gotRawOpt)) ||
		slices.Contains(topClosure, protoreflect.FileDescriptor(leafV1)) {
		t.Fatalf("TopologicalClosure(topFile) retained stale leafV1 or missed gotRawOpt: %v", topClosure)
	}

	// Negative control: when Fallback dependencies are untouched and placeholder OptionImports remain absent,
	// setBuilder MUST reuse the exact Fallback FileDescriptor pointers without re-materialization!
	untouchedSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:       proto.String("app/untouched_top.proto"),
			Package:    proto.String("app"),
			Dependency: []string{"shared/outer_mid.proto"},
		}},
	}, BuildOptions{Fallback: fallbackMidAndOuter})
	if err != nil {
		t.Fatalf("untouched BuildFileDescriptorSet error: %v", err)
	}
	if gotUntouchedMid, err := untouchedSet.FindFileByPath("shared/mid.proto"); err != nil || gotUntouchedMid != fbMid {
		t.Fatalf("untouched Fallback fbMid was unnecessarily re-materialized: got %p, want %p", gotUntouchedMid, fbMid)
	}
	if gotUntouchedOuter, err := untouchedSet.FindFileByPath("shared/outer_mid.proto"); err != nil || gotUntouchedOuter != fbOuterMid {
		t.Fatalf("untouched Fallback fbOuterMid was unnecessarily re-materialized: got %p, want %p", gotUntouchedOuter, fbOuterMid)
	}

	// Validation control: if a raw override deletes a message still referenced by a Fallback intermediate file,
	// bottom-up re-materialization MUST reject the broken dependency graph with ErrUnresolvedSymbol!
	_, brokenOverrideErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:       proto.String("app/broken_top.proto"),
				Package:    proto.String("app"),
				Dependency: []string{"shared/outer_mid.proto"},
			},
			{
				Name:        proto.String("shared/leaf.proto"),
				Package:     proto.String("shared"),
				MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("UnrelatedOnly")}},
			},
		},
	}, BuildOptions{Fallback: fallbackMidAndOuter})
	assertDescErr(t, brokenOverrideErr, ErrUnresolvedSymbol, "shared/outer_mid.proto", "shared.OuterMidMsg.leaf", "")

	// 2. Conflicting transitive Fallback descriptors (when omitted from fds) return ErrDescriptorConflict.
	leafV2, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String("shared/leaf.proto"),
		Package:     proto.String("shared_v2"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("OtherMsg")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	depReg2 := new(protoregistry.Files)
	if err := depReg2.RegisterFile(leafV2); err != nil {
		t.Fatal(err)
	}
	fbMid2, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("shared/mid2.proto"),
		Package:    proto.String("shared2"),
		Dependency: []string{"shared/leaf.proto"},
	}, depReg2, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, fbConflictErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:       proto.String("app/conflict_top.proto"),
			Dependency: []string{"shared/mid.proto", "shared/mid2.proto"},
		}},
	}, BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			switch path {
			case "shared/mid.proto":
				return fbMid, nil
			case "shared/mid2.proto":
				return fbMid2, nil
			default:
				return nil, protoregistry.NotFound
			}
		}),
	})
	assertDescErr(t, fbConflictErr, ErrDescriptorConflict, "shared/leaf.proto", "", "")

	// 3. NewPartialSet primary-first root skew and multi-instance Types() extension indexing.
	extCarrierBase, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/carrier.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto2"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name:           proto.String("Carrier"),
			ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(100), End: proto.Int32(200)}},
		}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	carrierReg := new(protoregistry.Files)
	_ = carrierReg.RegisterFile(extCarrierBase)

	baseInst1, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String("acme/base.proto"),
		Package:     proto.String("acme"),
		Syntax:      proto.String("proto2"),
		Dependency:  []string{"acme/carrier.proto"},
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("SharedBaseMsg")}},
		Extension: []*descriptorpb.FieldDescriptorProto{{
			Name: proto.String("ext_v1"), Number: proto.Int32(101),
			Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), Extendee: proto.String(".acme.Carrier"),
		}},
	}, carrierReg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf1Reg := new(protoregistry.Files)
	_ = leaf1Reg.RegisterFile(extCarrierBase)
	_ = leaf1Reg.RegisterFile(baseInst1)
	leaf1, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/leaf1.proto"),
		Package:    proto.String("acme"),
		Syntax:     proto.String("proto2"),
		Dependency: []string{"acme/base.proto"},
	}, leaf1Reg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	baseInst2, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String("acme/base.proto"),
		Package:     proto.String("acme"),
		Syntax:      proto.String("proto2"),
		Dependency:  []string{"acme/carrier.proto"},
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("SharedBaseMsg")}},
		Extension: []*descriptorpb.FieldDescriptorProto{{
			Name: proto.String("ext_v2"), Number: proto.Int32(102),
			Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(), Extendee: proto.String(".acme.Carrier"),
		}},
	}, carrierReg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	// NewSet rejects conflicting base.proto descriptors, whereas NewPartialSet keeps direct root baseInst2 primary!
	_, strictSkewErr := NewSet(leaf1, baseInst2)
	assertDescErr(t, strictSkewErr, ErrDescriptorConflict, "acme/base.proto", "", "")

	partialSkew, err := NewPartialSet(leaf1, baseInst2)
	if err != nil {
		t.Fatalf("NewPartialSet(leaf1, baseInst2) error: %v", err)
	}
	if gotPrimary, ok := partialSkew.FileByPath("acme/base.proto"); !ok || gotPrimary != baseInst2 {
		t.Fatalf("NewPartialSet FileByPath(acme/base.proto) = %p, want direct root baseInst2 %p", gotPrimary, baseInst2)
	}
	if gotFound, findErr := partialSkew.FindFileByPath("acme/base.proto"); findErr != nil || gotFound != baseInst2 {
		t.Fatalf("NewPartialSet FindFileByPath(acme/base.proto) = (%p, %v), want direct root baseInst2 %p", gotFound, findErr, baseInst2)
	}
	if gotRegFile, regFindErr := partialSkew.ProtoRegistry().FindFileByPath("acme/base.proto"); regFindErr != nil || gotRegFile != baseInst2 {
		t.Fatalf("NewPartialSet ProtoRegistry().FindFileByPath(acme/base.proto) = (%p, %v), want direct root baseInst2 %p", gotRegFile, regFindErr, baseInst2)
	}
	if gotShared, symErr := partialSkew.FindDescriptorByName("acme.SharedBaseMsg"); symErr != nil || gotShared.ParentFile() != baseInst2 {
		t.Fatalf("NewPartialSet FindDescriptorByName(acme.SharedBaseMsg) parent = %v (err=%v), want baseInst2", gotShared, symErr)
	}
	// Both baseInst1 (#101) and baseInst2 (#102) extensions must be registered in partialSkew.Types()!
	if _, err := partialSkew.Types().FindExtensionByNumber("acme.Carrier", 101); err != nil {
		t.Fatalf("partialSkew.Types() dropped secondary instance extension #101: %v", err)
	}
	if _, err := partialSkew.Types().FindExtensionByNumber("acme.Carrier", 102); err != nil {
		t.Fatalf("partialSkew.Types() missing primary instance extension #102: %v", err)
	}
	if gotLeaf1, ok := partialSkew.FileByPath("acme/leaf1.proto"); !ok || gotLeaf1.Imports().Get(0).FileDescriptor != baseInst2 {
		t.Fatalf("partialSkew FileByPath(acme/leaf1.proto) import = %v, want primary baseInst2 %p", gotLeaf1, baseInst2)
	}

	// NewPartialSet re-materialization when an imported file collided on a symbol in protoReg (residing in allByPath),
	// plus blank/nil FileImport preservation in NewSet.
	collA, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("coll_a.proto"), Package: proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("SymClash")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	collB, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("coll_b.proto"), Package: proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("SymClash")}, {Name: proto.String("BOnly")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	collBReg := new(protoregistry.Files)
	_ = collBReg.RegisterFile(collB)
	collC, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:             proto.String("coll_c.proto"),
		Package:          proto.String("acme.c"),
		Syntax:           proto.String("editions"),
		Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
		Dependency:       []string{"coll_b.proto"},
		OptionDependency: []string{"coll_opt.proto"},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("UseB"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name: proto.String("b"), Number: proto.Int32(1),
				Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".acme.BOnly"),
			}},
		}},
	}, collBReg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	collOpt, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("coll_opt.proto"),
		Package: proto.String("acme.opt"),
		Syntax:  proto.String("editions"),
		Edition: descriptorpb.Edition_EDITION_2024.Enum(),
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	collPartialSet, err := NewPartialSet(collA, collB, collC, collOpt)
	if err != nil {
		t.Fatalf("NewPartialSet across symbol-colliding dependency + OptionImports upgrade failed: %v", err)
	}
	if gotCollC, ok := collPartialSet.FileByPath("coll_c.proto"); !ok ||
		gotCollC.OptionImports().Get(0).IsPlaceholder() ||
		gotCollC.OptionImports().Get(0).FileDescriptor != collOpt {
		t.Fatalf("NewPartialSet failed to upgrade coll_c.proto OptionImports: %v", gotCollC)
	}

	blankImpHolder := &File{
		path: "blank_imp_holder.proto",
		pkg:  "blank",
		imports: fileImports{items: []protoreflect.FileImport{
			{},
			{FileDescriptor: &File{path: ""}},
		}},
	}
	blankSet, err := NewSet(blankImpHolder)
	if err != nil {
		t.Fatalf("NewSet(blankImpHolder) error: %v", err)
	}
	if gotBlank, ok := blankSet.FileByPath("blank_imp_holder.proto"); !ok || gotBlank != blankImpHolder {
		t.Fatalf("NewSet(blankImpHolder) altered untouched holder pointer: got %p, want %p", gotBlank, blankImpHolder)
	}

	// 4. First-wins (*Set).FindDescriptorByName must check extraByName BEFORE protoReg!
	// f1 registers acme.Shared in protoReg.
	// f2 declares acme.Shared AND acme.Target, so f2 fails protoReg.RegisterFile and indexes acme.Target in extraByName.
	// f3 declares ONLY acme.Target, so f3 SUCCEEDS in protoReg.RegisterFile!
	// FindDescriptorByName("acme.Target") MUST return f2's acme.Target (first-wins), not f3's!
	f1, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("f1.proto"), Package: proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Shared")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	f2, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("f2.proto"), Package: proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Shared")}, {Name: proto.String("Target")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	f3, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("f3.proto"), Package: proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Target")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	firstWinsSet, err := NewPartialSet(f1, f2, f3)
	if err != nil {
		t.Fatalf("NewPartialSet(f1, f2, f3) error: %v", err)
	}
	gotTarget, err := firstWinsSet.FindDescriptorByName("acme.Target")
	if err != nil || gotTarget.ParentFile() != f2 {
		t.Fatalf("FindDescriptorByName(acme.Target) parent = %v (err=%v), want f2.proto (first-wins)", gotTarget, err)
	}

	// 5. Multi-instance path cycle in NewPartialSet: a_v1 has no imports, b imports a_v1, a_v2 imports b -> cycle!
	aV1 := &File{path: "multi_a.proto"}
	bNode := &File{path: "multi_b.proto", imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: aV1}}}}
	aV2 := &File{path: "multi_a.proto", imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: bNode}}}}
	_, multiCycErr := NewPartialSet(aV1, aV2)
	assertDescErr(t, multiCycErr, ErrImportCycle, "multi_b.proto", "", "multi_a.proto")

	// 6. 28-stage diamond ladder (> 2^28 paths if path reachability were not memoized via setPathSettled).
	const stages = 28
	curA, err := BuildFile(&descriptorpb.FileDescriptorProto{Name: proto.String("d0_a.proto")}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	curB, err := BuildFile(&descriptorpb.FileDescriptorProto{Name: proto.String("d0_b.proto")}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for s := 1; s <= stages; s++ {
		stageReg := new(protoregistry.Files)
		_ = stageReg.RegisterFile(curA)
		_ = stageReg.RegisterFile(curB)
		deps := []string{curA.Path(), curB.Path()}
		nextA, err := BuildFile(&descriptorpb.FileDescriptorProto{
			Name:       proto.String(fmt.Sprintf("d%d_a.proto", s)),
			Dependency: deps,
		}, stageReg, DefaultBuildOptions(), nil)
		if err != nil {
			t.Fatal(err)
		}
		nextB, err := BuildFile(&descriptorpb.FileDescriptorProto{
			Name:       proto.String(fmt.Sprintf("d%d_b.proto", s)),
			Dependency: deps,
		}, stageReg, DefaultBuildOptions(), nil)
		if err != nil {
			t.Fatal(err)
		}
		curA, curB = nextA, nextB
	}
	diamondSet, err := NewSet(curA, curB)
	if err != nil || len(diamondSet.AllFiles()) != 2*(stages+1) {
		t.Fatalf("NewSet 28-stage diamond = (%v, %v), want %d files", diamondSet, err, 2*(stages+1))
	}
	diamondPartial, err := NewPartialSet(curA, curB)
	if err != nil || len(diamondPartial.AllFiles()) != 2*(stages+1) {
		t.Fatalf("NewPartialSet 28-stage diamond = (%v, %v), want %d files", diamondPartial, err, 2*(stages+1))
	}

	// 7. Uncomparable [0]struct{ _ []int } FileDescriptor implementations in Fallback, NewSet, and NewPartialSet.
	uncompBase := zeroLenNonComparableArrayFD{FileDescriptor: extCarrierBase}
	uncompHolder1 := &File{
		path:    "uncomp_1.proto",
		pkg:     "u1",
		imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: uncompBase}}},
	}
	uncompHolder2 := &File{
		path:    "uncomp_2.proto",
		pkg:     "u2",
		imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: uncompBase}}},
	}
	_, uncompStrictErr := NewSet(uncompHolder1, uncompHolder2)
	assertDescErr(t, uncompStrictErr, ErrDescriptorConflict, "acme/carrier.proto", "", "")
	if _, err := NewPartialSet(uncompHolder1, uncompHolder2); err != nil {
		t.Fatalf("NewPartialSet with uncomparable FileDescriptors panicked or failed: %v", err)
	}
	if _, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:       proto.String("use_uncomp.proto"),
			Dependency: []string{"acme/carrier.proto"},
		}},
	}, BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			if path == "acme/carrier.proto" {
				return uncompBase, nil
			}
			return nil, protoregistry.NotFound
		}),
	}); err != nil {
		t.Fatalf("BuildFileDescriptorSet with uncomparable Fallback FileDescriptor failed: %v", err)
	}
}

func TestStandaloneBuildFileCrossBoundaryPublicOverrideAndFeatures(t *testing.T) {
	t.Parallel()

	// Minimal google/protobuf/descriptor.proto carrying FeatureSet and MessageOptions extension ranges.
	descProtoFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("google/protobuf/descriptor.proto"),
		Package: proto.String("google.protobuf"),
		Syntax:  proto.String("proto2"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:           proto.String("FeatureSet"),
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1000), End: proto.Int32(10001)}},
			},
			{
				Name:           proto.String("MessageOptions"),
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1000), End: proto.Int32(536870912)}},
			},
		},
	}
	descFile, err := BuildFile(descProtoFDP, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	makeLeafFDP := func(ed2023Default string, withOverrideDecls bool) *descriptorpb.FileDescriptorProto {
		msgs := []*descriptorpb.DescriptorProto{
			{Name: proto.String("LeafMsg")},
			{
				Name: proto.String("CustomFeatures"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("flag"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
					Options: &descriptorpb.FieldOptions{
						Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
						Targets: []descriptorpb.FieldOptions_OptionTargetType{
							descriptorpb.FieldOptions_TARGET_TYPE_FILE,
							descriptorpb.FieldOptions_TARGET_TYPE_MESSAGE,
							descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
						},
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionIntroduced: descriptorpb.Edition_EDITION_2023.Enum(),
						},
						EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
							{Edition: descriptorpb.Edition_EDITION_LEGACY.Enum(), Value: proto.String("false")},
							{Edition: descriptorpb.Edition_EDITION_2023.Enum(), Value: proto.String(ed2023Default)},
						},
					},
				}},
			},
		}
		exts := []*descriptorpb.FieldDescriptorProto{{
			Name:     proto.String("custom_feat"),
			Extendee: proto.String(".google.protobuf.FeatureSet"),
			Number:   proto.Int32(9901),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
			TypeName: proto.String(".shared.CustomFeatures"),
		}}
		if withOverrideDecls {
			msgs = append(msgs, &descriptorpb.DescriptorProto{Name: proto.String("RawOverrideExtra")})
			exts = append(exts, &descriptorpb.FieldDescriptorProto{
				Name:     proto.String("source_note"),
				Extendee: proto.String(".google.protobuf.MessageOptions"),
				Number:   proto.Int32(50077),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				Options:  &descriptorpb.FieldOptions{Retention: descriptorpb.FieldOptions_RETENTION_SOURCE.Enum()},
			})
		}
		return &descriptorpb.FileDescriptorProto{
			Name:        proto.String("shared/leaf.proto"),
			Package:     proto.String("shared"),
			Syntax:      proto.String("editions"),
			Edition:     descriptorpb.Edition_EDITION_2023.Enum(),
			Dependency:  []string{"google/protobuf/descriptor.proto"},
			MessageType: msgs,
			Extension:   exts,
		}
	}

	v1Reg := new(protoregistry.Files)
	_ = v1Reg.RegisterFile(descFile)
	leafV1, err := BuildFile(makeLeafFDP("false", false), v1Reg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(leafV1) error: %v", err)
	}
	_ = v1Reg.RegisterFile(leafV1)
	fbMid, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:             proto.String("shared/mid.proto"),
		Package:          proto.String("shared"),
		Syntax:           proto.String("editions"),
		Edition:          descriptorpb.Edition_EDITION_2023.Enum(),
		Dependency:       []string{"shared/leaf.proto"},
		PublicDependency: []int32{0},
		MessageType:      []*descriptorpb.DescriptorProto{{Name: proto.String("MidMsg")}},
	}, v1Reg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(fbMid) error: %v", err)
	}

	// Active deps overrides shared/leaf.proto with leafV2Override (flag default = true,
	// RawOverrideExtra message, and RETENTION_SOURCE source_note extension #50077), while
	// Fallback serves BOTH fbMid (built against leafV1) AND stale leafV1.
	deps := new(protoregistry.Files)
	_ = deps.RegisterFile(descFile)
	leafV2Override, err := BuildFile(makeLeafFDP("true", true), deps, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(leafV2Override) error: %v", err)
	}
	if err := deps.RegisterFile(leafV2Override); err != nil {
		t.Fatal(err)
	}

	fb := FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
		switch path {
		case "shared/mid.proto":
			return fbMid, nil
		case "shared/leaf.proto":
			return leafV1, nil
		default:
			return nil, protoregistry.NotFound
		}
	})

	rawNote := protowire.AppendTag(nil, 50077, protowire.BytesType)
	rawNote = protowire.AppendString(rawNote, "SECRET_OVERRIDE_NOTE")
	topMsgOpts := &descriptorpb.MessageOptions{}
	topMsgOpts.ProtoReflect().SetUnknown(rawNote)

	topFDP := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("app/top.proto"),
		Package:    proto.String("app"),
		Syntax:     proto.String("editions"),
		Edition:    descriptorpb.Edition_EDITION_2023.Enum(),
		Dependency: []string{"shared/mid.proto"},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name:    proto.String("Top"),
			Options: topMsgOpts,
			Field: []*descriptorpb.FieldDescriptorProto{
				{
					Name: proto.String("leaf"), Number: proto.Int32(1),
					Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:  descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".shared.LeafMsg"),
				},
				{
					Name: proto.String("extra"), Number: proto.Int32(2),
					Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:  descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".shared.RawOverrideExtra"),
				},
			},
		}},
	}

	topFile, err := BuildFile(topFDP, deps, BuildOptions{Fallback: fb}, nil)
	if err != nil {
		t.Fatalf("standalone BuildFile(topFDP) failed to resolve deps override via Fallback import public: %v", err)
	}

	// 1. Transitive import public declarations resolve to leafV2Override with canonical pointer identity!
	topDesc := topFile.Messages().ByName("Top")
	leafFD := topDesc.Fields().ByName("leaf")
	extraFD := topDesc.Fields().ByName("extra")
	if leafFD.Message().ParentFile() != leafV2Override || extraFD.Message().ParentFile() != leafV2Override {
		t.Fatalf("standalone BuildFile linked fields to wrong ParentFile: leaf=%p extra=%p, want %p",
			leafFD.Message().ParentFile(), extraFD.Message().ParentFile(), leafV2Override)
	}
	topMsg := dynamicpb.NewMessage(topDesc).ProtoReflect()
	topMsg.Set(leafFD, protoreflect.ValueOfMessage(dynamicpb.NewMessage(leafV2Override.Messages().ByName("LeafMsg")).ProtoReflect()))
	topMsg.Set(extraFD, protoreflect.ValueOfMessage(dynamicpb.NewMessage(leafV2Override.Messages().ByName("RawOverrideExtra")).ProtoReflect()))

	// 2. Custom FeatureSet defaults resolve against leafV2Override (flag = true), not stale leafV1 (flag = false)!
	customFeatXT, err := topFile.extResolver.FindExtensionByNumber("google.protobuf.FeatureSet", 9901)
	if err != nil || customFeatXT == nil {
		t.Fatalf("FindExtensionByNumber(FeatureSet, 9901) = (%v, %v)", customFeatXT, err)
	}
	featVal := topFile.ResolvedFeatures().ProtoReflect().Get(customFeatXT.TypeDescriptor()).Message()
	flagFD := featVal.Descriptor().Fields().ByName("flag")
	if flagFD == nil || !featVal.Get(flagFD).Bool() {
		t.Fatalf("topFile ResolvedFeatures custom_feat.flag = %v, want true from deps override", featVal.Get(flagFD))
	}

	// 3. RETENTION_SOURCE extension declared only in leafV2Override is retained in ToSourceProto and stripped in ToRuntimeProto!
	srcBytes, err := proto.Marshal(topFile.ToSourceProto())
	if err != nil || !bytes.Contains(srcBytes, []byte("SECRET_OVERRIDE_NOTE")) {
		t.Fatalf("topFile.ToSourceProto() missing SECRET_OVERRIDE_NOTE (err=%v)", err)
	}
	rtBytes, err := proto.Marshal(topFile.ToRuntimeProto())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rtBytes, []byte("SECRET_OVERRIDE_NOTE")) {
		t.Fatal("topFile.ToRuntimeProto() leaked RETENTION_SOURCE option declared in deps override")
	}
}

func TestSetBuilderMultigraphAndConflictOracleRapid(t *testing.T) {
	t.Parallel()

	t.Run("acyclic_raw_fallback_split_and_newset", func(t *testing.T) {
		t.Parallel()
		acyclicGen := protogen.MultigraphGen(protogen.MultigraphConfig{
			MinNodes:           1,
			MaxNodes:           7,
			MaxEdges:           14,
			AllowCycles:        false,
			AllowParallelEdges: true,
			AllowPublic:        true,
			AllowWeak:          true,
			AllowOption:        true,
		})
		permGen := rapid.SliceOfN(rapid.IntRange(0, 63), 7, 7)
		maskGen := rapid.SliceOfN(rapid.Bool(), 7, 7)

		rapid.Check(t, func(rt *rapid.T) {
			g := acyclicGen.Draw(rt, "graph")
			perm := permGen.Draw(rt, "perm")
			rawMask := maskGen.Draw(rt, "raw_mask")
			rootFracs := rapid.SliceOfN(protogen.FracGen(), 0, 7).Draw(rt, "roots")
			oracle := protogen.ComputeMultigraphOracle(g)

			n := len(g.Nodes)
			type rankedProto struct {
				key int
				idx int
				fdp *descriptorpb.FileDescriptorProto
			}
			ranked := make([]rankedProto, n)
			for i, nd := range g.Nodes {
				ranked[i] = rankedProto{
					key: perm[i],
					idx: i,
					fdp: proto.Clone(nd.Proto).(*descriptorpb.FileDescriptorProto),
				}
			}
			slices.SortStableFunc(ranked, func(a, b rankedProto) int { return a.key - b.key })

			permutedFiles := make([]*descriptorpb.FileDescriptorProto, n)
			for i, rp := range ranked {
				permutedFiles[i] = rp.fdp
			}
			refSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{File: permutedFiles}, DefaultBuildOptions())
			if err != nil {
				rt.Fatalf("BuildFileDescriptorSet(permuted full) failed: %v", err)
			}
			refOrder := make([]string, len(refSet.Files()))
			for i, f := range refSet.Files() {
				refOrder[i] = f.Path()
			}
			if err := oracle.ValidatePostOrder(oracle.Paths, refOrder); err != nil {
				rt.Fatalf("BuildFileDescriptorSet(permuted full) post-order error: %v", err)
			}

			// Arbitrary raw vs Fallback split across g.Nodes (exercising raw -> Fallback -> raw boundaries).
			var rawProtos []*descriptorpb.FileDescriptorProto
			rawSet := make(map[string]bool, n)
			var rawPaths []string
			for _, rp := range ranked {
				if rawMask[rp.idx] {
					rawProtos = append(rawProtos, proto.Clone(rp.fdp).(*descriptorpb.FileDescriptorProto))
					rawSet[rp.fdp.GetName()] = true
					rawPaths = append(rawPaths, rp.fdp.GetName())
				}
			}
			slices.Sort(rawPaths)

			splitSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{File: rawProtos}, BuildOptions{
				Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
					if rawSet[path] {
						return nil, protoregistry.NotFound
					}
					return refSet.FindFileByPath(path)
				}),
			})
			if err != nil {
				rt.Fatalf("BuildFileDescriptorSet(raw/Fallback split) failed: %v", err)
			}
			gotSplitBuilt := make([]string, len(splitSet.Files()))
			splitPos := make(map[string]int, len(splitSet.Files()))
			for i, f := range splitSet.Files() {
				gotSplitBuilt[i] = f.Path()
				splitPos[f.Path()] = i
			}
			gotSplitSorted := slices.Clone(gotSplitBuilt)
			slices.Sort(gotSplitSorted)
			if !slices.Equal(gotSplitSorted, rawPaths) {
				rt.Fatalf("splitSet.Files() set = %v, want rawPaths %v", gotSplitSorted, rawPaths)
			}
			for _, uPath := range rawPaths {
				u := oracle.IndexByPath[uPath]
				for v, vPath := range oracle.Paths {
					if oracle.AllReach[u][v] {
						if _, findErr := splitSet.FindFileByPath(vPath); findErr != nil {
							rt.Fatalf("splitSet missing reachable dependency %q of %q: %v", vPath, uPath, findErr)
						}
						if rawSet[vPath] && splitPos[vPath] > splitPos[uPath] {
							rt.Fatalf("raw dependency %q (pos %d) built after raw importer %q (pos %d)",
								vPath, splitPos[vPath], uPath, splitPos[uPath])
						}
					}
				}
			}
			// Universal canonical pointer identity & exact re-materialization biconditional across splitSet.AllFiles().
			for _, fd := range splitSet.AllFiles() {
				for i, imps := 0, fd.Imports(); i < imps.Len(); i++ {
					imp := imps.Get(i)
					settled, findErr := splitSet.FindFileByPath(imp.Path())
					if findErr != nil || settled != imp.FileDescriptor {
						rt.Fatalf("%s import %q pointer %p != splitSet settled %p (err=%v)",
							fd.Path(), imp.Path(), imp.FileDescriptor, settled, findErr)
					}
				}
				for i, oimps := 0, OptionImports(fd); i < oimps.Len(); i++ {
					oimp := oimps.Get(i)
					settled, findErr := splitSet.FindFileByPath(oimp.Path())
					if oimp.IsPlaceholder() {
						if findErr == nil && settled != nil {
							rt.Fatalf("%s option import %q remained placeholder despite settled %p", fd.Path(), oimp.Path(), settled)
						}
					} else if findErr != nil || settled != oimp.FileDescriptor {
						rt.Fatalf("%s option import %q pointer %p != splitSet settled %p (err=%v)",
							fd.Path(), oimp.Path(), oimp.FileDescriptor, settled, findErr)
					}
				}
				if !rawSet[fd.Path()] {
					v := oracle.IndexByPath[fd.Path()]
					hasRawDep := false
					for w, wPath := range oracle.Paths {
						if w != v && oracle.AllReach[v][w] && rawSet[wPath] {
							hasRawDep = true
							break
						}
					}
					refFD, _ := refSet.FindFileByPath(fd.Path())
					if (fd != refFD) != hasRawDep {
						rt.Fatalf("Fallback file %q re-materialized=%v, want hasRawDep=%v", fd.Path(), fd != refFD, hasRawDep)
					}
				}
			}

			// NewSet and NewPartialSet on arbitrary root subsets with duplicates.
			roots := make([]*File, 0, len(rootFracs))
			var rootPaths []string
			wantDirectOrder := make([]string, 0, len(rootFracs))
			seenRoot := make(map[string]bool, len(rootFracs))
			for _, frac := range rootFracs {
				nd := g.Nodes[protogen.ScaleFrac(frac, len(g.Nodes))]
				p := nd.Path
				f, _ := refSet.FileByPath(p)
				roots = append(roots, f)
				rootPaths = append(rootPaths, p)
				if !seenRoot[p] {
					seenRoot[p] = true
					wantDirectOrder = append(wantDirectOrder, p)
				}
			}
			for _, buildFn := range []func(...*File) (*Set, error){NewSet, NewPartialSet} {
				subSet, err := buildFn(roots...)
				if err != nil {
					rt.Fatalf("NewSet/NewPartialSet failed on acyclic roots: %v", err)
				}
				allPaths := make([]string, len(subSet.AllFiles()))
				for i, fd := range subSet.AllFiles() {
					allPaths[i] = fd.Path()
				}
				if err := oracle.ValidatePostOrder(rootPaths, allPaths); err != nil {
					rt.Fatalf("NewSet/NewPartialSet AllFiles post-order violation: %v", err)
				}
				if len(subSet.Files()) != len(wantDirectOrder) {
					rt.Fatalf("len(subSet.Files()) = %d, want %d", len(subSet.Files()), len(wantDirectOrder))
				}
			}
		})
	})

	t.Run("cycles_unresolved_duplicates_and_conflicts", func(t *testing.T) {
		t.Parallel()
		advGen := protogen.MultigraphGen(protogen.MultigraphConfig{
			MinNodes:           1,
			MaxNodes:           6,
			MaxEdges:           12,
			AllowCycles:        true,
			AllowParallelEdges: true,
			AllowPublic:        true,
			AllowWeak:          true,
			AllowOption:        true,
			AllowUnresolved:    true,
			MaxUnresolved:      3,
			AllowConflicts:     true,
			MaxConflicts:       2,
		})

		rapid.Check(t, func(rt *rapid.T) {
			g := advGen.Draw(rt, "graph")
			oracle := protogen.ComputeMultigraphOracle(g)

			// 1. Including g.Conflicts in raw FileDescriptorSet must fail with structured ErrDuplicateFile.
			if len(g.Conflicts) > 0 {
				_, dupErr := BuildFileDescriptorSet(g.FileDescriptorSet(true), DefaultBuildOptions())
				var de *Error
				if !errors.Is(dupErr, ErrDuplicateFile) || !errors.As(dupErr, &de) || de.File != g.Conflicts[0].GetName() {
					rt.Fatalf("expected ErrDuplicateFile on %q, got %v (de=%+v)", g.Conflicts[0].GetName(), dupErr, de)
				}
			}

			// 2. Without duplicate raw entries, inspect required unresolved imports vs cycles vs valid DAGs.
			hasRequiredUnresolved := false
			unresPairs := make(map[[2]string]bool)
			for _, e := range g.Edges {
				if e.Unresolved && !e.IsOption {
					hasRequiredUnresolved = true
					unresPairs[[2]string{e.From, e.To}] = true
				}
			}

			set, err := BuildFileDescriptorSet(g.FileDescriptorSet(false), DefaultBuildOptions())
			if !oracle.HasCycle && !hasRequiredUnresolved {
				if err != nil {
					rt.Fatalf("expected clean build on acyclic resolved multigraph (omitted option_dependency allowed), got %v", err)
				}
				gotOrder := make([]string, len(set.Files()))
				for i, f := range set.Files() {
					gotOrder[i] = f.Path()
				}
				if err := oracle.ValidatePostOrder(oracle.Paths, gotOrder); err != nil {
					rt.Fatalf("post-order mismatch: %v", err)
				}

				// When conflicts were generated for an acyclic resolved graph, materialize each conflict
				// against set.ProtoRegistry() and verify NewSet rejects with ErrDescriptorConflict while
				// NewPartialSet succeeds and indexes both versions!
				if len(g.Conflicts) > 0 {
					roots := slices.Clone(set.Files())
					for _, confProto := range g.Conflicts {
						confFile, cErr := BuildFile(confProto, set.ProtoRegistry(), DefaultBuildOptions(), nil)
						if cErr != nil {
							rt.Fatalf("BuildFile(conflict %q) error: %v", confProto.GetName(), cErr)
						}
						roots = append(roots, confFile)
					}
					_, strictErr := NewSet(roots...)
					var sde *Error
					if !errors.Is(strictErr, ErrDescriptorConflict) || !errors.As(strictErr, &sde) || sde.File == "" {
						rt.Fatalf("expected ErrDescriptorConflict from NewSet, got %v", strictErr)
					}
					pSet, pErr := NewPartialSet(roots...)
					if pErr != nil {
						rt.Fatalf("NewPartialSet rejected conflicting descriptors: %v", pErr)
					}
					if len(pSet.AllFiles()) != len(g.Nodes)+len(g.Conflicts) {
						rt.Fatalf("NewPartialSet AllFiles len = %d, want %d", len(pSet.AllFiles()), len(g.Nodes)+len(g.Conflicts))
					}
				}
				return
			}

			// Graph has at least one cycle or unresolved required import: BuildFileDescriptorSet MUST reject with *Error!
			var de *Error
			if !errors.As(err, &de) {
				rt.Fatalf("expected structured *Error (hasCycle=%v hasReqUnres=%v), got %v", oracle.HasCycle, hasRequiredUnresolved, err)
			}
			switch {
			case errors.Is(err, ErrImportCycle):
				if !oracle.HasCycle || de.File == "" || de.ImportPath == "" {
					rt.Fatalf("unexpected ErrImportCycle fields %+v (oracle.HasCycle=%v)", de, oracle.HasCycle)
				}
			case errors.Is(err, ErrUnresolvedImport):
				if !hasRequiredUnresolved || !errors.Is(err, protoregistry.NotFound) || !unresPairs[[2]string{de.File, de.ImportPath}] {
					rt.Fatalf("unexpected ErrUnresolvedImport fields %+v", de)
				}
			default:
				rt.Fatalf("unexpected error sentinel %v (%+v)", err, de)
			}
		})
	})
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

type nilReturningExtResolver struct{}

func (nilReturningExtResolver) FindExtensionByName(protoreflect.FullName) (protoreflect.ExtensionType, error) {
	return nil, nil
}

func (nilReturningExtResolver) FindExtensionByNumber(protoreflect.FullName, protoreflect.FieldNumber) (protoreflect.ExtensionType, error) {
	return nil, nil
}

func TestRematerializeRehydratesCustomOptionsAndFeatures(t *testing.T) {
	t.Parallel()

	descProtoFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("google/protobuf/descriptor.proto"),
		Package: proto.String("google.protobuf"),
		Syntax:  proto.String("proto2"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:           proto.String("FeatureSet"),
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1000), End: proto.Int32(10001)}},
			},
			{
				Name:           proto.String("FileOptions"),
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1000), End: proto.Int32(536870912)}},
			},
			{
				Name:           proto.String("MessageOptions"),
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1000), End: proto.Int32(536870912)}},
			},
			{
				Name:           proto.String("FieldOptions"),
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1000), End: proto.Int32(536870912)}},
			},
		},
	}
	descFile, err := BuildFile(descProtoFDP, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	featTargets := []descriptorpb.FieldOptions_OptionTargetType{
		descriptorpb.FieldOptions_TARGET_TYPE_FILE,
		descriptorpb.FieldOptions_TARGET_TYPE_MESSAGE,
		descriptorpb.FieldOptions_TARGET_TYPE_FIELD,
	}
	makeBoolFeatField := func(name string, num int32, ed2023Default string) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{
			Name:   proto.String(name),
			Number: proto.Int32(num),
			Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
			Options: &descriptorpb.FieldOptions{
				Retention: descriptorpb.FieldOptions_RETENTION_RUNTIME.Enum(),
				Targets:   featTargets,
				FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
					EditionIntroduced: descriptorpb.Edition_EDITION_2023.Enum(),
				},
				EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
					{Edition: descriptorpb.Edition_EDITION_LEGACY.Enum(), Value: proto.String("false")},
					{Edition: descriptorpb.Edition_EDITION_2023.Enum(), Value: proto.String(ed2023Default)},
				},
			},
		}
	}

	makeLeafFDP := func(evolvedV2 bool, deleteExts bool) *descriptorpb.FileDescriptorProto {
		evolvedFields := []*descriptorpb.FieldDescriptorProto{
			makeBoolFeatField("flag", 1, "false"),
		}
		if evolvedV2 {
			evolvedFields = append(evolvedFields, makeBoolFeatField("v2_flag", 2, "true"))
		} else {
			evolvedFields = append(evolvedFields, &descriptorpb.FieldDescriptorProto{
				Name:     proto.String("legacy_sub"),
				Number:   proto.Int32(2),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".shared.OptMsg"),
			})
		}

		msgs := []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("OptMsg"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("label"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				}},
			},
			{
				Name: proto.String("CustomFeatures"),
				Field: []*descriptorpb.FieldDescriptorProto{
					makeBoolFeatField("flag", 1, "false"),
				},
			},
			{
				Name:  proto.String("EvolvedFeatures"),
				Field: evolvedFields,
			},
		}
		var exts []*descriptorpb.FieldDescriptorProto
		if !deleteExts {
			exts = []*descriptorpb.FieldDescriptorProto{
				{
					Name:     proto.String("tags"),
					Extendee: proto.String(".google.protobuf.MessageOptions"),
					Number:   proto.Int32(50001),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				},
				{
					Name:     proto.String("opt_msg"),
					Extendee: proto.String(".google.protobuf.MessageOptions"),
					Number:   proto.Int32(50002),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".shared.OptMsg"),
				},
				{
					Name:     proto.String("custom_feat"),
					Extendee: proto.String(".google.protobuf.FeatureSet"),
					Number:   proto.Int32(9901),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".shared.CustomFeatures"),
				},
				{
					Name:     proto.String("evolved_feat"),
					Extendee: proto.String(".google.protobuf.FeatureSet"),
					Number:   proto.Int32(9902),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".shared.EvolvedFeatures"),
				},
				{
					Name:     proto.String("raw_feat_tag"),
					Extendee: proto.String(".google.protobuf.FeatureSet"),
					Number:   proto.Int32(9903),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
				},
			}
		}
		return &descriptorpb.FileDescriptorProto{
			Name:        proto.String("shared/leaf.proto"),
			Package:     proto.String("shared"),
			Syntax:      proto.String("editions"),
			Edition:     descriptorpb.Edition_EDITION_2023.Enum(),
			Dependency:  []string{"google/protobuf/descriptor.proto"},
			MessageType: msgs,
			Extension:   exts,
		}
	}

	v1Reg := new(protoregistry.Files)
	_ = v1Reg.RegisterFile(descFile)
	leafV1, err := BuildFile(makeLeafFDP(false, false), v1Reg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(leafV1) error: %v", err)
	}
	_ = v1Reg.RegisterFile(leafV1)

	encodeBoolSubMsg := func() []byte {
		sub := protowire.AppendTag(nil, 1, protowire.VarintType)
		return protowire.AppendVarint(sub, 1)
	}
	var rawFileFeat []byte
	rawFileFeat = protowire.AppendTag(rawFileFeat, 9901, protowire.BytesType)
	rawFileFeat = protowire.AppendBytes(rawFileFeat, encodeBoolSubMsg())
	rawFileFeat = protowire.AppendTag(rawFileFeat, 9902, protowire.BytesType)
	rawFileFeat = protowire.AppendBytes(rawFileFeat, encodeBoolSubMsg())
	rawFileFeat = protowire.AppendTag(rawFileFeat, 9903, protowire.VarintType)
	rawFileFeat = protowire.AppendVarint(rawFileFeat, 77)
	fileFeat := &descriptorpb.FeatureSet{}
	fileFeat.ProtoReflect().SetUnknown(rawFileFeat)

	var rawMsgFeat []byte
	rawMsgFeat = protowire.AppendTag(rawMsgFeat, 9901, protowire.BytesType)
	rawMsgFeat = protowire.AppendBytes(rawMsgFeat, encodeBoolSubMsg())
	msgFeat := &descriptorpb.FeatureSet{}
	msgFeat.ProtoReflect().SetUnknown(rawMsgFeat)

	var rawMsgOpts []byte
	for _, tagVal := range []string{"alpha", "beta"} {
		rawMsgOpts = protowire.AppendTag(rawMsgOpts, 50001, protowire.BytesType)
		rawMsgOpts = protowire.AppendString(rawMsgOpts, tagVal)
	}
	optSub := protowire.AppendTag(nil, 1, protowire.BytesType)
	optSub = protowire.AppendString(optSub, "v1-authored")
	rawMsgOpts = protowire.AppendTag(rawMsgOpts, 50002, protowire.BytesType)
	rawMsgOpts = protowire.AppendBytes(rawMsgOpts, optSub)
	midMsgOpts := &descriptorpb.MessageOptions{Features: msgFeat}
	midMsgOpts.ProtoReflect().SetUnknown(rawMsgOpts)

	fbMid, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("shared/mid.proto"),
		Package:    proto.String("shared"),
		Syntax:     proto.String("editions"),
		Edition:    descriptorpb.Edition_EDITION_2023.Enum(),
		Dependency: []string{"shared/leaf.proto"},
		Options:    &descriptorpb.FileOptions{Features: fileFeat},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name:    proto.String("MidMsg"),
			Options: midMsgOpts,
		}},
	}, v1Reg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatalf("BuildFile(fbMid) error: %v", err)
	}
	if len(fbMid.Messages().ByName("MidMsg").Options().ProtoReflect().GetUnknown()) != 0 {
		t.Fatal("expected pre-built fbMid MessageOptions to be pre-hydrated with empty GetUnknown()")
	}

	fb := FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
		switch path {
		case "google/protobuf/descriptor.proto":
			return descFile, nil
		case "shared/mid.proto":
			return fbMid, nil
		case "shared/leaf.proto":
			return leafV1, nil
		default:
			return nil, protoregistry.NotFound
		}
	})

	// 1. Raw leafV2 overrides shared/leaf.proto: repeated string, singular message, and FeatureSet extensions
	// on re-materialized shared/mid.proto must re-bind strictly to gotLeaf without panicking.
	v2Set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:       proto.String("app/top.proto"),
				Package:    proto.String("app"),
				Syntax:     proto.String("editions"),
				Edition:    descriptorpb.Edition_EDITION_2023.Enum(),
				Dependency: []string{"shared/mid.proto"},
			},
			makeLeafFDP(true, false),
		},
	}, BuildOptions{Fallback: fb})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(leafV2 override) error: %v", err)
	}
	gotLeaf, ok := v2Set.FileByPath("shared/leaf.proto")
	if !ok || gotLeaf == nil {
		t.Fatal("missing shared/leaf.proto in v2Set")
	}
	resolvedMidFD, err := v2Set.FindFileByPath("shared/mid.proto")
	if err != nil {
		t.Fatalf("FindFileByPath(shared/mid.proto) error: %v", err)
	}
	resolvedMid := resolvedMidFD.(*File)
	resolvedMidMsg := resolvedMid.Messages().ByName("MidMsg").(*Message)

	xtTags, err := v2Set.Types().FindExtensionByName("shared.tags")
	if err != nil {
		t.Fatalf("FindExtensionByName(shared.tags) error: %v", err)
	}
	gotTagsList, ok := proto.GetExtension(resolvedMidMsg.Options(), xtTags).(protoreflect.List)
	if !ok || gotTagsList.Len() != 2 || gotTagsList.Get(0).String() != "alpha" || gotTagsList.Get(1).String() != "beta" {
		t.Fatalf("proto.GetExtension(xtTags) = %v (ok=%v), want List[alpha beta]", gotTagsList, ok)
	}

	xtOptMsg, err := v2Set.Types().FindExtensionByName("shared.opt_msg")
	if err != nil {
		t.Fatalf("FindExtensionByName(shared.opt_msg) error: %v", err)
	}
	gotOptPM, ok := proto.GetExtension(resolvedMidMsg.Options(), xtOptMsg).(protoreflect.ProtoMessage)
	if !ok || gotOptPM == nil {
		t.Fatalf("proto.GetExtension(xtOptMsg) = %T, want ProtoMessage", proto.GetExtension(resolvedMidMsg.Options(), xtOptMsg))
	}
	gotOptRef := gotOptPM.ProtoReflect()
	if gotOptRef.Descriptor().ParentFile() != gotLeaf {
		t.Fatalf("singular OptMsg Descriptor().ParentFile() = %p, want gotLeaf %p", gotOptRef.Descriptor().ParentFile(), gotLeaf)
	}
	if gotLabel := gotOptRef.Get(gotOptRef.Descriptor().Fields().ByName("label")).String(); gotLabel != "v1-authored" {
		t.Fatalf("singular OptMsg.label = %q, want %q", gotLabel, "v1-authored")
	}

	xtFeat9901, err := v2Set.Types().FindExtensionByName("shared.custom_feat")
	if err != nil {
		t.Fatalf("FindExtensionByName(shared.custom_feat) error: %v", err)
	}
	xtFeat9902, err := v2Set.Types().FindExtensionByName("shared.evolved_feat")
	if err != nil {
		t.Fatalf("FindExtensionByName(shared.evolved_feat) error: %v", err)
	}
	checkFeatureSetBoundToLeaf := func(label string, fs *descriptorpb.FeatureSet, check9902Default bool) {
		t.Helper()
		if fs == nil {
			t.Fatalf("%s: nil FeatureSet", label)
		}
		fs.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			if fd.IsExtension() && fd.ParentFile() == leafV1 {
				t.Fatalf("%s retained stale leafV1 ExtensionDescriptor %s", label, fd.FullName())
			}
			if fd.IsExtension() && (fd.Number() == 9901 || fd.Number() == 9902) {
				if fd.ParentFile() != gotLeaf || v.Message().Descriptor().ParentFile() != gotLeaf {
					t.Fatalf("%s extension %s bound to %p / %p, want gotLeaf %p",
						label, fd.FullName(), fd.ParentFile(), v.Message().Descriptor().ParentFile(), gotLeaf)
				}
			}
			return true
		})
		f9901 := proto.GetExtension(fs, xtFeat9901).(protoreflect.ProtoMessage).ProtoReflect()
		if f9901.Descriptor().ParentFile() != gotLeaf || !f9901.Get(f9901.Descriptor().Fields().ByName("flag")).Bool() {
			t.Fatalf("%s custom_feat = %v (parent=%p), want flag=true on gotLeaf %p", label, f9901, f9901.Descriptor().ParentFile(), gotLeaf)
		}
		if check9902Default {
			f9902 := proto.GetExtension(fs, xtFeat9902).(protoreflect.ProtoMessage).ProtoReflect()
			if f9902.Descriptor().ParentFile() != gotLeaf ||
				!f9902.Get(f9902.Descriptor().Fields().ByName("flag")).Bool() ||
				!f9902.Get(f9902.Descriptor().Fields().ByName("v2_flag")).Bool() {
				t.Fatalf("%s evolved_feat = %v, want flag=true and v2_flag=true on gotLeaf", label, f9902)
			}
		}
	}
	checkFeatureSetBoundToLeaf("resolvedMid.Options().Features", resolvedMid.Options().(*descriptorpb.FileOptions).GetFeatures(), false)
	checkFeatureSetBoundToLeaf("resolvedMid.ResolvedFeatures()", resolvedMid.ResolvedFeatures(), true)
	checkFeatureSetBoundToLeaf("resolvedMidMsg.Options().Features", resolvedMidMsg.Options().(*descriptorpb.MessageOptions).GetFeatures(), false)
	checkFeatureSetBoundToLeaf("resolvedMidMsg.ResolvedFeatures()", resolvedMidMsg.ResolvedFeatures(), true)

	// Verify HydrateOptions fast path does not re-unmarshal already-matching extensions (even alongside regular fields).
	idempotentFDP := resolvedMid.ToSourceProto()
	idempotentMsgOpts := idempotentFDP.GetMessageType()[0].GetOptions()
	idempotentMsgOpts.Deprecated = proto.Bool(true)
	beforeOptMsg := proto.GetExtension(idempotentMsgOpts, xtOptMsg).(protoreflect.ProtoMessage)
	HydrateOptions(idempotentFDP, v2Set.Types())
	afterOptMsg := proto.GetExtension(idempotentMsgOpts, xtOptMsg).(protoreflect.ProtoMessage)
	if afterOptMsg != beforeOptMsg {
		t.Fatal("HydrateOptions unnecessarily re-unmarshaled an extension already matching resolver")
	}

	// Verify defensive handling when an external ExtensionTypeResolver returns (nil, nil).
	nilResClone := proto.Clone(idempotentFDP).(*descriptorpb.FileDescriptorProto)
	HydrateOptions(nilResClone, nilReturningExtResolver{})
	if len(nilResClone.GetMessageType()[0].GetOptions().ProtoReflect().GetUnknown()) == 0 {
		t.Fatal("expected nilReturningExtResolver to demote custom extensions to GetUnknown()")
	}

	// Verify demoteCustomFeatureExtensions preserves pointer identity on core-only, raw-unknown,
	// and built-in-only FeatureSets while demoting stale custom extensions without mutating input.
	coreOnlyFS := &descriptorpb.FeatureSet{FieldPresence: descriptorpb.FeatureSet_EXPLICIT.Enum()}
	if got := demoteCustomFeatureExtensions(coreOnlyFS); got != coreOnlyFS {
		t.Fatal("demoteCustomFeatureExtensions cloned core-only FeatureSet")
	}
	rawUnknownFS := &descriptorpb.FeatureSet{}
	rawUnknownFS.ProtoReflect().SetUnknown(rawMsgFeat)
	if got := demoteCustomFeatureExtensions(rawUnknownFS); got != rawUnknownFS {
		t.Fatal("demoteCustomFeatureExtensions cloned raw-unknown FeatureSet")
	}
	builtInFS := fbMid.ResolvedFeatures()
	// Clear custom extensions leaving only core + built-in language extensions.
	builtInClean := cloneFeatureSet(builtInFS)
	hydrateMessageInPlace(builtInClean, edition.BuiltInExtensionResolver(), newUnknownExtScanner())
	if got := demoteCustomFeatureExtensions(builtInClean); got != builtInClean {
		t.Fatal("demoteCustomFeatureExtensions cloned built-in-only FeatureSet")
	}
	v1HydratedFS := fbMid.Options().(*descriptorpb.FileOptions).GetFeatures()
	demotedV1FS := demoteCustomFeatureExtensions(v1HydratedFS)
	if demotedV1FS == v1HydratedFS || len(demotedV1FS.ProtoReflect().GetUnknown()) == 0 {
		t.Fatal("demoteCustomFeatureExtensions failed to demote pre-hydrated leafV1 FeatureSet extension")
	}
	if len(v1HydratedFS.ProtoReflect().GetUnknown()) != 0 {
		t.Fatal("demoteCustomFeatureExtensions mutated caller FeatureSet in place")
	}

	// 2. Raw leafV3 deletes all custom option and FeatureSet extensions: stale leafV1 extensions must demote to GetUnknown().
	v3Set, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:       proto.String("app/top.proto"),
				Package:    proto.String("app"),
				Syntax:     proto.String("editions"),
				Edition:    descriptorpb.Edition_EDITION_2023.Enum(),
				Dependency: []string{"shared/mid.proto"},
			},
			makeLeafFDP(true, true),
		},
	}, BuildOptions{Fallback: fb})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(leafV3 deleted extensions) error: %v", err)
	}
	v3MidFD, err := v3Set.FindFileByPath("shared/mid.proto")
	if err != nil {
		t.Fatal(err)
	}
	v3Mid := v3MidFD.(*File)
	v3MidMsgOpts := v3Mid.Messages().ByName("MidMsg").Options().(*descriptorpb.MessageOptions)
	v3MidMsgOpts.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if fd.IsExtension() {
			t.Fatalf("deleted MessageOptions extension %s remained populated instead of demoting to GetUnknown()", fd.FullName())
		}
		return true
	})
	if len(v3MidMsgOpts.ProtoReflect().GetUnknown()) == 0 {
		t.Fatal("deleted MessageOptions extensions were lost instead of demoting to GetUnknown()")
	}
	for _, fs := range []*descriptorpb.FeatureSet{
		v3Mid.Options().(*descriptorpb.FileOptions).GetFeatures(),
		v3Mid.ResolvedFeatures(),
		v3MidMsgOpts.GetFeatures(),
		v3Mid.Messages().ByName("MidMsg").(*Message).ResolvedFeatures(),
	} {
		fs.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
			if fd.IsExtension() && fd.ParentFile() == leafV1 {
				t.Fatalf("deleted FeatureSet extension %s remained bound to leafV1", fd.FullName())
			}
			return true
		})
		if len(fs.ProtoReflect().GetUnknown()) == 0 {
			t.Fatal("deleted FeatureSet custom extension bytes missing from GetUnknown()")
		}
	}
}

func TestRematerializePreservesUnstableAdmissionAndSourceAnnotations(t *testing.T) {
	t.Parallel()

	// 1. Pre-admitted EDITION_UNSTABLE *Files re-materialize in NewSet, NewPartialSet, and Fallback without AllowUnstable.
	unstableAppWithPlaceholder, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:             proto.String("acme/unstable_app.proto"),
		Package:          proto.String("acme"),
		Syntax:           proto.String("editions"),
		Edition:          descriptorpb.Edition_EDITION_UNSTABLE.Enum(),
		OptionDependency: []string{"acme/unstable_opt.proto"},
		MessageType:      []*descriptorpb.DescriptorProto{{Name: proto.String("UnstableMsg")}},
	}, nil, BuildOptions{AllowUnstable: true}, nil)
	if err != nil {
		t.Fatalf("BuildFile(unstableAppWithPlaceholder) error: %v", err)
	}
	if !unstableAppWithPlaceholder.OptionImports().Get(0).IsPlaceholder() {
		t.Fatal("expected initial unstable_opt.proto OptionImport to be a placeholder")
	}
	unstableOpt, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/unstable_opt.proto"),
		Package: proto.String("acme.opt"),
		Syntax:  proto.String("editions"),
		Edition: descriptorpb.Edition_EDITION_UNSTABLE.Enum(),
	}, nil, BuildOptions{AllowUnstable: true}, nil)
	if err != nil {
		t.Fatalf("BuildFile(unstableOpt) error: %v", err)
	}

	for _, buildFn := range []func(...*File) (*Set, error){NewSet, NewPartialSet} {
		uSet, uErr := buildFn(unstableAppWithPlaceholder, unstableOpt)
		if uErr != nil {
			t.Fatalf("NewSet/NewPartialSet rejected pre-admitted EDITION_UNSTABLE file: %v", uErr)
		}
		gotApp, ok := uSet.FileByPath("acme/unstable_app.proto")
		if !ok || gotApp == nil || gotApp.EditionValue() != edition.Unstable {
			t.Fatalf("FileByPath(acme/unstable_app.proto) = %v, want EDITION_UNSTABLE", gotApp)
		}
		if gotApp.OptionImports().Get(0).IsPlaceholder() || gotApp.OptionImports().Get(0).FileDescriptor != unstableOpt {
			t.Fatalf("unstable_app.proto OptionImports not upgraded to unstableOpt: %v", gotApp.OptionImports().Get(0))
		}
	}

	fbUnstableSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:       proto.String("acme/stable_top.proto"),
				Package:    proto.String("acme"),
				Syntax:     proto.String("editions"),
				Edition:    descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency: []string{"acme/unstable_app.proto"},
			},
			{
				Name:    proto.String("acme/unstable_opt.proto"),
				Package: proto.String("acme.opt"),
				Syntax:  proto.String("editions"),
				Edition: descriptorpb.Edition_EDITION_2024.Enum(),
			},
		},
	}, BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			if path == "acme/unstable_app.proto" {
				return unstableAppWithPlaceholder, nil
			}
			return nil, protoregistry.NotFound
		}),
	})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet failed re-materializing Fallback EDITION_UNSTABLE file: %v", err)
	}
	if gotFBApp, findErr := fbUnstableSet.FindFileByPath("acme/unstable_app.proto"); findErr != nil ||
		gotFBApp == unstableAppWithPlaceholder ||
		OptionImports(gotFBApp).Get(0).IsPlaceholder() {
		t.Fatalf("Fallback EDITION_UNSTABLE file failed OptionImports upgrade: %v (err=%v)", gotFBApp, findErr)
	}

	// 2. SourceAnnotations (FileMeta, per-declaration Meta, ExtensionRangeMeta, ReferencedSymbols, Pass2OnlyFeaturesPaths)
	// survive re-materialization intact in NewSet and BuildFileDescriptorSet.
	mkMeta := func(base int) SourceMeta {
		return SourceMeta{
			Span:     span.Span{Start: base, End: base + 20},
			NameSpan: span.Span{Start: base + 2, End: base + 8},
		}
	}
	fileMeta := mkMeta(10)
	msgMeta := mkMeta(40)
	xrMeta := mkMeta(70)
	valFieldMeta := mkMeta(100)
	oneofMeta := mkMeta(130)
	oneofFieldMeta := mkMeta(160)
	nestedMsgMeta := mkMeta(190)
	nestedEnumMeta := mkMeta(220)
	nestedEnumValMeta := mkMeta(250)
	nestedExtMeta := mkMeta(280)
	topEnumMeta := mkMeta(310)
	topEnumValMeta := mkMeta(340)
	topExtMeta := mkMeta(370)
	svcMeta := mkMeta(400)
	methMeta := mkMeta(430)

	ann := &SourceAnnotations{
		FileMeta:          fileMeta,
		ReferencedSymbols: []protoreflect.FullName{"acme.AnnotatedMsg", "acme.TopEnum"},
	}
	ann.RecordMeta([]int32{PathFileMessageType, 0}, msgMeta)
	ann.RecordMeta([]int32{PathFileMessageType, 0, PathMessageExtensionRange, 0}, xrMeta)
	ann.RecordMeta([]int32{PathFileMessageType, 0, PathMessageField, 0}, valFieldMeta)
	ann.RecordMeta([]int32{PathFileMessageType, 0, PathMessageOneofDecl, 0}, oneofMeta)
	ann.RecordMeta([]int32{PathFileMessageType, 0, PathMessageField, 1}, oneofFieldMeta)
	ann.RecordMeta([]int32{PathFileMessageType, 0, PathMessageNestedType, 0}, nestedMsgMeta)
	ann.RecordMeta([]int32{PathFileMessageType, 0, PathMessageEnumType, 0}, nestedEnumMeta)
	ann.RecordMeta([]int32{PathFileMessageType, 0, PathMessageEnumType, 0, PathEnumValue, 0}, nestedEnumValMeta)
	ann.RecordMeta([]int32{PathFileMessageType, 0, PathMessageExtension, 0}, nestedExtMeta)
	ann.RecordMeta([]int32{PathFileEnumType, 0}, topEnumMeta)
	ann.RecordMeta([]int32{PathFileEnumType, 0, PathEnumValue, 0}, topEnumValMeta)
	ann.RecordMeta([]int32{PathFileExtension, 0}, topExtMeta)
	ann.RecordMeta([]int32{PathFileService, 0}, svcMeta)
	ann.RecordMeta([]int32{PathFileService, 0, PathServiceMethod, 0}, methMeta)
	pass2OptPath := []int32{PathFileMessageType, 0, PathMessageField, 0, PathFieldOptions}
	ann.RecordPass2OnlyFeaturesPath(pass2OptPath)

	annotatedFile, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:             proto.String("acme/annotated.proto"),
		Package:          proto.String("acme"),
		Syntax:           proto.String("editions"),
		Edition:          descriptorpb.Edition_EDITION_2023.Enum(),
		OptionDependency: []string{"acme/opt_dep.proto"},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name:           proto.String("AnnotatedMsg"),
			ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(100), End: proto.Int32(200)}},
			OneofDecl:      []*descriptorpb.OneofDescriptorProto{{Name: proto.String("choice")}},
			Field: []*descriptorpb.FieldDescriptorProto{
				{
					Name:         proto.String("val"),
					Number:       proto.Int32(1),
					Label:        descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:         descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
					DefaultValue: proto.String("42"),
					Options: &descriptorpb.FieldOptions{
						Features: &descriptorpb.FeatureSet{
							FieldPresence: descriptorpb.FeatureSet_IMPLICIT.Enum(),
						},
					},
				},
				{
					Name:       proto.String("choice_a"),
					Number:     proto.Int32(2),
					Label:      descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:       descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
					OneofIndex: proto.Int32(0),
				},
			},
			NestedType: []*descriptorpb.DescriptorProto{{Name: proto.String("NestedMsg")}},
			EnumType: []*descriptorpb.EnumDescriptorProto{{
				Name:  proto.String("NestedEnum"),
				Value: []*descriptorpb.EnumValueDescriptorProto{{Name: proto.String("NESTED_ZERO"), Number: proto.Int32(0)}},
			}},
			Extension: []*descriptorpb.FieldDescriptorProto{{
				Name:     proto.String("nested_ext"),
				Extendee: proto.String(".acme.AnnotatedMsg"),
				Number:   proto.Int32(101),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
			}},
		}},
		EnumType: []*descriptorpb.EnumDescriptorProto{{
			Name:  proto.String("TopEnum"),
			Value: []*descriptorpb.EnumValueDescriptorProto{{Name: proto.String("TOP_ZERO"), Number: proto.Int32(0)}},
		}},
		Extension: []*descriptorpb.FieldDescriptorProto{{
			Name:     proto.String("top_ext"),
			Extendee: proto.String(".acme.AnnotatedMsg"),
			Number:   proto.Int32(102),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
		}},
		Service: []*descriptorpb.ServiceDescriptorProto{{
			Name: proto.String("AnnotatedSvc"),
			Method: []*descriptorpb.MethodDescriptorProto{{
				Name:       proto.String("Call"),
				InputType:  proto.String(".acme.AnnotatedMsg"),
				OutputType: proto.String(".acme.AnnotatedMsg"),
			}},
		}},
	}, nil, DefaultBuildOptions(), ann)
	if err != nil {
		t.Fatalf("BuildFile(annotatedFile) error: %v", err)
	}

	optDepFile, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/opt_dep.proto"),
		Package: proto.String("acme.opt"),
		Syntax:  proto.String("editions"),
		Edition: descriptorpb.Edition_EDITION_2023.Enum(),
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	verifyAnnotated := func(label string, got *File, wantOptDep protoreflect.FileDescriptor) {
		t.Helper()
		if got == annotatedFile {
			t.Fatalf("%s: expected re-materialized *File pointer distinct from annotatedFile", label)
		}
		if got.OptionImports().Get(0).FileDescriptor != wantOptDep {
			t.Fatalf("%s: OptionImports[0] = %p, want %p", label, got.OptionImports().Get(0).FileDescriptor, wantOptDep)
		}
		if got.Meta() != fileMeta {
			t.Fatalf("%s: File.Meta() = %+v, want %+v", label, got.Meta(), fileMeta)
		}
		if !slices.Equal(got.ReferencedSymbols(), []protoreflect.FullName{"acme.AnnotatedMsg", "acme.TopEnum"}) {
			t.Fatalf("%s: ReferencedSymbols() = %v", label, got.ReferencedSymbols())
		}
		gotPass2 := got.Pass2OnlyFeaturesPaths()
		if len(gotPass2) != 1 || !slices.Equal(gotPass2[0], pass2OptPath) {
			t.Fatalf("%s: Pass2OnlyFeaturesPaths() = %v, want [%v]", label, gotPass2, pass2OptPath)
		}
		msg := got.Messages().ByName("AnnotatedMsg").(*Message)
		if msg.Meta() != msgMeta || msg.ExtensionRangeMeta(0) != xrMeta {
			t.Fatalf("%s: Message/ExtRange Meta mismatch: msg=%+v xr=%+v", label, msg.Meta(), msg.ExtensionRangeMeta(0))
		}
		valFld := msg.Fields().ByName("val").(*Field)
		if valFld.Meta() != valFieldMeta || !valFld.HasPresence() || valFld.Default().Int() != 42 {
			t.Fatalf("%s: val Field Meta=%+v HasPresence=%v Default=%v", label, valFld.Meta(), valFld.HasPresence(), valFld.Default())
		}
		if valFld.Options().(*descriptorpb.FieldOptions).GetFeatures().GetFieldPresence() != descriptorpb.FeatureSet_IMPLICIT {
			t.Fatalf("%s: val wire FieldOptions.Features.FieldPresence lost IMPLICIT", label)
		}
		if oo := msg.Oneofs().ByName("choice").(*Oneof); oo.Meta() != oneofMeta {
			t.Fatalf("%s: Oneof Meta = %+v, want %+v", label, oo.Meta(), oneofMeta)
		}
		if cf := msg.Fields().ByName("choice_a").(*Field); cf.Meta() != oneofFieldMeta {
			t.Fatalf("%s: Oneof Field Meta = %+v, want %+v", label, cf.Meta(), oneofFieldMeta)
		}
		if nm := msg.Messages().ByName("NestedMsg").(*Message); nm.Meta() != nestedMsgMeta {
			t.Fatalf("%s: NestedMsg Meta = %+v, want %+v", label, nm.Meta(), nestedMsgMeta)
		}
		ne := msg.Enums().ByName("NestedEnum").(*Enum)
		if ne.Meta() != nestedEnumMeta || ne.Values().ByName("NESTED_ZERO").(*EnumValue).Meta() != nestedEnumValMeta {
			t.Fatalf("%s: NestedEnum/Value Meta mismatch", label)
		}
		if nx := msg.Extensions().ByName("nested_ext").(*Field); nx.Meta() != nestedExtMeta {
			t.Fatalf("%s: nested_ext Meta = %+v, want %+v", label, nx.Meta(), nestedExtMeta)
		}
		te := got.Enums().ByName("TopEnum").(*Enum)
		if te.Meta() != topEnumMeta || te.Values().ByName("TOP_ZERO").(*EnumValue).Meta() != topEnumValMeta {
			t.Fatalf("%s: TopEnum/Value Meta mismatch", label)
		}
		if tx := got.Extensions().ByName("top_ext").(*Field); tx.Meta() != topExtMeta {
			t.Fatalf("%s: top_ext Meta = %+v, want %+v", label, tx.Meta(), topExtMeta)
		}
		svc := got.Services().ByName("AnnotatedSvc").(*Service)
		if svc.Meta() != svcMeta || svc.Methods().ByName("Call").(*Method).Meta() != methMeta {
			t.Fatalf("%s: Service/Method Meta mismatch", label)
		}
	}

	newSetRes, err := NewSet(annotatedFile, optDepFile)
	if err != nil {
		t.Fatalf("NewSet(annotatedFile, optDepFile) error: %v", err)
	}
	gotFromNewSet, _ := newSetRes.FileByPath("acme/annotated.proto")
	verifyAnnotated("NewSet", gotFromNewSet, optDepFile)

	fdsRes, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:       proto.String("acme/consumer.proto"),
				Package:    proto.String("acme"),
				Syntax:     proto.String("editions"),
				Edition:    descriptorpb.Edition_EDITION_2023.Enum(),
				Dependency: []string{"acme/annotated.proto"},
			},
			optDepFile.ToSourceProto(),
		},
	}, BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			if path == "acme/annotated.proto" {
				return annotatedFile, nil
			}
			return nil, protoregistry.NotFound
		}),
	})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(annotated Fallback) error: %v", err)
	}
	gotFromFDS, err := fdsRes.FindFileByPath("acme/annotated.proto")
	if err != nil {
		t.Fatal(err)
	}
	gotFDSOptDep, _ := fdsRes.FileByPath("acme/opt_dep.proto")
	verifyAnnotated("BuildFileDescriptorSet", gotFromFDS.(*File), gotFDSOptDep)

	// Explicit BuildOptions.Annotations[p] overrides extracted annotations when caller supplies one.
	overrideMeta := mkMeta(900)
	overrideAnn := ann.Clone()
	overrideAnn.FileMeta = overrideMeta
	overrideSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:       proto.String("acme/consumer.proto"),
				Package:    proto.String("acme"),
				Syntax:     proto.String("editions"),
				Edition:    descriptorpb.Edition_EDITION_2023.Enum(),
				Dependency: []string{"acme/annotated.proto"},
			},
			optDepFile.ToSourceProto(),
		},
	}, BuildOptions{
		Annotations: map[string]*SourceAnnotations{"acme/annotated.proto": overrideAnn},
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			if path == "acme/annotated.proto" {
				return annotatedFile, nil
			}
			return nil, protoregistry.NotFound
		}),
	})
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(override Annotations) error: %v", err)
	}
	gotOverrideFD, _ := overrideSet.FindFileByPath("acme/annotated.proto")
	if gotOverrideFD.(*File).Meta() != overrideMeta {
		t.Fatalf("explicit BuildOptions.Annotations override ignored: got %+v, want %+v", gotOverrideFD.(*File).Meta(), overrideMeta)
	}
}

func TestNewPartialSetRetainsPreBuiltFileWhenRematerializationFailsAgainstSkewedDep(t *testing.T) {
	t.Parallel()

	baseV1, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/base.proto"),
		Package: proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("SharedMsg")},
			{Name: proto.String("V1Only")},
		},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	v1Reg := new(protoregistry.Files)
	_ = v1Reg.RegisterFile(baseV1)

	leaf1, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/leaf1.proto"),
		Package:    proto.String("acme"),
		Dependency: []string{"acme/base.proto"},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("Leaf1"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:     proto.String("v1"),
				Number:   proto.Int32(1),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.V1Only"),
			}},
		}},
	}, v1Reg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	baseV2, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String("acme/base.proto"),
		Package:     proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("SharedMsg")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Resilient NewPartialSet retains pre-built leaf1 alongside baseV2 when re-materializing leaf1 fails.
	partialSet, err := NewPartialSet(leaf1, baseV2)
	if err != nil {
		t.Fatalf("NewPartialSet(leaf1, baseV2) aborted instead of retaining pre-built leaf1: %v", err)
	}
	if gotLeaf1, ok := partialSet.FileByPath("acme/leaf1.proto"); !ok || gotLeaf1 != leaf1 {
		t.Fatalf("NewPartialSet FileByPath(acme/leaf1.proto) = %p, want retained leaf1 %p", gotLeaf1, leaf1)
	}
	if gotBase, ok := partialSet.FileByPath("acme/base.proto"); !ok || gotBase != baseV2 {
		t.Fatalf("NewPartialSet FileByPath(acme/base.proto) = %p, want baseV2 %p", gotBase, baseV2)
	}
	if gotLeafMsg, findErr := partialSet.FindDescriptorByName("acme.Leaf1"); findErr != nil || gotLeafMsg.ParentFile() != leaf1 {
		t.Fatalf("FindDescriptorByName(acme.Leaf1) = (%v, %v), want leaf1", gotLeafMsg, findErr)
	}
	if gotV1Only, findErr := partialSet.FindDescriptorByName("acme.V1Only"); findErr != nil || gotV1Only.ParentFile() != baseV1 {
		t.Fatalf("FindDescriptorByName(acme.V1Only) = (%v, %v), want baseV1", gotV1Only, findErr)
	}

	// Strict NewSet(leaf1, baseV2) fails closed on conflicting acme/base.proto descriptors,
	// and strict re-materialization against single-instance baseV2 (placeholder import in NewSet
	// or raw override in BuildFileDescriptorSet) fails closed with ErrUnresolvedSymbol!
	_, strictConflictErr := NewSet(leaf1, baseV2)
	assertDescErr(t, strictConflictErr, ErrDescriptorConflict, "acme/base.proto", "", "")

	leaf1PlaceholderImport := *leaf1
	leaf1PlaceholderImport.imports = fileImports{
		items: []protoreflect.FileImport{{FileDescriptor: &File{path: "acme/base.proto", isPlaceholder: true}}},
	}
	_, strictNewSetUnresErr := NewSet(&leaf1PlaceholderImport, baseV2)
	assertDescErr(t, strictNewSetUnresErr, ErrUnresolvedSymbol, "acme/leaf1.proto", "acme.Leaf1.v1", "")

	partialPlaceholderSet, err := NewPartialSet(&leaf1PlaceholderImport, baseV2)
	if err != nil {
		t.Fatalf("NewPartialSet(leaf1PlaceholderImport, baseV2) error: %v", err)
	}
	if got, ok := partialPlaceholderSet.FileByPath("acme/leaf1.proto"); !ok || got != &leaf1PlaceholderImport {
		t.Fatalf("NewPartialSet failed to retain leaf1PlaceholderImport: got %p", got)
	}

	_, strictFDSUnresErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{
				Name:       proto.String("acme/top.proto"),
				Package:    proto.String("acme"),
				Dependency: []string{"acme/leaf1.proto"},
			},
			baseV2.ToSourceProto(),
		},
	}, BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			if path == "acme/leaf1.proto" {
				return leaf1, nil
			}
			return nil, protoregistry.NotFound
		}),
	})
	assertDescErr(t, strictFDSUnresErr, ErrUnresolvedSymbol, "acme/leaf1.proto", "acme.Leaf1.v1", "")
}

type sliceImportsFD struct {
	protoreflect.FileDescriptor
	imps []protoreflect.FileImport
}

func (s sliceImportsFD) Imports() protoreflect.FileImports {
	return &fileImports{items: s.imps}
}

type dynamicHopCycleFD struct {
	protoreflect.FileDescriptor
	t       *testing.T
	hop     int
	nonComp []int
}

func (d dynamicHopCycleFD) Imports() protoreflect.FileImports {
	if d.hop >= 2 {
		d.t.Fatalf("active-path cycle guard failed to terminate before hop %d", d.hop)
	}
	nextBase, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String(d.Path()),
		Package:     proto.String("dyncyc"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String(fmt.Sprintf("Hop%d", d.hop+1))}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		d.t.Fatal(err)
	}
	next := dynamicHopCycleFD{
		FileDescriptor: nextBase,
		t:              d.t,
		hop:            d.hop + 1,
		nonComp:        []int{d.hop + 1},
	}
	return &fileImports{items: []protoreflect.FileImport{{FileDescriptor: next}}}
}

func TestSetBuilderUncomparableCyclesDiamondsAndDistinctConflicts(t *testing.T) {
	t.Parallel()

	if isComparableValue(reflect.ValueOf(sliceImportsFD{})) {
		t.Fatal("sliceImportsFD must be non-comparable")
	}

	// 1. Self-cycle (uSelf -> uSelf) and 2-node cycle (uA -> uB -> uA) of sliceImportsFD
	// across BuildFileDescriptorSet (Fallback), NewSet, and NewPartialSet.
	selfBase, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("uncomp_self.proto"),
		Package: proto.String("ucyc"),
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	selfImps := make([]protoreflect.FileImport, 1)
	uSelf := sliceImportsFD{FileDescriptor: selfBase, imps: selfImps}
	selfImps[0] = protoreflect.FileImport{FileDescriptor: uSelf}

	_, fdsSelfErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:       proto.String("entry_self.proto"),
			Dependency: []string{"uncomp_self.proto"},
		}},
	}, BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			if path == "uncomp_self.proto" {
				return uSelf, nil
			}
			return nil, protoregistry.NotFound
		}),
	})
	assertDescErr(t, fdsSelfErr, ErrImportCycle, "uncomp_self.proto", "", "uncomp_self.proto")

	selfHolder := &File{
		path:    "holder_self.proto",
		imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: uSelf}}},
	}
	_, strictSelfErr := NewSet(selfHolder)
	assertDescErr(t, strictSelfErr, ErrImportCycle, "uncomp_self.proto", "", "uncomp_self.proto")
	_, partialSelfErr := NewPartialSet(selfHolder)
	assertDescErr(t, partialSelfErr, ErrImportCycle, "uncomp_self.proto", "", "uncomp_self.proto")

	baseA, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("uncomp_cyc_a.proto"),
		Package: proto.String("ucyc"),
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	baseB, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("uncomp_cyc_b.proto"),
		Package: proto.String("ucyc"),
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	impsA := make([]protoreflect.FileImport, 1)
	impsB := make([]protoreflect.FileImport, 1)
	uA := sliceImportsFD{FileDescriptor: baseA, imps: impsA}
	uB := sliceImportsFD{FileDescriptor: baseB, imps: impsB}
	impsA[0] = protoreflect.FileImport{FileDescriptor: uB}
	impsB[0] = protoreflect.FileImport{FileDescriptor: uA}

	_, fdsTwoHopErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:       proto.String("entry_two_hop.proto"),
			Dependency: []string{"uncomp_cyc_a.proto"},
		}},
	}, BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			switch path {
			case "uncomp_cyc_a.proto":
				return uA, nil
			case "uncomp_cyc_b.proto":
				return uB, nil
			default:
				return nil, protoregistry.NotFound
			}
		}),
	})
	assertDescErr(t, fdsTwoHopErr, ErrImportCycle, "uncomp_cyc_b.proto", "", "uncomp_cyc_a.proto")

	twoHopHolder := &File{
		path:    "holder_two_hop.proto",
		imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: uA}}},
	}
	_, strictTwoHopErr := NewSet(twoHopHolder)
	assertDescErr(t, strictTwoHopErr, ErrImportCycle, "uncomp_cyc_b.proto", "", "uncomp_cyc_a.proto")
	_, partialTwoHopErr := NewPartialSet(twoHopHolder)
	assertDescErr(t, partialTwoHopErr, ErrImportCycle, "uncomp_cyc_b.proto", "", "uncomp_cyc_a.proto")

	// Per-hop distinct-digest uncomparable cycle proves active-path cycle termination
	// does not rely on content-digest collision, and placeholder back-edges do not
	// re-query Fallback for an already-expanding path.
	dynBase0, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String("uncomp_dyn_cyc.proto"),
		Package:     proto.String("dyncyc"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Hop0")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	uDyn0 := dynamicHopCycleFD{FileDescriptor: dynBase0, t: t, hop: 0, nonComp: []int{0}}
	dynHolder := &File{
		path:    "holder_dyn_cyc.proto",
		imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: uDyn0}}},
	}
	_, dynStrictErr := NewSet(dynHolder)
	assertDescErr(t, dynStrictErr, ErrImportCycle, "uncomp_dyn_cyc.proto", "", "uncomp_dyn_cyc.proto")
	_, dynPartialErr := NewPartialSet(dynHolder)
	assertDescErr(t, dynPartialErr, ErrImportCycle, "uncomp_dyn_cyc.proto", "", "uncomp_dyn_cyc.proto")

	phBase, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("uncomp_ph_active.proto"),
		Package: proto.String("ucyc"),
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	uPhActive := sliceImportsFD{
		FileDescriptor: phBase,
		imps:           []protoreflect.FileImport{{FileDescriptor: &File{path: "uncomp_ph_active.proto", isPlaceholder: true}}},
	}
	phBridgeBase, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("uncomp_ph_bridge.proto"),
		Package: proto.String("ucyc"),
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	uPhBridge := sliceImportsFD{
		FileDescriptor: phBridgeBase,
		imps:           []protoreflect.FileImport{{FileDescriptor: uPhActive}},
	}
	activeFallbackCalls := 0
	_, phActiveErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:       proto.String("entry_ph_active.proto"),
			Dependency: []string{"uncomp_ph_bridge.proto"},
		}},
	}, BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			switch path {
			case "uncomp_ph_bridge.proto":
				return uPhBridge, nil
			case "uncomp_ph_active.proto":
				activeFallbackCalls++
				return uPhActive, nil
			default:
				return nil, protoregistry.NotFound
			}
		}),
	})
	assertDescErr(t, phActiveErr, ErrImportCycle, "uncomp_ph_active.proto", "", "uncomp_ph_active.proto")
	if activeFallbackCalls != 0 {
		t.Fatalf("Fallback queried %d times for active expansion path, want 0", activeFallbackCalls)
	}

	// 2. 28-stage, 58-file acyclic diamond ladder of sliceImportsFD.
	const stages = 28
	makeStageFD := func(name string, imps []protoreflect.FileImport) sliceImportsFD {
		t.Helper()
		base, buildErr := BuildFile(&descriptorpb.FileDescriptorProto{
			Name: proto.String(name),
		}, nil, DefaultBuildOptions(), nil)
		if buildErr != nil {
			t.Fatal(buildErr)
		}
		return sliceImportsFD{FileDescriptor: base, imps: imps}
	}
	uCurA := makeStageFD("ud0_a.proto", nil)
	uCurB := makeStageFD("ud0_b.proto", nil)
	for s := 1; s <= stages; s++ {
		stageImps := []protoreflect.FileImport{
			{FileDescriptor: uCurA},
			{FileDescriptor: uCurB},
		}
		uNextA := makeStageFD(fmt.Sprintf("ud%d_a.proto", s), stageImps)
		uNextB := makeStageFD(fmt.Sprintf("ud%d_b.proto", s), stageImps)
		uCurA, uCurB = uNextA, uNextB
	}
	// Pass the top stage (ud28_a.proto, ud28_b.proto) via direct *File roots wrapping
	// stage 27's sliceImportsFD diamond so NewPartialSet materializes exact 58 files,
	// and ALSO test a root holder importing all 58 sliceImportsFD nodes directly.
	topFileA, err := BuildFile(&descriptorpb.FileDescriptorProto{Name: proto.String("ud28_a.proto")}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	topFileB, err := BuildFile(&descriptorpb.FileDescriptorProto{Name: proto.String("ud28_b.proto")}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	topFileA.imports = fileImports{items: uCurA.imps}
	topFileB.imports = fileImports{items: uCurB.imps}

	partialDiamond58, err := NewPartialSet(topFileA, topFileB)
	if err != nil {
		t.Fatalf("NewPartialSet 58-file uncomparable diamond error: %v", err)
	}
	if len(partialDiamond58.AllFiles()) != 2*(stages+1) {
		t.Fatalf("NewPartialSet 58-file uncomparable diamond AllFiles = %d, want %d", len(partialDiamond58.AllFiles()), 2*(stages+1))
	}
	for s := 0; s <= stages; s++ {
		for _, side := range []string{"a", "b"} {
			wantPath := fmt.Sprintf("ud%d_%s.proto", s, side)
			if _, findErr := partialDiamond58.FindFileByPath(wantPath); findErr != nil {
				t.Fatalf("FindFileByPath(%q) error: %v", wantPath, findErr)
			}
		}
	}

	diamondHolder := &File{
		path: "ud_holder.proto",
		imports: fileImports{items: []protoreflect.FileImport{
			{FileDescriptor: uCurA},
			{FileDescriptor: uCurB},
		}},
	}
	partialDiamondHeld, err := NewPartialSet(diamondHolder)
	if err != nil || len(partialDiamondHeld.AllFiles()) != 2*(stages+1)+1 {
		t.Fatalf("NewPartialSet(diamondHolder) = (%v, %v), want %d files", partialDiamondHeld, err, 2*(stages+1)+1)
	}

	_, strictDiamondErr := NewSet(topFileA, topFileB)
	assertDescErr(t, strictDiamondErr, ErrDescriptorConflict, "ud0_a.proto", "", "")
	_, strictHeldDiamondErr := NewSet(diamondHolder)
	assertDescErr(t, strictHeldDiamondErr, ErrDescriptorConflict, "ud0_a.proto", "", "")

	_, fdsDiamondErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:       proto.String("ud_fds_entry.proto"),
			Dependency: []string{"ud28_a.proto", "ud28_b.proto"},
		}},
	}, BuildOptions{
		Fallback: FallbackFunc(func(path string) (protoreflect.FileDescriptor, error) {
			switch path {
			case "ud28_a.proto":
				return uCurA, nil
			case "ud28_b.proto":
				return uCurB, nil
			default:
				return nil, protoregistry.NotFound
			}
		}),
	})
	assertDescErr(t, fdsDiamondErr, ErrDescriptorConflict, "ud0_a.proto", "", "")

	// 3. Two genuinely distinct sliceImportsFD schemas sharing "dup_uncomp.proto"
	// (MsgV1 vs MsgV2) in NewPartialSet keep both declarations discoverable.
	dupBase1, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String("dup_uncomp.proto"),
		Package:     proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("MsgV1")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dupBase2, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String("dup_uncomp.proto"),
		Package:     proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("MsgV2")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	uDup1 := sliceImportsFD{FileDescriptor: dupBase1}
	uDup2 := sliceImportsFD{FileDescriptor: dupBase2}
	dupHolder1 := &File{
		path:    "dup_uncomp_h1.proto",
		imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: uDup1}}},
	}
	dupHolder2 := &File{
		path:    "dup_uncomp_h2.proto",
		imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: uDup2}}},
	}
	partialDup, err := NewPartialSet(dupHolder1, dupHolder2)
	if err != nil {
		t.Fatalf("NewPartialSet(dupHolder1, dupHolder2) error: %v", err)
	}
	if d1, findErr := partialDup.FindDescriptorByName("acme.MsgV1"); findErr != nil || d1.FullName() != "acme.MsgV1" {
		t.Fatalf("FindDescriptorByName(acme.MsgV1) = (%v, %v)", d1, findErr)
	}
	if d2, findErr := partialDup.FindDescriptorByName("acme.MsgV2"); findErr != nil || d2.FullName() != "acme.MsgV2" {
		t.Fatalf("FindDescriptorByName(acme.MsgV2) = (%v, %v)", d2, findErr)
	}

	// Distinct sliceImportsFD schemas carrying partially initialized proto2 options
	// (UninterpretedOption_NamePart missing required fields) must still produce
	// distinct digests rather than collapsing to empty marshal errors.
	partialOpts := &descriptorpb.FileOptions{
		UninterpretedOption: []*descriptorpb.UninterpretedOption{{
			Name: []*descriptorpb.UninterpretedOption_NamePart{{}},
		}},
	}
	pDup1 := &File{
		path:     "dup_partial_opts.proto",
		pkg:      "acme",
		opts:     partialOpts,
		messages: newMessageDescriptors([]*Message{{name: "PartialMsgV1", fullName: "acme.PartialMsgV1"}}),
	}
	pDup2 := &File{
		path:     "dup_partial_opts.proto",
		pkg:      "acme",
		opts:     partialOpts,
		messages: newMessageDescriptors([]*Message{{name: "PartialMsgV2", fullName: "acme.PartialMsgV2"}}),
	}
	pHolder1 := &File{
		path:    "dup_partial_h1.proto",
		imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: sliceImportsFD{FileDescriptor: pDup1}}}},
	}
	pHolder2 := &File{
		path:    "dup_partial_h2.proto",
		imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: sliceImportsFD{FileDescriptor: pDup2}}}},
	}
	partialOptSet, err := NewPartialSet(pHolder1, pHolder2)
	if err != nil {
		t.Fatalf("NewPartialSet(pHolder1, pHolder2) error: %v", err)
	}
	if _, findErr := partialOptSet.FindDescriptorByName("acme.PartialMsgV1"); findErr != nil {
		t.Fatalf("FindDescriptorByName(acme.PartialMsgV1) error: %v", findErr)
	}
	if _, findErr := partialOptSet.FindDescriptorByName("acme.PartialMsgV2"); findErr != nil {
		t.Fatalf("FindDescriptorByName(acme.PartialMsgV2) error: %v", findErr)
	}

	// Uncomparable FileDescriptor carrying a custom FileOptions extension with a
	// multi-entry map<string, string> field must marshal deterministically so
	// repeated incoming edges in NewPartialSet share a single content digest.
	mapOptSchemaFDP := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("map_opt_schema.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto2"),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name:           proto.String("FileOptions"),
				ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1000), End: proto.Int32(536870912)}},
			},
			{
				Name: proto.String("MapPayload"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("tags"),
					Number:   proto.Int32(1),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".acme.MapPayload.TagsEntry"),
				}},
				NestedType: []*descriptorpb.DescriptorProto{{
					Name:    proto.String("TagsEntry"),
					Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
					Field: []*descriptorpb.FieldDescriptorProto{
						{
							Name:   proto.String("key"),
							Number: proto.Int32(1),
							Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
							Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						},
						{
							Name:   proto.String("value"),
							Number: proto.Int32(2),
							Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
							Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						},
					},
				}},
			},
		},
		Extension: []*descriptorpb.FieldDescriptorProto{{
			Name:     proto.String("map_opt"),
			Extendee: proto.String(".google.protobuf.FileOptions"),
			Number:   proto.Int32(50091),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
			TypeName: proto.String(".acme.MapPayload"),
		}},
	}
	descProtoForOpts, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("google/protobuf/descriptor.proto"),
		Package: proto.String("google.protobuf"),
		Syntax:  proto.String("proto2"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name:           proto.String("FileOptions"),
			ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1000), End: proto.Int32(536870912)}},
		}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	optSchemaReg := new(protoregistry.Files)
	_ = optSchemaReg.RegisterFile(descProtoForOpts)
	mapOptSchemaFDP.Dependency = []string{"google/protobuf/descriptor.proto"}
	mapOptSchema, err := BuildFile(mapOptSchemaFDP, optSchemaReg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	payloadMD := mapOptSchema.Messages().ByName("MapPayload")
	tagsFD := payloadMD.Fields().ByName("tags")
	payloadMsg := dynamicpb.NewMessage(payloadMD)
	tagsMap := payloadMsg.Mutable(tagsFD).Map()
	for i := range 24 {
		k := fmt.Sprintf("k_%02d", i)
		tagsMap.Set(protoreflect.ValueOfString(k).MapKey(), protoreflect.ValueOfString(fmt.Sprintf("v_%02d", i)))
	}
	mapFileOpts := &descriptorpb.FileOptions{}
	proto.SetExtension(mapFileOpts, dynamicpb.NewExtensionType(mapOptSchema.Extensions().ByName("map_opt")), payloadMsg)
	uMapOptFD := sliceImportsFD{
		FileDescriptor: &File{
			path: "uncomp_map_opts.proto",
			pkg:  "acme",
			opts: mapFileOpts,
		},
	}
	const fanIn = 16
	fanHolders := make([]*File, fanIn)
	for i := range fanIn {
		fanHolders[i] = &File{
			path:    fmt.Sprintf("map_opt_holder_%d.proto", i),
			imports: fileImports{items: []protoreflect.FileImport{{FileDescriptor: uMapOptFD}}},
		}
	}
	mapOptPartial, err := NewPartialSet(fanHolders...)
	if err != nil {
		t.Fatalf("NewPartialSet(fanHolders) error: %v", err)
	}
	if len(mapOptPartial.AllFiles()) != fanIn+1 {
		t.Fatalf("NewPartialSet(fanHolders) AllFiles = %d, want %d (deterministic map-option digest deduplication)", len(mapOptPartial.AllFiles()), fanIn+1)
	}
}

func TestNewPartialSetProtoRegistrySkipsNonPrimaryConflictingInstances(t *testing.T) {
	t.Parallel()

	earlier, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/earlier.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("Clash")},
		},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	baseInst1, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/base.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("LegacyMsg")},
		},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf1Reg := new(protoregistry.Files)
	_ = leaf1Reg.RegisterFile(baseInst1)
	leaf1, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/leaf1.proto"),
		Package:    proto.String("acme"),
		Syntax:     proto.String("proto3"),
		Dependency: []string{"acme/base.proto"},
	}, leaf1Reg, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	baseInst2, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/base.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("Clash")},
			{Name: proto.String("CurrentMsg")},
		},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	later, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/later.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("LegacyMsg")},
		},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}

	ps, err := NewPartialSet(earlier, leaf1, baseInst2, later)
	if err != nil {
		t.Fatalf("NewPartialSet error: %v", err)
	}
	if got, ok := ps.FileByPath("acme/base.proto"); !ok || got != baseInst2 {
		t.Fatalf("FileByPath(acme/base.proto) = (%v, %v), want baseInst2", got, ok)
	}

	reg := ps.ProtoRegistry()
	if _, findErr := reg.FindFileByPath("acme/base.proto"); !errors.Is(findErr, protoregistry.NotFound) {
		t.Fatalf("ProtoRegistry().FindFileByPath(acme/base.proto) err = %v, want NotFound (stale secondary baseInst1 must never register)", findErr)
	}
	gotLater, err := reg.FindFileByPath("acme/later.proto")
	if err != nil || gotLater != later {
		t.Fatalf("ProtoRegistry().FindFileByPath(acme/later.proto) = (%v, %v), want later", gotLater, err)
	}
	gotLegacy, err := reg.FindDescriptorByName("acme.LegacyMsg")
	if err != nil || gotLegacy.ParentFile() != later {
		t.Fatalf("ProtoRegistry().FindDescriptorByName(acme.LegacyMsg) = (%v, %v), want parent later", gotLegacy, err)
	}
}
