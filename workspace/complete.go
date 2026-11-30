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
// replacement span in the target buffer.
type CompletionItem struct {
	Label         string
	InsertText    string
	Kind          CompletionKind
	Detail        string
	Documentation string
	ReplaceSpan   span.Span
}

var allScalarTypeNames = []string{
	"bool", "bytes", "double", "fixed32", "fixed64",
	"float", "int32", "int64", "sfixed32", "sfixed64",
	"sint32", "sint64", "string", "uint32", "uint64",
}

var mapKeyScalarTypeNames = []string{
	"bool", "fixed32", "fixed64", "int32", "int64",
	"sfixed32", "sfixed64", "sint32", "sint64",
	"string", "uint32", "uint64",
}

var coreFeatureFields = []struct {
	name   string
	values []string
}{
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
	stmtToks := sliceCurrentStatementTokens(tokensBefore)
	blockKind, blockNode := enclosingBlockAtOffset(u.tree, offset)

	// 1. Inside or immediately after `import [public|weak|option] "..."`!
	if items, handled := s.completeImportContext(path, u, offset, stmtToks); handled {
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
	for _, vp := range s.VisibleFiles() {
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
	prefixEnd := min(max(offset, innerStart), innerEnd)
	typedPrefix := raw[innerStart-sp.Start : prefixEnd-sp.Start]
	repSpan := span.Span{Start: innerStart, End: innerEnd}

	var out []CompletionItem
	for _, vp := range s.VisibleFiles() {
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

func detectOptionContext(
	blockKind cst.NodeKind,
	allBefore []cst.Token,
	stmtToks []cst.Token,
	_ int,
) (optionsMsgFull protoreflect.FullName, inBrackets bool, optTokens []cst.Token, ok bool) {
	// Case A: Unclosed `[` compact options list in the current statement!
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
		// Slice after the last top-level `,` inside `[...`!
		entryToks := stmtToks[lastOpenIdx+1:]
		parenDepth := 0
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
				case ",":
					if parenDepth == 0 {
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

	// Case B: `option ...` statement!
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
	// Split at `=` if present!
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
		return s.completeOptionValue(tree, offset, optionsMsgFull, lhs, rhs, compRes)
	}

	// Completing option name / `features.*` / `(<ext>)`!
	if len(optToks) >= 2 && optToks[0].Kind() == token.KindIdent && optToks[0].Text() == "features" &&
		optToks[1].Kind() == token.KindSymbol && optToks[1].Text() == "." {
		return s.completeFeaturesPath(filePath, tree, offset, optToks[2:], compRes)
	}

	// Check if user opened `(` for a custom option extension!
	hasOpenParen := false
	openParenIdx := -1
	for i, t := range optToks {
		if t.Kind() == token.KindSymbol && t.Text() == "(" {
			hasOpenParen = true
			openParenIdx = i
		} else if t.Kind() == token.KindSymbol && t.Text() == ")" {
			hasOpenParen = false
		}
	}
	var prefix string
	var repSpan span.Span
	if hasOpenParen {
		openTok := optToks[openParenIdx]
		afterParen := optToks[openParenIdx+1:]
		prefix, repSpan = parenthesizedOptionReplaceSpan(tree, openTok, afterParen, offset)
		if openParenIdx > 0 || len(afterParen) > 0 {
			return s.completeCustomOptionExtensions(filePath, tree, optionsMsgFull, prefix, repSpan, true, compRes)
		}
	} else {
		prefix, repSpan = typedQualifiedPrefix(optToks, offset)
	}
	var out []CompletionItem

	// 1. Built-in fields on optionsMsgFull (+ `default` and `json_name` on FieldOptions `[...]`).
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
				Label:       name,
				InsertText:  name,
				Kind:        kind,
				Detail:      string(optionsMsgFull),
				ReplaceSpan: repSpan,
			})
		}
	}

	// 2. Custom option extensions wrapped in `(...)`!
	out = append(out, s.completeCustomOptionExtensions(filePath, tree, optionsMsgFull, prefix, repSpan, true, compRes)...)
	sortCompletionItems(out)
	return out
}

func (s *Snapshot) completeFeaturesPath(
	filePath string,
	tree *syntax.Tree,
	offset int,
	afterDot []cst.Token,
	compRes *compile.Result,
) []CompletionItem {
	// Handle `features.(pb.go).<field>` when a closed `(...)` + `.` precedes offset!
	if len(afterDot) >= 4 && afterDot[0].Text() == "(" {
		closeIdx := -1
		for i, t := range afterDot {
			if t.Kind() == token.KindSymbol && t.Text() == ")" {
				closeIdx = i
				break
			}
		}
		if closeIdx > 0 && closeIdx+1 < len(afterDot) && afterDot[closeIdx+1].Text() == "." {
			var extRaw strings.Builder
			for _, t := range afterDot[1:closeIdx] {
				extRaw.WriteString(t.Text())
			}
			subToks := afterDot[closeIdx+2:]
			prefix, repSpan := typedQualifiedPrefix(subToks, offset)
			extFD := s.resolveFeatureExtensionDescriptor(filePath, tree, extRaw.String(), compRes)
			if extFD != nil && extFD.Message() != nil {
				var out []CompletionItem
				flds := extFD.Message().Fields()
				for i := range flds.Len() {
					fd := flds.Get(i)
					nm := string(fd.Name())
					if strings.HasPrefix(nm, prefix) {
						out = append(out, CompletionItem{
							Label:       nm,
							InsertText:  nm,
							Kind:        CompletionFeature,
							Detail:      string(extFD.Message().FullName()),
							ReplaceSpan: repSpan,
						})
					}
				}
				sortCompletionItems(out)
				return out
			}
			return nil
		}
		if closeIdx < 0 {
			// Inside unclosed `features.(<cursor>`!
			prefix, repSpan := parenthesizedOptionReplaceSpan(tree, afterDot[0], afterDot[1:], offset)
			return s.completeCustomOptionExtensions(filePath, tree, "google.protobuf.FeatureSet", prefix, repSpan, true, compRes)
		}
	}

	prefix, repSpan := typedQualifiedPrefix(afterDot, offset)
	var out []CompletionItem
	for _, cf := range coreFeatureFields {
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
	out = append(out, s.completeCustomOptionExtensions(filePath, tree, "google.protobuf.FeatureSet", prefix, repSpan, true, compRes)...)
	sortCompletionItems(out)
	return out
}

func (s *Snapshot) completeOptionValue(
	tree *syntax.Tree,
	offset int,
	optionsMsgFull protoreflect.FullName,
	lhs []cst.Token,
	rhs []cst.Token,
	compRes *compile.Result,
) []CompletionItem {
	prefix, repSpan := typedQualifiedPrefix(rhs, offset)

	// Check `features.<core_field> = <cursor>` first so even `enforce_proto_limits`
	// and `STYLE2026` complete cleanly!
	if len(lhs) == 3 && lhs[0].Text() == "features" && lhs[1].Text() == "." {
		featName := lhs[2].Text()
		for _, cf := range coreFeatureFields {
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

	// Resolve general option path `lhs` starting from optionsMsgFull!
	curMsg := s.findMessageDescriptor(optionsMsgFull, compRes)
	var leafFD protoreflect.FieldDescriptor
	for i := 0; i < len(lhs); i++ {
		t := lhs[i]
		if t.Kind() == token.KindSymbol && t.Text() == "." {
			continue
		}
		if t.Kind() == token.KindSymbol && t.Text() == "(" {
			var extBuilder strings.Builder
			i++
			for i < len(lhs) && !(lhs[i].Kind() == token.KindSymbol && lhs[i].Text() == ")") {
				extBuilder.WriteString(lhs[i].Text())
				i++
			}
			extFD := s.resolveFeatureExtensionDescriptor(tree.File(), tree, extBuilder.String(), compRes)
			leafFD = extFD
			if extFD != nil && extFD.Message() != nil {
				curMsg = extFD.Message()
			} else {
				curMsg = nil
			}
			continue
		}
		if curMsg == nil {
			leafFD = nil
			break
		}
		fd := curMsg.Fields().ByName(protoreflect.Name(t.Text()))
		leafFD = fd
		if fd != nil && fd.Message() != nil {
			curMsg = fd.Message()
		} else {
			curMsg = nil
		}
	}

	if leafFD == nil {
		return nil
	}
	var out []CompletionItem
	switch leafFD.Kind() {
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
		if ed := leafFD.Enum(); ed != nil {
			vals := ed.Values()
			for i := range vals.Len() {
				ev := vals.Get(i)
				nm := string(ev.Name())
				if strings.HasPrefix(nm, prefix) && !strings.HasSuffix(nm, "_UNKNOWN") {
					out = append(out, CompletionItem{
						Label:       nm,
						InsertText:  nm,
						Kind:        CompletionEnumValue,
						Detail:      string(ed.FullName()),
						ReplaceSpan: repSpan,
					})
				}
			}
		}
	}
	return out
}

func (s *Snapshot) resolveFeatureExtensionDescriptor(
	filePath string,
	tree *syntax.Tree,
	rawExt string,
	compRes *compile.Result,
) protoreflect.FieldDescriptor {
	rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
	if compRes != nil && compRes.Symbols() != nil {
		anchor := scopeAnchorFor(filePackage(tree), "")
		res := compRes.Symbols().Resolve(filePath, rtDeps, optDeps, rawExt, anchor, compile.LookupAll, true)
		if res.Status == compile.LookupOK && res.Symbol != nil {
			if fd := s.findExtensionFieldDescriptor(res.Symbol.FullName, compRes); fd != nil {
				return fd
			}
		}
	}
	if fd := s.findExtensionFieldDescriptor(protoreflect.FullName(strings.TrimPrefix(rawExt, ".")), compRes); fd != nil {
		p := fd.ParentFile().Path()
		if rtDeps[p] || optDeps[p] {
			return fd
		}
	}
	return nil
}

func (s *Snapshot) completeCustomOptionExtensions(
	filePath string,
	tree *syntax.Tree,
	extendeeFull protoreflect.FullName,
	typedPrefix string,
	repSpan span.Span,
	wrapParens bool,
	compRes *compile.Result,
) []CompletionItem {
	pkg := filePackage(tree)
	rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
	isAllowed := func(p string) bool { return rtDeps[p] || optDeps[p] }
	seen := make(map[protoreflect.FullName]bool)
	var out []CompletionItem

	addExt := func(xd protoreflect.FieldDescriptor, definingFile string) {
		if xd == nil || xd.ContainingMessage() == nil || xd.ContainingMessage().FullName() != extendeeFull {
			return
		}
		if seen[xd.FullName()] {
			return
		}
		// Same-file custom FeatureSet extensions cannot be used in the file defining them!
		if extendeeFull == "google.protobuf.FeatureSet" && definingFile == filePath {
			return
		}
		seen[xd.FullName()] = true

		shortLabel := formatRelativeSymbolName(xd.FullName(), pkg)
		candText := shortLabel
		if strings.HasPrefix(typedPrefix, ".") {
			candText = "." + string(xd.FullName())
		} else if !strings.HasPrefix(candText, typedPrefix) && strings.HasPrefix(string(xd.FullName()), typedPrefix) {
			candText = string(xd.FullName())
		}
		if !strings.HasPrefix(candText, typedPrefix) {
			return
		}
		insert := candText
		label := candText
		if wrapParens {
			insert = "(" + candText + ")"
			label = "(" + candText + ")"
		}
		kind := CompletionOption
		if extendeeFull == "google.protobuf.FeatureSet" {
			kind = CompletionFeature
		}
		out = append(out, CompletionItem{
			Label:       label,
			InsertText:  insert,
			Kind:        kind,
			Detail:      fmt.Sprintf("extends %s", extendeeFull),
			ReplaceSpan: repSpan,
		})
	}

	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if !isAllowed(fd.Path()) {
				continue
			}
			collectFileExtensions(fd, addExt)
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		if !isAllowed(fd.Path()) {
			continue
		}
		collectFileExtensions(fd, addExt)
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
	if len(afterEq) == 1 && (afterEq[0].Kind() == token.KindInt || afterEq[0].Kind() == token.KindIdent) {
		prefix = afterEq[0].Text()
		repSpan = afterEq[0].Span()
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

var nonFieldStarterKeywords = map[string]bool{
	"syntax": true, "edition": true, "import": true, "package": true,
	"option": true, "message": true, "enum": true, "service": true,
	"rpc": true, "oneof": true, "extensions": true, "extend": true,
	"reserved": true, "group": true, "export": true, "local": true,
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
		} else if toks[i].kind == token.KindIdent && nonFieldStarterKeywords[toks[i].text] {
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
		seenOpen := false
		prevEnd := openParenTok.Span().End
		allowLeadingDot := true
		expectIdent := true
		for tok := range tree.Root().Tokens() {
			if !seenOpen {
				if tok.Span() == openParenTok.Span() {
					seenOpen = true
				}
				continue
			}
			if tok.Kind() == token.KindEOF {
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
				return buildScalarCompletions(mapKeyScalarTypeNames, prefix, repSpan), true
			}
			// Map value type: all scalars + visible messages & enums!
			prefix, repSpan := typedQualifiedPrefix(stmtToks[commaIdx+1:], offset)
			items := buildScalarCompletions(allScalarTypeNames, prefix, repSpan)
			items = append(items, s.visibleTypeCompletions(filePath, tree, enclosingScope, prefix, repSpan, true, compRes)...)
			sortCompletionItems(items)
			return items, true
		}
	}

	// 2. `extend <Extendee>` before `{`!
	if len(stmtToks) >= 1 && stmtToks[0].Text() == "extend" {
		prefix, repSpan := typedQualifiedPrefix(stmtToks[1:], offset)
		items := s.visibleTypeCompletions(filePath, tree, enclosingScope, prefix, repSpan, false, compRes)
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
			items = append(items, s.visibleTypeCompletions(filePath, tree, enclosingScope, prefix, repSpan, false, compRes)...)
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
		items = append(items, buildScalarCompletions(allScalarTypeNames, prefix, repSpan)...)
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

	items = append(items, s.visibleTypeCompletions(filePath, tree, enclosingScope, prefix, repSpan, true, compRes)...)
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
	compRes *compile.Result,
) []CompletionItem {
	rtDeps, _ := computeCSTImportClosures(filePath, tree, s)
	seen := make(map[protoreflect.FullName]bool)
	var out []CompletionItem

	considerDescriptor := func(d protoreflect.Descriptor, defFile string) {
		var kind CompletionKind
		var isExportedCrossFile bool = true
		switch x := d.(type) {
		case protoreflect.MessageDescriptor:
			if x.IsMapEntry() {
				return
			}
			kind = CompletionMessageType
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
		seen[d.FullName()] = true

		cand, ok := matchTypeCandidate(d.FullName(), enclosingScope, typedPrefix)
		if !ok {
			return
		}
		out = append(out, CompletionItem{
			Label:       cand,
			InsertText:  cand,
			Kind:        kind,
			Detail:      string(d.FullName()),
			ReplaceSpan: repSpan,
		})
	}

	var walkMsg func(md protoreflect.MessageDescriptor, defFile string)
	walkMsg = func(md protoreflect.MessageDescriptor, defFile string) {
		considerDescriptor(md, defFile)
		enums := md.Enums()
		for i := range enums.Len() {
			considerDescriptor(enums.Get(i), defFile)
		}
		nested := md.Messages()
		for i := range nested.Len() {
			walkMsg(nested.Get(i), defFile)
		}
	}

	walkFile := func(fd protoreflect.FileDescriptor) {
		if !rtDeps[fd.Path()] {
			return
		}
		enums := fd.Enums()
		for i := range enums.Len() {
			considerDescriptor(enums.Get(i), fd.Path())
		}
		msgs := fd.Messages()
		for i := range msgs.Len() {
			walkMsg(msgs.Get(i), fd.Path())
		}
	}

	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			walkFile(fd)
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		walkFile(fd)
	}

	// Fallback to CST declarations in filePath and runtime-imported files when broken
	// buffers prevent full descriptor materialization!
	for depPath := range rtDeps {
		decls, depTree, err := s.fileDeclarations(depPath)
		if err != nil {
			continue
		}
		for _, d := range decls {
			if seen[d.fullName] {
				continue
			}
			var kind CompletionKind
			switch d.kind {
			case compile.SymbolMessage:
				kind = CompletionMessageType
			case compile.SymbolEnum:
				if !includeEnums {
					continue
				}
				kind = CompletionEnumType
			default:
				continue
			}
			if depPath != filePath && isCSTLocalDecl(d.node, depTree) {
				continue
			}
			cand, ok := matchTypeCandidate(d.fullName, enclosingScope, typedPrefix)
			if !ok {
				continue
			}
			seen[d.fullName] = true
			out = append(out, CompletionItem{
				Label:       cand,
				InsertText:  cand,
				Kind:        kind,
				Detail:      string(d.fullName),
				ReplaceSpan: repSpan,
			})
		}
	}

	return out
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
	// Edition 2026 defaults unannotated declarations to STRICT (`local`), and
	// Edition 2024 defaults nested unannotated declarations to `local` (`EXPORT_TOP_LEVEL`).
	if tree != nil {
		if edDecl, ok := tree.View().Edition(); ok {
			if unq, uOK := edDecl.Unquoted(); uOK {
				if parsed, err := edition.ParseEditionHeader(unq); err == nil {
					if parsed >= edition.Edition2026 {
						return true
					}
					if parsed == edition.Edition2024 {
						if p, pOK := n.Parent(); pOK && p.Kind() != cst.KindFile {
							return true
						}
					}
				}
			}
		}
	}
	return false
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
	// Only attach to the trailing ident/dot chain if there is no whitespace gap
	// after the final token (unless the final token is `.`!).
	if offset > last.Span().End && !(last.Kind() == token.KindSymbol && last.Text() == ".") {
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
		return cmp.Compare(a.Label, b.Label)
	})
}
