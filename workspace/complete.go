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
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
	"github.com/greatliontech/protoc-go/wkt"
	"google.golang.org/protobuf/reflect/protoreflect"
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
	ctx := analyzeCursorWithPkg(u.tree, u.effectivePackage(), offset)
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
		for _, imp := range u.effectiveImports() {
			if imp.hasPath && containsSpan(imp.pathSpan, tokAt.Span()) {
				inImport = true
				break
			}
		}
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
		for _, imp := range u.effectiveImports() {
			if imp.declSpan.Start != impStart {
				continue
			}
			if imp.modifier != syntax.ImportNone && len(ctx.completedToks) < 2 {
				continue
			}
			if imp.hasPath && imp.pathSpan.Start >= offset {
				end = max(end, imp.declSpan.End)
			}
		}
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

	isAcceptedMod := func(modTok cst.Token) bool {
		return isValidImportModifier(modTok.Text(), mode) ||
			(!hasNewlineBetweenAdjacentTokens(ctx.stmtToks[0], modTok) && isAnyImportModifier(modTok.Text()))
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
			if isAcceptedMod(t1) {
				return buildQuotedPathItems(trailingImportReplaceSpan()), true
			}
			return nil, true
		default:
			return nil, true
		}

	case 2:
		if rest[0].Kind() == token.KindIdent && isAcceptedMod(rest[0]) &&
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
				return buildScalarCompletions(syntax.MapKeyScalarTypeNames(), prefix, repSpan), true
			}
			prefix, repSpan, ok := parseTypeRefPrefixSlot(ctx.tree, stmtToks[commaIdx+1:], offset)
			if !ok {
				return nil, true
			}
			items := buildScalarCompletions(syntax.ScalarTypeNames(), prefix, repSpan)
			items = append(items, s.visibleTypeCompletions(filePath, ctx.tree, enclosingScope, prefix, repSpan, true, false, compile.LookupTypes, forbidScalarOnly, compRes)...)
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
		items := s.visibleTypeCompletions(filePath, ctx.tree, enclosingScope, prefix, repSpan, false, true, compile.LookupAll, forbidScalarOnly, compRes)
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
			rpcScope := enclosingScope
			if ctx.hasServiceScope {
				rpcScope = ctx.serviceScope
			}
			items = append(items, s.visibleTypeCompletions(filePath, ctx.tree, rpcScope, prefix, repSpan, false, false, compile.LookupAll, forbidMethodType, compRes)...)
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
		items = append(items, buildScalarCompletions(syntax.ScalarTypeNames(), prefix, repSpan)...)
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

	items = append(items, s.visibleTypeCompletions(filePath, ctx.tree, enclosingScope, prefix, repSpan, true, false, compile.LookupTypes, forbidBare, compRes)...)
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
	lookupMode compile.ResolveMode,
	forbidBare func(string) bool,
	compRes *compile.Result,
) []CompletionItem {
	rtDeps, optDeps := computeCSTImportClosures(filePath, tree, s)
	anchor := descriptor.ScopeAnchor(enclosingScope, "")
	directOptDeps := s.directOptionImports(filePath, tree)
	visiblePaths := s.visibleSlice()
	isVisiblePath := func(p string) bool {
		_, ok := slices.BinarySearch(visiblePaths, p)
		return ok
	}
	forbidType := func(defPkg, symFull protoreflect.FullName, symKind compile.SymbolKind, defFile string, unimported bool) func(string) bool {
		return func(cand string) bool {
			if forbidBare != nil && forbidBare(cand) {
				return true
			}
			return !s.willResolveCandidate(defFile, defPkg, symFull, symKind, unimported, anchor, enclosingScope, cand, lookupMode, compRes, filePath, rtDeps, optDeps, false)
		}
	}
	seen := make(map[protoreflect.FullName]bool)
	fileDescByPath := make(map[string]protoreflect.FileDescriptor)
	var out []CompletionItem

	descriptorSymKind := func(d protoreflect.Descriptor) (CompletionKind, compile.SymbolKind, bool) {
		switch x := d.(type) {
		case protoreflect.MessageDescriptor:
			if x.IsMapEntry() {
				return 0, 0, false
			}
			return CompletionMessageType, compile.SymbolMessage, true
		case protoreflect.EnumDescriptor:
			return CompletionEnumType, compile.SymbolEnum, true
		default:
			return 0, 0, false
		}
	}

	considerDescriptor := func(d protoreflect.Descriptor, defFile string, kind CompletionKind, symKind compile.SymbolKind, unimported bool) {
		if symKind == compile.SymbolEnum && !includeEnums {
			return
		}
		if seen[d.FullName()] || !s.isTypeDescriptorVisibleToCaller(filePath, defFile, d, symKind) {
			return
		}
		cand, ok := matchScopedSymbolCandidate(d.FullName(), enclosingScope, typedPrefix, scopedCandidateRelative, forbidType(d.ParentFile().Package(), d.FullName(), symKind, defFile, unimported))
		if !ok {
			return
		}
		seen[d.FullName()] = true

		detail, imp := formatAutoImportDetail(string(d.FullName()), filePath, defFile, unimported)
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

	walkFile := func(fd protoreflect.FileDescriptor, unimported bool) {
		if fd == nil {
			return
		}
		defFile := fd.Path()
		if fileDescByPath[defFile] != nil {
			return
		}
		fileDescByPath[defFile] = fd
		considerOnce := func(d protoreflect.Descriptor) {
			kind, symKind, ok := descriptorSymKind(d)
			if !ok {
				return
			}
			considerDescriptor(d, defFile, kind, symKind, unimported)
		}
		enums := fd.Enums()
		for i := range enums.Len() {
			considerOnce(enums.Get(i))
		}
		descriptor.ForEachMessageInFile(fd, func(md protoreflect.MessageDescriptor) bool {
			considerOnce(md)
			mEnums := md.Enums()
			for i := range mEnums.Len() {
				considerOnce(mEnums.Get(i))
			}
			return true
		})
	}

	addCSTDeclsFromFile := func(depPath string, defPkg protoreflect.FullName, decls []cstDeclEntry, depTree *syntax.Tree, unimported bool) {
		if depPath != filePath && fileDescByPath[depPath] == nil {
			if fd := s.compiledFeaturesDescriptor(depPath, depTree); fd != nil {
				walkFile(fd, unimported)
			}
		}
		claimedInFile := make(map[protoreflect.FullName]bool, len(decls))
		fd := fileDescByPath[depPath]
		for _, d := range decls {
			if claimedInFile[d.fullName] {
				continue
			}
			claimedInFile[d.fullName] = true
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
			cand, ok := matchScopedSymbolCandidate(d.fullName, enclosingScope, typedPrefix, scopedCandidateRelative, forbidType(defPkg, d.fullName, d.kind, depPath, unimported))
			if !ok || fileDescriptorHasType(fd, d.fullName, true) {
				continue
			}
			if depPath != filePath && !isCSTCrossFileVisibleWithDesc(d.node, depTree, fd) {
				continue
			}
			seen[d.fullName] = true
			detail, imp := formatAutoImportDetail(string(d.fullName), filePath, depPath, unimported)
			out = append(out, CompletionItem{
				Label:         cand,
				InsertText:    cand,
				Kind:          kind,
				Detail:        detail,
				Documentation: extractDeclarationDoc(d.node),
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
		depU, err := s.parsedUnit(depPath)
		if err != nil {
			continue
		}
		addCSTDeclsFromFile(depPath, depU.effectivePackage(), depU.declarations(), depU.tree, false)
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
		if wsU, err := s.parsedUnit(wsPath); err == nil {
			addCSTDeclsFromFile(wsPath, wsU.effectivePackage(), wsU.declarations(), wsU.tree, true)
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
			addCSTDeclsFromFile(roU.path, roU.effectivePackage(), roU.declarations(), roU.tree, true)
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

func fileDescriptorHasType(fd protoreflect.FileDescriptor, fn protoreflect.FullName, allowEnums bool) bool {
	if fd == nil || fd.IsPlaceholder() || fn == "" {
		return false
	}
	rel := string(fn)
	if pkg := string(fd.Package()); pkg != "" {
		if len(rel) <= len(pkg) || !strings.HasPrefix(rel, pkg) || rel[len(pkg)] != '.' {
			return false
		}
		rel = rel[len(pkg)+1:]
	}
	msgs := fd.Messages()
	enums := fd.Enums()
	for {
		seg, rest, hasDot := strings.Cut(rel, ".")
		if seg == "" {
			return false
		}
		name := protoreflect.Name(seg)
		if !hasDot {
			if md := msgs.ByName(name); md != nil && !md.IsMapEntry() {
				return true
			}
			return allowEnums && enums.ByName(name) != nil
		}
		md := msgs.ByName(name)
		if md == nil {
			return false
		}
		msgs = md.Messages()
		enums = md.Enums()
		rel = rest
	}
}

func formatAutoImportDetail(baseDetail, callerFile, defFile string, unimported bool) (detail, importPath string) {
	if unimported && defFile != "" && defFile != callerFile {
		return fmt.Sprintf("%s (import %q)", baseDetail, defFile), defFile
	}
	return baseDetail, ""
}

func formatExtensionCompletionDetail(
	extendeeFull protoreflect.FullName,
	typeSig string,
	callerFile string,
	defFile string,
	unimported bool,
) (detail, importPath string) {
	if unimported && defFile != "" && defFile != callerFile {
		return fmt.Sprintf("extends %s (%s, import %q)", extendeeFull, typeSig, defFile), defFile
	}
	return fmt.Sprintf("extends %s (%s)", extendeeFull, typeSig), ""
}

func hasExplicitProtoMetaPrefix(typedPrefix string) bool {
	clean := strings.TrimPrefix(typedPrefix, ".")
	return strings.HasPrefix(clean, "google.protobuf") || strings.HasPrefix(clean, "pb.")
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

type scopedCandidateMode uint8

const (
	scopedCandidateRelative scopedCandidateMode = iota
	scopedCandidateBracket
)

func matchScopedSymbolCandidate(
	fullName protoreflect.FullName,
	enclosingScope protoreflect.FullName,
	typedPrefix string,
	mode scopedCandidateMode,
	forbid func(string) bool,
) (string, bool) {
	if fullName == "" {
		return "", false
	}
	isRejected := func(c string) bool {
		return forbid != nil && forbid(c)
	}
	rawFull := string(fullName)
	if strings.HasPrefix(typedPrefix, ".") {
		if mode != scopedCandidateRelative {
			return "", false
		}
		rooted := "." + rawFull
		if strings.HasPrefix(rooted, typedPrefix) && !isRejected(rooted) {
			return rooted, true
		}
		return "", false
	}

	var outward []string
	for cur := enclosingScope; cur != ""; cur = cur.Parent() {
		pref := string(cur) + "."
		if strings.HasPrefix(rawFull, pref) {
			outward = append(outward, strings.TrimPrefix(rawFull, pref))
		}
	}
	outward = append(outward, rawFull)

	prefOrder := make([]string, 0, len(outward))
	if mode == scopedCandidateBracket {
		for i := len(outward) - 1; i >= 0; i-- {
			prefOrder = append(prefOrder, outward[i])
		}
	} else {
		prefOrder = append(prefOrder, outward[0])
		for i := len(outward) - 1; i >= 1; i-- {
			prefOrder = append(prefOrder, outward[i])
		}
	}

	for _, c := range prefOrder {
		if strings.HasPrefix(c, typedPrefix) && !isRejected(c) {
			return c, true
		}
	}
	if typedPrefix == "" {
		if mode == scopedCandidateRelative {
			if rooted := "." + rawFull; !isRejected(rooted) {
				return rooted, true
			}
		}
		return "", false
	}

	qualDot := ""
	if lastDot := strings.LastIndexByte(typedPrefix, '.'); lastDot >= 0 {
		qualDot = typedPrefix[:lastDot+1]
	}
	for i, c := range outward {
		if !strings.HasPrefix(c, qualDot) {
			continue
		}
		if strings.HasPrefix(c, typedPrefix) {
			tail := outward[i+1:]
			for k := len(tail) - 1; k >= 0; k-- {
				if !isRejected(tail[k]) {
					return tail[k], true
				}
			}
			if mode == scopedCandidateRelative {
				if rooted := "." + rawFull; !isRejected(rooted) {
					return rooted, true
				}
			}
			return "", false
		}
		break
	}

	if strings.HasPrefix(string(fullName.Name()), typedPrefix) {
		for _, c := range prefOrder {
			if !isRejected(c) {
				return c, true
			}
		}
		if mode == scopedCandidateRelative {
			if rooted := "." + rawFull; !isRejected(rooted) {
				return rooted, true
			}
		}
	}
	return "", false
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
	root := u.tree.Root()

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
	toks := tokensOverlappingSpan(u.tree, start, end)
	if len(toks) == 0 {
		return nil, nil
	}
	return s.suggestImportsAtTokens(path, u, toks), nil
}

func tokensOverlappingSpan(tree *syntax.Tree, start, end int) []cst.Token {
	if tree == nil || end <= start {
		return nil
	}
	var out []cst.Token
	for tok := range tree.Root().Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		sp := tok.Span()
		if sp.End <= start {
			continue
		}
		if sp.Start >= end {
			break
		}
		out = append(out, tok)
	}
	return out
}

func (s *Snapshot) suggestImportsAtTokens(path string, u *parsedUnit, toks []cst.Token) []string {
	compRes, _, _ := s.compileFilePartial(path)
	pkg := u.effectivePackage()
	rtDeps, optDeps := computeCSTImportClosures(path, u.tree, s)
	directOptDeps := s.directOptionImports(path, u.tree)
	visiblePaths := s.visibleSlice()
	isVisiblePath := func(p string) bool {
		_, ok := slices.BinarySearch(visiblePaths, p)
		return ok
	}

	suggestOptionPart := func(ownerNode cst.Node, part syntax.OptionNamePart) []string {
		if !part.IsExtension() || part.Text() == "" || ownerNode.IsZero() {
			return nil
		}
		optionsMsgFull, oname, anchor, ok := extractOptionOwnerInfo(u.tree, pkg, ownerNode, part.Node().Span().Start)
		if !ok {
			return nil
		}
		targetExtendee, targetMD := s.resolveExtendeeBeforeOptionPart(path, u.tree, anchor, optionsMsgFull, oname, part.Node().Span(), compRes)
		if targetExtendee == "" {
			return nil
		}
		if s.resolveParenthesizedOptionPart(path, u.tree, anchor, targetMD, targetExtendee, part.Text(), false, compRes) != nil {
			return nil
		}
		anchorScope := descriptor.FirstScopeFromAnchor(anchor)
		imps := s.collectMatchingExtensionImports(path, part.Text(), anchor, anchorScope, targetExtendee, rtDeps, optDeps, directOptDeps, isVisiblePath, compRes)
		if targetMD != nil {
			defFile := descriptorFilePath(targetMD)
			if defFile != "" && defFile != path && !rtDeps[defFile] && !directOptDeps[defFile] &&
				s.isTypeDescriptorVisibleToCaller(path, defFile, targetMD, compile.SymbolMessage) {
				if fd := s.resolveParenthesizedOptionPart(path, u.tree, anchor, targetMD, targetExtendee, part.Text(), true, compRes); fd != nil &&
					!fd.IsExtension() &&
					s.willResolveAfterRuntimeImport(defFile, fd.ParentFile().Package(), fd.FullName(), compile.SymbolField, anchor, anchorScope, part.Text(), compile.LookupAll, compRes, path, rtDeps, optDeps, true) {
					imps = append(imps, defFile)
					slices.Sort(imps)
					imps = slices.Compact(imps)
				}
			}
		}
		return imps
	}

	suggestOptionOwnerExtensions := func(ownerNode cst.Node) []string {
		var out []string
		for ch := range ownerNode.ChildNodes() {
			if ch.Kind() == cst.KindOptionName {
				oname, _ := syntax.CastOptionName(ch)
				for part := range oname.Parts() {
					out = append(out, suggestOptionPart(ownerNode, part)...)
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

	resolveVisibleType := func(
		rawRef string,
		anchor protoreflect.FullName,
		lookupMode compile.ResolveMode,
		allowEnums bool,
		allowOpt bool,
		enforceVisibility bool,
	) (*compile.Symbol, bool) {
		if compRes == nil || compRes.Symbols() == nil {
			return nil, false
		}
		res := compRes.Symbols().Resolve(path, rtDeps, optDeps, rawRef, anchor, lookupMode, allowOpt)
		if res.Status == compile.LookupOK &&
			res.Symbol != nil &&
			!res.Symbol.IsMapEntry &&
			(res.Symbol.Kind == compile.SymbolMessage || (allowEnums && res.Symbol.Kind == compile.SymbolEnum)) &&
			s.fileHasVisibleKind(path, res.Symbol.File, res.Symbol.FullName, res.Symbol.Kind, enforceVisibility, compRes) {
			return res.Symbol, true
		}
		return nil, false
	}

	suggestForToken := func(tok cst.Token) []string {
		for anc := range tokAncestorChain(tok) {
			vk := visitedNodeKey{kind: anc.Kind(), span: anc.Span()}
			switch anc.Kind() {
			case cst.KindTypeRef:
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
				cont := resolveCursorContainmentWithPkg(u.tree, pkg, anc.Span().Start)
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
				if _, ok := resolveVisibleType(rawRef, descriptor.ScopeAnchor(enclosingScope, ""), lookupMode, allowEnums, false, true); ok {
					return nil
				}
				return s.collectMatchingRuntimeTypeImports(path, rawRef, enclosingScope, allowEnums, lookupMode, rtDeps, optDeps, directOptDeps, isVisiblePath, compRes)

			case cst.KindOptionNamePart:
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
					out = append(out, suggestOptionPart(owner, part)...)
				}
				return out

			case cst.KindOptionDecl, cst.KindOptionAssign:
				if visited[vk] {
					return nil
				}
				visited[vk] = true
				return suggestOptionOwnerExtensions(anc)

			case cst.KindCompactOptions:
				if tok.Kind() != token.KindSymbol || tok.Text() != "[" {
					return nil
				}
				if visited[vk] {
					return nil
				}
				visited[vk] = true
				var out []string
				for ch := range anc.ChildNodes() {
					if ch.Kind() == cst.KindOptionAssign {
						out = append(out, suggestOptionOwnerExtensions(ch)...)
					}
				}
				return out

			case cst.KindMessageFieldName:
				fname, _ := syntax.CastMessageFieldName(anc)
				if !fname.IsBracketed() {
					continue
				}
				if visited[vk] {
					return nil
				}
				visited[vk] = true
				urlPrefix, fullType := fname.SplitBracketed()
				curMD := s.resolveEnclosingAggregateDescriptor(path, u.tree, pkg, anc, compRes)
				if urlPrefix != "" {
					if !descriptor.IsStandardAnyTypeURLDomain(urlPrefix) ||
						(curMD != nil && curMD.FullName() != descriptor.AnyFullName) {
						return nil
					}
					cleanType := strings.TrimPrefix(fullType, ".")
					if cleanType == "" {
						return nil
					}
					if _, ok := resolveVisibleType("."+cleanType, "", compile.LookupAll, false, false, false); ok {
						return nil
					}
					return s.collectMatchingRuntimeTypeImports(path, "."+cleanType, "", false, compile.LookupAll, rtDeps, optDeps, directOptDeps, isVisiblePath, compRes)
				}
				if curMD == nil || fullType == "" {
					return nil
				}
				if s.resolveOptionExtension(path, u.tree, curMD.FullName(), curMD, curMD.FullName(), fullType, false, compRes) != nil {
					return nil
				}
				cands := s.collectMatchingExtensionImports(path, fullType, curMD.FullName(), curMD.FullName().Parent(), curMD.FullName(), rtDeps, optDeps, directOptDeps, isVisiblePath, compRes)
				if descriptor.IsMessageSetDescriptor(curMD) {
					if sym, ok := resolveVisibleType(fullType, curMD.FullName(), compile.LookupAll, false, true, false); ok &&
						isMessageSetExtensionMessage(s.findMessageDescriptorInFile(sym.File, sym.FullName, compRes), curMD.FullName()) {
						return nil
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
) (protoreflect.FullName, protoreflect.MessageDescriptor) {
	curMsg := s.lookupOptionsMessageDescriptorForFile(filePath, tree, optionsMsgFull, compRes)
	curMsgFull := optionsMsgFull
	atRoot := true
	for p := range oname.Parts() {
		if p.Node().Span() == targetPartSpan {
			return curMsgFull, curMsg
		}
		rawPart := p.Text()
		if rawPart == "" {
			return "", nil
		}
		if p.IsExtension() {
			if !atRoot && curMsg == nil {
				return "", nil
			}
			extFD := s.resolveParenthesizedOptionPart(filePath, tree, anchor, curMsg, curMsgFull, rawPart, true, compRes)
			if extFD == nil || extFD.Message() == nil || extFD.Cardinality() == protoreflect.Repeated {
				return "", nil
			}
			curMsg = extFD.Message()
			curMsgFull = curMsg.FullName()
			atRoot = false
		} else {
			if atRoot && rawPart == "features" {
				curMsgFull = "google.protobuf.FeatureSet"
				curMsg = s.lookupOptionsMessageDescriptorForFile(filePath, tree, curMsgFull, compRes)
				atRoot = false
				continue
			}
			if curMsg == nil {
				return "", nil
			}
			fd := curMsg.Fields().ByName(protoreflect.Name(rawPart))
			if fd == nil {
				fd = curMsg.Fields().ByTextName(rawPart)
			}
			if fd == nil || fd.Message() == nil || fd.Cardinality() == protoreflect.Repeated {
				return "", nil
			}
			curMsg = fd.Message()
			curMsgFull = curMsg.FullName()
			atRoot = false
		}
	}
	return "", nil
}

func (s *Snapshot) resolveEnclosingAggregateDescriptor(
	filePath string,
	tree *syntax.Tree,
	pkg protoreflect.FullName,
	fnameNode cst.Node,
	compRes *compile.Result,
) protoreflect.MessageDescriptor {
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
	optionsMsgFull, oname, anchor, hasOpt := extractOptionOwnerInfo(tree, pkg, ownerNode, fnameNode.Span().Start)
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

type pubClosureFile struct {
	path string
	pkg  protoreflect.FullName
}

func (s *Snapshot) publicImportClosure(defFile string, defPkg protoreflect.FullName) []pubClosureFile {
	nodes := make(map[string]importGraphNode)
	pubChildren := make(map[string][]string)
	s.walkImportClosure(
		[]string{defFile},
		func(parent importGraphNode, depPath string, mod syntax.ImportModifier) bool {
			if mod != syntax.ImportPublic {
				return false
			}
			pubChildren[parent.path] = append(pubChildren[parent.path], depPath)
			return true
		},
		func(node importGraphNode) bool {
			nodes[node.path] = node
			return true
		},
	)
	out := make([]pubClosureFile, 0, len(nodes))
	emitted := make(map[string]bool, len(nodes))
	var emit func(p string)
	emit = func(p string) {
		if emitted[p] {
			return
		}
		emitted[p] = true
		for _, depPath := range pubChildren[p] {
			emit(depPath)
		}
		n := nodes[p]
		switch {
		case n.unit != nil:
			out = append(out, pubClosureFile{path: p, pkg: n.unit.effectivePackage()})
		case n.prebuilt != nil:
			out = append(out, pubClosureFile{path: p, pkg: n.prebuilt.Package()})
		case p == defFile:
			out = append(out, pubClosureFile{path: p, pkg: defPkg})
		}
	}
	emit(defFile)
	return out
}

func earliestCSTMapEntryStart(u *parsedUnit, parent protoreflect.FullName, entryName string) (int, bool) {
	pDecls, pIndices := u.declarationIndices(parent)
	for _, pIdx := range pIndices {
		pd := pDecls[pIdx]
		if pd.kind != compile.SymbolMessage {
			continue
		}
		hasMap := false
		mapSpanStart := 0
		compile.WalkMessageMembers(pd.node, compile.MessageMemberVisitor{
			OnField: func(fd syntax.FieldDecl, _ *compile.OneofMemberContext) {
				if hasMap {
					return
				}
				if _, isMap := fd.MapType(); !isMap {
					return
				}
				if nm, hasName := fd.NameToken(); hasName && descriptor.MapEntryName(nm.Text()) == entryName {
					fieldFull := descriptor.JoinFullName(parent, nm.Text())
					if fDecls, fIndices := u.declarationIndices(fieldFull); len(fIndices) > 0 && fDecls[fIndices[0]].node == fd.Node() {
						hasMap = true
						mapSpanStart = fd.Node().Span().Start
					}
				}
			},
		})
		if hasMap {
			return mapSpanStart, true
		}
	}
	return 0, false
}

func lookupCSTSymbolInUnit(u *parsedUnit, fn protoreflect.FullName) (compile.SymbolKind, bool, bool) {
	decls, indices := u.declarationIndices(fn)
	entryName := string(fn.Name())
	if parent := fn.Parent(); parent != "" && strings.HasSuffix(entryName, "Entry") {
		if mapSpanStart, hasMap := earliestCSTMapEntryStart(u, parent, entryName); hasMap &&
			(len(indices) == 0 || mapSpanStart < decls[indices[0]].node.Span().Start) {
			return compile.SymbolMessage, true, true
		}
	}
	if len(indices) > 0 {
		d0 := decls[indices[0]]
		if d0.node.Kind() == cst.KindGroupDecl {
			for _, idx := range indices {
				if decls[idx].node == d0.node && decls[idx].kind == compile.SymbolMessage {
					return compile.SymbolMessage, false, true
				}
			}
		}
		return d0.kind, false, true
	}
	return 0, false, false
}

func (s *Snapshot) lookupNonSymsSymbolInFile(filePath string, fn protoreflect.FullName) (compile.SymbolKind, bool, bool) {
	if s == nil || filePath == "" || fn == "" {
		return 0, false, false
	}
	if u, err := s.parsedUnit(filePath); err == nil {
		return lookupCSTSymbolInUnit(u, fn)
	}
	if fd, ok := s.prebuiltDescriptor(filePath); ok {
		if cands := descriptor.ResolveDescriptorsInFiles([]protoreflect.FileDescriptor{fd}, fn); len(cands) > 0 {
			md, isMD := cands[0].(protoreflect.MessageDescriptor)
			return descriptorToSymbolKind(cands[0], 0), isMD && md.IsMapEntry(), true
		}
	}
	return 0, false, false
}

func isDefPackageAncestor(anc, defPkg protoreflect.FullName) bool {
	return defPkg != "" && (anc == defPkg || strings.HasPrefix(string(defPkg), string(anc)+"."))
}

func canContainSymbolFromFile(sym *compile.Symbol, anc, defPkg protoreflect.FullName, defFile string) bool {
	if sym == nil {
		return true
	}
	if isDefPackageAncestor(anc, defPkg) {
		return sym.Kind.IsPackage()
	}
	return sym.Kind == compile.SymbolMessage && defFile != "" && sym.File == defFile
}

func (s *Snapshot) isOccupiedInClosure(
	symFull protoreflect.FullName,
	defFile string,
	pubClosure []pubClosureFile,
) bool {
	for _, pf := range pubClosure {
		if pf.path == defFile {
			continue
		}
		if isDefPackageAncestor(symFull, pf.pkg) {
			return true
		}
		if _, _, ok := s.lookupNonSymsSymbolInFile(pf.path, symFull); ok {
			return true
		}
	}
	return false
}

func (s *Snapshot) hasConflictingAncestor(
	syms *compile.SymbolTable,
	callerFile, defFile string,
	defPkg, symFull protoreflect.FullName,
	rtDeps, optDeps map[string]bool,
	allowOpt bool,
	pubClosure []pubClosureFile,
) bool {
	for anc := symFull.Parent(); anc != ""; anc = anc.Parent() {
		if syms != nil {
			if res := syms.Resolve(callerFile, rtDeps, optDeps, "."+string(anc), "", compile.LookupAll, allowOpt); res.Status == compile.LookupOK && !canContainSymbolFromFile(res.Symbol, anc, defPkg, defFile) {
				return true
			}
		}
		isPkgAnc := isDefPackageAncestor(anc, defPkg)
		for _, pf := range pubClosure {
			if pf.path != defFile {
				if _, _, ok := s.lookupNonSymsSymbolInFile(pf.path, anc); ok {
					return true
				}
				if !isPkgAnc && isDefPackageAncestor(anc, pf.pkg) {
					return true
				}
			} else if !isPkgAnc {
				if kind, isMap, ok := s.lookupNonSymsSymbolInFile(defFile, anc); ok && (kind != compile.SymbolMessage || isMap) {
					return true
				}
			}
		}
	}
	return false
}

func matchesResolvedSymbol(
	res compile.LookupResult,
	symFull protoreflect.FullName,
	symKind compile.SymbolKind,
	defFile string,
) bool {
	return res.Status == compile.LookupOK &&
		res.Symbol != nil &&
		!res.Symbol.IsMapEntry &&
		res.Symbol.FullName == symFull &&
		res.Symbol.Kind == symKind &&
		res.Symbol.File == defFile
}

func isOccupiedByOtherFile(occupied compile.LookupResult, defFile string) bool {
	return occupied.Status == compile.LookupOK &&
		occupied.Symbol != nil &&
		(defFile == "" || occupied.Symbol.File != defFile)
}

func addOptDepsExcept(dst, optDeps map[string]bool, defFile string) {
	for k, v := range optDeps {
		if v && k != defFile {
			dst[k] = true
		}
	}
}

func (s *Snapshot) willResolveCandidate(
	defFile string,
	defPkg protoreflect.FullName,
	symFull protoreflect.FullName,
	symKind compile.SymbolKind,
	unimported bool,
	anchor protoreflect.FullName,
	enclosingScope protoreflect.FullName,
	cand string,
	lookupMode compile.ResolveMode,
	compRes *compile.Result,
	callerFile string,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	allowOpt bool,
) bool {
	if unimported {
		return s.willResolveAfterRuntimeImport(defFile, defPkg, symFull, symKind, anchor, enclosingScope, cand, lookupMode, compRes, callerFile, rtDeps, optDeps, allowOpt)
	}
	preRtDeps := rtDeps
	if len(optDeps) > 0 {
		preRtDeps = make(map[string]bool, len(rtDeps)+len(optDeps))
		for k, v := range rtDeps {
			if v {
				preRtDeps[k] = true
			}
		}
		addOptDepsExcept(preRtDeps, optDeps, defFile)
	}
	syms := compRes.Symbols()
	if _, inSyms := syms.LookupInFile(defFile, symFull); inSyms {
		if occupied := syms.Resolve(callerFile, preRtDeps, optDeps, "."+string(symFull), "", compile.LookupAll, allowOpt); isOccupiedByOtherFile(occupied, defFile) {
			return false
		}
		res := syms.Resolve(callerFile, rtDeps, optDeps, cand, anchor, lookupMode, allowOpt)
		if !matchesResolvedSymbol(res, symFull, symKind, defFile) {
			return false
		}
		return !s.hasConflictingAncestor(syms, callerFile, defFile, defPkg, symFull, preRtDeps, optDeps, allowOpt, []pubClosureFile{{path: defFile, pkg: defPkg}})
	}
	return s.willResolveInScope(defFile, defPkg, symFull, symKind, enclosingScope, cand, lookupMode, compRes, callerFile, preRtDeps, rtDeps, optDeps, allowOpt, s.publicImportClosure(defFile, defPkg))
}

func (s *Snapshot) classifyCandidateScopeSymbol(
	fn protoreflect.FullName,
	defPkg protoreflect.FullName,
	symFull protoreflect.FullName,
	symKind compile.SymbolKind,
	syms *compile.SymbolTable,
	callerFile string,
	rtDeps, optDeps map[string]bool,
	allowOpt bool,
	pubClosure []pubClosureFile,
) descriptor.ScopeSymbolClass {
	if syms != nil {
		if res := syms.Resolve(callerFile, rtDeps, optDeps, "."+string(fn), "", compile.LookupAll, allowOpt); res.Status == compile.LookupOK && res.Symbol != nil {
			return kindScopeClass(res.Symbol.Kind)
		}
	}
	if fn == symFull {
		return kindScopeClass(symKind)
	}
	for _, pf := range pubClosure {
		if kind, _, ok := s.lookupNonSymsSymbolInFile(pf.path, fn); ok {
			return kindScopeClass(kind)
		}
	}
	if strings.HasPrefix(string(symFull), string(fn)+".") && !isDefPackageAncestor(fn, defPkg) {
		return descriptor.ScopeSymbolType
	}
	for _, pf := range pubClosure {
		if isDefPackageAncestor(fn, pf.pkg) {
			return descriptor.ScopeSymbolAggregate
		}
	}
	return descriptor.ScopeSymbolNone
}

func (s *Snapshot) willResolveInScope(
	defFile string,
	defPkg protoreflect.FullName,
	symFull protoreflect.FullName,
	symKind compile.SymbolKind,
	enclosingScope protoreflect.FullName,
	rawRef string,
	lookupMode compile.ResolveMode,
	compRes *compile.Result,
	callerFile string,
	preRtDeps map[string]bool,
	simRtDeps map[string]bool,
	optDeps map[string]bool,
	allowOpt bool,
	pubClosure []pubClosureFile,
) bool {
	if rawRef == "" || symFull == "" {
		return false
	}
	var syms *compile.SymbolTable
	if compRes != nil {
		syms = compRes.Symbols()
	}
	if syms != nil {
		if occupied := syms.Resolve(callerFile, preRtDeps, optDeps, "."+string(symFull), "", compile.LookupAll, allowOpt); isOccupiedByOtherFile(occupied, defFile) {
			return false
		}
	}
	if s.isOccupiedInClosure(symFull, defFile, pubClosure) {
		return false
	}
	if kind, isMap, ok := s.lookupNonSymsSymbolInFile(defFile, symFull); ok && (kind != symKind || isMap) {
		return false
	}
	if s.hasConflictingAncestor(syms, callerFile, defFile, defPkg, symFull, preRtDeps, optDeps, allowOpt, pubClosure) {
		return false
	}
	cand, _, _ := descriptor.ResolveScopedName(rawRef, descriptor.ScopeAnchor(enclosingScope, ""), lookupMode == compile.LookupTypes, func(fn protoreflect.FullName) descriptor.ScopeSymbolClass {
		return s.classifyCandidateScopeSymbol(fn, defPkg, symFull, symKind, syms, callerFile, simRtDeps, optDeps, allowOpt, pubClosure)
	})
	return cand == symFull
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
	anchor := descriptor.ScopeAnchor(enclosingScope, "")
	fileDescByPath := make(map[string]protoreflect.FileDescriptor)
	descKind := func(d protoreflect.Descriptor) (compile.SymbolKind, bool) {
		switch x := d.(type) {
		case protoreflect.MessageDescriptor:
			if x.IsMapEntry() {
				return 0, false
			}
			return compile.SymbolMessage, true
		case protoreflect.EnumDescriptor:
			return compile.SymbolEnum, true
		default:
			return 0, false
		}
	}
	checkDesc := func(d protoreflect.Descriptor, defFile string, symKind compile.SymbolKind) {
		if symKind == compile.SymbolEnum && !allowEnums {
			return
		}
		if !s.isTypeDescriptorVisibleToCaller(callerFile, defFile, d, symKind) {
			return
		}
		if s.willResolveAfterRuntimeImport(defFile, d.ParentFile().Package(), d.FullName(), symKind, anchor, enclosingScope, rawRef, lookupMode, compRes, callerFile, rtDeps, optDeps, false) {
			out = append(out, defFile)
		}
	}
	walkFile := func(fd protoreflect.FileDescriptor) {
		if fd == nil {
			return
		}
		p := fd.Path()
		if p == callerFile || rtDeps[p] || directOptDeps[p] || fileDescByPath[p] != nil {
			return
		}
		fileDescByPath[p] = fd
		checkOnce := func(d protoreflect.Descriptor) {
			symKind, ok := descKind(d)
			if !ok {
				return
			}
			checkDesc(d, p, symKind)
		}
		enums := fd.Enums()
		for i := range enums.Len() {
			checkOnce(enums.Get(i))
		}
		descriptor.ForEachMessageInFile(fd, func(md protoreflect.MessageDescriptor) bool {
			checkOnce(md)
			mEnums := md.Enums()
			for i := range mEnums.Len() {
				checkOnce(mEnums.Get(i))
			}
			return true
		})
	}

	checkCSTDecls := func(depPath string, defPkg protoreflect.FullName, decls []cstDeclEntry, depTree *syntax.Tree) {
		if depPath != callerFile && fileDescByPath[depPath] == nil {
			if fd := s.compiledFeaturesDescriptor(depPath, depTree); fd != nil {
				walkFile(fd)
			}
		}
		claimedInFile := make(map[protoreflect.FullName]bool, len(decls))
		fd := fileDescByPath[depPath]
		for _, d := range decls {
			if claimedInFile[d.fullName] {
				continue
			}
			claimedInFile[d.fullName] = true
			if d.kind != compile.SymbolMessage && (!allowEnums || d.kind != compile.SymbolEnum) {
				continue
			}
			if d.kind == compile.SymbolMessage && d.node.Kind() != cst.KindMessageDecl {
				continue
			}
			if fileDescriptorHasType(fd, d.fullName, true) {
				continue
			}
			if !isCSTCrossFileVisibleWithDesc(d.node, depTree, fd) {
				continue
			}
			if s.willResolveAfterRuntimeImport(depPath, defPkg, d.fullName, d.kind, anchor, enclosingScope, rawRef, lookupMode, compRes, callerFile, rtDeps, optDeps, false) {
				out = append(out, depPath)
			}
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
		wsU, err := s.parsedUnit(wsPath)
		if err != nil {
			continue
		}
		checkCSTDecls(wsPath, wsU.effectivePackage(), wsU.declarations(), wsU.tree)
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
			checkCSTDecls(roU.path, roU.effectivePackage(), roU.declarations(), roU.tree)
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
	walkFile := func(fd protoreflect.FileDescriptor) {
		if fd == nil {
			return
		}
		p := fd.Path()
		if p == callerFile || rtDeps[p] || directOptDeps[p] {
			return
		}
		defPkg := fd.Package()
		claimedInFile := make(map[protoreflect.FullName]bool)
		descriptor.ForEachMessageInFile(fd, func(md protoreflect.MessageDescriptor) bool {
			if !claimedInFile[md.FullName()] {
				claimedInFile[md.FullName()] = true
				if !md.IsMapEntry() && s.isTypeDescriptorVisibleToCaller(callerFile, p, md, compile.SymbolMessage) &&
					isMessageSetExtensionMessage(md, targetSet) &&
					s.willResolveAfterRuntimeImport(p, defPkg, md.FullName(), compile.SymbolMessage, targetSet, anchorScope, rawRef, compile.LookupAll, compRes, callerFile, rtDeps, optDeps, true) {
					out = append(out, p)
				}
			}
			return true
		})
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

func (s *Snapshot) willResolveAfterRuntimeImport(
	defFile string,
	defPkg protoreflect.FullName,
	symFull protoreflect.FullName,
	symKind compile.SymbolKind,
	anchor protoreflect.FullName,
	enclosingScope protoreflect.FullName,
	rawRef string,
	lookupMode compile.ResolveMode,
	compRes *compile.Result,
	callerFile string,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	allowOpt bool,
) bool {
	pubClosure := s.publicImportClosure(defFile, defPkg)
	preRtDeps := make(map[string]bool, len(rtDeps)+len(optDeps)+len(pubClosure))
	simRtDeps := make(map[string]bool, len(rtDeps)+len(pubClosure))
	for k, v := range rtDeps {
		if v {
			preRtDeps[k] = true
			simRtDeps[k] = true
		}
	}
	addOptDepsExcept(preRtDeps, optDeps, defFile)
	for _, pf := range pubClosure {
		if pf.path != "" {
			simRtDeps[pf.path] = true
			if pf.path != defFile {
				preRtDeps[pf.path] = true
			}
		}
	}
	if compRes != nil && compRes.Symbols() != nil && defFile != "" {
		syms := compRes.Symbols()
		if _, inSyms := syms.LookupInFile(defFile, symFull); inSyms {
			if occupied := syms.Resolve(callerFile, preRtDeps, optDeps, "."+string(symFull), "", compile.LookupAll, allowOpt); isOccupiedByOtherFile(occupied, defFile) {
				return false
			}
			if s.hasConflictingAncestor(syms, callerFile, defFile, defPkg, symFull, preRtDeps, optDeps, allowOpt, pubClosure) {
				return false
			}
			res := syms.Resolve(callerFile, simRtDeps, optDeps, rawRef, anchor, lookupMode, allowOpt)
			return matchesResolvedSymbol(res, symFull, symKind, defFile)
		}
	}
	return s.willResolveInScope(defFile, defPkg, symFull, symKind, enclosingScope, rawRef, lookupMode, compRes, callerFile, preRtDeps, simRtDeps, optDeps, allowOpt, pubClosure)
}

func (s *Snapshot) collectMatchingExtensionImports(
	callerFile string,
	rawExt string,
	anchor protoreflect.FullName,
	anchorScope protoreflect.FullName,
	extendeeFull protoreflect.FullName,
	rtDeps map[string]bool,
	optDeps map[string]bool,
	directOptDeps map[string]bool,
	isVisiblePath func(string) bool,
	compRes *compile.Result,
) []string {
	var out []string
	scanFile := func(fd protoreflect.FileDescriptor) {
		defFile := fd.Path()
		if defFile == callerFile || rtDeps[defFile] || directOptDeps[defFile] {
			return
		}
		defPkg := fd.Package()
		descriptor.ForEachExtensionInFile(fd, func(xd protoreflect.ExtensionDescriptor) bool {
			if xd == nil || xd.ContainingMessage() == nil || xd.ContainingMessage().FullName() != extendeeFull {
				return true
			}
			if !s.isCrossFileVisibleExtension(xd, defFile, callerFile) {
				return true
			}
			if s.willResolveAfterRuntimeImport(defFile, defPkg, xd.FullName(), compile.SymbolExtension, anchor, anchorScope, rawExt, compile.LookupAll, compRes, callerFile, rtDeps, optDeps, true) {
				out = append(out, defFile)
			}
			return true
		})
	}
	if compRes != nil && compRes.Set() != nil {
		for _, fd := range compRes.Set().Files() {
			if isVisiblePath(fd.Path()) {
				scanFile(fd)
			}
		}
	}
	if s.ws != nil {
		for _, fd := range s.readOnlyExtensionFiles() {
			if s.Exists(fd.Path()) {
				scanFile(fd)
			}
		}
	}
	for _, fd := range s.activeFallbackFileDescriptors() {
		scanFile(fd)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
