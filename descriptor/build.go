package descriptor

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

// FileDescriptorProto path field numbers used in SourceCodeInfo.Location.path
// and SourceAnnotations.
const (
	PathFilePackage          int32 = 2
	PathFileDependency       int32 = 3
	PathFileMessageType      int32 = 4
	PathFileEnumType         int32 = 5
	PathFileService          int32 = 6
	PathFileExtension        int32 = 7
	PathFileOptions          int32 = 8
	PathFilePublicDependency int32 = 10
	PathFileWeakDependency   int32 = 11
	PathFileSyntax           int32 = 12
	PathFileOptionDependency int32 = 15

	PathMessageName           int32 = 1
	PathMessageField          int32 = 2
	PathMessageNestedType     int32 = 3
	PathMessageEnumType       int32 = 4
	PathMessageExtensionRange int32 = 5
	PathMessageExtension      int32 = 6
	PathMessageOptions        int32 = 7
	PathMessageOneofDecl      int32 = 8
	PathMessageReservedRange  int32 = 9
	PathMessageReservedName   int32 = 10

	PathFieldName         int32 = 1
	PathFieldExtendee     int32 = 2
	PathFieldNumber       int32 = 3
	PathFieldLabel        int32 = 4
	PathFieldType         int32 = 5
	PathFieldTypeName     int32 = 6
	PathFieldDefaultValue int32 = 7
	PathFieldOptions      int32 = 8
	PathFieldJSONName     int32 = 10

	PathOneofName    int32 = 1
	PathOneofOptions int32 = 2

	PathExtensionRangeOptions int32 = 3

	PathEnumName          int32 = 1
	PathEnumValue         int32 = 2
	PathEnumOptions       int32 = 3
	PathEnumReservedRange int32 = 4
	PathEnumReservedName  int32 = 5

	PathEnumValueName    int32 = 1
	PathEnumValueNumber  int32 = 2
	PathEnumValueOptions int32 = 3

	PathServiceName    int32 = 1
	PathServiceMethod  int32 = 2
	PathServiceOptions int32 = 3

	PathMethodName            int32 = 1
	PathMethodInputType       int32 = 2
	PathMethodOutputType      int32 = 3
	PathMethodOptions         int32 = 4
	PathMethodClientStreaming int32 = 5
	PathMethodServerStreaming int32 = 6
)

// FallbackResolver supplies pre-materialized protoreflect.FileDescriptors for
// transitive imports (such as google/protobuf/*.proto) omitted from a
// FileDescriptorSet.
type FallbackResolver interface {
	FindFileByPath(path string) (protoreflect.FileDescriptor, error)
}

// FallbackFunc adapts a function into a FallbackResolver.
type FallbackFunc func(path string) (protoreflect.FileDescriptor, error)

// FindFileByPath invokes fn.
func (fn FallbackFunc) FindFileByPath(path string) (protoreflect.FileDescriptor, error) {
	if fn == nil {
		return nil, protoregistry.NotFound
	}
	return fn(path)
}

// SourceAnnotations carries optional CST span metadata and referenced symbols
// produced by .proto source compilation for attachment onto a *File.
type SourceAnnotations struct {
	FileMeta               SourceMeta
	bySourcePath           map[string]SourceMeta
	pass2OnlyFeaturesPaths map[string][]int32
	ReferencedSymbols      []protoreflect.FullName
}

// Clone returns a defensive copy of a.
func (a *SourceAnnotations) Clone() *SourceAnnotations {
	if a == nil {
		return nil
	}
	var clonedPass2 map[string][]int32
	if len(a.pass2OnlyFeaturesPaths) > 0 {
		clonedPass2 = make(map[string][]int32, len(a.pass2OnlyFeaturesPaths))
		for k, p := range a.pass2OnlyFeaturesPaths {
			clonedPass2[k] = slices.Clone(p)
		}
	}
	return &SourceAnnotations{
		FileMeta:               a.FileMeta,
		bySourcePath:           maps.Clone(a.bySourcePath),
		pass2OnlyFeaturesPaths: clonedPass2,
		ReferencedSymbols:      slices.Clone(a.ReferencedSymbols),
	}
}

// RecordPass2OnlyFeaturesPath marks optionsPath as carrying a `Features`
// submessage populated exclusively during Pass-2 parenthesized option
// evaluation so `BuildFile` preserves wire `*Options.Features` while excluding
// it from Pass-1 `FeatureSet` resolution.
func (a *SourceAnnotations) RecordPass2OnlyFeaturesPath(optionsPath []int32) {
	if a == nil || len(optionsPath) == 0 {
		return
	}
	if a.pass2OnlyFeaturesPaths == nil {
		a.pass2OnlyFeaturesPaths = make(map[string][]int32)
	}
	a.pass2OnlyFeaturesPaths[SourcePathKey(optionsPath)] = slices.Clone(optionsPath)
}

// IsPass2OnlyFeaturesPath reports whether optionsPath was recorded via
// [SourceAnnotations.RecordPass2OnlyFeaturesPath].
func (a *SourceAnnotations) IsPass2OnlyFeaturesPath(optionsPath []int32) bool {
	if a == nil || len(a.pass2OnlyFeaturesPaths) == 0 {
		return false
	}
	_, ok := a.pass2OnlyFeaturesPaths[SourcePathKey(optionsPath)]
	return ok
}

// Pass2OnlyFeaturesPaths returns defensive copies of all recorded Pass-2-only
// `*Options` paths in deterministic key order.
func (a *SourceAnnotations) Pass2OnlyFeaturesPaths() [][]int32 {
	if a == nil || len(a.pass2OnlyFeaturesPaths) == 0 {
		return nil
	}
	keys := make([]string, 0, len(a.pass2OnlyFeaturesPaths))
	for k := range a.pass2OnlyFeaturesPaths {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([][]int32, len(keys))
	for i, k := range keys {
		out[i] = slices.Clone(a.pass2OnlyFeaturesPaths[k])
	}
	return out
}

// MetaForPath returns the SourceMeta recorded for a FileDescriptorProto path.
func (a *SourceAnnotations) MetaForPath(path []int32) SourceMeta {
	if a == nil || len(a.bySourcePath) == 0 {
		return SourceMeta{}
	}
	return a.bySourcePath[SourcePathKey(path)]
}

// RecordMeta records meta at path in a.
func (a *SourceAnnotations) RecordMeta(path []int32, meta SourceMeta) {
	if a == nil {
		return
	}
	if a.bySourcePath == nil {
		a.bySourcePath = make(map[string]SourceMeta)
	}
	a.bySourcePath[SourcePathKey(path)] = meta
}

// BuildOptions configures descriptor graph materialization.
type BuildOptions struct {
	// Fallback optionally supplies omitted import FileDescriptors (such as WKTs).
	Fallback FallbackResolver

	// FeatureDefaults overrides edition.DefaultFeatureSetDefaults() when non-nil.
	FeatureDefaults *descriptorpb.FeatureSetDefaults

	// AllowUnstable admits EDITION_UNSTABLE (9999) when true.
	AllowUnstable bool

	// Annotations optionally supplies per-file CST SourceAnnotations keyed by
	// canonical virtual file path during BuildFileDescriptorSet.
	Annotations map[string]*SourceAnnotations
}

// DefaultBuildOptions returns standard BuildOptions.
func DefaultBuildOptions() BuildOptions {
	return BuildOptions{}
}

const (
	setPathUnvisited uint8 = iota
	setPathVisiting
	setPathSettled
)

type setEdge struct {
	targetID   int
	targetPath string
	required   bool
}

type setNode struct {
	id    int
	path  string
	raw   *descriptorpb.FileDescriptorProto
	fd    protoreflect.FileDescriptor
	edges []setEdge
}

type uncompDescKey struct {
	path   string
	digest [sha256.Size]byte
}

type setBuilder struct {
	allowConflicts bool
	opts           BuildOptions

	nodes            []setNode
	expanded         []bool
	expandingPath    map[string]int
	compID           map[any]int
	uncompPrimaryID  map[uncompDescKey]int
	uncompConflictID map[uncompDescKey]int
	rawNodeByPath    map[string]int
	directPaths      map[string]bool
	primaryByPath    map[string]int
	nodesByPath      map[string][]int
	rootIDs          []int
	rootPaths        []string

	fallbackTried map[string]bool
	fallbackID    map[string]int
	fallbackErr   map[string]error

	pathState     map[string]uint8
	protoReg      *protoregistry.Files
	protoRegFiles []protoreflect.FileDescriptor
	builtOrder    []*File
	builtByPath   map[string]*File
	allByPath     map[string]protoreflect.FileDescriptor
	extraByName   map[protoreflect.FullName]protoreflect.Descriptor
	allDescFiles  []protoreflect.FileDescriptor
}

func newSetBuilder(capHint int, allowConflicts bool, opts BuildOptions) *setBuilder {
	return &setBuilder{
		allowConflicts: allowConflicts,
		opts:           opts,
		nodes:          make([]setNode, 0, capHint),
		expanded:       make([]bool, 0, capHint),
		expandingPath:  make(map[string]int, capHint),
		compID:         make(map[any]int, capHint),
		directPaths:    make(map[string]bool, capHint),
		primaryByPath:  make(map[string]int, capHint),
		nodesByPath:    make(map[string][]int, capHint),
		rootIDs:        make([]int, 0, capHint),
		rootPaths:      make([]string, 0, capHint),
		pathState:      make(map[string]uint8, capHint),
		protoReg:       new(protoregistry.Files),
		builtOrder:     make([]*File, 0, capHint),
		builtByPath:    make(map[string]*File, capHint),
		allByPath:      make(map[string]protoreflect.FileDescriptor, capHint),
		allDescFiles:   make([]protoreflect.FileDescriptor, 0, capHint),
	}
}

func (sb *setBuilder) addNode(n setNode) int {
	id := len(sb.nodes)
	n.id = id
	sb.nodes = append(sb.nodes, n)
	sb.expanded = append(sb.expanded, false)
	return id
}

func (sb *setBuilder) internDescriptor(fd protoreflect.FileDescriptor) int {
	fd = unwrapFileDescriptor(fd)
	if isComparableValue(reflect.ValueOf(fd)) {
		if id, ok := sb.compID[fd]; ok {
			return id
		}
		id := sb.addNode(setNode{path: fd.Path(), fd: fd})
		sb.compID[fd] = id
		return id
	}
	p := fd.Path()
	raw, _ := (proto.MarshalOptions{
		Deterministic: true,
	}).Marshal(ToFileDescriptorProto(fd))
	key := uncompDescKey{
		path:   p,
		digest: sha256.Sum256(raw),
	}
	if id, ok := sb.uncompPrimaryID[key]; ok {
		if sb.allowConflicts {
			return id
		}
		if dupID, hasDup := sb.uncompConflictID[key]; hasDup {
			return dupID
		}
		dupID := sb.addNode(setNode{path: p, fd: fd})
		if sb.uncompConflictID == nil {
			sb.uncompConflictID = make(map[uncompDescKey]int)
		}
		sb.uncompConflictID[key] = dupID
		return dupID
	}
	id := sb.addNode(setNode{path: p, fd: fd})
	if sb.uncompPrimaryID == nil {
		sb.uncompPrimaryID = make(map[uncompDescKey]int)
	}
	sb.uncompPrimaryID[key] = id
	return id
}

func (sb *setBuilder) lookupTopFallbackNode(path string) (int, bool) {
	if sb.opts.Fallback == nil || path == "" {
		return -1, false
	}
	if sb.fallbackTried == nil {
		sb.fallbackTried = make(map[string]bool)
		sb.fallbackID = make(map[string]int)
		sb.fallbackErr = make(map[string]error)
	}
	if sb.fallbackTried[path] {
		id, ok := sb.fallbackID[path]
		return id, ok
	}
	sb.fallbackTried[path] = true
	fb, fbErr := sb.opts.Fallback.FindFileByPath(path)
	resolved := unwrapResolvedFileDescriptor(fb, path)
	if fbErr != nil || resolved == nil {
		cause := fbErr
		if cause == nil {
			cause = protoregistry.NotFound
		}
		sb.fallbackErr[path] = cause
		return -1, false
	}
	id := sb.internDescriptor(resolved)
	sb.fallbackID[path] = id
	return id, true
}

func (sb *setBuilder) unresolvedCause(path string) error {
	if sb.fallbackErr != nil {
		if err, ok := sb.fallbackErr[path]; ok && err != nil {
			return err
		}
	}
	return protoregistry.NotFound
}

func (sb *setBuilder) discoverTargetPath(depPath string) {
	if depPath == "" {
		return
	}
	if _, active := sb.expandingPath[depPath]; active {
		return
	}
	if rawID, inRaw := sb.rawNodeByPath[depPath]; inRaw {
		sb.expandNode(rawID)
		return
	}
	if fbID, ok := sb.lookupTopFallbackNode(depPath); ok {
		sb.expandNode(fbID)
	}
}

func (sb *setBuilder) expandNode(id int) {
	if sb.expanded[id] {
		return
	}
	sb.expanded[id] = true
	p := sb.nodes[id].path
	if !slices.Contains(sb.nodesByPath[p], id) {
		sb.nodesByPath[p] = append(sb.nodesByPath[p], id)
	}
	if _, hasPrimary := sb.primaryByPath[p]; !hasPrimary {
		sb.primaryByPath[p] = id
	}
	sb.expandingPath[p] = id
	defer delete(sb.expandingPath, p)

	if raw := sb.nodes[id].raw; raw != nil {
		for _, depPath := range raw.GetDependency() {
			sb.discoverTargetPath(depPath)
		}
		for _, odepPath := range raw.GetOptionDependency() {
			sb.discoverTargetPath(odepPath)
		}
		return
	}

	fd := sb.nodes[id].fd
	var edges []setEdge
	collectImport := func(imp protoreflect.FileImport) {
		childFD := unwrapFileDescriptor(imp.FileDescriptor)
		if childFD == nil {
			return
		}
		cp := childFD.Path()
		if cp == "" {
			return
		}
		if rawID, inRaw := sb.rawNodeByPath[cp]; inRaw {
			edges = append(edges, setEdge{targetID: rawID, targetPath: cp})
			sb.expandNode(rawID)
			return
		}
		if childFD.IsPlaceholder() {
			sb.discoverTargetPath(cp)
			edges = append(edges, setEdge{targetID: -1, targetPath: cp})
			return
		}
		if ancID, active := sb.expandingPath[cp]; active {
			edges = append(edges, setEdge{targetID: ancID, targetPath: cp})
			return
		}
		childID := sb.internDescriptor(childFD)
		edges = append(edges, setEdge{targetID: childID, targetPath: cp})
		sb.expandNode(childID)
	}
	for i, imps := 0, fd.Imports(); i < imps.Len(); i++ {
		collectImport(imps.Get(i))
	}
	for i, oimps := 0, OptionImports(fd); i < oimps.Len(); i++ {
		collectImport(oimps.Get(i))
	}
	sb.nodes[id].edges = edges
}

func (sb *setBuilder) build() (*Set, error) {
	// Phase 1a: Expand reachable nodes from roots in deterministic input order.
	for _, rootID := range sb.rootIDs {
		sb.expandNode(rootID)
	}

	// Phase 1b: Order primary descriptor first per path and bind deferred raw/placeholder edges.
	for p, ids := range sb.nodesByPath {
		primID := sb.primaryByPath[p]
		if len(ids) > 1 && ids[0] != primID {
			if idx := slices.Index(ids, primID); idx > 0 {
				copy(ids[1:idx+1], ids[0:idx])
				ids[0] = primID
			}
		}
	}
	for id := range sb.nodes {
		if raw := sb.nodes[id].raw; raw != nil {
			deps := raw.GetDependency()
			odeps := raw.GetOptionDependency()
			edges := make([]setEdge, 0, len(deps)+len(odeps))
			for _, depPath := range deps {
				tid, ok := sb.primaryByPath[depPath]
				if !ok {
					tid = -1
				}
				edges = append(edges, setEdge{targetID: tid, targetPath: depPath, required: true})
			}
			for _, odepPath := range odeps {
				tid, ok := sb.primaryByPath[odepPath]
				if !ok {
					tid = -1
				}
				edges = append(edges, setEdge{targetID: tid, targetPath: odepPath, required: false})
			}
			sb.nodes[id].edges = edges
			continue
		}
		edges := sb.nodes[id].edges
		for i := range edges {
			if edges[i].targetID < 0 {
				if tid, ok := sb.primaryByPath[edges[i].targetPath]; ok {
					edges[i].targetID = tid
				}
			}
		}
	}

	// Phase 2: Validate acyclic/conflict-free path DAG, materialize raw files, and register post-order.
	for _, p := range sb.rootPaths {
		if err := sb.visitPath(p); err != nil {
			return nil, err
		}
	}

	types, err := NewTypes(sb.allDescFiles...)
	if err != nil {
		return nil, err
	}
	return &Set{
		files:         sb.builtOrder,
		byPath:        sb.builtByPath,
		allDescFiles:  sb.allDescFiles,
		protoRegFiles: sb.protoRegFiles,
		allByPath:     sb.allByPath,
		protoReg:      sb.protoReg,
		extraByName:   sb.extraByName,
		types:         types,
	}, nil
}

func (sb *setBuilder) visitPath(p string) error {
	if sb.pathState[p] == setPathSettled {
		return nil
	}
	sb.pathState[p] = setPathVisiting

	ids := sb.nodesByPath[p]
	for _, id := range ids {
		for _, edge := range sb.nodes[id].edges {
			if edge.targetID < 0 {
				if edge.required {
					return &Error{
						File:       p,
						ImportPath: edge.targetPath,
						Reason:     fmt.Sprintf("unresolved import %q", edge.targetPath),
						Err:        ErrUnresolvedImport,
						Cause:      sb.unresolvedCause(edge.targetPath),
					}
				}
				continue
			}
			tp := edge.targetPath
			switch sb.pathState[tp] {
			case setPathVisiting:
				return &Error{
					File:       p,
					ImportPath: tp,
					Reason:     fmt.Sprintf("import cycle involving %q", tp),
					Err:        ErrImportCycle,
				}
			case setPathUnvisited:
				if err := sb.visitPath(tp); err != nil {
					return err
				}
			}
		}
	}

	if !sb.allowConflicts && len(ids) > 1 {
		return &Error{
			File:   p,
			Reason: fmt.Sprintf("conflicting File descriptors for %q", p),
			Err:    ErrDescriptorConflict,
		}
	}

	for idx, id := range ids {
		fd := sb.nodes[id].fd
		if raw := sb.nodes[id].raw; raw != nil {
			var ann *SourceAnnotations
			if sb.opts.Annotations != nil {
				ann = sb.opts.Annotations[p]
			}
			builtFile, err := BuildFile(raw, sb.protoReg, sb.opts, ann)
			if err != nil {
				return err
			}
			fd = builtFile
		} else if !sb.importsMatchSettled(fd) {
			var ann *SourceAnnotations
			if sb.opts.Annotations != nil {
				ann = sb.opts.Annotations[p]
			}
			if ann == nil {
				if fConcrete, ok := unwrapFileDescriptor(fd).(*File); ok {
					ann = extractSourceAnnotations(fConcrete)
				}
			}
			rematOpts := sb.opts
			rematOpts.AllowUnstable = rematOpts.AllowUnstable || EditionOf(fd) == edition.Unstable
			rematOpts.Fallback = FallbackFunc(sb.lookupSettled)
			if builtFile, err := BuildFile(ToFileDescriptorProto(fd), sb.protoReg, rematOpts, ann); err == nil {
				fd = builtFile
			} else if !sb.allowConflicts {
				return err
			}
		}

		if idx == 0 {
			if regErr := sb.protoReg.RegisterFile(fd); regErr != nil {
				if !sb.allowConflicts {
					return &Error{
						File:     p,
						FullName: extractConflictFullName(fd, sb.protoReg, sb.allDescFiles),
						Reason:   fmt.Sprintf("registering %q", p),
						Err:      ErrSymbolConflict,
						Cause:    regErr,
					}
				}
				sb.indexExtra(fd)
			} else {
				sb.protoRegFiles = append(sb.protoRegFiles, fd)
			}
			sb.allByPath[p] = fd
			if sb.directPaths[p] {
				f := fd.(*File)
				sb.builtByPath[p] = f
				sb.builtOrder = append(sb.builtOrder, f)
			}
		} else {
			sb.indexExtra(fd)
		}
		sb.allDescFiles = append(sb.allDescFiles, fd)
	}

	sb.pathState[p] = setPathSettled
	return nil
}

func (sb *setBuilder) importsMatchSettled(fd protoreflect.FileDescriptor) bool {
	check := func(imp protoreflect.FileImport) bool {
		impFD := unwrapFileDescriptor(imp.FileDescriptor)
		if impFD == nil {
			return true
		}
		cp := impFD.Path()
		if cp == "" {
			return true
		}
		settled := sb.allByPath[cp]
		if impFD.IsPlaceholder() {
			return settled == nil
		}
		return sameFileDescriptor(impFD, settled)
	}
	for i, imps := 0, fd.Imports(); i < imps.Len(); i++ {
		if !check(imps.Get(i)) {
			return false
		}
	}
	for i, oimps := 0, OptionImports(fd); i < oimps.Len(); i++ {
		if !check(oimps.Get(i)) {
			return false
		}
	}
	return true
}

func (sb *setBuilder) lookupSettled(path string) (protoreflect.FileDescriptor, error) {
	if fd := sb.allByPath[path]; fd != nil {
		return fd, nil
	}
	return nil, sb.unresolvedCause(path)
}

func extractSourceAnnotations(f *File) *SourceAnnotations {
	ann := &SourceAnnotations{
		FileMeta:          f.meta,
		ReferencedSymbols: slices.Clone(f.referencedSymbols),
	}
	for _, p := range f.pass2OnlyFeaturesPaths {
		ann.RecordPass2OnlyFeaturesPath(p)
	}
	walkFileDeclarations(f, func(d protoreflect.Descriptor) {
		switch td := d.(type) {
		case *Message:
			ann.RecordMeta(td.sourcePath, td.meta)
			for i, xm := range td.extRangeMetas {
				xrPath := append(slices.Clone([]int32(td.sourcePath)), PathMessageExtensionRange, int32(i))
				ann.RecordMeta(xrPath, xm)
			}
		case *Field:
			ann.RecordMeta(td.sourcePath, td.meta)
		case *Oneof:
			ann.RecordMeta(td.sourcePath, td.meta)
		case *Enum:
			ann.RecordMeta(td.sourcePath, td.meta)
		case *EnumValue:
			ann.RecordMeta(td.sourcePath, td.meta)
		case *Service:
			ann.RecordMeta(td.sourcePath, td.meta)
		case *Method:
			ann.RecordMeta(td.sourcePath, td.meta)
		}
	})
	return ann
}

func (sb *setBuilder) indexExtra(fd protoreflect.FileDescriptor) {
	if sb.extraByName == nil {
		sb.extraByName = make(map[protoreflect.FullName]protoreflect.Descriptor)
	}
	indexExtraFileDescriptors(fd, sb.protoReg, sb.extraByName)
}

func extractConflictFullName(
	fd protoreflect.FileDescriptor,
	protoReg *protoregistry.Files,
	prevFiles []protoreflect.FileDescriptor,
) string {
	fd = unwrapFileDescriptor(fd)
	if fd == nil || protoReg == nil {
		return ""
	}
	var conflict string
	walkFileDeclarations(fd, func(d protoreflect.Descriptor) {
		if conflict != "" || d == nil || d.FullName() == "" {
			return
		}
		if _, err := protoReg.FindDescriptorByName(d.FullName()); err == nil {
			conflict = string(d.FullName())
		}
	})
	if conflict != "" {
		return conflict
	}
	for pkg := fd.Package(); pkg != ""; pkg = pkg.Parent() {
		if _, err := protoReg.FindDescriptorByName(pkg); err == nil {
			return string(pkg)
		}
	}
	if len(prevFiles) > 0 {
		pkgNamespaces := make(map[protoreflect.FullName]bool, len(prevFiles)*2)
		for _, prev := range prevFiles {
			for pkg := prev.Package(); pkg != ""; pkg = pkg.Parent() {
				pkgNamespaces[pkg] = true
			}
		}
		walkFileDeclarations(fd, func(d protoreflect.Descriptor) {
			if conflict != "" || d == nil {
				return
			}
			if pkgNamespaces[d.FullName()] {
				conflict = string(d.FullName())
			}
		})
	}
	return conflict
}

// BuildFileDescriptorSet materializes an entire FileDescriptorSet into an
// immutable *Set, topologically ordering files if needed and resolving omitted
// imports through opts.Fallback.
func BuildFileDescriptorSet(fds *descriptorpb.FileDescriptorSet, opts BuildOptions) (*Set, error) {
	if fds == nil {
		return newSetBuilder(0, false, opts).build()
	}

	files := fds.GetFile()
	sb := newSetBuilder(len(files)+4, false, opts)
	sb.rawNodeByPath = make(map[string]int, len(files))
	for _, fdp := range files {
		name := fdp.GetName()
		if name == "" {
			return nil, &Error{
				Reason: "FileDescriptorProto missing required name",
				Err:    ErrInvalidDescriptor,
			}
		}
		if sb.directPaths[name] {
			return nil, &Error{
				File:   name,
				Reason: fmt.Sprintf("duplicate file %q in FileDescriptorSet", name),
				Err:    ErrDuplicateFile,
			}
		}
		id := sb.addNode(setNode{path: name, raw: fdp})
		sb.directPaths[name] = true
		sb.rawNodeByPath[name] = id
		sb.primaryByPath[name] = id
		sb.rootIDs = append(sb.rootIDs, id)
		sb.rootPaths = append(sb.rootPaths, name)
	}
	return sb.build()
}

// NewSet constructs an immutable *Set from pre-built *File descriptors (and all
// non-placeholder transitive imports reachable from them), registering them
// into isolated protoregistry.Files and *Types registries.
func NewSet(files ...*File) (*Set, error) {
	return newSet(false, files...)
}

// NewPartialSet constructs an immutable *Set from pre-built *File descriptors
// in resilient partial-compilation mode, retaining files whose authored package
// or top-level symbols collide across files in protoregistry.Files while keeping
// every file's authored FullName descriptors addressable via FileByPath,
// FindFileByPath, FindDescriptorByName, and Types.
func NewPartialSet(files ...*File) (*Set, error) {
	return newSet(true, files...)
}

func newSet(allowConflicts bool, files ...*File) (*Set, error) {
	sb := newSetBuilder(len(files)*2, allowConflicts, BuildOptions{})
	for _, f := range files {
		if f.IsPlaceholder() {
			continue
		}
		p := f.Path()
		if p == "" {
			continue
		}
		id := sb.internDescriptor(f)
		sb.rootIDs = append(sb.rootIDs, id)
		if !sb.directPaths[p] {
			sb.directPaths[p] = true
			sb.primaryByPath[p] = id
			sb.rootPaths = append(sb.rootPaths, p)
		}
	}
	return sb.build()
}

func indexExtraFileDescriptors(
	fd protoreflect.FileDescriptor,
	protoReg *protoregistry.Files,
	extra map[protoreflect.FullName]protoreflect.Descriptor,
) {
	walkFileDeclarations(fd, func(d protoreflect.Descriptor) {
		if d == nil || d.FullName() == "" {
			return
		}
		fn := d.FullName()
		if _, exists := extra[fn]; exists {
			return
		}
		if protoReg != nil {
			if _, err := protoReg.FindDescriptorByName(fn); err == nil {
				return
			}
		}
		extra[fn] = d
	})
}

// BuildFile materializes a single *File from fdp against already-registered
// dependency files in deps (plus opts.Fallback when present), attaching optional
// CST SourceAnnotations when compiled from .proto source.
func BuildFile(
	fdp *descriptorpb.FileDescriptorProto,
	deps *protoregistry.Files,
	opts BuildOptions,
	ann *SourceAnnotations,
) (*File, error) {
	if fdp == nil || fdp.GetName() == "" {
		return nil, &Error{
			Reason: "FileDescriptorProto missing required name",
			Err:    ErrInvalidDescriptor,
		}
	}
	filePath := fdp.GetName()

	ed, err := edition.FromFileDescriptorProto(fdp)
	if err != nil {
		return nil, &Error{
			File:  filePath,
			Err:   ErrInvalidDescriptor,
			Cause: err,
		}
	}
	if err := edition.CheckSupported(ed, edition.AdmissionOptions{AllowUnstable: opts.AllowUnstable}); err != nil {
		return nil, &Error{
			File:  filePath,
			Err:   ErrInvalidDescriptor,
			Cause: err,
		}
	}

	// Resolve direct imports and option imports.
	tryLookupImport := func(impPath string) (protoreflect.FileDescriptor, error) {
		var cause error
		if deps != nil {
			df, findErr := deps.FindFileByPath(impPath)
			if findErr == nil {
				if resolved := unwrapResolvedFileDescriptor(df, impPath); resolved != nil {
					return resolved, nil
				}
			} else {
				cause = findErr
			}
		}
		if opts.Fallback != nil {
			df, findErr := opts.Fallback.FindFileByPath(impPath)
			if findErr == nil {
				if resolved := unwrapResolvedFileDescriptor(df, impPath); resolved != nil {
					return resolved, nil
				}
			} else {
				cause = findErr
			}
		}
		if cause == nil {
			cause = protoregistry.NotFound
		}
		return nil, cause
	}
	lookupImport := func(impPath string) (protoreflect.FileDescriptor, error) {
		df, impErr := tryLookupImport(impPath)
		if df != nil {
			return df, nil
		}
		return nil, &Error{
			File:       filePath,
			ImportPath: impPath,
			Reason:     fmt.Sprintf("unresolved import %q", impPath),
			Err:        ErrUnresolvedImport,
			Cause:      impErr,
		}
	}

	defaults := opts.FeatureDefaults
	if defaults == nil {
		defaults = ResolveImportedFeatureDefaults(fdp, func(p string) protoreflect.FileDescriptor {
			df, _ := tryLookupImport(p)
			return df
		})
	}

	featResolver, err := edition.NewResolver(ed, defaults)
	if err != nil {
		return nil, &Error{
			File:  filePath,
			Err:   ErrInvalidDescriptor,
			Cause: err,
		}
	}

	depCount := len(fdp.GetDependency())
	pubSet := make(map[int32]bool, len(fdp.GetPublicDependency()))
	for _, idx := range fdp.GetPublicDependency() {
		if idx < 0 || int(idx) >= depCount {
			return nil, &Error{
				File:   filePath,
				Reason: fmt.Sprintf("public_dependency index %d out of range [0, %d)", idx, depCount),
				Err:    ErrInvalidDescriptor,
			}
		}
		pubSet[idx] = true
	}
	weakSet := make(map[int32]bool, len(fdp.GetWeakDependency()))
	for _, idx := range fdp.GetWeakDependency() {
		if idx < 0 || int(idx) >= depCount {
			return nil, &Error{
				File:   filePath,
				Reason: fmt.Sprintf("weak_dependency index %d out of range [0, %d)", idx, depCount),
				Err:    ErrInvalidDescriptor,
			}
		}
		weakSet[idx] = true
	}

	impItems := make([]protoreflect.FileImport, len(fdp.GetDependency()))
	for i, depPath := range fdp.GetDependency() {
		df, impErr := lookupImport(depPath)
		if impErr != nil {
			return nil, impErr
		}
		impItems[i] = protoreflect.FileImport{
			FileDescriptor: df,
			IsPublic:       pubSet[int32(i)],
			IsWeak:         weakSet[int32(i)],
		}
	}

	optImpItems := make([]protoreflect.FileImport, len(fdp.GetOptionDependency()))
	for i, odepPath := range fdp.GetOptionDependency() {
		df, impErr := lookupImport(odepPath)
		if impErr != nil {
			// Runtime FileDescriptorSets may omit option_dependency targets once
			// options have been interpreted/stripped. Represent absent option
			// imports with a placeholder FileDescriptor unless uninterpreted
			// options are still present on fdp.
			if hasUninterpretedOptions(fdp) {
				return nil, impErr
			}
			df = &File{
				path:          odepPath,
				isPlaceholder: true,
			}
		}
		optImpItems[i] = protoreflect.FileImport{
			FileDescriptor: df,
		}
	}

	// Build symbol table across visible runtime dependencies (dependency plus
	// transitive public_dependency re-exports) for field/extendee/RPC linking,
	// while collecting visible runtime and option dependencies in depFiles for
	// Pass-3 custom option extension hydration.
	b := &fileBuilder{
		fdp:          fdp,
		ed:           ed,
		featResolver: featResolver,
		ann:          ann,
		msgsByFull:   make(map[protoreflect.FullName]protoreflect.MessageDescriptor),
		enumsByFull:  make(map[protoreflect.FullName]protoreflect.EnumDescriptor),
		symTable:     make(map[protoreflect.FullName]symKind),
	}

	resolveImport := func(p string) (protoreflect.FileDescriptor, bool) {
		df, _ := tryLookupImport(p)
		return df, df != nil
	}
	for _, df := range visibleImportedFiles(impItems, nil, resolveImport) {
		b.indexExternalSymbols(df)
	}
	b.depFiles = visibleImportedFiles(impItems, optImpItems, resolveImport)

	return b.build(impItems, optImpItems)
}

// VisibleImportedFiles returns the ordered visible runtime and option dependency
// FileDescriptors reachable from impItems and optImpItems across transitive
// IsPublic re-exports (without forwarding transitive OptionImports or private
// non-public transitive dependencies).
func VisibleImportedFiles(
	impItems []protoreflect.FileImport,
	optImpItems []protoreflect.FileImport,
) []protoreflect.FileDescriptor {
	return visibleImportedFiles(impItems, optImpItems, nil)
}

func visibleImportedFiles(
	impItems []protoreflect.FileImport,
	optImpItems []protoreflect.FileImport,
	lookup func(path string) (protoreflect.FileDescriptor, bool),
) []protoreflect.FileDescriptor {
	if len(impItems) == 0 && len(optImpItems) == 0 {
		return nil
	}
	dfs := closureDFS{
		publicOnly: true,
		lookup:     lookup,
		seen:       make(map[string]bool, len(impItems)+len(optImpItems)),
	}
	for _, imp := range impItems {
		dfs.visit(imp.FileDescriptor)
	}
	for _, oimp := range optImpItems {
		dfs.visit(oimp.FileDescriptor)
	}
	return dfs.out
}

// ResolveImportedFeatureDefaults discovers all valid custom FeatureSet extensions
// across fdp's visible imported files (`Dependency`, `OptionDependency`, and
// transitive `IsPublic`) resolved via lookup, and compiles their FeatureSetDefaults.
func ResolveImportedFeatureDefaults(
	fdp *descriptorpb.FileDescriptorProto,
	lookup func(path string) protoreflect.FileDescriptor,
) *descriptorpb.FeatureSetDefaults {
	if fdp == nil || lookup == nil {
		return nil
	}
	var impItems []protoreflect.FileImport
	for _, p := range fdp.GetDependency() {
		if df := unwrapResolvedFileDescriptor(lookup(p), p); df != nil {
			impItems = append(impItems, protoreflect.FileImport{FileDescriptor: df})
		}
	}
	var optImpItems []protoreflect.FileImport
	for _, p := range fdp.GetOptionDependency() {
		if df := unwrapResolvedFileDescriptor(lookup(p), p); df != nil {
			optImpItems = append(optImpItems, protoreflect.FileImport{FileDescriptor: df})
		}
	}
	resolveImport := func(p string) (protoreflect.FileDescriptor, bool) {
		df := unwrapResolvedFileDescriptor(lookup(p), p)
		return df, df != nil
	}
	var exts []protoreflect.ExtensionDescriptor
	for _, df := range visibleImportedFiles(impItems, optImpItems, resolveImport) {
		CollectCustomFeatureExtensions(df, &exts)
	}
	return CompileCustomFeatureDefaults(exts)
}

// CompileCustomFeatureDefaults compiles exts into FeatureSetDefaults, pre-filtering
// individually invalid extensions in O(N) and preserving the maximal non-conflicting
// prefix when multiple extensions collide.
func CompileCustomFeatureDefaults(exts []protoreflect.ExtensionDescriptor) *descriptorpb.FeatureSetDefaults {
	if len(exts) == 0 {
		return nil
	}
	compOpts := edition.DefaultCompileOptions()
	if compiled, err := edition.CompileDefaults(compOpts, exts...); err == nil {
		return compiled
	}
	var candidates []protoreflect.ExtensionDescriptor
	for _, xd := range exts {
		if _, err := edition.CompileDefaults(compOpts, xd); err == nil {
			candidates = append(candidates, xd)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	if compiled, err := edition.CompileDefaults(compOpts, candidates...); err == nil {
		return compiled
	}
	var valid []protoreflect.ExtensionDescriptor
	var best *descriptorpb.FeatureSetDefaults
	for _, xd := range candidates {
		tryList := append(slices.Clone(valid), xd)
		if c, err := edition.CompileDefaults(compOpts, tryList...); err == nil {
			valid = tryList
			best = c
		}
	}
	return best
}

// CollectCustomFeatureExtensions appends all structurally valid custom
// google.protobuf.FeatureSet extensions declared in df (skipping built-in
// feature schema files) to *dst.
func CollectCustomFeatureExtensions(df protoreflect.FileDescriptor, dst *[]protoreflect.ExtensionDescriptor) {
	df = unwrapFileDescriptor(df)
	if dst == nil || df == nil || df.IsPlaceholder() || edition.IsBuiltInFeatureSchemaFile(df.Path()) {
		return
	}
	ForEachExtensionInFile(df, func(xd protoreflect.ExtensionDescriptor) bool {
		if xd != nil &&
			xd.ContainingMessage() != nil &&
			xd.ContainingMessage().FullName() == "google.protobuf.FeatureSet" &&
			edition.IsValidFeatureExtension(xd) {
			*dst = append(*dst, xd)
		}
		return true
	})
}

type symKind uint8

const (
	symNone symKind = iota
	symPackage
	symMessage
	symEnum
	symService
	symOther
)

func (k symKind) isType() bool {
	return k == symMessage || k == symEnum
}

func (k symKind) scopeClass() ScopeSymbolClass {
	switch k {
	case symNone:
		return ScopeSymbolNone
	case symMessage, symEnum:
		return ScopeSymbolType
	case symPackage, symService:
		return ScopeSymbolAggregate
	default:
		return ScopeSymbolValue
	}
}

func hasUninterpretedOptions(fdp *descriptorpb.FileDescriptorProto) bool {
	if len(fdp.GetOptions().GetUninterpretedOption()) > 0 {
		return true
	}
	for _, edp := range fdp.GetEnumType() {
		if hasEnumUninterpretedOptions(edp) {
			return true
		}
	}
	for _, xdp := range fdp.GetExtension() {
		if len(xdp.GetOptions().GetUninterpretedOption()) > 0 {
			return true
		}
	}
	for _, mdp := range fdp.GetMessageType() {
		if hasMessageUninterpretedOptions(mdp) {
			return true
		}
	}
	for _, sdp := range fdp.GetService() {
		if len(sdp.GetOptions().GetUninterpretedOption()) > 0 {
			return true
		}
		for _, meth := range sdp.GetMethod() {
			if len(meth.GetOptions().GetUninterpretedOption()) > 0 {
				return true
			}
		}
	}
	return false
}

func hasEnumUninterpretedOptions(edp *descriptorpb.EnumDescriptorProto) bool {
	if len(edp.GetOptions().GetUninterpretedOption()) > 0 {
		return true
	}
	for _, vdp := range edp.GetValue() {
		if len(vdp.GetOptions().GetUninterpretedOption()) > 0 {
			return true
		}
	}
	return false
}

func hasMessageUninterpretedOptions(mdp *descriptorpb.DescriptorProto) bool {
	return hasMessageUninterpretedOptionsDepth(mdp, 0)
}

func hasMessageUninterpretedOptionsDepth(mdp *descriptorpb.DescriptorProto, depth int) bool {
	if mdp == nil || depth > maxDescriptorMessageDepth {
		return false
	}
	if len(mdp.GetOptions().GetUninterpretedOption()) > 0 {
		return true
	}
	for _, xr := range mdp.GetExtensionRange() {
		if len(xr.GetOptions().GetUninterpretedOption()) > 0 {
			return true
		}
	}
	for _, odp := range mdp.GetOneofDecl() {
		if len(odp.GetOptions().GetUninterpretedOption()) > 0 {
			return true
		}
	}
	for _, fld := range mdp.GetField() {
		if len(fld.GetOptions().GetUninterpretedOption()) > 0 {
			return true
		}
	}
	for _, edp := range mdp.GetEnumType() {
		if hasEnumUninterpretedOptions(edp) {
			return true
		}
	}
	for _, xdp := range mdp.GetExtension() {
		if len(xdp.GetOptions().GetUninterpretedOption()) > 0 {
			return true
		}
	}
	for _, nmdp := range mdp.GetNestedType() {
		if hasMessageUninterpretedOptionsDepth(nmdp, depth+1) {
			return true
		}
	}
	return false
}

type pendingFieldLink struct {
	field *Field
	proto *descriptorpb.FieldDescriptorProto
}

type pendingMethodLink struct {
	method *Method
	proto  *descriptorpb.MethodDescriptorProto
}

type fileBuilder struct {
	fdp          *descriptorpb.FileDescriptorProto
	ed           edition.Edition
	featResolver *edition.Resolver
	ann          *SourceAnnotations
	file         *File
	msgsByFull   map[protoreflect.FullName]protoreflect.MessageDescriptor
	enumsByFull  map[protoreflect.FullName]protoreflect.EnumDescriptor
	symTable     map[protoreflect.FullName]symKind
	depFiles     []protoreflect.FileDescriptor
	allMessages  []*Message
	pendingField []pendingFieldLink
	pendingMeth  []pendingMethodLink
}

func (b *fileBuilder) recordSym(fn protoreflect.FullName, kind symKind) {
	if fn == "" {
		return
	}
	switch kind {
	case symPackage:
		if b.symTable[fn] == symNone {
			b.symTable[fn] = symPackage
		}
	case symOther:
		if !b.symTable[fn].isType() {
			b.symTable[fn] = symOther
		}
	default:
		b.symTable[fn] = kind
	}
}

func (b *fileBuilder) recordPackagePrefixes(pkg protoreflect.FullName) {
	for cur := pkg; cur != ""; cur = cur.Parent() {
		b.recordSym(cur, symPackage)
	}
}

func (b *fileBuilder) indexExternalSymbols(df protoreflect.FileDescriptor) {
	df = unwrapFileDescriptor(df)
	if df == nil || df.IsPlaceholder() {
		return
	}
	b.recordPackagePrefixes(df.Package())
	walkFileDeclarations(df, func(d protoreflect.Descriptor) {
		switch td := d.(type) {
		case protoreflect.MessageDescriptor:
			b.msgsByFull[td.FullName()] = td
			b.recordSym(td.FullName(), symMessage)
		case protoreflect.EnumDescriptor:
			b.enumsByFull[td.FullName()] = td
			b.recordSym(td.FullName(), symEnum)
		case protoreflect.ServiceDescriptor:
			b.recordSym(td.FullName(), symService)
		default:
			b.recordSym(d.FullName(), symOther)
		}
	})
}

func (b *fileBuilder) build(
	impItems []protoreflect.FileImport,
	optImpItems []protoreflect.FileImport,
) (*File, error) {
	var fileOpts *descriptorpb.FileOptions
	if b.fdp.Options != nil {
		fileOpts = proto.Clone(b.fdp.Options).(*descriptorpb.FileOptions)
	}
	fileResolved, err := b.featResolver.Merge(nil, b.effectiveFeatures(nil, PathFileOptions, fileOpts.GetFeatures()))
	if err != nil {
		return nil, &Error{
			File:     b.fdp.GetName(),
			FullName: b.fdp.GetPackage(),
			Err:      ErrInvalidDescriptor,
			Cause:    err,
		}
	}

	f := &File{
		path:              b.fdp.GetName(),
		pkg:               protoreflect.FullName(b.fdp.GetPackage()),
		ed:                b.ed,
		syntax:            b.ed.Syntax(),
		opts:              fileOpts,
		resolvedFeatures:  fileResolved,
		imports:           fileImports{items: impItems},
		optionImports:     fileImports{items: optImpItems},
		hasSourceCodeInfo: b.fdp.SourceCodeInfo != nil,
	}
	if b.ann != nil {
		f.meta = b.ann.FileMeta
		f.referencedSymbols = slices.Clone(b.ann.ReferencedSymbols)
		f.pass2OnlyFeaturesPaths = b.ann.Pass2OnlyFeaturesPaths()
	}
	b.file = f
	b.recordPackagePrefixes(f.pkg)

	defaultVis := edition.EffectiveDefaultVisibility(fileResolved)

	// Pass 1: Allocate canonical descriptor skeletons & resolve pre-order FeatureSets.
	topEnums := make([]*Enum, len(b.fdp.GetEnumType()))
	for i, edp := range b.fdp.GetEnumType() {
		en, enumErr := b.buildEnum(edp, f, i, f.pkg, []int32{PathFileEnumType, int32(i)}, false, defaultVis, fileResolved)
		if enumErr != nil {
			return nil, enumErr
		}
		topEnums[i] = en
	}
	f.enums = newEnumDescriptors(topEnums)

	topMsgs := make([]*Message, len(b.fdp.GetMessageType()))
	for i, mdp := range b.fdp.GetMessageType() {
		msg, msgErr := b.buildMessage(mdp, f, i, f.pkg, []int32{PathFileMessageType, int32(i)}, false, defaultVis, fileResolved, 0)
		if msgErr != nil {
			return nil, msgErr
		}
		topMsgs[i] = msg
	}
	f.messages = newMessageDescriptors(topMsgs)

	topExts := make([]*Field, len(b.fdp.GetExtension()))
	for i, xdp := range b.fdp.GetExtension() {
		ext, extErr := b.buildField(xdp, f, i, f.pkg, []int32{PathFileExtension, int32(i)}, true, nil, fileResolved)
		if extErr != nil {
			return nil, extErr
		}
		topExts[i] = ext
	}
	f.extensions = newExtensionDescriptors(topExts)

	svcs := make([]*Service, len(b.fdp.GetService()))
	for i, sdp := range b.fdp.GetService() {
		svc, svcErr := b.buildService(sdp, i, []int32{PathFileService, int32(i)}, fileResolved)
		if svcErr != nil {
			return nil, svcErr
		}
		svcs[i] = svc
	}
	f.services = newServiceDescriptors(svcs)
	f.locations = newSourceLocations(f, b.fdp.GetSourceCodeInfo())

	// Pass 2: Cross-link message/enum/extendee/RPC types, apply Edition post-processing,
	// finalize field lookup tables & required numbers, and decode default values.
	if err := b.crossLinkAll(); err != nil {
		return nil, err
	}

	// Pass 3: Hydrate custom option/feature extensions onto all *Options messages
	// using an isolated *Types registry spanning this file and its import closures.
	var localTypes protoregistry.ExtensionTypeResolver
	if fileDeclaresExtensions(f) || anyFileDeclaresExtensions(b.depFiles) {
		allFiles := make([]protoreflect.FileDescriptor, 0, len(b.depFiles)+1)
		allFiles = append(allFiles, f)
		allFiles = append(allFiles, b.depFiles...)
		builtTypes, err := NewTypes(allFiles...)
		if err != nil {
			return nil, err
		}
		localTypes = builtTypes
	}
	extRes := combinedExtensionResolver{
		primary:  localTypes,
		fallback: edition.BuiltInExtensionResolver(),
	}
	f.extResolver = extRes
	b.hydrateAllOptions(extRes)

	return f, nil
}

func (b *fileBuilder) effectiveFeatures(parentPath []int32, optionsField int32, fs *descriptorpb.FeatureSet) *descriptorpb.FeatureSet {
	if fs == nil {
		return nil
	}
	if b.ann != nil && b.ann.IsPass2OnlyFeaturesPath(append(slices.Clone(parentPath), optionsField)) {
		return nil
	}
	return demoteCustomFeatureExtensions(fs)
}

func demoteCustomFeatureExtensions(fs *descriptorpb.FeatureSet) *descriptorpb.FeatureSet {
	builtIn := edition.BuiltInExtensionResolver()
	hasCustom := false
	fs.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if fd.IsExtension() && !extensionMatchesResolver(fd, builtIn) {
			hasCustom = true
			return false
		}
		return true
	})
	if !hasCustom {
		return fs
	}
	cloned := cloneFeatureSet(fs)
	hydrateMessageInPlace(cloned, builtIn, newUnknownExtScanner())
	return cloned
}

func (b *fileBuilder) mergeChildFeatures(parent, child *descriptorpb.FeatureSet) (*descriptorpb.FeatureSet, error) {
	if parent != nil && child == nil {
		return parent, nil
	}
	return b.featResolver.Merge(parent, child)
}

func anyFileDeclaresExtensions(files []protoreflect.FileDescriptor) bool {
	for _, fd := range files {
		if fileDeclaresExtensions(fd) {
			return true
		}
	}
	return false
}

func fileDeclaresExtensions(fd protoreflect.FileDescriptor) bool {
	hasExt := false
	ForEachExtensionInFile(fd, func(protoreflect.ExtensionDescriptor) bool {
		hasExt = true
		return false
	})
	return hasExt
}

func (b *fileBuilder) buildEnum(
	edp *descriptorpb.EnumDescriptorProto,
	parent protoreflect.Descriptor,
	index int,
	scope protoreflect.FullName,
	srcPath []int32,
	isNested bool,
	defaultVis descriptorpb.FeatureSet_VisibilityFeature_DefaultSymbolVisibility,
	parentFeatures *descriptorpb.FeatureSet,
) (*Enum, error) {
	if edp == nil {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(scope),
			Reason:   fmt.Sprintf("nil EnumDescriptorProto at index %d", index),
			Err:      ErrInvalidDescriptor,
		}
	}
	name := protoreflect.Name(edp.GetName())
	fullName := appendFullName(scope, name)

	var opts *descriptorpb.EnumOptions
	if edp.Options != nil {
		opts = proto.Clone(edp.Options).(*descriptorpb.EnumOptions)
	}
	resolved, err := b.mergeChildFeatures(parentFeatures, b.effectiveFeatures(srcPath, PathEnumOptions, opts.GetFeatures()))
	if err != nil {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(fullName),
			Err:      ErrInvalidDescriptor,
			Cause:    err,
		}
	}

	explicitVis := edp.GetVisibility()
	en := &Enum{
		file:             b.file,
		parent:           parent,
		index:            index,
		name:             name,
		fullName:         fullName,
		sourcePath:       slices.Clone(srcPath),
		opts:             opts,
		resolvedFeatures: resolved,
		visibility:       explicitVis,
		effectiveVis:     edition.EffectiveVisibility(explicitVis, isNested, defaultVis),
		isClosed:         edition.IsClosedEnum(resolved),
		reservedNames:    newNamesList(edp.GetReservedName()),
		meta:             b.ann.MetaForPath(srcPath),
	}
	if len(edp.GetReservedRange()) > 0 {
		rrs := make([][2]protoreflect.EnumNumber, len(edp.GetReservedRange()))
		for i, rr := range edp.GetReservedRange() {
			rrs[i] = [2]protoreflect.EnumNumber{
				protoreflect.EnumNumber(rr.GetStart()),
				protoreflect.EnumNumber(rr.GetEnd()),
			}
		}
		en.reservedRanges = enumRanges{items: rrs}
	}

	if len(edp.GetValue()) == 0 {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(fullName),
			Reason:   "enums must contain at least one value",
			Err:      ErrInvalidDescriptor,
		}
	}
	vals := make([]*EnumValue, len(edp.GetValue()))
	for i, vdp := range edp.GetValue() {
		if vdp == nil {
			return nil, &Error{
				File:     b.file.path,
				FullName: string(fullName),
				Reason:   fmt.Sprintf("nil EnumValueDescriptorProto at index %d", i),
				Err:      ErrInvalidDescriptor,
			}
		}
		vName := protoreflect.Name(vdp.GetName())
		// Enum values live in the sibling scope of their containing enum.
		vFullName := appendFullName(scope, vName)
		vPath := append(slices.Clone(srcPath), PathEnumValue, int32(i))
		var vopts *descriptorpb.EnumValueOptions
		if vdp.Options != nil {
			vopts = proto.Clone(vdp.Options).(*descriptorpb.EnumValueOptions)
		}
		vResolved, vErr := b.mergeChildFeatures(resolved, b.effectiveFeatures(vPath, PathEnumValueOptions, vopts.GetFeatures()))
		if vErr != nil {
			return nil, &Error{
				File:     b.file.path,
				FullName: string(vFullName),
				Err:      ErrInvalidDescriptor,
				Cause:    vErr,
			}
		}
		vals[i] = &EnumValue{
			file:             b.file,
			parent:           en,
			index:            i,
			name:             vName,
			fullName:         vFullName,
			sourcePath:       vPath,
			number:           protoreflect.EnumNumber(vdp.GetNumber()),
			opts:             vopts,
			resolvedFeatures: vResolved,
			meta:             b.ann.MetaForPath(vPath),
		}
		b.recordSym(vals[i].fullName, symOther)
	}
	en.values = newEnumValueDescriptors(vals)
	b.enumsByFull[fullName] = en
	b.recordSym(fullName, symEnum)
	return en, nil
}

func (b *fileBuilder) buildMessage(
	mdp *descriptorpb.DescriptorProto,
	parent protoreflect.Descriptor,
	index int,
	scope protoreflect.FullName,
	srcPath []int32,
	isNested bool,
	defaultVis descriptorpb.FeatureSet_VisibilityFeature_DefaultSymbolVisibility,
	parentFeatures *descriptorpb.FeatureSet,
	depth int,
) (*Message, error) {
	if mdp == nil {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(scope),
			Reason:   fmt.Sprintf("nil DescriptorProto at index %d", index),
			Err:      ErrInvalidDescriptor,
		}
	}
	name := protoreflect.Name(mdp.GetName())
	fullName := appendFullName(scope, name)
	if depth > maxDescriptorMessageDepth {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(fullName),
			Reason:   fmt.Sprintf("message nesting depth exceeds limit of %d", maxDescriptorMessageDepth),
			Err:      ErrInvalidDescriptor,
		}
	}
	var opts *descriptorpb.MessageOptions
	if mdp.Options != nil {
		opts = proto.Clone(mdp.Options).(*descriptorpb.MessageOptions)
	}
	resolved, err := b.mergeChildFeatures(parentFeatures, b.effectiveFeatures(srcPath, PathMessageOptions, opts.GetFeatures()))
	if err != nil {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(fullName),
			Err:      ErrInvalidDescriptor,
			Cause:    err,
		}
	}

	explicitVis := mdp.GetVisibility()
	msg := &Message{
		file:             b.file,
		parent:           parent,
		index:            index,
		name:             name,
		fullName:         fullName,
		sourcePath:       slices.Clone(srcPath),
		opts:             opts,
		resolvedFeatures: resolved,
		visibility:       explicitVis,
		effectiveVis:     edition.EffectiveVisibility(explicitVis, isNested, defaultVis),
		isMapEntry:       opts.GetMapEntry(),
		isMessageSet:     opts.GetMessageSetWireFormat(),
		reservedNames:    newNamesList(mdp.GetReservedName()),
		meta:             b.ann.MetaForPath(srcPath),
	}
	b.msgsByFull[fullName] = msg
	b.recordSym(fullName, symMessage)
	b.allMessages = append(b.allMessages, msg)

	if len(mdp.GetReservedRange()) > 0 {
		rrs := make([][2]protoreflect.FieldNumber, len(mdp.GetReservedRange()))
		for i, rr := range mdp.GetReservedRange() {
			rrs[i] = [2]protoreflect.FieldNumber{
				protoreflect.FieldNumber(rr.GetStart()),
				protoreflect.FieldNumber(rr.GetEnd()),
			}
		}
		msg.reservedRanges = fieldRanges{items: rrs}
	}

	if len(mdp.GetExtensionRange()) > 0 {
		xrs := make([][2]protoreflect.FieldNumber, len(mdp.GetExtensionRange()))
		xrOpts := make([]*descriptorpb.ExtensionRangeOptions, len(mdp.GetExtensionRange()))
		xrFeats := make([]*descriptorpb.FeatureSet, len(mdp.GetExtensionRange()))
		xrMetas := make([]SourceMeta, len(mdp.GetExtensionRange()))
		for i, xr := range mdp.GetExtensionRange() {
			if xr == nil {
				return nil, &Error{
					File:     b.file.path,
					FullName: string(fullName),
					Reason:   fmt.Sprintf("nil ExtensionRange at index %d", i),
					Err:      ErrInvalidDescriptor,
				}
			}
			xrs[i] = [2]protoreflect.FieldNumber{
				protoreflect.FieldNumber(xr.GetStart()),
				protoreflect.FieldNumber(xr.GetEnd()),
			}
			if xr.Options != nil {
				xrOpts[i] = proto.Clone(xr.Options).(*descriptorpb.ExtensionRangeOptions)
			}
			xrPath := append(slices.Clone(srcPath), PathMessageExtensionRange, int32(i))
			xrResolved, xrErr := b.mergeChildFeatures(resolved, b.effectiveFeatures(xrPath, PathExtensionRangeOptions, xrOpts[i].GetFeatures()))
			if xrErr != nil {
				return nil, &Error{
					File:     b.file.path,
					FullName: string(fullName),
					Reason:   fmt.Sprintf("extension range %d", i),
					Err:      ErrInvalidDescriptor,
					Cause:    xrErr,
				}
			}
			xrFeats[i] = xrResolved
			xrMetas[i] = b.ann.MetaForPath(xrPath)
		}
		msg.extRanges = fieldRanges{items: xrs}
		msg.extRangeOpts = xrOpts
		msg.extRangeFeats = xrFeats
		msg.extRangeMetas = xrMetas
	}

	// Resolve Oneofs BEFORE Fields because oneof member fields inherit from their Oneof.
	oneofs := make([]*Oneof, len(mdp.GetOneofDecl()))
	for i, odp := range mdp.GetOneofDecl() {
		if odp == nil {
			return nil, &Error{
				File:     b.file.path,
				FullName: string(fullName),
				Reason:   fmt.Sprintf("nil OneofDescriptorProto at index %d", i),
				Err:      ErrInvalidDescriptor,
			}
		}
		oName := protoreflect.Name(odp.GetName())
		oFullName := appendFullName(fullName, oName)
		oPath := append(slices.Clone(srcPath), PathMessageOneofDecl, int32(i))
		var oopts *descriptorpb.OneofOptions
		if odp.Options != nil {
			oopts = proto.Clone(odp.Options).(*descriptorpb.OneofOptions)
		}
		oResolved, oErr := b.mergeChildFeatures(resolved, b.effectiveFeatures(oPath, PathOneofOptions, oopts.GetFeatures()))
		if oErr != nil {
			return nil, &Error{
				File:     b.file.path,
				FullName: string(oFullName),
				Err:      ErrInvalidDescriptor,
				Cause:    oErr,
			}
		}
		oneofs[i] = &Oneof{
			file:             b.file,
			parent:           msg,
			index:            i,
			name:             oName,
			fullName:         oFullName,
			sourcePath:       oPath,
			opts:             oopts,
			resolvedFeatures: oResolved,
			meta:             b.ann.MetaForPath(oPath),
		}
		b.recordSym(oneofs[i].fullName, symOther)
	}
	msg.oneofs = newOneofDescriptors(oneofs)

	fields := make([]*Field, len(mdp.GetField()))
	oneofMembers := make([][]*Field, len(oneofs))
	for i, fdp := range mdp.GetField() {
		if fdp == nil {
			return nil, &Error{
				File:     b.file.path,
				FullName: string(fullName),
				Reason:   fmt.Sprintf("nil FieldDescriptorProto at index %d", i),
				Err:      ErrInvalidDescriptor,
			}
		}
		var containingOneof *Oneof
		featParent := resolved
		if fdp.OneofIndex != nil {
			oidx := int(fdp.GetOneofIndex())
			if oidx < 0 || oidx >= len(oneofs) {
				return nil, &Error{
					File:     b.file.path,
					FullName: string(appendFullName(fullName, protoreflect.Name(fdp.GetName()))),
					Reason:   fmt.Sprintf("invalid oneof_index %d", oidx),
					Err:      ErrInvalidDescriptor,
				}
			}
			containingOneof = oneofs[oidx]
			featParent = containingOneof.resolvedFeatures
		}
		fPath := append(slices.Clone(srcPath), PathMessageField, int32(i))
		fld, fErr := b.buildField(fdp, msg, i, fullName, fPath, false, containingOneof, featParent)
		if fErr != nil {
			return nil, fErr
		}
		fields[i] = fld
		if containingOneof != nil {
			oneofMembers[containingOneof.index] = append(oneofMembers[containingOneof.index], fld)
		}
	}
	msg.fields.items = fields

	for i, o := range oneofs {
		o.fields = newFieldDescriptors(oneofMembers[i])
		o.isSynthetic = b.ed == edition.Proto3 && len(oneofMembers[i]) == 1 && oneofMembers[i][0].isProto3Optional
	}

	nestedEnums := make([]*Enum, len(mdp.GetEnumType()))
	for i, edp := range mdp.GetEnumType() {
		ePath := append(slices.Clone(srcPath), PathMessageEnumType, int32(i))
		en, enumErr := b.buildEnum(edp, msg, i, fullName, ePath, true, defaultVis, resolved)
		if enumErr != nil {
			return nil, enumErr
		}
		nestedEnums[i] = en
	}
	msg.enums = newEnumDescriptors(nestedEnums)

	nestedMsgs := make([]*Message, len(mdp.GetNestedType()))
	for i, nmdp := range mdp.GetNestedType() {
		nPath := append(slices.Clone(srcPath), PathMessageNestedType, int32(i))
		nm, nmErr := b.buildMessage(nmdp, msg, i, fullName, nPath, true, defaultVis, resolved, depth+1)
		if nmErr != nil {
			return nil, nmErr
		}
		nestedMsgs[i] = nm
	}
	msg.messages = newMessageDescriptors(nestedMsgs)

	nestedExts := make([]*Field, len(mdp.GetExtension()))
	for i, xdp := range mdp.GetExtension() {
		xPath := append(slices.Clone(srcPath), PathMessageExtension, int32(i))
		ext, extErr := b.buildField(xdp, msg, i, fullName, xPath, true, nil, resolved)
		if extErr != nil {
			return nil, extErr
		}
		nestedExts[i] = ext
	}
	msg.extensions = newExtensionDescriptors(nestedExts)

	return msg, nil
}

func (b *fileBuilder) buildField(
	fdp *descriptorpb.FieldDescriptorProto,
	parent protoreflect.Descriptor,
	index int,
	scope protoreflect.FullName,
	srcPath []int32,
	isExtension bool,
	containingOneof *Oneof,
	parentFeatures *descriptorpb.FeatureSet,
) (*Field, error) {
	if fdp == nil {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(scope),
			Reason:   fmt.Sprintf("nil FieldDescriptorProto at index %d", index),
			Err:      ErrInvalidDescriptor,
		}
	}
	name := protoreflect.Name(fdp.GetName())
	fullName := appendFullName(scope, name)

	var opts *descriptorpb.FieldOptions
	if fdp.Options != nil {
		opts = proto.Clone(fdp.Options).(*descriptorpb.FieldOptions)
	}
	baseFeatures := edition.SynthesizeFieldFeatures(b.ed, fdp, b.effectiveFeatures(srcPath, PathFieldOptions, opts.GetFeatures()))
	resolved, err := b.mergeChildFeatures(parentFeatures, baseFeatures)
	if err != nil {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(fullName),
			Err:      ErrInvalidDescriptor,
			Cause:    err,
		}
	}

	card := protoreflect.Cardinality(fdp.GetLabel())
	if card == 0 {
		card = protoreflect.Optional
	}
	if !card.IsValid() {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(fullName),
			Reason:   fmt.Sprintf("invalid field label %d", fdp.GetLabel()),
			Err:      ErrInvalidDescriptor,
		}
	}
	if b.ed.IsEditions() && card == protoreflect.Optional && edition.IsLegacyRequired(resolved) {
		card = protoreflect.Required
	}
	var kind protoreflect.Kind
	if fdp.Type != nil {
		kind = protoreflect.Kind(fdp.GetType())
	}

	fld := &Field{
		file:             b.file,
		parent:           parent,
		index:            index,
		name:             name,
		fullName:         fullName,
		sourcePath:       slices.Clone(srcPath),
		opts:             opts,
		resolvedFeatures: resolved,
		number:           protoreflect.FieldNumber(fdp.GetNumber()),
		cardinality:      card,
		kind:             kind,
		isExtension:      isExtension,
		isProto3Optional: fdp.GetProto3Optional(),
		isLazy:           opts.GetLazy() || opts.GetUnverifiedLazy(),
		containingOneof:  containingOneof,
		meta:             b.ann.MetaForPath(srcPath),
	}
	if !isExtension {
		fld.containingMsg = parent.(protoreflect.MessageDescriptor)
	}
	b.recordSym(fullName, symOther)
	b.pendingField = append(b.pendingField, pendingFieldLink{field: fld, proto: fdp})
	return fld, nil
}

func (b *fileBuilder) buildService(
	sdp *descriptorpb.ServiceDescriptorProto,
	index int,
	srcPath []int32,
	fileFeatures *descriptorpb.FeatureSet,
) (*Service, error) {
	if sdp == nil {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(b.file.pkg),
			Reason:   fmt.Sprintf("nil ServiceDescriptorProto at index %d", index),
			Err:      ErrInvalidDescriptor,
		}
	}
	name := protoreflect.Name(sdp.GetName())
	fullName := appendFullName(b.file.pkg, name)

	var opts *descriptorpb.ServiceOptions
	if sdp.Options != nil {
		opts = proto.Clone(sdp.Options).(*descriptorpb.ServiceOptions)
	}
	resolved, err := b.mergeChildFeatures(fileFeatures, b.effectiveFeatures(srcPath, PathServiceOptions, opts.GetFeatures()))
	if err != nil {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(fullName),
			Err:      ErrInvalidDescriptor,
			Cause:    err,
		}
	}

	svc := &Service{
		file:             b.file,
		index:            index,
		name:             name,
		fullName:         fullName,
		sourcePath:       slices.Clone(srcPath),
		opts:             opts,
		resolvedFeatures: resolved,
		meta:             b.ann.MetaForPath(srcPath),
	}
	b.recordSym(fullName, symService)

	methods := make([]*Method, len(sdp.GetMethod()))
	for i, mdp := range sdp.GetMethod() {
		if mdp == nil {
			return nil, &Error{
				File:     b.file.path,
				FullName: string(fullName),
				Reason:   fmt.Sprintf("nil MethodDescriptorProto at index %d", i),
				Err:      ErrInvalidDescriptor,
			}
		}
		mName := protoreflect.Name(mdp.GetName())
		mFullName := appendFullName(fullName, mName)
		mPath := append(slices.Clone(srcPath), PathServiceMethod, int32(i))
		var mopts *descriptorpb.MethodOptions
		if mdp.Options != nil {
			mopts = proto.Clone(mdp.Options).(*descriptorpb.MethodOptions)
		}
		mResolved, mErr := b.mergeChildFeatures(resolved, b.effectiveFeatures(mPath, PathMethodOptions, mopts.GetFeatures()))
		if mErr != nil {
			return nil, &Error{
				File:     b.file.path,
				FullName: string(mFullName),
				Err:      ErrInvalidDescriptor,
				Cause:    mErr,
			}
		}
		meth := &Method{
			file:              b.file,
			parent:            svc,
			index:             i,
			name:              mName,
			fullName:          mFullName,
			sourcePath:        mPath,
			opts:              mopts,
			resolvedFeatures:  mResolved,
			isStreamingClient: mdp.GetClientStreaming(),
			isStreamingServer: mdp.GetServerStreaming(),
			meta:              b.ann.MetaForPath(mPath),
		}
		methods[i] = meth
		b.recordSym(meth.fullName, symOther)
		b.pendingMeth = append(b.pendingMeth, pendingMethodLink{method: meth, proto: mdp})
	}
	svc.methods = newMethodDescriptors(methods)
	return svc, nil
}

func (b *fileBuilder) resolveSymbol(
	raw string,
	relativeTo protoreflect.FullName,
	typeOnly bool,
) (protoreflect.FullName, symKind, bool) {
	var matchedKind symKind
	cand, matchedInScope, committedAggregate := ResolveScopedName(raw, relativeTo, typeOnly, func(fn protoreflect.FullName) ScopeSymbolClass {
		k := b.symTable[fn]
		if k != symNone {
			matchedKind = k
		}
		return k.scopeClass()
	})
	if raw == "" {
		return "", symNone, false
	}
	if matchedInScope && !committedAggregate {
		return cand, matchedKind, true
	}
	kind := b.symTable[cand]
	return cand, kind, kind != symNone
}

func prefixLinkRole(role, reason string) string {
	if role == "" {
		return reason
	}
	return role + ": " + reason
}

func (b *fileBuilder) lookupMessage(
	owner protoreflect.FullName,
	role string,
	raw string,
	relativeTo protoreflect.FullName,
	typeOnly bool,
) (protoreflect.MessageDescriptor, error) {
	fn, kind, ok := b.resolveSymbol(raw, relativeTo, typeOnly)
	if !ok {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(owner),
			Reason:   prefixLinkRole(role, fmt.Sprintf("unresolved message type %q", raw)),
			Err:      ErrUnresolvedSymbol,
		}
	}
	if kind != symMessage {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(owner),
			Reason:   prefixLinkRole(role, fmt.Sprintf("%q (%s) is not a message type", raw, fn)),
			Err:      ErrInvalidDescriptor,
		}
	}
	if md, exists := b.msgsByFull[fn]; exists {
		return md, nil
	}
	return nil, &Error{
		File:     b.file.path,
		FullName: string(owner),
		Reason:   prefixLinkRole(role, fmt.Sprintf("unresolved message type %q", raw)),
		Err:      ErrUnresolvedSymbol,
	}
}

func (b *fileBuilder) lookupEnum(
	owner protoreflect.FullName,
	raw string,
	relativeTo protoreflect.FullName,
	typeOnly bool,
) (protoreflect.EnumDescriptor, error) {
	fn, kind, ok := b.resolveSymbol(raw, relativeTo, typeOnly)
	if !ok {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(owner),
			Reason:   fmt.Sprintf("unresolved enum type %q", raw),
			Err:      ErrUnresolvedSymbol,
		}
	}
	if kind != symEnum {
		return nil, &Error{
			File:     b.file.path,
			FullName: string(owner),
			Reason:   fmt.Sprintf("%q (%s) is not an enum type", raw, fn),
			Err:      ErrInvalidDescriptor,
		}
	}
	if ed, exists := b.enumsByFull[fn]; exists {
		return ed, nil
	}
	return nil, &Error{
		File:     b.file.path,
		FullName: string(owner),
		Reason:   fmt.Sprintf("unresolved enum type %q", raw),
		Err:      ErrUnresolvedSymbol,
	}
}

func (b *fileBuilder) crossLinkAll() error {
	for _, pf := range b.pendingField {
		f := pf.field
		fdp := pf.proto

		if f.isExtension {
			extendee, err := b.lookupMessage(f.fullName, "extendee", fdp.GetExtendee(), f.fullName, false)
			if err != nil {
				return err
			}
			f.containingMsg = extendee
		}

		switch f.kind {
		case protoreflect.MessageKind, protoreflect.GroupKind:
			md, err := b.lookupMessage(f.fullName, "", fdp.GetTypeName(), f.fullName, true)
			if err != nil {
				return err
			}
			f.msgDesc = md
		case protoreflect.EnumKind:
			ed, err := b.lookupEnum(f.fullName, fdp.GetTypeName(), f.fullName, true)
			if err != nil {
				return err
			}
			f.enumDesc = ed
		case 0:
			// Infer from type_name if Type was omitted in an unlinked proto.
			rawType := fdp.GetTypeName()
			if rawType == "" {
				return &Error{
					File:     b.file.path,
					FullName: string(f.fullName),
					Reason:   "missing field type",
					Err:      ErrInvalidDescriptor,
				}
			}
			fn, kind, ok := b.resolveSymbol(rawType, f.fullName, true)
			if ok && kind == symMessage {
				f.kind = protoreflect.MessageKind
				f.msgDesc = b.msgsByFull[fn]
			} else if ok && kind == symEnum {
				f.kind = protoreflect.EnumKind
				f.enumDesc = b.enumsByFull[fn]
			} else if ok {
				return &Error{
					File:     b.file.path,
					FullName: string(f.fullName),
					Reason:   fmt.Sprintf("%q (%s) is not a message or enum type", rawType, fn),
					Err:      ErrInvalidDescriptor,
				}
			} else {
				return &Error{
					File:     b.file.path,
					FullName: string(f.fullName),
					Reason:   fmt.Sprintf("unresolved field type %q", rawType),
					Err:      ErrUnresolvedSymbol,
				}
			}
		default:
			if !f.kind.IsValid() {
				return &Error{
					File:     b.file.path,
					FullName: string(f.fullName),
					Reason:   fmt.Sprintf("invalid field type %d", fdp.GetType()),
					Err:      ErrInvalidDescriptor,
				}
			}
			if fdp.GetTypeName() != "" {
				return &Error{
					File:     b.file.path,
					FullName: string(f.fullName),
					Reason:   fmt.Sprintf("primitive field cannot set type_name %q", fdp.GetTypeName()),
					Err:      ErrInvalidDescriptor,
				}
			}
		}

		// Edition DELIMITED -> GroupKind promotion (skipped on MapEntry fields/targets).
		if b.ed.IsEditions() &&
			f.kind == protoreflect.MessageKind &&
			edition.IsDelimitedEncoding(f.resolvedFeatures) &&
			f.msgDesc != nil && !f.msgDesc.IsMapEntry() &&
			(f.containingMsg == nil || !f.containingMsg.IsMapEntry()) {
			f.kind = protoreflect.GroupKind
		}

		// Effective semantic flags.
		f.hasPresence = f.cardinality != protoreflect.Repeated &&
			(f.isExtension ||
				f.msgDesc != nil ||
				f.containingOneof != nil ||
				edition.HasExplicitPresence(f.resolvedFeatures))

		f.isPacked = f.cardinality == protoreflect.Repeated &&
			isPackableKind(f.kind) &&
			edition.IsPackedEncoding(f.resolvedFeatures)

		f.enforceUTF8 = f.kind == protoreflect.StringKind &&
			edition.EnforcesUTF8(f.resolvedFeatures)

		// JSON and Text names.
		if f.isExtension {
			f.hasJSONName = fdp.JsonName != nil
			f.protoJSONName = fdp.GetJsonName()
			if IsMessageSetTypeExtension(f) {
				bracketed := "[" + string(f.fullName.Parent()) + "]"
				f.jsonName = bracketed
				f.textName = bracketed
			} else {
				bracketed := "[" + string(f.fullName) + "]"
				f.jsonName = bracketed
				f.textName = bracketed
			}
		} else {
			if fdp.JsonName != nil {
				f.hasJSONName = true
				f.jsonName = fdp.GetJsonName()
				f.protoJSONName = fdp.GetJsonName()
			} else {
				f.jsonName = DefaultJSONName(string(f.name))
			}
			f.textName = string(f.name)
			if isGroupLikeField(f) {
				f.textName = string(f.msgDesc.Name())
			}
		}

		// Default value decoding.
		if err := initFieldDefault(f, fdp); err != nil {
			return err
		}
	}

	// Finalize Message field maps and RequiredNumbers now that JSON/Text names and
	// Edition LEGACY_REQUIRED cardinalities are resolved.
	for _, msg := range b.allMessages {
		items := msg.fields.items
		msg.fields = newFieldDescriptors(items)
		if msg.isMapEntry {
			keyFld := msg.fields.ByNumber(1)
			valFld := msg.fields.ByNumber(2)
			if len(items) != 2 || keyFld == nil || valFld == nil ||
				keyFld.Cardinality() == protoreflect.Repeated ||
				valFld.Cardinality() == protoreflect.Repeated ||
				!IsValidMapKeyKind(keyFld.Kind()) ||
				valFld.Kind() == protoreflect.GroupKind {
				return &Error{
					File:     b.file.path,
					FullName: string(msg.fullName),
					Reason:   "map_entry message must declare valid non-repeated key (1) and non-group value (2) fields",
					Err:      ErrInvalidDescriptor,
				}
			}
		}
		var reqNums []protoreflect.FieldNumber
		for _, fld := range items {
			if fld.cardinality == protoreflect.Required {
				reqNums = append(reqNums, fld.number)
			}
		}
		msg.requiredNumbers = newFieldNumbers(reqNums)
		for _, o := range msg.oneofs.items {
			o.fields = newFieldDescriptors(o.fields.items)
		}
	}

	for _, pm := range b.pendingMeth {
		inDesc, err := b.lookupMessage(pm.method.fullName, "input_type", pm.proto.GetInputType(), pm.method.fullName, false)
		if err != nil {
			return err
		}
		outDesc, err := b.lookupMessage(pm.method.fullName, "output_type", pm.proto.GetOutputType(), pm.method.fullName, false)
		if err != nil {
			return err
		}
		pm.method.input = inDesc
		pm.method.output = outDesc
	}
	return nil
}

type unknownExtScanner struct {
	depth    int
	found    bool
	resolver protoregistry.ExtensionTypeResolver
	visit    func(protoreflect.FieldDescriptor, protoreflect.Value) bool
}

func newUnknownExtScanner() *unknownExtScanner {
	s := &unknownExtScanner{}
	s.visit = s.visitField
	return s
}

func extensionMatchesResolver(fd protoreflect.FieldDescriptor, resolver protoregistry.ExtensionTypeResolver) bool {
	xt, err := resolver.FindExtensionByNumber(fd.ContainingMessage().FullName(), fd.Number())
	return err == nil && SameExtensionDescriptor(fd, xt.TypeDescriptor())
}

func descriptorHasMessageOrGroupField(md protoreflect.MessageDescriptor) bool {
	fields := md.Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		k := fd.Kind()
		if fd.IsMap() {
			k = fd.MapValue().Kind()
		}
		if k == protoreflect.MessageKind || k == protoreflect.GroupKind {
			return true
		}
	}
	return false
}

func (s *unknownExtScanner) has(m protoreflect.Message, resolver protoregistry.ExtensionTypeResolver) bool {
	s.depth = 0
	s.found = false
	s.resolver = resolver
	ok := s.scan(m)
	s.resolver = nil
	return ok
}

func (s *unknownExtScanner) scan(m protoreflect.Message) bool {
	if !m.IsValid() || s.depth > maxDescriptorMessageDepth {
		return false
	}
	md := m.Descriptor()
	extRanges := md.ExtensionRanges()
	if raw := m.GetUnknown(); len(raw) > 0 && extRanges.Len() > 0 {
		for len(raw) > 0 {
			num, wtyp, tagLen := protowire.ConsumeTag(raw)
			if tagLen < 0 || extRanges.Has(num) {
				return true
			}
			valLen := protowire.ConsumeFieldValue(num, wtyp, raw[tagLen:])
			if valLen < 0 {
				return true
			}
			raw = raw[tagLen+valLen:]
		}
	}
	if extRanges.Len() == 0 && !descriptorHasMessageOrGroupField(md) {
		return false
	}
	if _, ok := m.Interface().(*descriptorpb.UninterpretedOption); ok {
		return false
	}
	s.depth++
	m.Range(s.visit)
	s.depth--
	return s.found
}

func (s *unknownExtScanner) visitField(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
	if s.resolver != nil && fd.IsExtension() && !extensionMatchesResolver(fd, s.resolver) {
		s.found = true
		return false
	}
	if fd.Kind() != protoreflect.MessageKind && fd.Kind() != protoreflect.GroupKind {
		return true
	}
	switch {
	case fd.IsMap():
		if mv := fd.MapValue(); mv.Kind() == protoreflect.MessageKind || mv.Kind() == protoreflect.GroupKind {
			v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
				if s.scan(mv.Message()) {
					s.found = true
					return false
				}
				return true
			})
		}
	case fd.IsList():
		list := v.List()
		for i := range list.Len() {
			if s.scan(list.Get(i).Message()) {
				s.found = true
				return false
			}
		}
	default:
		if s.scan(v.Message()) {
			s.found = true
		}
	}
	return !s.found
}

func (b *fileBuilder) hydrateAllOptions(resolver protoregistry.ExtensionTypeResolver) {
	seenFeats := make(map[*descriptorpb.FeatureSet]struct{}, 4)
	scanner := newUnknownExtScanner()
	hydrateMsg := func(m proto.Message) {
		if m == nil {
			return
		}
		if fs, ok := m.(*descriptorpb.FeatureSet); ok {
			if _, seen := seenFeats[fs]; seen {
				return
			}
			seenFeats[fs] = struct{}{}
		}
		hydrateMessageInPlace(m, resolver, scanner)
	}

	if b.file.opts != nil {
		hydrateMsg(b.file.opts)
	}
	hydrateMsg(b.file.resolvedFeatures)
	for _, e := range b.file.enums.items {
		b.hydrateEnumOptions(e, hydrateMsg)
	}
	for _, x := range b.file.extensions.items {
		if x.opts != nil {
			hydrateMsg(x.opts)
		}
		hydrateMsg(x.resolvedFeatures)
	}
	for _, m := range b.allMessages {
		if m.opts != nil {
			hydrateMsg(m.opts)
		}
		hydrateMsg(m.resolvedFeatures)
		for _, xro := range m.extRangeOpts {
			if xro != nil {
				hydrateMsg(xro)
			}
		}
		for _, xrf := range m.extRangeFeats {
			hydrateMsg(xrf)
		}
		for _, o := range m.oneofs.items {
			if o.opts != nil {
				hydrateMsg(o.opts)
			}
			hydrateMsg(o.resolvedFeatures)
		}
		for _, fld := range m.fields.items {
			if fld.opts != nil {
				hydrateMsg(fld.opts)
			}
			hydrateMsg(fld.resolvedFeatures)
		}
		for _, e := range m.enums.items {
			b.hydrateEnumOptions(e, hydrateMsg)
		}
		for _, x := range m.extensions.items {
			if x.opts != nil {
				hydrateMsg(x.opts)
			}
			hydrateMsg(x.resolvedFeatures)
		}
	}
	for _, svc := range b.file.services.items {
		if svc.opts != nil {
			hydrateMsg(svc.opts)
		}
		hydrateMsg(svc.resolvedFeatures)
		for _, meth := range svc.methods.items {
			if meth.opts != nil {
				hydrateMsg(meth.opts)
			}
			hydrateMsg(meth.resolvedFeatures)
		}
	}
}

func (b *fileBuilder) hydrateEnumOptions(e *Enum, hydrateMsg func(proto.Message)) {
	if e.opts != nil {
		hydrateMsg(e.opts)
	}
	hydrateMsg(e.resolvedFeatures)
	for _, v := range e.values.items {
		if v.opts != nil {
			hydrateMsg(v.opts)
		}
		hydrateMsg(v.resolvedFeatures)
	}
}

func isPackableKind(k protoreflect.Kind) bool {
	switch k {
	case protoreflect.StringKind, protoreflect.BytesKind, protoreflect.MessageKind, protoreflect.GroupKind:
		return false
	default:
		return k.IsValid()
	}
}

func isGroupLikeField(f *Field) bool {
	if f.kind != protoreflect.GroupKind || f.msgDesc == nil {
		return false
	}
	if strings.ToLower(string(f.msgDesc.Name())) != string(f.name) {
		return false
	}
	if f.msgDesc.ParentFile() != f.file {
		return false
	}
	if f.isExtension {
		return f.parent == f.msgDesc.Parent()
	}
	return f.containingMsg == f.msgDesc.Parent()
}

func appendFullName(scope protoreflect.FullName, name protoreflect.Name) protoreflect.FullName {
	if scope == "" {
		return protoreflect.FullName(name)
	}
	return scope.Append(name)
}

func invalidDefaultError(f *Field, reason string, cause error) error {
	return &Error{
		File:     f.file.path,
		FullName: string(f.fullName),
		Reason:   reason,
		Err:      ErrInvalidDefault,
		Cause:    cause,
	}
}

func initFieldDefault(f *Field, fdp *descriptorpb.FieldDescriptorProto) error {
	if fdp.DefaultValue == nil {
		if f.cardinality == protoreflect.Repeated || f.msgDesc != nil {
			return nil
		}
		f.defaultVal = zeroScalarDefault(f)
		return nil
	}
	if f.cardinality == protoreflect.Repeated {
		return invalidDefaultError(f, "repeated fields cannot have default values", nil)
	}
	if f.msgDesc != nil || f.kind == protoreflect.MessageKind || f.kind == protoreflect.GroupKind {
		return invalidDefaultError(f, "message fields cannot have default values", nil)
	}
	if f.file.ed == edition.Proto3 {
		return invalidDefaultError(f, "explicit default values are not allowed in proto3", nil)
	}
	if !f.hasPresence {
		return invalidDefaultError(f, "implicit-presence fields cannot specify default values", nil)
	}

	raw := fdp.GetDefaultValue()
	f.hasDefault = true

	switch f.kind {
	case protoreflect.BoolKind:
		switch raw {
		case "true":
			f.defaultVal = protoreflect.ValueOfBool(true)
		case "false":
			f.defaultVal = protoreflect.ValueOfBool(false)
		default:
			return invalidDefaultError(f, fmt.Sprintf("invalid bool default %q", raw), nil)
		}
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		v, reason, ok := parseDescriptorSignedInt(raw, 32)
		if !ok {
			return invalidDefaultError(f, fmt.Sprintf("invalid int32 default %q: %s", raw, reason), nil)
		}
		f.defaultVal = protoreflect.ValueOfInt32(int32(v))
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		v, reason, ok := parseDescriptorSignedInt(raw, 64)
		if !ok {
			return invalidDefaultError(f, fmt.Sprintf("invalid int64 default %q: %s", raw, reason), nil)
		}
		f.defaultVal = protoreflect.ValueOfInt64(v)
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		v, reason, ok := parseDescriptorUnsignedInt(raw, math.MaxUint32)
		if !ok {
			return invalidDefaultError(f, fmt.Sprintf("invalid uint32 default %q: %s", raw, reason), nil)
		}
		f.defaultVal = protoreflect.ValueOfUint32(uint32(v))
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		v, reason, ok := parseDescriptorUnsignedInt(raw, math.MaxUint64)
		if !ok {
			return invalidDefaultError(f, fmt.Sprintf("invalid uint64 default %q: %s", raw, reason), nil)
		}
		f.defaultVal = protoreflect.ValueOfUint64(v)
	case protoreflect.FloatKind:
		v, reason, ok := parseDescriptorFloat(raw)
		if !ok {
			return invalidDefaultError(f, fmt.Sprintf("invalid float default %q: %s", raw, reason), nil)
		}
		f.defaultVal = protoreflect.ValueOfFloat32(token.NarrowFloat32(v))
	case protoreflect.DoubleKind:
		v, reason, ok := parseDescriptorFloat(raw)
		if !ok {
			return invalidDefaultError(f, fmt.Sprintf("invalid double default %q: %s", raw, reason), nil)
		}
		f.defaultVal = protoreflect.ValueOfFloat64(v)
	case protoreflect.StringKind:
		f.defaultVal = protoreflect.ValueOfString(raw)
	case protoreflect.BytesKind:
		decoded, err := token.CUnescapeBytes(raw)
		if err != nil {
			return invalidDefaultError(f, "invalid escaping in default value", err)
		}
		f.defaultBytes = decoded
		f.defaultVal = protoreflect.ValueOfBytes(decoded)
	case protoreflect.EnumKind:
		if !token.IsIdent(raw) {
			return invalidDefaultError(f, fmt.Sprintf("enum default value %q must be an identifier", raw), nil)
		}
		ev := f.enumDesc.Values().ByName(protoreflect.Name(raw))
		if ev == nil {
			return invalidDefaultError(f, fmt.Sprintf("enum %s has no value named %q", f.enumDesc.FullName(), raw), nil)
		}
		f.defaultEnumVal = ev
		f.defaultVal = protoreflect.ValueOfEnum(ev.Number())
	}
	return nil
}

func zeroScalarDefault(f *Field) protoreflect.Value {
	switch f.kind {
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(false)
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return protoreflect.ValueOfInt32(0)
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return protoreflect.ValueOfInt64(0)
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return protoreflect.ValueOfUint32(0)
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return protoreflect.ValueOfUint64(0)
	case protoreflect.FloatKind:
		return protoreflect.ValueOfFloat32(0)
	case protoreflect.DoubleKind:
		return protoreflect.ValueOfFloat64(0)
	case protoreflect.StringKind:
		return protoreflect.ValueOfString("")
	case protoreflect.BytesKind:
		return protoreflect.ValueOfBytes(nil)
	case protoreflect.EnumKind:
		if f.enumDesc != nil && f.enumDesc.Values().Len() > 0 {
			return protoreflect.ValueOfEnum(f.enumDesc.Values().Get(0).Number())
		}
		return protoreflect.ValueOfEnum(0)
	default:
		return protoreflect.Value{}
	}
}

func parseDescriptorSignedInt(raw string, bitSize int) (int64, string, bool) {
	if raw == "" {
		return 0, "empty integer literal", false
	}
	neg := raw[0] == '-'
	digits := raw
	if neg {
		digits = raw[1:]
	}
	var maxMag uint64
	if bitSize == 32 {
		if neg {
			maxMag = 1 << 31
		} else {
			maxMag = (1 << 31) - 1
		}
	} else {
		if neg {
			maxMag = 1 << 63
		} else {
			maxMag = (1 << 63) - 1
		}
	}
	mag, reason, ok := parseDescriptorUnsignedInt(digits, maxMag)
	if !ok {
		return 0, reason, false
	}
	if neg {
		return -int64(mag), "", true
	}
	return int64(mag), "", true
}

func parseDescriptorUnsignedInt(digits string, maxVal uint64) (uint64, string, bool) {
	if digits == "" || digits == "0x" || digits == "0X" {
		return 0, "invalid integer literal", false
	}
	v, ok := token.ParseUintLiteral(digits, maxVal)
	if !ok {
		return 0, "integer literal out of range or invalid", false
	}
	return v, "", true
}

func parseDescriptorFloat(raw string) (float64, string, bool) {
	switch raw {
	case "inf":
		return math.Inf(1), "", true
	case "-inf":
		return math.Inf(-1), "", true
	case "nan", "-nan":
		return math.NaN(), "", true
	}
	if raw == "" {
		return 0, "empty float literal", false
	}
	neg := raw[0] == '-'
	digits := raw
	if neg {
		digits = raw[1:]
	}
	if digits == "" {
		return 0, "missing digits in float literal", false
	}
	last := digits[len(digits)-1]
	if last == 'f' || last == 'F' || last == 'e' || last == 'E' || last == '+' || last == '-' {
		return 0, "invalid float literal suffix", false
	}
	v, ok := token.ParseFloatLiteral(digits)
	if !ok {
		return 0, "invalid float literal", false
	}
	if neg {
		v = -v
	}
	return v, "", true
}
