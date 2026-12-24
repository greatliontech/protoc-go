package descriptor

import (
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/runtime/protoiface"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

type testSentinelError string

func (e testSentinelError) Error() string { return string(e) }

const errCustomCause testSentinelError = "custom underlying cause"

type failingExtResolver struct {
	err error
}

func (r failingExtResolver) FindExtensionByName(protoreflect.FullName) (protoreflect.ExtensionType, error) {
	return nil, r.err
}

func (r failingExtResolver) FindExtensionByNumber(protoreflect.FullName, protoreflect.FieldNumber) (protoreflect.ExtensionType, error) {
	return nil, r.err
}

type customEditionFD struct {
	protoreflect.FileDescriptor
	ed int32
}

func (f customEditionFD) Syntax() protoreflect.Syntax             { return protoreflect.Editions }
func (f customEditionFD) Edition() int32                          { return f.ed }
func (f customEditionFD) ParentFile() protoreflect.FileDescriptor { return f }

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
		ErrInvalidDescriptor,
		ErrDuplicateFile,
		ErrUnresolvedImport,
		ErrImportCycle,
		ErrDescriptorConflict,
		ErrSymbolConflict,
		ErrUnresolvedSymbol,
		ErrInvalidDefault,
		ErrMessageSetWire,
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

	numCause := &strconv.NumError{Func: "ParseInt", Num: "bad", Err: strconv.ErrSyntax}
	nestedDescCause := &Error{
		File:   "acme/inner.proto",
		Reason: "inner failure",
		Err:    ErrInvalidDescriptor,
	}

	cases := []struct {
		name       string
		err        *Error
		wantString string
		wantUnwrap []error
	}{
		{
			name:       "zero_error",
			err:        &Error{},
			wantString: "descriptor",
			wantUnwrap: nil,
		},
		{
			name:       "file_only_no_detail",
			err:        &Error{File: "acme/a.proto"},
			wantString: "descriptor: acme/a.proto",
			wantUnwrap: nil,
		},
		{
			name:       "full_name_only_no_detail",
			err:        &Error{FullName: "acme.Msg"},
			wantString: "descriptor: acme.Msg",
			wantUnwrap: nil,
		},
		{
			name:       "file_and_full_name_no_detail",
			err:        &Error{File: "acme/a.proto", FullName: "acme.Msg"},
			wantString: "descriptor: acme/a.proto (acme.Msg)",
			wantUnwrap: nil,
		},
		{
			name:       "sentinel_only",
			err:        &Error{Err: ErrInvalidDescriptor},
			wantString: "descriptor: invalid descriptor",
			wantUnwrap: []error{ErrInvalidDescriptor},
		},
		{
			name:       "cause_only",
			err:        &Error{Cause: numCause},
			wantString: "descriptor: " + numCause.Error(),
			wantUnwrap: []error{numCause},
		},
		{
			name:       "nested_descriptor_error_at_root",
			err:        &Error{Cause: nestedDescCause},
			wantString: "descriptor: acme/inner.proto: inner failure",
			wantUnwrap: []error{nestedDescCause},
		},
		{
			name:       "sentinel_cause_at_root",
			err:        &Error{Cause: ErrInvalidDescriptor},
			wantString: "descriptor: invalid descriptor",
			wantUnwrap: []error{ErrInvalidDescriptor},
		},
		{
			name: "file_full_name_reason_err_and_cause",
			err: &Error{
				File:     "acme/a.proto",
				FullName: "acme.Msg.field",
				Reason:   "invalid default",
				Err:      ErrInvalidDefault,
				Cause:    numCause,
			},
			wantString: "descriptor: acme/a.proto (acme.Msg.field): invalid default: " + numCause.Error(),
			wantUnwrap: []error{ErrInvalidDefault, numCause},
		},
		{
			name: "file_and_cause_with_sentinel",
			err: &Error{
				File:  "acme/a.proto",
				Err:   ErrInvalidDescriptor,
				Cause: errCustomCause,
			},
			wantString: "descriptor: acme/a.proto: custom underlying cause",
			wantUnwrap: []error{ErrInvalidDescriptor, errCustomCause},
		},
		{
			name: "import_path_with_sentinel_and_cause",
			err: &Error{
				File:       "acme/a.proto",
				ImportPath: "acme/missing.proto",
				Err:        ErrUnresolvedImport,
				Cause:      errCustomCause,
			},
			wantString: `descriptor: acme/a.proto: unresolved import "acme/missing.proto": custom underlying cause`,
			wantUnwrap: []error{ErrUnresolvedImport, errCustomCause},
		},
		{
			name: "import_path_without_sentinel_or_reason",
			err: &Error{
				File:       "acme/a.proto",
				ImportPath: "acme/b.proto",
			},
			wantString: `descriptor: acme/a.proto: import "acme/b.proto"`,
			wantUnwrap: nil,
		},
		{
			name: "full_name_and_reason_only",
			err: &Error{
				FullName: "acme.Bus.ext",
				Reason:   "MessageSet extension must be a singular message",
				Err:      ErrMessageSetWire,
			},
			wantString: "descriptor: acme.Bus.ext: MessageSet extension must be a singular message",
			wantUnwrap: []error{ErrMessageSetWire},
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
			var wrapped error = tc.err
			var asErr *Error
			if !errors.As(wrapped, &asErr) || asErr != tc.err {
				t.Fatalf("errors.As(*Error) = %v, want %v", asErr, tc.err)
			}
			for _, s := range sentinels {
				wantMatch := slices.Contains(tc.wantUnwrap, s) || (slices.Contains(tc.wantUnwrap, error(nestedDescCause)) && s == ErrInvalidDescriptor)
				if got := errors.Is(wrapped, s); got != wantMatch {
					t.Fatalf("errors.Is(err, %v) = %v, want %v", s, got, wantMatch)
				}
			}
			wantNum := slices.Contains(tc.wantUnwrap, error(numCause))
			if got := errors.Is(wrapped, strconv.ErrSyntax); got != wantNum {
				t.Fatalf("errors.Is(err, strconv.ErrSyntax) = %v, want %v", got, wantNum)
			}
			var gotNumErr *strconv.NumError
			if got := errors.As(wrapped, &gotNumErr); got != wantNum {
				t.Fatalf("errors.As(err, *strconv.NumError) = %v, want %v", got, wantNum)
			}
		})
	}
}

func TestErrorRapidProperties(t *testing.T) {
	t.Parallel()

	sentinels := []error{
		nil,
		ErrInvalidDescriptor,
		ErrDuplicateFile,
		ErrUnresolvedImport,
		ErrImportCycle,
		ErrDescriptorConflict,
		ErrSymbolConflict,
		ErrUnresolvedSymbol,
		ErrInvalidDefault,
		ErrMessageSetWire,
	}
	causes := []error{
		nil,
		errCustomCause,
		protoregistry.NotFound,
		ErrInvalidDescriptor,
		&Error{File: "inner.proto", Reason: "inner failure", Err: ErrInvalidDescriptor},
	}

	errGen := rapid.Custom(func(rt *rapid.T) *Error {
		return &Error{
			File:       rapid.SampledFrom([]string{"", "a.proto", "dir/sub.proto"}).Draw(rt, "file"),
			FullName:   rapid.SampledFrom([]string{"", "acme.Msg", "acme.Msg.field"}).Draw(rt, "full_name"),
			ImportPath: rapid.SampledFrom([]string{"", "dep.proto"}).Draw(rt, "import_path"),
			Reason:     rapid.SampledFrom([]string{"", "specific failure", "unprefixed detail"}).Draw(rt, "reason"),
			Err:        rapid.SampledFrom(sentinels).Draw(rt, "sentinel"),
			Cause:      rapid.SampledFrom(causes).Draw(rt, "cause"),
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		e := errGen.Draw(rt, "err")
		text := e.Error()
		if !strings.HasPrefix(text, "descriptor") {
			rt.Fatalf("Error() = %q missing descriptor prefix", text)
		}
		if strings.HasPrefix(text, "descriptor: descriptor:") {
			rt.Fatalf("Error() = %q emitted duplicate descriptor prefix", text)
		}
		if e.File != "" && !strings.Contains(text, e.File) {
			rt.Fatalf("Error() = %q missing File %q", text, e.File)
		}
		if e.FullName != "" && !strings.Contains(text, e.FullName) {
			rt.Fatalf("Error() = %q missing FullName %q", text, e.FullName)
		}
		if e.Reason == "" && e.ImportPath != "" && !strings.Contains(text, e.ImportPath) {
			rt.Fatalf("Error() = %q missing ImportPath %q", text, e.ImportPath)
		}
		if e.Cause != nil && !strings.Contains(text, e.Cause.Error()) {
			rt.Fatalf("Error() = %q missing Cause %q", text, e.Cause.Error())
		}

		unwrapped := e.Unwrap()
		wantLen := 0
		if e.Err != nil {
			wantLen++
			if !errors.Is(e, e.Err) {
				rt.Fatalf("errors.Is(e, %v) = false", e.Err)
			}
		}
		if e.Cause != nil {
			wantLen++
			if !errors.Is(e, e.Cause) {
				rt.Fatalf("errors.Is(e, %v) = false", e.Cause)
			}
		}
		if len(unwrapped) != wantLen {
			rt.Fatalf("len(Unwrap()) = %d, want %d", len(unwrapped), wantLen)
		}
		var asErr *Error
		var errIface error = e
		if !errors.As(errIface, &asErr) || asErr != e {
			rt.Fatalf("errors.As failed for %+v", e)
		}
	})
}

func assertDescErr(
	t *testing.T,
	err error,
	wantSentinel error,
	wantFile string,
	wantFullName string,
	wantImport string,
) *Error {
	t.Helper()
	if wantSentinel == nil || !errors.Is(err, wantSentinel) {
		t.Fatalf("errors.Is(%v, %v) = false (file=%q fullName=%q import=%q)", err, wantSentinel, wantFile, wantFullName, wantImport)
	}
	var de *Error
	if !errors.As(err, &de) {
		t.Fatalf("errors.As(%T, *Error) = false (%v)", err, err)
	}
	if de.File != wantFile {
		t.Fatalf("File = %q, want %q (err=%v)", de.File, wantFile, err)
	}
	if de.FullName != wantFullName {
		t.Fatalf("FullName = %q, want %q (err=%v)", de.FullName, wantFullName, err)
	}
	if de.ImportPath != wantImport {
		t.Fatalf("ImportPath = %q, want %q (err=%v)", de.ImportPath, wantImport, err)
	}
	return de
}

func TestAllStructuredDescriptorErrorSentinelsAndCauseChains(t *testing.T) {
	t.Parallel()

	// 1. ErrInvalidDescriptor: nameless FileDescriptorProto, edition/feature Cause chains,
	// dependency index bounds, nil elements, structural/type-kind mismatches, and ResolveStandardFeatureSet.
	assertDescErr(t, func() error {
		_, err := BuildFile(nil, nil, DefaultBuildOptions(), nil)
		return err
	}(), ErrInvalidDescriptor, "", "", "")

	assertDescErr(t, func() error {
		_, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
			File: []*descriptorpb.FileDescriptorProto{{}},
		}, DefaultBuildOptions())
		return err
	}(), ErrInvalidDescriptor, "", "", "")

	// Inner edition.Err* chains preserved via Cause.
	_, badSynErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:   proto.String("bad_syn.proto"),
		Syntax: proto.String("proto99"),
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, badSynErr, ErrInvalidDescriptor, "bad_syn.proto", "", "")
	if !errors.Is(badSynErr, edition.ErrUnrecognizedSyntax) {
		t.Fatalf("expected edition.ErrUnrecognizedSyntax in Cause chain, got %v", badSynErr)
	}
	var edErr *edition.Error
	if !errors.As(badSynErr, &edErr) {
		t.Fatalf("expected errors.As(*edition.Error) to succeed on %v", badSynErr)
	}

	_, unstabErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("unstable.proto"),
		Syntax:  proto.String("editions"),
		Edition: descriptorpb.Edition_EDITION_UNSTABLE.Enum(),
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, unstabErr, ErrInvalidDescriptor, "unstable.proto", "", "")
	if !errors.Is(unstabErr, edition.ErrUnsupportedEdition) {
		t.Fatalf("expected edition.ErrUnsupportedEdition in Cause chain, got %v", unstabErr)
	}

	_, badDefsErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:    proto.String("bad_defs.proto"),
		Syntax:  proto.String("editions"),
		Edition: descriptorpb.Edition_EDITION_2023.Enum(),
	}, nil, BuildOptions{FeatureDefaults: &descriptorpb.FeatureSetDefaults{
		MinimumEdition: descriptorpb.Edition_EDITION_2023.Enum(),
		MaximumEdition: descriptorpb.Edition_EDITION_2026.Enum(),
	}}, nil)
	assertDescErr(t, badDefsErr, ErrInvalidDescriptor, "bad_defs.proto", "", "")
	if !errors.Is(badDefsErr, edition.ErrInvalidFeatureDefaults) {
		t.Fatalf("expected edition.ErrInvalidFeatureDefaults in Cause chain, got %v", badDefsErr)
	}

	// Feature merge validation errors across File, Enum, EnumValue, Message, ExtensionRange, Oneof, Field, Service, and Method.
	badFeat := &descriptorpb.FeatureSet{FieldPresence: descriptorpb.FeatureSet_FIELD_PRESENCE_UNKNOWN.Enum()}
	featureFailCases := []struct {
		name     string
		fdp      *descriptorpb.FileDescriptorProto
		wantFull string
	}{
		{
			name: "file_features",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("f.proto"), Package: proto.String("pkg"),
				Syntax: proto.String("editions"), Edition: descriptorpb.Edition_EDITION_2024.Enum(),
				Options: &descriptorpb.FileOptions{Features: badFeat},
			},
			wantFull: "pkg",
		},
		{
			name: "enum_features",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("f.proto"), Package: proto.String("pkg"),
				Syntax: proto.String("editions"), Edition: descriptorpb.Edition_EDITION_2024.Enum(),
				EnumType: []*descriptorpb.EnumDescriptorProto{{
					Name:    proto.String("E"),
					Options: &descriptorpb.EnumOptions{Features: badFeat},
					Value:   []*descriptorpb.EnumValueDescriptorProto{{Name: proto.String("Z"), Number: proto.Int32(0)}},
				}},
			},
			wantFull: "pkg.E",
		},
		{
			name: "enum_value_features",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("f.proto"), Package: proto.String("pkg"),
				Syntax: proto.String("editions"), Edition: descriptorpb.Edition_EDITION_2024.Enum(),
				EnumType: []*descriptorpb.EnumDescriptorProto{{
					Name: proto.String("E"),
					Value: []*descriptorpb.EnumValueDescriptorProto{{
						Name: proto.String("Z"), Number: proto.Int32(0),
						Options: &descriptorpb.EnumValueOptions{Features: badFeat},
					}},
				}},
			},
			wantFull: "pkg.Z",
		},
		{
			name: "message_features",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("f.proto"), Package: proto.String("pkg"),
				Syntax: proto.String("editions"), Edition: descriptorpb.Edition_EDITION_2024.Enum(),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"), Options: &descriptorpb.MessageOptions{Features: badFeat},
				}},
			},
			wantFull: "pkg.M",
		},
		{
			name: "ext_range_features",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("f.proto"), Package: proto.String("pkg"),
				Syntax: proto.String("editions"), Edition: descriptorpb.Edition_EDITION_2024.Enum(),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{
						Start: proto.Int32(1), End: proto.Int32(10),
						Options: &descriptorpb.ExtensionRangeOptions{Features: badFeat},
					}},
				}},
			},
			wantFull: "pkg.M",
		},
		{
			name: "oneof_features",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("f.proto"), Package: proto.String("pkg"),
				Syntax: proto.String("editions"), Edition: descriptorpb.Edition_EDITION_2024.Enum(),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					OneofDecl: []*descriptorpb.OneofDescriptorProto{{
						Name: proto.String("oo"), Options: &descriptorpb.OneofOptions{Features: badFeat},
					}},
				}},
			},
			wantFull: "pkg.M.oo",
		},
		{
			name: "field_features",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("f.proto"), Package: proto.String("pkg"),
				Syntax: proto.String("editions"), Edition: descriptorpb.Edition_EDITION_2024.Enum(),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					Field: []*descriptorpb.FieldDescriptorProto{{
						Name: proto.String("x"), Number: proto.Int32(1),
						Type:    descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
						Options: &descriptorpb.FieldOptions{Features: badFeat},
					}},
				}},
			},
			wantFull: "pkg.M.x",
		},
		{
			name: "service_features",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("f.proto"), Package: proto.String("pkg"),
				Syntax: proto.String("editions"), Edition: descriptorpb.Edition_EDITION_2024.Enum(),
				Service: []*descriptorpb.ServiceDescriptorProto{{
					Name: proto.String("Svc"), Options: &descriptorpb.ServiceOptions{Features: badFeat},
				}},
			},
			wantFull: "pkg.Svc",
		},
		{
			name: "method_features",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("f.proto"), Package: proto.String("pkg"),
				Syntax: proto.String("editions"), Edition: descriptorpb.Edition_EDITION_2024.Enum(),
				MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Req")}},
				Service: []*descriptorpb.ServiceDescriptorProto{{
					Name: proto.String("Svc"),
					Method: []*descriptorpb.MethodDescriptorProto{{
						Name: proto.String("Do"), InputType: proto.String(".pkg.Req"), OutputType: proto.String(".pkg.Req"),
						Options: &descriptorpb.MethodOptions{Features: badFeat},
					}},
				}},
			},
			wantFull: "pkg.Svc.Do",
		},
	}
	for _, tc := range featureFailCases {
		_, err := BuildFile(tc.fdp, nil, DefaultBuildOptions(), nil)
		assertDescErr(t, err, ErrInvalidDescriptor, "f.proto", tc.wantFull, "")
		if !errors.Is(err, edition.ErrUnknownFeatureValue) {
			t.Fatalf("%s: expected edition.ErrUnknownFeatureValue in Cause chain, got %v", tc.name, err)
		}
	}

	// ResolveStandardFeatureSet Cause chain on unsupported edition and unknown feature value.
	baseFile, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:        proto.String("std_rf.proto"),
		Package:     proto.String("pkg"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("M")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	futureFile := customEditionFD{
		FileDescriptor: &File{path: "future.proto", pkg: "pkg", opts: &descriptorpb.FileOptions{Features: badFeat}},
		ed:             int32(descriptorpb.Edition_EDITION_MAX),
	}
	_, _, rfUnsupportedErr := ResolveStandardFeatureSet(futureFile)
	assertDescErr(t, rfUnsupportedErr, ErrInvalidDescriptor, "future.proto", "pkg", "")
	if !errors.Is(rfUnsupportedErr, edition.ErrUnsupportedEdition) {
		t.Fatalf("expected edition.ErrUnsupportedEdition from ResolveStandardFeatureSet, got %v", rfUnsupportedErr)
	}
	badEdFile := customEditionFD{
		FileDescriptor: &File{path: "bad_ed_feat.proto", pkg: "pkg", syntax: protoreflect.Editions, opts: &descriptorpb.FileOptions{Features: badFeat}},
		ed:             int32(descriptorpb.Edition_EDITION_2024),
	}
	_, _, rfUnknownValErr := ResolveStandardFeatureSet(badEdFile)
	assertDescErr(t, rfUnknownValErr, ErrInvalidDescriptor, "bad_ed_feat.proto", "pkg", "")
	if !errors.Is(rfUnknownValErr, edition.ErrUnknownFeatureValue) {
		t.Fatalf("expected edition.ErrUnknownFeatureValue from ResolveStandardFeatureSet, got %v", rfUnknownValErr)
	}
	_ = baseFile

	// Out-of-bounds public_dependency and weak_dependency, invalid oneof_index, missing type, and kind mismatches.
	_, pubIdxErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("idx.proto"), PublicDependency: []int32{-1},
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, pubIdxErr, ErrInvalidDescriptor, "idx.proto", "", "")

	_, weakIdxErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("idx.proto"), WeakDependency: []int32{0},
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, weakIdxErr, ErrInvalidDescriptor, "idx.proto", "", "")

	_, oneofIdxErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("oo.proto"), Package: proto.String("pkg"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("M"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name: proto.String("f"), Number: proto.Int32(1),
				Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), OneofIndex: proto.Int32(0),
			}},
		}},
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, oneofIdxErr, ErrInvalidDescriptor, "oo.proto", "pkg.M.f", "")

	_, missingTypeErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("mt.proto"), Package: proto.String("pkg"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name:  proto.String("M"),
			Field: []*descriptorpb.FieldDescriptorProto{{Name: proto.String("f"), Number: proto.Int32(1)}},
		}},
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, missingTypeErr, ErrInvalidDescriptor, "mt.proto", "pkg.M.f", "")

	// Kind mismatches: enum where message expected, message where enum expected, service where omitted-type field expected.
	_, notMsgErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("km1.proto"), Package: proto.String("pkg"),
		EnumType: []*descriptorpb.EnumDescriptorProto{{
			Name:  proto.String("E"),
			Value: []*descriptorpb.EnumValueDescriptorProto{{Name: proto.String("Z"), Number: proto.Int32(0)}},
		}},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("M"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name: proto.String("f"), Number: proto.Int32(1),
				Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".pkg.E"),
			}},
		}},
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, notMsgErr, ErrInvalidDescriptor, "km1.proto", "pkg.M.f", "")

	_, notEnumErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("km2.proto"), Package: proto.String("pkg"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("Other")},
			{
				Name: proto.String("M"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name: proto.String("f"), Number: proto.Int32(1),
					Type: descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(), TypeName: proto.String(".pkg.Other"),
				}},
			},
		},
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, notEnumErr, ErrInvalidDescriptor, "km2.proto", "pkg.M.f", "")

	_, notTypeErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("km3.proto"), Package: proto.String("pkg"),
		Service: []*descriptorpb.ServiceDescriptorProto{{Name: proto.String("Svc")}},
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("M"),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name: proto.String("f"), Number: proto.Int32(1), TypeName: proto.String(".pkg.Svc"),
			}},
		}},
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, notTypeErr, ErrInvalidDescriptor, "km3.proto", "pkg.M.f", "")

	// 2. ErrDuplicateFile in BuildFileDescriptorSet.
	_, dupErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{Name: proto.String("dup.proto")},
			{Name: proto.String("dup.proto")},
		},
	}, DefaultBuildOptions())
	assertDescErr(t, dupErr, ErrDuplicateFile, "dup.proto", "", "")

	// 3. ErrUnresolvedImport in BuildFile and BuildFileDescriptorSet (preserving protoregistry.NotFound and custom Cause).
	_, unresBuildErr := BuildFile(&descriptorpb.FileDescriptorProto{
		Name:       proto.String("imp.proto"),
		Dependency: []string{"missing/dep.proto"},
	}, nil, DefaultBuildOptions(), nil)
	assertDescErr(t, unresBuildErr, ErrUnresolvedImport, "imp.proto", "", "missing/dep.proto")
	if !errors.Is(unresBuildErr, protoregistry.NotFound) {
		t.Fatalf("expected protoregistry.NotFound in ErrUnresolvedImport chain, got %v", unresBuildErr)
	}

	_, unresSetErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:       proto.String("imp_set.proto"),
			Dependency: []string{"missing/from_set.proto"},
		}},
	}, BuildOptions{
		Fallback: FallbackFunc(func(string) (protoreflect.FileDescriptor, error) {
			return nil, errCustomCause
		}),
	})
	assertDescErr(t, unresSetErr, ErrUnresolvedImport, "imp_set.proto", "", "missing/from_set.proto")
	if !errors.Is(unresSetErr, errCustomCause) {
		t.Fatalf("expected custom Fallback error in ErrUnresolvedImport Cause chain, got %v", unresSetErr)
	}

	// 4. ErrImportCycle across BuildFileDescriptorSet, NewSet, and NewPartialSet.
	_, cycSetErr := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{Name: proto.String("ca.proto"), Dependency: []string{"cb.proto"}},
			{Name: proto.String("cb.proto"), Dependency: []string{"ca.proto"}},
		},
	}, DefaultBuildOptions())
	assertDescErr(t, cycSetErr, ErrImportCycle, "cb.proto", "", "ca.proto")

	selfFile := &File{path: "self.proto"}
	selfFile.imports = fileImports{items: []protoreflect.FileImport{{FileDescriptor: selfFile}}}
	_, selfNewSetErr := NewSet(selfFile)
	assertDescErr(t, selfNewSetErr, ErrImportCycle, "self.proto", "", "self.proto")
	_, selfPartialErr := NewPartialSet(selfFile)
	assertDescErr(t, selfPartialErr, ErrImportCycle, "self.proto", "", "self.proto")

	// 5. ErrDescriptorConflict in NewSet and BuildFileDescriptorSet Fallback.
	v1File, err := BuildFile(&descriptorpb.FileDescriptorProto{Name: proto.String("shared.proto"), Package: proto.String("p1")}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	v2File, err := BuildFile(&descriptorpb.FileDescriptorProto{Name: proto.String("shared.proto"), Package: proto.String("p2")}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, confNewSetErr := NewSet(v1File, v2File)
	assertDescErr(t, confNewSetErr, ErrDescriptorConflict, "shared.proto", "", "")

	// 6. ErrSymbolConflict across declaration collisions and package-vs-declaration collisions.
	symA, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("sym_a.proto"), Package: proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Clash")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	symB, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("sym_b.proto"), Package: proto.String("acme"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Clash")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, symConfErr := NewSet(symA, symB)
	symDE := assertDescErr(t, symConfErr, ErrSymbolConflict, "sym_b.proto", "acme.Clash", "")
	if symDE.Cause == nil {
		t.Fatal("expected non-nil protoregistry Cause on ErrSymbolConflict")
	}

	pkgAsSub, err := BuildFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("pkg_sub.proto"), Package: proto.String("acme.Clash"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Leaf")}},
	}, nil, DefaultBuildOptions(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, pkgVsDeclErr := NewSet(symA, pkgAsSub)
	assertDescErr(t, pkgVsDeclErr, ErrSymbolConflict, "pkg_sub.proto", "acme.Clash", "")
	_, declVsPkgErr := NewSet(pkgAsSub, symA)
	assertDescErr(t, declVsPkgErr, ErrSymbolConflict, "sym_a.proto", "acme.Clash", "")

	// 7. ErrUnresolvedSymbol across message field, enum field, omitted-type field, extendee, and RPC input/output.
	unresSymCases := []struct {
		name     string
		fdp      *descriptorpb.FileDescriptorProto
		wantFull string
	}{
		{
			name: "field_message",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("u.proto"), Package: proto.String("pkg"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					Field: []*descriptorpb.FieldDescriptorProto{{
						Name: proto.String("f"), Number: proto.Int32(1),
						Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".pkg.Missing"),
					}},
				}},
			},
			wantFull: "pkg.M.f",
		},
		{
			name: "field_enum",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("u.proto"), Package: proto.String("pkg"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					Field: []*descriptorpb.FieldDescriptorProto{{
						Name: proto.String("e"), Number: proto.Int32(1),
						Type: descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(), TypeName: proto.String(".pkg.MissingEnum"),
					}},
				}},
			},
			wantFull: "pkg.M.e",
		},
		{
			name: "field_omitted_type",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("u.proto"), Package: proto.String("pkg"),
				MessageType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("M"),
					Field: []*descriptorpb.FieldDescriptorProto{{
						Name: proto.String("u"), Number: proto.Int32(1), TypeName: proto.String(".pkg.Unknown"),
					}},
				}},
			},
			wantFull: "pkg.M.u",
		},
		{
			name: "extension_extendee",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("u.proto"), Package: proto.String("pkg"),
				Extension: []*descriptorpb.FieldDescriptorProto{{
					Name: proto.String("ext"), Number: proto.Int32(100),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
					Extendee: proto.String(".pkg.MissingExtendee"),
				}},
			},
			wantFull: "pkg.ext",
		},
		{
			name: "rpc_input",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("u.proto"), Package: proto.String("pkg"),
				MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Resp")}},
				Service: []*descriptorpb.ServiceDescriptorProto{{
					Name: proto.String("Svc"),
					Method: []*descriptorpb.MethodDescriptorProto{{
						Name: proto.String("Call"), InputType: proto.String(".pkg.MissingReq"), OutputType: proto.String(".pkg.Resp"),
					}},
				}},
			},
			wantFull: "pkg.Svc.Call",
		},
		{
			name: "rpc_output",
			fdp: &descriptorpb.FileDescriptorProto{
				Name: proto.String("u.proto"), Package: proto.String("pkg"),
				MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Req")}},
				Service: []*descriptorpb.ServiceDescriptorProto{{
					Name: proto.String("Svc"),
					Method: []*descriptorpb.MethodDescriptorProto{{
						Name: proto.String("Call"), InputType: proto.String(".pkg.Req"), OutputType: proto.String(".pkg.MissingResp"),
					}},
				}},
			},
			wantFull: "pkg.Svc.Call",
		},
	}
	for _, tc := range unresSymCases {
		_, err := BuildFile(tc.fdp, nil, DefaultBuildOptions(), nil)
		assertDescErr(t, err, ErrUnresolvedSymbol, "u.proto", tc.wantFull, "")
	}

	// 8. ErrInvalidDefault across all scalar/enum default failures and token.ErrInvalidEscape Cause chain.
	defaultFailCases := []struct {
		name      string
		typ       descriptorpb.FieldDescriptorProto_Type
		typeName  *string
		defVal    string
		wantEscap bool
	}{
		{name: "bool", typ: descriptorpb.FieldDescriptorProto_TYPE_BOOL, defVal: "yes"},
		{name: "int32_empty", typ: descriptorpb.FieldDescriptorProto_TYPE_INT32, defVal: ""},
		{name: "int32_overflow", typ: descriptorpb.FieldDescriptorProto_TYPE_INT32, defVal: "2147483648"},
		{name: "int64_overflow", typ: descriptorpb.FieldDescriptorProto_TYPE_INT64, defVal: "9223372036854775808"},
		{name: "uint32_hex_empty", typ: descriptorpb.FieldDescriptorProto_TYPE_UINT32, defVal: "0x"},
		{name: "uint64_neg", typ: descriptorpb.FieldDescriptorProto_TYPE_UINT64, defVal: "-1"},
		{name: "float_empty", typ: descriptorpb.FieldDescriptorProto_TYPE_FLOAT, defVal: ""},
		{name: "float_minus_only", typ: descriptorpb.FieldDescriptorProto_TYPE_FLOAT, defVal: "-"},
		{name: "float_suffix", typ: descriptorpb.FieldDescriptorProto_TYPE_FLOAT, defVal: "1.0f"},
		{name: "double_bad", typ: descriptorpb.FieldDescriptorProto_TYPE_DOUBLE, defVal: "1.2.3"},
		{name: "bytes_escape", typ: descriptorpb.FieldDescriptorProto_TYPE_BYTES, defVal: `\xZZ`, wantEscap: true},
		{name: "enum_non_ident", typ: descriptorpb.FieldDescriptorProto_TYPE_ENUM, typeName: proto.String(".pkg.E"), defVal: "123"},
		{name: "enum_unknown_val", typ: descriptorpb.FieldDescriptorProto_TYPE_ENUM, typeName: proto.String(".pkg.E"), defVal: "MISSING"},
	}
	for _, tc := range defaultFailCases {
		_, err := BuildFile(&descriptorpb.FileDescriptorProto{
			Name:    proto.String("def.proto"),
			Package: proto.String("pkg"),
			EnumType: []*descriptorpb.EnumDescriptorProto{{
				Name:  proto.String("E"),
				Value: []*descriptorpb.EnumValueDescriptorProto{{Name: proto.String("ZERO"), Number: proto.Int32(0)}},
			}},
			MessageType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("M"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:         proto.String("f"),
					Number:       proto.Int32(1),
					Label:        descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:         tc.typ.Enum(),
					TypeName:     tc.typeName,
					DefaultValue: proto.String(tc.defVal),
				}},
			}},
		}, nil, DefaultBuildOptions(), nil)
		assertDescErr(t, err, ErrInvalidDefault, "def.proto", "pkg.M.f", "")
		if tc.wantEscap {
			if !errors.Is(err, token.ErrInvalidEscape) {
				t.Fatalf("%s: expected token.ErrInvalidEscape in Cause chain, got %v", tc.name, err)
			}
			var unescErr *token.UnescapeError
			if !errors.As(err, &unescErr) {
				t.Fatalf("%s: expected errors.As(*token.UnescapeError) to succeed", tc.name)
			}
		}
	}

	// 9. ErrMessageSetWire across all 8 error sites in descriptor/registry.go.
	msSet, err := BuildFileDescriptorSet(&descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:    proto.String("ms_err.proto"),
			Package: proto.String("ms"),
			Syntax:  proto.String("proto2"),
			MessageType: []*descriptorpb.DescriptorProto{
				{
					Name:           proto.String("Bus"),
					Options:        &descriptorpb.MessageOptions{MessageSetWireFormat: proto.Bool(true)},
					ExtensionRange: []*descriptorpb.DescriptorProto_ExtensionRange{{Start: proto.Int32(4), End: proto.Int32(1000)}},
				},
				{
					Name:  proto.String("ItemPayload"),
					Field: []*descriptorpb.FieldDescriptorProto{{Name: proto.String("v"), Number: proto.Int32(1), Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum()}},
					Extension: []*descriptorpb.FieldDescriptorProto{{
						Name: proto.String("message_set_extension"), Number: proto.Int32(50),
						Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".ms.ItemPayload"),
						Extendee: proto.String(".ms.Bus"),
					}},
				},
			},
			Extension: []*descriptorpb.FieldDescriptorProto{{
				Name: proto.String("bad_scalar"), Number: proto.Int32(60),
				Type: descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), Extendee: proto.String(".ms.Bus"),
			}},
		}},
	}, DefaultBuildOptions())
	if err != nil {
		t.Fatal(err)
	}
	busMT, _ := msSet.Types().FindMessageByName("ms.Bus")
	scalarXT, _ := msSet.Types().FindExtensionByName("ms.bad_scalar")

	// (a) marshalMessageSet non-singular-message extension
	mScalar := busMT.New()
	mScalar.Set(scalarXT.TypeDescriptor(), protoreflect.ValueOfInt32(9))
	_, mScalarErr := proto.Marshal(mScalar.Interface())
	assertDescErr(t, mScalarErr, ErrMessageSetWire, "", "ms.bad_scalar", "")

	// (b) marshalMessageSet invalid unknown field wire type (varint instead of bytes)
	mBadUnk := busMT.New()
	mBadUnk.SetUnknown(protowire.AppendVarint(protowire.AppendTag(nil, 77, protowire.VarintType), 1))
	_, badUnkErr := proto.Marshal(mBadUnk.Interface())
	assertDescErr(t, badUnkErr, ErrMessageSetWire, "", "ms.Bus", "")

	// (c) marshalMessageSet truncated unknown field bytes
	mTruncUnk := busMT.New()
	truncRaw := protowire.AppendTag(nil, 77, protowire.BytesType)
	truncRaw = protowire.AppendVarint(truncRaw, 10)
	truncRaw = append(truncRaw, 0x01, 0x02)
	mTruncUnk.SetUnknown(truncRaw)
	_, truncUnkErr := proto.Marshal(mTruncUnk.Interface())
	assertDescErr(t, truncUnkErr, ErrMessageSetWire, "", "ms.Bus", "")

	// (d) unmarshalMessageSet Depth <= 0
	validItemWire := appendMessageSetItem(nil, 50, []byte{0x08, 0x01})
	target0 := busMT.New()
	_, depth0Err := target0.ProtoMethods().Unmarshal(protoiface.UnmarshalInput{
		Message:  target0,
		Buf:      validItemWire,
		Resolver: msSet.Types(),
		Depth:    0,
	})
	assertDescErr(t, depth0Err, ErrMessageSetWire, "", "ms.Bus", "")

	// (e) unmarshalMessageSet Depth == 1
	depth1Err := (proto.UnmarshalOptions{Resolver: msSet.Types(), RecursionLimit: 1}).Unmarshal(validItemWire, busMT.New().Interface())
	assertDescErr(t, depth1Err, ErrMessageSetWire, "", "ms.Bus", "")

	// (f) unmarshalMessageSet resolver failure Cause chain
	resFailErr := (proto.UnmarshalOptions{Resolver: failingExtResolver{err: errCustomCause}}).Unmarshal(validItemWire, busMT.New().Interface())
	assertDescErr(t, resFailErr, ErrMessageSetWire, "", "ms.Bus", "")
	if !errors.Is(resFailErr, errCustomCause) {
		t.Fatalf("expected custom resolver error in ErrMessageSetWire Cause chain, got %v", resFailErr)
	}

	// (g) unmarshalMessageSet non-singular-message extension
	scalarItemWire := appendMessageSetItem(nil, 60, []byte{0x08, 0x01})
	uScalarErr := (proto.UnmarshalOptions{Resolver: msSet.Types()}).Unmarshal(scalarItemWire, busMT.New().Interface())
	assertDescErr(t, uScalarErr, ErrMessageSetWire, "", "ms.bad_scalar", "")

	// (h) consumeMessageSetItemGroup invalid type_id (0 and > math.MaxInt32)
	for _, badID := range []uint64{0, uint64(math.MaxInt32) + 1} {
		var badIDWire []byte
		badIDWire = protowire.AppendTag(badIDWire, msFieldItem, protowire.StartGroupType)
		badIDWire = protowire.AppendTag(badIDWire, msFieldTypeID, protowire.VarintType)
		badIDWire = protowire.AppendVarint(badIDWire, badID)
		badIDWire = protowire.AppendTag(badIDWire, msFieldItem, protowire.EndGroupType)
		badIDErr := (proto.UnmarshalOptions{Resolver: msSet.Types()}).Unmarshal(badIDWire, busMT.New().Interface())
		assertDescErr(t, badIDErr, ErrMessageSetWire, "", "", "")
	}
}
