package protogen_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/internal/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

func TestMultigraphNilSafety(t *testing.T) {
	t.Parallel()

	var nilGraph *protogen.GeneratedMultigraph
	if fds := nilGraph.FileDescriptorSet(true); len(fds.GetFile()) != 0 {
		t.Fatalf("nil GeneratedMultigraph.FileDescriptorSet non-empty: %v", fds)
	}
	oracle := protogen.ComputeMultigraphOracle(nil)
	if oracle.HasCycle || len(oracle.Paths) != 0 {
		t.Fatalf("ComputeMultigraphOracle(nil) = %+v", oracle)
	}

	var nilOracle *protogen.MultigraphOracle
	if nilOracle.ReachableClosure([]string{"a.proto"}) != nil {
		t.Fatalf("nilOracle.ReachableClosure != nil")
	}
	if nilOracle.ReachableUnresolved([]string{"a.proto"}) != nil {
		t.Fatalf("nilOracle.ReachableUnresolved != nil")
	}
	if nilOracle.VisibleImports("a.proto") != nil {
		t.Fatalf("nilOracle.VisibleImports != nil")
	}
	if err := nilOracle.ValidatePostOrder(nil, nil); err != nil {
		t.Fatalf("nilOracle.ValidatePostOrder(nil, nil) = %v", err)
	}
	if err := nilOracle.ValidatePostOrder(nil, []string{"a.proto"}); !errors.Is(err, protogen.ErrInvalidPostOrder) {
		t.Fatalf("nilOracle.ValidatePostOrder(nil, non-empty) err = %v, want ErrInvalidPostOrder", err)
	}
}

func TestMultigraphGenDifferentialAgainstDescriptorSetAndTopologicalClosure(t *testing.T) {
	t.Parallel()

	type fatalTB interface {
		Helper()
		Fatalf(string, ...any)
	}

	checkAcyclicMultigraph := func(tb fatalTB, g *protogen.GeneratedMultigraph) {
		tb.Helper()
		oracle := protogen.ComputeMultigraphOracle(g)
		if oracle.HasCycle {
			tb.Fatalf("acyclic MultigraphConfig produced cycle: %v", oracle.CycleNodes)
		}
		for _, e := range g.Edges {
			if (e.IsPublic && e.IsWeak) || (e.IsPublic && e.IsOption) || (e.IsWeak && e.IsOption) {
				tb.Fatalf("non-exclusive edge modifiers: %+v", e)
			}
			fromSyntax := g.ByPath[e.From].Syntax
			if e.IsOption && !fromSyntax.SupportsOptionImport() {
				tb.Fatalf("IsOption edge emitted from %s (%s)", e.From, fromSyntax)
			}
			if e.IsWeak && !fromSyntax.SupportsWeakImport() {
				tb.Fatalf("IsWeak edge emitted from %s (%s)", e.From, fromSyntax)
			}
		}

		fds := g.FileDescriptorSet(false)
		set, err := descriptor.BuildFileDescriptorSet(fds, descriptor.DefaultBuildOptions())
		if err != nil {
			tb.Fatalf("BuildFileDescriptorSet failed on acyclic multigraph: %v", err)
		}

		allOrder := make([]string, 0, len(set.Files()))
		for _, f := range set.Files() {
			allOrder = append(allOrder, f.Path())
		}
		if err := oracle.ValidatePostOrder(oracle.Paths, allOrder); err != nil {
			tb.Fatalf("Set.Files() violated oracle post-order: %v", err)
		}

		// Differential check of TopologicalClosure and VisibleImportedFiles on every node.
		for _, nd := range g.Nodes {
			f, ok := set.FileByPath(nd.Path)
			if !ok {
				tb.Fatalf("missing built file %q", nd.Path)
			}
			closure := descriptor.TopologicalClosure([]protoreflect.FileDescriptor{f}, nil)
			closurePaths := make([]string, 0, len(closure))
			for _, cf := range closure {
				closurePaths = append(closurePaths, cf.Path())
			}
			if err := oracle.ValidatePostOrder([]string{nd.Path}, closurePaths); err != nil {
				tb.Fatalf("TopologicalClosure(%s) violated oracle post-order: %v", nd.Path, err)
			}

			var regImps []protoreflect.FileImport
			for i := 0; i < f.Imports().Len(); i++ {
				regImps = append(regImps, f.Imports().Get(i))
			}
			var optImps []protoreflect.FileImport
			oimps := descriptor.OptionImports(f)
			for i := 0; i < oimps.Len(); i++ {
				optImps = append(optImps, oimps.Get(i))
			}
			vis := descriptor.VisibleImportedFiles(regImps, optImps)
			gotVis := make([]string, 0, len(vis))
			for _, vf := range vis {
				gotVis = append(gotVis, vf.Path())
			}
			slices.Sort(gotVis)
			wantVis := oracle.VisibleImports(nd.Path)
			if !slices.Equal(gotVis, wantVis) {
				tb.Fatalf("VisibleImportedFiles(%s) = %v, want oracle %v", nd.Path, gotVis, wantVis)
			}
		}
	}

	cfg := protogen.DefaultMultigraphConfig()
	cfg.MinNodes = 1
	cfg.MaxNodes = 6
	cfg.MaxEdges = 12
	gen := protogen.MultigraphGen(cfg)

	// Deterministic edge-modifier witness verification across public, weak
	// (Proto2/Proto3/Edition2023), and option (Edition2024/Edition2026) imports.
	var (
		detPublic       bool
		detWeak         bool
		detOption       bool
		detWeakSyntaxes = make(map[protogen.SyntaxLevel]bool)
		detOptSyntaxes  = make(map[protogen.SyntaxLevel]bool)
	)
	witnessGen := protogen.MultigraphGen(protogen.MultigraphConfig{
		MinNodes:    4,
		MaxNodes:    6,
		MaxEdges:    16,
		AllowPublic: true,
		AllowWeak:   true,
		AllowOption: true,
	})
	for seed := 1; seed <= 32; seed++ {
		g := witnessGen.Example(seed)
		checkAcyclicMultigraph(t, g)
		for _, e := range g.Edges {
			fromSyn := g.ByPath[e.From].Syntax
			if e.IsPublic {
				detPublic = true
			}
			if e.IsWeak {
				detWeak = true
				detWeakSyntaxes[fromSyn] = true
			}
			if e.IsOption {
				detOption = true
				detOptSyntaxes[fromSyn] = true
			}
		}
	}
	if !detPublic || !detWeak || !detOption {
		t.Fatalf("deterministic multigraph witnesses missing modifier: public=%v weak=%v option=%v",
			detPublic, detWeak, detOption)
	}
	for _, wantWeakSyn := range []protogen.SyntaxLevel{protogen.Proto2, protogen.Proto3, protogen.Edition2023} {
		if !detWeakSyntaxes[wantWeakSyn] {
			t.Fatalf("deterministic multigraph witnesses did not exercise weak import from %s (got %v)", wantWeakSyn, detWeakSyntaxes)
		}
	}
	for _, wantOptSyn := range []protogen.SyntaxLevel{protogen.Edition2024, protogen.Edition2026} {
		if !detOptSyntaxes[wantOptSyn] {
			t.Fatalf("deterministic multigraph witnesses did not exercise option import from %s (got %v)", wantOptSyn, detOptSyntaxes)
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		g := gen.Draw(rt, "graph")
		checkAcyclicMultigraph(rt, g)
	})
}

func TestMultigraphGenCyclesParallelUnresolvedAndConflicts(t *testing.T) {
	t.Parallel()

	type fatalTB interface {
		Helper()
		Fatalf(string, ...any)
	}

	type buildOutcome struct {
		cleanBuild              bool
		hasParallel             bool
		hasUnresOption          bool
		hasUnresRuntime         bool
		hasUnresWeak            bool
		conflictRejectedCleanly bool
	}

	checkMultigraphAgainstDescriptorSet := func(tb fatalTB, g *protogen.GeneratedMultigraph) buildOutcome {
		tb.Helper()
		oracle := protogen.ComputeMultigraphOracle(g)
		fdsWithConflicts := g.FileDescriptorSet(true)
		if len(fdsWithConflicts.GetFile()) != len(g.Nodes)+len(g.Conflicts) {
			tb.Fatalf("FileDescriptorSet(true) len = %d, want %d",
				len(fdsWithConflicts.GetFile()), len(g.Nodes)+len(g.Conflicts))
		}

		type parallelKey struct {
			from   string
			to     string
			option bool
		}
		seenEdgeKeys := make(map[parallelKey]bool, len(g.Edges))
		var out buildOutcome
		var unresOptionEdges []protogen.MultigraphEdge

		for _, e := range g.Edges {
			if (e.IsPublic && e.IsWeak) || (e.IsPublic && e.IsOption) || (e.IsWeak && e.IsOption) {
				tb.Fatalf("non-exclusive edge modifiers: %+v", e)
			}
			fromSyntax := g.ByPath[e.From].Syntax
			if e.IsOption && !fromSyntax.SupportsOptionImport() {
				tb.Fatalf("IsOption edge emitted from %s (%s)", e.From, fromSyntax)
			}
			if e.IsWeak && !fromSyntax.SupportsWeakImport() {
				tb.Fatalf("IsWeak edge emitted from %s (%s)", e.From, fromSyntax)
			}
			pk := parallelKey{from: e.From, to: e.To, option: e.IsOption}
			if seenEdgeKeys[pk] {
				out.hasParallel = true
			}
			seenEdgeKeys[pk] = true

			if e.Unresolved {
				if e.IsOption {
					out.hasUnresOption = true
					unresOptionEdges = append(unresOptionEdges, e)
				} else {
					out.hasUnresRuntime = true
					if e.IsWeak {
						out.hasUnresWeak = true
					}
				}
			}
		}

		set, err := descriptor.BuildFileDescriptorSet(g.FileDescriptorSet(false), descriptor.DefaultBuildOptions())
		if oracle.HasCycle || out.hasUnresRuntime {
			isCycleErr := errors.Is(err, descriptor.ErrImportCycle)
			isUnresErr := errors.Is(err, descriptor.ErrUnresolvedImport)
			if (!isCycleErr && !isUnresErr) ||
				(!oracle.HasCycle && !isUnresErr) ||
				(!out.hasUnresRuntime && !isCycleErr) {
				tb.Fatalf("BuildFileDescriptorSet err = %v (cycle=%v unresRuntime=%v edges=%+v), want matching ErrImportCycle/ErrUnresolvedImport",
					err, oracle.HasCycle, out.hasUnresRuntime, g.Edges)
			}
			if oracle.HasCycle {
				if postErr := oracle.ValidatePostOrder(oracle.Paths, oracle.Paths); !errors.Is(postErr, protogen.ErrInvalidPostOrder) {
					tb.Fatalf("ValidatePostOrder on cyclic graph %v err = %v, want ErrInvalidPostOrder", oracle.CycleNodes, postErr)
				}
			}
		} else {
			if err != nil {
				tb.Fatalf("BuildFileDescriptorSet failed on clean graph (parallel=%v unresOpt=%v): %v",
					out.hasParallel, out.hasUnresOption, err)
			}
			out.cleanBuild = true
			builtOrder := make([]string, 0, len(set.Files()))
			for _, f := range set.Files() {
				builtOrder = append(builtOrder, f.Path())
			}
			if postErr := oracle.ValidatePostOrder(oracle.Paths, builtOrder); postErr != nil {
				tb.Fatalf("Set.Files() violated oracle post-order: %v", postErr)
			}
			for _, e := range unresOptionEdges {
				f, ok := set.FileByPath(e.From)
				if !ok {
					tb.Fatalf("missing built file %q", e.From)
				}
				foundPlaceholder := false
				oimps := descriptor.OptionImports(f)
				for i := 0; i < oimps.Len(); i++ {
					oi := oimps.Get(i)
					if oi.Path() == e.To && oi.IsPlaceholder() {
						foundPlaceholder = true
						break
					}
				}
				if !foundPlaceholder {
					tb.Fatalf("missing placeholder OptionImport %q on %q", e.To, e.From)
				}
			}
		}

		if len(g.Conflicts) > 0 {
			if _, confErr := descriptor.BuildFileDescriptorSet(fdsWithConflicts, descriptor.DefaultBuildOptions()); !errors.Is(confErr, descriptor.ErrDuplicateFile) {
				tb.Fatalf("BuildFileDescriptorSet(includeConflicts=true) err = %v, want ErrDuplicateFile (%d conflicts)",
					confErr, len(g.Conflicts))
			}
			if out.cleanBuild {
				out.conflictRejectedCleanly = true
			}
		}
		return out
	}

	fullCfg := protogen.DefaultMultigraphConfig()
	fullCfg.MinNodes = 1
	fullCfg.MaxNodes = 5
	fullCfg.MaxEdges = 10
	fullCfg.AllowCycles = true
	fullCfg.AllowParallelEdges = true
	fullCfg.AllowUnresolved = true
	fullCfg.MaxUnresolved = 3
	fullCfg.AllowConflicts = true
	fullCfg.MaxConflicts = 2
	fullGen := protogen.MultigraphGen(fullCfg)

	rapid.Check(t, func(rt *rapid.T) {
		g := fullGen.Draw(rt, "full_graph")
		checkMultigraphAgainstDescriptorSet(rt, g)
	})

	acyclicCfg := protogen.DefaultMultigraphConfig()
	acyclicCfg.MinNodes = 2
	acyclicCfg.MaxNodes = 5
	acyclicCfg.MaxEdges = 14
	acyclicCfg.AllowCycles = false
	acyclicCfg.AllowParallelEdges = true
	acyclicCfg.AllowUnresolved = true
	acyclicCfg.MaxUnresolved = 3
	acyclicCfg.AllowConflicts = true
	acyclicCfg.MaxConflicts = 2
	acyclicGen := protogen.MultigraphGen(acyclicCfg)

	rapid.Check(t, func(rt *rapid.T) {
		g := acyclicGen.Draw(rt, "acyclic_parallel_graph")
		checkMultigraphAgainstDescriptorSet(rt, g)
	})

	// Dedicated clean-build parallel + conflict multigraph sweep without runtime unresolved-import dilution.
	cleanParallelCfg := protogen.DefaultMultigraphConfig()
	cleanParallelCfg.MinNodes = 2
	cleanParallelCfg.MaxNodes = 5
	cleanParallelCfg.MaxEdges = 14
	cleanParallelCfg.AllowCycles = false
	cleanParallelCfg.AllowParallelEdges = true
	cleanParallelCfg.AllowUnresolved = false
	cleanParallelCfg.AllowConflicts = true
	cleanParallelCfg.MaxConflicts = 2
	cleanParallelGen := protogen.MultigraphGen(cleanParallelCfg)

	rapid.Check(t, func(rt *rapid.T) {
		g := cleanParallelGen.Draw(rt, "clean_parallel_graph")
		out := checkMultigraphAgainstDescriptorSet(rt, g)
		if !out.cleanBuild {
			rt.Fatalf("expected clean build on acyclic resolved multigraph")
		}
	})

	// Deterministic regime controls guaranteeing 100% seed-independent verification of every multigraph regime.
	makeNode := func(idx int, path, pkg string, syn protogen.SyntaxLevel, fdp *descriptorpb.FileDescriptorProto) protogen.MultigraphNode {
		return protogen.MultigraphNode{Index: idx, Path: path, Package: pkg, Syntax: syn, Proto: fdp}
	}
	makeGraph := func(nodes []protogen.MultigraphNode, edges []protogen.MultigraphEdge, conflicts []*descriptorpb.FileDescriptorProto) *protogen.GeneratedMultigraph {
		byPath := make(map[string]protogen.MultigraphNode, len(nodes))
		for _, n := range nodes {
			byPath[n.Path] = n
		}
		return &protogen.GeneratedMultigraph{Nodes: nodes, ByPath: byPath, Edges: edges, Conflicts: conflicts}
	}

	// 1. Pure cycle rejection (zero unresolved edges).
	if out := checkMultigraphAgainstDescriptorSet(t, makeGraph(
		[]protogen.MultigraphNode{
			makeNode(0, "a.proto", "p0", protogen.Proto3, &descriptorpb.FileDescriptorProto{Name: proto.String("a.proto"), Package: proto.String("p0"), Syntax: proto.String("proto3"), Dependency: []string{"b.proto"}}),
			makeNode(1, "b.proto", "p1", protogen.Proto3, &descriptorpb.FileDescriptorProto{Name: proto.String("b.proto"), Package: proto.String("p1"), Syntax: proto.String("proto3"), Dependency: []string{"a.proto"}}),
		},
		[]protogen.MultigraphEdge{{From: "a.proto", To: "b.proto"}, {From: "b.proto", To: "a.proto"}},
		nil,
	)); out.cleanBuild || out.hasUnresRuntime {
		t.Fatalf("pure cycle regime outcome = %+v, want cleanBuild=false hasUnresRuntime=false", out)
	}

	// 2. Clean parallel edges + clean unresolved option_dependency placeholder + conflict-only rejection.
	if out := checkMultigraphAgainstDescriptorSet(t, makeGraph(
		[]protogen.MultigraphNode{
			makeNode(0, "base.proto", "p0", protogen.Edition2024, &descriptorpb.FileDescriptorProto{Name: proto.String("base.proto"), Package: proto.String("p0"), Syntax: proto.String("editions"), Edition: descriptorpb.Edition_EDITION_2024.Enum()}),
			makeNode(1, "top.proto", "p1", protogen.Edition2024, &descriptorpb.FileDescriptorProto{
				Name:             proto.String("top.proto"),
				Package:          proto.String("p1"),
				Syntax:           proto.String("editions"),
				Edition:          descriptorpb.Edition_EDITION_2024.Enum(),
				Dependency:       []string{"base.proto", "base.proto"},
				OptionDependency: []string{"missing_opt.proto"},
			}),
		},
		[]protogen.MultigraphEdge{
			{From: "top.proto", To: "base.proto"},
			{From: "top.proto", To: "base.proto", IsPublic: true},
			{From: "top.proto", To: "missing_opt.proto", IsOption: true, Unresolved: true},
		},
		[]*descriptorpb.FileDescriptorProto{
			{Name: proto.String("base.proto"), Package: proto.String("p0_conflict"), Syntax: proto.String("proto3")},
		},
	)); !out.cleanBuild || !out.hasParallel || !out.hasUnresOption || !out.conflictRejectedCleanly {
		t.Fatalf("clean parallel + unresolved option + conflict regime outcome = %+v", out)
	}

	// 3. Unresolved runtime and weak imports rejected.
	if out := checkMultigraphAgainstDescriptorSet(t, makeGraph(
		[]protogen.MultigraphNode{
			makeNode(0, "w.proto", "p0", protogen.Proto2, &descriptorpb.FileDescriptorProto{
				Name:           proto.String("w.proto"),
				Package:        proto.String("p0"),
				Syntax:         proto.String("proto2"),
				Dependency:     []string{"missing_req.proto", "missing_weak.proto"},
				WeakDependency: []int32{1},
			}),
		},
		[]protogen.MultigraphEdge{
			{From: "w.proto", To: "missing_req.proto", Unresolved: true},
			{From: "w.proto", To: "missing_weak.proto", IsWeak: true, Unresolved: true},
		},
		nil,
	)); out.cleanBuild || !out.hasUnresRuntime || !out.hasUnresWeak {
		t.Fatalf("unresolved runtime + weak regime outcome = %+v", out)
	}

	plainGen := protogen.MultigraphGen(protogen.MultigraphConfig{
		MinNodes:        2,
		MaxNodes:        4,
		MaxEdges:        8,
		AllowUnresolved: true,
		MaxUnresolved:   2,
	})
	rapid.Check(t, func(rt *rapid.T) {
		g := plainGen.Draw(rt, "plain_graph")
		for _, e := range g.Edges {
			if e.IsPublic || e.IsWeak || e.IsOption {
				rt.Fatalf("plain MultigraphConfig emitted modified edge: %+v", e)
			}
		}
	})
}

func TestMultigraphOraclePostOrderRejectsInvalidOrders(t *testing.T) {
	t.Parallel()

	twoNode := &protogen.GeneratedMultigraph{
		Nodes: []protogen.MultigraphNode{
			{Index: 0, Path: "node_0.proto", Package: "graph.n0", Syntax: protogen.Proto3},
			{Index: 1, Path: "node_1.proto", Package: "graph.n1", Syntax: protogen.Proto3},
		},
		Edges: []protogen.MultigraphEdge{
			{From: "node_1.proto", To: "node_0.proto"},
		},
	}
	oracle := protogen.ComputeMultigraphOracle(twoNode)
	if err := oracle.ValidatePostOrder(oracle.Paths, []string{"node_0.proto", "node_0.proto"}); !errors.Is(err, protogen.ErrInvalidPostOrder) {
		t.Fatalf("duplicate rejection err = %v, want ErrInvalidPostOrder", err)
	}
	if err := oracle.ValidatePostOrder(oracle.Paths, []string{"node_0.proto"}); !errors.Is(err, protogen.ErrInvalidPostOrder) {
		t.Fatalf("missing node rejection err = %v, want ErrInvalidPostOrder", err)
	}
	if err := oracle.ValidatePostOrder(oracle.Paths, []string{"node_1.proto", "node_0.proto"}); !errors.Is(err, protogen.ErrInvalidPostOrder) {
		t.Fatalf("reversed dependency order rejection err = %v, want ErrInvalidPostOrder", err)
	}
	if err := oracle.ValidatePostOrder(oracle.Paths, []string{"node_0.proto", "node_1.proto"}); err != nil {
		t.Fatalf("valid post-order rejected: %v", err)
	}
}

func TestMultigraphGenShrinksToMinimalCounterexamples(t *testing.T) {
	t.Chdir(t.TempDir())

	t.Run("cycle_property_shrinks_to_1_or_2_nodes_and_minimal_edges", func(t *testing.T) {
		cfg := protogen.DefaultMultigraphConfig()
		cfg.MinNodes = 1
		cfg.MaxNodes = 6
		cfg.MaxEdges = 12
		cfg.AllowCycles = true
		gen := protogen.MultigraphGen(cfg)

		var shrunk *protogen.GeneratedMultigraph
		capTB := &shrinkCaptureTB{name: "TestMultigraphCycleShrink"}
		rapid.Check(capTB, func(rt *rapid.T) {
			g := gen.Draw(rt, "graph")
			shrunk = g
			oracle := protogen.ComputeMultigraphOracle(g)
			if oracle.HasCycle {
				rt.Fatalf("cycle detected")
			}
		})
		if !capTB.Failed() || shrunk == nil {
			t.Fatalf("expected cycle to be found")
		}
		if len(shrunk.Nodes) > 2 || len(shrunk.Edges) > len(shrunk.Nodes) || len(shrunk.Edges) == 0 {
			t.Fatalf("cycle counterexample did not shrink to minimal 1-2 node cycle: nodes=%d edges=%+v",
				len(shrunk.Nodes), shrunk.Edges)
		}
		for _, e := range shrunk.Edges {
			if e.IsPublic || e.IsWeak || e.IsOption {
				t.Fatalf("shrunk cycle edge retained unnecessary modifier flags: %+v", e)
			}
		}
	})

	t.Run("distinct_reachability_shrinks_to_2_nodes_1_edge", func(t *testing.T) {
		cfg := protogen.DefaultMultigraphConfig()
		cfg.MinNodes = 1
		cfg.MaxNodes = 6
		cfg.MaxEdges = 12
		gen := protogen.MultigraphGen(cfg)

		var shrunk *protogen.GeneratedMultigraph
		capTB := &shrinkCaptureTB{name: "TestMultigraphEdgeShrink"}
		rapid.Check(capTB, func(rt *rapid.T) {
			g := gen.Draw(rt, "graph")
			shrunk = g
			oracle := protogen.ComputeMultigraphOracle(g)
			for u := range len(oracle.Paths) {
				for v := range len(oracle.Paths) {
					if u != v && oracle.AllReach[u][v] {
						rt.Fatalf("distinct reachability")
					}
				}
			}
		})
		if !capTB.Failed() || shrunk == nil {
			t.Fatalf("expected distinct reachability to be found")
		}
		if len(shrunk.Nodes) != 2 || len(shrunk.Edges) != 1 {
			t.Fatalf("shrunk graph = (%d nodes, %d edges), want (2 nodes, 1 edge)",
				len(shrunk.Nodes), len(shrunk.Edges))
		}
		if e := shrunk.Edges[0]; e.IsPublic || e.IsWeak || e.IsOption {
			t.Fatalf("shrunk reachability edge retained modifier flags: %+v", e)
		}
	})

	t.Run("edition_2024_plus_option_edge_shrinks_to_plain_import", func(t *testing.T) {
		cfg := protogen.DefaultMultigraphConfig()
		cfg.MinNodes = 2
		cfg.MaxNodes = 6
		cfg.MaxEdges = 12
		gen := protogen.MultigraphGen(cfg)

		var shrunk *protogen.GeneratedMultigraph
		startedFromOption := false
		capTB := &shrinkCaptureTB{name: "TestMultigraphEdition2024OptionEdgeShrink"}
		rapid.Check(capTB, func(rt *rapid.T) {
			g := gen.Draw(rt, "graph")
			if !startedFromOption {
				hasOpt := false
				for _, e := range g.Edges {
					if e.IsOption {
						hasOpt = true
						break
					}
				}
				if !hasOpt {
					return
				}
				startedFromOption = true
			}
			oracle := protogen.ComputeMultigraphOracle(g)
			for u, p := range oracle.Paths {
				if !g.ByPath[p].Syntax.SupportsOptionImport() {
					continue
				}
				for v := range len(oracle.Paths) {
					if u != v && oracle.AllReach[u][v] {
						shrunk = g
						rt.Fatalf("edition 2024+ reachability")
					}
				}
			}
		})
		if !capTB.Failed() || shrunk == nil {
			t.Fatalf("expected Edition 2024+ option-import counterexample to be found")
		}
		if len(shrunk.Nodes) != 2 || len(shrunk.Edges) != 1 {
			t.Fatalf("shrunk graph = (%d nodes, %d edges), want (2 nodes, 1 edge)",
				len(shrunk.Nodes), len(shrunk.Edges))
		}
		e := shrunk.Edges[0]
		if fromSyntax := shrunk.ByPath[e.From].Syntax; !fromSyntax.SupportsOptionImport() {
			t.Fatalf("shrunk importer syntax = %s, want option-import-capable edition (2024+)", fromSyntax)
		}
		if e.IsPublic || e.IsWeak || e.IsOption {
			t.Fatalf("shrunk Edition 2024+ edge retained modifier flags: %+v", e)
		}
	})
}
