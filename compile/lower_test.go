package compile

import (
	"testing"

	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestLowerGroupsMapsProto3OptionalsJSONNamesAndDefaults(t *testing.T) {
	t.Parallel()

	// 1. Proto2 groups (message + extend + oneof), defaults (hex/octal/float/bytes/enum), and MapEntry lowering.
	p2Src := []byte(`syntax = "proto2";
package demo;

enum Color {
  RED = 1;
  GREEN = 2;
}

enum ZeroColor {
  ZERO = 0;
  ONE = 1;
}

message Holder {
  optional group SearchResult = 1 {
    required string url = 1 [default = "https://example.com"];
    optional int32 score = 2 [default = -0x10];
    optional double ratio = 3 [default = 0.1234567890123456];
    optional bytes raw = 4 [default = "\x00\xffA\n"];
    optional Color color = 5 [default = GREEN];
  }
  oneof choice {
    group InnerChoice = 2 {
      optional bool ok = 1 [default = true];
    }
  }
  map<string, ZeroColor> tags_1a = 3;
  extensions 100 to 200;
  reserved 10 to 20, 50;
  reserved "legacy_name";
}

extend Holder {
  optional group ExtGroup = 100 {
    optional uint32 count = 1 [default = 077];
  }
}
`)
	res, err := Compile([]string{"demo.proto"}, Options{
		Resolver:               source.MustNewMap(map[string][]byte{"demo.proto": p2Src}),
		IncludeStandardImports: true,
		IncludeImports:         false,
	})
	if err != nil {
		t.Fatalf("Compile(demo.proto) error: %v", err)
	}
	cf, ok := res.FileByPath("demo.proto")
	if !ok || cf.Descriptor() == nil {
		t.Fatalf("missing demo.proto CompiledFile/Descriptor")
	}
	fdp := cf.SourceProto()
	if fdp.Syntax != nil {
		t.Fatalf("Proto2 FileDescriptorProto.Syntax = %q, want nil", fdp.GetSyntax())
	}
	holder := fdp.GetMessageType()[0]
	if holder.GetField()[0].GetName() != "searchresult" || holder.GetField()[0].GetType() != descriptorpb.FieldDescriptorProto_TYPE_GROUP || holder.GetField()[0].GetTypeName() != ".demo.Holder.SearchResult" {
		t.Fatalf("group lowering mismatch: %+v", holder.GetField()[0])
	}
	// Check `a_1a` -> `Tags1aEntry` PascalCase digit rule.
	foundEntry := false
	for _, nm := range holder.GetNestedType() {
		if nm.GetName() == "Tags1aEntry" && nm.GetOptions().GetMapEntry() {
			foundEntry = true
		}
	}
	if !foundEntry {
		t.Fatalf("expected synthetic Tags1aEntry nested message on Holder, got %+v", holder.GetNestedType())
	}

	// Check canonicalized defaults on SearchResult.
	sr := holder.GetNestedType()[0]
	if sr.GetField()[1].GetDefaultValue() != "-16" {
		t.Fatalf("hex int32 default = %q, want \"-16\"", sr.GetField()[1].GetDefaultValue())
	}
	if sr.GetField()[2].GetDefaultValue() != "0.12345678901234559" {
		t.Fatalf("double 17-digit fallback default = %q, want \"0.12345678901234559\"", sr.GetField()[2].GetDefaultValue())
	}
	if sr.GetField()[3].GetDefaultValue() != `\000\377A\n` {
		t.Fatalf("bytes C-escaped default = %q, want %q", sr.GetField()[3].GetDefaultValue(), `\000\377A\n`)
	}
	if fdp.GetExtension()[0].GetName() != "extgroup" || fdp.GetMessageType()[1].GetName() != "ExtGroup" {
		t.Fatalf("top-level extend group lowering mismatch")
	}

	// 2. Proto3 synthetic `_<name>` oneof placement after real oneofs + `"X"` collision disambiguation.
	p3Src := []byte(`syntax = "proto3";
package p3;
message Item {
  optional int32 opt_a = 1;
  oneof real_oneof {
    string s = 2;
  }
  optional string opt_b = 3;
  optional int32 _lead = 4;
  optional int32 clash = 5;
  int32 _clash = 6;
  optional int32 oclash = 7;
  oneof _oclash {
    string os = 8;
  }
}
`)
	res3, err := Compile([]string{"p3.proto"}, Options{
		Resolver:               source.MustNewMap(map[string][]byte{"p3.proto": p3Src}),
		IncludeStandardImports: false,
		IncludeImports:         false,
	})
	if err != nil {
		t.Fatalf("Compile(p3.proto) error: %v", err)
	}
	item := res3.DirectFiles()[0].SourceProto().GetMessageType()[0]
	wantOneofs := []string{"real_oneof", "_oclash", "_opt_a", "_opt_b", "X_lead", "X_clash", "X_oclash"}
	if len(item.GetOneofDecl()) != len(wantOneofs) {
		t.Fatalf("proto3_optional synthetic oneof count = %d, want %d (%+v)", len(item.GetOneofDecl()), len(wantOneofs), item.GetOneofDecl())
	}
	for i, want := range wantOneofs {
		if got := item.GetOneofDecl()[i].GetName(); got != want {
			t.Fatalf("OneofDecl[%d] = %q, want %q", i, got, want)
		}
	}
}
