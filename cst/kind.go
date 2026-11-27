// Package cst provides an immutable, position-independent lossless concrete
// syntax tree (Green nodes and tokens with structural sharing), on-demand
// parent/offset navigation cursors (Red nodes and tokens), and canonical
// SourceCodeInfo documentation comment stripping and attachment.
package cst

import "fmt"

// NodeKind classifies an interior syntax node in a GreenNode / Red Node tree.
type NodeKind uint16

const (
	// KindInvalid is the zero value of NodeKind.
	KindInvalid NodeKind = iota

	// KindError wraps skipped or unexpected tokens recovered during parsing.
	KindError

	// KindFile is the root node of a parsed .proto file (or standalone
	// textformat aggregate document).
	KindFile

	// KindEmptyDecl is a bare ';' empty statement.
	KindEmptyDecl

	// KindSyntaxDecl is `syntax = "..." ;`.
	KindSyntaxDecl

	// KindEditionDecl is `edition = "..." ;`.
	KindEditionDecl

	// KindPackageDecl is `package a.b.c ;`.
	KindPackageDecl

	// KindImportDecl is `import [public|weak|option] "..." ;`.
	KindImportDecl

	// KindOptionDecl is `option <OptionName> = <Value> ;`.
	KindOptionDecl

	// KindCompactOptions is `[ <OptionAssign>, ... ]`.
	KindCompactOptions

	// KindOptionAssign is `<OptionName> = <Value>` inside CompactOptions.
	KindOptionAssign

	// KindOptionName is `<OptionNamePart> { . <OptionNamePart> }`.
	KindOptionName

	// KindOptionNamePart is `ident` or `( [.] ident { . ident } )`.
	KindOptionNamePart

	// KindQualifiedIdent is `[.] ident { . ident }`.
	KindQualifiedIdent

	// KindStringLiteral wraps one or more adjacent KindString tokens.
	KindStringLiteral

	// KindSignedNumber wraps an optional '-' symbol followed by a numeric or
	// inf/nan identifier token.
	KindSignedNumber

	// KindMessageDecl is `[export|local] message <Name> { ... }`.
	KindMessageDecl

	// KindFieldDecl is `[label] (<MapType>|<TypeRef>) <Name> = <Tag> [<CompactOptions>] ;`.
	KindFieldDecl

	// KindGroupDecl is `[label] group <Name> = <Tag> [<CompactOptions>] { ... }`.
	KindGroupDecl

	// KindMapType is `map < <TypeRef> , <TypeRef> >`.
	KindMapType

	// KindTypeRef is a scalar type keyword or [.]ident{.ident} user type reference.
	KindTypeRef

	// KindOneofDecl is `oneof <Name> { ... }`.
	KindOneofDecl

	// KindExtensionsDecl is `extensions <ExtensionRange>, ... [<CompactOptions>] ;`.
	KindExtensionsDecl

	// KindExtensionRange is `<Int> [ to (<Int> | max) ]`.
	KindExtensionRange

	// KindReservedDecl is `reserved (<ReservedRange>|<StringLiteral>|ident), ... ;`.
	KindReservedDecl

	// KindReservedRange is `[-]<Int> [ to ([-]<Int> | max) ]`.
	KindReservedRange

	// KindExtendDecl is `extend <TypeRef> { ... }`.
	KindExtendDecl

	// KindEnumDecl is `[export|local] enum <Name> { ... }`.
	KindEnumDecl

	// KindEnumValueDecl is `<Name> = [-]<Int> [<CompactOptions>] ;`.
	KindEnumValueDecl

	// KindServiceDecl is `service <Name> { ... }`.
	KindServiceDecl

	// KindMethodDecl is `rpc <Name> <MethodType> returns <MethodType> ( ; | { ... } )`.
	KindMethodDecl

	// KindMethodType is `( [stream] <TypeRef> )`.
	KindMethodType

	// KindMessageLiteral is `{ ... }` or `< ... >` aggregate message literal.
	KindMessageLiteral

	// KindMessageField is `<MessageFieldName> [:] <Value> [,|;]` inside MessageLiteral.
	KindMessageField

	// KindMessageFieldName is `ident` or `[ ... ]` extension / Any type URL name.
	KindMessageFieldName

	// KindArrayLiteral is `[ <Value>, ... ]` inside MessageLiteral.
	KindArrayLiteral
)

var nodeKindNames = [...]string{
	KindInvalid:          "Invalid",
	KindError:            "Error",
	KindFile:             "File",
	KindEmptyDecl:        "EmptyDecl",
	KindSyntaxDecl:       "SyntaxDecl",
	KindEditionDecl:      "EditionDecl",
	KindPackageDecl:      "PackageDecl",
	KindImportDecl:       "ImportDecl",
	KindOptionDecl:       "OptionDecl",
	KindCompactOptions:   "CompactOptions",
	KindOptionAssign:     "OptionAssign",
	KindOptionName:       "OptionName",
	KindOptionNamePart:   "OptionNamePart",
	KindQualifiedIdent:   "QualifiedIdent",
	KindStringLiteral:    "StringLiteral",
	KindSignedNumber:     "SignedNumber",
	KindMessageDecl:      "MessageDecl",
	KindFieldDecl:        "FieldDecl",
	KindGroupDecl:        "GroupDecl",
	KindMapType:          "MapType",
	KindTypeRef:          "TypeRef",
	KindOneofDecl:        "OneofDecl",
	KindExtensionsDecl:   "ExtensionsDecl",
	KindExtensionRange:   "ExtensionRange",
	KindReservedDecl:     "ReservedDecl",
	KindReservedRange:    "ReservedRange",
	KindExtendDecl:       "ExtendDecl",
	KindEnumDecl:         "EnumDecl",
	KindEnumValueDecl:    "EnumValueDecl",
	KindServiceDecl:      "ServiceDecl",
	KindMethodDecl:       "MethodDecl",
	KindMethodType:       "MethodType",
	KindMessageLiteral:   "MessageLiteral",
	KindMessageField:     "MessageField",
	KindMessageFieldName: "MessageFieldName",
	KindArrayLiteral:     "ArrayLiteral",
}

// String returns the human-readable name of k.
func (k NodeKind) String() string {
	if int(k) < len(nodeKindNames) && nodeKindNames[k] != "" {
		return nodeKindNames[k]
	}
	return fmt.Sprintf("NodeKind(%d)", uint16(k))
}
