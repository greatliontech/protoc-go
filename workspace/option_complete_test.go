package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/source"
	"pgregory.net/rapid"
)

func TestCustomOptionAggregateDottedUnimportedAndDescriptorSetCompletions(t *testing.T) {
	t.Parallel()

	protodbConfigProto := []byte(`edition = "2023";
package protodb.v1;

// IndexKind enumerates collection index families.
enum IndexKind {
  INDEX_KIND_UNSPECIFIED = 0;
  // Ordered B+Tree secondary index.
  INDEX_KIND_ORDERED = 1;
  // Quantized SPANN vector index.
  INDEX_KIND_VECTOR = 2;
}

message CoveringSpec {
  // Covered scalar field names.
  repeated string fields = 1;
}
`)

	protodbAnnotationsProto := []byte(`edition = "2023";
package protodb.v1;

import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";
import "protodb/v1/config.proto";

message PKSpec {
  repeated string fields = 1;
  // Auto-generate UUIDv7 when empty.
  bool generated = 2;
}

message IndexSpec {
  string name = 1;
  IndexKind kind = 2;
  bool unique = 3;
  CoveringSpec covering = 4;
  map<string, string> labels = 5;
  google.protobuf.Any plugin_cfg = 6;
  extensions 100 to 199;
}

// ResourceOptions declares message-level collection constraints.
message ResourceOptions {
  // Alternating literal/placeholder AIP resource pattern.
  string pattern = 1;
  repeated string pk = 2;
  repeated IndexSpec indexes = 3;
}

extend IndexSpec {
  // Extra shard hint extension on IndexSpec.
  string shard_hint = 100;
}

extend google.protobuf.MessageOptions {
  // Collection resource configuration.
  ResourceOptions resource = 52804;
}

extend google.protobuf.FieldOptions {
  // Primary-key field annotation.
  PKSpec pk = 52801;
  // Secondary-index field annotation.
  IndexSpec index = 52802;
  bool immutable = 52805;
}
`)

	localHiddenProto := []byte(`edition = "2024";
package acme.hidden;

import "google/protobuf/descriptor.proto";

local message HiddenScope {
  extend google.protobuf.MessageOptions {
    string secret_ext = 52900;
  }
}

export message CustomEngineConfig {
  int32 ef_search = 1;
}
`)

	// Compile Google AIP-like annotations into a pre-built *descriptor.Set with
	// SourceCodeInfo retained and NO source files in Workspace's Resolver, proving
	// descriptor-set-only option completion works identically to on-the-fly .proto!
	aipCompileOpts := compile.DefaultOptions()
	aipCompileOpts.IncludeStandardImports = true
	aipCompileOpts.IncludeSourceInfo = true
	aipCompileOpts.RetainSourceOptions = true
	aipCompileOpts.Resolver = source.MustNewMap(map[string][]byte{
		"google/api/http.proto": []byte(`syntax = "proto3";
package google.api;

import "google/protobuf/descriptor.proto";

// HttpRule maps an RPC method to one or more HTTP REST endpoints.
message HttpRule {
  oneof pattern {
    // Maps to HTTP GET.
    string get = 2;
    // Maps to HTTP POST.
    string post = 4;
    // Maps to HTTP PUT.
    string put = 3;
  }
  string body = 7;
  repeated HttpRule additional_bindings = 11;
}

extend google.protobuf.MethodOptions {
  // REST HTTP binding for an RPC method.
  HttpRule http = 72295728;
}
`),
		"google/api/field_behavior.proto": []byte(`syntax = "proto3";
package google.api;

import "google/protobuf/descriptor.proto";

enum FieldBehavior {
  FIELD_BEHAVIOR_UNSPECIFIED = 0;
  // Field is required on requests.
  REQUIRED = 2;
  // Field is populated only by the server.
  OUTPUT_ONLY = 3;
  // Field uniquely identifies the resource.
  IDENTIFIER = 8;
}

message EndpointPolicy {
  repeated FieldBehavior behaviors = 1;
}

extend google.protobuf.FieldOptions {
  repeated FieldBehavior field_behavior = 1052;
  EndpointPolicy endpoint_policy = 1053;
}
`),
	})
	aipRes, err := compile.Compile([]string{
		"google/api/http.proto",
		"google/api/field_behavior.proto",
	}, aipCompileOpts)
	if err != nil {
		t.Fatalf("compiling AIP descriptor set: %v", err)
	}

	wsOpts := DefaultOptions()
	wsOpts.Resolver = source.MustNewMap(map[string][]byte{
		"protodb/v1/config.proto":      protodbConfigProto,
		"protodb/v1/annotations.proto": protodbAnnotationsProto,
		"acme/hidden.proto":            localHiddenProto,
		"acme/users/v1/user.proto":     []byte("edition = \"2023\";\npackage acme.users.v1;\n"),
	})
	wsOpts.Files = []string{"acme/hidden.proto", "acme/users/v1/user.proto"}
	wsOpts.ReadOnlyFiles = []string{"protodb/v1/config.proto", "protodb/v1/annotations.proto"}
	wsOpts.Descriptors = aipRes.Set()

	ws, err := New(wsOpts)
	if err != nil {
		t.Fatalf("workspace.New: %v", err)
	}
	baseSnap := ws.Snapshot()

	findItem := func(items []CompletionItem, label string) (CompletionItem, bool) {
		for _, it := range items {
			if it.Label == label {
				return it, true
			}
		}
		return CompletionItem{}, false
	}

	// 1. Unimported custom option completion from ReadOnlyFiles (`protodb`), WKTs (`go_features.proto`),
	//    and pre-built Descriptors (`google/api/field_behavior.proto`), while hiding Edition 2024 `local` extensions!
	unimportedSrc := `edition = "2023";
package acme.users.v1;

message User {
  option (
  string id = 1 [(];
}
`
	s1, _ := baseSnap.Update("acme/users/v1/user.proto", []byte(unimportedSrc))
	msgParenOff := strings.Index(unimportedSrc, "option (") + len("option (")
	msgOptItems, err := s1.Completions("acme/users/v1/user.proto", msgParenOff)
	if err != nil {
		t.Fatalf("Completions(unimported MessageOptions): %v", err)
	}
	resOpt, ok := findItem(msgOptItems, "(protodb.v1.resource)")
	if !ok {
		t.Fatalf("expected unimported (protodb.v1.resource) in %v", msgOptItems)
	}
	if resOpt.ImportPath != "protodb/v1/annotations.proto" {
		t.Fatalf("ImportPath = %q, want protodb/v1/annotations.proto", resOpt.ImportPath)
	}
	if !strings.Contains(resOpt.Documentation, "Collection resource configuration.") {
		t.Fatalf("expected leading doc comment on (protodb.v1.resource), got %q", resOpt.Documentation)
	}
	if _, leaked := findItem(msgOptItems, "(acme.hidden.HiddenScope.secret_ext)"); leaked {
		t.Fatalf("extension inside Edition 2024 local message leaked across files: %v", msgOptItems)
	}

	fldParenOff := strings.Index(unimportedSrc, "[(") + 2
	fldOptItems, err := s1.Completions("acme/users/v1/user.proto", fldParenOff)
	if err != nil {
		t.Fatalf("Completions(unimported FieldOptions): %v", err)
	}
	fbOpt, ok := findItem(fldOptItems, "(google.api.field_behavior)")
	if !ok || fbOpt.ImportPath != "google/api/field_behavior.proto" {
		t.Fatalf("expected unimported (google.api.field_behavior) from Descriptors with ImportPath, got %+v (ok=%v)", fbOpt, ok)
	}
	pkOpt, ok := findItem(fldOptItems, "(protodb.v1.pk)")
	if !ok || pkOpt.ImportPath != "protodb/v1/annotations.proto" {
		t.Fatalf("expected unimported (protodb.v1.pk) from ReadOnlyFiles, got %+v (ok=%v)", pkOpt, ok)
	}

	// Unimported `features.(pb.go)` from embedded canonical WKT `google/protobuf/go_features.proto`!
	unimportedFeatSrc := "edition = \"2023\";\npackage acme.users.v1;\noption features.(pb."
	sFeat, _ := baseSnap.Update("acme/users/v1/user.proto", []byte(unimportedFeatSrc))
	featItems, err := sFeat.Completions("acme/users/v1/user.proto", len(unimportedFeatSrc))
	if err != nil {
		t.Fatalf("Completions(unimported features.(pb.): %v", err)
	}
	goFeat, ok := findItem(featItems, "(pb.go)")
	if !ok || goFeat.ImportPath != "google/protobuf/go_features.proto" {
		t.Fatalf("expected (pb.go) with ImportPath=google/protobuf/go_features.proto, got %+v (ok=%v)", goFeat, ok)
	}

	// 2. Multi-line & unclosed `{ ... }` aggregate completion on `protodb.v1.resource` and nested `indexes`!
	unclosedAggSrc := `edition = "2023";
package acme.users.v1;

import "protodb/v1/annotations.proto";

message User {
  option (protodb.v1.resource) = {
    pattern: "tenants/{tenant}/users/{user}"
    `
	sAgg, _ := baseSnap.Update("acme/users/v1/user.proto", []byte(unclosedAggSrc))
	aggItems, err := sAgg.Completions("acme/users/v1/user.proto", len(unclosedAggSrc))
	if err != nil {
		t.Fatalf("Completions(unclosed resource aggregate): %v", err)
	}
	// Singular `pattern` is already present, so it MUST be suppressed while repeated `pk` and `indexes` remain!
	if _, dupSingular := findItem(aggItems, "pattern"); dupSingular {
		t.Fatalf("already-set singular field 'pattern' should be suppressed in %v", aggItems)
	}
	idxItem, ok := findItem(aggItems, "indexes")
	if !ok || idxItem.InsertText != "indexes: " {
		t.Fatalf("expected 'indexes' with InsertText 'indexes: ', got %+v (ok=%v)", idxItem, ok)
	}

	// Editing an existing key `pat|tern: "..."` in place MUST NOT append a duplicate `: `!
	inPlaceKeyOff := strings.Index(unclosedAggSrc, "pattern:") + 3
	inPlaceItems, err := sAgg.Completions("acme/users/v1/user.proto", inPlaceKeyOff)
	if err != nil {
		t.Fatalf("Completions(in-place key): %v", err)
	}
	patItem, ok := findItem(inPlaceItems, "pattern")
	if !ok || patItem.InsertText != "pattern" {
		t.Fatalf("expected in-place key edit InsertText='pattern' without duplicate colon, got %+v (ok=%v)", patItem, ok)
	}
	if !strings.Contains(patItem.Documentation, "Alternating literal/placeholder AIP resource pattern.") {
		t.Fatalf("expected field doc comment on pattern, got %q", patItem.Documentation)
	}

	// 3. Nested array-of-messages `indexes: [{ ... }]`, newline-safe enum value completion,
	//    colon-less `< ... >` message literal, `map<string, string>`, `[ext]`, and `Any` `[type.googleapis.com/...]`!
	nestedAggSrc := `edition = "2023";
package acme.users.v1;

import "protodb/v1/annotations.proto";

message User {
  option (protodb.v1.resource) = {
    indexes: [
      {
        name: "by_email"
        kind: 
        unique: true
        covering <
          
        >
        labels: {  }
        plugin_cfg: {
          [type.googleapis.com/acme.hidden.
        }
        [
      },
      {
        plugin_cfg: {
          [type.googleapis.com/acme.hidden.CustomEngineConfig]: {  }
        }
      }
    ]
  };
}
`
	sNested, _ := baseSnap.Update("acme/users/v1/user.proto", []byte(nestedAggSrc))

	// 3a. Cursor right after `kind: ` before `unique: true` on the next line!
	kindValOff := strings.Index(nestedAggSrc, "kind: ") + len("kind: ")
	kindValItems, err := sNested.Completions("acme/users/v1/user.proto", kindValOff)
	if err != nil {
		t.Fatalf("Completions(kind: ): %v", err)
	}
	vecItem, ok := findItem(kindValItems, "INDEX_KIND_VECTOR")
	if !ok {
		t.Fatalf("expected INDEX_KIND_VECTOR in %v", kindValItems)
	}
	if vecItem.ReplaceSpan.Start != kindValOff || vecItem.ReplaceSpan.End != kindValOff {
		t.Fatalf("newline value completion must not clobber next line's key: ReplaceSpan=%+v want {%d,%d}", vecItem.ReplaceSpan, kindValOff, kindValOff)
	}
	if !strings.Contains(vecItem.Documentation, "Quantized SPANN vector index.") {
		t.Fatalf("expected enum value doc comment on INDEX_KIND_VECTOR, got %q", vecItem.Documentation)
	}

	// 3b. Cursor inside colon-less `< ... >` angle-bracket message literal `covering < ... >`!
	covOff := strings.Index(nestedAggSrc, "covering <\n          ") + len("covering <\n          ")
	covItems, err := sNested.Completions("acme/users/v1/user.proto", covOff)
	if err != nil {
		t.Fatalf("Completions(covering < >): %v", err)
	}
	if fItem, ok := findItem(covItems, "fields"); !ok || !strings.Contains(fItem.Documentation, "Covered scalar field names.") {
		t.Fatalf("expected 'fields' with doc inside covering < ... >, got %v", covItems)
	}

	// 3c. Cursor inside `map<string, string>` entry `labels: { <cursor> }` -> `key`, `value`!
	mapEntryOff := strings.Index(nestedAggSrc, "labels: { ") + len("labels: { ")
	mapEntryItems, err := sNested.Completions("acme/users/v1/user.proto", mapEntryOff)
	if err != nil {
		t.Fatalf("Completions(map entry): %v", err)
	}
	if _, okK := findItem(mapEntryItems, "key"); !okK {
		t.Fatalf("expected 'key' inside map entry literal, got %v", mapEntryItems)
	}
	if _, okV := findItem(mapEntryItems, "value"); !okV {
		t.Fatalf("expected 'value' inside map entry literal, got %v", mapEntryItems)
	}

	// 3d. Cursor inside unclosed `[` extension key on `IndexSpec` (`extensions 100 to 199`)!
	extBrackOff := strings.Index(nestedAggSrc, "\n        [\n") + len("\n        [")
	extBrackItems, err := sNested.Completions("acme/users/v1/user.proto", extBrackOff)
	if err != nil {
		t.Fatalf("Completions([ext] inside IndexSpec): %v", err)
	}
	if shItem, ok := findItem(extBrackItems, "[protodb.v1.shard_hint]"); !ok || shItem.InsertText != "[protodb.v1.shard_hint]: " {
		t.Fatalf("expected [protodb.v1.shard_hint] with ': ' suffix, got %v", extBrackItems)
	}

	// 3e. Cursor inside `google.protobuf.Any` `[type.googleapis.com/acme.hidden.` -> completes exported `CustomEngineConfig` (with ImportPath) and hides local `HiddenScope`!
	anyOff := strings.Index(nestedAggSrc, "[type.googleapis.com/acme.hidden.") + len("[type.googleapis.com/acme.hidden.")
	anyItems, err := sNested.Completions("acme/users/v1/user.proto", anyOff)
	if err != nil {
		t.Fatalf("Completions(Any type URL): %v", err)
	}
	anyCfg, ok := findItem(anyItems, "[type.googleapis.com/acme.hidden.CustomEngineConfig]")
	if !ok || anyCfg.ImportPath != "acme/hidden.proto" {
		t.Fatalf("expected Any CustomEngineConfig with ImportPath=acme/hidden.proto, got %+v (ok=%v)", anyCfg, ok)
	}
	if _, leaked := findItem(anyItems, "[type.googleapis.com/acme.hidden.HiddenScope]"); leaked {
		t.Fatalf("local message HiddenScope leaked into Any type URL completions: %v", anyItems)
	}

	// 3f. Cursor inside expanded Any body `[type.googleapis.com/acme.hidden.CustomEngineConfig]: { <cursor> }` -> `ef_search`!
	anyBodyOff := strings.Index(nestedAggSrc, "[type.googleapis.com/acme.hidden.CustomEngineConfig]: { ") + len("[type.googleapis.com/acme.hidden.CustomEngineConfig]: { ")
	anyBodyItems, err := sNested.Completions("acme/users/v1/user.proto", anyBodyOff)
	if err != nil {
		t.Fatalf("Completions(expanded Any body): %v", err)
	}
	if _, ok := findItem(anyBodyItems, "ef_search"); !ok {
		t.Fatalf("expected 'ef_search' inside expanded Any payload, got %v", anyBodyItems)
	}

	// 4. Compact field option aggregate `[(protodb.v1.pk) = { generated: <cursor> }]` + dotted LHS sub-paths!
	compactAndDottedSrc := `edition = "2023";
package acme.users.v1;

import "protodb/v1/annotations.proto";

message User {
  option (protodb.v1.resource).;
  string id = 1 [(protodb.v1.pk) = { generated:  }, (protodb.v1.index).covering.];
}
`
	sCD, _ := baseSnap.Update("acme/users/v1/user.proto", []byte(compactAndDottedSrc))

	dotResOff := strings.Index(compactAndDottedSrc, "option (protodb.v1.resource).") + len("option (protodb.v1.resource).")
	dotResItems, err := sCD.Completions("acme/users/v1/user.proto", dotResOff)
	if err != nil {
		t.Fatalf("Completions(dotted resource.): %v", err)
	}
	if _, ok := findItem(dotResItems, "pattern"); !ok {
		t.Fatalf("expected 'pattern' on (protodb.v1.resource)., got %v", dotResItems)
	}

	pkBoolOff := strings.Index(compactAndDottedSrc, "generated: ") + len("generated: ")
	pkBoolItems, err := sCD.Completions("acme/users/v1/user.proto", pkBoolOff)
	if err != nil {
		t.Fatalf("Completions(pk generated: ): %v", err)
	}
	if _, okT := findItem(pkBoolItems, "true"); !okT {
		t.Fatalf("expected 'true' for bool generated field, got %v", pkBoolItems)
	}

	dotCovOff := strings.Index(compactAndDottedSrc, "(protodb.v1.index).covering.") + len("(protodb.v1.index).covering.")
	dotCovItems, err := sCD.Completions("acme/users/v1/user.proto", dotCovOff)
	if err != nil {
		t.Fatalf("Completions((protodb.v1.index).covering.): %v", err)
	}
	if _, ok := findItem(dotCovItems, "fields"); !ok {
		t.Fatalf("expected 'fields' on (protodb.v1.index).covering., got %v", dotCovItems)
	}

	// 5. Google AIP `HttpRule` oneof sibling suppression + `additional_bindings` reset + repeated enum list `[REQUIRED, <cursor>]`!
	aipUsageSrc := `syntax = "proto3";
package acme.users.v1;

import "google/api/http.proto";
import "google/api/field_behavior.proto";

message GetUserRequest {
  string name = 1 [(google.api.endpoint_policy) = { behaviors: [REQUIRED, ] }];
}

message User {}

service UserService {
  rpc GetUser(GetUserRequest) returns (User) {
    option (google.api.http) = {
      get: "/v1/{name=users/*}"
      
      additional_bindings: [
        {  }
      ]
    };
  }
}
`
	sAIP, _ := baseSnap.Update("acme/users/v1/user.proto", []byte(aipUsageSrc))

	// 5a. Sibling position inside outer `HttpRule` where `get` is already set:
	//     `get`, `post`, and `put` (same `pattern` oneof) MUST be suppressed, while `body` and `additional_bindings` remain!
	httpSiblingOff := strings.Index(aipUsageSrc, "get: \"/v1/{name=users/*}\"\n      ") + len("get: \"/v1/{name=users/*}\"\n      ")
	httpSiblingItems, err := sAIP.Completions("acme/users/v1/user.proto", httpSiblingOff)
	if err != nil {
		t.Fatalf("Completions(HttpRule sibling): %v", err)
	}
	for _, suppressed := range []string{"get", "post", "put"} {
		if _, found := findItem(httpSiblingItems, suppressed); found {
			t.Fatalf("oneof sibling %q should be suppressed when 'get' is already set: %v", suppressed, httpSiblingItems)
		}
	}
	if _, ok := findItem(httpSiblingItems, "body"); !ok {
		t.Fatalf("expected 'body' in HttpRule completions, got %v", httpSiblingItems)
	}
	if _, ok := findItem(httpSiblingItems, "additional_bindings"); !ok {
		t.Fatalf("expected 'additional_bindings' in HttpRule completions, got %v", httpSiblingItems)
	}

	// 5b. Inside `additional_bindings: [{ <cursor> }]`, a fresh `HttpRule` scope restores `get`, `post`, `put`!
	addBindOff := strings.Index(aipUsageSrc, "additional_bindings: [\n        { ") + len("additional_bindings: [\n        { ")
	addBindItems, err := sAIP.Completions("acme/users/v1/user.proto", addBindOff)
	if err != nil {
		t.Fatalf("Completions(additional_bindings HttpRule): %v", err)
	}
	for _, wantMethod := range []string{"get", "post", "put", "body"} {
		it, ok := findItem(addBindItems, wantMethod)
		if !ok {
			t.Fatalf("expected %q inside fresh additional_bindings HttpRule, got %v", wantMethod, addBindItems)
		}
		if wantMethod == "get" && !strings.Contains(it.Documentation, "Maps to HTTP GET.") {
			t.Fatalf("expected SourceCodeInfo doc from pre-built Descriptors on 'get', got %q", it.Documentation)
		}
	}

	// 5c. Inside repeated enum list `behaviors: [REQUIRED, <cursor>]`!
	behArrOff := strings.Index(aipUsageSrc, "[REQUIRED, ") + len("[REQUIRED, ")
	behArrItems, err := sAIP.Completions("acme/users/v1/user.proto", behArrOff)
	if err != nil {
		t.Fatalf("Completions(repeated enum array): %v", err)
	}
	idEv, ok := findItem(behArrItems, "IDENTIFIER")
	if !ok || !strings.Contains(idEv.Documentation, "uniquely identifies") {
		t.Fatalf("expected IDENTIFIER with SourceCodeInfo doc in repeated enum array, got %+v (ok=%v, all=%v)", idEv, ok, behArrItems)
	}
}

func TestOptionAggregateOneofSingularAndSpanSafetyRapid(t *testing.T) {
	t.Parallel()

	schemaProto := []byte(`edition = "2023";
package prop.opt;

import "google/protobuf/descriptor.proto";

enum Mode {
  MODE_UNSPECIFIED = 0;
  MODE_FAST = 1;
  MODE_SAFE = 2;
}

message SubCfg {
  string label = 1;
  bool enabled = 2;
}

message RuleCfg {
  string title = 1;
  bool strict = 2;
  Mode mode = 3;
  repeated string tags = 4;
  repeated SubCfg subs = 5;
  oneof target {
    string path_glob = 6;
    string regex = 7;
  }
}

extend google.protobuf.MessageOptions {
  RuleCfg rule = 50001;
}
`)

	rapid.Check(t, func(rt *rapid.T) {
		setTitle := rapid.Bool().Draw(rt, "set_title")
		setOneof := rapid.IntRange(0, 2).Draw(rt, "set_oneof") // 0=none, 1=path_glob, 2=regex
		unclosed := rapid.Bool().Draw(rt, "unclosed")

		var b strings.Builder
		b.WriteString("edition = \"2023\";\npackage app;\nimport \"prop/opt.proto\";\nmessage M {\n  option (prop.opt.rule) = {\n")
		if setTitle {
			b.WriteString("    title: \"hello\"\n")
		}
		switch setOneof {
		case 1:
			b.WriteString("    path_glob: \"*.proto\"\n")
		case 2:
			b.WriteString("    regex: \"^a\"\n")
		}
		b.WriteString("    ")
		cursorOff := b.Len()
		if !unclosed {
			b.WriteString("\n  };\n}\n")
		}
		src := []byte(b.String())

		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"prop/opt.proto": schemaProto,
				"app.proto":      src,
			}),
			Files:                  []string{"app.proto"},
			ReadOnlyFiles:          []string{"prop/opt.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatalf("New: %v", err)
		}
		snap := ws.Snapshot()
		items, err := snap.Completions("app.proto", cursorOff)
		if err != nil {
			rt.Fatalf("Completions at cursorOff=%d: %v", cursorOff, err)
		}

		labels := make(map[string]CompletionItem, len(items))
		for _, it := range items {
			if it.ReplaceSpan.Start < 0 || it.ReplaceSpan.End < it.ReplaceSpan.Start || it.ReplaceSpan.End > len(src) {
				rt.Fatalf("invalid ReplaceSpan %+v for len=%d", it.ReplaceSpan, len(src))
			}
			if cursorOff < it.ReplaceSpan.Start || cursorOff > it.ReplaceSpan.End {
				rt.Fatalf("ReplaceSpan %+v does not contain cursorOff=%d", it.ReplaceSpan, cursorOff)
			}
			labels[it.Label] = it
		}

		if setTitle {
			if _, bad := labels["title"]; bad {
				rt.Fatalf("singular field 'title' re-suggested when already set: %v", items)
			}
		} else if _, ok := labels["title"]; !ok {
			rt.Fatalf("expected 'title' when unset, got %v", items)
		}

		if setOneof != 0 {
			if _, bad := labels["path_glob"]; bad {
				rt.Fatalf("oneof member 'path_glob' re-suggested when oneof already set: %v", items)
			}
			if _, bad := labels["regex"]; bad {
				rt.Fatalf("oneof member 'regex' re-suggested when oneof already set: %v", items)
			}
		} else {
			if _, ok := labels["path_glob"]; !ok {
				rt.Fatalf("expected 'path_glob' when oneof unset")
			}
			if _, ok := labels["regex"]; !ok {
				rt.Fatalf("expected 'regex' when oneof unset")
			}
		}

		// Repeated fields must always remain available even when singular/oneof fields are set.
		if _, ok := labels["tags"]; !ok {
			rt.Fatalf("expected repeated field 'tags' to remain available")
		}
		if _, ok := labels["subs"]; !ok {
			rt.Fatalf("expected repeated field 'subs' to remain available")
		}

		// Also probe arbitrary byte offsets across src to prove zero panics and valid spans everywhere.
		probeOff := rapid.IntRange(0, len(src)).Draw(rt, "probe_off")
		anyItems, err := snap.Completions("app.proto", probeOff)
		if err != nil {
			rt.Fatalf("Completions at probeOff=%d: %v", probeOff, err)
		}
		for _, it := range anyItems {
			if it.ReplaceSpan.Start < 0 || it.ReplaceSpan.End < it.ReplaceSpan.Start || it.ReplaceSpan.End > len(src) {
				rt.Fatalf("invalid ReplaceSpan %+v at probeOff=%d", it.ReplaceSpan, probeOff)
			}
			if probeOff < it.ReplaceSpan.Start || probeOff > it.ReplaceSpan.End {
				rt.Fatalf("ReplaceSpan %+v does not contain probeOff=%d", it.ReplaceSpan, probeOff)
			}
		}
	})
}

func TestOptionAggregateEdgeCasesScopingVisibilityAndRepeatedTraversal(t *testing.T) {
	t.Parallel()

	roSchema := []byte(`edition = "2024";
package protodb.v1;

import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";

export enum IndexKind {
  INDEX_KIND_UNSPECIFIED = 0;
  INDEX_KIND_ORDERED = 1;
  INDEX_KIND_DEPRECATED = 2 [deprecated = true];
}

export message CoveringSpec {
  repeated string fields = 1;
}

local message LocalContainer {
  export message NestedExportedPayload {
    string detail = 1;
  }
}

export message WireSet {
  option message_set_wire_format = true;
  extensions 4 to max;
}

export message WireExt {
  string tag = 1;
  extend WireSet {
    WireExt wire_ext = 10;
  }
}

export message WireExt2 {
  string tag2 = 1;
  extend WireSet {
    WireExt2 wire_ext2 = 11;
  }
}

export message IndexSpec {
  string name = 1;
  IndexKind kind = 2;
  bool unique = 3;
  CoveringSpec covering = 4;
  map<string, string> labels = 5;
  google.protobuf.Any plugin_cfg = 6;
  WireSet wire_set = 7;
  extensions 100 to 199;
}

export message ResourceOptions {
  string pattern = 1;
  repeated IndexSpec indexes = 2;
}

extend IndexSpec {
  string shard_hint = 100;
  repeated string extra_tags = 101;
}

extend google.protobuf.MessageOptions {
  ResourceOptions resource = 52804;
}

extend google.protobuf.FieldOptions {
  IndexSpec index = 52802;
}
`)

	optOnlyProto := []byte(`edition = "2024";
package acme.optonly;

import "google/protobuf/descriptor.proto";

export message OptionOnlyPayload {
  string secret = 1;
}

extend google.protobuf.MessageOptions {
  bool marker = 52910;
}
`)

	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"protodb/v1/options.proto": roSchema,
			"acme/optonly.proto":       optOnlyProto,
			"acme/users/v1/user.proto": []byte("edition = \"2024\";\npackage acme.users.v1;\n"),
		}),
		Files:                  []string{"acme/optonly.proto", "acme/users/v1/user.proto"},
		ReadOnlyFiles:          []string{"protodb/v1/options.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	base := ws.Snapshot()

	findItem := func(items []CompletionItem, label string) (CompletionItem, bool) {
		for _, it := range items {
			if it.Label == label {
				return it, true
			}
		}
		return CompletionItem{}, false
	}

	// 1. Single-line whitespace gap after `:` (`{ kind: | unique: true }`) and whitespace before `:` (`{ kind  : ... }`).
	gapSrc := `edition = "2024";
package acme.users.v1;
import "protodb/v1/options.proto";
export message User {
  string email = 1 [(protodb.v1.index) = { kind:  unique: true }];
  string code = 2 [(protodb.v1.index) = { kind  : INDEX_KIND_ORDERED }];
}
`
	sGap, _ := base.Update("acme/users/v1/user.proto", []byte(gapSrc))
	afterColonGap := strings.Index(gapSrc, "kind: ") + len("kind: ")
	gapItems, err := sGap.Completions("acme/users/v1/user.proto", afterColonGap)
	if err != nil {
		t.Fatalf("Completions(single-line gap): %v", err)
	}
	ordItem, ok := findItem(gapItems, "INDEX_KIND_ORDERED")
	if !ok || ordItem.ReplaceSpan.Start != afterColonGap || ordItem.ReplaceSpan.End != afterColonGap {
		t.Fatalf("single-line gap ReplaceSpan=%+v (ok=%v), want zero-width at %d", ordItem.ReplaceSpan, ok, afterColonGap)
	}
	depItem, ok := findItem(gapItems, "INDEX_KIND_DEPRECATED")
	if !ok || !depItem.Deprecated {
		t.Fatalf("expected Deprecated=true on INDEX_KIND_DEPRECATED, got %+v (ok=%v)", depItem, ok)
	}

	beforeColonWS := strings.Index(gapSrc, "kind  :") + len("kind ")
	wsBeforeColonItems, err := sGap.Completions("acme/users/v1/user.proto", beforeColonWS)
	if err != nil || len(wsBeforeColonItems) != 0 {
		t.Fatalf("expected 0 completions in whitespace before ':', got %v (err=%v)", wsBeforeColonItems, err)
	}

	// 2. Unclosed `[` before subsequent `[ext]` or `covering: []` must NOT clobber following fields,
	//    must suppress already-set singular `[protodb.v1.shard_hint]`, and must allow completing `cov|ering`!
	unclosedBrackSrc := `edition = "2024";
package acme.users.v1;
import "protodb/v1/options.proto";
export message User {
  string email = 1 [(protodb.v1.index) = {
    [protodb.v1.
    [protodb.v1.shard_hint]: "by_tenant"
  }];
  string handle = 2 [(protodb.v1.index) = {
    [
    covering: []
  }];
}
`
	sUB, _ := base.Update("acme/users/v1/user.proto", []byte(unclosedBrackSrc))
	ubOff1 := strings.Index(unclosedBrackSrc, "[protodb.v1.\n") + len("[protodb.v1.")
	ubItems1, err := sUB.Completions("acme/users/v1/user.proto", ubOff1)
	if err != nil {
		t.Fatalf("Completions(unclosed [protodb.v1.): %v", err)
	}
	if _, dupExt := findItem(ubItems1, "[protodb.v1.shard_hint]"); dupExt {
		t.Fatalf("singular sibling extension [protodb.v1.shard_hint] should be suppressed: %v", ubItems1)
	}
	extraTagsItem, ok := findItem(ubItems1, "[protodb.v1.extra_tags]")
	if !ok || extraTagsItem.InsertText != "[protodb.v1.extra_tags]: " {
		t.Fatalf("expected repeated [protodb.v1.extra_tags] with ': ' suffix, got %+v (ok=%v)", extraTagsItem, ok)
	}
	patchedUB1, err := ApplyEdits([]byte(unclosedBrackSrc), []TextEdit{{Span: extraTagsItem.ReplaceSpan, NewText: extraTagsItem.InsertText}})
	if err != nil || !strings.Contains(string(patchedUB1), "[protodb.v1.extra_tags]: \n    [protodb.v1.shard_hint]: \"by_tenant\"") {
		t.Fatalf("unclosed bracket ReplaceSpan clobbered subsequent field:\n%s (err=%v)", string(patchedUB1), err)
	}

	ubOff2 := strings.Index(unclosedBrackSrc, "    [\n    covering:") + len("    [")
	ubItems2, err := sUB.Completions("acme/users/v1/user.proto", ubOff2)
	if err != nil {
		t.Fatalf("Completions(unclosed [ before covering): %v", err)
	}
	shItem2, ok := findItem(ubItems2, "[protodb.v1.shard_hint]")
	if !ok {
		t.Fatalf("expected [protodb.v1.shard_hint] at unclosed [, got %v", ubItems2)
	}
	patchedUB2, err := ApplyEdits([]byte(unclosedBrackSrc), []TextEdit{{Span: shItem2.ReplaceSpan, NewText: shItem2.InsertText}})
	if err != nil || !strings.Contains(string(patchedUB2), "[protodb.v1.shard_hint]: \n    covering: []") {
		t.Fatalf("unclosed [ before covering clobbered covering:\n%s (err=%v)", string(patchedUB2), err)
	}

	covOnNextLineOff := strings.Index(unclosedBrackSrc, "covering: []") + 3
	covNextItems, err := sUB.Completions("acme/users/v1/user.proto", covOnNextLineOff)
	if err != nil {
		t.Fatalf("Completions(cov|ering after unclosed [): %v", err)
	}
	if covKey, ok := findItem(covNextItems, "covering"); !ok || covKey.InsertText != "covering" {
		t.Fatalf("expected in-place 'covering' key completion on line after unclosed [, got %v", covNextItems)
	}

	// 3. Cross-package `[ext]` inside aggregate MUST emit canonical `[acme.users.v1.tenant_key]`
	//    (not `[tenant_key]`, which would fail to resolve against `protodb.v1.IndexSpec`),
	//    and `MessageSet` `[WireExt]` resolves relative to `protodb.v1.WireSet`!
	crossPkgExtSrc := `edition = "2024";
package acme.users.v1;
import "protodb/v1/options.proto";

extend protodb.v1.IndexSpec {
  string tenant_key = 150;
}

export message User {
  string id = 1 [(protodb.v1.index) = {
    [
    wire_set: { [WireExt]: {  } }
  }];
}
`
	sCross, _ := base.Update("acme/users/v1/user.proto", []byte(crossPkgExtSrc))
	crossBrackOff := strings.Index(crossPkgExtSrc, "    [\n    wire_set") + len("    [")
	crossItems, err := sCross.Completions("acme/users/v1/user.proto", crossBrackOff)
	if err != nil {
		t.Fatalf("Completions(cross-package [ext]): %v", err)
	}
	if _, badShort := findItem(crossItems, "[tenant_key]"); badShort {
		t.Fatalf("cross-package aggregate [ext] emitted uncompilable [tenant_key]: %v", crossItems)
	}
	if _, ok := findItem(crossItems, "[acme.users.v1.tenant_key]"); !ok {
		t.Fatalf("expected canonical [acme.users.v1.tenant_key], got %v", crossItems)
	}

	wireBodyOff := strings.Index(crossPkgExtSrc, "[WireExt]: { ") + len("[WireExt]: { ")
	wireBodyItems, err := sCross.Completions("acme/users/v1/user.proto", wireBodyOff)
	if err != nil {
		t.Fatalf("Completions(MessageSet [WireExt] body): %v", err)
	}
	if _, ok := findItem(wireBodyItems, "tag"); !ok {
		t.Fatalf("expected 'tag' inside MessageSet [WireExt] body, got %v", wireBodyItems)
	}

	// Verify `wire_set: { [` offers `[protodb.v1.WireExt.wire_ext]` when unset, and suppresses it when `[WireExt]` is already set!
	msCleanSrc := `edition = "2024";
package acme.users.v1;
import "protodb/v1/options.proto";
export message User {
  string id = 1 [(protodb.v1.index) = {
    wire_set: {
      [
    }
  }];
}
`
	sMSClean, _ := base.Update("acme/users/v1/user.proto", []byte(msCleanSrc))
	msCleanOff := strings.Index(msCleanSrc, "      [\n") + len("      [")
	msCleanItems, err := sMSClean.Completions("acme/users/v1/user.proto", msCleanOff)
	if err != nil {
		t.Fatalf("Completions(MessageSet empty [): %v", err)
	}
	if _, ok := findItem(msCleanItems, "[protodb.v1.WireExt.wire_ext]"); !ok {
		t.Fatalf("expected [protodb.v1.WireExt.wire_ext] in empty MessageSet literal, got %v", msCleanItems)
	}

	msDupSrc := `edition = "2024";
package acme.users.v1;
import "protodb/v1/options.proto";
export message User {
  string id = 1 [(protodb.v1.index) = {
    wire_set: {
      [WireExt]: { tag: "a" },
      [
    }
  }];
}
`
	sMSDup, _ := base.Update("acme/users/v1/user.proto", []byte(msDupSrc))
	msDupOff := strings.Index(msDupSrc, "      [\n") + len("      [")
	msDupItems, err := sMSDup.Completions("acme/users/v1/user.proto", msDupOff)
	if err != nil {
		t.Fatalf("Completions(MessageSet duplicate sibling [): %v", err)
	}
	if _, badDup := findItem(msDupItems, "[protodb.v1.WireExt.wire_ext]"); badDup {
		t.Fatalf("singular MessageSet extension [protodb.v1.WireExt.wire_ext] was not suppressed when [WireExt] is already set: %v", msDupItems)
	}
	if _, ok := findItem(msDupItems, "[protodb.v1.WireExt2.wire_ext2]"); !ok {
		t.Fatalf("expected unused sibling [protodb.v1.WireExt2.wire_ext2] in MessageSet literal, got %v", msDupItems)
	}

	// 4. `google.protobuf.Any` sibling conflict suppression, `import option` isolation,
	//    `ReadOnlyFiles` messages, and `export` nested inside `local` message!
	anyConflictSrc := `edition = "2024";
package acme.users.v1;
import option "acme/optonly.proto";
import "protodb/v1/options.proto";

export message User {
  string a = 1 [(protodb.v1.index) = {
    plugin_cfg: {
      [type.googleapis.com/protodb.v1.CoveringSpec]: { fields: ["x"] }
      
    }
  }];
  string b = 2 [(protodb.v1.index) = {
    plugin_cfg: {
      [type.googleapis.com/
    }
  }];
}
`
	sAny, _ := base.Update("acme/users/v1/user.proto", []byte(anyConflictSrc))
	anySetSiblingOff := strings.Index(anyConflictSrc, "fields: [\"x\"] }\n      ") + len("fields: [\"x\"] }\n      ")
	anySetSiblingItems, err := sAny.Completions("acme/users/v1/user.proto", anySetSiblingOff)
	if err != nil || len(anySetSiblingItems) != 0 {
		t.Fatalf("expected 0 Any sibling completions once [type.googleapis.com/...] is set, got %v (err=%v)", anySetSiblingItems, err)
	}

	anyOpenOff := strings.Index(anyConflictSrc, "[type.googleapis.com/\n") + len("[type.googleapis.com/")
	anyOpenItems, err := sAny.Completions("acme/users/v1/user.proto", anyOpenOff)
	if err != nil {
		t.Fatalf("Completions(Any open URL): %v", err)
	}
	if _, ok := findItem(anyOpenItems, "[type.googleapis.com/protodb.v1.LocalContainer.NestedExportedPayload]"); !ok {
		t.Fatalf("expected export message nested inside local message in Any completions, got %v", anyOpenItems)
	}
	if _, leakedOpt := findItem(anyOpenItems, "[type.googleapis.com/acme.optonly.OptionOnlyPayload]"); leakedOpt {
		t.Fatalf("import option message leaked into Any payload completions: %v", anyOpenItems)
	}
	if _, leakedDesc := findItem(anyOpenItems, "[type.googleapis.com/google.protobuf.DescriptorProto]"); leakedDesc {
		t.Fatalf("internal metadata WKT DescriptorProto leaked into default Any payload completions: %v", anyOpenItems)
	}

	// 5. Intermediate dotted LHS traversal across repeated/map message fields MUST return nil,
	//    whereas terminal leaf `(protodb.v1.resource).indexes = ` offers `{}` and short-name `(res` matches `(protodb.v1.resource)`!
	repDotSrc := `edition = "2024";
package acme.users.v1;
import "protodb/v1/options.proto";
export message User {
  option (protodb.v1.resource).indexes.;
  option (protodb.v1.resource).indexes = ;
  option (res
  string id = 1 [(protodb.v1.index).labels.];
}
`
	sRep, _ := base.Update("acme/users/v1/user.proto", []byte(repDotSrc))
	repMidOff := strings.Index(repDotSrc, "indexes.;") + len("indexes.")
	if items, err := sRep.Completions("acme/users/v1/user.proto", repMidOff); err != nil || len(items) != 0 {
		t.Fatalf("expected 0 completions after repeated message dot '(resource).indexes.', got %v (err=%v)", items, err)
	}
	mapMidOff := strings.Index(repDotSrc, "labels.]") + len("labels.")
	if items, err := sRep.Completions("acme/users/v1/user.proto", mapMidOff); err != nil || len(items) != 0 {
		t.Fatalf("expected 0 completions after map field dot '(index).labels.', got %v (err=%v)", items, err)
	}
	repLeafOff := strings.Index(repDotSrc, "indexes = ;") + len("indexes = ")
	repLeafItems, err := sRep.Completions("acme/users/v1/user.proto", repLeafOff)
	if err != nil {
		t.Fatalf("Completions(indexes = ): %v", err)
	}
	if _, ok := findItem(repLeafItems, "{}"); !ok {
		t.Fatalf("expected '{}' at terminal leaf '(resource).indexes = ', got %v", repLeafItems)
	}
	shortOptOff := strings.Index(repDotSrc, "option (res") + len("option (res")
	shortOptItems, err := sRep.Completions("acme/users/v1/user.proto", shortOptOff)
	if err != nil {
		t.Fatalf("Completions(option (res): %v", err)
	}
	if _, ok := findItem(shortOptItems, "(protodb.v1.resource)"); !ok {
		t.Fatalf("expected short-name match (protodb.v1.resource) for 'option (res', got %v", shortOptItems)
	}

	// 6. Nested extension scoping on MessageOptions (`(M.nested_opt)`, not `(nested_opt)`)
	//    and bracketed aggregate `[Container.nested_ext]` (not `[nested_ext]`)!
	nestedScopeSrc := `edition = "2024";
package acme.users.v1;
import "google/protobuf/descriptor.proto";

export message Container {
  extensions 100 to 200;
  extend Container {
    int32 nested_ext = 101;
  }
}

extend google.protobuf.FieldOptions {
  Container box = 50099;
}

export message Holder {
  extend google.protobuf.MessageOptions {
    int32 nested_opt = 50098;
  }
  option (nested_;
  string id = 1 [(box) = { [nested_ }];
  string id2 = 2 [(box) = { [Container.nested_ }];
}
`
	sNested, _ := base.Update("acme/users/v1/user.proto", []byte(nestedScopeSrc))
	msgOptOff := strings.Index(nestedScopeSrc, "option (nested_") + len("option (nested_")
	msgOptItems, err := sNested.Completions("acme/users/v1/user.proto", msgOptOff)
	if err != nil {
		t.Fatalf("Completions(nested MessageOptions): %v", err)
	}
	if _, bad := findItem(msgOptItems, "(nested_opt)"); bad {
		t.Fatalf("MessageOptions emitted uncompilable bare (nested_opt): %v", msgOptItems)
	}
	if _, ok := findItem(msgOptItems, "(Holder.nested_opt)"); !ok {
		t.Fatalf("expected (Holder.nested_opt) on Holder MessageOptions, got %v", msgOptItems)
	}

	aggNestedOff := strings.Index(nestedScopeSrc, "[nested_") + len("[nested_")
	aggNestedItems, err := sNested.Completions("acme/users/v1/user.proto", aggNestedOff)
	if err != nil {
		t.Fatalf("Completions(nested aggregate [nested_): %v", err)
	}
	if _, bad := findItem(aggNestedItems, "[nested_ext]"); bad {
		t.Fatalf("aggregate [ext] emitted uncompilable bare [nested_ext]: %v", aggNestedItems)
	}
	if _, ok := findItem(aggNestedItems, "[acme.users.v1.Container.nested_ext]"); !ok {
		t.Fatalf("expected canonical [acme.users.v1.Container.nested_ext], got %v", aggNestedItems)
	}

	aggRelOff := strings.Index(nestedScopeSrc, "[Container.nested_") + len("[Container.nested_")
	aggRelItems, err := sNested.Completions("acme/users/v1/user.proto", aggRelOff)
	if err != nil {
		t.Fatalf("Completions(nested aggregate [Container.nested_): %v", err)
	}
	if _, ok := findItem(aggRelItems, "[Container.nested_ext]"); !ok {
		t.Fatalf("expected relative [Container.nested_ext], got %v", aggRelItems)
	}
}

func TestAnyTypeURLCompletesFromEditableWorkspaceCSTFallback(t *testing.T) {
	t.Parallel()

	optSrc := []byte(`edition = "2024";
package acme.opt;
import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";
export message Spec {
  google.protobuf.Any payload = 1;
}
extend google.protobuf.MessageOptions {
  Spec spec = 50200;
}
`)
	// Intentionally broken editable workspace file whose message is still parseable via CST.
	brokenEditableSrc := []byte(`edition = "2024";
package acme.broken;
export message DraftPayload {
  string id = 1;
}
local message SecretPayload {
  string hidden = 1;
}
message Incomplete {
  string broken_field =
`)
	callerSrc := []byte(`edition = "2024";
package acme.use;
import "acme/opt.proto";
export message Use {
  option (acme.opt.spec) = {
    payload: {
      [type.googleapis.com/acme.broken.
    }
  };
}
`)

	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/opt.proto":    optSrc,
			"acme/broken.proto": brokenEditableSrc,
			"acme/use.proto":    callerSrc,
		}),
		Files:                  []string{"acme/opt.proto", "acme/broken.proto", "acme/use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	off := strings.Index(string(callerSrc), "[type.googleapis.com/acme.broken.") + len("[type.googleapis.com/acme.broken.")
	items, err := ws.Snapshot().Completions("acme/use.proto", off)
	if err != nil {
		t.Fatalf("Completions: %v", err)
	}
	foundDraft := false
	foundSecret := false
	for _, it := range items {
		if it.Label == "[type.googleapis.com/acme.broken.DraftPayload]" {
			foundDraft = true
			if it.ImportPath != "acme/broken.proto" {
				t.Fatalf("DraftPayload ImportPath = %q, want acme/broken.proto", it.ImportPath)
			}
		}
		if it.Label == "[type.googleapis.com/acme.broken.SecretPayload]" {
			foundSecret = true
		}
	}
	if !foundDraft {
		t.Fatalf("expected CST fallback Any completion for DraftPayload, got %v", items)
	}
	if foundSecret {
		t.Fatalf("local message SecretPayload leaked into cross-file Any completions: %v", items)
	}

	// Verify parenthesizedOptionReplaceSpan replaces the full contiguous `(acme.opt.spec)` span.
	optOff := strings.Index(string(callerSrc), "(acme.opt") + len("(acme")
	optItems, err := ws.Snapshot().Completions("acme/use.proto", optOff)
	if err != nil {
		t.Fatalf("Completions(parenthesized): %v", err)
	}
	wantStart := strings.Index(string(callerSrc), "(acme.opt.spec)")
	wantEnd := wantStart + len("(acme.opt.spec)")
	foundSpec := false
	for _, it := range optItems {
		if it.Label == "(acme.opt.spec)" {
			foundSpec = true
			if it.ReplaceSpan.Start != wantStart || it.ReplaceSpan.End != wantEnd {
				t.Fatalf("(acme.opt.spec) ReplaceSpan = %+v, want [%d, %d)", it.ReplaceSpan, wantStart, wantEnd)
			}
		}
	}
	if !foundSpec {
		t.Fatalf("expected (acme.opt.spec) completion, got %v", optItems)
	}
}

func TestCrossKindShadowedOptionAndAggregateCompletions(t *testing.T) {
	t.Parallel()

	aShadowSrc := []byte(`edition = "2024";
package acme.v1;
export enum LegacyMsg { Z = 0; }
export enum ExtItem { EZ = 0; }
export enum holder_opt { HZ = 0; }
`)
	bRealSrc := []byte(`edition = "2024";
package acme.v1;
import "google/protobuf/descriptor.proto";
import "google/protobuf/any.proto";

export message WireSet {
  option message_set_wire_format = true;
  extensions 4 to max;
}

export message ExtItem {
  string item_field = 1;
  extend WireSet {
    ExtItem message_set_extension = 100;
  }
}

export message LegacyMsg {
  string any_payload_field = 1;
}

export message OptHolder {
  string sub_field = 1;
}

extend google.protobuf.MessageOptions {
  OptHolder holder_opt = 50001;
  google.protobuf.Any any_opt = 50002;
  WireSet mset_opt = 50003;
}
`)
	useSrc := `edition = "2024";
package acme.app;
import "acme/a.proto";
import "acme/b.proto";
export message Svc {
  option (acme.v1.holder_opt).;
  option (acme.v1.holder_opt) = {  };
  option (acme.v1.any_opt) = { [type.googleapis.com/acme.v1.LegacyMsg]: {  } };
  option (acme.v1.mset_opt) = { [acme.v1.ExtItem]: {  } };
}
`
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/a.proto":   aShadowSrc,
			"acme/b.proto":   bRealSrc,
			"acme/use.proto": []byte(useSrc),
		}),
		Files:                  []string{"acme/a.proto", "acme/b.proto", "acme/use.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := ws.Snapshot()

	assertHasLabel := func(desc, marker string, delta int, wantLabel string) {
		t.Helper()
		off := strings.Index(useSrc, marker) + delta
		items, cErr := snap.Completions("acme/use.proto", off)
		if cErr != nil {
			t.Fatalf("Completions(%s): %v", desc, cErr)
		}
		for _, it := range items {
			if it.Label == wantLabel {
				return
			}
		}
		t.Fatalf("Completions(%s) missing %q in %v", desc, wantLabel, items)
	}

	assertHasLabel("dotted option subfield", "(acme.v1.holder_opt).", len("(acme.v1.holder_opt)."), "sub_field")
	assertHasLabel("aggregate option subfield", "(acme.v1.holder_opt) = { ", len("(acme.v1.holder_opt) = { "), "sub_field")
	assertHasLabel("Any payload subfield", "[type.googleapis.com/acme.v1.LegacyMsg]: { ", len("[type.googleapis.com/acme.v1.LegacyMsg]: { "), "any_payload_field")
	assertHasLabel("MessageSet payload subfield", "[acme.v1.ExtItem]: { ", len("[acme.v1.ExtItem]: { "), "item_field")

	// Verify unimported parenthesized regular option fields complete values/subfields,
	// surface SuggestedImports("google/protobuf/descriptor.proto"), and verify that Pass-1
	// `option features.(google.protobuf.FeatureSet.default_symbol_visibility) = LOCAL_ALL`
	// hides top-level types while Pass-2 `option (google.protobuf.FileOptions.features)...`
	// does NOT override Edition 2024's `EXPORT_TOP_LEVEL` default visibility.
	hiddenBrokenSrc := []byte(`edition = "2024";
package acme.hidden;
import "google/protobuf/descriptor.proto";
option features.(google.protobuf.FeatureSet.default_symbol_visibility) = LOCAL_ALL
message SecretLocalBroken {
  string s =
}
`)
	hiddenImportedSrc := []byte(`edition = "2024";
package acme.hidden2;
import "google/protobuf/descriptor.proto";
option features.(google.protobuf.FeatureSet.default_symbol_visibility) = LOCAL_ALL;
message SecretLocalImported { string s = 1; }
`)
	pass2NotLocalSrc := []byte(`edition = "2024";
package acme.p2top;
import "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).default_symbol_visibility = LOCAL_ALL;
message Pass2TopVisible {
  message Pass2NestedLocal {}
}
`)
	unimpOptSrc := `edition = "2024";
package acme.consumer;
option (google.protobuf.FileOptions.java_package) = "com.acme";
option (google.protobuf.FileOptions.optimize_for) = ;
option (google.protobuf.FileOptions.features).;
export message Use {
  SecretLocal
  Pass2TopVisible
}
`
	wsParenStd, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/hidden.proto":   hiddenBrokenSrc,
			"acme/hidden2.proto":  hiddenImportedSrc,
			"acme/p2top.proto":    pass2NotLocalSrc,
			"acme/consumer.proto": []byte(unimpOptSrc),
		}),
		Files:                  []string{"acme/hidden.proto", "acme/hidden2.proto", "acme/p2top.proto", "acme/consumer.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapParenStd := wsParenStd.Snapshot()

	hasCompletionLabel := func(items []CompletionItem, want string) bool {
		for _, it := range items {
			if it.Label == want {
				return true
			}
		}
		return false
	}

	optValOff := strings.Index(unimpOptSrc, "optimize_for) = ") + len("optimize_for) = ")
	optValItems, err := snapParenStd.Completions("acme/consumer.proto", optValOff)
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionLabel(optValItems, "SPEED") {
		t.Fatalf("Completions(unimported (google.protobuf.FileOptions.optimize_for) = <cursor>) missing SPEED: %v", optValItems)
	}

	featSubOff := strings.Index(unimpOptSrc, "FileOptions.features).") + len("FileOptions.features).")
	featSubItems, err := snapParenStd.Completions("acme/consumer.proto", featSubOff)
	if err != nil {
		t.Fatal(err)
	}
	if !hasCompletionLabel(featSubItems, "field_presence") {
		t.Fatalf("Completions(unimported (google.protobuf.FileOptions.features).<cursor>) missing field_presence: %v", featSubItems)
	}

	javaPkgOff := strings.Index(unimpOptSrc, "java_package") + 2
	sugImps, err := snapParenStd.SuggestedImports("acme/consumer.proto", javaPkgOff)
	if err != nil {
		t.Fatal(err)
	}
	hasDescImp := false
	for _, imp := range sugImps {
		if imp == "google/protobuf/descriptor.proto" {
			hasDescImp = true
		}
	}
	if !hasDescImp {
		t.Fatalf("SuggestedImports(unimported (google.protobuf.FileOptions.java_package)) = %v, want google/protobuf/descriptor.proto", sugImps)
	}

	typeOff := strings.Index(unimpOptSrc, "SecretLocal") + len("SecretLocal")
	typeItems, err := snapParenStd.Completions("acme/consumer.proto", typeOff)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range typeItems {
		if strings.Contains(it.Label, "SecretLocal") {
			t.Fatalf("LOCAL_ALL via Pass-1 features.(FeatureSet.default_symbol_visibility) leaked %+v cross-file", it)
		}
	}
	p2TopOff := strings.Index(unimpOptSrc, "Pass2TopVisible") + len("Pass2TopVisible")
	p2TopItems, err := snapParenStd.Completions("acme/consumer.proto", p2TopOff)
	if err != nil {
		t.Fatal(err)
	}
	hasP2Top := false
	for _, it := range p2TopItems {
		if strings.Contains(it.Label, "Pass2TopVisible") {
			hasP2Top = true
		}
	}
	if !hasP2Top {
		t.Fatalf("Pass-2 (FileOptions.features).default_symbol_visibility = LOCAL_ALL falsely hid Pass2TopVisible: %v", p2TopItems)
	}

	// Verify outward non-backtracking package scoping (`package google`, `package google.protobuf.sub`,
	// shadowed `package foo.google`) on Pass-1 `option features.(...FeatureSet.default_symbol_visibility)`
	// and verify Pass-2 `option (...FileOptions.features)...` never overrides Pass-1 or edition defaults.
	wsTwoPassVis, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"google/sec.proto": []byte(`edition = "2024";
package google;
import option "google/protobuf/descriptor.proto";
option features.(protobuf.FeatureSet.default_symbol_visibility) = LOCAL_ALL;
message GoogleSecretLocal {}
`),
			"google/protobuf/sub/sec.proto": []byte(`edition = "2024";
package google.protobuf.sub;
import "google/protobuf/descriptor.proto";
option features.(FeatureSet.default_symbol_visibility) = LOCAL_ALL;
message SubSecretLocal {
  string broken =
}
`),
			"foo/google/shadow.proto": []byte(`edition = "2026";
package foo.google;
import "google/protobuf/descriptor.proto";
option features.(google.protobuf.FeatureSet.default_symbol_visibility) = EXPORT_ALL;
message ShadowedStrictSecret {}
message TypingNow
`),
			"acme/p2_export_ignored.proto": []byte(`edition = "2024";
package acme.p2ign;
import option "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).default_symbol_visibility = EXPORT_ALL;
message P2Outer {
  message P2NestedHidden {}
}
message Broken {
`),
			"acme/p1_agg_wins.proto": []byte(`edition = "2024";
package acme.p1agg;
import option "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).utf8_validation = NONE;
option features = { default_symbol_visibility: LOCAL_ALL };
message AggSecretLocal {}
message Broken {
`),
			"acme/p1_export_wins.proto": []byte(`edition = "2024";
package acme.p1exp;
import option "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).default_symbol_visibility = LOCAL_ALL;
option features.default_symbol_visibility = EXPORT_ALL;
message ExportedOuter {
  message ExportedNested {}
}
message Broken {
`),
			"acme/p1_export_recovered.proto": []byte(`edition = "2024";
package acme.p1rec;
import option "google/protobuf/descriptor.proto";
option (google.protobuf.FileOptions.features).default_symbol_visibility = LOCAL_ALL;
option features.default_symbol_visibility = EXPORT_ALL
message RecoveredOuter {
  message RecoveredNested {}
}
`),
			"acme/probe.proto": []byte(`edition = "2024";
package acme.probe;
export message Probe {
  GoogleSecretLocal
  SubSecretLocal
  ShadowedStrictSecret
  P2NestedHidden
  AggSecretLocal
  ExportedNested
  RecoveredNested
}
`),
		}),
		Files: []string{
			"google/sec.proto",
			"google/protobuf/sub/sec.proto",
			"foo/google/shadow.proto",
			"acme/p2_export_ignored.proto",
			"acme/p1_agg_wins.proto",
			"acme/p1_export_wins.proto",
			"acme/p1_export_recovered.proto",
			"acme/probe.proto",
		},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapTwoPass := wsTwoPassVis.Snapshot()
	probeText := string([]byte(`edition = "2024";
package acme.probe;
export message Probe {
  GoogleSecretLocal
  SubSecretLocal
  ShadowedStrictSecret
  P2NestedHidden
  AggSecretLocal
  ExportedNested
  RecoveredNested
}
`))
	for _, hiddenTok := range []string{"GoogleSecretLocal", "SubSecretLocal", "ShadowedStrictSecret", "P2NestedHidden", "AggSecretLocal"} {
		off := strings.Index(probeText, hiddenTok) + len(hiddenTok)
		items, cErr := snapTwoPass.Completions("acme/probe.proto", off)
		if cErr != nil {
			t.Fatal(cErr)
		}
		for _, it := range items {
			if strings.Contains(it.Label, hiddenTok) {
				t.Fatalf("expected %s to remain VISIBILITY_LOCAL, leaked %+v", hiddenTok, it)
			}
		}
	}
	for _, expTok := range []string{"ExportedNested", "RecoveredNested"} {
		expOff := strings.Index(probeText, expTok) + len(expTok)
		expItems, cErr := snapTwoPass.Completions("acme/probe.proto", expOff)
		if cErr != nil {
			t.Fatal(cErr)
		}
		hasExp := false
		for _, it := range expItems {
			if strings.Contains(it.Label, expTok) {
				hasExp = true
			}
		}
		if !hasExp {
			t.Fatalf("expected Pass-1 EXPORT_ALL to override earlier Pass-2 LOCAL_ALL for %s, got %v", expTok, expItems)
		}
	}

	// Verify Edition 2024+ `import option` message-nested extension completions, inner-scope
	// shadowing qualification, and transitive `import option` `SuggestedImports`.
	itemOptSrc := []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
export message RelWrap {
  extensions 100 to 200;
}
extend google.protobuf.MessageOptions {
  RelWrap wrap_ext = 50054;
}
export message RelHolder {
  string s = 1;
  extend google.protobuf.MessageOptions {
    RelHolder rel_ext = 50055;
  }
  extend RelWrap {
    RelHolder rel_agg = 101;
  }
}
`)
	reexportOptSrc := []byte(`edition = "2024";
package acme;
import public "acme/item_opt.proto";
`)
	mainOptCompSrc := `edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
import option "acme/reexport_opt.proto";
extend google.protobuf.MessageOptions {
  string tag = 50061;
}
export message Outer {
  string tag = 1;
  export message InnerParen {
    option (
  }
  export message InnerBrack {
    option (wrap_ext) = { [Rel };
  }
  export message InnerSug {
    option (RelHolder.rel_ext).s = "x";
    option (acme.RelHolder.rel_ext).(RelHolder.s) = "x";
  }
}
`
	wsOptScope, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/item_opt.proto":     itemOptSrc,
			"acme/reexport_opt.proto": reexportOptSrc,
			"acme/main.proto":         []byte(mainOptCompSrc),
		}),
		Files:                  []string{"acme/item_opt.proto", "acme/reexport_opt.proto", "acme/main.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapOptScope := wsOptScope.Snapshot()

	parenOpenOff := strings.Index(mainOptCompSrc, "option (\n") + len("option (")
	parenCompItems, err := snapOptScope.Completions("acme/main.proto", parenOpenOff)
	if err != nil {
		t.Fatal(err)
	}
	if hasCompletionLabel(parenCompItems, "(RelHolder.rel_ext)") {
		t.Fatalf("Completions emitted uncompilable unprefixed import-option container (RelHolder.rel_ext): %v", parenCompItems)
	}
	if !hasCompletionLabel(parenCompItems, "(acme.RelHolder.rel_ext)") {
		t.Fatalf("Completions missing package-qualified (acme.RelHolder.rel_ext): %v", parenCompItems)
	}
	if hasCompletionLabel(parenCompItems, "(tag)") {
		t.Fatalf("Completions emitted shadowed (tag) inside Outer: %v", parenCompItems)
	}
	if !hasCompletionLabel(parenCompItems, "(acme.tag)") {
		t.Fatalf("Completions missing shadow-qualified (acme.tag): %v", parenCompItems)
	}

	brackOff := strings.Index(mainOptCompSrc, "[Rel") + len("[Rel")
	brackItems, err := snapOptScope.Completions("acme/main.proto", brackOff)
	if err != nil {
		t.Fatal(err)
	}
	if hasCompletionLabel(brackItems, "[RelHolder.rel_agg]") {
		t.Fatalf("Completions emitted uncompilable unprefixed [RelHolder.rel_agg]: %v", brackItems)
	}
	if !hasCompletionLabel(brackItems, "[acme.RelHolder.rel_agg]") {
		t.Fatalf("Completions missing package-qualified [acme.RelHolder.rel_agg]: %v", brackItems)
	}

	for _, needle := range []string{"(RelHolder.rel_ext)", "(RelHolder.s)"} {
		off := strings.Index(mainOptCompSrc, needle) + 3
		sugs, sErr := snapOptScope.SuggestedImports("acme/main.proto", off)
		if sErr != nil {
			t.Fatal(sErr)
		}
		if !slices.Contains(sugs, "acme/item_opt.proto") {
			t.Fatalf("SuggestedImports(%s) = %v, want acme/item_opt.proto", needle, sugs)
		}
	}
}

func TestOptionExtensionCompletionsCompileWhenSplicedRapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		pkg := rapid.SampledFrom([]string{"", "acme", "acme.sub"}).Draw(rt, "pkg")
		depMode := rapid.IntRange(0, 2).Draw(rt, "depMode") // 0=regular import, 1=import option, 2=unimported
		shadowField := rapid.Bool().Draw(rt, "shadowField")
		shadowPkgMsg := pkg != "" && rapid.Bool().Draw(rt, "shadowPkgMsg")
		inAggregate := rapid.Bool().Draw(rt, "inAggregate")

		pkgHdr := ""
		if pkg != "" {
			pkgHdr = "package " + pkg + ";\n"
		}
		depSrc := fmt.Sprintf(`edition = "2024";
%simport "google/protobuf/descriptor.proto";
export message Box {
  extensions 100 to 200;
}
extend google.protobuf.MessageOptions {
  Box box_opt = 50051;
  int32 top_tag = 50052;
}
export message Holder {
  int32 v = 1;
  extend google.protobuf.MessageOptions {
    int32 nested_tag = 50053;
  }
  extend Box {
    int32 nested_box_tag = 101;
  }
}
`, pkgHdr)

		impLine := ""
		switch depMode {
		case 0:
			impLine = "import \"dep.proto\";\n"
		case 1:
			impLine = "import option \"dep.proto\";\n"
		}

		var body strings.Builder
		if shadowField {
			body.WriteString("  string top_tag = 1;\n")
		}
		if shadowPkgMsg {
			firstPkg, _, _ := strings.Cut(pkg, ".")
			body.WriteString("  export message " + firstPkg + " {}\n")
		}
		body.WriteString("  export message Inner {\n")
		var cursorMarker string
		if inAggregate {
			boxRef := "box_opt"
			if pkg != "" && shadowPkgMsg {
				boxRef = "." + pkg + ".box_opt"
			} else if pkg != "" {
				boxRef = "." + pkg + ".box_opt"
			}
			// Always import dep_box if depMode == 2 so enclosing Box aggregate resolves.
			cursorMarker = fmt.Sprintf("    option (%s) = { [", boxRef)
		} else {
			cursorMarker = "    option ("
		}
		body.WriteString(cursorMarker + "\n  }\n")

		extraBoxImp := ""
		if inAggregate && depMode == 2 {
			// Keep dep.proto unimported -> Box isn't resolved unless imported; test non-aggregate when depMode == 2.
			inAggregate = false
			body.Reset()
			if shadowField {
				body.WriteString("  string top_tag = 1;\n")
			}
			if shadowPkgMsg {
				firstPkg, _, _ := strings.Cut(pkg, ".")
				body.WriteString("  export message " + firstPkg + " {}\n")
			}
			cursorMarker = "    option ("
			body.WriteString("  export message Inner {\n" + cursorMarker + "\n  }\n")
		}
		_ = extraBoxImp

		styleOpt := ""
		if shadowPkgMsg {
			styleOpt = "option features.enforce_naming_style = STYLE_LEGACY;\n"
		}
		mainSrc := fmt.Sprintf("edition = \"2024\";\n%s%simport \"google/protobuf/descriptor.proto\";\n%sexport message Outer {\n%s}\n",
			pkgHdr, styleOpt, impLine, body.String())
		off := strings.Index(mainSrc, cursorMarker) + len(cursorMarker)

		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dep.proto":  []byte(depSrc),
				"main.proto": []byte(mainSrc),
			}),
			Files:                  []string{"dep.proto", "main.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			rt.Fatal(err)
		}
		items, err := ws.Snapshot().Completions("main.proto", off)
		if err != nil {
			rt.Fatal(err)
		}

		checked := 0
		for _, it := range items {
			if !strings.Contains(it.Detail, "500") && !strings.Contains(it.Label, "tag") {
				continue
			}
			if !strings.Contains(it.Label, "top_tag") && !strings.Contains(it.Label, "nested_tag") && !strings.Contains(it.Label, "nested_box_tag") {
				continue
			}
			checked++
			var spliced string
			if inAggregate {
				tail := "1 };"
				if strings.HasSuffix(it.InsertText, ": ") {
					tail = "1 };"
				} else {
					tail = ": 1 };"
				}
				spliced = mainSrc[:it.ReplaceSpan.Start] + it.InsertText + tail + mainSrc[it.ReplaceSpan.End:]
			} else {
				spliced = mainSrc[:it.ReplaceSpan.Start] + it.InsertText + " = 7;" + mainSrc[it.ReplaceSpan.End:]
			}
			if it.ImportPath != "" {
				useOptImp := rapid.Bool().Draw(rt, "useOptImp")
				kw := "import "
				if useOptImp {
					kw = "import option "
				}
				spliced = strings.Replace(spliced, "import \"google/protobuf/descriptor.proto\";\n",
					"import \"google/protobuf/descriptor.proto\";\n"+kw+"\""+it.ImportPath+"\";\n", 1)
			}
			if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"dep.proto":  []byte(depSrc),
					"main.proto": []byte(spliced),
				}),
				IncludeStandardImports: true,
			}); cErr != nil {
				rt.Fatalf("spliced completion %+v failed Compile: %v\nspliced:\n%s", it, cErr, spliced)
			}
		}
		if !inAggregate && !(shadowPkgMsg && inAggregate) && checked == 0 {
			rt.Fatalf("expected custom extension completions, got 0 in %v\nmain:\n%s", items, mainSrc)
		}
	})
}
