package compile

import (
	"strings"
	"sync"
	"testing"

	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
)

func TestSymbolTablePackageLimitsSiblingEnumCollisionsAndLookupModes(t *testing.T) {
	t.Parallel()

	st := newSymbolTable()
	bag := &diag.Bag{}

	// 1. Package limits (length > 511 and dots > 100).
	longPkg := strings.Repeat("a.", 260) + "z"
	if st.registerPackage("long.proto", longPkg, span.Span{}, bag) {
		t.Fatalf("expected overlong/overdeep package to fail")
	}
	if len(bag.Sorted()) < 2 {
		t.Fatalf("expected both length and depth package diagnostics, got %v", bag.Sorted())
	}

	// 2. C++ sibling-injected enum value collisions emit explanatory sibling note.
	st2 := newSymbolTable()
	bag2 := &diag.Bag{}
	st2.registerPackage("a.proto", "pkg", span.Span{}, bag2)
	st2.register(&Symbol{FullName: "pkg.E1", Name: "E1", Parent: "pkg", Kind: SymbolEnum, File: "a.proto"}, bag2)
	st2.register(&Symbol{FullName: "pkg.SHARED", Name: "SHARED", Parent: "pkg", EnumParent: "pkg.E1", Kind: SymbolEnumValue, File: "a.proto"}, bag2)
	st2.register(&Symbol{FullName: "pkg.E2", Name: "E2", Parent: "pkg", Kind: SymbolEnum, File: "a.proto"}, bag2)
	if st2.register(&Symbol{FullName: "pkg.SHARED", Name: "SHARED", Parent: "pkg", EnumParent: "pkg.E2", Kind: SymbolEnumValue, File: "a.proto"}, bag2) {
		t.Fatalf("expected sibling enum value collision")
	}
	sawSiblingNote := false
	for _, d := range bag2.Sorted() {
		if d.Code == CodeSymbolEnumSibling {
			sawSiblingNote = true
		}
	}
	if !sawSiblingNote {
		t.Fatalf("missing CodeSymbolEnumSibling diagnostic: %v", bag2.Sorted())
	}

	// 3. LookupTypes vs LookupAll + non-aggregate skip + aggregate non-backtracking + OptionDeps gating.
	st3 := newSymbolTable()
	bag3 := &diag.Bag{}
	st3.registerPackage("main.proto", "pkg", span.Span{}, bag3)
	st3.registerPackage("opt.proto", "optpkg", span.Span{}, bag3)
	st3.register(&Symbol{FullName: "pkg.Bar", Name: "Bar", Parent: "pkg", Kind: SymbolMessage, File: "main.proto"}, bag3)
	st3.register(&Symbol{FullName: "pkg.Bar.Baz", Name: "Baz", Parent: "pkg.Bar", Kind: SymbolMessage, File: "main.proto"}, bag3)
	st3.register(&Symbol{FullName: "pkg.Foo", Name: "Foo", Parent: "pkg", Kind: SymbolMessage, File: "main.proto"}, bag3)
	st3.register(&Symbol{FullName: "pkg.Foo.Bar", Name: "Bar", Parent: "pkg.Foo", Kind: SymbolField, File: "main.proto"}, bag3)
	st3.register(&Symbol{FullName: "pkg.Shadow", Name: "Shadow", Parent: "pkg", Kind: SymbolMessage, File: "main.proto"}, bag3)
	st3.register(&Symbol{FullName: "pkg.Shadow.Bar", Name: "Bar", Parent: "pkg.Shadow", Kind: SymbolMessage, File: "main.proto"}, bag3)

	st3.register(&Symbol{FullName: "optpkg.OptMsg", Name: "OptMsg", Parent: "optpkg", Kind: SymbolMessage, File: "opt.proto"}, bag3)
	st3.register(&Symbol{FullName: "optpkg.my_opt", Name: "my_opt", Parent: "optpkg", Kind: SymbolExtension, File: "opt.proto"}, bag3)

	rtDeps := map[string]bool{}
	optDeps := map[string]bool{"opt.proto": true}

	// LookupTypes skips non-type field `pkg.Foo.Bar` and finds `pkg.Bar`.
	r1 := st3.lookup("main.proto", rtDeps, optDeps, "Bar", "pkg.Foo.Bar", LookupTypes, false)
	if r1.Status != LookupOK || r1.Symbol.FullName != "pkg.Bar" {
		t.Fatalf("LookupTypes(Bar) = %+v, want pkg.Bar", r1)
	}

	// LookupAll stops at non-type field `pkg.Foo.Bar` without backtracking!
	r2 := st3.lookup("main.proto", rtDeps, optDeps, "Bar", "pkg.Foo.ext", LookupAll, false)
	if r2.Status != LookupOK || r2.Symbol.FullName != "pkg.Foo.Bar" {
		t.Fatalf("LookupAll(Bar) = %+v, want pkg.Foo.Bar", r2)
	}

	// Compound `Bar.Baz` inside `pkg.Foo` skips non-aggregate field `pkg.Foo.Bar` and finds `pkg.Bar.Baz`!
	r3 := st3.lookup("main.proto", rtDeps, optDeps, "Bar.Baz", "pkg.Foo.x", LookupTypes, false)
	if r3.Status != LookupOK || r3.Symbol.FullName != "pkg.Bar.Baz" {
		t.Fatalf("compound non-aggregate skip failed: %+v", r3)
	}

	// Compound `Bar.Baz` inside `pkg.Shadow` locks onto aggregate `pkg.Shadow.Bar` and fails with LookupShadowedAggregate!
	r4 := st3.lookup("main.proto", rtDeps, optDeps, "Bar.Baz", "pkg.Shadow.x", LookupTypes, false)
	if r4.Status != LookupShadowedAggregate || r4.ResolvedName != "pkg.Shadow.Bar.Baz" {
		t.Fatalf("expected LookupShadowedAggregate at pkg.Shadow.Bar.Baz, got %+v", r4)
	}

	// OptionDeps gating: message `optpkg.OptMsg` is rejected (`LookupNotImported`), while extension `optpkg.my_opt` succeeds when allowOptionExt=true!
	r5 := st3.lookup("main.proto", rtDeps, optDeps, "optpkg.OptMsg", "pkg.Foo.x", LookupTypes, false)
	if r5.Status != LookupNotImported || r5.Unimported == nil || r5.Unimported.File != "opt.proto" {
		t.Fatalf("OptionDeps message type should report LookupNotImported, got %+v", r5)
	}
	r6 := st3.lookup("main.proto", rtDeps, optDeps, "optpkg.my_opt", "pkg.Foo", LookupAll, true)
	if r6.Status != LookupOK || r6.Symbol.FullName != "optpkg.my_opt" || !st3.IsFileUsed("main.proto", "opt.proto") {
		t.Fatalf("OptionDeps extension should succeed with allowOptionExt=true, got %+v", r6)
	}

	// Verify LookupTypes(Bar) did NOT record skipped field `pkg.Foo.Bar` in ReferencedSymbols!
	for _, ref := range st3.ReferencedSymbols("main.proto") {
		_ = ref
	}
	rFresh := st3.lookup("fresh.proto", map[string]bool{"main.proto": true}, nil, "Bar", "pkg.Foo.Bar", LookupTypes, false)
	if rFresh.Status != LookupOK || rFresh.Symbol.FullName != "pkg.Bar" {
		t.Fatalf("fresh LookupTypes(Bar) = %+v", rFresh)
	}
	freshRefs := st3.ReferencedSymbols("fresh.proto")
	if len(freshRefs) != 1 || freshRefs[0] != "pkg.Bar" {
		t.Fatalf("LookupTypes recorded skipped non-type probe: got %v, want [pkg.Bar]", freshRefs)
	}

	// 4. Non-sticky unimported tracking on compound names (`sub.Target`).
	st4 := newSymbolTable()
	bag4 := &diag.Bag{}
	st4.registerPackage("unimp1.proto", "a.b.sub", span.Span{}, bag4)
	st4.registerPackage("dep.proto", "a.sub", span.Span{}, bag4)
	st4.registerPackage("unimp2.proto", "a.sub", span.Span{}, bag4)
	st4.registerPackage("main.proto", "a.b", span.Span{}, bag4)
	st4.register(&Symbol{FullName: "a.sub.Target", Name: "Target", Parent: "a.sub", Kind: SymbolMessage, File: "unimp2.proto"}, bag4)

	rUnimp := st4.lookup("main.proto", map[string]bool{"dep.proto": true}, nil, "sub.Target", "a.b.Foo.x", LookupTypes, false)
	if rUnimp.Status != LookupNotImported || rUnimp.Unimported == nil || rUnimp.Unimported.FullName != "a.sub.Target" || rUnimp.Unimported.File != "unimp2.proto" {
		t.Fatalf("expected LookupNotImported for a.sub.Target in unimp2.proto, got %+v", rUnimp)
	}

	// 5. Package vs non-package collisions in both registration orders + invalid package segments + nil safety.
	for _, badPkg := range []string{"foo.", ".foo", "a..b", "1bad"} {
		stBad := newSymbolTable()
		bBad := &diag.Bag{}
		if stBad.registerPackage("bad.proto", badPkg, span.Span{}, bBad) {
			t.Errorf("registerPackage(%q) succeeded, want false", badPkg)
		}
	}

	// Order A: package `a.b` registered first, then message `a.b` (`message b` inside `package a`).
	stOrderA := newSymbolTable()
	bA := &diag.Bag{}
	stOrderA.registerPackage("f1.proto", "a.b", span.Span{}, bA)
	stOrderA.registerPackage("f2.proto", "a", span.Span{}, bA)
	if stOrderA.register(&Symbol{FullName: "a.b", Name: "b", Parent: "a", Kind: SymbolMessage, File: "f2.proto"}, bA) {
		t.Fatalf("expected collision when message a.b follows package a.b")
	}

	// Order B: message `a.b` registered first, then `package a.b.c`.
	stOrderB := newSymbolTable()
	bB := &diag.Bag{}
	stOrderB.registerPackage("f1.proto", "a", span.Span{}, bB)
	stOrderB.register(&Symbol{FullName: "a.b", Name: "b", Parent: "a", Kind: SymbolMessage, File: "f1.proto"}, bB)
	if stOrderB.registerPackage("f2.proto", "a.b.c", span.Span{}, bB) {
		t.Fatalf("expected collision when package a.b.c follows message a.b")
	}

	// Nil Lookup & mutation safety + defensive AllSymbols / Resolve value isolation.
	var nilSymTable *SymbolTable
	if res := nilSymTable.Resolve("x.proto", nil, nil, "Foo", "", LookupAll, false); res.Status != LookupNotFound {
		t.Fatalf("nil SymbolTable.Resolve = %+v, want LookupNotFound", res)
	}
	if _, ok := nilSymTable.LookupByFullName("a.b"); ok {
		t.Fatalf("nil SymbolTable.LookupByFullName returned true")
	}
	if _, ok := nilSymTable.LookupEnumValue("a.E", "V"); ok {
		t.Fatalf("nil SymbolTable.LookupEnumValue returned true")
	}
	if nilSymTable.registerPackage("x.proto", "a.b", span.Span{}, &diag.Bag{}) {
		t.Fatalf("nil SymbolTable.registerPackage returned true")
	}
	if nilSymTable.register(&Symbol{FullName: "a.Foo", Name: "Foo"}, &diag.Bag{}) {
		t.Fatalf("nil SymbolTable.register returned true")
	}
	if nilSymTable.registerExtensionNumber("a.Foo", 100, &Symbol{FullName: "a.ext"}) != nil {
		t.Fatalf("nil SymbolTable.registerExtensionNumber returned non-nil")
	}
	cloned := stOrderB.AllSymbols()
	delete(cloned, "a.b")
	if _, ok := stOrderB.LookupByFullName("a.b"); !ok {
		t.Fatalf("mutating AllSymbols() map mutated internal SymbolTable")
	}

	// Verify Resolve is concurrency-safe, never mutates ReferencedSymbols / IsFileUsed,
	// and returns defensive copies of Symbol / Unimported pointers.
	stRO := newSymbolTable()
	stRO.registerPackage("def.proto", "p", span.Span{}, &diag.Bag{})
	stRO.register(&Symbol{FullName: "p.Target", Name: "Target", Parent: "p", Kind: SymbolMessage, File: "def.proto"}, &diag.Bag{})
	roDeps := map[string]bool{"def.proto": true}
	resCopy := stRO.Resolve("caller.proto", roDeps, nil, "p.Target", "", LookupTypes, false)
	resCopy.Symbol.Name = "MUTATED"
	if orig, ok := stRO.LookupByFullName("p.Target"); !ok || orig.Name != "Target" {
		t.Fatalf("mutating Resolve().Symbol leaked into SymbolTable: %+v", orig)
	}
	unimpCopy := stRO.Resolve("caller.proto", nil, nil, "p.Target", "", LookupTypes, false)
	if unimpCopy.Status != LookupNotImported || unimpCopy.Unimported == nil {
		t.Fatalf("expected LookupNotImported, got %+v", unimpCopy)
	}
	unimpCopy.Unimported.Name = "MUTATED_UNIMP"
	if orig, ok := stRO.LookupByFullName("p.Target"); !ok || orig.Name != "Target" {
		t.Fatalf("mutating Resolve().Unimported leaked into SymbolTable: %+v", orig)
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			res := stRO.Resolve("caller.proto", roDeps, nil, "p.Target", "", LookupTypes, false)
			if res.Status != LookupOK || res.Symbol == nil || res.Symbol.FullName != "p.Target" {
				t.Errorf("worker %d: Resolve = %+v", id, res)
			}
		}(g)
	}
	wg.Wait()
	if len(stRO.ReferencedSymbols("caller.proto")) != 0 || stRO.IsFileUsed("caller.proto", "def.proto") {
		t.Fatalf("Resolve mutated SymbolTable reference tracking")
	}

	// Verify IsFileUsed boundary guards, read-only Resolve non-mutation, and lookup recording.
	if nilSymTable.IsFileUsed("caller.proto", "def.proto") {
		t.Fatalf("nil SymbolTable.IsFileUsed returned true")
	}
	if stRO.Resolve("caller.proto", roDeps, nil, "p.Target", "", LookupTypes, false).Status != LookupOK || stRO.IsFileUsed("caller.proto", "def.proto") {
		t.Fatalf("read-only Resolve unexpectedly marked file used")
	}
	stRO.lookup("", roDeps, nil, "p.Target", "", LookupTypes, false)
	if stRO.IsFileUsed("caller.proto", "def.proto") {
		t.Fatalf("empty fromFile lookup unexpectedly marked caller.proto file usage")
	}
	if stRO.lookup("caller.proto", roDeps, nil, "p.Target", "", LookupTypes, false).Status != LookupOK || !stRO.IsFileUsed("caller.proto", "def.proto") {
		t.Fatalf("expected IsFileUsed(caller.proto, def.proto) == true after recording lookup")
	}
}
