package compile

import (
	"fmt"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
	"google.golang.org/protobuf/reflect/protoreflect"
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
		{
			`syntax = "proto2"; message M { oneof pick { group G = 1 { optional int32 a = 1; } } }`,
			`syntax = "proto2"; message M { oneof pick {} optional group G = 1 { optional int32 a = 1; } }`,
		},
		{
			`syntax = "proto2"; message M { oneof pick { option (o) = 1; int32 a = 1; } }`,
			`syntax = "proto2"; message M { oneof pick { option (o) = 2; int32 a = 1; } }`,
		},
		{
			`syntax = "proto2"; message M { extensions 10 to 20; } extend M { optional group ExtG = 10 { optional int32 a = 1; } }`,
			`syntax = "proto2"; message M { extensions 10 to 20; } extend M { optional group ExtG = 11 { optional int32 a = 1; } }`,
		},
	}
	for i, pair := range pairs {
		sa := ExtractSummary(syntax.Parse([]byte(pair[0]), syntax.Options{File: "cmp.proto"}))
		sb := ExtractSummary(syntax.Parse([]byte(pair[1]), syntax.Options{File: "cmp.proto"}))
		if sa.Equal(sb) || sa.Fingerprint() == sb.Fingerprint() {
			t.Errorf("pair %d produced colliding FileSummary:\n  A: %s\n  B: %s", i, pair[0], pair[1])
		}
	}

	oneofGrpSummary := ExtractSummary(syntax.Parse([]byte(
		`syntax = "proto2"; message M { oneof pick { option (o) = 1; group G = 1 { optional int32 a = 1; } } }`,
	), syntax.Options{File: "oneof_grp.proto"}))
	if len(oneofGrpSummary.messages) != 1 || len(oneofGrpSummary.messages[0].Fields) != 1 || len(oneofGrpSummary.messages[0].Oneofs) != 1 {
		t.Fatalf("unexpected oneof group summary shape: %+v", oneofGrpSummary)
	}
	ogFld := oneofGrpSummary.messages[0].Fields[0]
	if ogFld.OneofIndex != 0 || ogFld.OneofName != "pick" || ogFld.Label != syntax.LabelOptional {
		t.Fatalf("oneof group field stub = %+v, want OneofIndex=0 OneofName=pick Label=LabelOptional", ogFld)
	}
	if !oneofGrpSummary.messages[0].Oneofs[0].HasOptions {
		t.Fatalf("oneof stub HasOptions = false, want true")
	}
}

func TestExtractSummaryPackageRecoveryParity(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		src     string
		wantPkg string
	}{
		{
			name:    "trailing_dot_recovery",
			src:     "syntax = \"proto3\";\npackage acme.v1.\nmessage Item {}\n",
			wantPkg: "acme.v1",
		},
		{
			name:    "nameless_first_duplicate_package",
			src:     "syntax = \"proto3\";\npackage ;\npackage first.pkg;\npackage second.pkg;\nmessage Item {}\n",
			wantPkg: "first.pkg",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tree := syntax.Parse([]byte(tc.src), syntax.Options{File: "pkg.proto"})
			summary := ExtractSummary(tree)
			if summary.Package() != tc.wantPkg {
				t.Fatalf("ExtractSummary.Package() = %q, want %q", summary.Package(), tc.wantPkg)
			}
			if gotEff := string(EffectivePackage(tree)); gotEff != tc.wantPkg {
				t.Fatalf("EffectivePackage = %q, want %q", gotEff, tc.wantPkg)
			}

			var walkMsgFull protoreflect.FullName
			WalkFile(tree, &FileVisitor{
				EnterMessage: func(mv MessageVisit) bool {
					walkMsgFull = mv.FullName
					return false
				},
			})
			wantFull := protoreflect.FullName(tc.wantPkg + ".Item")
			if walkMsgFull != wantFull {
				t.Fatalf("WalkFile message FullName = %q, want %q", walkMsgFull, wantFull)
			}

			res, err := Compile([]string{"pkg.proto"}, Options{
				Resolver: source.MustNewMap(map[string][]byte{"pkg.proto": []byte(tc.src)}),
				Partial:  true,
			})
			if err != nil {
				t.Fatalf("Compile(Partial): %v", err)
			}
			if gotCompilePkg := string(res.Set().Files()[0].Package()); gotCompilePkg != tc.wantPkg {
				t.Fatalf("Compile(Partial) Package() = %q, want %q", gotCompilePkg, tc.wantPkg)
			}
		})
	}

	trailingDotSummary := ExtractSummary(syntax.Parse(
		[]byte("syntax = \"proto3\";\npackage acme.v1.\nmessage Item {}\n"),
		syntax.Options{File: "incomp.proto"},
	))
	cleanSummary := ExtractSummary(syntax.Parse(
		[]byte("syntax = \"proto3\";\npackage acme.v1;\nmessage Item {}\n"),
		syntax.Options{File: "incomp.proto"},
	))
	if !trailingDotSummary.Equal(cleanSummary) || trailingDotSummary.Fingerprint() != cleanSummary.Fingerprint() {
		t.Fatalf("trailing-dot package recovery drifted from clean package summary")
	}
}

func TestSummaryTriviaInvarianceRapid(t *testing.T) {
	t.Parallel()

	astCfg := protogen.DefaultASTConfig()
	astCfg.Path = "x.proto"
	astCfg.AllowEmptyPackage = true
	astCfg.AllowStandaloneImports = true
	astCfg.MaxImports = 3
	astCfg.AllowUninterpretedOptions = true
	astCfg.IncludeComments = true
	fileGen := protogen.FileASTGen(astCfg)

	triviaOpts := protogen.DefaultTriviaOptions()
	triviaOpts.AllowBOM = true
	extraCommentGen := rapid.OneOf(rapid.Just(""), protogen.CommentGen())

	rapid.Check(t, func(rt *rapid.T) {
		gf := fileGen.Draw(rt, "file")
		perturbed := protogen.PerturbTrivia(rt, gf.Source, triviaOpts)
		extraComment := extraCommentGen.Draw(rt, "extra_comment")
		if extraComment != "" {
			if body, hasBOM := strings.CutPrefix(perturbed, "\xEF\xBB\xBF"); hasBOM {
				perturbed = "\xEF\xBB\xBF" + extraComment + "\n" + body
			} else {
				perturbed = extraComment + "\n" + perturbed
			}
		}

		s1 := ExtractSummary(syntax.Parse([]byte(gf.Source), syntax.Options{File: gf.Path}))
		s2 := ExtractSummary(syntax.Parse([]byte(perturbed), syntax.Options{File: gf.Path}))
		if !s1.Equal(s2) || s1.Fingerprint() != s2.Fingerprint() {
			rt.Fatalf("trivia-only perturbation changed FileSummary:\nclean=%x\nnoisy=%x\nsource:\n%s\nperturbed:\n%s",
				s1.Fingerprint(), s2.Fingerprint(), gf.Source, perturbed)
		}
		if wantEd := edition.FromProto(gf.Syntax.DescriptorEdition()); s1.Edition() != wantEd {
			rt.Fatalf("FileSummary.Edition() = %v, want %v", s1.Edition(), wantEd)
		}
		if string(s1.Package()) != gf.Package || len(s1.Imports()) != len(gf.Imports) {
			rt.Fatalf("FileSummary header mismatch: pkg=%q (want %q), imports=%d (want %d)",
				s1.Package(), gf.Package, len(s1.Imports()), len(gf.Imports))
		}

		f0 := gf.Messages[0].Fields[0]
		oldDecl := fmt.Sprintf(" %s = %d", f0.Name, f0.Number)
		newDecl := fmt.Sprintf(" %s = %d", f0.Name, f0.Number+500000)
		diffSrc := strings.Replace(gf.Source, oldDecl, newDecl, 1)
		if diffSrc == gf.Source {
			rt.Fatalf("failed to mutate field declaration %q in:\n%s", oldDecl, gf.Source)
		}
		s3 := ExtractSummary(syntax.Parse([]byte(diffSrc), syntax.Options{File: gf.Path}))
		if s1.Equal(s3) || s1.Fingerprint() == s3.Fingerprint() {
			rt.Fatalf("structural field-number change produced colliding FileSummary:\n%s", diffSrc)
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
