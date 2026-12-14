package workspace

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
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

// KeywordRole classifies the grammatical slot of a CompletionKeyword candidate
// so callers (such as snippet engines) never need to match human-facing Detail
// strings. It is KeywordNone for all non-keyword CompletionItem values.
type KeywordRole uint8

const (
	KeywordNone KeywordRole = iota
	KeywordTopLevel
	KeywordDeclaration
	KeywordVisibilityDeclaration
	KeywordMessageMember
	KeywordEnumMember
	KeywordServiceMember
	KeywordMethodMember
	KeywordImportModifier
	KeywordStreamModifier
	KeywordBoolLiteral
)

// String returns a short identifier for r.
func (r KeywordRole) String() string {
	switch r {
	case KeywordNone:
		return "none"
	case KeywordTopLevel:
		return "top_level"
	case KeywordDeclaration:
		return "declaration"
	case KeywordVisibilityDeclaration:
		return "visibility_declaration"
	case KeywordMessageMember:
		return "message_member"
	case KeywordEnumMember:
		return "enum_member"
	case KeywordServiceMember:
		return "service_member"
	case KeywordMethodMember:
		return "method_member"
	case KeywordImportModifier:
		return "import_modifier"
	case KeywordStreamModifier:
		return "stream_modifier"
	case KeywordBoolLiteral:
		return "bool_literal"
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
	KeywordRole   KeywordRole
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
	ctx := analyzeCursorWithLayout(u.cursorLayout(), offset)
	if ctx.inComment {
		return nil, nil
	}

	// 1. Inside or immediately after `import [public|weak|option] "..."`.
	if items, handled := s.completeImportContext(path, u, ctx); handled {
		return items, nil
	}

	// 1b. Inside a `{ ... }` or `< ... >` textformat aggregate option literal.
	if items, handled := s.completeOptionAggregateContext(path, u, ctx.offset, compRes); handled {
		return items, nil
	}

	// 2. Inside compact options `[...]` or `option ...` statement.
	if optTarget, inBrack, optTokens, ok := detectOptionContext(ctx); ok {
		return s.completeOptionContext(path, u.tree, ctx.cursorContainment, ctx.offset, optTarget, inBrack, optTokens, compRes), nil
	}

	// 3. Field or enum value number assignment (`<type> <name> = <cursor>` or `<ENUM_VAL> = <cursor>`).
	if items, handled := completeNumberAssignment(ctx); handled {
		return items, nil
	}

	// 4. `map<K, V>`, `extend <Type>`, or `rpc Name(<In>) returns (<Out>)` type contexts.
	if items, handled := s.completeSpecialTypeContext(path, ctx, compRes); handled {
		return items, nil
	}

	// 5. Enclosing block declarations / field types / keywords.
	switch ctx.blockKind {
	case cst.KindMessageDecl, cst.KindGroupDecl, cst.KindOneofDecl, cst.KindExtendDecl:
		return s.completeMessageOrOneofBody(path, ctx, compRes), nil
	case cst.KindEnumDecl:
		return completeEnumBody(ctx), nil
	case cst.KindServiceDecl:
		return completeServiceBody(ctx), nil
	case cst.KindMethodDecl:
		return completeMethodBody(ctx), nil
	case cst.KindFile:
		return completeFileTopLevel(ctx), nil
	default:
		return nil, nil
	}
}

func (s *Snapshot) completeImportContext(
	selfPath string,
	u *parsedUnit,
	ctx cursorContext,
) ([]CompletionItem, bool) {
	if ctx.blockKind != cst.KindFile {
		return nil, false
	}
	offset := ctx.offset
	mode := syntax.ModeProto2
	if u.tree != nil {
		mode = u.tree.Mode()
	}
	if len(ctx.completedToks) == 0 || ctx.completedToks[0].Kind() != token.KindIdent || ctx.completedToks[0].Text() != "import" {
		tokAt, ok := u.tree.Root().TokenAtOffset(offset)
		if !ok || tokAt.Kind() != token.KindString || offset <= tokAt.Span().Start {
			return nil, false
		}
		inImport := false
		forEachEffectiveImport(u.tree, func(imp effectiveImportDecl) {
			if !inImport && imp.hasPath && containsSpan(imp.pathSpan, tokAt.Span()) {
				inImport = true
			}
		})
		if !inImport {
			return nil, false
		}
		return s.buildImportItemsForStringToken(selfPath, tokAt, offset), true
	}

	if tokAt, ok := u.tree.Root().TokenAtOffset(offset); ok && tokAt.Kind() == token.KindString && offset > tokAt.Span().Start && offset <= tokAt.Span().End {
		return s.buildImportItemsForStringToken(selfPath, tokAt, offset), true
	}

	buildQuotedPathItems := func(repSpan span.Span) []CompletionItem {
		var out []CompletionItem
		for _, vp := range s.visibleSlice() {
			if vp == selfPath {
				continue
			}
			out = append(out, CompletionItem{
				Label:       vp,
				InsertText:  "\"" + vp + "\";",
				Kind:        CompletionImportPath,
				Detail:      importDetail(s, vp),
				ReplaceSpan: repSpan,
			})
		}
		return out
	}

	trailingImportReplaceSpan := func() span.Span {
		end := offset
		impStart := ctx.completedToks[0].Span().Start
		forEachEffectiveImport(u.tree, func(imp effectiveImportDecl) {
			if imp.declSpan.Start != impStart {
				return
			}
			if imp.modifier != syntax.ImportNone && len(ctx.completedToks) < 2 {
				return
			}
			if imp.hasPath && imp.pathSpan.Start >= offset {
				end = max(end, imp.declSpan.End)
			}
		})
		return span.Span{Start: offset, End: end}
	}

	allowedMods := []string{"public", "weak"}
	if mode.AtLeastEdition2024() {
		allowedMods = []string{"public", "option"}
	}
	buildModItems := func(prefix string, repSpan span.Span) []CompletionItem {
		var modItems []CompletionItem
		for _, mod := range allowedMods {
			if strings.HasPrefix(mod, prefix) {
				modItems = append(modItems, CompletionItem{
					Label:       mod,
					InsertText:  mod,
					Kind:        CompletionKeyword,
					KeywordRole: KeywordImportModifier,
					Detail:      "import modifier",
					ReplaceSpan: repSpan,
				})
			}
		}
		return modItems
	}

	rest := ctx.stmtToks[1:]
	switch len(rest) {
	case 0:
		if u.tree != nil {
			if tokAt, ok := u.tree.Root().TokenAtOffset(offset); ok && tokAt.Span().Start == offset {
				if tokAt.Kind() == token.KindIdent {
					return buildModItems("", tokAt.Span()), true
				}
				if tokAt.Kind() == token.KindString {
					return buildQuotedPathItems(trailingImportReplaceSpan()), true
				}
			}
		}
		out := buildModItems("", span.Span{Start: offset, End: offset})
		out = append(out, buildQuotedPathItems(trailingImportReplaceSpan())...)
		return out, true

	case 1:
		t1 := rest[0]
		switch t1.Kind() {
		case token.KindString:
			if offset <= t1.Span().End {
				return s.buildImportItemsForStringToken(selfPath, t1, offset), true
			}
			return nil, true
		case token.KindIdent:
			if offset <= t1.Span().End {
				prefix := t1.Text()[:offset-t1.Span().Start]
				return buildModItems(prefix, t1.Span()), true
			}
			if isValidImportModifier(t1.Text(), mode) {
				return buildQuotedPathItems(trailingImportReplaceSpan()), true
			}
			return nil, true
		default:
			return nil, true
		}

	case 2:
		if rest[0].Kind() == token.KindIdent && isValidImportModifier(rest[0].Text(), mode) &&
			rest[1].Kind() == token.KindString && offset <= rest[1].Span().End {
			return s.buildImportItemsForStringToken(selfPath, rest[1], offset), true
		}
		return nil, true

	default:
		return nil, true
	}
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

func (s *Snapshot) completeSpecialTypeContext(
	filePath string,
	ctx cursorContext,
	compRes *compile.Result,
) ([]CompletionItem, bool) {
	enclosingScope := ctx.lexicalScope
	stmtToks := ctx.stmtToks
	offset := ctx.offset
	var mode syntax.SyntaxMode
	if ctx.tree != nil {
		mode = ctx.tree.Mode()
	}
	forbidScalarOnly := func(cand string) bool {
		return isScalarOrGroupToken(mode, firstIdentSegment(cand))
	}

	// 1. `map<<key>, <val>>`: check unclosed `<` after `map` inside a message or group body.
	if (ctx.blockKind == cst.KindMessageDecl || ctx.blockKind == cst.KindGroupDecl) &&
		len(ctx.completedToks) >= 2 && ctx.completedToks[0].Text() == "map" && ctx.completedToks[1].Text() == "<" {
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
				prefix, repSpan, ok := parseTypeRefPrefixSlot(ctx.tree, stmtToks[2:], offset)
				if !ok {
					return nil, true
				}
				return buildScalarCompletions(mapKeyScalarTypeNames(), prefix, repSpan), true
			}
			prefix, repSpan, ok := parseTypeRefPrefixSlot(ctx.tree, stmtToks[commaIdx+1:], offset)
			if !ok {
				return nil, true
			}
			items := buildScalarCompletions(allScalarTypeNames(), prefix, repSpan)
			items = append(items, s.visibleTypeCompletions(filePath, ctx.tree, enclosingScope, prefix, repSpan, true, false, forbidScalarOnly, compRes)...)
			sortCompletionItems(items)
			return items, true
		}
	}

	// 2. `extend <Extendee>` before `{` at file, message, or group scope once `extend` keyword is completed.
	if (ctx.blockKind == cst.KindFile || ctx.blockKind == cst.KindMessageDecl || ctx.blockKind == cst.KindGroupDecl) &&
		len(ctx.completedToks) >= 1 && ctx.completedToks[0].Kind() == token.KindIdent && ctx.completedToks[0].Text() == "extend" {
		prefix, repSpan, ok := parseTypeRefPrefixSlot(ctx.tree, stmtToks[1:], offset)
		if !ok {
			return nil, true
		}
		items := s.visibleTypeCompletions(filePath, ctx.tree, enclosingScope, prefix, repSpan, false, true, forbidScalarOnly, compRes)
		sortCompletionItems(items)
		return items, true
	}

	// 3. `rpc Name([stream] <Input>) returns ([stream] <Output>)` inside a service body.
	if ctx.blockKind == cst.KindServiceDecl && len(ctx.completedToks) >= 2 && ctx.completedToks[0].Text() == "rpc" {
		openParen := -1
		for i := 1; i < len(stmtToks); i++ {
			if stmtToks[i].Kind() == token.KindSymbol && stmtToks[i].Text() == "(" {
				openParen = i
			} else if stmtToks[i].Kind() == token.KindSymbol && stmtToks[i].Text() == ")" {
				openParen = -1
			}
		}
		if openParen >= 0 {
			inside := stmtToks[openParen+1:]
			completedInside := ctx.completedToks[openParen+1:]
			hasCompletedStream := len(completedInside) > 0 && completedInside[0].Kind() == token.KindIdent && completedInside[0].Text() == "stream"
			if hasCompletedStream {
				inside = inside[1:]
			}
			prefix, repSpan, ok := parseTypeRefPrefixSlot(ctx.tree, inside, offset)
			if !ok {
				return nil, true
			}
			var items []CompletionItem
			if !hasCompletedStream && !strings.Contains(prefix, ".") && strings.HasPrefix("stream", prefix) {
				items = append(items, CompletionItem{
					Label:       "stream",
					InsertText:  "stream ",
					Kind:        CompletionKeyword,
					KeywordRole: KeywordStreamModifier,
					Detail:      "streaming RPC modifier",
					ReplaceSpan: repSpan,
				})
			}
			forbidMethodType := func(cand string) bool {
				first := firstIdentSegment(cand)
				if !hasCompletedStream && first == "stream" {
					return true
				}
				return isScalarOrGroupToken(mode, first)
			}
			items = append(items, s.visibleTypeCompletions(filePath, ctx.tree, enclosingScope, prefix, repSpan, false, false, forbidMethodType, compRes)...)
			sortCompletionItems(items)
			return items, true
		}
	}

	return nil, false
}

func (s *Snapshot) completeMessageOrOneofBody(
	filePath string,
	ctx cursorContext,
	compRes *compile.Result,
) []CompletionItem {
	enclosingScope := ctx.lexicalScope
	typeToks := ctx.stmtToks
	hadLabel := false
	if len(ctx.completedToks) > 0 && ctx.completedToks[0].Kind() == token.KindIdent {
		switch ctx.completedToks[0].Text() {
		case "optional", "repeated", "required":
			typeToks = ctx.stmtToks[1:]
			hadLabel = true
		case "export", "local":
			if ctx.allowsVisibility && !stmtFirstIdentFollowedByDot(ctx.tree, ctx.stmtToks) {
				prefix, repSpan, ok := parseSingleIdentPrefixSlot(ctx.tree, ctx.stmtToks[1:], ctx.offset)
				if !ok {
					return nil
				}
				var items []CompletionItem
				for _, kw := range []string{"message", "enum"} {
					if strings.HasPrefix(kw, prefix) {
						items = append(items, CompletionItem{
							Label:       kw,
							InsertText:  kw + " ",
							Kind:        CompletionKeyword,
							KeywordRole: KeywordVisibilityDeclaration,
							Detail:      "visibility-annotated declaration",
							ReplaceSpan: repSpan,
						})
					}
				}
				return items
			}
		case "message", "enum", "oneof", "reserved", "extensions":
			if (ctx.blockKind == cst.KindMessageDecl || ctx.blockKind == cst.KindGroupDecl) &&
				!stmtFirstIdentFollowedByDot(ctx.tree, ctx.stmtToks) {
				return nil
			}
		}
	}

	prefix, repSpan, ok := parseTypeRefPrefixSlot(ctx.tree, typeToks, ctx.offset)
	if !ok {
		return nil
	}
	hasDot := strings.Contains(prefix, ".")

	isProto2 := ctx.tree != nil && ctx.tree.Mode().IsProto2()
	var items []CompletionItem
	if !hasDot {
		items = append(items, buildScalarCompletions(allScalarTypeNames(), prefix, repSpan)...)
		var kws []string
		if hadLabel {
			if isProto2 {
				kws = []string{"group"}
			}
		} else {
			switch ctx.blockKind {
			case cst.KindOneofDecl:
				kws = []string{"option"}
				if isProto2 {
					kws = append(kws, "group")
				}
			case cst.KindExtendDecl:
				kws = []string{"optional", "repeated"}
			default:
				kws = []string{"optional", "repeated", "required", "map", "oneof", "message", "enum", "reserved", "extensions", "extend", "option"}
				if ctx.allowsVisibility {
					kws = append(kws, "export", "local")
				}
			}
		}
		for _, kw := range kws {
			if strings.HasPrefix(kw, prefix) {
				items = append(items, CompletionItem{
					Label:       kw,
					InsertText:  kw,
					Kind:        CompletionKeyword,
					KeywordRole: KeywordMessageMember,
					Detail:      "keyword",
					ReplaceSpan: repSpan,
				})
			}
		}
	}

	var mode syntax.SyntaxMode
	if ctx.tree != nil {
		mode = ctx.tree.Mode()
	}
	forbidBare := func(cand string) bool {
		first := firstIdentSegment(cand)
		if isScalarOrGroupToken(mode, first) {
			return true
		}
		if first == "map" && strings.Contains(cand, ".") {
			return true
		}
		if hadLabel {
			return false
		}
		if isFieldLabelKeyword(first) {
			return true
		}
		switch ctx.blockKind {
		case cst.KindOneofDecl:
			return first == "option"
		case cst.KindExtendDecl:
			return false
		default:
			switch first {
			case "message", "enum", "oneof", "reserved", "extensions", "extend", "option":
				return true
			case "export", "local":
				return ctx.allowsVisibility
			}
			return false
		}
	}

	items = append(items, s.visibleTypeCompletions(filePath, ctx.tree, enclosingScope, prefix, repSpan, true, false, forbidBare, compRes)...)
	sortCompletionItems(items)
	return items
}

func completeEnumBody(ctx cursorContext) []CompletionItem {
	prefix, repSpan, ok := parseSingleIdentPrefixSlot(ctx.tree, ctx.stmtToks, ctx.offset)
	if !ok {
		return nil
	}
	var out []CompletionItem
	for _, kw := range []string{"option", "reserved"} {
		if strings.HasPrefix(kw, prefix) {
			out = append(out, CompletionItem{
				Label:       kw,
				InsertText:  kw,
				Kind:        CompletionKeyword,
				KeywordRole: KeywordEnumMember,
				Detail:      "enum keyword",
				ReplaceSpan: repSpan,
			})
		}
	}
	return out
}

func completeServiceBody(ctx cursorContext) []CompletionItem {
	prefix, repSpan, ok := parseSingleIdentPrefixSlot(ctx.tree, ctx.stmtToks, ctx.offset)
	if !ok {
		return nil
	}
	var out []CompletionItem
	for _, kw := range []string{"rpc", "option"} {
		if strings.HasPrefix(kw, prefix) {
			out = append(out, CompletionItem{
				Label:       kw,
				InsertText:  kw,
				Kind:        CompletionKeyword,
				KeywordRole: KeywordServiceMember,
				Detail:      "service keyword",
				ReplaceSpan: repSpan,
			})
		}
	}
	return out
}

func completeMethodBody(ctx cursorContext) []CompletionItem {
	prefix, repSpan, ok := parseSingleIdentPrefixSlot(ctx.tree, ctx.stmtToks, ctx.offset)
	if !ok || !strings.HasPrefix("option", prefix) {
		return nil
	}
	return []CompletionItem{{
		Label:       "option",
		InsertText:  "option",
		Kind:        CompletionKeyword,
		KeywordRole: KeywordMethodMember,
		Detail:      "method keyword",
		ReplaceSpan: repSpan,
	}}
}

func completeFileTopLevel(ctx cursorContext) []CompletionItem {
	if len(ctx.completedToks) > 0 {
		if ctx.allowsVisibility && len(ctx.completedToks) == 1 && ctx.completedToks[0].Kind() == token.KindIdent &&
			(ctx.completedToks[0].Text() == "export" || ctx.completedToks[0].Text() == "local") {
			prefix, repSpan, ok := parseSingleIdentPrefixSlot(ctx.tree, ctx.stmtToks[1:], ctx.offset)
			if !ok {
				return nil
			}
			var items []CompletionItem
			for _, kw := range []string{"message", "enum"} {
				if strings.HasPrefix(kw, prefix) {
					items = append(items, CompletionItem{
						Label:       kw,
						InsertText:  kw + " ",
						Kind:        CompletionKeyword,
						KeywordRole: KeywordDeclaration,
						Detail:      "declaration",
						ReplaceSpan: repSpan,
					})
				}
			}
			return items
		}
		return nil
	}
	prefix, repSpan, ok := parseSingleIdentPrefixSlot(ctx.tree, ctx.stmtToks, ctx.offset)
	if !ok {
		return nil
	}
	var kws []string
	if ctx.tree != nil {
		syn, okSyn := ctx.tree.View().Syntax()
		ed, okEd := ctx.tree.View().Edition()
		hasSyn := okSyn && syn.Node().Span().Start != repSpan.Start
		hasEd := okEd && ed.Node().Span().Start != repSpan.Start
		if !hasSyn && !hasEd {
			kws = append(kws, "syntax", "edition")
		}
	} else {
		kws = append(kws, "syntax", "edition")
	}
	kws = append(kws, "package", "import", "option", "message", "enum", "service", "extend")
	if ctx.allowsVisibility {
		kws = append(kws, "export", "local")
	}
	var out []CompletionItem
	for _, kw := range kws {
		if strings.HasPrefix(kw, prefix) {
			out = append(out, CompletionItem{
				Label:       kw,
				InsertText:  kw,
				Kind:        CompletionKeyword,
				KeywordRole: KeywordTopLevel,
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
	forbidBare func(string) bool,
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
		if !isExportedCrossFile || seen[d.FullName()] || !s.isValidPartialTypeDescriptor(defFile, d.FullName(), symKind) {
			return
		}
		cand, ok := matchTypeCandidate(d.FullName(), enclosingScope, typedPrefix, forbidBare)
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
			cand, ok := matchTypeCandidate(d.fullName, enclosingScope, typedPrefix, forbidBare)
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

func (s *Snapshot) isValidPartialTypeDescriptor(defFile string, fullName protoreflect.FullName, kind compile.SymbolKind) bool {
	if s == nil {
		return true
	}
	u, err := s.parsedUnit(defFile)
	if err != nil || u == nil || u.tree == nil || len(u.tree.Diagnostics()) == 0 {
		return true
	}
	decls, indices := u.declarationIndices(fullName)
	for _, idx := range indices {
		if decls[idx].kind == kind {
			return true
		}
	}
	return false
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
	forEachEffectiveImport(tree, func(imp effectiveImportDecl) {
		if imp.modifier == syntax.ImportOption && imp.hasPath && imp.unquotedPath != "" {
			out[imp.unquotedPath] = true
		}
	})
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

func firstIdentSegment(s string) string {
	if idx := strings.IndexByte(s, '.'); idx >= 0 {
		return s[:idx]
	}
	return s
}

func isScalarOrGroupToken(mode syntax.SyntaxMode, seg string) bool {
	if _, ok := syntax.LookupScalar(seg); ok {
		return true
	}
	_, repl, ok := syntax.LookupScalarForMode(seg, mode)
	return ok || repl != ""
}

func matchTypeCandidate(fullName, enclosingScope protoreflect.FullName, typedPrefix string, forbidUnrooted func(string) bool) (string, bool) {
	qualifyIfForbidden := func(cand string) string {
		if forbidUnrooted == nil || strings.HasPrefix(cand, ".") || !forbidUnrooted(cand) {
			return cand
		}
		full := string(fullName)
		if !forbidUnrooted(full) {
			return full
		}
		return "." + full
	}
	if strings.HasPrefix(typedPrefix, ".") {
		rooted := "." + string(fullName)
		if strings.HasPrefix(rooted, typedPrefix) {
			return rooted, true
		}
		return "", false
	}
	rawFull := string(fullName)
	rawRel := formatRelativeSymbolName(fullName, enclosingScope)
	fullCand := qualifyIfForbidden(rawFull)
	relCand := qualifyIfForbidden(rawRel)
	if strings.Contains(typedPrefix, ".") {
		// User typed a qualified prefix like `acme.v1.` or `Outer.`: match either
		// rawFull (`acme.v1.User`) or relative suffix from enclosingScope (`Outer.Inner`).
		if strings.HasPrefix(rawFull, typedPrefix) {
			return fullCand, true
		}
		if strings.HasPrefix(rawRel, typedPrefix) {
			return relCand, true
		}
		return "", false
	}
	if strings.HasPrefix(rawRel, typedPrefix) {
		return relCand, true
	}
	if strings.HasPrefix(rawFull, typedPrefix) {
		return fullCand, true
	}
	if typedPrefix != "" && strings.HasPrefix(string(fullName.Name()), typedPrefix) {
		return relCand, true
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
	layout := u.cursorLayout()
	root := layout.treeAtOffset(offset).Root()

	var toks []cst.Token
	if rawTok, ok := root.TokenAtOffset(offset); ok && rawTok.Kind() != token.KindEOF &&
		offset == rawTok.Span().Start && (rawTok.Text() == "(" || rawTok.Text() == "[") {
		toks = append(toks, rawTok)
	}
	if tok, hasTok := cursorTokenAt(root, offset); hasTok && tok.Kind() != token.KindEOF {
		if len(toks) == 0 || toks[0].Span() != tok.Span() {
			toks = append(toks, tok)
		}
	}
	if len(toks) == 0 {
		return nil, nil
	}
	return s.suggestImportsAtTokens(path, u, toks), nil
}

// SuggestedImportsInSpan returns sorted, deduplicated visible .proto import
// paths that would resolve any unresolved type reference, custom option
// extension, or bracketed aggregate extension / `google.protobuf.Any` payload
// overlapping sp in path. When sp is empty (`sp.End <= sp.Start`), it behaves
// identically to SuggestedImports at `sp.Start`.
func (s *Snapshot) SuggestedImportsInSpan(path string, sp span.Span) ([]string, error) {
	if err := source.ValidatePath(path); err != nil {
		return nil, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return nil, err
	}
	start := min(max(0, sp.Start), len(u.src))
	end := min(max(start, sp.End), len(u.src))
	if start == end {
		return s.SuggestedImports(path, start)
	}
	toks := u.cursorLayout().tokensOverlappingSpan(start, end)
	if len(toks) == 0 {
		return nil, nil
	}
	return s.suggestImportsAtTokens(path, u, toks), nil
}

func (s *Snapshot) suggestImportsAtTokens(path string, u *parsedUnit, toks []cst.Token) []string {
	compRes, _, _ := s.compileFilePartial(path)
	layout := u.cursorLayout()
	rtDeps, optDeps := computeCSTImportClosures(path, u.tree, s)
	directOptDeps := directOptionImports(u.tree)
	visiblePaths := s.visibleSlice()
	isVisiblePath := func(p string) bool {
		_, ok := slices.BinarySearch(visiblePaths, p)
		return ok
	}

	suggestOptionPart := func(ownerNode cst.Node, part syntax.OptionNamePart) []string {
		if !part.IsExtension() || part.Text() == "" || ownerNode.IsZero() {
			return nil
		}
		optionsMsgFull, oname, anchor, ok := extractOptionOwnerInfo(layout, ownerNode, part.Node().Span().Start)
		if !ok {
			return nil
		}
		targetExtendee := s.resolveExtendeeBeforeOptionPart(path, u.tree, anchor, optionsMsgFull, oname, part.Node().Span(), compRes)
		if targetExtendee == "" {
			return nil
		}
		if s.resolveOptionExtension(path, u.tree, anchor, nil, targetExtendee, part.Text(), false, compRes) != nil {
			return nil
		}
		anchorScope := firstScopeFromAnchor(anchor)
		return s.collectMatchingExtensionImports(path, part.Text(), anchorScope, targetExtendee, rtDeps, optDeps, isVisiblePath, compRes)
	}

	suggestOptionOwnerExtensions := func(ownerNode cst.Node, maxEnd int) []string {
		var out []string
		for ch := range ownerNode.ChildNodes() {
			if ch.Kind() == cst.KindOptionName {
				oname, _ := syntax.CastOptionName(ch)
				for part := range oname.Parts() {
					if part.Node().Span().End <= maxEnd {
						out = append(out, suggestOptionPart(ownerNode, part)...)
					}
				}
			}
		}
		return out
	}

	findOptionOwner := func(n cst.Node) cst.Node {
		for cur := n; !cur.IsZero(); {
			if cur.Kind() == cst.KindOptionDecl || cur.Kind() == cst.KindOptionAssign {
				return cur
			}
			p, ok := cur.Parent()
			if !ok {
				break
			}
			cur = p
		}
		return cst.Node{}
	}

	type visitedNodeKey struct {
		kind cst.NodeKind
		span span.Span
	}
	visited := make(map[visitedNodeKey]bool)
	var combined []string

	suggestForToken := func(tok cst.Token) []string {
		maxEnd := layout.maxEndForOffset(tok.Span().Start)
		for anc := range tokAncestorChain(tok) {
			vk := visitedNodeKey{kind: anc.Kind(), span: anc.Span()}
			switch anc.Kind() {
			case cst.KindTypeRef:
				if anc.Span().End > maxEnd {
					return nil
				}
				if visited[vk] {
					return nil
				}
				visited[vk] = true
				tr, _ := syntax.CastTypeRef(anc)
				if _, isSc := tr.Scalar(u.tree.Mode()); isSc {
					return nil
				}
				rawRef := tr.Text()
				if rawRef == "" {
					return nil
				}
				allowEnums := true
				lookupMode := compile.LookupTypes
				cont := resolveCursorContainmentWithLayout(layout, anc.Span().Start)
				enclosingScope := cont.lexicalScope
				if p, pOK := anc.Parent(); pOK {
					switch p.Kind() {
					case cst.KindExtendDecl:
						allowEnums = false
						lookupMode = compile.LookupAll
					case cst.KindMethodType:
						allowEnums = false
						lookupMode = compile.LookupAll
						if cont.hasServiceScope {
							enclosingScope = cont.serviceScope
						}
					}
				}
				if compRes != nil && compRes.Symbols() != nil {
					res := compRes.Symbols().Resolve(path, rtDeps, optDeps, rawRef, scopeAnchorFor(enclosingScope, ""), lookupMode, false)
					if res.Status == compile.LookupOK && res.Symbol != nil &&
						(res.Symbol.Kind == compile.SymbolMessage || (allowEnums && res.Symbol.Kind == compile.SymbolEnum)) {
						return nil
					}
				}
				return s.collectMatchingRuntimeTypeImports(path, rawRef, enclosingScope, allowEnums, lookupMode, rtDeps, optDeps, directOptDeps, isVisiblePath, compRes)

			case cst.KindOptionNamePart:
				if anc.Span().End > maxEnd {
					return nil
				}
				part, _ := syntax.CastOptionNamePart(anc)
				if !part.IsExtension() || part.Text() == "" {
					continue
				}
				if visited[vk] {
					return nil
				}
				visited[vk] = true
				return suggestOptionPart(findOptionOwner(anc), part)

			case cst.KindOptionName:
				if visited[vk] {
					return nil
				}
				visited[vk] = true
				owner := findOptionOwner(anc)
				oname, _ := syntax.CastOptionName(anc)
				var out []string
				for part := range oname.Parts() {
					if part.Node().Span().End <= maxEnd {
						out = append(out, suggestOptionPart(owner, part)...)
					}
				}
				return out

			case cst.KindOptionDecl, cst.KindOptionAssign:
				if visited[vk] {
					return nil
				}
				visited[vk] = true
				return suggestOptionOwnerExtensions(anc, maxEnd)

			case cst.KindCompactOptions:
				if tok.Kind() != token.KindSymbol || tok.Text() != "[" || anc.Span().End > maxEnd {
					return nil
				}
				if visited[vk] {
					return nil
				}
				visited[vk] = true
				var out []string
				for ch := range anc.ChildNodes() {
					if ch.Kind() == cst.KindOptionAssign {
						out = append(out, suggestOptionOwnerExtensions(ch, maxEnd)...)
					}
				}
				return out

			case cst.KindMessageFieldName:
				if anc.Span().End > maxEnd {
					return nil
				}
				fname, _ := syntax.CastMessageFieldName(anc)
				if !fname.IsBracketed() {
					continue
				}
				if visited[vk] {
					return nil
				}
				visited[vk] = true
				urlPrefix, fullType := fname.SplitBracketed()
				curMD := s.resolveEnclosingAggregateDescriptor(path, layout, anc, compRes)
				if urlPrefix != "" {
					if (urlPrefix != "type.googleapis.com/" && urlPrefix != "type.googleprod.com/") ||
						(curMD != nil && curMD.FullName() != "google.protobuf.Any") {
						return nil
					}
					cleanType := strings.TrimPrefix(fullType, ".")
					if cleanType == "" {
						return nil
					}
					if compRes != nil && compRes.Symbols() != nil {
						res := compRes.Symbols().Resolve(path, rtDeps, optDeps, "."+cleanType, "", compile.LookupAll, false)
						if res.Status == compile.LookupOK && res.Symbol != nil && res.Symbol.Kind == compile.SymbolMessage {
							return nil
						}
					}
					return s.collectMatchingRuntimeTypeImports(path, "."+cleanType, "", false, compile.LookupAll, rtDeps, optDeps, directOptDeps, isVisiblePath, compRes)
				}
				if curMD == nil || fullType == "" {
					return nil
				}
				if s.resolveOptionExtension(path, u.tree, curMD.FullName(), curMD, curMD.FullName(), fullType, false, compRes) != nil {
					return nil
				}
				cands := s.collectMatchingExtensionImports(path, fullType, curMD.FullName().Parent(), curMD.FullName(), rtDeps, optDeps, isVisiblePath, compRes)
				if descriptor.IsMessageSetDescriptor(curMD) {
					if compRes != nil && compRes.Symbols() != nil {
						res := compRes.Symbols().Resolve(path, rtDeps, optDeps, fullType, curMD.FullName(), compile.LookupAll, false)
						if res.Status == compile.LookupOK && res.Symbol != nil && res.Symbol.Kind == compile.SymbolMessage {
							if isMessageSetExtensionMessage(s.findMessageDescriptor(res.Symbol.FullName, compRes), curMD.FullName()) {
								return nil
							}
						}
					}
					cands = append(cands, s.collectMatchingMessageSetImports(path, fullType, curMD.FullName().Parent(), curMD.FullName(), rtDeps, optDeps, directOptDeps, isVisiblePath, compRes)...)
				}
				return cands
			}
		}
		return nil
	}

	for _, tok := range toks {
		combined = append(combined, suggestForToken(tok)...)
	}
	if len(combined) == 0 {
		return nil
	}
	slices.Sort(combined)
	return slices.Compact(combined)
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
	layout cursorTreeLayout,
	fnameNode cst.Node,
	compRes *compile.Result,
) protoreflect.MessageDescriptor {
	tree := layout.origTree
	if tree == nil {
		return nil
	}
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
	optionsMsgFull, oname, anchor, hasOpt := extractOptionOwnerInfo(layout, ownerNode, fnameNode.Span().Start)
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
		var symKind compile.SymbolKind
		switch x := d.(type) {
		case protoreflect.MessageDescriptor:
			if x.IsMapEntry() {
				return
			}
			if dm, ok := x.(*descriptor.Message); ok && dm.EffectiveVisibility() == descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
				return
			}
			symKind = compile.SymbolMessage
		case protoreflect.EnumDescriptor:
			if !allowEnums {
				return
			}
			if de, ok := x.(*descriptor.Enum); ok && de.EffectiveVisibility() == descriptorpb.SymbolVisibility_VISIBILITY_LOCAL {
				return
			}
			symKind = compile.SymbolEnum
		default:
			return
		}
		if !s.isValidPartialTypeDescriptor(defFile, d.FullName(), symKind) {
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
