package workspace

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
)

type int64Range struct {
	start int64
	end   int64
}

const (
	firstImplReservedFieldTag int64 = 19000
	lastImplReservedFieldTag  int64 = 19999
	maxMessageFieldTag        int64 = 536870911
)

// FieldNumberSuggestion describes an allocated message field number and the
// byte TextEdit for an incomplete, invalid, duplicate, or existing field/group
// declaration on the line containing a cursor offset.
type FieldNumberSuggestion struct {
	Number        int32
	Edit          TextEdit
	NeedsQuickFix bool
}

// SuggestFieldNumber inspects the message or group enclosing offset in path and
// suggests the next available field number (`maxUsed + 1`, skipping reserved
// and extension ranges and 19000..19999) for an untagged, invalid/duplicate, or
// existing field or group declaration on that line.
func (s *Snapshot) SuggestFieldNumber(path string, offset int) (FieldNumberSuggestion, bool, error) {
	if err := source.ValidatePath(path); err != nil {
		return FieldNumberSuggestion{}, false, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return FieldNumberSuggestion{}, false, err
	}
	sug, ok := suggestFieldNumberWithLayout(u.src, u.cursorLayout(), offset)
	return sug, ok, nil
}

// SuggestFieldNumberInSource inspects src at byte offset without requiring a
// Workspace or Snapshot, returning a FieldNumberSuggestion when offset lies on
// a field or group declaration line inside a message or group body.
func SuggestFieldNumberInSource(file string, src []byte, offset int) (FieldNumberSuggestion, bool) {
	tree := syntax.Parse(src, syntax.Options{File: file})
	return suggestFieldNumberWithLayout(src, buildCursorTreeLayout(tree), offset)
}

// NextMessageFieldNumber inspects path at byte offset and returns the next
// available field number (`maxUsed + 1`, skipping reserved and extension
// ranges and 19000..19999) inside the innermost enclosing message, oneof, or
// group body, even when the cursor line is blank or holds an incomplete
// keyword. It returns (0, false, nil) when offset does not sit in a field slot
// inside a message, oneof, or group body.
func (s *Snapshot) NextMessageFieldNumber(path string, offset int) (int32, bool, error) {
	if err := source.ValidatePath(path); err != nil {
		return 0, false, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return 0, false, err
	}
	_, _, _, _, _, nextNum, ok := resolveEnclosingMessageNextTagWithLayout(u.src, u.cursorLayout(), offset)
	return nextNum, ok, nil
}

// NextMessageFieldNumberInSource inspects src at byte offset without requiring
// a Workspace or Snapshot and returns the next available field number inside
// the innermost enclosing message, oneof, or group body.
func NextMessageFieldNumberInSource(file string, src []byte, offset int) (int32, bool) {
	tree := syntax.Parse(src, syntax.Options{File: file})
	_, _, _, _, _, nextNum, ok := resolveEnclosingMessageNextTagWithLayout(src, buildCursorTreeLayout(tree), offset)
	return nextNum, ok
}

func completeNumberAssignment(ctx cursorContext) ([]CompletionItem, bool) {
	stmtToks := ctx.stmtToks
	offset := ctx.offset
	if len(stmtToks) < 2 {
		return nil, false
	}

	eqIdx := -1
	for i, t := range stmtToks {
		if t.Kind() == token.KindSymbol && t.Text() == "[" {
			break
		}
		if t.Kind() == token.KindSymbol && t.Text() == "=" {
			eqIdx = i
			break
		}
	}
	if eqIdx < 1 {
		return nil, false
	}
	lhs := stmtToks[:eqIdx]
	switch ctx.blockKind {
	case cst.KindEnumDecl:
		if len(lhs) != 1 || lhs[0].Kind() != token.KindIdent || lhs[0].Text() == "option" || lhs[0].Text() == "reserved" {
			return nil, false
		}
	case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl:
		var mode syntax.SyntaxMode
		if ctx.tree != nil {
			mode = ctx.tree.Mode()
		}
		if !isValidFieldAssignmentLHS(lhs, ctx.blockKind, mode) {
			return nil, false
		}
	default:
		return nil, false
	}
	afterEq := stmtToks[eqIdx+1:]
	isEnum := ctx.blockKind == cst.KindEnumDecl
	if len(afterEq) > 2 || (len(afterEq) == 2 && !isEnum) {
		return nil, false
	}
	prefix := ""
	repSpan := span.Span{Start: offset, End: offset}
	intAfterMinus := func(minusTok cst.Token) (cst.Token, bool) {
		if ctx.tree == nil {
			return cst.Token{}, false
		}
		next, ok := nextTokenAfter(ctx.tree.Root(), minusTok)
		if !ok {
			return cst.Token{}, false
		}
		if next.Kind() == token.KindInt {
			return next, true
		}
		if next.Kind() == token.KindIdent {
			li := ctx.tree.LineIndex()
			mp, mOK := li.OffsetToPos(minusTok.Span().Start)
			np, nOK := li.OffsetToPos(next.Span().Start)
			if mOK && nOK && mp.Line == np.Line {
				return next, true
			}
		}
		return cst.Token{}, false
	}
	switch len(afterEq) {
	case 0:
		if ctx.tree != nil {
			if tokAt, ok := ctx.tree.Root().TokenAtOffset(offset); ok && tokAt.Span().Start == offset {
				if tokAt.Kind() == token.KindInt || tokAt.Kind() == token.KindIdent {
					repSpan.End = tokAt.Span().End
				} else if isEnum && tokAt.Kind() == token.KindSymbol && tokAt.Text() == "-" {
					repSpan.End = tokAt.Span().End
					if numTok, nOK := intAfterMinus(tokAt); nOK {
						repSpan.End = numTok.Span().End
					}
				}
			}
		}
	case 1:
		t0 := afterEq[0]
		isMinus := isEnum && t0.Kind() == token.KindSymbol && t0.Text() == "-"
		if !isMinus && offset > t0.Span().End {
			return nil, true
		}
		if t0.Kind() != token.KindInt && t0.Kind() != token.KindIdent && !isMinus {
			return nil, true
		}
		if isMinus {
			prefix = "-"
			if numTok, nOK := intAfterMinus(t0); nOK {
				repSpan = span.Span{Start: t0.Span().Start, End: max(numTok.Span().End, offset)}
			} else {
				if offset > t0.Span().End && ctx.tree != nil {
					if tokAt, okAt := ctx.tree.Root().TokenAtOffset(offset); okAt &&
						tokAt.Kind() != token.KindEOF && tokAt.Span().Start == offset && tokAt.Kind() != token.KindSymbol {
						return nil, true
					}
				}
				repSpan = span.Span{Start: t0.Span().Start, End: max(t0.Span().End, offset)}
			}
		} else {
			prefix = t0.Text()[:offset-t0.Span().Start]
			repSpan = t0.Span()
		}
	case 2:
		t0, t1 := afterEq[0], afterEq[1]
		if t0.Kind() != token.KindSymbol || t0.Text() != "-" || (t1.Kind() != token.KindInt && t1.Kind() != token.KindIdent) {
			return nil, true
		}
		if offset > t1.Span().End {
			return nil, true
		}
		prefix = "-" + t1.Text()[:offset-t1.Span().Start]
		repSpan = span.Span{Start: t0.Span().Start, End: t1.Span().End}
	}

	switch ctx.blockKind {
	case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl:
		msgNode := ctx.blockNode
		if ctx.blockKind == cst.KindOneofDecl {
			p, ok := ctx.blockNode.Parent()
			if !ok || (p.Kind() != cst.KindMessageDecl && p.Kind() != cst.KindGroupDecl) {
				return nil, true
			}
			msgNode = p
		}
		nextNum, ok := nextAvailableMessageFieldNumber(msgNode, ctx.layout)
		if !ok {
			return nil, true
		}
		numStr := strconv.Itoa(int(nextNum))
		if !strings.HasPrefix(numStr, prefix) {
			return nil, true
		}
		return []CompletionItem{{
			Label:       numStr,
			InsertText:  numStr,
			Kind:        CompletionFieldNumber,
			Detail:      "next available field number",
			ReplaceSpan: repSpan,
		}}, true

	case cst.KindEnumDecl:
		nextNum, detail, ok := nextAvailableEnumValueNumber(ctx.blockNode, ctx.layout)
		if !ok {
			return nil, true
		}
		numStr := strconv.Itoa(int(nextNum))
		if !strings.HasPrefix(numStr, prefix) {
			return nil, true
		}
		return []CompletionItem{{
			Label:       numStr,
			InsertText:  numStr,
			Kind:        CompletionFieldNumber,
			Detail:      detail,
			ReplaceSpan: repSpan,
		}}, true
	}
	return nil, false
}

func findNextUnblockedInt64(start, limit int64, used map[int64]bool, blocked []int64Range) (int32, bool) {
	cand := start
	for cand <= limit {
		advanced := false
		for _, br := range blocked {
			if cand >= br.start && cand <= br.end {
				if br.end >= limit {
					return 0, false
				}
				cand = br.end + 1
				advanced = true
				break
			}
		}
		if advanced {
			continue
		}
		if used[cand] {
			if cand == limit {
				return 0, false
			}
			cand++
			continue
		}
		return int32(cand), true
	}
	return 0, false
}

func collectMessageFieldNumberState(msgNode cst.Node, layout cursorTreeLayout) (used map[int64]bool, tagCounts map[uint64]int, blocked []int64Range, maxValidUsed int64) {
	used = make(map[int64]bool)
	tagCounts = make(map[uint64]int)
	blocked = []int64Range{{start: firstImplReservedFieldTag, end: lastImplReservedFieldTag}}
	mode := syntax.ModeProto2
	if layout.origTree != nil {
		mode = layout.origTree.Mode()
	}
	msgStart := msgNode.Span().Start

	recordBlockedNode := func(ch cst.Node) {
		switch ch.Kind() {
		case cst.KindReservedDecl:
			rd, _ := syntax.CastReservedDecl(ch)
			for rng := range rd.Ranges() {
				s, sOK := parseElemInt32(rng.StartElement)
				if !sOK {
					continue
				}
				e := int64(s)
				if rng.IsMax() {
					e = maxMessageFieldTag
				} else if parsedEnd, eOK := parseElemInt32(rng.EndElement); eOK {
					e = int64(parsedEnd)
				}
				if e >= int64(s) {
					blocked = append(blocked, int64Range{start: int64(s), end: e})
				}
			}
		case cst.KindExtensionsDecl:
			xd, _ := syntax.CastExtensionsDecl(ch)
			for rng := range xd.Ranges() {
				if st, ok := rng.StartToken(); ok {
					if sv, sOK := parseProtoPositiveInt32Token(st); sOK {
						ev := int64(sv)
						if rng.IsMax() {
							ev = maxMessageFieldTag
						} else if et, eOK := rng.EndToken(); eOK {
							if parsedE, peOK := parseProtoPositiveInt32Token(et); peOK {
								ev = int64(parsedE)
							}
						}
						if ev >= int64(sv) {
							blocked = append(blocked, int64Range{start: int64(sv), end: ev})
						}
					}
				}
			}
		}
	}

	walkBodyNodesAndErrorRuns(msgNode, recordBlockedNode, func(errToks []cst.Token) {
		forEachTokensMessageBlockedRanges(errToks, mode, func(rng int64Range) {
			blocked = append(blocked, rng)
		})
	})
	for _, b := range layout.blanked {
		if b.msgOwnerStart == msgStart && (b.parentKind == cst.KindMessageDecl || b.parentKind == cst.KindGroupDecl) {
			forEachTokensMessageBlockedRanges(b.preHeaderToks, mode, func(rng int64Range) {
				blocked = append(blocked, rng)
			})
		}
	}
	slices.SortFunc(blocked, func(a, b int64Range) int { return cmp.Compare(a.start, b.start) })

	isBlocked := func(v int64) bool {
		for _, br := range blocked {
			if v >= br.start && v <= br.end {
				return true
			}
		}
		return false
	}

	recordTok := func(tok cst.Token, ok bool) {
		if !ok || tok.Kind() != token.KindInt {
			return
		}
		u, uOK := token.ParseUintLiteral(tok.Text(), math.MaxUint64)
		if !uOK {
			return
		}
		tagCounts[u]++
		if u > 0 && u <= uint64(maxMessageFieldTag) {
			v := int64(u)
			used[v] = true
			if !isBlocked(v) && v > maxValidUsed {
				maxValidUsed = v
			}
		}
	}

	recordFieldNode := func(ch cst.Node) {
		switch ch.Kind() {
		case cst.KindFieldDecl:
			fd, _ := syntax.CastFieldDecl(ch)
			tok, ok := fd.TagToken()
			recordTok(tok, ok)
		case cst.KindGroupDecl:
			gd, _ := syntax.CastGroupDecl(ch)
			tok, ok := gd.TagToken()
			recordTok(tok, ok)
		case cst.KindOneofDecl:
			walkBodyNodesAndErrorRuns(ch, func(och cst.Node) {
				switch och.Kind() {
				case cst.KindFieldDecl:
					fd, _ := syntax.CastFieldDecl(och)
					tok, ok := fd.TagToken()
					recordTok(tok, ok)
				case cst.KindGroupDecl:
					gd, _ := syntax.CastGroupDecl(och)
					tok, ok := gd.TagToken()
					recordTok(tok, ok)
				}
			}, func(errToks []cst.Token) {
				forEachTokensTaggedField(errToks, cst.KindOneofDecl, mode, func(tagTok cst.Token, _ span.Span, isNeg bool, _ span.Span) {
					if !isNeg {
						recordTok(tagTok, true)
					}
				})
			})
		}
	}

	walkBodyNodesAndErrorRuns(msgNode, recordFieldNode, func(errToks []cst.Token) {
		forEachTokensTaggedField(errToks, msgNode.Kind(), mode, func(tagTok cst.Token, _ span.Span, isNeg bool, _ span.Span) {
			if !isNeg {
				recordTok(tagTok, true)
			}
		})
	})
	for _, b := range layout.blanked {
		if b.msgOwnerStart == msgStart {
			forEachTokensTaggedField(b.preHeaderToks, b.parentKind, mode, func(tagTok cst.Token, _ span.Span, isNeg bool, _ span.Span) {
				if !isNeg {
					recordTok(tagTok, true)
				}
			})
		}
	}
	return used, tagCounts, blocked, maxValidUsed
}

func nextAvailableMessageFieldNumber(msgNode cst.Node, layout cursorTreeLayout) (int32, bool) {
	used, _, blocked, _ := collectMessageFieldNumberState(msgNode, layout)
	return findNextUnblockedInt64(1, maxMessageFieldTag, used, blocked)
}

func resolveEnclosingMessageNextTagWithLayout(
	src []byte,
	layout cursorTreeLayout,
	offset int,
) (cursorContext, cst.Node, int, map[uint64]int, []int64Range, int32, bool) {
	tree := layout.origTree
	if tree == nil {
		return cursorContext{}, cst.Node{}, 0, nil, nil, 0, false
	}
	offset = min(max(0, offset), len(src))
	pos, ok := tree.LineIndex().OffsetToPos(offset)
	if !ok {
		return cursorContext{}, cst.Node{}, 0, nil, nil, 0, false
	}

	ctx := analyzeCursorWithLayout(layout, offset)
	targetMsg := resolveFieldSlotMessage(ctx)
	if targetMsg.IsZero() {
		return cursorContext{}, cst.Node{}, 0, nil, nil, 0, false
	}

	used, tagCounts, blocked, maxValidUsed := collectMessageFieldNumberState(targetMsg, ctx.layout)
	var nextNum int32
	foundNext := false
	if maxValidUsed < maxMessageFieldTag {
		nextNum, foundNext = findNextUnblockedInt64(maxValidUsed+1, maxMessageFieldTag, used, blocked)
	}
	if !foundNext {
		nextNum, foundNext = findNextUnblockedInt64(1, maxMessageFieldTag, used, blocked)
	}
	if !foundNext {
		return cursorContext{}, cst.Node{}, 0, nil, nil, 0, false
	}
	return ctx, targetMsg, pos.Line, tagCounts, blocked, nextNum, true
}

func suggestFieldNumberWithLayout(src []byte, layout cursorTreeLayout, offset int) (FieldNumberSuggestion, bool) {
	tree := layout.origTree
	ctx, targetMsg, line0, tagCounts, blocked, nextNum, ok := resolveEnclosingMessageNextTagWithLayout(src, layout, offset)
	if !ok {
		return FieldNumberSuggestion{}, false
	}
	offset = min(max(0, offset), len(src))
	li := tree.LineIndex()
	lineSpan, ok := li.LineSpan(line0)
	if !ok {
		return FieldNumberSuggestion{}, false
	}
	lineEnd := lineSpan.End
	if lineEnd > lineSpan.Start && src[lineEnd-1] == '\r' {
		lineEnd--
	}

	isBlocked := func(v int64) bool {
		for _, br := range blocked {
			if v >= br.start && v <= br.end {
				return true
			}
		}
		return false
	}

	// 1. Check existing tagged or multiline-incomplete field/group declarations overlapping `line0` inside `targetMsg`.
	type taggedCand struct {
		editSpan       span.Span
		tagText        string
		isNegative     bool
		isUntaggedStub bool
		declSpan       span.Span
	}
	var cands []taggedCand
	groupHdrSpan := func(n cst.Node, gd syntax.GroupDecl) span.Span {
		sp := n.Span()
		if lb, hasLB := gd.LBrace(); hasLB {
			sp.End = lb.Span().Start
		}
		return sp
	}
	mode := tree.Mode()
	recordDeclCand := func(n cst.Node, tagTok cst.Token, hasTag bool, baseSpan span.Span, blkKind cst.NodeKind, isGroup bool) {
		if hasTag {
			cands = append(cands, taggedCand{editSpan: tagTok.Span(), tagText: tagTok.Text(), declSpan: baseSpan})
			return
		}
		if !isGroup {
			if editSp, declSp, okStub := matchUntaggedFieldNodeSpan(n, blkKind, mode); okStub {
				cands = append(cands, taggedCand{editSpan: editSp, isUntaggedStub: true, declSpan: declSp})
			}
		}
	}
	appendTokensCands := func(errToks []cst.Token, blkKind cst.NodeKind) {
		forEachTokensFieldCand(errToks, blkKind, mode, func(editSpan span.Span, tagTok cst.Token, isNeg, isStub bool, declSpan span.Span) {
			cands = append(cands, taggedCand{
				editSpan:       editSpan,
				tagText:        tagTok.Text(),
				isNegative:     isNeg,
				isUntaggedStub: isStub,
				declSpan:       declSpan,
			})
		})
	}
	collectNodeCands := func(ch cst.Node) {
		switch ch.Kind() {
		case cst.KindFieldDecl:
			fd, _ := syntax.CastFieldDecl(ch)
			tok, tOK := fd.TagToken()
			recordDeclCand(ch, tok, tOK, ch.Span(), targetMsg.Kind(), false)
		case cst.KindGroupDecl:
			gd, _ := syntax.CastGroupDecl(ch)
			tok, tOK := gd.TagToken()
			recordDeclCand(ch, tok, tOK, groupHdrSpan(ch, gd), targetMsg.Kind(), true)
		case cst.KindOneofDecl:
			walkBodyNodesAndErrorRuns(ch, func(och cst.Node) {
				switch och.Kind() {
				case cst.KindFieldDecl:
					fd, _ := syntax.CastFieldDecl(och)
					tok, tOK := fd.TagToken()
					recordDeclCand(och, tok, tOK, och.Span(), cst.KindOneofDecl, false)
				case cst.KindGroupDecl:
					gd, _ := syntax.CastGroupDecl(och)
					tok, tOK := gd.TagToken()
					recordDeclCand(och, tok, tOK, groupHdrSpan(och, gd), cst.KindOneofDecl, true)
				}
			}, func(errToks []cst.Token) {
				appendTokensCands(errToks, cst.KindOneofDecl)
			})
		}
	}
	walkBodyNodesAndErrorRuns(targetMsg, collectNodeCands, func(errToks []cst.Token) {
		appendTokensCands(errToks, targetMsg.Kind())
	})
	targetStart := targetMsg.Span().Start
	for _, b := range ctx.layout.blanked {
		if b.msgOwnerStart == targetStart {
			appendTokensCands(b.preHeaderToks, b.parentKind)
		}
	}

	var chosen taggedCand
	foundTagged := false
	matchedCursor := false
	stmtWinStart, stmtWinEnd := activeLineStatementWindow(tree, lineSpan, lineEnd, offset)
	for _, c := range cands {
		sPos, sOK := li.OffsetToPos(c.declSpan.Start)
		ePos, eOK := li.OffsetToPos(max(c.declSpan.Start, c.declSpan.End-1))
		tPos, tOK := li.OffsetToPos(c.editSpan.Start)
		onLine := (tOK && tPos.Line == line0) || (sOK && eOK && sPos.Line <= line0 && line0 <= ePos.Line)
		if !onLine {
			continue
		}
		inDecl := c.declSpan.Start <= offset && offset <= c.declSpan.End
		if !inDecl && (c.declSpan.End <= stmtWinStart || c.declSpan.Start >= stmtWinEnd) {
			continue
		}
		if !foundTagged || (inDecl && !matchedCursor) {
			chosen = c
			foundTagged = true
			matchedCursor = inDecl
		}
	}
	if foundTagged {
		if chosen.isUntaggedStub {
			return FieldNumberSuggestion{
				Number: nextNum,
				Edit: TextEdit{
					Span:    chosen.editSpan,
					NewText: fmt.Sprintf(" = %d;", nextNum),
				},
				NeedsQuickFix: true,
			}, true
		}
		needsQF := true
		if !chosen.isNegative {
			u, uOK := token.ParseUintLiteral(chosen.tagText, math.MaxUint64)
			needsQF = !uOK ||
				u == 0 ||
				u > uint64(maxMessageFieldTag) ||
				tagCounts[u] > 1 ||
				isBlocked(int64(u))
		}
		return FieldNumberSuggestion{
			Number: nextNum,
			Edit: TextEdit{
				Span:    chosen.editSpan,
				NewText: strconv.Itoa(int(nextNum)),
			},
			NeedsQuickFix: needsQF,
		}, true
	}

	// 2. Check incomplete untagged non-group field declaration in `[stmtWinStart, stmtWinEnd)` via CST tokens.
	if editSpan, okUntagged := matchUntaggedFieldCSTLineSpan(tree, ctx.blockKind, stmtWinStart, stmtWinEnd); okUntagged {
		return FieldNumberSuggestion{
			Number: nextNum,
			Edit: TextEdit{
				Span:    editSpan,
				NewText: fmt.Sprintf(" = %d;", nextNum),
			},
			NeedsQuickFix: true,
		}, true
	}
	return FieldNumberSuggestion{}, false
}

func isNonFieldStarterKeyword(kw string, atLeastEdition2024 bool) bool {
	switch kw {
	case "syntax", "edition", "import", "package",
		"option", "message", "enum", "service",
		"rpc", "oneof", "extensions", "extend",
		"reserved", "group":
		return true
	case "export", "local":
		return atLeastEdition2024
	default:
		return false
	}
}

type fieldLexTok struct {
	kind token.Kind
	text string
	sp   span.Span
}

func isValidFieldAssignmentLHS(lhs []cst.Token, blockKind cst.NodeKind, mode syntax.SyntaxMode) bool {
	if len(lhs) < 2 {
		return false
	}
	toks := make([]fieldLexTok, len(lhs))
	for i, t := range lhs {
		toks[i] = fieldLexTok{kind: t.Kind(), text: t.Text(), sp: t.Span()}
	}
	endIdx, _, ok := consumeFieldHeaderTokens(toks, blockKind, mode)
	return ok && endIdx == len(toks)
}

func consumeFieldHeaderTokens(toks []fieldLexTok, blockKind cst.NodeKind, mode syntax.SyntaxMode) (int, bool, bool) {
	if len(toks) < 2 {
		return 0, false, false
	}
	atLeast2024 := mode.AtLeastEdition2024()
	allowMap := blockKind == cst.KindMessageDecl || blockKind == cst.KindGroupDecl
	inOneof := blockKind == cst.KindOneofDecl
	forbidVis := atLeast2024 && allowMap
	i := 0
	hadLabel := false
	if toks[i].kind == token.KindIdent && (toks[i].text == "optional" || toks[i].text == "repeated" || toks[i].text == "required") {
		if inOneof {
			return 0, false, false
		}
		hadLabel = true
		i++
		if i >= len(toks) {
			return 0, false, false
		}
	}

	isGroup := false
	if !hadLabel && allowMap && toks[i].kind == token.KindIdent && toks[i].text == "map" &&
		i+1 < len(toks) && toks[i+1].kind == token.KindSymbol && toks[i+1].text == "<" {
		i += 2
		if i >= len(toks) || toks[i].kind != token.KindIdent || !syntax.IsMapKeyScalarTypeName(toks[i].text) {
			return 0, false, false
		}
		i++
		if i >= len(toks) || toks[i].kind != token.KindSymbol || toks[i].text != "," {
			return 0, false, false
		}
		i++
		valHasLeadingDot := false
		if i < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == "." {
			valHasLeadingDot = true
			i++
		}
		if i >= len(toks) || toks[i].kind != token.KindIdent {
			return 0, false, false
		}
		valStart := i
		valFirst := toks[i].text
		i++
		for i+1 < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == "." && toks[i+1].kind == token.KindIdent {
			i += 2
		}
		valHasDots := i > valStart+1
		if !valHasLeadingDot && isScalarOrGroupToken(mode, valFirst) && (valHasDots || valFirst == "group") {
			return 0, false, false
		}
		if i >= len(toks) || toks[i].kind != token.KindSymbol || toks[i].text != ">" {
			return 0, false, false
		}
		i++
	} else {
		hasLeadingDot := false
		if toks[i].kind == token.KindSymbol && toks[i].text == "." {
			hasLeadingDot = true
			i++
		}
		if i >= len(toks) || toks[i].kind != token.KindIdent {
			return 0, false, false
		}
		typeStart := i
		typeText := toks[i].text
		i++
		for i+1 < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == "." && toks[i+1].kind == token.KindIdent {
			i += 2
		}
		hasTypeDots := i > typeStart+1
		if !hasLeadingDot {
			if !hadLabel && isBlockInterceptedNonFieldKeyword(blockKind, forbidVis, typeText) {
				return 0, false, false
			}
			if typeText == "map" && hasTypeDots {
				return 0, false, false
			}
			if isScalarOrGroupToken(mode, typeText) {
				if hasTypeDots {
					return 0, false, false
				}
				if typeText == "group" {
					if !mode.IsProto2() || !(hadLabel || inOneof) {
						return 0, false, false
					}
					isGroup = true
				}
			} else if !hadLabel && !hasTypeDots && isMisplacedDeclKeyword(typeText) {
				return 0, false, false
			}
		}
	}

	if i >= len(toks) || toks[i].kind != token.KindIdent {
		return 0, false, false
	}
	return i + 1, isGroup, true
}

func matchUntaggedFieldLexTokens(toks []fieldLexTok, blockKind cst.NodeKind, mode syntax.SyntaxMode) (span.Span, span.Span, bool) {
	i, isGroup, ok := consumeFieldHeaderTokens(toks, blockKind, mode)
	if !ok || isGroup {
		return span.Span{}, span.Span{}, false
	}
	nameEnd := toks[i-1].sp.End
	tailEnd := nameEnd

	if i < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == "=" {
		tailEnd = toks[i].sp.End
		i++
		if i < len(toks) && toks[i].kind == token.KindInt && toks[i].text == "0" {
			tailEnd = toks[i].sp.End
			i++
		} else if i < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == "-" {
			tailEnd = toks[i].sp.End
			i++
			if i < len(toks) && toks[i].kind == token.KindInt {
				tailEnd = toks[i].sp.End
				i++
			}
		}
	}
	if i < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == ";" {
		tailEnd = toks[i].sp.End
		i++
	}
	if i != len(toks) {
		return span.Span{}, span.Span{}, false
	}
	return span.Span{Start: nameEnd, End: tailEnd}, span.Span{Start: toks[0].sp.Start, End: tailEnd}, true
}

func matchUntaggedFieldNodeSpan(n cst.Node, blockKind cst.NodeKind, mode syntax.SyntaxMode) (span.Span, span.Span, bool) {
	var toks []fieldLexTok
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		toks = append(toks, fieldLexTok{kind: tok.Kind(), text: tok.Text(), sp: tok.Span()})
	}
	return matchUntaggedFieldLexTokens(toks, blockKind, mode)
}

func matchUntaggedFieldCSTLineSpan(
	tree *syntax.Tree,
	blockKind cst.NodeKind,
	winStart int,
	winEnd int,
) (span.Span, bool) {
	var toks []fieldLexTok
	for tok := range tree.Root().Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		sp := tok.Span()
		if sp.End <= winStart {
			continue
		}
		if sp.Start >= winEnd {
			break
		}
		toks = append(toks, fieldLexTok{kind: tok.Kind(), text: tok.Text(), sp: sp})
	}
	editSp, _, ok := matchUntaggedFieldLexTokens(toks, blockKind, tree.Mode())
	return editSp, ok
}

func forEachTokensTaggedField(
	bodyToks []cst.Token,
	blockKind cst.NodeKind,
	mode syntax.SyntaxMode,
	yield func(tagTok cst.Token, tagSpan span.Span, isNeg bool, declSpan span.Span),
) {
	forEachTokensFieldCand(bodyToks, blockKind, mode, func(editSpan span.Span, tagTok cst.Token, isNeg, isStub bool, declSpan span.Span) {
		if !isStub {
			yield(tagTok, editSpan, isNeg, declSpan)
		}
	})
}

func forEachTokensFieldCand(
	bodyToks []cst.Token,
	blockKind cst.NodeKind,
	mode syntax.SyntaxMode,
	yield func(editSpan span.Span, tagTok cst.Token, isNeg, isStub bool, declSpan span.Span),
) {
	if len(bodyToks) < 2 {
		return
	}
	forEachRecoveredErrorStatements(bodyToks, bodyToks[len(bodyToks)-1].Span().End, blockKind, mode, func(stmt []cst.Token, declEnd int, hasSemi, hasBraceBlock bool) {
		if len(stmt) < 2 {
			return
		}
		hdr := make([]fieldLexTok, len(stmt))
		for k, t := range stmt {
			hdr[k] = fieldLexTok{kind: t.Kind(), text: t.Text(), sp: t.Span()}
		}
		endIdx, isGroup, ok := consumeFieldHeaderTokens(hdr, blockKind, mode)
		if !ok {
			return
		}
		declSp := span.Span{Start: stmt[0].Span().Start, End: declEnd}
		if endIdx+1 < len(stmt) && stmt[endIdx].Kind() == token.KindSymbol && stmt[endIdx].Text() == "=" {
			if stmt[endIdx+1].Kind() == token.KindInt {
				yield(stmt[endIdx+1].Span(), stmt[endIdx+1], false, false, declSp)
				return
			}
			if endIdx+2 < len(stmt) &&
				stmt[endIdx+1].Kind() == token.KindSymbol && stmt[endIdx+1].Text() == "-" &&
				stmt[endIdx+2].Kind() == token.KindInt {
				negSp := span.Span{Start: stmt[endIdx+1].Span().Start, End: stmt[endIdx+2].Span().End}
				yield(negSp, stmt[endIdx+2], true, false, declSp)
				return
			}
		}
		if isGroup || hasBraceBlock {
			return
		}
		nameEnd := hdr[endIdx-1].sp.End
		i := endIdx
		tailEnd := nameEnd
		if i < len(stmt) && stmt[i].Kind() == token.KindSymbol && stmt[i].Text() == "=" {
			tailEnd = stmt[i].Span().End
			i++
			if i < len(stmt) && stmt[i].Kind() == token.KindSymbol && stmt[i].Text() == "-" {
				tailEnd = stmt[i].Span().End
				i++
			}
		}
		if i != len(stmt) {
			return
		}
		if hasSemi {
			tailEnd = max(tailEnd, declEnd)
		}
		yield(span.Span{Start: nameEnd, End: tailEnd}, cst.Token{}, false, true, span.Span{Start: stmt[0].Span().Start, End: max(declEnd, tailEnd)})
	})
}

func parseTokensSignedInt32(toks []cst.Token, idx int) (int32, int, bool) {
	if idx >= len(toks) {
		return 0, idx, false
	}
	if toks[idx].Kind() == token.KindSymbol && toks[idx].Text() == "-" {
		if idx+1 >= len(toks) || toks[idx+1].Kind() != token.KindInt {
			return 0, idx, false
		}
		u, ok := token.ParseUintLiteral(toks[idx+1].Text(), 1<<31)
		if !ok {
			return 0, idx, false
		}
		return int32(-int64(u)), idx + 2, true
	}
	if toks[idx].Kind() == token.KindInt {
		u, ok := token.ParseUintLiteral(toks[idx].Text(), math.MaxInt32)
		if !ok {
			return 0, idx, false
		}
		return int32(u), idx + 1, true
	}
	return 0, idx, false
}

func parseTokensRangeList(toks []cst.Token, maxSentinel int64, positiveOnly bool, yield func(int64Range)) {
	i := 0
	for i < len(toks) {
		if toks[i].Kind() == token.KindSymbol && toks[i].Text() == "[" {
			break
		}
		var s int32
		var next int
		var ok bool
		if positiveOnly {
			if sv, sOK := parseProtoPositiveInt32Token(toks[i]); sOK {
				s, next, ok = sv, i+1, true
			}
		} else {
			s, next, ok = parseTokensSignedInt32(toks, i)
		}
		if !ok {
			break
		}
		i = next
		e := int64(s)
		if i < len(toks) && toks[i].Kind() == token.KindIdent && toks[i].Text() == "to" {
			i++
			if i >= len(toks) {
				break
			}
			if toks[i].Kind() == token.KindIdent && toks[i].Text() == "max" {
				e = maxSentinel
				i++
			} else if positiveOnly {
				ev, eOK := parseProtoPositiveInt32Token(toks[i])
				if !eOK {
					break
				}
				e = int64(ev)
				i++
			} else {
				ev, eNext, eOK := parseTokensSignedInt32(toks, i)
				if !eOK {
					break
				}
				e = int64(ev)
				i = eNext
			}
		}
		if e >= int64(s) {
			yield(int64Range{start: int64(s), end: e})
		}
		if i < len(toks) && toks[i].Kind() == token.KindSymbol && toks[i].Text() == "," {
			i++
			continue
		}
		break
	}
}

func forEachTokensMessageBlockedRanges(bodyToks []cst.Token, mode syntax.SyntaxMode, yield func(int64Range)) {
	if len(bodyToks) == 0 {
		return
	}
	forEachRecoveredErrorStatements(bodyToks, bodyToks[len(bodyToks)-1].Span().End, cst.KindMessageDecl, mode, func(stmt []cst.Token, _ int, _, _ bool) {
		if len(stmt) < 2 || stmt[0].Kind() != token.KindIdent {
			return
		}
		switch stmt[0].Text() {
		case "reserved":
			parseTokensRangeList(stmt[1:], maxMessageFieldTag, false, yield)
		case "extensions":
			parseTokensRangeList(stmt[1:], maxMessageFieldTag, true, yield)
		}
	})
}

func forEachTokensEnumItems(
	bodyToks []cst.Token,
	mode syntax.SyntaxMode,
	onVal func(int32),
	onRange func(int64Range),
) {
	if len(bodyToks) == 0 {
		return
	}
	forEachRecoveredErrorStatements(bodyToks, bodyToks[len(bodyToks)-1].Span().End, cst.KindEnumDecl, mode, func(stmt []cst.Token, _ int, _, _ bool) {
		if len(stmt) < 2 || stmt[0].Kind() != token.KindIdent {
			return
		}
		switch stmt[0].Text() {
		case "reserved":
			parseTokensRangeList(stmt[1:], math.MaxInt32, false, onRange)
		case "option":
			return
		default:
			if len(stmt) >= 3 && stmt[1].Kind() == token.KindSymbol && stmt[1].Text() == "=" {
				if v, _, ok := parseTokensSignedInt32(stmt, 2); ok {
					onVal(v)
				}
			}
		}
	})
}

func activeLineStatementWindow(tree *syntax.Tree, lineSpan span.Span, lineEnd, offset int) (int, int) {
	winStart := lineSpan.Start
	winEnd := lineEnd
	var lineToks []cst.Token
	for tok := range tree.Root().Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		sp := tok.Span()
		if sp.End <= lineSpan.Start {
			continue
		}
		if sp.Start >= lineEnd {
			break
		}
		lineToks = append(lineToks, tok)
	}
	for i, tok := range lineToks {
		if tok.Kind() != token.KindSymbol {
			continue
		}
		sp := tok.Span()
		switch tok.Text() {
		case "{", "}":
			if sp.End <= offset {
				winStart = sp.End
			} else if sp.Start >= offset {
				winEnd = min(winEnd, sp.Start)
				return winStart, winEnd
			}
		case ";":
			if sp.End <= offset {
				// Advance past `;` only when another non-`}` token follows on this line,
				// preserving EOL cursors (`string a = 1;|`) while isolating a second
				// statement on the same line (`string a = 1; string b|`).
				hasFollowOnLine := false
				for j := i + 1; j < len(lineToks); j++ {
					if lineToks[j].Kind() == token.KindSymbol && lineToks[j].Text() == "}" {
						break
					}
					hasFollowOnLine = true
					break
				}
				if hasFollowOnLine {
					winStart = sp.End
				}
			} else if sp.Start >= offset {
				winEnd = min(winEnd, sp.End)
				return winStart, winEnd
			}
		}
	}
	return winStart, winEnd
}

func nextAvailableEnumValueNumber(enumNode cst.Node, layout cursorTreeLayout) (int32, string, bool) {
	hasAny := false
	var maxVal int64
	used := make(map[int64]bool)
	var blocked []int64Range
	enumStart := enumNode.Span().Start
	mode := syntax.ModeProto2
	if layout.origTree != nil {
		mode = layout.origTree.Mode()
	}

	recordVal := func(v int32) {
		v64 := int64(v)
		used[v64] = true
		if !hasAny || v64 > maxVal {
			maxVal = v64
			hasAny = true
		}
	}

	recordEnumChild := func(ch cst.Node) {
		switch ch.Kind() {
		case cst.KindEnumValueDecl:
			ev, _ := syntax.CastEnumValueDecl(ch)
			if v, ok := parseElemInt32(ev.NumberElement); ok {
				recordVal(v)
			}
		case cst.KindReservedDecl:
			rd, _ := syntax.CastReservedDecl(ch)
			for rng := range rd.Ranges() {
				s, sOK := parseElemInt32(rng.StartElement)
				if !sOK {
					continue
				}
				e := int64(s)
				if rng.IsMax() {
					e = math.MaxInt32
				} else if pe, eOK := parseElemInt32(rng.EndElement); eOK {
					e = int64(pe)
				}
				if e >= int64(s) {
					blocked = append(blocked, int64Range{start: int64(s), end: e})
				}
			}
		}
	}

	walkBodyNodesAndErrorRuns(enumNode, recordEnumChild, func(errToks []cst.Token) {
		forEachTokensEnumItems(errToks, mode, recordVal, func(rng int64Range) {
			blocked = append(blocked, rng)
		})
	})
	for _, b := range layout.blanked {
		if b.parentStart == enumStart {
			forEachTokensEnumItems(b.preHeaderToks, mode, recordVal, func(rng int64Range) {
				blocked = append(blocked, rng)
			})
		}
	}
	slices.SortFunc(blocked, func(a, b int64Range) int { return cmp.Compare(a.start, b.start) })

	if !hasAny {
		if v, ok := findNextUnblockedInt64(0, 0, used, blocked); ok {
			return v, "first enum value (0 required for open enums)", true
		}
		if v, ok := findNextUnblockedInt64(1, math.MaxInt32, used, blocked); ok {
			return v, "next available enum value", true
		}
		if v, ok := findNextUnblockedInt64(math.MinInt32, -1, used, blocked); ok {
			return v, "next available enum value", true
		}
		return 0, "", false
	}
	if maxVal < math.MaxInt32 {
		if v, ok := findNextUnblockedInt64(maxVal+1, math.MaxInt32, used, blocked); ok {
			return v, "next available enum value", true
		}
	}
	if v, ok := findNextUnblockedInt64(0, math.MaxInt32, used, blocked); ok {
		return v, "next available enum value", true
	}
	if v, ok := findNextUnblockedInt64(math.MinInt32, -1, used, blocked); ok {
		return v, "next available enum value", true
	}
	return 0, "", false
}

func parseProtoPositiveInt32Token(tok cst.Token) (int32, bool) {
	if tok.Kind() != token.KindInt {
		return 0, false
	}
	u, ok := token.ParseUintLiteral(tok.Text(), math.MaxInt32)
	if !ok || u == 0 {
		return 0, false
	}
	return int32(u), true
}

func parseElemInt32(fn func() (cst.Element, bool)) (int32, bool) {
	el, ok := fn()
	if !ok {
		return 0, false
	}
	return syntax.ParseSignedInt32Element(el)
}
