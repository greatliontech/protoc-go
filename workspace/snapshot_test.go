package workspace

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/proto"
	"pgregory.net/rapid"
)

func TestSnapshotOverlaysFirewallHitsImmutabilityAndConcurrency(t *testing.T) {
	t.Parallel()

	baseFiles := map[string][]byte{
		"dep/base.proto": []byte(`edition = "2024";
package acme.dep;

export message Base {
  string id = 1;
}
`),
		"app/service.proto": []byte(`edition = "2024";
package acme.app;

import "dep/base.proto";
import "google/protobuf/timestamp.proto";

export message Record {
  acme.dep.Base base = 1;
  google.protobuf.Timestamp created_at = 2;
}
`),
		"app/unrelated.proto": []byte(`edition = "2024";
package acme.other;

export message Island {
  int32 count = 1;
}
`),
		"ro/vendor.proto": []byte(`syntax = "proto3";
package vendor;
message External { string name = 1; }
`),
		"vendor/unlisted.proto": []byte(`syntax = "proto3";
package vendor.unlisted;
message HiddenDep { int32 code = 1; }
`),
	}

	// Conflicting Files + ReadOnlyFiles or WKT in Files must fail closed with ErrReadOnly.
	if _, err := New(Options{
		Resolver:      source.MustNewMap(baseFiles),
		Files:         []string{"ro/vendor.proto"},
		ReadOnlyFiles: []string{"ro/vendor.proto"},
	}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on overlapping Files/ReadOnlyFiles, got %v", err)
	}
	if _, err := New(Options{
		Resolver:               source.MustNewMap(baseFiles),
		Files:                  []string{"google/protobuf/timestamp.proto"},
		IncludeStandardImports: true,
	}); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on WKT in Files, got %v", err)
	}

	opts := DefaultOptions()
	opts.Resolver = source.MustNewMap(baseFiles)
	opts.Files = []string{"dep/base.proto", "app/service.proto", "app/unrelated.proto"}
	opts.ReadOnlyFiles = []string{"ro/vendor.proto"}

	ws, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s0 := ws.Snapshot()

	// Initial compile of app/service.proto (without SourceCodeInfo -> pure structural firewall!).
	r0, err := s0.Compile([]string{"app/service.proto"}, CompileOptions{
		IncludeImports:      false,
		IncludeSourceInfo:   false,
		RetainSourceOptions: true,
	})
	if err != nil {
		t.Fatalf("s0.Compile: %v", err)
	}
	statsAfterR0 := ws.Stats()
	if statsAfterR0.LinkMisses != 1 {
		t.Fatalf("expected 1 LinkMiss after cold compile, got %+v", statsAfterR0)
	}

	// 1. Trivia/comment/empty-semicolon edit in `dep/base.proto` MUST NOT invalidate
	// downstream importer `app/service.proto` (LinkHits increments, LinkMisses stays 1!).
	s1, err := s0.Update("dep/base.proto", []byte(`// Added header doc comment!

edition = "2024";
package acme.dep;

// Leading doc on Base
export message Base {
  ; // empty decl inside body
  string   id   =   1 ; // reformatted spacing & trailing comment
}
`))
	if err != nil {
		t.Fatalf("s0.Update(dep/base.proto): %v", err)
	}
	r1, err := s1.Compile([]string{"app/service.proto"}, CompileOptions{
		IncludeImports:      false,
		IncludeSourceInfo:   false,
		RetainSourceOptions: true,
	})
	if err != nil {
		t.Fatalf("s1.Compile: %v", err)
	}
	statsAfterR1 := ws.Stats()
	if statsAfterR1.LinkHits != 1 || statsAfterR1.LinkMisses != 1 {
		t.Fatalf("expected FileSummary firewall LinkHit (hits=1, misses=1), got %+v", statsAfterR1)
	}
	if !proto.Equal(r0.DescriptorSet(), r1.DescriptorSet()) {
		t.Fatalf("expected identical DescriptorSets across trivia edit")
	}
	// Even with IncludeSourceInfo: true and IncludeImports: false, `app/service.proto`'s
	// own bytes didn't change while `dep/base.proto`'s FileSummary is identical!
	r1SCI, err := s1.Compile([]string{"app/service.proto"}, CompileOptions{
		IncludeImports:      false,
		IncludeSourceInfo:   true,
		RetainSourceOptions: true,
	})
	if err != nil {
		t.Fatalf("s1.Compile(SCI): %v", err)
	}
	s2, err := s1.Update("dep/base.proto", []byte(`/* Another comment shift */
edition = "2024";
package acme.dep;
export message Base { string id = 1; }
`))
	if err != nil {
		t.Fatalf("s1.Update: %v", err)
	}
	r2SCI, err := s2.Compile([]string{"app/service.proto"}, CompileOptions{
		IncludeImports:      false,
		IncludeSourceInfo:   true,
		RetainSourceOptions: true,
	})
	if err != nil {
		t.Fatalf("s2.Compile(SCI): %v", err)
	}
	if ws.Stats().LinkHits < 2 {
		t.Fatalf("expected LinkHit on IncludeSourceInfo=true when only dependency comments changed, got %+v", ws.Stats())
	}
	if !proto.Equal(r1SCI.DescriptorSet(), r2SCI.DescriptorSet()) {
		t.Fatalf("expected identical SourceCodeInfo on unchanged importer app/service.proto")
	}
	// Verify SourceProto/RuntimeProto on imported dep/base.proto after an
	// IncludeImports:false, IncludeSourceInfo:true firewall hit match cold compile!
	coldS2, err := compile.Compile([]string{"dep/base.proto"}, compile.Options{
		Resolver:               s2.Resolver(),
		IncludeStandardImports: true,
		IncludeImports:         false,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("coldS2.Compile: %v", err)
	}
	coldBaseCF, _ := coldS2.FileByPath("dep/base.proto")
	if !proto.Equal(r2SCI.SourceProto("dep/base.proto"), coldBaseCF.SourceProto()) {
		t.Fatalf("r2SCI.SourceProto(dep/base.proto) stale after firewall hit:\ngot:  %v\nwant: %v",
			r2SCI.SourceProto("dep/base.proto"), coldBaseCF.SourceProto())
	}
	if !proto.Equal(r2SCI.RuntimeProto("dep/base.proto"), coldBaseCF.RuntimeProto()) {
		t.Fatalf("r2SCI.RuntimeProto(dep/base.proto) stale after firewall hit")
	}
	r2BaseDF, ok := r2SCI.FileDescriptor("dep/base.proto")
	if !ok {
		t.Fatalf("r2SCI.FileDescriptor(dep/base.proto) missing")
	}
	coldBaseDF, _ := coldS2.Set().FileByPath("dep/base.proto")
	if !proto.Equal(r2BaseDF.ToSourceProto(), coldBaseDF.ToSourceProto()) {
		t.Fatalf("r2SCI.FileDescriptor(dep/base.proto) SourceLocations stale after firewall hit:\ngot:  %v\nwant: %v",
			r2BaseDF.ToSourceProto(), coldBaseDF.ToSourceProto())
	}
	setBaseDF, ok := r2SCI.Set().FileByPath("dep/base.proto")
	if !ok || !proto.Equal(setBaseDF.ToSourceProto(), coldBaseDF.ToSourceProto()) {
		t.Fatalf("r2SCI.Set().FileByPath(dep/base.proto) stale after firewall hit")
	}

	// Also verify StrictUnusedImports:true with Partial:false does NOT prevent
	// fresh SourceProto/RuntimeProto/FileDescriptor on an imported file that itself
	// contains an unused import!
	strictWS, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"unused.proto": []byte("syntax = \"proto3\";\npackage u;\nmessage Unused {}\n"),
			"dep.proto":    []byte("// comment v1\nsyntax = \"proto3\";\npackage d;\nimport \"unused.proto\";\nmessage Dep { int32 x = 1; }\n"),
			"entry.proto":  []byte("syntax = \"proto3\";\npackage e;\nimport \"dep.proto\";\nmessage Entry { d.Dep dep = 1; }\n"),
		}),
		Files:                  []string{"entry.proto", "dep.proto", "unused.proto"},
		IncludeStandardImports: true,
		StrictUnusedImports:    true,
	})
	if err != nil {
		t.Fatalf("New(strictWS): %v", err)
	}
	st0 := strictWS.Snapshot()
	if _, err := st0.Compile([]string{"entry.proto"}, CompileOptions{
		IncludeImports:      false,
		IncludeSourceInfo:   true,
		RetainSourceOptions: true,
	}); err != nil {
		t.Fatalf("st0.Compile: %v", err)
	}
	st1, err := st0.Update("dep.proto", []byte("// comment v2\n// shifted line\nsyntax = \"proto3\";\npackage d;\nimport \"unused.proto\";\nmessage Dep { int32 x = 1; }\n"))
	if err != nil {
		t.Fatalf("st0.Update: %v", err)
	}
	stRes1, err := st1.Compile([]string{"entry.proto"}, CompileOptions{
		IncludeImports:      false,
		IncludeSourceInfo:   true,
		RetainSourceOptions: true,
	})
	if err != nil {
		t.Fatalf("st1.Compile: %v", err)
	}
	coldStrict, err := compile.Compile([]string{"entry.proto"}, compile.Options{
		Resolver:               st1.Resolver(),
		IncludeStandardImports: true,
		IncludeImports:         false,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
		StrictUnusedImports:    true,
	})
	if err != nil {
		t.Fatalf("coldStrict.Compile: %v", err)
	}
	coldDepCF, _ := coldStrict.FileByPath("dep.proto")
	if !proto.Equal(stRes1.SourceProto("dep.proto"), coldDepCF.SourceProto()) {
		t.Fatalf("StrictUnusedImports SourceProto(dep.proto) stale after firewall hit")
	}

	// 2. Body edit in unrelated file `app/unrelated.proto` MUST NOT invalidate `app/service.proto`!
	missesBeforeUnrelated := ws.Stats().LinkMisses
	s3, err := s2.Update("app/unrelated.proto", []byte(`edition = "2024";
package acme.other;
export message Island {
  int32 count = 1;
  string extra_field = 2;
}
`))
	if err != nil {
		t.Fatalf("s2.Update(unrelated): %v", err)
	}
	if _, err := s3.Compile([]string{"app/service.proto"}, CompileOptions{
		IncludeImports:      false,
		IncludeSourceInfo:   true,
		RetainSourceOptions: true,
	}); err != nil {
		t.Fatalf("s3.Compile: %v", err)
	}
	if ws.Stats().LinkMisses != missesBeforeUnrelated {
		t.Fatalf("unrelated file edit invalidated app/service.proto: misses %d -> %d", missesBeforeUnrelated, ws.Stats().LinkMisses)
	}

	// 3. Create / Delete / Close / ReadOnly boundary enforcement & prior-snapshot immutability!
	if _, err := s3.Create("app/service.proto", []byte("syntax = \"proto3\";")); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("Create existing file: got %v, want ErrAlreadyExists", err)
	}
	if _, err := s3.Update("app/nonexistent.proto", []byte("syntax = \"proto3\";")); !errors.Is(err, source.ErrNotFound) {
		t.Fatalf("Update missing file: got %v, want ErrNotFound", err)
	}
	if _, err := s3.Open("ro/vendor.proto", []byte("syntax = \"proto3\";")); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Open read-only file: got %v, want ErrReadOnly", err)
	}
	if _, err := s3.Delete("google/protobuf/timestamp.proto"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Delete WKT: got %v, want ErrReadOnly", err)
	}

	s4, err := s3.Create("app/created.proto", []byte("syntax = \"proto3\";\npackage acme.app;\nmessage Created { int32 id = 1; }\n"))
	if err != nil {
		t.Fatalf("Create(app/created.proto): %v", err)
	}
	if s3.Exists("app/created.proto") || !s4.Exists("app/created.proto") {
		t.Fatalf("snapshot immutability violated across Create")
	}
	s5, err := s4.Delete("app/unrelated.proto")
	if err != nil {
		t.Fatalf("Delete(app/unrelated.proto): %v", err)
	}
	if !s4.Exists("app/unrelated.proto") || s5.Exists("app/unrelated.proto") {
		t.Fatalf("snapshot immutability violated across Delete")
	}
	s6, err := s5.Close("app/unrelated.proto")
	if err != nil {
		t.Fatalf("Close(app/unrelated.proto): %v", err)
	}
	if !s6.Exists("app/unrelated.proto") {
		t.Fatalf("Close should restore base file app/unrelated.proto")
	}

	// Unlisted baseResolver dependency ("vendor/unlisted.proto") must remain read-only
	// unless explicitly Opened, and Close must revert it out of Files() back to read-only!
	if !s0.IsReadOnly("vendor/unlisted.proto") {
		t.Fatalf("expected unlisted baseResolver file to be read-only in s0")
	}
	if _, err := s0.Update("vendor/unlisted.proto", []byte("syntax = \"proto3\";")); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Update unlisted baseResolver file: got %v, want ErrReadOnly", err)
	}
	if _, err := s0.Delete("vendor/unlisted.proto"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Delete unlisted baseResolver file: got %v, want ErrReadOnly", err)
	}
	sUnlistedOpen, err := s0.Open("vendor/unlisted.proto", []byte("syntax = \"proto3\";\npackage vendor.unlisted;\nmessage HiddenDep { int32 code = 2; }\n"))
	if err != nil {
		t.Fatalf("Open unlisted baseResolver file: %v", err)
	}
	if sUnlistedOpen.IsReadOnly("vendor/unlisted.proto") {
		t.Fatalf("Opened unlisted file should be editable while open")
	}
	sUnlistedClosed, err := sUnlistedOpen.Close("vendor/unlisted.proto")
	if err != nil {
		t.Fatalf("Close unlisted file: %v", err)
	}
	if slices.Contains(sUnlistedClosed.Files(), "vendor/unlisted.proto") || !sUnlistedClosed.IsReadOnly("vendor/unlisted.proto") {
		t.Fatalf("Close promoted unlisted baseResolver file into editable Files(): files=%v, ro=%v",
			sUnlistedClosed.Files(), sUnlistedClosed.IsReadOnly("vendor/unlisted.proto"))
	}

	// 4. Concurrency-safety stress test across shared Workspace caches and all
	// read-only language-intelligence queries!
	origRefs := r0.Symbols().ReferencedSymbols("app/service.proto")
	snapshots := []*Snapshot{s0, s1, s2, s3, s4, s5, s6}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for iter := range 12 {
				snap := snapshots[(id+iter)%len(snapshots)]
				if _, cErr := snap.Compile([]string{"app/service.proto"}, DefaultCompileOptions()); cErr != nil {
					t.Errorf("concurrent Compile failed: %v", cErr)
				}
				if _, dErr := snap.WorkspaceDiagnostics(); dErr != nil {
					t.Errorf("concurrent WorkspaceDiagnostics failed: %v", dErr)
				}
				if _, lErr := snap.Locate("app/service.proto", 120); lErr != nil {
					t.Errorf("concurrent Locate failed: %v", lErr)
				}
				if _, rErr := snap.References("dep/base.proto", 55, true); rErr != nil {
					t.Errorf("concurrent References failed: %v", rErr)
				}
				if _, hErr := snap.Hover("app/service.proto", 120); hErr != nil {
					t.Errorf("concurrent Hover failed: %v", hErr)
				}
				if _, cmErr := snap.Completions("app/service.proto", 120); cmErr != nil {
					t.Errorf("concurrent Completions failed: %v", cmErr)
				}
				if _, stErr := snap.SemanticTokens("app/service.proto"); stErr != nil {
					t.Errorf("concurrent SemanticTokens failed: %v", stErr)
				}
				if _, rnErr := snap.Rename("dep/base.proto", 55, "BaseRenamed"); rnErr != nil {
					// Rename may either succeed or fail depending on offset; ensure no data race!
					_ = rnErr
				}
			}
		}(g)
	}
	wg.Wait()
	if !slices.Equal(origRefs, r0.Symbols().ReferencedSymbols("app/service.proto")) {
		t.Fatalf("read-only queries mutated cached SymbolTable.ReferencedSymbols!")
	}
}

func TestSnapshotIncrementalVsColdBatchStateMachineRapid(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		initFiles := map[string][]byte{
			"base.proto": []byte(`edition = "2024";
package acme.v1;
export enum State {
  STATE_UNSPECIFIED = 0;
  STATE_READY = 1;
}
export message BaseItem {
  string id = 1;
  State state = 2;
}
`),
			"consumer.proto": []byte(`edition = "2024";
package acme.v1;
import "base.proto";
export message Envelope {
  BaseItem item = 1;
}
`),
		}

		opts := DefaultOptions()
		opts.Resolver = source.MustNewMap(initFiles)
		opts.Files = []string{"base.proto", "consumer.proto"}

		ws, err := New(opts)
		if err != nil {
			rt.Fatalf("New: %v", err)
		}

		// Maintain an independent ground-truth map of virtual file contents!
		model := map[string][]byte{
			"base.proto":     slices.Clone(initFiles["base.proto"]),
			"consumer.proto": slices.Clone(initFiles["consumer.proto"]),
		}
		curSnap := ws.Snapshot()

		type recordedHistory struct {
			snap      *Snapshot
			modelCopy map[string][]byte
		}
		history := []recordedHistory{{
			snap: curSnap,
			modelCopy: map[string][]byte{
				"base.proto":     slices.Clone(model["base.proto"]),
				"consumer.proto": slices.Clone(model["consumer.proto"]),
			},
		}}

		steps := rapid.IntRange(4, 12).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("op_%d", step))
			switch op {
			case 0:
				// Trivia / comment / whitespace mutation on base.proto!
				comment := rapid.SampledFrom([]string{
					"// comment A\n",
					"/* multi\n   line */\n\n",
					"// single line\n",
				}).Draw(rt, fmt.Sprintf("trivia_%d", step))
				nextSrc := append([]byte(comment), model["base.proto"]...)
				nextSnap, uErr := curSnap.Open("base.proto", nextSrc)
				if uErr != nil {
					rt.Fatalf("Open(base.proto): %v", uErr)
				}
				curSnap = nextSnap
				model["base.proto"] = nextSrc

			case 1:
				// Structural mutation on base.proto (adding/changing fields & features)!
				extraField := rapid.SampledFrom([]string{
					"",
					"  int32 version = 3;\n",
					"  string label = 3 [features.utf8_validation = NONE];\n",
				}).Draw(rt, fmt.Sprintf("base_field_%d", step))
				nextSrc := []byte("edition = \"2024\";\npackage acme.v1;\nexport enum State {\n  STATE_UNSPECIFIED = 0;\n  STATE_READY = 1;\n}\nexport message BaseItem {\n  string id = 1;\n  State state = 2;\n" + extraField + "}\n")
				nextSnap, uErr := curSnap.Open("base.proto", nextSrc)
				if uErr != nil {
					rt.Fatalf("Open(base.proto): %v", uErr)
				}
				curSnap = nextSnap
				model["base.proto"] = nextSrc

			case 2:
				// Valid or broken/erroneous mutation on consumer.proto!
				variant := rapid.SampledFrom([]string{
					"edition = \"2024\";\npackage acme.v1;\nimport \"base.proto\";\nexport message Envelope {\n  BaseItem item = 1;\n  string note = 2;\n}\n",
					"// shifted header\n\nedition = \"2024\";\npackage acme.v1;\nimport \"base.proto\";\nexport message Envelope {\n  BaseItem item = 1;\n}\n",
					"edition = \"2024\";\npackage acme.v1;\nimport \"base.proto\";\nexport message Envelope {\n  MissingType broken = 1;\n}\n",
					"edition = \"2024\";\npackage acme.v1;\nimport \"base.proto\";\nexport message Envelope {\n  BaseItem item = 1;\n  int32 dup = 1;\n}\n",
				}).Draw(rt, fmt.Sprintf("cons_var_%d", step))
				nextSnap, uErr := curSnap.Open("consumer.proto", []byte(variant))
				if uErr != nil {
					rt.Fatalf("Open(consumer.proto): %v", uErr)
				}
				curSnap = nextSnap
				model["consumer.proto"] = []byte(variant)

			case 3:
				// Create or update optional third file `extra.proto`!
				extraSrc := []byte(fmt.Sprintf("syntax = \"proto3\";\npackage extra;\nmessage Box { int32 v = %d; }\n", step+1))
				var nextSnap *Snapshot
				var cErr error
				if _, exists := model["extra.proto"]; exists {
					nextSnap, cErr = curSnap.Update("extra.proto", extraSrc)
				} else {
					nextSnap, cErr = curSnap.Create("extra.proto", extraSrc)
				}
				if cErr != nil {
					rt.Fatalf("Create/Update(extra.proto): %v", cErr)
				}
				curSnap = nextSnap
				model["extra.proto"] = extraSrc

			case 4:
				// Delete `extra.proto` if present!
				if _, exists := model["extra.proto"]; exists {
					nextSnap, dErr := curSnap.Delete("extra.proto")
					if dErr != nil {
						rt.Fatalf("Delete(extra.proto): %v", dErr)
					}
					curSnap = nextSnap
					delete(model, "extra.proto")
				}

			case 5:
				// Close `base.proto` overlay, reverting to initial Resolver bytes!
				nextSnap, clErr := curSnap.Close("base.proto")
				if clErr != nil {
					rt.Fatalf("Close(base.proto): %v", clErr)
				}
				curSnap = nextSnap
				model["base.proto"] = slices.Clone(initFiles["base.proto"])
			}

			snapCopy := make(map[string][]byte, len(model))
			for k, v := range model {
				snapCopy[k] = slices.Clone(v)
			}
			history = append(history, recordedHistory{snap: curSnap, modelCopy: snapCopy})

			incImports := rapid.Bool().Draw(rt, fmt.Sprintf("inc_imp_%d", step))
			incSCI := rapid.Bool().Draw(rt, fmt.Sprintf("inc_sci_%d", step))
			retain := rapid.Bool().Draw(rt, fmt.Sprintf("retain_%d", step))
			partial := rapid.Bool().Draw(rt, fmt.Sprintf("partial_%d", step))

			assertSnapshotMatchesColdBatch(rt, curSnap, model, []string{"consumer.proto"}, CompileOptions{
				IncludeImports:      incImports,
				IncludeSourceInfo:   incSCI,
				RetainSourceOptions: retain,
				Partial:             partial,
			})
		}

		// Verify earlier immutable snapshots in history still match their exact historical models!
		first := history[0]
		assertSnapshotMatchesColdBatch(rt, first.snap, first.modelCopy, []string{"consumer.proto"}, CompileOptions{
			IncludeImports:      true,
			IncludeSourceInfo:   true,
			RetainSourceOptions: true,
			Partial:             true,
		})
	})
}

func assertSnapshotMatchesColdBatch(
	rt *rapid.T,
	snap *Snapshot,
	model map[string][]byte,
	entries []string,
	opts CompileOptions,
) {
	gotRes, gotErr := snap.Compile(entries, opts)
	wantRes, wantErr := compile.Compile(entries, compile.Options{
		Resolver:               source.MustNewMap(model),
		IncludeStandardImports: true,
		IncludeImports:         opts.IncludeImports,
		IncludeSourceInfo:      opts.IncludeSourceInfo,
		RetainSourceOptions:    opts.RetainSourceOptions,
		Partial:                opts.Partial,
	})

	if (gotErr == nil) != (wantErr == nil) {
		rt.Fatalf("error presence mismatch: incremental=%v, cold=%v", gotErr, wantErr)
	}
	if gotErr != nil && wantErr != nil && gotErr.Error() != wantErr.Error() {
		rt.Fatalf("formatted error mismatch:\nincremental: %s\ncold:        %s", gotErr.Error(), wantErr.Error())
	}
	if gotErr != nil {
		return
	}

	if !proto.Equal(gotRes.DescriptorSet(), wantRes.DescriptorSet()) {
		rt.Fatalf("DescriptorSet mismatch:\nincremental: %v\ncold:        %v", gotRes.DescriptorSet(), wantRes.DescriptorSet())
	}

	gotDiags := gotRes.Diagnostics()
	wantDiags := wantRes.Diagnostics()
	if !slices.EqualFunc(gotDiags, wantDiags, equalDiagExact) {
		rt.Fatalf("Diagnostics mismatch:\nincremental: %v\ncold:        %v", gotDiags, wantDiags)
	}

	// Verify resolved FeatureSets match bit-for-bit across all compiled files and messages!
	for _, wf := range wantRes.Set().Files() {
		gf, ok := gotRes.FileDescriptor(wf.Path())
		if !ok {
			rt.Fatalf("missing FileDescriptor(%s) in incremental result", wf.Path())
		}
		if !proto.Equal(gf.ResolvedFeatures(), wf.ResolvedFeatures()) {
			rt.Fatalf("file ResolvedFeatures mismatch on %s", wf.Path())
		}
		for i := range wf.Messages().Len() {
			wm := wf.Messages().Get(i).(*descriptor.Message)
			gm := gf.Messages().Get(i).(*descriptor.Message)
			if !proto.Equal(gm.ResolvedFeatures(), wm.ResolvedFeatures()) {
				rt.Fatalf("message ResolvedFeatures mismatch on %s", wm.FullName())
			}
			for j := range wm.Fields().Len() {
				wfld := wm.Fields().Get(j).(*descriptor.Field)
				gfld := gm.Fields().Get(j).(*descriptor.Field)
				if !proto.Equal(gfld.ResolvedFeatures(), wfld.ResolvedFeatures()) {
					rt.Fatalf("field ResolvedFeatures mismatch on %s", wfld.FullName())
				}
			}
		}
	}
}

func equalDiagExact(a, b diag.Diagnostic) bool {
	return a.Severity == b.Severity &&
		a.Code == b.Code &&
		a.File == b.File &&
		a.Span == b.Span &&
		a.Message == b.Message &&
		slices.Equal(a.Labels, b.Labels)
}
