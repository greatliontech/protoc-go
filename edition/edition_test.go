package edition

import (
	"errors"
	"testing"

	"github.com/greatliontech/protoc-go/internal/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func TestHeaderParsingAndFileDescriptorDerivation(t *testing.T) {
	t.Parallel()

	if ed, err := ParseSyntaxHeader("proto2"); err != nil || ed != Proto2 {
		t.Fatalf("ParseSyntaxHeader(proto2) = (%v, %v), want (Proto2, nil)", ed, err)
	}
	if ed, err := ParseSyntaxHeader("proto3"); err != nil || ed != Proto3 {
		t.Fatalf("ParseSyntaxHeader(proto3) = (%v, %v), want (Proto3, nil)", ed, err)
	}
	for _, bad := range []string{"", "editions", "2023", "proto1", "PROTO2"} {
		_, err := ParseSyntaxHeader(bad)
		if !errors.Is(err, ErrUnrecognizedSyntax) {
			t.Errorf("ParseSyntaxHeader(%q) = %v, want ErrUnrecognizedSyntax", bad, err)
		}
		var edErr *Error
		if !errors.As(err, &edErr) || edErr.Err != ErrUnrecognizedSyntax {
			t.Errorf("ParseSyntaxHeader(%q) did not return *Error wrapping ErrUnrecognizedSyntax: %v", bad, err)
		}
	}

	validEditionHeaders := map[string]Edition{
		"2023":            Edition2023,
		"2024":            Edition2024,
		"2026":            Edition2026,
		"UNSTABLE":        Unstable,
		"LEGACY":          Legacy,
		"1_TEST_ONLY":     TestOnly1,
		"2_TEST_ONLY":     TestOnly2,
		"99997_TEST_ONLY": TestOnly99997,
		"99998_TEST_ONLY": TestOnly99998,
		"99999_TEST_ONLY": TestOnly99999,
		"MAX":             Max,
	}
	for lit, want := range validEditionHeaders {
		got, err := ParseEditionHeader(lit)
		if err != nil || got != want {
			t.Errorf("ParseEditionHeader(%q) = (%v, %v), want (%v, nil)", lit, got, err, want)
		}
	}

	for _, bad := range []string{"", "UNKNOWN", "PROTO2", "PROTO3", "proto2", "proto3", "2022", "2025", "2027", "editions"} {
		_, err := ParseEditionHeader(bad)
		if !errors.Is(err, ErrUnknownEdition) {
			t.Errorf("ParseEditionHeader(%q) = %v, want ErrUnknownEdition", bad, err)
		}
		var edErr *Error
		if !errors.As(err, &edErr) || edErr.Err != ErrUnknownEdition {
			t.Errorf("ParseEditionHeader(%q) did not return *Error wrapping ErrUnknownEdition: %v", bad, err)
		}
	}

	// FileDescriptorProto effective edition derivation and round-trip encoding.
	cases := []struct {
		name       string
		fdp        *descriptorpb.FileDescriptorProto
		wantEd     Edition
		wantSyntax protoreflect.Syntax
		wantOutSyn string
		hasOutSyn  bool
		hasOutEd   bool
	}{
		{
			name:       "nil_proto",
			fdp:        nil,
			wantEd:     Proto2,
			wantSyntax: protoreflect.Proto2,
		},
		{
			name:       "omitted_syntax",
			fdp:        &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto")},
			wantEd:     Proto2,
			wantSyntax: protoreflect.Proto2,
		},
		{
			name:       "explicit_proto2_omitted_on_emission",
			fdp:        &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), Syntax: proto.String("proto2")},
			wantEd:     Proto2,
			wantSyntax: protoreflect.Proto2,
		},
		{
			name:       "proto3",
			fdp:        &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), Syntax: proto.String("proto3")},
			wantEd:     Proto3,
			wantSyntax: protoreflect.Proto3,
			wantOutSyn: "proto3",
			hasOutSyn:  true,
		},
		{
			name: "edition_2026",
			fdp: &descriptorpb.FileDescriptorProto{
				Name:    proto.String("a.proto"),
				Syntax:  proto.String("editions"),
				Edition: Edition2026.ToProto().Enum(),
			},
			wantEd:     Edition2026,
			wantSyntax: protoreflect.Editions,
			wantOutSyn: "editions",
			hasOutSyn:  true,
			hasOutEd:   true,
		},
	}

	for _, tc := range cases {
		ed, err := FromFileDescriptorProto(tc.fdp)
		if err != nil || ed != tc.wantEd {
			t.Fatalf("%s: FromFileDescriptorProto = (%v, %v), want (%v, nil)", tc.name, ed, err, tc.wantEd)
		}
		if ed.Syntax() != tc.wantSyntax {
			t.Fatalf("%s: Syntax() = %v, want %v", tc.name, ed.Syntax(), tc.wantSyntax)
		}
		synPtr, edPtr := ed.DescriptorSyntaxAndEdition()
		if (synPtr != nil) != tc.hasOutSyn {
			t.Fatalf("%s: DescriptorSyntaxAndEdition syntax presence = %v, want %v", tc.name, synPtr != nil, tc.hasOutSyn)
		}
		if synPtr != nil && *synPtr != tc.wantOutSyn {
			t.Fatalf("%s: DescriptorSyntaxAndEdition syntax = %q, want %q", tc.name, *synPtr, tc.wantOutSyn)
		}
		if (edPtr != nil) != tc.hasOutEd {
			t.Fatalf("%s: DescriptorSyntaxAndEdition edition presence = %v, want %v", tc.name, edPtr != nil, tc.hasOutEd)
		}
		if edPtr != nil && FromProto(*edPtr) != tc.wantEd {
			t.Fatalf("%s: DescriptorSyntaxAndEdition edition = %v, want %v", tc.name, *edPtr, tc.wantEd)
		}
	}

	_, fdpErr := FromFileDescriptorProto(&descriptorpb.FileDescriptorProto{Syntax: proto.String("editions")})
	if !errors.Is(fdpErr, ErrUnrecognizedSyntax) {
		t.Fatalf("syntax=editions without edition field = %v, want ErrUnrecognizedSyntax", fdpErr)
	}
	var fdpEdErr *Error
	if !errors.As(fdpErr, &fdpEdErr) || fdpEdErr.Err != ErrUnrecognizedSyntax {
		t.Fatalf("FromFileDescriptorProto error = %T, want *Error wrapping ErrUnrecognizedSyntax", fdpErr)
	}
}

func TestCheckSupportedAdmissionWindow(t *testing.T) {
	t.Parallel()

	for _, okEd := range []Edition{Proto2, Proto3, Edition2023, Edition2024, Edition2026} {
		if err := CheckSupported(okEd, DefaultAdmissionOptions()); err != nil {
			t.Errorf("CheckSupported(%v) unexpected error: %v", okEd, err)
		}
	}

	for _, early := range []Edition{Unknown, TestOnly1, TestOnly2, Legacy, Edition(997)} {
		err := CheckSupported(early, DefaultAdmissionOptions())
		if !errors.Is(err, ErrUnsupportedEdition) {
			t.Errorf("CheckSupported(%v) = %v, want ErrUnsupportedEdition", early, err)
		}
		var edErr *Error
		if !errors.As(err, &edErr) || edErr.Edition != early.ToProto() {
			t.Errorf("CheckSupported(%v) structured error = %+v, want Edition=%v", early, edErr, early.ToProto())
		}
	}

	for _, late := range []Edition{Edition(1003), Unstable, TestOnly99997, TestOnly99998, TestOnly99999, Max} {
		err := CheckSupported(late, DefaultAdmissionOptions())
		if !errors.Is(err, ErrUnsupportedEdition) {
			t.Errorf("CheckSupported(%v) = %v, want ErrUnsupportedEdition", late, err)
		}
		var edErr *Error
		if !errors.As(err, &edErr) || edErr.Edition != late.ToProto() {
			t.Errorf("CheckSupported(%v) structured error = %+v, want Edition=%v", late, edErr, late.ToProto())
		}
	}

	if err := CheckSupported(Unstable, AdmissionOptions{AllowUnstable: true}); err != nil {
		t.Fatalf("CheckSupported(Unstable, AllowUnstable: true) unexpected error: %v", err)
	}
	if err := CheckSupported(TestOnly99997, AdmissionOptions{AllowUnstable: true}); !errors.Is(err, ErrUnsupportedEdition) {
		t.Fatalf("AllowUnstable must not admit non-UNSTABLE future test editions: %v", err)
	}

	edGen := rapid.OneOf(
		rapid.Map(protogen.EditionGen(), FromProto),
		rapid.SampledFrom([]Edition{
			Unknown, TestOnly1, TestOnly2, Legacy, Edition(997),
			Edition(1003), Unstable, TestOnly99997, TestOnly99998, TestOnly99999, Max,
		}),
		rapid.Map(rapid.Int32(), func(v int32) Edition { return Edition(v) }),
	)
	rapid.Check(t, func(rt *rapid.T) {
		raw := edGen.Draw(rt, "ed")
		allowUnstable := rapid.Bool().Draw(rt, "allowUnstable")
		err := CheckSupported(raw, AdmissionOptions{AllowUnstable: allowUnstable})
		wantOK := (raw >= Proto2 && raw <= Edition2026) || (allowUnstable && raw == Unstable)
		if (err == nil) != wantOK {
			rt.Fatalf("CheckSupported(%d, allowUnstable=%v) err=%v, wantOK=%v", raw, allowUnstable, err, wantOK)
		}
		if !wantOK {
			if !errors.Is(err, ErrUnsupportedEdition) {
				rt.Fatalf("CheckSupported(%d) err=%v, want ErrUnsupportedEdition", raw, err)
			}
			var edErr *Error
			if !errors.As(err, &edErr) || edErr.Edition != raw.ToProto() {
				rt.Fatalf("CheckSupported(%d) structured error=%+v, want Edition=%v", raw, edErr, raw.ToProto())
			}
		}
	})
}
