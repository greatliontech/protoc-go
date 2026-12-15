package workspace

import (
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type cstDeclEntry struct {
	fullName   protoreflect.FullName
	name       string
	parent     protoreflect.FullName
	enumParent protoreflect.FullName
	kind       compile.SymbolKind
	span       span.Span
	nameSpan   span.Span
	node       cst.Node
	deprecated bool
}

type refSegment struct {
	text string
	span span.Span
}

type fileRefOccurrence struct {
	targetFullName   protoreflect.FullName
	targetEnumParent protoreflect.FullName
	targetKind       compile.SymbolKind
	definingFile     string
	definingPkg      protoreflect.FullName
	lexicalPkg       protoreflect.FullName // package of lexical resolution anchor (file pkg or enclosing aggregate msg pkg)
	lexicalAnchor    protoreflect.FullName // lexical scope anchor passed to ResolveScopedName
	refSpan          span.Span
	identSpan        span.Span // terminal identifier span
	segs             []refSegment
	hasLeadingDot    bool
	isBracketed      bool
	isLexicalRef     bool // true for TypeRef and (ext)/[ext]/[ExtMsg] lexically scoped references
	lookupTypesOnly  bool // true when resolved with compile.LookupTypes
	allowOptionExt   bool // true when option-only extensions/fields are visible
}

func refMatchesSymbolFile(sym *SymbolInfo, refDefFile string) bool {
	return sym == nil || sym.File == "" || refDefFile == "" || sym.File == refDefFile
}

func descriptorFilePath(d protoreflect.Descriptor) string {
	if d == nil || d.ParentFile() == nil {
		return ""
	}
	return d.ParentFile().Path()
}

func (r fileRefOccurrence) packageSegmentCount() int {
	if r.definingPkg == "" || len(r.segs) == 0 {
		return 0
	}
	totalComps := fullNameComponentCount(r.targetFullName)
	pkgComps := fullNameComponentCount(r.definingPkg)
	declComps := totalComps - pkgComps
	if declComps < 1 || len(r.segs) <= declComps {
		return 0
	}
	return len(r.segs) - declComps
}

func newTokenRefOccurrence(
	tok cst.Token,
	targetFull protoreflect.FullName,
	targetKind compile.SymbolKind,
	definingFile string,
	definingPkg protoreflect.FullName,
) fileRefOccurrence {
	sp := tok.Span()
	return fileRefOccurrence{
		targetFullName: targetFull,
		targetKind:     targetKind,
		definingFile:   definingFile,
		definingPkg:    definingPkg,
		refSpan:        sp,
		identSpan:      sp,
		segs:           []refSegment{{text: tok.Text(), span: sp}},
	}
}

func newEnumTokenRefOccurrence(
	tok cst.Token,
	targetFull protoreflect.FullName,
	enumParent protoreflect.FullName,
	definingFile string,
	definingPkg protoreflect.FullName,
) fileRefOccurrence {
	occ := newTokenRefOccurrence(tok, targetFull, compile.SymbolEnumValue, definingFile, definingPkg)
	occ.targetEnumParent = enumParent
	return occ
}

func newNodeRefOccurrence(
	n cst.Node,
	targetFull protoreflect.FullName,
	targetKind compile.SymbolKind,
	definingFile string,
	definingPkg protoreflect.FullName,
	lexicalPkg protoreflect.FullName,
	lexicalAnchor protoreflect.FullName,
	isBracketed bool,
	isLexicalRef bool,
) fileRefOccurrence {
	segs, hasLeadingDot := extractNodeRefSegments(n, isBracketed)
	idSpan := n.Span()
	if len(segs) > 0 {
		idSpan = segs[len(segs)-1].span
	}
	return fileRefOccurrence{
		targetFullName: targetFull,
		targetKind:     targetKind,
		definingFile:   definingFile,
		definingPkg:    definingPkg,
		lexicalPkg:     lexicalPkg,
		lexicalAnchor:  lexicalAnchor,
		refSpan:        n.Span(),
		identSpan:      idSpan,
		segs:           segs,
		hasLeadingDot:  hasLeadingDot,
		isBracketed:    isBracketed,
		isLexicalRef:   isLexicalRef,
	}
}

func extractNodeRefSegments(n cst.Node, isBracketed bool) ([]refSegment, bool) {
	if !isBracketed {
		var segs []refSegment
		hasLeadingDot := false
		for tok := range n.Tokens() {
			if tok.Kind() == token.KindEOF {
				continue
			}
			if len(segs) == 0 && tok.Kind() == token.KindSymbol && tok.Text() == "." {
				hasLeadingDot = true
				continue
			}
			if tok.Kind() == token.KindIdent {
				segs = append(segs, refSegment{text: tok.Text(), span: tok.Span()})
			}
		}
		return segs, hasLeadingDot
	}

	type byteAt struct {
		b   byte
		off int
	}
	var chars []byteAt
	for tok := range n.ChildTokens() {
		if tok.Kind() != token.KindURLChars {
			continue
		}
		base := tok.Span().Start
		txt := tok.Text()
		for i := range len(txt) {
			chars = append(chars, byteAt{b: txt[i], off: base + i})
		}
	}
	if len(chars) == 0 {
		return nil, false
	}
	startIdx := 0
	for i := len(chars) - 1; i >= 0; i-- {
		if chars[i].b == '/' {
			startIdx = i + 1
			break
		}
	}
	hasLeadingDot := false
	if startIdx < len(chars) && chars[startIdx].b == '.' {
		hasLeadingDot = true
		startIdx++
	}
	var segs []refSegment
	for i := startIdx; i < len(chars); {
		if chars[i].b == '.' {
			i++
			continue
		}
		runStart := i
		var sb strings.Builder
		for i < len(chars) && chars[i].b != '.' {
			sb.WriteByte(chars[i].b)
			i++
		}
		segs = append(segs, refSegment{
			text: sb.String(),
			span: span.Span{
				Start: chars[runStart].off,
				End:   chars[i-1].off + 1,
			},
		})
	}
	return segs, hasLeadingDot
}

func matchSegmentAtOffset(segs []refSegment, offset int) int {
	for i, seg := range segs {
		if offset >= seg.span.Start && offset < seg.span.End {
			return i
		}
	}
	for i, seg := range segs {
		if offset == seg.span.End {
			return i
		}
	}
	return -1
}

func fullNameComponentCount(fn protoreflect.FullName) int {
	if fn == "" {
		return 0
	}
	return strings.Count(string(fn), ".") + 1
}

func stripTrailingComponents(fn protoreflect.FullName, count int) protoreflect.FullName {
	cur := fn
	for range count {
		cur = cur.Parent()
	}
	return cur
}

func matchPackagePrefixSpan(ref fileRefOccurrence, pkgName protoreflect.FullName) (span.Span, bool) {
	if pkgName == "" || ref.definingPkg != pkgName {
		return span.Span{}, false
	}
	pkgSegs := ref.packageSegmentCount()
	if pkgSegs <= 0 {
		return span.Span{}, false
	}
	return span.Span{
		Start: ref.segs[0].span.Start,
		End:   ref.segs[pkgSegs-1].span.End,
	}, true
}

func matchParentMessagePrefixSpan(ref fileRefOccurrence, parentMsg protoreflect.FullName) (span.Span, bool) {
	if parentMsg == "" || len(ref.segs) < 2 || !strings.HasPrefix(string(ref.targetFullName), string(parentMsg)+".") {
		return span.Span{}, false
	}
	totalComps := fullNameComponentCount(ref.targetFullName)
	parentComps := fullNameComponentCount(parentMsg)
	trailingAfterParent := totalComps - parentComps
	idx := len(ref.segs) - 1 - trailingAfterParent
	if idx >= 0 && idx < len(ref.segs)-1 && ref.segs[idx].text == string(parentMsg.Name()) {
		return ref.segs[idx].span, true
	}
	return span.Span{}, false
}

func indexCSTDeclarationsWithLayout(layout cursorTreeLayout) []cstDeclEntry {
	tree := layout.origTree
	if tree == nil {
		return nil
	}
	walkRoot := layout.effectiveStructTree().Root()
	pkg := filePackage(tree)
	atLeast2024 := tree.Mode().AtLeastEdition2024()
	var out []cstDeclEntry
	appendDecl := func(entry cstDeclEntry, maxEnd int) {
		entry.span = clampSpanEnd(entry.span, maxEnd)
		entry.deprecated = isCSTDeclDeprecatedWithLayout(layout, entry.node, maxEnd)
		out = append(out, entry)
	}

	var walkEnum func(ed syntax.EnumDecl, edRoot cst.Node, maxEnd int, scope protoreflect.FullName)
	walkEnum = func(ed syntax.EnumDecl, edRoot cst.Node, maxEnd int, scope protoreflect.FullName) {
		nm, ok := ed.NameToken()
		nm, ok = validBlockOrMethodDeclNameToken(edRoot, ed.Node(), nm, ok, "{", atLeast2024)
		if !ok || nm.Span().End > maxEnd {
			return
		}
		enumFull := descriptor.JoinFullName(scope, nm.Text())
		appendDecl(cstDeclEntry{
			fullName: enumFull,
			name:     nm.Text(),
			parent:   scope,
			kind:     compile.SymbolEnum,
			span:     ed.Node().Span(),
			nameSpan: nm.Span(),
			node:     ed.Node(),
		}, maxEnd)
		layout.forEachChildNodes(ed.Node(), func(ch cst.Node, _ cst.Node, chMaxEnd int) {
			if ch.Kind() == cst.KindEnumValueDecl {
				ev, _ := syntax.CastEnumValueDecl(ch)
				if vnm, vOK := ev.NameToken(); vOK && vnm.Text() != "" && vnm.Span().End <= chMaxEnd {
					// Sibling enum-value scoping: enum value's FullName lives in `scope`.
					valFull := descriptor.JoinFullName(scope, vnm.Text())
					appendDecl(cstDeclEntry{
						fullName:   valFull,
						name:       vnm.Text(),
						parent:     scope,
						enumParent: enumFull,
						kind:       compile.SymbolEnumValue,
						span:       ev.Node().Span(),
						nameSpan:   vnm.Span(),
						node:       ev.Node(),
					}, chMaxEnd)
				}
			}
		})
	}

	var walkExtend func(xd syntax.ExtendDecl, lexicalScope protoreflect.FullName)
	var walkMsgBody func(body cst.Node, msgFull protoreflect.FullName)

	walkGroup := func(gd syntax.GroupDecl, gdRoot cst.Node, maxEnd int, lexicalScope protoreflect.FullName, isExt bool) {
		nm, ok := validGroupDeclNameToken(gdRoot, gd, atLeast2024)
		if !ok || nm.Span().End > maxEnd {
			return
		}
		groupName := nm.Text()
		fldName := strings.ToLower(groupName)
		fldFull := descriptor.JoinFullName(lexicalScope, fldName)
		fldKind := compile.SymbolField
		if isExt {
			fldKind = compile.SymbolExtension
		}
		appendDecl(cstDeclEntry{
			fullName: fldFull,
			name:     fldName,
			parent:   lexicalScope,
			kind:     fldKind,
			span:     gd.Node().Span(),
			nameSpan: nm.Span(),
			node:     gd.Node(),
		}, maxEnd)
		msgFull := descriptor.JoinFullName(lexicalScope, groupName)
		appendDecl(cstDeclEntry{
			fullName: msgFull,
			name:     groupName,
			parent:   lexicalScope,
			kind:     compile.SymbolMessage,
			span:     gd.Node().Span(),
			nameSpan: nm.Span(),
			node:     gd.Node(),
		}, maxEnd)
		walkMsgBody(gd.Node(), msgFull)
	}

	walkExtend = func(xd syntax.ExtendDecl, lexicalScope protoreflect.FullName) {
		layout.forEachChildNodes(xd.Node(), func(ch cst.Node, chRoot cst.Node, chMaxEnd int) {
			switch ch.Kind() {
			case cst.KindFieldDecl:
				fd, _ := syntax.CastFieldDecl(ch)
				if nm, ok := validFieldDeclNameTokenInBound(fd, chMaxEnd); ok {
					appendDecl(cstDeclEntry{
						fullName: descriptor.JoinFullName(lexicalScope, nm.Text()),
						name:     nm.Text(),
						parent:   lexicalScope,
						kind:     compile.SymbolExtension,
						span:     fd.Node().Span(),
						nameSpan: nm.Span(),
						node:     fd.Node(),
					}, chMaxEnd)
				}
			case cst.KindGroupDecl:
				gd, _ := syntax.CastGroupDecl(ch)
				walkGroup(gd, chRoot, chMaxEnd, lexicalScope, true)
			}
		})
	}

	walkMsgBody = func(body cst.Node, msgFull protoreflect.FullName) {
		layout.forEachChildNodes(body, func(ch cst.Node, chRoot cst.Node, chMaxEnd int) {
			switch ch.Kind() {
			case cst.KindFieldDecl:
				fd, _ := syntax.CastFieldDecl(ch)
				if nm, ok := validFieldDeclNameTokenInBound(fd, chMaxEnd); ok {
					appendDecl(cstDeclEntry{
						fullName: descriptor.JoinFullName(msgFull, nm.Text()),
						name:     nm.Text(),
						parent:   msgFull,
						kind:     compile.SymbolField,
						span:     fd.Node().Span(),
						nameSpan: nm.Span(),
						node:     fd.Node(),
					}, chMaxEnd)
				}
			case cst.KindGroupDecl:
				gd, _ := syntax.CastGroupDecl(ch)
				walkGroup(gd, chRoot, chMaxEnd, msgFull, false)
			case cst.KindOneofDecl:
				od, _ := syntax.CastOneofDecl(ch)
				nm, ok := od.NameToken()
				if nm, ok = validBlockOrMethodDeclNameToken(chRoot, od.Node(), nm, ok, "{", atLeast2024); ok && nm.Span().End <= chMaxEnd {
					appendDecl(cstDeclEntry{
						fullName: descriptor.JoinFullName(msgFull, nm.Text()),
						name:     nm.Text(),
						parent:   msgFull,
						kind:     compile.SymbolOneof,
						span:     od.Node().Span(),
						nameSpan: nm.Span(),
						node:     od.Node(),
					}, chMaxEnd)
				}
				layout.forEachChildNodes(od.Node(), func(och cst.Node, ochRoot cst.Node, ochMaxEnd int) {
					switch och.Kind() {
					case cst.KindFieldDecl:
						fd, _ := syntax.CastFieldDecl(och)
						if fnm, fOK := validFieldDeclNameTokenInBound(fd, ochMaxEnd); fOK {
							appendDecl(cstDeclEntry{
								fullName: descriptor.JoinFullName(msgFull, fnm.Text()),
								name:     fnm.Text(),
								parent:   msgFull,
								kind:     compile.SymbolField,
								span:     fd.Node().Span(),
								nameSpan: fnm.Span(),
								node:     fd.Node(),
							}, ochMaxEnd)
						}
					case cst.KindGroupDecl:
						gd, _ := syntax.CastGroupDecl(och)
						walkGroup(gd, ochRoot, ochMaxEnd, msgFull, false)
					}
				})
			case cst.KindMessageDecl:
				nmd, _ := syntax.CastMessageDecl(ch)
				nm, ok := nmd.NameToken()
				if nm, ok = validBlockOrMethodDeclNameToken(chRoot, nmd.Node(), nm, ok, "{", atLeast2024); ok && nm.Span().End <= chMaxEnd {
					nestedFull := descriptor.JoinFullName(msgFull, nm.Text())
					appendDecl(cstDeclEntry{
						fullName: nestedFull,
						name:     nm.Text(),
						parent:   msgFull,
						kind:     compile.SymbolMessage,
						span:     nmd.Node().Span(),
						nameSpan: nm.Span(),
						node:     nmd.Node(),
					}, chMaxEnd)
					walkMsgBody(nmd.Node(), nestedFull)
				}
			case cst.KindEnumDecl:
				ned, _ := syntax.CastEnumDecl(ch)
				walkEnum(ned, chRoot, chMaxEnd, msgFull)
			case cst.KindExtendDecl:
				xd, _ := syntax.CastExtendDecl(ch)
				walkExtend(xd, msgFull)
			}
		})
	}

	layout.forEachChildNodes(walkRoot, func(ch cst.Node, chRoot cst.Node, chMaxEnd int) {
		switch ch.Kind() {
		case cst.KindMessageDecl:
			md, _ := syntax.CastMessageDecl(ch)
			nm, ok := md.NameToken()
			if nm, ok = validBlockOrMethodDeclNameToken(chRoot, md.Node(), nm, ok, "{", atLeast2024); ok && nm.Span().End <= chMaxEnd {
				msgFull := descriptor.JoinFullName(pkg, nm.Text())
				appendDecl(cstDeclEntry{
					fullName: msgFull,
					name:     nm.Text(),
					parent:   pkg,
					kind:     compile.SymbolMessage,
					span:     md.Node().Span(),
					nameSpan: nm.Span(),
					node:     md.Node(),
				}, chMaxEnd)
				walkMsgBody(md.Node(), msgFull)
			}
		case cst.KindEnumDecl:
			ed, _ := syntax.CastEnumDecl(ch)
			walkEnum(ed, chRoot, chMaxEnd, pkg)
		case cst.KindExtendDecl:
			xd, _ := syntax.CastExtendDecl(ch)
			walkExtend(xd, pkg)
		case cst.KindServiceDecl:
			sd, _ := syntax.CastServiceDecl(ch)
			nm, ok := sd.NameToken()
			if nm, ok = validBlockOrMethodDeclNameToken(chRoot, sd.Node(), nm, ok, "{", atLeast2024); ok && nm.Span().End <= chMaxEnd {
				svcFull := descriptor.JoinFullName(pkg, nm.Text())
				appendDecl(cstDeclEntry{
					fullName: svcFull,
					name:     nm.Text(),
					parent:   pkg,
					kind:     compile.SymbolService,
					span:     sd.Node().Span(),
					nameSpan: nm.Span(),
					node:     sd.Node(),
				}, chMaxEnd)
				layout.forEachChildNodes(sd.Node(), func(sch cst.Node, schRoot cst.Node, schMaxEnd int) {
					if sch.Kind() == cst.KindMethodDecl {
						meth, _ := syntax.CastMethodDecl(sch)
						mnm, mOK := meth.NameToken()
						if mnm, mOK = validBlockOrMethodDeclNameToken(schRoot, meth.Node(), mnm, mOK, "(", atLeast2024); mOK && mnm.Span().End <= schMaxEnd {
							appendDecl(cstDeclEntry{
								fullName: descriptor.JoinFullName(svcFull, mnm.Text()),
								name:     mnm.Text(),
								parent:   svcFull,
								kind:     compile.SymbolMethod,
								span:     meth.Node().Span(),
								nameSpan: mnm.Span(),
								node:     meth.Node(),
							}, schMaxEnd)
						}
					}
				})
			}
		}
	})
	return out
}

// collectFileReferences walks tree and resolves all type, extendee, RPC,
// custom/built-in option, default enum-value, and Any/[ext] aggregate
// references in filePath against compRes.
func (s *Snapshot) collectFileReferences(
	filePath string,
	tree *syntax.Tree,
	compRes *compile.Result,
) []fileRefOccurrence {
	if tree == nil || compRes == nil || compRes.Symbols() == nil {
		return nil
	}
	key := fileRefsKey{path: filePath, tree: tree, res: compRes}
	if s != nil {
		s.refsMu.RLock()
		if s.refs != nil {
			if cached, ok := s.refs[key]; ok {
				s.refsMu.RUnlock()
				return cached
			}
		}
		s.refsMu.RUnlock()
	}
	computed := s.computeFileReferences(filePath, tree, compRes)
	if s != nil {
		s.refsMu.Lock()
		if s.refs == nil {
			s.refs = make(map[fileRefsKey][]fileRefOccurrence, 4)
		}
		if existing, ok := s.refs[key]; ok {
			s.refsMu.Unlock()
			return existing
		}
		s.refs[key] = computed
		s.refsMu.Unlock()
	}
	return computed
}

type fileRefCollector struct {
	s           *Snapshot
	filePath    string
	tree        *syntax.Tree
	layout      cursorTreeLayout
	compRes     *compile.Result
	syms        *compile.SymbolTable
	pkg         protoreflect.FullName
	mode        syntax.SyntaxMode
	atLeast2024 bool
	rtDeps      map[string]bool
	optDeps     map[string]bool
	out         []fileRefOccurrence
}

func (s *Snapshot) computeFileReferences(
	filePath string,
	tree *syntax.Tree,
	compRes *compile.Result,
) []fileRefOccurrence {
	var layout cursorTreeLayout
	if s != nil {
		if u, err := s.parsedUnit(filePath); err == nil && u != nil && u.tree == tree {
			layout = u.cursorLayout()
		}
	}
	if layout.origTree == nil {
		layout = buildCursorTreeLayout(tree)
	}
	rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
	c := fileRefCollector{
		s:           s,
		filePath:    filePath,
		tree:        tree,
		layout:      layout,
		compRes:     compRes,
		syms:        compRes.Symbols(),
		pkg:         filePackage(tree),
		mode:        tree.Mode(),
		atLeast2024: tree.Mode().AtLeastEdition2024(),
		rtDeps:      rtDeps,
		optDeps:     optDeps,
	}
	c.collectFile()
	return c.out
}

func (c *fileRefCollector) collectFile() {
	walkRoot := c.layout.effectiveStructTree().Root()
	fileAnchor := descriptor.ScopeAnchor(c.pkg, "")
	c.layout.forEachChildNodes(walkRoot, func(ch cst.Node, chRoot cst.Node, chMaxEnd int) {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			c.collectOptionDeclRefs(od, chMaxEnd, "google.protobuf.FileOptions", fileAnchor)
		case cst.KindMessageDecl:
			md, _ := syntax.CastMessageDecl(ch)
			var mName string
			nm, ok := md.NameToken()
			if nm, ok = validBlockOrMethodDeclNameToken(chRoot, md.Node(), nm, ok, "{", c.atLeast2024); ok && nm.Span().End <= chMaxEnd {
				mName = nm.Text()
			}
			c.collectMessageRefs(md.Node(), c.pkg, mName)
		case cst.KindEnumDecl:
			ed, _ := syntax.CastEnumDecl(ch)
			c.collectEnumRefs(ed, chRoot, chMaxEnd, c.pkg)
		case cst.KindExtendDecl:
			xd, _ := syntax.CastExtendDecl(ch)
			c.collectExtendRefs(xd, chMaxEnd, c.pkg)
		case cst.KindServiceDecl:
			sd, _ := syntax.CastServiceDecl(ch)
			c.collectServiceRefs(sd, chRoot, chMaxEnd)
		}
	})
}

func (c *fileRefCollector) recordTypeRef(
	tr syntax.TypeRef,
	anchor protoreflect.FullName,
	lookupMode compile.ResolveMode,
	wantKind compile.SymbolKind,
) {
	if _, isScalar := tr.Scalar(c.mode); isScalar {
		return
	}
	raw := tr.Text()
	if raw == "" {
		return
	}
	res := c.syms.Resolve(c.filePath, c.rtDeps, c.optDeps, raw, anchor, lookupMode, false)
	var targetFull protoreflect.FullName
	var targetKind compile.SymbolKind
	var defFile string
	if res.Status == compile.LookupOK && res.Symbol != nil {
		targetFull = res.Symbol.FullName
		targetKind = res.Symbol.Kind
		defFile = res.Symbol.File
		if wantKind != 0 && targetKind != wantKind {
			reboundFile, found := c.s.findVisibleKindInClosure(c.filePath, defFile, targetFull, wantKind, c.rtDeps, c.optDeps, false, c.compRes)
			if !found {
				return
			}
			targetKind = wantKind
			defFile = reboundFile
		} else if wantKind == 0 && lookupMode == compile.LookupTypes && (!slotAcceptsSymbolKind(refSlotType, targetKind) || res.Symbol.IsSynthetic) {
			reboundKind, reboundFile, found := c.s.findVisibleTypeInClosure(c.filePath, defFile, targetFull, c.rtDeps, c.compRes)
			if !found {
				return
			}
			targetKind = reboundKind
			defFile = reboundFile
		}
	} else if res.Status == compile.LookupNotImported {
		candFull := res.ResolvedName
		if candFull == "" && res.Unimported != nil {
			candFull = res.Unimported.FullName
		}
		var preferred string
		if res.Unimported != nil {
			preferred = res.Unimported.File
		}
		if wantKind != 0 {
			if reboundFile, found := c.s.findVisibleKindInClosure(c.filePath, preferred, candFull, wantKind, c.rtDeps, c.optDeps, false, c.compRes); found {
				targetFull = candFull
				targetKind = wantKind
				defFile = reboundFile
			}
		} else if lookupMode == compile.LookupTypes && (res.Unimported == nil || !slotAcceptsSymbolKind(refSlotType, res.Unimported.Kind) || res.Unimported.IsSynthetic) {
			if reboundKind, reboundFile, found := c.s.findVisibleTypeInClosure(c.filePath, preferred, candFull, c.rtDeps, c.compRes); found {
				targetFull = candFull
				targetKind = reboundKind
				defFile = reboundFile
			}
		}
	}
	if targetFull == "" {
		return
	}
	occ := newNodeRefOccurrence(
		tr.Node(),
		targetFull,
		targetKind,
		defFile,
		c.s.definingPackageOfFile(defFile, c.compRes),
		c.pkg,
		anchor,
		false,
		true,
	)
	occ.lookupTypesOnly = lookupMode == compile.LookupTypes
	c.out = append(c.out, occ)
}

func (c *fileRefCollector) collectEnumRefs(ed syntax.EnumDecl, edRoot cst.Node, maxEnd int, scope protoreflect.FullName) {
	var name string
	nm, ok := ed.NameToken()
	if nm, ok = validBlockOrMethodDeclNameToken(edRoot, ed.Node(), nm, ok, "{", c.atLeast2024); ok && nm.Span().End <= maxEnd {
		name = nm.Text()
	}
	enumAnchor := descriptor.ScopeAnchor(scope, name)
	c.layout.forEachChildNodes(ed.Node(), func(ch cst.Node, _ cst.Node, chMaxEnd int) {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			c.collectOptionDeclRefs(od, chMaxEnd, "google.protobuf.EnumOptions", enumAnchor)
		case cst.KindEnumValueDecl:
			ev, _ := syntax.CastEnumValueDecl(ch)
			var vName string
			if vnm, ok := ev.NameToken(); ok && vnm.Span().End <= chMaxEnd {
				vName = vnm.Text()
			}
			vAnchor := descriptor.ScopeAnchor(scope, vName)
			if copts, ok := ev.Options(); ok && copts.Node().Span().End <= chMaxEnd {
				c.collectCompactOptionRefs(copts, "google.protobuf.EnumValueOptions", vAnchor, nil)
			}
		}
	})
}

func (c *fileRefCollector) collectFieldRefs(fd syntax.FieldDecl, lexicalScope protoreflect.FullName, maxEnd int) {
	var fName string
	if nm, ok := validFieldDeclNameTokenInBound(fd, maxEnd); ok {
		fName = nm.Text()
	}
	fAnchor := descriptor.ScopeAnchor(lexicalScope, fName)
	if mt, isMap := fd.MapType(); isMap {
		if kt, ok := mt.KeyType(); ok && kt.Node().Span().End <= maxEnd {
			c.recordTypeRef(kt, fAnchor, compile.LookupTypes, 0)
		}
		if vt, ok := mt.ValueType(); ok && vt.Node().Span().End <= maxEnd {
			c.recordTypeRef(vt, fAnchor, compile.LookupTypes, 0)
		}
	} else if tr, ok := fd.TypeRef(); ok && tr.Node().Span().End <= maxEnd {
		c.recordTypeRef(tr, fAnchor, compile.LookupTypes, 0)
	}
	if copts, ok := fd.Options(); ok && copts.Node().Span().End <= maxEnd {
		fdCopy := fd
		c.collectCompactOptionRefs(copts, "google.protobuf.FieldOptions", fAnchor, &fdCopy)
	}
}

func (c *fileRefCollector) collectGroupRefs(gd syntax.GroupDecl, gdRoot cst.Node, maxEnd int, lexicalScope protoreflect.FullName) {
	var gName string
	if nm, ok := validGroupDeclNameToken(gdRoot, gd, c.atLeast2024); ok && nm.Span().End <= maxEnd {
		gName = nm.Text()
	}
	gAnchor := descriptor.ScopeAnchor(lexicalScope, strings.ToLower(gName))
	if copts, ok := gd.Options(); ok && copts.Node().Span().End <= maxEnd {
		c.collectCompactOptionRefs(copts, "google.protobuf.FieldOptions", gAnchor, nil)
	}
	c.collectMessageRefs(gd.Node(), lexicalScope, gName)
}

func (c *fileRefCollector) collectExtendRefs(xd syntax.ExtendDecl, maxEnd int, lexicalScope protoreflect.FullName) {
	extAnchor := descriptor.ScopeAnchor(lexicalScope, "")
	if tr, ok := xd.Extendee(); ok && tr.Node().Span().End <= maxEnd {
		c.recordTypeRef(tr, extAnchor, compile.LookupAll, compile.SymbolMessage)
	}
	c.layout.forEachChildNodes(xd.Node(), func(ch cst.Node, chRoot cst.Node, chMaxEnd int) {
		switch ch.Kind() {
		case cst.KindFieldDecl:
			fd, _ := syntax.CastFieldDecl(ch)
			c.collectFieldRefs(fd, lexicalScope, chMaxEnd)
		case cst.KindGroupDecl:
			gd, _ := syntax.CastGroupDecl(ch)
			c.collectGroupRefs(gd, chRoot, chMaxEnd, lexicalScope)
		}
	})
}

func (c *fileRefCollector) collectMessageRefs(body cst.Node, parentScope protoreflect.FullName, mName string) {
	msgFull := descriptor.JoinFullName(parentScope, mName)
	msgAnchor := descriptor.ScopeAnchor(parentScope, mName)
	c.layout.forEachChildNodes(body, func(ch cst.Node, chRoot cst.Node, chMaxEnd int) {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			c.collectOptionDeclRefs(od, chMaxEnd, "google.protobuf.MessageOptions", msgAnchor)
		case cst.KindFieldDecl:
			fd, _ := syntax.CastFieldDecl(ch)
			c.collectFieldRefs(fd, msgFull, chMaxEnd)
		case cst.KindGroupDecl:
			gd, _ := syntax.CastGroupDecl(ch)
			c.collectGroupRefs(gd, chRoot, chMaxEnd, msgFull)
		case cst.KindOneofDecl:
			od, _ := syntax.CastOneofDecl(ch)
			var oName string
			nm, ok := od.NameToken()
			if nm, ok = validBlockOrMethodDeclNameToken(chRoot, od.Node(), nm, ok, "{", c.atLeast2024); ok && nm.Span().End <= chMaxEnd {
				oName = nm.Text()
			}
			oAnchor := descriptor.ScopeAnchor(msgFull, oName)
			c.layout.forEachChildNodes(od.Node(), func(och cst.Node, ochRoot cst.Node, ochMaxEnd int) {
				switch och.Kind() {
				case cst.KindOptionDecl:
					opt, _ := syntax.CastOptionDecl(och)
					c.collectOptionDeclRefs(opt, ochMaxEnd, "google.protobuf.OneofOptions", oAnchor)
				case cst.KindFieldDecl:
					fd, _ := syntax.CastFieldDecl(och)
					c.collectFieldRefs(fd, msgFull, ochMaxEnd)
				case cst.KindGroupDecl:
					gd, _ := syntax.CastGroupDecl(och)
					c.collectGroupRefs(gd, ochRoot, ochMaxEnd, msgFull)
				}
			})
		case cst.KindExtensionsDecl:
			xd, _ := syntax.CastExtensionsDecl(ch)
			if copts, ok := xd.Options(); ok && copts.Node().Span().End <= chMaxEnd {
				c.collectCompactOptionRefs(copts, "google.protobuf.ExtensionRangeOptions", msgAnchor, nil)
			}
		case cst.KindMessageDecl:
			nmd, _ := syntax.CastMessageDecl(ch)
			var nName string
			nm, ok := nmd.NameToken()
			if nm, ok = validBlockOrMethodDeclNameToken(chRoot, nmd.Node(), nm, ok, "{", c.atLeast2024); ok && nm.Span().End <= chMaxEnd {
				nName = nm.Text()
			}
			c.collectMessageRefs(nmd.Node(), msgFull, nName)
		case cst.KindEnumDecl:
			ned, _ := syntax.CastEnumDecl(ch)
			c.collectEnumRefs(ned, chRoot, chMaxEnd, msgFull)
		case cst.KindExtendDecl:
			xd, _ := syntax.CastExtendDecl(ch)
			c.collectExtendRefs(xd, chMaxEnd, msgFull)
		}
	})
}

func (c *fileRefCollector) collectServiceRefs(sd syntax.ServiceDecl, sdRoot cst.Node, maxEnd int) {
	var sName string
	nm, ok := sd.NameToken()
	if nm, ok = validBlockOrMethodDeclNameToken(sdRoot, sd.Node(), nm, ok, "{", c.atLeast2024); ok && nm.Span().End <= maxEnd {
		sName = nm.Text()
	}
	svcFull := descriptor.JoinFullName(c.pkg, sName)
	svcAnchor := descriptor.ScopeAnchor(c.pkg, sName)
	c.layout.forEachChildNodes(sd.Node(), func(sch cst.Node, schRoot cst.Node, schMaxEnd int) {
		switch sch.Kind() {
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(sch)
			c.collectOptionDeclRefs(od, schMaxEnd, "google.protobuf.ServiceOptions", svcAnchor)
		case cst.KindMethodDecl:
			meth, _ := syntax.CastMethodDecl(sch)
			var mName string
			nm, ok := meth.NameToken()
			if nm, ok = validBlockOrMethodDeclNameToken(schRoot, meth.Node(), nm, ok, "(", c.atLeast2024); ok && nm.Span().End <= schMaxEnd {
				mName = nm.Text()
			}
			mAnchor := descriptor.ScopeAnchor(svcFull, mName)
			if inT, ok := meth.Input(); ok {
				if tr, tOK := inT.TypeRef(); tOK && tr.Node().Span().End <= schMaxEnd {
					c.recordTypeRef(tr, mAnchor, compile.LookupAll, compile.SymbolMessage)
				}
			}
			if outT, ok := meth.Output(); ok {
				if tr, tOK := outT.TypeRef(); tOK && tr.Node().Span().End <= schMaxEnd {
					c.recordTypeRef(tr, mAnchor, compile.LookupAll, compile.SymbolMessage)
				}
			}
			for opt := range meth.Options() {
				c.collectOptionDeclRefs(opt, schMaxEnd, "google.protobuf.MethodOptions", mAnchor)
			}
		}
	})
}

func (c *fileRefCollector) collectOptionDeclRefs(
	od syntax.OptionDecl,
	maxEnd int,
	optionsMsgFull protoreflect.FullName,
	anchor protoreflect.FullName,
) {
	if oname, ok := od.Name(); ok && oname.Node().Span().End <= maxEnd {
		valEl, hasVal := od.ValueElement()
		if hasVal && valEl.Span().End > maxEnd {
			valEl = cst.Element{}
			hasVal = false
		}
		c.collectOptionRefs(oname, valEl, hasVal, optionsMsgFull, anchor, nil)
	}
}

func (c *fileRefCollector) collectCompactOptionRefs(
	copts syntax.CompactOptions,
	optionsMsgFull protoreflect.FullName,
	anchor protoreflect.FullName,
	fld *syntax.FieldDecl,
) {
	for entry := range copts.Entries() {
		oname, ok := entry.Name()
		if !ok {
			continue
		}
		valEl, hasVal := entry.ValueElement()
		c.collectOptionRefs(oname, valEl, hasVal, optionsMsgFull, anchor, fld)
	}
}

func (c *fileRefCollector) collectOptionRefs(
	oname syntax.OptionName,
	valEl cst.Element,
	hasVal bool,
	optionsMsgFull protoreflect.FullName,
	anchor protoreflect.FullName,
	fieldForDefault *syntax.FieldDecl,
) {
	canon := oname.Canonical()
	if fieldForDefault != nil && canon == "default" && hasVal {
		c.collectDefaultEnumOptionRef(valEl, *fieldForDefault, anchor)
		return
	}
	if fieldForDefault != nil && canon == "json_name" {
		return
	}

	curMsg := c.s.lookupOptionsMessageDescriptorInClosure(c.filePath, c.rtDeps, c.optDeps, optionsMsgFull, false, c.compRes)
	var leafFD protoreflect.FieldDescriptor
	atRoot := true
	for part := range oname.Parts() {
		rawPart := part.Text()
		if rawPart == "" {
			break
		}
		if part.IsExtension() {
			var extFD protoreflect.FieldDescriptor
			innerNode := part.Node()
			if q, ok := part.Qualified(); ok {
				innerNode = q.Node()
			}
			if extFull, extKind, extFile, ok := c.s.resolveExtensionSlotRef(c.filePath, c.rtDeps, c.optDeps, rawPart, anchor, c.compRes); ok {
				if curMsg != nil && extFull.Parent() == curMsg.FullName() {
					if fd := curMsg.Fields().ByName(extFull.Name()); fd != nil {
						occ := newNodeRefOccurrence(
							innerNode,
							fd.FullName(),
							compile.SymbolField,
							descriptorFilePath(fd),
							fd.ParentFile().Package(),
							c.pkg,
							anchor,
							false,
							true,
						)
						occ.allowOptionExt = true
						c.out = append(c.out, occ)
						extFD = fd
					}
				}
				if extFD == nil && slotAcceptsSymbolKind(refSlotExtension, extKind) {
					occ := newNodeRefOccurrence(
						innerNode,
						extFull,
						extKind,
						extFile,
						c.s.definingPackageOfFile(extFile, c.compRes),
						c.pkg,
						anchor,
						false,
						true,
					)
					occ.allowOptionExt = true
					c.out = append(c.out, occ)
					extFD = c.s.findExtensionFieldDescriptorInFile(extFile, extFull, c.compRes)
				}
			}
			leafFD = extFD
			atRoot = false
			if extFD != nil && (extFD.Kind() == protoreflect.MessageKind || extFD.Kind() == protoreflect.GroupKind) {
				curMsg = extFD.Message()
			} else {
				curMsg = nil
			}
		} else {
			if atRoot && rawPart == "features" && (curMsg == nil || curMsg.Fields().ByName("features") == nil) {
				leafFD = nil
				atRoot = false
				curMsg = c.s.lookupOptionsMessageDescriptorInClosure(c.filePath, c.rtDeps, c.optDeps, "google.protobuf.FeatureSet", false, c.compRes)
				continue
			}
			if curMsg == nil {
				leafFD = nil
				break
			}
			fd := curMsg.Fields().ByName(protoreflect.Name(rawPart))
			if fd == nil {
				leafFD = nil
				break
			}
			c.out = append(c.out, newNodeRefOccurrence(
				part.Node(),
				fd.FullName(),
				compile.SymbolField,
				descriptorFilePath(fd),
				fd.ParentFile().Package(),
				"",
				"",
				false,
				false,
			))
			leafFD = fd
			atRoot = false
			if fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind {
				curMsg = fd.Message()
			} else {
				curMsg = nil
			}
		}
	}

	if !hasVal || leafFD == nil {
		return
	}
	if leafFD.Kind() == protoreflect.EnumKind && leafFD.Enum() != nil {
		if tok, ok := valEl.AsToken(); ok && tok.Kind() == token.KindIdent {
			if ev := leafFD.Enum().Values().ByName(protoreflect.Name(tok.Text())); ev != nil {
				c.out = append(c.out, newEnumTokenRefOccurrence(
					tok,
					ev.FullName(),
					leafFD.Enum().FullName(),
					descriptorFilePath(ev),
					ev.ParentFile().Package(),
				))
			}
		}
	} else if (leafFD.Kind() == protoreflect.MessageKind || leafFD.Kind() == protoreflect.GroupKind) && leafFD.Message() != nil {
		if nd, ok := valEl.AsNode(); ok && nd.Kind() == cst.KindMessageLiteral {
			ml, _ := syntax.CastMessageLiteral(nd)
			c.collectAggregateRefs(ml, leafFD.Message())
		}
	}
}

func (c *fileRefCollector) collectDefaultEnumOptionRef(
	valEl cst.Element,
	fd syntax.FieldDecl,
	anchor protoreflect.FullName,
) {
	tok, ok := valEl.AsToken()
	if !ok || tok.Kind() != token.KindIdent {
		return
	}
	tr, tOK := fd.TypeRef()
	if !tOK {
		return
	}
	if _, isSc := tr.Scalar(c.mode); isSc {
		return
	}
	tRes := c.syms.Resolve(c.filePath, c.rtDeps, c.optDeps, tr.Text(), anchor, compile.LookupTypes, false)
	var enumFull protoreflect.FullName
	var enumFile string
	if tRes.Status == compile.LookupOK && tRes.Symbol != nil {
		if slotAcceptsSymbolKind(refSlotEnum, tRes.Symbol.Kind) {
			enumFull = tRes.Symbol.FullName
			enumFile = tRes.Symbol.File
		} else if !slotAcceptsSymbolKind(refSlotType, tRes.Symbol.Kind) || tRes.Symbol.IsSynthetic {
			if reboundFile, found := c.s.findVisibleKindInClosure(c.filePath, tRes.Symbol.File, tRes.Symbol.FullName, compile.SymbolEnum, c.rtDeps, c.optDeps, false, c.compRes); found {
				enumFull = tRes.Symbol.FullName
				enumFile = reboundFile
			}
		}
	}
	if enumFull != "" && enumFile != "" {
		if evSym, ok := c.syms.LookupEnumValueInFile(enumFile, enumFull, tok.Text()); ok {
			c.out = append(c.out, newEnumTokenRefOccurrence(
				tok,
				evSym.FullName,
				enumFull,
				evSym.File,
				c.s.definingPackageOfFile(evSym.File, c.compRes),
			))
		}
	}
}

func (c *fileRefCollector) collectAggregateRefs(
	ml syntax.MessageLiteral,
	md protoreflect.MessageDescriptor,
) {
	if md == nil {
		return
	}
	anchor := md.FullName()
	for mf := range ml.Fields() {
		fname, hasName := mf.Name()
		if !hasName {
			continue
		}
		valEl, hasVal := mf.ValueElement()
		if fname.IsBracketed() {
			c.collectBracketedAggregateFieldRef(md, anchor, fname, valEl, hasVal)
			continue
		}

		idTok, hasId := fname.IdentToken()
		if !hasId {
			continue
		}
		rawName := idTok.Text()
		fd := md.Fields().ByName(protoreflect.Name(rawName))
		if fd == nil {
			fd = md.Fields().ByTextName(rawName)
		}
		if fd == nil {
			continue
		}
		if !md.IsMapEntry() {
			c.out = append(c.out, newTokenRefOccurrence(
				idTok,
				fd.FullName(),
				compile.SymbolField,
				descriptorFilePath(fd),
				fd.ParentFile().Package(),
			))
		}
		if hasVal {
			c.collectAggregateFieldValue(valEl, fd)
		}
	}
}

func (c *fileRefCollector) collectBracketedAggregateFieldRef(
	curMD protoreflect.MessageDescriptor,
	anchor protoreflect.FullName,
	fname syntax.MessageFieldName,
	valEl cst.Element,
	hasVal bool,
) {
	urlPrefix, fullType := fname.SplitBracketed()
	if urlPrefix != "" {
		if curMD.FullName() != descriptor.AnyFullName ||
			!descriptor.IsStandardAnyTypeURLDomain(urlPrefix) {
			return
		}
		cleanType := strings.TrimPrefix(fullType, ".")
		if cleanType == "" {
			return
		}
		res := c.syms.Resolve(c.filePath, c.rtDeps, c.optDeps, "."+cleanType, "", compile.LookupAll, false)
		var anyMsgFull protoreflect.FullName
		var anyMsgFile string
		if res.Status == compile.LookupOK && res.Symbol != nil {
			if slotAcceptsSymbolKind(refSlotMessage, res.Symbol.Kind) {
				anyMsgFull = res.Symbol.FullName
				anyMsgFile = res.Symbol.File
			} else if reboundFile, found := c.s.findKindInClosure(c.filePath, res.Symbol.File, res.Symbol.FullName, compile.SymbolMessage, c.rtDeps, c.optDeps, false, false, c.compRes); found {
				anyMsgFull = res.Symbol.FullName
				anyMsgFile = reboundFile
			}
		} else if res.Status == compile.LookupNotImported || res.Status == compile.LookupNotFound {
			var preferred string
			if res.Unimported != nil {
				preferred = res.Unimported.File
			}
			if reboundFile, found := c.s.findKindInClosure(c.filePath, preferred, protoreflect.FullName(cleanType), compile.SymbolMessage, c.rtDeps, c.optDeps, false, false, c.compRes); found {
				anyMsgFull = protoreflect.FullName(cleanType)
				anyMsgFile = reboundFile
			}
		}
		if anyMsgFull != "" && anyMsgFile != "" {
			c.out = append(c.out, newNodeRefOccurrence(
				fname.Node(),
				anyMsgFull,
				compile.SymbolMessage,
				anyMsgFile,
				c.s.definingPackageOfFile(anyMsgFile, c.compRes),
				"",
				"",
				true,
				false,
			))
			if hasVal {
				c.collectAggregateMessageValue(valEl, c.s.findMessageDescriptorInFile(anyMsgFile, anyMsgFull, c.compRes))
			}
		}
		return
	}

	enclosingLexPkg := curMD.ParentFile().Package()
	extFull, extKind, extFile, ok := c.s.resolveExtensionSlotRef(c.filePath, c.rtDeps, c.optDeps, fullType, anchor, c.compRes)
	if !ok {
		return
	}
	if slotAcceptsSymbolKind(refSlotExtension, extKind) {
		occ := newNodeRefOccurrence(
			fname.Node(),
			extFull,
			extKind,
			extFile,
			c.s.definingPackageOfFile(extFile, c.compRes),
			enclosingLexPkg,
			anchor,
			true,
			true,
		)
		occ.allowOptionExt = true
		c.out = append(c.out, occ)
		if hasVal {
			c.collectAggregateFieldValue(valEl, c.s.findExtensionFieldDescriptorInFile(extFile, extFull, c.compRes))
		}
	} else if descriptor.IsMessageSetDescriptor(curMD) {
		msgFile := extFile
		hasMsg := slotAcceptsSymbolKind(refSlotMessage, extKind)
		if !hasMsg {
			msgFile, hasMsg = c.s.findKindInClosure(c.filePath, extFile, extFull, compile.SymbolMessage, c.rtDeps, c.optDeps, false, false, c.compRes)
		}
		if hasMsg {
			msgMD := c.s.findMessageDescriptorInFile(msgFile, extFull, c.compRes)
			if isMessageSetExtensionMessage(msgMD, curMD.FullName()) {
				occ := newNodeRefOccurrence(
					fname.Node(),
					extFull,
					compile.SymbolMessage,
					msgFile,
					c.s.definingPackageOfFile(msgFile, c.compRes),
					enclosingLexPkg,
					anchor,
					true,
					true,
				)
				occ.allowOptionExt = true
				c.out = append(c.out, occ)
				if hasVal {
					c.collectAggregateMessageValue(valEl, msgMD)
				}
			}
		}
	}
}

func (c *fileRefCollector) collectAggregateMessageValue(valEl cst.Element, subMD protoreflect.MessageDescriptor) {
	if subMD == nil {
		return
	}
	nd, ok := valEl.AsNode()
	if !ok {
		return
	}
	switch nd.Kind() {
	case cst.KindMessageLiteral:
		subML, _ := syntax.CastMessageLiteral(nd)
		c.collectAggregateRefs(subML, subMD)
	case cst.KindArrayLiteral:
		ll, _ := syntax.CastArrayLiteral(nd)
		for elem := range ll.Elements() {
			if end, eOK := elem.AsNode(); eOK && end.Kind() == cst.KindMessageLiteral {
				subML, _ := syntax.CastMessageLiteral(end)
				c.collectAggregateRefs(subML, subMD)
			}
		}
	}
}

func (c *fileRefCollector) collectAggregateFieldValue(valEl cst.Element, fd protoreflect.FieldDescriptor) {
	if fd == nil {
		return
	}
	if fd.Kind() == protoreflect.EnumKind && fd.Enum() != nil {
		ed := fd.Enum()
		recordEnumTok := func(tok cst.Token) {
			if tok.Kind() != token.KindIdent {
				return
			}
			if ev := ed.Values().ByName(protoreflect.Name(tok.Text())); ev != nil {
				c.out = append(c.out, newEnumTokenRefOccurrence(
					tok,
					ev.FullName(),
					ed.FullName(),
					descriptorFilePath(ev),
					ev.ParentFile().Package(),
				))
			}
		}
		if tok, tOK := valEl.AsToken(); tOK {
			recordEnumTok(tok)
		} else if nd, nOK := valEl.AsNode(); nOK && nd.Kind() == cst.KindArrayLiteral {
			ll, _ := syntax.CastArrayLiteral(nd)
			for elem := range ll.Elements() {
				if tok, tOK := elem.AsToken(); tOK {
					recordEnumTok(tok)
				}
			}
		}
	} else if (fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind) && fd.Message() != nil {
		c.collectAggregateMessageValue(valEl, fd.Message())
	}
}
