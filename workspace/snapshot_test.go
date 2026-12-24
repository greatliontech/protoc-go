package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"github.com/greatliontech/protoc-go/source"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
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

	// Verify Snapshot & CompileResult accessors (Workspace, Summary, LineIndex, Tree, Diagnostics).
	if s0.Workspace() != ws {
		t.Fatalf("s0.Workspace() != ws")
	}
	if sum, sErr := s0.Summary("app/service.proto"); sErr != nil || sum == nil || sum.Package() != "acme.app" {
		t.Fatalf("s0.Summary(app/service.proto) = (%v, %v)", sum, sErr)
	}
	if li, lErr := s0.LineIndex("app/service.proto"); lErr != nil || li == nil || li.LineCount() == 0 {
		t.Fatalf("s0.LineIndex(app/service.proto) = (%v, %v)", li, lErr)
	}
	if fileDiags, dErr := s0.Diagnostics("app/service.proto"); dErr != nil || len(fileDiags) != 0 {
		t.Fatalf("s0.Diagnostics(app/service.proto) = (%v, %v)", fileDiags, dErr)
	}
	if tr, ok := r0.Tree("app/service.proto"); !ok || tr == nil {
		t.Fatalf("r0.Tree(app/service.proto) = (%v, %v)", tr, ok)
	}
	if sum, ok := r0.Summary("app/service.proto"); !ok || sum == nil {
		t.Fatalf("r0.Summary(app/service.proto) = (%v, %v)", sum, ok)
	}
	if len(r0.Diagnostics()) != 0 {
		t.Fatalf("expected 0 diagnostics on r0, got %v", r0.Diagnostics())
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
					// Rename may either succeed or fail depending on offset. Ensure no data race!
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

func linkConsumerToBase(src string, syntax protogen.SyntaxLevel, base *protogen.GeneratedFile) []byte {
	pkgPos := strings.Index(src, "package ")
	if pkgPos >= 0 {
		if nl := strings.IndexByte(src[pkgPos:], '\n'); nl >= 0 {
			cut := pkgPos + nl + 1
			src = src[:cut] + "import \"base.proto\";\n" + src[cut:]
		}
	}
	if base != nil && base.Package != "" && len(base.Messages) > 0 {
		msgPos := strings.Index(src, "message ")
		if msgPos >= 0 {
			if brace := strings.IndexByte(src[msgPos:], '{'); brace >= 0 {
				afterBrace := msgPos + brace + 1
				if nl := strings.IndexByte(src[afterBrace:], '\n'); nl >= 0 {
					cut := afterBrace + nl + 1
					lbl := ""
					if syntax == protogen.Proto2 {
						lbl = "optional "
					}
					refLine := fmt.Sprintf("  %s.%s.%s base_link = 888;\n", lbl, base.Package, base.Messages[0].Name)
					src = src[:cut] + refLine + src[cut:]
				}
			}
		}
	}
	return []byte(src)
}

func TestSnapshotIncrementalVsColdBatchStateMachineRapid(t *testing.T) {
	t.Parallel()

	baseCfg := protogen.DefaultASTConfig()
	baseCfg.Path = "base.proto"
	baseCfg.AllowEmptyPackage = false
	baseCfg.ForceExportFirstTopMessage = true
	baseCfg.MinMessages = 1
	baseCfg.MaxMessages = 2
	baseCfg.MaxDepth = 1
	baseCfg.IncludeComments = true
	baseFileGen := protogen.FileASTGen(baseCfg)

	consumerCfg := protogen.DefaultASTConfig()
	consumerCfg.Path = "consumer.proto"
	consumerCfg.AllowEmptyPackage = false
	consumerCfg.AllowReserved = false
	consumerCfg.MinMessages = 1
	consumerCfg.MaxMessages = 2
	consumerCfg.MaxDepth = 1
	consumerCfg.IncludeComments = true
	consumerCleanGen := protogen.FileASTGen(consumerCfg)

	consumerDraftCfg := protogen.DefaultDraftConfig()
	consumerDraftCfg.MinFaults = 1
	consumerDraftCfg.MaxFaults = 2
	consumerDraftCfg.AST = consumerCfg
	consumerDraftCfg.AST.AllowStandaloneImports = false
	consumerDraftGen := protogen.SpliceDraftFaults(consumerDraftCfg)

	extraCfg := protogen.DefaultASTConfig()
	extraCfg.Path = "extra.proto"
	extraCfg.MinMessages = 1
	extraCfg.MaxMessages = 2
	extraCfg.MaxDepth = 1
	extraCfg.IncludeComments = true
	extraFileGen := protogen.FileASTGen(extraCfg)

	type consumerVariantKind uint8
	const (
		consumerVarClean consumerVariantKind = iota
		consumerVarDraft
		consumerVarSemanticErr
	)
	type consumerActionPlan struct {
		kind      consumerVariantKind
		cleanFile *protogen.GeneratedFile
		draftFile *protogen.DraftFile
		semErrSrc string
	}
	consumerPlanGen := rapid.OneOf(
		rapid.Custom(func(rt *rapid.T) consumerActionPlan {
			return consumerActionPlan{
				kind:      consumerVarClean,
				cleanFile: consumerCleanGen.Draw(rt, "clean_consumer"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) consumerActionPlan {
			return consumerActionPlan{
				kind:      consumerVarDraft,
				draftFile: consumerDraftGen.Draw(rt, "draft_consumer"),
			}
		}),
		rapid.Custom(func(rt *rapid.T) consumerActionPlan {
			sem := rapid.SampledFrom([]string{
				"edition = \"2024\";\npackage acme.v1;\nimport \"base.proto\";\nexport message Envelope {\n  MissingType broken = 1;\n}\n",
				"edition = \"2024\";\npackage acme.v1;\nimport \"base.proto\";\nexport message Envelope {\n  string first = 1;\n  int32 dup = 1;\n}\n",
			}).Draw(rt, "sem_err_consumer")
			return consumerActionPlan{
				kind:      consumerVarSemanticErr,
				semErrSrc: sem,
			}
		}),
	)

	triviaOpts := protogen.TriviaOptions{
		AllowBOM:                    true,
		AllowCRLF:                   true,
		AllowBlankLineExpansion:     true,
		AllowBlockCommentTightening: true,
	}

	rapid.Check(t, func(rt *rapid.T) {
		initBase := baseFileGen.Draw(rt, "init_base")
		initConsAST := consumerCleanGen.Draw(rt, "init_consumer")
		initConsumerBytes := linkConsumerToBase(initConsAST.Source, initConsAST.Syntax, initBase)

		initFiles := map[string][]byte{
			"base.proto":     []byte(initBase.Source),
			"consumer.proto": initConsumerBytes,
		}

		opts := DefaultOptions()
		opts.Resolver = source.MustNewMap(initFiles)
		opts.Files = []string{"base.proto", "consumer.proto"}

		ws, err := New(opts)
		if err != nil {
			rt.Fatalf("New: %v", err)
		}

		curBase := initBase
		model := map[string][]byte{
			"base.proto":     slices.Clone(initFiles["base.proto"]),
			"consumer.proto": slices.Clone(initFiles["consumer.proto"]),
		}
		activeFiles := []string{"base.proto", "consumer.proto"}
		curSnap := ws.Snapshot()

		initSnap := curSnap
		initModelCopy := map[string][]byte{
			"base.proto":     slices.Clone(model["base.proto"]),
			"consumer.proto": slices.Clone(model["consumer.proto"]),
		}
		initActiveCopy := slices.Clone(activeFiles)

		addActive := func(p string) {
			if !slices.Contains(activeFiles, p) {
				activeFiles = append(activeFiles, p)
				slices.Sort(activeFiles)
			}
		}
		removeActive := func(p string) {
			activeFiles = slices.DeleteFunc(activeFiles, func(item string) bool {
				return item == p
			})
		}

		rec := new(protogen.ActionRecorder)
		protogen.RepeatActionsWithRecorder(rt, rec, func(checkT *rapid.T) {
			if !slices.Equal(curSnap.Files(), activeFiles) {
				checkT.Fatalf("Snapshot.Files() = %v, want %v\ntrace:\n%s",
					curSnap.Files(), activeFiles, rec.FormatTrace())
			}
		}, map[string]func(*rapid.T){
			"open_trivia": func(stepT *rapid.T) {
				targetFrac := protogen.FracGen().Draw(stepT, "trivia_target_frac")
				useUpdate := rapid.Bool().Draw(stepT, "use_update")
				banner := rapid.OneOf(rapid.Just(""), protogen.CommentGen()).Draw(stepT, "banner")

				target := activeFiles[protogen.ScaleFrac(targetFrac, len(activeFiles))]
				baseSrc := strings.TrimPrefix(string(model[target]), "\xEF\xBB\xBF")
				if banner != "" {
					baseSrc = banner + "\n" + baseSrc
				}
				perturbed := protogen.PerturbTrivia(stepT, baseSrc, triviaOpts)
				nextBytes := []byte(perturbed)
				rec.Annotatef("target=%s update=%v", target, useUpdate)

				prevUnit, prevUErr := curSnap.parsedUnit(target)
				if prevUErr != nil {
					stepT.Fatalf("parsedUnit(%s) before open_trivia: %v", target, prevUErr)
				}
				firewallOpts := CompileOptions{
					IncludeImports:      true,
					IncludeSourceInfo:   false,
					RetainSourceOptions: true,
					Partial:             true,
				}
				var preRes *CompileResult
				var preCErr error
				if !prevUnit.exactKey {
					preRes, preCErr = curSnap.Compile([]string{target}, firewallOpts)
				}

				var nextSnap *Snapshot
				var uErr error
				if useUpdate {
					nextSnap, uErr = curSnap.Update(target, nextBytes)
				} else {
					nextSnap, uErr = curSnap.Open(target, nextBytes)
				}
				if uErr != nil {
					stepT.Fatalf("open_trivia(%s): %v", target, uErr)
				}
				nextUnit, nextUErr := nextSnap.parsedUnit(target)
				if nextUErr != nil {
					stepT.Fatalf("parsedUnit(%s) after open_trivia: %v", target, nextUErr)
				}
				if !prevUnit.exactKey {
					if nextUnit.exactKey {
						stepT.Fatalf("open_trivia(%s) flipped exactKey true: diags=%v", target, nextUnit.tree.Diagnostics())
					}
					if nextUnit.summary.Fingerprint() != prevUnit.summary.Fingerprint() {
						stepT.Fatalf("open_trivia(%s) mutated FileSummary fingerprint", target)
					}
					if preCErr == nil && preRes != nil && len(preRes.Diagnostics()) == 0 {
						beforeStats := ws.Stats()
						if _, postCErr := nextSnap.Compile([]string{target}, firewallOpts); postCErr != nil {
							stepT.Fatalf("Compile(%s) after open_trivia: %v", target, postCErr)
						}
						afterStats := ws.Stats()
						if afterStats.LinkHits != beforeStats.LinkHits+1 || afterStats.LinkMisses != beforeStats.LinkMisses {
							stepT.Fatalf("open_trivia(%s) missed FileSummary firewall: before=%+v after=%+v",
								target, beforeStats, afterStats)
						}
					}
				}
				curSnap = nextSnap
				model[target] = nextBytes
				addActive(target)
			},

			"open_structural": func(stepT *rapid.T) {
				nextBase := baseFileGen.Draw(stepT, "next_base")
				nextBytes := []byte(nextBase.Source)
				rec.Annotatef("syntax=%s pkg=%s", nextBase.Syntax, nextBase.Package)

				nextSnap, uErr := curSnap.Open("base.proto", nextBytes)
				if uErr != nil {
					stepT.Fatalf("Open(base.proto): %v", uErr)
				}
				curSnap = nextSnap
				curBase = nextBase
				model["base.proto"] = nextBytes
				addActive("base.proto")
			},

			"open_consumer": func(stepT *rapid.T) {
				plan := consumerPlanGen.Draw(stepT, "consumer_plan")
				var nextBytes []byte
				switch plan.kind {
				case consumerVarClean:
					nextBytes = linkConsumerToBase(plan.cleanFile.Source, plan.cleanFile.Syntax, curBase)
					rec.Annotate("clean")
				case consumerVarDraft:
					nextBytes = linkConsumerToBase(plan.draftFile.BrokenSource, plan.draftFile.Clean.Syntax, curBase)
					rec.Annotate("draft")
				default:
					nextBytes = []byte(plan.semErrSrc)
					rec.Annotate("semantic_err")
				}
				nextSnap, uErr := curSnap.Open("consumer.proto", nextBytes)
				if uErr != nil {
					stepT.Fatalf("Open(consumer.proto): %v", uErr)
				}
				curSnap = nextSnap
				model["consumer.proto"] = nextBytes
				addActive("consumer.proto")
			},

			"create_or_update_extra": func(stepT *rapid.T) {
				extraAST := extraFileGen.Draw(stepT, "extra_ast")
				extraBytes := []byte(extraAST.Source)
				var nextSnap *Snapshot
				var cErr error
				if _, exists := model["extra.proto"]; exists {
					rec.Annotate("update_extra")
					nextSnap, cErr = curSnap.Update("extra.proto", extraBytes)
				} else {
					rec.Annotate("create_extra")
					nextSnap, cErr = curSnap.Create("extra.proto", extraBytes)
				}
				if cErr != nil {
					stepT.Fatalf("Create/Update(extra.proto): %v", cErr)
				}
				curSnap = nextSnap
				model["extra.proto"] = extraBytes
				addActive("extra.proto")
			},

			"delete_or_close": func(stepT *rapid.T) {
				op := rapid.SampledFrom([]string{"close_base", "delete_extra", "close_extra"}).Draw(stepT, "del_close_op")
				rec.Annotate(op)
				switch op {
				case "close_base":
					nextSnap, clErr := curSnap.Close("base.proto")
					if clErr != nil {
						stepT.Fatalf("Close(base.proto): %v", clErr)
					}
					curSnap = nextSnap
					curBase = initBase
					model["base.proto"] = slices.Clone(initFiles["base.proto"])
					addActive("base.proto")

				case "delete_extra":
					if _, exists := model["extra.proto"]; exists {
						nextSnap, dErr := curSnap.Delete("extra.proto")
						if dErr != nil {
							stepT.Fatalf("Delete(extra.proto): %v", dErr)
						}
						curSnap = nextSnap
						delete(model, "extra.proto")
						removeActive("extra.proto")
					} else {
						if _, dErr := curSnap.Delete("extra.proto"); !errors.Is(dErr, source.ErrNotFound) {
							stepT.Fatalf("Delete(absent extra.proto) = %v, want source.ErrNotFound", dErr)
						}
					}

				default:
					nextSnap, clErr := curSnap.Close("extra.proto")
					if clErr != nil {
						stepT.Fatalf("Close(extra.proto): %v", clErr)
					}
					curSnap = nextSnap
					delete(model, "extra.proto")
					removeActive("extra.proto")
				}
			},

			"verify_compile_and_intel": func(stepT *rapid.T) {
				compOpts := CompileOptions{
					IncludeImports:      rapid.Bool().Draw(stepT, "inc_imp"),
					IncludeSourceInfo:   rapid.Bool().Draw(stepT, "inc_sci"),
					RetainSourceOptions: rapid.Bool().Draw(stepT, "retain_opts"),
					Partial:             rapid.Bool().Draw(stepT, "partial"),
				}
				fileFrac := protogen.FracGen().Draw(stepT, "file_frac")
				offFrac := protogen.FracGen().Draw(stepT, "off_frac")
				rec.Annotatef("partial=%v sci=%v", compOpts.Partial, compOpts.IncludeSourceInfo)

				assertSnapshotMatchesColdBatch(stepT, curSnap, model, []string{"consumer.proto"}, compOpts)
				assertSnapshotIntelMatchesColdWorkspace(stepT, curSnap, model, activeFiles, fileFrac, offFrac)
			},
		})

		finalOpts := CompileOptions{
			IncludeImports:      rapid.Bool().Draw(rt, "final_inc_imp"),
			IncludeSourceInfo:   rapid.Bool().Draw(rt, "final_inc_sci"),
			RetainSourceOptions: rapid.Bool().Draw(rt, "final_retain"),
			Partial:             rapid.Bool().Draw(rt, "final_partial"),
		}
		finalFileFrac := protogen.FracGen().Draw(rt, "final_file_frac")
		finalOffFrac := protogen.FracGen().Draw(rt, "final_off_frac")

		assertSnapshotMatchesColdBatch(rt, curSnap, model, []string{"consumer.proto"}, finalOpts)
		assertSnapshotIntelMatchesColdWorkspace(rt, curSnap, model, activeFiles, finalFileFrac, finalOffFrac)

		// Verify the initial immutable Snapshot still matches its historical model after all transitions.
		assertSnapshotMatchesColdBatch(rt, initSnap, initModelCopy, []string{"consumer.proto"}, CompileOptions{
			IncludeImports:      true,
			IncludeSourceInfo:   true,
			RetainSourceOptions: true,
			Partial:             true,
		})
		assertSnapshotIntelMatchesColdWorkspace(rt, initSnap, initModelCopy, initActiveCopy, finalFileFrac, finalOffFrac)
	})
}

func assertSnapshotMatchesColdBatch(
	rt *rapid.T,
	snap *Snapshot,
	model map[string][]byte,
	entries []string,
	opts CompileOptions,
) {
	rt.Helper()
	gotRes, gotErr := snap.Compile(entries, opts)
	wantRes, wantErr := compile.Compile(entries, compile.Options{
		Resolver:               source.MustNewMap(model),
		IncludeStandardImports: true,
		IncludeImports:         opts.IncludeImports,
		IncludeSourceInfo:      opts.IncludeSourceInfo,
		RetainSourceOptions:    opts.RetainSourceOptions,
		Partial:                opts.Partial,
	})

	if (gotErr != nil) != (wantErr != nil) {
		rt.Fatalf("error presence mismatch: incremental=%v, cold=%v", gotErr, wantErr)
	}
	if gotErr != nil && wantErr != nil {
		var gotCompErr, wantCompErr *compile.Error
		if !errors.As(gotErr, &gotCompErr) || !errors.As(wantErr, &wantCompErr) {
			rt.Fatalf("expected *compile.Error from Compile, got incremental=%T (%v), cold=%T (%v)",
				gotErr, gotErr, wantErr, wantErr)
		}
		if !slices.EqualFunc(gotCompErr.Diagnostics(), wantCompErr.Diagnostics(), equalDiagExact) {
			rt.Fatalf("error diagnostics mismatch:\nincremental: %+v\ncold:        %+v",
				gotCompErr.Diagnostics(), wantCompErr.Diagnostics())
		}
		if gotErr.Error() != wantErr.Error() {
			rt.Fatalf("formatted error mismatch:\nincremental: %s\ncold:        %s", gotErr.Error(), wantErr.Error())
		}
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

	// Verify resolved FeatureSets match bit-for-bit across all compiled files and messages.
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

func assertSnapshotIntelMatchesColdWorkspace(
	rt *rapid.T,
	snap *Snapshot,
	model map[string][]byte,
	activeFiles []string,
	fileFrac uint16,
	offFrac uint16,
) {
	rt.Helper()

	coldOpts := DefaultOptions()
	coldOpts.Resolver = source.MustNewMap(model)
	coldOpts.Files = activeFiles
	coldWS, err := New(coldOpts)
	if err != nil {
		rt.Fatalf("cold New: %v", err)
	}
	coldSnap := coldWS.Snapshot()

	for _, p := range activeFiles {
		incDiags, incErr := snap.Diagnostics(p)
		coldDiags, coldErr := coldSnap.Diagnostics(p)
		if incErr != nil || coldErr != nil {
			rt.Fatalf("Diagnostics(%s) err: inc=%v cold=%v", p, incErr, coldErr)
		}
		if !slices.EqualFunc(incDiags, coldDiags, equalDiagExact) {
			rt.Fatalf("Diagnostics(%s) mismatch:\ninc:  %v\ncold: %v", p, incDiags, coldDiags)
		}

		incSyms, incSErr := snap.DocumentSymbols(p)
		coldSyms, coldSErr := coldSnap.DocumentSymbols(p)
		if incSErr != nil || coldSErr != nil {
			rt.Fatalf("DocumentSymbols(%s) err: inc=%v cold=%v", p, incSErr, coldSErr)
		}
		if !slices.EqualFunc(incSyms, coldSyms, equalDocSymbolExact) {
			rt.Fatalf("DocumentSymbols(%s) mismatch:\ninc:  %+v\ncold: %+v", p, incSyms, coldSyms)
		}
	}

	if len(activeFiles) == 0 {
		return
	}
	probeFile := activeFiles[protogen.ScaleFrac(fileFrac, len(activeFiles))]
	probeOff := protogen.ScaleFrac(offFrac, len(model[probeFile])+1)

	incLoc, incLErr := snap.Locate(probeFile, probeOff)
	coldLoc, coldLErr := coldSnap.Locate(probeFile, probeOff)
	if incLErr != nil || coldLErr != nil {
		rt.Fatalf("Locate(%s, %d) err: inc=%v cold=%v", probeFile, probeOff, incLErr, coldLErr)
	}
	if !equalCursorTarget(incLoc, coldLoc) {
		rt.Fatalf("Locate(%s, %d) mismatch:\ninc:  %+v (sym=%+v)\ncold: %+v (sym=%+v)",
			probeFile, probeOff, incLoc, incLoc.Symbol, coldLoc, coldLoc.Symbol)
	}

	incHov, incHErr := snap.Hover(probeFile, probeOff)
	coldHov, coldHErr := coldSnap.Hover(probeFile, probeOff)
	if incHErr != nil || coldHErr != nil {
		rt.Fatalf("Hover(%s, %d) err: inc=%v cold=%v", probeFile, probeOff, incHErr, coldHErr)
	}
	if (incHov == nil) != (coldHov == nil) {
		rt.Fatalf("Hover(%s, %d) presence mismatch: inc=%v cold=%v", probeFile, probeOff, incHov, coldHov)
	}
	if incHov != nil && (incHov.Span != coldHov.Span || incHov.Markdown() != coldHov.Markdown()) {
		rt.Fatalf("Hover(%s, %d) content mismatch:\ninc:  %s\ncold: %s",
			probeFile, probeOff, incHov.Markdown(), coldHov.Markdown())
	}

	incComp, incCErr := snap.Completions(probeFile, probeOff)
	coldComp, coldCErr := coldSnap.Completions(probeFile, probeOff)
	if incCErr != nil || coldCErr != nil {
		rt.Fatalf("Completions(%s, %d) err: inc=%v cold=%v", probeFile, probeOff, incCErr, coldCErr)
	}
	if !slices.Equal(incComp, coldComp) {
		rt.Fatalf("Completions(%s, %d) mismatch:\ninc:  %+v\ncold: %+v", probeFile, probeOff, incComp, coldComp)
	}
}

func equalDocSymbolExact(a, b DocumentSymbol) bool {
	return a.Name == b.Name &&
		a.Detail == b.Detail &&
		a.Kind == b.Kind &&
		a.Deprecated == b.Deprecated &&
		a.Span == b.Span &&
		a.SelectionSpan == b.SelectionSpan &&
		slices.EqualFunc(a.Children, b.Children, equalDocSymbolExact)
}

func equalCursorTarget(a, b *CursorTarget) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	if a.File != b.File ||
		a.Offset != b.Offset ||
		a.TokenSpan != b.TokenSpan ||
		a.RefSpan != b.RefSpan ||
		a.TokenText != b.TokenText ||
		a.Kind != b.Kind ||
		a.ImportPath != b.ImportPath ||
		a.PackageName != b.PackageName ||
		a.EnclosingScope != b.EnclosingScope {
		return false
	}
	if (a.Symbol == nil) != (b.Symbol == nil) {
		return false
	}
	if a.Symbol == nil {
		return true
	}
	return *a.Symbol == *b.Symbol
}

func equalDiagExact(a, b diag.Diagnostic) bool {
	return a.Severity == b.Severity &&
		a.Code == b.Code &&
		a.File == b.File &&
		a.Span == b.Span &&
		a.Message == b.Message &&
		slices.Equal(a.Labels, b.Labels)
}

func BenchmarkSnapshotTriviaEditCompile(b *testing.B) {
	depA := []byte("edition = \"2024\";\npackage acme.dep;\nexport message Shared { string id = 1; int64 version = 2; }\n")
	depB := []byte("// edited comment\nedition = \"2024\";\npackage acme.dep;\nexport message Shared { string id = 1; int64 version = 2; }\n")
	app := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nexport message Req { acme.dep.Shared shared = 1; }\nservice Api { rpc Call(Req) returns (Req); }\n")

	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": depA,
			"acme/app.proto": app,
		}),
		Files:                  []string{"acme/dep.proto", "acme/app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		b.Fatal(err)
	}
	s0 := ws.Snapshot()
	entries := []string{"acme/app.proto"}
	compOpts := DefaultCompileOptions()
	if _, err := s0.Compile(entries, compOpts); err != nil {
		b.Fatal(err)
	}

	cur := s0
	toggle := false
	b.ReportAllocs()
	for b.Loop() {
		nextBytes := depB
		if toggle {
			nextBytes = depA
		}
		toggle = !toggle
		nextSnap, err := cur.Update("acme/dep.proto", nextBytes)
		if err != nil {
			b.Fatal(err)
		}
		res, err := nextSnap.Compile(entries, compOpts)
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(res)
		cur = nextSnap
	}
}

func BenchmarkSnapshotHoverAndCompletions(b *testing.B) {
	dep := []byte("edition = \"2024\";\npackage acme.dep;\n// Shared entity.\nexport message Shared {\n  string id = 1;\n  int64 version = 2;\n}\n")
	app := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nimport \"google/protobuf/timestamp.proto\";\nexport message Req {\n  acme.dep.Shared shared = 1;\n  google.protobuf.Timestamp ts = 2;\n}\n")

	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": dep,
			"acme/app.proto": app,
		}),
		Files:                  []string{"acme/dep.proto", "acme/app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		b.Fatal(err)
	}
	snap := ws.Snapshot()
	hoverOff := bytes.Index(app, []byte("Shared")) + 2
	compOff := bytes.Index(app, []byte("acme.dep.")) + len("acme.dep.")

	// Warm once so we measure steady-state queries on an open immutable snapshot.
	if _, err := snap.Hover("acme/app.proto", hoverOff); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	for b.Loop() {
		h, err := snap.Hover("acme/app.proto", hoverOff)
		if err != nil {
			b.Fatal(err)
		}
		items, err := snap.Completions("acme/app.proto", compOff)
		if err != nil {
			b.Fatal(err)
		}
		runtime.KeepAlive(h)
		runtime.KeepAlive(items)
	}
}

func TestSnapshotCanonicalWKTNoFalseShiftedSCIAndTreeIdentity(t *testing.T) {
	t.Parallel()

	depV1 := []byte("edition = \"2024\";\npackage acme.dep;\nexport message Dep {\n  string id = 1;\n}\n")
	appV1 := []byte("edition = \"2024\";\npackage acme.app;\nimport \"acme/dep.proto\";\nimport \"google/protobuf/timestamp.proto\";\nexport message Req {\n  acme.dep.Dep dep = 1;\n  google.protobuf.Timestamp ts = 2;\n}\n")
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": depV1,
			"acme/app.proto": appV1,
		}),
		Files:                  []string{"acme/dep.proto", "acme/app.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	snap1 := ws.Snapshot()
	compOpts := CompileOptions{
		IncludeImports:      false,
		IncludeSourceInfo:   true,
		RetainSourceOptions: true,
	}
	res1, err := snap1.Compile([]string{"acme/app.proto"}, compOpts)
	if err != nil {
		t.Fatalf("snap1.Compile: %v", err)
	}
	if res1.hasShiftedSCI {
		t.Fatalf("res1.hasShiftedSCI = true on unshifted snapshot with canonical WKT, want false")
	}
	if got := ws.Stats().LinkMisses; got != 1 {
		t.Fatalf("initial LinkMisses = %d, want 1", got)
	}

	// Materialize SourceProto and Set on the first unshifted compilation. Canonical
	// WKT CST identity must match so effectiveRaw() does NOT trigger a redundant compile!
	if sp := res1.SourceProto("acme/app.proto"); sp == nil || sp.GetSourceCodeInfo() == nil {
		t.Fatalf("missing SourceCodeInfo on acme/app.proto")
	}
	wktPath := "google/protobuf/timestamp.proto"
	wktTree, ok := res1.Tree(wktPath)
	if !ok || wktTree == nil {
		t.Fatalf("missing WKT Tree(%s)", wktPath)
	}
	snapWKTTree, err := snap1.Tree(wktPath)
	if err != nil || snapWKTTree != wktTree {
		t.Fatalf("Snapshot.Tree(%s) != CompileResult.Tree(%s)", wktPath, wktPath)
	}
	wktDF, ok := res1.FileDescriptor(wktPath)
	if !ok || wktDF == nil || wktDF.Meta().Node.IsZero() {
		t.Fatalf("missing FileDescriptor or Meta().Node for %s", wktPath)
	}
	if wktDF.Meta().Node != wktTree.Root() {
		t.Fatalf("WKT FileDescriptor.Meta().Node != CompileResult.Tree.Root()")
	}

	// Apply a trivia-only comment prefix to imported dependency acme/dep.proto
	// with IncludeImports: false: firewall cache hits (LinkHits=1), res2.hasShiftedSCI
	// is true for the shifted dependency, and canonical WKT tree identity stays intact.
	depV2 := append([]byte("// shifted dep comment\n\n"), depV1...)
	snap2, err := snap1.Update("acme/dep.proto", depV2)
	if err != nil {
		t.Fatalf("snap1.Update: %v", err)
	}
	res2, err := snap2.Compile([]string{"acme/app.proto"}, compOpts)
	if err != nil {
		t.Fatalf("snap2.Compile: %v", err)
	}
	if !res2.hasShiftedSCI {
		t.Fatalf("res2.hasShiftedSCI = false after trivia shift on imported acme/dep.proto, want true")
	}
	if stats := ws.Stats(); stats.LinkHits != 1 || stats.LinkMisses != 1 {
		t.Fatalf("after trivia edit Stats() = %+v, want LinkHits=1 LinkMisses=1", stats)
	}
	wktDF2, ok := res2.FileDescriptor(wktPath)
	if !ok || wktDF2 == nil || wktDF2.Meta().Node.IsZero() || wktDF2.Meta().Node != wktTree.Root() {
		t.Fatalf("shifted CompileResult lost canonical WKT Meta().Node identity")
	}
}

func TestWorkspacePrebuiltDescriptorsSupportAndPrecedence(t *testing.T) {
	t.Parallel()

	// Build a pre-materialized .binpb descriptor.Set (with multi-line SourceCodeInfo,
	// public import, custom option, and a downstream prebuilt consumer) whose .proto
	// source text is intentionally NOT passed to Workspace.Resolver!
	extCompiled, err := compile.Compile([]string{"ext/public_api.proto", "ext/opts.proto", "ext/consumer.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ext/leaf.proto": []byte(`edition = "2024";
package ext.v1;

// Line 1 of LeafPayload documentation.
// Line 2 of LeafPayload documentation.
export message LeafPayload {
  string token = 1;
}

export message RemovedMsg {
  int32 old = 1;
}
`),
			"ext/public_api.proto": []byte(`edition = "2024";
package ext.v1;
import public "ext/leaf.proto";
`),
			"ext/opts.proto": []byte(`edition = "2024";
package ext.v1;
import "google/protobuf/descriptor.proto";

extend google.protobuf.MessageOptions {
  string audit_tag = 51001;
}
`),
			"ext/consumer.proto": []byte(`edition = "2024";
package ext.consumer;
import "ext/leaf.proto";

export message ConsumerBox {
  ext.v1.LeafPayload item = 1;
}
`),
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
		IncludeSourceInfo:      true,
		RetainSourceOptions:    true,
	})
	if err != nil {
		t.Fatalf("compiling external .binpb fixture: %v", err)
	}
	fullBuiltSet, err := descriptor.BuildFileDescriptorSet(extCompiled.DescriptorSet(), descriptor.DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet: %v", err)
	}
	// Construct prebuiltSet via descriptor.NewSet with ONLY direct roots (so ext/leaf.proto
	// is registered strictly as a transitive dependency in AllFiles(), not in Files()!).
	pubAPIFile, _ := fullBuiltSet.FileByPath("ext/public_api.proto")
	optsFile, _ := fullBuiltSet.FileByPath("ext/opts.proto")
	consumerFile, _ := fullBuiltSet.FileByPath("ext/consumer.proto")
	prebuiltSet, err := descriptor.NewSet(pubAPIFile, optsFile, consumerFile)
	if err != nil {
		t.Fatalf("descriptor.NewSet: %v", err)
	}

	appSrc := []byte(`edition = "2024";
package acme.app;

import "ext/public_api.proto";
import option "ext/opts.proto";

export message Envelope {
  option (ext.v1.audit_tag) = "v1";
  ext.v1.LeafPayload payload = 1;
}
`)
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/app.proto": appSrc,
		}),
		Files:                  []string{"acme/app.proto"},
		Descriptors:            prebuiltSet,
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(Descriptors): %v", err)
	}

	snap := ws.Snapshot()
	if !snap.IsReadOnly("ext/leaf.proto") || !snap.IsReadOnly("ext/public_api.proto") {
		t.Fatalf("expected prebuilt descriptor paths to report IsReadOnly == true")
	}
	if !slices.Contains(snap.VisibleFiles(), "ext/public_api.proto") || !slices.Contains(snap.VisibleFiles(), "ext/leaf.proto") {
		t.Fatalf("VisibleFiles() missing direct or transitive prebuilt descriptor paths: %v", snap.VisibleFiles())
	}

	// Non-canonical paths inside a raw FileDescriptorSet must be rejected by VisibleFiles & IsReadOnly.
	badRawSet := &descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{
			{Name: proto.String("../escape.proto"), Syntax: proto.String("proto3"), Package: proto.String("bad")},
		},
	}
	badDescSet, err := descriptor.BuildFileDescriptorSet(badRawSet, descriptor.DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(badRawSet): %v", err)
	}
	badWS, err := New(Options{Descriptors: badDescSet})
	if err != nil {
		t.Fatalf("New(badDescSet): %v", err)
	}
	badSnap := badWS.Snapshot()
	if slices.Contains(badSnap.VisibleFiles(), "../escape.proto") || badSnap.IsReadOnly("../escape.proto") {
		t.Fatalf("non-canonical .binpb path leaked into VisibleFiles/IsReadOnly: %v", badSnap.VisibleFiles())
	}

	// 1. Snapshot.Compile succeeds against prebuilt .binpb descriptors without .proto text.
	compRes, err := snap.Compile([]string{"acme/app.proto"}, DefaultCompileOptions())
	if err != nil || compRes.HasErrors() {
		t.Fatalf("snap.Compile with Descriptors failed: err=%v diags=%v", err, compRes.Diagnostics())
	}

	// 2. Locate, Hover (including normalized multi-line SourceCodeInfo comment!),
	// Definition (nil for source-less .binpb), References, and Rename (ErrReadOnly refusal).
	leafIdx := bytes.Index(appSrc, []byte("LeafPayload"))
	loc, err := snap.Locate("acme/app.proto", leafIdx+2)
	if err != nil || loc.Symbol == nil || loc.Symbol.FullName != "ext.v1.LeafPayload" || !loc.Symbol.IsReadOnly {
		t.Fatalf("Locate(LeafPayload) = (%+v, %v), want read-only ext.v1.LeafPayload", loc, err)
	}
	defs, err := snap.Definition("acme/app.proto", leafIdx+2)
	if err != nil || len(defs) != 0 {
		t.Fatalf("Definition on source-less .binpb symbol = (%v, %v), want empty", defs, err)
	}
	refs, err := snap.References("acme/app.proto", leafIdx+2, true)
	if err != nil || len(refs) != 1 || refs[0].File != "acme/app.proto" {
		t.Fatalf("References on .binpb symbol = (%v, %v), want [acme/app.proto]", refs, err)
	}
	hov, err := snap.Hover("acme/app.proto", leafIdx+2)
	wantDoc := "Line 1 of LeafPayload documentation.\nLine 2 of LeafPayload documentation."
	if err != nil || hov == nil || !strings.Contains(hov.Signature, "ext.v1.LeafPayload") || hov.Documentation != wantDoc {
		t.Fatalf("Hover on .binpb symbol = (%+v, %v), want doc %q", hov, err, wantDoc)
	}
	impIdx := bytes.Index(appSrc, []byte("ext/public_api.proto"))
	impHov, err := snap.Hover("acme/app.proto", impIdx+4)
	if err != nil || impHov == nil || !strings.Contains(impHov.Signature, "package ext.v1") || impHov.Features == nil {
		t.Fatalf("Hover on .binpb import = (%+v, %v)", impHov, err)
	}
	if _, rErr := snap.Rename("acme/app.proto", leafIdx+2, "RenamedLeaf"); !errors.Is(rErr, ErrReadOnly) {
		t.Fatalf("Rename on .binpb symbol = %v, want ErrReadOnly", rErr)
	}
	// Package rename on a prebuilt descriptor's package must return ErrReadOnly (not ErrRenameTarget).
	extPkgIdx := bytes.Index(appSrc, []byte("ext.v1.LeafPayload"))
	if _, rErr := snap.Rename("acme/app.proto", extPkgIdx+1, "ext.v2"); !errors.Is(rErr, ErrReadOnly) {
		t.Fatalf("Rename on .binpb package = %v, want ErrReadOnly", rErr)
	}
	// Editable file in the same package as an active prebuilt descriptor must also refuse package rename with ErrReadOnly,
	// and unimported collision with prebuilt symbol must return ErrRenameConflict.
	colSrc := []byte("edition = \"2024\";\npackage ext.v1;\nexport message LocalCandidate {}\n")
	colSnap, err := snap.Create("acme/local_ext.proto", colSrc)
	if err != nil {
		t.Fatalf("Create(acme/local_ext.proto): %v", err)
	}
	colPkgIdx := bytes.Index(colSrc, []byte("ext.v1"))
	if _, rErr := colSnap.Rename("acme/local_ext.proto", colPkgIdx+1, "ext.v2"); !errors.Is(rErr, ErrReadOnly) {
		t.Fatalf("Rename shared package with active prebuilt descriptor = %v, want ErrReadOnly", rErr)
	}
	colMsgIdx := bytes.Index(colSrc, []byte("LocalCandidate"))
	if _, rErr := colSnap.Rename("acme/local_ext.proto", colMsgIdx+2, "LeafPayload"); !errors.Is(rErr, ErrRenameConflict) {
		t.Fatalf("Rename colliding with unimported prebuilt symbol = %v, want ErrRenameConflict", rErr)
	}

	// 3. Completions over broken buffers still resolve custom options & transitive types via NewSet AllFiles()!
	brokenOptSrc := []byte(`edition = "2024";
package acme.app;
import "ext/public_api.proto";
import option "ext/opts.proto";
export message Broken {
  option (ext.v1.
`)
	brokenOptSnap, err := snap.Update("acme/app.proto", brokenOptSrc)
	if err != nil {
		t.Fatalf("Update(brokenOpt): %v", err)
	}
	optOffset := bytes.Index(brokenOptSrc, []byte("(ext.v1.")) + len("(ext.v1.")
	optItems, err := brokenOptSnap.Completions("acme/app.proto", optOffset)
	if err != nil || !slices.ContainsFunc(optItems, func(it CompletionItem) bool { return strings.Contains(it.Label, "audit_tag") }) {
		t.Fatalf("Completions missing custom option from prebuilt Descriptors: %+v (err=%v)", optItems, err)
	}

	brokenTypeSrc := []byte(`edition = "2024";
package acme.app;
import "ext/public_api.proto";
export message Broken {
  ext.v1.Leaf
`)
	brokenTypeSnap, err := snap.Update("acme/app.proto", brokenTypeSrc)
	if err != nil {
		t.Fatalf("Update(brokenType): %v", err)
	}
	typeOffset := bytes.Index(brokenTypeSrc, []byte("ext.v1.Leaf")) + len("ext.v1.Leaf")
	typeItems, err := brokenTypeSnap.Completions("acme/app.proto", typeOffset)
	if err != nil || !slices.ContainsFunc(typeItems, func(it CompletionItem) bool { return strings.Contains(it.Label, "LeafPayload") }) {
		t.Fatalf("Completions missing transitive public type from prebuilt Descriptors: %+v (err=%v)", typeItems, err)
	}

	// 4. Source files opened/created in overlay take precedence over Descriptors WITHOUT leaking stale .binpb state,
	// while downstream prebuilt consumers (ext/consumer.proto) still guard Rename with ErrReadOnly!
	shadowLeafSrc := []byte(`edition = "2024";
package ext.v1;
export message LeafPayload {
  string token = 1;
  int32 extra = 2;
}
`)
	shadowSnap, err := snap.Open("ext/leaf.proto", shadowLeafSrc)
	if err != nil {
		t.Fatalf("Open(shadow ext/leaf.proto): %v", err)
	}
	if shadowSnap.IsReadOnly("ext/leaf.proto") {
		t.Fatalf("opened source file shadowing Descriptors must be editable")
	}
	shadowDefs, err := shadowSnap.Definition("acme/app.proto", leafIdx+2)
	if err != nil || len(shadowDefs) != 1 || shadowDefs[0].File != "ext/leaf.proto" {
		t.Fatalf("Definition after shadowing ext/leaf.proto = (%v, %v), want ext/leaf.proto", shadowDefs, err)
	}
	// Shadowed LeafPayload has no comment in shadowLeafSrc — Hover must NOT leak stale .binpb doc!
	shadowHov, err := shadowSnap.Hover("acme/app.proto", leafIdx+2)
	if err != nil || shadowHov == nil || shadowHov.Documentation != "" {
		t.Fatalf("Hover after shadowing ext/leaf.proto leaked stale .binpb doc: (%+v, %v)", shadowHov, err)
	}
	// Shadowed ext/leaf.proto deleted RemovedMsg — Completions must NOT suggest RemovedMsg and
	// Definition on a broken reference to RemovedMsg must NOT jump to {0, 0} of ext/leaf.proto!
	staleRefSrc := []byte(`edition = "2024";
package acme.app;
import "ext/public_api.proto";
export message Broken {
  ext.v1.RemovedMsg gone = 1;
  ext.v1.
`)
	staleSnap, err := shadowSnap.Update("acme/app.proto", staleRefSrc)
	if err != nil {
		t.Fatalf("Update(staleRefSrc): %v", err)
	}
	staleCompOff := bytes.Index(staleRefSrc, []byte("  ext.v1.")) + len("  ext.v1.")
	staleItems, err := staleSnap.Completions("acme/app.proto", staleCompOff)
	if err != nil || slices.ContainsFunc(staleItems, func(it CompletionItem) bool { return strings.Contains(it.Label, "RemovedMsg") }) {
		t.Fatalf("Completions leaked deleted symbol RemovedMsg from shadowed .binpb: %+v (err=%v)", staleItems, err)
	}
	staleDefOff := bytes.Index(staleRefSrc, []byte("RemovedMsg")) + 2
	staleDefs, err := staleSnap.Definition("acme/app.proto", staleDefOff)
	if err != nil || len(staleDefs) != 0 {
		t.Fatalf("Definition on deleted symbol in shadowed .binpb = (%v, %v), want empty", staleDefs, err)
	}
	// Renaming editable LeafPayload (or package ext.v1) while active prebuilt ext/consumer.proto references it must return ErrReadOnly!
	shadowDeclOff := bytes.Index(shadowLeafSrc, []byte("LeafPayload")) + 2
	if _, rErr := shadowSnap.Rename("ext/leaf.proto", shadowDeclOff, "RenamedLeaf"); !errors.Is(rErr, ErrReadOnly) {
		t.Fatalf("Rename editable symbol referenced by active prebuilt consumer = %v, want ErrReadOnly", rErr)
	}
	shadowPkgOff := bytes.Index(shadowLeafSrc, []byte("ext.v1")) + 1
	if _, rErr := shadowSnap.Rename("ext/leaf.proto", shadowPkgOff, "ext.v2"); !errors.Is(rErr, ErrReadOnly) {
		t.Fatalf("Rename editable package referenced by active prebuilt consumer = %v, want ErrReadOnly", rErr)
	}

	// 5. Built-in descriptorpb options on prebuilt descriptors must not block renaming
	// an editable `package google.protobuf` when IncludeStandardImports is false.
	noStdRaw := &descriptorpb.FileDescriptorSet{
		File: []*descriptorpb.FileDescriptorProto{{
			Name:    proto.String("ext/nostd.proto"),
			Syntax:  proto.String("proto3"),
			Package: proto.String("ext.nostd"),
			Options: &descriptorpb.FileOptions{GoPackage: proto.String("example.com/nostd")},
		}},
	}
	noStdSet, err := descriptor.BuildFileDescriptorSet(noStdRaw, descriptor.DefaultBuildOptions())
	if err != nil {
		t.Fatalf("BuildFileDescriptorSet(noStdRaw): %v", err)
	}
	gpSrc := []byte("syntax = \"proto3\";\npackage google.protobuf;\nmessage Custom {}\n")
	noStdWS, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"gp.proto": gpSrc}),
		Files:                  []string{"gp.proto"},
		Descriptors:            noStdSet,
		IncludeStandardImports: false,
	})
	if err != nil {
		t.Fatalf("New(noStdWS): %v", err)
	}
	gpPkgOff := bytes.Index(gpSrc, []byte("google.protobuf")) + 2
	if _, rErr := noStdWS.Snapshot().Rename("gp.proto", gpPkgOff, "custom.pkg"); rErr != nil {
		t.Fatalf("Rename editable package google.protobuf with IncludeStandardImports=false failed: %v", rErr)
	}

	// 6. Shadowed WKT in Resolver returns shadowed file's FeatureSet on import Hover (not canonical Proto3 WKT).
	shadowWKTSrc := []byte("edition = \"2024\";\npackage google.protobuf;\nexport message Timestamp { int64 seconds = 1; }\n")
	useShadowSrc := []byte("edition = \"2024\";\npackage acme.ts;\nimport \"google/protobuf/timestamp.proto\";\n")
	shadowWKTWS, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"google/protobuf/timestamp.proto": shadowWKTSrc,
			"acme/ts.proto":                   useShadowSrc,
		}),
		Files:                  []string{"acme/ts.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(shadowWKTWS): %v", err)
	}
	tsImpOff := bytes.Index(useShadowSrc, []byte("google/protobuf/timestamp.proto")) + 5
	tsImpHov, err := shadowWKTWS.Snapshot().Hover("acme/ts.proto", tsImpOff)
	if err != nil || tsImpHov == nil || tsImpHov.Features == nil ||
		tsImpHov.Features.GetFieldPresence() != descriptorpb.FeatureSet_EXPLICIT {
		t.Fatalf("Hover on shadowed WKT import returned wrong FeatureSet: (%+v, %v)", tsImpHov, err)
	}
}

func TestWorkspaceBoundedParseAndLinkLRUCaches(t *testing.T) {
	t.Parallel()

	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/live.proto": []byte("syntax = \"proto3\";\npackage acme;\nmessage M { int32 v = 1; }\n"),
		}),
		Files:                  []string{"acme/live.proto"},
		IncludeStandardImports: false,
		MaxParseCacheEntries:   3,
		MaxLinkCacheEntries:    3,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	snap := ws.Snapshot()
	for i := range 12 {
		src := []byte(fmt.Sprintf("syntax = \"proto3\";\npackage acme;\nmessage M%d { int32 v = %d; }\n", i, i+1))
		snap, err = snap.Update("acme/live.proto", src)
		if err != nil {
			t.Fatalf("Update(%d): %v", i, err)
		}
		if _, err := snap.Compile([]string{"acme/live.proto"}, DefaultCompileOptions()); err != nil {
			t.Fatalf("Compile(%d): %v", i, err)
		}
	}

	ws.parseMu.Lock()
	parseLen := len(ws.parseCache)
	parseLRULen := ws.parseLRU.Len()
	ws.parseMu.Unlock()
	if parseLen > 3 || parseLRULen > 3 || parseLen != parseLRULen {
		t.Fatalf("parseCache unbounded or out of sync: map=%d, lru=%d (cap=3)", parseLen, parseLRULen)
	}

	ws.linkMu.Lock()
	linkLen := len(ws.linkCache)
	linkLRULen := ws.linkLRU.Len()
	ws.linkMu.Unlock()
	if linkLen > 3 || linkLRULen > 3 || linkLen != linkLRULen {
		t.Fatalf("linkCache unbounded or out of sync: map=%d, lru=%d (cap=3)", linkLen, linkLRULen)
	}

	// Re-compiling the most recent snapshot must still hit both caches!
	hitsBefore := ws.Stats().LinkHits
	if _, err := snap.Compile([]string{"acme/live.proto"}, DefaultCompileOptions()); err != nil {
		t.Fatalf("repeat Compile: %v", err)
	}
	if ws.Stats().LinkHits <= hitsBefore {
		t.Fatalf("expected LinkHits to advance on cached recent snapshot")
	}
}

func TestCompileResultFreshDescriptorSetAndSymbolsAfterTriviaShift(t *testing.T) {
	t.Parallel()

	depSrc := []byte("syntax = \"proto3\";\npackage acme;\nmessage Dep { int32 id = 1; }\n")
	appSrc := []byte("syntax = \"proto3\";\npackage acme;\nimport \"acme/dep.proto\";\nmessage App { Dep dep = 1; }\n")
	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"acme/dep.proto": depSrc,
			"acme/app.proto": appSrc,
		}),
		Files:                  []string{"acme/dep.proto", "acme/app.proto"},
		IncludeStandardImports: false,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	optsDirectSCI := CompileOptions{IncludeImports: false, IncludeSourceInfo: true, RetainSourceOptions: true}
	optsNoSCI := CompileOptions{IncludeImports: true, IncludeSourceInfo: false, RetainSourceOptions: true}

	if _, err := ws.Snapshot().Compile([]string{"acme/app.proto"}, optsDirectSCI); err != nil {
		t.Fatalf("initial Compile(direct SCI): %v", err)
	}
	if _, err := ws.Snapshot().Compile([]string{"acme/app.proto"}, optsNoSCI); err != nil {
		t.Fatalf("initial Compile(no-SCI): %v", err)
	}

	prefix := "// added comment line 1\n// added comment line 2\n"
	shiftedDep := append([]byte(prefix), depSrc...)
	s2, err := ws.Snapshot().Update("acme/dep.proto", shiftedDep)
	if err != nil {
		t.Fatalf("Update(dep): %v", err)
	}
	wantDepOff := bytes.Index(shiftedDep, []byte("Dep"))

	// 1. With IncludeImports: false, IncludeSourceInfo: true, trivia shift on the
	//    imported dependency hits linkCache, hasShiftedSCI is true, and DescriptorSet()
	//    serves the already-fresh direct file WITHOUT triggering refreshRaw().
	hitsBefore := ws.Stats().LinkHits
	rDirectSCI, err := s2.Compile([]string{"acme/app.proto"}, optsDirectSCI)
	if err != nil {
		t.Fatalf("shifted Compile(direct SCI): %v", err)
	}
	if ws.Stats().LinkHits <= hitsBefore || !rDirectSCI.hasShiftedSCI {
		t.Fatalf("expected linkCache hit with hasShiftedSCI=true, got hits=%d->%d hasShiftedSCI=%v",
			hitsBefore, ws.Stats().LinkHits, rDirectSCI.hasShiftedSCI)
	}
	fds := rDirectSCI.DescriptorSet()
	if len(fds.GetFile()) != 1 || fds.GetFile()[0].GetName() != "acme/app.proto" {
		t.Fatalf("DescriptorSet files = %v, want [acme/app.proto]", fds.GetFile())
	}
	if rDirectSCI.freshRaw != nil {
		t.Fatalf("DescriptorSet() unnecessarily triggered refreshRaw() on shifted import")
	}
	// Accessing shifted dependency SourceProto triggers refreshRaw() and returns updated SourceCodeInfo.
	depSP := rDirectSCI.SourceProto("acme/dep.proto")
	var depMsgLine int32 = -1
	for _, loc := range depSP.GetSourceCodeInfo().GetLocation() {
		if slices.Equal(loc.GetPath(), []int32{4, 0}) {
			depMsgLine = loc.GetSpan()[0]
			break
		}
	}
	if depMsgLine != 4 {
		t.Fatalf("SourceProto(dep) message start line = %d, want 4", depMsgLine)
	}

	// 2. With IncludeSourceInfo: false, trivia shift hits linkCache (hasShiftedTrees=true,
	//    hasShiftedSCI=false), and Symbols(), Set(), and FileDescriptor() ALL refresh to
	//    the snapshot's current CST root and shifted byte spans!
	hitsBefore = ws.Stats().LinkHits
	rNoSCI, err := s2.Compile([]string{"acme/app.proto"}, optsNoSCI)
	if err != nil {
		t.Fatalf("shifted Compile(no-SCI): %v", err)
	}
	if ws.Stats().LinkHits <= hitsBefore || !rNoSCI.hasShiftedTrees || rNoSCI.hasShiftedSCI {
		t.Fatalf("expected linkCache hit with hasShiftedTrees=true hasShiftedSCI=false, got trees=%v sci=%v",
			rNoSCI.hasShiftedTrees, rNoSCI.hasShiftedSCI)
	}
	depTree, ok := rNoSCI.Tree("acme/dep.proto")
	if !ok || depTree == nil {
		t.Fatalf("missing Tree(acme/dep.proto)")
	}
	depFD, ok := rNoSCI.FileDescriptor("acme/dep.proto")
	if !ok || depFD == nil {
		t.Fatalf("missing FileDescriptor(acme/dep.proto)")
	}
	if depFD.Meta().Node != depTree.Root() {
		t.Fatalf("FileDescriptor(dep).Meta().Node != shifted Tree.Root()")
	}
	if setFD, ok := rNoSCI.Set().FileByPath("acme/dep.proto"); !ok || setFD.Meta().Node != depTree.Root() {
		t.Fatalf("Set().FileByPath(dep).Meta().Node != shifted Tree.Root()")
	}
	depMsg := depFD.Messages().ByName("Dep").(*descriptor.Message)
	if depMsg.Meta().NameSpan.Start != wantDepOff {
		t.Fatalf("FileDescriptor(dep) Dep NameSpan.Start = %d, want %d", depMsg.Meta().NameSpan.Start, wantDepOff)
	}
	symNoSCI, ok := rNoSCI.Symbols().LookupByFullName("acme.Dep")
	if !ok || symNoSCI.NameSpan.Start != wantDepOff {
		t.Fatalf("Symbols(no-SCI) acme.Dep NameSpan.Start = %d (ok=%v), want %d", symNoSCI.NameSpan.Start, ok, wantDepOff)
	}
}

func TestReadOnlyExtensionFileLiveAcrossEditableDependencyUpdates(t *testing.T) {
	t.Parallel()

	roExtSrc := []byte(`syntax = "proto3";
package ro.ext;
import "google/protobuf/descriptor.proto";
import "acme/cfg.proto";
extend google.protobuf.MessageOptions {
  acme.Cfg ro_cfg = 50123;
}
`)
	cfgV1 := []byte("syntax = \"proto3\";\npackage acme;\nmessage Cfg { string alpha = 1; }\n")
	cfgV2 := []byte("syntax = \"proto3\";\npackage acme;\nmessage Cfg { string beta_live = 1; }\n")
	appSrc := []byte("syntax = \"proto3\";\npackage app;\nmessage M {\n  option (ro.ext.ro_cfg) = { b\n}\n")

	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ro/ext.proto":   roExtSrc,
			"acme/cfg.proto": cfgV1,
			"app/app.proto":  appSrc,
		}),
		Files:                  []string{"acme/cfg.proto", "app/app.proto"},
		ReadOnlyFiles:          []string{"ro/ext.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	off := bytes.Index(appSrc, []byte("{ b")) + len("{ b")
	// Trigger initial readOnlyExtensionFiles resolution on v1.
	if _, err := ws.Snapshot().Completions("app/app.proto", off); err != nil {
		t.Fatalf("v1 Completions: %v", err)
	}

	// Update editable dependency acme/cfg.proto to add field beta_live.
	s2, err := ws.Snapshot().Update("acme/cfg.proto", cfgV2)
	if err != nil {
		t.Fatalf("Update(cfgV2): %v", err)
	}
	items, err := s2.Completions("app/app.proto", off)
	if err != nil {
		t.Fatalf("v2 Completions: %v", err)
	}
	found := false
	for _, it := range items {
		if it.Label == "beta_live" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected live field 'beta_live' from editable dependency of ReadOnlyFiles extension, got %v", items)
	}
}

type funcResolver func(path string) ([]byte, error)

func (f funcResolver) Open(path string) ([]byte, error) { return f(path) }

type toctouPermResolver struct {
	open func(path string) ([]byte, error)
}

func (r toctouPermResolver) Open(path string) ([]byte, error) { return r.open(path) }

func (r toctouPermResolver) Exists(path string) (bool, error) {
	if path == "main.proto" {
		return true, nil
	}
	return false, nil
}

func TestSnapshotNonNotFoundResolverErrorNeverFallsBackToPrebuiltDescriptors(t *testing.T) {
	t.Parallel()

	preComp, err := compile.Compile([]string{"dep.proto"}, compile.Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"dep.proto": []byte("edition = \"2024\";\npackage dep;\nimport \"google/protobuf/timestamp.proto\";\nexport message Dep { google.protobuf.Timestamp ts = 1; }\n"),
		}),
		IncludeStandardImports: true,
		IncludeImports:         true,
	})
	if err != nil {
		t.Fatalf("precompile dep.proto: %v", err)
	}
	preSet := preComp.Set()

	mainSrc := []byte("edition = \"2024\";\npackage app;\nimport \"dep.proto\";\nexport message M { dep.Dep d = 1; }\n")
	permRes := funcResolver(func(path string) ([]byte, error) {
		switch path {
		case "main.proto":
			return bytes.Clone(mainSrc), nil
		case "dep.proto":
			return nil, fmt.Errorf("open dep.proto: %w", fs.ErrPermission)
		default:
			return nil, fmt.Errorf("%w: %s", source.ErrNotFound, path)
		}
	})

	// Canonical WKTs take precedence over Options.Descriptors when IncludeStandardImports is true,
	// whereas Options.Descriptors supplies them when IncludeStandardImports is false.
	wsNoStd, err := New(Options{
		Resolver:               source.MustNewMap(map[string][]byte{"main.proto": mainSrc}),
		Files:                  []string{"main.proto"},
		Descriptors:            preSet,
		IncludeStandardImports: false,
	})
	if err != nil {
		t.Fatalf("New(wsNoStd): %v", err)
	}
	if _, ok := wsNoStd.Snapshot().prebuiltDescriptor("google/protobuf/timestamp.proto"); !ok {
		t.Fatal("expected prebuiltDescriptor(timestamp.proto) == true when IncludeStandardImports is false")
	}

	assertMatchesCold := func(label string, snap *Snapshot, opts CompileOptions, wantErr bool) {
		t.Helper()
		gotRes, gotErr := snap.Compile([]string{"main.proto"}, opts)
		coldRes, coldErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               snap.overlay,
			Descriptors:            preSet,
			IncludeStandardImports: true,
			IncludeImports:         opts.IncludeImports,
			IncludeSourceInfo:      opts.IncludeSourceInfo,
			RetainSourceOptions:    opts.RetainSourceOptions,
			Partial:                opts.Partial,
		})
		if (gotErr != nil) != (coldErr != nil) || (gotErr != nil) != wantErr {
			t.Fatalf("%s error mismatch: snap=%v cold=%v wantErr=%v", label, gotErr, coldErr, wantErr)
		}
		if gotErr != nil {
			var gotCompErr, coldCompErr *compile.Error
			if !errors.As(gotErr, &gotCompErr) || !errors.As(coldErr, &coldCompErr) {
				t.Fatalf("%s expected *compile.Error, got snap=%T cold=%T", label, gotErr, coldErr)
			}
			if !slices.EqualFunc(gotCompErr.Diagnostics(), coldCompErr.Diagnostics(), func(a, b diag.Diagnostic) bool {
				return a.Severity == b.Severity && a.Code == b.Code && a.File == b.File && a.Span == b.Span && a.Message == b.Message
			}) {
				t.Fatalf("%s error diagnostics mismatch:\nsnap=%+v\ncold=%+v", label, gotCompErr.Diagnostics(), coldCompErr.Diagnostics())
			}
			return
		}
		if !slices.EqualFunc(gotRes.Diagnostics(), coldRes.Diagnostics(), func(a, b diag.Diagnostic) bool {
			return a.Severity == b.Severity && a.Code == b.Code && a.File == b.File && a.Span == b.Span && a.Message == b.Message
		}) {
			t.Fatalf("%s diagnostics mismatch:\nsnap=%+v\ncold=%+v", label, gotRes.Diagnostics(), coldRes.Diagnostics())
		}
		if !proto.Equal(gotRes.DescriptorSet(), coldRes.DescriptorSet()) {
			t.Fatalf("%s DescriptorSet mismatch against cold compile.Compile", label)
		}
	}

	// Sequence 1: Open("dep.proto") -> Delete("dep.proto") -> Compile (prebuilt hit) -> Close("dep.proto") -> Compile (fs.ErrPermission).
	ws1, err := New(Options{
		Resolver:               permRes,
		Files:                  []string{"main.proto"},
		Descriptors:            preSet,
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(ws1): %v", err)
	}
	if _, ok := ws1.Snapshot().prebuiltDescriptor("google/protobuf/timestamp.proto"); ok {
		t.Fatal("prebuiltDescriptor(timestamp.proto) must be false when IncludeStandardImports is true")
	}
	if _, ok := ws1.Snapshot().prebuiltDescriptor("dep.proto"); ok {
		t.Fatal("prebuiltDescriptor(dep.proto) must be false when baseResolver fails with fs.ErrPermission")
	}
	if gotPre := ws1.Snapshot().activePrebuiltDescriptors(); len(gotPre) != 0 {
		t.Fatalf("activePrebuiltDescriptors() = %v, want empty", gotPre)
	}

	sOpen, err := ws1.Snapshot().Open("dep.proto", []byte("edition = \"2024\";\npackage dep;\nexport message Dep { int32 local_v = 1; }\n"))
	if err != nil {
		t.Fatalf("Open(dep.proto): %v", err)
	}
	sDel, err := sOpen.Delete("dep.proto")
	if err != nil {
		t.Fatalf("Delete(dep.proto): %v", err)
	}
	if _, ok := sDel.prebuiltDescriptor("dep.proto"); !ok {
		t.Fatal("expected prebuiltDescriptor(dep.proto) == true after deletion tombstone")
	}
	assertMatchesCold("Open->Delete", sDel, DefaultCompileOptions(), false)

	sClosed, err := sDel.Close("dep.proto")
	if err != nil {
		t.Fatalf("Close(dep.proto): %v", err)
	}
	if _, ok := sClosed.prebuiltDescriptor("dep.proto"); ok {
		t.Fatal("prebuiltDescriptor(dep.proto) must be false after Close restores fs.ErrPermission")
	}
	if slices.Contains(sClosed.VisibleFiles(), "dep.proto") {
		t.Fatalf("VisibleFiles() after Close must not expose dep.proto: %v", sClosed.VisibleFiles())
	}
	assertMatchesCold("Open->Delete->Close(strict)", sClosed, DefaultCompileOptions(), true)
	assertMatchesCold("Open->Delete->Close(partial)", sClosed, CompileOptions{
		IncludeImports:      true,
		RetainSourceOptions: true,
		Partial:             true,
	}, false)

	// Sequence 2 (reverse): initial Compile (fs.ErrPermission) -> Open -> Delete -> Compile (prebuilt hit).
	ws2, err := New(Options{
		Resolver:               permRes,
		Files:                  []string{"main.proto"},
		Descriptors:            preSet,
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(ws2): %v", err)
	}
	assertMatchesCold("Initial(strict)", ws2.Snapshot(), DefaultCompileOptions(), true)
	s2Open, err := ws2.Snapshot().Open("dep.proto", []byte("edition = \"2024\";\npackage dep;\nexport message Dep { int32 local_v = 1; }\n"))
	if err != nil {
		t.Fatalf("ws2 Open: %v", err)
	}
	s2Del, err := s2Open.Delete("dep.proto")
	if err != nil {
		t.Fatalf("ws2 Delete: %v", err)
	}
	assertMatchesCold("Initial->Open->Delete", s2Del, DefaultCompileOptions(), false)

	// Sequence 3: TOCTOU resolver where Exists("dep.proto") reports (false, nil) while Open("dep.proto")
	// fails with fs.ErrPermission: resolveImportNode must still guard errors.Is(err, source.ErrNotFound).
	ws3, err := New(Options{
		Resolver:               toctouPermResolver{open: permRes},
		Files:                  []string{"main.proto"},
		Descriptors:            preSet,
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(ws3): %v", err)
	}
	s3Open, err := ws3.Snapshot().Open("dep.proto", []byte("edition = \"2024\";\npackage dep;\nexport message Dep { int32 local_v = 1; }\n"))
	if err != nil {
		t.Fatalf("ws3 Open: %v", err)
	}
	s3Del, err := s3Open.Delete("dep.proto")
	if err != nil {
		t.Fatalf("ws3 Delete: %v", err)
	}
	assertMatchesCold("TOCTOU Open->Delete", s3Del, DefaultCompileOptions(), false)
	s3Closed, err := s3Del.Close("dep.proto")
	if err != nil {
		t.Fatalf("ws3 Close: %v", err)
	}
	assertMatchesCold("TOCTOU Open->Delete->Close", s3Closed, DefaultCompileOptions(), true)
}

func TestSnapshotCrossNewlineInvalidModifierImportInvalidatesCompileAndROExtensions(t *testing.T) {
	t.Parallel()

	mainSrc := []byte("edition = \"2024\";\nimport\nweak \"dep.proto\";\nexport message M { Dep d = 1; }\n")
	depV1 := []byte("edition = \"2024\";\nexport message Dep { string v1 = 1; }\n")
	depV2 := []byte("edition = \"2024\";\nexport message Dep { int64 v2 = 2; }\n")

	ws, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"main.proto": mainSrc,
		}),
		Files: []string{"main.proto"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	partialOpts := CompileOptions{
		IncludeImports:      true,
		RetainSourceOptions: true,
		Partial:             true,
	}
	assertCompileParity := func(label string, snap *Snapshot) *CompileResult {
		t.Helper()
		gotRes, gotErr := snap.Compile([]string{"main.proto"}, partialOpts)
		if gotErr != nil {
			t.Fatalf("%s snap.Compile: %v", label, gotErr)
		}
		coldRes, coldErr := compile.Compile([]string{"main.proto"}, compile.Options{
			Resolver:               snap.overlay,
			IncludeStandardImports: true,
			IncludeImports:         true,
			RetainSourceOptions:    true,
			Partial:                true,
		})
		if coldErr != nil {
			t.Fatalf("%s cold compile.Compile: %v", label, coldErr)
		}
		if !slices.EqualFunc(gotRes.Diagnostics(), coldRes.Diagnostics(), func(a, b diag.Diagnostic) bool {
			return a.Severity == b.Severity && a.Code == b.Code && a.File == b.File && a.Span == b.Span && a.Message == b.Message
		}) {
			t.Fatalf("%s diagnostics mismatch:\nsnap=%+v\ncold=%+v", label, gotRes.Diagnostics(), coldRes.Diagnostics())
		}
		if !proto.Equal(gotRes.DescriptorSet(), coldRes.DescriptorSet()) {
			t.Fatalf("%s DescriptorSet mismatch:\nsnap=%v\ncold=%v", label, gotRes.DescriptorSet(), coldRes.DescriptorSet())
		}
		return gotRes
	}

	s1 := ws.Snapshot()
	r1 := assertCompileParity("s1(missing dep)", s1)
	if !slices.ContainsFunc(r1.Diagnostics(), func(d diag.Diagnostic) bool { return d.Code == compile.CodeImportNotFound }) {
		t.Fatalf("s1 expected CodeImportNotFound, got %+v", r1.Diagnostics())
	}

	s2, err := s1.Create("dep.proto", depV1)
	if err != nil {
		t.Fatalf("Create(dep.proto): %v", err)
	}
	r2 := assertCompileParity("s2(created depV1)", s2)
	if slices.ContainsFunc(r2.Diagnostics(), func(d diag.Diagnostic) bool { return d.Code == compile.CodeImportNotFound }) {
		t.Fatalf("s2 still reported stale CodeImportNotFound: %+v", r2.Diagnostics())
	}
	depFD2, ok := r2.FileDescriptor("dep.proto")
	if !ok || depFD2.Messages().ByName("Dep").Fields().ByName("v1") == nil {
		t.Fatalf("s2 missing linked dep.proto Dep.v1: ok=%v", ok)
	}

	s3, err := s2.Update("dep.proto", depV2)
	if err != nil {
		t.Fatalf("Update(depV2): %v", err)
	}
	r3 := assertCompileParity("s3(updated depV2)", s3)
	depFD3, ok := r3.FileDescriptor("dep.proto")
	if !ok || depFD3.Messages().ByName("Dep").Fields().ByName("v2") == nil {
		t.Fatalf("s3 missing updated dep.proto Dep.v2: ok=%v", ok)
	}

	s4, err := s3.Delete("dep.proto")
	if err != nil {
		t.Fatalf("Delete(dep.proto): %v", err)
	}
	r4 := assertCompileParity("s4(deleted dep)", s4)
	if !slices.ContainsFunc(r4.Diagnostics(), func(d diag.Diagnostic) bool { return d.Code == compile.CodeImportNotFound }) {
		t.Fatalf("s4 expected CodeImportNotFound after Delete, got %+v", r4.Diagnostics())
	}

	// ReadOnlyFiles extension with a 2-hop cross-newline invalid-modifier import chain to an editable
	// dependency must NOT freeze roExtStatic = true across edits to that dependency.
	roExtSrc := []byte("edition = \"2024\";\nimport\nweak \"ro/mid.proto\";\npackage ro.ext;\nimport \"google/protobuf/descriptor.proto\";\nextend google.protobuf.MessageOptions {\n  ro.mid.MidCfg ro_cfg = 50123;\n}\n")
	roMidSrc := []byte("edition = \"2024\";\nimport\nweak \"acme/cfg.proto\";\npackage ro.mid;\nexport message MidCfg { acme.Cfg sub = 1; }\n")
	cfgV1 := []byte("edition = \"2024\";\npackage acme;\nexport message Cfg { string alpha = 1; }\n")
	cfgV2 := []byte("edition = \"2024\";\npackage acme;\nexport message Cfg { string beta_live = 1; }\n")
	appSrc := []byte("edition = \"2024\";\npackage app;\nexport message M {\n  option (ro.ext.ro_cfg) = { sub: { b\n}\n")

	wsRO, err := New(Options{
		Resolver: source.MustNewMap(map[string][]byte{
			"ro/ext.proto":   roExtSrc,
			"ro/mid.proto":   roMidSrc,
			"acme/cfg.proto": cfgV1,
			"app/app.proto":  appSrc,
		}),
		Files:                  []string{"acme/cfg.proto", "app/app.proto"},
		ReadOnlyFiles:          []string{"ro/ext.proto", "ro/mid.proto"},
		IncludeStandardImports: true,
	})
	if err != nil {
		t.Fatalf("New(wsRO): %v", err)
	}
	off := bytes.Index(appSrc, []byte("{ b")) + len("{ b")
	if _, err := wsRO.Snapshot().Completions("app/app.proto", off); err != nil {
		t.Fatalf("wsRO v1 Completions: %v", err)
	}
	sRO2, err := wsRO.Snapshot().Update("acme/cfg.proto", cfgV2)
	if err != nil {
		t.Fatalf("wsRO Update(cfgV2): %v", err)
	}
	roItems, err := sRO2.Completions("app/app.proto", off)
	if err != nil {
		t.Fatalf("wsRO v2 Completions: %v", err)
	}
	if !slices.ContainsFunc(roItems, func(it CompletionItem) bool { return it.Label == "beta_live" }) {
		t.Fatalf("expected live field 'beta_live' across cross-newline invalid-modifier import, got %+v", roItems)
	}
}
