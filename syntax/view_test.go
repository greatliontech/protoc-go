package syntax_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/syntax"
)

func TestZeroCopyTypedViewsEndToEnd(t *testing.T) {
	src := []byte(`edition = "2024";

package acme.v1;

import public "a.proto";
import option "b.proto";

option (acme.v1.file_opt).sub = {
  items: [1, -2, "hi" "there"],
  nested < flag: true >
  [type.googleapis.com/acme.v1.Payload] { id: 7 };
};

;

export message Order {
  reserved 10 to max;
  reserved foo, bar;
  extensions 100, 200 to 250 [(ext_opt) = true];

  repeated .acme.v1.Item items = 1 [json_name = "orderItems"];
  map<string, int64> labels = 2;

  oneof choice {
    option (oneof_opt) = "ok";
    string code = 3;
  }
}

local enum Status {
  STATUS_UNSPECIFIED = 0;
  STATUS_NEGATIVE = -1 [(val_opt) = 42];
  reserved -5 to -2, 100 to max;
  reserved OLD_VAL;
}

extend .google.protobuf.MessageOptions {
  string tag = 50001;
}

service OrderService {
  option (svc_opt) = 1;
  rpc Watch(stream .acme.v1.Order) returns (Order) {
    ;
    option idempotency_level = NO_SIDE_EFFECTS;
  }
  rpc Ping(Order) returns (stream Order);
}
`)

	tree := syntax.Parse(src, syntax.Options{File: "order.proto"})
	if tree.HasErrors() {
		t.Fatalf("unexpected diagnostics: %v", tree.Diagnostics())
	}
	if tree.Mode() != syntax.ModeEdition2024 {
		t.Fatalf("Mode() = %v, want ModeEdition2024", tree.Mode())
	}

	f := tree.View()
	if f.IsZero() || f.Node().Kind() != cst.KindFile {
		t.Fatal("File view invalid")
	}
	if _, ok := f.Syntax(); ok {
		t.Fatal("expected no SyntaxDecl in edition file")
	}
	ed, ok := f.Edition()
	if !ok || ed.IsZero() {
		t.Fatal("expected EditionDecl")
	}
	if kw, ok := ed.Keyword(); !ok || kw.Text() != "edition" {
		t.Fatalf("EditionDecl.Keyword = %v", kw)
	}
	if eq, ok := ed.Equals(); !ok || eq.Text() != "=" {
		t.Fatalf("EditionDecl.Equals = %v", eq)
	}
	if semi, ok := ed.Semicolon(); !ok || semi.Text() != ";" {
		t.Fatalf("EditionDecl.Semicolon = %v", semi)
	}
	if uq, ok := ed.Unquoted(); !ok || uq != "2024" {
		t.Fatalf("EditionDecl.Unquoted = %q, %v", uq, ok)
	}

	var pkgs []string
	for pkg := range f.Packages() {
		nm, ok := pkg.Name()
		if !ok || nm.IsRootQualified() {
			t.Fatalf("unexpected package Name: %+v", nm)
		}
		var segs []string
		for s := range nm.Segments() {
			segs = append(segs, s.Text())
		}
		if !slices.Equal(segs, []string{"acme", "v1"}) {
			t.Fatalf("package segments = %v", segs)
		}
		pkgs = append(pkgs, nm.Text())
	}
	if !slices.Equal(pkgs, []string{"acme.v1"}) {
		t.Fatalf("packages = %v", pkgs)
	}

	var imps []syntax.ImportModifier
	var impPaths []string
	for imp := range f.Imports() {
		imps = append(imps, imp.Modifier())
		p, _ := imp.UnquotedPath()
		impPaths = append(impPaths, p)
	}
	if !slices.Equal(imps, []syntax.ImportModifier{syntax.ImportPublic, syntax.ImportOption}) {
		t.Fatalf("import modifiers = %v", imps)
	}
	if !slices.Equal(impPaths, []string{"a.proto", "b.proto"}) {
		t.Fatalf("import paths = %v", impPaths)
	}

	// File OptionDecl & MessageLiteral views.
	var fileOpts []syntax.OptionDecl
	for opt := range f.Options() {
		fileOpts = append(fileOpts, opt)
	}
	if len(fileOpts) != 1 {
		t.Fatalf("len(fileOpts) = %d, want 1", len(fileOpts))
	}
	optName, _ := fileOpts[0].Name()
	if optName.Canonical() != "(acme.v1.file_opt).sub" {
		t.Fatalf("OptionName.Canonical() = %q", optName.Canonical())
	}
	valEl, ok := fileOpts[0].ValueElement()
	if !ok || !valEl.IsNode() {
		t.Fatal("expected MessageLiteral ValueElement")
	}
	valNode, _ := valEl.AsNode()
	msgLit, ok := syntax.CastMessageLiteral(valNode)
	if !ok || msgLit.IsAngleBracketed() {
		t.Fatalf("expected brace MessageLiteral: %+v", msgLit)
	}
	var mfViews []syntax.MessageField
	for mf := range msgLit.Fields() {
		mfViews = append(mfViews, mf)
	}
	if len(mfViews) != 3 {
		t.Fatalf("len(mfViews) = %d, want 3", len(mfViews))
	}
	// Field 0: `items: [1, -2, "hi" "there"],`
	arrNode, _ := mustValueNode(t, mfViews[0])
	arrView, ok := syntax.CastArrayLiteral(arrNode)
	if !ok {
		t.Fatal("expected ArrayLiteral")
	}
	var arrCount int
	for el := range arrView.Elements() {
		arrCount++
		if nd, ok := el.AsNode(); ok {
			if sn, ok := syntax.CastSignedNumber(nd); ok {
				minus, hasMinus := sn.Minus()
				lit, hasLit := sn.Literal()
				if !hasMinus || minus.Text() != "-" || !hasLit || lit.Text() != "2" {
					t.Fatalf("unexpected SignedNumber: %v %v", minus, lit)
				}
			}
			if sl, ok := syntax.CastStringLiteral(nd); ok {
				s, _ := sl.Unescaped()
				if s != "hithere" {
					t.Fatalf("concatenated string = %q, want \"hithere\"", s)
				}
			}
		}
	}
	if arrCount != 3 {
		t.Fatalf("arrCount = %d, want 3", arrCount)
	}
	if sep, ok := mfViews[0].Separator(); !ok || sep.Text() != "," {
		t.Fatalf("mfViews[0].Separator = %v", sep)
	}

	// Field 1: `nested < flag: true >`
	nestNode, _ := mustValueNode(t, mfViews[1])
	nestLit, ok := syntax.CastMessageLiteral(nestNode)
	if !ok || !nestLit.IsAngleBracketed() {
		t.Fatal("expected angle-bracketed MessageLiteral")
	}

	// Field 2: `[type.googleapis.com/acme.v1.Payload] { id: 7 };`
	anyName, _ := mfViews[2].Name()
	if !anyName.IsBracketed() {
		t.Fatal("expected bracketed Any MessageFieldName")
	}
	urlPrefix, fullType := anyName.SplitBracketed()
	if urlPrefix != "type.googleapis.com/" || fullType != "acme.v1.Payload" {
		t.Fatalf("SplitBracketed = (%q, %q)", urlPrefix, fullType)
	}

	// Message Order views.
	var msgs []syntax.MessageDecl
	for m := range f.Messages() {
		msgs = append(msgs, m)
	}
	if len(msgs) != 1 || msgs[0].Visibility() != syntax.VisibilityExport {
		t.Fatalf("MessageDecl visibility = %v", msgs[0].Visibility())
	}
	msgName, _ := msgs[0].NameToken()
	if msgName.Text() != "Order" {
		t.Fatalf("MessageDecl name = %q", msgName.Text())
	}

	for ch := range msgs[0].Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindExtensionsDecl:
			ext, _ := syntax.CastExtensionsDecl(ch)
			var maxFlags []bool
			for r := range ext.Ranges() {
				maxFlags = append(maxFlags, r.IsMax())
			}
			if !slices.Equal(maxFlags, []bool{false, false}) {
				t.Fatalf("extension maxFlags = %v", maxFlags)
			}
			co, ok := ext.Options()
			if !ok {
				t.Fatal("expected compact options on extensions")
			}
			for entry := range co.Entries() {
				nm, _ := entry.Name()
				if nm.Canonical() != "(ext_opt)" {
					t.Fatalf("ext option canonical = %q", nm.Canonical())
				}
			}

		case cst.KindFieldDecl:
			fd, _ := syntax.CastFieldDecl(ch)
			fn, _ := fd.NameToken()
			if fn.Text() == "items" {
				if fd.Label() != syntax.LabelRepeated {
					t.Fatalf("items label = %v", fd.Label())
				}
				tr, _ := fd.TypeRef()
				q, ok := tr.Qualified()
				if !ok || !q.IsRootQualified() || tr.Text() != ".acme.v1.Item" {
					t.Fatalf("items TypeRef = %q", tr.Text())
				}
			} else if fn.Text() == "labels" {
				mt, ok := fd.MapType()
				if !ok {
					t.Fatal("expected MapType on labels")
				}
				kt, _ := mt.KeyType()
				vt, _ := mt.ValueType()
				ksc, _ := kt.Scalar(tree.Mode())
				vsc, _ := vt.Scalar(tree.Mode())
				if ksc != syntax.ScalarString || vsc != syntax.ScalarInt64 {
					t.Fatalf("map key/val = %v, %v", ksc, vsc)
				}
			}

		case cst.KindOneofDecl:
			od, _ := syntax.CastOneofDecl(ch)
			on, _ := od.NameToken()
			if on.Text() != "choice" {
				t.Fatalf("oneof name = %q", on.Text())
			}
		}
	}

	// Enum Status views.
	for en := range f.Enums() {
		if en.Visibility() != syntax.VisibilityLocal {
			t.Fatalf("Enum visibility = %v", en.Visibility())
		}
		var valNames []string
		for ev := range en.Values() {
			nt, _ := ev.NameToken()
			valNames = append(valNames, nt.Text())
		}
		if !slices.Equal(valNames, []string{"STATUS_UNSPECIFIED", "STATUS_NEGATIVE"}) {
			t.Fatalf("enum values = %v", valNames)
		}
	}

	// Service & Method views.
	for svc := range f.Services() {
		var methods []syntax.MethodDecl
		for m := range svc.Methods() {
			methods = append(methods, m)
		}
		if len(methods) != 2 {
			t.Fatalf("len(methods) = %d", len(methods))
		}
		in0, _ := methods[0].Input()
		out0, _ := methods[0].Output()
		if !in0.IsStreaming() || out0.IsStreaming() {
			t.Fatal("Watch streaming flags mismatch")
		}
		in1, _ := methods[1].Input()
		out1, _ := methods[1].Output()
		if in1.IsStreaming() || !out1.IsStreaming() {
			t.Fatal("Ping streaming flags mismatch")
		}
	}

	// Exercise symmetric container iterators on MessageDecl, OneofDecl, EnumDecl,
	// ExtendDecl, ServiceDecl, and MethodDecl.
	if len(slices.Collect(msgs[0].Reserveds())) != 2 {
		t.Fatalf("MessageDecl.Reserveds count = %d, want 2", len(slices.Collect(msgs[0].Reserveds())))
	}
	if len(slices.Collect(msgs[0].Extensions())) != 1 {
		t.Fatalf("MessageDecl.Extensions count = %d, want 1", len(slices.Collect(msgs[0].Extensions())))
	}
	if len(slices.Collect(msgs[0].Fields())) != 2 {
		t.Fatalf("MessageDecl.Fields count = %d, want 2", len(slices.Collect(msgs[0].Fields())))
	}
	oneofs := slices.Collect(msgs[0].Oneofs())
	if len(oneofs) != 1 || len(slices.Collect(oneofs[0].Options())) != 1 || len(slices.Collect(oneofs[0].Fields())) != 1 {
		t.Fatalf("OneofDecl iterators mismatch")
	}
	for en := range f.Enums() {
		if len(slices.Collect(en.Reserveds())) != 2 {
			t.Fatalf("EnumDecl.Reserveds count = %d, want 2", len(slices.Collect(en.Reserveds())))
		}
	}
	for ext := range f.Extends() {
		if len(slices.Collect(ext.Fields())) != 1 {
			t.Fatalf("ExtendDecl.Fields count = %d, want 1", len(slices.Collect(ext.Fields())))
		}
	}
	for svc := range f.Services() {
		if len(slices.Collect(svc.Options())) != 1 {
			t.Fatalf("ServiceDecl.Options count = %d, want 1", len(slices.Collect(svc.Options())))
		}
		methods := slices.Collect(svc.Methods())
		if len(slices.Collect(methods[0].Options())) != 1 {
			t.Fatalf("MethodDecl.Options count = %d, want 1", len(slices.Collect(methods[0].Options())))
		}
	}
}

func TestGroupAndProto2Views(t *testing.T) {
	src := []byte(`syntax = "proto2";
message Outer {
  option (msg_opt) = true;
  optional group SearchResult = 1 [deprecated = true] {
    option (grp_body_opt) = 1;
    required string url = 2;
    optional group NestedGrp = 3 {}
    oneof sub_choice {
      group ChoiceGrp = 4 {}
    }
    message GrpMsg {}
    enum GrpEnum {
      option (enum_opt) = 1;
      ZERO = 0;
    }
    extend Outer {
      optional int32 ext_f = 100;
    }
    extensions 100 to 199;
    reserved 500 to 510;
  }
  message InnerMsg {}
  enum InnerEnum {
    option (inner_enum_opt) = 2;
    A = 0;
  }
  extend Outer {
    optional group ExtGrp = 101 {}
  }
  extensions 100 to 110;
  reserved "old_field", "another";
}
`)
	tree := syntax.Parse(src, syntax.DefaultOptions())
	if tree.HasErrors() {
		t.Fatalf("unexpected errors: %v", tree.Diagnostics())
	}
	syn, ok := tree.View().Syntax()
	if !ok {
		t.Fatal("expected SyntaxDecl")
	}
	if v, _ := syn.Unquoted(); v != "proto2" {
		t.Fatalf("SyntaxDecl.Unquoted() = %q", v)
	}
	for msg := range tree.View().Messages() {
		if len(slices.Collect(msg.Options())) != 1 ||
			len(slices.Collect(msg.Groups())) != 1 ||
			len(slices.Collect(msg.Messages())) != 1 ||
			len(slices.Collect(msg.Enums())) != 1 ||
			len(slices.Collect(msg.Extends())) != 1 {
			t.Fatal("MessageDecl container iterators mismatch")
		}
		innerEnum := slices.Collect(msg.Enums())[0]
		if len(slices.Collect(innerEnum.Options())) != 1 {
			t.Fatal("EnumDecl.Options mismatch")
		}
		innerExt := slices.Collect(msg.Extends())[0]
		if len(slices.Collect(innerExt.Groups())) != 1 {
			t.Fatal("ExtendDecl.Groups mismatch")
		}

		grp := slices.Collect(msg.Groups())[0]
		if grp.Label() != syntax.LabelOptional {
			t.Fatalf("GroupDecl.Label() = %v", grp.Label())
		}
		nt, _ := grp.NameToken()
		tt, _ := grp.TagToken()
		if nt.Text() != "SearchResult" || tt.Text() != "1" {
			t.Fatalf("GroupDecl name=%q tag=%q", nt.Text(), tt.Text())
		}
		if len(slices.Collect(grp.BodyOptions())) != 1 ||
			len(slices.Collect(grp.Fields())) != 1 ||
			len(slices.Collect(grp.Groups())) != 1 ||
			len(slices.Collect(grp.Oneofs())) != 1 ||
			len(slices.Collect(grp.Messages())) != 1 ||
			len(slices.Collect(grp.Enums())) != 1 ||
			len(slices.Collect(grp.Extends())) != 1 ||
			len(slices.Collect(grp.Extensions())) != 1 ||
			len(slices.Collect(grp.Reserveds())) != 1 {
			t.Fatal("GroupDecl body iterators mismatch")
		}
		grpOneof := slices.Collect(grp.Oneofs())[0]
		if len(slices.Collect(grpOneof.Groups())) != 1 {
			t.Fatal("OneofDecl.Groups mismatch")
		}

		res := slices.Collect(msg.Reserveds())[0]
		var names []string
		for sl := range res.StringNames() {
			s, _ := sl.Unescaped()
			names = append(names, s)
		}
		if !slices.Equal(names, []string{"old_field", "another"}) {
			t.Fatalf("reserved string names = %v", names)
		}
	}

	// Exercise partial recovery views (`package ;`, `extend . {`, `[foo "bad" bar]: 1`).
	partialProto := syntax.Parse([]byte("syntax = \"proto3\";\npackage ;\nextend . {\n  int32 x = 1;\n}\n"), syntax.DefaultOptions())
	if len(slices.Collect(partialProto.View().Packages())) != 1 {
		t.Fatal("expected partial PackageDecl on `package ;`")
	}
	partialExt := slices.Collect(partialProto.View().Extends())[0]
	extRef, ok := partialExt.Extendee()
	if !ok || extRef.Text() != "." {
		t.Fatalf("expected partial root-qualified TypeRef \".\" on `extend . {`, got %q (%v)", extRef.Text(), ok)
	}
	partialAgg := syntax.ParseAggregate([]byte(`[foo "bad" bar]: 1`), syntax.DefaultOptions())
	for mf := range partialAgg.View().MessageFields() {
		nm, _ := mf.Name()
		if nm.BracketedText() != "foo" {
			t.Fatalf("BracketedText() after error recovery = %q, want \"foo\"", nm.BracketedText())
		}
	}
}

func TestCastMismatchReturnsFalse(t *testing.T) {
	tree := syntax.Parse([]byte(`syntax = "proto3"; ;`), syntax.DefaultOptions())
	root := tree.Root()
	if _, ok := syntax.CastMessageDecl(root); ok {
		t.Fatal("CastMessageDecl(KindFile) returned true")
	}
	emptyNode, ok := root.FirstChildNode(cst.KindEmptyDecl)
	if !ok {
		t.Fatal("expected EmptyDecl")
	}
	ed, ok := syntax.CastEmptyDecl(emptyNode)
	if !ok || ed.IsZero() {
		t.Fatal("CastEmptyDecl failed")
	}
	if semi, ok := ed.Semicolon(); !ok || semi.Text() != ";" {
		t.Fatal("EmptyDecl.Semicolon failed")
	}

	// Regression: recovered ArrayLiteral and CompactOptions wrap skipped interior
	// tokens in KindError and return the outer closing ']' from RBrack()!
	recAgg := syntax.ParseAggregate([]byte("nums: [1; [2, 3], 4]"), syntax.DefaultOptions())
	for mf := range recAgg.View().MessageFields() {
		vel, _ := mf.ValueElement()
		vnd, _ := vel.AsNode()
		arr, _ := syntax.CastArrayLiteral(vnd)
		rb, ok := arr.RBrack()
		if !ok || rb.Span().Start != len("nums: [1; [2, 3], 4]")-1 {
			t.Fatalf("ArrayLiteral.RBrack() = %v, want outer ']'", rb.Span())
		}
		elems := slices.Collect(arr.Elements())
		if len(elems) != 1 {
			t.Fatalf("ArrayLiteral.Elements() after recovery = %d, want 1 valid prefix element", len(elems))
		}
	}
	recOptSrc := `syntax = "proto3"; message M { int32 x = 1 [bad = [1, 2], ok = 3]; }`
	recOpt := syntax.Parse([]byte(recOptSrc), syntax.DefaultOptions())
	for m := range recOpt.View().Messages() {
		for fd := range m.Fields() {
			co, ok := fd.Options()
			if !ok {
				t.Fatal("expected CompactOptions")
			}
			rb, ok := co.RBrack()
			if !ok || rb.Span().Start != strings.LastIndexByte(recOptSrc, ']') {
				t.Fatalf("CompactOptions.RBrack() = %v, want outer ']'", rb.Span())
			}
		}
	}

	// Regression: ValueElement preserves single-token '-' on unresolved user-type
	// default options while skipping leading '-' before '{...}' option aggregates.
	defMinusTree := syntax.Parse([]byte(`syntax = "proto2";
option (agg) = -{ a: 1 };
message M {
  optional MyEnum x = 1 [default = -];
}
`), syntax.DefaultOptions())
	if defMinusTree.HasErrors() || defMinusTree.IsAggregate() {
		t.Fatalf("unexpected errors or IsAggregate on defMinusTree: %v", defMinusTree.Diagnostics())
	}
	for opt := range defMinusTree.View().Options() {
		vel, ok := opt.ValueElement()
		if !ok {
			t.Fatal("expected ValueElement on option (agg) = -{ a: 1 }")
		}
		if nd, ok := vel.AsNode(); !ok || nd.Kind() != cst.KindMessageLiteral {
			t.Fatalf("option (agg) ValueElement = %v, want KindMessageLiteral", vel)
		}
	}
	for m := range defMinusTree.View().Messages() {
		for fd := range m.Fields() {
			co, _ := fd.Options()
			entries := slices.Collect(co.Entries())
			vel, ok := entries[0].ValueElement()
			if !ok {
				t.Fatal("expected ValueElement on [default = -]")
			}
			if tok, ok := vel.AsToken(); !ok || tok.Text() != "-" {
				t.Fatalf("[default = -] ValueElement = %v, want '-' token", vel)
			}
		}
	}
}

func mustValueNode(t *testing.T, mf syntax.MessageField) (cst.Node, bool) {
	t.Helper()
	el, ok := mf.ValueElement()
	if !ok {
		t.Fatal("missing MessageField.ValueElement")
	}
	return el.AsNode()
}
