package compile

import (
	"slices"
	"strconv"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

const pathUninterpretedOption int32 = 999

type sourceInfoBuilder struct {
	tree       *syntax.Tree
	li         *span.LineIndex
	mode       syntax.SyntaxMode
	allTokens  []cst.Token
	idxByStart map[int]int
	ct         *cst.CommentTracker
	locs       []*descriptorpb.SourceCodeInfo_Location
}

// buildStage1SourceCodeInfo synthesizes the Stage-1 AST pre-order
// google.protobuf.SourceCodeInfo for tree (prior to Stage-2 option path
// rewriting and RETENTION_SOURCE path filtering).
func buildStage1SourceCodeInfo(tree *syntax.Tree) *descriptorpb.SourceCodeInfo {
	if tree == nil {
		return nil
	}
	var allTokens []cst.Token
	collectAllTokens(tree.Root(), &allTokens)
	idxByStart := make(map[int]int, len(allTokens))
	for i, tok := range allTokens {
		if tok.Kind() != token.KindEOF {
			idxByStart[tok.Span().Start] = i
		}
	}

	b := &sourceInfoBuilder{
		tree:       tree,
		li:         tree.LineIndex(),
		mode:       tree.Mode(),
		allTokens:  allTokens,
		idxByStart: idxByStart,
	}

	var firstTok cst.Token
	if len(allTokens) > 0 {
		firstTok = allTokens[0]
	}
	b.ct = cst.NewCommentTracker(firstTok)

	// Root file location (`path = []`): never receives comments; handles the
	// degenerate 0-token file span rule `[L_eof, C_eof, 0, 0]` / `[0, C_eof, 0]`.
	b.emitRootLocation()

	fv := tree.View()
	var depIdx, pubIdx, weakIdx, optDepIdx int32
	var fileOptIdx int32
	var msgIdx, enumIdx, svcIdx, extIdx int32

	for ch := range fv.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindEmptyDecl:
			ed, _ := syntax.CastEmptyDecl(ch)
			if semi, ok := ed.Semicolon(); ok {
				b.ct.OnEmptySemicolon(semi, b.nextToken(semi))
			}

		case cst.KindSyntaxDecl:
			sd, _ := syntax.CastSyntaxDecl(ch)
			b.emitHeaderDecl(sd.Node(), sd.Semicolon)

		case cst.KindEditionDecl:
			ed, _ := syntax.CastEditionDecl(ch)
			// Both `syntax = ...;` and `edition = ...;` record under path `[12]`.
			b.emitHeaderDecl(ed.Node(), ed.Semicolon)

		case cst.KindPackageDecl:
			pd, _ := syntax.CastPackageDecl(ch)
			b.emitSimpleSemicolonDecl([]int32{descriptor.PathFilePackage}, pd.Node(), pd.Semicolon)

		case cst.KindImportDecl:
			id, _ := syntax.CastImportDecl(ch)
			b.emitImportDecl(id, &depIdx, &pubIdx, &weakIdx, &optDepIdx)

		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			b.emitOptionStatement([]int32{descriptor.PathFileOptions}, &fileOptIdx, od)

		case cst.KindMessageDecl:
			md, _ := syntax.CastMessageDecl(ch)
			b.emitMessageDecl([]int32{descriptor.PathFileMessageType, msgIdx}, md)
			msgIdx++

		case cst.KindEnumDecl:
			ed, _ := syntax.CastEnumDecl(ch)
			b.emitEnumDecl([]int32{descriptor.PathFileEnumType, enumIdx}, ed)
			enumIdx++

		case cst.KindServiceDecl:
			sd, _ := syntax.CastServiceDecl(ch)
			b.emitServiceDecl([]int32{descriptor.PathFileService, svcIdx}, sd)
			svcIdx++

		case cst.KindExtendDecl:
			xd, _ := syntax.CastExtendDecl(ch)
			b.emitExtendDecl(
				[]int32{descriptor.PathFileExtension},
				[]int32{descriptor.PathFileMessageType},
				&extIdx,
				&msgIdx,
				xd,
			)
		}
	}

	return &descriptorpb.SourceCodeInfo{
		Location: b.locs,
	}
}

func collectAllTokens(n cst.Node, dst *[]cst.Token) {
	for el := range n.Children() {
		if tok, ok := el.AsToken(); ok {
			*dst = append(*dst, tok)
			continue
		}
		if ch, ok := el.AsNode(); ok {
			collectAllTokens(ch, dst)
		}
	}
}

func (b *sourceInfoBuilder) nextToken(tok cst.Token) cst.Token {
	if idx, ok := b.idxByStart[tok.Span().Start]; ok && idx+1 < len(b.allTokens) {
		return b.allTokens[idx+1]
	}
	if len(b.allTokens) > 0 {
		return b.allTokens[len(b.allTokens)-1]
	}
	return cst.Token{}
}

func (b *sourceInfoBuilder) emitRootLocation() {
	nonEOFCount := len(b.allTokens)
	if nonEOFCount > 0 && b.allTokens[nonEOFCount-1].Kind() == token.KindEOF {
		nonEOFCount--
	}
	var sp []int32
	if nonEOFCount == 0 {
		var eofLine, eofCol int32
		if len(b.allTokens) > 0 {
			if pos, ok := b.li.OffsetToPos(b.allTokens[0].Span().Start); ok {
				eofLine = int32(pos.Line)
				eofCol = int32(pos.Column)
			}
		}
		if eofLine == 0 {
			sp = []int32{0, eofCol, 0}
		} else {
			sp = []int32{eofLine, eofCol, 0, 0}
		}
	} else {
		first := b.allTokens[0]
		last := b.allTokens[nonEOFCount-1]
		sp = b.spanFromByteSpan(span.Span{Start: first.Span().Start, End: last.Span().End})
	}
	b.locs = append(b.locs, &descriptorpb.SourceCodeInfo_Location{
		Span: sp,
	})
}

func (b *sourceInfoBuilder) spanFromByteSpan(s span.Span) []int32 {
	rng, ok := b.li.SpanToRange(s)
	if !ok {
		return []int32{0, 0, 0}
	}
	return rng.SourceCodeInfoSpan()
}

func (b *sourceInfoBuilder) spanOfNode(n cst.Node) []int32 {
	return b.spanFromByteSpan(n.Span())
}

func (b *sourceInfoBuilder) spanOfToken(tok cst.Token) []int32 {
	return b.spanFromByteSpan(tok.Span())
}

func (b *sourceInfoBuilder) allocLoc(path []int32, sp []int32) *descriptorpb.SourceCodeInfo_Location {
	var p []int32
	if len(path) > 0 {
		p = slices.Clone(path)
	}
	loc := &descriptorpb.SourceCodeInfo_Location{
		Path: p,
		Span: sp,
	}
	b.locs = append(b.locs, loc)
	return loc
}

func applyAttachedComments(loc *descriptorpb.SourceCodeInfo_Location, c cst.AttachedComments) {
	if loc == nil {
		return
	}
	if len(c.LeadingDetached) > 0 {
		loc.LeadingDetachedComments = slices.Clone(c.LeadingDetached)
	}
	if c.Leading != "" {
		loc.LeadingComments = proto.String(c.Leading)
	}
	if c.Trailing != "" {
		loc.TrailingComments = proto.String(c.Trailing)
	}
}

func (b *sourceInfoBuilder) emitHeaderDecl(n cst.Node, semiFn func() (cst.Token, bool)) {
	b.emitSimpleSemicolonDecl([]int32{descriptor.PathFileSyntax}, n, semiFn)
}

func (b *sourceInfoBuilder) emitSimpleSemicolonDecl(path []int32, n cst.Node, semiFn func() (cst.Token, bool)) {
	loc := b.allocLoc(path, b.spanOfNode(n))
	if semi, ok := semiFn(); ok {
		applyAttachedComments(loc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
	}
}

func (b *sourceInfoBuilder) emitImportDecl(
	id syntax.ImportDecl,
	depIdx, pubIdx, weakIdx, optDepIdx *int32,
) {
	mod := id.Modifier()
	if mod == syntax.ImportOption {
		i := *optDepIdx
		*optDepIdx++
		loc := b.allocLoc([]int32{descriptor.PathFileOptionDependency, i}, b.spanOfNode(id.Node()))
		if semi, ok := id.Semicolon(); ok {
			applyAttachedComments(loc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
		}
		return
	}

	i := *depIdx
	*depIdx++
	loc := b.allocLoc([]int32{descriptor.PathFileDependency, i}, b.spanOfNode(id.Node()))
	if modTok, hasMod := id.ModifierToken(); hasMod {
		switch mod {
		case syntax.ImportPublic:
			j := *pubIdx
			*pubIdx++
			b.allocLoc([]int32{descriptor.PathFilePublicDependency, j}, b.spanOfToken(modTok))
		case syntax.ImportWeak:
			k := *weakIdx
			*weakIdx++
			b.allocLoc([]int32{descriptor.PathFileWeakDependency, k}, b.spanOfToken(modTok))
		}
	}
	if semi, ok := id.Semicolon(); ok {
		applyAttachedComments(loc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
	}
}

func (b *sourceInfoBuilder) emitOptionStatement(optionsPath []int32, optIdx *int32, od syntax.OptionDecl) {
	nameView, hasName := od.Name()
	if !hasName || !hasNonEmptyOptionNameParts(nameView) {
		if semi, ok := od.Semicolon(); ok {
			b.ct.OnEmptySemicolon(semi, b.nextToken(semi))
		}
		return
	}
	val, vOK := od.ValueElement()
	if !vOK {
		if semi, ok := od.Semicolon(); ok {
			b.ct.OnEmptySemicolon(semi, b.nextToken(semi))
		}
		return
	}
	valStart, valEnd, valTag, hasVal := classifyOptionValueTokens(od.Node(), val)
	if !hasVal {
		if semi, ok := od.Semicolon(); ok {
			b.ct.OnEmptySemicolon(semi, b.nextToken(semi))
		}
		return
	}

	stmtSpan := b.spanOfNode(od.Node())
	// 1. Enclosing *Options location (no comments).
	b.allocLoc(optionsPath, stmtSpan)

	// 2. UninterpretedOption root (`options_path + [999, u]`) WITH comments!
	u := *optIdx
	*optIdx++
	srcPath := append(slices.Clone(optionsPath), pathUninterpretedOption, u)
	optLoc := b.allocLoc(srcPath, stmtSpan)

	// 3. Option name & NameParts.
	b.emitOptionNameLocations(srcPath, nameView)

	// 4. Option value (`src_path + [val_tag]`).
	b.allocLoc(
		append(slices.Clone(srcPath), valTag),
		b.spanFromByteSpan(span.Span{Start: valStart.Span().Start, End: valEnd.Span().End}),
	)

	if semi, ok := od.Semicolon(); ok {
		applyAttachedComments(optLoc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
	}
}

func (b *sourceInfoBuilder) emitOptionNameLocations(srcPath []int32, nameView syntax.OptionName) {
	namePath := append(slices.Clone(srcPath), 2)
	b.allocLoc(namePath, b.spanOfNode(nameView.Node()))
	var pIdx int32
	for part := range nameView.Parts() {
		if part.Text() == "" {
			continue
		}
		partPath := append(slices.Clone(namePath), pIdx)
		pIdx++
		b.allocLoc(partPath, b.spanOfNode(part.Node()))
		var innerSpan span.Span
		if q, ok := part.Qualified(); ok {
			innerSpan = q.Node().Span()
		} else {
			innerSpan = part.Node().Span()
		}
		b.allocLoc(append(slices.Clone(partPath), 1), b.spanFromByteSpan(innerSpan))
	}
}

func (b *sourceInfoBuilder) emitCompactOptionsList(
	optionsPath []int32,
	optIdx *int32,
	copts syntax.CompactOptions,
	fieldPath []int32,
) {
	// Enclosing `[...]` location is always emitted when `[`..`]` is present,
	// even if `[...]` contains only `default` or `json_name`!
	b.allocLoc(optionsPath, b.spanOfNode(copts.Node()))

	for assign := range copts.Entries() {
		nameView, hasName := assign.Name()
		if !hasName {
			continue
		}
		val, vOK := assign.ValueElement()
		if !vOK {
			continue
		}
		canon := nameView.Canonical()
		if fieldPath != nil && canon == "default" {
			valStart, valEnd, hasVal := optionValueSpanTokens(assign.Node(), val)
			if hasVal {
				b.allocLoc(
					append(slices.Clone(fieldPath), descriptor.PathFieldDefaultValue),
					b.spanFromByteSpan(span.Span{Start: valStart.Span().Start, End: valEnd.Span().End}),
				)
			}
			continue
		}
		if fieldPath != nil && canon == "json_name" {
			valStart, valEnd, hasVal := optionValueSpanTokens(assign.Node(), val)
			if hasVal {
				// Duplicate path quirk: first location spans `json_name = "..."`,
				// second spans `"..."`.
				jsonPath := append(slices.Clone(fieldPath), descriptor.PathFieldJSONName)
				b.allocLoc(jsonPath, b.spanFromByteSpan(span.Span{
					Start: nameView.Node().Span().Start,
					End:   valEnd.Span().End,
				}))
				b.allocLoc(jsonPath, b.spanFromByteSpan(span.Span{
					Start: valStart.Span().Start,
					End:   valEnd.Span().End,
				}))
			}
			continue
		}
		if !hasNonEmptyOptionNameParts(nameView) {
			continue
		}
		valStart, valEnd, valTag, hasVal := classifyOptionValueTokens(assign.Node(), val)
		if !hasVal {
			continue
		}
		u := *optIdx
		*optIdx++
		srcPath := append(slices.Clone(optionsPath), pathUninterpretedOption, u)
		b.allocLoc(srcPath, b.spanFromByteSpan(span.Span{
			Start: nameView.Node().Span().Start,
			End:   valEnd.Span().End,
		}))
		b.emitOptionNameLocations(srcPath, nameView)
		b.allocLoc(
			append(slices.Clone(srcPath), valTag),
			b.spanFromByteSpan(span.Span{Start: valStart.Span().Start, End: valEnd.Span().End}),
		)
	}
}

func optionValueSpanTokens(assignOrDecl cst.Node, valEl cst.Element) (firstTok cst.Token, lastTok cst.Token, ok bool) {
	seenEq := false
	var firstElem cst.Element
	hasFirst := false
	for el := range assignOrDecl.Children() {
		if !seenEq {
			if tok, tOK := el.AsToken(); tOK && tok.Kind() == token.KindSymbol && tok.Text() == "=" {
				seenEq = true
			}
			continue
		}
		if tok, tOK := el.AsToken(); tOK && tok.Kind() == token.KindSymbol && (tok.Text() == ";" || tok.Text() == "," || tok.Text() == "]") {
			break
		}
		if nd, nOK := el.AsNode(); nOK && nd.Kind() == cst.KindError {
			continue
		}
		firstElem = el
		hasFirst = true
		break
	}
	if !hasFirst {
		return cst.Token{}, cst.Token{}, false
	}
	firstTok, ok = firstTokenInElement(firstElem)
	if !ok {
		return cst.Token{}, cst.Token{}, false
	}
	lastTok, ok = lastTokenInElement(valEl)
	if !ok {
		return cst.Token{}, cst.Token{}, false
	}
	return firstTok, lastTok, true
}

func classifyOptionValueTokens(assignOrDecl cst.Node, valEl cst.Element) (firstTok cst.Token, lastTok cst.Token, valTag int32, ok bool) {
	firstTok, lastTok, ok = optionValueSpanTokens(assignOrDecl, valEl)
	if !ok {
		return cst.Token{}, cst.Token{}, 0, false
	}
	_, _, _, valTag, ok = decodeStage1OptionValue(valEl, false)
	if !ok {
		return cst.Token{}, cst.Token{}, 0, false
	}
	return firstTok, lastTok, valTag, true
}

func firstTokenInElement(el cst.Element) (cst.Token, bool) {
	if tok, ok := el.AsToken(); ok {
		return tok, true
	}
	nd, ok := el.AsNode()
	if !ok {
		return cst.Token{}, false
	}
	return firstTokenInNode(nd)
}

func firstTokenInNode(n cst.Node) (cst.Token, bool) {
	for el := range n.Children() {
		if tok, ok := firstTokenInElement(el); ok {
			return tok, true
		}
	}
	return cst.Token{}, false
}

func lastTokenInElement(el cst.Element) (cst.Token, bool) {
	if tok, ok := el.AsToken(); ok {
		return tok, true
	}
	nd, ok := el.AsNode()
	if !ok {
		return cst.Token{}, false
	}
	return lastTokenInNode(nd)
}

func lastTokenInNode(n cst.Node) (cst.Token, bool) {
	var last cst.Token
	found := false
	for el := range n.Children() {
		if tok, ok := lastTokenInElement(el); ok {
			last = tok
			found = true
		}
	}
	return last, found
}

func (b *sourceInfoBuilder) emitMessageDecl(msgPath []int32, md syntax.MessageDecl) {
	// `export` / `local` visibility modifiers are consumed BEFORE the message
	// location begins, so the message span starts at `message`, never `export`/`local`!
	startByte := md.Node().Span().Start
	if kw, ok := md.Keyword(); ok {
		startByte = kw.Span().Start
	}
	endByte := md.Node().Span().End
	msgLoc := b.allocLoc(msgPath, b.spanFromByteSpan(span.Span{Start: startByte, End: endByte}))

	if nm, ok := md.NameToken(); ok {
		b.allocLoc(append(slices.Clone(msgPath), descriptor.PathMessageName), b.spanOfToken(nm))
	}
	if lbrace, ok := md.LBrace(); ok {
		applyAttachedComments(msgLoc, b.ct.OnDeclarationEnd(lbrace, b.nextToken(lbrace)))
	}

	b.emitMessageBodyChildren(msgPath, md.Node())

	if rbrace, ok := md.RBrace(); ok {
		b.ct.OnCloseBrace(rbrace, b.nextToken(rbrace))
	}
}

func (b *sourceInfoBuilder) emitMessageBodyChildren(msgPath []int32, bodyNode cst.Node) {
	var msgOptIdx int32
	var fieldIdx, nestedMsgIdx, nestedEnumIdx, oneofIdx, extIdx int32
	var extRangeIdx, resRangeIdx, resNameIdx int32

	for ch := range bodyNode.ChildNodes() {
		switch ch.Kind() {
		case cst.KindEmptyDecl:
			ed, _ := syntax.CastEmptyDecl(ch)
			if semi, ok := ed.Semicolon(); ok {
				b.ct.OnEmptySemicolon(semi, b.nextToken(semi))
			}

		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			b.emitOptionStatement(append(slices.Clone(msgPath), descriptor.PathMessageOptions), &msgOptIdx, od)

		case cst.KindFieldDecl:
			fd, _ := syntax.CastFieldDecl(ch)
			fPath := append(slices.Clone(msgPath), descriptor.PathMessageField, fieldIdx)
			fieldIdx++
			b.emitFieldDecl(fPath, fd, nil)
			if _, isMap := fd.MapType(); isMap {
				// Synthetic MapEntry emits zero SourceCodeInfo locations, while
				// advancing nested_type index!
				nestedMsgIdx++
			}

		case cst.KindGroupDecl:
			gd, _ := syntax.CastGroupDecl(ch)
			fPath := append(slices.Clone(msgPath), descriptor.PathMessageField, fieldIdx)
			fieldIdx++
			mPath := append(slices.Clone(msgPath), descriptor.PathMessageNestedType, nestedMsgIdx)
			nestedMsgIdx++
			b.emitGroupDecl(fPath, mPath, gd, nil)

		case cst.KindOneofDecl:
			od, _ := syntax.CastOneofDecl(ch)
			oPath := append(slices.Clone(msgPath), descriptor.PathMessageOneofDecl, oneofIdx)
			oneofIdx++
			b.emitOneofDecl(msgPath, oPath, od, &fieldIdx, &nestedMsgIdx)

		case cst.KindMessageDecl:
			nmd, _ := syntax.CastMessageDecl(ch)
			nPath := append(slices.Clone(msgPath), descriptor.PathMessageNestedType, nestedMsgIdx)
			nestedMsgIdx++
			b.emitMessageDecl(nPath, nmd)

		case cst.KindEnumDecl:
			ned, _ := syntax.CastEnumDecl(ch)
			ePath := append(slices.Clone(msgPath), descriptor.PathMessageEnumType, nestedEnumIdx)
			nestedEnumIdx++
			b.emitEnumDecl(ePath, ned)

		case cst.KindExtendDecl:
			xd, _ := syntax.CastExtendDecl(ch)
			b.emitExtendDecl(
				append(slices.Clone(msgPath), descriptor.PathMessageExtension),
				append(slices.Clone(msgPath), descriptor.PathMessageNestedType),
				&extIdx,
				&nestedMsgIdx,
				xd,
			)

		case cst.KindExtensionsDecl:
			xd, _ := syntax.CastExtensionsDecl(ch)
			b.emitExtensionsDecl(msgPath, &extRangeIdx, xd)

		case cst.KindReservedDecl:
			rd, _ := syntax.CastReservedDecl(ch)
			b.emitMessageReservedDecl(msgPath, &resRangeIdx, &resNameIdx, rd)
		}
	}
}

func (b *sourceInfoBuilder) emitFieldDecl(
	fPath []int32,
	fd syntax.FieldDecl,
	extendeeNode *cst.Node,
) {
	fLoc := b.allocLoc(fPath, b.spanOfNode(fd.Node()))

	// On extension fields, `[..., 2]` (`extendee`) is emitted FIRST among child
	// locations (before `label`), pointing back to `<Extendee>` in `extend <Extendee> {`!
	if extendeeNode != nil {
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldExtendee), b.spanOfNode(*extendeeNode))
	}

	if lblTok, ok := fd.LabelToken(); ok {
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldLabel), b.spanOfToken(lblTok))
	}

	if mt, isMap := fd.MapType(); isMap {
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldTypeName), b.spanOfNode(mt.Node()))
	} else if tr, ok := fd.TypeRef(); ok {
		if _, isScalar := tr.Scalar(b.mode); isScalar {
			b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldType), b.spanOfNode(tr.Node()))
		} else {
			b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldTypeName), b.spanOfNode(tr.Node()))
		}
	}

	if nmTok, ok := fd.NameToken(); ok {
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldName), b.spanOfToken(nmTok))
	}
	if tagTok, ok := fd.TagToken(); ok {
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldNumber), b.spanOfToken(tagTok))
	}

	if copts, ok := fd.Options(); ok {
		var optIdx int32
		b.emitCompactOptionsList(
			append(slices.Clone(fPath), descriptor.PathFieldOptions),
			&optIdx,
			copts,
			fPath,
		)
	}

	if semi, ok := fd.Semicolon(); ok {
		applyAttachedComments(fLoc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
	}
}

func (b *sourceInfoBuilder) emitGroupDecl(
	fPath []int32,
	mPath []int32,
	gd syntax.GroupDecl,
	extendeeNode *cst.Node,
) {
	groupSpan := b.spanOfNode(gd.Node())
	// 1. Group field location (never receives comments!).
	b.allocLoc(fPath, groupSpan)

	if extendeeNode != nil {
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldExtendee), b.spanOfNode(*extendeeNode))
	}
	if lblTok, ok := gd.LabelToken(); ok {
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldLabel), b.spanOfToken(lblTok))
	}
	if kwTok, ok := gd.Keyword(); ok {
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldType), b.spanOfToken(kwTok))
	}
	nmTok, hasName := gd.NameToken()
	if hasName {
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldName), b.spanOfToken(nmTok))
	}
	if tagTok, ok := gd.TagToken(); ok {
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldNumber), b.spanOfToken(tagTok))
	}
	if copts, ok := gd.Options(); ok {
		var optIdx int32
		b.emitCompactOptionsList(
			append(slices.Clone(fPath), descriptor.PathFieldOptions),
			&optIdx,
			copts,
			fPath,
		)
	}

	// 2. Synthetic group message location (spans label..`}`, receives `{` comments!).
	msgLoc := b.allocLoc(mPath, groupSpan)
	if hasName {
		b.allocLoc(append(slices.Clone(mPath), descriptor.PathMessageName), b.spanOfToken(nmTok))
		b.allocLoc(append(slices.Clone(fPath), descriptor.PathFieldTypeName), b.spanOfToken(nmTok))
	}
	if lbrace, ok := gd.LBrace(); ok {
		applyAttachedComments(msgLoc, b.ct.OnDeclarationEnd(lbrace, b.nextToken(lbrace)))
	}

	b.emitMessageBodyChildren(mPath, gd.Node())

	if rbrace, ok := gd.RBrace(); ok {
		b.ct.OnCloseBrace(rbrace, b.nextToken(rbrace))
	}
}

func (b *sourceInfoBuilder) emitOneofDecl(
	msgPath []int32,
	oPath []int32,
	od syntax.OneofDecl,
	fieldIdx *int32,
	nestedMsgIdx *int32,
) {
	oLoc := b.allocLoc(oPath, b.spanOfNode(od.Node()))
	if nm, ok := od.NameToken(); ok {
		b.allocLoc(append(slices.Clone(oPath), descriptor.PathOneofName), b.spanOfToken(nm))
	}
	if lbrace, ok := od.LBrace(); ok {
		applyAttachedComments(oLoc, b.ct.OnDeclarationEnd(lbrace, b.nextToken(lbrace)))
	}

	var oneofOptIdx int32
	for ch := range od.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindEmptyDecl:
			ed, _ := syntax.CastEmptyDecl(ch)
			if semi, ok := ed.Semicolon(); ok {
				b.ct.OnEmptySemicolon(semi, b.nextToken(semi))
			}
		case cst.KindOptionDecl:
			optDecl, _ := syntax.CastOptionDecl(ch)
			b.emitOptionStatement(append(slices.Clone(oPath), descriptor.PathOneofOptions), &oneofOptIdx, optDecl)
		case cst.KindFieldDecl:
			fd, _ := syntax.CastFieldDecl(ch)
			fPath := append(slices.Clone(msgPath), descriptor.PathMessageField, *fieldIdx)
			*fieldIdx++
			b.emitFieldDecl(fPath, fd, nil)
		case cst.KindGroupDecl:
			gd, _ := syntax.CastGroupDecl(ch)
			fPath := append(slices.Clone(msgPath), descriptor.PathMessageField, *fieldIdx)
			*fieldIdx++
			mPath := append(slices.Clone(msgPath), descriptor.PathMessageNestedType, *nestedMsgIdx)
			*nestedMsgIdx++
			b.emitGroupDecl(fPath, mPath, gd, nil)
		}
	}

	if rbrace, ok := od.RBrace(); ok {
		b.ct.OnCloseBrace(rbrace, b.nextToken(rbrace))
	}
}

func (b *sourceInfoBuilder) emitExtensionsDecl(
	msgPath []int32,
	extRangeIdx *int32,
	xd syntax.ExtensionsDecl,
) {
	basePath := append(slices.Clone(msgPath), descriptor.PathMessageExtensionRange)
	stmtLoc := b.allocLoc(basePath, b.spanOfNode(xd.Node()))

	firstRangeIdx := *extRangeIdx
	var rangeCount int32
	for rng := range xd.Ranges() {
		rIdx := *extRangeIdx
		*extRangeIdx++
		rangeCount++
		rPath := append(slices.Clone(basePath), rIdx)
		b.allocLoc(rPath, b.spanOfNode(rng.Node()))
		stTok, hasStart := rng.StartToken()
		if hasStart {
			b.allocLoc(append(slices.Clone(rPath), 1), b.spanOfToken(stTok))
		}
		if endTok, hasEnd := rng.EndToken(); hasEnd {
			b.allocLoc(append(slices.Clone(rPath), 2), b.spanOfToken(endTok))
		} else if hasStart {
			// When `to` is omitted (`extensions 6;`), `end` (`[..., 2]`) is
			// emitted with the exact same span as `start`!
			b.allocLoc(append(slices.Clone(rPath), 2), b.spanOfToken(stTok))
		}
	}

	// Bracketed `[...]` option locations are emitted AFTER all range spans of
	// the statement, duplicated once for every range declared in the statement!
	if copts, hasOpts := xd.Options(); hasOpts {
		for k := int32(0); k < rangeCount; k++ {
			rIdx := firstRangeIdx + k
			optsPath := append(slices.Clone(basePath), rIdx, descriptor.PathExtensionRangeOptions)
			var optIdx int32
			b.emitCompactOptionsList(optsPath, &optIdx, copts, nil)
		}
	}

	if semi, ok := xd.Semicolon(); ok {
		applyAttachedComments(stmtLoc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
	}
}

func (b *sourceInfoBuilder) emitMessageReservedDecl(
	msgPath []int32,
	resRangeIdx *int32,
	resNameIdx *int32,
	rd syntax.ReservedDecl,
) {
	hasRanges := false
	for range rd.Ranges() {
		hasRanges = true
		break
	}
	if hasRanges {
		basePath := append(slices.Clone(msgPath), descriptor.PathMessageReservedRange)
		stmtLoc := b.allocLoc(basePath, b.spanOfNode(rd.Node()))
		for rng := range rd.Ranges() {
			rIdx := *resRangeIdx
			*resRangeIdx++
			rPath := append(slices.Clone(basePath), rIdx)
			b.allocLoc(rPath, b.spanOfNode(rng.Node()))
			stEl, hasStart := rng.StartElement()
			if hasStart {
				b.allocLoc(append(slices.Clone(rPath), 1), b.spanFromByteSpan(stEl.Span()))
			}
			if endEl, hasEnd := rng.EndElement(); hasEnd {
				b.allocLoc(append(slices.Clone(rPath), 2), b.spanFromByteSpan(endEl.Span()))
			} else if hasStart {
				b.allocLoc(append(slices.Clone(rPath), 2), b.spanFromByteSpan(stEl.Span()))
			}
		}
		if semi, ok := rd.Semicolon(); ok {
			applyAttachedComments(stmtLoc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
		}
		return
	}

	basePath := append(slices.Clone(msgPath), descriptor.PathMessageReservedName)
	stmtLoc := b.allocLoc(basePath, b.spanOfNode(rd.Node()))
	b.emitReservedNames(basePath, resNameIdx, rd)
	if semi, ok := rd.Semicolon(); ok {
		applyAttachedComments(stmtLoc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
	}
}

func (b *sourceInfoBuilder) emitEnumReservedDecl(
	enumPath []int32,
	resRangeIdx *int32,
	resNameIdx *int32,
	rd syntax.ReservedDecl,
) {
	hasRanges := false
	for range rd.Ranges() {
		hasRanges = true
		break
	}
	if hasRanges {
		basePath := append(slices.Clone(enumPath), descriptor.PathEnumReservedRange)
		stmtLoc := b.allocLoc(basePath, b.spanOfNode(rd.Node()))
		for rng := range rd.Ranges() {
			rIdx := *resRangeIdx
			*resRangeIdx++
			rPath := append(slices.Clone(basePath), rIdx)
			b.allocLoc(rPath, b.spanOfNode(rng.Node()))
			stEl, hasStart := rng.StartElement()
			if hasStart {
				b.allocLoc(append(slices.Clone(rPath), 1), b.spanFromByteSpan(stEl.Span()))
			}
			if endEl, hasEnd := rng.EndElement(); hasEnd {
				b.allocLoc(append(slices.Clone(rPath), 2), b.spanFromByteSpan(endEl.Span()))
			} else if hasStart {
				// Single negative enum reserved quirk (`reserved -5;`): `end`
				// spans only the initial `-` token because the saved start
				// token was captured before `-` was consumed!
				if firstTok, ok := firstTokenInElement(stEl); ok {
					b.allocLoc(append(slices.Clone(rPath), 2), b.spanOfToken(firstTok))
				}
			}
		}
		if semi, ok := rd.Semicolon(); ok {
			applyAttachedComments(stmtLoc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
		}
		return
	}

	basePath := append(slices.Clone(enumPath), descriptor.PathEnumReservedName)
	stmtLoc := b.allocLoc(basePath, b.spanOfNode(rd.Node()))
	b.emitReservedNames(basePath, resNameIdx, rd)
	if semi, ok := rd.Semicolon(); ok {
		applyAttachedComments(stmtLoc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
	}
}

func (b *sourceInfoBuilder) emitReservedNames(basePath []int32, resNameIdx *int32, rd syntax.ReservedDecl) {
	skippedKw := false
	for el := range rd.Node().Children() {
		if nd, ok := el.AsNode(); ok && nd.Kind() == cst.KindStringLiteral {
			nIdx := *resNameIdx
			*resNameIdx++
			b.allocLoc(append(slices.Clone(basePath), nIdx), b.spanOfNode(nd))
			continue
		}
		tok, ok := el.AsToken()
		if !ok || tok.Kind() != token.KindIdent {
			continue
		}
		if !skippedKw && tok.Text() == "reserved" {
			skippedKw = true
			continue
		}
		nIdx := *resNameIdx
		*resNameIdx++
		b.allocLoc(append(slices.Clone(basePath), nIdx), b.spanOfToken(tok))
	}
}

func (b *sourceInfoBuilder) emitEnumDecl(enumPath []int32, ed syntax.EnumDecl) {
	startByte := ed.Node().Span().Start
	if kw, ok := ed.Keyword(); ok {
		startByte = kw.Span().Start
	}
	endByte := ed.Node().Span().End
	eLoc := b.allocLoc(enumPath, b.spanFromByteSpan(span.Span{Start: startByte, End: endByte}))

	if nm, ok := ed.NameToken(); ok {
		b.allocLoc(append(slices.Clone(enumPath), descriptor.PathEnumName), b.spanOfToken(nm))
	}
	if lbrace, ok := ed.LBrace(); ok {
		applyAttachedComments(eLoc, b.ct.OnDeclarationEnd(lbrace, b.nextToken(lbrace)))
	}

	var enumOptIdx, valIdx, resRangeIdx, resNameIdx int32
	for ch := range ed.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindEmptyDecl:
			emp, _ := syntax.CastEmptyDecl(ch)
			if semi, ok := emp.Semicolon(); ok {
				b.ct.OnEmptySemicolon(semi, b.nextToken(semi))
			}
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			b.emitOptionStatement(append(slices.Clone(enumPath), descriptor.PathEnumOptions), &enumOptIdx, od)
		case cst.KindEnumValueDecl:
			ev, _ := syntax.CastEnumValueDecl(ch)
			vPath := append(slices.Clone(enumPath), descriptor.PathEnumValue, valIdx)
			valIdx++
			b.emitEnumValueDecl(vPath, ev)
		case cst.KindReservedDecl:
			rd, _ := syntax.CastReservedDecl(ch)
			b.emitEnumReservedDecl(enumPath, &resRangeIdx, &resNameIdx, rd)
		}
	}

	if rbrace, ok := ed.RBrace(); ok {
		b.ct.OnCloseBrace(rbrace, b.nextToken(rbrace))
	}
}

func (b *sourceInfoBuilder) emitEnumValueDecl(vPath []int32, ev syntax.EnumValueDecl) {
	vLoc := b.allocLoc(vPath, b.spanOfNode(ev.Node()))
	if nm, ok := ev.NameToken(); ok {
		b.allocLoc(append(slices.Clone(vPath), descriptor.PathEnumValueName), b.spanOfToken(nm))
	}
	if numEl, ok := ev.NumberElement(); ok {
		b.allocLoc(append(slices.Clone(vPath), descriptor.PathEnumValueNumber), b.spanFromByteSpan(numEl.Span()))
	}
	if copts, ok := ev.Options(); ok {
		var optIdx int32
		b.emitCompactOptionsList(
			append(slices.Clone(vPath), descriptor.PathEnumValueOptions),
			&optIdx,
			copts,
			nil,
		)
	}
	if semi, ok := ev.Semicolon(); ok {
		applyAttachedComments(vLoc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
	}
}

func (b *sourceInfoBuilder) emitServiceDecl(svcPath []int32, sd syntax.ServiceDecl) {
	sLoc := b.allocLoc(svcPath, b.spanOfNode(sd.Node()))
	if nm, ok := sd.NameToken(); ok {
		b.allocLoc(append(slices.Clone(svcPath), descriptor.PathServiceName), b.spanOfToken(nm))
	}
	if lbrace, ok := sd.LBrace(); ok {
		applyAttachedComments(sLoc, b.ct.OnDeclarationEnd(lbrace, b.nextToken(lbrace)))
	}

	var svcOptIdx, methIdx int32
	for ch := range sd.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindEmptyDecl:
			emp, _ := syntax.CastEmptyDecl(ch)
			if semi, ok := emp.Semicolon(); ok {
				b.ct.OnEmptySemicolon(semi, b.nextToken(semi))
			}
		case cst.KindOptionDecl:
			od, _ := syntax.CastOptionDecl(ch)
			b.emitOptionStatement(append(slices.Clone(svcPath), descriptor.PathServiceOptions), &svcOptIdx, od)
		case cst.KindMethodDecl:
			md, _ := syntax.CastMethodDecl(ch)
			mPath := append(slices.Clone(svcPath), descriptor.PathServiceMethod, methIdx)
			methIdx++
			b.emitMethodDecl(mPath, md)
		}
	}

	if rbrace, ok := sd.RBrace(); ok {
		b.ct.OnCloseBrace(rbrace, b.nextToken(rbrace))
	}
}

func (b *sourceInfoBuilder) emitMethodDecl(mPath []int32, md syntax.MethodDecl) {
	mLoc := b.allocLoc(mPath, b.spanOfNode(md.Node()))
	if nm, ok := md.NameToken(); ok {
		b.allocLoc(append(slices.Clone(mPath), descriptor.PathMethodName), b.spanOfToken(nm))
	}
	if inType, ok := md.Input(); ok {
		if stTok, hasStream := inType.StreamKeyword(); hasStream {
			b.allocLoc(append(slices.Clone(mPath), descriptor.PathMethodClientStreaming), b.spanOfToken(stTok))
		}
		if tr, hasTR := inType.TypeRef(); hasTR {
			b.allocLoc(append(slices.Clone(mPath), descriptor.PathMethodInputType), b.spanOfNode(tr.Node()))
		}
	}
	if outType, ok := md.Output(); ok {
		if stTok, hasStream := outType.StreamKeyword(); hasStream {
			b.allocLoc(append(slices.Clone(mPath), descriptor.PathMethodServerStreaming), b.spanOfToken(stTok))
		}
		if tr, hasTR := outType.TypeRef(); hasTR {
			b.allocLoc(append(slices.Clone(mPath), descriptor.PathMethodOutputType), b.spanOfNode(tr.Node()))
		}
	}

	if lbrace, hasBrace := md.LBrace(); hasBrace {
		applyAttachedComments(mLoc, b.ct.OnDeclarationEnd(lbrace, b.nextToken(lbrace)))
		var methOptIdx int32
		for ch := range md.Node().ChildNodes() {
			switch ch.Kind() {
			case cst.KindEmptyDecl:
				emp, _ := syntax.CastEmptyDecl(ch)
				if semi, ok := emp.Semicolon(); ok {
					b.ct.OnEmptySemicolon(semi, b.nextToken(semi))
				}
			case cst.KindOptionDecl:
				od, _ := syntax.CastOptionDecl(ch)
				b.emitOptionStatement(append(slices.Clone(mPath), descriptor.PathMethodOptions), &methOptIdx, od)
			}
		}
		if rbrace, ok := md.RBrace(); ok {
			b.ct.OnCloseBrace(rbrace, b.nextToken(rbrace))
		}
		return
	}

	if semi, ok := md.Semicolon(); ok {
		applyAttachedComments(mLoc, b.ct.OnDeclarationEnd(semi, b.nextToken(semi)))
	}
}

func (b *sourceInfoBuilder) emitExtendDecl(
	extBasePath []int32,
	groupMsgBasePath []int32,
	extIdx *int32,
	groupMsgIdx *int32,
	xd syntax.ExtendDecl,
) {
	blkLoc := b.allocLoc(extBasePath, b.spanOfNode(xd.Node()))
	var extendeePtr *cst.Node
	if tr, ok := xd.Extendee(); ok {
		nd := tr.Node()
		extendeePtr = &nd
	}
	if lbrace, ok := xd.LBrace(); ok {
		applyAttachedComments(blkLoc, b.ct.OnDeclarationEnd(lbrace, b.nextToken(lbrace)))
	}

	for ch := range xd.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindEmptyDecl:
			emp, _ := syntax.CastEmptyDecl(ch)
			if semi, ok := emp.Semicolon(); ok {
				b.ct.OnEmptySemicolon(semi, b.nextToken(semi))
			}
		case cst.KindFieldDecl:
			fd, _ := syntax.CastFieldDecl(ch)
			ePath := append(slices.Clone(extBasePath), *extIdx)
			*extIdx++
			b.emitFieldDecl(ePath, fd, extendeePtr)
		case cst.KindGroupDecl:
			gd, _ := syntax.CastGroupDecl(ch)
			ePath := append(slices.Clone(extBasePath), *extIdx)
			*extIdx++
			mPath := append(slices.Clone(groupMsgBasePath), *groupMsgIdx)
			*groupMsgIdx++
			b.emitGroupDecl(ePath, mPath, gd, extendeePtr)
		}
	}

	if rbrace, ok := xd.RBrace(); ok {
		b.ct.OnCloseBrace(rbrace, b.nextToken(rbrace))
	}
}

func pathKey(path []int32) string {
	if len(path) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.Grow(len(path) * 3)
	for i, v := range path {
		if i > 0 {
			sb.WriteByte('.')
		}
		sb.WriteString(strconv.FormatInt(int64(v), 10))
	}
	return sb.String()
}

// rewriteInterpretedOptionPaths performs the Stage-2 single-pass in-place
// rewrite of SourceCodeInfo.Location paths: each `[..., 999, u]` root present
// in interpretedPaths has its path replaced by `dest_path` (preserving its span
// and comments), while all immediately following contiguous child locations
// carrying `src_path` as a prefix (`name`, `NamePart`, `*_value`) are removed.
func rewriteInterpretedOptionPaths(
	sci *descriptorpb.SourceCodeInfo,
	interpretedPaths map[string][]int32,
) {
	if sci == nil || len(interpretedPaths) == 0 {
		return
	}
	locs := sci.Location
	var out []*descriptorpb.SourceCodeInfo_Location
	copying := false
	matched := false
	var matchSrc []int32

	for i, loc := range locs {
		if matched {
			p := loc.GetPath()
			if len(p) >= len(matchSrc) && slices.Equal(p[:len(matchSrc)], matchSrc) {
				continue
			}
			matched = false
		}

		dest, ok := interpretedPaths[pathKey(loc.GetPath())]
		if !ok {
			if copying {
				out = append(out, loc)
			}
			continue
		}

		matched = true
		matchSrc = slices.Clone(loc.GetPath())
		if !copying {
			copying = true
			out = make([]*descriptorpb.SourceCodeInfo_Location, 0, len(locs))
			out = append(out, locs[:i]...)
		}
		repl := proto.Clone(loc).(*descriptorpb.SourceCodeInfo_Location)
		repl.Path = slices.Clone(dest)
		out = append(out, repl)
	}

	if copying {
		sci.Location = out
	}
}
