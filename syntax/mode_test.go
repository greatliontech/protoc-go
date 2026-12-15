package syntax_test

import (
	"testing"

	"github.com/greatliontech/protoc-go/syntax"
)

func TestSyntaxModePredicatesAndEditionNames(t *testing.T) {
	cases := []struct {
		mode    syntax.SyntaxMode
		str     string
		edName  string
		proto2  bool
		proto3  bool
		edition bool
		ed2024  bool
		support bool
	}{
		{syntax.ModeImplicitProto2, "proto2(implicit)", "", true, false, false, false, true},
		{syntax.ModeProto2, "proto2", "PROTO2", true, false, false, false, true},
		{syntax.ModeProto3, "proto3", "PROTO3", false, true, false, false, true},
		{syntax.ModeEdition1TestOnly, "edition:1_TEST_ONLY", "1_TEST_ONLY", false, false, true, false, false},
		{syntax.ModeEdition2TestOnly, "edition:2_TEST_ONLY", "2_TEST_ONLY", false, false, true, false, false},
		{syntax.ModeEditionLegacy, "edition:LEGACY", "LEGACY", false, false, true, false, false},
		{syntax.ModeEdition2023, "edition:2023", "2023", false, false, true, false, true},
		{syntax.ModeEdition2024, "edition:2024", "2024", false, false, true, true, true},
		{syntax.ModeEdition2026, "edition:2026", "2026", false, false, true, true, true},
		{syntax.ModeEditionUnstable, "edition:UNSTABLE", "UNSTABLE", false, false, true, true, false},
		{syntax.ModeEdition99997TestOnly, "edition:99997_TEST_ONLY", "99997_TEST_ONLY", false, false, true, true, false},
		{syntax.ModeEdition99998TestOnly, "edition:99998_TEST_ONLY", "99998_TEST_ONLY", false, false, true, true, false},
		{syntax.ModeEdition99999TestOnly, "edition:99999_TEST_ONLY", "99999_TEST_ONLY", false, false, true, true, false},
		{syntax.ModeEditionMax, "edition:MAX", "MAX", false, false, true, true, false},
		{syntax.SyntaxMode(4242), "SyntaxMode(4242)", "", false, false, true, true, false},
	}

	for _, tc := range cases {
		if tc.mode.String() != tc.str {
			t.Fatalf("%d.String() = %q, want %q", tc.mode, tc.mode.String(), tc.str)
		}
		if tc.mode.EditionName() != tc.edName {
			t.Fatalf("%v.EditionName() = %q, want %q", tc.mode, tc.mode.EditionName(), tc.edName)
		}
		if tc.mode.IsProto2() != tc.proto2 {
			t.Fatalf("%v.IsProto2() = %v, want %v", tc.mode, tc.mode.IsProto2(), tc.proto2)
		}
		if tc.mode.IsProto3() != tc.proto3 {
			t.Fatalf("%v.IsProto3() = %v, want %v", tc.mode, tc.mode.IsProto3(), tc.proto3)
		}
		if tc.mode.IsEdition() != tc.edition {
			t.Fatalf("%v.IsEdition() = %v, want %v", tc.mode, tc.mode.IsEdition(), tc.edition)
		}
		if tc.mode.AtLeastEdition2024() != tc.ed2024 {
			t.Fatalf("%v.AtLeastEdition2024() = %v, want %v", tc.mode, tc.mode.AtLeastEdition2024(), tc.ed2024)
		}
		if tc.mode.IsSupported() != tc.support {
			t.Fatalf("%v.IsSupported() = %v, want %v", tc.mode, tc.mode.IsSupported(), tc.support)
		}
		if tc.mode.IsEdition() && tc.edName != "" {
			got, ok := syntax.ParseEditionName(tc.edName)
			if !ok || got != tc.mode {
				t.Fatalf("ParseEditionName(%q) = (%v, %v), want (%v, true)", tc.edName, got, ok, tc.mode)
			}
		}
	}

	for _, rejected := range []string{"", "UNKNOWN", "PROTO2", "PROTO3", "proto3", "2025", "9999"} {
		if m, ok := syntax.ParseEditionName(rejected); ok {
			t.Fatalf("ParseEditionName(%q) unexpectedly succeeded with %v", rejected, m)
		}
	}
}

func TestEnumsScalarsAndIdentValidation(t *testing.T) {
	if syntax.VisibilityUnset.String() != "" ||
		syntax.VisibilityLocal.String() != "local" ||
		syntax.VisibilityExport.String() != "export" ||
		syntax.VisibilityKind(9).String() != "VisibilityKind(9)" {
		t.Fatal("VisibilityKind.String mismatch")
	}

	if syntax.LabelNone.String() != "" ||
		syntax.LabelOptional.String() != "optional" ||
		syntax.LabelRequired.String() != "required" ||
		syntax.LabelRepeated.String() != "repeated" ||
		syntax.FieldLabel(9).String() != "FieldLabel(9)" {
		t.Fatal("FieldLabel.String mismatch")
	}

	if syntax.ImportNone.String() != "" ||
		syntax.ImportPublic.String() != "public" ||
		syntax.ImportWeak.String() != "weak" ||
		syntax.ImportOption.String() != "option" ||
		syntax.ImportModifier(9).String() != "ImportModifier(9)" {
		t.Fatal("ImportModifier.String mismatch")
	}

	scalars := []syntax.ScalarType{
		syntax.ScalarDouble, syntax.ScalarFloat, syntax.ScalarInt64, syntax.ScalarUint64,
		syntax.ScalarInt32, syntax.ScalarFixed64, syntax.ScalarFixed32, syntax.ScalarBool,
		syntax.ScalarString, syntax.ScalarGroup, syntax.ScalarBytes, syntax.ScalarUint32,
		syntax.ScalarSfixed32, syntax.ScalarSfixed64, syntax.ScalarSint32, syntax.ScalarSint64,
	}
	for _, sc := range scalars {
		kw := sc.String()
		got, ok := syntax.LookupScalar(kw)
		if !ok || got != sc {
			t.Fatalf("LookupScalar(%q) = (%v, %v), want (%v, true)", kw, got, ok, sc)
		}
	}
	if syntax.ScalarNone.String() != "" || syntax.ScalarType(99).String() != "ScalarType(99)" {
		t.Fatal("ScalarType fallback String mismatch")
	}
	if _, ok := syntax.LookupScalar("varint32"); ok {
		t.Fatal("varint32 must not be a scalar keyword outside UNSTABLE")
	}

	// Verify UNSTABLE remappings and replacements.
	if sc, _, ok := syntax.LookupScalarForMode("int32", syntax.ModeEditionUnstable); !ok || sc != syntax.ScalarSfixed32 {
		t.Fatalf("UNSTABLE int32 = %v, %v", sc, ok)
	}
	if sc, _, ok := syntax.LookupScalarForMode("varint32", syntax.ModeEditionUnstable); !ok || sc != syntax.ScalarInt32 {
		t.Fatalf("UNSTABLE varint32 = %v, %v", sc, ok)
	}
	if sc, repl, ok := syntax.LookupScalarForMode("sint64", syntax.ModeEditionUnstable); ok || sc != syntax.ScalarNone || repl != "zigzag64" {
		t.Fatalf("UNSTABLE sint64 = (%v, %q, %v)", sc, repl, ok)
	}

	// Verify ScalarTypeNames, MapKeyScalarTypeNames, IsScalarTypeName, IsMapKeyScalarTypeName, and IsMapKey.
	allScalars := syntax.ScalarTypeNames()
	mapScalars := syntax.MapKeyScalarTypeNames()
	if len(allScalars) != 15 || len(mapScalars) != 12 {
		t.Fatalf("scalar counts = (%d, %d), want (15, 12)", len(allScalars), len(mapScalars))
	}
	if syntax.IsScalarTypeName("group") || syntax.IsMapKeyScalarTypeName("bytes") || syntax.IsMapKeyScalarTypeName("double") || syntax.ScalarFloat.IsMapKey() {
		t.Fatal("unexpected scalar/map-key classification on group/bytes/double/float")
	}
	for _, name := range allScalars {
		if !syntax.IsScalarTypeName(name) {
			t.Fatalf("IsScalarTypeName(%q) = false, want true", name)
		}
	}
	for _, name := range mapScalars {
		if !syntax.IsMapKeyScalarTypeName(name) {
			t.Fatalf("IsMapKeyScalarTypeName(%q) = false, want true", name)
		}
	}

	// Verify ParseSignedInt32Element across positive, negative, boundary, hex, and malformed CST elements.
	tree := syntax.Parse([]byte(`syntax = "proto3";
enum E {
  Z = 0;
  MAX = 2147483647;
  MIN = -2147483648;
  HEX = -0x10;
  OVER_POS = 2147483648;
  OVER_NEG = -2147483649;
  BAD_HEX = 0x;
  NO_LIT = -;
}
`), syntax.Options{})
	wantNums := map[string]struct {
		val int32
		ok  bool
	}{
		"Z":        {0, true},
		"MAX":      {2147483647, true},
		"MIN":      {-2147483648, true},
		"HEX":      {-16, true},
		"OVER_POS": {0, false},
		"OVER_NEG": {0, false},
		"BAD_HEX":  {0, false},
		"NO_LIT":   {0, false},
	}
	seen := 0
	for ed := range tree.View().Enums() {
		for ev := range ed.Values() {
			nm, _ := ev.NameToken()
			el, hasEl := ev.NumberElement()
			if !hasEl {
				t.Fatalf("missing NumberElement for %s", nm.Text())
			}
			got, ok := syntax.ParseSignedInt32Element(el)
			want := wantNums[nm.Text()]
			if ok != want.ok || got != want.val {
				t.Fatalf("ParseSignedInt32Element(%s) = (%d, %v), want (%d, %v)", nm.Text(), got, ok, want.val, want.ok)
			}
			seen++
		}
	}
	if seen != len(wantNums) {
		t.Fatalf("checked %d enum values, want %d", seen, len(wantNums))
	}

	tree64 := syntax.Parse([]byte(`syntax = "proto2";
message M {
  optional int64 a = 1 [default = 9223372036854775807];
  optional int64 b = 2 [default = -9223372036854775808];
  optional int64 c = 3 [default = 9223372036854775808];
  optional int64 d = 4 [default = -9223372036854775809];
}
`), syntax.Options{})
	want64 := map[string]struct {
		val int64
		ok  bool
	}{
		"a": {9223372036854775807, true},
		"b": {-9223372036854775808, true},
		"c": {0, false},
		"d": {0, false},
	}
	for md := range tree64.View().Messages() {
		for fd := range md.Fields() {
			nm, _ := fd.NameToken()
			opts, _ := fd.Options()
			for oa := range opts.Entries() {
				el, _ := oa.ValueElement()
				got, ok := syntax.ParseSignedInt64Element(el)
				w := want64[nm.Text()]
				if ok != w.ok || got != w.val {
					t.Fatalf("ParseSignedInt64Element(%s) = (%d, %v), want (%d, %v)", nm.Text(), got, ok, w.val, w.ok)
				}
			}
		}
	}
}
