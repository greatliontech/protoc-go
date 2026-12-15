package syntax

import "fmt"

// SyntaxMode identifies the declared (or implicit) language syntax or edition
// of a .proto file. Edition values match google.protobuf.Edition wire numbers.
type SyntaxMode int32

const (
	// ModeImplicitProto2 indicates no syntax/edition header was present;
	// grammar and semantic rules follow Proto2 while FileDescriptorProto.syntax
	// remains empty ("").
	ModeImplicitProto2 SyntaxMode = 0

	// Placeholder test-only and legacy edition numbers defined in descriptor.proto.
	ModeEdition1TestOnly     SyntaxMode = 1
	ModeEdition2TestOnly     SyntaxMode = 2
	ModeEditionLegacy        SyntaxMode = 900
	ModeProto2               SyntaxMode = 998
	ModeProto3               SyntaxMode = 999
	ModeEdition2023          SyntaxMode = 1000
	ModeEdition2024          SyntaxMode = 1001
	ModeEdition2026          SyntaxMode = 1002
	ModeEditionUnstable      SyntaxMode = 9999
	ModeEdition99997TestOnly SyntaxMode = 99997
	ModeEdition99998TestOnly SyntaxMode = 99998
	ModeEdition99999TestOnly SyntaxMode = 99999
	ModeEditionMax           SyntaxMode = 0x7FFFFFFF
)

// String returns the canonical name of m.
func (m SyntaxMode) String() string {
	switch m {
	case ModeImplicitProto2:
		return "proto2(implicit)"
	case ModeEdition1TestOnly:
		return "edition:1_TEST_ONLY"
	case ModeEdition2TestOnly:
		return "edition:2_TEST_ONLY"
	case ModeEditionLegacy:
		return "edition:LEGACY"
	case ModeProto2:
		return "proto2"
	case ModeProto3:
		return "proto3"
	case ModeEdition2023:
		return "edition:2023"
	case ModeEdition2024:
		return "edition:2024"
	case ModeEdition2026:
		return "edition:2026"
	case ModeEditionUnstable:
		return "edition:UNSTABLE"
	case ModeEdition99997TestOnly:
		return "edition:99997_TEST_ONLY"
	case ModeEdition99998TestOnly:
		return "edition:99998_TEST_ONLY"
	case ModeEdition99999TestOnly:
		return "edition:99999_TEST_ONLY"
	case ModeEditionMax:
		return "edition:MAX"
	default:
		return fmt.Sprintf("SyntaxMode(%d)", int32(m))
	}
}

// EditionName returns the unprefixed google.protobuf.Edition suffix (for
// example "2023", "2024", "2026", "LEGACY") when m is an edition mode.
func (m SyntaxMode) EditionName() string {
	switch m {
	case ModeEdition1TestOnly:
		return "1_TEST_ONLY"
	case ModeEdition2TestOnly:
		return "2_TEST_ONLY"
	case ModeEditionLegacy:
		return "LEGACY"
	case ModeProto2:
		return "PROTO2"
	case ModeProto3:
		return "PROTO3"
	case ModeEdition2023:
		return "2023"
	case ModeEdition2024:
		return "2024"
	case ModeEdition2026:
		return "2026"
	case ModeEditionUnstable:
		return "UNSTABLE"
	case ModeEdition99997TestOnly:
		return "99997_TEST_ONLY"
	case ModeEdition99998TestOnly:
		return "99998_TEST_ONLY"
	case ModeEdition99999TestOnly:
		return "99999_TEST_ONLY"
	case ModeEditionMax:
		return "MAX"
	default:
		return ""
	}
}

// IsProto2 reports whether m uses Proto2 syntax (explicit or implicit).
func (m SyntaxMode) IsProto2() bool {
	return m == ModeImplicitProto2 || m == ModeProto2
}

// IsProto3 reports whether m uses Proto3 syntax.
func (m SyntaxMode) IsProto3() bool {
	return m == ModeProto3
}

// IsEdition reports whether m was declared via an `edition = "...";` header.
func (m SyntaxMode) IsEdition() bool {
	return m != ModeImplicitProto2 && m != ModeProto2 && m != ModeProto3
}

// AtLeastEdition2024 reports whether m is an edition mode >= Edition 2024.
func (m SyntaxMode) AtLeastEdition2024() bool {
	return m.IsEdition() && m >= ModeEdition2024
}

// IsSupported reports whether m falls within the compiler's supported window
// [Proto2 .. Edition 2026].
func (m SyntaxMode) IsSupported() bool {
	return m == ModeImplicitProto2 || (m >= ModeProto2 && m <= ModeEdition2026)
}

// ParseEditionName resolves the string literal inside `edition = "<name>";`
// against known google.protobuf.Edition identifiers, rejecting "UNKNOWN",
// "PROTO2", and "PROTO3" (which are invalid in `edition =` statements).
func ParseEditionName(name string) (SyntaxMode, bool) {
	switch name {
	case "1_TEST_ONLY":
		return ModeEdition1TestOnly, true
	case "2_TEST_ONLY":
		return ModeEdition2TestOnly, true
	case "LEGACY":
		return ModeEditionLegacy, true
	case "2023":
		return ModeEdition2023, true
	case "2024":
		return ModeEdition2024, true
	case "2026":
		return ModeEdition2026, true
	case "UNSTABLE":
		return ModeEditionUnstable, true
	case "99997_TEST_ONLY":
		return ModeEdition99997TestOnly, true
	case "99998_TEST_ONLY":
		return ModeEdition99998TestOnly, true
	case "99999_TEST_ONLY":
		return ModeEdition99999TestOnly, true
	case "MAX":
		return ModeEditionMax, true
	default:
		return ModeImplicitProto2, false
	}
}

// VisibilityKind represents an Edition 2024+ symbol visibility modifier on a
// message or enum declaration, matching google.protobuf.SymbolVisibility numbers.
type VisibilityKind uint8

const (
	VisibilityUnset  VisibilityKind = 0
	VisibilityLocal  VisibilityKind = 1
	VisibilityExport VisibilityKind = 2
)

// String returns "", "local", or "export".
func (v VisibilityKind) String() string {
	switch v {
	case VisibilityUnset:
		return ""
	case VisibilityLocal:
		return "local"
	case VisibilityExport:
		return "export"
	default:
		return fmt.Sprintf("VisibilityKind(%d)", uint8(v))
	}
}

// FieldLabel represents an explicit field cardinality modifier, matching
// google.protobuf.FieldDescriptorProto.Label wire numbers.
type FieldLabel uint8

const (
	LabelNone     FieldLabel = 0
	LabelOptional FieldLabel = 1
	LabelRequired FieldLabel = 2
	LabelRepeated FieldLabel = 3
)

// String returns "", "optional", "required", or "repeated".
func (l FieldLabel) String() string {
	switch l {
	case LabelNone:
		return ""
	case LabelOptional:
		return "optional"
	case LabelRequired:
		return "required"
	case LabelRepeated:
		return "repeated"
	default:
		return fmt.Sprintf("FieldLabel(%d)", uint8(l))
	}
}

// ImportModifier classifies the optional modifier keyword in an `import`
// declaration.
type ImportModifier uint8

const (
	ImportNone ImportModifier = iota
	ImportPublic
	ImportWeak
	ImportOption
)

// String returns "", "public", "weak", or "option".
func (m ImportModifier) String() string {
	switch m {
	case ImportNone:
		return ""
	case ImportPublic:
		return "public"
	case ImportWeak:
		return "weak"
	case ImportOption:
		return "option"
	default:
		return fmt.Sprintf("ImportModifier(%d)", uint8(m))
	}
}

// ScalarType identifies built-in Protocol Buffers field type keywords, using
// google.protobuf.FieldDescriptorProto.Type wire numbers directly.
type ScalarType uint8

const (
	ScalarNone     ScalarType = 0
	ScalarDouble   ScalarType = 1
	ScalarFloat    ScalarType = 2
	ScalarInt64    ScalarType = 3
	ScalarUint64   ScalarType = 4
	ScalarInt32    ScalarType = 5
	ScalarFixed64  ScalarType = 6
	ScalarFixed32  ScalarType = 7
	ScalarBool     ScalarType = 8
	ScalarString   ScalarType = 9
	ScalarGroup    ScalarType = 10
	ScalarBytes    ScalarType = 12
	ScalarUint32   ScalarType = 13
	ScalarSfixed32 ScalarType = 15
	ScalarSfixed64 ScalarType = 16
	ScalarSint32   ScalarType = 17
	ScalarSint64   ScalarType = 18
)

// String returns the canonical .proto keyword for s.
func (s ScalarType) String() string {
	switch s {
	case ScalarNone:
		return ""
	case ScalarDouble:
		return "double"
	case ScalarFloat:
		return "float"
	case ScalarInt64:
		return "int64"
	case ScalarUint64:
		return "uint64"
	case ScalarInt32:
		return "int32"
	case ScalarFixed64:
		return "fixed64"
	case ScalarFixed32:
		return "fixed32"
	case ScalarBool:
		return "bool"
	case ScalarString:
		return "string"
	case ScalarGroup:
		return "group"
	case ScalarBytes:
		return "bytes"
	case ScalarUint32:
		return "uint32"
	case ScalarSfixed32:
		return "sfixed32"
	case ScalarSfixed64:
		return "sfixed64"
	case ScalarSint32:
		return "sint32"
	case ScalarSint64:
		return "sint64"
	default:
		return fmt.Sprintf("ScalarType(%d)", uint8(s))
	}
}

// LookupScalar resolves a standard built-in field type keyword (including
// "group") in Proto2, Proto3, and Editions 2023–2026.
func LookupScalar(ident string) (ScalarType, bool) {
	switch ident {
	case "double":
		return ScalarDouble, true
	case "float":
		return ScalarFloat, true
	case "int64":
		return ScalarInt64, true
	case "uint64":
		return ScalarUint64, true
	case "int32":
		return ScalarInt32, true
	case "fixed64":
		return ScalarFixed64, true
	case "fixed32":
		return ScalarFixed32, true
	case "bool":
		return ScalarBool, true
	case "string":
		return ScalarString, true
	case "group":
		return ScalarGroup, true
	case "bytes":
		return ScalarBytes, true
	case "uint32":
		return ScalarUint32, true
	case "sfixed32":
		return ScalarSfixed32, true
	case "sfixed64":
		return ScalarSfixed64, true
	case "sint32":
		return ScalarSint32, true
	case "sint64":
		return ScalarSint64, true
	default:
		return ScalarNone, false
	}
}

// LookupScalarForMode resolves built-in field type keywords under mode. In
// ModeEditionUnstable, int32/int64/uint32/uint64 remap to fixed-width wire
// types, varint*/uvarint*/zigzag* keywords are enabled, and obsolete keywords
// return (ScalarNone, replacement, false).
func LookupScalarForMode(ident string, mode SyntaxMode) (scalar ScalarType, unstableReplacement string, ok bool) {
	if mode != ModeEditionUnstable {
		sc, found := LookupScalar(ident)
		return sc, "", found
	}
	switch ident {
	case "double":
		return ScalarDouble, "", true
	case "float":
		return ScalarFloat, "", true
	case "uint64":
		return ScalarFixed64, "", true
	case "bool":
		return ScalarBool, "", true
	case "string":
		return ScalarString, "", true
	case "group":
		return ScalarGroup, "", true
	case "bytes":
		return ScalarBytes, "", true
	case "uint32":
		return ScalarFixed32, "", true
	case "int32":
		return ScalarSfixed32, "", true
	case "int64":
		return ScalarSfixed64, "", true
	case "varint32":
		return ScalarInt32, "", true
	case "varint64":
		return ScalarInt64, "", true
	case "uvarint32":
		return ScalarUint32, "", true
	case "uvarint64":
		return ScalarUint64, "", true
	case "zigzag32":
		return ScalarSint32, "", true
	case "zigzag64":
		return ScalarSint64, "", true
	case "fixed32":
		return ScalarNone, "uint32", false
	case "fixed64":
		return ScalarNone, "uint64", false
	case "sfixed32":
		return ScalarNone, "int32", false
	case "sfixed64":
		return ScalarNone, "int64", false
	case "sint32":
		return ScalarNone, "zigzag32", false
	case "sint64":
		return ScalarNone, "zigzag64", false
	default:
		return ScalarNone, "", false
	}
}

// IsMapKey reports whether s is a valid Protocol Buffers map key scalar type.
func (s ScalarType) IsMapKey() bool {
	switch s {
	case ScalarInt32, ScalarInt64, ScalarUint32, ScalarUint64,
		ScalarSint32, ScalarSint64, ScalarFixed32, ScalarFixed64,
		ScalarSfixed32, ScalarSfixed64, ScalarBool, ScalarString:
		return true
	default:
		return false
	}
}

// IsScalarTypeName reports whether ident is one of the 15 standard non-group
// Protocol Buffers scalar field type keywords.
func IsScalarTypeName(ident string) bool {
	sc, ok := LookupScalar(ident)
	return ok && sc != ScalarGroup
}

// IsMapKeyScalarTypeName reports whether ident is one of the 12 standard
// Protocol Buffers map key scalar type keywords.
func IsMapKeyScalarTypeName(ident string) bool {
	sc, ok := LookupScalar(ident)
	return ok && sc.IsMapKey()
}

// ScalarTypeNames returns the 15 standard non-group scalar field type keywords
// in sorted lexical order.
func ScalarTypeNames() []string {
	return []string{
		"bool", "bytes", "double", "fixed32", "fixed64",
		"float", "int32", "int64", "sfixed32", "sfixed64",
		"sint32", "sint64", "string", "uint32", "uint64",
	}
}

// MapKeyScalarTypeNames returns the 12 standard map key scalar type keywords
// in sorted lexical order.
func MapKeyScalarTypeNames() []string {
	return []string{
		"bool", "fixed32", "fixed64", "int32", "int64",
		"sfixed32", "sfixed64", "sint32", "sint64",
		"string", "uint32", "uint64",
	}
}
