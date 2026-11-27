package cst_test

import (
	"testing"

	"github.com/greatliontech/protoc-go/cst"
)

func TestNodeKindString(t *testing.T) {
	cases := []struct {
		kind cst.NodeKind
		want string
	}{
		{cst.KindInvalid, "Invalid"},
		{cst.KindError, "Error"},
		{cst.KindFile, "File"},
		{cst.KindEmptyDecl, "EmptyDecl"},
		{cst.KindSyntaxDecl, "SyntaxDecl"},
		{cst.KindEditionDecl, "EditionDecl"},
		{cst.KindPackageDecl, "PackageDecl"},
		{cst.KindImportDecl, "ImportDecl"},
		{cst.KindOptionDecl, "OptionDecl"},
		{cst.KindCompactOptions, "CompactOptions"},
		{cst.KindOptionAssign, "OptionAssign"},
		{cst.KindOptionName, "OptionName"},
		{cst.KindOptionNamePart, "OptionNamePart"},
		{cst.KindQualifiedIdent, "QualifiedIdent"},
		{cst.KindStringLiteral, "StringLiteral"},
		{cst.KindSignedNumber, "SignedNumber"},
		{cst.KindMessageDecl, "MessageDecl"},
		{cst.KindFieldDecl, "FieldDecl"},
		{cst.KindGroupDecl, "GroupDecl"},
		{cst.KindMapType, "MapType"},
		{cst.KindTypeRef, "TypeRef"},
		{cst.KindOneofDecl, "OneofDecl"},
		{cst.KindExtensionsDecl, "ExtensionsDecl"},
		{cst.KindExtensionRange, "ExtensionRange"},
		{cst.KindReservedDecl, "ReservedDecl"},
		{cst.KindReservedRange, "ReservedRange"},
		{cst.KindExtendDecl, "ExtendDecl"},
		{cst.KindEnumDecl, "EnumDecl"},
		{cst.KindEnumValueDecl, "EnumValueDecl"},
		{cst.KindServiceDecl, "ServiceDecl"},
		{cst.KindMethodDecl, "MethodDecl"},
		{cst.KindMethodType, "MethodType"},
		{cst.KindMessageLiteral, "MessageLiteral"},
		{cst.KindMessageField, "MessageField"},
		{cst.KindMessageFieldName, "MessageFieldName"},
		{cst.KindArrayLiteral, "ArrayLiteral"},
		{cst.NodeKind(999), "NodeKind(999)"},
		{cst.NodeKind(65535), "NodeKind(65535)"},
	}
	seen := make(map[string]cst.NodeKind, len(cases))
	for _, tc := range cases {
		got := tc.kind.String()
		if got != tc.want {
			t.Fatalf("NodeKind(%d).String() = %q, want %q", tc.kind, got, tc.want)
		}
		if prev, dup := seen[got]; dup {
			t.Fatalf("duplicate NodeKind.String() %q for %d and %d", got, prev, tc.kind)
		}
		seen[got] = tc.kind
	}
}
