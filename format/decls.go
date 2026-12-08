package format

import (
	"cmp"
	"slices"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
)

func (p *printer) writeFile() {
	if len(p.preamble) > 0 {
		p.ownLines(p.preamble)
		p.prevIsOpener = false
	}

	p.header()
	afterHeader := p.hasWritten

	for d := range p.root.ChildNodes() {
		switch d.Kind() {
		case cst.KindSyntaxDecl,
			cst.KindEditionDecl,
			cst.KindPackageDecl,
			cst.KindImportDecl,
			cst.KindOptionDecl,
			cst.KindEmptyDecl:
			continue
		}
		if firstTok, ok := d.FirstToken(); ok {
			if p.hasWritten && (afterHeader || p.hasLeadingOrPending(firstTok)) && !p.blankLineOpens(firstTok) {
				p.line("")
			}
		}
		afterHeader = false
		p.writeDecl(d)
	}

	if !p.eof.IsZero() {
		p.ownLines(p.takeLeadingWithPending(p.info(p.eof)))
	} else if len(p.pending) > 0 {
		pend := p.pending
		p.pending = nil
		p.ownLines(pend)
	}
	if p.last != 0 && p.last != '\n' {
		p.line("")
	}
}

func (p *printer) header() {
	var syntaxDecl syntax.SyntaxDecl
	var editionDecl syntax.EditionDecl
	var pkgDecl syntax.PackageDecl
	var imports []syntax.ImportDecl
	var options []syntax.OptionDecl

	for d := range p.root.ChildNodes() {
		switch d.Kind() {
		case cst.KindSyntaxDecl:
			syntaxDecl, _ = syntax.CastSyntaxDecl(d)
		case cst.KindEditionDecl:
			editionDecl, _ = syntax.CastEditionDecl(d)
		case cst.KindPackageDecl:
			pkgDecl, _ = syntax.CastPackageDecl(d)
		case cst.KindImportDecl:
			if imp, ok := syntax.CastImportDecl(d); ok {
				imports = append(imports, imp)
			}
		case cst.KindOptionDecl:
			if opt, ok := syntax.CastOptionDecl(d); ok {
				options = append(options, opt)
			}
		}
	}

	if syntaxDecl.IsZero() && editionDecl.IsZero() && pkgDecl.IsZero() && len(imports) == 0 && len(options) == 0 {
		return
	}

	if !editionDecl.IsZero() {
		kw, ok := editionDecl.Keyword()
		if ok {
			eq, _ := editionDecl.Equals()
			val, hasVal := editionDecl.Value()
			semi, _ := editionDecl.Semicolon()
			p.writeHeaderStringAssign(kw, eq, semi, val, hasVal)
		}
	} else if !syntaxDecl.IsZero() {
		kw, ok := syntaxDecl.Keyword()
		if ok {
			eq, _ := syntaxDecl.Equals()
			val, hasVal := syntaxDecl.Value()
			semi, _ := syntaxDecl.Semicolon()
			p.writeHeaderStringAssign(kw, eq, semi, val, hasVal)
		}
	}

	if !pkgDecl.IsZero() {
		p.writePackageDecl(pkgDecl)
	}

	type importSortItem struct {
		decl        syntax.ImportDecl
		mod         syntax.ImportModifier
		isOpt       bool
		path        string
		modRank     int
		hasComments bool
	}
	sortItems := make([]importSortItem, len(imports))
	for i, imp := range imports {
		path, _ := imp.UnquotedPath()
		mod := imp.Modifier()
		sortItems[i] = importSortItem{
			decl:        imp,
			mod:         mod,
			isOpt:       mod == syntax.ImportOption,
			path:        path,
			modRank:     importModifierRank(mod),
			hasComments: p.nodeHasComments(imp.Node()),
		}
	}
	slices.SortStableFunc(sortItems, func(a, b importSortItem) int {
		if a.isOpt != b.isOpt {
			if !a.isOpt {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.path, b.path); c != 0 {
			return c
		}
		if c := cmp.Compare(a.modRank, b.modRank); c != 0 {
			return c
		}
		if a.hasComments != b.hasComments {
			if a.hasComments {
				return -1
			}
			return 1
		}
		return 0
	})

	keptImports := make([]syntax.ImportDecl, 0, len(sortItems))
	for k, item := range sortItems {
		if k > 0 && item.mod == sortItems[k-1].mod && item.path == sortItems[k-1].path && !item.hasComments {
			continue
		}
		keptImports = append(keptImports, item.decl)
	}
	if len(keptImports) > 0 {
		if p.hasWritten {
			p.line("")
		}
		for _, imp := range keptImports {
			p.writeImportDecl(imp)
		}
	}

	for k, opt := range options {
		kw, ok := opt.Keyword()
		if !ok {
			continue
		}
		if k == 0 {
			p.ensureBlankLineBefore(kw)
			p.writeOptionDecl(opt, !p.hasWritten && !p.hasLeadingOrPending(kw))
		} else {
			p.writeOptionDecl(opt, false)
		}
	}
}

func importModifierRank(m syntax.ImportModifier) int {
	switch m {
	case syntax.ImportPublic:
		return 0
	case syntax.ImportNone:
		return 1
	case syntax.ImportWeak:
		return 2
	case syntax.ImportOption:
		return 3
	default:
		return 1
	}
}

func (p *printer) writeHeaderStringAssign(kw, eq, semi cst.Token, val syntax.StringLiteral, hasVal bool) {
	p.ensureBlankLineBefore(kw)
	p.openToken(kw, !p.hasWritten && !p.hasLeadingOrPending(kw))
	p.space()
	if !eq.IsZero() {
		p.withinToken(eq)
	}
	if hasVal {
		if parts := stringParts(val); len(parts) > 1 {
			p.compoundString(parts, true, true)
		} else if len(parts) == 1 {
			p.space()
			p.withinScalarToken(parts[0])
		}
	}
	if !semi.IsZero() {
		p.endToken(semi)
	}
}

func (p *printer) writePackageDecl(d syntax.PackageDecl) {
	kw, ok := d.Keyword()
	if !ok {
		return
	}
	p.ensureBlankLineBefore(kw)
	p.openToken(kw, !p.hasWritten && !p.hasLeadingOrPending(kw))
	p.space()
	if name, ok := d.Name(); ok {
		p.tokensWithin(name.Node())
	}
	if semi, ok := d.Semicolon(); ok {
		p.endToken(semi)
	}
}

func (p *printer) writeImportDecl(d syntax.ImportDecl) {
	kw, ok := d.Keyword()
	if !ok {
		return
	}
	p.openTokenMaybeCompact(kw, "", true, false)
	if modTok, ok := d.ModifierToken(); ok {
		p.space()
		p.withinToken(modTok)
	}
	if pathLit, ok := d.Path(); ok {
		if parts := stringParts(pathLit); len(parts) > 1 {
			p.compoundString(parts, true, true)
		} else if len(parts) == 1 {
			p.space()
			p.withinScalarToken(parts[0])
		}
	}
	if semi, ok := d.Semicolon(); ok {
		p.endToken(semi)
	}
}

func (p *printer) writeDecl(n cst.Node) {
	switch n.Kind() {
	case cst.KindEmptyDecl:
		return
	case cst.KindMessageDecl:
		v, _ := syntax.CastMessageDecl(n)
		vis, hasVis := v.VisibilityToken()
		kw, _ := v.Keyword()
		name, _ := v.NameToken()
		lbrace, _ := v.LBrace()
		rbrace, _ := v.RBrace()
		p.writeNamedBlockDecl(vis, hasVis, kw, name, lbrace, rbrace, v.Node())
	case cst.KindEnumDecl:
		v, _ := syntax.CastEnumDecl(n)
		vis, hasVis := v.VisibilityToken()
		kw, _ := v.Keyword()
		name, _ := v.NameToken()
		lbrace, _ := v.LBrace()
		rbrace, _ := v.RBrace()
		p.writeNamedBlockDecl(vis, hasVis, kw, name, lbrace, rbrace, v.Node())
	case cst.KindServiceDecl:
		v, _ := syntax.CastServiceDecl(n)
		kw, _ := v.Keyword()
		name, _ := v.NameToken()
		lbrace, _ := v.LBrace()
		rbrace, _ := v.RBrace()
		p.writeNamedBlockDecl(cst.Token{}, false, kw, name, lbrace, rbrace, v.Node())
	case cst.KindOneofDecl:
		v, _ := syntax.CastOneofDecl(n)
		kw, _ := v.Keyword()
		name, _ := v.NameToken()
		lbrace, _ := v.LBrace()
		rbrace, _ := v.RBrace()
		p.writeNamedBlockDecl(cst.Token{}, false, kw, name, lbrace, rbrace, v.Node())
	case cst.KindMethodDecl:
		v, _ := syntax.CastMethodDecl(n)
		p.writeMethodDecl(v)
	case cst.KindFieldDecl:
		v, _ := syntax.CastFieldDecl(n)
		p.writeFieldDecl(v)
	case cst.KindGroupDecl:
		v, _ := syntax.CastGroupDecl(n)
		p.writeGroupDecl(v)
	case cst.KindExtensionsDecl:
		v, _ := syntax.CastExtensionsDecl(n)
		p.writeExtensionsDecl(v)
	case cst.KindReservedDecl:
		v, _ := syntax.CastReservedDecl(n)
		p.writeReservedDecl(v)
	case cst.KindExtendDecl:
		v, _ := syntax.CastExtendDecl(n)
		p.writeExtendDecl(v)
	case cst.KindEnumValueDecl:
		v, _ := syntax.CastEnumValueDecl(n)
		p.writeEnumValueDecl(v)
	case cst.KindOptionDecl:
		v, _ := syntax.CastOptionDecl(n)
		p.writeOptionDecl(v, false)
	}
}

func (p *printer) writeNamedBlockDecl(vis cst.Token, hasVis bool, kw, name, lbrace, rbrace cst.Token, node cst.Node) {
	if hasVis {
		p.openToken(vis, false)
		p.space()
		if !kw.IsZero() {
			p.withinToken(kw)
		}
	} else if !kw.IsZero() {
		p.openToken(kw, false)
	}
	p.space()
	if !name.IsZero() {
		p.withinToken(name)
	}
	p.space()
	p.typeBody(lbrace, rbrace, node)
}

func (p *printer) writeExtendDecl(d syntax.ExtendDecl) {
	if kw, ok := d.Keyword(); ok {
		p.openToken(kw, false)
	}
	p.space()
	if ext, ok := d.Extendee(); ok {
		p.tokensWithin(ext.Node())
	}
	p.space()
	lbrace, _ := d.LBrace()
	rbrace, _ := d.RBrace()
	p.typeBody(lbrace, rbrace, d.Node())
}

func (p *printer) writeMethodDecl(d syntax.MethodDecl) {
	if kw, ok := d.Keyword(); ok {
		p.openToken(kw, false)
	}
	p.space()
	if name, ok := d.NameToken(); ok {
		p.withinToken(name)
	}
	if in, ok := d.Input(); ok {
		p.writeMethodType(in)
	}
	p.space()
	if ret, ok := d.ReturnsKeyword(); ok {
		p.withinToken(ret)
	}
	p.space()
	if out, ok := d.Output(); ok {
		p.writeMethodType(out)
	}
	lbrace, hasBrace := d.LBrace()
	if !hasBrace {
		if semi, ok := d.Semicolon(); ok {
			p.endToken(semi)
		}
		return
	}
	rbrace, _ := d.RBrace()
	p.space()
	p.typeBody(lbrace, rbrace, d.Node())
}

func (p *printer) writeMethodType(mt syntax.MethodType) {
	if lp, ok := mt.LParen(); ok {
		p.withinToken(lp)
	}
	if st, ok := mt.StreamKeyword(); ok {
		p.withinToken(st)
		p.space()
	}
	if tr, ok := mt.TypeRef(); ok {
		p.tokensWithin(tr.Node())
	}
	if rp, ok := mt.RParen(); ok {
		p.withinToken(rp)
	}
}

func (p *printer) writeGroupDecl(d syntax.GroupDecl) {
	if lbl, ok := d.LabelToken(); ok {
		p.openToken(lbl, false)
		p.space()
		if kw, ok := d.Keyword(); ok {
			p.withinToken(kw)
		}
	} else if kw, ok := d.Keyword(); ok {
		p.openToken(kw, false)
	}
	p.space()
	if name, ok := d.NameToken(); ok {
		p.withinToken(name)
	}
	p.space()
	if eq, ok := d.Equals(); ok {
		p.withinToken(eq)
	}
	p.space()
	if tag, ok := d.TagToken(); ok {
		p.withinScalarToken(tag)
	}
	if opts, ok := d.Options(); ok {
		p.space()
		p.writeCompactOptions(opts)
	}
	p.space()
	lbrace, _ := d.LBrace()
	rbrace, _ := d.RBrace()
	p.typeBody(lbrace, rbrace, d.Node())
}

func (p *printer) writeFieldDecl(d syntax.FieldDecl) {
	if lbl, ok := d.LabelToken(); ok {
		p.openToken(lbl, false)
		p.space()
		if mt, ok := d.MapType(); ok {
			p.writeMapType(mt, false)
		} else if tr, ok := d.TypeRef(); ok {
			p.tokensWithin(tr.Node())
		}
	} else if mt, ok := d.MapType(); ok {
		p.writeMapType(mt, true)
	} else if tr, ok := d.TypeRef(); ok {
		p.tokensOpening(tr.Node())
	}
	p.space()
	if name, ok := d.NameToken(); ok {
		p.withinToken(name)
	}
	if eq, ok := d.Equals(); ok {
		p.space()
		p.withinToken(eq)
	}
	if tag, ok := d.TagToken(); ok {
		p.space()
		p.withinScalarToken(tag)
	}
	if opts, ok := d.Options(); ok {
		p.space()
		p.writeCompactOptions(opts)
	}
	if semi, ok := d.Semicolon(); ok {
		p.endToken(semi)
	}
}

func (p *printer) writeMapType(mt syntax.MapType, opening bool) {
	if kw, ok := mt.Keyword(); ok {
		if opening {
			p.openToken(kw, false)
		} else {
			p.withinToken(kw)
		}
	}
	if la, ok := mt.LAngle(); ok {
		p.withinToken(la)
	}
	if kt, ok := mt.KeyType(); ok {
		p.tokensWithin(kt.Node())
	}
	if comma, ok := mt.Comma(); ok {
		p.withinToken(comma)
	}
	p.space()
	if vt, ok := mt.ValueType(); ok {
		p.tokensWithin(vt.Node())
	}
	if ra, ok := mt.RAngle(); ok {
		p.withinToken(ra)
	}
}

func (p *printer) writeEnumValueDecl(d syntax.EnumValueDecl) {
	if name, ok := d.NameToken(); ok {
		p.openToken(name, false)
	}
	p.space()
	if eq, ok := d.Equals(); ok {
		p.withinToken(eq)
	}
	p.space()
	if num, ok := d.NumberElement(); ok {
		p.withinElement(num)
	}
	if opts, ok := d.Options(); ok {
		p.space()
		p.writeCompactOptions(opts)
	}
	if semi, ok := d.Semicolon(); ok {
		p.endToken(semi)
	}
}

func (p *printer) writeExtensionsDecl(d syntax.ExtensionsDecl) {
	if kw, ok := d.Keyword(); ok {
		p.openToken(kw, false)
	}
	p.space()
	commas := directCommas(d.Node())
	idx := 0
	for r := range d.Ranges() {
		if idx > 0 && idx-1 < len(commas) {
			p.withinToken(commas[idx-1])
			p.space()
		}
		p.writeExtensionRange(r)
		idx++
	}
	if opts, ok := d.Options(); ok {
		p.space()
		p.writeCompactOptions(opts)
	}
	if semi, ok := d.Semicolon(); ok {
		p.endToken(semi)
	}
}

func (p *printer) writeExtensionRange(r syntax.ExtensionRange) {
	if start, ok := r.StartToken(); ok {
		p.withinScalarToken(start)
	}
	if toKw, ok := r.ToKeyword(); ok {
		p.space()
		p.withinToken(toKw)
	}
	if end, ok := r.EndToken(); ok {
		p.space()
		p.withinScalarToken(end)
	}
}

func (p *printer) writeReservedDecl(d syntax.ReservedDecl) {
	if kw, ok := d.Keyword(); ok {
		p.openToken(kw, false)
	}
	p.space()

	seenKw := false
	for el := range d.Node().Children() {
		if tok, ok := el.AsToken(); ok {
			if !seenKw && tok.Kind() == token.KindIdent && tok.Text() == "reserved" {
				seenKw = true
				continue
			}
			if tok.Kind() == token.KindSymbol && tok.Text() == "," {
				p.withinToken(tok)
				p.space()
				continue
			}
			if tok.Kind() == token.KindSymbol && tok.Text() == ";" {
				p.endToken(tok)
				return
			}
			if tok.Kind() == token.KindIdent {
				p.withinToken(tok)
				continue
			}
		}
		if nd, ok := el.AsNode(); ok {
			switch nd.Kind() {
			case cst.KindReservedRange:
				rr, _ := syntax.CastReservedRange(nd)
				p.writeReservedRange(rr)
			case cst.KindStringLiteral:
				sl, _ := syntax.CastStringLiteral(nd)
				parts := stringParts(sl)
				if len(parts) > 1 {
					p.compoundString(parts, true, true)
				} else if len(parts) == 1 {
					p.withinScalarToken(parts[0])
				}
			}
		}
	}
}

func (p *printer) writeReservedRange(r syntax.ReservedRange) {
	if start, ok := r.StartElement(); ok {
		p.withinElement(start)
	}
	if toKw, ok := r.ToKeyword(); ok {
		p.space()
		p.withinToken(toKw)
	}
	if end, ok := r.EndElement(); ok {
		p.space()
		p.withinElement(end)
	}
}

func isBodyDeclarationKind(k cst.NodeKind) bool {
	switch k {
	case cst.KindMessageDecl,
		cst.KindEnumDecl,
		cst.KindServiceDecl,
		cst.KindMethodDecl,
		cst.KindFieldDecl,
		cst.KindGroupDecl,
		cst.KindOneofDecl,
		cst.KindExtensionsDecl,
		cst.KindReservedDecl,
		cst.KindExtendDecl,
		cst.KindEnumValueDecl,
		cst.KindOptionDecl:
		return true
	default:
		return false
	}
}

func hasBodyDecls(container cst.Node) bool {
	for ch := range container.ChildNodes() {
		if isBodyDeclarationKind(ch.Kind()) {
			return true
		}
	}
	return false
}

func (p *printer) typeBody(openBrace, closeBrace cst.Token, container cst.Node) {
	hasDecls := hasBodyDecls(container)
	if !hasDecls && len(p.info(openBrace).trailing) == 0 && len(p.info(closeBrace).leading) == 0 {
		p.withinTokenWithText(openBrace, "{")
		p.closeToken(closeBrace, "}", true)
		return
	}
	p.openerLine(openBrace, "{")
	if hasDecls {
		for ch := range container.ChildNodes() {
			if isBodyDeclarationKind(ch.Kind()) {
				p.writeDecl(ch)
			}
		}
	}
	p.closeToken(closeBrace, "}", false)
}

func (p *printer) valueBody(openDelim cst.Token, openText string, closeDelim cst.Token, closeText string, elements func(*printer)) {
	p.body(openDelim, openText, closeDelim, closeText, elements, p.openerLine, p.closeInlineToken)
}

func (p *printer) body(
	openDelim cst.Token,
	openText string,
	closeDelim cst.Token,
	closeText string,
	elements func(*printer),
	opening func(cst.Token, string),
	closing func(cst.Token, string, bool),
) {
	if elements == nil && len(p.info(openDelim).trailing) == 0 && len(p.info(closeDelim).leading) == 0 {
		p.withinTokenWithText(openDelim, openText)
		closing(closeDelim, closeText, true)
		return
	}
	opening(openDelim, openText)
	if elements != nil {
		elements(p)
	}
	closing(closeDelim, closeText, false)
}

func directCommas(n cst.Node) []cst.Token {
	var out []cst.Token
	for tok := range n.ChildTokens() {
		if tok.Kind() == token.KindSymbol && tok.Text() == "," {
			out = append(out, tok)
		}
	}
	return out
}

func (p *printer) tokensOpening(n cst.Node) {
	first := true
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			continue
		}
		if first {
			p.openToken(tok, false)
			first = false
		} else {
			p.withinToken(tok)
		}
	}
}

func (p *printer) tokensWithin(n cst.Node) {
	for tok := range n.Tokens() {
		if tok.Kind() != token.KindEOF {
			p.withinToken(tok)
		}
	}
}
