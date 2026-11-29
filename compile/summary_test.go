package compile

import (
	"fmt"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/syntax"
	"pgregory.net/rapid"
)

func TestExtractSummaryStructureAndResilience(t *testing.T) {
	t.Parallel()

	src := []byte(`edition = "2026";
package acme.v1;

import public "acme/common.proto";
import option "acme/opts.proto";

option go_package = "example.com/acme/v1";

export enum Status {
  STATUS_UNSPECIFIED = 0;
  reserved 10 to max;
  reserved S1;
}

export message Order {
  int32 id = 1 [default = 42, json_name = "orderId"];
  map<string, Status> statuses = 2;
  oneof payload {
    string raw = 3;
  }
  extensions 100 to 200;
  reserved 50 to 60;
  reserved old_field;
}

service OrderService {
  rpc Watch(Order) returns (stream Order);
}
`)
	tree := syntax.Parse(src, syntax.Options{File: "acme/order.proto"})
	if tree.HasErrors() {
		t.Fatalf("unexpected parse errors: %v", tree.Diagnostics())
	}
	s := ExtractSummary(tree)
	if s.Path() != "acme/order.proto" || s.Mode() != syntax.ModeEdition2026 || s.Edition() != edition.Edition2026 || !s.HasExplicitHeader() || s.HeaderValue() != "2026" || s.Package() != "acme.v1" {
		t.Fatalf("header summary mismatch: %+v", s)
	}
	imps := s.Imports()
	if len(imps) != 2 || imps[0].Modifier != syntax.ImportPublic || imps[1].Modifier != syntax.ImportOption {
		t.Fatalf("imports summary mismatch: %+v", imps)
	}
	imps[0].Path = "mutated.proto"
	if s.Imports()[0].Path != "acme/common.proto" {
		t.Fatalf("mutating FileSummary.Imports() slice mutated internal FileSummary")
	}
	var nilSummary *FileSummary
	if nilSummary.Path() != "" || nilSummary.Mode() != 0 || nilSummary.Edition() != edition.Unknown || nilSummary.HasExplicitHeader() || nilSummary.HeaderValue() != "" || nilSummary.Package() != "" || nilSummary.Imports() != nil {
		t.Fatalf("nil FileSummary accessors returned non-zero values")
	}
	if len(s.enums) != 1 || s.enums[0].Visibility != syntax.VisibilityExport || len(s.enums[0].ReservedRanges) != 1 || !s.enums[0].ReservedRanges[0].ToMax {
		t.Fatalf("enum summary mismatch: %+v", s.enums)
	}
	if len(s.messages) != 1 || len(s.messages[0].Fields) != 3 || len(s.messages[0].Oneofs) != 1 || len(s.services) != 1 {
		t.Fatalf("message/service summary mismatch: %+v", s)
	}

	// Broken in-editor buffer still yields intact outer summary!
	broken := syntax.Parse([]byte(`syntax = "proto3"; package p; message M { int32 ok = 1; my_pkg. }`), syntax.Options{File: "broken.proto"})
	bs := ExtractSummary(broken)
	if bs.Package() != "p" || len(bs.messages) != 1 || bs.messages[0].Name != "M" || len(bs.messages[0].Fields) == 0 {
		t.Fatalf("broken buffer summary lost declarations: %+v", bs)
	}

	// Verify option-site ownership, extension-range option splitting, oneof index, and cross-kind order all change Fingerprint() & Equal()!
	pairs := [][2]string{
		{
			`syntax = "proto2"; message M1 { option message_set_wire_format = true; extensions 4 to max; } message M2 { extensions 4 to max; }`,
			`syntax = "proto2"; message M1 { extensions 4 to max; } message M2 { option message_set_wire_format = true; extensions 4 to max; }`,
		},
		{
			`syntax = "proto3"; option (x) = 1; message M {}`,
			`syntax = "proto3"; message M { option (x) = 1; }`,
		},
		{
			`syntax = "proto2"; message M { extensions 1 to 10, 20 to 30 [verification = UNVERIFIED]; }`,
			`syntax = "proto2"; message M { extensions 1 to 10; extensions 20 to 30 [verification = UNVERIFIED]; }`,
		},
		{
			`syntax = "proto3"; message M { oneof dup { int32 x = 1; } oneof dup { int32 y = 2; } }`,
			`syntax = "proto3"; message M { oneof dup {} oneof dup { int32 x = 1; int32 y = 2; } }`,
		},
		{
			`syntax = "proto3"; enum Foo { ZERO = 0; } message Foo {}`,
			`syntax = "proto3"; message Foo {} enum Foo { ZERO = 0; }`,
		},
	}
	for i, pair := range pairs {
		sa := ExtractSummary(syntax.Parse([]byte(pair[0]), syntax.Options{File: "cmp.proto"}))
		sb := ExtractSummary(syntax.Parse([]byte(pair[1]), syntax.Options{File: "cmp.proto"}))
		if sa.Equal(sb) || sa.Fingerprint() == sb.Fingerprint() {
			t.Errorf("pair %d produced colliding FileSummary:\n  A: %s\n  B: %s", i, pair[0], pair[1])
		}
	}
}

func TestSummaryTriviaInvarianceRapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		pkg := rapid.StringMatching(`[a-z][a-z0-9]{0,5}`).Draw(rt, "pkg")
		msgName := rapid.StringMatching(`[A-Z][A-Za-z0-9]{0,6}`).Draw(rt, "msg")
		fldName := rapid.StringMatching(`[a-z][a-z0-9_]{0,6}`).Draw(rt, "fld")
		fldNum := rapid.Int32Range(1, 1000).Draw(rt, "num")
		leadSpaces := strings.Repeat(" ", rapid.IntRange(0, 6).Draw(rt, "sp"))
		extraBlank := strings.Repeat("\n", rapid.IntRange(1, 4).Draw(rt, "nl"))
		comment := rapid.StringMatching(`[a-zA-Z0-9 _-]{0,20}`).Draw(rt, "cmt")

		cleanSrc := fmt.Sprintf(
			"syntax = \"proto3\";\npackage %s;\nmessage %s {\n  int32 %s = %d;\n}\n",
			pkg, msgName, fldName, fldNum,
		)
		noisySrc := fmt.Sprintf(
			"// %s\n%ssyntax = 'proto3';%s/* %s */ package %s ;%smessage   %s  {%s  // c\n  int32   %s = %d ;%s}\n",
			comment, leadSpaces, extraBlank, comment, pkg, extraBlank, msgName, extraBlank, fldName, fldNum, extraBlank,
		)

		s1 := ExtractSummary(syntax.Parse([]byte(cleanSrc), syntax.Options{File: "x.proto"}))
		s2 := ExtractSummary(syntax.Parse([]byte(noisySrc), syntax.Options{File: "x.proto"}))
		if !s1.Equal(s2) || s1.Fingerprint() != s2.Fingerprint() {
			rt.Fatalf("trivia-only perturbation changed FileSummary:\nclean=%x\nnoisy=%x", s1.Fingerprint(), s2.Fingerprint())
		}

		diffSrc := fmt.Sprintf(
			"syntax = \"proto3\";\npackage %s;\nmessage %s {\n  int32 %s = %d;\n}\n",
			pkg, msgName, fldName, fldNum+1,
		)
		s3 := ExtractSummary(syntax.Parse([]byte(diffSrc), syntax.Options{File: "x.proto"}))
		if s1.Fingerprint() == s3.Fingerprint() {
			rt.Fatalf("structural field-number change produced identical Fingerprint()")
		}
	})
}

func TestFileSummaryEnumAndServiceStubEquality(t *testing.T) {
	t.Parallel()

	base := `edition = "2024";
package acme.v1;
export enum Status {
  option allow_alias = true;
  reserved 10 to 20;
  reserved OLD_STATUS;
  STATUS_UNSPECIFIED = 0;
  STATUS_ACTIVE = 1;
}
export message Holder {
  local enum NestedKind {
    NESTED_ZERO = 0;
  }
}
service Greeter {
  option deprecated = true;
  rpc Call(Holder) returns (stream Holder);
}
`
	triviaVariant := `// leading comment
edition = "2024";

package acme.v1;

/* doc */
export enum Status {
  option allow_alias = true; // inline
  reserved 10 to 20;
  reserved OLD_STATUS;
  STATUS_UNSPECIFIED = 0;
  STATUS_ACTIVE = 1;
}

export message Holder {
  local enum NestedKind { NESTED_ZERO = 0; }
}

service Greeter {
  option deprecated = true;
  rpc Call ( Holder ) returns ( stream Holder ) ;
}
`
	sBase := ExtractSummary(syntax.Parse([]byte(base), syntax.Options{File: "svc.proto"}))
	sTrivia := ExtractSummary(syntax.Parse([]byte(triviaVariant), syntax.Options{File: "svc.proto"}))
	if !sBase.Equal(sTrivia) || sBase.Fingerprint() != sTrivia.Fingerprint() {
		t.Fatalf("trivia edit broke enum/service FileSummary.Equal")
	}

	mutations := []string{
		strings.Replace(base, "export enum Status", "local enum Status", 1),
		strings.Replace(base, "STATUS_ACTIVE = 1;", "STATUS_ACTIVE = 2;", 1),
		strings.Replace(base, "reserved OLD_STATUS;", "reserved OTHER_STATUS;", 1),
		strings.Replace(base, "NESTED_ZERO = 0;", "NESTED_ONE = 0;", 1),
		strings.Replace(base, "service Greeter", "service OtherGreeter", 1),
		strings.Replace(base, "option deprecated = true;", "", 1),
		strings.Replace(base, "returns (stream Holder)", "returns (Holder)", 1),
	}
	for i, mut := range mutations {
		sMut := ExtractSummary(syntax.Parse([]byte(mut), syntax.Options{File: "svc.proto"}))
		if sBase.Equal(sMut) || sBase.Fingerprint() == sMut.Fingerprint() {
			t.Fatalf("mutation %d failed to invalidate FileSummary.Equal:\n%s", i, mut)
		}
	}
}
