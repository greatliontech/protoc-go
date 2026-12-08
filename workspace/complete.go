package workspace

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// CompletionKind classifies a protocol-free completion candidate.
type CompletionKind uint8

const (
	CompletionKeyword CompletionKind = iota + 1
	CompletionImportPath
	CompletionScalarType
	CompletionMessageType
	CompletionEnumType
	CompletionEnumValue
	CompletionOption
	CompletionFeature
	CompletionFieldNumber
)

// String returns a short identifier for k.
func (k CompletionKind) String() string {
	switch k {
	case CompletionKeyword:
		return "keyword"
	case CompletionImportPath:
		return "import_path"
	case CompletionScalarType:
		return "scalar_type"
	case CompletionMessageType:
		return "message_type"
	case CompletionEnumType:
		return "enum_type"
	case CompletionEnumValue:
		return "enum_value"
	case CompletionOption:
		return "option"
	case CompletionFeature:
		return "feature"
	case CompletionFieldNumber:
		return "field_number"
	default:
		return "unknown"
	}
}

// CompletionItem represents a protocol-free completion candidate and its byte
// replacement span in the target buffer. When ImportPath is non-empty,
// accepting the candidate requires adding `import "<ImportPath>";` to the
// current .proto file.
type CompletionItem struct {
	Label         string
	InsertText    string
	Kind          CompletionKind
	Detail        string
	Documentation string
	Deprecated    bool
	ReplaceSpan   span.Span
	ImportPath    string
}

type coreFeatureField struct {
	name   string
	values []string
}

func allScalarTypeNames() []string {
	return []string{
		"bool", "bytes", "double", "fixed32", "fixed64",
		"float", "int32", "int64", "sfixed32", "sfixed64",
		"sint32", "sint64", "string", "uint32", "uint64",
	}
}

func mapKeyScalarTypeNames() []string {
	return []string{
		"bool", "fixed32", "fixed64", "int32", "int64",
		"sfixed32", "sfixed64", "sint32", "sint64",
		"string", "uint32", "uint64",
	}
}

func coreFeatureFields() []coreFeatureField {
	return []coreFeatureField{
		{"field_presence", []string{"EXPLICIT", "IMPLICIT", "LEGACY_REQUIRED"}},
		{"enum_type", []string{"OPEN", "CLOSED"}},
		{"repeated_field_encoding", []string{"PACKED", "EXPANDED"}},
		{"utf8_validation", []string{"VERIFY", "NONE"}},
		{"message_encoding", []string{"LENGTH_PREFIXED", "DELIMITED"}},
		{"json_format", []string{"ALLOW", "LEGACY_BEST_EFFORT"}},
		{"enforce_naming_style", []string{"STYLE2026", "STYLE2024", "STYLE_LEGACY"}},
		{"default_symbol_visibility", []string{"EXPORT_ALL", "EXPORT_TOP_LEVEL", "LOCAL_ALL", "STRICT"}},
		{"enforce_proto_limits", []string{"PROTO_LIMITS2026", "LEGACY_NO_EXPLICIT_LIMITS"}},
	}
}

// Completions computes context-aware completion candidates at byte offset in
// path across both valid and syntactically incomplete .proto buffers.
func (s *Snapshot) Completions(path string, offset int) ([]CompletionItem, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(u.src) {
		offset = len(u.src)
	}

	compRes, _, _ := s.compileFilePartial(path)
	tokensBefore := collectTokensBeforeOffset(u.tree, offset)
	stmtToks := trimLeadingBrokenLineTokens(u.tree, sliceCurrentStatementTokens(tokensBefore), offset)
	blockKind, blockNode := enclosingBlockAtOffset(u.tree, offset)

	// 1. Inside or immediately after `import [public|weak|option] "..."`!
	if items, handled := s.completeImportContext(path, u, offset, stmtToks); handled {
		return items, nil
	}

	// 1b. Inside a `{ ... }` or `< ... >` textformat aggregate option literal!
	if items, handled := s.completeOptionAggregateContext(path, u, offset, compRes); handled {
		return items, nil
	}

	// 2. Inside compact options `[...]` or `option ...` statement!
	if optTarget, inBrack, optTokens, ok := detectOptionContext(blockKind, tokensBefore, stmtToks, offset); ok {
		return s.completeOptionContext(path, u.tree, offset, optTarget, inBrack, optTokens, compRes), nil
	}

	// 3. Field or enum value number assignment (`<type> <name> = <cursor>` or `<ENUM_VAL> = <cursor>`)!
	if items, handled := completeNumberAssignment(blockKind, blockNode, stmtToks, offset); handled {
		return items, nil
	}

	// 4. `map<K, V>`, `extend <Type>`, or `rpc Name(<In>) returns (<Out>)` type contexts!
	if items, handled := s.completeSpecialTypeContext(path, u.tree, offset, blockKind, tokensBefore, stmtToks, compRes); handled {
		return items, nil
	}

	// 5. Enclosing block declarations / field types / keywords!
	switch blockKind {
	case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl:
		return s.completeMessageOrOneofBody(path, u.tree, offset, blockKind, stmtToks, compRes), nil
	case cst.KindEnumDecl:
		return completeEnumBody(offset, stmtToks), nil
	case cst.KindServiceDecl:
		return completeServiceBody(offset, stmtToks), nil
	case cst.KindExtendDecl:
		return s.completeMessageOrOneofBody(path, u.tree, offset, cst.KindExtendDecl, stmtToks, compRes), nil
	default:
		return completeFileTopLevel(u.tree, offset, stmtToks), nil
	}
}

func (s *Snapshot) completeImportContext(
	selfPath string,
	u *parsedUnit,
	offset int,
	stmtToks []cst.Token,
) ([]CompletionItem, bool) {
	// Check if cursor is inside a string token on an `import` statement (including an unclosed string literal!).
	if len(stmtToks) == 0 || stmtToks[0].Kind() != token.KindIdent || stmtToks[0].Text() != "import" {
		// Also check if offset is inside the very token covering offset when it is a string token of `import`!
		tokAt, ok := u.tree.Root().TokenAtOffset(offset)
		if !ok || tokAt.Kind() != token.KindString {
			return nil, false
		}
		inImport := false
		for anc := range tokAncestorChain(tokAt) {
			if anc.Kind() == cst.KindImportDecl {
				inImport = true
				break
			}
		}
		if !inImport {
			return nil, false
		}
		return s.buildImportItemsForStringToken(selfPath, tokAt, offset), true
	}

	// Check if offset is inside a string literal token at the end of `stmtToks` or covering `offset`.
	if tokAt, ok := u.tree.Root().TokenAtOffset(offset); ok && tokAt.Kind() == token.KindString && offset >= tokAt.Span().Start && offset <= tokAt.Span().End {
		return s.buildImportItemsForStringToken(selfPath, tokAt, offset), true
	}
	last := stmtToks[len(stmtToks)-1]
	if last.Kind() == token.KindString && offset >= last.Span().Start && offset <= last.Span().End {
		return s.buildImportItemsForStringToken(selfPath, last, offset), true
	}

	// Bare `import ` or `import public ` or `import option ` before quote!
	replaceSpan := span.Span{Start: offset, End: offset}
	var prefix string
	if len(stmtToks) == 2 && stmtToks[1].Kind() == token.KindIdent && offset <= stmtToks[1].Span().End {
		prefix = stmtToks[1].Text()
		replaceSpan = stmtToks[1].Span()
		var modItems []CompletionItem
		for _, mod := range []string{"public", "option", "weak"} {
			if strings.HasPrefix(mod, prefix) {
				modItems = append(modItems, CompletionItem{
					Label:       mod,
					InsertText:  mod,
					Kind:        CompletionKeyword,
					Detail:      "import modifier",
					ReplaceSpan: replaceSpan,
				})
			}
		}
		if len(modItems) > 0 {
			return modItems, true
		}
	}

	var out []CompletionItem
	for _, vp := range s.visibleSlice() {
		if vp == selfPath {
			continue
		}
		q := fmt.Sprintf("%q;", vp)
		out = append(out, CompletionItem{
			Label:       vp,
			InsertText:  q,
			Kind:        CompletionImportPath,
			Detail:      importDetail(s, vp),
			ReplaceSpan: replaceSpan,
		})
	}
	return out, true
}

func (s *Snapshot) buildImportItemsForStringToken(selfPath string, strTok cst.Token, offset int) []CompletionItem {
	sp := strTok.Span()
	raw := strTok.Text()
	innerStart := sp.Start
	innerEnd := sp.End
	if len(raw) > 0 && (raw[0] == '"' || raw[0] == '\'') {
		innerStart++
	}
	if len(raw) >= 2 && (raw[len(raw)-1] == '"' || raw[len(raw)-1] == '\'') {
		innerEnd--
	}
	if offset < innerStart || offset > innerEnd {
		return nil
	}
	typedPrefix := raw[innerStart-sp.Start : offset-sp.Start]
	repSpan := span.Span{Start: innerStart, End: innerEnd}

	var out []CompletionItem
	for _, vp := range s.visibleSlice() {
		if vp == selfPath || !strings.HasPrefix(vp, typedPrefix) {
			continue
		}
		out = append(out, CompletionItem{
			Label:       vp,
			InsertText:  vp,
			Kind:        CompletionImportPath,
			Detail:      importDetail(s, vp),
			ReplaceSpan: repSpan,
		})
	}
	return out
}

func importDetail(s *Snapshot, p string) string {
	if s.ws != nil && s.ws.includeStd && wkt.Contains(p) {
		return "well-known type"
	}
	if s.IsReadOnly(p) {
		return "read-only dependency"
	}
	return "workspace file"
}

func completeNumberAssignment(
	blockKind cst.NodeKind,
	blockNode cst.Node,
	stmtToks []cst.Token,
	offset int,
) ([]CompletionItem, bool) {
	if len(stmtToks) < 2 {
		return nil, false
	}
	// Do not intercept `option ... =`!
	if stmtToks[0].Kind() == token.KindIdent && (stmtToks[0].Text() == "option" || stmtToks[0].Text() == "syntax" || stmtToks[0].Text() == "edition") {
		return nil, false
	}
	// Find `=` outside `[...]`!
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
	if eqIdx < 0 {
		return nil, false
	}
	afterEq := stmtToks[eqIdx+1:]
	// If `[` already opened after `=`, `detectOptionContext` already handled it.
	if len(afterEq) > 1 {
		return nil, false
	}
	prefix := ""
	repSpan := span.Span{Start: offset, End: offset}
	if len(afterEq) == 1 {
		if offset > afterEq[0].Span().End {
			return nil, true
		}
		if afterEq[0].Kind() == token.KindInt || afterEq[0].Kind() == token.KindIdent {
			prefix = afterEq[0].Text()[:offset-afterEq[0].Span().Start]
			repSpan = afterEq[0].Span()
		}
	}

	switch blockKind {
	case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl:
		msgNode := blockNode
		if blockKind == cst.KindOneofDecl {
			if p, ok := blockNode.Parent(); ok {
				msgNode = p
			}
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
		nextNum, detail, ok := nextAvailableEnumValueNumber(blockNode)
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
	sug, ok := suggestFieldNumber(path, u.src, u.tree, offset)
	return sug, ok, nil
}

// SuggestFieldNumberInSource inspects src at byte offset without requiring a
// Workspace or Snapshot, returning a FieldNumberSuggestion when offset lies on
// a field or group declaration line inside a message or group body.
func SuggestFieldNumberInSource(file string, src []byte, offset int) (FieldNumberSuggestion, bool) {
	tree := syntax.Parse(src, syntax.Options{File: file})
	return suggestFieldNumber(file, src, tree, offset)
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

func collectMessageFieldNumberState(msgNode cst.Node) (used map[int64]bool, tagCounts map[uint64]int, blocked []int64Range, maxValidUsed int64) {
	used = make(map[int64]bool)
	tagCounts = make(map[uint64]int)
	blocked = []int64Range{{start: firstImplReservedFieldTag, end: lastImplReservedFieldTag}}

	for ch := range msgNode.ChildNodes() {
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

	for ch := range msgNode.ChildNodes() {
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
			for och := range ch.ChildNodes() {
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
			}
		}
	}
	return used, tagCounts, blocked, maxValidUsed
}

func nextAvailableMessageFieldNumber(msgNode cst.Node) (int32, bool) {
	used, _, blocked, _ := collectMessageFieldNumberState(msgNode)
	return findNextUnblockedInt64(1, maxMessageFieldTag, used, blocked)
}

func suggestFieldNumber(file string, src []byte, tree *syntax.Tree, offset int) (FieldNumberSuggestion, bool) {
	if tree == nil {
		return FieldNumberSuggestion{}, false
	}
	offset = min(max(0, offset), len(src))
	li := tree.LineIndex()
	pos, ok := li.OffsetToPos(offset)
	if !ok {
		return FieldNumberSuggestion{}, false
	}
	line0 := pos.Line
	lineSpan, ok := li.LineSpan(line0)
	if !ok {
		return FieldNumberSuggestion{}, false
	}
	lineEnd := lineSpan.End
	if lineEnd > lineSpan.Start && src[lineEnd-1] == '\r' {
		lineEnd--
	}

	targetMsg := innermostMessageBodyContaining(tree.Root(), offset)
	if targetMsg.IsZero() {
		blanked := slices.Clone(src)
		for i := lineSpan.Start; i < lineEnd; i++ {
			blanked[i] = ' '
		}
		altTree := syntax.Parse(blanked, syntax.Options{File: file})
		targetMsg = innermostMessageBodyContaining(altTree.Root(), offset)
	}
	if targetMsg.IsZero() {
		return FieldNumberSuggestion{}, false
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
		return FieldNumberSuggestion{}, false
	}

	isBlocked := func(v int64) bool {
		for _, br := range blocked {
			if v >= br.start && v <= br.end {
				return true
			}
		}
		return false
	}

	// 1. Check existing tagged field/group declarations on `line0` inside `targetMsg`.
	if curTargetMsg := innermostMessageBodyContaining(tree.Root(), offset); !curTargetMsg.IsZero() {
		type taggedCand struct {
			tok      cst.Token
			declSpan span.Span
		}
		var cands []taggedCand
		groupHdrSpan := func(n cst.Node, gd syntax.GroupDecl) span.Span {
			sp := n.Span()
			if lb, hasLB := gd.LBrace(); hasLB {
				sp.End = lb.Span().Start
			}
			return sp
		}
		for ch := range curTargetMsg.ChildNodes() {
			switch ch.Kind() {
			case cst.KindFieldDecl:
				fd, _ := syntax.CastFieldDecl(ch)
				if tok, tOK := fd.TagToken(); tOK {
					cands = append(cands, taggedCand{tok: tok, declSpan: ch.Span()})
				}
			case cst.KindGroupDecl:
				gd, _ := syntax.CastGroupDecl(ch)
				if tok, tOK := gd.TagToken(); tOK {
					cands = append(cands, taggedCand{tok: tok, declSpan: groupHdrSpan(ch, gd)})
				}
			case cst.KindOneofDecl:
				for och := range ch.ChildNodes() {
					switch och.Kind() {
					case cst.KindFieldDecl:
						fd, _ := syntax.CastFieldDecl(och)
						if tok, tOK := fd.TagToken(); tOK {
							cands = append(cands, taggedCand{tok: tok, declSpan: och.Span()})
						}
					case cst.KindGroupDecl:
						gd, _ := syntax.CastGroupDecl(och)
						if tok, tOK := gd.TagToken(); tOK {
							cands = append(cands, taggedCand{tok: tok, declSpan: groupHdrSpan(och, gd)})
						}
					}
				}
			}
		}

		var chosenTok cst.Token
		foundTagged := false
		matchedCursor := false
		for _, c := range cands {
			tPos, pOK := li.OffsetToPos(c.tok.Span().Start)
			if !pOK || tPos.Line != line0 {
				continue
			}
			inDecl := c.declSpan.Start <= offset && offset <= c.declSpan.End
			if !foundTagged || (inDecl && !matchedCursor) {
				chosenTok = c.tok
				foundTagged = true
				matchedCursor = inDecl
			}
		}
		if foundTagged {
			u, uOK := token.ParseUintLiteral(chosenTok.Text(), math.MaxUint64)
			needsQF := !uOK ||
				u == 0 ||
				u > uint64(maxMessageFieldTag) ||
				tagCounts[u] > 1 ||
				isBlocked(int64(u))
			return FieldNumberSuggestion{
				Number: nextNum,
				Edit: TextEdit{
					Span:    chosenTok.Span(),
					NewText: strconv.Itoa(int(nextNum)),
				},
				NeedsQuickFix: needsQF,
			}, true
		}
	}

	// 2. Check incomplete untagged field declaration on `line0` via lexical tokens.
	if editSpan, okUntagged := matchUntaggedFieldLineSpan(src[lineSpan.Start:lineEnd], lineSpan.Start); okUntagged {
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

func innermostMessageBodyContaining(root cst.Node, offset int) cst.Node {
	var best cst.Node
	var walk func(parent cst.Node)
	walk = func(parent cst.Node) {
		for ch := range parent.ChildNodes() {
			switch ch.Kind() {
			case cst.KindMessageDecl, cst.KindGroupDecl:
				if ch.Kind() == cst.KindGroupDecl {
					for sub := range ch.ChildNodes() {
						if sub.Kind() != cst.KindCompactOptions {
							continue
						}
						sp := sub.Span()
						if nodeHasUnclosedDelimiter(sub) {
							sp.End = sub.FullSpan().End
						}
						if sp.Start <= offset && offset <= sp.End {
							best = cst.Node{}
							return
						}
					}
				}
				lb, hasLB := findChildSymbol(ch, "{")
				if !hasLB {
					continue
				}
				bodyStart := lb.Span().End
				bodyEnd := ch.FullSpan().End
				if rb, hasRB := findLastChildSymbol(ch, "}"); hasRB {
					bodyEnd = rb.Span().Start
				}
				if bodyStart <= offset && offset <= bodyEnd {
					best = ch
					walk(ch)
					return
				}
			case cst.KindExtendDecl:
				lb, hasLB := findChildSymbol(ch, "{")
				if !hasLB {
					sp := ch.FullSpan()
					if sp.Start <= offset && offset <= sp.End {
						best = cst.Node{}
						return
					}
					continue
				}
				bodyStart := lb.Span().End
				bodyEnd := ch.FullSpan().End
				if rb, hasRB := findLastChildSymbol(ch, "}"); hasRB {
					bodyEnd = rb.Span().Start
				}
				if ch.Span().Start <= offset && offset < bodyStart {
					best = cst.Node{}
					return
				}
				if bodyStart <= offset && offset <= bodyEnd {
					best = cst.Node{}
					walk(ch)
					return
				}
			case cst.KindOneofDecl:
				lb, hasLB := findChildSymbol(ch, "{")
				if !hasLB {
					continue
				}
				bodyStart := lb.Span().End
				bodyEnd := ch.FullSpan().End
				if rb, hasRB := findLastChildSymbol(ch, "}"); hasRB {
					bodyEnd = rb.Span().Start
				}
				if bodyStart <= offset && offset <= bodyEnd {
					walk(ch)
					return
				}
			case cst.KindFieldDecl:
				sp := ch.FullSpan()
				if sp.Start <= offset && offset <= sp.End {
					walk(ch)
					return
				}
			case cst.KindEnumDecl, cst.KindServiceDecl, cst.KindOptionDecl,
				cst.KindCompactOptions, cst.KindExtensionsDecl, cst.KindReservedDecl,
				cst.KindMessageLiteral:
				sp := ch.Span()
				if nodeHasUnclosedDelimiter(ch) {
					sp.End = ch.FullSpan().End
				}
				if sp.Start <= offset && offset <= sp.End {
					best = cst.Node{}
					return
				}
			}
		}
	}
	walk(root)
	return best
}

func nodeHasUnclosedDelimiter(n cst.Node) bool {
	openBraces := 0
	openBrackets := 0
	for tok := range n.Tokens() {
		if tok.Kind() != token.KindSymbol {
			continue
		}
		switch tok.Text() {
		case "{":
			openBraces++
		case "}":
			if openBraces > 0 {
				openBraces--
			}
		case "[":
			openBrackets++
		case "]":
			if openBrackets > 0 {
				openBrackets--
			}
		}
	}
	return openBraces > 0 || openBrackets > 0
}

func isNonFieldStarterKeyword(kw string) bool {
	switch kw {
	case "syntax", "edition", "import", "package",
		"option", "message", "enum", "service",
		"rpc", "oneof", "extensions", "extend",
		"reserved", "group", "export", "local":
		return true
	default:
		return false
	}
}

func matchUntaggedFieldLineSpan(lineBytes []byte, lineBaseOffset int) (span.Span, bool) {
	lx := token.NewLexer(lineBytes, token.DefaultOptions())
	type rawTok struct {
		kind token.Kind
		text string
		sp   span.Span
	}
	var toks []rawTok
	for {
		rt := lx.Next()
		if rt.Kind == token.KindEOF {
			break
		}
		toks = append(toks, rawTok{
			kind: rt.Kind,
			text: string(lineBytes[rt.Span.Start:rt.Span.End]),
			sp:   span.Span{Start: lineBaseOffset + rt.Span.Start, End: lineBaseOffset + rt.Span.End},
		})
	}
	if len(toks) < 2 {
		return span.Span{}, false
	}

	i := 0
	if toks[i].kind == token.KindIdent && (toks[i].text == "optional" || toks[i].text == "repeated" || toks[i].text == "required") {
		i++
		if i >= len(toks) {
			return span.Span{}, false
		}
	}

	if toks[i].kind == token.KindIdent && toks[i].text == "map" && i+1 < len(toks) && toks[i+1].kind == token.KindSymbol && toks[i+1].text == "<" {
		i += 2
		if i >= len(toks) || toks[i].kind != token.KindIdent {
			return span.Span{}, false
		}
		i++
		if i >= len(toks) || toks[i].kind != token.KindSymbol || toks[i].text != "," {
			return span.Span{}, false
		}
		i++
		if i < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == "." {
			i++
		}
		if i >= len(toks) || toks[i].kind != token.KindIdent {
			return span.Span{}, false
		}
		i++
		for i+1 < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == "." && toks[i+1].kind == token.KindIdent {
			i += 2
		}
		if i >= len(toks) || toks[i].kind != token.KindSymbol || toks[i].text != ">" {
			return span.Span{}, false
		}
		i++
	} else {
		if toks[i].kind == token.KindSymbol && toks[i].text == "." {
			i++
		} else if toks[i].kind == token.KindIdent && isNonFieldStarterKeyword(toks[i].text) {
			return span.Span{}, false
		}
		if i >= len(toks) || toks[i].kind != token.KindIdent {
			return span.Span{}, false
		}
		i++
		for i+1 < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == "." && toks[i+1].kind == token.KindIdent {
			i += 2
		}
	}

	if i >= len(toks) || toks[i].kind != token.KindIdent {
		return span.Span{}, false
	}
	nameEnd := toks[i].sp.End
	tailEnd := nameEnd
	i++

	if i < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == "=" {
		tailEnd = toks[i].sp.End
		i++
		if i < len(toks) && toks[i].kind == token.KindInt && toks[i].text == "0" {
			tailEnd = toks[i].sp.End
			i++
		}
	}
	if i < len(toks) && toks[i].kind == token.KindSymbol && toks[i].text == ";" {
		tailEnd = toks[i].sp.End
		i++
	}
	if i != len(toks) {
		return span.Span{}, false
	}
	return span.Span{Start: nameEnd, End: tailEnd}, true
}

func nextAvailableEnumValueNumber(enumNode cst.Node) (int32, string, bool) {
	hasAny := false
	var maxVal int64
	used := make(map[int64]bool)
	var blocked []int64Range

	for ch := range enumNode.ChildNodes() {
		switch ch.Kind() {
		case cst.KindEnumValueDecl:
			ev, _ := syntax.CastEnumValueDecl(ch)
			if v, ok := parseElemInt32(ev.NumberElement); ok {
				v64 := int64(v)
				used[v64] = true
				if !hasAny || v64 > maxVal {
					maxVal = v64
					hasAny = true
				}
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
	if tok, tOK := el.AsToken(); tOK && tok.Kind() == token.KindInt {
		u, uOK := token.ParseUintLiteral(tok.Text(), math.MaxInt32)
		if !uOK {
			return 0, false
		}
		return int32(u), true
	}
	if nd, nOK := el.AsNode(); nOK && nd.Kind() == cst.KindSignedNumber {
		sn, _ := syntax.CastSignedNumber(nd)
		_, neg := sn.Minus()
		if lit, lOK := sn.Literal(); lOK && lit.Kind() == token.KindInt {
			var maxMag uint64 = math.MaxInt32
			if neg {
				maxMag = 1 << 31
			}
			u, uOK := token.ParseUintLiteral(lit.Text(), maxMag)
			if !uOK {
				return 0, false
			}
			if neg {
				return int32(-int64(u)), true
			}
			return int32(u), true
		}
	}
	return 0, false
}

func (s *Snapshot) completeSpecialTypeContext(
	filePath string,
	tree *syntax.Tree,
	offset int,
	blockKind cst.NodeKind,
	allBefore []cst.Token,
	stmtToks []cst.Token,
	compRes *compile.Result,
) ([]CompletionItem, bool) {
	enclosingScope := enclosingScopeAtOffset(tree, offset)

	// 1. `map<<key>, <val>>`: check unclosed `<` after `map` in stmtToks!
	if len(stmtToks) >= 2 && stmtToks[0].Text() == "map" && stmtToks[1].Text() == "<" {
		closedAngle := false
		commaIdx := -1
		for i := 2; i < len(stmtToks); i++ {
			if stmtToks[i].Kind() == token.KindSymbol {
				if stmtToks[i].Text() == ">" {
					closedAngle = true
					break
				}
				if stmtToks[i].Text() == "," && commaIdx < 0 {
					commaIdx = i
				}
			}
		}
		if !closedAngle {
			if commaIdx < 0 {
				// Map key type: strictly the 12 allowed scalar key types!
				prefix, repSpan := typedQualifiedPrefix(stmtToks[2:], offset)
				return buildScalarCompletions(mapKeyScalarTypeNames(), prefix, repSpan), true
			}
			// Map value type: all scalars + visible messages & enums!
			prefix, repSpan := typedQualifiedPrefix(stmtToks[commaIdx+1:], offset)
			items := buildScalarCompletions(allScalarTypeNames(), prefix, repSpan)
			items = append(items, s.visibleTypeCompletions(filePath, tree, enclosingScope, prefix, repSpan, true, false, compRes)...)
			sortCompletionItems(items)
			return items, true
		}
	}

	// 2. `extend <Extendee>` before `{`!
	if len(stmtToks) >= 1 && stmtToks[0].Text() == "extend" {
		prefix, repSpan := typedQualifiedPrefix(stmtToks[1:], offset)
		items := s.visibleTypeCompletions(filePath, tree, enclosingScope, prefix, repSpan, false, true, compRes)
		sortCompletionItems(items)
		return items, true
	}

	// 3. `rpc Name([stream] <Input>) returns ([stream] <Output>)`!
	rpcToks := stmtToks
	if blockKind == cst.KindMethodDecl {
		// Inside method `{ ... }` options block — handled by completeServiceBody/option detection.
		return nil, false
	}
	if len(rpcToks) == 0 && len(allBefore) > 0 {
		rpcToks = stmtToks
	}
	if len(rpcToks) >= 2 && rpcToks[0].Text() == "rpc" {
		// Find last unclosed `(` in rpcToks!
		openParen := -1
		for i := 1; i < len(rpcToks); i++ {
			if rpcToks[i].Kind() == token.KindSymbol && rpcToks[i].Text() == "(" {
				openParen = i
			} else if rpcToks[i].Kind() == token.KindSymbol && rpcToks[i].Text() == ")" {
				openParen = -1
			}
		}
		if openParen >= 0 {
			inside := rpcToks[openParen+1:]
			hasStream := len(inside) > 0 && inside[0].Text() == "stream"
			if hasStream {
				inside = inside[1:]
			}
			prefix, repSpan := typedQualifiedPrefix(inside, offset)
			var items []CompletionItem
			if !hasStream && !strings.Contains(prefix, ".") && strings.HasPrefix("stream", prefix) {
				items = append(items, CompletionItem{
					Label:       "stream",
					InsertText:  "stream ",
					Kind:        CompletionKeyword,
					Detail:      "streaming RPC modifier",
					ReplaceSpan: repSpan,
				})
			}
			items = append(items, s.visibleTypeCompletions(filePath, tree, enclosingScope, prefix, repSpan, false, false, compRes)...)
			sortCompletionItems(items)
			return items, true
		}
	}

	return nil, false
}

func (s *Snapshot) completeMessageOrOneofBody(
	filePath string,
	tree *syntax.Tree,
	offset int,
	blockKind cst.NodeKind,
	stmtToks []cst.Token,
	compRes *compile.Result,
) []CompletionItem {
	enclosingScope := enclosingScopeAtOffset(tree, offset)

	// Strip optional leading field label (`optional`, `repeated`, `required`) if present!
	typeToks := stmtToks
	hadLabel := false
	if len(typeToks) > 0 && typeToks[0].Kind() == token.KindIdent {
		switch typeToks[0].Text() {
		case "optional", "repeated", "required":
			if offset > typeToks[0].Span().End {
				typeToks = typeToks[1:]
				hadLabel = true
			}
		case "export", "local":
			if offset > typeToks[0].Span().End {
				prefix, repSpan := typedQualifiedPrefix(typeToks[1:], offset)
				var items []CompletionItem
				for _, kw := range []string{"message", "enum"} {
					if strings.HasPrefix(kw, prefix) {
						items = append(items, CompletionItem{
							Label:       kw,
							InsertText:  kw + " ",
							Kind:        CompletionKeyword,
							Detail:      "visibility-annotated declaration",
							ReplaceSpan: repSpan,
						})
					}
				}
				return items
			}
		case "message", "enum", "oneof", "reserved", "extensions":
			if offset > typeToks[0].Span().End {
				return nil
			}
		}
	}

	// Check if user already finished typing `<type> <field_name>` (e.g. non-dot ident followed by second ident)!
	if isPastTypePosition(typeToks, offset) {
		return nil
	}

	prefix, repSpan := typedQualifiedPrefix(typeToks, offset)
	hasDot := strings.Contains(prefix, ".")

	var items []CompletionItem
	if !hasDot {
		items = append(items, buildScalarCompletions(allScalarTypeNames(), prefix, repSpan)...)
		if !hadLabel {
			var kws []string
			switch blockKind {
			case cst.KindOneofDecl:
				kws = []string{"option"}
			case cst.KindExtendDecl:
				kws = []string{"optional", "repeated"}
			default:
				kws = []string{"optional", "repeated", "required", "map", "oneof", "message", "enum", "reserved", "extensions", "extend", "option", "export", "local"}
			}
			for _, kw := range kws {
				if strings.HasPrefix(kw, prefix) {
					items = append(items, CompletionItem{
						Label:       kw,
						InsertText:  kw,
						Kind:        CompletionKeyword,
						Detail:      "keyword",
						ReplaceSpan: repSpan,
					})
				}
			}
		}
	}

	items = append(items, s.visibleTypeCompletions(filePath, tree, enclosingScope, prefix, repSpan, true, false, compRes)...)
	sortCompletionItems(items)
	return items
}

func completeEnumBody(offset int, stmtToks []cst.Token) []CompletionItem {
	if len(stmtToks) > 1 {
		return nil
	}
	prefix, repSpan := typedQualifiedPrefix(stmtToks, offset)
	var out []CompletionItem
	for _, kw := range []string{"option", "reserved"} {
		if strings.HasPrefix(kw, prefix) {
			out = append(out, CompletionItem{
				Label:       kw,
				InsertText:  kw,
				Kind:        CompletionKeyword,
				Detail:      "enum keyword",
				ReplaceSpan: repSpan,
			})
		}
	}
	return out
}

func completeServiceBody(offset int, stmtToks []cst.Token) []CompletionItem {
	if len(stmtToks) > 1 {
		return nil
	}
	prefix, repSpan := typedQualifiedPrefix(stmtToks, offset)
	var out []CompletionItem
	for _, kw := range []string{"rpc", "option"} {
		if strings.HasPrefix(kw, prefix) {
			out = append(out, CompletionItem{
				Label:       kw,
				InsertText:  kw,
				Kind:        CompletionKeyword,
				Detail:      "service keyword",
				ReplaceSpan: repSpan,
			})
		}
	}
	return out
}

func completeFileTopLevel(tree *syntax.Tree, offset int, stmtToks []cst.Token) []CompletionItem {
	if len(stmtToks) > 0 && offset > stmtToks[0].Span().End {
		if stmtToks[0].Text() == "export" || stmtToks[0].Text() == "local" {
			prefix, repSpan := typedQualifiedPrefix(stmtToks[1:], offset)
			var items []CompletionItem
			for _, kw := range []string{"message", "enum"} {
				if strings.HasPrefix(kw, prefix) {
					items = append(items, CompletionItem{
						Label:       kw,
						InsertText:  kw + " ",
						Kind:        CompletionKeyword,
						Detail:      "declaration",
						ReplaceSpan: repSpan,
					})
				}
			}
			return items
		}
		return nil
	}
	prefix, repSpan := typedQualifiedPrefix(stmtToks, offset)
	kws := []string{"syntax", "edition", "package", "import", "option", "message", "enum", "service", "extend", "export", "local"}
	if tree != nil {
		if _, hasSyn := tree.View().Syntax(); hasSyn {
			kws = []string{"package", "import", "option", "message", "enum", "service", "extend"}
		} else if _, hasEd := tree.View().Edition(); hasEd {
			kws = []string{"package", "import", "option", "message", "enum", "service", "extend", "export", "local"}
		}
	}
	var out []CompletionItem
	for _, kw := range kws {
		if strings.HasPrefix(kw, prefix) {
			out = append(out, CompletionItem{
				Label:       kw,
				InsertText:  kw,
				Kind:        CompletionKeyword,
				Detail:      "keyword",
				ReplaceSpan: repSpan,
			})
		}
	}
	return out
}

func (s *Snapshot) visibleTypeCompletions(
	filePath string,
	tree *syntax.Tree,
	enclosingScope protoreflect.FullName,
	typedPrefix string,
	repSpan span.Span,
	includeEnums bool,
	isExtendee bool,
	compRes *compile.Result,
) []CompletionItem {
	rtDeps, _ := computeCSTImportClosures(filePath, tree, s)
	directOptDeps := directOptionImports(tree)
	visiblePaths := s.visibleSlice()
	isVisiblePath := func(p string) bool {
		_, ok := slices.BinarySearch(visiblePaths, p)
		return ok
	}
	seen := make(map[protoreflect.FullName]bool)
	var out []CompletionItem

	considerDescriptor := func(d protoreflect.Descriptor, defFile string, unimported bool) {
		var kind CompletionKind
		var symKind compile.SymbolKind
		isExportedCrossFile := true
		switch x := d.(type) {
		case protoreflect.MessageDescriptor:
			if x.IsMapEntry() {
				return
			}
			kind = CompletionMessageType
			symKind = compile.SymbolMessage
			if defFile != filePath {
				if dm, ok := x.(*descriptor.Message); ok {
					isExportedCrossFile = dm.EffectiveVisibility() != descriptorpb.SymbolVisibility_VISIBILITY_LOCAL
				}
			}
		case protoreflect.EnumDescriptor:
			if !includeEnums {
				return
			}
			kind = CompletionEnumType
			symKind = compile.SymbolEnum
			if defFile != filePath {
				if de, ok := x.(*descriptor.Enum); ok {
					isExportedCrossFile = de.EffectiveVisibility() != descriptorpb.SymbolVisibility_VISIBILITY_LOCAL
				}
			}
		default:
			return
		}
		if !isExportedCrossFile || seen[d.FullName()] {
			return
		}
		cand, ok := matchTypeCandidate(d.FullName(), enclosingScope, typedPrefix)
		if !ok {
			return
		}
		seen[d.FullName()] = true

		imp := ""
		detail := string(d.FullName())
		if unimported && defFile != filePath {
			imp = defFile
			detail = fmt.Sprintf("%s (import %q)", d.FullName(), defFile)
		}
		out = append(out, CompletionItem{
			Label:         cand,
			InsertText:    cand,
			Kind:          kind,
			Detail:        detail,
			Documentation: s.descriptorDoc(d, symKind),
			Deprecated:    isDescriptorDeprecated(d),
			ReplaceSpan:   repSpan,
			ImportPath:    imp,
		})
	}

	var walkMsg func(md protoreflect.MessageDescriptor, defFile string, unimported bool)
	walkMsg = func(md protoreflect.MessageDescriptor, defFile string, unimported bool) {
		considerDescriptor(md, defFile, unimported)
		enums := md.Enums()
		for i := range enums.Len() {
			considerDescriptor(enums.Get(i), defFile, unimported)
		}
		nested := md.Messages()
		for i := range nested.Len() {
			walkMsg(nested.Get(i), defFile, unimported)
		}
	}

	walkFile := func(fd protoreflect.FileDescriptor, unimported bool) {
		if fd == nil {
			return
		}
		enums := fd.Enums()
		for i := range enums.Len() {
			considerDescriptor(enums.Get(i), fd.Path(), unimported)
		}
		msgs := fd.Messages()
		for i := range msgs.Len() {
			walkMsg(msgs.Get(i), fd.Path(), unimported)
		}
	}

	addCSTDeclsFromFile := func(depPath string, decls []cstDeclEntry, depTree *syntax.Tree, unimported bool) {
		for _, d := range decls {
			if seen[d.fullName] {
				continue
			}
			var kind CompletionKind
			switch d.kind {
			case compile.SymbolMessage:
				if unimported && d.node.Kind() != cst.KindMessageDecl {
					continue
				}
				kind = CompletionMessageType
			case compile.SymbolEnum:
				if !includeEnums {
					continue
				}
				kind = CompletionEnumType
			default:
				continue
			}
			if depPath != filePath && !isCSTCrossFileVisible(d.node, depTree) {
				continue
			}
			cand, ok := matchTypeCandidate(d.fullName, enclosingScope, typedPrefix)
			if !ok {
				continue
			}
			seen[d.fullName] = true
			imp := ""
			detail := string(d.fullName)
			if unimported && depPath != filePath {
				imp = depPath
				detail = fmt.Sprintf("%s (import %q)", d.fullName, depPath)
			}
			out = append(out, CompletionItem{
				Label:         cand,
				InsertText:    cand,
				Kind:          kind,
				Detail:        detail,
				Documentation: extractDeclarationDoc(depTree, d.node),
				Deprecated:    d.deprecated,
				ReplaceSpan:   repSpan,
				ImportPath:    imp,
			})
		}
	}

	// Pass 1: already runtime-imported files (`ImportPath == ""`).
	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if rtDeps[fd.Path()] {
				walkFile(fd, false)
			}
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		if rtDeps[fd.Path()] {
			walkFile(fd, false)
		}
	}
	for _, depPath := range slices.Sorted(maps.Keys(rtDeps)) {
		decls, depTree, err := s.fileDeclarations(depPath)
		if err != nil {
			continue
		}
		addCSTDeclsFromFile(depPath, decls, depTree, false)
	}

	// Pass 2: unimported visible files (`ImportPath == definingFile`), excluding
	// files isolated behind a direct `import option` in `filePath`.
	allowInternalWKT := isExtendee || hasExplicitProtoMetaPrefix(typedPrefix)
	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			p := fd.Path()
			if !rtDeps[p] && !directOptDeps[p] && isVisiblePath(p) && (allowInternalWKT || !isInternalMetadataWKT(p)) {
				walkFile(fd, true)
			}
		}
	}
	for _, wsPath := range s.files {
		if rtDeps[wsPath] || directOptDeps[wsPath] || (!allowInternalWKT && isInternalMetadataWKT(wsPath)) {
			continue
		}
		if decls, depTree, err := s.fileDeclarations(wsPath); err == nil {
			addCSTDeclsFromFile(wsPath, decls, depTree, true)
		}
	}
	if s.ws != nil {
		for _, fd := range s.readOnlyExtensionFiles() {
			p := fd.Path()
			if !rtDeps[p] && !directOptDeps[p] && s.Exists(p) && (allowInternalWKT || !isInternalMetadataWKT(p)) {
				walkFile(fd, true)
			}
		}
		for _, roU := range s.ws.readOnlyUnits() {
			if rtDeps[roU.path] || directOptDeps[roU.path] || !s.Exists(roU.path) || (!allowInternalWKT && isInternalMetadataWKT(roU.path)) {
				continue
			}
			addCSTDeclsFromFile(roU.path, roU.declarations(), roU.tree, true)
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		p := fd.Path()
		if !rtDeps[p] && !directOptDeps[p] && (allowInternalWKT || !isInternalMetadataWKT(p)) {
			walkFile(fd, true)
		}
	}

	return out
}

func isInternalMetadataWKT(path string) bool {
	if path == "google/protobuf/descriptor.proto" || path == "google/protobuf/compiler/plugin.proto" {
		return true
	}
	return strings.HasPrefix(path, "google/protobuf/") && strings.HasSuffix(path, "_features.proto")
}

func hasExplicitProtoMetaPrefix(typedPrefix string) bool {
	clean := strings.TrimPrefix(typedPrefix, ".")
	return strings.HasPrefix(clean, "google.protobuf") || strings.HasPrefix(clean, "pb.")
}

func directOptionImports(tree *syntax.Tree) map[string]bool {
	out := make(map[string]bool)
	if tree == nil {
		return out
	}
	for imp := range tree.View().Imports() {
		if imp.Modifier() == syntax.ImportOption {
			if target, ok := imp.UnquotedPath(); ok && target != "" {
				out[target] = true
			}
		}
	}
	return out
}

func isCSTCrossFileVisible(n cst.Node, tree *syntax.Tree) bool {
	return !isCSTLocalDecl(n, tree)
}

func isCSTLocalDecl(n cst.Node, tree *syntax.Tree) bool {
	var vis syntax.VisibilityKind
	switch n.Kind() {
	case cst.KindMessageDecl:
		md, _ := syntax.CastMessageDecl(n)
		vis = md.Visibility()
	case cst.KindEnumDecl:
		ed, _ := syntax.CastEnumDecl(n)
		vis = ed.Visibility()
	}
	if vis == syntax.VisibilityLocal {
		return true
	}
	if vis == syntax.VisibilityExport {
		return false
	}
	if tree == nil {
		return false
	}
	edDecl, ok := tree.View().Edition()
	if !ok {
		return false
	}
	unq, uOK := edDecl.Unquoted()
	if !uOK {
		return false
	}
	parsed, err := edition.ParseEditionHeader(unq)
	if err != nil {
		return false
	}

	// Inspect top-level `option features.default_symbol_visibility = ...` or
	// `option features = { default_symbol_visibility: ... }` overrides when present.
	if override := cstFileDefaultSymbolVisibility(tree); override != "" {
		switch override {
		case "EXPORT_ALL":
			return false
		case "EXPORT_TOP_LEVEL":
			p, pOK := n.Parent()
			return pOK && p.Kind() != cst.KindFile
		case "LOCAL_ALL", "STRICT":
			return true
		}
	}

	if parsed >= edition.Edition2026 {
		return true
	}
	if parsed == edition.Edition2024 {
		if p, pOK := n.Parent(); pOK && p.Kind() != cst.KindFile {
			return true
		}
	}
	return false
}

func cstFileDefaultSymbolVisibility(tree *syntax.Tree) string {
	var last string
	for ch := range tree.Root().ChildNodes() {
		if ch.Kind() != cst.KindOptionDecl {
			continue
		}
		od, _ := syntax.CastOptionDecl(ch)
		oname, ok := od.Name()
		if !ok {
			continue
		}
		valEl, hasVal := od.ValueElement()
		if !hasVal {
			continue
		}
		canon := oname.Canonical()
		if canon == "features.default_symbol_visibility" {
			if tok, isTok := valEl.AsToken(); isTok && tok.Kind() == token.KindIdent {
				last = tok.Text()
			}
			continue
		}
		if canon == "features" {
			if nd, isNode := valEl.AsNode(); isNode && nd.Kind() == cst.KindMessageLiteral {
				ml, _ := syntax.CastMessageLiteral(nd)
				for mf := range ml.Fields() {
					fn, fOK := mf.Name()
					fVal, vOK := mf.ValueElement()
					if !fOK || !vOK || fn.IsBracketed() {
						continue
					}
					if idTok, iOK := fn.IdentToken(); iOK && idTok.Text() == "default_symbol_visibility" {
						if vTok, vtOK := fVal.AsToken(); vtOK && vTok.Kind() == token.KindIdent {
							last = vTok.Text()
						}
					}
				}
			}
		}
	}
	return last
}

func matchTypeCandidate(fullName, enclosingScope protoreflect.FullName, typedPrefix string) (string, bool) {
	if strings.HasPrefix(typedPrefix, ".") {
		rooted := "." + string(fullName)
		if strings.HasPrefix(rooted, typedPrefix) {
			return rooted, true
		}
		return "", false
	}
	if strings.Contains(typedPrefix, ".") {
		// User typed a qualified prefix like `acme.v1.` or `Outer.`: match either
		// fullName (`acme.v1.User`) or relative suffix from enclosingScope (`Outer.Inner`).
		if strings.HasPrefix(string(fullName), typedPrefix) {
			return string(fullName), true
		}
		rel := formatRelativeSymbolName(fullName, enclosingScope)
		if strings.HasPrefix(rel, typedPrefix) {
			return rel, true
		}
		return "", false
	}
	rel := formatRelativeSymbolName(fullName, enclosingScope)
	if strings.HasPrefix(rel, typedPrefix) {
		return rel, true
	}
	if strings.HasPrefix(string(fullName), typedPrefix) {
		return string(fullName), true
	}
	if typedPrefix != "" && strings.HasPrefix(string(fullName.Name()), typedPrefix) {
		return rel, true
	}
	return "", false
}

func formatRelativeSymbolName(fullName, scope protoreflect.FullName) string {
	cur := scope
	for cur != "" {
		pref := string(cur) + "."
		if strings.HasPrefix(string(fullName), pref) {
			return strings.TrimPrefix(string(fullName), pref)
		}
		cur = cur.Parent()
	}
	return string(fullName)
}

func buildScalarCompletions(names []string, prefix string, repSpan span.Span) []CompletionItem {
	var out []CompletionItem
	for _, sc := range names {
		if strings.HasPrefix(sc, prefix) {
			out = append(out, CompletionItem{
				Label:       sc,
				InsertText:  sc,
				Kind:        CompletionScalarType,
				Detail:      "scalar type",
				ReplaceSpan: repSpan,
			})
		}
	}
	return out
}

func collectTokensBeforeOffset(tree *syntax.Tree, offset int) []cst.Token {
	if tree == nil {
		return nil
	}
	var out []cst.Token
	for tok := range tree.Root().Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		if tok.Span().Start >= offset {
			break
		}
		out = append(out, tok)
	}
	return out
}

func sliceCurrentStatementTokens(before []cst.Token) []cst.Token {
	brackDepth := 0
	braceDepth := 0
	for i := len(before) - 1; i >= 0; i-- {
		t := before[i]
		if t.Kind() != token.KindSymbol {
			continue
		}
		switch t.Text() {
		case "]":
			brackDepth++
		case "[":
			if brackDepth > 0 {
				brackDepth--
			}
		case "}":
			if brackDepth > 0 {
				braceDepth++
			} else if openIdx := findMatchingAggregateOpenBrace(before, i); openIdx >= 0 {
				i = openIdx
			} else {
				return before[i+1:]
			}
		case "{":
			if brackDepth > 0 && braceDepth > 0 {
				braceDepth--
			} else if brackDepth == 0 {
				return before[i+1:]
			}
		case ";":
			if brackDepth == 0 && braceDepth == 0 {
				return before[i+1:]
			}
		}
	}
	return before
}

// trimLeadingBrokenLineTokens drops tokens from an earlier unterminated line
// (missing `;`) at delimiter depth 0 (`(...)`, `[...]`, `{...}`, `map<...>`)
// when neither the token ending the prior line nor the token starting the next
// line continues the same statement across the line break.
func trimLeadingBrokenLineTokens(tree *syntax.Tree, stmtToks []cst.Token, offset int) []cst.Token {
	if tree == nil || len(stmtToks) == 0 {
		return stmtToks
	}
	li := tree.LineIndex()
	curPos, ok := li.OffsetToPos(offset)
	if !ok {
		return stmtToks
	}

	startIdx := 0
	parenDepth := 0
	brackDepth := 0
	braceDepth := 0
	angleDepth := 0

	updateDepth := func(idx int, tok cst.Token) {
		if tok.Kind() != token.KindSymbol {
			return
		}
		switch tok.Text() {
		case "(":
			parenDepth++
		case ")":
			if parenDepth > 0 {
				parenDepth--
			}
		case "[":
			brackDepth++
		case "]":
			if brackDepth > 0 {
				brackDepth--
			}
		case "{":
			braceDepth++
		case "}":
			if braceDepth > 0 {
				braceDepth--
			}
		case "<":
			if angleDepth > 0 || (idx > startIdx && (stmtToks[idx-1].Text() == "map" || stmtToks[idx-1].Text() == "=")) {
				angleDepth++
			}
		case ">":
			if angleDepth > 0 {
				angleDepth--
			}
		}
	}

	prevEndPos, pOK := li.OffsetToPos(max(stmtToks[0].Span().Start, stmtToks[0].Span().End-1))
	prevEndLine := 0
	if pOK {
		prevEndLine = prevEndPos.Line
	}
	updateDepth(0, stmtToks[0])

	for i := 1; i < len(stmtToks); i++ {
		tok := stmtToks[i]
		tp, tOK := li.OffsetToPos(tok.Span().Start)
		tokLine := prevEndLine
		if tOK {
			tokLine = tp.Line
		}
		if tokLine > prevEndLine && parenDepth == 0 && brackDepth == 0 && braceDepth == 0 && angleDepth == 0 {
			if !isStatementContinuationStarter(stmtToks, startIdx, i-1) && !isLineContinuationFollower(tok) {
				startIdx = i
			}
		}
		ep, eOK := li.OffsetToPos(max(tok.Span().Start, tok.Span().End-1))
		if eOK {
			prevEndLine = ep.Line
		} else {
			prevEndLine = tokLine
		}
		updateDepth(i, tok)
	}

	if curPos.Line > prevEndLine && parenDepth == 0 && brackDepth == 0 && braceDepth == 0 && angleDepth == 0 {
		if !isStatementContinuationStarter(stmtToks, startIdx, len(stmtToks)-1) {
			return nil
		}
	}
	return stmtToks[startIdx:]
}

func isStatementContinuationStarter(stmtToks []cst.Token, startIdx, idx int) bool {
	tok := stmtToks[idx]
	if tok.Kind() == token.KindSymbol {
		switch tok.Text() {
		case ".", "<", ",", "(", "[", "=":
			return true
		}
		return false
	}
	if tok.Kind() != token.KindIdent {
		return false
	}
	firstTxt := stmtToks[startIdx].Text()
	if idx == startIdx {
		switch tok.Text() {
		case "syntax", "edition", "package", "import", "option",
			"optional", "repeated", "required", "export", "local",
			"message", "enum", "service", "oneof", "extend",
			"extensions", "reserved", "rpc":
			return true
		}
		return false
	}
	switch tok.Text() {
	case "public", "weak", "option":
		return firstTxt == "import"
	case "message", "enum":
		return idx == startIdx+1 && (firstTxt == "export" || firstTxt == "local")
	case "group":
		return idx == startIdx+1 && (firstTxt == "optional" || firstTxt == "repeated" || firstTxt == "required")
	case "returns", "stream":
		return firstTxt == "rpc"
	case "to":
		return firstTxt == "reserved" || firstTxt == "extensions"
	}
	return false
}

func isLineContinuationFollower(tok cst.Token) bool {
	if tok.Kind() == token.KindSymbol {
		switch tok.Text() {
		case "=", "[", "(", ".", ",", ">", "{":
			return true
		}
		return false
	}
	if tok.Kind() == token.KindIdent {
		return tok.Text() == "returns" || tok.Text() == "to"
	}
	return false
}

// findMatchingAggregateOpenBrace checks whether before[closeIdx] (`}`) closes an
// option aggregate `{ ... }` value preceded by `=`, returning the index of `{`
// when it does and -1 when `}` closes a declaration block (`message`, `enum`, etc.).
func findMatchingAggregateOpenBrace(before []cst.Token, closeIdx int) int {
	depth := 1
	for j := closeIdx - 1; j >= 0; j-- {
		if before[j].Kind() != token.KindSymbol {
			continue
		}
		switch before[j].Text() {
		case "}":
			depth++
		case "{":
			depth--
			if depth == 0 {
				if j > 0 && before[j-1].Kind() == token.KindSymbol && before[j-1].Text() == "=" {
					return j
				}
				return -1
			}
		}
	}
	return -1
}

func enclosingBlockAtOffset(tree *syntax.Tree, offset int) (cst.NodeKind, cst.Node) {
	if tree == nil {
		return cst.KindFile, cst.Node{}
	}
	root := tree.Root()
	bestKind := cst.KindFile
	bestNode := root

	var walk func(n cst.Node, limitEnd int)
	walk = func(n cst.Node, limitEnd int) {
		fs := n.FullSpan()
		if offset < fs.Start {
			return
		}
		effectiveEnd := fs.End
		childBound := limitEnd
		switch n.Kind() {
		case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl, cst.KindEnumDecl, cst.KindServiceDecl, cst.KindExtendDecl, cst.KindMethodDecl:
			lbrace, hasOpen := findChildSymbol(n, "{")
			if hasOpen {
				rbrace, hasClose := findLastChildSymbol(n, "}")
				if !hasClose {
					effectiveEnd = max(effectiveEnd, limitEnd)
					if offset >= lbrace.Span().End && offset <= effectiveEnd {
						bestKind = n.Kind()
						bestNode = n
					}
				} else {
					childBound = rbrace.Span().Start
					if offset >= lbrace.Span().End && offset <= rbrace.Span().Start {
						bestKind = n.Kind()
						bestNode = n
					}
				}
			}
		}
		if offset > effectiveEnd {
			return
		}
		children := slices.Collect(n.ChildNodes())
		for i, ch := range children {
			cLimit := childBound
			if i+1 < len(children) {
				cLimit = children[i+1].FullSpan().Start
			}
			walk(ch, cLimit)
		}
	}
	walk(root, root.FullSpan().End)
	return bestKind, bestNode
}

func typedQualifiedPrefix(toks []cst.Token, offset int) (string, span.Span) {
	if len(toks) == 0 {
		return "", span.Span{Start: offset, End: offset}
	}
	last := toks[len(toks)-1]
	if offset > last.Span().End {
		return "", span.Span{Start: offset, End: offset}
	}

	startIdx := len(toks)
	for i := len(toks) - 1; i >= 0; i-- {
		t := toks[i]
		if t.Kind() == token.KindIdent || (t.Kind() == token.KindSymbol && t.Text() == ".") {
			startIdx = i
			continue
		}
		break
	}
	if startIdx >= len(toks) {
		return "", span.Span{Start: offset, End: offset}
	}
	chain := toks[startIdx:]
	repStart := chain[0].Span().Start
	repEnd := min(chain[len(chain)-1].Span().End, offset)
	var b strings.Builder
	for _, t := range chain {
		sp := t.Span()
		if sp.End <= offset {
			b.WriteString(t.Text())
		} else if sp.Start < offset {
			b.WriteString(t.Text()[:offset-sp.Start])
		}
	}
	return b.String(), span.Span{Start: repStart, End: repEnd}
}

func isPastTypePosition(typeToks []cst.Token, offset int) bool {
	if len(typeToks) == 0 {
		return false
	}
	// Consume a single `[.]ident{.ident}` chain from the front of typeToks.
	i := 0
	if typeToks[i].Kind() == token.KindSymbol && typeToks[i].Text() == "." {
		i++
	}
	for i < len(typeToks) && typeToks[i].Kind() == token.KindIdent {
		i++
		if i < len(typeToks) && typeToks[i].Kind() == token.KindSymbol && typeToks[i].Text() == "." {
			i++
		} else {
			break
		}
	}
	if i == 0 {
		return false
	}
	lastTypeTok := typeToks[i-1]
	// If the chain ends with `.`, the user is STILL typing a qualified type (`acme.v1.`)!
	if lastTypeTok.Kind() == token.KindSymbol && lastTypeTok.Text() == "." {
		return false
	}
	// If offset is still on or attached to `lastTypeTok`, still in type position!
	if offset <= lastTypeTok.Span().End {
		return false
	}
	return true
}

func sortCompletionItems(items []CompletionItem) {
	slices.SortFunc(items, func(a, b CompletionItem) int {
		if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		aUnimp := a.ImportPath != ""
		bUnimp := b.ImportPath != ""
		if aUnimp != bUnimp {
			if !aUnimp {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.Label, b.Label); c != 0 {
			return c
		}
		return cmp.Compare(a.ImportPath, b.ImportPath)
	})
}

// SuggestedImports returns sorted, deduplicated visible .proto import paths
// that would resolve an unresolved type reference, custom option extension
// `(ext)`, or bracketed aggregate extension / `google.protobuf.Any` payload
// `[type.googleapis.com/...]` at byte offset in path. It returns (nil, nil)
// when the reference at offset already resolves or cannot be satisfied by
// adding a `import "<path>";` statement.
func (s *Snapshot) SuggestedImports(path string, offset int) ([]string, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	offset = min(max(0, offset), len(u.src))

	tok, hasTok := cursorTokenAt(u.tree.Root(), offset)
	if !hasTok || tok.Kind() == token.KindEOF {
		return nil, nil
	}

	compRes, _, _ := s.compileFilePartial(path)
	rtDeps, optDeps := computeCSTImportClosures(path, u.tree, s)
	directOptDeps := directOptionImports(u.tree)
	visiblePaths := s.visibleSlice()
	isVisiblePath := func(p string) bool {
		_, ok := slices.BinarySearch(visiblePaths, p)
		return ok
	}

	for anc := range tokAncestorChain(tok) {
		switch anc.Kind() {
		case cst.KindTypeRef:
			tr, _ := syntax.CastTypeRef(anc)
			if _, isSc := tr.Scalar(u.tree.Mode()); isSc {
				return nil, nil
			}
			rawRef := tr.Text()
			if rawRef == "" {
				return nil, nil
			}
			allowEnums := true
			lookupMode := compile.LookupTypes
			enclosingScope := enclosingScopeAtOffset(u.tree, anc.Span().Start)
			if p, pOK := anc.Parent(); pOK {
				switch p.Kind() {
				case cst.KindExtendDecl:
					allowEnums = false
					lookupMode = compile.LookupAll
				case cst.KindMethodType:
					allowEnums = false
					lookupMode = compile.LookupAll
					if svcScope, ok := enclosingServiceScopeAtOffset(u.tree, anc.Span().Start); ok {
						enclosingScope = svcScope
					}
				}
			}
			if compRes != nil && compRes.Symbols() != nil {
				res := compRes.Symbols().Resolve(path, rtDeps, optDeps, rawRef, scopeAnchorFor(enclosingScope, ""), lookupMode, false)
				if res.Status == compile.LookupOK && res.Symbol != nil &&
					(res.Symbol.Kind == compile.SymbolMessage || (allowEnums && res.Symbol.Kind == compile.SymbolEnum)) {
					return nil, nil
				}
			}
			return s.collectMatchingRuntimeTypeImports(path, rawRef, enclosingScope, allowEnums, lookupMode, rtDeps, optDeps, directOptDeps, isVisiblePath, compRes), nil

		case cst.KindOptionNamePart:
			part, _ := syntax.CastOptionNamePart(anc)
			if !part.IsExtension() || part.Text() == "" {
				continue
			}
			var ownerNode cst.Node
			for oAnc := range tokAncestorChain(tok) {
				if oAnc.Kind() == cst.KindOptionDecl || oAnc.Kind() == cst.KindOptionAssign {
					ownerNode = oAnc
					break
				}
			}
			if ownerNode.IsZero() {
				return nil, nil
			}
			optionsMsgFull, oname, anchor, ok := extractOptionOwnerInfo(u.tree, ownerNode, anc.Span().Start)
			if !ok {
				return nil, nil
			}
			targetExtendee := s.resolveExtendeeBeforeOptionPart(path, u.tree, anchor, optionsMsgFull, oname, part.Node().Span(), compRes)
			if targetExtendee == "" {
				return nil, nil
			}
			if s.resolveOptionExtension(path, u.tree, anchor, nil, targetExtendee, part.Text(), false, compRes) != nil {
				return nil, nil
			}
			anchorScope := firstScopeFromAnchor(anchor)
			return s.collectMatchingExtensionImports(path, part.Text(), anchorScope, targetExtendee, rtDeps, optDeps, isVisiblePath, compRes), nil

		case cst.KindMessageFieldName:
			fname, _ := syntax.CastMessageFieldName(anc)
			if !fname.IsBracketed() {
				continue
			}
			curMD := s.resolveEnclosingAggregateDescriptor(path, u.tree, anc, compRes)
			if curMD == nil {
				return nil, nil
			}
			urlPrefix, fullType := fname.SplitBracketed()
			if urlPrefix != "" {
				if curMD.FullName() != "google.protobuf.Any" ||
					(urlPrefix != "type.googleapis.com/" && urlPrefix != "type.googleprod.com/") {
					return nil, nil
				}
				cleanType := strings.TrimPrefix(fullType, ".")
				if cleanType == "" {
					return nil, nil
				}
				if compRes != nil && compRes.Symbols() != nil {
					res := compRes.Symbols().Resolve(path, rtDeps, optDeps, "."+cleanType, "", compile.LookupAll, false)
					if res.Status == compile.LookupOK && res.Symbol != nil && res.Symbol.Kind == compile.SymbolMessage {
						return nil, nil
					}
				}
				return s.collectMatchingRuntimeTypeImports(path, "."+cleanType, "", false, compile.LookupAll, rtDeps, optDeps, directOptDeps, isVisiblePath, compRes), nil
			}
			if fullType == "" {
				return nil, nil
			}
			if s.resolveOptionExtension(path, u.tree, curMD.FullName(), curMD, curMD.FullName(), fullType, false, compRes) != nil {
				return nil, nil
			}
			cands := s.collectMatchingExtensionImports(path, fullType, curMD.FullName().Parent(), curMD.FullName(), rtDeps, optDeps, isVisiblePath, compRes)
			if descriptor.IsMessageSetDescriptor(curMD) {
				if compRes != nil && compRes.Symbols() != nil {
					res := compRes.Symbols().Resolve(path, rtDeps, optDeps, fullType, curMD.FullName(), compile.LookupAll, false)
					if res.Status == compile.LookupOK && res.Symbol != nil && res.Symbol.Kind == compile.SymbolMessage {
						if isMessageSetExtensionMessage(s.findMessageDescriptor(res.Symbol.FullName, compRes), curMD.FullName()) {
							return nil, nil
						}
					}
				}
				cands = append(cands, s.collectMatchingMessageSetImports(path, fullType, curMD.FullName().Parent(), curMD.FullName(), rtDeps, optDeps, directOptDeps, isVisiblePath, compRes)...)
				slices.Sort(cands)
				cands = slices.Compact(cands)
			}
			return cands, nil
		}
	}
	return nil, nil
}

func (s *Snapshot) resolveExtendeeBeforeOptionPart(
	filePath string,
	tree *syntax.Tree,
	anchor protoreflect.FullName,
	optionsMsgFull protoreflect.FullName,
	oname syntax.OptionName,
	targetPartSpan span.Span,
	compRes *compile.Result,
) protoreflect.FullName {
	curMsg := s.findMessageDescriptor(optionsMsgFull, compRes)
	curMsgFull := optionsMsgFull
	atRoot := true
	for p := range oname.Parts() {
		if p.Node().Span() == targetPartSpan {
			return curMsgFull
		}
		rawPart := p.Text()
		if rawPart == "" {
			return ""
		}
		if p.IsExtension() {
			if !atRoot && curMsg == nil {
				return ""
			}
			extFD := s.resolveOptionExtension(filePath, tree, anchor, curMsg, curMsgFull, rawPart, true, compRes)
			if extFD == nil || extFD.Message() == nil || extFD.Cardinality() == protoreflect.Repeated {
				return ""
			}
			curMsg = extFD.Message()
			curMsgFull = curMsg.FullName()
			atRoot = false
		} else {
			if atRoot && rawPart == "features" {
				curMsgFull = "google.protobuf.FeatureSet"
				curMsg = s.findMessageDescriptor(curMsgFull, compRes)
				atRoot = false
				continue
			}
			if curMsg == nil {
				return ""
			}
			fd := curMsg.Fields().ByName(protoreflect.Name(rawPart))
			if fd == nil {
				fd = curMsg.Fields().ByTextName(rawPart)
			}
			if fd == nil || fd.Message() == nil || fd.Cardinality() == protoreflect.Repeated {
				return ""
			}
			curMsg = fd.Message()
			curMsgFull = curMsg.FullName()
			atRoot = false
		}
	}
	return ""
}

func (s *Snapshot) resolveEnclosingAggregateDescriptor(
	filePath string,
	tree *syntax.Tree,
	fnameNode cst.Node,
	compRes *compile.Result,
) protoreflect.MessageDescriptor {
	var mlChain []syntax.MessageLiteral
	var ownerNode cst.Node
	for cur, ok := fnameNode.Parent(); ok; cur, ok = cur.Parent() {
		if cur.Kind() == cst.KindMessageLiteral {
			ml, _ := syntax.CastMessageLiteral(cur)
			mlChain = append(mlChain, ml)
		} else if cur.Kind() == cst.KindOptionDecl || cur.Kind() == cst.KindOptionAssign {
			ownerNode = cur
			break
		}
	}
	if len(mlChain) == 0 || ownerNode.IsZero() {
		return nil
	}
	slices.Reverse(mlChain)
	optionsMsgFull, oname, anchor, hasOpt := extractOptionOwnerInfo(tree, ownerNode, fnameNode.Span().Start)
	if !hasOpt {
		return nil
	}
	leafFD := s.resolveOptionNameDescriptor(filePath, tree, anchor, optionsMsgFull, oname, true, compRes)
	if leafFD == nil || leafFD.Message() == nil {
		return nil
	}
	curMD := leafFD.Message()
	for i := 0; i < len(mlChain)-1; i++ {
		nextSpan := mlChain[i+1].Node().Span()
		var stepped protoreflect.MessageDescriptor
		for mf := range mlChain[i].Fields() {
			fsp := mf.Node().Span()
			if nextSpan.Start >= fsp.Start && nextSpan.End <= fsp.End {
				fn, hasName := mf.Name()
				_, subMD, _ := s.resolveAggregateFieldTarget(filePath, tree, curMD, fn, hasName, compRes)
				stepped = subMD
				break
			}
		}
		if stepped == nil {
			return nil
		}
		curMD = stepped
	}
	return curMD
}

func willResolveInScope(
	symFull protoreflect.FullName,
	enclosingScope protoreflect.FullName,
	rawRef string,
	lookupMode compile.ResolveMode,
	compRes *compile.Result,
	callerFile string,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	allowOpt bool,
) bool {
	if rawRef == "" || symFull == "" {
		return false
	}
	var syms *compile.SymbolTable
	if compRes != nil {
		syms = compRes.Symbols()
	}
	if syms != nil {
		if occupied := syms.Resolve(callerFile, rtDeps, optDeps, "."+string(symFull), "", compile.LookupAll, allowOpt); occupied.Status == compile.LookupOK {
			return false
		}
	}
	if strings.HasPrefix(rawRef, ".") {
		trimmed := rawRef[1:]
		if trimmed != string(symFull) {
			return false
		}
		if syms != nil {
			if firstSeg, _, hasRest := strings.Cut(trimmed, "."); hasRest {
				if resFirst := syms.Resolve(callerFile, rtDeps, optDeps, "."+firstSeg, "", compile.LookupAll, allowOpt); resFirst.Status == compile.LookupOK && resFirst.Symbol != nil && !resFirst.Symbol.Kind.IsPackage() {
					return false
				}
			}
		}
		return true
	}
	firstSeg, _, hasRest := strings.Cut(rawRef, ".")
	for cur := enclosingScope; ; cur = cur.Parent() {
		if joinScope(cur, rawRef) == symFull {
			if hasRest && syms != nil {
				firstFull := joinScope(cur, firstSeg)
				if resFirst := syms.Resolve(callerFile, rtDeps, optDeps, "."+string(firstFull), "", compile.LookupAll, allowOpt); resFirst.Status == compile.LookupOK && resFirst.Symbol != nil && !resFirst.Symbol.Kind.IsPackage() {
					return false
				}
			}
			return true
		}
		if cur != "" && syms != nil {
			probe := joinScope(cur, firstSeg)
			if resProbe := syms.Resolve(callerFile, rtDeps, optDeps, "."+string(probe), "", compile.LookupAll, allowOpt); resProbe.Status == compile.LookupOK && resProbe.Symbol != nil {
				k := resProbe.Symbol.Kind
				if (hasRest && k.IsAggregate()) || (!hasRest && (lookupMode == compile.LookupAll || k.IsType())) {
					return false
				}
			}
		}
		if cur == "" {
			break
		}
	}
	return false
}

func (s *Snapshot) collectMatchingRuntimeTypeImports(
	callerFile string,
	rawRef string,
	enclosingScope protoreflect.FullName,
	allowEnums bool,
	lookupMode compile.ResolveMode,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	directOptDeps map[string]bool,
	isVisiblePath func(string) bool,
	compRes *compile.Result,
) []string {
	var out []string
	checkDesc := func(d protoreflect.Descriptor, defFile string) {
		switch x := d.(type) {
		case protoreflect.MessageDescriptor:
			if x.IsMapEntry() {
				return
			}
			if dm, ok := x.(*descriptor.Message); ok && dm.EffectiveVisibility() == descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
				return
			}
		case protoreflect.EnumDescriptor:
			if !allowEnums {
				return
			}
			if de, ok := x.(*descriptor.Enum); ok && de.EffectiveVisibility() == descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
				return
			}
		default:
			return
		}
		if willResolveInScope(d.FullName(), enclosingScope, rawRef, lookupMode, compRes, callerFile, rtDeps, optDeps, false) {
			out = append(out, defFile)
		}
	}
	var walkMsg func(md protoreflect.MessageDescriptor, defFile string)
	walkMsg = func(md protoreflect.MessageDescriptor, defFile string) {
		checkDesc(md, defFile)
		enums := md.Enums()
		for i := range enums.Len() {
			checkDesc(enums.Get(i), defFile)
		}
		nested := md.Messages()
		for i := range nested.Len() {
			walkMsg(nested.Get(i), defFile)
		}
	}
	walkFile := func(fd protoreflect.FileDescriptor) {
		if fd == nil {
			return
		}
		p := fd.Path()
		if p == callerFile || rtDeps[p] || directOptDeps[p] {
			return
		}
		enums := fd.Enums()
		for i := range enums.Len() {
			checkDesc(enums.Get(i), p)
		}
		msgs := fd.Messages()
		for i := range msgs.Len() {
			walkMsg(msgs.Get(i), p)
		}
	}

	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if isVisiblePath(fd.Path()) {
				walkFile(fd)
			}
		}
	}
	for _, wsPath := range s.files {
		if wsPath == callerFile || rtDeps[wsPath] || directOptDeps[wsPath] {
			continue
		}
		decls, depTree, err := s.fileDeclarations(wsPath)
		if err != nil {
			continue
		}
		for _, d := range decls {
			if d.kind != compile.SymbolMessage && (!allowEnums || d.kind != compile.SymbolEnum) {
				continue
			}
			if d.kind == compile.SymbolMessage && d.node.Kind() != cst.KindMessageDecl {
				continue
			}
			if !isCSTCrossFileVisible(d.node, depTree) {
				continue
			}
			if willResolveInScope(d.fullName, enclosingScope, rawRef, lookupMode, compRes, callerFile, rtDeps, optDeps, false) {
				out = append(out, wsPath)
			}
		}
	}
	if s.ws != nil {
		for _, fd := range s.readOnlyExtensionFiles() {
			if s.Exists(fd.Path()) {
				walkFile(fd)
			}
		}
		for _, roU := range s.ws.readOnlyUnits() {
			if roU.path == callerFile || rtDeps[roU.path] || directOptDeps[roU.path] || !s.Exists(roU.path) {
				continue
			}
			for _, d := range roU.declarations() {
				if d.kind != compile.SymbolMessage && (!allowEnums || d.kind != compile.SymbolEnum) {
					continue
				}
				if d.kind == compile.SymbolMessage && d.node.Kind() != cst.KindMessageDecl {
					continue
				}
				if !isCSTCrossFileVisible(d.node, roU.tree) {
					continue
				}
				if willResolveInScope(d.fullName, enclosingScope, rawRef, lookupMode, compRes, callerFile, rtDeps, optDeps, false) {
					out = append(out, roU.path)
				}
			}
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		walkFile(fd)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (s *Snapshot) collectMatchingMessageSetImports(
	callerFile string,
	rawRef string,
	anchorScope protoreflect.FullName,
	targetSet protoreflect.FullName,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	directOptDeps map[string]bool,
	isVisiblePath func(string) bool,
	compRes *compile.Result,
) []string {
	var out []string
	var walkMsg func(md protoreflect.MessageDescriptor, defFile string)
	walkMsg = func(md protoreflect.MessageDescriptor, defFile string) {
		if !md.IsMapEntry() {
			visible := true
			if dm, ok := md.(*descriptor.Message); ok && dm.EffectiveVisibility() == descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
				visible = false
			}
			if visible && isMessageSetExtensionMessage(md, targetSet) &&
				willResolveInScope(md.FullName(), anchorScope, rawRef, compile.LookupAll, compRes, callerFile, rtDeps, optDeps, false) {
				out = append(out, defFile)
			}
		}
		nested := md.Messages()
		for i := range nested.Len() {
			walkMsg(nested.Get(i), defFile)
		}
	}
	walkFile := func(fd protoreflect.FileDescriptor) {
		if fd == nil {
			return
		}
		p := fd.Path()
		if p == callerFile || rtDeps[p] || directOptDeps[p] {
			return
		}
		msgs := fd.Messages()
		for i := range msgs.Len() {
			walkMsg(msgs.Get(i), p)
		}
	}
	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if isVisiblePath(fd.Path()) {
				walkFile(fd)
			}
		}
	}
	if s.ws != nil {
		for _, fd := range s.readOnlyExtensionFiles() {
			if s.Exists(fd.Path()) {
				walkFile(fd)
			}
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		walkFile(fd)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (s *Snapshot) collectMatchingExtensionImports(
	callerFile string,
	rawExt string,
	anchorScope protoreflect.FullName,
	extendeeFull protoreflect.FullName,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	isVisiblePath func(string) bool,
	compRes *compile.Result,
) []string {
	var out []string
	checkExt := func(xd protoreflect.FieldDescriptor, defFile string) {
		if xd == nil || xd.ContainingMessage() == nil || xd.ContainingMessage().FullName() != extendeeFull {
			return
		}
		if defFile == callerFile || rtDeps[defFile] || optDeps[defFile] {
			return
		}
		if !isCrossFileVisibleExtension(xd, defFile, callerFile) {
			return
		}
		if willResolveInScope(xd.FullName(), anchorScope, rawExt, compile.LookupAll, compRes, callerFile, rtDeps, optDeps, true) {
			out = append(out, defFile)
		}
	}
	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if isVisiblePath(fd.Path()) {
				collectFileExtensions(fd, checkExt)
			}
		}
	}
	if s.ws != nil {
		for _, fd := range s.readOnlyExtensionFiles() {
			if s.Exists(fd.Path()) {
				collectFileExtensions(fd, checkExt)
			}
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		collectFileExtensions(fd, checkExt)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
