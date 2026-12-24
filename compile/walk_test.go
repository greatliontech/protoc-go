package compile

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/reflect/protoreflect"
	"pgregory.net/rapid"
)

func TestForEachPackageAndEffectivePackage(t *testing.T) {
	t.Parallel()

	// Nil safety.
	ForEachPackage(nil, nil)
	ForEachPackage(nil, func(PackageVisit) {
		t.Fatal("unexpected PackageVisit on nil tree")
	})
	if got := EffectivePackage(nil); got != "" {
		t.Fatalf("EffectivePackage(nil) = %q, want empty", got)
	}

	// Rootless file without package declaration.
	rootless := syntax.Parse([]byte("syntax = \"proto3\";\nmessage Root {}\n"), syntax.Options{File: "rootless.proto"})
	ForEachPackage(rootless, nil)
	var rootlessVisits []PackageVisit
	ForEachPackage(rootless, func(pv PackageVisit) {
		rootlessVisits = append(rootlessVisits, pv)
	})
	if len(rootlessVisits) != 0 || EffectivePackage(rootless) != "" {
		t.Fatalf("rootless package visits = %v, effective = %q", rootlessVisits, EffectivePackage(rootless))
	}

	// Incomplete trailing-dot recovery (`package a.b.`) trims trailing dot from Name and NameSpan.
	incompSrc := "syntax = \"proto3\";\npackage acme.v1.\nmessage Item {}\n"
	incompTree := syntax.Parse([]byte(incompSrc), syntax.Options{File: "incomp.proto"})
	var incompVisits []PackageVisit
	ForEachPackage(incompTree, func(pv PackageVisit) {
		incompVisits = append(incompVisits, pv)
	})
	if len(incompVisits) != 1 {
		t.Fatalf("ForEachPackage(incomplete) len = %d, want 1", len(incompVisits))
	}
	pv := incompVisits[0]
	if !pv.HasName || pv.Name != "acme.v1" || EffectivePackage(incompTree) != "acme.v1" {
		t.Fatalf("incomplete PackageVisit = %+v, effective = %q", pv, EffectivePackage(incompTree))
	}
	if gotText := incompSrc[pv.NameSpan.Start:pv.NameSpan.End]; gotText != "acme.v1" {
		t.Fatalf("incomplete NameSpan text = %q, want %q", gotText, "acme.v1")
	}
	if len(pv.SegmentSpans) != 2 ||
		incompSrc[pv.SegmentSpans[0].Start:pv.SegmentSpans[0].End] != "acme" ||
		incompSrc[pv.SegmentSpans[1].Start:pv.SegmentSpans[1].End] != "v1" {
		t.Fatalf("incomplete SegmentSpans = %v", pv.SegmentSpans)
	}

	// Paired negative control: valid multiline package declaration parses both segments cleanly.
	multiSrc := "syntax = \"proto3\";\npackage acme.\n  v1;\nmessage Item {}\n"
	multiTree := syntax.Parse([]byte(multiSrc), syntax.Options{File: "multi.proto"})
	var multiVisits []PackageVisit
	ForEachPackage(multiTree, func(v PackageVisit) {
		multiVisits = append(multiVisits, v)
	})
	if len(multiVisits) != 1 || !multiVisits[0].HasName || multiVisits[0].Name != "acme.v1" || len(multiVisits[0].SegmentSpans) != 2 {
		t.Fatalf("multiline valid PackageVisit = %+v", multiVisits)
	}
	if gotSpanText := multiSrc[multiVisits[0].NameSpan.Start:multiVisits[0].NameSpan.End]; gotSpanText != "acme.\n  v1" {
		t.Fatalf("multiline NameSpan text = %q, want %q", gotSpanText, "acme.\n  v1")
	}

	// Nameless first package declaration followed by duplicate named package declarations.
	dupSrc := "syntax = \"proto3\";\npackage ;\npackage first.pkg;\npackage second.pkg;\n"
	dupTree := syntax.Parse([]byte(dupSrc), syntax.Options{File: "dup.proto"})
	var dupVisits []PackageVisit
	ForEachPackage(dupTree, func(v PackageVisit) {
		dupVisits = append(dupVisits, v)
	})
	if len(dupVisits) != 3 {
		t.Fatalf("ForEachPackage(dup) len = %d, want 3", len(dupVisits))
	}
	if dupVisits[0].HasName || dupVisits[0].Name != "" || dupVisits[0].NameSpan != (span.Span{}) || len(dupVisits[0].SegmentSpans) != 0 {
		t.Fatalf("nameless PackageVisit = %+v", dupVisits[0])
	}
	if !dupVisits[1].HasName || dupVisits[1].Name != "first.pkg" || !dupVisits[2].HasName || dupVisits[2].Name != "second.pkg" {
		t.Fatalf("duplicate PackageVisits = %+v", dupVisits)
	}
	if got := EffectivePackage(dupTree); got != "first.pkg" {
		t.Fatalf("EffectivePackage(dup) = %q, want first.pkg", got)
	}

	// Synthetic CST: KindPackageDecl carrying a KindQualifiedIdent with zero KindIdent tokens.
	zeroIdentPkgGreen := cst.NewGreenNode(cst.KindPackageDecl, []cst.GreenElement{
		cst.TokenElement(cst.NewGreenToken(token.KindIdent, "package", nil, nil)),
		cst.NodeElement(cst.NewGreenNode(cst.KindQualifiedIdent, []cst.GreenElement{
			cst.TokenElement(cst.NewGreenToken(token.KindSymbol, ".", nil, nil)),
		})),
		cst.TokenElement(cst.NewGreenToken(token.KindSymbol, ";", nil, nil)),
	})
	namedPkgGreen := cst.NewGreenNode(cst.KindPackageDecl, []cst.GreenElement{
		cst.TokenElement(cst.NewGreenToken(token.KindIdent, "package", nil, nil)),
		cst.NodeElement(cst.NewGreenNode(cst.KindQualifiedIdent, []cst.GreenElement{
			cst.TokenElement(cst.NewGreenToken(token.KindIdent, "acme", nil, nil)),
			cst.TokenElement(cst.NewGreenToken(token.KindSymbol, ".", nil, nil)),
			cst.TokenElement(cst.NewGreenToken(token.KindIdent, "v1", nil, nil)),
		})),
		cst.TokenElement(cst.NewGreenToken(token.KindSymbol, ";", nil, nil)),
	})
	syntheticFileGreen := cst.NewGreenNode(cst.KindFile, []cst.GreenElement{
		cst.NodeElement(zeroIdentPkgGreen),
		cst.NodeElement(namedPkgGreen),
		cst.TokenElement(cst.NewGreenToken(token.KindEOF, "", nil, nil)),
	})
	syntheticFV, ok := syntax.CastFile(cst.NewRoot(syntheticFileGreen))
	if !ok {
		t.Fatal("CastFile failed on synthetic KindFile")
	}
	var syntheticVisits []PackageVisit
	forEachPackageInFile(syntheticFV, func(v PackageVisit) {
		syntheticVisits = append(syntheticVisits, v)
	})
	if len(syntheticVisits) != 2 {
		t.Fatalf("forEachPackageInFile(synthetic) len = %d, want 2", len(syntheticVisits))
	}
	if syntheticVisits[0].HasName || syntheticVisits[0].Name != "" || syntheticVisits[0].NameSpan != (span.Span{}) || len(syntheticVisits[0].SegmentSpans) != 0 {
		t.Fatalf("zero-ident QualifiedIdent PackageVisit = %+v", syntheticVisits[0])
	}
	if !syntheticVisits[1].HasName || syntheticVisits[1].Name != "acme.v1" {
		t.Fatalf("second synthetic PackageVisit = %+v", syntheticVisits[1])
	}
	if got := effectivePackageInFile(syntheticFV); got != "acme.v1" {
		t.Fatalf("effectivePackageInFile(synthetic) = %q, want acme.v1", got)
	}
}

func TestHasDeprecatedOptionPositiveAndNegativeControls(t *testing.T) {
	t.Parallel()

	if HasDeprecatedOption(cst.Node{}) {
		t.Fatal("HasDeprecatedOption(zero) = true, want false")
	}

	// Synthetic CST: non-KindIdent tokens with raw text "true" must not match HasDeprecatedOption.
	buildDeprecatedOptionDecl := func(valKind token.Kind, valText string) cst.Node {
		optName := cst.NewGreenNode(cst.KindOptionName, []cst.GreenElement{
			cst.NodeElement(cst.NewGreenNode(cst.KindOptionNamePart, []cst.GreenElement{
				cst.TokenElement(cst.NewGreenToken(token.KindIdent, "deprecated", nil, nil)),
			})),
		})
		optDecl := cst.NewGreenNode(cst.KindOptionDecl, []cst.GreenElement{
			cst.TokenElement(cst.NewGreenToken(token.KindIdent, "option", nil, nil)),
			cst.NodeElement(optName),
			cst.TokenElement(cst.NewGreenToken(token.KindSymbol, "=", nil, nil)),
			cst.TokenElement(cst.NewGreenToken(valKind, valText, nil, nil)),
			cst.TokenElement(cst.NewGreenToken(token.KindSymbol, ";", nil, nil)),
		})
		return cst.NewRoot(cst.NewGreenNode(cst.KindMessageDecl, []cst.GreenElement{
			cst.NodeElement(optDecl),
		}))
	}
	buildDeprecatedCompactOptions := func(valKind token.Kind, valText string) cst.Node {
		optName := cst.NewGreenNode(cst.KindOptionName, []cst.GreenElement{
			cst.NodeElement(cst.NewGreenNode(cst.KindOptionNamePart, []cst.GreenElement{
				cst.TokenElement(cst.NewGreenToken(token.KindIdent, "deprecated", nil, nil)),
			})),
		})
		assign := cst.NewGreenNode(cst.KindOptionAssign, []cst.GreenElement{
			cst.NodeElement(optName),
			cst.TokenElement(cst.NewGreenToken(token.KindSymbol, "=", nil, nil)),
			cst.TokenElement(cst.NewGreenToken(valKind, valText, nil, nil)),
		})
		compact := cst.NewGreenNode(cst.KindCompactOptions, []cst.GreenElement{
			cst.TokenElement(cst.NewGreenToken(token.KindSymbol, "[", nil, nil)),
			cst.NodeElement(assign),
			cst.TokenElement(cst.NewGreenToken(token.KindSymbol, "]", nil, nil)),
		})
		return cst.NewRoot(cst.NewGreenNode(cst.KindFieldDecl, []cst.GreenElement{
			cst.NodeElement(compact),
		}))
	}
	if !HasDeprecatedOption(buildDeprecatedOptionDecl(token.KindIdent, "true")) {
		t.Fatal("HasDeprecatedOption(synthetic KindOptionDecl KindIdent \"true\") = false, want true")
	}
	if !HasDeprecatedOption(buildDeprecatedCompactOptions(token.KindIdent, "true")) {
		t.Fatal("HasDeprecatedOption(synthetic KindCompactOptions KindIdent \"true\") = false, want true")
	}
	for _, nonIdentKind := range []token.Kind{token.KindSymbol, token.KindString, token.KindURLChars, token.Kind(255)} {
		if HasDeprecatedOption(buildDeprecatedOptionDecl(nonIdentKind, "true")) {
			t.Fatalf("HasDeprecatedOption(synthetic KindOptionDecl %v \"true\") = true, want false", nonIdentKind)
		}
		if HasDeprecatedOption(buildDeprecatedCompactOptions(nonIdentKind, "true")) {
			t.Fatalf("HasDeprecatedOption(synthetic KindCompactOptions %v \"true\") = true, want false", nonIdentKind)
		}
	}

	src := `syntax = "proto2";
package acme;

message DepMsg {
  option deprecated = true;
  optional int32 dep_field = 1 [json_name = "df", deprecated = true];
  optional int32 ext_dep_false_positive = 2 [(deprecated) = true];
  optional int32 sub_dep_false_positive = 3 [(my_opt).deprecated = true];
  optional int32 unparen_sub_false_positive = 11 [deprecated.sub = true];
  optional int32 unparen_dup_false_positive = 12 [deprecated.deprecated = true];
  optional int32 explicit_false = 4 [deprecated = false];
  optional int32 string_true = 5 [deprecated = "true"];
  optional group CompactDepGroup = 6 [deprecated = true] {
    optional int32 a = 1;
  }
  optional group BodyDepGroup = 7 {
    option deprecated = true;
    optional int32 b = 1;
  }
  optional group CleanGroup = 8 [(deprecated) = true] {
    option (deprecated) = true;
    option deprecated = false;
    optional int32 c = 1;
  }
  oneof dep_oneof {
    option deprecated = true;
    int32 o1 = 9;
  }
  oneof clean_oneof {
    option (deprecated) = true;
    int32 o2 = 10;
  }
  extensions 100 to 110 [deprecated = true];
  extensions 120 to 130 [(deprecated) = true];
}

message OuterClean {
  option deprecated.deprecated = true;
  option deprecated.sub = true;
  message InnerDep {
    option deprecated = true;
  }
}

enum DepEnum {
  option deprecated = true;
  DEP_VAL = 0 [deprecated = true];
  CLEAN_VAL = 1 [(deprecated) = true, deprecated = false];
}

enum CleanEnum {
  option deprecated = false;
  V0 = 0;
}

service DepService {
  option deprecated = true;
  rpc DepCall(DepMsg) returns (DepMsg) {
    option deprecated = true;
  }
  rpc CleanCall(DepMsg) returns (DepMsg) {
    option (deprecated) = true;
    option deprecated = false;
  }
}
`
	tree := syntax.Parse([]byte(src), syntax.Options{File: "dep.proto"})
	got := make(map[string]bool)
	WalkFile(tree, &FileVisitor{
		EnterMessage: func(mv MessageVisit) bool {
			got["msg:"+string(mv.FullName)] = HasDeprecatedOption(mv.Decl.Node())
			return true
		},
		EnterGroup: func(gv GroupVisit) bool {
			got["grp:"+string(gv.MessageFullName)] = HasDeprecatedOption(gv.Decl.Node())
			return true
		},
		EnterOneof: func(ov OneofVisit) bool {
			got["oneof:"+string(ov.FullName)] = HasDeprecatedOption(ov.Decl.Node())
			return true
		},
		OnField: func(fv FieldVisit) {
			got["fld:"+string(fv.FullName)] = HasDeprecatedOption(fv.Decl.Node())
		},
		OnExtensions: func(xd syntax.ExtensionsDecl, _ protoreflect.FullName) {
			for rng := range xd.Ranges() {
				if st, ok := rng.StartToken(); ok {
					got["ext:"+st.Text()] = HasDeprecatedOption(xd.Node())
				}
			}
		},
		EnterEnum: func(ev EnumVisit) bool {
			got["enum:"+string(ev.FullName)] = HasDeprecatedOption(ev.Decl.Node())
			return true
		},
		OnEnumValue: func(vv EnumValueVisit) {
			got["ev:"+string(vv.FullName)] = HasDeprecatedOption(vv.Decl.Node())
		},
		EnterService: func(sv ServiceVisit) bool {
			got["svc:"+string(sv.FullName)] = HasDeprecatedOption(sv.Decl.Node())
			return true
		},
		OnMethod: func(mv MethodVisit) {
			got["rpc:"+string(mv.FullName)] = HasDeprecatedOption(mv.Decl.Node())
		},
	})

	want := map[string]bool{
		"msg:acme.DepMsg":                            true,
		"fld:acme.DepMsg.dep_field":                  true,
		"fld:acme.DepMsg.ext_dep_false_positive":     false,
		"fld:acme.DepMsg.sub_dep_false_positive":     false,
		"fld:acme.DepMsg.unparen_sub_false_positive": false,
		"fld:acme.DepMsg.unparen_dup_false_positive": false,
		"fld:acme.DepMsg.explicit_false":             false,
		"fld:acme.DepMsg.string_true":                false,
		"grp:acme.DepMsg.CompactDepGroup":            true,
		"grp:acme.DepMsg.BodyDepGroup":               true,
		"grp:acme.DepMsg.CleanGroup":                 false,
		"oneof:acme.DepMsg.dep_oneof":                true,
		"oneof:acme.DepMsg.clean_oneof":              false,
		"ext:100":                                    true,
		"ext:120":                                    false,
		"msg:acme.OuterClean":                        false,
		"msg:acme.OuterClean.InnerDep":               true,
		"enum:acme.DepEnum":                          true,
		"ev:acme.DEP_VAL":                            true,
		"ev:acme.CLEAN_VAL":                          false,
		"enum:acme.CleanEnum":                        false,
		"svc:acme.DepService":                        true,
		"rpc:acme.DepService.DepCall":                true,
		"rpc:acme.DepService.CleanCall":              false,
	}
	for k, w := range want {
		val, exists := got[k]
		if !exists || val != w {
			t.Errorf("%s: HasDeprecatedOption = (%v, exists=%v), want %v", k, val, exists, w)
		}
	}
}

func TestLayer1ShallowMemberWalkersAndOneofPruning(t *testing.T) {
	t.Parallel()

	// Zero-value inputs must be no-ops.
	WalkMessageMembers(cst.Node{}, MessageMemberVisitor{})
	WalkEnumMembers(syntax.EnumDecl{}, EnumMemberVisitor{})
	WalkServiceMembers(syntax.ServiceDecl{}, ServiceMemberVisitor{})
	WalkExtendMembers(syntax.ExtendDecl{}, ExtendMemberVisitor{})

	src := `syntax = "proto2";
message Outer {
  option deprecated = true;
  optional int32 a = 1;
  oneof skip_me {
    option (oopt) = 1;
    int32 skipped_field = 2;
    group SkippedGroup = 3 { optional int32 sg = 1; }
  }
  oneof keep_me {
    option (oopt) = 2;
    int32 kept_field = 4;
    group KeptGroup = 5 { optional int32 kg = 1; }
  }
  optional group TopGroup = 6 {
    optional int32 inside_group = 1;
  }
  message Nested {
    optional int32 inside_nested = 1;
  }
  enum InnerEnum {
    option allow_alias = true;
    V0 = 0;
    reserved 2;
  }
  extend Outer {
    optional int32 ext_f = 100;
    optional group ExtGroup = 101 { optional int32 eg = 1; }
  }
  extensions 100 to 199;
  reserved 50;
}
service Svc {
  option deprecated = true;
  rpc Ping(Outer) returns (Outer);
}
`
	tree := syntax.Parse([]byte(src), syntax.Options{File: "shallow.proto"})
	var outer syntax.MessageDecl
	for md := range tree.View().Messages() {
		outer = md
		break
	}

	var events []string
	WalkMessageMembers(outer.Node(), MessageMemberVisitor{
		OnOption: func(syntax.OptionDecl) {
			events = append(events, "opt")
		},
		OnField: func(fd syntax.FieldDecl, oc *OneofMemberContext) {
			nm, _ := fd.NameToken()
			if oc == nil {
				events = append(events, "fld:"+nm.Text()+":none")
			} else {
				onm, _ := oc.Decl.NameToken()
				events = append(events, fmt.Sprintf("fld:%s:%s#%d", nm.Text(), onm.Text(), oc.Index))
			}
		},
		OnGroup: func(gd syntax.GroupDecl, oc *OneofMemberContext) {
			nm, _ := gd.NameToken()
			if oc == nil {
				events = append(events, "grp:"+nm.Text()+":none")
			} else {
				onm, _ := oc.Decl.NameToken()
				events = append(events, fmt.Sprintf("grp:%s:%s#%d", nm.Text(), onm.Text(), oc.Index))
			}
		},
		EnterOneof: func(od syntax.OneofDecl, idx int32) bool {
			nm, _ := od.NameToken()
			events = append(events, fmt.Sprintf("enter_oneof:%s#%d", nm.Text(), idx))
			return nm.Text() != "skip_me"
		},
		OnOneofOption: func(_ syntax.OptionDecl, oc OneofMemberContext) {
			nm, _ := oc.Decl.NameToken()
			events = append(events, fmt.Sprintf("oneof_opt:%s#%d", nm.Text(), oc.Index))
		},
		LeaveOneof: func(od syntax.OneofDecl, idx int32) {
			nm, _ := od.NameToken()
			events = append(events, fmt.Sprintf("leave_oneof:%s#%d", nm.Text(), idx))
		},
		OnMessage: func(md syntax.MessageDecl) {
			nm, _ := md.NameToken()
			events = append(events, "msg:"+nm.Text())
			// WalkMessageMembers is shallow and MUST NOT auto-descend into Nested or TopGroup.
		},
		OnEnum: func(ed syntax.EnumDecl) {
			nm, _ := ed.NameToken()
			events = append(events, "enum:"+nm.Text())
			WalkEnumMembers(ed, EnumMemberVisitor{
				OnOption:   func(syntax.OptionDecl) { events = append(events, "enum_opt") },
				OnValue:    func(ev syntax.EnumValueDecl) { vnm, _ := ev.NameToken(); events = append(events, "ev:"+vnm.Text()) },
				OnReserved: func(syntax.ReservedDecl) { events = append(events, "enum_res") },
			})
		},
		OnExtend: func(xd syntax.ExtendDecl) {
			events = append(events, "extend")
			WalkExtendMembers(xd, ExtendMemberVisitor{
				OnField: func(fd syntax.FieldDecl) { nm, _ := fd.NameToken(); events = append(events, "ext_fld:"+nm.Text()) },
				OnGroup: func(gd syntax.GroupDecl) { nm, _ := gd.NameToken(); events = append(events, "ext_grp:"+nm.Text()) },
			})
		},
		OnExtensions: func(syntax.ExtensionsDecl) { events = append(events, "extensions") },
		OnReserved:   func(syntax.ReservedDecl) { events = append(events, "reserved") },
	})

	for sd := range tree.View().Services() {
		WalkServiceMembers(sd, ServiceMemberVisitor{
			OnOption: func(syntax.OptionDecl) { events = append(events, "svc_opt") },
			OnMethod: func(md syntax.MethodDecl) { nm, _ := md.NameToken(); events = append(events, "rpc:"+nm.Text()) },
		})
	}

	wantEvents := []string{
		"opt",
		"fld:a:none",
		"enter_oneof:skip_me#0",
		"enter_oneof:keep_me#1",
		"oneof_opt:keep_me#1",
		"fld:kept_field:keep_me#1",
		"grp:KeptGroup:keep_me#1",
		"leave_oneof:keep_me#1",
		"grp:TopGroup:none",
		"msg:Nested",
		"enum:InnerEnum",
		"enum_opt",
		"ev:V0",
		"enum_res",
		"extend",
		"ext_fld:ext_f",
		"ext_grp:ExtGroup",
		"extensions",
		"reserved",
		"svc_opt",
		"rpc:Ping",
	}
	if !slices.Equal(events, wantEvents) {
		t.Fatalf("shallow member events =\n  %v\nwant:\n  %v", events, wantEvents)
	}
}

func TestWalkFileScopesDualGroupsOptionsAndUnnamedPruning(t *testing.T) {
	t.Parallel()

	// Nil safety and empty visitor safety.
	WalkFile(nil, nil)
	src := `syntax = "proto2";
package acme.v1;
import "dep/a.proto";
option (file_opt) = 1;

enum TopStatus {
  option (enum_opt) = 1;
  TOP_ZERO = 0 [(ev_opt) = 1];
  reserved 10;
}

message Outer {
  option (msg_opt) = 1;
  optional int32 regular = 1 [(fld_opt) = 1];
  optional group DirectGroup = 2 [(grp_fld_opt) = 1] {
    option (grp_msg_opt) = 1;
    optional int32 inside_direct = 1 [(inside_opt) = 1];
    reserved 99;
  }
  oneof pick {
    option (oneof_opt) = 1;
    int32 pick_a = 3 [(oneof_fld_opt) = 1];
    group OneofGroup = 4 [(oneof_grp_opt) = 1] {
      optional int32 inside_oneof_grp = 1;
    }
  }
  enum NestedKind {
    NESTED_ZERO = 0 [(nested_ev_opt) = 1];
  }
  extensions 100 to 199 [(ext_rng_opt) = 1];
  reserved 50;
  extend Outer {
    optional int32 nested_ext = 100 [(nested_ext_opt) = 1];
    optional group NestedExtGroup = 101 [(nested_ext_grp_opt) = 1] {
      optional int32 neg_field = 1;
    }
  }
}

extend Outer {
  optional int32 top_ext = 150 [(top_ext_opt) = 1];
  optional group TopExtGroup = 151 [(top_ext_grp_opt) = 1] {
    optional int32 teg_field = 1;
  }
}

service Api {
  option (svc_opt) = 1;
  rpc Call(Outer) returns (Outer) {
    option (meth_opt) = 1;
  }
}
`
	tree := syntax.Parse([]byte(src), syntax.Options{File: "full.proto"})
	WalkFile(tree, nil)
	WalkFile(tree, &FileVisitor{})

	var pkgs []protoreflect.FullName
	var imps []string
	var enumVals []EnumValueVisit
	var groups []GroupVisit
	var fields []FieldVisit
	var enteredExtends []ExtendVisit
	var leftExtends []ExtendVisit
	var optDecls []string
	var compactOpts []string
	var msgRes []protoreflect.FullName
	var enumRes []protoreflect.FullName
	var extRanges []protoreflect.FullName

	WalkFile(tree, &FileVisitor{
		OnPackage: func(pv PackageVisit) {
			pkgs = append(pkgs, pv.Name)
		},
		OnImport: func(id syntax.ImportDecl) {
			if p, ok := id.UnquotedPath(); ok {
				imps = append(imps, p)
			}
		},
		EnterGroup: func(gv GroupVisit) bool {
			groups = append(groups, gv)
			return true
		},
		EnterExtend: func(xv ExtendVisit) bool {
			enteredExtends = append(enteredExtends, xv)
			return true
		},
		LeaveExtend: func(xv ExtendVisit) {
			leftExtends = append(leftExtends, xv)
		},
		OnField: func(fv FieldVisit) {
			fields = append(fields, fv)
		},
		OnEnumValue: func(vv EnumValueVisit) {
			enumVals = append(enumVals, vv)
		},
		OnExtensions: func(_ syntax.ExtensionsDecl, anchor protoreflect.FullName) {
			extRanges = append(extRanges, anchor)
		},
		OnMessageReserved: func(_ syntax.ReservedDecl, scope protoreflect.FullName) {
			msgRes = append(msgRes, scope)
		},
		OnEnumReserved: func(_ syntax.ReservedDecl, scope protoreflect.FullName) {
			enumRes = append(enumRes, scope)
		},
		OnOptionDecl: func(ov OptionDeclVisit) {
			oname, _ := ov.Decl.Name()
			optDecls = append(optDecls, fmt.Sprintf("%s|%s|%s", oname.Canonical(), ov.TargetOptions, ov.Anchor))
		},
		OnCompactOptions: func(cv CompactOptionsVisit) {
			var cname string
			for e := range cv.Options.Entries() {
				if on, ok := e.Name(); ok {
					cname = on.Canonical()
					break
				}
			}
			hasFld := cv.Field != nil
			compactOpts = append(compactOpts, fmt.Sprintf("%s|%s|%s|fld=%v", cname, cv.TargetOptions, cv.Anchor, hasFld))
		},
	})

	if !slices.Equal(pkgs, []protoreflect.FullName{"acme.v1"}) || !slices.Equal(imps, []string{"dep/a.proto"}) {
		t.Fatalf("pkgs=%v imps=%v", pkgs, imps)
	}

	// Verify C++ sibling scoping on top-level and nested EnumValueVisit.
	if len(enumVals) != 2 {
		t.Fatalf("enumVals len = %d, want 2", len(enumVals))
	}
	if enumVals[0].Parent != "acme.v1" ||
		enumVals[0].EnumParent != "acme.v1.TopStatus" ||
		enumVals[0].FullName != "acme.v1.TOP_ZERO" ||
		enumVals[0].Anchor != "acme.v1.TOP_ZERO" {
		t.Fatalf("top EnumValueVisit = %+v", enumVals[0])
	}
	if enumVals[1].Parent != "acme.v1.Outer" ||
		enumVals[1].EnumParent != "acme.v1.Outer.NestedKind" ||
		enumVals[1].FullName != "acme.v1.Outer.NESTED_ZERO" ||
		enumVals[1].Anchor != "acme.v1.Outer.NESTED_ZERO" {
		t.Fatalf("nested EnumValueVisit = %+v", enumVals[1])
	}

	// Verify all 4 Proto2 GroupDecl sites (direct, oneof, nested extend, top-level extend).
	if len(groups) != 4 {
		t.Fatalf("groups len = %d, want 4", len(groups))
	}
	checkGroup := func(gv GroupVisit, wantName, wantFld string, wantScope, wantFldFull, wantMsgFull protoreflect.FullName, wantKind SymbolKind, wantExt, wantOneof bool, wantDepth int) {
		t.Helper()
		if gv.Name != wantName || gv.FieldName != wantFld ||
			gv.LexicalScope != wantScope ||
			gv.FieldFullName != wantFldFull || gv.MessageFullName != wantMsgFull ||
			gv.FieldAnchor != wantFldFull || gv.MessageAnchor != wantMsgFull ||
			gv.FieldKind != wantKind || gv.IsExtension != wantExt ||
			(gv.Oneof != nil) != wantOneof || gv.Depth != wantDepth {
			t.Fatalf("GroupVisit(%s) mismatch: %+v", wantName, gv)
		}
	}
	checkGroup(groups[0], "DirectGroup", "directgroup", "acme.v1.Outer", "acme.v1.Outer.directgroup", "acme.v1.Outer.DirectGroup", SymbolField, false, false, 2)
	checkGroup(groups[1], "OneofGroup", "oneofgroup", "acme.v1.Outer", "acme.v1.Outer.oneofgroup", "acme.v1.Outer.OneofGroup", SymbolField, false, true, 2)
	if oneofName, ok := groups[1].Oneof.Decl.NameToken(); !ok || oneofName.Text() != "pick" || groups[1].Oneof.Index != 0 {
		t.Fatalf("OneofGroup Oneof context = %+v", groups[1].Oneof)
	}
	checkGroup(groups[2], "NestedExtGroup", "nestedextgroup", "acme.v1.Outer", "acme.v1.Outer.nestedextgroup", "acme.v1.Outer.NestedExtGroup", SymbolExtension, true, false, 2)
	checkGroup(groups[3], "TopExtGroup", "topextgroup", "acme.v1", "acme.v1.topextgroup", "acme.v1.TopExtGroup", SymbolExtension, true, false, 1)

	// Verify all 8 FieldVisit sites across regular, group body, oneof, oneof-group body,
	// nested extend, nested-extend-group body, top-level extend, and top-level-extend-group body.
	if len(fields) != 8 {
		t.Fatalf("fields len = %d, want 8", len(fields))
	}
	checkField := func(fv FieldVisit, wantName string, wantScope, wantFull protoreflect.FullName, wantKind SymbolKind, wantExt bool, wantOneof string, wantOneofIdx int32) {
		t.Helper()
		if !fv.HasName || fv.Name != wantName ||
			fv.LexicalScope != wantScope || fv.FullName != wantFull || fv.Anchor != wantFull ||
			fv.Kind != wantKind || fv.IsExtension != wantExt ||
			fv.Span.IsEmpty() || src[fv.NameSpan.Start:fv.NameSpan.End] != wantName {
			t.Fatalf("FieldVisit(%s) mismatch: %+v", wantName, fv)
		}
		if wantOneof == "" {
			if fv.Oneof != nil {
				t.Fatalf("FieldVisit(%s) unexpected Oneof = %+v, want nil", wantName, fv.Oneof)
			}
		} else {
			if fv.Oneof == nil || fv.Oneof.Index != wantOneofIdx {
				t.Fatalf("FieldVisit(%s) Oneof = %+v, want %s#%d", wantName, fv.Oneof, wantOneof, wantOneofIdx)
			}
			if onm, ok := fv.Oneof.Decl.NameToken(); !ok || onm.Text() != wantOneof {
				t.Fatalf("FieldVisit(%s) Oneof.Decl = %v, want %q", wantName, fv.Oneof.Decl, wantOneof)
			}
		}
	}
	checkField(fields[0], "regular", "acme.v1.Outer", "acme.v1.Outer.regular", SymbolField, false, "", -1)
	checkField(fields[1], "inside_direct", "acme.v1.Outer.DirectGroup", "acme.v1.Outer.DirectGroup.inside_direct", SymbolField, false, "", -1)
	checkField(fields[2], "pick_a", "acme.v1.Outer", "acme.v1.Outer.pick_a", SymbolField, false, "pick", 0)
	checkField(fields[3], "inside_oneof_grp", "acme.v1.Outer.OneofGroup", "acme.v1.Outer.OneofGroup.inside_oneof_grp", SymbolField, false, "", -1)
	checkField(fields[4], "nested_ext", "acme.v1.Outer", "acme.v1.Outer.nested_ext", SymbolExtension, true, "", -1)
	checkField(fields[5], "neg_field", "acme.v1.Outer.NestedExtGroup", "acme.v1.Outer.NestedExtGroup.neg_field", SymbolField, false, "", -1)
	checkField(fields[6], "top_ext", "acme.v1", "acme.v1.top_ext", SymbolExtension, true, "", -1)
	checkField(fields[7], "teg_field", "acme.v1.TopExtGroup", "acme.v1.TopExtGroup.teg_field", SymbolField, false, "", -1)

	// Verify ExtendVisit fields on both nested and top-level extend blocks.
	if len(enteredExtends) != 2 || len(leftExtends) != 2 {
		t.Fatalf("ExtendVisits entered=%d left=%d, want 2 and 2", len(enteredExtends), len(leftExtends))
	}
	checkExtend := func(idx int, wantScope, wantAnchor protoreflect.FullName) {
		t.Helper()
		ev := enteredExtends[idx]
		lv := leftExtends[idx]
		if ev.LexicalScope != wantScope || ev.Anchor != wantAnchor ||
			ev.Span.IsEmpty() || ev.Span != ev.Decl.Node().Span() ||
			!strings.HasPrefix(src[ev.Span.Start:ev.Span.End], "extend Outer") ||
			lv != ev {
			t.Fatalf("ExtendVisit[%d] mismatch: enter=%+v leave=%+v", idx, ev, lv)
		}
	}
	checkExtend(0, "acme.v1.Outer", "acme.v1.Outer.")
	checkExtend(1, "acme.v1", "acme.v1.")

	// Verify all 7 OptionDecl targets and anchors.
	wantOptDecls := []string{
		"(file_opt)|google.protobuf.FileOptions|acme.v1.",
		"(enum_opt)|google.protobuf.EnumOptions|acme.v1.TopStatus",
		"(msg_opt)|google.protobuf.MessageOptions|acme.v1.Outer",
		"(grp_msg_opt)|google.protobuf.MessageOptions|acme.v1.Outer.DirectGroup",
		"(oneof_opt)|google.protobuf.OneofOptions|acme.v1.Outer.pick",
		"(svc_opt)|google.protobuf.ServiceOptions|acme.v1.Api",
		"(meth_opt)|google.protobuf.MethodOptions|acme.v1.Api.Call",
	}
	if !slices.Equal(optDecls, wantOptDecls) {
		t.Fatalf("OptionDeclVisits =\n  %v\nwant:\n  %v", optDecls, wantOptDecls)
	}

	// Verify all 12 CompactOptions targets, anchors, and Field pointer presence.
	wantCompact := []string{
		"(ev_opt)|google.protobuf.EnumValueOptions|acme.v1.TOP_ZERO|fld=false",
		"(fld_opt)|google.protobuf.FieldOptions|acme.v1.Outer.regular|fld=true",
		"(grp_fld_opt)|google.protobuf.FieldOptions|acme.v1.Outer.directgroup|fld=false",
		"(inside_opt)|google.protobuf.FieldOptions|acme.v1.Outer.DirectGroup.inside_direct|fld=true",
		"(oneof_fld_opt)|google.protobuf.FieldOptions|acme.v1.Outer.pick_a|fld=true",
		"(oneof_grp_opt)|google.protobuf.FieldOptions|acme.v1.Outer.oneofgroup|fld=false",
		"(nested_ev_opt)|google.protobuf.EnumValueOptions|acme.v1.Outer.NESTED_ZERO|fld=false",
		"(ext_rng_opt)|google.protobuf.ExtensionRangeOptions|acme.v1.Outer|fld=false",
		"(nested_ext_opt)|google.protobuf.FieldOptions|acme.v1.Outer.nested_ext|fld=true",
		"(nested_ext_grp_opt)|google.protobuf.FieldOptions|acme.v1.Outer.nestedextgroup|fld=false",
		"(top_ext_opt)|google.protobuf.FieldOptions|acme.v1.top_ext|fld=true",
		"(top_ext_grp_opt)|google.protobuf.FieldOptions|acme.v1.topextgroup|fld=false",
	}
	if !slices.Equal(compactOpts, wantCompact) {
		t.Fatalf("CompactOptionsVisits =\n  %v\nwant:\n  %v", compactOpts, wantCompact)
	}

	if !slices.Equal(extRanges, []protoreflect.FullName{"acme.v1.Outer"}) ||
		!slices.Equal(msgRes, []protoreflect.FullName{"acme.v1.Outer.DirectGroup", "acme.v1.Outer"}) ||
		!slices.Equal(enumRes, []protoreflect.FullName{"acme.v1.TopStatus"}) {
		t.Fatalf("extRanges=%v msgRes=%v enumRes=%v", extRanges, msgRes, enumRes)
	}

	// Verify OnCompactOptions still fires on FieldDecl, EnumValueDecl, ExtensionsDecl, and GroupDecl
	// when OnField, OnEnumValue, OnExtensions, and EnterGroup are nil, and that EnterGroup returning
	// false suppresses GroupDecl's OnCompactOptions.
	var compactOnlyCount int
	WalkFile(tree, &FileVisitor{
		OnCompactOptions: func(CompactOptionsVisit) {
			compactOnlyCount++
		},
	})
	if compactOnlyCount != len(wantCompact) {
		t.Fatalf("OnCompactOptions with nil sibling callbacks = %d, want %d", compactOnlyCount, len(wantCompact))
	}

	var compactNoGroupsCount int
	WalkFile(tree, &FileVisitor{
		EnterGroup: func(GroupVisit) bool { return false },
		OnCompactOptions: func(CompactOptionsVisit) {
			compactNoGroupsCount++
		},
	})
	// Suppresses 4 group header options + 1 `inside_direct` field option inside DirectGroup = 5 fewer.
	if compactNoGroupsCount != len(wantCompact)-5 {
		t.Fatalf("OnCompactOptions with EnterGroup=false = %d, want %d", compactNoGroupsCount, len(wantCompact)-5)
	}

	// Verify EnterExtend returning false suppresses WalkExtendMembers (fields and groups),
	// OnCompactOptions inside extend blocks, and LeaveExtend.
	var noExtendFields []string
	var noExtendGroups []string
	var noExtendCompactCount int
	var noExtendLeaves int
	WalkFile(tree, &FileVisitor{
		EnterExtend: func(ExtendVisit) bool { return false },
		LeaveExtend: func(ExtendVisit) { noExtendLeaves++ },
		EnterGroup: func(gv GroupVisit) bool {
			noExtendGroups = append(noExtendGroups, gv.Name)
			return true
		},
		OnField: func(fv FieldVisit) {
			noExtendFields = append(noExtendFields, fv.Name)
		},
		OnCompactOptions: func(CompactOptionsVisit) {
			noExtendCompactCount++
		},
	})
	if noExtendLeaves != 0 {
		t.Fatalf("LeaveExtend calls with EnterExtend=false = %d, want 0", noExtendLeaves)
	}
	if !slices.Equal(noExtendFields, []string{"regular", "inside_direct", "pick_a", "inside_oneof_grp"}) {
		t.Fatalf("fields with EnterExtend=false = %v", noExtendFields)
	}
	if !slices.Equal(noExtendGroups, []string{"DirectGroup", "OneofGroup"}) {
		t.Fatalf("groups with EnterExtend=false = %v", noExtendGroups)
	}
	if noExtendCompactCount != len(wantCompact)-4 {
		t.Fatalf("OnCompactOptions with EnterExtend=false = %d, want %d", noExtendCompactCount, len(wantCompact)-4)
	}

	// Verify unnamed partial-buffer declarations (`message`, `enum`, `service`, `oneof`, `group`, `field`, `rpc`)
	// and container pruning when Enter* returns `ctx.HasName` vs `true`.
	unnamedSrc := `syntax = "proto2";
package acme.v1;
message
enum
service
message Host {
  oneof
  optional group
  optional int32
  message PrunedSub {
    option (pruned_opt) = 1;
    optional int32 pruned_field = 1 [(pruned_fld_opt) = 1];
  }
}
service HostSvc {
  rpc
}
`
	unnamedTree := syntax.Parse([]byte(unnamedSrc), syntax.Options{File: "unnamed.proto"})
	var unnamedLeaves []string
	var unnamedItems []string
	WalkFile(unnamedTree, &FileVisitor{
		LeaveMessage: func(mv MessageVisit) {
			if !mv.HasName {
				if mv.NameSpan != (span.Span{}) {
					t.Fatalf("unnamed MessageVisit NameSpan = %v, want empty", mv.NameSpan)
				}
				unnamedLeaves = append(unnamedLeaves, "msg@"+string(mv.Anchor))
			}
		},
		LeaveGroup: func(gv GroupVisit) {
			if !gv.HasName {
				unnamedLeaves = append(unnamedLeaves, "grp@"+string(gv.FieldAnchor)+"|"+string(gv.MessageAnchor))
			}
		},
		LeaveOneof: func(ov OneofVisit) {
			if !ov.HasName {
				unnamedLeaves = append(unnamedLeaves, "oneof@"+string(ov.Anchor))
			}
		},
		LeaveEnum: func(ev EnumVisit) {
			if !ev.HasName {
				unnamedLeaves = append(unnamedLeaves, "enum@"+string(ev.Anchor))
			}
		},
		LeaveService: func(sv ServiceVisit) {
			if !sv.HasName {
				unnamedLeaves = append(unnamedLeaves, "svc@"+string(sv.Anchor))
			}
		},
		OnField: func(fv FieldVisit) {
			if !fv.HasName {
				unnamedItems = append(unnamedItems, "fld@"+string(fv.Anchor))
			}
		},
		OnMethod: func(mv MethodVisit) {
			if !mv.HasName {
				unnamedItems = append(unnamedItems, "rpc@"+string(mv.Anchor))
			}
		},
	})
	wantUnnamedLeaves := []string{
		"msg@acme.v1.",
		"enum@acme.v1.",
		"svc@acme.v1.",
		"oneof@acme.v1.Host.",
		"grp@acme.v1.Host.|acme.v1.Host.",
	}
	wantUnnamedItems := []string{
		"fld@acme.v1.Host.",
		"rpc@acme.v1.HostSvc.",
	}
	if !slices.Equal(unnamedLeaves, wantUnnamedLeaves) || !slices.Equal(unnamedItems, wantUnnamedItems) {
		t.Fatalf("unnamed visits: leaves=%v items=%v, want leaves=%v items=%v",
			unnamedLeaves, unnamedItems, wantUnnamedLeaves, wantUnnamedItems)
	}

	var keptLeaves []string
	var leakedOpts int
	WalkFile(unnamedTree, &FileVisitor{
		EnterMessage:     func(mv MessageVisit) bool { return mv.HasName && mv.Name != "PrunedSub" },
		LeaveMessage:     func(mv MessageVisit) { keptLeaves = append(keptLeaves, string(mv.FullName)) },
		EnterGroup:       func(gv GroupVisit) bool { return gv.HasName },
		LeaveGroup:       func(gv GroupVisit) { keptLeaves = append(keptLeaves, string(gv.MessageFullName)) },
		EnterOneof:       func(ov OneofVisit) bool { return ov.HasName },
		LeaveOneof:       func(ov OneofVisit) { keptLeaves = append(keptLeaves, string(ov.FullName)) },
		EnterEnum:        func(ev EnumVisit) bool { return ev.HasName },
		LeaveEnum:        func(ev EnumVisit) { keptLeaves = append(keptLeaves, string(ev.FullName)) },
		EnterService:     func(sv ServiceVisit) bool { return sv.HasName },
		LeaveService:     func(sv ServiceVisit) { keptLeaves = append(keptLeaves, string(sv.FullName)) },
		OnOptionDecl:     func(OptionDeclVisit) { leakedOpts++ },
		OnCompactOptions: func(CompactOptionsVisit) { leakedOpts++ },
	})
	if !slices.Equal(keptLeaves, []string{"acme.v1.Host", "acme.v1.HostSvc"}) || leakedOpts != 0 {
		t.Fatalf("pruned traversal: keptLeaves=%v leakedOpts=%d", keptLeaves, leakedOpts)
	}
}

func TestWalkFilePackagePrecedenceDepthsAndAllVisitMetadata(t *testing.T) {
	t.Parallel()

	// 1. Nameless first package followed by two named packages: EffectivePackage picks "first.pkg"
	// while OnPackage fires all 3 PackageVisit callbacks in source order.
	pkgSrc := "syntax = \"proto3\";\npackage ;\npackage first.pkg;\npackage second.pkg;\nmessage M { int32 x = 1; }\n"
	pkgTree := syntax.Parse([]byte(pkgSrc), syntax.Options{File: "pkg_order.proto"})

	var pkgVisits []PackageVisit
	var pkgMsg MessageVisit
	var pkgFld FieldVisit
	WalkFile(pkgTree, &FileVisitor{
		OnPackage: func(pv PackageVisit) {
			pkgVisits = append(pkgVisits, pv)
		},
		EnterMessage: func(mv MessageVisit) bool {
			pkgMsg = mv
			return true
		},
		OnField: func(fv FieldVisit) {
			pkgFld = fv
		},
	})
	if len(pkgVisits) != 3 {
		t.Fatalf("OnPackage count = %d, want 3", len(pkgVisits))
	}
	if pkgVisits[0].HasName || pkgVisits[0].Name != "" ||
		!pkgVisits[1].HasName || pkgVisits[1].Name != "first.pkg" ||
		!pkgVisits[2].HasName || pkgVisits[2].Name != "second.pkg" {
		t.Fatalf("OnPackage sequence = %+v", pkgVisits)
	}
	if pkgMsg.ParentScope != "first.pkg" || pkgMsg.FullName != "first.pkg.M" || pkgMsg.Anchor != "first.pkg.M" || pkgMsg.Depth != 1 {
		t.Fatalf("MessageVisit under multi-package file = %+v", pkgMsg)
	}
	if pkgFld.LexicalScope != "first.pkg.M" || pkgFld.FullName != "first.pkg.M.x" {
		t.Fatalf("FieldVisit under multi-package file = %+v", pkgFld)
	}

	// Verify WalkFile also computes "first.pkg.M" when OnPackage is nil.
	var noPkgCallbackMsg protoreflect.FullName
	WalkFile(pkgTree, &FileVisitor{
		EnterMessage: func(mv MessageVisit) bool {
			noPkgCallbackMsg = mv.FullName
			return true
		},
	})
	if noPkgCallbackMsg != "first.pkg.M" {
		t.Fatalf("MessageVisit.FullName with nil OnPackage = %q, want first.pkg.M", noPkgCallbackMsg)
	}

	// 2. Assert exact depths (1, 2, 3) and all exported *Visit metadata fields plus CompactOptionsVisit.Field identity.
	metaSrc := `syntax = "proto2";
package meta.v1;

enum TopEnum {
  TOP_V0 = 0 [(ev0_opt) = 1];
}

message L1 {
  oneof first_choice {
    int32 c1 = 1 [(c1_opt) = 1];
  }
  oneof second_choice {
    string c2 = 2 [(c2_opt) = 1];
  }
  optional group L2Group = 3 [(l2grp_opt) = 1] {
    optional group L3GroupInGroup = 1 {
      optional int32 leaf_g = 1;
    }
    message L3MsgInGroup {
      optional int32 leaf_mg = 1;
    }
  }
  message L2 {
    enum NestedEnum {
      NESTED_V0 = 0;
    }
    message L3 {
      optional int32 deep_f = 1 [(deep_opt) = 1];
    }
    extend L1 {
      optional group L3ExtGroup = 110 {
        optional int32 l3_ext_f = 1;
      }
    }
  }
  extensions 100 to 199 [(ext_opt) = 1];
}

extend L1 {
  optional int32 top_ext_f = 100 [(top_ext_f_opt) = 1];
  optional group L1ExtGroup = 101 {
    optional int32 l1_ext_f = 1;
  }
}

service MetaService {
  rpc Unary(L1) returns (L1);
  rpc Stream(stream L1) returns (stream L1);
}
`
	metaTree := syntax.Parse([]byte(metaSrc), syntax.Options{File: "meta.proto"})

	var enteredMsgs, leftMsgs []MessageVisit
	var enteredGroups, leftGroups []GroupVisit
	var enteredOneofs, leftOneofs []OneofVisit
	var enteredEnums, leftEnums []EnumVisit
	var enumVals []EnumValueVisit
	var enteredSvcs, leftSvcs []ServiceVisit
	var methods []MethodVisit
	fieldDeclByAnchor := make(map[protoreflect.FullName]syntax.FieldDecl)
	var compactVisits []CompactOptionsVisit

	WalkFile(metaTree, &FileVisitor{
		EnterMessage: func(mv MessageVisit) bool {
			enteredMsgs = append(enteredMsgs, mv)
			return true
		},
		LeaveMessage: func(mv MessageVisit) {
			leftMsgs = append(leftMsgs, mv)
		},
		EnterGroup: func(gv GroupVisit) bool {
			enteredGroups = append(enteredGroups, gv)
			return true
		},
		LeaveGroup: func(gv GroupVisit) {
			leftGroups = append(leftGroups, gv)
		},
		EnterOneof: func(ov OneofVisit) bool {
			enteredOneofs = append(enteredOneofs, ov)
			return true
		},
		LeaveOneof: func(ov OneofVisit) {
			leftOneofs = append(leftOneofs, ov)
		},
		EnterEnum: func(ev EnumVisit) bool {
			enteredEnums = append(enteredEnums, ev)
			return true
		},
		LeaveEnum: func(ev EnumVisit) {
			leftEnums = append(leftEnums, ev)
		},
		OnEnumValue: func(vv EnumValueVisit) {
			enumVals = append(enumVals, vv)
		},
		EnterService: func(sv ServiceVisit) bool {
			enteredSvcs = append(enteredSvcs, sv)
			return true
		},
		LeaveService: func(sv ServiceVisit) {
			leftSvcs = append(leftSvcs, sv)
		},
		OnMethod: func(mv MethodVisit) {
			methods = append(methods, mv)
		},
		OnField: func(fv FieldVisit) {
			fieldDeclByAnchor[fv.Anchor] = fv.Decl
		},
		OnCompactOptions: func(cv CompactOptionsVisit) {
			compactVisits = append(compactVisits, cv)
		},
	})

	// Assert MessageVisit fields and exact Depth (1, 2, 3).
	type wantMsg struct {
		name        string
		parentScope protoreflect.FullName
		fullName    protoreflect.FullName
		depth       int
	}
	wantMsgs := []wantMsg{
		{name: "L1", parentScope: "meta.v1", fullName: "meta.v1.L1", depth: 1},
		{name: "L3MsgInGroup", parentScope: "meta.v1.L1.L2Group", fullName: "meta.v1.L1.L2Group.L3MsgInGroup", depth: 3},
		{name: "L2", parentScope: "meta.v1.L1", fullName: "meta.v1.L1.L2", depth: 2},
		{name: "L3", parentScope: "meta.v1.L1.L2", fullName: "meta.v1.L1.L2.L3", depth: 3},
	}
	if len(enteredMsgs) != len(wantMsgs) || len(leftMsgs) != len(wantMsgs) {
		t.Fatalf("messages entered=%d left=%d, want %d", len(enteredMsgs), len(leftMsgs), len(wantMsgs))
	}
	for i, wm := range wantMsgs {
		mv := enteredMsgs[i]
		if !mv.HasName || mv.Name != wm.name ||
			mv.ParentScope != wm.parentScope || mv.FullName != wm.fullName || mv.Anchor != wm.fullName ||
			mv.Depth != wm.depth ||
			mv.Span != mv.Decl.Node().Span() || mv.Span.IsEmpty() ||
			metaSrc[mv.NameSpan.Start:mv.NameSpan.End] != wm.name {
			t.Fatalf("MessageVisit[%d] mismatch: got %+v, want %+v", i, mv, wm)
		}
	}
	wantLeftMsgOrder := []MessageVisit{enteredMsgs[1], enteredMsgs[3], enteredMsgs[2], enteredMsgs[0]}
	if !slices.Equal(leftMsgs, wantLeftMsgOrder) {
		t.Fatalf("LeaveMessage post-order = %+v, want %+v", leftMsgs, wantLeftMsgOrder)
	}

	// Assert GroupVisit fields and exact Depth (1, 2, 3).
	type wantGrp struct {
		name      string
		fldName   string
		scope     protoreflect.FullName
		fldFull   protoreflect.FullName
		msgFull   protoreflect.FullName
		isExt     bool
		wantDepth int
	}
	wantGrps := []wantGrp{
		{name: "L2Group", fldName: "l2group", scope: "meta.v1.L1", fldFull: "meta.v1.L1.l2group", msgFull: "meta.v1.L1.L2Group", isExt: false, wantDepth: 2},
		{name: "L3GroupInGroup", fldName: "l3groupingroup", scope: "meta.v1.L1.L2Group", fldFull: "meta.v1.L1.L2Group.l3groupingroup", msgFull: "meta.v1.L1.L2Group.L3GroupInGroup", isExt: false, wantDepth: 3},
		{name: "L3ExtGroup", fldName: "l3extgroup", scope: "meta.v1.L1.L2", fldFull: "meta.v1.L1.L2.l3extgroup", msgFull: "meta.v1.L1.L2.L3ExtGroup", isExt: true, wantDepth: 3},
		{name: "L1ExtGroup", fldName: "l1extgroup", scope: "meta.v1", fldFull: "meta.v1.l1extgroup", msgFull: "meta.v1.L1ExtGroup", isExt: true, wantDepth: 1},
	}
	if len(enteredGroups) != len(wantGrps) || len(leftGroups) != len(wantGrps) {
		t.Fatalf("groups entered=%d left=%d, want %d", len(enteredGroups), len(leftGroups), len(wantGrps))
	}
	for i, wg := range wantGrps {
		gv := enteredGroups[i]
		wantKind := SymbolField
		if wg.isExt {
			wantKind = SymbolExtension
		}
		if !gv.HasName || gv.Name != wg.name || gv.FieldName != wg.fldName ||
			gv.LexicalScope != wg.scope ||
			gv.FieldFullName != wg.fldFull || gv.MessageFullName != wg.msgFull ||
			gv.FieldAnchor != wg.fldFull || gv.MessageAnchor != wg.msgFull ||
			gv.FieldKind != wantKind || gv.IsExtension != wg.isExt || gv.Oneof != nil ||
			gv.Depth != wg.wantDepth ||
			gv.Span != gv.Decl.Node().Span() || gv.Span.IsEmpty() ||
			metaSrc[gv.NameSpan.Start:gv.NameSpan.End] != wg.name {
			t.Fatalf("GroupVisit[%d] mismatch: got %+v, want %+v", i, gv, wg)
		}
	}
	wantLeftGrpOrder := []GroupVisit{enteredGroups[1], enteredGroups[0], enteredGroups[2], enteredGroups[3]}
	if !slices.Equal(leftGroups, wantLeftGrpOrder) {
		t.Fatalf("LeaveGroup post-order = %+v, want %+v", leftGroups, wantLeftGrpOrder)
	}

	// Assert OneofVisit fields including 0-based Index (0 and 1), Span, NameSpan, ParentScope, FullName, Anchor.
	if len(enteredOneofs) != 2 || len(leftOneofs) != 2 {
		t.Fatalf("oneofs entered=%d left=%d, want 2", len(enteredOneofs), len(leftOneofs))
	}
	for i, wantName := range []string{"first_choice", "second_choice"} {
		ov := enteredOneofs[i]
		wantFull := protoreflect.FullName("meta.v1.L1." + wantName)
		if !ov.HasName || ov.Name != wantName || ov.Index != int32(i) ||
			ov.ParentScope != "meta.v1.L1" || ov.FullName != wantFull || ov.Anchor != wantFull ||
			ov.Span != ov.Decl.Node().Span() || ov.Span.IsEmpty() ||
			metaSrc[ov.NameSpan.Start:ov.NameSpan.End] != wantName ||
			leftOneofs[i] != ov {
			t.Fatalf("OneofVisit[%d] mismatch: enter=%+v leave=%+v", i, ov, leftOneofs[i])
		}
	}

	// Assert EnumVisit and EnumValueVisit fields across top-level and nested enums.
	if len(enteredEnums) != 2 || len(leftEnums) != 2 || len(enumVals) != 2 {
		t.Fatalf("enums entered=%d left=%d vals=%d, want 2, 2, 2", len(enteredEnums), len(leftEnums), len(enumVals))
	}
	checkEnumMeta := func(idx int, wantName string, wantParent, wantFull protoreflect.FullName, wantValName string, wantValFull protoreflect.FullName) {
		t.Helper()
		ev := enteredEnums[idx]
		if !ev.HasName || ev.Name != wantName ||
			ev.ParentScope != wantParent || ev.FullName != wantFull || ev.Anchor != wantFull ||
			ev.Span != ev.Decl.Node().Span() || ev.Span.IsEmpty() ||
			metaSrc[ev.NameSpan.Start:ev.NameSpan.End] != wantName ||
			leftEnums[idx] != ev {
			t.Fatalf("EnumVisit[%d] mismatch: enter=%+v leave=%+v", idx, ev, leftEnums[idx])
		}
		vv := enumVals[idx]
		if !vv.HasName || vv.Name != wantValName ||
			vv.Parent != wantParent || vv.EnumParent != wantFull ||
			vv.FullName != wantValFull || vv.Anchor != wantValFull ||
			vv.Span != vv.Decl.Node().Span() || vv.Span.IsEmpty() ||
			metaSrc[vv.NameSpan.Start:vv.NameSpan.End] != wantValName {
			t.Fatalf("EnumValueVisit[%d] mismatch: %+v", idx, vv)
		}
	}
	checkEnumMeta(0, "TopEnum", "meta.v1", "meta.v1.TopEnum", "TOP_V0", "meta.v1.TOP_V0")
	checkEnumMeta(1, "NestedEnum", "meta.v1.L1.L2", "meta.v1.L1.L2.NestedEnum", "NESTED_V0", "meta.v1.L1.L2.NESTED_V0")

	// Assert ServiceVisit and MethodVisit fields.
	if len(enteredSvcs) != 1 || len(leftSvcs) != 1 || len(methods) != 2 {
		t.Fatalf("services entered=%d left=%d methods=%d, want 1, 1, 2", len(enteredSvcs), len(leftSvcs), len(methods))
	}
	sv := enteredSvcs[0]
	if !sv.HasName || sv.Name != "MetaService" ||
		sv.Package != "meta.v1" || sv.FullName != "meta.v1.MetaService" || sv.Anchor != "meta.v1.MetaService" ||
		sv.Span != sv.Decl.Node().Span() || sv.Span.IsEmpty() ||
		metaSrc[sv.NameSpan.Start:sv.NameSpan.End] != "MetaService" ||
		leftSvcs[0] != sv {
		t.Fatalf("ServiceVisit mismatch: enter=%+v leave=%+v", sv, leftSvcs[0])
	}
	for i, wantMeth := range []string{"Unary", "Stream"} {
		mv := methods[i]
		wantFull := protoreflect.FullName("meta.v1.MetaService." + wantMeth)
		if !mv.HasName || mv.Name != wantMeth ||
			mv.ServiceFullName != "meta.v1.MetaService" || mv.FullName != wantFull || mv.Anchor != wantFull ||
			mv.Span != mv.Decl.Node().Span() || mv.Span.IsEmpty() ||
			metaSrc[mv.NameSpan.Start:mv.NameSpan.End] != wantMeth {
			t.Fatalf("MethodVisit[%d] mismatch: %+v", i, mv)
		}
	}

	// Assert CompactOptionsVisit.Field exact CST node identity on field options (and nil on non-field options),
	// both when OnField is set and when OnField is nil.
	checkCompactFieldNodes := func(visits []CompactOptionsVisit) {
		t.Helper()
		if len(visits) != 7 {
			t.Fatalf("CompactOptionsVisit count = %d, want 7", len(visits))
		}
		fieldOptionCount := 0
		for _, cv := range visits {
			if cv.Options.Node().IsZero() {
				t.Fatalf("CompactOptionsVisit has zero Options node: %+v", cv)
			}
			expectedFD, isRegularField := fieldDeclByAnchor[cv.Anchor]
			if isRegularField {
				fieldOptionCount++
				if cv.Field == nil || cv.Field.Node() != expectedFD.Node() {
					t.Fatalf("CompactOptionsVisit(%s) Field = %v, want exact node %v", cv.Anchor, cv.Field, expectedFD.Node())
				}
			} else if cv.Field != nil {
				t.Fatalf("non-field CompactOptionsVisit(%s) unexpectedly had non-nil Field: %v", cv.Anchor, cv.Field)
			}
		}
		if fieldOptionCount != 4 {
			t.Fatalf("field CompactOptionsVisit count = %d, want 4", fieldOptionCount)
		}
	}
	checkCompactFieldNodes(compactVisits)

	var compactVisitsWithoutOnField []CompactOptionsVisit
	WalkFile(metaTree, &FileVisitor{
		OnCompactOptions: func(cv CompactOptionsVisit) {
			compactVisitsWithoutOnField = append(compactVisitsWithoutOnField, cv)
		},
	})
	checkCompactFieldNodes(compactVisitsWithoutOnField)
}

func TestWalkFileBalancedLifecycleAndSymbolTableParityRapid(t *testing.T) {
	t.Parallel()

	astCfg := protogen.DefaultASTConfig()
	astCfg.Path = "gen.proto"
	astCfg.AllowEmptyPackage = true
	astCfg.IncludeComments = true
	astCfg.MaxDepth = 2
	astCfg.MaxNestedMessages = 2
	astCfg.MaxGroups = 2
	astCfg.MaxOneofs = 2
	astCfg.MaxEnums = 2
	astCfg.MaxServices = 1
	fileGen := protogen.FileASTGen(astCfg)

	type walkedSym struct {
		kind       SymbolKind
		parent     protoreflect.FullName
		enumParent protoreflect.FullName
		span       span.Span
		nameSpan   span.Span
	}

	rapid.Check(t, func(rt *rapid.T) {
		gf := fileGen.Draw(rt, "file")
		srcBytes := []byte(gf.Source)
		tree := syntax.Parse(srcBytes, syntax.Options{File: gf.Path})
		if tree.HasErrors() {
			rt.Fatalf("unexpected parse errors on generated AST:\n%s\ndiags: %v", gf.Source, tree.Diagnostics())
		}
		if gotPkg := EffectivePackage(tree); gotPkg != protoreflect.FullName(gf.Package) {
			rt.Fatalf("EffectivePackage = %q, want %q", gotPkg, gf.Package)
		}

		type stackFrame struct {
			tag   string
			depth int
		}
		var stack []stackFrame
		currentContainerDepth := func() int {
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].depth > 0 {
					return stack[i].depth
				}
			}
			return 0
		}

		walkedSymbols := make(map[protoreflect.FullName]walkedSym)
		recordSym := func(fn protoreflect.FullName, ws walkedSym) {
			rt.Helper()
			if prev, dup := walkedSymbols[fn]; dup {
				rt.Fatalf("duplicate symbol %q visited: prev=%+v cur=%+v\n%s", fn, prev, ws, gf.Source)
			}
			walkedSymbols[fn] = ws
		}

		WalkFile(tree, &FileVisitor{
			EnterMessage: func(mv MessageVisit) bool {
				wantDepth := currentContainerDepth() + 1
				if mv.Depth != wantDepth {
					rt.Fatalf("MessageVisit(%s).Depth = %d, want %d", mv.FullName, mv.Depth, wantDepth)
				}
				if !mv.HasName || gf.Source[mv.NameSpan.Start:mv.NameSpan.End] != mv.Name {
					rt.Fatalf("MessageVisit NameSpan mismatch: %+v", mv)
				}
				stack = append(stack, stackFrame{tag: "msg:" + string(mv.FullName), depth: mv.Depth})
				recordSym(mv.FullName, walkedSym{
					kind:     SymbolMessage,
					parent:   mv.ParentScope,
					span:     mv.Span,
					nameSpan: mv.NameSpan,
				})
				return true
			},
			LeaveMessage: func(mv MessageVisit) {
				want := "msg:" + string(mv.FullName)
				if len(stack) == 0 || stack[len(stack)-1].tag != want {
					rt.Fatalf("unbalanced LeaveMessage(%s), stack=%v", want, stack)
				}
				stack = stack[:len(stack)-1]
			},
			EnterGroup: func(gv GroupVisit) bool {
				wantDepth := currentContainerDepth() + 1
				if gv.Depth != wantDepth {
					rt.Fatalf("GroupVisit(%s).Depth = %d, want %d", gv.MessageFullName, gv.Depth, wantDepth)
				}
				if (gv.FieldKind == SymbolExtension) != gv.IsExtension {
					rt.Fatalf("GroupVisit.FieldKind=%v inconsistent with IsExtension=%v", gv.FieldKind, gv.IsExtension)
				}
				if !gv.HasName || gf.Source[gv.NameSpan.Start:gv.NameSpan.End] != gv.Name {
					rt.Fatalf("GroupVisit NameSpan mismatch: %+v", gv)
				}
				stack = append(stack, stackFrame{tag: "grp:" + string(gv.MessageFullName), depth: gv.Depth})
				recordSym(gv.MessageFullName, walkedSym{
					kind:     SymbolMessage,
					parent:   gv.LexicalScope,
					span:     gv.Span,
					nameSpan: gv.NameSpan,
				})
				recordSym(gv.FieldFullName, walkedSym{
					kind:     gv.FieldKind,
					parent:   gv.LexicalScope,
					span:     gv.Span,
					nameSpan: gv.NameSpan,
				})
				return true
			},
			LeaveGroup: func(gv GroupVisit) {
				want := "grp:" + string(gv.MessageFullName)
				if len(stack) == 0 || stack[len(stack)-1].tag != want {
					rt.Fatalf("unbalanced LeaveGroup(%s), stack=%v", want, stack)
				}
				stack = stack[:len(stack)-1]
			},
			EnterOneof: func(ov OneofVisit) bool {
				if !ov.HasName || gf.Source[ov.NameSpan.Start:ov.NameSpan.End] != ov.Name {
					rt.Fatalf("OneofVisit NameSpan mismatch: %+v", ov)
				}
				stack = append(stack, stackFrame{tag: "oneof:" + string(ov.FullName)})
				recordSym(ov.FullName, walkedSym{
					kind:     SymbolOneof,
					parent:   ov.ParentScope,
					span:     ov.Span,
					nameSpan: ov.NameSpan,
				})
				return true
			},
			LeaveOneof: func(ov OneofVisit) {
				want := "oneof:" + string(ov.FullName)
				if len(stack) == 0 || stack[len(stack)-1].tag != want {
					rt.Fatalf("unbalanced LeaveOneof(%s), stack=%v", want, stack)
				}
				stack = stack[:len(stack)-1]
			},
			EnterEnum: func(ev EnumVisit) bool {
				if !ev.HasName || gf.Source[ev.NameSpan.Start:ev.NameSpan.End] != ev.Name {
					rt.Fatalf("EnumVisit NameSpan mismatch: %+v", ev)
				}
				stack = append(stack, stackFrame{tag: "enum:" + string(ev.FullName)})
				recordSym(ev.FullName, walkedSym{
					kind:     SymbolEnum,
					parent:   ev.ParentScope,
					span:     ev.Span,
					nameSpan: ev.NameSpan,
				})
				return true
			},
			LeaveEnum: func(ev EnumVisit) {
				want := "enum:" + string(ev.FullName)
				if len(stack) == 0 || stack[len(stack)-1].tag != want {
					rt.Fatalf("unbalanced LeaveEnum(%s), stack=%v", want, stack)
				}
				stack = stack[:len(stack)-1]
			},
			EnterExtend: func(xv ExtendVisit) bool {
				if wantAnchor := descriptor.ScopeAnchor(xv.LexicalScope, ""); xv.Anchor != wantAnchor {
					rt.Fatalf("ExtendVisit.Anchor = %q, want %q", xv.Anchor, wantAnchor)
				}
				stack = append(stack, stackFrame{tag: "ext:" + string(xv.Anchor)})
				return true
			},
			LeaveExtend: func(xv ExtendVisit) {
				want := "ext:" + string(xv.Anchor)
				if len(stack) == 0 || stack[len(stack)-1].tag != want {
					rt.Fatalf("unbalanced LeaveExtend(%s), stack=%v", want, stack)
				}
				stack = stack[:len(stack)-1]
			},
			EnterService: func(sv ServiceVisit) bool {
				if !sv.HasName || gf.Source[sv.NameSpan.Start:sv.NameSpan.End] != sv.Name {
					rt.Fatalf("ServiceVisit NameSpan mismatch: %+v", sv)
				}
				stack = append(stack, stackFrame{tag: "svc:" + string(sv.FullName)})
				recordSym(sv.FullName, walkedSym{
					kind:     SymbolService,
					parent:   sv.Package,
					span:     sv.Span,
					nameSpan: sv.NameSpan,
				})
				return true
			},
			LeaveService: func(sv ServiceVisit) {
				want := "svc:" + string(sv.FullName)
				if len(stack) == 0 || stack[len(stack)-1].tag != want {
					rt.Fatalf("unbalanced LeaveService(%s), stack=%v", want, stack)
				}
				stack = stack[:len(stack)-1]
			},
			OnField: func(fv FieldVisit) {
				if (fv.Kind == SymbolExtension) != fv.IsExtension {
					rt.Fatalf("FieldVisit.Kind=%v inconsistent with IsExtension=%v", fv.Kind, fv.IsExtension)
				}
				if !fv.HasName || gf.Source[fv.NameSpan.Start:fv.NameSpan.End] != fv.Name {
					rt.Fatalf("FieldVisit NameSpan mismatch: %+v", fv)
				}
				recordSym(fv.FullName, walkedSym{
					kind:     fv.Kind,
					parent:   fv.LexicalScope,
					span:     fv.Span,
					nameSpan: fv.NameSpan,
				})
			},
			OnEnumValue: func(vv EnumValueVisit) {
				if !vv.HasName || gf.Source[vv.NameSpan.Start:vv.NameSpan.End] != vv.Name {
					rt.Fatalf("EnumValueVisit NameSpan mismatch: %+v", vv)
				}
				recordSym(vv.FullName, walkedSym{
					kind:       SymbolEnumValue,
					parent:     vv.Parent,
					enumParent: vv.EnumParent,
					span:       vv.Span,
					nameSpan:   vv.NameSpan,
				})
			},
			OnMethod: func(mv MethodVisit) {
				if !mv.HasName || gf.Source[mv.NameSpan.Start:mv.NameSpan.End] != mv.Name {
					rt.Fatalf("MethodVisit NameSpan mismatch: %+v", mv)
				}
				recordSym(mv.FullName, walkedSym{
					kind:     SymbolMethod,
					parent:   mv.ServiceFullName,
					span:     mv.Span,
					nameSpan: mv.NameSpan,
				})
			},
		})
		if len(stack) != 0 {
			rt.Fatalf("unclosed container stack after WalkFile: %v", stack)
		}

		// Bidirectional differential check against Compile's SymbolTable across all 5 syntax/edition levels.
		res, err := Compile([]string{gf.Path}, Options{
			Resolver:               source.MustNewMap(map[string][]byte{gf.Path: srcBytes}),
			IncludeStandardImports: true,
			IncludeImports:         true,
		})
		if err != nil {
			rt.Fatalf("Compile(%s) error: %v\n%s", gf.Path, err, gf.Source)
		}
		for fn, ws := range walkedSymbols {
			sym, ok := res.Symbols().LookupInFile(gf.Path, fn)
			if !ok || sym.Kind != ws.kind || sym.Parent != ws.parent || sym.EnumParent != ws.enumParent ||
				sym.Span != ws.span || sym.NameSpan != ws.nameSpan {
				rt.Fatalf("SymbolTable.LookupInFile(%q) = (%+v, %v), want %+v", fn, sym, ok, ws)
			}
		}
		authoredCount := 0
		for _, sym := range res.Symbols().regOrder {
			if sym.File != gf.Path || sym.Kind.IsPackage() || sym.IsMapEntry || sym.IsSynthetic {
				continue
			}
			authoredCount++
			if _, ok := walkedSymbols[sym.FullName]; !ok {
				rt.Fatalf("Compile registered authored symbol %+v missed by WalkFile\n%s", sym, gf.Source)
			}
		}
		if authoredCount != len(walkedSymbols) {
			rt.Fatalf("authored symbol count = %d, WalkFile count = %d", authoredCount, len(walkedSymbols))
		}
	})
}
