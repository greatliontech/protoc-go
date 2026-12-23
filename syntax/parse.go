package syntax

import (
	"fmt"
	"math"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/diag"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/token"
)

// Syntax diagnostic codes emitted by Parse and ParseAggregate.
const (
	CodeMissingSyntaxHeader      diag.Code = "syntax.missing_syntax_header"
	CodeUnrecognizedSyntax       diag.Code = "syntax.unrecognized_syntax"
	CodeUnknownEdition           diag.Code = "syntax.unknown_edition"
	CodeDuplicatePackage         diag.Code = "syntax.duplicate_package"
	CodeOptionImportEdition      diag.Code = "syntax.option_import_edition"
	CodeImportOrder              diag.Code = "syntax.import_order"
	CodeWeakImportEdition        diag.Code = "syntax.weak_import_edition"
	CodeInvalidVisibilityTarget  diag.Code = "syntax.invalid_visibility_target"
	CodeMaxMessageNesting        diag.Code = "syntax.max_message_nesting"
	CodeExpectedTopLevel         diag.Code = "syntax.expected_top_level"
	CodeUnmatchedBrace           diag.Code = "syntax.unmatched_brace"
	CodeMissingBrace             diag.Code = "syntax.missing_brace"
	CodeMissingLabel             diag.Code = "syntax.missing_label"
	CodeUnsupportedLabel         diag.Code = "syntax.unsupported_label"
	CodeOneofFieldLabel          diag.Code = "syntax.oneof_field_label"
	CodeMapInOneof               diag.Code = "syntax.map_in_oneof"
	CodeMapWithLabel             diag.Code = "syntax.map_with_label"
	CodeMapExtension             diag.Code = "syntax.map_extension"
	CodeGroupInEditions          diag.Code = "syntax.group_in_editions"
	CodeGroupNameCapitalization  diag.Code = "syntax.group_name_capitalization"
	CodeMissingGroupBody         diag.Code = "syntax.missing_group_body"
	CodeObsoleteUnstableType     diag.Code = "syntax.obsolete_unstable_type"
	CodeDuplicateDefault         diag.Code = "syntax.duplicate_default"
	CodeDuplicateJSONName        diag.Code = "syntax.duplicate_json_name"
	CodeInvalidDefault           diag.Code = "syntax.invalid_default"
	CodeIntegerOutOfRange        diag.Code = "syntax.integer_out_of_range"
	CodeFieldNumberOutOfBounds   diag.Code = "syntax.field_number_out_of_bounds"
	CodeReservedStringInEditions diag.Code = "syntax.reserved_string_in_editions"
	CodeReservedIdentPreEditions diag.Code = "syntax.reserved_ident_pre_editions"
	CodeReservedInvalidIdentWarn diag.Code = "syntax.reserved_invalid_ident"
	CodeExplicitMapEntry         diag.Code = "syntax.explicit_map_entry"
	CodeAllowAliasFalse          diag.Code = "syntax.allow_alias_false"
	CodeUnusedAllowAlias         diag.Code = "syntax.unused_allow_alias"
	CodeUnterminatedAggregate    diag.Code = "syntax.unterminated_aggregate"
	CodeUnexpectedToken          diag.Code = "syntax.unexpected_token"
	CodeAggregateSyntax          diag.Code = "syntax.aggregate_syntax"
	CodeAggregateInvalidTypeURL  diag.Code = "syntax.aggregate_invalid_type_url"
	CodeAggregateRecursionLimit  diag.Code = "syntax.aggregate_recursion_limit"
)

// IsAggregateCode reports whether code originated inside a textformat
// `{ ... }` / `< ... >` option aggregate rather than outer .proto syntax.
func IsAggregateCode(code diag.Code) bool {
	return code == CodeAggregateSyntax ||
		code == CodeAggregateInvalidTypeURL ||
		code == CodeAggregateRecursionLimit
}

const (
	maxMessageDeclarationDepth = 32
	maxGroupParseDepth         = 128
	maxAggregateDepth          = 100
)

// Options configures Parse and ParseAggregate. Its zero value equals
// DefaultOptions().
type Options struct {
	// File names the virtual source path attached to emitted diagnostics.
	File string

	// RequireSyntaxIdentifier requires an explicit file-initial `syntax = ...;`
	// or `edition = ...;` declaration instead of defaulting to implicit Proto2.
	RequireSyntaxIdentifier bool

	// Bag optionally receives lexical and syntax diagnostics directly; when nil,
	// Parse allocates a fresh Bag accessible via Tree.Diagnostics().
	Bag *diag.Bag
}

// DefaultOptions returns the default parser configuration.
func DefaultOptions() Options {
	return Options{}
}

// Tree is an immutable parsed CST, line index, and diagnostic set for a .proto
// file or standalone textformat aggregate.
type Tree struct {
	file        string
	mode        SyntaxMode
	isAggregate bool
	green       *cst.GreenNode
	root        cst.Node
	lineIndex   *span.LineIndex
	diags       []diag.Diagnostic
}

// File returns the virtual file path associated with t.
func (t *Tree) File() string {
	if t == nil {
		return ""
	}
	return t.file
}

// Mode returns the parsed (or implicit Proto2) SyntaxMode of t.
func (t *Tree) Mode() SyntaxMode {
	if t == nil {
		return ModeImplicitProto2
	}
	return t.mode
}

// IsAggregate reports whether t was produced by ParseAggregate over a
// standalone textformat message stream rather than Parse over a .proto file.
func (t *Tree) IsAggregate() bool {
	if t == nil {
		return false
	}
	return t.isAggregate
}

// Green returns the position-independent root *cst.GreenNode of t.
func (t *Tree) Green() *cst.GreenNode {
	if t == nil {
		return nil
	}
	return t.green
}

// Root returns a Red cst.Node cursor anchored at byte offset 0 over t.Green().
func (t *Tree) Root() cst.Node {
	if t == nil {
		return cst.Node{}
	}
	return t.root
}

// View returns the typed File view over t.Root().
func (t *Tree) View() File {
	if t == nil {
		return File{}
	}
	return File{raw: t.root}
}

// LineIndex returns the 0-based `\n` / Tab-8 coordinate index of t's source.
func (t *Tree) LineIndex() *span.LineIndex {
	if t == nil {
		return nil
	}
	return t.lineIndex
}

// Diagnostics returns a defensive copy of all lexical and syntax diagnostics
// sorted in deterministic source order.
func (t *Tree) Diagnostics() []diag.Diagnostic {
	if t == nil || len(t.diags) == 0 {
		return nil
	}
	out := make([]diag.Diagnostic, len(t.diags))
	for i, d := range t.diags {
		out[i] = d.Clone()
	}
	return out
}

// HasErrors reports whether t contains any error-severity diagnostic (including
// interior aggregate syntax errors).
func (t *Tree) HasErrors() bool {
	if t == nil {
		return false
	}
	for _, d := range t.diags {
		if d.Severity == diag.SeverityError {
			return true
		}
	}
	return false
}

// HasProtoErrors reports whether t contains any lexical or outer .proto syntax
// error (excluding interior `{ ... }` aggregate syntax errors, which are
// evaluated during Stage-2 option resolution only after option name lookup).
func (t *Tree) HasProtoErrors() bool {
	if t == nil {
		return false
	}
	for _, d := range t.diags {
		if d.Severity == diag.SeverityError && !IsAggregateCode(d.Code) {
			return true
		}
	}
	return false
}

// ProtoDiagnostics returns a defensive copy of all lexical and outer .proto
// syntax diagnostics in t (excluding interior `{ ... }` aggregate syntax
// diagnostics, matching HasProtoErrors).
func (t *Tree) ProtoDiagnostics() []diag.Diagnostic {
	if t == nil {
		return nil
	}
	var out []diag.Diagnostic
	for _, d := range t.diags {
		if !IsAggregateCode(d.Code) {
			out = append(out, d.Clone())
		}
	}
	return out
}

// DeclaredImports returns the unquoted virtual paths of all syntactically valid
// `import` declarations in t (including `public`, `weak`, and `option` imports)
// in declaration order.
func (t *Tree) DeclaredImports() []string {
	if t == nil || t.isAggregate {
		return nil
	}
	var out []string
	for imp := range t.View().Imports() {
		if unq, ok := imp.UnquotedPath(); ok {
			out = append(out, unq)
		}
	}
	return out
}

type fieldContext uint8

const (
	fieldCtxMessage fieldContext = iota
	fieldCtxOneof
	fieldCtxExtend
)

type parseScope uint8

const (
	scopeFile parseScope = iota
	scopeMessage
	scopeOneof
	scopeExtend
	scopeEnum
	scopeService
	scopeMethod
)

type typeRefContext uint8

const (
	typeCtxField typeRefContext = iota
	typeCtxMapKey
	typeCtxMapValue
	typeCtxExtend
	typeCtxMethod
)

func (c typeRefContext) userDefinedOnly() bool {
	return c == typeCtxExtend || c == typeCtxMethod
}

type optionContext uint8

const (
	optCtxDecl optionContext = iota
	optCtxCompact
)

type parser struct {
	file        string
	lexMode     token.Mode
	lex         *token.Lexer
	bag         *diag.Bag
	b           *cst.Builder
	cur         token.Token
	peekScratch [16]token.Token
	peekQueue   []token.Token
	peekOnHeap  bool
	prevEnd     int
	tokenCount  int
	parenDepth  int

	identChainFrom int
	identChainEnd  int
	optChainFrom   int
	optChainEnd    int
	optChainDepth  int

	scope             parseScope
	mode              SyntaxMode
	requireHeader     bool
	sawPackage        bool
	sawOptionImport   bool
	msgDepthRemaining int
	groupDepth        int
	aggDepth          int
}

func newParser(src []byte, opts Options, lexMode token.Mode) *parser {
	bag := opts.Bag
	if bag == nil {
		bag = &diag.Bag{}
	}
	lex := token.NewLexer(src, token.Options{
		File: opts.File,
		Mode: lexMode,
		Bag:  bag,
	})
	p := &parser{
		file:              opts.File,
		lexMode:           lexMode,
		lex:               lex,
		bag:               bag,
		b:                 cst.NewBuilder(src),
		cur:               lex.Next(),
		mode:              ModeImplicitProto2,
		requireHeader:     opts.RequireSyntaxIdentifier,
		msgDepthRemaining: maxMessageDeclarationDepth,
	}
	p.peekQueue = p.peekScratch[:0]
	return p
}

// Parse parses a .proto byte slice into a lossless CST and structured
// diagnostics across Proto2, Proto3, and Editions 2023–2026. It never panics on
// malformed or arbitrary binary inputs, and concatenating the returned CST
// reproduces src 100% verbatim.
func Parse(src []byte, opts Options) *Tree {
	p := newParser(src, opts, token.ModeProto)
	p.b.StartNode(cst.KindFile)

	p.parseHeader()

	for !p.atEOF() {
		before := p.tokenCount
		if !p.parseTopLevelStatement() {
			p.skipStatement(before, scopeFile)
			if p.atSymbol("}") {
				p.errorCurrent(CodeUnmatchedBrace, "Unmatched \"}\".")
				p.b.StartNode(cst.KindError)
				p.bump()
				p.b.FinishNode()
			}
		} else if p.tokenCount == before && !p.atEOF() {
			p.skipStatement(before, scopeFile)
		}
	}

	p.b.AddToken(p.cur) // terminal KindEOF
	green := p.b.FinishRoot()
	return &Tree{
		file:      opts.File,
		mode:      p.mode,
		green:     green,
		root:      cst.NewRoot(green),
		lineIndex: span.NewLineIndex(src),
		diags:     p.bag.Sorted(),
	}
}

func (p *parser) atEOF() bool {
	return p.cur.Kind == token.KindEOF
}

func (p *parser) curText() string {
	return p.b.Slice(p.cur.Span)
}

func (p *parser) lexText(tok token.Token) string {
	return p.b.Slice(tok.Span)
}

func (p *parser) atIdent(word string) bool {
	return p.cur.Kind == token.KindIdent && p.curText() == word
}

func (p *parser) atSymbol(sym string) bool {
	return p.cur.Kind == token.KindSymbol && p.curText() == sym
}

func (p *parser) nth(k int) token.Token {
	if k <= 0 {
		return p.cur
	}
	idx := k - 1
	for len(p.peekQueue) <= idx {
		spillingToHeap := false
		if !p.peekOnHeap && len(p.peekQueue) == cap(p.peekQueue) {
			if len(p.peekQueue) < len(p.peekScratch) {
				n := copy(p.peekScratch[:], p.peekQueue)
				clear(p.peekScratch[n:])
				p.peekQueue = p.peekScratch[:n]
			} else {
				p.peekOnHeap = true
				spillingToHeap = true
			}
		}
		p.peekQueue = append(p.peekQueue, p.lex.Next())
		if spillingToHeap {
			clear(p.peekScratch[:])
		}
	}
	return p.peekQueue[idx]
}

func (p *parser) nthIsIdent(k int, word string) bool {
	tok := p.nth(k)
	return tok.Kind == token.KindIdent && p.lexText(tok) == word
}

func (p *parser) nthIsSymbol(k int, sym string) bool {
	tok := p.nth(k)
	return tok.Kind == token.KindSymbol && p.lexText(tok) == sym
}

// scanIdentChainFrom scans `[.] <Ident> { . <Ident> }` across arbitrary trivia
// and line breaks starting at lookahead offset startK, returning the lookahead
// index immediately following the chain. Maximal spans are memoized in absolute
// token coordinates so multi-line dotted chains parse and recover in linear time.
func (p *parser) scanIdentChainFrom(startK int) (nextK int, ok bool) {
	absStart := p.tokenCount + startK
	if absStart >= p.identChainFrom && absStart < p.identChainEnd {
		return p.identChainEnd - p.tokenCount, true
	}
	k := startK
	if p.nthIsSymbol(k, ".") {
		k++
	}
	if p.nth(k).Kind != token.KindIdent {
		return startK, false
	}
	k++
	for p.nthIsSymbol(k, ".") && p.nth(k+1).Kind == token.KindIdent {
		k += 2
	}
	p.identChainFrom = absStart
	p.identChainEnd = p.tokenCount + k
	return k, true
}

func (p *parser) scanOptionNamePartFrom(startK int) (nextK int, ok bool) {
	if p.nthIsSymbol(startK, "(") {
		endIdentK, ok := p.scanIdentChainFrom(startK + 1)
		if !ok || !p.nthIsSymbol(endIdentK, ")") {
			return startK, false
		}
		return endIdentK + 1, true
	}
	if p.nth(startK).Kind == token.KindIdent {
		return startK + 1, true
	}
	return startK, false
}

// scanOptionNameChainFrom scans `<OptionNamePart> { . <OptionNamePart> }`
// across arbitrary trivia and line breaks starting at lookahead offset startK,
// returning the lookahead index immediately following the OptionName. Maximal
// outer spans are memoized in absolute token coordinates with parenthesis depth
// so multi-line multipart option names parse in linear time.
func (p *parser) scanOptionNameChainFrom(startK int) (nextK int, ok bool) {
	canMemo := startK == 0 || (startK == 1 && p.atSymbol("."))
	if canMemo {
		absStart := p.tokenCount + startK
		if absStart >= p.optChainFrom &&
			absStart < p.optChainEnd &&
			p.parenDepth == p.optChainDepth &&
			(p.nth(startK).Kind == token.KindIdent || p.nthIsSymbol(startK, "(")) {
			return p.optChainEnd - p.tokenCount, true
		}
	}
	k, ok := p.scanOptionNamePartFrom(startK)
	if !ok {
		return startK, false
	}
	for p.nthIsSymbol(k, ".") {
		partEndK, partOK := p.scanOptionNamePartFrom(k + 1)
		if !partOK {
			return startK, false
		}
		k = partEndK
	}
	if canMemo {
		p.optChainFrom = p.tokenCount + startK
		p.optChainEnd = p.tokenCount + k
		p.optChainDepth = p.parenDepth
	}
	return k, true
}

func (p *parser) betweenHasNewline(endA, startB int) bool {
	return startB > endA && strings.IndexByte(p.b.Slice(span.Span{Start: endA, End: startB}), '\n') >= 0
}

func (p *parser) atNewLine() bool {
	return p.tokenCount > 0 && p.betweenHasNewline(p.prevEnd, p.cur.Span.Start)
}

func (p *parser) lineBreakBeforeNth(k int) bool {
	if k <= 0 {
		return p.atNewLine()
	}
	prev := p.nth(k - 1)
	next := p.nth(k)
	return p.betweenHasNewline(prev.Span.End, next.Span.Start)
}

func (p *parser) addCurToken() *cst.GreenToken {
	if p.atSymbol("(") {
		p.parenDepth++
	} else if p.atSymbol(")") && p.parenDepth > 0 {
		p.parenDepth--
	}
	p.prevEnd = p.cur.Span.End
	gt := p.b.AddToken(p.cur)
	p.tokenCount++
	return gt
}

func (p *parser) bump() *cst.GreenToken {
	gt := p.addCurToken()
	if len(p.peekQueue) > 0 {
		p.cur = p.peekQueue[0]
		p.peekQueue[0] = token.Token{}
		p.peekQueue = p.peekQueue[1:]
		if len(p.peekQueue) == 0 {
			p.peekQueue = p.peekScratch[:0]
			p.peekOnHeap = false
		} else if p.peekOnHeap && len(p.peekQueue) <= len(p.peekScratch)/2 {
			n := copy(p.peekScratch[:], p.peekQueue)
			clear(p.peekScratch[n:])
			p.peekQueue = p.peekScratch[:n]
			p.peekOnHeap = false
		}
	} else {
		p.cur = p.lex.Next()
	}
	return gt
}

func (p *parser) errorAt(sp span.Span, code diag.Code, msg string) {
	p.bag.Add(diag.Diagnostic{
		Severity: diag.SeverityError,
		Code:     code,
		File:     p.file,
		Span:     sp,
		Message:  msg,
	})
}

func (p *parser) warnAt(sp span.Span, code diag.Code, msg string) {
	p.bag.Add(diag.Diagnostic{
		Severity: diag.SeverityWarning,
		Code:     code,
		File:     p.file,
		Span:     sp,
		Message:  msg,
	})
}

func (p *parser) errorCurrent(code diag.Code, msg string) {
	p.errorAt(p.cur.Span, code, msg)
}

func (p *parser) expectSymbol(sym string, code diag.Code, errMsg string) bool {
	if p.atSymbol(sym) {
		p.bump()
		return true
	}
	if errMsg == "" {
		errMsg = fmt.Sprintf("Expected %q.", sym)
	}
	p.errorCurrent(code, errMsg)
	return false
}

func (p *parser) expectSemicolon() bool {
	if p.expectSymbol(";", CodeUnexpectedToken, "") {
		return true
	}
	return p.atNewLine() || (p.scope != scopeFile && p.atSymbol("}")) || p.atEOF()
}

func (p *parser) expectIdent(code diag.Code, errMsg string) (string, token.Token, bool) {
	if p.cur.Kind == token.KindIdent {
		tok := p.cur
		gt := p.bump()
		return gt.Text(), tok, true
	}
	p.errorCurrent(code, errMsg)
	return "", p.cur, false
}

func (p *parser) expectGuardedIdent(allowAtNewLine func() bool, errMsg string) (string, token.Token, bool) {
	if allowAtNewLine != nil && p.atNewLine() && p.cur.Kind == token.KindIdent && !allowAtNewLine() {
		p.errorCurrent(CodeUnexpectedToken, errMsg)
		return "", p.cur, false
	}
	return p.expectIdent(CodeUnexpectedToken, errMsg)
}

func (p *parser) expectBlockDeclName(cp cst.Checkpoint, declKind cst.NodeKind, errMsg string) (string, bool) {
	name, _, ok := p.expectGuardedIdent(func() bool { return p.nthIsSymbol(1, "{") }, errMsg)
	if !ok {
		p.b.StartNodeAt(cp, declKind)
		p.b.FinishNode()
		return "", false
	}
	return name, true
}

func (p *parser) canStartTypeLedFieldAtNewLine() bool {
	if p.atSymbol(".") {
		return p.nth(1).Kind == token.KindIdent && !p.lineBreakBeforeNth(1)
	}
	if p.cur.Kind != token.KindIdent {
		return false
	}
	if _, repl, ok := LookupScalarForMode(p.curText(), p.mode); ok || repl != "" {
		return true
	}
	return p.nthIsSymbol(1, ".") ||
		p.nth(1).Kind == token.KindIdent ||
		p.lineBreakBeforeNth(1) ||
		p.nthIsSymbol(1, "}") ||
		p.nth(1).Kind == token.KindEOF
}

// canStartStatementAtNewLine reports whether p.cur (positioned after a `\n`
// line break) can unambiguously begin a new statement or close the enclosing
// block in scope.
func (p *parser) canStartStatementAtNewLine(scope parseScope) bool {
	if p.cur.Kind == token.KindIdent && p.nthIsSymbol(1, ":") {
		return false
	}
	if scope != scopeFile && p.atSymbol("}") {
		return true
	}
	if p.atSymbol(";") && scope != scopeOneof && scope != scopeExtend {
		return true
	}
	switch scope {
	case scopeFile:
		if p.cur.Kind != token.KindIdent {
			return false
		}
		switch p.curText() {
		case "syntax", "edition", "package", "import", "option",
			"message", "enum", "service", "extend", "export", "local":
			return true
		default:
			return false
		}

	case scopeService:
		return p.atIdent("rpc") || p.atIdent("option")

	case scopeMethod:
		return p.atIdent("option")

	case scopeEnum:
		if p.atIdent("option") || p.atIdent("reserved") {
			return true
		}
		return p.cur.Kind == token.KindIdent &&
			(p.nthIsSymbol(1, "=") || p.lineBreakBeforeNth(1) || p.nthIsSymbol(1, "}") || p.nth(1).Kind == token.KindEOF)

	case scopeMessage:
		if p.cur.Kind == token.KindIdent {
			switch p.curText() {
			case "message", "enum", "oneof", "extend", "extensions", "reserved",
				"option", "optional", "repeated", "required", "export", "local",
				"group", "map":
				return true
			}
		}
		return p.canStartTypeLedFieldAtNewLine()

	case scopeOneof:
		return p.atIdent("option") || p.canStartTypeLedFieldAtNewLine()

	case scopeExtend:
		return p.atIdent("optional") || p.atIdent("repeated") || p.atIdent("required") || p.canStartTypeLedFieldAtNewLine()

	default:
		return false
	}
}

// skipStatement synchronizes after a failed statement onto `;`, an unambiguous
// newline-separated statement starter in scope, a balanced `{ ... }` block, or
// just before an enclosing `}` (wrapping any skipped tokens in a KindError node
// so the CST remains 100% lossless).
func (p *parser) skipStatement(stmtStartCount int, scope parseScope) {
	if p.atEOF() {
		return
	}
	if p.tokenCount > stmtStartCount {
		if (scope != scopeFile && p.atSymbol("}")) || (p.atNewLine() && p.canStartStatementAtNewLine(scope)) {
			return
		}
	}
	cp := p.b.Mark()
	skipped := 0
	for !p.atEOF() {
		if (skipped > 0 || p.tokenCount > stmtStartCount) && p.atNewLine() && p.canStartStatementAtNewLine(scope) {
			break
		}
		if p.cur.Kind == token.KindSymbol {
			switch p.curText() {
			case ";":
				p.bump()
				skipped++
				p.b.StartNodeAt(cp, cst.KindError)
				p.b.FinishNode()
				return
			case "{":
				p.bump()
				skipped++
				p.skipRestOfBlock()
				p.b.StartNodeAt(cp, cst.KindError)
				p.b.FinishNode()
				return
			case "}":
				if skipped > 0 {
					p.b.StartNodeAt(cp, cst.KindError)
					p.b.FinishNode()
				}
				return
			}
		}
		p.bump()
		skipped++
	}
	if skipped > 0 {
		p.b.StartNodeAt(cp, cst.KindError)
		p.b.FinishNode()
	}
}

func (p *parser) skipRestOfBlock() {
	depth := 1
	for !p.atEOF() && depth > 0 {
		if p.cur.Kind == token.KindSymbol {
			switch p.curText() {
			case "{":
				depth++
			case "}":
				depth--
			}
		}
		p.bump()
	}
}

func (p *parser) parseHeader() {
	if p.atIdent("syntax") {
		p.parseSyntaxDecl()
		return
	}
	if p.atIdent("edition") {
		p.parseEditionDecl()
		return
	}
	if p.requireHeader {
		p.errorCurrent(
			CodeMissingSyntaxHeader,
			"File must begin with an edition or syntax statement, e.g. 'edition = \"2023\";'.",
		)
	}
}

func (p *parser) parseSyntaxDecl() {
	cp := p.b.Mark()
	p.bump() // "syntax"
	if !p.expectSymbol("=", CodeUnexpectedToken, "") {
		p.finishRecoveredDecl(cp, cst.KindSyntaxDecl)
		return
	}
	valSpan := p.cur.Span
	strVal, ok := p.parseStringLiteral("Expected syntax identifier.")
	if !ok {
		p.finishRecoveredDecl(cp, cst.KindSyntaxDecl)
		return
	}
	_ = p.expectSymbol(";", CodeUnexpectedToken, "")
	p.b.StartNodeAt(cp, cst.KindSyntaxDecl)
	p.b.FinishNode()
	switch strVal {
	case "proto2":
		p.mode = ModeProto2
	case "proto3":
		p.mode = ModeProto3
	default:
		p.errorAt(
			valSpan,
			CodeUnrecognizedSyntax,
			fmt.Sprintf("Unrecognized syntax identifier %q.  This parser only recognizes \"proto2\" and \"proto3\".", strVal),
		)
	}
}

func (p *parser) parseEditionDecl() {
	cp := p.b.Mark()
	p.bump() // "edition"
	if !p.expectSymbol("=", CodeUnexpectedToken, "") {
		p.finishRecoveredDecl(cp, cst.KindEditionDecl)
		return
	}
	valSpan := p.cur.Span
	edStr, ok := p.parseStringLiteral("Expected syntax identifier.")
	if !ok {
		p.finishRecoveredDecl(cp, cst.KindEditionDecl)
		return
	}
	_ = p.expectSymbol(";", CodeUnexpectedToken, "")
	p.b.StartNodeAt(cp, cst.KindEditionDecl)
	p.b.FinishNode()
	edMode, valid := ParseEditionName(edStr)
	if !valid {
		p.errorAt(valSpan, CodeUnknownEdition, fmt.Sprintf("Unknown edition %q.", edStr))
		// Recover using Edition 2023 grammar so the rest of an in-editor file
		// still parses cleanly as an editions buffer.
		p.mode = ModeEdition2023
		return
	}
	p.mode = edMode
}

func (p *parser) finishNonEmpty(cp cst.Checkpoint, kind cst.NodeKind) {
	if p.b.Mark() > cp {
		p.b.StartNodeAt(cp, kind)
		p.b.FinishNode()
	}
}

func (p *parser) finishRecoveredDecl(cp cst.Checkpoint, kind cst.NodeKind) {
	for !p.atEOF() && !p.atSymbol(";") && !p.atSymbol("{") && !p.atSymbol("}") {
		if p.atNewLine() && p.canStartStatementAtNewLine(scopeFile) {
			break
		}
		p.bump()
	}
	if p.atSymbol(";") && !p.atNewLine() {
		p.bump()
	}
	p.b.StartNodeAt(cp, kind)
	p.b.FinishNode()
}

func (p *parser) parseTopLevelStatement() bool {
	if p.atSymbol(";") {
		p.b.StartNode(cst.KindEmptyDecl)
		p.bump()
		p.b.FinishNode()
		return true
	}

	cp := p.b.Mark()
	vis := VisibilityUnset
	if p.atIdent("export") || p.atIdent("local") {
		var ok bool
		vis, ok = p.parseVisibility()
		if !ok {
			p.b.StartNodeAt(cp, cst.KindError)
			p.b.FinishNode()
			return false
		}
	}

	switch {
	case p.atIdent("message"):
		p.msgDepthRemaining = maxMessageDeclarationDepth
		return p.parseMessageDecl(cp, vis)
	case p.atIdent("enum"):
		return p.parseEnumDecl(cp, vis)
	case p.atIdent("service"):
		return p.parseServiceDecl(cp)
	case p.atIdent("extend"):
		p.msgDepthRemaining = maxMessageDeclarationDepth
		return p.parseExtendDecl(cp)
	case p.atIdent("import"):
		return p.parseImportDecl(cp)
	case p.atIdent("package"):
		return p.parsePackageDecl(cp)
	case p.atIdent("option"):
		_, _, ok := p.parseOptionDecl(cp)
		return ok
	default:
		p.errorCurrent(CodeExpectedTopLevel, "Expected top-level statement (e.g. \"message\").")
		return false
	}
}

func (p *parser) parseVisibility() (VisibilityKind, bool) {
	if !p.mode.AtLeastEdition2024() {
		// In Proto2, Proto3, and Edition 2023, do NOT consume "export" or "local":
		// at top level it fails ExpectedTopLevel, while inside a message body it
		// falls through as a field type identifier!
		return VisibilityUnset, true
	}
	var vis VisibilityKind
	if p.atIdent("export") {
		vis = VisibilityExport
		p.bump()
	} else if p.atIdent("local") {
		vis = VisibilityLocal
		p.bump()
	}
	if vis != VisibilityUnset && !((p.atIdent("message") || p.atIdent("enum")) && !p.nthIsSymbol(1, ":")) {
		p.errorCurrent(
			CodeInvalidVisibilityTarget,
			"'local' and 'export' visibility modifiers are valid only on 'message' and 'enum'",
		)
		return vis, false
	}
	return vis, true
}

func (p *parser) canContinuePackageIdentAtNewLine() bool {
	nextK, ok := p.scanIdentChainFrom(0)
	if !ok {
		return false
	}
	if p.nthIsSymbol(nextK, ";") {
		return true
	}
	return (p.lineBreakBeforeNth(nextK) || p.nth(nextK).Kind == token.KindEOF) &&
		!p.canStartStatementAtNewLine(scopeFile)
}

func (p *parser) parsePackageDecl(cp cst.Checkpoint) bool {
	if p.sawPackage {
		p.errorCurrent(CodeDuplicatePackage, "Multiple package definitions.")
	}
	p.sawPackage = true
	p.bump() // "package"

	qMark := p.b.Mark()
	if _, _, ok := p.expectGuardedIdent(p.canContinuePackageIdentAtNewLine, "Expected identifier."); !ok {
		p.b.StartNodeAt(cp, cst.KindPackageDecl)
		p.b.FinishNode()
		return false
	}
	for p.atSymbol(".") && (!p.atNewLine() || p.canContinuePackageIdentAtNewLine()) {
		p.bump()
		if _, _, ok := p.expectGuardedIdent(p.canContinuePackageIdentAtNewLine, "Expected identifier."); !ok {
			p.b.StartNodeAt(qMark, cst.KindQualifiedIdent)
			p.b.FinishNode()
			p.b.StartNodeAt(cp, cst.KindPackageDecl)
			p.b.FinishNode()
			return false
		}
	}
	p.b.StartNodeAt(qMark, cst.KindQualifiedIdent)
	p.b.FinishNode()

	ok := p.expectSemicolon()
	p.b.StartNodeAt(cp, cst.KindPackageDecl)
	p.b.FinishNode()
	return ok
}

func (p *parser) canConsumeImportModifier() bool {
	return !p.atNewLine() || p.nth(1).Kind == token.KindString
}

func (p *parser) parseImportDecl(cp cst.Checkpoint) bool {
	importTok := p.cur
	p.bump() // "import"

	isOptionImport := false
	if p.atIdent("option") && p.canConsumeImportModifier() {
		if !p.mode.AtLeastEdition2024() {
			p.errorCurrent(CodeOptionImportEdition, "option import is not supported before edition 2024.")
		}
		p.bump() // "option"
		isOptionImport = true
	} else {
		if p.sawOptionImport {
			p.errorAt(
				importTok.Span,
				CodeImportOrder,
				"imports should precede any option imports to ensure proto files can roundtrip.",
			)
		}
		if p.atIdent("public") && p.canConsumeImportModifier() {
			p.bump()
		} else if p.atIdent("weak") && p.canConsumeImportModifier() {
			if p.mode.AtLeastEdition2024() {
				p.errorCurrent(
					CodeWeakImportEdition,
					"weak import is not supported in edition 2024 and above. Consider using option import instead.",
				)
			}
			p.bump()
		}
	}

	if _, ok := p.parseStringLiteral("Expected a string naming the file to import."); !ok {
		p.b.StartNodeAt(cp, cst.KindImportDecl)
		p.b.FinishNode()
		return false
	}
	if isOptionImport {
		p.sawOptionImport = true
	}
	ok := p.expectSemicolon()
	p.b.StartNodeAt(cp, cst.KindImportDecl)
	p.b.FinishNode()
	return ok
}

func (p *parser) parseMessageDecl(cp cst.Checkpoint, _ VisibilityKind) bool {
	p.msgDepthRemaining--
	defer func() { p.msgDepthRemaining++ }()
	if p.msgDepthRemaining <= 0 {
		p.errorCurrent(CodeMaxMessageNesting, "Reached maximum recursion limit for nested messages.")
		p.finishNonEmpty(cp, cst.KindError)
		return false
	}

	p.bump() // "message"
	if _, ok := p.expectBlockDeclName(cp, cst.KindMessageDecl, "Expected message name."); !ok {
		return false
	}
	ok := p.parseMessageBody("message")
	p.b.StartNodeAt(cp, cst.KindMessageDecl)
	p.b.FinishNode()
	return ok
}

func (p *parser) parseMessageBody(blockLabel string) bool {
	if !p.expectSymbol("{", CodeUnexpectedToken, "") {
		return false
	}
	prevScope := p.scope
	p.scope = scopeMessage
	defer func() { p.scope = prevScope }()

	var mapEntryOptSpan span.Span
	hasMapEntryOpt := false

	for !p.atSymbol("}") {
		if p.atEOF() {
			p.errorCurrent(CodeMissingBrace, fmt.Sprintf("Reached end of input in %s definition (missing '}').", blockLabel))
			return false
		}
		before := p.tokenCount
		if !p.parseMessageStatement(&hasMapEntryOpt, &mapEntryOptSpan) {
			p.skipStatement(before, scopeMessage)
		} else if p.tokenCount == before && !p.atEOF() && !p.atSymbol("}") {
			p.skipStatement(before, scopeMessage)
		}
	}
	p.bump() // "}"

	if hasMapEntryOpt {
		p.errorAt(
			mapEntryOptSpan,
			CodeExplicitMapEntry,
			"map_entry should not be set explicitly. Use map<KeyType, ValueType> instead.",
		)
	}
	return true
}

func (p *parser) parseMessageStatement(hasMapEntryOpt *bool, mapEntryOptSpan *span.Span) bool {
	if p.atSymbol(";") {
		p.b.StartNode(cst.KindEmptyDecl)
		p.bump()
		p.b.FinishNode()
		return true
	}

	cp := p.b.Mark()
	vis := VisibilityUnset
	if p.atIdent("export") || p.atIdent("local") {
		var ok bool
		vis, ok = p.parseVisibility()
		if !ok {
			p.b.StartNodeAt(cp, cst.KindError)
			p.b.FinishNode()
			return false
		}
	}

	switch {
	case p.atIdent("message"):
		return p.parseMessageDecl(cp, vis)
	case p.atIdent("enum"):
		return p.parseEnumDecl(cp, vis)
	case p.atIdent("extensions"):
		return p.parseExtensionsDecl(cp)
	case p.atIdent("reserved"):
		return p.parseReservedDecl(cp, false)
	case p.atIdent("extend"):
		return p.parseExtendDecl(cp)
	case p.atIdent("option"):
		meta, sp, ok := p.parseOptionDecl(cp)
		if ok && meta.firstName == "map_entry" && !meta.firstIsExt && !*hasMapEntryOpt {
			*hasMapEntryOpt = true
			*mapEntryOptSpan = sp
		}
		return ok
	case p.atIdent("oneof"):
		return p.parseOneofDecl(cp)
	default:
		return p.parseFieldOrGroup(cp, fieldCtxMessage)
	}
}

func isDeclKeywordAfterLabel(word string) bool {
	switch word {
	case "message", "enum", "oneof", "extend", "extensions", "reserved",
		"option", "optional", "repeated", "required", "export", "local",
		"service", "rpc":
		return true
	default:
		return false
	}
}

func (p *parser) canStartFieldTypeAfterLabelAtNewLine() bool {
	if p.cur.Kind == token.KindIdent && p.nthIsSymbol(1, ":") {
		return false
	}
	if p.atIdent("map") && p.nthIsSymbol(1, "<") {
		return false
	}
	nextK, ok := p.scanIdentChainFrom(0)
	if !ok {
		return false
	}
	if p.nth(nextK).Kind == token.KindIdent && p.nthIsSymbol(nextK+1, "=") {
		if nextK == 1 && p.atIdent("option") {
			return p.nth(nextK+2).Kind == token.KindInt
		}
		return true
	}
	return !isDeclKeywordAfterLabel(p.curText())
}

func (p *parser) parseFieldOrGroup(cp cst.Checkpoint, ctx fieldContext) bool {
	hasLabel := false
	sawLabel := false
	if ctx != fieldCtxOneof {
		if p.atIdent("optional") || p.atIdent("repeated") || p.atIdent("required") {
			if p.mode.IsEdition() {
				if p.atIdent("optional") {
					p.errorCurrent(
						CodeUnsupportedLabel,
						"Label \"optional\" is not supported in editions. By default, all singular fields have presence unless features.field_presence is set.",
					)
				} else if p.atIdent("required") {
					p.errorCurrent(
						CodeUnsupportedLabel,
						"Label \"required\" is not supported in editions, use features.field_presence = LEGACY_REQUIRED.",
					)
				}
			}
			hasLabel = true
			sawLabel = true
			p.bump()
		}
	} else if p.atIdent("optional") || p.atIdent("repeated") || p.atIdent("required") {
		p.errorCurrent(
			CodeOneofFieldLabel,
			"Fields in oneofs must not have labels (required / optional / repeated).",
		)
		sawLabel = true
		p.bump()
	}

	if sawLabel && p.atNewLine() && !p.canStartFieldTypeAfterLabelAtNewLine() {
		p.errorCurrent(CodeUnexpectedToken, "Expected type name.")
		p.b.StartNodeAt(cp, cst.KindFieldDecl)
		p.b.FinishNode()
		return false
	}

	isMap := false
	scalar := ScalarNone

	// Exact 2-token "map" + "<" lookahead rule:
	// If "map" is followed by "<", parse MapType; otherwise "map" is consumed
	// alone as a user-defined TypeRef without consuming ".SubType"!
	if p.atIdent("map") {
		if p.nthIsSymbol(1, "<") {
			isMap = true
			if !p.parseMapType(ctx, hasLabel) {
				p.finishNonEmpty(cp, cst.KindFieldDecl)
				return false
			}
		} else {
			if !hasLabel && ctx != fieldCtxOneof && p.mode.IsProto2() {
				p.errorCurrent(CodeMissingLabel, "Expected \"required\", \"optional\", or \"repeated\".")
			}
			tMark := p.b.Mark()
			p.bump() // "map" as standalone TypeRef
			p.b.StartNodeAt(tMark, cst.KindTypeRef)
			p.b.FinishNode()
		}
	} else {
		if !hasLabel && ctx != fieldCtxOneof && p.mode.IsProto2() {
			p.errorCurrent(CodeMissingLabel, "Expected \"required\", \"optional\", or \"repeated\".")
		}
		var ok bool
		scalar, ok = p.parseTypeRef(typeCtxField)
		if !ok {
			p.finishNonEmpty(cp, cst.KindFieldDecl)
			return false
		}
	}

	fieldKind := cst.KindFieldDecl
	if scalar == ScalarGroup {
		fieldKind = cst.KindGroupDecl
	}

	nameStr, nameTok, ok := p.expectGuardedIdent(func() bool { return p.nthIsSymbol(1, "=") }, "Expected field name.")
	if !ok {
		p.b.StartNodeAt(cp, fieldKind)
		p.b.FinishNode()
		return false
	}

	if !p.expectSymbol("=", CodeUnexpectedToken, "Missing field number.") {
		p.b.StartNodeAt(cp, fieldKind)
		p.b.FinishNode()
		return false
	}

	if _, _, ok := p.consumeInt32("Expected field number."); !ok {
		p.b.StartNodeAt(cp, fieldKind)
		p.b.FinishNode()
		return false
	}

	if p.atSymbol("[") {
		if !p.parseCompactOptions(true, scalar, isMap) {
			p.b.StartNodeAt(cp, fieldKind)
			p.b.FinishNode()
			return false
		}
	}

	if scalar == ScalarGroup {
		if len(nameStr) == 0 || nameStr[0] < 'A' || nameStr[0] > 'Z' {
			p.errorAt(nameTok.Span, CodeGroupNameCapitalization, "Group names must start with a capital letter.")
		}
		if !p.atSymbol("{") {
			p.errorCurrent(CodeMissingGroupBody, "Missing group body.")
			p.b.StartNodeAt(cp, cst.KindGroupDecl)
			p.b.FinishNode()
			return false
		}
		p.groupDepth++
		defer func() { p.groupDepth-- }()
		if p.groupDepth > maxGroupParseDepth {
			p.errorCurrent(CodeMaxMessageNesting, "Reached maximum recursion limit for nested messages.")
			eMark := p.b.Mark()
			p.bump() // "{"
			p.skipRestOfBlock()
			p.b.StartNodeAt(eMark, cst.KindError)
			p.b.FinishNode()
			p.b.StartNodeAt(cp, cst.KindGroupDecl)
			p.b.FinishNode()
			return true
		}
		bodyOK := p.parseMessageBody("message")
		p.b.StartNodeAt(cp, cst.KindGroupDecl)
		p.b.FinishNode()
		return bodyOK
	}

	semiOK := p.expectSemicolon()
	p.b.StartNodeAt(cp, cst.KindFieldDecl)
	p.b.FinishNode()
	return semiOK
}

func (p *parser) parseMapType(ctx fieldContext, hasLabel bool) bool {
	if ctx == fieldCtxOneof {
		p.errorCurrent(CodeMapInOneof, "Map fields are not allowed in oneofs.")
		return false
	}
	if hasLabel {
		p.errorCurrent(CodeMapWithLabel, "Field labels (required/optional/repeated) are not allowed on map fields.")
		return false
	}
	if ctx == fieldCtxExtend {
		p.errorCurrent(CodeMapExtension, "Map fields are not allowed to be extensions.")
		return false
	}

	mMark := p.b.Mark()
	p.bump() // "map"
	if !p.expectSymbol("<", CodeUnexpectedToken, "") {
		p.b.StartNodeAt(mMark, cst.KindMapType)
		p.b.FinishNode()
		return false
	}
	if _, ok := p.parseTypeRef(typeCtxMapKey); !ok {
		p.b.StartNodeAt(mMark, cst.KindMapType)
		p.b.FinishNode()
		return false
	}
	if !p.expectSymbol(",", CodeUnexpectedToken, "") {
		p.b.StartNodeAt(mMark, cst.KindMapType)
		p.b.FinishNode()
		return false
	}
	if _, ok := p.parseTypeRef(typeCtxMapValue); !ok {
		p.b.StartNodeAt(mMark, cst.KindMapType)
		p.b.FinishNode()
		return false
	}
	ok := p.expectSymbol(">", CodeUnexpectedToken, "")
	p.b.StartNodeAt(mMark, cst.KindMapType)
	p.b.FinishNode()
	return ok
}

func (p *parser) canContinueTypeRefIdentAtNewLine(tctx typeRefContext) bool {
	nextK, ok := p.scanIdentChainFrom(0)
	if !ok {
		return false
	}
	switch tctx {
	case typeCtxExtend:
		return p.nthIsSymbol(nextK, "{")
	case typeCtxMethod:
		return p.nthIsSymbol(nextK, ")")
	case typeCtxMapKey:
		return p.nthIsSymbol(nextK, ",")
	case typeCtxMapValue:
		return p.nthIsSymbol(nextK, ">")
	case typeCtxField:
		if p.nth(nextK).Kind != token.KindIdent || !p.nthIsSymbol(nextK+1, "=") {
			return false
		}
		return !(nextK == 1 && p.atIdent("option") && p.nth(nextK+2).Kind != token.KindInt)
	default:
		return false
	}
}

// parseTypeRef parses a TypeRef node in tctx. When tctx.userDefinedOnly() is
// true (in `extend` and `rpc`), built-in scalar/group keywords without a
// leading '.' emit "Expected message type." and recover by consuming the keyword.
func (p *parser) parseTypeRef(tctx typeRefContext) (ScalarType, bool) {
	tMark := p.b.Mark()
	if tctx != typeCtxField && p.atNewLine() && (p.cur.Kind == token.KindIdent || p.atSymbol(".")) && !p.canContinueTypeRefIdentAtNewLine(tctx) {
		p.errorCurrent(CodeUnexpectedToken, "Expected type name.")
		return ScalarNone, false
	}
	if p.cur.Kind == token.KindIdent {
		txt := p.curText()
		if tctx.userDefinedOnly() {
			if _, ok := LookupScalar(txt); ok {
				p.errorCurrent(CodeUnexpectedToken, "Expected message type.")
				p.bump()
				p.b.StartNodeAt(tMark, cst.KindTypeRef)
				p.b.FinishNode()
				return ScalarNone, true
			}
		} else {
			sc, replacement, ok := LookupScalarForMode(txt, p.mode)
			if ok {
				if sc == ScalarGroup && p.mode.IsEdition() {
					p.errorCurrent(
						CodeGroupInEditions,
						"Group syntax is no longer supported in editions. To get group behavior you can specify features.message_encoding = DELIMITED on a message field.",
					)
				}
				p.bump()
				p.b.StartNodeAt(tMark, cst.KindTypeRef)
				p.b.FinishNode()
				return sc, true
			}
			if replacement != "" {
				p.errorCurrent(
					CodeObsoleteUnstableType,
					fmt.Sprintf("Type '%s' is obsolete in unstable editions, use '%s' instead.", txt, replacement),
				)
				p.bump()
				p.b.StartNodeAt(tMark, cst.KindTypeRef)
				p.b.FinishNode()
				return ScalarNone, true
			}
		}
	}

	qMark := p.b.Mark()
	hasLeadingDot := false
	if p.atSymbol(".") {
		hasLeadingDot = true
		p.bump()
	}
	allowIdent := func() bool { return p.canContinueTypeRefIdentAtNewLine(tctx) }
	firstGuard := allowIdent
	if !hasLeadingDot && tctx == typeCtxField {
		firstGuard = nil
	}
	if _, _, ok := p.expectGuardedIdent(firstGuard, "Expected type name."); !ok {
		p.finishNonEmpty(qMark, cst.KindQualifiedIdent)
		p.finishNonEmpty(tMark, cst.KindTypeRef)
		return ScalarNone, false
	}
	for p.atSymbol(".") && (!p.atNewLine() || p.canContinueTypeRefIdentAtNewLine(tctx)) {
		p.bump()
		if _, _, ok := p.expectGuardedIdent(allowIdent, "Expected identifier."); !ok {
			p.b.StartNodeAt(qMark, cst.KindQualifiedIdent)
			p.b.FinishNode()
			p.b.StartNodeAt(tMark, cst.KindTypeRef)
			p.b.FinishNode()
			return ScalarNone, false
		}
	}
	p.b.StartNodeAt(qMark, cst.KindQualifiedIdent)
	p.b.FinishNode()
	p.b.StartNodeAt(tMark, cst.KindTypeRef)
	p.b.FinishNode()
	return ScalarNone, true
}

func (p *parser) parseBracedMemberLoop(
	cp cst.Checkpoint,
	declKind cst.NodeKind,
	blockName string,
	scope parseScope,
	parseMember func(itemMark cst.Checkpoint) bool,
) bool {
	if !p.expectSymbol("{", CodeUnexpectedToken, "") {
		p.b.StartNodeAt(cp, declKind)
		p.b.FinishNode()
		return false
	}

	prevScope := p.scope
	p.scope = scope
	defer func() { p.scope = prevScope }()

	for {
		if p.atEOF() {
			p.errorCurrent(CodeMissingBrace, fmt.Sprintf("Reached end of input in %s definition (missing '}').", blockName))
			p.b.StartNodeAt(cp, declKind)
			p.b.FinishNode()
			return false
		}
		before := p.tokenCount
		itemMark := p.b.Mark()
		if !parseMember(itemMark) {
			p.skipStatement(before, scope)
		}
		if p.atSymbol("}") {
			p.bump()
			break
		}
		if p.tokenCount == before && !p.atEOF() {
			p.skipStatement(before, scope)
			if p.atSymbol("}") {
				p.bump()
				break
			}
		}
	}

	p.b.StartNodeAt(cp, declKind)
	p.b.FinishNode()
	return true
}

func (p *parser) parseOneofDecl(cp cst.Checkpoint) bool {
	p.bump() // "oneof"
	if _, ok := p.expectBlockDeclName(cp, cst.KindOneofDecl, "Expected oneof name."); !ok {
		return false
	}
	return p.parseBracedMemberLoop(cp, cst.KindOneofDecl, "oneof", scopeOneof, func(itemMark cst.Checkpoint) bool {
		if p.atIdent("option") {
			_, _, ok := p.parseOptionDecl(itemMark)
			return ok
		}
		return p.parseFieldOrGroup(itemMark, fieldCtxOneof)
	})
}

func (p *parser) canConsumeUnsignedRangeTo() bool {
	return p.atIdent("to") && (!p.atNewLine() || p.nthIsIdent(1, "max") || p.nth(1).Kind == token.KindInt)
}

func (p *parser) canConsumeRangeMax() bool {
	return p.atIdent("max") && (!p.atNewLine() || p.nthIsSymbol(1, ",") || p.nthIsSymbol(1, ";") || p.nthIsSymbol(1, "["))
}

func (p *parser) parseFieldNumberRange(
	cp, rMark cst.Checkpoint,
	declKind, rangeKind cst.NodeKind,
	startErrMsg string,
) bool {
	startVal, startSpan, ok := p.consumeInt32(startErrMsg)
	if !ok {
		p.b.StartNodeAt(cp, declKind)
		p.b.FinishNode()
		return false
	}
	if startVal == math.MaxInt32 {
		p.errorAt(startSpan, CodeFieldNumberOutOfBounds, "Field number out of bounds.")
		p.b.StartNodeAt(rMark, rangeKind)
		p.b.FinishNode()
		p.b.StartNodeAt(cp, declKind)
		p.b.FinishNode()
		return false
	}
	if p.canConsumeUnsignedRangeTo() {
		p.bump()
		if p.canConsumeRangeMax() {
			p.bump()
		} else {
			endVal, endSpan, ok := p.consumeInt32("Expected integer.")
			if !ok {
				p.b.StartNodeAt(rMark, rangeKind)
				p.b.FinishNode()
				p.b.StartNodeAt(cp, declKind)
				p.b.FinishNode()
				return false
			}
			if endVal == math.MaxInt32 {
				p.errorAt(endSpan, CodeFieldNumberOutOfBounds, "Field number out of bounds.")
				p.b.StartNodeAt(rMark, rangeKind)
				p.b.FinishNode()
				p.b.StartNodeAt(cp, declKind)
				p.b.FinishNode()
				return false
			}
		}
	}
	p.b.StartNodeAt(rMark, rangeKind)
	p.b.FinishNode()
	return true
}

func (p *parser) parseExtensionsDecl(cp cst.Checkpoint) bool {
	p.bump() // "extensions"
	for {
		rMark := p.b.Mark()
		if !p.parseFieldNumberRange(cp, rMark, cst.KindExtensionsDecl, cst.KindExtensionRange, "Expected field number range.") {
			return false
		}
		if !p.atSymbol(",") {
			break
		}
		p.bump()
	}

	if p.atSymbol("[") {
		if !p.parseCompactOptions(false, ScalarNone, false) {
			p.b.StartNodeAt(cp, cst.KindExtensionsDecl)
			p.b.FinishNode()
			return false
		}
	}

	ok := p.expectSemicolon()
	p.b.StartNodeAt(cp, cst.KindExtensionsDecl)
	p.b.FinishNode()
	return ok
}

func (p *parser) parseReservedDecl(cp cst.Checkpoint, inEnum bool) bool {
	p.bump() // "reserved"

	firstErrMsg := "Expected field name or number range."
	if inEnum {
		firstErrMsg = "Expected enum value or number range."
	}

	switch p.cur.Kind {
	case token.KindString:
		if p.mode.IsEdition() {
			p.errorCurrent(
				CodeReservedStringInEditions,
				"Reserved names must be identifiers in editions, not string literals.",
			)
			p.b.StartNodeAt(cp, cst.KindReservedDecl)
			p.b.FinishNode()
			return false
		}
		errMsg := "Expected field name string literal."
		if inEnum {
			errMsg = "Expected enum value string literal."
		}
		for {
			strSpan := p.cur.Span
			name, ok := p.parseStringLiteral(errMsg)
			if !ok {
				p.b.StartNodeAt(cp, cst.KindReservedDecl)
				p.b.FinishNode()
				return false
			}
			if !token.IsIdent(name) {
				p.warnAt(
					strSpan,
					CodeReservedInvalidIdentWarn,
					fmt.Sprintf("Reserved name %q is not a valid identifier.", name),
				)
			}
			if !p.atSymbol(",") {
				break
			}
			p.bump()
		}

	case token.KindIdent:
		canContinueIdent := func() bool { return p.nthIsSymbol(1, ",") || p.nthIsSymbol(1, ";") }
		if !p.mode.IsEdition() {
			if p.atNewLine() && !canContinueIdent() && p.canStartStatementAtNewLine(p.scope) {
				p.errorCurrent(CodeUnexpectedToken, firstErrMsg)
			} else {
				p.errorCurrent(
					CodeReservedIdentPreEditions,
					"Reserved names must be string literals. (Only editions supports identifiers.)",
				)
			}
			p.b.StartNodeAt(cp, cst.KindReservedDecl)
			p.b.FinishNode()
			return false
		}
		errMsg := "Expected field name identifier."
		if inEnum {
			errMsg = "Expected enum value identifier."
		}
		first := true
		for {
			expectMsg := errMsg
			if first {
				expectMsg = firstErrMsg
			}
			if _, _, ok := p.expectGuardedIdent(canContinueIdent, expectMsg); !ok {
				p.b.StartNodeAt(cp, cst.KindReservedDecl)
				p.b.FinishNode()
				return false
			}
			first = false
			if !p.atSymbol(",") {
				break
			}
			p.bump()
		}

	default:
		first := true
		for {
			rMark := p.b.Mark()
			if inEnum {
				errMsg := "Expected enum number range."
				if first {
					errMsg = firstErrMsg
				}
				if _, ok := p.parseSignedInt32Element(errMsg); !ok {
					p.b.StartNodeAt(cp, cst.KindReservedDecl)
					p.b.FinishNode()
					return false
				}
				if p.atIdent("to") && (!p.atNewLine() || p.nthIsIdent(1, "max") || p.nth(1).Kind == token.KindInt || (p.nthIsSymbol(1, "-") && p.nth(2).Kind == token.KindInt)) {
					p.bump()
					if p.canConsumeRangeMax() {
						p.bump()
					} else if _, ok := p.parseSignedInt32Element("Expected integer."); !ok {
						p.b.StartNodeAt(rMark, cst.KindReservedRange)
						p.b.FinishNode()
						p.b.StartNodeAt(cp, cst.KindReservedDecl)
						p.b.FinishNode()
						return false
					}
				}
				p.b.StartNodeAt(rMark, cst.KindReservedRange)
				p.b.FinishNode()
			} else {
				errMsg := "Expected field number range."
				if first {
					errMsg = firstErrMsg
				}
				if !p.parseFieldNumberRange(cp, rMark, cst.KindReservedDecl, cst.KindReservedRange, errMsg) {
					return false
				}
			}
			first = false
			if !p.atSymbol(",") {
				break
			}
			p.bump()
		}
	}

	ok := p.expectSemicolon()
	p.b.StartNodeAt(cp, cst.KindReservedDecl)
	p.b.FinishNode()
	return ok
}

func (p *parser) parseExtendDecl(cp cst.Checkpoint) bool {
	p.bump() // "extend"
	if _, ok := p.parseTypeRef(typeCtxExtend); !ok {
		p.b.StartNodeAt(cp, cst.KindExtendDecl)
		p.b.FinishNode()
		return false
	}
	return p.parseBracedMemberLoop(cp, cst.KindExtendDecl, "extend", scopeExtend, func(itemMark cst.Checkpoint) bool {
		return p.parseFieldOrGroup(itemMark, fieldCtxExtend)
	})
}

func (p *parser) parseEnumDecl(cp cst.Checkpoint, _ VisibilityKind) bool {
	p.bump() // "enum"
	enumName, ok := p.expectBlockDeclName(cp, cst.KindEnumDecl, "Expected enum name.")
	if !ok {
		return false
	}
	if !p.expectSymbol("{", CodeUnexpectedToken, "") {
		p.b.StartNodeAt(cp, cst.KindEnumDecl)
		p.b.FinishNode()
		return false
	}

	prevScope := p.scope
	p.scope = scopeEnum
	defer func() { p.scope = prevScope }()

	seenAllowAlias := false
	allowAliasTrue := false
	var allowAliasSpan span.Span
	seenNumbers := make(map[int32]struct{})
	hasDuplicateNumber := false

	for !p.atSymbol("}") {
		if p.atEOF() {
			p.errorCurrent(CodeMissingBrace, "Reached end of input in enum definition (missing '}').")
			p.b.StartNodeAt(cp, cst.KindEnumDecl)
			p.b.FinishNode()
			return false
		}
		before := p.tokenCount
		stmtOK := false
		switch {
		case p.atSymbol(";"):
			p.b.StartNode(cst.KindEmptyDecl)
			p.bump()
			p.b.FinishNode()
			stmtOK = true

		case p.atIdent("option"):
			oMark := p.b.Mark()
			meta, optSpan, ok := p.parseOptionDecl(oMark)
			stmtOK = ok
			if ok && !seenAllowAlias && meta.partCount == 1 && !meta.firstIsExt && meta.firstName == "allow_alias" {
				seenAllowAlias = true
				allowAliasTrue = meta.identValue == "true"
				allowAliasSpan = optSpan
			}

		case p.atIdent("reserved"):
			rMark := p.b.Mark()
			stmtOK = p.parseReservedDecl(rMark, true)

		default:
			vMark := p.b.Mark()
			var num int32
			num, stmtOK = p.parseEnumValueDecl(vMark)
			if stmtOK {
				if _, dup := seenNumbers[num]; dup {
					hasDuplicateNumber = true
				} else {
					seenNumbers[num] = struct{}{}
				}
			}
		}

		if !stmtOK {
			p.skipStatement(before, scopeEnum)
		} else if p.tokenCount == before && !p.atEOF() && !p.atSymbol("}") {
			p.skipStatement(before, scopeEnum)
		}
	}
	p.bump() // "}"
	p.b.StartNodeAt(cp, cst.KindEnumDecl)
	p.b.FinishNode()

	if seenAllowAlias && !allowAliasTrue {
		p.errorAt(
			allowAliasSpan,
			CodeAllowAliasFalse,
			fmt.Sprintf("%q declares 'option allow_alias = false;' which has no effect. Please remove the declaration.", enumName),
		)
	} else if allowAliasTrue && !hasDuplicateNumber {
		p.errorAt(
			allowAliasSpan,
			CodeUnusedAllowAlias,
			fmt.Sprintf("%q declares support for enum aliases but no enum values share field numbers. Please remove the unnecessary 'option allow_alias = true;' declaration.", enumName),
		)
	}
	return true
}

func (p *parser) parseEnumValueDecl(cp cst.Checkpoint) (int32, bool) {
	if _, _, ok := p.expectIdent(CodeUnexpectedToken, "Expected enum constant name."); !ok {
		return 0, false
	}
	if !p.expectSymbol("=", CodeUnexpectedToken, "Missing numeric value for enum constant.") {
		p.b.StartNodeAt(cp, cst.KindEnumValueDecl)
		p.b.FinishNode()
		return 0, false
	}
	num, ok := p.parseSignedInt32Element("Expected integer.")
	if !ok {
		p.b.StartNodeAt(cp, cst.KindEnumValueDecl)
		p.b.FinishNode()
		return 0, false
	}
	if p.atSymbol("[") {
		if !p.parseCompactOptions(false, ScalarNone, false) {
			p.b.StartNodeAt(cp, cst.KindEnumValueDecl)
			p.b.FinishNode()
			return 0, false
		}
	}
	semiOK := p.expectSemicolon()
	p.b.StartNodeAt(cp, cst.KindEnumValueDecl)
	p.b.FinishNode()
	return num, semiOK
}

func (p *parser) parseServiceDecl(cp cst.Checkpoint) bool {
	p.bump() // "service"
	if _, ok := p.expectBlockDeclName(cp, cst.KindServiceDecl, "Expected service name."); !ok {
		return false
	}
	if !p.expectSymbol("{", CodeUnexpectedToken, "") {
		p.b.StartNodeAt(cp, cst.KindServiceDecl)
		p.b.FinishNode()
		return false
	}

	prevScope := p.scope
	p.scope = scopeService
	defer func() { p.scope = prevScope }()

	for !p.atSymbol("}") {
		if p.atEOF() {
			p.errorCurrent(CodeMissingBrace, "Reached end of input in service definition (missing '}').")
			p.b.StartNodeAt(cp, cst.KindServiceDecl)
			p.b.FinishNode()
			return false
		}
		before := p.tokenCount
		stmtOK := false
		switch {
		case p.atSymbol(";"):
			p.b.StartNode(cst.KindEmptyDecl)
			p.bump()
			p.b.FinishNode()
			stmtOK = true
		case p.atIdent("option"):
			oMark := p.b.Mark()
			_, _, stmtOK = p.parseOptionDecl(oMark)
		default:
			mMark := p.b.Mark()
			stmtOK = p.parseMethodDecl(mMark)
		}
		if !stmtOK {
			p.skipStatement(before, scopeService)
		} else if p.tokenCount == before && !p.atEOF() && !p.atSymbol("}") {
			p.skipStatement(before, scopeService)
		}
	}
	p.bump() // "}"
	p.b.StartNodeAt(cp, cst.KindServiceDecl)
	p.b.FinishNode()
	return true
}

func (p *parser) parseMethodDecl(cp cst.Checkpoint) bool {
	if !p.atIdent("rpc") {
		p.errorCurrent(CodeUnexpectedToken, "Expected \"rpc\".")
		return false
	}
	p.bump() // "rpc"

	if _, _, ok := p.expectGuardedIdent(func() bool { return p.nthIsSymbol(1, "(") }, "Expected method name."); !ok {
		p.b.StartNodeAt(cp, cst.KindMethodDecl)
		p.b.FinishNode()
		return false
	}
	if !p.parseMethodType() {
		p.b.StartNodeAt(cp, cst.KindMethodDecl)
		p.b.FinishNode()
		return false
	}
	if !p.atIdent("returns") {
		p.errorCurrent(CodeUnexpectedToken, "Expected \"returns\".")
		p.b.StartNodeAt(cp, cst.KindMethodDecl)
		p.b.FinishNode()
		return false
	}
	p.bump() // "returns"

	if !p.parseMethodType() {
		p.b.StartNodeAt(cp, cst.KindMethodDecl)
		p.b.FinishNode()
		return false
	}

	if p.atSymbol("{") {
		p.bump() // "{"
		prevScope := p.scope
		p.scope = scopeMethod
		defer func() { p.scope = prevScope }()
		for !p.atSymbol("}") {
			if p.atEOF() {
				p.errorCurrent(CodeMissingBrace, "Reached end of input in method options (missing '}').")
				p.b.StartNodeAt(cp, cst.KindMethodDecl)
				p.b.FinishNode()
				return false
			}
			before := p.tokenCount
			if p.atSymbol(";") {
				p.b.StartNode(cst.KindEmptyDecl)
				p.bump()
				p.b.FinishNode()
			} else if p.atIdent("option") {
				oMark := p.b.Mark()
				if _, _, ok := p.parseOptionDecl(oMark); !ok {
					p.skipStatement(before, scopeMethod)
				}
			} else {
				p.errorCurrent(CodeUnexpectedToken, "Expected \"option\" or \"}\".")
				p.skipStatement(before, scopeMethod)
			}
			if p.tokenCount == before && !p.atEOF() && !p.atSymbol("}") {
				p.skipStatement(before, scopeMethod)
			}
		}
		p.bump() // "}"
		p.b.StartNodeAt(cp, cst.KindMethodDecl)
		p.b.FinishNode()
		return true
	}

	ok := p.expectSemicolon()
	p.b.StartNodeAt(cp, cst.KindMethodDecl)
	p.b.FinishNode()
	return ok
}

func (p *parser) parseMethodType() bool {
	mtMark := p.b.Mark()
	if !p.expectSymbol("(", CodeUnexpectedToken, "") {
		return false
	}
	if p.atIdent("stream") {
		p.bump()
	}
	if _, ok := p.parseTypeRef(typeCtxMethod); !ok {
		p.b.StartNodeAt(mtMark, cst.KindMethodType)
		p.b.FinishNode()
		return false
	}
	ok := p.expectSymbol(")", CodeUnexpectedToken, "")
	p.b.StartNodeAt(mtMark, cst.KindMethodType)
	p.b.FinishNode()
	return ok
}

type parsedOptionMeta struct {
	partCount  int
	firstName  string
	firstIsExt bool
	identValue string
}

func (p *parser) parseOptionDecl(cp cst.Checkpoint) (parsedOptionMeta, span.Span, bool) {
	optStart := p.cur.Span.Start
	p.bump() // "option"
	meta, ok := p.parseOptionNameAndValue(optCtxDecl)
	if !ok {
		p.b.StartNodeAt(cp, cst.KindOptionDecl)
		p.b.FinishNode()
		return meta, span.Span{}, false
	}
	endOffset := p.prevEnd
	if p.atSymbol(";") {
		endOffset = p.cur.Span.End
	}
	semiOK := p.expectSemicolon()
	p.b.StartNodeAt(cp, cst.KindOptionDecl)
	p.b.FinishNode()
	return meta, span.Span{Start: optStart, End: endOffset}, semiOK
}

func (p *parser) isEnumOrFieldAssignAtNewLine() bool {
	if p.cur.Kind != token.KindIdent || !p.nthIsSymbol(1, "=") {
		return false
	}
	if p.nth(2).Kind == token.KindInt {
		return p.nthIsSymbol(3, ";") || p.nthIsSymbol(3, "[")
	}
	if p.nthIsSymbol(2, "-") && p.nth(3).Kind == token.KindInt {
		return p.nthIsSymbol(4, ";") || p.nthIsSymbol(4, "[")
	}
	return false
}

func (p *parser) parseCompactOptions(isField bool, fieldScalar ScalarType, isMap bool) bool {
	coMark := p.b.Mark()
	p.bump() // "["

	seenDefault := false
	seenJSONName := false

	for {
		if p.atNewLine() && p.isEnumOrFieldAssignAtNewLine() {
			p.errorCurrent(CodeUnexpectedToken, "Expected option assignment.")
			p.b.StartNodeAt(coMark, cst.KindCompactOptions)
			p.b.FinishNode()
			return false
		}
		aMark := p.b.Mark()
		switch {
		case isField && p.atIdent("default") && (!p.atNewLine() || p.nthIsSymbol(1, "=")):
			if seenDefault {
				p.errorCurrent(CodeDuplicateDefault, "Already set option \"default\".")
			}
			seenDefault = true
			if !p.parseDefaultOptionAssign(aMark, fieldScalar, isMap) {
				p.recoverCompactOptions(coMark)
				return false
			}

		case isField && p.atIdent("json_name") && (!p.atNewLine() || p.nthIsSymbol(1, "=")):
			if seenJSONName {
				p.errorCurrent(CodeDuplicateJSONName, "Already set option \"json_name\".")
			}
			seenJSONName = true
			if !p.parseJSONNameOptionAssign(aMark) {
				p.recoverCompactOptions(coMark)
				return false
			}

		default:
			if _, ok := p.parseOptionNameAndValue(optCtxCompact); !ok {
				p.finishNonEmpty(aMark, cst.KindOptionAssign)
				p.recoverCompactOptions(coMark)
				return false
			}
			p.b.StartNodeAt(aMark, cst.KindOptionAssign)
			p.b.FinishNode()
		}

		if !p.atSymbol(",") {
			break
		}
		p.bump() // ","
	}

	ok := p.expectSymbol("]", CodeUnexpectedToken, "")
	p.b.StartNodeAt(coMark, cst.KindCompactOptions)
	p.b.FinishNode()
	return ok
}

func (p *parser) isTypedFieldAssignAtNewLine() bool {
	nextK, ok := p.scanIdentChainFrom(0)
	return ok && p.nth(nextK).Kind == token.KindIdent && p.nthIsSymbol(nextK+1, "=")
}

func (p *parser) isTypedFieldDeclFrom(startK int) bool {
	nextK, ok := p.scanIdentChainFrom(startK)
	if !ok || p.nth(nextK).Kind != token.KindIdent {
		return false
	}
	if p.nthIsSymbol(nextK+1, "=") {
		return true
	}
	return !p.lineBreakBeforeNth(nextK) &&
		(p.nthIsSymbol(nextK+1, ";") ||
			p.nthIsSymbol(nextK+1, "}") ||
			p.nth(nextK+1).Kind == token.KindEOF ||
			(p.lineBreakBeforeNth(nextK+1) && !p.nthIsSymbol(nextK+1, ">")))
}

func (p *parser) isOptionDeclFrom(startK int) bool {
	return p.nthIsIdent(startK, "option") &&
		(p.nthIsSymbol(startK+1, "(") || (p.nth(startK+1).Kind == token.KindIdent && (p.nthIsSymbol(startK+2, "=") || p.nthIsSymbol(startK+2, "."))))
}

func (p *parser) isExtendDeclFrom(startK int) bool {
	nextK, ok := p.scanIdentChainFrom(startK + 1)
	return ok && p.nthIsSymbol(nextK, "{")
}

func (p *parser) isVisibilityBlockDeclFrom(startK int) bool {
	return (p.nthIsIdent(startK+1, "message") || p.nthIsIdent(startK+1, "enum")) &&
		p.nth(startK+2).Kind == token.KindIdent
}

func (p *parser) isReservedDeclFrom(startK int, allowNeg bool) bool {
	if !p.nthIsIdent(startK, "reserved") {
		return false
	}
	switch p.nth(startK + 1).Kind {
	case token.KindInt, token.KindString:
		return true
	case token.KindIdent:
		return !p.nthIsSymbol(startK+2, ":")
	default:
		return allowNeg && p.nthIsSymbol(startK+1, "-") && p.nth(startK+2).Kind == token.KindInt
	}
}

func (p *parser) isLabeledFieldOrGroupFrom(startK int) bool {
	return (p.nthIsIdent(startK, "optional") || p.nthIsIdent(startK, "repeated") || p.nthIsIdent(startK, "required")) &&
		p.isTypedFieldDeclFrom(startK+1)
}

func (p *parser) canEscapeAngleOptionFrom(startK int, scope parseScope) bool {
	if p.lineBreakBeforeNth(startK + 1) {
		return false
	}
	if p.nthIsSymbol(startK, ".") {
		return (scope == scopeMessage || scope == scopeOneof || scope == scopeExtend) &&
			p.isTypedFieldDeclFrom(startK)
	}
	tok := p.nth(startK)
	if tok.Kind != token.KindIdent {
		return false
	}
	kw := p.lexText(tok)
	switch scope {
	case scopeFile:
		switch kw {
		case "syntax", "edition":
			return p.nthIsSymbol(startK+1, "=")
		case "package", "message", "enum", "service":
			return p.nth(startK+1).Kind == token.KindIdent
		case "import":
			return p.nth(startK+1).Kind == token.KindString ||
				((p.nthIsIdent(startK+1, "public") || p.nthIsIdent(startK+1, "weak") || p.nthIsIdent(startK+1, "option")) && p.nth(startK+2).Kind == token.KindString)
		case "option":
			return p.isOptionDeclFrom(startK)
		case "extend":
			return p.isExtendDeclFrom(startK)
		case "export", "local":
			return p.isVisibilityBlockDeclFrom(startK)
		default:
			return false
		}

	case scopeMessage:
		switch kw {
		case "message", "enum", "oneof":
			if p.nth(startK+1).Kind == token.KindIdent && p.nthIsSymbol(startK+2, "{") {
				return true
			}
		case "export", "local":
			if p.isVisibilityBlockDeclFrom(startK) {
				return true
			}
		case "option":
			if p.isOptionDeclFrom(startK) {
				return true
			}
		case "reserved":
			if p.isReservedDeclFrom(startK, false) {
				return true
			}
		case "extensions":
			if p.nth(startK+1).Kind == token.KindInt {
				return true
			}
		case "extend":
			if p.isExtendDeclFrom(startK) {
				return true
			}
		case "optional", "repeated", "required":
			if p.isLabeledFieldOrGroupFrom(startK) {
				return true
			}
		case "map":
			if p.nthIsSymbol(startK+1, "<") {
				nextK, ok := p.scanIdentChainFrom(startK + 2)
				return ok && p.nthIsSymbol(nextK, ",")
			}
		}
		return p.isTypedFieldDeclFrom(startK)

	case scopeOneof:
		return p.isOptionDeclFrom(startK) || p.isTypedFieldDeclFrom(startK)

	case scopeExtend:
		return p.isLabeledFieldOrGroupFrom(startK) || p.isTypedFieldDeclFrom(startK)

	case scopeEnum:
		return p.isOptionDeclFrom(startK) || p.isReservedDeclFrom(startK, true) || p.nthIsSymbol(startK+1, "=")

	case scopeService:
		return p.isOptionDeclFrom(startK) || (kw == "rpc" && p.nth(startK+1).Kind == token.KindIdent)

	default:
		return p.isOptionDeclFrom(startK)
	}
}

func (p *parser) canEscapeAngleOptionAtNewLine(scope parseScope) bool {
	return p.canEscapeAngleOptionFrom(0, scope)
}

func (p *parser) recoverAngleOptionValue() bool {
	errMark := p.b.Mark()
	p.bump() // "<"
	angleDepth := 1
	for !p.atEOF() && angleDepth > 0 {
		if p.scope != scopeFile && p.atSymbol("}") {
			break
		}
		if p.atSymbol(";") && (p.nth(1).Kind == token.KindEOF ||
			(p.scope != scopeFile && p.nthIsSymbol(1, "}")) ||
			(p.lineBreakBeforeNth(1) && p.canEscapeAngleOptionFrom(1, p.scope))) {
			break
		}
		if p.atNewLine() && p.canEscapeAngleOptionAtNewLine(p.scope) {
			break
		}
		if p.cur.Kind == token.KindSymbol {
			switch p.curText() {
			case "{":
				p.bump()
				p.skipRestOfBlock()
				continue
			case "<":
				angleDepth++
			case ">":
				angleDepth--
			}
		}
		p.bump()
	}
	p.b.StartNodeAt(errMark, cst.KindError)
	p.b.FinishNode()
	return angleDepth == 0
}

func (p *parser) canEscapeCompactOptionsAtNewLine(scope parseScope) bool {
	if p.cur.Kind == token.KindIdent && p.nthIsSymbol(1, ":") {
		return false
	}
	notOptAssign := !p.nthIsSymbol(1, "=") && !p.nthIsSymbol(1, ".")
	switch scope {
	case scopeEnum:
		if (p.atIdent("option") || p.atIdent("reserved")) && notOptAssign {
			return true
		}
		return p.cur.Kind == token.KindIdent && p.nthIsSymbol(1, "=")

	case scopeMessage:
		if p.cur.Kind == token.KindIdent {
			switch p.curText() {
			case "message", "enum", "oneof", "extensions", "reserved",
				"option", "optional", "repeated", "required":
				if notOptAssign {
					return true
				}
			case "extend":
				if notOptAssign {
					return true
				}
				if nextK, ok := p.scanIdentChainFrom(1); ok && p.nthIsSymbol(nextK, "{") {
					return true
				}
			case "export", "local":
				if p.nthIsIdent(1, "message") || p.nthIsIdent(1, "enum") {
					return true
				}
			case "map":
				if p.nthIsSymbol(1, "<") {
					return true
				}
			}
		}
		return p.isTypedFieldAssignAtNewLine()

	case scopeOneof:
		return (p.atIdent("option") && notOptAssign) || p.isTypedFieldAssignAtNewLine()

	case scopeExtend:
		if (p.atIdent("optional") || p.atIdent("repeated") || p.atIdent("required")) && notOptAssign {
			return true
		}
		return p.isTypedFieldAssignAtNewLine()

	default:
		return false
	}
}

func (p *parser) recoverCompactOptions(coMark cst.Checkpoint) {
	errMark := p.b.Mark()
	bracketDepth := 1
	for !p.atEOF() && bracketDepth > 0 {
		if p.atSymbol(";") || p.atSymbol("{") || p.atSymbol("}") {
			break
		}
		if p.atNewLine() && !p.atSymbol("]") && p.canEscapeCompactOptionsAtNewLine(p.scope) {
			break
		}
		if p.atSymbol("[") {
			bracketDepth++
		} else if p.atSymbol("]") {
			bracketDepth--
			if bracketDepth == 0 {
				p.finishNonEmpty(errMark, cst.KindError)
				p.bump() // outer "]"
				p.b.StartNodeAt(coMark, cst.KindCompactOptions)
				p.b.FinishNode()
				return
			}
		}
		p.bump()
	}
	p.finishNonEmpty(errMark, cst.KindError)
	p.b.StartNodeAt(coMark, cst.KindCompactOptions)
	p.b.FinishNode()
}

func (p *parser) parseDefaultOptionAssign(aMark cst.Checkpoint, fieldScalar ScalarType, isMap bool) bool {
	p.wrapSingleIdentOptionName() // "default"
	if !p.expectSymbol("=", CodeUnexpectedToken, "") {
		p.b.StartNodeAt(aMark, cst.KindOptionAssign)
		p.b.FinishNode()
		return false
	}

	if fieldScalar == ScalarNone && !isMap {
		// Unresolved user-defined type_name: consume single value token unless at
		// EOF, an enclosing synchronization delimiter, or a new-line statement
		// starter not terminated by ',' or ']' (semantic linking validates whether
		// the type is an enum vs message or undefined).
		if p.atEOF() {
			p.errorCurrent(CodeInvalidDefault, "Unexpected end of stream while parsing default value.")
			p.b.StartNodeAt(aMark, cst.KindOptionAssign)
			p.b.FinishNode()
			return false
		}
		if p.atSymbol("]") || p.atSymbol(",") || p.atSymbol(";") || p.atSymbol("{") || p.atSymbol("}") ||
			(p.atNewLine() && !p.nthIsSymbol(1, ",") && !p.nthIsSymbol(1, "]") && (p.cur.Kind == token.KindIdent || p.canStartStatementAtNewLine(p.scope))) {
			p.errorCurrent(CodeInvalidDefault, "Expected identifier or literal for field default value.")
			p.b.StartNodeAt(aMark, cst.KindOptionAssign)
			p.b.FinishNode()
			return false
		}
		p.bump()
		p.b.StartNodeAt(aMark, cst.KindOptionAssign)
		p.b.FinishNode()
		return true
	}

	if isMap || fieldScalar == ScalarGroup {
		p.errorCurrent(CodeInvalidDefault, "Messages can't have default values.")
		p.b.StartNodeAt(aMark, cst.KindOptionAssign)
		p.b.FinishNode()
		return false
	}

	ok := true
	switch fieldScalar {
	case ScalarInt32, ScalarSint32, ScalarSfixed32:
		ok = p.parseSignedUintDefault(math.MaxInt32)
	case ScalarInt64, ScalarSint64, ScalarSfixed64:
		ok = p.parseSignedUintDefault(math.MaxInt64)
	case ScalarUint32, ScalarFixed32:
		ok = p.parseUnsignedDefault(math.MaxUint32)
	case ScalarUint64, ScalarFixed64:
		ok = p.parseUnsignedDefault(math.MaxUint64)
	case ScalarFloat, ScalarDouble:
		ok = p.parseFloatDefault()
	case ScalarBool:
		if (p.atIdent("true") || p.atIdent("false")) && (!p.atNewLine() || p.nthIsSymbol(1, ",") || p.nthIsSymbol(1, "]")) {
			p.bump()
		} else {
			p.errorCurrent(CodeInvalidDefault, "Expected \"true\" or \"false\".")
			ok = false
		}
	case ScalarString:
		_, ok = p.parseStringLiteral("Expected string for field default value.")
	case ScalarBytes:
		_, ok = p.parseStringLiteral("Expected string.")
	default:
		ok = false
	}

	p.b.StartNodeAt(aMark, cst.KindOptionAssign)
	p.b.FinishNode()
	return ok
}

func (p *parser) parseSignedUintDefault(maxPositive uint64) bool {
	maxVal := maxPositive
	vMark := p.b.Mark()
	neg := false
	if p.atSymbol("-") {
		neg = true
		maxVal++
		p.bump()
	}
	if p.cur.Kind != token.KindInt {
		p.errorCurrent(CodeInvalidDefault, "Expected integer for field default value.")
		if neg {
			p.b.StartNodeAt(vMark, cst.KindSignedNumber)
			p.b.FinishNode()
		}
		return false
	}
	intTok := p.cur
	txt := p.curText()
	p.bump()
	if neg {
		p.b.StartNodeAt(vMark, cst.KindSignedNumber)
		p.b.FinishNode()
	}
	if _, valid := token.ParseUintLiteral(txt, maxVal); !valid {
		p.errorAt(intTok.Span, CodeIntegerOutOfRange, "Integer out of range.")
	}
	return true
}

func (p *parser) parseUnsignedDefault(maxVal uint64) bool {
	vMark := p.b.Mark()
	neg := false
	if p.atSymbol("-") {
		neg = true
		p.errorCurrent(CodeInvalidDefault, "Unsigned field can't have negative default value.")
		p.bump()
	}
	if p.cur.Kind != token.KindInt {
		p.errorCurrent(CodeInvalidDefault, "Expected integer for field default value.")
		if neg {
			p.b.StartNodeAt(vMark, cst.KindSignedNumber)
			p.b.FinishNode()
		}
		return false
	}
	intTok := p.cur
	txt := p.curText()
	p.bump()
	if neg {
		p.b.StartNodeAt(vMark, cst.KindSignedNumber)
		p.b.FinishNode()
	}
	if _, valid := token.ParseUintLiteral(txt, maxVal); !valid {
		p.errorAt(intTok.Span, CodeIntegerOutOfRange, "Integer out of range.")
	}
	return true
}

func (p *parser) parseFloatDefault() bool {
	vMark := p.b.Mark()
	neg := false
	if p.atSymbol("-") {
		neg = true
		p.bump()
	}
	if p.atNewLine() && p.cur.Kind == token.KindIdent && !p.nthIsSymbol(1, ",") && !p.nthIsSymbol(1, "]") {
		if neg {
			p.b.StartNodeAt(vMark, cst.KindSignedNumber)
			p.b.FinishNode()
		}
		p.errorCurrent(CodeUnexpectedToken, "Expected number.")
		return false
	}
	ok := p.consumeProtoNumber("Expected number.")
	if neg {
		p.b.StartNodeAt(vMark, cst.KindSignedNumber)
		p.b.FinishNode()
	}
	return ok
}

func (p *parser) parseJSONNameOptionAssign(aMark cst.Checkpoint) bool {
	p.wrapSingleIdentOptionName() // "json_name"
	if !p.expectSymbol("=", CodeUnexpectedToken, "") {
		p.b.StartNodeAt(aMark, cst.KindOptionAssign)
		p.b.FinishNode()
		return false
	}
	_, ok := p.parseStringLiteral("Expected string for JSON name.")
	p.b.StartNodeAt(aMark, cst.KindOptionAssign)
	p.b.FinishNode()
	return ok
}

func (p *parser) wrapSingleIdentOptionName() {
	nMark := p.b.Mark()
	pMark := p.b.Mark()
	p.bump()
	p.b.StartNodeAt(pMark, cst.KindOptionNamePart)
	p.b.FinishNode()
	p.b.StartNodeAt(nMark, cst.KindOptionName)
	p.b.FinishNode()
}

func (p *parser) canContinueOptionValueIdentAtNewLine(octx optionContext) bool {
	if octx == optCtxCompact {
		return p.nthIsSymbol(1, ",") || p.nthIsSymbol(1, "]")
	}
	return p.nthIsSymbol(1, ";") || (p.lineBreakBeforeNth(1) && !p.canStartStatementAtNewLine(p.scope))
}

func (p *parser) canContinueOptionNameAfterDotAtNewLine() bool {
	nextK, ok := p.scanOptionNameChainFrom(1)
	return ok && p.nthIsSymbol(nextK, "=")
}

func (p *parser) parseOptionNameAndValue(octx optionContext) (parsedOptionMeta, bool) {
	var meta parsedOptionMeta
	nMark := p.b.Mark()
	firstName, firstExt, ok := p.parseOptionNamePart()
	if !ok {
		return meta, false
	}
	meta.partCount = 1
	meta.firstName = firstName
	meta.firstIsExt = firstExt

	for p.atSymbol(".") && (!p.atNewLine() || p.canContinueOptionNameAfterDotAtNewLine()) {
		p.bump()
		if _, _, ok := p.parseOptionNamePart(); !ok {
			p.b.StartNodeAt(nMark, cst.KindOptionName)
			p.b.FinishNode()
			return meta, false
		}
		meta.partCount++
	}
	p.b.StartNodeAt(nMark, cst.KindOptionName)
	p.b.FinishNode()

	if !p.expectSymbol("=", CodeUnexpectedToken, "") {
		return meta, false
	}

	vMark := p.b.Mark()
	isNeg := false
	if p.atSymbol("-") {
		isNeg = true
		p.bump()
	}

	switch p.cur.Kind {
	case token.KindEOF:
		if isNeg {
			p.b.StartNodeAt(vMark, cst.KindSignedNumber)
			p.b.FinishNode()
		}
		p.errorCurrent(CodeUnexpectedToken, "Unexpected end of stream while parsing option value.")
		return meta, false

	case token.KindIdent:
		if p.atNewLine() && !p.canContinueOptionValueIdentAtNewLine(octx) {
			if isNeg {
				p.b.StartNodeAt(vMark, cst.KindSignedNumber)
				p.b.FinishNode()
			}
			p.errorCurrent(CodeUnexpectedToken, "Expected option value.")
			return meta, false
		}
		identTok := p.cur
		txt := p.curText()
		p.bump()
		if isNeg {
			p.b.StartNodeAt(vMark, cst.KindSignedNumber)
			p.b.FinishNode()
			if txt != "inf" && txt != "nan" {
				p.errorAt(identTok.Span, CodeUnexpectedToken, "Identifier after '-' symbol must be inf or nan.")
				return meta, false
			}
			return meta, true
		}
		meta.identValue = txt
		return meta, true

	case token.KindInt:
		txt := p.curText()
		maxInt := uint64(math.MaxUint64)
		if isNeg {
			maxInt = uint64(math.MaxInt64) + 1
		}
		if _, fits := token.ParseUintLiteral(txt, maxInt); fits {
			p.bump()
			if isNeg {
				p.b.StartNodeAt(vMark, cst.KindSignedNumber)
				p.b.FinishNode()
			}
			return meta, true
		}
		// Overflowed int64/uint64: fall through to ConsumeNumber rules (decimal
		// overflows convert to double; octal/hex overflows emit Integer out of range).
		ok := p.consumeProtoNumber("Expected number.")
		if isNeg {
			p.b.StartNodeAt(vMark, cst.KindSignedNumber)
			p.b.FinishNode()
		}
		return meta, ok

	case token.KindFloat:
		p.bump()
		if isNeg {
			p.b.StartNodeAt(vMark, cst.KindSignedNumber)
			p.b.FinishNode()
		}
		return meta, true

	case token.KindString:
		if isNeg {
			p.errorCurrent(CodeUnexpectedToken, "Invalid '-' symbol before string.")
			return meta, false
		}
		_, ok := p.parseStringLiteral("Expected string.")
		return meta, ok

	case token.KindSymbol:
		if p.atSymbol("{") {
			return meta, p.parseEmbeddedMessageLiteral()
		}
		if !isNeg && p.atSymbol("<") {
			p.errorCurrent(CodeUnexpectedToken, "Expected option value.")
			closed := p.recoverAngleOptionValue()
			return parsedOptionMeta{}, closed || (octx == optCtxDecl && p.atSymbol(";"))
		}
		p.errorCurrent(CodeUnexpectedToken, "Expected option value.")
		return meta, false

	default:
		p.errorCurrent(CodeUnexpectedToken, "Expected option value.")
		return meta, false
	}
}

func (p *parser) parseOptionNamePart() (name string, isExt bool, ok bool) {
	pMark := p.b.Mark()
	if p.atSymbol("(") {
		p.bump() // "("
		qMark := p.b.Mark()
		var sb strings.Builder
		hasTokens := false
		canContinueExtChain := func() bool {
			nextK, ok := p.scanIdentChainFrom(0)
			return ok && p.nthIsSymbol(nextK, ")")
		}
		if p.cur.Kind == token.KindIdent && (!p.atNewLine() || canContinueExtChain()) {
			sb.WriteString(p.curText())
			p.bump()
			hasTokens = true
		}
		for p.atSymbol(".") && (!p.atNewLine() || canContinueExtChain()) {
			sb.WriteByte('.')
			p.bump()
			hasTokens = true
			seg, _, ok := p.expectGuardedIdent(canContinueExtChain, "Expected identifier.")
			if !ok {
				p.b.StartNodeAt(qMark, cst.KindQualifiedIdent)
				p.b.FinishNode()
				p.b.StartNodeAt(pMark, cst.KindOptionNamePart)
				p.b.FinishNode()
				return "", true, false
			}
			sb.WriteString(seg)
		}
		if hasTokens {
			p.b.StartNodeAt(qMark, cst.KindQualifiedIdent)
			p.b.FinishNode()
		}
		rpOK := p.expectSymbol(")", CodeUnexpectedToken, "")
		p.b.StartNodeAt(pMark, cst.KindOptionNamePart)
		p.b.FinishNode()
		return sb.String(), true, rpOK
	}

	ident, _, ok := p.expectGuardedIdent(func() bool {
		nextK, ok := p.scanOptionNameChainFrom(0)
		return ok && p.nthIsSymbol(nextK, "=")
	}, "Expected identifier.")
	if !ok {
		return "", false, false
	}
	p.b.StartNodeAt(pMark, cst.KindOptionNamePart)
	p.b.FinishNode()
	return ident, false, true
}

func (p *parser) parseStringLiteral(errMsg string) (string, bool) {
	if p.cur.Kind != token.KindString {
		p.errorCurrent(CodeUnexpectedToken, errMsg)
		return "", false
	}
	sMark := p.b.Mark()
	var buf []byte
	for p.cur.Kind == token.KindString {
		gt := p.bump()
		raw := []byte(gt.Text())
		buf = token.AppendUnescapedString(buf, raw)
		if !token.IsTerminatedString(raw) {
			break
		}
	}
	p.b.StartNodeAt(sMark, cst.KindStringLiteral)
	p.b.FinishNode()
	return string(buf), true
}

func (p *parser) consumeInt32(errMsg string) (int32, span.Span, bool) {
	if p.cur.Kind != token.KindInt {
		p.errorCurrent(CodeUnexpectedToken, errMsg)
		return 0, p.cur.Span, false
	}
	tok := p.cur
	gt := p.bump()
	val, ok := token.ParseUintLiteral(gt.Text(), math.MaxInt32)
	if !ok {
		p.errorAt(tok.Span, CodeIntegerOutOfRange, "Integer out of range.")
		return 0, tok.Span, true
	}
	return int32(val), tok.Span, true
}

func (p *parser) parseSignedInt32Element(errMsg string) (int32, bool) {
	sMark := p.b.Mark()
	neg := false
	maxVal := uint64(math.MaxInt32)
	if p.atSymbol("-") {
		neg = true
		maxVal++
		p.bump()
	}
	if p.cur.Kind != token.KindInt {
		p.errorCurrent(CodeUnexpectedToken, errMsg)
		if neg {
			p.b.StartNodeAt(sMark, cst.KindSignedNumber)
			p.b.FinishNode()
		}
		return 0, false
	}
	intTok := p.cur
	gt := p.bump()
	if neg {
		p.b.StartNodeAt(sMark, cst.KindSignedNumber)
		p.b.FinishNode()
	}
	val, ok := token.ParseUintLiteral(gt.Text(), maxVal)
	if !ok {
		p.errorAt(intTok.Span, CodeIntegerOutOfRange, "Integer out of range.")
		return 0, true
	}
	if neg {
		return int32(-int64(val)), true
	}
	return int32(val), true
}

func (p *parser) consumeProtoNumber(errMsg string) bool {
	switch p.cur.Kind {
	case token.KindFloat:
		p.bump()
		return true
	case token.KindInt:
		tok := p.cur
		gt := p.bump()
		txt := gt.Text()
		if _, ok := token.ParseUintLiteral(txt, math.MaxUint64); ok {
			return true
		}
		if len(txt) > 0 && txt[0] == '0' {
			p.errorAt(tok.Span, CodeIntegerOutOfRange, "Integer out of range.")
			return true
		}
		if _, ok := token.ParseFloatLiteral(txt); !ok {
			p.errorAt(tok.Span, CodeIntegerOutOfRange, "Integer out of range.")
		}
		return true
	case token.KindIdent:
		txt := p.curText()
		if txt == "inf" || txt == "nan" {
			p.bump()
			return true
		}
	}
	p.errorCurrent(CodeUnexpectedToken, errMsg)
	return false
}
