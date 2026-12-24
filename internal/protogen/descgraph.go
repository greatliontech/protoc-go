package protogen

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

// ErrInvalidPostOrder marks a topological post-order validation failure in
// MultigraphOracle.ValidatePostOrder.
var ErrInvalidPostOrder = errors.New("protogen: invalid topological post-order")

// MultigraphConfig configures MultigraphGen for descriptor graph, closure, and
// set-builder property testing.
type MultigraphConfig struct {
	MinNodes           int
	MaxNodes           int
	MaxEdges           int
	AllowCycles        bool
	AllowParallelEdges bool
	AllowPublic        bool
	AllowWeak          bool
	AllowOption        bool
	AllowUnresolved    bool
	MaxUnresolved      int
	AllowConflicts     bool
	MaxConflicts       int
}

// DefaultMultigraphConfig returns an acyclic resolved multigraph configuration
// enabling public, weak, and option dependency edges.
func DefaultMultigraphConfig() MultigraphConfig {
	return MultigraphConfig{
		MinNodes:    1,
		MaxNodes:    6,
		MaxEdges:    10,
		AllowPublic: true,
		AllowWeak:   true,
		AllowOption: true,
	}
}

// MultigraphEdge describes one directed import edge from From to To.
type MultigraphEdge struct {
	From       string
	To         string
	IsPublic   bool
	IsWeak     bool
	IsOption   bool
	Unresolved bool
}

// MultigraphNode describes one file vertex in a GeneratedMultigraph.
type MultigraphNode struct {
	Index   int
	Path    string
	Package string
	Syntax  SyntaxLevel
	Proto   *descriptorpb.FileDescriptorProto
}

// GeneratedMultigraph holds a generated descriptor dependency multigraph
// together with its synthesized FileDescriptorProto set and optional
// conflicting per-path descriptor definitions.
type GeneratedMultigraph struct {
	Nodes     []MultigraphNode
	ByPath    map[string]MultigraphNode
	Edges     []MultigraphEdge
	Conflicts []*descriptorpb.FileDescriptorProto
}

// FileDescriptorSet returns a fresh FileDescriptorSet containing Clones of
// every node's FileDescriptorProto (and appending Conflicts when
// includeConflicts is true).
func (g *GeneratedMultigraph) FileDescriptorSet(includeConflicts bool) *descriptorpb.FileDescriptorSet {
	if g == nil {
		return &descriptorpb.FileDescriptorSet{}
	}
	capHint := len(g.Nodes)
	if includeConflicts {
		capHint += len(g.Conflicts)
	}
	files := make([]*descriptorpb.FileDescriptorProto, 0, capHint)
	for _, n := range g.Nodes {
		files = append(files, proto.Clone(n.Proto).(*descriptorpb.FileDescriptorProto))
	}
	if includeConflicts {
		for _, c := range g.Conflicts {
			files = append(files, proto.Clone(c).(*descriptorpb.FileDescriptorProto))
		}
	}
	return &descriptorpb.FileDescriptorSet{File: files}
}

type rawGraphNodePlan struct {
	syntax SyntaxLevel
}

type rawGraphEdgePlan struct {
	kind     ImportKind
	fromFrac uint16
	toFrac   uint16
}

type rawUnresolvedEdgePlan struct {
	kind        ImportKind
	fromFrac    uint16
	missingSlot int
}

type rawConflictPlan struct {
	nodeFrac    uint16
	altFieldTag int32
}

// MultigraphGen generates descriptor dependency multigraphs using explicit
// rapid.SliceOfN node and edge collections, rapid.SampledFrom edge kinds, and
// ScaleFrac fractional vertex selection with zero modulo wrap-around or
// percentage-threshold IntRange draws.
func MultigraphGen(cfg MultigraphConfig) *rapid.Generator[*GeneratedMultigraph] {
	minNodes := max(cfg.MinNodes, 1)
	maxNodes := max(cfg.MaxNodes, minNodes)
	maxEdges := max(cfg.MaxEdges, 0)
	maxUnres := max(cfg.MaxUnresolved, 0)
	maxConf := max(cfg.MaxConflicts, 0)

	allowedEdgeKinds := []ImportKind{ImportNormal}
	if cfg.AllowPublic {
		allowedEdgeKinds = append(allowedEdgeKinds, ImportPublic)
	}
	if cfg.AllowWeak {
		allowedEdgeKinds = append(allowedEdgeKinds, ImportWeak)
	}
	if cfg.AllowOption {
		allowedEdgeKinds = append(allowedEdgeKinds, ImportOption)
	}
	edgeKindGen := rapid.SampledFrom(allowedEdgeKinds)

	allowedUnresKinds := []ImportKind{ImportNormal}
	if cfg.AllowWeak {
		allowedUnresKinds = append(allowedUnresKinds, ImportWeak)
	}
	if cfg.AllowOption {
		allowedUnresKinds = append(allowedUnresKinds, ImportOption)
	}
	unresKindGen := rapid.SampledFrom(allowedUnresKinds)

	nodePlanGen := rapid.Custom(func(rt *rapid.T) rawGraphNodePlan {
		return rawGraphNodePlan{
			syntax: SyntaxLevelGen().Draw(rt, "node_syntax"),
		}
	})

	edgePlanGen := rapid.Custom(func(rt *rapid.T) rawGraphEdgePlan {
		return rawGraphEdgePlan{
			kind:     edgeKindGen.Draw(rt, "edge_kind"),
			fromFrac: FracGen().Draw(rt, "edge_from"),
			toFrac:   FracGen().Draw(rt, "edge_to"),
		}
	})

	unresPlanGen := rapid.Custom(func(rt *rapid.T) rawUnresolvedEdgePlan {
		return rawUnresolvedEdgePlan{
			kind:        unresKindGen.Draw(rt, "unres_kind"),
			fromFrac:    FracGen().Draw(rt, "unres_from"),
			missingSlot: rapid.IntRange(0, 3).Draw(rt, "unres_slot"),
		}
	})

	confPlanGen := rapid.Custom(func(rt *rapid.T) rawConflictPlan {
		return rawConflictPlan{
			nodeFrac:    FracGen().Draw(rt, "conflict_node"),
			altFieldTag: int32(rapid.IntRange(2, 50).Draw(rt, "conflict_tag")),
		}
	})

	return rapid.Custom(func(rt *rapid.T) *GeneratedMultigraph {
		nodePlans := rapid.SliceOfN(nodePlanGen, minNodes, maxNodes).Draw(rt, "nodes")
		edgePlans := rapid.SliceOfN(edgePlanGen, 0, maxEdges).Draw(rt, "edges")

		var unresPlans []rawUnresolvedEdgePlan
		if cfg.AllowUnresolved && maxUnres > 0 {
			unresPlans = rapid.SliceOfN(unresPlanGen, 0, maxUnres).Draw(rt, "unresolved_edges")
		}
		var confPlans []rawConflictPlan
		if cfg.AllowConflicts && maxConf > 0 {
			confPlans = rapid.SliceOfN(confPlanGen, 0, maxConf).Draw(rt, "conflicts")
		}

		n := len(nodePlans)
		nodes := make([]MultigraphNode, n)
		byPath := make(map[string]MultigraphNode, n)
		for i, np := range nodePlans {
			p := "node_" + strconv.Itoa(i) + ".proto"
			pkg := "graph.n" + strconv.Itoa(i)
			fdp := buildNodeFileDescriptorProto(i, p, pkg, np.syntax, "value_a", 1)
			nodes[i] = MultigraphNode{
				Index:   i,
				Path:    p,
				Package: pkg,
				Syntax:  np.syntax,
				Proto:   fdp,
			}
		}

		type edgeKey struct {
			from   int
			to     int
			option bool
		}
		seenEdges := make(map[edgeKey]bool, len(edgePlans))
		var edges []MultigraphEdge

		if cfg.AllowCycles || n >= 2 {
			for _, ep := range edgePlans {
				var fromIdx, toIdx int
				if cfg.AllowCycles {
					fromIdx = ScaleFrac(ep.fromFrac, n)
					toIdx = ScaleFrac(ep.toFrac, n)
				} else {
					fromIdx = 1 + ScaleFrac(ep.fromFrac, n-1)
					toIdx = ScaleFrac(ep.toFrac, fromIdx)
				}
				isOpt := ep.kind == ImportOption && nodes[fromIdx].Syntax.SupportsOptionImport()
				isPub := ep.kind == ImportPublic
				isWk := ep.kind == ImportWeak && nodes[fromIdx].Syntax.SupportsWeakImport()

				key := edgeKey{from: fromIdx, to: toIdx, option: isOpt}
				if !cfg.AllowParallelEdges && seenEdges[key] {
					continue
				}
				seenEdges[key] = true

				edge := MultigraphEdge{
					From:     nodes[fromIdx].Path,
					To:       nodes[toIdx].Path,
					IsPublic: isPub,
					IsWeak:   isWk,
					IsOption: isOpt,
				}
				edges = append(edges, edge)
				appendEdgeToDescriptor(nodes[fromIdx].Proto, edge)
			}
		}

		type unresKey struct {
			from   int
			target string
			option bool
		}
		seenUnres := make(map[unresKey]bool, len(unresPlans))
		for _, up := range unresPlans {
			fromIdx := ScaleFrac(up.fromFrac, n)
			target := "missing_" + strconv.Itoa(up.missingSlot) + ".proto"
			isOpt := up.kind == ImportOption && nodes[fromIdx].Syntax.SupportsOptionImport()
			isWk := up.kind == ImportWeak && nodes[fromIdx].Syntax.SupportsWeakImport()

			uk := unresKey{from: fromIdx, target: target, option: isOpt}
			if !cfg.AllowParallelEdges && seenUnres[uk] {
				continue
			}
			seenUnres[uk] = true

			edge := MultigraphEdge{
				From:       nodes[fromIdx].Path,
				To:         target,
				IsWeak:     isWk,
				IsOption:   isOpt,
				Unresolved: true,
			}
			edges = append(edges, edge)
			appendEdgeToDescriptor(nodes[fromIdx].Proto, edge)
		}

		for _, nd := range nodes {
			byPath[nd.Path] = nd
		}

		var conflicts []*descriptorpb.FileDescriptorProto
		for idx, cp := range confPlans {
			targetNode := nodes[ScaleFrac(cp.nodeFrac, n)]
			altField := "conflict_field_" + strconv.Itoa(idx)
			altProto := buildNodeFileDescriptorProto(
				targetNode.Index,
				targetNode.Path,
				targetNode.Package+"_conflict",
				targetNode.Syntax,
				altField,
				cp.altFieldTag,
			)
			conflicts = append(conflicts, altProto)
		}

		return &GeneratedMultigraph{
			Nodes:     nodes,
			ByPath:    byPath,
			Edges:     edges,
			Conflicts: conflicts,
		}
	})
}

func buildNodeFileDescriptorProto(
	idx int,
	path string,
	pkg string,
	level SyntaxLevel,
	fieldName string,
	fieldTag int32,
) *descriptorpb.FileDescriptorProto {
	fdp := &descriptorpb.FileDescriptorProto{
		Name:    proto.String(path),
		Package: proto.String(pkg),
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("NodeMsg" + strconv.Itoa(idx)),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:   proto.String(fieldName),
						Number: proto.Int32(fieldTag),
						Label:  descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:   descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(),
					},
				},
			},
		},
	}
	switch level {
	case Proto2:
		// Omit Syntax field for canonical Proto2 FileDescriptorProto representation.
	case Proto3:
		fdp.Syntax = proto.String("proto3")
	default:
		fdp.Syntax = proto.String("editions")
		ed := level.DescriptorEdition()
		fdp.Edition = &ed
	}
	return fdp
}

func appendEdgeToDescriptor(fdp *descriptorpb.FileDescriptorProto, edge MultigraphEdge) {
	if edge.IsOption {
		fdp.OptionDependency = append(fdp.OptionDependency, edge.To)
		return
	}
	depIdx := int32(len(fdp.Dependency))
	fdp.Dependency = append(fdp.Dependency, edge.To)
	if edge.IsPublic {
		fdp.PublicDependency = append(fdp.PublicDependency, depIdx)
	}
	if edge.IsWeak {
		fdp.WeakDependency = append(fdp.WeakDependency, depIdx)
	}
}

// MultigraphOracle holds exact reference reachability, public/option
// visibility, cycle, and unresolved-import relations computed via pure
// Floyd-Warshall matrix closure independently of DFS algorithms.
type MultigraphOracle struct {
	Paths        []string
	IndexByPath  map[string]int
	AllReach     [][]bool
	RuntimeReach [][]bool
	PublicReach  [][]bool
	HasCycle     bool
	CycleNodes   []string

	directResolved   [][]bool
	directUnresolved map[int][]string
}

// ComputeMultigraphOracle computes exact transitive closures and cycle facts
// over g using Floyd-Warshall boolean matrix multiplication.
func ComputeMultigraphOracle(g *GeneratedMultigraph) *MultigraphOracle {
	if g == nil || len(g.Nodes) == 0 {
		return &MultigraphOracle{IndexByPath: map[string]int{}}
	}
	n := len(g.Nodes)
	paths := make([]string, n)
	idxByPath := make(map[string]int, n)
	for i, nd := range g.Nodes {
		paths[i] = nd.Path
		idxByPath[nd.Path] = i
	}

	allReach := makeBoolMatrix(n)
	runtimeReach := makeBoolMatrix(n)
	publicReach := makeBoolMatrix(n)
	directResolved := makeBoolMatrix(n)
	directUnresolved := make(map[int][]string)

	for _, e := range g.Edges {
		u, okU := idxByPath[e.From]
		if !okU {
			continue
		}
		if e.Unresolved {
			if !slices.Contains(directUnresolved[u], e.To) {
				directUnresolved[u] = append(directUnresolved[u], e.To)
			}
			continue
		}
		v, okV := idxByPath[e.To]
		if !okV {
			if !slices.Contains(directUnresolved[u], e.To) {
				directUnresolved[u] = append(directUnresolved[u], e.To)
			}
			continue
		}
		directResolved[u][v] = true
		allReach[u][v] = true
		if !e.IsOption {
			runtimeReach[u][v] = true
			if e.IsPublic {
				publicReach[u][v] = true
			}
		}
	}

	floydWarshall(allReach)
	floydWarshall(runtimeReach)
	floydWarshall(publicReach)

	var cycleNodes []string
	for i := range n {
		if allReach[i][i] {
			cycleNodes = append(cycleNodes, paths[i])
		}
	}
	slices.Sort(cycleNodes)

	return &MultigraphOracle{
		Paths:            paths,
		IndexByPath:      idxByPath,
		AllReach:         allReach,
		RuntimeReach:     runtimeReach,
		PublicReach:      publicReach,
		HasCycle:         len(cycleNodes) > 0,
		CycleNodes:       cycleNodes,
		directResolved:   directResolved,
		directUnresolved: directUnresolved,
	}
}

func makeBoolMatrix(n int) [][]bool {
	m := make([][]bool, n)
	for i := range n {
		m[i] = make([]bool, n)
	}
	return m
}

func floydWarshall(reach [][]bool) {
	n := len(reach)
	for k := range n {
		for i := range n {
			if !reach[i][k] {
				continue
			}
			for j := range n {
				if reach[k][j] {
					reach[i][j] = true
				}
			}
		}
	}
}

// ReachableClosure returns the sorted set of resolved node paths reachable from
// entries (including entries themselves) across both regular and option edges.
func (o *MultigraphOracle) ReachableClosure(entries []string) []string {
	if o == nil {
		return nil
	}
	included := make([]bool, len(o.Paths))
	for _, entry := range entries {
		u, ok := o.IndexByPath[entry]
		if !ok {
			continue
		}
		included[u] = true
		for v := range len(o.Paths) {
			if o.AllReach[u][v] {
				included[v] = true
			}
		}
	}
	var out []string
	for i, ok := range included {
		if ok {
			out = append(out, o.Paths[i])
		}
	}
	slices.Sort(out)
	return out
}

// ReachableUnresolved returns the sorted set of unresolved import target paths
// directly referenced by any resolved node in ReachableClosure(entries).
func (o *MultigraphOracle) ReachableUnresolved(entries []string) []string {
	if o == nil {
		return nil
	}
	var out []string
	for _, p := range o.ReachableClosure(entries) {
		u := o.IndexByPath[p]
		for _, miss := range o.directUnresolved[u] {
			if !slices.Contains(out, miss) {
				out = append(out, miss)
			}
		}
	}
	slices.Sort(out)
	return out
}

// VisibleImports returns the sorted set of resolved node paths visible to
// nodePath via direct regular or option imports plus transitive public regular
// imports (`import public` never forwards transitive `import option`).
func (o *MultigraphOracle) VisibleImports(nodePath string) []string {
	if o == nil {
		return nil
	}
	u, ok := o.IndexByPath[nodePath]
	if !ok {
		return nil
	}
	vis := make([]bool, len(o.Paths))
	for w := range len(o.Paths) {
		if !o.directResolved[u][w] {
			continue
		}
		vis[w] = true
		for v := range len(o.Paths) {
			if o.PublicReach[w][v] {
				vis[v] = true
			}
		}
	}
	var out []string
	for i, ok := range vis {
		if ok {
			out = append(out, o.Paths[i])
		}
	}
	slices.Sort(out)
	return out
}

// ValidatePostOrder verifies that order contains the exact duplicate-free set
// of resolved nodes reachable from entries and that every dependency strictly
// precedes its importer whenever the reachable subgraph is acyclic.
func (o *MultigraphOracle) ValidatePostOrder(entries []string, order []string) error {
	if o == nil {
		if len(order) != 0 {
			return fmt.Errorf("%w: non-empty order %v on empty oracle", ErrInvalidPostOrder, order)
		}
		return nil
	}
	want := o.ReachableClosure(entries)
	pos := make(map[string]int, len(order))
	for i, p := range order {
		if _, dup := pos[p]; dup {
			return fmt.Errorf("%w: duplicate path %q in post-order %v", ErrInvalidPostOrder, p, order)
		}
		pos[p] = i
	}
	gotSorted := slices.Clone(order)
	slices.Sort(gotSorted)
	if !slices.Equal(gotSorted, want) {
		return fmt.Errorf("%w: post-order node set = %v, want reachable closure %v", ErrInvalidPostOrder, gotSorted, want)
	}
	for _, p := range want {
		u := o.IndexByPath[p]
		if o.AllReach[u][u] {
			return fmt.Errorf("%w: reachable node %q participates in a cycle", ErrInvalidPostOrder, p)
		}
		for v := range len(o.Paths) {
			if o.directResolved[u][v] {
				depPath := o.Paths[v]
				if pos[depPath] > pos[p] {
					return fmt.Errorf("%w: dependency %q (pos %d) does not precede importer %q (pos %d)", ErrInvalidPostOrder, depPath, pos[depPath], p, pos[p])
				}
			}
		}
	}
	return nil
}
