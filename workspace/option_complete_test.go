package workspace

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/syntax"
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

	// 1. Exhaustive deterministic check across the 12-cell static (setTitle x setOneof x unclosed) matrix.
	for _, setTitle := range []bool{false, true} {
		for setOneof := range 3 {
			for _, unclosed := range []bool{false, true} {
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
					t.Fatalf("New: %v", err)
				}
				snap := ws.Snapshot()
				items, err := snap.Completions("app.proto", cursorOff)
				if err != nil {
					t.Fatalf("Completions at cursorOff=%d: %v", cursorOff, err)
				}

				labels := make(map[string]CompletionItem, len(items))
				for _, it := range items {
					if it.ReplaceSpan.Start < 0 || it.ReplaceSpan.End < it.ReplaceSpan.Start || it.ReplaceSpan.End > len(src) {
						t.Fatalf("invalid ReplaceSpan %+v for len=%d", it.ReplaceSpan, len(src))
					}
					if cursorOff < it.ReplaceSpan.Start || cursorOff > it.ReplaceSpan.End {
						t.Fatalf("ReplaceSpan %+v does not contain cursorOff=%d", it.ReplaceSpan, cursorOff)
					}
					labels[it.Label] = it
				}

				if setTitle {
					if _, bad := labels["title"]; bad {
						t.Fatalf("singular field 'title' re-suggested when already set: %v", items)
					}
				} else if _, ok := labels["title"]; !ok {
					t.Fatalf("expected 'title' when unset, got %v", items)
				}

				if setOneof != 0 {
					if _, bad := labels["path_glob"]; bad {
						t.Fatalf("oneof member 'path_glob' re-suggested when oneof already set: %v", items)
					}
					if _, bad := labels["regex"]; bad {
						t.Fatalf("oneof member 'regex' re-suggested when oneof already set: %v", items)
					}
				} else {
					if _, ok := labels["path_glob"]; !ok {
						t.Fatalf("expected 'path_glob' when oneof unset")
					}
					if _, ok := labels["regex"]; !ok {
						t.Fatalf("expected 'regex' when oneof unset")
					}
				}

				if _, ok := labels["tags"]; !ok {
					t.Fatalf("expected repeated field 'tags' to remain available")
				}
				if _, ok := labels["subs"]; !ok {
					t.Fatalf("expected repeated field 'subs' to remain available")
				}
			}
		}
	}

	// 2. Generated custom-option message schema property across editions with
	// generated singular fields, oneof branches, repeated fields, and populated subsets.
	type aggTypeKind struct {
		protoType string
		litVal    string
	}
	aggTypes := []aggTypeKind{
		{protoType: "string", litVal: `"hello"`},
		{protoType: "bool", litVal: `true`},
		{protoType: "int32", litVal: `7`},
		{protoType: "Mode", litVal: `MODE_FAST`},
		{protoType: "SubCfg", litVal: `{ label: "sub" }`},
	}

	type aggSingularSpec struct {
		name      string
		kind      aggTypeKind
		populated bool
	}
	type aggRepeatedSpec struct {
		name     string
		kind     aggTypeKind
		popCount int
	}
	type aggBranchSpec struct {
		stem string
		kind aggTypeKind
	}
	type aggOneofSpec struct {
		branches   []aggBranchSpec
		hasActive  bool
		activeFrac uint16
	}

	singGen := rapid.Custom(func(rt *rapid.T) aggSingularSpec {
		return aggSingularSpec{
			name:      protogen.IdentGen("sing").Draw(rt, "sing_name"),
			kind:      rapid.SampledFrom(aggTypes).Draw(rt, "sing_type"),
			populated: rapid.Bool().Draw(rt, "sing_pop"),
		}
	})
	repGen := rapid.Custom(func(rt *rapid.T) aggRepeatedSpec {
		return aggRepeatedSpec{
			name:     protogen.IdentGen("rep").Draw(rt, "rep_name"),
			kind:     rapid.SampledFrom(aggTypes).Draw(rt, "rep_type"),
			popCount: rapid.IntRange(0, 2).Draw(rt, "rep_pop_count"),
		}
	})
	branchGen := rapid.Custom(func(rt *rapid.T) aggBranchSpec {
		return aggBranchSpec{
			stem: protogen.IdentGen("opt").Draw(rt, "br_stem"),
			kind: rapid.SampledFrom(aggTypes).Draw(rt, "br_type"),
		}
	})
	oneofGen := rapid.Custom(func(rt *rapid.T) aggOneofSpec {
		return aggOneofSpec{
			branches:   rapid.SliceOfNDistinct(branchGen, 2, 3, func(b aggBranchSpec) string { return b.stem }).Draw(rt, "branches"),
			hasActive:  rapid.Bool().Draw(rt, "has_active"),
			activeFrac: protogen.FracGen().Draw(rt, "active_frac"),
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		level := protogen.SyntaxLevelGen().Draw(rt, "syntax")
		singulars := rapid.SliceOfNDistinct(singGen, 1, 4, func(s aggSingularSpec) string { return s.name }).Draw(rt, "singulars")
		oneofs := rapid.SliceOfN(oneofGen, 1, 2).Draw(rt, "oneofs")
		repeateds := rapid.SliceOfNDistinct(repGen, 1, 3, func(r aggRepeatedSpec) string { return r.name }).Draw(rt, "repeateds")
		unclosed := rapid.Bool().Draw(rt, "unclosed")
		probeFracs := rapid.SliceOfN(protogen.FracGen(), 1, 4).Draw(rt, "probe_fracs")

		visKw := ""
		if level.SupportsVisibility() {
			visKw = "export "
		}
		singLbl := ""
		if level == protogen.Proto2 {
			singLbl = "optional "
		}

		var optSchema strings.Builder
		optSchema.WriteString(level.HeaderLine() + "\npackage prop.opt;\nimport \"google/protobuf/descriptor.proto\";\n")
		fmt.Fprintf(&optSchema, "%senum Mode {\n  MODE_UNSPECIFIED = 0;\n  MODE_FAST = 1;\n}\n", visKw)
		fmt.Fprintf(&optSchema, "%smessage SubCfg {\n  %sstring label = 1;\n}\n", visKw, singLbl)
		fmt.Fprintf(&optSchema, "%smessage RuleCfg {\n", visKw)

		tag := 1
		for _, sf := range singulars {
			fmt.Fprintf(&optSchema, "  %s%s %s = %d;\n", singLbl, sf.kind.protoType, sf.name, tag)
			tag++
		}
		for _, rf := range repeateds {
			fmt.Fprintf(&optSchema, "  repeated %s %s = %d;\n", rf.kind.protoType, rf.name, tag)
			tag++
		}
		oneofBranchNames := make([][]string, len(oneofs))
		for oi, og := range oneofs {
			ord := string(rune('a' + oi))
			fmt.Fprintf(&optSchema, "  oneof group_%s {\n", ord)
			for _, br := range og.branches {
				bName := fmt.Sprintf("br_%s_%s", ord, br.stem)
				oneofBranchNames[oi] = append(oneofBranchNames[oi], bName)
				fmt.Fprintf(&optSchema, "    %s %s = %d;\n", br.kind.protoType, bName, tag)
				tag++
			}
			optSchema.WriteString("  }\n")
		}
		optSchema.WriteString("}\n")
		fmt.Fprintf(&optSchema, "extend google.protobuf.MessageOptions {\n  %sRuleCfg rule = 50001;\n}\n", singLbl)

		var appBuf strings.Builder
		appBuf.WriteString(level.HeaderLine() + "\npackage app;\nimport \"prop/opt.proto\";\n")
		fmt.Fprintf(&appBuf, "%smessage M {\n  option (prop.opt.rule) = {\n", visKw)
		for _, sf := range singulars {
			if sf.populated {
				fmt.Fprintf(&appBuf, "    %s: %s\n", sf.name, sf.kind.litVal)
			}
		}
		for oi, og := range oneofs {
			if og.hasActive {
				aIdx := protogen.ScaleFrac(og.activeFrac, len(og.branches))
				fmt.Fprintf(&appBuf, "    %s: %s\n", oneofBranchNames[oi][aIdx], og.branches[aIdx].kind.litVal)
			}
		}
		for _, rf := range repeateds {
			for range rf.popCount {
				fmt.Fprintf(&appBuf, "    %s: %s\n", rf.name, rf.kind.litVal)
			}
		}
		appBuf.WriteString("    ")
		cursorOff := appBuf.Len()
		if !unclosed {
			appBuf.WriteString("\n  };\n}\n")
		}
		src := []byte(appBuf.String())

		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"prop/opt.proto": []byte(optSchema.String()),
				"app.proto":      src,
			}),
			Files:                  []string{"app.proto"},
			ReadOnlyFiles:          []string{"prop/opt.proto"},
			IncludeStandardImports: true,
			AllowUnstable:          true,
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

		for _, sf := range singulars {
			_, present := labels[sf.name]
			if sf.populated && present {
				rt.Fatalf("populated singular field %q re-suggested in %v\nsrc:\n%s", sf.name, items, string(src))
			}
			if !sf.populated && !present {
				rt.Fatalf("unset singular field %q missing from %v\nsrc:\n%s", sf.name, items, string(src))
			}
		}

		for oi, og := range oneofs {
			for _, bName := range oneofBranchNames[oi] {
				_, present := labels[bName]
				if og.hasActive && present {
					rt.Fatalf("oneof branch %q suggested when sibling active in %v\nsrc:\n%s", bName, items, string(src))
				}
				if !og.hasActive && !present {
					rt.Fatalf("unset oneof branch %q missing from %v\nsrc:\n%s", bName, items, string(src))
				}
			}
		}

		for _, rf := range repeateds {
			if _, present := labels[rf.name]; !present {
				rt.Fatalf("repeated field %q (popCount=%d) missing from %v\nsrc:\n%s", rf.name, rf.popCount, items, string(src))
			}
		}

		for _, frac := range probeFracs {
			probeOff := protogen.ScaleFrac(frac, len(src)+1)
			anyItems, pErr := snap.Completions("app.proto", probeOff)
			if pErr != nil {
				rt.Fatalf("Completions at probeOff=%d: %v", probeOff, pErr)
			}
			for _, it := range anyItems {
				if it.ReplaceSpan.Start < 0 || it.ReplaceSpan.End < it.ReplaceSpan.Start || it.ReplaceSpan.End > len(src) {
					rt.Fatalf("invalid ReplaceSpan %+v at probeOff=%d", it.ReplaceSpan, probeOff)
				}
				if probeOff < it.ReplaceSpan.Start || probeOff > it.ReplaceSpan.End {
					rt.Fatalf("ReplaceSpan %+v does not contain probeOff=%d", it.ReplaceSpan, probeOff)
				}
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

	// 1. Exhaustive deterministic matrix across (pkg x depMode x shadowField x shadowPkgMsg x inAggregate).
	for _, pkg := range []string{"", "acme", "acme.sub", "acme.acme", "acme.acme.acme"} {
		for depMode := range 3 {
			for _, shadowField := range []bool{false, true} {
				for _, shadowPkgMsg := range []bool{false, true} {
					if pkg == "" && shadowPkgMsg {
						continue
					}
					for _, inAggregate := range []bool{false, true} {
						if inAggregate && depMode == 2 {
							continue
						}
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
							if pkg != "" {
								boxRef = "." + pkg + ".box_opt"
							}
							cursorMarker = fmt.Sprintf("    option (%s) = { [", boxRef)
						} else {
							cursorMarker = "    option ("
						}
						body.WriteString(cursorMarker + "\n  }\n")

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
							t.Fatal(err)
						}
						items, err := ws.Snapshot().Completions("main.proto", off)
						if err != nil {
							t.Fatal(err)
						}

						checked := 0
						sawNested := false
						for _, it := range items {
							if !strings.Contains(it.Label, "top_tag") && !strings.Contains(it.Label, "nested_tag") && !strings.Contains(it.Label, "nested_box_tag") {
								continue
							}
							checked++
							if strings.Contains(it.Label, "nested_tag") || strings.Contains(it.Label, "nested_box_tag") {
								sawNested = true
							}
							var baseSpliced string
							if inAggregate {
								tail := ": 1 };"
								if strings.HasSuffix(it.InsertText, ": ") {
									tail = "1 };"
								}
								baseSpliced = mainSrc[:it.ReplaceSpan.Start] + it.InsertText + tail + mainSrc[it.ReplaceSpan.End:]
							} else {
								baseSpliced = mainSrc[:it.ReplaceSpan.Start] + it.InsertText + " = 7;" + mainSrc[it.ReplaceSpan.End:]
							}
							impVariants := []string{""}
							if it.ImportPath != "" {
								impVariants = []string{"import ", "import option "}
							}
							for _, kw := range impVariants {
								spliced := baseSpliced
								if kw != "" {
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
									t.Fatalf("spliced completion %+v (kw=%q) failed Compile: %v\nspliced:\n%s", it, kw, cErr, spliced)
								}
							}
						}
						if checked == 0 || !sawNested {
							t.Fatalf("expected top and nested custom extension completions (checked=%d sawNested=%v) in %v\nmain:\n%s", checked, sawNested, items, mainSrc)
						}
					}
				}
			}
		}
	}

	// 2. Generated extension schema property with top-level and nested extensions
	// and PlanImportEdit round-trip compilation.
	type extPkgScenario struct {
		pkg          string
		shadowPkgMsg bool
	}
	pkgScenarioGen := rapid.OneOf(
		rapid.Just(extPkgScenario{}),
		rapid.Custom(func(rt *rapid.T) extPkgScenario {
			return extPkgScenario{
				pkg:          protogen.QualifiedNameGen().Draw(rt, "pkg"),
				shadowPkgMsg: rapid.Bool().Draw(rt, "shadow_pkg_msg"),
			}
		}),
	)

	type extCursorMode struct {
		impLine     string
		inAggregate bool
	}
	cursorModeGen := rapid.SampledFrom([]extCursorMode{
		{impLine: "import \"dep.proto\";\n", inAggregate: false},
		{impLine: "import option \"dep.proto\";\n", inAggregate: false},
		{impLine: "", inAggregate: false},
		{impLine: "import \"dep.proto\";\n", inAggregate: true},
		{impLine: "import option \"dep.proto\";\n", inAggregate: true},
	})

	type nestedHolderSpec struct {
		holderName string
		msgExts    []string
		boxExts    []string
	}
	holderPool := []string{"HolderAlpha", "HolderBeta", "HolderGamma", "HolderDelta"}
	holderGen := rapid.Custom(func(rt *rapid.T) nestedHolderSpec {
		return nestedHolderSpec{
			holderName: rapid.SampledFrom(holderPool).Draw(rt, "holder_name"),
			msgExts:    rapid.SliceOfNDistinct(protogen.IdentGen("nest_opt"), 1, 2, rapid.ID[string]).Draw(rt, "nest_msg_exts"),
			boxExts:    rapid.SliceOfNDistinct(protogen.IdentGen("nest_box"), 1, 2, rapid.ID[string]).Draw(rt, "nest_box_exts"),
		}
	})
	nestedHoldersGen := rapid.OneOf(
		rapid.Just([]nestedHolderSpec(nil)),
		rapid.SliceOfNDistinct(holderGen, 1, 2, func(h nestedHolderSpec) string { return h.holderName }),
	)

	rapid.Check(t, func(rt *rapid.T) {
		pkgSc := pkgScenarioGen.Draw(rt, "pkg_scenario")
		curMode := cursorModeGen.Draw(rt, "cursor_mode")
		shadowField := rapid.Bool().Draw(rt, "shadow_field")
		topMsgExts := rapid.SliceOfNDistinct(protogen.IdentGen("top_ext"), 1, 3, rapid.ID[string]).Draw(rt, "top_msg_exts")
		topBoxExts := rapid.SliceOfNDistinct(protogen.IdentGen("top_box"), 1, 2, rapid.ID[string]).Draw(rt, "top_box_exts")
		holders := nestedHoldersGen.Draw(rt, "holders")

		pkgHdr := ""
		if pkgSc.pkg != "" {
			pkgHdr = "package " + pkgSc.pkg + ";\n"
		}

		var depBuf strings.Builder
		depBuf.WriteString("edition = \"2024\";\n" + pkgHdr + "import \"google/protobuf/descriptor.proto\";\n")
		depBuf.WriteString("export message Box {\n  extensions 100 to 500;\n}\n")
		depBuf.WriteString("extend google.protobuf.MessageOptions {\n  Box box_opt = 50050;\n")
		msgTag := 50100
		boxTag := 100
		expectedStems := make([]string, 0, len(topMsgExts)+len(topBoxExts)+4)
		for _, extName := range topMsgExts {
			fmt.Fprintf(&depBuf, "  int32 %s = %d;\n", extName, msgTag)
			msgTag++
			if !curMode.inAggregate {
				expectedStems = append(expectedStems, extName)
			}
		}
		depBuf.WriteString("}\n")
		depBuf.WriteString("extend Box {\n")
		for _, extName := range topBoxExts {
			fmt.Fprintf(&depBuf, "  int32 %s = %d;\n", extName, boxTag)
			boxTag++
			if curMode.inAggregate {
				expectedStems = append(expectedStems, extName)
			}
		}
		depBuf.WriteString("}\n")

		for _, h := range holders {
			fmt.Fprintf(&depBuf, "export message %s {\n  int32 id = 1;\n  extend google.protobuf.MessageOptions {\n", h.holderName)
			for _, extName := range h.msgExts {
				fmt.Fprintf(&depBuf, "    int32 %s = %d;\n", extName, msgTag)
				msgTag++
				if !curMode.inAggregate {
					expectedStems = append(expectedStems, extName)
				}
			}
			depBuf.WriteString("  }\n  extend Box {\n")
			for _, extName := range h.boxExts {
				fmt.Fprintf(&depBuf, "    int32 %s = %d;\n", extName, boxTag)
				boxTag++
				if curMode.inAggregate {
					expectedStems = append(expectedStems, extName)
				}
			}
			depBuf.WriteString("  }\n}\n")
		}
		depSrc := depBuf.String()

		var body strings.Builder
		if shadowField {
			fmt.Fprintf(&body, "  string %s = 1;\n", topMsgExts[0])
		}
		if pkgSc.shadowPkgMsg {
			firstPkg, _, _ := strings.Cut(pkgSc.pkg, ".")
			body.WriteString("  export message " + firstPkg + " {}\n")
		}
		body.WriteString("  export message Inner {\n")
		var cursorMarker string
		if curMode.inAggregate {
			boxRef := "box_opt"
			if pkgSc.pkg != "" {
				boxRef = "." + pkgSc.pkg + ".box_opt"
			}
			cursorMarker = fmt.Sprintf("    option (%s) = { [", boxRef)
		} else {
			cursorMarker = "    option ("
		}
		body.WriteString(cursorMarker + "\n  }\n")

		styleOpt := ""
		if pkgSc.shadowPkgMsg {
			styleOpt = "option features.enforce_naming_style = STYLE_LEGACY;\n"
		}
		mainSrc := fmt.Sprintf("edition = \"2024\";\n%s%simport \"google/protobuf/descriptor.proto\";\n%sexport message Outer {\n%s}\n",
			pkgHdr, styleOpt, curMode.impLine, body.String())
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
		snap := ws.Snapshot()
		items, err := snap.Completions("main.proto", off)
		if err != nil {
			rt.Fatal(err)
		}

		matchesGeneratedExt := func(label string) bool {
			for _, stem := range expectedStems {
				if strings.Contains(label, stem) {
					return true
				}
			}
			return false
		}

		checked := 0
		for _, it := range items {
			if !matchesGeneratedExt(it.Label) {
				continue
			}
			checked++
			newText := it.InsertText + " = 7;"
			if curMode.inAggregate {
				if strings.HasSuffix(it.InsertText, ": ") {
					newText = it.InsertText + "1 };"
				} else {
					newText = it.InsertText + ": 1 };"
				}
			}
			edits := []TextEdit{{Span: it.ReplaceSpan, NewText: newText}}
			if it.ImportPath != "" {
				impEdit, already, okImp, pErr := snap.PlanImportEdit("main.proto", it.ImportPath)
				if pErr != nil || !okImp || already {
					rt.Fatalf("PlanImportEdit(%q) = (%+v, %v, %v, %v)", it.ImportPath, impEdit, already, okImp, pErr)
				}
				edits = append(edits, impEdit)
			}
			spliced, aErr := ApplyEdits([]byte(mainSrc), edits)
			if aErr != nil {
				rt.Fatalf("ApplyEdits(%+v): %v", edits, aErr)
			}
			if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"dep.proto":  []byte(depSrc),
					"main.proto": spliced,
				}),
				IncludeStandardImports: true,
			}); cErr != nil {
				rt.Fatalf("spliced completion %+v failed Compile: %v\nspliced:\n%s\ndep:\n%s",
					it, cErr, string(spliced), depSrc)
			}
		}
		if checked == 0 {
			rt.Fatalf("expected generated extension completions from %v, got 0 in %v\nmain:\n%s",
				expectedStems, items, mainSrc)
		}
	})
}

func TestBracketedAggregateKeyColonSuppressionBoundaries(t *testing.T) {
	t.Parallel()

	depSrc := []byte(`syntax = "proto2";
package acme.ext;
import "google/protobuf/descriptor.proto";

message Sub {
  optional int32 count = 1;
}

message Box {
  extensions 100 to 200;
}

extend google.protobuf.MessageOptions {
  optional Box box_opt = 50001;
}

extend Box {
  optional Sub sub_ext = 100;
  repeated Sub rep_ext = 101;
}
`)

	for _, tc := range []struct {
		name      string
		fieldText string
		wantColon bool
	}{
		{name: "unclosed_eof", fieldText: "[acme.ext.sub", wantColon: true},
		{name: "unclosed_newline_eof", fieldText: "[acme.ext.sub\n", wantColon: true},
		{name: "unclosed_newline_colon", fieldText: "[acme.ext.sub\n: {}", wantColon: true},
		{name: "unclosed_split_url_colon", fieldText: "[acme.ext.sub: {}", wantColon: false},
		{name: "unclosed_split_url_lbrace", fieldText: "[acme.ext.sub{}", wantColon: false},
		{name: "unclosed_split_url_langle", fieldText: "[acme.ext.sub<>", wantColon: false},
		{name: "unclosed_split_url_semi", fieldText: "[acme.ext.sub;", wantColon: true},
		{name: "unclosed_spaced_colon", fieldText: "[acme.ext.sub : {}", wantColon: false},
		{name: "unclosed_spaced_lbrace", fieldText: "[acme.ext.sub {}", wantColon: false},
		{name: "unclosed_spaced_langle", fieldText: "[acme.ext.sub <>", wantColon: false},
		{name: "unclosed_spaced_ident", fieldText: "[acme.ext.sub other", wantColon: true},
		{name: "closed_before_colon", fieldText: "[acme.ext.sub]: {}", wantColon: false},
		{name: "closed_before_lbrace", fieldText: "[acme.ext.sub] {}", wantColon: false},
		{name: "closed_before_langle", fieldText: "[acme.ext.sub] <>", wantColon: false},
		{name: "closed_before_lbrack", fieldText: "[acme.ext.rep] [{}]", wantColon: false},
		{name: "closed_before_ident", fieldText: "[acme.ext.sub] other: 1", wantColon: true},
		{name: "closed_at_rbrace", fieldText: "[acme.ext.sub]", wantColon: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			prefix := "syntax = \"proto2\";\npackage app;\nimport \"acme/ext.proto\";\nmessage M {\n  option (acme.ext.box_opt) = { "
			suffix := ""
			if !strings.HasPrefix(tc.name, "unclosed_eof") && !strings.HasPrefix(tc.name, "unclosed_newline_eof") {
				suffix = " };\n}\n"
			}
			appSrc := prefix + tc.fieldText + suffix
			ws, err := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"acme/ext.proto": depSrc,
					"app.proto":      []byte(appSrc),
				}),
				Files:                  []string{"acme/ext.proto", "app.proto"},
				IncludeStandardImports: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			cursorOff := len(prefix) + len("[acme.ext.sub")
			if strings.Contains(tc.fieldText, "[acme.ext.rep") {
				cursorOff = len(prefix) + len("[acme.ext.rep")
			}
			items, err := ws.Snapshot().Completions("app.proto", cursorOff)
			if err != nil {
				t.Fatalf("Completions: %v", err)
			}
			if len(items) == 0 {
				t.Fatalf("expected >= 1 completion item for %q, got 0", tc.fieldText)
			}
			gotColon := strings.HasSuffix(items[0].InsertText, ": ")
			if gotColon != tc.wantColon {
				t.Fatalf("InsertText=%q gotColon=%v, want %v", items[0].InsertText, gotColon, tc.wantColon)
			}
		})
	}
}

func TestDetectOptionContextOuterDelimScannerConsolidation(t *testing.T) {
	t.Parallel()

	depSrc := []byte(`edition = "2024";
package acme.dep;
import "google/protobuf/descriptor.proto";

export message SubOpt {
  int32 count = 1;
}

export message BoxOpt {
  SubOpt sub = 1;
  repeated int32 items = 2;
}

extend google.protobuf.FieldOptions {
  BoxOpt box = 50001;
  string audit_tag = 50002;
}

extend google.protobuf.EnumValueOptions {
  BoxOpt ev_box = 50003;
}

extend google.protobuf.ExtensionRangeOptions {
  BoxOpt ext_range_box = 50004;
}
`)

	newSnap := func(appSrc string) *Snapshot {
		t.Helper()
		ws, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"acme/dep.proto": depSrc,
				"app.proto":      []byte(appSrc),
			}),
			Files:                  []string{"acme/dep.proto", "app.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return ws.Snapshot()
	}

	// 1. Unclosed `<` inside closed `{ ... }` in compact options must not poison `, (` entry slicing.
	unclosedAngleInBraces := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = {\n    sub: <\n      count: 1\n  },\n  (\n}\n"
	parenOff := strings.LastIndex(unclosedAngleInBraces, "(\n}") + 1
	items, err := newSnap(unclosedAngleInBraces).Completions("app.proto", parenOff)
	if err != nil {
		t.Fatalf("Completions(after closed `{ sub: < count: 1 }, (`): %v", err)
	}
	if !slices.ContainsFunc(items, func(it CompletionItem) bool { return strings.Contains(it.Label, "audit_tag") }) {
		t.Fatalf("Completions(after closed `{ sub: < count: 1 }, (`) = %+v, want custom extension audit_tag", items)
	}

	// 2. Unmatched `>` (and `]`) inside closed `{ ... }` in compact options must neither close `[`
	//    nor break top-level `,` entry slicing.
	unmatchedCloseAngleInBraces := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [deprecated = true, (acme.dep.box) = { sub: 1 > }\n}\n"
	afterBraceOff := strings.Index(unmatchedCloseAngleInBraces, "> }") + len("> }")
	trCloseAngle := syntax.Parse([]byte(unmatchedCloseAngleInBraces), syntax.Options{File: "app.proto"})
	targetMsg, inBrack, optToks, ok := detectOptionContext(analyzeCursor(trCloseAngle, afterBraceOff))
	if !ok || !inBrack || targetMsg != "google.protobuf.FieldOptions" || len(optToks) == 0 || optToks[0].Text() != "(" {
		t.Fatalf("detectOptionContext(`{ sub: 1 > }|`) = (%q, %v, %+v, %v), want FieldOptions starting at `(`",
			targetMsg, inBrack, optToks, ok)
	}
	if itemsAfterBrace, cErr := newSnap(unmatchedCloseAngleInBraces).Completions("app.proto", afterBraceOff); cErr != nil || len(itemsAfterBrace) != 0 {
		t.Fatalf("Completions(`{ sub: 1 > }|`) = (%+v, %v), want empty", itemsAfterBrace, cErr)
	}

	unmatchedAngleAndBrackNextOpt := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [deprecated = true, (acme.dep.box) = { sub: 1 > items: ] }, (\n}\n"
	nextParenOff := strings.LastIndex(unmatchedAngleAndBrackNextOpt, "(\n}") + 1
	nextItems, err := newSnap(unmatchedAngleAndBrackNextOpt).Completions("app.proto", nextParenOff)
	if err != nil || !slices.ContainsFunc(nextItems, func(it CompletionItem) bool { return strings.Contains(it.Label, "audit_tag") }) {
		t.Fatalf("Completions(after `{ sub: 1 > items: ] }, (`) = (%+v, %v), want custom extension audit_tag", nextItems, err)
	}

	// 3. Outer `;` terminates an unclosed `[` compact options list.
	afterSemiSameLine := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [deprecated = true; \n}\n"
	semiSpaceOff := strings.Index(afterSemiSameLine, "; ") + 2
	semiItems, err := newSnap(afterSemiSameLine).Completions("app.proto", semiSpaceOff)
	if err != nil || !slices.ContainsFunc(semiItems, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(after `[deprecated = true; |`) = (%+v, %v), want message field type completions", semiItems, err)
	}
	if slices.ContainsFunc(semiItems, func(it CompletionItem) bool { return it.Label == "json_name" }) {
		t.Fatalf("Completions(after `[deprecated = true; |`) leaked FieldOptions: %+v", semiItems)
	}
	// Also verify detectOptionContext directly when stmtToks explicitly carries `[ ... ; ...`.
	trSemiDirect := syntax.Parse([]byte("edition = \"2024\";\nexport message M {\n  string id = 1 [deprecated = true; foo\n}\n"), syntax.Options{File: "app.proto"})
	var rawSemiToks []cst.Token
	for tok := range trSemiDirect.Root().Tokens() {
		if tok.Text() == "string" || len(rawSemiToks) > 0 {
			rawSemiToks = append(rawSemiToks, tok)
			if tok.Text() == "foo" {
				break
			}
		}
	}
	if _, _, _, okSemi := detectOptionContext(cursorContext{
		tree:              trSemiDirect,
		cursorContainment: cursorContainment{blockKind: cst.KindMessageDecl},
		stmtToks:          rawSemiToks,
	}); okSemi {
		t.Fatalf("detectOptionContext with outer `;` inside stmtToks returned ok=true, want false")
	}

	// 4. Negative controls: commas inside `{ ... }`, `(...)`, or nested `[...]` must not advance entryStartIdx,
	//    and an unclosed `{` inside `[` (`braceDepth > 0`) must not match outer compact-option context.
	commaInBraces := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = { count: 1, items: 2 }\n}\n"
	commaInBracesOff := strings.Index(commaInBraces, "2 }") + 3
	trCommaBraces := syntax.Parse([]byte(commaInBraces), syntax.Options{File: "app.proto"})
	if _, _, cbToks, okCB := detectOptionContext(analyzeCursor(trCommaBraces, commaInBracesOff)); !okCB || len(cbToks) == 0 || cbToks[0].Text() != "(" {
		t.Fatalf("detectOptionContext(after `{ count: 1, items: 2 }|`) = (%+v, %v), want optTokens starting at `(`", cbToks, okCB)
	}
	if got, cErr := newSnap(commaInBraces).Completions("app.proto", commaInBracesOff); cErr != nil || len(got) != 0 {
		t.Fatalf("Completions(after `{ count: 1, items: 2 }|`) = (%+v, %v), want empty", got, cErr)
	}
	insideOpenBrace := strings.Index(commaInBraces, "{ count:") + 2
	if _, _, _, okInBrace := detectOptionContext(analyzeCursor(trCommaBraces, insideOpenBrace)); okInBrace {
		t.Fatalf("detectOptionContext(inside `{ |count: 1`) returned ok=true at braceDepth=1, want false")
	}
	commaInParens := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box, \n}\n"
	if got, cErr := newSnap(commaInParens).Completions("app.proto", strings.Index(commaInParens, "box, ")+len("box, ")); cErr != nil || len(got) != 0 {
		t.Fatalf("Completions(`[(acme.dep.box, |`) = (%+v, %v), want empty", got, cErr)
	}
	nestedBrack := "edition = \"2024\";\npackage acme.app;\nexport message M {\n  string id = 1 [foo = [1, 2]\n}\n"
	trNested := syntax.Parse([]byte(nestedBrack), syntax.Options{File: "app.proto"})
	_, _, nestedToks, okNested := detectOptionContext(analyzeCursor(trNested, strings.Index(nestedBrack, "2]")+2))
	if !okNested || len(nestedToks) == 0 || nestedToks[0].Text() != "foo" {
		t.Fatalf("detectOptionContext(`[foo = [1, 2]|`) = (%+v, %v), want optTokens starting at `foo`", nestedToks, okNested)
	}
	unclosedNestedBrack := "edition = \"2024\";\npackage acme.app;\nexport message M {\n  string id = 1 [foo = [\n}\n"
	trUnclosedNested := syntax.Parse([]byte(unclosedNestedBrack), syntax.Options{File: "app.proto"})
	if _, _, _, okUN := detectOptionContext(analyzeCursor(trUnclosedNested, strings.Index(unclosedNestedBrack, "= [")+3)); okUN {
		t.Fatalf("detectOptionContext(`[foo = [|`) returned ok=true at brackDepth=2, want false")
	}

	// 5. Spilled `{ ... }` cst.KindError inside unclosed `[` preserves outer compact-option context
	//    across sibling CST nodes (suppressing block completions after `}` and completing `, (acme.dep.`
	//    across field, enum value, and `extensions` declarations), while closed `]` recovers on the next line.
	spilledFieldBlank := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    edition_defaults = { edition: EDITION_2023, value: \"foo\" }\n    \n}\n"
	spilledFieldBlankOff := strings.Index(spilledFieldBlank, "}\n    \n}") + len("}\n    ")
	if got, cErr := newSnap(spilledFieldBlank).Completions("app.proto", spilledFieldBlankOff); cErr != nil || len(got) != 0 {
		t.Fatalf("Completions(blank line below spilled `{ ... }` inside unclosed `[`) = (%+v, %v), want empty", got, cErr)
	}
	spilledSingleLine := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) { count: 1 } \n}\n"
	if got, cErr := newSnap(spilledSingleLine).Completions("app.proto", strings.Index(spilledSingleLine, "{ count: 1 } ")+len("{ count: 1 } ")); cErr != nil || len(got) != 0 {
		t.Fatalf("Completions(`[(acme.dep.box) { count: 1 } |`) = (%+v, %v), want empty", got, cErr)
	}
	for _, tc := range []struct {
		name      string
		src       string
		after     string
		wantLabel string
	}{
		{
			name:      "field_spilled_comma_next_line",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [\n    deprecated = true\n    edition_defaults = { edition: EDITION_2023, value: \"foo\" },\n    (acme.dep.\n}\n",
			after:     "(acme.dep.",
			wantLabel: "(acme.dep.box)",
		},
		{
			name:      "field_spilled_comma_same_line",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) { count: 1 }, (acme.dep.\n}\n",
			after:     ", (acme.dep.",
			wantLabel: "(acme.dep.box)",
		},
		{
			name:      "enum_value_spilled_comma",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport enum E {\n  ZERO = 0 [(acme.dep.ev_box) { count: 1 }, (acme.dep.\n}\n",
			after:     ", (acme.dep.",
			wantLabel: "(acme.dep.ev_box)",
		},
		{
			name:      "extensions_spilled_comma",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  extensions 1 to 10 [(acme.dep.ext_range_box) { count: 1 }, (acme.dep.\n}\n",
			after:     ", (acme.dep.",
			wantLabel: "(acme.dep.ext_range_box)",
		},
		{
			name:      "field_unclosed_paren_closed_brace_comma_same_line",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box = { count: 1 }, (acme.dep.\n}\n",
			after:     ", (acme.dep.",
			wantLabel: "(acme.dep.box)",
		},
		{
			name:      "field_unclosed_paren_closed_brace_comma_next_line",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box = { count: 1 },\n    (acme.dep.\n}\n",
			after:     ",\n    (acme.dep.",
			wantLabel: "(acme.dep.audit_tag)",
		},
	} {
		off := strings.Index(tc.src, tc.after) + len(tc.after)
		got, cErr := newSnap(tc.src).Completions("app.proto", off)
		if cErr != nil || !slices.ContainsFunc(got, func(it CompletionItem) bool { return it.Label == tc.wantLabel }) {
			t.Fatalf("%s: Completions = (%+v, %v), want %q", tc.name, got, cErr, tc.wantLabel)
		}
	}
	closedSpilledNextLine := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) { count: 1 }]\n  \n}\n"
	if got, cErr := newSnap(closedSpilledNextLine).Completions("app.proto", strings.Index(closedSpilledNextLine, "]\n  ")+len("]\n  ")); cErr != nil ||
		!slices.ContainsFunc(got, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(closed `[(acme.dep.box) { count: 1 }]\\n  |`) = (%+v, %v), want message field completions", got, cErr)
	}

	// 6. Built-in `EnumValueOptions` fields after `,` inside an unclosed `[` complete option values
	//    (`deprecated = |`, `deprecated = t|`, `debug_redact = |`), while `deprecated = 1;` and `ONE = |`
	//    complete enum value numbers.
	for _, tc := range []struct {
		name        string
		tail        string
		cursorAfter string
		wantKind    CompletionKind
		wantLabel   string
	}{
		{
			name:        "enum_opt_deprecated_eq_value",
			tail:        "deprecated = ",
			cursorAfter: "deprecated = ",
			wantKind:    CompletionKeyword,
			wantLabel:   "true",
		},
		{
			name:        "enum_opt_deprecated_eq_t",
			tail:        "deprecated = t",
			cursorAfter: "deprecated = t",
			wantKind:    CompletionKeyword,
			wantLabel:   "true",
		},
		{
			name:        "enum_opt_debug_redact_eq_value",
			tail:        "debug_redact = ",
			cursorAfter: "debug_redact = ",
			wantKind:    CompletionKeyword,
			wantLabel:   "false",
		},
		{
			name:        "enum_val_named_deprecated_with_int",
			tail:        "deprecated = 1;",
			cursorAfter: "deprecated = ",
			wantKind:    CompletionFieldNumber,
			wantLabel:   "2",
		},
		{
			name:        "enum_val_ONE_eq",
			tail:        "ONE = ",
			cursorAfter: "ONE = ",
			wantKind:    CompletionFieldNumber,
			wantLabel:   "1",
		},
	} {
		src := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport enum E {\n  ZERO = 0 [(acme.dep.ev_box) { count: 1 },\n    " + tc.tail + "\n}\n"
		off := strings.Index(src, tc.cursorAfter) + len(tc.cursorAfter)
		got, cErr := newSnap(src).Completions("app.proto", off)
		if cErr != nil || !slices.ContainsFunc(got, func(it CompletionItem) bool {
			return it.Kind == tc.wantKind && it.Label == tc.wantLabel
		}) {
			t.Fatalf("%s: Completions = (%+v, %v), want kind=%v label=%q", tc.name, got, cErr, tc.wantKind, tc.wantLabel)
		}
	}

	// 7. Angle-bracket `= < ... >` symmetry inside compact options `[...]`:
	//    - Commas inside unclosed `= < count: 1, |` (and nested `< sub: < count: 1 >, |`) must NOT suggest root FieldOptions.
	//    - Closed `= < count: 1, items: 2 >|` keeps `optTokens` rooted at `(` and completes `(acme.dep.box)` after `, (`.
	//    - Bracketed keys `[ext]` (and unmatched `]`) inside `= < ... >` must NOT prematurely decrement outer `compactDepth`.
	for _, unclosedAngleCompact := range []struct {
		name  string
		src   string
		after string
	}{
		{
			name:  "comma_inside_unclosed_angle_compact_opt",
			src:   "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < count: 1, \n}\n",
			after: "count: 1, ",
		},
		{
			name:  "comma_inside_nested_angle_compact_opt",
			src:   "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < sub: = < count: 1 >, \n}\n",
			after: "count: 1 >, ",
		},
	} {
		off := strings.Index(unclosedAngleCompact.src, unclosedAngleCompact.after) + len(unclosedAngleCompact.after)
		trUA := syntax.Parse([]byte(unclosedAngleCompact.src), syntax.Options{File: "app.proto"})
		if _, _, _, okUA := detectOptionContext(analyzeCursor(trUA, off)); okUA {
			t.Fatalf("%s: detectOptionContext returned ok=true inside unclosed `= < ...`, want false", unclosedAngleCompact.name)
		}
		if got, cErr := newSnap(unclosedAngleCompact.src).Completions("app.proto", off); cErr != nil || len(got) != 0 {
			t.Fatalf("%s: Completions = (%+v, %v), want empty without leaked FieldOptions", unclosedAngleCompact.name, got, cErr)
		}
	}

	closedAngleWithComma := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < count: 1, items: 2 >\n}\n"
	closedAngleEndOff := strings.Index(closedAngleWithComma, "2 >") + len("2 >")
	trClosedAngle := syntax.Parse([]byte(closedAngleWithComma), syntax.Options{File: "app.proto"})
	targetCA, inBrackCA, toksCA, okCA := detectOptionContext(analyzeCursor(trClosedAngle, closedAngleEndOff))
	if !okCA || !inBrackCA || targetCA != "google.protobuf.FieldOptions" || len(toksCA) == 0 || toksCA[0].Text() != "(" {
		t.Fatalf("detectOptionContext(`= < count: 1, items: 2 >|`) = (%q, %v, %+v, %v), want FieldOptions starting at `(`",
			targetCA, inBrackCA, toksCA, okCA)
	}
	if got, cErr := newSnap(closedAngleWithComma).Completions("app.proto", closedAngleEndOff); cErr != nil || len(got) != 0 {
		t.Fatalf("Completions(`= < count: 1, items: 2 >|`) = (%+v, %v), want empty", got, cErr)
	}

	for _, nextEntryAfterAngle := range []struct {
		name      string
		src       string
		after     string
		wantLabel string
	}{
		{
			name:      "after_angle_comma_open_paren",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < count: 1, items: 2 >, (\n}\n",
			after:     ">, (",
			wantLabel: "(dep.box)",
		},
		{
			name:      "after_angle_with_bracketed_ext_key_comma_prefix",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < [ext]: 1 >, (acme.dep.\n}\n",
			after:     ">, (acme.dep.",
			wantLabel: "(acme.dep.box)",
		},
		{
			name:      "after_angle_with_unmatched_close_brack_comma_prefix",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < items: ] >, (acme.dep.\n}\n",
			after:     ">, (acme.dep.",
			wantLabel: "(acme.dep.box)",
		},
	} {
		off := strings.Index(nextEntryAfterAngle.src, nextEntryAfterAngle.after) + len(nextEntryAfterAngle.after)
		got, cErr := newSnap(nextEntryAfterAngle.src).Completions("app.proto", off)
		if cErr != nil || !slices.ContainsFunc(got, func(it CompletionItem) bool { return it.Label == nextEntryAfterAngle.wantLabel }) {
			t.Fatalf("%s: Completions = (%+v, %v), want %s", nextEntryAfterAngle.name, got, cErr, nextEntryAfterAngle.wantLabel)
		}
	}

	closedAngleAndOuterBrack := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < [ext]: 1 >]\n  \n}\n"
	afterOuterBrackBlank := strings.Index(closedAngleAndOuterBrack, ">]\n  ") + len(">]\n  ")
	if got, cErr := newSnap(closedAngleAndOuterBrack).Completions("app.proto", afterOuterBrackBlank); cErr != nil ||
		!slices.ContainsFunc(got, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(blank line after `= < [ext]: 1 >]`) = (%+v, %v), want message field completions", got, cErr)
	}

	// 8. Split CST compact-option recovery when `= < ... >` spans `KindCompactOptions` + `KindError`
	//    siblings (due to nested `{ ... }` or multiple `]` tokens inside `< ... >`):
	for _, splitAngleCompact := range []struct {
		name      string
		src       string
		after     string
		wantLabel string
	}{
		{
			name:      "split_brace_and_close_brack_inside_angle_then_builtin_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < sub: { count: 1 }, items: ] >,\n    dep\n}\n",
			after:     ",\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "split_brace_and_close_brack_inside_angle_then_custom_opt",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < sub: { count: 1 }, items: ] >,\n    (acme.dep.\n}\n",
			after:     ",\n    (acme.dep.",
			wantLabel: "(acme.dep.box)",
		},
		{
			name:      "split_brace_newline_after_inner_comma_then_close_brack_in_angle",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < sub: { count: 1 },\n    string: ] >,\n    dep\n}\n",
			after:     ">,\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "two_close_bracks_inside_angle_then_builtin_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < a: ], b: ] >,\n    dep\n}\n",
			after:     ",\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "two_close_bracks_inside_angle_then_custom_opt",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < a: ], b: ] >,\n    (acme.dep.\n}\n",
			after:     ",\n    (acme.dep.",
			wantLabel: "(acme.dep.box)",
		},
		{
			name:      "extensions_two_close_bracks_inside_angle_then_verif",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  extensions 10 to 20 [(acme.dep.ext_range_box) = < a: ], b: ] >,\n    verif\n}\n",
			after:     ",\n    verif",
			wantLabel: "verification",
		},
		{
			name:      "enum_value_split_brace_and_close_brack_inside_angle_then_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport enum E {\n  ZERO = 0 [(acme.dep.ev_box) = < sub: { count: 1 }, items: ] >,\n    dep\n}\n",
			after:     ",\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "split_brace_no_comma_then_items_close_brack_inside_angle_then_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = <\n    sub: { count: 1 }\n    items: ]\n  >,\n    dep\n}\n",
			after:     ">,\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "split_keyword_message_brace_inside_angle_then_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = <\n    message: { count: 1 },\n    items: ]\n  >,\n    dep\n}\n",
			after:     ">,\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "split_brace_no_comma_then_keyword_message_brace_inside_angle_then_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = <\n    sub: { count: 1 }\n    message: { count: 1 },\n    items: ]\n  >,\n    dep\n}\n",
			after:     ">,\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "split_colonless_sub_brace_no_comma_inside_angle_then_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = <\n    sub { count: 1 }\n    items: ]\n  >,\n    dep\n}\n",
			after:     ">,\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "split_two_colonless_sub_braces_no_comma_inside_angle_then_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = <\n    a: { count: 1 }\n    sub { count: 1 }\n    items: ]\n  >,\n    dep\n}\n",
			after:     ">,\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "enum_value_split_brace_no_comma_then_items_close_brack_inside_angle_then_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport enum E {\n  ZERO = 0 [(acme.dep.ev_box) = <\n    sub: { count: 1 }\n    items: ]\n  >,\n    dep\n}\n",
			after:     ">,\n    dep",
			wantLabel: "deprecated",
		},
	} {
		off := strings.Index(splitAngleCompact.src, splitAngleCompact.after) + len(splitAngleCompact.after)
		got, cErr := newSnap(splitAngleCompact.src).Completions("app.proto", off)
		if cErr != nil || !slices.ContainsFunc(got, func(it CompletionItem) bool { return it.Label == splitAngleCompact.wantLabel }) {
			t.Fatalf("%s: Completions = (%+v, %v), want %q", splitAngleCompact.name, got, cErr, splitAngleCompact.wantLabel)
		}
		if slices.ContainsFunc(got, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
			t.Fatalf("%s: Completions leaked scalar type 'int32': %+v", splitAngleCompact.name, got)
		}
		if tag, ok := NextMessageFieldNumberInSource("app.proto", []byte(splitAngleCompact.src), off); ok {
			t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", splitAngleCompact.name, tag, off)
		}
	}

	closedTwoBracksInAngle := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < a: ], b: ] >]\n  \n}\n"
	closedTwoBracksBlankOff := strings.Index(closedTwoBracksInAngle, ">]\n  ") + len(">]\n  ")
	if got, cErr := newSnap(closedTwoBracksInAngle).Completions("app.proto", closedTwoBracksBlankOff); cErr != nil ||
		!slices.ContainsFunc(got, func(it CompletionItem) bool { return it.Kind == CompletionScalarType && it.Label == "int32" }) {
		t.Fatalf("Completions(blank line after `= < a: ], b: ] >]`) = (%+v, %v), want message field completions", got, cErr)
	}

	// 9. Compact and block `< ... >` option recovery across interior `{ count: 1 }` followed by 1-token stubs
	//    (`mes`, `mes\n  count: 2`) and textformat lookalikes (`map < count: 1 >`, `optional\n  count: 2`,
	//    `export\n  message: "hi"`).
	for _, tc := range []struct {
		name      string
		src       string
		after     string
		wantLabel string
	}{
		{
			name:      "compact_brace_then_mes_stub_before_close_angle_then_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = <\n    sub: { count: 1 }\n    mes\n  >,\n    dep\n}\n",
			after:     ">,\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "compact_brace_then_mes_and_count_before_close_angle_then_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = <\n    sub: { count: 1 }\n    mes\n    count: 2\n  >,\n    dep\n}\n",
			after:     ">,\n    dep",
			wantLabel: "deprecated",
		},
		{
			name:      "compact_brace_then_map_optional_export_lookalikes_before_close_angle_then_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = <\n    sub: { count: 1 }\n    map < count: 1 >\n    optional\n    count: 2\n    export\n    message: \"hi\"\n  >,\n    dep\n}\n",
			after:     ">,\n    dep",
			wantLabel: "deprecated",
		},
	} {
		off := strings.Index(tc.src, tc.after) + len(tc.after)
		got, cErr := newSnap(tc.src).Completions("app.proto", off)
		if cErr != nil || !slices.ContainsFunc(got, func(it CompletionItem) bool { return it.Label == tc.wantLabel }) {
			t.Fatalf("%s: Completions = (%+v, %v), want %q", tc.name, got, cErr, tc.wantLabel)
		}
		if tag, ok := NextMessageFieldNumberInSource("app.proto", []byte(tc.src), off); ok {
			t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", tc.name, tag, off)
		}
	}

	// 10. Semicolon textformat field separators inside compact and block `= < ... >` option aggregates.
	for _, tc := range []struct {
		name      string
		src       string
		after     string
		wantLabel string
	}{
		{
			name:      "compact_angle_with_semicolon_separator_then_builtin_dep",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < count: 1; items: 2 >, dep\n}\n",
			after:     ">, dep",
			wantLabel: "deprecated",
		},
		{
			name:      "compact_nested_angle_with_semicolon_separator_then_custom_opt",
			src:       "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < sub: < count: 1; option: 2 >; reserved: 3 >, (acme.dep.\n}\n",
			after:     ">, (acme.dep.",
			wantLabel: "(acme.dep.box)",
		},
	} {
		off := strings.Index(tc.src, tc.after) + len(tc.after)
		got, cErr := newSnap(tc.src).Completions("app.proto", off)
		if cErr != nil || !slices.ContainsFunc(got, func(it CompletionItem) bool { return it.Label == tc.wantLabel }) {
			t.Fatalf("%s: Completions = (%+v, %v), want %q", tc.name, got, cErr, tc.wantLabel)
		}
		if tag, ok := NextMessageFieldNumberInSource("app.proto", []byte(tc.src), off); ok {
			t.Fatalf("%s: false-positive NextMessageFieldNumberInSource=%d at off=%d", tc.name, tag, off)
		}
	}

	unclosedCompactSemiAngle := "edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message M {\n  string id = 1 [(acme.dep.box) = < count: 1; items: 2, \n}\n"
	unclosedCompactSemiOff := strings.Index(unclosedCompactSemiAngle, "items: 2, ") + len("items: 2, ")
	trUCSA := syntax.Parse([]byte(unclosedCompactSemiAngle), syntax.Options{File: "app.proto"})
	if _, _, _, okUCSA := detectOptionContext(analyzeCursor(trUCSA, unclosedCompactSemiOff)); okUCSA {
		t.Fatal("detectOptionContext returned ok=true inside unclosed `= < count: 1; items: 2, |`, want false")
	}
	if got, cErr := newSnap(unclosedCompactSemiAngle).Completions("app.proto", unclosedCompactSemiOff); cErr != nil || len(got) != 0 {
		t.Fatalf("Completions(unclosed `= < count: 1; items: 2, |`) = (%+v, %v), want empty", got, cErr)
	}
}

func TestOptionAndBracketScopedPrefixOutwardQualification(t *testing.T) {
	t.Parallel()

	collectLabels := func(items []CompletionItem) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Label)
		}
		return out
	}

	assertCompletionsAndCompile := func(
		name string,
		files map[string][]byte,
		fileOrder []string,
		mainPath string,
		cursorAfter string,
		tail string,
		wantPresent []string,
		wantAbsent []string,
	) {
		t.Helper()
		mainBytes := files[mainPath]
		mainSrc := string(mainBytes)
		idx := strings.Index(mainSrc, cursorAfter)
		if idx < 0 {
			t.Fatalf("%s: marker %q not found in %s", name, cursorAfter, mainSrc)
		}
		off := idx + len(cursorAfter)
		ws, err := New(Options{
			Resolver:               source.MustNewMap(files),
			Files:                  fileOrder,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("%s: New: %v", name, err)
		}
		items, err := ws.Snapshot().Completions(mainPath, off)
		if err != nil {
			t.Fatalf("%s: Completions: %v", name, err)
		}
		labels := collectLabels(items)
		for _, want := range wantPresent {
			if !slices.Contains(labels, want) {
				t.Fatalf("%s: missing expected completion %q in %v", name, want, labels)
			}
		}
		for _, bad := range wantAbsent {
			if slices.Contains(labels, bad) {
				t.Fatalf("%s: unexpected completion %q in %v", name, bad, labels)
			}
		}
		for _, it := range items {
			if !slices.Contains(wantPresent, it.Label) {
				continue
			}
			spliced := mainSrc[:it.ReplaceSpan.Start] + it.InsertText + tail + mainSrc[it.ReplaceSpan.End:]
			resMap := make(map[string][]byte, len(files))
			for k, v := range files {
				resMap[k] = v
			}
			resMap[mainPath] = []byte(spliced)
			if _, cErr := compile.Compile([]string{mainPath}, compile.Options{
				Resolver:               source.MustNewMap(resMap),
				IncludeStandardImports: true,
			}); cErr != nil {
				t.Fatalf("%s: spliced %q failed Compile: %v\nspliced:\n%s", name, it.Label, cErr, spliced)
			}
		}
	}

	// 1. Two-segment repeated package `acme.acme` dotted-prefix positive and negative controls
	// across bracketed aggregate extensions and parenthesized options (with and without inner `message acme {}`).
	depAcme2 := []byte(`edition = "2024";
package acme.acme;
import "google/protobuf/descriptor.proto";
export message Box {
  extensions 100 to 200;
}
extend google.protobuf.MessageOptions {
  Box box_opt = 50000;
  int32 alpha_opt = 50001;
  int32 beta_opt = 50002;
}
extend Box {
  int32 alpha_ext = 101;
  int32 beta_ext = 102;
}
export message Holder {
  extend google.protobuf.MessageOptions {
    int32 nested_tag = 50003;
  }
}
`)

	assertCompletionsAndCompile(
		"bracket_acme2_prefix_acme_dot_a",
		map[string][]byte{
			"dep.proto": []byte(depAcme2),
			"main.proto": []byte(`edition = "2024";
package acme.acme;
import "dep.proto";
export message Use {
  option (.acme.acme.box_opt) = { [acme.a
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"[acme.a",
		"1 };\n",
		[]string{"[acme.alpha_ext]"},
		[]string{"[beta_ext]", "[acme.beta_ext]", "[alpha_ext]", "[acme.acme.alpha_ext]"},
	)

	assertCompletionsAndCompile(
		"paren_acme2_prefix_acme_dot_a",
		map[string][]byte{
			"dep.proto": []byte(depAcme2),
			"main.proto": []byte(`edition = "2024";
package acme.acme;
import "dep.proto";
export message Use {
  option (acme.a
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"(acme.a",
		" = 7;",
		[]string{"(acme.alpha_opt)"},
		[]string{"(beta_opt)", "(.acme.acme.beta_opt)", "(acme.beta_opt)", "(alpha_opt)", "(acme.acme.alpha_opt)"},
	)

	assertCompletionsAndCompile(
		"paren_acme2_prefix_acme_dot_acme_dot_b",
		map[string][]byte{
			"dep.proto": []byte(depAcme2),
			"main.proto": []byte(`edition = "2024";
package acme.acme;
import "dep.proto";
export message Use {
  option (acme.acme.b
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"(acme.acme.b",
		" = 7;",
		[]string{"(.acme.acme.beta_opt)"},
		[]string{"(alpha_opt)", "(acme.alpha_opt)", "(.acme.acme.alpha_opt)", "(beta_opt)", "(acme.acme.beta_opt)"},
	)

	assertCompletionsAndCompile(
		"paren_acme2_shadowed_by_outer_msg_acme_dot_b",
		map[string][]byte{
			"dep.proto": []byte(depAcme2),
			"main.proto": []byte(`edition = "2024";
package acme.acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "dep.proto";
export message Outer {
  export message acme {}
  export message Inner {
    option (acme.b
  }
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"(acme.b",
		" = 7;",
		[]string{"(.acme.acme.beta_opt)"},
		[]string{"(beta_opt)", "(acme.beta_opt)", "(alpha_opt)", "(acme.alpha_opt)", "(.acme.acme.alpha_opt)"},
	)

	assertCompletionsAndCompile(
		"paren_acme2_import_option_short_name_rooted_fallback",
		map[string][]byte{
			"dep.proto": []byte(depAcme2),
			"main.proto": []byte(`edition = "2024";
package acme.acme;
option features.enforce_naming_style = STYLE_LEGACY;
import option "dep.proto";
export message Outer {
  export message acme {}
  export message Inner {
    option (nest
  }
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"(nest",
		" = 7;",
		[]string{"(.acme.acme.Holder.nested_tag)"},
		[]string{"(Holder.nested_tag)", "(acme.Holder.nested_tag)", "(acme.acme.Holder.nested_tag)"},
	)

	// 2. Three-segment repeated package `acme.acme.acme` dotted-prefix positive and negative controls.
	depAcme3 := []byte(`edition = "2024";
package acme.acme.acme;
import "google/protobuf/descriptor.proto";
export message Box {
  extensions 100 to 200;
}
extend google.protobuf.MessageOptions {
  Box box_opt = 50000;
  int32 alpha_opt = 50001;
  int32 beta_opt = 50002;
}
extend Box {
  int32 alpha_ext = 101;
  int32 beta_ext = 102;
}
`)

	assertCompletionsAndCompile(
		"bracket_acme3_empty_prefix_picks_most_qualified_valid_suffix",
		map[string][]byte{
			"dep.proto": []byte(depAcme3),
			"main.proto": []byte(`edition = "2024";
package acme.acme.acme;
import "dep.proto";
export message Use {
  option (.acme.acme.acme.box_opt) = { [
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"= { [",
		"1 };\n",
		[]string{"[acme.alpha_ext]", "[acme.beta_ext]"},
		[]string{"[acme.acme.alpha_ext]", "[acme.acme.acme.alpha_ext]"},
	)

	assertCompletionsAndCompile(
		"bracket_acme3_self_shadowed_two_seg_prefix_does_not_strip_inward",
		map[string][]byte{
			"dep.proto": []byte(depAcme3),
			"main.proto": []byte(`edition = "2024";
package acme.acme.acme;
import "dep.proto";
export message Use {
  option (.acme.acme.acme.box_opt) = { [acme.acme.a
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"[acme.acme.a",
		"1 };\n",
		nil,
		[]string{"[alpha_ext]", "[acme.alpha_ext]", "[beta_ext]", "[acme.beta_ext]", "[acme.acme.alpha_ext]"},
	)

	assertCompletionsAndCompile(
		"paren_acme3_prefix_acme_dot_acme_dot_a",
		map[string][]byte{
			"dep.proto": []byte(depAcme3),
			"main.proto": []byte(`edition = "2024";
package acme.acme.acme;
import "dep.proto";
export message Use {
  option (acme.acme.a
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"(acme.acme.a",
		" = 7;",
		[]string{"(.acme.acme.acme.alpha_opt)"},
		[]string{"(beta_opt)", "(acme.beta_opt)", "(.acme.acme.acme.beta_opt)", "(alpha_opt)", "(acme.alpha_opt)"},
	)

	// 3. Intermediate nested-message relative option suffixes (`(Mid.` and `(Outer.Mid.`).
	nestedOptProto := `edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
export message Outer {
  export message Mid {
    extend google.protobuf.MessageOptions {
      int32 my_opt = 50011;
    }
    export message LeafA {
      option (Mid.
    }
  }
}
`
	assertCompletionsAndCompile(
		"nested_msg_intermediate_Mid_dot",
		map[string][]byte{"main.proto": []byte(nestedOptProto)},
		[]string{"main.proto"},
		"main.proto",
		"(Mid.",
		" = 7;",
		[]string{"(Mid.my_opt)"},
		[]string{"(my_opt)", "(Outer.Mid.my_opt)", "(acme.Outer.Mid.my_opt)"},
	)

	nestedOuterMidProto := `edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
export message Outer {
  export message Mid {
    extend google.protobuf.MessageOptions {
      int32 my_opt = 50011;
    }
    export message LeafB {
      option (Outer.Mid.
    }
  }
}
`
	assertCompletionsAndCompile(
		"nested_msg_intermediate_Outer_dot_Mid_dot",
		map[string][]byte{"main.proto": []byte(nestedOuterMidProto)},
		[]string{"main.proto"},
		"main.proto",
		"(Outer.Mid.",
		" = 7;",
		[]string{"(Outer.Mid.my_opt)"},
		[]string{"(my_opt)", "(Mid.my_opt)", "(acme.Outer.Mid.my_opt)"},
	)

	// 4. Outward qualification under `import option` in `package acme.sub` and `package acme.acme.acme`:
	// `(Holder.` and `[Holder.` qualify outward to full package `(acme.sub.Holder.nested_tag)` / `[acme.sub.Holder.nested_box_tag]`,
	// and in `package acme.acme.acme` skip self-shadowed suffixes to `(acme.Holder.nested_tag)`.
	depSub := []byte(`edition = "2024";
package acme.sub;
import "google/protobuf/descriptor.proto";
export message Box {
  extensions 100 to 200;
}
extend google.protobuf.MessageOptions {
  Box box_opt = 50000;
}
export message Holder {
  extend google.protobuf.MessageOptions {
    int32 nested_tag = 50053;
  }
  extend Box {
    int32 nested_box_tag = 101;
  }
}
`)
	assertCompletionsAndCompile(
		"import_option_paren_Holder_dot_qualifies_outward_to_package",
		map[string][]byte{
			"dep.proto": []byte(depSub),
			"main.proto": []byte(`edition = "2024";
package acme.sub;
import option "dep.proto";
export message Use {
  option (Holder.
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"(Holder.",
		" = 7;",
		[]string{"(acme.sub.Holder.nested_tag)"},
		[]string{"(Holder.nested_tag)", "(sub.Holder.nested_tag)"},
	)

	assertCompletionsAndCompile(
		"import_option_bracket_Holder_dot_picks_most_qualified_outward",
		map[string][]byte{
			"dep.proto": []byte(depSub),
			"main.proto": []byte(`edition = "2024";
package acme.sub;
import option "dep.proto";
export message Use {
  option (box_opt) = { [Holder.
}
`),
		},
		[]string{"dep.proto", "main.proto"},
		"main.proto",
		"[Holder.",
		"1 };\n",
		[]string{"[acme.sub.Holder.nested_box_tag]"},
		[]string{"[Holder.nested_box_tag]", "[sub.Holder.nested_box_tag]"},
	)

	// 5. Three-segment `package acme.acme.acme` under `import option` at `(Holder.` skips self-shadowed
	// `acme.acme.acme.Holder.nested_tag` and `acme.acme.Holder.nested_tag` down to `tail[0]` `(acme.Holder.nested_tag)`.
	boxAcme3 := []byte(`edition = "2024";
package acme.acme.acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
export message OuterBox {
  export message acme {}
  export message Box {
    extensions 100 to 200;
  }
}
extend google.protobuf.MessageOptions {
  OuterBox.Box box_opt = 50000;
}
`)
	depAcme3Holder := []byte(`edition = "2024";
package acme.acme.acme;
import "google/protobuf/descriptor.proto";
import "box.proto";
export message Holder {
  extend google.protobuf.MessageOptions {
    int32 nested_tag = 50053;
  }
  extend OuterBox.Box {
    int32 nested_box_tag = 101;
  }
}
`)
	assertCompletionsAndCompile(
		"import_option_acme3_paren_Holder_dot_reaches_tail_zero",
		map[string][]byte{
			"box.proto":  boxAcme3,
			"dep.proto":  depAcme3Holder,
			"main.proto": []byte("edition = \"2024\";\npackage acme.acme.acme;\nimport \"box.proto\";\nimport option \"dep.proto\";\nexport message Use {\n  option (Holder.\n}\n"),
		},
		[]string{"box.proto", "dep.proto", "main.proto"},
		"main.proto",
		"(Holder.",
		" = 7;",
		[]string{"(acme.Holder.nested_tag)"},
		[]string{"(Holder.nested_tag)", "(acme.acme.Holder.nested_tag)", "(acme.acme.acme.Holder.nested_tag)"},
	)

	// When all non-rooted bracket candidates are shadowed (`OuterBox.acme` in runtime-imported `box.proto`
	// shadows `acme.*` and `import option "dep.proto"` forbids `Holder.*`), bracket mode must never emit
	// illegal leading-dot `[.acme...]` across empty, dotted, or short-name prefixes.
	for _, brackPrefix := range []string{"[", "[Holder.", "[nested_box"} {
		mainBrackShadow := fmt.Sprintf(`edition = "2024";
package acme.acme.acme;
import "box.proto";
import option "dep.proto";
export message Use {
  option (.acme.acme.acme.box_opt) = { %s
}
`, brackPrefix)
		wsBS, err := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"box.proto":  boxAcme3,
				"dep.proto":  depAcme3Holder,
				"main.proto": []byte(mainBrackShadow),
			}),
			Files:                  []string{"box.proto", "dep.proto", "main.proto"},
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		offBS := strings.Index(mainBrackShadow, "{ "+brackPrefix) + len("{ "+brackPrefix)
		itemsBS, err := wsBS.Snapshot().Completions("main.proto", offBS)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range itemsBS {
			if strings.HasPrefix(it.Label, "[.") || strings.Contains(it.Label, "nested_box_tag") {
				t.Fatalf("bracket prefix %q leaked invalid or shadowed candidate %+v", brackPrefix, it)
			}
		}
	}

	// 6. Cross-kind imported collision (`enum holder_opt` in `a.proto` + `extend MessageOptions { int32 holder_opt }` in `b.proto`)
	// rejects shadowed `(acme.v1.holder_opt)` at `option (acme.v1.` while keeping non-colliding `(acme.v1.clean_opt)`.
	wsCrossExt, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/a.proto": []byte("edition = \"2024\";\npackage acme.v1;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport enum holder_opt { HZ = 0; }\n"),
			"acme/b.proto": []byte("edition = \"2024\";\npackage acme.v1;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions {\n  int32 holder_opt = 50001;\n  int32 clean_opt = 50002;\n}\n"),
			"acme/u.proto": []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/a.proto\";\nimport \"acme/b.proto\";\nexport message Svc {\n  option (acme.v1.\n}\n"),
		}),
		Files:                  []string{"acme/a.proto", "acme/b.proto", "acme/u.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	crossOff := strings.Index("edition = \"2024\";\npackage acme.app;\nimport \"acme/a.proto\";\nimport \"acme/b.proto\";\nexport message Svc {\n  option (acme.v1.\n}\n", "(acme.v1.") + len("(acme.v1.")
	crossItems, err := wsCrossExt.Snapshot().Completions("acme/u.proto", crossOff)
	if err != nil {
		t.Fatal(err)
	}
	crossLabels := collectLabels(crossItems)
	if slices.Contains(crossLabels, "(acme.v1.holder_opt)") || slices.Contains(crossLabels, "(.acme.v1.holder_opt)") {
		t.Fatalf("Completions(cross-kind imported holder_opt) leaked shadowed holder_opt: %v", crossLabels)
	}
	if !slices.Contains(crossLabels, "(acme.v1.clean_opt)") {
		t.Fatalf("Completions(cross-kind imported clean_opt) = %v, want (acme.v1.clean_opt)", crossLabels)
	}

	// 7. First-matching-scope `qualDot` filtering and outward qualification across `package acme.other`,
	// `package acme.acme` nested `Outer`, and `package app.v1` nested `Outer.Mid` shadowing `Outer`.
	assertCompletionsAndCompile(
		"cross_pkg_acme_other_paren_acme_dot_a_does_not_leak_acme_acme_beta_opt",
		map[string][]byte{
			"alpha.proto": []byte(`edition = "2024";
package acme.alpha;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  int32 alpha_opt = 50011;
}
`),
			"beta.proto": []byte(`edition = "2024";
package acme.acme;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  int32 beta_opt = 50012;
}
`),
			"gamma.proto": []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  int32 acme_beta_opt = 50015;
}
`),
			"main.proto": []byte(`edition = "2024";
package acme.other;
import "alpha.proto";
import "beta.proto";
import "gamma.proto";
export message Use {
  option (acme.a
}
`),
		},
		[]string{"alpha.proto", "beta.proto", "gamma.proto", "main.proto"},
		"main.proto",
		"(acme.a",
		" = 7;",
		[]string{"(.acme.alpha.alpha_opt)", "(.acme.acme_beta_opt)"},
		[]string{"(acme.alpha.alpha_opt)", "(acme.acme_beta_opt)", "(beta_opt)", "(acme.beta_opt)", "(acme.acme.beta_opt)", "(.acme.acme.beta_opt)"},
	)

	assertCompletionsAndCompile(
		"repeated_pkg_nested_Outer_paren_acme_dot_acme_dot_O_qualifies_to_rooted",
		map[string][]byte{
			"main.proto": []byte(`edition = "2024";
package acme.acme;
import "google/protobuf/descriptor.proto";
export message Outer {
  extend google.protobuf.MessageOptions {
    int32 nested_opt = 50013;
  }
  export message Inner {
    option (acme.acme.O
  }
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"(acme.acme.O",
		" = 7;",
		[]string{"(.acme.acme.Outer.nested_opt)"},
		[]string{"(acme.acme.Outer.nested_opt)", "(acme.Outer.nested_opt)", "(Outer.nested_opt)", "(nested_opt)"},
	)

	assertCompletionsAndCompile(
		"nested_Mid_shadowing_Outer_paren_Outer_dot_M_qualifies_outward_to_package",
		map[string][]byte{
			"main.proto": []byte(`edition = "2024";
package app.v1;
import "google/protobuf/descriptor.proto";
export message Outer {
  export message Mid {
    export message Outer {}
    extend google.protobuf.MessageOptions {
      int32 mid_opt = 50014;
    }
    export message Inner {
      option (Outer.M
    }
  }
}
`),
		},
		[]string{"main.proto"},
		"main.proto",
		"(Outer.M",
		" = 7;",
		[]string{"(app.v1.Outer.Mid.mid_opt)"},
		[]string{"(Outer.Mid.mid_opt)", "(v1.Outer.Mid.mid_opt)", "(Mid.mid_opt)", "(mid_opt)"},
	)

	// Unimported option in `package foo.bar` must not be suggested when `main.proto` in `package foo`
	// declares colliding `export message bar {}`.
	collideOptMain := "edition = \"2024\";\npackage foo;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message bar {}\nexport message Use {\n  option (colliding_\n}\n"
	wsCollideOpt, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep/opt.proto": []byte("edition = \"2024\";\npackage foo.bar;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions {\n  int32 colliding_opt = 50099;\n}\n"),
			"main.proto":    []byte(collideOptMain),
		}),
		Files:                  []string{"dep/opt.proto", "main.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	collideOptItems, err := wsCollideOpt.Snapshot().Completions("main.proto", strings.Index(collideOptMain, "(colliding_")+len("(colliding_"))
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range collideOptItems {
		if strings.Contains(it.Label, "colliding_opt") {
			t.Fatalf("unimported colliding-package option leaked: %+v", it)
		}
	}
}

func TestOptionAndAnyPayloadCollisionAndNonAggregateSelfNameResolution(t *testing.T) {
	t.Parallel()

	collectLabels := func(items []CompletionItem) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Label)
		}
		return out
	}

	compileSet := func(files map[string][]byte, entries ...string) *descriptor.Set {
		t.Helper()
		res, err := compile.Compile(entries, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
		})
		if err != nil {
			t.Fatalf("compileSet(%v): %v", entries, err)
		}
		return res.Set()
	}

	type sourceTier int
	const (
		tierFiles sourceTier = iota
		tierReadOnly
		tierDescriptors
	)
	tierLabel := func(tr sourceTier) string {
		switch tr {
		case tierFiles:
			return "files"
		case tierReadOnly:
			return "readonly"
		case tierDescriptors:
			return "descriptors"
		default:
			return "unknown"
		}
	}

	// 1. Symmetric package-vs-enclosing-message collision for custom option extensions:
	// main.proto declares `package foo.bar` while unimported dep/msg.proto declares `package foo`
	// with nested `colliding_opt` inside `export message bar`.
	depMsgOptProto := []byte(`edition = "2024";
package foo;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
export message bar {
  extend google.protobuf.MessageOptions {
    int32 colliding_opt = 50099;
  }
}
`)
	depMsgOptSet := compileSet(map[string][]byte{"dep/msg.proto": depMsgOptProto}, "dep/msg.proto")

	buildSymOptWS := func(tr sourceTier, mainSrc string) (*Workspace, map[string][]byte, *descriptor.Set) {
		t.Helper()
		resFiles := map[string][]byte{"main.proto": []byte(mainSrc)}
		opts := Options{
			Files:                  []string{"main.proto"},
			IncludeStandardImports: true,
		}
		var descSet *descriptor.Set
		switch tr {
		case tierFiles:
			resFiles["dep/msg.proto"] = depMsgOptProto
			opts.Files = []string{"dep/msg.proto", "main.proto"}
		case tierReadOnly:
			resFiles["dep/msg.proto"] = depMsgOptProto
			opts.ReadOnlyFiles = []string{"dep/msg.proto"}
		case tierDescriptors:
			descSet = depMsgOptSet
			opts.Descriptors = descSet
		}
		opts.Resolver = source.MustNewMap(resFiles)
		ws, err := New(opts)
		if err != nil {
			t.Fatalf("%s: New: %v", tierLabel(tr), err)
		}
		return ws, resFiles, descSet
	}

	for _, tr := range []sourceTier{tierFiles, tierReadOnly, tierDescriptors} {
		for _, optProbe := range []string{"(colliding_", "(bar.colliding_", "(foo.bar.colliding_", "(.foo.bar.colliding_"} {
			mainCollide := "edition = \"2024\";\npackage foo.bar;\nexport message Use {\n  option " + optProbe + "\n}\n"
			ws, _, _ := buildSymOptWS(tr, mainCollide)
			items, err := ws.Snapshot().Completions("main.proto", strings.Index(mainCollide, optProbe)+len(optProbe))
			if err != nil {
				t.Fatalf("%s %s: Completions: %v", tierLabel(tr), optProbe, err)
			}
			for _, it := range items {
				if strings.Contains(it.Label, "colliding_opt") {
					t.Fatalf("%s %s leaked colliding nested extension: %+v", tierLabel(tr), optProbe, it)
				}
			}
		}

		for _, optRef := range []string{"(colliding_opt)", "(bar.colliding_opt)", "(foo.bar.colliding_opt)", "(.foo.bar.colliding_opt)"} {
			mainSug := "edition = \"2024\";\npackage foo.bar;\nexport message Use {\n  option " + optRef + " = 1;\n}\n"
			ws, _, _ := buildSymOptWS(tr, mainSug)
			imps, err := ws.Snapshot().SuggestedImports("main.proto", strings.Index(mainSug, "colliding_opt")+2)
			if err != nil {
				t.Fatalf("%s SuggestedImports(%s): %v", tierLabel(tr), optRef, err)
			}
			if len(imps) != 0 {
				t.Fatalf("%s SuggestedImports(%s) = %v, want empty", tierLabel(tr), optRef, imps)
			}
		}

		// Paired positive control: `package foo.baz` shares subpackage `foo` without colliding with `foo.bar`.
		mainOK := "edition = \"2024\";\npackage foo.baz;\nexport message Use {\n  option (colliding_\n}\n"
		wsOK, resFiles, descSet := buildSymOptWS(tr, mainOK)
		snapOK := wsOK.Snapshot()
		itemsOK, err := snapOK.Completions("main.proto", strings.Index(mainOK, "(colliding_")+len("(colliding_"))
		if err != nil {
			t.Fatalf("%s positive Completions: %v", tierLabel(tr), err)
		}
		var chosen *CompletionItem
		for i := range itemsOK {
			if itemsOK[i].Label == "(foo.bar.colliding_opt)" {
				chosen = &itemsOK[i]
				break
			}
		}
		if chosen == nil || chosen.ImportPath != "dep/msg.proto" {
			t.Fatalf("%s positive control missing (foo.bar.colliding_opt) from dep/msg.proto: %v", tierLabel(tr), collectLabels(itemsOK))
		}
		impEdit, already, okImp, pErr := snapOK.PlanImportEdit("main.proto", chosen.ImportPath)
		if pErr != nil || !okImp || already {
			t.Fatalf("%s PlanImportEdit: (%+v, %v, %v, %v)", tierLabel(tr), impEdit, already, okImp, pErr)
		}
		spliced, aErr := ApplyEdits([]byte(mainOK), []TextEdit{
			{Span: chosen.ReplaceSpan, NewText: chosen.InsertText + " = 7;"},
			impEdit,
		})
		if aErr != nil {
			t.Fatalf("%s ApplyEdits: %v", tierLabel(tr), aErr)
		}
		compileFiles := make(map[string][]byte, len(resFiles))
		for k, v := range resFiles {
			compileFiles[k] = v
		}
		compileFiles["main.proto"] = spliced
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            descSet,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s positive option splice failed Compile: %v\n%s", tierLabel(tr), cErr, string(spliced))
		}

		mainSugOK := "edition = \"2024\";\npackage foo.baz;\nexport message Use {\n  option (foo.bar.colliding_opt) = 7;\n}\n"
		wsSugOK, _, _ := buildSymOptWS(tr, mainSugOK)
		sugOK, err := wsSugOK.Snapshot().SuggestedImports("main.proto", strings.Index(mainSugOK, "colliding_opt")+2)
		if err != nil {
			t.Fatalf("%s positive SuggestedImports: %v", tierLabel(tr), err)
		}
		if !slices.Equal(sugOK, []string{"dep/msg.proto"}) {
			t.Fatalf("%s positive SuggestedImports = %v, want [dep/msg.proto]", tierLabel(tr), sugOK)
		}
	}

	// 2. Non-aggregate extension `acme` targeting `MessageOptions` inside `package acme`:
	// Because `SymbolExtension` is non-aggregate (`ScopeSymbolValue`), dotted `(acme.acme)` skips
	// `acme.acme` at scope `acme` and resolves cleanly at root without requiring a leading dot.
	depSelfExtProto := []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  int32 acme = 50001;
}
`)
	depSelfExtSet := compileSet(map[string][]byte{"dep/ext.proto": depSelfExtProto}, "dep/ext.proto")

	for _, tr := range []sourceTier{tierFiles, tierReadOnly, tierDescriptors} {
		buildExtWS := func(mainSrc string) (*Workspace, map[string][]byte, *descriptor.Set) {
			t.Helper()
			resFiles := map[string][]byte{"main.proto": []byte(mainSrc)}
			opts := Options{
				Files:                  []string{"main.proto"},
				IncludeStandardImports: true,
			}
			var descSet *descriptor.Set
			switch tr {
			case tierFiles:
				resFiles["dep/ext.proto"] = depSelfExtProto
				opts.Files = []string{"dep/ext.proto", "main.proto"}
			case tierReadOnly:
				resFiles["dep/ext.proto"] = depSelfExtProto
				opts.ReadOnlyFiles = []string{"dep/ext.proto"}
			case tierDescriptors:
				descSet = depSelfExtSet
				opts.Descriptors = descSet
			}
			opts.Resolver = source.MustNewMap(resFiles)
			ws, wErr := New(opts)
			if wErr != nil {
				t.Fatalf("%s: New: %v", tierLabel(tr), wErr)
			}
			return ws, resFiles, descSet
		}

		for _, tc := range []struct {
			probe string
			want  string
		}{
			{"(acme.a", "(acme.acme)"},
			{"(ac", "(acme)"},
		} {
			mainExt := "edition = \"2024\";\npackage acme;\nexport message Use {\n  option " + tc.probe + "\n}\n"
			wsExt, resFiles, descSet := buildExtWS(mainExt)
			snapExt := wsExt.Snapshot()
			itemsExt, cErr := snapExt.Completions("main.proto", strings.Index(mainExt, tc.probe)+len(tc.probe))
			if cErr != nil {
				t.Fatalf("%s %s: Completions: %v", tierLabel(tr), tc.probe, cErr)
			}
			var chosen *CompletionItem
			for i := range itemsExt {
				if itemsExt[i].Label == tc.want {
					chosen = &itemsExt[i]
					break
				}
			}
			if chosen == nil || chosen.ImportPath != "dep/ext.proto" {
				t.Fatalf("%s %s: got %v, want %s from dep/ext.proto", tierLabel(tr), tc.probe, collectLabels(itemsExt), tc.want)
			}
			impEdit, already, okImp, pErr := snapExt.PlanImportEdit("main.proto", chosen.ImportPath)
			if pErr != nil || !okImp || already {
				t.Fatalf("%s %s PlanImportEdit: (%+v, %v, %v, %v)", tierLabel(tr), tc.probe, impEdit, already, okImp, pErr)
			}
			spliced, aErr := ApplyEdits([]byte(mainExt), []TextEdit{
				{Span: chosen.ReplaceSpan, NewText: chosen.InsertText + " = 9;"},
				impEdit,
			})
			if aErr != nil {
				t.Fatalf("%s %s ApplyEdits: %v", tierLabel(tr), tc.probe, aErr)
			}
			compileFiles := make(map[string][]byte, len(resFiles))
			for k, v := range resFiles {
				compileFiles[k] = v
			}
			compileFiles["main.proto"] = spliced
			if _, compErr := compile.Compile([]string{"main.proto"}, compile.Options{
				Resolver:               source.MustNewMap(compileFiles),
				Descriptors:            descSet,
				IncludeStandardImports: true,
			}); compErr != nil {
				t.Fatalf("%s %s spliced Compile failed: %v\n%s", tierLabel(tr), tc.probe, compErr, string(spliced))
			}
		}

		for _, validOpt := range []string{"(acme.acme)", "(acme)"} {
			mainSug := "edition = \"2024\";\npackage acme;\nexport message Use {\n  option " + validOpt + " = 9;\n}\n"
			wsSug, _, _ := buildExtWS(mainSug)
			imps, sErr := wsSug.Snapshot().SuggestedImports("main.proto", strings.Index(mainSug, validOpt)+2)
			if sErr != nil {
				t.Fatalf("%s SuggestedImports(%s): %v", tierLabel(tr), validOpt, sErr)
			}
			if !slices.Equal(imps, []string{"dep/ext.proto"}) {
				t.Fatalf("%s SuggestedImports(%s) = %v, want [dep/ext.proto]", tierLabel(tr), validOpt, imps)
			}
		}
	}

	// 3. `completeAnyTypeURLKeys` gates unimported `[type.googleapis.com/...]` payloads against
	// both package-vs-message ancestor collisions and direct symbol collisions (`foo.Dup`),
	// while keeping non-colliding unimported and already-imported payloads across all tiers
	// (including CST-only declarations).
	anyOptProto := []byte(`edition = "2024";
package acme.anyopt;
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  google.protobuf.Any payload = 50077;
}
`)
	depSubPayload := []byte("edition = \"2024\";\npackage foo.bar;\nexport message CollidingPayload {\n  int32 x = 1;\n}\n")
	depDupPayload := []byte("edition = \"2024\";\npackage foo;\nexport message Dup {\n  int32 x = 1;\n}\n")
	depValidPayload := []byte("edition = \"2024\";\npackage foo;\nexport message ValidPayload {\n  int32 x = 1;\n}\n")
	depMsgSymmetricPayload := []byte("edition = \"2024\";\npackage foo;\noption features.enforce_naming_style = STYLE_LEGACY;\nexport message bar {\n  export message CollidingPayload {\n    int32 x = 1;\n  }\n}\n")
	depOtherPkgValidPayload := []byte("edition = \"2024\";\npackage foo.other;\nexport message ValidOtherPkgPayload {\n  int32 x = 1;\n}\n")
	depSamePkgValidPayload := []byte("edition = \"2024\";\npackage foo.bar;\nexport message ValidSamePkgPayload {\n  int32 x = 1;\n}\n")

	// Broken CST-only files (referencing missing field type `MissingType` so lowering omits the descriptor
	// or incomplete sibling, forcing `addCSTAnyDecls` path when paired with unlowered CST message).
	depSubCSTPayload := []byte("edition = \"2024\";\npackage foo.bar;\nimport \"nonexistent_dep.proto\";\nexport message CollidingCSTPayload {\n  MissingType bad = 1;\n}\n")
	depDupCSTPayload := []byte("edition = \"2024\";\npackage foo;\nimport \"nonexistent_dep.proto\";\nexport message Dup {\n  MissingType bad = 1;\n}\n")
	depSymCSTPayload := []byte("edition = \"2024\";\npackage foo;\noption features.enforce_naming_style = STYLE_LEGACY;\nimport \"nonexistent_dep.proto\";\nexport message bar {\n  export message CollidingCSTPayload {\n    MissingType bad = 1;\n  }\n}\n")
	depValidCSTPayload := []byte("edition = \"2024\";\npackage foo;\nimport \"nonexistent_dep.proto\";\nexport message ValidCSTPayload {\n  MissingType bad = 1;\n}\n")

	anyDescSetA := compileSet(map[string][]byte{
		"dep/sub.proto":   depSubPayload,
		"dep/dup.proto":   depDupPayload,
		"dep/valid.proto": depValidPayload,
	}, "dep/sub.proto", "dep/dup.proto", "dep/valid.proto")

	for _, tr := range []sourceTier{tierFiles, tierReadOnly, tierDescriptors} {
		mainAnyA := `edition = "2024";
package foo;
option features.enforce_naming_style = STYLE_LEGACY;
import "anyopt.proto";
export message bar {
  int32 local_x = 1;
}
export enum Dup {
  DUP_ZERO = 0;
}
export message Use {
  option (acme.anyopt.payload) = { [type.googleapis.com/foo.
}
`
		resFiles := map[string][]byte{
			"anyopt.proto": []byte(anyOptProto),
			"main.proto":   []byte(mainAnyA),
		}
		opts := Options{
			Files:                  []string{"anyopt.proto", "main.proto"},
			IncludeStandardImports: true,
		}
		var descSet *descriptor.Set
		switch tr {
		case tierFiles:
			resFiles["dep/sub.proto"] = depSubPayload
			resFiles["dep/dup.proto"] = depDupPayload
			resFiles["dep/valid.proto"] = depValidPayload
			resFiles["dep/sub_cst.proto"] = depSubCSTPayload
			resFiles["dep/dup_cst.proto"] = depDupCSTPayload
			resFiles["dep/valid_cst.proto"] = depValidCSTPayload
			opts.Files = []string{
				"anyopt.proto", "dep/sub.proto", "dep/dup.proto", "dep/valid.proto",
				"dep/sub_cst.proto", "dep/dup_cst.proto", "dep/valid_cst.proto", "main.proto",
			}
		case tierReadOnly:
			resFiles["dep/sub.proto"] = depSubPayload
			resFiles["dep/dup.proto"] = depDupPayload
			resFiles["dep/valid.proto"] = depValidPayload
			resFiles["dep/sub_cst.proto"] = depSubCSTPayload
			resFiles["dep/dup_cst.proto"] = depDupCSTPayload
			resFiles["dep/valid_cst.proto"] = depValidCSTPayload
			opts.ReadOnlyFiles = []string{
				"dep/sub.proto", "dep/dup.proto", "dep/valid.proto",
				"dep/sub_cst.proto", "dep/dup_cst.proto", "dep/valid_cst.proto",
			}
		case tierDescriptors:
			descSet = anyDescSetA
			opts.Descriptors = descSet
		}
		opts.Resolver = source.MustNewMap(resFiles)
		ws, err := New(opts)
		if err != nil {
			t.Fatalf("%s Any case A New: %v", tierLabel(tr), err)
		}
		snap := ws.Snapshot()
		off := strings.Index(mainAnyA, "[type.googleapis.com/foo.") + len("[type.googleapis.com/foo.")
		items, err := snap.Completions("main.proto", off)
		if err != nil {
			t.Fatalf("%s Any case A Completions: %v", tierLabel(tr), err)
		}
		labels := collectLabels(items)
		for _, forbidden := range []string{
			"[type.googleapis.com/foo.bar.CollidingPayload]",
			"[type.googleapis.com/foo.bar.CollidingCSTPayload]",
			"[type.googleapis.com/foo.Dup]",
		} {
			if slices.Contains(labels, forbidden) {
				t.Fatalf("%s Any case A leaked colliding payload %q in %v", tierLabel(tr), forbidden, labels)
			}
		}
		if !slices.Contains(labels, "[type.googleapis.com/foo.bar]") {
			t.Fatalf("%s Any case A missing same-file [type.googleapis.com/foo.bar] in %v", tierLabel(tr), labels)
		}
		if tr != tierDescriptors && !slices.Contains(labels, "[type.googleapis.com/foo.ValidCSTPayload]") {
			t.Fatalf("%s Any case A missing non-colliding CST [type.googleapis.com/foo.ValidCSTPayload] in %v", tierLabel(tr), labels)
		}
		var validItem *CompletionItem
		for i := range items {
			if items[i].Label == "[type.googleapis.com/foo.ValidPayload]" {
				validItem = &items[i]
				break
			}
		}
		if validItem == nil || validItem.ImportPath != "dep/valid.proto" {
			t.Fatalf("%s Any case A missing [type.googleapis.com/foo.ValidPayload] from dep/valid.proto: %v", tierLabel(tr), labels)
		}
		impEdit, already, okImp, pErr := snap.PlanImportEdit("main.proto", validItem.ImportPath)
		if pErr != nil || !okImp || already {
			t.Fatalf("%s Any case A PlanImportEdit: (%+v, %v, %v, %v)", tierLabel(tr), impEdit, already, okImp, pErr)
		}
		spliced, aErr := ApplyEdits([]byte(mainAnyA), []TextEdit{
			{Span: validItem.ReplaceSpan, NewText: validItem.InsertText + "{ x: 1 } };"},
			impEdit,
		})
		if aErr != nil {
			t.Fatalf("%s Any case A ApplyEdits: %v", tierLabel(tr), aErr)
		}
		compileFiles := map[string][]byte{
			"anyopt.proto": anyOptProto,
			"main.proto":   spliced,
		}
		if tr != tierDescriptors {
			compileFiles["dep/valid.proto"] = depValidPayload
		}
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            descSet,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s Any case A spliced Compile failed: %v\n%s", tierLabel(tr), cErr, string(spliced))
		}
	}

	// Symmetric Any case B: `main.proto` in `package foo.bar` must reject unimported
	// `[type.googleapis.com/foo.bar.CollidingPayload]` from `dep/msg.proto` (`package foo`, `message bar`),
	// while keeping `[type.googleapis.com/foo.other.ValidOtherPkgPayload]` (and `[type.googleapis.com/foo.bar.ValidSamePkgPayload]`).
	anyDescSetB := compileSet(map[string][]byte{
		"dep/msg.proto":      depMsgSymmetricPayload,
		"dep/otherpkg.proto": depOtherPkgValidPayload,
	}, "dep/msg.proto", "dep/otherpkg.proto")

	for _, tr := range []sourceTier{tierFiles, tierReadOnly, tierDescriptors} {
		mainAnyB := `edition = "2024";
package foo.bar;
import "anyopt.proto";
export message Use {
  option (acme.anyopt.payload) = { [type.googleapis.com/foo.
}
`
		resFiles := map[string][]byte{
			"anyopt.proto": []byte(anyOptProto),
			"main.proto":   []byte(mainAnyB),
		}
		opts := Options{
			Files:                  []string{"anyopt.proto", "main.proto"},
			IncludeStandardImports: true,
		}
		var descSet *descriptor.Set
		switch tr {
		case tierFiles:
			resFiles["dep/msg.proto"] = depMsgSymmetricPayload
			resFiles["dep/msg_cst.proto"] = depSymCSTPayload
			resFiles["dep/otherpkg.proto"] = depOtherPkgValidPayload
			resFiles["dep/samepkg.proto"] = depSamePkgValidPayload
			opts.Files = []string{"anyopt.proto", "dep/msg.proto", "dep/msg_cst.proto", "dep/otherpkg.proto", "dep/samepkg.proto", "main.proto"}
		case tierReadOnly:
			resFiles["dep/msg.proto"] = depMsgSymmetricPayload
			resFiles["dep/msg_cst.proto"] = depSymCSTPayload
			resFiles["dep/otherpkg.proto"] = depOtherPkgValidPayload
			resFiles["dep/samepkg.proto"] = depSamePkgValidPayload
			opts.ReadOnlyFiles = []string{"dep/msg.proto", "dep/msg_cst.proto", "dep/otherpkg.proto", "dep/samepkg.proto"}
		case tierDescriptors:
			descSet = anyDescSetB
			opts.Descriptors = descSet
		}
		opts.Resolver = source.MustNewMap(resFiles)
		ws, err := New(opts)
		if err != nil {
			t.Fatalf("%s Any case B New: %v", tierLabel(tr), err)
		}
		snap := ws.Snapshot()
		off := strings.Index(mainAnyB, "[type.googleapis.com/foo.") + len("[type.googleapis.com/foo.")
		items, err := snap.Completions("main.proto", off)
		if err != nil {
			t.Fatalf("%s Any case B Completions: %v", tierLabel(tr), err)
		}
		labels := collectLabels(items)
		for _, forbidden := range []string{
			"[type.googleapis.com/foo.bar.CollidingPayload]",
			"[type.googleapis.com/foo.bar.CollidingCSTPayload]",
		} {
			if slices.Contains(labels, forbidden) {
				t.Fatalf("%s Any case B leaked symmetric colliding payload %q in %v", tierLabel(tr), forbidden, labels)
			}
		}
		if tr != tierDescriptors && !slices.Contains(labels, "[type.googleapis.com/foo.bar.ValidSamePkgPayload]") {
			t.Fatalf("%s Any case B missing [type.googleapis.com/foo.bar.ValidSamePkgPayload]: %v", tierLabel(tr), labels)
		}
		var validOtherPkg *CompletionItem
		for i := range items {
			if items[i].Label == "[type.googleapis.com/foo.other.ValidOtherPkgPayload]" {
				validOtherPkg = &items[i]
				break
			}
		}
		if validOtherPkg == nil || validOtherPkg.ImportPath != "dep/otherpkg.proto" {
			t.Fatalf("%s Any case B missing [type.googleapis.com/foo.other.ValidOtherPkgPayload]: %v", tierLabel(tr), labels)
		}
		impEdit, already, okImp, pErr := snap.PlanImportEdit("main.proto", validOtherPkg.ImportPath)
		if pErr != nil || !okImp || already {
			t.Fatalf("%s Any case B PlanImportEdit: (%+v, %v, %v, %v)", tierLabel(tr), impEdit, already, okImp, pErr)
		}
		spliced, aErr := ApplyEdits([]byte(mainAnyB), []TextEdit{
			{Span: validOtherPkg.ReplaceSpan, NewText: validOtherPkg.InsertText + "{ x: 1 } };"},
			impEdit,
		})
		if aErr != nil {
			t.Fatalf("%s Any case B ApplyEdits: %v", tierLabel(tr), aErr)
		}
		compileFiles := map[string][]byte{
			"anyopt.proto": anyOptProto,
			"main.proto":   spliced,
		}
		if tr != tierDescriptors {
			compileFiles["dep/otherpkg.proto"] = depOtherPkgValidPayload
		}
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            descSet,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s Any case B spliced Compile failed: %v\n%s", tierLabel(tr), cErr, string(spliced))
		}
	}
}

func TestMessageSetImportOptionShadowingAndDuplicateSymbolGating(t *testing.T) {
	t.Parallel()

	collectLabels := func(items []CompletionItem) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Label)
		}
		return out
	}
	compileSet := func(files map[string][]byte, entries ...string) *descriptor.Set {
		t.Helper()
		res, err := compile.Compile(entries, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
		})
		if err != nil {
			t.Fatalf("compileSet(%v): %v", entries, err)
		}
		return res.Set()
	}

	// 1. MessageSet `[WireItem]` under `import option`:
	// (a) Direct collision: `opt_collide.proto` in `optDeps` defines `outer.WireItem` option extension,
	// colliding with unimported `outer.WireItem` MessageSet message across Files, ReadOnlyFiles, and Descriptors.
	wireBaseProto := []byte(`edition = "2024";
package outer.inner;
import "google/protobuf/descriptor.proto";
export message WireSet {
  option message_set_wire_format = true;
  extensions 4 to max;
}
extend google.protobuf.MessageOptions {
  WireSet mset_opt = 50001;
}
`)
	optCollideProto := []byte(`edition = "2024";
package outer;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  int32 WireItem = 50002;
}
`)
	unimpMsetProto := []byte(`edition = "2024";
package outer;
import "wire_base.proto";
export message WireItem {
  string payload_f = 1;
  extend outer.inner.WireSet {
    WireItem ext = 100;
  }
}
export message CleanWireItem {
  string clean_f = 1;
  extend outer.inner.WireSet {
    CleanWireItem ext = 101;
  }
}
`)
	msetDescSet := compileSet(map[string][]byte{
		"wire_base.proto":  wireBaseProto,
		"unimp_mset.proto": unimpMsetProto,
	}, "unimp_mset.proto")

	type msetTier int
	const (
		msetFiles msetTier = iota
		msetReadOnly
		msetDescriptors
	)
	msetTierName := func(tr msetTier) string {
		switch tr {
		case msetFiles:
			return "files"
		case msetReadOnly:
			return "readonly"
		case msetDescriptors:
			return "descriptors"
		default:
			return "unknown"
		}
	}

	buildDirectCollideWS := func(tr msetTier, mainSrc string) (*Workspace, map[string][]byte, *descriptor.Set) {
		t.Helper()
		resFiles := map[string][]byte{
			"wire_base.proto":   wireBaseProto,
			"opt_collide.proto": optCollideProto,
			"main.proto":        []byte(mainSrc),
		}
		opts := Options{
			Files:                  []string{"wire_base.proto", "opt_collide.proto", "main.proto"},
			IncludeStandardImports: true,
		}
		var descSet *descriptor.Set
		switch tr {
		case msetFiles:
			resFiles["unimp_mset.proto"] = unimpMsetProto
			opts.Files = []string{"wire_base.proto", "opt_collide.proto", "unimp_mset.proto", "main.proto"}
		case msetReadOnly:
			resFiles["unimp_mset.proto"] = unimpMsetProto
			opts.ReadOnlyFiles = []string{"unimp_mset.proto"}
		case msetDescriptors:
			descSet = msetDescSet
			opts.Descriptors = descSet
		}
		opts.Resolver = source.MustNewMap(resFiles)
		ws, err := New(opts)
		if err != nil {
			t.Fatalf("%s: New: %v", msetTierName(tr), err)
		}
		return ws, resFiles, descSet
	}

	for _, tr := range []msetTier{msetFiles, msetReadOnly, msetDescriptors} {
		for _, bracketKey := range []string{"[WireItem]", "[outer.WireItem]", "[.outer.WireItem]"} {
			mainCollide := "edition = \"2024\";\npackage app;\nimport \"wire_base.proto\";\nimport option \"opt_collide.proto\";\nexport message Use {\n  option (outer.inner.mset_opt) = { " + bracketKey + ": {} };\n}\n"
			ws, _, _ := buildDirectCollideWS(tr, mainCollide)
			imps, err := ws.Snapshot().SuggestedImports("main.proto", strings.Index(mainCollide, "WireItem")+2)
			if err != nil {
				t.Fatalf("%s SuggestedImports(%s): %v", msetTierName(tr), bracketKey, err)
			}
			if len(imps) != 0 {
				t.Fatalf("%s SuggestedImports(%s) = %v, want empty", msetTierName(tr), bracketKey, imps)
			}
		}

		// Positive control: `CleanWireItem` does not collide with `outer.WireItem` in `optDeps`.
		mainClean := "edition = \"2024\";\npackage app;\nimport \"wire_base.proto\";\nimport option \"opt_collide.proto\";\nexport message Use {\n  option (outer.inner.mset_opt) = { [CleanWireItem]: { clean_f: \"ok\" } };\n}\n"
		wsClean, resFiles, descSet := buildDirectCollideWS(tr, mainClean)
		snapClean := wsClean.Snapshot()
		impsClean, err := snapClean.SuggestedImports("main.proto", strings.Index(mainClean, "CleanWireItem")+2)
		if err != nil {
			t.Fatalf("%s SuggestedImports(CleanWireItem): %v", msetTierName(tr), err)
		}
		if !slices.Equal(impsClean, []string{"unimp_mset.proto"}) {
			t.Fatalf("%s SuggestedImports(CleanWireItem) = %v, want [unimp_mset.proto]", msetTierName(tr), impsClean)
		}
		// Negative control: importing `unimp_mset.proto` fails compilation due to `outer.WireItem` collision!
		// (Wait: `unimp_mset.proto` also declares `outer.WireItem`, so verify with a dedicated non-colliding MessageSet file too.)
		cleanOnlyProto := []byte("edition = \"2024\";\npackage outer;\nimport \"wire_base.proto\";\nexport message OnlyCleanItem {\n  string clean_f = 1;\n  extend outer.inner.WireSet {\n    OnlyCleanItem ext = 102;\n  }\n}\n")
		compileFiles := make(map[string][]byte, len(resFiles)+1)
		for k, v := range resFiles {
			compileFiles[k] = v
		}
		compileFiles["clean_only.proto"] = cleanOnlyProto
		compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage app;\nimport \"wire_base.proto\";\nimport \"clean_only.proto\";\nimport option \"opt_collide.proto\";\nexport message Use {\n  option (outer.inner.mset_opt) = { [OnlyCleanItem]: { clean_f: \"ok\" } };\n}\n")
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            descSet,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s clean MessageSet control failed Compile: %v", msetTierName(tr), cErr)
		}
		// And prove importing `unimp_mset.proto` next to `import option "opt_collide.proto"` fails Compile!
		compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage app;\nimport \"wire_base.proto\";\nimport \"unimp_mset.proto\";\nimport option \"opt_collide.proto\";\nexport message Use {\n  option (outer.inner.mset_opt) = { [outer.WireItem]: {} };\n}\n")
		_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            descSet,
			IncludeStandardImports: true,
		})
		requireWorkspaceCompileErrorDiag(t, msetTierName(tr)+" outer.WireItem optDeps collision", cErr, compile.CodeSymbolDuplicate)
	}

	// (b) Inner-scope shadowing: `outer.inner.WireItem` option extension in `optDeps` shadows
	// `outer.WireItem` MessageSet message on `outer.inner.WireSet` for `[WireItem]` (both unimported
	// SuggestedImports and resolveAggregateFieldTarget subfield completions inside `[WireItem]: { <cursor> }`),
	// while qualified `[outer.WireItem]` resolves cleanly.
	optInnerShadowProto := []byte(`edition = "2024";
package outer.inner;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  int32 WireItem = 50003;
}
`)
	for _, tr := range []msetTier{msetFiles, msetReadOnly, msetDescriptors} {
		buildShadowWS := func(mainSrc string) (*Workspace, map[string][]byte, *descriptor.Set) {
			t.Helper()
			resFiles := map[string][]byte{
				"wire_base.proto":        wireBaseProto,
				"opt_inner_shadow.proto": optInnerShadowProto,
				"main.proto":             []byte(mainSrc),
			}
			opts := Options{
				Files:                  []string{"wire_base.proto", "opt_inner_shadow.proto", "main.proto"},
				IncludeStandardImports: true,
			}
			var descSet *descriptor.Set
			switch tr {
			case msetFiles:
				resFiles["unimp_mset.proto"] = unimpMsetProto
				opts.Files = []string{"wire_base.proto", "opt_inner_shadow.proto", "unimp_mset.proto", "main.proto"}
			case msetReadOnly:
				resFiles["unimp_mset.proto"] = unimpMsetProto
				opts.ReadOnlyFiles = []string{"unimp_mset.proto"}
			case msetDescriptors:
				descSet = msetDescSet
				opts.Descriptors = descSet
			}
			opts.Resolver = source.MustNewMap(resFiles)
			ws, wErr := New(opts)
			if wErr != nil {
				t.Fatalf("%s shadow New: %v", msetTierName(tr), wErr)
			}
			return ws, resFiles, descSet
		}

		unimpShadowMain := `edition = "2024";
package app;
import "wire_base.proto";
import option "opt_inner_shadow.proto";
export message Use {
  option (outer.inner.mset_opt) = {
    [WireItem]: {  },
    [outer.WireItem]: {  }
  };
}
`
		wsUnimp, resFiles, descSet := buildShadowWS(unimpShadowMain)
		snapUnimp := wsUnimp.Snapshot()

		badImps, err := snapUnimp.SuggestedImports("main.proto", strings.Index(unimpShadowMain, "[WireItem]")+2)
		if err != nil {
			t.Fatal(err)
		}
		if len(badImps) != 0 {
			t.Fatalf("%s SuggestedImports(shadowed [WireItem]) = %v, want empty", msetTierName(tr), badImps)
		}

		okImps, err := snapUnimp.SuggestedImports("main.proto", strings.Index(unimpShadowMain, "[outer.WireItem]")+len("[outer.Wi"))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(okImps, []string{"unimp_mset.proto"}) {
			t.Fatalf("%s SuggestedImports([outer.WireItem]) = %v, want [unimp_mset.proto]", msetTierName(tr), okImps)
		}

		shadowSubItems, err := snapUnimp.Completions("main.proto", strings.Index(unimpShadowMain, "[WireItem]: { ")+len("[WireItem]: { "))
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(collectLabels(shadowSubItems), "payload_f") {
			t.Fatalf("%s Completions(shadowed [WireItem]: { <cursor> }) leaked payload_f: %v", msetTierName(tr), collectLabels(shadowSubItems))
		}

		qualSubItems, err := snapUnimp.Completions("main.proto", strings.Index(unimpShadowMain, "[outer.WireItem]: { ")+len("[outer.WireItem]: { "))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(collectLabels(qualSubItems), "payload_f") {
			t.Fatalf("%s Completions([outer.WireItem]: { <cursor> }) missing payload_f: %v", msetTierName(tr), collectLabels(qualSubItems))
		}

		// Also verify when `unimp_mset.proto` IS runtime-imported: `[WireItem]` remains shadowed by `optDeps`
		// (failing Compile and offering zero `payload_f`), while `[outer.WireItem]` compiles cleanly and offers `payload_f`.
		impShadowMain := `edition = "2024";
package app;
import "wire_base.proto";
import "unimp_mset.proto";
import option "opt_inner_shadow.proto";
export message Use {
  option (outer.inner.mset_opt) = {
    [WireItem]: {  },
    [outer.WireItem]: {  }
  };
}
`
		wsImp, _, _ := buildShadowWS(impShadowMain)
		snapImp := wsImp.Snapshot()
		impShadowItems, err := snapImp.Completions("main.proto", strings.Index(impShadowMain, "[WireItem]: { ")+len("[WireItem]: { "))
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(collectLabels(impShadowItems), "payload_f") {
			t.Fatalf("%s imported Completions(shadowed [WireItem]: { <cursor> }) leaked payload_f: %v", msetTierName(tr), collectLabels(impShadowItems))
		}
		impQualItems, err := snapImp.Completions("main.proto", strings.Index(impShadowMain, "[outer.WireItem]: { ")+len("[outer.WireItem]: { "))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(collectLabels(impQualItems), "payload_f") {
			t.Fatalf("%s imported Completions([outer.WireItem]: { <cursor> }) missing payload_f: %v", msetTierName(tr), collectLabels(impQualItems))
		}

		compileFiles := make(map[string][]byte, len(resFiles))
		for k, v := range resFiles {
			compileFiles[k] = v
		}
		compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage app;\nimport \"wire_base.proto\";\nimport \"unimp_mset.proto\";\nimport option \"opt_inner_shadow.proto\";\nexport message Use {\n  option (outer.inner.mset_opt) = { [WireItem]: { payload_f: \"x\" } };\n}\n")
		_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            descSet,
			IncludeStandardImports: true,
		})
		requireWorkspaceCompileErrorDiag(t, msetTierName(tr)+" shadowed [WireItem]", cErr, compile.CodeAggregateInvalid)
		compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage app;\nimport \"wire_base.proto\";\nimport \"unimp_mset.proto\";\nimport option \"opt_inner_shadow.proto\";\nexport message Use {\n  option (outer.inner.mset_opt) = { [outer.WireItem]: { payload_f: \"x\" } };\n}\n")
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            descSet,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s qualified [outer.WireItem] failed Compile: %v", msetTierName(tr), cErr)
		}
	}

	// (c) Three-scope MessageSet probe (`a.b` unimported extension + `a` option-imported shadowing extension
	// + root runtime-imported MessageSet message): `suggestImportsAtTokens` MessageSet `Resolve(..., true)`
	// must NOT treat `[WireItem]` as already resolved by root `rt_mset.proto` because `a.WireItem` in `optDeps`
	// shadows root `WireItem`, and must suggest `["unimp_inner.proto"]` at innermost scope `a.b`.
	wire3Proto := []byte(`edition = "2024";
package a.b;
import "google/protobuf/descriptor.proto";
export message WireSet {
  option message_set_wire_format = true;
  extensions 4 to max;
}
extend google.protobuf.MessageOptions {
  WireSet mset_opt = 50011;
}
`)
	rtRootMsetProto := []byte(`edition = "2024";
import "wire3.proto";
export message WireItem {
  extend a.b.WireSet {
    WireItem ext = 100;
  }
}
`)
	optMidProto := []byte(`edition = "2024";
package a;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  int32 WireItem = 50012;
}
`)
	unimpInnerExtProto := []byte(`edition = "2024";
package a.b;
option features.enforce_naming_style = STYLE_LEGACY;
import "wire3.proto";
export message InnerPayload {
  string s = 1;
}
extend WireSet {
  InnerPayload WireItem = 101;
}
`)
	main3Scope := `edition = "2024";
package app;
import "wire3.proto";
import "rt_mset.proto";
import option "opt_mid.proto";
export message Use {
  option (a.b.mset_opt) = { [WireItem]: {} };
}
`
	files3Scope := map[string][]byte{
		"wire3.proto":       wire3Proto,
		"rt_mset.proto":     rtRootMsetProto,
		"opt_mid.proto":     optMidProto,
		"unimp_inner.proto": unimpInnerExtProto,
		"main.proto":        []byte(main3Scope),
	}
	_, scope3Err := compile.Compile([]string{"main.proto"}, compile.Options{
		Resolver:               source.MustNewMap(files3Scope),
		IncludeStandardImports: true,
	})
	requireWorkspaceCompileErrorDiag(t, "3-scope main.proto without unimp_inner.proto", scope3Err, compile.CodeAggregateInvalid)
	ws3Scope, err := New(Options{
		Resolver:               source.MustNewMap(files3Scope),
		Files:                  []string{"wire3.proto", "rt_mset.proto", "opt_mid.proto", "unimp_inner.proto", "main.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap3Scope := ws3Scope.Snapshot()
	imps3Scope, err := snap3Scope.SuggestedImports("main.proto", strings.Index(main3Scope, "[WireItem]")+3)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(imps3Scope, []string{"unimp_inner.proto"}) {
		t.Fatalf("3-scope SuggestedImports([WireItem]) = %v, want [unimp_inner.proto]", imps3Scope)
	}
	impEdit3, already3, okImp3, err := snap3Scope.PlanImportEdit("main.proto", "unimp_inner.proto")
	if err != nil || !okImp3 || already3 {
		t.Fatalf("3-scope PlanImportEdit: (%+v, %v, %v, %v)", impEdit3, already3, okImp3, err)
	}
	spliced3, err := ApplyEdits([]byte(main3Scope), []TextEdit{impEdit3})
	if err != nil {
		t.Fatal(err)
	}
	files3Scope["main.proto"] = spliced3
	if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
		Resolver:               source.MustNewMap(files3Scope),
		IncludeStandardImports: true,
	}); cErr != nil {
		t.Fatalf("3-scope spliced main.proto failed Compile: %v\n%s", cErr, string(spliced3))
	}

	// 2. Unconditional `willResolveCandidate` gating in `completeAnyTypeURLKeys` (for both
	// imported descriptor-backed `addMsgFile` and imported CST-only `addCSTAnyDecls`) and
	// intra-file duplicate `message my_opt {}` before `extend MessageOptions { int32 my_opt = 50001; }`.
	anyOptProto := []byte(`edition = "2024";
package acme;
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  google.protobuf.Any any_payload = 50070;
}
`)
	aEnumAnyProto := []byte(`edition = "2024";
package acme;
export enum Status {
  Foo = 0;
  CstFoo = 1;
}
`)
	bMsgAnyProto := []byte(`edition = "2024";
package acme;
export message Foo {
  string x = 1;
}
export message CleanAnyMsg {
  string x = 1;
}
`)
	cCstAnyProto := []byte("edition = \"2024\";\npackage acme;\nexport message CstFoo\nexport message CleanAnyCstMsg\n")
	aLocalAnyProto := []byte(`edition = "2024";
package acme;
local message LocalDup {
  string x = 1;
}
local message LocalCstDup {
  string x = 1;
}
`)
	bExportAnyProto := []byte(`edition = "2024";
package acme;
export message LocalDup {
  string x = 1;
}
export message CleanExportAnyMsg {
  string x = 1;
}
`)
	cExportCstAnyProto := []byte("edition = \"2024\";\npackage acme;\nexport message LocalCstDup\n")

	mainAnyImported := `edition = "2024";
package acme.consumer;
import "anyopt.proto";
import "a_enum.proto";
import "b_msg.proto";
import "c_cst.proto";
import "a_local.proto";
import "b_export.proto";
import "c_export_cst.proto";
export message Use {
  option (acme.any_payload) = { [type.googleapis.com/acme.
}
`
	wsAnyImp, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"anyopt.proto":       anyOptProto,
			"a_enum.proto":       aEnumAnyProto,
			"b_msg.proto":        bMsgAnyProto,
			"c_cst.proto":        cCstAnyProto,
			"a_local.proto":      aLocalAnyProto,
			"b_export.proto":     bExportAnyProto,
			"c_export_cst.proto": cExportCstAnyProto,
			"main.proto":         []byte(mainAnyImported),
		}),
		Files: []string{
			"anyopt.proto", "a_enum.proto", "b_msg.proto", "c_cst.proto",
			"a_local.proto", "b_export.proto", "c_export_cst.proto", "main.proto",
		},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	anyImpItems, err := wsAnyImp.Snapshot().Completions(
		"main.proto",
		strings.Index(mainAnyImported, "[type.googleapis.com/acme.")+len("[type.googleapis.com/acme."),
	)
	if err != nil {
		t.Fatal(err)
	}
	anyImpLabels := collectLabels(anyImpItems)
	for _, forbidden := range []string{
		"[type.googleapis.com/acme.Foo]",
		"[type.googleapis.com/acme.CstFoo]",
		"[type.googleapis.com/acme.LocalDup]",
		"[type.googleapis.com/acme.LocalCstDup]",
	} {
		if slices.Contains(anyImpLabels, forbidden) {
			t.Fatalf("completeAnyTypeURLKeys(imported) leaked shadowed/colliding %q in %v", forbidden, anyImpLabels)
		}
	}
	for _, want := range []string{
		"[type.googleapis.com/acme.CleanAnyMsg]",
		"[type.googleapis.com/acme.CleanAnyCstMsg]",
		"[type.googleapis.com/acme.CleanExportAnyMsg]",
	} {
		if !slices.Contains(anyImpLabels, want) {
			t.Fatalf("completeAnyTypeURLKeys(imported) missing %q in %v", want, anyImpLabels)
		}
	}

	// Imported truly CST-only message beyond the 31-level lowering recursion limit (`optional group M1..M4`
	// plus `message M5..M31` so `syntax.Parse` succeeds while `M32` at depth 33 in `a_deep_msg.proto` is
	// omitted from `compRes.Set()`, exercising `addCSTAnyDecls(..., unimported=false)`) colliding with
	// `z_pkg_enum.proto`'s lowered enum value `M32` at `acme.M0...M31.M32`.
	anyOptP2Proto := []byte("syntax = \"proto2\";\npackage acme;\nimport \"google/protobuf/any.proto\";\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions {\n  optional google.protobuf.Any any_p2 = 50071;\n}\n")
	var aDeepMsg, deepPrefix strings.Builder
	aDeepMsg.WriteString("syntax = \"proto2\";\npackage acme;\nmessage M0 {\n")
	deepPrefix.WriteString("acme.M0")
	for i := 1; i <= 4; i++ {
		fmt.Fprintf(&aDeepMsg, "optional group M%d = 1 {\n", i)
		fmt.Fprintf(&deepPrefix, ".M%d", i)
	}
	for i := 5; i <= 31; i++ {
		fmt.Fprintf(&aDeepMsg, "message M%d {\n", i)
		fmt.Fprintf(&deepPrefix, ".M%d", i)
	}
	aDeepMsg.WriteString("message M32 {}\nmessage CleanM32 {}\n")
	for range 32 {
		aDeepMsg.WriteString("}\n")
	}
	zPkgEnum := "syntax = \"proto2\";\npackage " + deepPrefix.String() + ";\nenum S { M32 = 0; }\n"
	mainDeepAny := "syntax = \"proto2\";\npackage acme.consumer;\nimport \"anyopt_p2.proto\";\nimport \"a_deep_msg.proto\";\nimport \"z_pkg_enum.proto\";\nmessage Use {\n  option (acme.any_p2) = { [type.googleapis.com/" + deepPrefix.String() + ".\n}\n"
	wsDeepAny, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"anyopt_p2.proto":  anyOptP2Proto,
			"a_deep_msg.proto": []byte(aDeepMsg.String()),
			"z_pkg_enum.proto": []byte(zPkgEnum),
			"main.proto":       []byte(mainDeepAny),
		}),
		Files:                  []string{"a_deep_msg.proto", "anyopt_p2.proto", "main.proto", "z_pkg_enum.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	deepAnyItems, err := wsDeepAny.Snapshot().Completions(
		"main.proto",
		strings.Index(mainDeepAny, "[type.googleapis.com/")+len("[type.googleapis.com/")+deepPrefix.Len()+1,
	)
	if err != nil {
		t.Fatal(err)
	}
	deepAnyLabels := collectLabels(deepAnyItems)
	forbidDeep := "[type.googleapis.com/" + deepPrefix.String() + ".M32]"
	wantDeep := "[type.googleapis.com/" + deepPrefix.String() + ".CleanM32]"
	if slices.Contains(deepAnyLabels, forbidDeep) {
		t.Fatalf("completeAnyTypeURLKeys(imported CST-only) leaked colliding %q in %v", forbidDeep, deepAnyLabels)
	}
	if !slices.Contains(deepAnyLabels, wantDeep) {
		t.Fatalf("completeAnyTypeURLKeys(imported CST-only) missing %q in %v", wantDeep, deepAnyLabels)
	}

	// Intra-file duplicate `message my_opt {}` before `extend MessageOptions { int32 my_opt = 50001; }`,
	// tested when imported AND when unimported.
	dupOptProto := []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
export message my_opt {}
extend google.protobuf.MessageOptions {
  int32 my_opt = 50001;
  int32 clean_opt = 50002;
}
`)
	for _, imported := range []bool{true, false} {
		impLine := ""
		if imported {
			impLine = "import \"dup_opt.proto\";\n"
		}
		mainDupOpt := "edition = \"2024\";\npackage acme;\n" + impLine + "export message Use {\n  option (\n}\n"
		wsDupOpt, wErr := New(Options{
			Resolver: source.MustNewMap(map[string][]byte{
				"dup_opt.proto": dupOptProto,
				"main.proto":    []byte(mainDupOpt),
			}),
			Files:                  []string{"dup_opt.proto", "main.proto"},
			IncludeStandardImports: true,
		})
		if wErr != nil {
			t.Fatal(wErr)
		}
		itemsDupOpt, cErr := wsDupOpt.Snapshot().Completions("main.proto", strings.Index(mainDupOpt, "option (")+len("option ("))
		if cErr != nil {
			t.Fatal(cErr)
		}
		dupOptLabels := collectLabels(itemsDupOpt)
		for _, lbl := range dupOptLabels {
			if strings.Contains(lbl, "my_opt") {
				t.Fatalf("imported=%v Completions(option () leaked intra-file shadowed my_opt: %v", imported, dupOptLabels)
			}
		}
		if !slices.Contains(dupOptLabels, "(clean_opt)") {
			t.Fatalf("imported=%v Completions(option () missing (clean_opt): %v", imported, dupOptLabels)
		}
	}

	mainUnimpDupSug := `edition = "2024";
package acme;
export message Use {
  option (acme.my_opt) = 1;
  option (acme.clean_opt) = 2;
}
`
	wsUnimpDupSug, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dup_opt.proto": dupOptProto,
			"main.proto":    []byte(mainUnimpDupSug),
		}),
		Files:                  []string{"dup_opt.proto", "main.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapUnimpDupSug := wsUnimpDupSug.Snapshot()
	badDupOptSug, err := snapUnimpDupSug.SuggestedImports("main.proto", strings.Index(mainUnimpDupSug, "my_opt")+2)
	if err != nil {
		t.Fatal(err)
	}
	if len(badDupOptSug) != 0 {
		t.Fatalf("SuggestedImports(intra-file shadowed my_opt) = %v, want empty", badDupOptSug)
	}
	okDupOptSug, err := snapUnimpDupSug.SuggestedImports("main.proto", strings.Index(mainUnimpDupSug, "clean_opt")+2)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(okDupOptSug, []string{"dup_opt.proto"}) {
		t.Fatalf("SuggestedImports(clean_opt) = %v, want [dup_opt.proto]", okDupOptSug)
	}
}

func TestOptionCompletionPublicImportClosureAndGroupMapEntryParity(t *testing.T) {
	t.Parallel()

	type optTier int
	const (
		tierFiles optTier = iota
		tierReadOnly
		tierDescriptors
	)
	tierName := func(tr optTier) string {
		switch tr {
		case tierFiles:
			return "files"
		case tierReadOnly:
			return "readonly"
		case tierDescriptors:
			return "descriptors"
		default:
			return "unknown"
		}
	}
	compileSet := func(files map[string][]byte, partial bool, entries ...string) *descriptor.Set {
		t.Helper()
		res, err := compile.Compile(entries, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
			Partial:                partial,
		})
		if err != nil && !partial {
			t.Fatalf("compileSet(%v): %v", entries, err)
		}
		if res == nil || res.Set() == nil {
			t.Fatalf("compileSet(%v) returned nil set (err=%v)", entries, err)
		}
		return res.Set()
	}
	buildWS := func(
		tr optTier,
		baseFiles map[string][]byte,
		baseEditable []string,
		depFiles map[string][]byte,
		descSet *descriptor.Set,
	) (*Workspace, map[string][]byte, *descriptor.Set) {
		t.Helper()
		resFiles := make(map[string][]byte, len(baseFiles)+len(depFiles))
		for k, v := range baseFiles {
			resFiles[k] = v
		}
		editable := slices.Clone(baseEditable)
		var ro []string
		var activeDesc *descriptor.Set
		switch tr {
		case tierFiles:
			for k, v := range depFiles {
				resFiles[k] = v
				editable = append(editable, k)
			}
		case tierReadOnly:
			for k, v := range depFiles {
				resFiles[k] = v
				ro = append(ro, k)
			}
		case tierDescriptors:
			activeDesc = descSet
		}
		ws, err := New(Options{
			Resolver:               source.MustNewMap(resFiles),
			Files:                  editable,
			ReadOnlyFiles:          ro,
			Descriptors:            activeDesc,
			IncludeStandardImports: true,
		})
		if err != nil {
			t.Fatalf("%s: New: %v", tierName(tr), err)
		}
		return ws, resFiles, activeDesc
	}
	collectOptionLabels := func(items []CompletionItem) []string {
		var out []string
		for _, it := range items {
			if it.Kind == CompletionOption {
				out = append(out, it.Label)
			}
		}
		return out
	}

	// 1. Cross-package `facade.proto` (`package acme` publicly importing `pub.proto` in `package acme.sub`)
	// custom option completion from `main.proto` (`package acme.sub`): `facade.proto`'s `route_opt`
	// qualifies as `(acme.route_opt)` (never bare `(route_opt)` for `facade.proto`).
	pubRouteOpt := []byte(`edition = "2024";
package acme.sub;
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  int32 route_opt = 50041;
}
`)
	facadeRouteOpt := []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
import public "pub_route.proto";
extend google.protobuf.MessageOptions {
  string route_opt = 50042;
}
`)
	facadeRouteDesc := compileSet(map[string][]byte{
		"pub_route.proto":    pubRouteOpt,
		"facade_route.proto": facadeRouteOpt,
	}, false, "facade_route.proto")

	for _, tr := range []optTier{tierFiles, tierReadOnly, tierDescriptors} {
		mainOpt := "edition = \"2024\";\npackage acme.sub;\nexport message Use {\n  option (route_o\n}\n"
		ws, resFiles, activeDesc := buildWS(
			tr,
			map[string][]byte{"main.proto": []byte(mainOpt)},
			[]string{"main.proto"},
			map[string][]byte{"pub_route.proto": pubRouteOpt, "facade_route.proto": facadeRouteOpt},
			facadeRouteDesc,
		)
		snap := ws.Snapshot()
		items, err := snap.Completions("main.proto", strings.Index(mainOpt, "(route_o")+len("(route_o"))
		if err != nil {
			t.Fatalf("%s Completions((route_o): %v", tierName(tr), err)
		}
		var chosen *CompletionItem
		for i := range items {
			it := &items[i]
			if it.ImportPath == "facade_route.proto" {
				if it.Label == "(route_opt)" {
					t.Fatalf("%s emitted shadowed bare (route_opt) for facade_route.proto: %+v", tierName(tr), *it)
				}
				if it.Label == "(acme.route_opt)" {
					chosen = it
				}
			}
		}
		if chosen == nil {
			t.Fatalf("%s missing (acme.route_opt) from facade_route.proto in %+v", tierName(tr), collectOptionLabels(items))
		}
		impEdit, already, okImp, pErr := snap.PlanImportEdit("main.proto", chosen.ImportPath)
		if pErr != nil || !okImp || already {
			t.Fatalf("%s PlanImportEdit: (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
		}
		spliced, aErr := ApplyEdits([]byte(mainOpt), []TextEdit{
			{Span: chosen.ReplaceSpan, NewText: chosen.InsertText + " = \"ok\";"},
			impEdit,
		})
		if aErr != nil {
			t.Fatal(aErr)
		}
		compileFiles := make(map[string][]byte, len(resFiles))
		for k, v := range resFiles {
			compileFiles[k] = v
		}
		compileFiles["main.proto"] = spliced
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            activeDesc,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s spliced (acme.route_opt) failed Compile: %v\n%s", tierName(tr), cErr, string(spliced))
		}
	}

	// 2. Same-package `import public` aggregate self-shadowing (`pub.proto` `package acme` with
	// `export message acme {}`, `facade.proto` `package acme` publicly importing `pub.proto`)
	// on custom options `(acme.target_o` -> `(.acme.target_opt)` and aggregate `[` -> `[ext_field]`.
	boxProto := []byte(`edition = "2024";
package acme;
import "google/protobuf/descriptor.proto";
export message Container {
  extensions 100 to 200;
}
extend google.protobuf.MessageOptions {
  Container box = 50050;
}
`)
	pubSelfProto := []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
export message acme {}
`)
	facadeSelfOptProto := []byte(`edition = "2024";
package acme;
import "box.proto";
import "google/protobuf/descriptor.proto";
import public "pub_self.proto";
extend google.protobuf.MessageOptions {
  string target_opt = 50051;
}
extend Container {
  string ext_field = 100;
}
`)
	facadeSelfOptDesc := compileSet(map[string][]byte{
		"box.proto":             boxProto,
		"pub_self.proto":        pubSelfProto,
		"facade_self_opt.proto": facadeSelfOptProto,
	}, false, "facade_self_opt.proto")

	for _, tr := range []optTier{tierFiles, tierReadOnly, tierDescriptors} {
		// (a) Parenthesized `option (acme.target_o` -> `(.acme.target_opt)`.
		mainParen := "edition = \"2024\";\npackage acme;\nexport message Use {\n  option (acme.target_o\n}\n"
		wsP, pFiles, pDesc := buildWS(
			tr,
			map[string][]byte{"box.proto": boxProto, "main.proto": []byte(mainParen)},
			[]string{"box.proto", "main.proto"},
			map[string][]byte{"pub_self.proto": pubSelfProto, "facade_self_opt.proto": facadeSelfOptProto},
			facadeSelfOptDesc,
		)
		snapP := wsP.Snapshot()
		pItems, err := snapP.Completions("main.proto", strings.Index(mainParen, "(acme.target_o")+len("(acme.target_o"))
		if err != nil {
			t.Fatal(err)
		}
		pLabels := collectOptionLabels(pItems)
		if !slices.Contains(pLabels, "(.acme.target_opt)") || slices.Contains(pLabels, "(acme.target_opt)") {
			t.Fatalf("%s Completions((acme.target_o) = %v, want (.acme.target_opt) without (acme.target_opt)", tierName(tr), pLabels)
		}
		var rootedOpt CompletionItem
		for _, it := range pItems {
			if it.Label == "(.acme.target_opt)" {
				rootedOpt = it
				break
			}
		}
		impEdit, already, okImp, pErr := snapP.PlanImportEdit("main.proto", rootedOpt.ImportPath)
		if pErr != nil || !okImp || already {
			t.Fatalf("%s PlanImportEdit: (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
		}
		splicedOpt, aErr := ApplyEdits([]byte(mainParen), []TextEdit{
			{Span: rootedOpt.ReplaceSpan, NewText: rootedOpt.InsertText + " = \"v\";"},
			impEdit,
		})
		if aErr != nil {
			t.Fatal(aErr)
		}
		compileFiles := make(map[string][]byte, len(pFiles))
		for k, v := range pFiles {
			compileFiles[k] = v
		}
		compileFiles["main.proto"] = splicedOpt
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            pDesc,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s spliced (.acme.target_opt) failed Compile: %v\n%s", tierName(tr), cErr, string(splicedOpt))
		}
		compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage acme;\nimport \"facade_self_opt.proto\";\nexport message Use {\n  option (acme.target_opt) = \"v\";\n}\n")
		_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            pDesc,
			IncludeStandardImports: true,
		})
		requireWorkspaceCompileErrorDiag(t, tierName(tr)+" unrooted (acme.target_opt)", cErr, compile.CodeOptionUnknown)

		// (b) Bracketed `option (box) = { [ }` -> `[ext_field]` without `[acme.ext_field]`.
		mainBrack := "edition = \"2024\";\npackage acme;\nimport \"box.proto\";\nexport message Use {\n  option (box) = { [ };\n}\n"
		wsB, bFiles, bDesc := buildWS(
			tr,
			map[string][]byte{"box.proto": boxProto, "main.proto": []byte(mainBrack)},
			[]string{"box.proto", "main.proto"},
			map[string][]byte{"pub_self.proto": pubSelfProto, "facade_self_opt.proto": facadeSelfOptProto},
			facadeSelfOptDesc,
		)
		snapB := wsB.Snapshot()
		bItems, err := snapB.Completions("main.proto", strings.Index(mainBrack, "{ [")+len("{ ["))
		if err != nil {
			t.Fatal(err)
		}
		bLabels := collectOptionLabels(bItems)
		if !slices.Contains(bLabels, "[ext_field]") || slices.Contains(bLabels, "[acme.ext_field]") {
			t.Fatalf("%s bracket Completions = %v, want [ext_field] without [acme.ext_field]", tierName(tr), bLabels)
		}
		var extItem CompletionItem
		for _, it := range bItems {
			if it.Label == "[ext_field]" {
				extItem = it
				break
			}
		}
		impEditB, alreadyB, okImpB, pErr := snapB.PlanImportEdit("main.proto", extItem.ImportPath)
		if pErr != nil || !okImpB || alreadyB {
			t.Fatalf("%s bracket PlanImportEdit: (%+v, %v, %v, %v)", tierName(tr), impEditB, alreadyB, okImpB, pErr)
		}
		splicedBrack, aErr := ApplyEdits([]byte(mainBrack), []TextEdit{
			{Span: extItem.ReplaceSpan, NewText: extItem.InsertText + "\"v\""},
			impEditB,
		})
		if aErr != nil {
			t.Fatal(aErr)
		}
		compileFilesB := make(map[string][]byte, len(bFiles))
		for k, v := range bFiles {
			compileFilesB[k] = v
		}
		compileFilesB["main.proto"] = splicedBrack
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFilesB),
			Descriptors:            bDesc,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s spliced [ext_field] failed Compile: %v\n%s", tierName(tr), cErr, string(splicedBrack))
		}

		for _, tc := range []struct {
			src    string
			marker string
			want   []string
		}{
			{"edition = \"2024\";\npackage acme;\nexport message Use {\n  option (acme.target_opt) = \"v\";\n}\n", "target_opt", nil},
			{"edition = \"2024\";\npackage acme;\nexport message Use {\n  option (.acme.target_opt) = \"v\";\n}\n", "target_opt", []string{"facade_self_opt.proto"}},
			{"edition = \"2024\";\npackage acme;\nimport \"box.proto\";\nexport message Use {\n  option (box) = { [acme.ext_field]: \"v\" };\n}\n", "ext_field", nil},
			{"edition = \"2024\";\npackage acme;\nimport \"box.proto\";\nexport message Use {\n  option (box) = { [ext_field]: \"v\" };\n}\n", "ext_field", []string{"facade_self_opt.proto"}},
		} {
			wsSug, _, _ := buildWS(
				tr,
				map[string][]byte{"box.proto": boxProto, "main.proto": []byte(tc.src)},
				[]string{"box.proto", "main.proto"},
				map[string][]byte{"pub_self.proto": pubSelfProto, "facade_self_opt.proto": facadeSelfOptProto},
				facadeSelfOptDesc,
			)
			gotImps, sErr := wsSug.Snapshot().SuggestedImports("main.proto", strings.Index(tc.src, tc.marker)+2)
			if sErr != nil {
				t.Fatal(sErr)
			}
			if !slices.Equal(gotImps, tc.want) {
				t.Fatalf("%s SuggestedImports(%s) = %v, want %v", tierName(tr), tc.src, gotImps, tc.want)
			}
		}
	}

	// 3. Topological collision with `pubClosure \ {defFile}` on `Any` type URLs and custom options.
	anyHostProto := []byte(`edition = "2024";
package acme;
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";
extend google.protobuf.MessageOptions {
  google.protobuf.Any any_box = 50060;
}
`)
	pubColOptProto := []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
export enum E {
  CollideAny = 0;
}
export message collide_opt {}
`)
	facadeColOptProto := []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
import public "pub_col_opt.proto";
export message CollideAny {
  string x = 1;
}
export message CleanFacadeAny {
  string x = 1;
}
extend google.protobuf.MessageOptions {
  int32 collide_opt = 50061;
  int32 clean_facade_opt = 50062;
}
`)
	facadeColOptDesc := compileSet(map[string][]byte{
		"pub_col_opt.proto":    pubColOptProto,
		"facade_col_opt.proto": facadeColOptProto,
	}, true, "facade_col_opt.proto")

	for _, tr := range []optTier{tierFiles, tierReadOnly, tierDescriptors} {
		mainAnyCol := `edition = "2024";
package app;
import "any_host.proto";
export message Use {
  option (acme.any_box) = { [type.googleapis.com/acme.
}
export message OptUse {
  option (acme.
}
`
		wsCol, _, _ := buildWS(
			tr,
			map[string][]byte{"any_host.proto": anyHostProto, "main.proto": []byte(mainAnyCol)},
			[]string{"any_host.proto", "main.proto"},
			map[string][]byte{"pub_col_opt.proto": pubColOptProto, "facade_col_opt.proto": facadeColOptProto},
			facadeColOptDesc,
		)
		snapCol := wsCol.Snapshot()
		anyItems, err := snapCol.Completions("main.proto", strings.Index(mainAnyCol, "[type.googleapis.com/acme.")+len("[type.googleapis.com/acme."))
		if err != nil {
			t.Fatal(err)
		}
		anyLabels := collectOptionLabels(anyItems)
		if slices.Contains(anyLabels, "[type.googleapis.com/acme.CollideAny]") || !slices.Contains(anyLabels, "[type.googleapis.com/acme.CleanFacadeAny]") {
			t.Fatalf("%s Any collision completions = %v, want CleanFacadeAny without CollideAny", tierName(tr), anyLabels)
		}

		optItems, err := snapCol.Completions("main.proto", strings.Index(mainAnyCol, "option (acme.")+len("option (acme."))
		if err != nil {
			t.Fatal(err)
		}
		optLabels := collectOptionLabels(optItems)
		if slices.Contains(optLabels, "(acme.collide_opt)") || !slices.Contains(optLabels, "(acme.clean_facade_opt)") {
			t.Fatalf("%s custom option collision completions = %v, want (acme.clean_facade_opt) without (acme.collide_opt)", tierName(tr), optLabels)
		}
	}

	// 4. Proto2 lowercase group (`extend Box { optional group acme = 100 {} }`) and synthetic
	// `MapEntry` (`message b` with `map<string, int32> foo = 1`) parity on bracketed aggregate
	// extension completions and `SuggestedImports` across `Files`, `ReadOnlyFiles`, and `Descriptors`.
	p2OptBoxProto := []byte(`syntax = "proto2";
package acme;
import "google/protobuf/descriptor.proto";
message Box {
  extensions 100 to 200;
}
extend google.protobuf.MessageOptions {
  optional Box box = 50070;
}
`)
	p2PubGroupOpt := []byte(`syntax = "proto2";
package acme;
import "p2_box.proto";
extend Box {
  optional group acme = 100 {}
}
`)
	p2FacadeGroupOpt := []byte(`syntax = "proto2";
package acme;
import "p2_box.proto";
import public "p2_pub_group.proto";
extend Box {
  optional string grp_ext = 101;
}
`)
	p2FacadeGroupDesc := compileSet(map[string][]byte{
		"p2_box.proto":          p2OptBoxProto,
		"p2_pub_group.proto":    p2PubGroupOpt,
		"p2_facade_group.proto": p2FacadeGroupOpt,
	}, true, "p2_facade_group.proto")

	for _, tr := range []optTier{tierFiles, tierReadOnly, tierDescriptors} {
		mainP2Brack := "syntax = \"proto2\";\npackage acme;\nimport \"p2_box.proto\";\nmessage Use {\n  option (box) = { [ };\n}\n"
		wsP2, _, _ := buildWS(
			tr,
			map[string][]byte{"p2_box.proto": p2OptBoxProto, "main.proto": []byte(mainP2Brack)},
			[]string{"p2_box.proto", "main.proto"},
			map[string][]byte{"p2_pub_group.proto": p2PubGroupOpt, "p2_facade_group.proto": p2FacadeGroupOpt},
			p2FacadeGroupDesc,
		)
		p2Items, err := wsP2.Snapshot().Completions("main.proto", strings.Index(mainP2Brack, "{ [")+len("{ ["))
		if err != nil {
			t.Fatal(err)
		}
		p2Labels := collectOptionLabels(p2Items)
		if !slices.Contains(p2Labels, "[grp_ext]") || slices.Contains(p2Labels, "[acme.grp_ext]") {
			t.Fatalf("%s proto2 lowercase group bracket completions = %v, want [grp_ext] without [acme.grp_ext]", tierName(tr), p2Labels)
		}
	}

	// Synthetic `MapEntry` (`message b` with `map<string, int32> foo = 1` and nested `Child`)
	// shadowing `[FooEntry.ext]` inside `option (a.child_opt) = { [Foo` while emitting `[a.FooEntry.ext]`.
	mapExtPubProto := []byte(`edition = "2024";
package a;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
export message b {
  map<string, int32> foo = 1;
  export message Child {
    extensions 100 to 200;
  }
}
extend google.protobuf.MessageOptions {
  b.Child child_opt = 50080;
}
`)
	mapExtFacadeProto := []byte(`edition = "2024";
package a;
import public "map_ext_pub.proto";
export message FooEntry {
  extend b.Child {
    string ext = 100;
  }
}
`)
	mapExtDesc := compileSet(map[string][]byte{
		"map_ext_pub.proto":    mapExtPubProto,
		"map_ext_facade.proto": mapExtFacadeProto,
	}, false, "map_ext_facade.proto")

	for _, tr := range []optTier{tierFiles, tierReadOnly, tierDescriptors} {
		mainMapBrack := "edition = \"2024\";\npackage app;\nexport message Use {\n  option (a.child_opt) = { [Foo };\n}\n"
		wsMap, mapFiles, mapDesc := buildWS(
			tr,
			map[string][]byte{"main.proto": []byte(mainMapBrack)},
			[]string{"main.proto"},
			map[string][]byte{"map_ext_pub.proto": mapExtPubProto, "map_ext_facade.proto": mapExtFacadeProto},
			mapExtDesc,
		)
		snapMap := wsMap.Snapshot()
		mItems, err := snapMap.Completions("main.proto", strings.Index(mainMapBrack, "[Foo")+len("[Foo"))
		if err != nil {
			t.Fatal(err)
		}
		mLabels := collectOptionLabels(mItems)
		if !slices.Contains(mLabels, "[a.FooEntry.ext]") || slices.Contains(mLabels, "[FooEntry.ext]") {
			t.Fatalf("%s MapEntry bracket completions = %v, want [a.FooEntry.ext] without [FooEntry.ext]", tierName(tr), mLabels)
		}
		var mapChosen CompletionItem
		for _, it := range mItems {
			if it.Label == "[a.FooEntry.ext]" {
				mapChosen = it
				break
			}
		}
		impEdit, already, okImp, pErr := snapMap.PlanImportEdit("main.proto", mapChosen.ImportPath)
		if pErr != nil || !okImp || already {
			t.Fatalf("%s MapEntry PlanImportEdit: (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
		}
		splicedMap, aErr := ApplyEdits([]byte(mainMapBrack), []TextEdit{
			{Span: mapChosen.ReplaceSpan, NewText: mapChosen.InsertText + "\"ok\""},
			impEdit,
		})
		if aErr != nil {
			t.Fatal(aErr)
		}
		compileFiles := make(map[string][]byte, len(mapFiles))
		for k, v := range mapFiles {
			compileFiles[k] = v
		}
		compileFiles["main.proto"] = splicedMap
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            mapDesc,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s spliced [a.FooEntry.ext] failed Compile: %v\n%s", tierName(tr), cErr, string(splicedMap))
		}
		compileFiles["main.proto"] = []byte("edition = \"2024\";\npackage app;\nimport \"map_ext_facade.proto\";\nexport message Use {\n  option (a.child_opt) = { [FooEntry.ext]: \"bad\" };\n}\n")
		_, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            mapDesc,
			IncludeStandardImports: true,
		})
		requireWorkspaceCompileErrorDiag(t, tierName(tr)+" [FooEntry.ext] synthetic FooEntry shadowing", cErr, compile.CodeAggregateInvalid)

		badSugSrc := "edition = \"2024\";\npackage app;\nexport message Use {\n  option (a.child_opt) = { [FooEntry.ext]: \"bad\" };\n}\n"
		wsBadSug, _, _ := buildWS(
			tr,
			map[string][]byte{"main.proto": []byte(badSugSrc)},
			[]string{"main.proto"},
			map[string][]byte{"map_ext_pub.proto": mapExtPubProto, "map_ext_facade.proto": mapExtFacadeProto},
			mapExtDesc,
		)
		badImps, err := wsBadSug.Snapshot().SuggestedImports("main.proto", strings.Index(badSugSrc, "FooEntry.ext")+2)
		if err != nil || len(badImps) != 0 {
			t.Fatalf("%s SuggestedImports([FooEntry.ext]) = (%v, %v), want empty", tierName(tr), badImps, err)
		}

		okSugSrc := "edition = \"2024\";\npackage app;\nexport message Use {\n  option (a.child_opt) = { [a.FooEntry.ext]: \"ok\" };\n}\n"
		wsOKSug, _, _ := buildWS(
			tr,
			map[string][]byte{"main.proto": []byte(okSugSrc)},
			[]string{"main.proto"},
			map[string][]byte{"map_ext_pub.proto": mapExtPubProto, "map_ext_facade.proto": mapExtFacadeProto},
			mapExtDesc,
		)
		okImps, err := wsOKSug.Snapshot().SuggestedImports("main.proto", strings.Index(okSugSrc, "FooEntry.ext")+2)
		if err != nil || !slices.Equal(okImps, []string{"map_ext_facade.proto"}) {
			t.Fatalf("%s SuggestedImports([a.FooEntry.ext]) = (%v, %v), want [map_ext_facade.proto]", tierName(tr), okImps, err)
		}
	}
}

func TestOptionImportCollisionsTransitivePromotionAndMapEntryParity(t *testing.T) {
	t.Parallel()

	type optTier int
	const (
		tierFilesBeforeOpt optTier = iota
		tierFilesAfterOpt
		tierReadOnly
		tierDescriptors
	)
	tierName := func(tr optTier) string {
		switch tr {
		case tierFilesBeforeOpt:
			return "files_before_opt"
		case tierFilesAfterOpt:
			return "files_after_opt"
		case tierReadOnly:
			return "readonly"
		case tierDescriptors:
			return "descriptors"
		default:
			return "unknown"
		}
	}
	compileSet := func(files map[string][]byte, partial bool, entries ...string) *descriptor.Set {
		t.Helper()
		res, err := compile.Compile(entries, compile.Options{
			Resolver:               source.MustNewMap(files),
			IncludeStandardImports: true,
			IncludeSourceInfo:      true,
			RetainSourceOptions:    true,
			Partial:                partial,
		})
		if err != nil && !partial {
			t.Fatalf("compileSet(%v): %v", entries, err)
		}
		if res == nil || res.Set() == nil {
			t.Fatalf("compileSet(%v) returned nil set (err=%v)", entries, err)
		}
		return res.Set()
	}
	collectOptionLabels := func(items []CompletionItem) []string {
		var out []string
		for _, it := range items {
			if it.Kind == CompletionOption {
				out = append(out, it.Label)
			}
		}
		return out
	}

	hostProto := []byte(`edition = "2024";
package acme;
import "google/protobuf/any.proto";
import "google/protobuf/descriptor.proto";
export message WireSet {
  option message_set_wire_format = true;
  extensions 4 to max;
}
extend google.protobuf.MessageOptions {
  google.protobuf.Any any_box = 50220;
  WireSet mset_box = 50221;
}
`)
	optCollideProto := []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
export message CollideAnyMsg {}
export enum CollideAnyEnum {
  COLLIDE_ANY_VAL = 0;
}
export message collide_msg_opt {}
export enum collide_enum_opt {
  COLLIDE_ENUM_OPT_Z = 0;
}
export message CollideMsetMsg {}
export message OptAncBox {}
extend google.protobuf.MessageOptions {
  bool opt_marker = 50222;
}
`)
	depCollideBody := `edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "host.proto";
import "google/protobuf/descriptor.proto";
export message CollideAnyMsg {
  string x = 1;
}
export message COLLIDE_ANY_VAL {
  string x = 1;
}
export message CleanAnyMsg {
  string x = 1;
}
export message CollideMsetMsg {
  extend WireSet {
    CollideMsetMsg ext = 100;
  }
}
export message CleanMsetMsg {
  extend WireSet {
    CleanMsetMsg ext = 101;
  }
}
export message OptAncBox {
  export message NestedAnyUnderOptAnc {
    string x = 1;
  }
  export message NestedMsetUnderOptAnc {
    extend WireSet {
      NestedMsetUnderOptAnc ext = 102;
    }
  }
  extend google.protobuf.MessageOptions {
    int32 nested_opt_under_anc = 50225;
  }
}
extend google.protobuf.MessageOptions {
  int32 collide_msg_opt = 50223;
  int32 collide_enum_opt = 50224;
  int32 clean_custom_opt = 50226;
}
`

	// 1. `import option "m_opt.proto"` pre-lowering collisions across `allowOpt == false` (`completeAnyTypeURLKeys`,
	// Any `SuggestedImports`) and `allowOpt == true` (`completeCustomOptionExtensions`, custom option & `MessageSet` `SuggestedImports`).
	for _, tr := range []optTier{tierFilesBeforeOpt, tierFilesAfterOpt, tierReadOnly, tierDescriptors} {
		depPath := "a_opt_dep.proto"
		if tr == tierFilesAfterOpt {
			depPath = "z_opt_dep.proto"
		}
		depDesc := compileSet(map[string][]byte{
			"host.proto": hostProto,
			depPath:      []byte(depCollideBody),
		}, false, depPath)

		buildWS := func(mainSrc string, extraFiles map[string][]byte) (*Workspace, map[string][]byte, *descriptor.Set) {
			t.Helper()
			resFiles := map[string][]byte{
				"host.proto":  hostProto,
				"m_opt.proto": optCollideProto,
				"main.proto":  []byte(mainSrc),
			}
			editable := []string{"host.proto", "m_opt.proto", "main.proto"}
			for k, v := range extraFiles {
				resFiles[k] = v
				editable = append(editable, k)
			}
			var ro []string
			var activeDesc *descriptor.Set
			switch tr {
			case tierFilesBeforeOpt, tierFilesAfterOpt:
				resFiles[depPath] = []byte(depCollideBody)
				editable = append(editable, depPath)
			case tierReadOnly:
				resFiles[depPath] = []byte(depCollideBody)
				ro = []string{depPath}
			case tierDescriptors:
				activeDesc = depDesc
			}
			slices.Sort(editable)
			ws, err := New(Options{
				Resolver:               source.MustNewMap(resFiles),
				Files:                  editable,
				ReadOnlyFiles:          ro,
				Descriptors:            activeDesc,
				IncludeStandardImports: true,
			})
			if err != nil {
				t.Fatalf("%s New: %v", tierName(tr), err)
			}
			return ws, resFiles, activeDesc
		}

		mainComp := `edition = "2024";
package app;
import "host.proto";
import option "m_opt.proto";
export message AnyUse {
  option (acme.any_box) = {
    [type.googleapis.com/acme.
  };
}
export message OptUse {
  option (acme.
}
`
		ws, _, _ := buildWS(mainComp, nil)
		snap := ws.Snapshot()

		anyItems, err := snap.Completions("main.proto", strings.Index(mainComp, "[type.googleapis.com/acme.")+len("[type.googleapis.com/acme."))
		if err != nil {
			t.Fatal(err)
		}
		anyLabels := collectOptionLabels(anyItems)
		for _, forbidAny := range []string{
			"[type.googleapis.com/acme.CollideAnyMsg]",
			"[type.googleapis.com/acme.COLLIDE_ANY_VAL]",
			"[type.googleapis.com/acme.OptAncBox.NestedAnyUnderOptAnc]",
		} {
			if slices.Contains(anyLabels, forbidAny) {
				t.Fatalf("%s Any completions leaked optDeps-colliding %s in %v", tierName(tr), forbidAny, anyLabels)
			}
		}
		if !slices.Contains(anyLabels, "[type.googleapis.com/acme.CleanAnyMsg]") {
			t.Fatalf("%s Any completions missing CleanAnyMsg in %v", tierName(tr), anyLabels)
		}

		optItems, err := snap.Completions("main.proto", strings.Index(mainComp, "option (acme.")+len("option (acme."))
		if err != nil {
			t.Fatal(err)
		}
		optLabels := collectOptionLabels(optItems)
		for _, forbidOpt := range []string{
			"(acme.collide_msg_opt)",
			"(acme.collide_enum_opt)",
			"(acme.OptAncBox.nested_opt_under_anc)",
		} {
			if slices.Contains(optLabels, forbidOpt) {
				t.Fatalf("%s custom option completions leaked optDeps-colliding %s in %v", tierName(tr), forbidOpt, optLabels)
			}
		}
		if !slices.Contains(optLabels, "(acme.clean_custom_opt)") {
			t.Fatalf("%s custom option completions missing (acme.clean_custom_opt) in %v", tierName(tr), optLabels)
		}

		for _, sugTC := range []struct {
			src    string
			marker string
			want   []string
		}{
			{
				"edition = \"2024\";\npackage app;\nimport \"host.proto\";\nimport option \"m_opt.proto\";\nexport message Use {\n  option (acme.any_box) = { [type.googleapis.com/acme.CollideAnyMsg]: {} };\n}\n",
				"CollideAnyMsg",
				nil,
			},
			{
				"edition = \"2024\";\npackage app;\nimport \"host.proto\";\nimport option \"m_opt.proto\";\nexport message Use {\n  option (acme.any_box) = { [type.googleapis.com/acme.OptAncBox.NestedAnyUnderOptAnc]: {} };\n}\n",
				"NestedAnyUnderOptAnc",
				nil,
			},
			{
				"edition = \"2024\";\npackage app;\nimport \"host.proto\";\nimport option \"m_opt.proto\";\nexport message Use {\n  option (acme.any_box) = { [type.googleapis.com/acme.CleanAnyMsg]: {} };\n}\n",
				"CleanAnyMsg",
				[]string{depPath},
			},
			{
				"edition = \"2024\";\npackage app;\nimport option \"m_opt.proto\";\nexport message Use {\n  option (acme.collide_msg_opt) = 1;\n}\n",
				"collide_msg_opt",
				nil,
			},
			{
				"edition = \"2024\";\npackage app;\nimport option \"m_opt.proto\";\nexport message Use {\n  option (acme.collide_enum_opt) = 1;\n}\n",
				"collide_enum_opt",
				nil,
			},
			{
				"edition = \"2024\";\npackage app;\nimport option \"m_opt.proto\";\nexport message Use {\n  option (acme.OptAncBox.nested_opt_under_anc) = 1;\n}\n",
				"nested_opt_under_anc",
				nil,
			},
			{
				"edition = \"2024\";\npackage app;\nimport option \"m_opt.proto\";\nexport message Use {\n  option (acme.clean_custom_opt) = 1;\n}\n",
				"clean_custom_opt",
				[]string{depPath},
			},
			{
				"edition = \"2024\";\npackage app;\nimport \"host.proto\";\nimport option \"m_opt.proto\";\nexport message Use {\n  option (acme.mset_box) = { [acme.CollideMsetMsg]: {} };\n}\n",
				"CollideMsetMsg",
				nil,
			},
			{
				"edition = \"2024\";\npackage app;\nimport \"host.proto\";\nimport option \"m_opt.proto\";\nexport message Use {\n  option (acme.mset_box) = { [acme.OptAncBox.NestedMsetUnderOptAnc]: {} };\n}\n",
				"NestedMsetUnderOptAnc",
				nil,
			},
			{
				"edition = \"2024\";\npackage app;\nimport \"host.proto\";\nimport option \"m_opt.proto\";\nexport message Use {\n  option (acme.mset_box) = { [acme.CleanMsetMsg]: {} };\n}\n",
				"CleanMsetMsg",
				[]string{depPath},
			},
		} {
			wsSug, _, _ := buildWS(sugTC.src, nil)
			gotImps, sErr := wsSug.Snapshot().SuggestedImports("main.proto", strings.Index(sugTC.src, sugTC.marker)+2)
			if sErr != nil {
				t.Fatal(sErr)
			}
			if !slices.Equal(gotImps, sugTC.want) {
				t.Fatalf("%s SuggestedImports(%s) = %v, want %v", tierName(tr), sugTC.marker, gotImps, sugTC.want)
			}
		}
	}

	// `ReadOnlyFiles` intra-file `enum E { ro_intra_opt = 0; } extend MessageOptions { int32 ro_intra_opt = 50229; }`
	// must reject `(acme.ro_intra_opt)` via `willResolveInScope` while offering `(acme.ro_clean_opt)`.
	roIntraOptProto := []byte(`edition = "2024";
package acme;
option features.enforce_naming_style = STYLE_LEGACY;
import "google/protobuf/descriptor.proto";
export enum E {
  ro_intra_opt = 0;
}
extend google.protobuf.MessageOptions {
  int32 ro_intra_opt = 50229;
  int32 ro_clean_opt = 50230;
}
`)
	roIntraOptMain := "edition = \"2024\";\npackage app;\nexport message Use {\n  option (acme.ro_\n}\n"
	wsRoIntraOpt, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ro_intra_opt.proto": roIntraOptProto,
			"main.proto":         []byte(roIntraOptMain),
		}),
		Files:                  []string{"main.proto"},
		ReadOnlyFiles:          []string{"ro_intra_opt.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	roOptItems, err := wsRoIntraOpt.Snapshot().Completions("main.proto", strings.Index(roIntraOptMain, "(acme.ro_")+len("(acme.ro_"))
	if err != nil {
		t.Fatal(err)
	}
	roOptLabels := collectOptionLabels(roOptItems)
	if slices.Contains(roOptLabels, "(acme.ro_intra_opt)") || !slices.Contains(roOptLabels, "(acme.ro_clean_opt)") {
		t.Fatalf("ReadOnlyFiles intra-file cross-kind option completions = %v, want (acme.ro_clean_opt) without (acme.ro_intra_opt)", roOptLabels)
	}

	// 2. Positive transitive `import public` promotion (`defFile == "opt_trans.proto"`) for
	// `Any` type URL completions and `MessageSet` `SuggestedImports` + `PlanImportEdit` + `compile.Compile`.
	optTransProto := []byte(`edition = "2024";
package acme;
import "host.proto";
import "google/protobuf/descriptor.proto";
export message TransAnyPayload {
  string tag = 1;
}
export message TransMsetPayload {
  string tag = 1;
  extend WireSet {
    TransMsetPayload ext = 150;
  }
}
extend google.protobuf.MessageOptions {
  string trans_custom_opt = 50231;
}
`)
	optFacadeProto := []byte(`edition = "2024";
package acme;
import public "opt_trans.proto";
`)
	optFacadeDesc := compileSet(map[string][]byte{
		"host.proto":       hostProto,
		"opt_trans.proto":  optTransProto,
		"opt_facade.proto": optFacadeProto,
	}, false, "opt_facade.proto")

	for _, tr := range []optTier{tierFilesBeforeOpt, tierReadOnly, tierDescriptors} {
		buildTransWS := func(mainSrc string) (*Workspace, map[string][]byte, *descriptor.Set) {
			t.Helper()
			resFiles := map[string][]byte{
				"host.proto": hostProto,
				"main.proto": []byte(mainSrc),
			}
			editable := []string{"host.proto", "main.proto"}
			var ro []string
			var activeDesc *descriptor.Set
			switch tr {
			case tierFilesBeforeOpt:
				resFiles["opt_trans.proto"] = optTransProto
				resFiles["opt_facade.proto"] = optFacadeProto
				editable = append(editable, "opt_facade.proto", "opt_trans.proto")
			case tierReadOnly:
				resFiles["opt_trans.proto"] = optTransProto
				resFiles["opt_facade.proto"] = optFacadeProto
				ro = []string{"opt_facade.proto", "opt_trans.proto"}
			case tierDescriptors:
				activeDesc = optFacadeDesc
			}
			ws, wErr := New(Options{
				Resolver:               source.MustNewMap(resFiles),
				Files:                  editable,
				ReadOnlyFiles:          ro,
				Descriptors:            activeDesc,
				IncludeStandardImports: true,
			})
			if wErr != nil {
				t.Fatalf("%s New: %v", tierName(tr), wErr)
			}
			return ws, resFiles, activeDesc
		}

		mainAnyTrans := `edition = "2024";
package app;
import "host.proto";
import option "opt_facade.proto";
export message Use {
  option (acme.trans_custom_opt) = "ok";
  option (acme.any_box) = {
    [type.googleapis.com/acme.TransAny
  };
}
`
		wsAny, anyFiles, anyDesc := buildTransWS(mainAnyTrans)
		snapAny := wsAny.Snapshot()
		anyOff := strings.Index(mainAnyTrans, "[type.googleapis.com/acme.TransAny") + len("[type.googleapis.com/acme.TransAny")
		anyItems, err := snapAny.Completions("main.proto", anyOff)
		if err != nil {
			t.Fatal(err)
		}
		var chosenAny *CompletionItem
		for i := range anyItems {
			if anyItems[i].Label == "[type.googleapis.com/acme.TransAnyPayload]" && anyItems[i].ImportPath == "opt_trans.proto" {
				chosenAny = &anyItems[i]
				break
			}
		}
		if chosenAny == nil {
			t.Fatalf("%s missing promoted Any payload from opt_trans.proto: %+v", tierName(tr), anyItems)
		}
		impEdit, already, okImp, pErr := snapAny.PlanImportEdit("main.proto", "opt_trans.proto")
		if pErr != nil || !okImp || already {
			t.Fatalf("%s PlanImportEdit(opt_trans.proto): (%+v, %v, %v, %v)", tierName(tr), impEdit, already, okImp, pErr)
		}
		splicedAny, aErr := ApplyEdits([]byte(mainAnyTrans), []TextEdit{
			{Span: chosenAny.ReplaceSpan, NewText: chosenAny.InsertText + "{ tag: \"v\" }"},
			impEdit,
		})
		if aErr != nil {
			t.Fatal(aErr)
		}
		compileFiles := make(map[string][]byte, len(anyFiles))
		for k, v := range anyFiles {
			compileFiles[k] = v
		}
		compileFiles["main.proto"] = splicedAny
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileFiles),
			Descriptors:            anyDesc,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s spliced promoted Any payload failed Compile: %v\n%s", tierName(tr), cErr, string(splicedAny))
		}

		mainMsetTrans := `edition = "2024";
package app;
import "host.proto";
import option "opt_facade.proto";
export message Use {
  option (acme.mset_box) = { [acme.TransMsetPayload]: { tag: "m" } };
}
`
		wsMset, msetFiles, msetDesc := buildTransWS(mainMsetTrans)
		snapMset := wsMset.Snapshot()
		msetImps, err := snapMset.SuggestedImports("main.proto", strings.Index(mainMsetTrans, "TransMsetPayload")+2)
		if err != nil || !slices.Equal(msetImps, []string{"opt_trans.proto"}) {
			t.Fatalf("%s SuggestedImports(TransMsetPayload) = (%v, %v), want [opt_trans.proto]", tierName(tr), msetImps, err)
		}
		impEditM, alreadyM, okImpM, pErr := snapMset.PlanImportEdit("main.proto", "opt_trans.proto")
		if pErr != nil || !okImpM || alreadyM {
			t.Fatalf("%s PlanImportEdit(opt_trans.proto) for MessageSet: (%+v, %v, %v, %v)", tierName(tr), impEditM, alreadyM, okImpM, pErr)
		}
		splicedMset, aErr := ApplyEdits([]byte(mainMsetTrans), []TextEdit{impEditM})
		if aErr != nil {
			t.Fatal(aErr)
		}
		compileMset := make(map[string][]byte, len(msetFiles))
		for k, v := range msetFiles {
			compileMset[k] = v
		}
		compileMset["main.proto"] = splicedMset
		if _, cErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               source.MustNewMap(compileMset),
			Descriptors:            msetDesc,
			IncludeStandardImports: true,
		}); cErr != nil {
			t.Fatalf("%s spliced promoted MessageSet payload failed Compile: %v\n%s", tierName(tr), cErr, string(splicedMset))
		}
	}

	// 3. `map<string, int32> foo = 1; export message FooEntry {}` (rejected in Any completions & SuggestedImports)
	// vs `export message FooEntry {}; map<string, int32> foo = 1;` (accepted)
	// vs `int32 foo = 1; map<string, int32> foo = 2; export message FooEntry {}` (accepted)
	// across imported and unimported `Options.Files` and `ReadOnlyFiles`.
	anyMapFirst := []byte(`edition = "2024";
package acme;
export message Box {
  map<string, int32> foo = 1;
  export message FooEntry {}
  export message CleanAnySibling {}
}
`)
	anyAuthoredFirst := []byte(`edition = "2024";
package acme;
export message Box {
  export message FooEntry {}
  map<string, int32> foo = 1;
}
`)
	anyDupFieldNoMap := []byte(`edition = "2024";
package acme;
export message Box {
  int32 foo = 1;
  map<string, int32> foo = 2;
  export message FooEntry {}
}
`)

	for _, mode := range []struct {
		name     string
		readOnly bool
		imported bool
	}{
		{"files_imported", false, true},
		{"files_unimported", false, false},
		{"readonly_imported", true, true},
		{"readonly_unimported", true, false},
	} {
		checkAnyMapCase := func(depName string, depSrc []byte, wantAccepted bool) {
			t.Helper()
			impLine := ""
			if mode.imported {
				impLine = "import \"" + depName + "\";\n"
			}
			mainSrc := "edition = \"2024\";\npackage app;\nimport \"host.proto\";\n" + impLine +
				"export message Use {\n  option (acme.any_box) = {\n    [type.googleapis.com/acme.Box.\n  };\n}\n"
			editable := []string{"host.proto", "main.proto"}
			var ro []string
			if mode.readOnly {
				ro = []string{depName}
			} else {
				editable = []string{depName, "host.proto", "main.proto"}
			}
			ws, wErr := New(Options{
				Resolver: source.MustNewMap(map[string][]byte{
					"host.proto": hostProto,
					depName:      depSrc,
					"main.proto": []byte(mainSrc),
				}),
				Files:                  editable,
				ReadOnlyFiles:          ro,
				IncludeStandardImports: true,
			})
			if wErr != nil {
				t.Fatal(wErr)
			}
			off := strings.Index(mainSrc, "[type.googleapis.com/acme.Box.") + len("[type.googleapis.com/acme.Box.")
			items, cErr := ws.Snapshot().Completions("main.proto", off)
			if cErr != nil {
				t.Fatal(cErr)
			}
			labels := collectOptionLabels(items)
			gotFoo := slices.Contains(labels, "[type.googleapis.com/acme.Box.FooEntry]")
			if gotFoo != wantAccepted {
				t.Fatalf("%s/%s Any Completions has FooEntry = %v, want %v (labels=%v)", mode.name, depName, gotFoo, wantAccepted, labels)
			}
			if !wantAccepted && !slices.Contains(labels, "[type.googleapis.com/acme.Box.CleanAnySibling]") {
				t.Fatalf("%s/%s Any Completions missing CleanAnySibling in %v", mode.name, depName, labels)
			}

			if !mode.imported {
				sugSrc := "edition = \"2024\";\npackage app;\nimport \"host.proto\";\nexport message Use {\n  option (acme.any_box) = { [type.googleapis.com/acme.Box.FooEntry]: {} };\n}\n"
				wsSug, sErr := New(Options{
					Resolver: source.MustNewMap(map[string][]byte{
						"host.proto": hostProto,
						depName:      depSrc,
						"main.proto": []byte(sugSrc),
					}),
					Files:                  editable,
					ReadOnlyFiles:          ro,
					IncludeStandardImports: true,
				})
				if sErr != nil {
					t.Fatal(sErr)
				}
				imps, sErr := wsSug.Snapshot().SuggestedImports("main.proto", strings.Index(sugSrc, "FooEntry")+2)
				if sErr != nil {
					t.Fatal(sErr)
				}
				var wantImps []string
				if wantAccepted {
					wantImps = []string{depName}
				}
				if !slices.Equal(imps, wantImps) {
					t.Fatalf("%s/%s Any SuggestedImports(FooEntry) = %v, want %v", mode.name, depName, imps, wantImps)
				}
			}
		}

		checkAnyMapCase("any_map_first.proto", anyMapFirst, false)
		checkAnyMapCase("any_authored_first.proto", anyAuthoredFirst, true)
		checkAnyMapCase("any_dup_field.proto", anyDupFieldNoMap, true)
	}
}
