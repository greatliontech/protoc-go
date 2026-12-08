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
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

func detectOptionContext(
	blockKind cst.NodeKind,
	allBefore []cst.Token,
	stmtToks []cst.Token,
	_ int,
) (optionsMsgFull protoreflect.FullName, inBrackets bool, optTokens []cst.Token, ok bool) {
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
		target := protoreflect.FullName("google.protobuf.FieldOptions")
		if blockKind == cst.KindEnumDecl {
			target = "google.protobuf.EnumValueOptions"
		} else if len(stmtToks) > 0 && stmtToks[0].Text() == "extensions" {
			target = "google.protobuf.ExtensionRangeOptions"
		}
		return target, true, entryToks, true
	}

	// Case B: `option ...` statement.
	if len(stmtToks) > 0 && stmtToks[0].Kind() == token.KindIdent && stmtToks[0].Text() == "option" {
		_ = allBefore
		return blockOptionsMessageName(blockKind), false, stmtToks[1:], true
	}
	return "", false, nil, false
}

func blockOptionsMessageName(blockKind cst.NodeKind) protoreflect.FullName {
	switch blockKind {
	case cst.KindMessageDecl, cst.KindGroupDecl:
		return "google.protobuf.MessageOptions"
	case cst.KindOneofDecl:
		return "google.protobuf.OneofOptions"
	case cst.KindEnumDecl:
		return "google.protobuf.EnumOptions"
	case cst.KindServiceDecl:
		return "google.protobuf.ServiceOptions"
	case cst.KindMethodDecl:
		return "google.protobuf.MethodOptions"
	default:
		return "google.protobuf.FileOptions"
	}
}

func (s *Snapshot) completeOptionContext(
	filePath string,
	tree *syntax.Tree,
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
		return s.completeOptionValue(filePath, tree, offset, optionsMsgFull, lhs, rhs, compRes)
	}

	enclosingScope, anchor := optionLookupScopeAndAnchor(tree, optionsMsgFull, offset)
	curMsg := s.findMessageDescriptor(optionsMsgFull, compRes)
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
				prefix, repSpan := parenthesizedOptionReplaceSpan(tree, t, afterParen, offset)
				var out []CompletionItem
				if atRoot && i == 0 && len(afterParen) == 0 {
					out = append(out, s.completeRootOptionFields(optionsMsgFull, inBrackets, prefix, repSpan, compRes)...)
				}
				if curMsgFull != "" {
					out = append(out, s.completeCustomOptionExtensions(filePath, tree, enclosingScope, curMsgFull, prefix, repSpan, true, "", nil, compRes)...)
				}
				sortCompletionItems(out)
				return out
			}
			if closeIdx+1 < len(optToks) && optToks[closeIdx+1].Kind() == token.KindSymbol && optToks[closeIdx+1].Text() == "." {
				var extRaw strings.Builder
				for _, et := range optToks[i+1 : closeIdx] {
					extRaw.WriteString(et.Text())
				}
				extFD := s.resolveOptionExtension(filePath, tree, anchor, curMsg, curMsgFull, extRaw.String(), true, compRes)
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
				curMsg = s.findMessageDescriptor(curMsgFull, compRes)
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
	prefix, repSpan := typedQualifiedPrefix(remToks, offset)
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
		out = append(out, s.completeCustomOptionExtensions(filePath, tree, enclosingScope, "google.protobuf.FeatureSet", prefix, repSpan, true, "", nil, compRes)...)
		sortCompletionItems(out)
		return out
	}

	if atRoot {
		out = append(out, s.completeRootOptionFields(optionsMsgFull, inBrackets, prefix, repSpan, compRes)...)
		out = append(out, s.completeCustomOptionExtensions(filePath, tree, enclosingScope, optionsMsgFull, prefix, repSpan, true, "", nil, compRes)...)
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
		out = append(out, s.completeCustomOptionExtensions(filePath, tree, enclosingScope, curMsgFull, prefix, repSpan, true, "", nil, compRes)...)
	}
	sortCompletionItems(out)
	return out
}

func (s *Snapshot) completeRootOptionFields(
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
	if md := s.findMessageDescriptor(optionsMsgFull, compRes); md != nil {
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
	offset int,
	optionsMsgFull protoreflect.FullName,
	lhs []cst.Token,
	rhs []cst.Token,
	compRes *compile.Result,
) []CompletionItem {
	prefix, repSpan := typedQualifiedPrefix(rhs, offset)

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

	_, anchor := optionLookupScopeAndAnchor(tree, optionsMsgFull, offset)
	curMsg := s.findMessageDescriptor(optionsMsgFull, compRes)
	curMsgFull := optionsMsgFull
	var leafFD protoreflect.FieldDescriptor
	isFeatureChain := len(lhs) >= 2 && lhs[0].Text() == "features" && lhs[1].Text() == "."
	atRoot := true

	for i := 0; i < len(lhs); i++ {
		t := lhs[i]
		if t.Kind() == token.KindSymbol && t.Text() == "." {
			continue
		}
		if t.Kind() == token.KindSymbol && t.Text() == "(" {
			if !atRoot && curMsg == nil {
				leafFD = nil
				break
			}
			var extBuilder strings.Builder
			i++
			for i < len(lhs) && !(lhs[i].Kind() == token.KindSymbol && lhs[i].Text() == ")") {
				extBuilder.WriteString(lhs[i].Text())
				i++
			}
			extFD := s.resolveOptionExtension(filePath, tree, anchor, curMsg, curMsgFull, extBuilder.String(), true, compRes)
			leafFD = extFD
			atRoot = false
			if extFD != nil && extFD.Message() != nil && extFD.Cardinality() != protoreflect.Repeated {
				curMsg = extFD.Message()
				curMsgFull = curMsg.FullName()
			} else {
				curMsg = nil
				curMsgFull = ""
			}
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
		if fd != nil && fd.Message() != nil && fd.Cardinality() != protoreflect.Repeated {
			curMsg = fd.Message()
			curMsgFull = curMsg.FullName()
		} else {
			curMsg = nil
			curMsgFull = ""
		}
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
	if u == nil || u.tree == nil {
		return nil, false
	}
	outerML, ownerNode, outerEnd, ok := findEnclosingOuterMessageLiteral(u.tree.Root(), len(u.src), offset)
	if !ok {
		return nil, false
	}

	optionsMsgFull, oname, anchor, hasOpt := extractOptionOwnerInfo(u.tree, ownerNode, offset)
	if !hasOpt {
		return nil, true
	}
	leafFD := s.resolveOptionNameDescriptor(filePath, u.tree, anchor, optionsMsgFull, oname, true, compRes)
	if leafFD == nil || leafFD.Message() == nil {
		return nil, true
	}
	// Note: inside `{ ... }` of a map field (`map<K, V>`), `leafFD.Message()` is the
	// synthetic MapEntry message (`key`, `value`), which completes naturally!
	items := s.completeInsideMessageLiteral(filePath, u, outerML, leafFD.Message(), outerEnd, offset, true, compRes)
	sortCompletionItems(items)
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

func extractOptionOwnerInfo(tree *syntax.Tree, ownerNode cst.Node, offset int) (protoreflect.FullName, syntax.OptionName, protoreflect.FullName, bool) {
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
		target := blockOptionsMessageName(parentKind)
		_, anchor := optionLookupScopeAndAnchor(tree, target, offset)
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
		_, anchor := optionLookupScopeAndAnchor(tree, target, offset)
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
	curMsg := s.findMessageDescriptor(optionsMsgFull, compRes)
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
			extFD := s.resolveOptionExtension(filePath, tree, anchor, curMsg, curMsgFull, rawPart, allowUnimported, compRes)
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

	childNodes := slices.Collect(curML.Node().ChildNodes())
	for idx, ch := range childNodes {
		nextStart := innerEnd
		for j := idx + 1; j < len(childNodes); j++ {
			if childNodes[j].Kind() == cst.KindMessageField || childNodes[j].Kind() == cst.KindMessageFieldName {
				nextStart = childNodes[j].Span().Start
				break
			}
		}

		// Handle an unclosed `[<cursor>` key recovered directly under KindMessageLiteral.
		if ch.Kind() == cst.KindMessageFieldName {
			fname, _ := syntax.CastMessageFieldName(ch)
			if lb, hasLB := fname.LBrack(); hasLB {
				rb, hasRB := fname.RBrack()
				cleanRB := isCleanBracketedFieldName(fname, lb, rb, hasRB, u.src)
				bEnd := unclosedBracketKeyEnd(u.src, lb.Span().End, nextStart, offset)
				if cleanRB {
					bEnd = rb.Span().Start
				}
				if offset >= lb.Span().End && offset <= bEnd {
					sibML := curML
					if !cleanRB && allowReparse {
						if reML, _, ok := reparseMessageLiteralWithoutSpan(u, curML, span.Span{Start: lb.Span().Start, End: bEnd}); ok {
							sibML = reML
						}
					}
					return s.completeBracketedAggregateKey(filePath, u, sibML, curMD, cst.Node{}, fname, lb, rb, cleanRB, bEnd, true, offset, compRes)
				}
				if !cleanRB && allowReparse && offset > bEnd && offset <= innerEnd {
					if reML, reUnit, ok := reparseMessageLiteralWithoutSpan(u, curML, span.Span{Start: lb.Span().Start, End: bEnd}); ok {
						return s.completeInsideMessageLiteral(filePath, reUnit, reML, curMD, innerEnd, offset, false, compRes)
					}
				}
			}
			continue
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
					cleanRB := isCleanBracketedFieldName(fname, lb, rb, hasRB, u.src)
					bEnd := unclosedBracketKeyEnd(u.src, lb.Span().End, nextStart, offset)
					if cleanRB {
						bEnd = rb.Span().Start
					}
					if offset >= lb.Span().End && offset <= bEnd {
						sibML := curML
						activeNode := mf.Node()
						if !cleanRB && allowReparse {
							if reML, _, ok := reparseMessageLiteralWithoutSpan(u, curML, span.Span{Start: lb.Span().Start, End: bEnd}); ok {
								sibML = reML
								activeNode = cst.Node{}
							}
						}
						appendColon := !cleanRB || (!hasColon && !hasVal)
						return s.completeBracketedAggregateKey(filePath, u, sibML, curMD, activeNode, fname, lb, rb, cleanRB, bEnd, appendColon, offset, compRes)
					}
					if !cleanRB && allowReparse && offset > bEnd && offset <= innerEnd {
						if reML, reUnit, ok := reparseMessageLiteralWithoutSpan(u, curML, span.Span{Start: lb.Span().Start, End: bEnd}); ok {
							return s.completeInsideMessageLiteral(filePath, reUnit, reML, curMD, innerEnd, offset, false, compRes)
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
						return s.completeInsideMessageLiteral(filePath, u, subML, subMD, subEnd, offset, allowReparse, compRes)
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
						return s.completeInsideArrayLiteral(filePath, u, arr, fd, subMD, arrEnd, offset, allowReparse, compRes)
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

func isCleanBracketedFieldName(fname syntax.MessageFieldName, lb, rb cst.Token, hasRB bool, src []byte) bool {
	if !hasRB || rb.Span().Start < lb.Span().End || rb.Span().Start > len(src) {
		return false
	}
	for ch := range fname.Node().ChildNodes() {
		if ch.Kind() == cst.KindError {
			return false
		}
	}
	return bytes.IndexByte(src[lb.Span().End:rb.Span().Start], '\n') < 0
}

func isBracketKeyByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '.' || b == '/'
}

func unclosedBracketKeyEnd(src []byte, lbEnd int, limit int, offset int) int {
	limit = min(limit, len(src))
	wsEnd := lbEnd
	for wsEnd < limit && (src[wsEnd] == ' ' || src[wsEnd] == '\t') {
		wsEnd++
	}
	tokEnd := wsEnd
	for tokEnd < limit && isBracketKeyByte(src[tokEnd]) {
		tokEnd++
	}
	if wsEnd > lbEnd && tokEnd > wsEnd {
		afterTok := tokEnd
		for afterTok < limit && (src[afterTok] == ' ' || src[afterTok] == '\t') {
			afterTok++
		}
		if afterTok < len(src) && src[afterTok] == ':' {
			tokEnd = wsEnd
		}
	}
	if offset <= wsEnd {
		return max(lbEnd, offset)
	}
	if tokEnd > wsEnd {
		return tokEnd
	}
	return lbEnd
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
	wantStart := targetML.Node().Span().Start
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
	walk(reTree.Root())
	if !ok {
		return syntax.MessageLiteral{}, nil, false
	}
	return found, &parsedUnit{path: u.path, src: cloned, tree: reTree}, true
}

func (s *Snapshot) completeInsideArrayLiteral(
	filePath string,
	u *parsedUnit,
	arr syntax.ArrayLiteral,
	fd protoreflect.FieldDescriptor,
	subMD protoreflect.MessageDescriptor,
	arrEnd int,
	offset int,
	allowReparse bool,
	compRes *compile.Result,
) []CompletionItem {
	elems := slices.Collect(arr.Elements())
	for i, el := range elems {
		elNext := arrEnd
		if i+1 < len(elems) {
			elNext = elems[i+1].Span().Start
		}
		if nd, isNode := el.AsNode(); isNode {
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
					return s.completeInsideMessageLiteral(filePath, u, subML, subMD, subEnd, offset, allowReparse, compRes)
				}
				if hasSubClose && offset >= subClose.Span().End {
					continue
				}
				return nil
			}
			if offset <= nd.Span().End && offset >= nd.Span().Start {
				return nil
			}
			continue
		}
		if tok, isTok := el.AsToken(); isTok {
			if offset >= tok.Span().Start && offset <= tok.Span().End {
				if tok.Kind() == token.KindIdent {
					prefix := tok.Text()[:offset-tok.Span().Start]
					return s.completeAggregateElementValue(fd, prefix, tok.Span())
				}
				return nil
			}
		}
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
		if urlPrefix != "" {
			if curMD.FullName() == "google.protobuf.Any" &&
				(urlPrefix == "type.googleapis.com/" || urlPrefix == "type.googleprod.com/") {
				cleanType := strings.TrimPrefix(fullType, ".")
				if cleanType != "" {
					return nil, s.findVisibleMessageDescriptor(protoreflect.FullName(cleanType), compRes), true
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
				rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
				res := compRes.Symbols().Resolve(filePath, rtDeps, optDeps, fullType, curMD.FullName(), compile.LookupAll, false)
				if res.Status == compile.LookupOK && res.Symbol != nil && res.Symbol.Kind == compile.SymbolMessage {
					md := s.findVisibleMessageDescriptor(res.Symbol.FullName, compRes)
					if msXD, ok := findMessageSetExtension(md, curMD.FullName()); ok {
						return msXD, md, false
					}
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
					md := s.findVisibleMessageDescriptor(cand, compRes)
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
			out = append(out, s.completeCustomOptionExtensions(filePath, tree, curMD.FullName().Parent(), curMD.FullName(), "", repSpan, false, "["+suffix, usage.usedSingularExt, compRes)...)
		}
	}
	return out
}

func (s *Snapshot) completeBracketedAggregateKey(
	filePath string,
	u *parsedUnit,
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
	repStart := lb.Span().Start
	repEnd := max(max(lb.Span().End, offset), bEnd)
	if cleanRB {
		repEnd = max(repEnd, rb.Span().End)
	}
	rawInside := ""
	if offset > lb.Span().End && offset <= len(u.src) {
		rawInside = strings.TrimSpace(string(u.src[lb.Span().End:offset]))
	}
	_ = fname
	repSpan := span.Span{Start: repStart, End: repEnd}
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
		out = append(out, s.completeCustomOptionExtensions(filePath, u.tree, curMD.FullName().Parent(), curMD.FullName(), rawInside, repSpan, false, "["+suffix, usage.usedSingularExt, compRes)...)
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
	const defaultPrefix = "type.googleapis.com/"
	urlDomain := defaultPrefix
	typePrefix := rawInsidePrefix
	hasSlash := false
	if slash := strings.LastIndexByte(rawInsidePrefix, '/'); slash >= 0 {
		hasSlash = true
		urlDomain = rawInsidePrefix[:slash+1]
		if urlDomain != "type.googleapis.com/" && urlDomain != "type.googleprod.com/" {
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
	var out []CompletionItem

	addMsgFile := func(fd protoreflect.FileDescriptor, unimported bool) {
		if fd == nil {
			return
		}
		defFile := fd.Path()
		if unimported && directOptDeps[defFile] {
			return
		}
		var walk func(md protoreflect.MessageDescriptor)
		walk = func(md protoreflect.MessageDescriptor) {
			if md.IsMapEntry() {
				return
			}
			isVisible := true
			if defFile != filePath {
				if dm, ok := md.(*descriptor.Message); ok && dm.EffectiveVisibility() == descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
					isVisible = false
				}
			}
			if isVisible && !seen[md.FullName()] && matchesAnyMsg(md.FullName()) {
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
			nested := md.Messages()
			for i := range nested.Len() {
				walk(nested.Get(i))
			}
		}
		msgs := fd.Messages()
		for i := range msgs.Len() {
			walk(msgs.Get(i))
		}
	}

	addCSTAnyDecls := func(p string, decls []cstDeclEntry, depTree *syntax.Tree, unimported bool) {
		for _, d := range decls {
			if d.kind != compile.SymbolMessage || d.node.Kind() != cst.KindMessageDecl || seen[d.fullName] {
				continue
			}
			if p != filePath && !isCSTCrossFileVisible(d.node, depTree) {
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
				Documentation: extractDeclarationDoc(depTree, d.node),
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

func firstScopeFromAnchor(anchor protoreflect.FullName) protoreflect.FullName {
	s := string(anchor)
	if lastDot := strings.LastIndexByte(s, '.'); lastDot >= 0 {
		return protoreflect.FullName(s[:lastDot])
	}
	return ""
}

func findMessageSetExtension(md protoreflect.MessageDescriptor, targetSet protoreflect.FullName) (protoreflect.FieldDescriptor, bool) {
	if md == nil || targetSet == "" {
		return nil, false
	}
	exts := md.Extensions()
	for i := range exts.Len() {
		xd := exts.Get(i)
		if xd.ContainingMessage() != nil &&
			xd.ContainingMessage().FullName() == targetSet &&
			xd.Kind() == protoreflect.MessageKind &&
			xd.Cardinality() == protoreflect.Optional &&
			xd.Message() != nil &&
			xd.Message().FullName() == md.FullName() {
			return xd, true
		}
	}
	return nil, false
}

func isMessageSetExtensionMessage(md protoreflect.MessageDescriptor, targetSet protoreflect.FullName) bool {
	_, ok := findMessageSetExtension(md, targetSet)
	return ok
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
	if compRes != nil && compRes.Symbols() != nil {
		res := compRes.Symbols().Resolve(filePath, rtDeps, optDeps, rawExt, anchor, compile.LookupAll, true)
		if res.Status == compile.LookupOK && res.Symbol != nil {
			if fd := s.findExtensionFieldDescriptor(res.Symbol.FullName, compRes); matchesTarget(fd) && fd.FullName() == res.Symbol.FullName {
				return fd
			}
		}
	}

	clean := strings.TrimPrefix(rawExt, ".")
	startScope := firstScopeFromAnchor(anchor)
	var candidateNames []protoreflect.FullName
	if strings.HasPrefix(rawExt, ".") {
		candidateNames = []protoreflect.FullName{protoreflect.FullName(clean)}
	} else {
		for cur := startScope; cur != ""; cur = cur.Parent() {
			candidateNames = append(candidateNames, cur.Append(protoreflect.Name(clean)))
		}
		candidateNames = append(candidateNames, protoreflect.FullName(clean))
	}

	for _, cand := range candidateNames {
		if fd := s.findExtensionFieldDescriptor(cand, compRes); matchesTarget(fd) && fd.FullName() == cand {
			p := fd.ParentFile().Path()
			if rtDeps[p] || optDeps[p] || (allowUnimported && isCrossFileVisibleExtension(fd, p, filePath)) {
				return fd
			}
		}
	}

	if !allowUnimported || s.ws == nil {
		return nil
	}
	for _, roFD := range s.readOnlyExtensionFiles() {
		var found protoreflect.FieldDescriptor
		collectFileExtensions(roFD, func(xd protoreflect.FieldDescriptor, defFile string) {
			if found != nil || !matchesTarget(xd) || !isCrossFileVisibleExtension(xd, defFile, filePath) {
				return
			}
			if slices.Contains(candidateNames, xd.FullName()) {
				found = xd
			}
		})
		if found != nil {
			return found
		}
	}
	return nil
}

func (s *Snapshot) findVisibleMessageDescriptor(fullName protoreflect.FullName, compRes *compile.Result) protoreflect.MessageDescriptor {
	if md := s.findMessageDescriptor(fullName, compRes); md != nil {
		return md
	}
	if s.ws == nil {
		return nil
	}
	for _, roFD := range s.readOnlyExtensionFiles() {
		if d := findMessageInFile(roFD, fullName); d != nil {
			return d
		}
	}
	for _, roU := range s.ws.readOnlyUnits() {
		if !s.Exists(roU.path) {
			continue
		}
		for _, d := range roU.declarations() {
			if d.kind == compile.SymbolMessage && d.fullName == fullName {
				if roRes, _, err := s.compileFilePartial(roU.path); err == nil && roRes != nil {
					if md := s.findMessageDescriptor(fullName, roRes); md != nil {
						return md
					}
				}
				break
			}
		}
	}
	return nil
}

func findMessageInFile(fd protoreflect.FileDescriptor, fullName protoreflect.FullName) protoreflect.MessageDescriptor {
	var walk func(md protoreflect.MessageDescriptor) protoreflect.MessageDescriptor
	walk = func(md protoreflect.MessageDescriptor) protoreflect.MessageDescriptor {
		if md.FullName() == fullName {
			return md
		}
		nested := md.Messages()
		for i := range nested.Len() {
			if m := walk(nested.Get(i)); m != nil {
				return m
			}
		}
		return nil
	}
	msgs := fd.Messages()
	for i := range msgs.Len() {
		if m := walk(msgs.Get(i)); m != nil {
			return m
		}
	}
	return nil
}

func isCrossFileVisibleExtension(xd protoreflect.FieldDescriptor, definingFile, callerFile string) bool {
	if definingFile == callerFile {
		return true
	}
	for p := xd.Parent(); p != nil; p = p.Parent() {
		if md, ok := p.(protoreflect.MessageDescriptor); ok {
			if dm, dOK := md.(*descriptor.Message); dOK && dm.EffectiveVisibility() == descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
				return false
			}
		}
	}
	return true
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
	scope protoreflect.FullName,
	extendeeFull protoreflect.FullName,
	typedPrefix string,
	repSpan span.Span,
	wrapParens bool,
	bracketWrapMode string,
	excluded map[protoreflect.FullName]bool,
	compRes *compile.Result,
) []CompletionItem {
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
		if excluded[xd.FullName()] || seen[xd.FullName()] || !isCrossFileVisibleExtension(xd, definingFile, filePath) {
			return
		}
		// Same-file custom FeatureSet extensions cannot be used in the file defining them.
		if extendeeFull == "google.protobuf.FeatureSet" && definingFile == filePath {
			return
		}

		var candText string
		matched := false
		if strings.HasPrefix(typedPrefix, ".") {
			candText = "." + string(xd.FullName())
			matched = strings.HasPrefix(candText, typedPrefix)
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

	// Pass 1: already-imported files in runtime or option import closures.
	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if isImported(fd.Path()) {
				collectFileExtensions(fd, func(xd protoreflect.FieldDescriptor, defFile string) {
					addExt(xd, defFile, false)
				})
			}
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		if isImported(fd.Path()) {
			collectFileExtensions(fd, func(xd protoreflect.FieldDescriptor, defFile string) {
				addExt(xd, defFile, false)
			})
		}
	}

	// Pass 2: unimported visible files across editable workspace files, ReadOnlyFiles,
	// pre-materialized Descriptors, and canonical WKTs (e.g. go_features.proto).
	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if !isImported(fd.Path()) && isVisiblePath(fd.Path()) {
				collectFileExtensions(fd, func(xd protoreflect.FieldDescriptor, defFile string) {
					addExt(xd, defFile, true)
				})
			}
		}
	}
	if s.ws != nil {
		for _, fd := range s.readOnlyExtensionFiles() {
			if !isImported(fd.Path()) && s.Exists(fd.Path()) {
				collectFileExtensions(fd, func(xd protoreflect.FieldDescriptor, defFile string) {
					addExt(xd, defFile, true)
				})
			}
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		if !isImported(fd.Path()) {
			collectFileExtensions(fd, func(xd protoreflect.FieldDescriptor, defFile string) {
				addExt(xd, defFile, true)
			})
		}
	}
	return out
}

func collectFileExtensions(fd protoreflect.FileDescriptor, fn func(protoreflect.FieldDescriptor, string)) {
	exts := fd.Extensions()
	for i := range exts.Len() {
		fn(exts.Get(i), fd.Path())
	}
	var walkMsg func(md protoreflect.MessageDescriptor)
	walkMsg = func(md protoreflect.MessageDescriptor) {
		mExts := md.Extensions()
		for i := range mExts.Len() {
			fn(mExts.Get(i), fd.Path())
		}
		nested := md.Messages()
		for i := range nested.Len() {
			walkMsg(nested.Get(i))
		}
	}
	msgs := fd.Messages()
	for i := range msgs.Len() {
		walkMsg(msgs.Get(i))
	}
}

func (s *Snapshot) descriptorDoc(d protoreflect.Descriptor, kind compile.SymbolKind) string {
	if d == nil || d.ParentFile() == nil {
		return ""
	}
	defFile := d.ParentFile().Path()
	if u, err := s.parsedUnit(defFile); err == nil && u != nil {
		wantFull := d.FullName()
		decls, indices := u.declarationIndices(wantFull)
		evDesc, isEV := d.(protoreflect.EnumValueDescriptor)
		for _, idx := range indices {
			entry := decls[idx]
			if entry.kind == kind {
				if isEV && entry.enumParent != "" && entry.enumParent != evDesc.Parent().FullName() {
					continue
				}
				if doc := extractDeclarationDoc(u.tree, entry.node); doc != "" {
					return doc
				}
				break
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
	if fbDesc := s.findReflectDescriptor(d.FullName(), enumParent, kind, nil); fbDesc != nil && fbDesc.ParentFile() != nil {
		return extractSourceLocationDoc(fbDesc.ParentFile().SourceLocations().ByDescriptor(fbDesc))
	}
	return ""
}

func parenthesizedOptionReplaceSpan(
	tree *syntax.Tree,
	openParenTok cst.Token,
	afterParen []cst.Token,
	offset int,
) (string, span.Span) {
	prefix, _ := typedQualifiedPrefix(afterParen, offset)
	repStart := openParenTok.Span().Start
	repEnd := max(openParenTok.Span().End, offset)
	if tree != nil {
		prevEnd := openParenTok.Span().End
		allowLeadingDot := true
		expectIdent := true
		root := tree.Root()
		for {
			tok, ok := root.TokenAtOffset(prevEnd)
			if !ok || tok.Kind() == token.KindEOF {
				break
			}
			if tok.Span().Start != prevEnd {
				break
			}
			if tok.Kind() == token.KindSymbol && tok.Text() == ")" {
				repEnd = max(repEnd, tok.Span().End)
				break
			}
			if tok.Kind() == token.KindSymbol && tok.Text() == "." {
				if !allowLeadingDot && expectIdent {
					break
				}
				allowLeadingDot = false
				expectIdent = true
				prevEnd = tok.Span().End
				repEnd = max(repEnd, prevEnd)
				continue
			}
			if tok.Kind() == token.KindIdent && expectIdent {
				allowLeadingDot = false
				expectIdent = false
				prevEnd = tok.Span().End
				repEnd = max(repEnd, prevEnd)
				continue
			}
			break
		}
	}
	return prefix, span.Span{Start: repStart, End: repEnd}
}
