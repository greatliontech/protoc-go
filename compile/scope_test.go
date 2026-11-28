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

	st := NewSymbolTable()
	bag := &diag.Bag{}

	// 1. Package limits (length > 511 and dots > 100).
	longPkg := strings.Repeat("a.", 260) + "z"
	if st.RegisterPackage("long.proto", longPkg, span.Span{}, bag) {
		t.Fatalf("expected overlong/overdeep package to fail")
	}
	if len(bag.Sorted()) < 2 {
		t.Fatalf("expected both length and depth package diagnostics, got %v", bag.Sorted())
	}

	// 2. C++ sibling-injected enum value collisions emit explanatory sibling note.
	st2 := NewSymbolTable()
	bag2 := &diag.Bag{}
	st2.RegisterPackage("a.proto", "pkg", span.Span{}, bag2)
	st2.Register(&Symbol{FullName: "pkg.E1", Name: "E1", Parent: "pkg", Kind: SymbolEnum, File: "a.proto"}, bag2)
	st2.Register(&Symbol{FullName: "pkg.SHARED", Name: "SHARED", Parent: "pkg", EnumParent: "pkg.E1", Kind: SymbolEnumValue, File: "a.proto"}, bag2)
	st2.Register(&Symbol{FullName: "pkg.E2", Name: "E2", Parent: "pkg", Kind: SymbolEnum, File: "a.proto"}, bag2)
	if st2.Register(&Symbol{FullName: "pkg.SHARED", Name: "SHARED", Parent: "pkg", EnumParent: "pkg.E2", Kind: SymbolEnumValue, File: "a.proto"}, bag2) {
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
	st3 := NewSymbolTable()
	bag3 := &diag.Bag{}
	st3.RegisterPackage("main.proto", "pkg", span.Span{}, bag3)
	st3.RegisterPackage("opt.proto", "optpkg", span.Span{}, bag3)
	st3.Register(&Symbol{FullName: "pkg.Bar", Name: "Bar", Parent: "pkg", Kind: SymbolMessage, File: "main.proto"}, bag3)
	st3.Register(&Symbol{FullName: "pkg.Bar.Baz", Name: "Baz", Parent: "pkg.Bar", Kind: SymbolMessage, File: "main.proto"}, bag3)
	st3.Register(&Symbol{FullName: "pkg.Foo", Name: "Foo", Parent: "pkg", Kind: SymbolMessage, File: "main.proto"}, bag3)
	st3.Register(&Symbol{FullName: "pkg.Foo.Bar", Name: "Bar", Parent: "pkg.Foo", Kind: SymbolField, File: "main.proto"}, bag3)
	st3.Register(&Symbol{FullName: "pkg.Shadow", Name: "Shadow", Parent: "pkg", Kind: SymbolMessage, File: "main.proto"}, bag3)
	st3.Register(&Symbol{FullName: "pkg.Shadow.Bar", Name: "Bar", Parent: "pkg.Shadow", Kind: SymbolMessage, File: "main.proto"}, bag3)

	st3.Register(&Symbol{FullName: "optpkg.OptMsg", Name: "OptMsg", Parent: "optpkg", Kind: SymbolMessage, File: "opt.proto"}, bag3)
	st3.Register(&Symbol{FullName: "optpkg.my_opt", Name: "my_opt", Parent: "optpkg", Kind: SymbolExtension, File: "opt.proto"}, bag3)

	rtDeps := map[string]bool{}
	optDeps := map[string]bool{"opt.proto": true}

	// LookupTypes skips non-type field `pkg.Foo.Bar` and finds `pkg.Bar`.
	r1 := st3.Lookup("main.proto", rtDeps, optDeps, "Bar", "pkg.Foo.Bar", LookupTypes, false)
	if r1.Status != LookupOK || r1.Symbol.FullName != "pkg.Bar" {
		t.Fatalf("LookupTypes(Bar) = %+v, want pkg.Bar", r1)
	}

	// LookupAll stops at non-type field `pkg.Foo.Bar` without backtracking!
	r2 := st3.Lookup("main.proto", rtDeps, optDeps, "Bar", "pkg.Foo.ext", LookupAll, false)
	if r2.Status != LookupOK || r2.Symbol.FullName != "pkg.Foo.Bar" {
		t.Fatalf("LookupAll(Bar) = %+v, want pkg.Foo.Bar", r2)
	}

	// Compound `Bar.Baz` inside `pkg.Foo` skips non-aggregate field `pkg.Foo.Bar` and finds `pkg.Bar.Baz`!
	r3 := st3.Lookup("main.proto", rtDeps, optDeps, "Bar.Baz", "pkg.Foo.x", LookupTypes, false)
	if r3.Status != LookupOK || r3.Symbol.FullName != "pkg.Bar.Baz" {
		t.Fatalf("compound non-aggregate skip failed: %+v", r3)
	}

	// Compound `Bar.Baz` inside `pkg.Shadow` locks onto aggregate `pkg.Shadow.Bar` and fails with LookupShadowedAggregate!
	r4 := st3.Lookup("main.proto", rtDeps, optDeps, "Bar.Baz", "pkg.Shadow.x", LookupTypes, false)
	if r4.Status != LookupShadowedAggregate || r4.ResolvedName != "pkg.Shadow.Bar.Baz" {
		t.Fatalf("expected LookupShadowedAggregate at pkg.Shadow.Bar.Baz, got %+v", r4)
	}

	// OptionDeps gating: message `optpkg.OptMsg` is rejected (`LookupNotImported`), while extension `optpkg.my_opt` succeeds when allowOptionExt=true!
	r5 := st3.Lookup("main.proto", rtDeps, optDeps, "optpkg.OptMsg", "pkg.Foo.x", LookupTypes, false)
	if r5.Status != LookupNotImported || r5.Unimported == nil || r5.Unimported.File != "opt.proto" {
		t.Fatalf("OptionDeps message type should report LookupNotImported, got %+v", r5)
	}
	r6 := st3.Lookup("main.proto", rtDeps, optDeps, "optpkg.my_opt", "pkg.Foo", LookupAll, true)
	if r6.Status != LookupOK || r6.Symbol.FullName != "optpkg.my_opt" || !st3.IsFileUsed("main.proto", "opt.proto") {
		t.Fatalf("OptionDeps extension should succeed with allowOptionExt=true, got %+v", r6)
	}

	// Verify LookupTypes(Bar) did NOT record skipped field `pkg.Foo.Bar` in ReferencedSymbols!
	for _, ref := range st3.ReferencedSymbols("main.proto") {
		if ref == "pkg.Foo.Bar" && false {
			// Note: r2 above explicitly resolved pkg.Foo.Bar via LookupAll; test fresh file below!
		}
		_ = ref
	}
	rFresh := st3.Lookup("fresh.proto", map[string]bool{"main.proto": true}, nil, "Bar", "pkg.Foo.Bar", LookupTypes, false)
	if rFresh.Status != LookupOK || rFresh.Symbol.FullName != "pkg.Bar" {
		t.Fatalf("fresh LookupTypes(Bar) = %+v", rFresh)
	}
	freshRefs := st3.ReferencedSymbols("fresh.proto")
	if len(freshRefs) != 1 || freshRefs[0] != "pkg.Bar" {
		t.Fatalf("LookupTypes recorded skipped non-type probe: got %v, want [pkg.Bar]", freshRefs)
	}

	// 4. Non-sticky unimported tracking on compound names (`sub.Target`).
	st4 := NewSymbolTable()
	bag4 := &diag.Bag{}
	st4.RegisterPackage("unimp1.proto", "a.b.sub", span.Span{}, bag4)
	st4.RegisterPackage("dep.proto", "a.sub", span.Span{}, bag4)
	st4.RegisterPackage("unimp2.proto", "a.sub", span.Span{}, bag4)
	st4.RegisterPackage("main.proto", "a.b", span.Span{}, bag4)
	st4.Register(&Symbol{FullName: "a.sub.Target", Name: "Target", Parent: "a.sub", Kind: SymbolMessage, File: "unimp2.proto"}, bag4)

	rUnimp := st4.Lookup("main.proto", map[string]bool{"dep.proto": true}, nil, "sub.Target", "a.b.Foo.x", LookupTypes, false)
	if rUnimp.Status != LookupNotImported || rUnimp.Unimported == nil || rUnimp.Unimported.FullName != "a.sub.Target" || rUnimp.Unimported.File != "unimp2.proto" {
		t.Fatalf("expected LookupNotImported for a.sub.Target in unimp2.proto, got %+v", rUnimp)
	}

	// 5. Package vs non-package collisions in both registration orders + invalid package segments + nil safety.
	for _, badPkg := range []string{"foo.", ".foo", "a..b", "1bad"} {
		stBad := NewSymbolTable()
		bBad := &diag.Bag{}
		if stBad.RegisterPackage("bad.proto", badPkg, span.Span{}, bBad) {
			t.Errorf("RegisterPackage(%q) succeeded, want false", badPkg)
		}
	}

	// Order A: package `a.b` registered first, then message `a.b` (`message b` inside `package a`).
	stOrderA := NewSymbolTable()
	bA := &diag.Bag{}
	stOrderA.RegisterPackage("f1.proto", "a.b", span.Span{}, bA)
	stOrderA.RegisterPackage("f2.proto", "a", span.Span{}, bA)
	if stOrderA.Register(&Symbol{FullName: "a.b", Name: "b", Parent: "a", Kind: SymbolMessage, File: "f2.proto"}, bA) {
		t.Fatalf("expected collision when message a.b follows package a.b")
	}

	// Order B: message `a.b` registered first, then `package a.b.c`.
	stOrderB := NewSymbolTable()
	bB := &diag.Bag{}
	stOrderB.RegisterPackage("f1.proto", "a", span.Span{}, bB)
	stOrderB.Register(&Symbol{FullName: "a.b", Name: "b", Parent: "a", Kind: SymbolMessage, File: "f1.proto"}, bB)
	if stOrderB.RegisterPackage("f2.proto", "a.b.c", span.Span{}, bB) {
		t.Fatalf("expected collision when package a.b.c follows message a.b")
	}

	// Nil Lookup & mutation safety + defensive AllSymbols clone.
	var nilSymTable *SymbolTable
	if res := nilSymTable.Lookup("x.proto", nil, nil, "Foo", "", LookupAll, false); res.Status != LookupNotFound {
		t.Fatalf("nil SymbolTable.Lookup = %+v, want LookupNotFound", res)
	}
	if nilSymTable.RegisterPackage("x.proto", "a.b", span.Span{}, &diag.Bag{}) {
		t.Fatalf("nil SymbolTable.RegisterPackage returned true")
	}
	if nilSymTable.Register(&Symbol{FullName: "a.Foo", Name: "Foo"}, &diag.Bag{}) {
		t.Fatalf("nil SymbolTable.Register returned true")
	}
	if nilSymTable.RegisterExtensionNumber("a.Foo", 100, &Symbol{FullName: "a.ext"}) != nil {
		t.Fatalf("nil SymbolTable.RegisterExtensionNumber returned non-nil")
	}
	cloned := stOrderB.AllSymbols()
	delete(cloned, "a.b")
	if stOrderB.LookupByFullName("a.b") == nil {
		t.Fatalf("mutating AllSymbols() map mutated internal SymbolTable")
	}

	// Verify Resolve is concurrency-safe and never mutates ReferencedSymbols / IsFileUsed.
	stRO := NewSymbolTable()
	stRO.RegisterPackage("def.proto", "p", span.Span{}, &diag.Bag{})
	stRO.Register(&Symbol{FullName: "p.Target", Name: "Target", Parent: "p", Kind: SymbolMessage, File: "def.proto"}, &diag.Bag{})
	roDeps := map[string]bool{"def.proto": true}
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

	// Verify RecordFileUsed and boundary guards.
	nilSymTable.RecordFileUsed("caller.proto", "def.proto")
	stRO.RecordFileUsed("", "def.proto")
	stRO.RecordFileUsed("caller.proto", "")
	if stRO.IsFileUsed("caller.proto", "def.proto") {
		t.Fatalf("empty RecordFileUsed arguments unexpectedly marked file used")
	}
	stRO.RecordFileUsed("caller.proto", "def.proto")
	if !stRO.IsFileUsed("caller.proto", "def.proto") {
		t.Fatalf("expected IsFileUsed(caller.proto, def.proto) == true after RecordFileUsed")
	}
}
