package workspace

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/compile"
	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func detectOptionContext(
	ctx cursorContext,
) (optionsMsgFull protoreflect.FullName, inBrackets bool, optTokens []cst.Token, ok bool) {
	stmtToks := ctx.stmtToks
	// Case A: Unclosed `[` compact options list in the current statement.
	brackDepth := 0
	lastOpenIdx := -1
	braceDepth := 0
	for i, tok := range stmtToks {
		if tok.Kind() == token.KindSymbol {
			switch tok.Text() {
			case "{", "<":
				if brackDepth > 0 {
					braceDepth++
				}
			case "}", ">":
				if braceDepth > 0 {
					braceDepth--
				}
			case "[":
				if braceDepth == 0 {
					if brackDepth == 0 {
						lastOpenIdx = i
					}
					brackDepth++
				}
			case "]":
				if braceDepth == 0 && brackDepth > 0 {
					brackDepth--
					if brackDepth == 0 {
						lastOpenIdx = -1
					}
				}
			}
		}
	}
	if brackDepth == 1 && braceDepth == 0 && lastOpenIdx >= 0 {
		target, okCarrier := compactOptionTargetMessage(ctx, stmtToks[:lastOpenIdx])
		if !okCarrier {
			return "", false, nil, false
		}
		// Slice after the last top-level `,` inside `[...`.
		entryToks := stmtToks[lastOpenIdx+1:]
		parenDepth := 0
		innerBrace := 0
		innerBrack := 0
		for i := len(entryToks) - 1; i >= 0; i-- {
			t := entryToks[i]
			if t.Kind() == token.KindSymbol {
				switch t.Text() {
				case ")":
					parenDepth++
				case "(":
					if parenDepth > 0 {
						parenDepth--
					}
				case "}", ">":
					innerBrace++
				case "{", "<":
					if innerBrace > 0 {
						innerBrace--
					}
				case "]":
					innerBrack++
				case "[":
					if innerBrack > 0 {
						innerBrack--
					}
				case ",":
					if parenDepth == 0 && innerBrace == 0 && innerBrack == 0 {
						entryToks = entryToks[i+1:]
						i = -1
					}
				}
			}
		}
		return target, true, entryToks, true
	}

	// Case B: `option ...` statement once the leading `option` keyword is completed in an option-bearing block.
	if len(ctx.completedToks) > 0 && ctx.completedToks[0].Kind() == token.KindIdent && ctx.completedToks[0].Text() == "option" {
		target, hasOptBlock := blockOptionsMessageName(ctx.blockKind)
		if !hasOptBlock {
			return "", false, nil, false
		}
		return target, false, stmtToks[1:], true
	}
	return "", false, nil, false
}

func compactOptionTargetMessage(ctx cursorContext, stmtPrefix []cst.Token) (protoreflect.FullName, bool) {
	// If an earlier broken line left an unclosed `(`, isolate the tokens after the
	// last unmatched `(` so a subsequent declaration line (`string id = 1 [(];`) recovers.
	var openParens []int
	for i, t := range stmtPrefix {
		if t.Kind() == token.KindSymbol {
			switch t.Text() {
			case "(":
				openParens = append(openParens, i)
			case ")":
				if len(openParens) > 0 {
					openParens = openParens[:len(openParens)-1]
				}
			}
		}
	}
	if len(openParens) > 0 {
		stmtPrefix = stmtPrefix[openParens[len(openParens)-1]+1:]
	}

	switch ctx.blockKind {
	case cst.KindEnumDecl:
		if len(stmtPrefix) >= 2 &&
			stmtPrefix[0].Kind() == token.KindIdent &&
			stmtPrefix[0].Text() != "option" &&
			stmtPrefix[0].Text() != "reserved" &&
			stmtPrefix[1].Kind() == token.KindSymbol &&
			stmtPrefix[1].Text() == "=" {
			return "google.protobuf.EnumValueOptions", true
		}
		return "", false

	case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl, cst.KindExtendDecl:
		if (ctx.blockKind == cst.KindMessageDecl || ctx.blockKind == cst.KindGroupDecl) &&
			len(stmtPrefix) >= 2 && stmtPrefix[0].Kind() == token.KindIdent && stmtPrefix[0].Text() == "extensions" {
			return "google.protobuf.ExtensionRangeOptions", true
		}
		eqIdx := -1
		for i, t := range stmtPrefix {
			if t.Kind() == token.KindSymbol && t.Text() == "=" {
				eqIdx = i
				break
			}
		}
		var mode syntax.SyntaxMode
		if ctx.tree != nil {
			mode = ctx.tree.Mode()
		}
		if eqIdx >= 2 && isValidFieldAssignmentLHS(stmtPrefix[:eqIdx], ctx.blockKind, mode) {
			return "google.protobuf.FieldOptions", true
		}
		return "", false

	default:
		return "", false
	}
}

func blockOptionsMessageName(blockKind cst.NodeKind) (protoreflect.FullName, bool) {
	switch blockKind {
	case cst.KindFile:
		return "google.protobuf.FileOptions", true
	case cst.KindMessageDecl, cst.KindGroupDecl:
		return "google.protobuf.MessageOptions", true
	case cst.KindOneofDecl:
		return "google.protobuf.OneofOptions", true
	case cst.KindEnumDecl:
		return "google.protobuf.EnumOptions", true
	case cst.KindServiceDecl:
		return "google.protobuf.ServiceOptions", true
	case cst.KindMethodDecl:
		return "google.protobuf.MethodOptions", true
	default:
		return "", false
	}
}

func (s *Snapshot) completeOptionContext(
	filePath string,
	tree *syntax.Tree,
	cont cursorContainment,
	offset int,
	optionsMsgFull protoreflect.FullName,
	inBrackets bool,
	optToks []cst.Token,
	compRes *compile.Result,
) []CompletionItem {
	eqIdx := -1
	for i, t := range optToks {
		if t.Kind() == token.KindSymbol && t.Text() == "=" {
			eqIdx = i
			break
		}
	}
	if eqIdx >= 0 {
		lhs := optToks[:eqIdx]
		rhs := optToks[eqIdx+1:]
		return s.completeOptionValue(filePath, tree, cont, offset, optionsMsgFull, lhs, rhs, compRes)
	}

	_, anchor := optionLookupScopeAndAnchor(cont, optionsMsgFull)
	curMsg := s.lookupOptionsMessageDescriptorForFile(filePath, tree, optionsMsgFull, compRes)
	curMsgFull := optionsMsgFull
	atRoot := true
	inFeatureSet := false

	i := 0
	for i < len(optToks) {
		t := optToks[i]
		if t.Kind() == token.KindSymbol && t.Text() == "(" {
			closeIdx := -1
			for j := i + 1; j < len(optToks); j++ {
				if optToks[j].Kind() == token.KindSymbol && optToks[j].Text() == ")" {
					closeIdx = j
					break
				}
			}
			if closeIdx < 0 {
				// Cursor sits inside an unclosed `(<ext>` segment at the current step.
				afterParen := optToks[i+1:]
				prefix, repSpan, ok := parenthesizedOptionReplaceSpan(tree, t, afterParen, offset)
				if !ok {
					return nil
				}
				var out []CompletionItem
				if atRoot && i == 0 && len(afterParen) == 0 {
					out = append(out, s.completeRootOptionFields(filePath, tree, optionsMsgFull, inBrackets, prefix, repSpan, compRes)...)
				}
				if curMsgFull != "" {
					out = append(out, s.completeCustomOptionExtensions(filePath, tree, anchor, curMsgFull, prefix, repSpan, true, "", nil, compRes)...)
				}
				sortCompletionItems(out)
				return out
			}
			if closeIdx+1 < len(optToks) && optToks[closeIdx+1].Kind() == token.KindSymbol && optToks[closeIdx+1].Text() == "." {
				extRaw, okExt := formatValidParenExtensionChain(optToks[i+1 : closeIdx])
				if !okExt {
					return nil
				}
				extFD := s.resolveParenthesizedOptionPart(filePath, tree, anchor, curMsg, curMsgFull, extRaw, true, compRes)
				if extFD == nil || extFD.Message() == nil || extFD.Cardinality() == protoreflect.Repeated {
					return nil
				}
				curMsg = extFD.Message()
				curMsgFull = curMsg.FullName()
				inFeatureSet = curMsgFull == "google.protobuf.FeatureSet"
				atRoot = false
				i = closeIdx + 2
				continue
			}
			// Closed `(...)` without a trailing `.` or `=`: nothing to complete at this token.
			return nil
		}

		if t.Kind() == token.KindIdent && i+1 < len(optToks) && optToks[i+1].Kind() == token.KindSymbol && optToks[i+1].Text() == "." {
			stepName := t.Text()
			if atRoot && stepName == "features" {
				curMsgFull = "google.protobuf.FeatureSet"
				curMsg = s.lookupOptionsMessageDescriptorForFile(filePath, tree, curMsgFull, compRes)
				inFeatureSet = true
				atRoot = false
				i += 2
				continue
			}
			if curMsg == nil {
				return nil
			}
			fd := curMsg.Fields().ByName(protoreflect.Name(stepName))
			if fd == nil {
				fd = curMsg.Fields().ByTextName(stepName)
			}
			if fd == nil || fd.Message() == nil || fd.Cardinality() == protoreflect.Repeated {
				return nil
			}
			curMsg = fd.Message()
			curMsgFull = curMsg.FullName()
			inFeatureSet = curMsgFull == "google.protobuf.FeatureSet"
			atRoot = false
			i += 2
			continue
		}
		break
	}

	remToks := optToks[i:]
	var prefix string
	var repSpan span.Span
	var ok bool
	if len(remToks) == 0 && tree != nil {
		if tokAt, okAt := tree.Root().TokenAtOffset(offset); okAt &&
			tokAt.Kind() == token.KindSymbol && tokAt.Text() == "(" && tokAt.Span().Start == offset {
			prefix, repSpan, ok = parenthesizedOptionReplaceSpan(tree, tokAt, nil, offset)
		} else {
			prefix, repSpan, ok = parseQualifiedPrefixSlot(tree, remToks, offset)
		}
	} else {
		prefix, repSpan, ok = parseQualifiedPrefixSlot(tree, remToks, offset)
	}
	if !ok {
		return nil
	}
	var out []CompletionItem

	if inFeatureSet {
		for _, cf := range coreFeatureFields() {
			if strings.HasPrefix(cf.name, prefix) {
				out = append(out, CompletionItem{
					Label:       cf.name,
					InsertText:  cf.name,
					Kind:        CompletionFeature,
					Detail:      "google.protobuf.FeatureSet",
					ReplaceSpan: repSpan,
				})
			}
		}
		out = append(out, s.completeCustomOptionExtensions(filePath, tree, anchor, "google.protobuf.FeatureSet", prefix, repSpan, true, "", nil, compRes)...)
		sortCompletionItems(out)
		return out
	}

	if atRoot {
		out = append(out, s.completeRootOptionFields(filePath, tree, optionsMsgFull, inBrackets, prefix, repSpan, compRes)...)
		out = append(out, s.completeCustomOptionExtensions(filePath, tree, anchor, optionsMsgFull, prefix, repSpan, true, "", nil, compRes)...)
		sortCompletionItems(out)
		return out
	}

	if curMsg == nil {
		return nil
	}
	itemKind := CompletionOption
	if optionsMsgFull == "google.protobuf.FileOptions" || curMsgFull == "google.protobuf.FeatureSet" {
		// Check if we arrived here via a `features.(ext).` chain!
		if len(optToks) >= 2 && optToks[0].Text() == "features" && optToks[1].Text() == "." {
			itemKind = CompletionFeature
		}
	}
	fields := curMsg.Fields()
	for idx := range fields.Len() {
		fd := fields.Get(idx)
		nm := fd.TextName()
		if !strings.HasPrefix(nm, prefix) {
			continue
		}
		out = append(out, CompletionItem{
			Label:         nm,
			InsertText:    nm,
			Kind:          itemKind,
			Detail:        formatFieldTypeSignature(fd),
			Documentation: s.descriptorDoc(fd, compile.SymbolField),
			Deprecated:    isDescriptorDeprecated(fd),
			ReplaceSpan:   repSpan,
		})
	}
	if curMsg.ExtensionRanges().Len() > 0 {
		out = append(out, s.completeCustomOptionExtensions(filePath, tree, anchor, curMsgFull, prefix, repSpan, true, "", nil, compRes)...)
	}
	sortCompletionItems(out)
	return out
}

func (s *Snapshot) completeRootOptionFields(
	filePath string,
	tree *syntax.Tree,
	optionsMsgFull protoreflect.FullName,
	inBrackets bool,
	prefix string,
	repSpan span.Span,
	compRes *compile.Result,
) []CompletionItem {
	var out []CompletionItem
	if inBrackets && optionsMsgFull == "google.protobuf.FieldOptions" {
		for _, pseudo := range []string{"default", "json_name"} {
			if strings.HasPrefix(pseudo, prefix) {
				out = append(out, CompletionItem{
					Label:       pseudo,
					InsertText:  pseudo,
					Kind:        CompletionOption,
					Detail:      "built-in field option",
					ReplaceSpan: repSpan,
				})
			}
		}
	}
	if md := s.lookupOptionsMessageDescriptorForFile(filePath, tree, optionsMsgFull, compRes); md != nil {
		fields := md.Fields()
		for i := range fields.Len() {
			fd := fields.Get(i)
			name := string(fd.Name())
			if name == "uninterpreted_option" || !strings.HasPrefix(name, prefix) {
				continue
			}
			kind := CompletionOption
			if name == "features" {
				kind = CompletionFeature
			}
			out = append(out, CompletionItem{
				Label:         name,
				InsertText:    name,
				Kind:          kind,
				Detail:        string(optionsMsgFull),
				Documentation: s.descriptorDoc(fd, compile.SymbolField),
				Deprecated:    isDescriptorDeprecated(fd),
				ReplaceSpan:   repSpan,
			})
		}
	}
	return out
}

func (s *Snapshot) completeOptionValue(
	filePath string,
	tree *syntax.Tree,
	cont cursorContainment,
	offset int,
	optionsMsgFull protoreflect.FullName,
	lhs []cst.Token,
	rhs []cst.Token,
	compRes *compile.Result,
) []CompletionItem {
	prefix, repSpan, ok := parseQualifiedPrefixSlot(tree, rhs, offset)
	if !ok {
		return nil
	}

	// Fast path for `features.<core_field> = <cursor>` so edition feature values
	// complete even on standalone or broken buffers.
	if len(lhs) == 3 && lhs[0].Text() == "features" && lhs[1].Text() == "." {
		featName := lhs[2].Text()
		for _, cf := range coreFeatureFields() {
			if cf.name == featName {
				var out []CompletionItem
				for _, val := range cf.values {
					if strings.HasPrefix(val, prefix) {
						out = append(out, CompletionItem{
							Label:       val,
							InsertText:  val,
							Kind:        CompletionEnumValue,
							Detail:      "feature value",
							ReplaceSpan: repSpan,
						})
					}
				}
				return out
			}
		}
	}

	_, anchor := optionLookupScopeAndAnchor(cont, optionsMsgFull)
	curMsg := s.lookupOptionsMessageDescriptorForFile(filePath, tree, optionsMsgFull, compRes)
	curMsgFull := optionsMsgFull
	var leafFD protoreflect.FieldDescriptor
	isFeatureChain := len(lhs) >= 2 && lhs[0].Text() == "features" && lhs[1].Text() == "."
	atRoot := true
	expectStep := true

	for i := 0; i < len(lhs); i++ {
		t := lhs[i]
		if !expectStep {
			if t.Kind() == token.KindSymbol && t.Text() == "." {
				expectStep = true
				continue
			}
			leafFD = nil
			break
		}
		if t.Kind() == token.KindSymbol && t.Text() == "(" {
			if !atRoot && curMsg == nil {
				leafFD = nil
				break
			}
			closeIdx := -1
			for j := i + 1; j < len(lhs); j++ {
				if lhs[j].Kind() == token.KindSymbol && lhs[j].Text() == ")" {
					closeIdx = j
					break
				}
			}
			if closeIdx < 0 {
				leafFD = nil
				break
			}
			extRaw, okExt := formatValidParenExtensionChain(lhs[i+1 : closeIdx])
			if !okExt {
				leafFD = nil
				break
			}
			extFD := s.resolveParenthesizedOptionPart(filePath, tree, anchor, curMsg, curMsgFull, extRaw, true, compRes)
			leafFD = extFD
			atRoot = false
			expectStep = false
			i = closeIdx
			if extFD != nil && extFD.Message() != nil && extFD.Cardinality() != protoreflect.Repeated {
				curMsg = extFD.Message()
				curMsgFull = curMsg.FullName()
			} else {
				curMsg = nil
				curMsgFull = ""
			}
			continue
		}
		if t.Kind() != token.KindIdent {
			leafFD = nil
			break
		}
		if atRoot && t.Text() == "features" && (curMsg == nil || curMsg.Fields().ByName("features") == nil) {
			leafFD = nil
			atRoot = false
			expectStep = false
			curMsgFull = "google.protobuf.FeatureSet"
			curMsg = s.lookupOptionsMessageDescriptorForFile(filePath, tree, curMsgFull, compRes)
			continue
		}
		if curMsg == nil {
			leafFD = nil
			break
		}
		fd := curMsg.Fields().ByName(protoreflect.Name(t.Text()))
		if fd == nil {
			fd = curMsg.Fields().ByTextName(t.Text())
		}
		leafFD = fd
		atRoot = false
		expectStep = false
		if fd != nil && fd.Message() != nil && fd.Cardinality() != protoreflect.Repeated {
			curMsg = fd.Message()
			curMsgFull = curMsg.FullName()
		} else {
			curMsg = nil
			curMsgFull = ""
		}
	}
	if expectStep {
		leafFD = nil
	}

	if leafFD == nil {
		return nil
	}
	return s.completeScalarOrMessageOptionValue(leafFD, prefix, repSpan, false, isFeatureChain)
}

func (s *Snapshot) completeScalarOrMessageOptionValue(
	fd protoreflect.FieldDescriptor,
	prefix string,
	repSpan span.Span,
	inAggregate bool,
	skipUnknownSentinel bool,
) []CompletionItem {
	if fd == nil {
		return nil
	}
	var out []CompletionItem
	switch fd.Kind() {
	case protoreflect.BoolKind:
		for _, bVal := range []string{"true", "false"} {
			if strings.HasPrefix(bVal, prefix) {
				out = append(out, CompletionItem{
					Label:       bVal,
					InsertText:  bVal,
					Kind:        CompletionKeyword,
					KeywordRole: KeywordBoolLiteral,
					Detail:      "bool",
					ReplaceSpan: repSpan,
				})
			}
		}
	case protoreflect.EnumKind:
		if ed := fd.Enum(); ed != nil {
			isGPBFeatureEnum := skipUnknownSentinel || (ed.ParentFile() != nil && ed.ParentFile().Package() == "google.protobuf" && strings.HasPrefix(string(ed.FullName()), "google.protobuf.FeatureSet."))
			vals := ed.Values()
			for i := range vals.Len() {
				ev := vals.Get(i)
				nm := string(ev.Name())
				if isGPBFeatureEnum && strings.HasSuffix(nm, "_UNKNOWN") {
					continue
				}
				if strings.HasPrefix(nm, prefix) {
					out = append(out, CompletionItem{
						Label:         nm,
						InsertText:    nm,
						Kind:          CompletionEnumValue,
						Detail:        string(ed.FullName()),
						Documentation: s.descriptorDoc(ev, compile.SymbolEnumValue),
						Deprecated:    isDescriptorDeprecated(ev),
						ReplaceSpan:   repSpan,
					})
				}
			}
		}
	case protoreflect.MessageKind, protoreflect.GroupKind:
		if prefix == "" {
			msgName := "message"
			if fd.Message() != nil {
				msgName = string(fd.Message().FullName())
			}
			if inAggregate && fd.IsList() && !fd.IsMap() {
				out = append(out, CompletionItem{
					Label:       "[{}]",
					InsertText:  "[{}]",
					Kind:        CompletionOption,
					Detail:      "repeated " + msgName,
					ReplaceSpan: repSpan,
				})
			}
			out = append(out, CompletionItem{
				Label:       "{}",
				InsertText:  "{}",
				Kind:        CompletionOption,
				Detail:      msgName,
				ReplaceSpan: repSpan,
			})
		}
	}
	sortCompletionItems(out)
	return out
}

// completeOptionAggregateContext handles completions when offset lies inside an
// option's `{ ... }` (or nested `< ... >` / `[...]`) textformat aggregate literal.
func (s *Snapshot) completeOptionAggregateContext(
	filePath string,
	u *parsedUnit,
	offset int,
	compRes *compile.Result,
) ([]CompletionItem, bool) {
	items, ok := s.completeAggregateAtOffset(filePath, u, offset, true, compRes)
	if ok {
		sortCompletionItems(items)
	}
	return items, ok
}

func (s *Snapshot) completeAggregateAtOffset(
	filePath string,
	u *parsedUnit,
	offset int,
	allowReparse bool,
	compRes *compile.Result,
) ([]CompletionItem, bool) {
	if u == nil || u.tree == nil {
		return nil, false
	}
	layout := u.cursorLayout()
	activeTree := layout.treeAtOffset(offset)
	if activeTree == nil {
		return nil, false
	}
	outerML, ownerNode, outerEnd, ok := findEnclosingOuterMessageLiteral(activeTree.Root(), len(u.src), offset)
	if !ok {
		return nil, false
	}

	optionsMsgFull, oname, anchor, hasOpt := extractOptionOwnerInfo(layout, ownerNode, offset)
	if !hasOpt {
		return nil, true
	}
	leafFD := s.resolveOptionNameDescriptor(filePath, u.tree, anchor, optionsMsgFull, oname, true, compRes)
	if leafFD == nil || leafFD.Message() == nil {
		return nil, true
	}
	// Note: inside `{ ... }` of a map field (`map<K, V>`), `leafFD.Message()` is the
	// synthetic MapEntry message (`key`, `value`), which completes naturally!
	items := s.completeInsideMessageLiteral(filePath, u, activeTree, outerML, leafFD.Message(), outerEnd, offset, allowReparse, compRes)
	return items, true
}

func findEnclosingOuterMessageLiteral(root cst.Node, srcLen int, offset int) (syntax.MessageLiteral, cst.Node, int, bool) {
	var foundML syntax.MessageLiteral
	var foundOwner cst.Node
	var foundEnd int
	var ok bool

	var walk func(n cst.Node)
	walk = func(n cst.Node) {
		if ok {
			return
		}
		if n.Kind() == cst.KindOptionDecl || n.Kind() == cst.KindOptionAssign {
			for ch := range n.ChildNodes() {
				if ch.Kind() == cst.KindMessageLiteral {
					ml, _ := syntax.CastMessageLiteral(ch)
					openTok, hasOpen := ml.OpenDelimiter()
					if !hasOpen || offset < openTok.Span().End {
						continue
					}
					end := srcLen
					if closeTok, hasClose := ml.CloseDelimiter(); hasClose {
						end = closeTok.Span().Start
					}
					if offset <= end {
						foundML = ml
						foundOwner = n
						foundEnd = end
						ok = true
						return
					}
				}
			}
		}
		for ch := range n.ChildNodes() {
			walk(ch)
			if ok {
				return
			}
		}
	}
	walk(root)
	return foundML, foundOwner, foundEnd, ok
}

func extractOptionOwnerInfo(layout cursorTreeLayout, ownerNode cst.Node, offset int) (protoreflect.FullName, syntax.OptionName, protoreflect.FullName, bool) {
	switch ownerNode.Kind() {
	case cst.KindOptionDecl:
		od, _ := syntax.CastOptionDecl(ownerNode)
		oname, ok := od.Name()
		if !ok {
			return "", syntax.OptionName{}, "", false
		}
		parentKind := cst.KindFile
		if p, pOK := ownerNode.Parent(); pOK {
			parentKind = p.Kind()
		}
		target, hasOptBlock := blockOptionsMessageName(parentKind)
		if !hasOptBlock {
			return "", syntax.OptionName{}, "", false
		}
		_, anchor := optionLookupScopeAndAnchor(resolveCursorContainmentWithLayout(layout, offset), target)
		return target, oname, anchor, true

	case cst.KindOptionAssign:
		oa, _ := syntax.CastOptionAssign(ownerNode)
		oname, ok := oa.Name()
		if !ok {
			return "", syntax.OptionName{}, "", false
		}
		target := protoreflect.FullName("google.protobuf.FieldOptions")
		if co, cOK := ownerNode.Parent(); cOK {
			if decl, dOK := co.Parent(); dOK {
				switch decl.Kind() {
				case cst.KindEnumValueDecl:
					target = "google.protobuf.EnumValueOptions"
				case cst.KindExtensionsDecl:
					target = "google.protobuf.ExtensionRangeOptions"
				}
			}
		}
		_, anchor := optionLookupScopeAndAnchor(resolveCursorContainmentWithLayout(layout, offset), target)
		return target, oname, anchor, true
	}
	return "", syntax.OptionName{}, "", false
}

func (s *Snapshot) resolveOptionNameDescriptor(
	filePath string,
	tree *syntax.Tree,
	anchor protoreflect.FullName,
	optionsMsgFull protoreflect.FullName,
	oname syntax.OptionName,
	allowUnimported bool,
	compRes *compile.Result,
) protoreflect.FieldDescriptor {
	curMsg := s.lookupOptionsMessageDescriptorForFile(filePath, tree, optionsMsgFull, compRes)
	curMsgFull := optionsMsgFull
	var leafFD protoreflect.FieldDescriptor
	atRoot := true

	for part := range oname.Parts() {
		rawPart := part.Text()
		if rawPart == "" {
			return nil
		}
		if part.IsExtension() {
			if !atRoot && curMsg == nil {
				return nil
			}
			extFD := s.resolveParenthesizedOptionPart(filePath, tree, anchor, curMsg, curMsgFull, rawPart, allowUnimported, compRes)
			if extFD == nil {
				return nil
			}
			leafFD = extFD
			atRoot = false
			if extFD.Message() != nil && extFD.Cardinality() != protoreflect.Repeated {
				curMsg = extFD.Message()
				curMsgFull = curMsg.FullName()
			} else {
				curMsg = nil
				curMsgFull = ""
			}
		} else {
			if atRoot && rawPart == "features" && (curMsg == nil || curMsg.Fields().ByName("features") == nil) {
				leafFD = nil
				atRoot = false
				curMsgFull = "google.protobuf.FeatureSet"
				curMsg = s.lookupOptionsMessageDescriptorForFile(filePath, tree, curMsgFull, compRes)
				continue
			}
			if curMsg == nil {
				return nil
			}
			fd := curMsg.Fields().ByName(protoreflect.Name(rawPart))
			if fd == nil {
				fd = curMsg.Fields().ByTextName(rawPart)
			}
			if fd == nil {
				return nil
			}
			leafFD = fd
			atRoot = false
			if fd.Message() != nil && fd.Cardinality() != protoreflect.Repeated {
				curMsg = fd.Message()
				curMsgFull = curMsg.FullName()
			} else {
				curMsg = nil
				curMsgFull = ""
			}
		}
	}
	return leafFD
}

func (s *Snapshot) completeInsideMessageLiteral(
	filePath string,
	u *parsedUnit,
	activeTree *syntax.Tree,
	curML syntax.MessageLiteral,
	curMD protoreflect.MessageDescriptor,
	innerEnd int,
	offset int,
	allowReparse bool,
	compRes *compile.Result,
) []CompletionItem {
	if curMD == nil {
		return nil
	}
	if activeTree == nil {
		activeTree = u.tree
	}

	childNodes := slices.Collect(curML.Node().ChildNodes())
	for idx, ch := range childNodes {
		nextStart := innerEnd
		hasNextChild := false
		for j := idx + 1; j < len(childNodes); j++ {
			k := childNodes[j].Kind()
			if k == cst.KindMessageField || k == cst.KindMessageFieldName || k == cst.KindError {
				nextStart = childNodes[j].Span().Start
				hasNextChild = true
				break
			}
		}

		// Handle an unclosed or invalid `[<cursor>` key recovered directly under KindMessageLiteral.
		if ch.Kind() == cst.KindMessageFieldName {
			fname, _ := syntax.CastMessageFieldName(ch)
			if lb, hasLB := fname.LBrack(); hasLB {
				rb, hasRB := fname.RBrack()
				cleanRB := isCleanBracketedFieldName(fname, lb, rb, hasRB)
				bEnd := unclosedBracketKeyEnd(activeTree, lb, nextStart, offset)
				if cleanRB {
					bEnd = rb.Span().Start
				}
				if offset >= lb.Span().Start && offset <= bEnd {
					sibML := curML
					if !cleanRB && allowReparse {
						if reML, _, ok := reparseMessageLiteralWithoutSpan(u, curML, span.Span{Start: lb.Span().Start, End: bEnd}); ok {
							sibML = reML
						}
					}
					appendColon := bracketKeyNeedsColon(activeTree, lb, rb, cleanRB, bEnd, false, false)
					return s.completeBracketedAggregateKey(filePath, u, activeTree, sibML, curMD, cst.Node{}, fname, lb, rb, cleanRB, bEnd, appendColon, offset, compRes)
				}
				if !cleanRB && allowReparse && offset > bEnd && offset <= innerEnd {
					if _, reUnit, ok := reparseMessageLiteralWithoutSpan(u, curML, span.Span{Start: lb.Span().Start, End: bEnd}); ok {
						items, _ := s.completeAggregateAtOffset(filePath, reUnit, offset, false, compRes)
						return items
					}
				}
			}
			continue
		}

		if ch.Kind() == cst.KindError {
			errSpan := ch.Span()
			if offset < errSpan.Start {
				break
			}
			errEnd := errSpan.End
			if nodeHasUnclosedDelimiter(ch) {
				errEnd = max(errEnd, nextStart)
			}
			if offset <= errEnd {
				return nil
			}
			// Past the recovered error node: allow fresh field-key completion only after a
			// field separator/closing brace or on a subsequent line.
			if lastSep, hasSep := findLastChildSymbol(ch, ","); hasSep && lastSep.Span().End == errSpan.End {
				continue
			}
			if lastSemi, hasSemi := findLastChildSymbol(ch, ";"); hasSemi && lastSemi.Span().End == errSpan.End {
				continue
			}
			if lastBrace, hasBrace := findLastChildSymbol(ch, "}"); hasBrace && lastBrace.Span().End == errSpan.End {
				continue
			}
			if errSpan.End <= offset && offset <= len(u.src) && bytes.IndexByte(u.src[errSpan.End:offset], '\n') >= 0 {
				continue
			}
			return nil
		}

		if ch.Kind() != cst.KindMessageField {
			continue
		}
		mf, _ := syntax.CastMessageField(ch)
		fSpan := mf.Node().Span()
		if offset < fSpan.Start {
			break
		}
		if sep, hasSep := mf.Separator(); hasSep && offset >= sep.Span().End {
			continue
		}

		fname, hasName := mf.Name()
		colon, hasColon := mf.Colon()
		valEl, hasVal := mf.ValueElement()

		if hasName {
			if fname.IsBracketed() {
				if lb, hasLB := fname.LBrack(); hasLB {
					rb, hasRB := fname.RBrack()
					cleanRB := isCleanBracketedFieldName(fname, lb, rb, hasRB)
					bEnd := unclosedBracketKeyEnd(activeTree, lb, nextStart, offset)
					if cleanRB {
						bEnd = rb.Span().Start
					}
					if offset >= lb.Span().Start && offset <= bEnd {
						sibML := curML
						activeNode := mf.Node()
						if !cleanRB && allowReparse {
							if reML, _, ok := reparseMessageLiteralWithoutSpan(u, curML, span.Span{Start: lb.Span().Start, End: bEnd}); ok {
								sibML = reML
								activeNode = cst.Node{}
							}
						}
						appendColon := bracketKeyNeedsColon(activeTree, lb, rb, cleanRB, bEnd, hasColon, hasVal)
						return s.completeBracketedAggregateKey(filePath, u, activeTree, sibML, curMD, activeNode, fname, lb, rb, cleanRB, bEnd, appendColon, offset, compRes)
					}
					if !cleanRB && allowReparse && offset > bEnd && offset <= innerEnd {
						if _, reUnit, ok := reparseMessageLiteralWithoutSpan(u, curML, span.Span{Start: lb.Span().Start, End: bEnd}); ok {
							items, _ := s.completeAggregateAtOffset(filePath, reUnit, offset, false, compRes)
							return items
						}
					}
				}
			} else if idTok, hasID := fname.IdentToken(); hasID {
				if offset >= idTok.Span().Start && offset <= idTok.Span().End {
					typedPrefix := idTok.Text()[:offset-idTok.Span().Start]
					return s.completeMessageLiteralFieldKeys(filePath, u.tree, curML, curMD, mf.Node(), typedPrefix, idTok.Span(), !hasColon && !hasVal, compRes)
				}
			}
		}

		if hasColon && offset < colon.Span().End {
			return nil
		}

		fd, subMD, isDirectMsg := s.resolveAggregateFieldTarget(filePath, u.tree, curMD, fname, hasName, compRes)

		if hasVal {
			if hasColon && offset >= colon.Span().End && offset < valEl.Span().Start {
				return s.completeAggregateFieldValue(fd, subMD, isDirectMsg, "", span.Span{Start: offset, End: offset}, false)
			}

			if nd, isNode := valEl.AsNode(); isNode {
				switch nd.Kind() {
				case cst.KindMessageLiteral:
					subML, _ := syntax.CastMessageLiteral(nd)
					subOpen, hasSubOpen := subML.OpenDelimiter()
					subClose, hasSubClose := subML.CloseDelimiter()
					subEnd := nextStart
					if hasSubClose {
						subEnd = subClose.Span().Start
					}
					if hasSubOpen && offset >= subOpen.Span().End && offset <= subEnd {
						if subMD == nil {
							return nil
						}
						return s.completeInsideMessageLiteral(filePath, u, activeTree, subML, subMD, subEnd, offset, allowReparse, compRes)
					}
					if hasSubClose && offset >= subClose.Span().End {
						continue
					}
					return nil

				case cst.KindArrayLiteral:
					arr, _ := syntax.CastArrayLiteral(nd)
					lb, hasLB := arr.LBrack()
					rb, hasRB := arr.RBrack()
					arrEnd := nextStart
					if hasRB {
						arrEnd = rb.Span().Start
					}
					if hasLB && offset >= lb.Span().End && offset <= arrEnd {
						return s.completeInsideArrayLiteral(filePath, u, activeTree, arr, fd, subMD, arrEnd, offset, allowReparse, compRes)
					}
					if hasRB && offset >= rb.Span().End {
						continue
					}
					return nil

				default:
					if offset > nd.Span().End {
						continue
					}
					return nil
				}
			}

			if tok, isTok := valEl.AsToken(); isTok {
				if tok.Kind() == token.KindIdent {
					if offset >= tok.Span().Start && offset <= tok.Span().End {
						prefix := tok.Text()[:offset-tok.Span().Start]
						return s.completeAggregateFieldValue(fd, subMD, isDirectMsg, prefix, tok.Span(), false)
					}
					if offset < tok.Span().Start {
						return nil
					}
					continue
				}
				if offset > tok.Span().End {
					continue
				}
				return nil
			}
		}

		if hasNextChild && offset >= nextStart {
			continue
		}

		if hasColon && offset >= colon.Span().End {
			return s.completeAggregateFieldValue(fd, subMD, isDirectMsg, "", span.Span{Start: offset, End: offset}, false)
		}
		if !hasColon && hasName && offset > fname.Node().Span().End {
			// Colon-less message field (`covering <cursor>` or `[type.googleapis.com/...] <cursor>`):
			// only message/group fields or expanded Any/MessageSet entries are valid without `:`.
			if isDirectMsg || (fd != nil && (fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind)) {
				return s.completeAggregateFieldValue(fd, subMD, isDirectMsg, "", span.Span{Start: offset, End: offset}, false)
			}
			// If cursor is on a subsequent line after an incomplete bare key, treat as fresh key position!
			if bytes.IndexByte(u.src[fname.Node().Span().End:offset], '\n') >= 0 {
				continue
			}
			return nil
		}
	}

	return s.completeMessageLiteralFieldKeys(filePath, u.tree, curML, curMD, cst.Node{}, "", span.Span{Start: offset, End: offset}, true, compRes)
}

func formatValidParenExtensionChain(toks []cst.Token) (string, bool) {
	if len(toks) == 0 {
		return "", false
	}
	expectIdent := true
	var b strings.Builder
	for i, t := range toks {
		if i == 0 && t.Kind() == token.KindSymbol && t.Text() == "." {
			b.WriteByte('.')
			continue
		}
		if expectIdent {
			if t.Kind() != token.KindIdent {
				return "", false
			}
			b.WriteString(t.Text())
			expectIdent = false
		} else {
			if t.Kind() != token.KindSymbol || t.Text() != "." {
				return "", false
			}
			b.WriteByte('.')
			expectIdent = true
		}
	}
	if expectIdent {
		return "", false
	}
	return b.String(), true
}

func isBracketKeyByte(b byte) bool {
	return token.IsIdentContinue(b) || b == '.' || b == '/' || b == '-' || b == '~' || b == '%'
}

func bracketKeyPrefixLen(s string) int {
	for i := 0; i < len(s); i++ {
		if !isBracketKeyByte(s[i]) {
			return i
		}
	}
	return len(s)
}

func isValidBracketKeyToken(tok cst.Token) bool {
	if tok.Kind() == token.KindIdent {
		return true
	}
	if tok.Kind() == token.KindURLChars {
		txt := tok.Text()
		return len(txt) > 0 && bracketKeyPrefixLen(txt) == len(txt)
	}
	return tok.Kind() == token.KindSymbol && (tok.Text() == "." || tok.Text() == "/")
}

func hasBracketSegmentBoundaryJoiner(prevText, curText string) bool {
	return strings.HasSuffix(prevText, ".") ||
		strings.HasSuffix(prevText, "/") ||
		strings.HasPrefix(curText, ".") ||
		strings.HasPrefix(curText, "/")
}

func bracketKeyNeedsColon(tree *syntax.Tree, lb, rb cst.Token, cleanRB bool, bEnd int, hasColon, hasVal bool) bool {
	if !cleanRB {
		if tree != nil {
			li := tree.LineIndex()
			if lbPos, okPos := li.OffsetToPos(lb.Span().Start); okPos {
				for tok := range tree.Root().Tokens() {
					if tok.Kind() == token.KindEOF {
						break
					}
					sp := tok.Span()
					if sp.End <= bEnd {
						continue
					}
					if tp, pOK := li.OffsetToPos(max(sp.Start, bEnd)); pOK && tp.Line == lbPos.Line {
						if sp.Start < bEnd {
							// `bEnd` split inside a `KindURLChars` token at `tok.Text()[bEnd-sp.Start]`.
							ch := tok.Text()[bEnd-sp.Start]
							return ch != ':' && ch != '{' && ch != '<'
						}
						if tok.Kind() == token.KindSymbol {
							switch tok.Text() {
							case ":", "{", "<":
								return false
							}
						}
					}
					break
				}
			}
		}
		return true
	}
	if hasColon || hasVal {
		return false
	}
	if tree != nil {
		if nextTok, ok := nextTokenAfter(tree.Root(), rb); ok && nextTok.Kind() == token.KindSymbol {
			switch nextTok.Text() {
			case ":", "{", "<", "[":
				return false
			}
		}
	}
	return true
}

func isCleanBracketedFieldName(fname syntax.MessageFieldName, lb, rb cst.Token, hasRB bool) bool {
	if !hasRB || rb.Span().Start < lb.Span().End {
		return false
	}
	for ch := range fname.Node().ChildNodes() {
		if ch.Kind() == cst.KindError {
			return false
		}
	}
	prevText := ""
	for tok := range fname.Node().Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		sp := tok.Span()
		if sp.End <= lb.Span().End || sp.Start >= rb.Span().Start {
			continue
		}
		if !isValidBracketKeyToken(tok) {
			return false
		}
		curText := tok.Text()
		if prevText != "" && !hasBracketSegmentBoundaryJoiner(prevText, curText) {
			return false
		}
		prevText = curText
	}
	return true
}

func unclosedBracketKeyEnd(tree *syntax.Tree, lb cst.Token, limit int, offset int) int {
	lbEnd := lb.Span().End
	if tree == nil {
		return lbEnd
	}
	li := tree.LineIndex()
	lbPos, hasPos := li.OffsetToPos(lb.Span().Start)
	if !hasPos {
		return lbEnd
	}

	var keySpans []span.Span
	firstKeyText := ""
	var nextByteAfterKey byte
	hasNextAfterKey := false
	prevText := ""
	stopLimit := limit

	for tok := range tree.Root().Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		sp := tok.Span()
		if sp.End <= lbEnd {
			continue
		}
		if sp.Start >= limit {
			break
		}
		tp, pOK := li.OffsetToPos(sp.Start)
		if !pOK || tp.Line != lbPos.Line {
			break
		}

		txt := tok.Text()
		validLen := 0
		switch tok.Kind() {
		case token.KindIdent:
			validLen = len(txt)
		case token.KindSymbol:
			if txt == "." || txt == "/" {
				validLen = len(txt)
			}
		case token.KindURLChars:
			validLen = bracketKeyPrefixLen(txt)
		}

		if validLen == 0 {
			stopLimit = min(stopLimit, sp.Start)
			if len(txt) > 0 {
				nextByteAfterKey = txt[0]
				hasNextAfterKey = true
			}
			break
		}

		partText := txt[:validLen]
		if prevText != "" && !hasBracketSegmentBoundaryJoiner(prevText, partText) {
			stopLimit = min(stopLimit, sp.Start)
			break
		}
		if len(keySpans) == 0 {
			firstKeyText = partText
		}
		prevText = partText
		keySpans = append(keySpans, span.Span{Start: sp.Start, End: sp.Start + validLen})

		if validLen < len(txt) {
			stopLimit = min(stopLimit, sp.Start+validLen)
			nextByteAfterKey = txt[validLen]
			hasNextAfterKey = true
			break
		}
	}

	sameLineFloor := lbEnd
	if curPos, cOK := li.OffsetToPos(offset); cOK && curPos.Line == lbPos.Line {
		sameLineFloor = max(lbEnd, min(offset, stopLimit))
	}

	if len(keySpans) == 0 {
		return sameLineFloor
	}
	// If horizontal whitespace separated `[` from a bare `ident:` or `ident {` field key on
	// the same line (`[ covering: []`), do not consume `covering` into the unclosed `[` key.
	if len(keySpans) == 1 && keySpans[0].Start > lbEnd &&
		!strings.ContainsAny(firstKeyText, "./-~%") &&
		hasNextAfterKey && (nextByteAfterKey == ':' || nextByteAfterKey == '{' || nextByteAfterKey == '<') {
		if offset <= keySpans[0].Start {
			return sameLineFloor
		}
		return lbEnd
	}
	return max(sameLineFloor, keySpans[len(keySpans)-1].End)
}

func reparseMessageLiteralWithoutSpan(u *parsedUnit, targetML syntax.MessageLiteral, blank span.Span) (syntax.MessageLiteral, *parsedUnit, bool) {
	if u == nil || blank.Start < 0 || blank.End > len(u.src) || blank.End <= blank.Start {
		return syntax.MessageLiteral{}, nil, false
	}
	cloned := bytes.Clone(u.src)
	for i := blank.Start; i < blank.End; i++ {
		if cloned[i] != '\n' {
			cloned[i] = ' '
		}
	}
	reTree := syntax.Parse(cloned, syntax.Options{File: u.path})
	reUnit := &parsedUnit{path: u.path, src: cloned, tree: reTree}
	wantStart := targetML.Node().Span().Start
	searchTree := reUnit.cursorLayout().treeAtOffset(wantStart)
	if searchTree == nil {
		return syntax.MessageLiteral{}, nil, false
	}
	var found syntax.MessageLiteral
	var ok bool
	var walk func(n cst.Node)
	walk = func(n cst.Node) {
		if ok {
			return
		}
		if n.Kind() == cst.KindMessageLiteral && n.Span().Start == wantStart {
			found, _ = syntax.CastMessageLiteral(n)
			ok = true
			return
		}
		for ch := range n.ChildNodes() {
			walk(ch)
			if ok {
				return
			}
		}
	}
	walk(searchTree.Root())
	if !ok {
		return syntax.MessageLiteral{}, nil, false
	}
	return found, reUnit, true
}

func (s *Snapshot) completeInsideArrayLiteral(
	filePath string,
	u *parsedUnit,
	activeTree *syntax.Tree,
	arr syntax.ArrayLiteral,
	fd protoreflect.FieldDescriptor,
	subMD protoreflect.MessageDescriptor,
	arrEnd int,
	offset int,
	allowReparse bool,
	compRes *compile.Result,
) []CompletionItem {
	rawChildren := slices.Collect(arr.Node().Children())
	expectElem := true
	seenOpenBrack := false

	for i, el := range rawChildren {
		if tok, isTok := el.AsToken(); isTok && tok.Kind() == token.KindSymbol {
			if !seenOpenBrack && tok.Text() == "[" {
				seenOpenBrack = true
				continue
			}
			if tok.Text() == "]" && tok.Span().Start >= arrEnd {
				break
			}
			if tok.Text() == "," {
				if offset < tok.Span().End {
					if expectElem {
						return s.completeAggregateElementValue(fd, "", span.Span{Start: offset, End: offset})
					}
					return nil
				}
				expectElem = true
				continue
			}
		}

		elNext := arrEnd
		if i+1 < len(rawChildren) {
			elNext = min(arrEnd, rawChildren[i+1].Span().Start)
		}

		if nd, isNode := el.AsNode(); isNode {
			if nd.Kind() == cst.KindError {
				braceDepth := 0
				brackDepth := 0
				for tok := range nd.Tokens() {
					if tok.Kind() == token.KindEOF {
						break
					}
					tsp := tok.Span()
					if offset < tsp.Start {
						if braceDepth == 0 && brackDepth == 0 && expectElem {
							return s.completeAggregateElementValue(fd, "", span.Span{Start: offset, End: offset})
						}
						return nil
					}
					if offset <= tsp.End {
						if braceDepth == 0 && brackDepth == 0 && expectElem && tok.Kind() == token.KindIdent {
							prefix := tok.Text()[:offset-tsp.Start]
							return s.completeAggregateElementValue(fd, prefix, tsp)
						}
						return nil
					}
					if tok.Kind() == token.KindSymbol {
						switch tok.Text() {
						case "{", "<":
							braceDepth++
						case "}", ">":
							if braceDepth > 0 {
								braceDepth--
							}
						case "[":
							brackDepth++
						case "]":
							if brackDepth > 0 {
								brackDepth--
							}
						case ",":
							if braceDepth == 0 && brackDepth == 0 {
								expectElem = true
								continue
							}
						}
					}
					if braceDepth == 0 && brackDepth == 0 {
						expectElem = false
					}
				}
				continue
			}

			if offset < nd.Span().Start {
				if expectElem {
					return s.completeAggregateElementValue(fd, "", span.Span{Start: offset, End: offset})
				}
				return nil
			}
			if nd.Kind() == cst.KindMessageLiteral {
				subML, _ := syntax.CastMessageLiteral(nd)
				subOpen, hasSubOpen := subML.OpenDelimiter()
				subClose, hasSubClose := subML.CloseDelimiter()
				subEnd := elNext
				if hasSubClose {
					subEnd = subClose.Span().Start
				}
				if hasSubOpen && offset >= subOpen.Span().End && offset <= subEnd {
					if subMD == nil {
						return nil
					}
					return s.completeInsideMessageLiteral(filePath, u, activeTree, subML, subMD, subEnd, offset, allowReparse, compRes)
				}
				if hasSubClose && offset >= subClose.Span().End {
					expectElem = false
					continue
				}
				return nil
			}
			if offset <= nd.Span().End {
				return nil
			}
			expectElem = false
			continue
		}

		if tok, isTok := el.AsToken(); isTok {
			if offset < tok.Span().Start {
				if expectElem {
					return s.completeAggregateElementValue(fd, "", span.Span{Start: offset, End: offset})
				}
				return nil
			}
			if offset <= tok.Span().End {
				if expectElem && tok.Kind() == token.KindIdent {
					prefix := tok.Text()[:offset-tok.Span().Start]
					return s.completeAggregateElementValue(fd, prefix, tok.Span())
				}
				return nil
			}
			expectElem = false
		}
	}

	if !expectElem {
		return nil
	}
	return s.completeAggregateElementValue(fd, "", span.Span{Start: offset, End: offset})
}

func (s *Snapshot) completeAggregateFieldValue(
	fd protoreflect.FieldDescriptor,
	subMD protoreflect.MessageDescriptor,
	isDirectMsg bool,
	prefix string,
	repSpan span.Span,
	skipUnknownSentinel bool,
) []CompletionItem {
	if isDirectMsg {
		if subMD != nil && prefix == "" {
			return []CompletionItem{{
				Label:       "{}",
				InsertText:  "{}",
				Kind:        CompletionOption,
				Detail:      string(subMD.FullName()),
				ReplaceSpan: repSpan,
			}}
		}
		return nil
	}
	return s.completeScalarOrMessageOptionValue(fd, prefix, repSpan, true, skipUnknownSentinel)
}

func (s *Snapshot) completeAggregateElementValue(
	fd protoreflect.FieldDescriptor,
	prefix string,
	repSpan span.Span,
) []CompletionItem {
	if fd == nil {
		return nil
	}
	if fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind {
		if prefix == "" && fd.Message() != nil {
			return []CompletionItem{{
				Label:       "{}",
				InsertText:  "{}",
				Kind:        CompletionOption,
				Detail:      string(fd.Message().FullName()),
				ReplaceSpan: repSpan,
			}}
		}
		return nil
	}
	return s.completeScalarOrMessageOptionValue(fd, prefix, repSpan, false, false)
}

func (s *Snapshot) resolveAggregateFieldTarget(
	filePath string,
	tree *syntax.Tree,
	curMD protoreflect.MessageDescriptor,
	fname syntax.MessageFieldName,
	hasName bool,
	compRes *compile.Result,
) (fd protoreflect.FieldDescriptor, subMD protoreflect.MessageDescriptor, isDirectMsg bool) {
	if !hasName || curMD == nil {
		return nil, nil, false
	}
	if fname.IsBracketed() {
		urlPrefix, fullType := fname.SplitBracketed()
		rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
		if urlPrefix != "" {
			if curMD.FullName() == descriptor.AnyFullName &&
				descriptor.IsStandardAnyTypeURLDomain(urlPrefix) {
				cleanType := strings.TrimPrefix(fullType, ".")
				if cleanType != "" {
					typeFull := protoreflect.FullName(cleanType)
					defFile := ""
					if compRes != nil && compRes.Symbols() != nil {
						res := compRes.Symbols().Resolve(filePath, rtDeps, optDeps, "."+cleanType, "", compile.LookupAll, false)
						if res.Status == compile.LookupOK && res.Symbol != nil {
							if res.Symbol.Kind == compile.SymbolMessage {
								defFile = res.Symbol.File
							} else if rebound, ok := s.findKindInClosure(filePath, res.Symbol.File, typeFull, compile.SymbolMessage, rtDeps, optDeps, false, false, compRes); ok {
								defFile = rebound
							} else {
								return nil, nil, true
							}
						}
					}
					return nil, s.findMessageDescriptorInClosure(defFile, filePath, rtDeps, nil, typeFull, false, compRes), true
				}
			}
			return nil, nil, false
		}
		extFD := s.resolveOptionExtension(filePath, tree, curMD.FullName(), curMD, curMD.FullName(), fullType, true, compRes)
		if extFD != nil {
			return extFD, extFD.Message(), false
		}
		if descriptor.IsMessageSetDescriptor(curMD) && fullType != "" {
			if compRes != nil && compRes.Symbols() != nil {
				res := compRes.Symbols().Resolve(filePath, rtDeps, optDeps, fullType, curMD.FullName(), compile.LookupAll, false)
				if res.Status == compile.LookupOK && res.Symbol != nil {
					defFile := ""
					if res.Symbol.Kind == compile.SymbolMessage {
						defFile = res.Symbol.File
					} else if rebound, ok := s.findKindInClosure(filePath, res.Symbol.File, res.Symbol.FullName, compile.SymbolMessage, rtDeps, optDeps, false, false, compRes); ok {
						defFile = rebound
					}
					if defFile != "" {
						md := s.findMessageDescriptorInClosure(defFile, filePath, rtDeps, nil, res.Symbol.FullName, false, compRes)
						if msXD, ok := findMessageSetExtension(md, curMD.FullName()); ok {
							return msXD, md, false
						}
					}
					return nil, nil, false
				}
				if res.Status == compile.LookupShadowedAggregate {
					return nil, nil, false
				}
			}
			cleanMsg := strings.TrimPrefix(fullType, ".")
			if cleanMsg != "" {
				var cands []protoreflect.FullName
				if strings.HasPrefix(fullType, ".") {
					cands = []protoreflect.FullName{protoreflect.FullName(cleanMsg)}
				} else {
					for cur := curMD.FullName().Parent(); cur != ""; cur = cur.Parent() {
						cands = append(cands, cur.Append(protoreflect.Name(cleanMsg)))
					}
					cands = append(cands, protoreflect.FullName(cleanMsg))
				}
				for _, cand := range cands {
					md := s.findMessageDescriptorInClosure("", filePath, rtDeps, nil, cand, false, compRes)
					if msXD, ok := findMessageSetExtension(md, curMD.FullName()); ok {
						return msXD, md, false
					}
				}
			}
		}
		return nil, nil, false
	}

	idTok, hasID := fname.IdentToken()
	if !hasID {
		return nil, nil, false
	}
	rawName := idTok.Text()
	f := curMD.Fields().ByName(protoreflect.Name(rawName))
	if f == nil {
		f = curMD.Fields().ByTextName(rawName)
	}
	if f == nil {
		return nil, nil, false
	}
	return f, f.Message(), false
}

type aggregateSiblingUsage struct {
	usedSingular    map[protoreflect.Name]bool
	usedOneof       map[int]bool
	usedSingularExt map[protoreflect.FullName]bool
	hasAnyExpanded  bool
	hasAnyRawFields bool
}

func (s *Snapshot) collectAggregateSiblingUsage(
	filePath string,
	tree *syntax.Tree,
	curML syntax.MessageLiteral,
	curMD protoreflect.MessageDescriptor,
	activeFieldNode cst.Node,
	compRes *compile.Result,
) aggregateSiblingUsage {
	usage := aggregateSiblingUsage{
		usedSingular:    make(map[protoreflect.Name]bool),
		usedOneof:       make(map[int]bool),
		usedSingularExt: make(map[protoreflect.FullName]bool),
	}
	if curMD == nil {
		return usage
	}
	isAny := curMD.FullName() == "google.protobuf.Any"
	for mf := range curML.Fields() {
		if !activeFieldNode.IsZero() && mf.Node().Span() == activeFieldNode.Span() {
			continue
		}
		fname, ok := mf.Name()
		if !ok {
			continue
		}
		if fname.IsBracketed() {
			urlPrefix, fullType := fname.SplitBracketed()
			if urlPrefix != "" {
				if isAny {
					usage.hasAnyExpanded = true
				}
				continue
			}
			if fullType != "" {
				extFD, _, _ := s.resolveAggregateFieldTarget(filePath, tree, curMD, fname, true, compRes)
				if extFD != nil && !extFD.IsList() && !extFD.IsMap() {
					usage.usedSingularExt[extFD.FullName()] = true
				}
			}
			continue
		}
		idTok, ok := fname.IdentToken()
		if !ok {
			continue
		}
		existing := curMD.Fields().ByName(protoreflect.Name(idTok.Text()))
		if existing == nil {
			existing = curMD.Fields().ByTextName(idTok.Text())
		}
		if existing == nil {
			continue
		}
		if !existing.IsList() && !existing.IsMap() {
			usage.usedSingular[existing.Name()] = true
		}
		if od := existing.ContainingOneof(); od != nil && !od.IsSynthetic() {
			usage.usedOneof[od.Index()] = true
		}
		if isAny && (existing.Name() == "type_url" || existing.Name() == "value") {
			usage.hasAnyRawFields = true
		}
	}
	return usage
}

func (s *Snapshot) completeMessageLiteralFieldKeys(
	filePath string,
	tree *syntax.Tree,
	curML syntax.MessageLiteral,
	curMD protoreflect.MessageDescriptor,
	activeFieldNode cst.Node,
	typedPrefix string,
	repSpan span.Span,
	appendColon bool,
	compRes *compile.Result,
) []CompletionItem {
	usage := s.collectAggregateSiblingUsage(filePath, tree, curML, curMD, activeFieldNode, compRes)
	isAny := curMD.FullName() == "google.protobuf.Any"

	var out []CompletionItem
	fields := curMD.Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		if isAny && usage.hasAnyExpanded && (fd.Name() == "type_url" || fd.Name() == "value") {
			continue
		}
		if usage.usedSingular[fd.Name()] {
			continue
		}
		if od := fd.ContainingOneof(); od != nil && !od.IsSynthetic() && usage.usedOneof[od.Index()] {
			continue
		}
		nm := fd.TextName()
		if !strings.HasPrefix(nm, typedPrefix) {
			continue
		}
		insert := nm
		if appendColon {
			insert = nm + ": "
		}
		out = append(out, CompletionItem{
			Label:         nm,
			InsertText:    insert,
			Kind:          CompletionOption,
			Detail:        formatFieldTypeSignature(fd),
			Documentation: s.descriptorDoc(fd, compile.SymbolField),
			Deprecated:    isDescriptorDeprecated(fd),
			ReplaceSpan:   repSpan,
		})
	}

	if typedPrefix == "" {
		suffix := ""
		if appendColon {
			suffix = ": "
		}
		if isAny && !usage.hasAnyExpanded && !usage.hasAnyRawFields {
			out = append(out, s.completeAnyTypeURLKeys(filePath, tree, "", repSpan, suffix, compRes)...)
		}
		if curMD.ExtensionRanges().Len() > 0 {
			out = append(out, s.completeCustomOptionExtensions(filePath, tree, curMD.FullName(), curMD.FullName(), "", repSpan, false, "["+suffix, usage.usedSingularExt, compRes)...)
		}
	}
	return out
}

func (s *Snapshot) completeBracketedAggregateKey(
	filePath string,
	u *parsedUnit,
	activeTree *syntax.Tree,
	curML syntax.MessageLiteral,
	curMD protoreflect.MessageDescriptor,
	activeFieldNode cst.Node,
	fname syntax.MessageFieldName,
	lb cst.Token,
	rb cst.Token,
	cleanRB bool,
	bEnd int,
	appendColon bool,
	offset int,
	compRes *compile.Result,
) []CompletionItem {
	if activeTree == nil {
		activeTree = u.tree
	}
	repStart := lb.Span().Start
	repEnd := max(max(lb.Span().End, offset), bEnd)
	if cleanRB {
		repEnd = max(repEnd, rb.Span().End)
	}
	var rawBuilder strings.Builder
	if activeTree != nil && offset > lb.Span().End {
		bound := min(bEnd, offset)
		for tok := range activeTree.Root().Tokens() {
			if tok.Kind() == token.KindEOF {
				break
			}
			sp := tok.Span()
			if sp.End <= lb.Span().End {
				continue
			}
			if sp.Start >= bound {
				break
			}
			txt := tok.Text()
			validLen := 0
			switch tok.Kind() {
			case token.KindIdent:
				validLen = len(txt)
			case token.KindSymbol:
				if txt == "." || txt == "/" {
					validLen = len(txt)
				}
			case token.KindURLChars:
				validLen = bracketKeyPrefixLen(txt)
			}
			if validLen == 0 {
				break
			}
			take := min(validLen, bound-sp.Start)
			if take > 0 {
				rawBuilder.WriteString(txt[:take])
			}
			if validLen < len(txt) {
				break
			}
		}
	}
	rawInside := rawBuilder.String()
	_ = fname
	repSpan := span.Span{Start: repStart, End: repEnd}
	if offset == lb.Span().Start {
		return s.completeMessageLiteralFieldKeys(filePath, u.tree, curML, curMD, activeFieldNode, "", repSpan, appendColon, compRes)
	}
	suffix := ""
	if appendColon {
		suffix = ": "
	}

	usage := s.collectAggregateSiblingUsage(filePath, u.tree, curML, curMD, activeFieldNode, compRes)
	var out []CompletionItem
	if curMD.FullName() == "google.protobuf.Any" && !usage.hasAnyExpanded && !usage.hasAnyRawFields {
		out = append(out, s.completeAnyTypeURLKeys(filePath, u.tree, rawInside, repSpan, suffix, compRes)...)
	}
	if curMD.ExtensionRanges().Len() > 0 && !strings.Contains(rawInside, "/") {
		out = append(out, s.completeCustomOptionExtensions(filePath, u.tree, curMD.FullName(), curMD.FullName(), rawInside, repSpan, false, "["+suffix, usage.usedSingularExt, compRes)...)
	}
	return out
}

func (s *Snapshot) completeAnyTypeURLKeys(
	filePath string,
	tree *syntax.Tree,
	rawInsidePrefix string,
	repSpan span.Span,
	afterCloseBrack string,
	compRes *compile.Result,
) []CompletionItem {
	const defaultPrefix = descriptor.AnyTypeURLGoogleAPIs
	urlDomain := defaultPrefix
	typePrefix := rawInsidePrefix
	hasSlash := false
	if slash := strings.LastIndexByte(rawInsidePrefix, '/'); slash >= 0 {
		hasSlash = true
		urlDomain = rawInsidePrefix[:slash+1]
		if !descriptor.IsStandardAnyTypeURLDomain(urlDomain) {
			return nil
		}
		typePrefix = strings.TrimPrefix(rawInsidePrefix[slash+1:], ".")
	} else if rawInsidePrefix != "" && strings.HasPrefix(defaultPrefix, rawInsidePrefix) {
		typePrefix = ""
	}

	matchesAnyMsg := func(full protoreflect.FullName) bool {
		if strings.HasPrefix(string(full), typePrefix) {
			return true
		}
		return !hasSlash && !strings.Contains(typePrefix, ".") && strings.HasPrefix(string(full.Name()), typePrefix)
	}

	rtDeps, _ := computeCSTImportClosures(filePath, tree, s)
	directOptDeps := directOptionImports(tree)
	visiblePaths := s.visibleSlice()
	isVisiblePath := func(p string) bool {
		_, ok := slices.BinarySearch(visiblePaths, p)
		return ok
	}
	allowInternalWKT := hasExplicitProtoMetaPrefix(typePrefix)
	isImported := func(p string) bool { return rtDeps[p] }
	seen := make(map[protoreflect.FullName]bool)
	handledByDesc := make(map[string]map[protoreflect.FullName]bool)
	fileDescByPath := make(map[string]protoreflect.FileDescriptor)
	var out []CompletionItem

	addMsgFile := func(fd protoreflect.FileDescriptor, unimported bool) {
		if fd == nil {
			return
		}
		defFile := fd.Path()
		if unimported && directOptDeps[defFile] {
			return
		}
		if fileDescByPath[defFile] == nil {
			fileDescByPath[defFile] = fd
		}
		claimedInFile := make(map[protoreflect.FullName]bool)
		descriptor.ForEachMessageInFile(fd, func(md protoreflect.MessageDescriptor) bool {
			if !md.IsMapEntry() && !claimedInFile[md.FullName()] {
				claimedInFile[md.FullName()] = true
				markHandledByDescriptor(handledByDesc, defFile, md.FullName())
				if s.isTypeDescriptorVisibleToCaller(filePath, defFile, md, compile.SymbolMessage) &&
					!seen[md.FullName()] && matchesAnyMsg(md.FullName()) {
					seen[md.FullName()] = true
					label := "[" + urlDomain + string(md.FullName()) + "]"
					imp := ""
					detail := "google.protobuf.Any payload"
					if unimported && defFile != filePath {
						imp = defFile
						detail = fmt.Sprintf("google.protobuf.Any payload (import %q)", defFile)
					}
					out = append(out, CompletionItem{
						Label:         label,
						InsertText:    label + afterCloseBrack,
						Kind:          CompletionOption,
						Detail:        detail,
						Documentation: s.descriptorDoc(md, compile.SymbolMessage),
						Deprecated:    isDescriptorDeprecated(md),
						ReplaceSpan:   repSpan,
						ImportPath:    imp,
					})
				}
			}
			return true
		})
	}

	addCSTAnyDecls := func(p string, decls []cstDeclEntry, depTree *syntax.Tree, unimported bool) {
		if p != filePath && fileDescByPath[p] == nil {
			if fd := s.compiledFeaturesDescriptor(p, depTree); fd != nil {
				addMsgFile(fd, unimported)
			}
		}
		claimedInFile := make(map[protoreflect.FullName]bool, len(decls))
		for _, d := range decls {
			if claimedInFile[d.fullName] {
				continue
			}
			claimedInFile[d.fullName] = true
			if handledByDesc[p][d.fullName] {
				continue
			}
			if d.kind != compile.SymbolMessage || d.node.Kind() != cst.KindMessageDecl || seen[d.fullName] {
				continue
			}
			if p != filePath && !isCSTCrossFileVisibleWithDesc(d.node, depTree, fileDescByPath[p]) {
				continue
			}
			if !matchesAnyMsg(d.fullName) {
				continue
			}
			seen[d.fullName] = true
			label := "[" + urlDomain + string(d.fullName) + "]"
			imp := ""
			detail := "google.protobuf.Any payload"
			if unimported && p != filePath {
				imp = p
				detail = fmt.Sprintf("google.protobuf.Any payload (import %q)", p)
			}
			out = append(out, CompletionItem{
				Label:         label,
				InsertText:    label + afterCloseBrack,
				Kind:          CompletionOption,
				Detail:        detail,
				Documentation: extractDeclarationDoc(d.node),
				Deprecated:    d.deprecated,
				ReplaceSpan:   repSpan,
				ImportPath:    imp,
			})
		}
	}

	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if isImported(fd.Path()) {
				addMsgFile(fd, false)
			}
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		if isImported(fd.Path()) {
			addMsgFile(fd, false)
		}
	}
	for _, depPath := range slices.Sorted(maps.Keys(rtDeps)) {
		if decls, depTree, err := s.fileDeclarations(depPath); err == nil {
			addCSTAnyDecls(depPath, decls, depTree, false)
		}
	}
	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			p := fd.Path()
			if !isImported(p) && isVisiblePath(p) && (allowInternalWKT || !isInternalMetadataWKT(p)) {
				addMsgFile(fd, true)
			}
		}
	}
	for _, wsPath := range s.files {
		if isImported(wsPath) || directOptDeps[wsPath] || (!allowInternalWKT && isInternalMetadataWKT(wsPath)) {
			continue
		}
		if decls, depTree, err := s.fileDeclarations(wsPath); err == nil {
			addCSTAnyDecls(wsPath, decls, depTree, true)
		}
	}
	if s.ws != nil {
		for _, fd := range s.readOnlyExtensionFiles() {
			p := fd.Path()
			if !isImported(p) && s.Exists(p) && (allowInternalWKT || !isInternalMetadataWKT(p)) {
				addMsgFile(fd, true)
			}
		}
		for _, roU := range s.ws.readOnlyUnits() {
			if isImported(roU.path) || directOptDeps[roU.path] || !s.Exists(roU.path) || (!allowInternalWKT && isInternalMetadataWKT(roU.path)) {
				continue
			}
			addCSTAnyDecls(roU.path, roU.declarations(), roU.tree, true)
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		p := fd.Path()
		if !isImported(p) && (allowInternalWKT || !isInternalMetadataWKT(p)) {
			addMsgFile(fd, true)
		}
	}
	return out
}

func candidateFullNamesInScope(raw string, anchor, committedUnimported protoreflect.FullName) []protoreflect.FullName {
	if committedUnimported != "" {
		return []protoreflect.FullName{committedUnimported}
	}
	clean := strings.TrimPrefix(raw, ".")
	if strings.HasPrefix(raw, ".") {
		return []protoreflect.FullName{protoreflect.FullName(clean)}
	}
	startScope := descriptor.FirstScopeFromAnchor(anchor)
	var out []protoreflect.FullName
	for cur := startScope; cur != ""; cur = cur.Parent() {
		out = append(out, cur.Append(protoreflect.Name(clean)))
	}
	return append(out, protoreflect.FullName(clean))
}

func (s *Snapshot) resolveParenthesizedOptionPart(
	filePath string,
	tree *syntax.Tree,
	anchor protoreflect.FullName,
	curMsg protoreflect.MessageDescriptor,
	curMsgFull protoreflect.FullName,
	rawPart string,
	allowUnimported bool,
	compRes *compile.Result,
) protoreflect.FieldDescriptor {
	if extFD := s.resolveOptionExtension(filePath, tree, anchor, curMsg, curMsgFull, rawPart, allowUnimported, compRes); extFD != nil {
		return extFD
	}
	if curMsg == nil || rawPart == "" {
		return nil
	}
	rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
	var committedUnimported protoreflect.FullName
	if compRes != nil && compRes.Symbols() != nil {
		res := compRes.Symbols().Resolve(filePath, rtDeps, optDeps, rawPart, anchor, compile.LookupAll, true)
		if res.Status == compile.LookupOK && res.Symbol != nil {
			if res.Symbol.FullName.Parent() == curMsg.FullName() {
				return curMsg.Fields().ByName(res.Symbol.FullName.Name())
			}
			return nil
		}
		if res.Status == compile.LookupShadowedAggregate {
			return nil
		}
		if res.Status == compile.LookupNotImported {
			if !allowUnimported {
				return nil
			}
			if res.ResolvedName != "" && res.Unimported != nil && res.Unimported.FullName == res.ResolvedName {
				committedUnimported = res.ResolvedName
			}
		}
	}
	defFile := descriptorFilePath(curMsg)
	isImported := defFile == "" || defFile == filePath || rtDeps[defFile] || optDeps[defFile]
	if !isImported {
		if !allowUnimported || !s.isTypeDescriptorVisibleToCaller(filePath, defFile, curMsg, compile.SymbolMessage) {
			return nil
		}
	}
	for _, cand := range candidateFullNamesInScope(rawPart, anchor, committedUnimported) {
		if cand.Parent() == curMsg.FullName() {
			if fd := curMsg.Fields().ByName(cand.Name()); fd != nil {
				return fd
			}
		}
	}
	return nil
}

func (s *Snapshot) resolveOptionExtension(
	filePath string,
	tree *syntax.Tree,
	anchor protoreflect.FullName,
	extendeeMD protoreflect.MessageDescriptor,
	extendeeFull protoreflect.FullName,
	rawExt string,
	allowUnimported bool,
	compRes *compile.Result,
) protoreflect.FieldDescriptor {
	if extendeeFull == "" && extendeeMD != nil {
		extendeeFull = extendeeMD.FullName()
	}
	matchesTarget := func(xd protoreflect.FieldDescriptor) bool {
		if xd == nil || !xd.IsExtension() {
			return false
		}
		if extendeeFull != "" && (xd.ContainingMessage() == nil || xd.ContainingMessage().FullName() != extendeeFull) {
			return false
		}
		return true
	}

	rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
	importedOrder := sortedImportedClosurePaths(filePath, rtDeps, optDeps)

	var committedUnimported protoreflect.FullName
	if compRes != nil && compRes.Symbols() != nil {
		res := compRes.Symbols().Resolve(filePath, rtDeps, optDeps, rawExt, anchor, compile.LookupAll, true)
		if res.Status == compile.LookupOK && res.Symbol != nil {
			if fd := s.findExtensionFieldDescriptorInFile(res.Symbol.File, res.Symbol.FullName, compRes); matchesTarget(fd) &&
				fd.FullName() == res.Symbol.FullName {
				return fd
			}
			if filePath != "" && filePath != res.Symbol.File {
				if fd := s.findExtensionFieldDescriptorInFile(filePath, res.Symbol.FullName, compRes); matchesTarget(fd) && fd.FullName() == res.Symbol.FullName {
					return fd
				}
			}
			for _, p := range importedOrder {
				if p == res.Symbol.File {
					continue
				}
				if fd := s.findExtensionFieldDescriptorInFile(p, res.Symbol.FullName, compRes); matchesTarget(fd) &&
					fd.FullName() == res.Symbol.FullName {
					return fd
				}
			}
			return nil
		}
		if res.Status == compile.LookupShadowedAggregate {
			return nil
		}
		if res.Status == compile.LookupNotImported {
			if !allowUnimported {
				return nil
			}
			if res.ResolvedName != "" && res.Unimported != nil && res.Unimported.FullName == res.ResolvedName {
				committedUnimported = res.ResolvedName
			}
		}
	}

	candidateNames := candidateFullNamesInScope(rawExt, anchor, committedUnimported)

	for _, cand := range candidateNames {
		if filePath != "" {
			if selfFD := s.importedFileDescriptorForCompletion(filePath, compRes); selfFD != nil {
				if xd := descriptor.FindExtensionInFile(selfFD, cand); xd != nil && matchesTarget(xd) {
					return xd
				}
			}
		}
		for _, p := range importedOrder {
			if depFD := s.importedFileDescriptorForCompletion(p, compRes); depFD != nil {
				if xd := descriptor.FindExtensionInFile(depFD, cand); xd != nil && matchesTarget(xd) {
					return xd
				}
			}
		}
		if allowUnimported {
			if compRes != nil && compRes.Set() != nil {
				for _, df := range compRes.Set().Files() {
					p := df.Path()
					if p == filePath || rtDeps[p] || optDeps[p] {
						continue
					}
					if xd := descriptor.FindExtensionInFile(df, cand); xd != nil &&
						matchesTarget(xd) && s.isCrossFileVisibleExtension(xd, p, filePath) {
						return xd
					}
				}
			}
			if fd, ok := s.findMatchingFallbackExtension(cand, func(fd protoreflect.FieldDescriptor) bool {
				p := fd.ParentFile().Path()
				return fd.FullName() == cand && matchesTarget(fd) && !rtDeps[p] && !optDeps[p] && p != filePath && s.isCrossFileVisibleExtension(fd, p, filePath)
			}); ok {
				return fd
			}
		}
	}

	if !allowUnimported || s.ws == nil {
		return nil
	}
	for _, roFD := range s.readOnlyExtensionFiles() {
		var found protoreflect.FieldDescriptor
		defFile := roFD.Path()
		descriptor.ForEachExtensionInFile(roFD, func(xd protoreflect.ExtensionDescriptor) bool {
			if !matchesTarget(xd) || !s.isCrossFileVisibleExtension(xd, defFile, filePath) {
				return true
			}
			if slices.Contains(candidateNames, xd.FullName()) {
				found = xd
				return false
			}
			return true
		})
		if found != nil {
			return found
		}
	}
	return nil
}

// completeCustomOptionExtensions collects option/aggregate extensions targeting
// extendeeFull. Already-imported extensions are emitted with ImportPath == "".
// Unimported visible extensions from workspace files, ReadOnlyFiles, WKTs, and
// pre-materialized Descriptors are emitted with ImportPath == definingFile.
//
// When bracketWrapMode starts with "[", candidates are wrapped as `[<name>]`
// (with `bracketWrapMode[1:]` appended to InsertText, e.g. `": "`). Otherwise,
// when wrapParens is true, candidates are wrapped as `(<name>)`.
func (s *Snapshot) completeCustomOptionExtensions(
	filePath string,
	tree *syntax.Tree,
	anchor protoreflect.FullName,
	extendeeFull protoreflect.FullName,
	typedPrefix string,
	repSpan span.Span,
	wrapParens bool,
	bracketWrapMode string,
	excluded map[protoreflect.FullName]bool,
	compRes *compile.Result,
) []CompletionItem {
	scope := descriptor.FirstScopeFromAnchor(anchor)
	isBracketWrap := strings.HasPrefix(bracketWrapMode, "[")
	rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
	visiblePaths := s.visibleSlice()
	isVisiblePath := func(p string) bool {
		_, ok := slices.BinarySearch(visiblePaths, p)
		return ok
	}
	isImported := func(p string) bool { return rtDeps[p] || optDeps[p] }
	seen := make(map[protoreflect.FullName]bool)
	var out []CompletionItem

	addExt := func(xd protoreflect.FieldDescriptor, definingFile string, unimported bool) {
		if xd == nil || xd.ContainingMessage() == nil || xd.ContainingMessage().FullName() != extendeeFull {
			return
		}
		if excluded[xd.FullName()] || seen[xd.FullName()] || (unimported && !s.isCrossFileVisibleExtension(xd, definingFile, filePath)) {
			return
		}
		// Same-file custom FeatureSet extensions cannot be used in the file defining them.
		if extendeeFull == "google.protobuf.FeatureSet" && definingFile == filePath {
			return
		}

		_, isMsgParent := xd.Parent().(protoreflect.MessageDescriptor)
		defPkg := xd.ParentFile().Package()
		msgRel := strings.TrimPrefix(string(xd.FullName()), string(defPkg)+".")
		needsPkgPrefix := isMsgParent && defPkg != "" && definingFile != filePath && !rtDeps[definingFile] &&
			(optDeps[definingFile] || (unimported && tree != nil && tree.Mode().AtLeastEdition2024()))

		forbidExt := func(cand string) bool {
			if cand == "" {
				return true
			}
			if !strings.HasPrefix(cand, ".") && needsPkgPrefix && len(cand) <= len(msgRel) {
				return true
			}
			if !unimported && compRes != nil && compRes.Symbols() != nil {
				syms := compRes.Symbols()
				if len(syms.SymbolsAt(xd.FullName())) > 0 {
					res := syms.Resolve(filePath, rtDeps, optDeps, cand, anchor, compile.LookupAll, true)
					return res.Status != compile.LookupOK || res.Symbol == nil || res.Symbol.FullName != xd.FullName()
				}
			}
			return !willResolveInScope(xd.FullName(), scope, cand, compile.LookupAll, compRes, filePath, rtDeps, optDeps, true)
		}
		qualifyExt := func(cand string) (string, bool) {
			if !forbidExt(cand) {
				return cand, true
			}
			full := string(xd.FullName())
			if !forbidExt(full) {
				return full, true
			}
			if isBracketWrap {
				return "", false
			}
			rooted := "." + full
			if !forbidExt(rooted) {
				return rooted, true
			}
			return "", false
		}

		var candText string
		matched := false
		if strings.HasPrefix(typedPrefix, ".") {
			if isBracketWrap {
				return
			}
			candText = "." + string(xd.FullName())
			matched = strings.HasPrefix(candText, typedPrefix) && !forbidExt(candText)
		} else if isBracketWrap {
			candText = string(xd.FullName())
			if strings.HasPrefix(candText, typedPrefix) {
				matched = true
			} else if typedPrefix != "" {
				relExt := formatRelativeSymbolName(xd.FullName(), scope)
				if strings.HasPrefix(relExt, typedPrefix) {
					candText = relExt
					matched = true
				} else if !strings.Contains(typedPrefix, ".") && strings.HasPrefix(string(xd.Name()), typedPrefix) {
					matched = true
				}
			}
			if matched {
				candText, matched = qualifyExt(candText)
			}
		} else {
			shortLabel := formatRelativeSymbolName(xd.FullName(), scope)
			candText = shortLabel
			if strings.HasPrefix(candText, typedPrefix) {
				matched = true
			} else if strings.HasPrefix(string(xd.FullName()), typedPrefix) {
				candText = string(xd.FullName())
				matched = true
			} else if !strings.Contains(typedPrefix, ".") && strings.HasPrefix(string(xd.Name()), typedPrefix) {
				matched = true
			}
			if matched {
				candText, matched = qualifyExt(candText)
			}
		}
		if !matched {
			return
		}
		seen[xd.FullName()] = true

		label := candText
		insert := candText
		if isBracketWrap {
			label = "[" + candText + "]"
			insert = label + bracketWrapMode[1:]
		} else if wrapParens {
			label = "(" + candText + ")"
			insert = label
		}
		kind := CompletionOption
		if extendeeFull == "google.protobuf.FeatureSet" {
			kind = CompletionFeature
		}
		imp := ""
		detail := fmt.Sprintf("extends %s (%s)", extendeeFull, formatFieldTypeSignature(xd))
		if unimported && definingFile != filePath {
			imp = definingFile
			detail = fmt.Sprintf("extends %s (%s, import %q)", extendeeFull, formatFieldTypeSignature(xd), definingFile)
		}
		out = append(out, CompletionItem{
			Label:         label,
			InsertText:    insert,
			Kind:          kind,
			Detail:        detail,
			Documentation: s.descriptorDoc(xd, compile.SymbolExtension),
			Deprecated:    isDescriptorDeprecated(xd),
			ReplaceSpan:   repSpan,
			ImportPath:    imp,
		})
	}

	scanExts := func(fd protoreflect.FileDescriptor, unimported bool) {
		defFile := fd.Path()
		descriptor.ForEachExtensionInFile(fd, func(xd protoreflect.ExtensionDescriptor) bool {
			addExt(xd, defFile, unimported)
			return true
		})
	}

	// Pass 1: already-imported files in runtime or option import closures.
	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if isImported(fd.Path()) {
				scanExts(fd, false)
			}
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		if isImported(fd.Path()) {
			scanExts(fd, false)
		}
	}

	// Pass 2: unimported visible files across editable workspace files, ReadOnlyFiles,
	// pre-materialized Descriptors, and canonical WKTs (e.g. go_features.proto).
	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if !isImported(fd.Path()) && isVisiblePath(fd.Path()) {
				scanExts(fd, true)
			}
		}
	}
	if s.ws != nil {
		for _, fd := range s.readOnlyExtensionFiles() {
			if !isImported(fd.Path()) && s.Exists(fd.Path()) {
				scanExts(fd, true)
			}
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		if !isImported(fd.Path()) {
			scanExts(fd, true)
		}
	}
	return out
}

func (s *Snapshot) descriptorDoc(d protoreflect.Descriptor, kind compile.SymbolKind) string {
	if d == nil || d.ParentFile() == nil {
		return ""
	}
	defFile := d.ParentFile().Path()
	if wf, ok := wkt.Lookup(defFile); ok && d.ParentFile() == wf {
		return extractSourceLocationDoc(wf.SourceLocations().ByDescriptor(d))
	}
	if u, err := s.parsedUnit(defFile); err == nil && u != nil {
		var wantEnumParent protoreflect.FullName
		if evDesc, isEV := d.(protoreflect.EnumValueDescriptor); isEV {
			wantEnumParent = evDesc.Parent().FullName()
		}
		if entry, ok := u.matchDeclaration(d.FullName(), kind, wantEnumParent, span.Span{}); ok {
			if doc := extractDeclarationDoc(entry.node); doc != "" {
				return doc
			}
		}
	}
	if doc := extractSourceLocationDoc(d.ParentFile().SourceLocations().ByDescriptor(d)); doc != "" {
		return doc
	}
	var enumParent protoreflect.FullName
	if ev, ok := d.(protoreflect.EnumValueDescriptor); ok && ev.Parent() != nil {
		enumParent = ev.Parent().FullName()
	}
	if fbDesc := s.findReflectDescriptor(defFile, d.FullName(), enumParent, kind, nil); fbDesc != nil && fbDesc.ParentFile() != nil {
		return extractSourceLocationDoc(fbDesc.ParentFile().SourceLocations().ByDescriptor(fbDesc))
	}
	return ""
}

func parenthesizedOptionReplaceSpan(
	tree *syntax.Tree,
	openParenTok cst.Token,
	afterParen []cst.Token,
	offset int,
) (string, span.Span, bool) {
	prefix, subSpan, ok := parseQualifiedPrefixSlotWithFollowers(tree, afterParen, offset, true)
	if !ok {
		return "", span.Span{}, false
	}
	repStart := openParenTok.Span().Start
	repEnd := max(openParenTok.Span().End, offset)
	if len(afterParen) > 0 {
		repEnd = max(repEnd, subSpan.End)
	}
	if tree == nil {
		return prefix, span.Span{Start: repStart, End: repEnd}, true
	}

	root := tree.Root()
	li := tree.LineIndex()
	curTok := openParenTok
	allowLeadingDot := true
	expectIdent := true
	if len(afterParen) > 0 {
		curTok = afterParen[len(afterParen)-1]
		allowLeadingDot = false
		expectIdent = curTok.Kind() == token.KindSymbol && curTok.Text() == "."
	}
	anchorPos, hasAnchorPos := li.OffsetToPos(curTok.Span().Start)

	var sameLineExtra []cst.Token
	sameLineActive := hasAnchorPos
	stoppedAtSameLineIdent := false

	for {
		tok, hasNext := nextTokenAfter(root, curTok)
		if !hasNext {
			break
		}
		if tok.Kind() == token.KindSymbol && tok.Text() == ")" {
			// Every token between `(` and `)` forms `[.] ident { . ident } [.]`, so `)`
			// closes this parenthesized option across any whitespace, comments, or newlines.
			return prefix, span.Span{Start: repStart, End: max(repEnd, tok.Span().End)}, true
		}
		onAnchorLine := false
		if sameLineActive {
			if tp, pOK := li.OffsetToPos(tok.Span().Start); pOK && tp.Line == anchorPos.Line {
				onAnchorLine = true
			} else {
				sameLineActive = false
			}
		}
		if tok.Kind() == token.KindSymbol && tok.Text() == "." {
			if !allowLeadingDot && expectIdent {
				break
			}
			allowLeadingDot = false
			expectIdent = true
			curTok = tok
			if onAnchorLine {
				sameLineExtra = append(sameLineExtra, tok)
			}
			continue
		}
		if tok.Kind() == token.KindIdent && expectIdent {
			allowLeadingDot = false
			expectIdent = false
			curTok = tok
			if onAnchorLine {
				sameLineExtra = append(sameLineExtra, tok)
			}
			continue
		}
		if onAnchorLine && tok.Kind() == token.KindIdent {
			stoppedAtSameLineIdent = true
		}
		break
	}

	// Unclosed `(`: include same-line `[.] ident { . ident } [.]` tokens unless cursor
	// sits before a space-separated field starter (`[( |string name = 2; }`).
	if len(sameLineExtra) > 0 {
		isBrokenFieldStarter := len(afterParen) == 0 &&
			len(sameLineExtra) == 1 &&
			sameLineExtra[0].Span().Start > openParenTok.Span().End &&
			stoppedAtSameLineIdent
		if !isBrokenFieldStarter {
			repEnd = max(repEnd, sameLineExtra[len(sameLineExtra)-1].Span().End)
		}
	}
	return prefix, span.Span{Start: repStart, End: repEnd}, true
}
