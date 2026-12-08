// Package edition implements Protocol Buffers edition admission, FeatureSetDefaults
// compilation through Edition 2026 (across all nine core FeatureSet fields, the
// four standard language feature sets pb.cpp/pb.java/pb.go/pb.csharp, and custom
// FeatureSet extensions), pre-order FeatureSet inheritance, legacy Proto2/Proto3
// synthesis, and SymbolVisibility evaluation.
package edition

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/greatliontech/protoc-go/syntax"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Edition identifies a chronological Protocol Buffers syntax mode or edition.
type Edition int32

const (
	Unknown       Edition = Edition(descriptorpb.Edition_EDITION_UNKNOWN)
	TestOnly1     Edition = Edition(descriptorpb.Edition_EDITION_1_TEST_ONLY)
	TestOnly2     Edition = Edition(descriptorpb.Edition_EDITION_2_TEST_ONLY)
	Legacy        Edition = Edition(descriptorpb.Edition_EDITION_LEGACY)
	Proto2        Edition = Edition(descriptorpb.Edition_EDITION_PROTO2)
	Proto3        Edition = Edition(descriptorpb.Edition_EDITION_PROTO3)
	Edition2023   Edition = Edition(descriptorpb.Edition_EDITION_2023)
	Edition2024   Edition = Edition(descriptorpb.Edition_EDITION_2024)
	Edition2026   Edition = Edition(descriptorpb.Edition_EDITION_2026)
	Unstable      Edition = Edition(descriptorpb.Edition_EDITION_UNSTABLE)
	TestOnly99997 Edition = Edition(descriptorpb.Edition_EDITION_99997_TEST_ONLY)
	TestOnly99998 Edition = Edition(descriptorpb.Edition_EDITION_99998_TEST_ONLY)
	TestOnly99999 Edition = Edition(descriptorpb.Edition_EDITION_99999_TEST_ONLY)
	Max           Edition = Edition(descriptorpb.Edition_EDITION_MAX)

	// Minimum is the earliest edition supported by the compiler.
	Minimum Edition = Proto2
	// Maximum is the latest stable edition supported by the compiler.
	Maximum Edition = Edition2026
)

func editionName(e Edition) (string, bool) {
	switch e {
	case Unknown:
		return "EDITION_UNKNOWN", true
	case TestOnly1:
		return "EDITION_1_TEST_ONLY", true
	case TestOnly2:
		return "EDITION_2_TEST_ONLY", true
	case Legacy:
		return "EDITION_LEGACY", true
	case Proto2:
		return "EDITION_PROTO2", true
	case Proto3:
		return "EDITION_PROTO3", true
	case Edition2023:
		return "EDITION_2023", true
	case Edition2024:
		return "EDITION_2024", true
	case Edition2026:
		return "EDITION_2026", true
	case Unstable:
		return "EDITION_UNSTABLE", true
	case TestOnly99997:
		return "EDITION_99997_TEST_ONLY", true
	case TestOnly99998:
		return "EDITION_99998_TEST_ONLY", true
	case TestOnly99999:
		return "EDITION_99999_TEST_ONLY", true
	case Max:
		return "EDITION_MAX", true
	default:
		return "", false
	}
}

// FromSyntaxMode maps a parsed syntax.SyntaxMode (including ModeImplicitProto2)
// into its effective compiler Edition.
func FromSyntaxMode(m syntax.SyntaxMode) Edition {
	if m == syntax.ModeImplicitProto2 {
		return Proto2
	}
	return Edition(m)
}

// FromProto converts a descriptorpb.Edition wire value into Edition.
func FromProto(ed descriptorpb.Edition) Edition {
	return Edition(ed)
}

// ToProto converts Edition into a descriptorpb.Edition wire value.
func (e Edition) ToProto() descriptorpb.Edition {
	return descriptorpb.Edition(e)
}

// String returns the full google.protobuf.Edition enum identifier (or decimal
// number if e is an unknown wire value).
func (e Edition) String() string {
	if name, ok := editionName(e); ok {
		return name
	}
	return strconv.Itoa(int(e))
}

// ShortName returns the edition name with any leading "EDITION_" prefix stripped
// (e.g. "PROTO2", "PROTO3", "2023", "2024", "2026", "UNSTABLE"), or its decimal
// number if unknown.
func (e Edition) ShortName() string {
	if name, ok := editionName(e); ok {
		return strings.TrimPrefix(name, "EDITION_")
	}
	return strconv.Itoa(int(e))
}

// Syntax maps e to its corresponding protoreflect.Syntax category.
func (e Edition) Syntax() protoreflect.Syntax {
	switch {
	case e == Proto2:
		return protoreflect.Proto2
	case e == Proto3:
		return protoreflect.Proto3
	case e >= Edition2023 && e < Max:
		return protoreflect.Editions
	default:
		return 0
	}
}

// IsEditions reports whether e uses Protobuf Editions syntax (edition >= 2023).
func (e Edition) IsEditions() bool {
	return e >= Edition2023 && e < Max
}

// DescriptorSyntaxAndEdition returns the canonical FileDescriptorProto.syntax and
// FileDescriptorProto.edition field values for a linked file at edition e:
//   - Proto2 omits both syntax and edition (nil, nil).
//   - Proto3 sets syntax = "proto3" and omits edition.
//   - Editions (>= 2023) sets syntax = "editions" and edition = e.
func (e Edition) DescriptorSyntaxAndEdition() (syntax *string, ed *descriptorpb.Edition) {
	switch {
	case e == Proto2:
		return nil, nil
	case e == Proto3:
		return proto.String("proto3"), nil
	case e.IsEditions():
		epb := e.ToProto()
		return proto.String("editions"), &epb
	default:
		return nil, nil
	}
}

// ParseSyntaxHeader validates the unquoted string operand of `syntax = "...";`.
func ParseSyntaxHeader(lit string) (Edition, error) {
	switch lit {
	case "proto2":
		return Proto2, nil
	case "proto3":
		return Proto3, nil
	default:
		return Unknown, fmt.Errorf("Unrecognized syntax identifier %q.  This parser only recognizes \"proto2\" and \"proto3\".", lit)
	}
}

// ParseEditionHeader validates the unquoted string operand of `edition = "...";`
// at syntax-parse time, resolving "EDITION_" + lit against google.protobuf.Edition
// while rejecting UNKNOWN, PROTO2, and PROTO3.
func ParseEditionHeader(lit string) (Edition, error) {
	mode, ok := syntax.ParseEditionName(lit)
	if !ok {
		return Unknown, fmt.Errorf("Unknown edition %q.", lit)
	}
	return FromSyntaxMode(mode), nil
}

// FromFileDescriptorProto derives the effective file Edition from fdp.
func FromFileDescriptorProto(fdp *descriptorpb.FileDescriptorProto) (Edition, error) {
	if fdp == nil {
		return Proto2, nil
	}
	if fdp.Edition != nil {
		return FromProto(fdp.GetEdition()), nil
	}
	switch s := fdp.GetSyntax(); s {
	case "", "proto2":
		return Proto2, nil
	case "proto3":
		return Proto3, nil
	default:
		return Unknown, fmt.Errorf("Unrecognized syntax: %s", s)
	}
}

// AdmissionOptions configures compiler edition admission bounds.
type AdmissionOptions struct {
	// AllowUnstable admits EDITION_UNSTABLE (9999) when true.
	AllowUnstable bool
}

// DefaultAdmissionOptions returns standard non-experimental admission options.
func DefaultAdmissionOptions() AdmissionOptions {
	return AdmissionOptions{}
}

// CheckSupported verifies that ed lies within the supported compiler window
// [Proto2, Edition2026] (or equals Unstable when opts.AllowUnstable is true).
func CheckSupported(ed Edition, opts AdmissionOptions) error {
	if ed < Minimum {
		return fmt.Errorf("Edition %s is earlier than the minimum supported edition %s", ed.ShortName(), Minimum.ShortName())
	}
	if ed > Maximum {
		if ed == Unstable && opts.AllowUnstable {
			return nil
		}
		return fmt.Errorf("Edition %s is later than the maximum supported edition %s", ed.ShortName(), Maximum.ShortName())
	}
	return nil
}
