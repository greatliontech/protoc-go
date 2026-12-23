package workspace

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/reflect/protoreflect"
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
	sug, ok := suggestFieldNumber(u.src, u.tree, u.effectivePackage(), offset)
	return sug, ok, nil
}

// SuggestFieldNumberInSource inspects src at byte offset without requiring a
// Workspace or Snapshot, returning a FieldNumberSuggestion when offset lies on
// a field or group declaration line inside a message or group body.
func SuggestFieldNumberInSource(file string, src []byte, offset int) (FieldNumberSuggestion, bool) {
	tree := syntax.Parse(src, syntax.Options{File: file})
	return suggestFieldNumber(src, tree, filePackage(tree), offset)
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
	_, _, _, _, _, nextNum, ok := resolveEnclosingMessageNextTag(u.src, u.tree, u.effectivePackage(), offset)
	return nextNum, ok, nil
}

// NextMessageFieldNumberInSource inspects src at byte offset without requiring
// a Workspace or Snapshot and returns the next available field number inside
// the innermost enclosing message, oneof, or group body.
func NextMessageFieldNumberInSource(file string, src []byte, offset int) (int32, bool) {
	tree := syntax.Parse(src, syntax.Options{File: file})
	_, _, _, _, _, nextNum, ok := resolveEnclosingMessageNextTag(src, tree, filePackage(tree), offset)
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
		nextNum, ok := nextAvailableMessageFieldNumber(msgNode)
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
		nextNum, detail, ok := nextAvailableEnumValueNumber(ctx.blockNode)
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

func isTagBlocked(v int64, blocked []int64Range) bool {
	for _, br := range blocked {
		if v >= br.start && v <= br.end {
			return true
		}
	}
	return false
}

func parseReservedDeclRange(rng syntax.ReservedRange, maxSentinel int64) (int64Range, bool) {
	s, ok := parseElemInt32(rng.StartElement)
	if !ok {
		return int64Range{}, false
	}
	e := int64(s)
	if rng.IsMax() {
		e = maxSentinel
	} else if parsedEnd, eOK := parseElemInt32(rng.EndElement); eOK {
		e = int64(parsedEnd)
	}
	return int64Range{start: int64(s), end: e}, true
}

func appendReservedDeclRanges(dst []int64Range, rd syntax.ReservedDecl, maxSentinel int64) []int64Range {
	for rng := range rd.Ranges() {
		if br, ok := parseReservedDeclRange(rng, maxSentinel); ok {
			dst = append(dst, br)
		}
	}
	return dst
}

func collectMessageFieldNumberState(msgNode cst.Node) (used map[int64]bool, tagCounts map[uint64]int, blocked []int64Range, maxValidUsed int64) {
	used = make(map[int64]bool)
	tagCounts = make(map[uint64]int)
	blocked = []int64Range{{start: firstImplReservedFieldTag, end: lastImplReservedFieldTag}}
	var tagBuf [16]int64
	validTags := tagBuf[:0]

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
			validTags = append(validTags, v)
		}
	}

	compile.WalkMessageMembers(msgNode, compile.MessageMemberVisitor{
		OnField: func(fd syntax.FieldDecl, _ *compile.OneofMemberContext) {
			tok, ok := fd.TagToken()
			recordTok(tok, ok)
		},
		OnGroup: func(gd syntax.GroupDecl, _ *compile.OneofMemberContext) {
			tok, ok := gd.TagToken()
			recordTok(tok, ok)
		},
		OnReserved: func(rd syntax.ReservedDecl) {
			blocked = appendReservedDeclRanges(blocked, rd, maxMessageFieldTag)
		},
		OnExtensions: func(xd syntax.ExtensionsDecl) {
			for rng := range xd.Ranges() {
				st, ok := rng.StartToken()
				if !ok {
					continue
				}
				sv, sOK := parseProtoPositiveInt32Token(st)
				if !sOK {
					continue
				}
				ev := int64(sv)
				if rng.IsMax() {
					ev = maxMessageFieldTag
				} else if et, eOK := rng.EndToken(); eOK {
					if parsedE, peOK := parseProtoPositiveInt32Token(et); peOK {
						ev = int64(parsedE)
					}
				}
				blocked = append(blocked, int64Range{start: int64(sv), end: ev})
			}
		},
	})
	slices.SortFunc(blocked, func(a, b int64Range) int { return cmp.Compare(a.start, b.start) })
	for _, v := range validTags {
		if v > maxValidUsed && !isTagBlocked(v, blocked) {
			maxValidUsed = v
		}
	}
	return used, tagCounts, blocked, maxValidUsed
}

func nextAvailableMessageFieldNumber(msgNode cst.Node) (int32, bool) {
	used, _, blocked, _ := collectMessageFieldNumberState(msgNode)
	return findNextUnblockedInt64(1, maxMessageFieldTag, used, blocked)
}

func resolveEnclosingMessageNextTag(
	src []byte,
	tree *syntax.Tree,
	pkg protoreflect.FullName,
	offset int,
) (cursorContext, cst.Node, int, map[uint64]int, []int64Range, int32, bool) {
	if tree == nil {
		return cursorContext{}, cst.Node{}, 0, nil, nil, 0, false
	}
	offset = min(max(0, offset), len(src))
	pos, ok := tree.LineIndex().OffsetToPos(offset)
	if !ok {
		return cursorContext{}, cst.Node{}, 0, nil, nil, 0, false
	}

	ctx := analyzeCursorWithPkg(tree, pkg, offset)
	targetMsg := resolveFieldSlotMessage(ctx)
	if targetMsg.IsZero() {
		return cursorContext{}, cst.Node{}, 0, nil, nil, 0, false
	}

	used, tagCounts, blocked, maxValidUsed := collectMessageFieldNumberState(targetMsg)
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

type taggedFieldCand struct {
	editSpan       span.Span
	tagText        string
	isNegative     bool
	isUntaggedStub bool
	declSpan       span.Span
}

func inspectNegativeTagTail(
	root cst.Node,
	declNode cst.Node,
	nameTok cst.Token,
	hasName bool,
	eqTok cst.Token,
	baseSpan span.Span,
	isGroup bool,
) (taggedFieldCand, bool) {
	minusTok, ok := nextTokenAfter(root, eqTok)
	if !ok || minusTok.Kind() != token.KindSymbol || minusTok.Text() != "-" {
		return taggedFieldCand{}, false
	}
	errParent, hasParent := minusTok.Parent()
	if isGroup && !isNegativeGroupTagErrorTail(declNode, errParent) {
		return taggedFieldCand{}, false
	}
	var errEnd int
	if hasParent && errParent.Kind() == cst.KindError {
		errEnd = errParent.Span().End
	}
	afterMinus, hasAfter := nextTokenAfter(root, minusTok)
	if hasAfter && afterMinus.Kind() == token.KindInt {
		return taggedFieldCand{
			editSpan:   span.Span{Start: minusTok.Span().Start, End: afterMinus.Span().End},
			tagText:    afterMinus.Text(),
			isNegative: true,
			declSpan:   span.Span{Start: declNode.Span().Start, End: max(baseSpan.End, max(afterMinus.Span().End, errEnd))},
		}, true
	}
	if isGroup || !hasName {
		return taggedFieldCand{}, false
	}
	tailEnd := minusTok.Span().End
	if hasParent && errParent.Kind() == cst.KindError {
		tokCount := 0
		validDangling := true
		for tok := range errParent.Tokens() {
			if tok.Kind() == token.KindEOF {
				break
			}
			tokCount++
			if tokCount == 1 {
				continue
			}
			if tokCount == 2 && tok.Kind() == token.KindSymbol && tok.Text() == ";" {
				tailEnd = tok.Span().End
				continue
			}
			validDangling = false
			break
		}
		if !validDangling {
			return taggedFieldCand{}, false
		}
	}
	return taggedFieldCand{
		editSpan:       span.Span{Start: nameTok.Span().End, End: tailEnd},
		isUntaggedStub: true,
		declSpan:       span.Span{Start: declNode.Span().Start, End: tailEnd},
	}, true
}

func suggestFieldNumber(
	src []byte,
	tree *syntax.Tree,
	pkg protoreflect.FullName,
	offset int,
) (FieldNumberSuggestion, bool) {
	ctx, targetMsg, line0, tagCounts, blocked, nextNum, ok := resolveEnclosingMessageNextTag(src, tree, pkg, offset)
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

	// 1. Check existing tagged or multiline-incomplete field/group declarations overlapping `line0` inside `targetMsg`.
	var cands []taggedFieldCand
	root := tree.Root()
	mode := tree.Mode()
	groupHdrSpan := func(n cst.Node, gd syntax.GroupDecl) span.Span {
		sp := n.Span()
		if lb, hasLB := gd.LBrace(); hasLB {
			sp.End = lb.Span().Start
		}
		return sp
	}
	recordCand := func(
		n cst.Node,
		nameTok cst.Token,
		hasName bool,
		eqTok cst.Token,
		hasEq bool,
		tagTok cst.Token,
		hasTag bool,
		baseSpan span.Span,
		blkKind cst.NodeKind,
		isGroup bool,
	) {
		if hasTag {
			cands = append(cands, taggedFieldCand{editSpan: tagTok.Span(), tagText: tagTok.Text(), declSpan: baseSpan})
			return
		}
		if hasEq {
			if negCand, okNeg := inspectNegativeTagTail(root, n, nameTok, hasName, eqTok, baseSpan, isGroup); okNeg {
				cands = append(cands, negCand)
				return
			}
		}
		if !isGroup {
			if editSp, declSp, okStub := matchUntaggedFieldNodeSpan(root, n, blkKind, mode); okStub {
				cands = append(cands, taggedFieldCand{editSpan: editSp, isUntaggedStub: true, declSpan: declSp})
			}
		}
	}

	compile.WalkMessageMembers(targetMsg, compile.MessageMemberVisitor{
		OnField: func(fd syntax.FieldDecl, oneof *compile.OneofMemberContext) {
			blkKind := targetMsg.Kind()
			if oneof != nil {
				blkKind = cst.KindOneofDecl
			}
			nm, hasName := fd.NameToken()
			eq, hasEq := fd.Equals()
			tok, hasTag := fd.TagToken()
			recordCand(fd.Node(), nm, hasName, eq, hasEq, tok, hasTag, fd.Node().Span(), blkKind, false)
		},
		OnGroup: func(gd syntax.GroupDecl, oneof *compile.OneofMemberContext) {
			blkKind := targetMsg.Kind()
			if oneof != nil {
				blkKind = cst.KindOneofDecl
			}
			nm, hasName := gd.NameToken()
			eq, hasEq := gd.Equals()
			tok, hasTag := gd.TagToken()
			recordCand(gd.Node(), nm, hasName, eq, hasEq, tok, hasTag, groupHdrSpan(gd.Node(), gd), blkKind, true)
		},
	})

	var chosen taggedFieldCand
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
				isTagBlocked(int64(u), blocked)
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

type fieldLexTok struct {
	kind token.Kind
	text string
	sp   span.Span
}

func isValidFieldAssignmentLHS(lhs []cst.Token, blockKind cst.NodeKind, mode syntax.SyntaxMode) bool {
	if len(lhs) < 2 {
		return false
	}
	var stackBuf [16]fieldLexTok
	var toks []fieldLexTok
	if len(lhs) <= len(stackBuf) {
		toks = stackBuf[:len(lhs)]
	} else {
		toks = make([]fieldLexTok, len(lhs))
	}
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

func matchUntaggedFieldNodeSpan(root, n cst.Node, blockKind cst.NodeKind, mode syntax.SyntaxMode) (span.Span, span.Span, bool) {
	var stackBuf [16]fieldLexTok
	toks := stackBuf[:0]
	var lastTok cst.Token
	hasLast := false
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		toks = append(toks, fieldLexTok{kind: tok.Kind(), text: tok.Text(), sp: tok.Span()})
		lastTok = tok
		hasLast = true
	}
	if hasLast && !(lastTok.Kind() == token.KindSymbol && lastTok.Text() == ";") {
		if next, ok := nextTokenAfter(root, lastTok); ok &&
			next.Kind() == token.KindSymbol && next.Text() == ";" &&
			!hasNewlineBetweenAdjacentTokens(lastTok, next) {
			toks = append(toks, fieldLexTok{kind: next.Kind(), text: next.Text(), sp: next.Span()})
		}
	}
	return matchUntaggedFieldLexTokens(toks, blockKind, mode)
}

func matchUntaggedFieldCSTLineSpan(
	tree *syntax.Tree,
	blockKind cst.NodeKind,
	winStart int,
	winEnd int,
) (span.Span, bool) {
	var stackBuf [16]fieldLexTok
	toks := stackBuf[:0]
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

func activeLineStatementWindow(tree *syntax.Tree, lineSpan span.Span, lineEnd, offset int) (int, int) {
	winStart := lineSpan.Start
	winEnd := lineEnd
	var lineBuf [16]cst.Token
	lineToks := lineBuf[:0]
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

func nextAvailableEnumValueNumber(enumNode cst.Node) (int32, string, bool) {
	ed, ok := syntax.CastEnumDecl(enumNode)
	if !ok {
		return 0, "", false
	}
	hasAny := false
	var maxVal int64
	used := make(map[int64]bool)
	var blocked []int64Range

	compile.WalkEnumMembers(ed, compile.EnumMemberVisitor{
		OnValue: func(ev syntax.EnumValueDecl) {
			if v, vOK := parseElemInt32(ev.NumberElement); vOK {
				v64 := int64(v)
				used[v64] = true
				if !hasAny || v64 > maxVal {
					maxVal = v64
					hasAny = true
				}
			}
		},
		OnReserved: func(rd syntax.ReservedDecl) {
			blocked = appendReservedDeclRanges(blocked, rd, math.MaxInt32)
		},
	})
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
