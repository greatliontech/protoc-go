package edition

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"pgregory.net/rapid"
)

func TestErrorNilSafetyFormattingAndMultiUnwrap(t *testing.T) {
	t.Parallel()

	var nilErr *Error
	if got := nilErr.Error(); got != "" {
		t.Fatalf("(*Error)(nil).Error() = %q, want empty", got)
	}
	if got := nilErr.Unwrap(); got != nil {
		t.Fatalf("(*Error)(nil).Unwrap() = %v, want nil", got)
	}

	sentinels := []error{
		ErrUnrecognizedSyntax,
		ErrUnknownEdition,
		ErrUnsupportedEdition,
		ErrInvalidFeatureDefaults,
		ErrInvalidFeatureSchema,
		ErrInvalidFeatureSupport,
		ErrUnknownFeatureValue,
		ErrStrictVisibility,
		ErrCrossFileVisibility,
	}
	for i, s1 := range sentinels {
		if s1 == nil || s1.Error() == "" {
			t.Fatalf("sentinel[%d] is nil or empty", i)
		}
		for j, s2 := range sentinels {
			if (i == j) != errors.Is(s1, s2) {
				t.Fatalf("errors.Is(%v, %v) = %v, want %v", s1, s2, errors.Is(s1, s2), i == j)
			}
		}
	}

	innerCause := &strconv.NumError{Func: "ParseFloat", Num: "1.2.3", Err: strconv.ErrSyntax}

	cases := []struct {
		name       string
		err        *Error
		wantString string
		wantUnwrap []error
	}{
		{
			name:       "zero_error",
			err:        &Error{},
			wantString: "",
			wantUnwrap: nil,
		},
		{
			name: "verbatim_message_with_err_and_cause",
			err: &Error{
				Edition: Edition2026.ToProto(),
				Symbol:  "acme.Msg",
				Field:   "acme.Msg.f",
				Message: "Exact compiler diagnostic text.",
				Err:     ErrInvalidFeatureDefaults,
				Cause:   innerCause,
			},
			wantString: "Exact compiler diagnostic text.",
			wantUnwrap: []error{ErrInvalidFeatureDefaults, innerCause},
		},
		{
			name: "empty_message_falls_back_to_err_over_cause",
			err: &Error{
				Err:   ErrUnknownEdition,
				Cause: innerCause,
			},
			wantString: ErrUnknownEdition.Error(),
			wantUnwrap: []error{ErrUnknownEdition, innerCause},
		},
		{
			name: "only_err",
			err: &Error{
				Err: ErrStrictVisibility,
			},
			wantString: ErrStrictVisibility.Error(),
			wantUnwrap: []error{ErrStrictVisibility},
		},
		{
			name: "only_cause",
			err: &Error{
				Cause: innerCause,
			},
			wantString: innerCause.Error(),
			wantUnwrap: []error{innerCause},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.err.Error(); got != tc.wantString {
				t.Fatalf("Error() = %q, want %q", got, tc.wantString)
			}
			gotUnwrap := tc.err.Unwrap()
			if !slices.Equal(gotUnwrap, tc.wantUnwrap) {
				t.Fatalf("Unwrap() = %v, want %v", gotUnwrap, tc.wantUnwrap)
			}
			var asErr *Error
			var wrapped error = tc.err
			if !errors.As(wrapped, &asErr) || asErr != tc.err {
				t.Fatalf("errors.As failed: got %v", asErr)
			}
			for _, s := range sentinels {
				wantMatch := slices.Contains(tc.wantUnwrap, s)
				if got := errors.Is(wrapped, s); got != wantMatch {
					t.Fatalf("errors.Is(err, %v) = %v, want %v", s, got, wantMatch)
				}
			}
			wantCause := slices.Contains(tc.wantUnwrap, error(innerCause))
			if got := errors.Is(wrapped, strconv.ErrSyntax); got != wantCause {
				t.Fatalf("errors.Is(err, strconv.ErrSyntax) = %v, want %v", got, wantCause)
			}
			var numErr *strconv.NumError
			if got := errors.As(wrapped, &numErr); got != wantCause {
				t.Fatalf("errors.As(err, *strconv.NumError) = %v, want %v", got, wantCause)
			}
		})
	}
}

func TestErrorRapidProperties(t *testing.T) {
	t.Parallel()

	sentinels := []error{
		nil,
		ErrUnrecognizedSyntax,
		ErrUnknownEdition,
		ErrUnsupportedEdition,
		ErrInvalidFeatureDefaults,
		ErrInvalidFeatureSchema,
		ErrInvalidFeatureSupport,
		ErrUnknownFeatureValue,
		ErrStrictVisibility,
		ErrCrossFileVisibility,
	}
	causeSentinel := errors.New("underlying cause")
	causes := []error{nil, causeSentinel}

	errGen := rapid.Custom(func(rt *rapid.T) *Error {
		return &Error{
			Edition: protogen.EditionGen().Draw(rt, "edition"),
			Symbol:  rapid.SampledFrom([]string{"", "acme.Msg", "acme.Enum.VAL"}).Draw(rt, "symbol"),
			Field:   rapid.SampledFrom([]string{"", "field_presence", "acme.Feat.flag"}).Draw(rt, "field"),
			Message: rapid.SampledFrom([]string{"", "verbatim diagnostic", "Edition 9999 is unsupported"}).Draw(rt, "msg"),
			Err:     rapid.SampledFrom(sentinels).Draw(rt, "sentinel"),
			Cause:   rapid.SampledFrom(causes).Draw(rt, "cause"),
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		e := errGen.Draw(rt, "err")
		gotText := e.Error()
		switch {
		case e.Message != "":
			if gotText != e.Message {
				rt.Fatalf("Error() = %q, want verbatim Message %q", gotText, e.Message)
			}
		case e.Err != nil:
			if gotText != e.Err.Error() {
				rt.Fatalf("Error() = %q, want Err %q", gotText, e.Err.Error())
			}
		case e.Cause != nil:
			if gotText != e.Cause.Error() {
				rt.Fatalf("Error() = %q, want Cause %q", gotText, e.Cause.Error())
			}
		default:
			if gotText != "" {
				rt.Fatalf("Error() = %q, want empty", gotText)
			}
		}

		if e.Err != nil && !errors.Is(e, e.Err) {
			rt.Fatalf("errors.Is(e, %v) = false", e.Err)
		}
		if (e.Cause != nil) != errors.Is(e, causeSentinel) {
			rt.Fatalf("errors.Is(e, causeSentinel) mismatch for Cause=%v", e.Cause)
		}
	})
}

func assertStructuredEditionError(
	t *testing.T,
	err error,
	wantSentinel error,
	wantEd descriptorpb.Edition,
	wantSym string,
	wantField string,
	wantMsg string,
	wantHasCause bool,
) *Error {
	t.Helper()
	if err == nil {
		t.Fatalf("got nil error, want sentinel %v (%q)", wantSentinel, wantMsg)
	}
	if !errors.Is(err, wantSentinel) {
		t.Fatalf("errors.Is(%v, %v) = false", err, wantSentinel)
	}
	var edErr *Error
	if !errors.As(err, &edErr) {
		t.Fatalf("errors.As(%T, *Error) = false", err)
	}
	if edErr.Edition != wantEd {
		t.Fatalf("edErr.Edition = %v, want %v (err=%q)", edErr.Edition, wantEd, err.Error())
	}
	if edErr.Symbol != wantSym {
		t.Fatalf("edErr.Symbol = %q, want %q (err=%q)", edErr.Symbol, wantSym, err.Error())
	}
	if edErr.Field != wantField {
		t.Fatalf("edErr.Field = %q, want %q (err=%q)", edErr.Field, wantField, err.Error())
	}
	if wantMsg != "" && err.Error() != wantMsg {
		t.Fatalf("err.Error() = %q, want verbatim %q", err.Error(), wantMsg)
	}
	if (edErr.Cause != nil) != wantHasCause {
		t.Fatalf("edErr.Cause = %v, wantHasCause = %v", edErr.Cause, wantHasCause)
	}
	return edErr
}

func TestAllEditionVisibilityAndInheritanceErrorSites(t *testing.T) {
	t.Parallel()

	// edition.go sites (5)
	_, err := ParseSyntaxHeader("editions")
	assertStructuredEditionError(
		t, err, ErrUnrecognizedSyntax, 0, "", "",
		`Unrecognized syntax identifier "editions".  This parser only recognizes "proto2" and "proto3".`,
		false,
	)

	_, err = ParseEditionHeader("2025")
	assertStructuredEditionError(
		t, err, ErrUnknownEdition, 0, "", "",
		`Unknown edition "2025".`,
		false,
	)

	_, err = FromFileDescriptorProto(&descriptorpb.FileDescriptorProto{Syntax: proto.String("editions")})
	assertStructuredEditionError(
		t, err, ErrUnrecognizedSyntax, 0, "", "",
		"Unrecognized syntax: editions",
		false,
	)

	err = CheckSupported(Legacy, DefaultAdmissionOptions())
	assertStructuredEditionError(
		t, err, ErrUnsupportedEdition, Legacy.ToProto(), "", "",
		"Edition LEGACY is earlier than the minimum supported edition PROTO2",
		false,
	)

	err = CheckSupported(Unstable, DefaultAdmissionOptions())
	assertStructuredEditionError(
		t, err, ErrUnsupportedEdition, Unstable.ToProto(), "", "",
		"Edition UNSTABLE is later than the maximum supported edition 2026",
		false,
	)

	// visibility.go sites (3, covering both explicit-local and default-local + type vs extend usage)
	err = CheckStrictNestedMessageExport(
		"acme.Outer.Inner",
		true,
		descriptorpb.SymbolVisibility_VISIBILITY_EXPORT,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT,
	)
	assertStructuredEditionError(
		t, err, ErrStrictVisibility, 0, "acme.Outer.Inner", "",
		`"acme.Outer.Inner" is a nested message and cannot be `+"`export`"+` with STRICT default_symbol_visibility. It must be moved to top-level, ideally in its own file in order to be `+"`export`"+`.`,
		false,
	)

	err = CheckStrictNestedEnumExport(
		"acme.BadNs.Code",
		"BadNs",
		true,
		descriptorpb.SymbolVisibility_VISIBILITY_EXPORT,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT,
		false,
	)
	assertStructuredEditionError(
		t, err, ErrStrictVisibility, 0, "acme.BadNs.Code", "",
		`"acme.BadNs.Code" is a nested enum and cannot be marked `+"`export`"+` with STRICT default_symbol_visibility. It must be moved to top-level, ideally in its own file in order to be `+"`export`"+`. For C++ namespacing of enums in a messages use: `+"`local message BadNs { export enum acme.BadNs.Code {...} reserved 1 to max; }`",
		false,
	)

	err = CheckCrossFileVisibility(
		"acme.ExplicitLocal",
		"acme/a.proto",
		"acme/b.proto",
		descriptorpb.SymbolVisibility_VISIBILITY_LOCAL,
		descriptorpb.SymbolVisibility_VISIBILITY_LOCAL,
		descriptorpb.FeatureSet_VisibilityFeature_EXPORT_TOP_LEVEL,
		VisibilityUsageType,
	)
	assertStructuredEditionError(
		t, err, ErrCrossFileVisibility, 0, "acme.ExplicitLocal", "",
		`Symbol "acme.ExplicitLocal", defined in "acme/a.proto" is not visible from "acme/b.proto". It is explicitly marked 'local' and cannot be accessed outside its own file`,
		false,
	)

	err = CheckCrossFileVisibility(
		"acme.DefaultLocal",
		"acme/a.proto",
		"acme/b.proto",
		descriptorpb.SymbolVisibility_VISIBILITY_UNSET,
		descriptorpb.SymbolVisibility_VISIBILITY_LOCAL,
		descriptorpb.FeatureSet_VisibilityFeature_STRICT,
		VisibilityUsageExtendTarget,
	)
	assertStructuredEditionError(
		t, err, ErrCrossFileVisibility, 0, "acme.DefaultLocal", "",
		`Symbol "acme.DefaultLocal", defined in "acme/a.proto" target of extend is not visible from "acme/b.proto". It defaulted to local from file-level 'option features.default_symbol_visibility = 'STRICT'; and cannot be accessed outside its own file`,
		false,
	)

	// inheritance.go sites
	stdDefs := DefaultFeatureSetDefaults()
	_, err = NewResolver(Legacy, stdDefs)
	assertStructuredEditionError(
		t, err, ErrUnsupportedEdition, Legacy.ToProto(), "", "",
		"Edition LEGACY is earlier than the minimum supported edition PROTO2",
		false,
	)

	_, err = NewResolver(Edition(1003), stdDefs)
	assertStructuredEditionError(
		t, err, ErrUnsupportedEdition, descriptorpb.Edition(1003), "", "",
		"Edition 1003 is later than the maximum supported edition 2026",
		false,
	)

	_, err = NewResolver(Proto2, &descriptorpb.FeatureSetDefaults{
		MinimumEdition: Proto2.ToProto().Enum(),
		MaximumEdition: Edition2026.ToProto().Enum(),
	})
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureDefaults, 0, "", "",
		"No edition defaults specified.",
		false,
	)

	_, err = NewResolver(Proto2, &descriptorpb.FeatureSetDefaults{
		MinimumEdition: Proto2.ToProto().Enum(),
		MaximumEdition: Edition2026.ToProto().Enum(),
		Defaults: []*descriptorpb.FeatureSetDefaults_FeatureSetEditionDefault{
			{Edition: Unknown.ToProto().Enum()},
		},
	})
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureDefaults, Unknown.ToProto(), "", "",
		"Invalid edition UNKNOWN specified.",
		false,
	)

	res2026, err := NewDefaultResolver(Edition2026)
	if err != nil {
		t.Fatalf("NewDefaultResolver(2026): %v", err)
	}
	validBase := res2026.Baseline()

	_, err = NewResolver(Edition2024, &descriptorpb.FeatureSetDefaults{
		MinimumEdition: Proto2.ToProto().Enum(),
		MaximumEdition: Edition2026.ToProto().Enum(),
		Defaults: []*descriptorpb.FeatureSetDefaults_FeatureSetEditionDefault{
			{Edition: Edition2024.ToProto().Enum(), FixedFeatures: validBase},
			{Edition: Edition2023.ToProto().Enum(), FixedFeatures: validBase},
		},
	})
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureDefaults, Edition2023.ToProto(), "", "",
		"Feature set defaults are not strictly increasing.  Edition 2024 is greater than or equal to edition 2023.",
		false,
	)

	_, err = NewResolver(Proto2, &descriptorpb.FeatureSetDefaults{
		MinimumEdition: Proto2.ToProto().Enum(),
		MaximumEdition: Edition2026.ToProto().Enum(),
		Defaults: []*descriptorpb.FeatureSetDefaults_FeatureSetEditionDefault{
			{Edition: Edition2023.ToProto().Enum(), FixedFeatures: validBase},
		},
	})
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureDefaults, Proto2.ToProto(), "", "",
		"No valid default found for edition PROTO2.",
		false,
	)

	_, err = (*Resolver)(nil).Merge(nil, nil)
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureDefaults, 0, "", "",
		"edition: nil Resolver",
		false,
	)
	_, err = (&Resolver{}).Merge(nil, nil)
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureDefaults, 0, "", "",
		"edition: nil Resolver",
		false,
	)

	// ValidateMergedFeatures nil + all 9 core fields + out-of-range limits
	assertStructuredEditionError(
		t, ValidateMergedFeatures(nil), ErrUnknownFeatureValue, 0, "", "field_presence",
		"Feature field `field_presence` must resolve to a known value, found FIELD_PRESENCE_UNKNOWN",
		false,
	)
	unknownCases := []struct {
		field   string
		tok     string
		prepare func(*descriptorpb.FeatureSet)
	}{
		{"field_presence", "FIELD_PRESENCE_UNKNOWN", func(f *descriptorpb.FeatureSet) {
			f.FieldPresence = descriptorpb.FeatureSet_FIELD_PRESENCE_UNKNOWN.Enum()
		}},
		{"enum_type", "ENUM_TYPE_UNKNOWN", func(f *descriptorpb.FeatureSet) {
			f.EnumType = descriptorpb.FeatureSet_ENUM_TYPE_UNKNOWN.Enum()
		}},
		{"repeated_field_encoding", "REPEATED_FIELD_ENCODING_UNKNOWN", func(f *descriptorpb.FeatureSet) {
			f.RepeatedFieldEncoding = descriptorpb.FeatureSet_REPEATED_FIELD_ENCODING_UNKNOWN.Enum()
		}},
		{"utf8_validation", "UTF8_VALIDATION_UNKNOWN", func(f *descriptorpb.FeatureSet) {
			f.Utf8Validation = descriptorpb.FeatureSet_UTF8_VALIDATION_UNKNOWN.Enum()
		}},
		{"message_encoding", "MESSAGE_ENCODING_UNKNOWN", func(f *descriptorpb.FeatureSet) {
			f.MessageEncoding = descriptorpb.FeatureSet_MESSAGE_ENCODING_UNKNOWN.Enum()
		}},
		{"json_format", "JSON_FORMAT_UNKNOWN", func(f *descriptorpb.FeatureSet) {
			f.JsonFormat = descriptorpb.FeatureSet_JSON_FORMAT_UNKNOWN.Enum()
		}},
		{"enforce_naming_style", "ENFORCE_NAMING_STYLE_UNKNOWN", func(f *descriptorpb.FeatureSet) {
			f.EnforceNamingStyle = descriptorpb.FeatureSet_ENFORCE_NAMING_STYLE_UNKNOWN.Enum()
		}},
		{"default_symbol_visibility", "DEFAULT_SYMBOL_VISIBILITY_UNKNOWN", func(f *descriptorpb.FeatureSet) {
			f.DefaultSymbolVisibility = descriptorpb.FeatureSet_VisibilityFeature_DEFAULT_SYMBOL_VISIBILITY_UNKNOWN.Enum()
		}},
		{"enforce_proto_limits", "PROTO_LIMITS_UNKNOWN", func(f *descriptorpb.FeatureSet) {
			ClearEnforceProtoLimits(f)
		}},
		{"enforce_proto_limits", "PROTO_LIMITS_UNKNOWN", func(f *descriptorpb.FeatureSet) {
			SetEnforceProtoLimits(f, EnforceProtoLimits(99))
		}},
	}
	for _, tc := range unknownCases {
		fs := res2026.Baseline()
		tc.prepare(fs)
		assertStructuredEditionError(
			t, ValidateMergedFeatures(fs), ErrUnknownFeatureValue, 0, "", tc.field,
			"Feature field `"+tc.field+"` must resolve to a known value, found "+tc.tok,
			false,
		)
	}

	// Non-singular-message FeatureSet extension in Merge
	reg := new(protoregistry.Files)
	if err := reg.RegisterFile(descriptorpb.File_google_protobuf_descriptor_proto); err != nil {
		t.Fatal(err)
	}
	badFeatFD, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("bad_feat.proto"),
		Package:    proto.String("badfeat"),
		Syntax:     proto.String("proto2"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		Extension: []*descriptorpb.FieldDescriptorProto{{
			Name:     proto.String("cpp_scalar"),
			Number:   proto.Int32(int32(ExtNumberCpp)),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
			Extendee: proto.String(".google.protobuf.FeatureSet"),
		}},
	}, reg)
	if err != nil {
		t.Fatal(err)
	}
	scalarExt := dynamicpb.NewExtensionType(badFeatFD.Extensions().Get(0))
	badFS := &descriptorpb.FeatureSet{}
	badFS.ProtoReflect().Set(scalarExt.TypeDescriptor(), protoreflect.ValueOfInt32(1))
	_, err = res2026.Merge(badFS, nil)
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureSchema, 0, "badfeat.cpp_scalar", "",
		"edition: feature extension badfeat.cpp_scalar must be a singular message",
		false,
	)
}

func TestAllDefaultsSchemaSupportAndScalarErrorSites(t *testing.T) {
	t.Parallel()

	buildFile := func(fdp *descriptorpb.FileDescriptorProto) protoreflect.FileDescriptor {
		t.Helper()
		files := new(protoregistry.Files)
		if err := files.RegisterFile(descriptorpb.File_google_protobuf_descriptor_proto); err != nil {
			t.Fatal(err)
		}
		f, err := protodesc.FileOptions{}.New(fdp, files)
		if err != nil {
			t.Fatalf("protodesc.New(%s): %v", fdp.GetName(), err)
		}
		return f
	}

	// CompileDefaults range & minimum edition errors
	_, err := CompileDefaults(CompileOptions{
		MinimumEdition: Edition2026,
		MaximumEdition: Edition2023,
	})
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureDefaults, Edition2026.ToProto(), "", "",
		"Invalid edition range, edition 2026 is newer than edition 2023",
		false,
	)

	_, err = CompileDefaults(CompileOptions{
		MinimumEdition: TestOnly1,
		MaximumEdition: Edition2026,
	})
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureDefaults, TestOnly1.ToProto(), "", "",
		"Minimum edition 1_TEST_ONLY is earlier than the oldest valid edition LEGACY",
		false,
	)

	// ValidateFeatureSupport all 7 error branches
	supportCases := []struct {
		name    string
		support *descriptorpb.FieldOptions_FeatureSupport
		wantMsg string
	}{
		{
			name: "deprecated_before_introduced",
			support: &descriptorpb.FieldOptions_FeatureSupport{
				EditionIntroduced: Edition2024.ToProto().Enum(),
				EditionDeprecated: Edition2023.ToProto().Enum(),
			},
			wantMsg: "acme.feat was deprecated before it was introduced.",
		},
		{
			name: "deprecated_without_warning",
			support: &descriptorpb.FieldOptions_FeatureSupport{
				EditionIntroduced: Edition2023.ToProto().Enum(),
				EditionDeprecated: Edition2024.ToProto().Enum(),
			},
			wantMsg: "acme.feat is deprecated but does not specify a deprecation warning.",
		},
		{
			name: "warning_without_deprecated",
			support: &descriptorpb.FieldOptions_FeatureSupport{
				EditionIntroduced:  Edition2023.ToProto().Enum(),
				DeprecationWarning: proto.String("warn"),
			},
			wantMsg: "acme.feat specifies a deprecation warning but is not marked deprecated in any edition.",
		},
		{
			name: "deprecated_after_removed",
			support: &descriptorpb.FieldOptions_FeatureSupport{
				EditionIntroduced:  Edition2023.ToProto().Enum(),
				EditionDeprecated:  Edition2026.ToProto().Enum(),
				DeprecationWarning: proto.String("warn"),
				EditionRemoved:     Edition2026.ToProto().Enum(),
				RemovalError:       proto.String("gone"),
			},
			wantMsg: "acme.feat was deprecated after it was removed.",
		},
		{
			name: "removed_before_introduced",
			support: &descriptorpb.FieldOptions_FeatureSupport{
				EditionIntroduced: Edition2024.ToProto().Enum(),
				EditionRemoved:    Edition2023.ToProto().Enum(),
				RemovalError:      proto.String("gone"),
			},
			wantMsg: "acme.feat was removed before it was introduced.",
		},
		{
			name: "removed_without_error",
			support: &descriptorpb.FieldOptions_FeatureSupport{
				EditionIntroduced: Edition2023.ToProto().Enum(),
				EditionRemoved:    Edition2026.ToProto().Enum(),
			},
			wantMsg: "acme.feat has been removed but does not specify a removal error.",
		},
		{
			name: "removal_error_without_removed",
			support: &descriptorpb.FieldOptions_FeatureSupport{
				EditionIntroduced: Edition2023.ToProto().Enum(),
				RemovalError:      proto.String("gone"),
			},
			wantMsg: "acme.feat specifies a removal error but is not marked removed in any edition.",
		},
	}
	for _, tc := range supportCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertStructuredEditionError(
				t, ValidateFeatureSupport(tc.support, "acme.feat"),
				ErrInvalidFeatureSupport, 0, "acme.feat", "", tc.wantMsg, false,
			)
		})
	}

	// ValidateEnumValueFeatureSupport all 3 enum-vs-field bound errors
	enumFD := buildFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/ev_support.proto"),
		Package:    proto.String("acme"),
		Syntax:     proto.String("proto2"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		EnumType: []*descriptorpb.EnumDescriptorProto{{
			Name: proto.String("Mode"),
			Value: []*descriptorpb.EnumValueDescriptorProto{
				{
					Name:   proto.String("EARLY"),
					Number: proto.Int32(0),
					Options: &descriptorpb.EnumValueOptions{
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionIntroduced: Edition2023.ToProto().Enum(),
						},
					},
				},
				{
					Name:   proto.String("LATE_REMOVED"),
					Number: proto.Int32(1),
					Options: &descriptorpb.EnumValueOptions{
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionRemoved: Unstable.ToProto().Enum(),
							RemovalError:   proto.String("gone"),
						},
					},
				},
				{
					Name:   proto.String("LATE_DEPRECATED"),
					Number: proto.Int32(2),
					Options: &descriptorpb.EnumValueOptions{
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionDeprecated:  Edition2026.ToProto().Enum(),
							DeprecationWarning: proto.String("warn"),
						},
					},
				},
				{
					Name:   proto.String("SELF_INVALID"),
					Number: proto.Int32(3),
					Options: &descriptorpb.EnumValueOptions{
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionDeprecated: Edition2024.ToProto().Enum(),
						},
					},
				},
			},
		}},
	})
	vals := enumFD.Enums().Get(0).Values()

	err = ValidateEnumValueFeatureSupport(&descriptorpb.FieldOptions_FeatureSupport{
		EditionIntroduced: Edition2023.ToProto().Enum(),
	}, vals.ByName("SELF_INVALID"), "acme.Feat.mode")
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureSupport, 0, "acme.SELF_INVALID", "acme.Feat.mode",
		"acme.SELF_INVALID is deprecated but does not specify a deprecation warning.",
		false,
	)

	err = ValidateEnumValueFeatureSupport(&descriptorpb.FieldOptions_FeatureSupport{
		EditionIntroduced: Edition2024.ToProto().Enum(),
	}, vals.ByName("EARLY"), "acme.Feat.mode")
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureSupport, 0, "acme.EARLY", "acme.Feat.mode",
		"value acme.EARLY was introduced before acme.Feat.mode was.",
		false,
	)

	err = ValidateEnumValueFeatureSupport(&descriptorpb.FieldOptions_FeatureSupport{
		EditionIntroduced: Edition2023.ToProto().Enum(),
		EditionRemoved:    Edition2026.ToProto().Enum(),
		RemovalError:      proto.String("gone"),
	}, vals.ByName("LATE_REMOVED"), "acme.Feat.mode")
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureSupport, 0, "acme.LATE_REMOVED", "acme.Feat.mode",
		"value acme.LATE_REMOVED was removed after acme.Feat.mode was.",
		false,
	)

	err = ValidateEnumValueFeatureSupport(&descriptorpb.FieldOptions_FeatureSupport{
		EditionIntroduced:  Edition2023.ToProto().Enum(),
		EditionDeprecated:  Edition2024.ToProto().Enum(),
		DeprecationWarning: proto.String("warn"),
	}, vals.ByName("LATE_DEPRECATED"), "acme.Feat.mode")
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureSupport, 0, "acme.LATE_DEPRECATED", "acme.Feat.mode",
		"value acme.LATE_DEPRECATED was deprecated after acme.Feat.mode was.",
		false,
	)

	// validateFeatureExtension all 6 error branches
	_, err = CompileDefaults(DefaultCompileOptions(), nil)
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureSchema, 0, "", "",
		"Unknown extension of google.protobuf.FeatureSet.",
		false,
	)

	nonExtFile := buildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/non_ext.proto"),
		Package: proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("Carrier"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:   proto.String("regular"),
				Number: proto.Int32(1),
				Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
			}},
		}},
	})
	_, err = CompileDefaults(DefaultCompileOptions(), nonExtFile.Messages().Get(0).Fields().Get(0))
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureSchema, 0, "acme.Carrier.regular", "",
		"Unknown extension of google.protobuf.FeatureSet.",
		false,
	)

	widenDescFiles := new(protoregistry.Files)
	wideDescProto := protodesc.ToFileDescriptorProto(descriptorpb.File_google_protobuf_descriptor_proto)
	for _, m := range wideDescProto.MessageType {
		if m.GetName() == "FeatureSet" {
			m.ReservedRange = nil
			m.ExtensionRange = []*descriptorpb.DescriptorProto_ExtensionRange{
				{Start: proto.Int32(900), End: proto.Int32(20000)},
			}
		}
	}
	wideDescFD, err := protodesc.FileOptions{}.New(wideDescProto, widenDescFiles)
	if err != nil {
		t.Fatalf("protodesc.New(wide descriptor.proto): %v", err)
	}
	if err := widenDescFiles.RegisterFile(wideDescFD); err != nil {
		t.Fatalf("RegisterFile(wide descriptor.proto): %v", err)
	}

	extSchemaFD, err := protodesc.FileOptions{}.New(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/ext_schema.proto"),
		Package:    proto.String("acme"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("OtherTarget"), ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1000), End: proto.Int32(2000)}}},
			{Name: proto.String("EmptyFeat")},
			{Name: proto.String("NestedRangeFeat"), ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(1), End: proto.Int32(10)}}},
		},
		Extension: []*descriptorpb.FieldDescriptorProto{
			{
				Name:     proto.String("wrong_target"),
				Number:   proto.Int32(1000),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.EmptyFeat"),
				Extendee: proto.String(".acme.OtherTarget"),
			},
			{
				Name:     proto.String("below_min_range"),
				Number:   proto.Int32(999),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.EmptyFeat"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
			{
				Name:     proto.String("out_of_range"),
				Number:   proto.Int32(10001),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.EmptyFeat"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
			{
				Name:     proto.String("valid_min_1000"),
				Number:   proto.Int32(1000),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.EmptyFeat"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
			{
				Name:     proto.String("valid_max_10000"),
				Number:   proto.Int32(10000),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.EmptyFeat"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
			{
				Name:     proto.String("not_msg"),
				Number:   proto.Int32(9995),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
			{
				Name:     proto.String("rep_ext"),
				Number:   proto.Int32(9996),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.EmptyFeat"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
			{
				Name:     proto.String("nested_ext"),
				Number:   proto.Int32(9997),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
				TypeName: proto.String(".acme.NestedRangeFeat"),
				Extendee: proto.String(".google.protobuf.FeatureSet"),
			},
		},
	}, widenDescFiles)
	if err != nil {
		t.Fatalf("protodesc.New(ext_schema.proto): %v", err)
	}
	for _, validExtName := range []string{"valid_min_1000", "valid_max_10000"} {
		xd := extSchemaFD.Extensions().ByName(protoreflect.Name(validExtName))
		if !IsValidFeatureExtension(xd) {
			t.Fatalf("IsValidFeatureExtension(%s) = false, want true", validExtName)
		}
	}
	extCases := []struct {
		extName string
		wantSym string
		wantMsg string
	}{
		{"wrong_target", "acme.wrong_target", "Extension acme.wrong_target is not an extension of google.protobuf.FeatureSet."},
		{"below_min_range", "acme.below_min_range", `"google.protobuf.FeatureSet" does not declare 999 as an extension number.`},
		{"out_of_range", "acme.out_of_range", `"google.protobuf.FeatureSet" does not declare 10001 as an extension number.`},
		{"not_msg", "acme.not_msg", "FeatureSet extension acme.not_msg is not of message type.  Feature extensions should always use messages to allow for evolution."},
		{"rep_ext", "acme.rep_ext", "Only singular features extensions are supported.  Found repeated extension acme.rep_ext"},
		{"nested_ext", "acme.nested_ext", "Nested extensions in feature extension acme.nested_ext are not supported."},
	}
	for _, tc := range extCases {
		xd := extSchemaFD.Extensions().ByName(protoreflect.Name(tc.extName))
		if IsValidFeatureExtension(xd) {
			t.Fatalf("IsValidFeatureExtension(%s) = true, want false", tc.extName)
		}
		_, err := CompileDefaults(DefaultCompileOptions(), xd)
		assertStructuredEditionError(t, err, ErrInvalidFeatureSchema, 0, tc.wantSym, "", tc.wantMsg, false)
	}

	// validateFeatureMessage + fillMessageDefaults error branches
	msgCases := []struct {
		name         string
		msg          *descriptorpb.DescriptorProto
		wantSentinel error
		wantEd       descriptorpb.Edition
		wantField    string
		wantMsg      string
		wantHasCause bool
	}{
		{
			name: "oneof_field",
			msg: &descriptorpb.DescriptorProto{
				Name:      proto.String("Bad"),
				OneofDecl: []*descriptorpb.OneofDescriptorProto{{Name: proto.String("oo")}},
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:       proto.String("f"),
					Number:     proto.Int32(1),
					Label:      descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:       descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
					OneofIndex: proto.Int32(0),
				}},
			},
			wantSentinel: ErrInvalidFeatureSchema,
			wantMsg:      "Type acme.Bad contains unsupported oneof feature fields.",
		},
		{
			name: "required_field",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_REQUIRED.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
				}},
			},
			wantSentinel: ErrInvalidFeatureSchema,
			wantField:    "acme.Bad.f",
			wantMsg:      "Feature field acme.Bad.f is an unsupported required field.",
		},
		{
			name: "repeated_field",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
				}},
			},
			wantSentinel: ErrInvalidFeatureSchema,
			wantField:    "acme.Bad.f",
			wantMsg:      "Feature field acme.Bad.f is an unsupported repeated field.",
		},
		{
			name: "non_bool_or_enum_field",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				}},
			},
			wantSentinel: ErrInvalidFeatureSchema,
			wantField:    "acme.Bad.f",
			wantMsg:      "Feature field acme.Bad.f is not an enum or boolean.",
		},
		{
			name: "missing_targets",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:    proto.String("f"),
					Number:  proto.Int32(1),
					Label:   descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:    descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
					Options: &descriptorpb.FieldOptions{},
				}},
			},
			wantSentinel: ErrInvalidFeatureSchema,
			wantField:    "acme.Bad.f",
			wantMsg:      "Feature field acme.Bad.f has no target specified.",
		},
		{
			name: "missing_feature_support",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
					Options: &descriptorpb.FieldOptions{
						Targets: []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
					},
				}},
			},
			wantSentinel: ErrInvalidFeatureSupport,
			wantField:    "acme.Bad.f",
			wantMsg:      "Feature field acme.Bad.f has no feature support specified.",
		},
		{
			name: "missing_edition_introduced",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
					Options: &descriptorpb.FieldOptions{
						Targets:        []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{},
					},
				}},
			},
			wantSentinel: ErrInvalidFeatureSupport,
			wantField:    "acme.Bad.f",
			wantMsg:      "Feature field acme.Bad.f does not specify the edition it was introduced in.",
		},
		{
			name: "invalid_field_feature_support",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
					Options: &descriptorpb.FieldOptions{
						Targets: []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionIntroduced: Edition2023.ToProto().Enum(),
							EditionDeprecated: Edition2024.ToProto().Enum(),
						},
						EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
							{Edition: Legacy.ToProto().Enum(), Value: proto.String("false")},
						},
					},
				}},
			},
			wantSentinel: ErrInvalidFeatureSupport,
			wantField:    "acme.Bad.f",
			wantMsg:      "acme.Bad.f is deprecated but does not specify a deprecation warning.",
		},
		{
			name: "default_before_introduced",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
					Options: &descriptorpb.FieldOptions{
						Targets: []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionIntroduced: Edition2024.ToProto().Enum(),
						},
						EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
							{Edition: Legacy.ToProto().Enum(), Value: proto.String("false")},
							{Edition: Edition2023.ToProto().Enum(), Value: proto.String("true")},
						},
					},
				}},
			},
			wantSentinel: ErrInvalidFeatureDefaults,
			wantEd:       Edition2023.ToProto(),
			wantField:    "acme.Bad.f",
			wantMsg:      "Feature field acme.Bad.f has a default specified for edition 2023, before it was introduced.",
		},
		{
			name: "default_after_removed",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
					Options: &descriptorpb.FieldOptions{
						Targets: []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionIntroduced: Edition2023.ToProto().Enum(),
							EditionRemoved:    Edition2024.ToProto().Enum(),
							RemovalError:      proto.String("removed"),
						},
						EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
							{Edition: Legacy.ToProto().Enum(), Value: proto.String("false")},
							{Edition: Edition2026.ToProto().Enum(), Value: proto.String("true")},
						},
					},
				}},
			},
			wantSentinel: ErrInvalidFeatureDefaults,
			wantEd:       Edition2026.ToProto(),
			wantField:    "acme.Bad.f",
			wantMsg:      "Feature field acme.Bad.f has a default specified for edition 2026, after it was removed.",
		},
		{
			name: "missing_legacy_default",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
					Options: &descriptorpb.FieldOptions{
						Targets: []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionIntroduced: Edition2024.ToProto().Enum(),
						},
						EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
							{Edition: Edition2024.ToProto().Enum(), Value: proto.String("true")},
						},
					},
				}},
			},
			wantSentinel: ErrInvalidFeatureDefaults,
			wantEd:       Legacy.ToProto(),
			wantField:    "acme.Bad.f",
			wantMsg:      "Feature field acme.Bad.f has no default specified for EDITION_LEGACY, before it was introduced.",
		},
		{
			name: "unparseable_default_in_fill_message_defaults",
			msg: &descriptorpb.DescriptorProto{
				Name: proto.String("Bad"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:   proto.String("f"),
					Number: proto.Int32(1),
					Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:   descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
					Options: &descriptorpb.FieldOptions{
						Targets: []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionIntroduced: Edition2024.ToProto().Enum(),
						},
						EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
							{Edition: Legacy.ToProto().Enum(), Value: proto.String("not_bool")},
						},
					},
				}},
			},
			wantSentinel: ErrInvalidFeatureDefaults,
			wantEd:       Legacy.ToProto(),
			wantField:    "acme.Bad.f",
			wantMsg:      "Parsing error in edition_defaults for feature field acme.Bad.f. Could not parse: not_bool",
			wantHasCause: true,
		},
	}

	for _, tc := range msgCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fd := buildFile(&descriptorpb.FileDescriptorProto{
				Name:        proto.String("acme/" + tc.name + ".proto"),
				Package:     proto.String("acme"),
				Syntax:      proto.String("proto2"),
				Dependency:  []string{"google/protobuf/descriptor.proto"},
				MessageType: []*descriptorpb.DescriptorProto{tc.msg},
				Extension: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("feat"),
					Number:   proto.Int32(9995),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".acme.Bad"),
					Extendee: proto.String(".google.protobuf.FeatureSet"),
				}},
			})
			_, err := CompileDefaults(DefaultCompileOptions(), fd.Extensions().Get(0))
			assertStructuredEditionError(
				t, err, tc.wantSentinel, tc.wantEd, "acme.Bad", tc.wantField, tc.wantMsg, tc.wantHasCause,
			)
		})
	}

	// CompileDefaults delegating enum-value feature_support validation through validateFeatureMessage
	badEnumValSupportFD := buildFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/bad_ev_in_compile.proto"),
		Package:    proto.String("acme"),
		Syntax:     proto.String("proto2"),
		Dependency: []string{"google/protobuf/descriptor.proto"},
		EnumType: []*descriptorpb.EnumDescriptorProto{{
			Name: proto.String("BadMode"),
			Value: []*descriptorpb.EnumValueDescriptorProto{
				{Name: proto.String("BM_UNKNOWN"), Number: proto.Int32(0)},
				{
					Name:   proto.String("BM_DEPRECATED_NO_WARN"),
					Number: proto.Int32(1),
					Options: &descriptorpb.EnumValueOptions{
						FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
							EditionDeprecated: Edition2024.ToProto().Enum(),
						},
					},
				},
			},
		}},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("BadEnumFeat"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name:     proto.String("mode"),
				Number:   proto.Int32(1),
				Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
				TypeName: proto.String(".acme.BadMode"),
				Options: &descriptorpb.FieldOptions{
					Targets: []descriptorpb.FieldOptions_OptionTargetType{descriptorpb.FieldOptions_TARGET_TYPE_FILE},
					FeatureSupport: &descriptorpb.FieldOptions_FeatureSupport{
						EditionIntroduced: Edition2023.ToProto().Enum(),
					},
					EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{
						{Edition: Legacy.ToProto().Enum(), Value: proto.String("BM_UNKNOWN")},
					},
				},
			}},
		}},
		Extension: []*descriptorpb.FieldDescriptorProto{{
			Name:     proto.String("bad_enum_feat"),
			Number:   proto.Int32(9995),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
			TypeName: proto.String(".acme.BadEnumFeat"),
			Extendee: proto.String(".google.protobuf.FeatureSet"),
		}},
	})
	_, err = CompileDefaults(DefaultCompileOptions(), badEnumValSupportFD.Extensions().Get(0))
	assertStructuredEditionError(
		t, err, ErrInvalidFeatureSupport, 0, "acme.BM_DEPRECATED_NO_WARN", "acme.BadEnumFeat.mode",
		"acme.BM_DEPRECATED_NO_WARN is deprecated but does not specify a deprecation warning.",
		false,
	)

	// ResolveFieldEditionDefault scalar-parse error branches (including *strconv.NumError cause chain)
	scalarErrFD := buildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/scalar_errs.proto"),
		Package: proto.String("acme"),
		Syntax:  proto.String("proto2"),
		EnumType: []*descriptorpb.EnumDescriptorProto{{
			Name:  proto.String("Kind"),
			Value: []*descriptorpb.EnumValueDescriptorProto{{Name: proto.String("K0"), Number: proto.Int32(0)}},
		}},
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("Sub")},
			{
				Name: proto.String("BadScalars"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name: proto.String("empty_val"), Number: proto.Int32(1),
						Label:   descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:    descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{{Edition: Legacy.ToProto().Enum(), Value: proto.String("   ")}}},
					},
					{
						Name: proto.String("bad_bool"), Number: proto.Int32(2),
						Label:   descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:    descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						Options: &descriptorpb.FieldOptions{EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{{Edition: Legacy.ToProto().Enum(), Value: proto.String("maybe")}}},
					},
					{
						Name: proto.String("bad_enum"), Number: proto.Int32(3),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
						TypeName: proto.String(".acme.Kind"),
						Options:  &descriptorpb.FieldOptions{EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{{Edition: Legacy.ToProto().Enum(), Value: proto.String("UNKNOWN_KIND")}}},
					},
					{
						Name: proto.String("bad_int_hex"), Number: proto.Int32(4),
						Label:   descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:    descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
						Options: &descriptorpb.FieldOptions{EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{{Edition: Legacy.ToProto().Enum(), Value: proto.String("-0x")}}},
					},
					{
						Name: proto.String("bad_uint_hex"), Number: proto.Int32(5),
						Label:   descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:    descriptorpb.FieldDescriptorProto_TYPE_UINT32.Enum(),
						Options: &descriptorpb.FieldOptions{EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{{Edition: Legacy.ToProto().Enum(), Value: proto.String("0x")}}},
					},
					{
						Name: proto.String("bad_float_syntax"), Number: proto.Int32(6),
						Label:   descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:    descriptorpb.FieldDescriptorProto_TYPE_FLOAT.Enum(),
						Options: &descriptorpb.FieldOptions{EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{{Edition: Legacy.ToProto().Enum(), Value: proto.String("1.2.3")}}},
					},
					{
						Name: proto.String("bad_double_syntax"), Number: proto.Int32(7),
						Label:   descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:    descriptorpb.FieldDescriptorProto_TYPE_DOUBLE.Enum(),
						Options: &descriptorpb.FieldOptions{EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{{Edition: Legacy.ToProto().Enum(), Value: proto.String("4.5.6")}}},
					},
					{
						Name: proto.String("bad_msg_kind"), Number: proto.Int32(8),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".acme.Sub"),
						Options:  &descriptorpb.FieldOptions{EditionDefaults: []*descriptorpb.FieldOptions_EditionDefault{{Edition: Legacy.ToProto().Enum(), Value: proto.String("x")}}},
					},
				},
			},
		},
	})
	badScalars := scalarErrFD.Messages().ByName("BadScalars").Fields()
	for i := range badScalars.Len() {
		f := badScalars.Get(i)
		_, hasDef, err := ResolveFieldEditionDefault(f, Edition2024)
		if !hasDef {
			t.Fatalf("%s: hasDef = false, want true", f.FullName())
		}
		edErr := assertStructuredEditionError(
			t, err, ErrInvalidFeatureDefaults, Edition2024.ToProto(),
			"acme.BadScalars", string(f.FullName()), "", true,
		)
		if f.Name() == "bad_float_syntax" || f.Name() == "bad_double_syntax" {
			var numErr *strconv.NumError
			if !errors.As(edErr, &numErr) || !errors.Is(edErr, strconv.ErrSyntax) {
				t.Fatalf("%s: expected multi-unwrap to preserve *strconv.NumError / strconv.ErrSyntax: %v", f.Name(), err)
			}
		}
	}
}
