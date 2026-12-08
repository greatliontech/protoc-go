package format

import (
	"slices"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/syntax"
)

func stringParts(sl syntax.StringLiteral) []cst.Token {
	return slices.Collect(sl.Parts())
}

func isCompoundStringElement(el cst.Element) ([]cst.Token, bool) {
	nd, ok := el.AsNode()
	if !ok || nd.Kind() != cst.KindStringLiteral {
		return nil, false
	}
	sl, _ := syntax.CastStringLiteral(nd)
	parts := stringParts(sl)
	if len(parts) < 2 {
		return nil, false
	}
	return parts, true
}

func isNestedAggregateOrCompoundElement(el cst.Element) bool {
	nd, ok := el.AsNode()
	if !ok {
		return false
	}
	switch nd.Kind() {
	case cst.KindArrayLiteral, cst.KindMessageLiteral:
		return true
	case cst.KindStringLiteral:
		sl, _ := syntax.CastStringLiteral(nd)
		return len(stringParts(sl)) >= 2
	default:
		return false
	}
}

func (p *printer) writeOptionDecl(d syntax.OptionDecl, ignoreBlank bool) {
	kw, ok := d.Keyword()
	if !ok {
		return
	}
	p.openToken(kw, ignoreBlank)
	p.space()
	if name, ok := d.Name(); ok {
		p.tokensWithin(name.Node())
	}
	if eq, ok := d.Equals(); ok {
		p.space()
		p.withinToken(eq)
	}
	if val, ok := d.ValueElement(); ok {
		if parts, compound := isCompoundStringElement(val); compound {
			p.compoundString(parts, true, true)
		} else {
			p.space()
			p.withinElement(val)
		}
	}
	if semi, ok := d.Semicolon(); ok {
		p.endToken(semi)
	}
}

func (p *printer) writeCompactOptions(opts syntax.CompactOptions) {
	lbrack, okL := opts.LBrack()
	rbrack, okR := opts.RBrack()
	if !okL || !okR {
		return
	}
	entries := slices.Collect(opts.Entries())
	if len(entries) == 1 && !p.hasInteriorComments(opts.Node()) {
		e0 := entries[0]
		p.withinToken(lbrack)
		if name, ok := e0.Name(); ok {
			p.tokensWithin(name.Node())
		}
		if eq, ok := e0.Equals(); ok {
			p.space()
			p.withinToken(eq)
		}
		if val, ok := e0.ValueElement(); ok {
			if parts, compound := isCompoundStringElement(val); compound {
				p.compoundString(parts, false, true)
			} else {
				p.space()
				p.withinElement(val)
			}
		}
		p.withinToken(rbrack)
		return
	}

	commas := directCommas(opts.Node())
	var elements func(*printer)
	if len(entries) > 0 {
		elements = func(p *printer) {
			for k, entry := range entries {
				last := k == len(entries)-1
				if last {
					p.writeLastCompactOption(entry)
					return
				}
				p.writeNonLastCompactOption(entry)
				if k < len(commas) {
					p.endToken(commas[k])
				}
			}
		}
	}
	p.valueBody(lbrack, "[", rbrack, "]", elements)
}

func (p *printer) writeOptionAssignHead(entry syntax.OptionAssign) {
	if name, ok := entry.Name(); ok {
		p.tokensOpening(name.Node())
	}
	if eq, ok := entry.Equals(); ok {
		p.space()
		p.withinToken(eq)
	}
}

func (p *printer) writeNonLastCompactOption(entry syntax.OptionAssign) {
	p.writeOptionAssignHead(entry)
	if val, ok := entry.ValueElement(); ok {
		if parts, compound := isCompoundStringElement(val); compound {
			p.compoundString(parts, true, true)
			return
		}
		p.space()
		p.withinElement(val)
	}
}

func (p *printer) writeLastCompactOption(entry syntax.OptionAssign) {
	p.writeOptionAssignHead(entry)
	if val, ok := entry.ValueElement(); ok {
		if parts, compound := isCompoundStringElement(val); compound {
			p.compoundString(parts, true, false)
			return
		}
		p.space()
		p.endElement(val)
	}
}

func (p *printer) withinElement(el cst.Element) {
	if tok, ok := el.AsToken(); ok {
		p.withinScalarToken(tok)
		return
	}
	nd, ok := el.AsNode()
	if !ok {
		return
	}
	switch nd.Kind() {
	case cst.KindStringLiteral:
		sl, _ := syntax.CastStringLiteral(nd)
		parts := stringParts(sl)
		if len(parts) == 1 {
			p.withinScalarToken(parts[0])
		} else if len(parts) > 1 {
			p.compoundString(parts, true, false)
		}
	case cst.KindSignedNumber:
		sn, _ := syntax.CastSignedNumber(nd)
		if minus, ok := sn.Minus(); ok {
			p.withinScalarToken(minus)
		}
		if lit, ok := sn.Literal(); ok {
			p.withinScalarToken(lit)
		}
	case cst.KindArrayLiteral:
		al, _ := syntax.CastArrayLiteral(nd)
		p.writeArrayLiteral(al)
	case cst.KindMessageLiteral:
		ml, _ := syntax.CastMessageLiteral(nd)
		p.writeMessageLiteral(ml)
	default:
		p.tokensWithin(nd)
	}
}

func (p *printer) endElement(el cst.Element) {
	if tok, ok := el.AsToken(); ok {
		p.endScalarToken(tok)
		return
	}
	nd, ok := el.AsNode()
	if !ok {
		return
	}
	switch nd.Kind() {
	case cst.KindStringLiteral:
		sl, _ := syntax.CastStringLiteral(nd)
		parts := stringParts(sl)
		if len(parts) == 1 {
			p.endScalarToken(parts[0])
		} else if len(parts) > 1 {
			p.compoundString(parts, true, false)
		}
	case cst.KindSignedNumber:
		sn, _ := syntax.CastSignedNumber(nd)
		minus, hasMinus := sn.Minus()
		lit, hasLit := sn.Literal()
		if hasMinus && hasLit {
			p.withinScalarToken(minus)
			p.endScalarToken(lit)
		} else if hasLit {
			p.endScalarToken(lit)
		} else if hasMinus {
			p.endScalarToken(minus)
		}
	case cst.KindArrayLiteral, cst.KindMessageLiteral:
		last, ok := nd.LastToken()
		if !ok {
			return
		}
		cs := p.info(last).trailing
		p.setTrailing(last, nil)
		p.withinElement(el)
		p.endComments(cs)
	default:
		if last, ok := nd.LastToken(); ok {
			p.endScalarToken(last)
		}
	}
}

func (p *printer) writeArrayLiteral(al syntax.ArrayLiteral) {
	lbrack, okL := al.LBrack()
	rbrack, okR := al.RBrack()
	if !okL || !okR {
		return
	}
	items := slices.Collect(al.Elements())
	if p.compactArrayLiteral(al, items, false, false) {
		return
	}
	elements := p.arrayElementsWriter(al, items)
	p.valueBody(lbrack, "[", rbrack, "]", elements)
}

func (p *printer) writeArrayLiteralInArray(al syntax.ArrayLiteral, last bool) {
	lbrack, okL := al.LBrack()
	rbrack, okR := al.RBrack()
	if !okL || !okR {
		return
	}
	items := slices.Collect(al.Elements())
	if p.compactArrayLiteral(al, items, true, last) {
		return
	}
	elements := p.arrayElementsWriter(al, items)
	closing := p.closeInlineToken
	if last {
		closing = p.closeToken
	}
	p.body(lbrack, "[", rbrack, "]", elements, p.openerOwnLine, closing)
}

func (p *printer) compactArrayLiteral(al syntax.ArrayLiteral, items []cst.Element, inArray, endsLine bool) bool {
	if len(items) > 1 {
		return false
	}
	if len(items) == 1 && isNestedAggregateOrCompoundElement(items[0]) {
		return false
	}
	if p.hasInteriorComments(al.Node()) {
		return false
	}
	lbrack, _ := al.LBrack()
	rbrack, _ := al.RBrack()
	if inArray {
		p.openLineBeforeInArray(lbrack)
	}
	p.withinToken(lbrack)
	if len(items) == 1 {
		p.withinElement(items[0])
	}
	if endsLine {
		p.endToken(rbrack)
	} else {
		p.withinToken(rbrack)
	}
	return true
}

func (p *printer) openLineBeforeInArray(openTok cst.Token) {
	ti := p.info(openTok)
	leading := p.takeLeadingWithPending(ti)
	blank := newlines(ti.ws) > 1
	tight := p.prevIsOpener
	if len(leading) > 0 {
		p.ownLines(leading)
		if blank {
			p.line("")
		}
		p.setLeading(openTok, nil)
	} else if !tight && blank {
		p.line("")
	}
	p.setWS(openTok, "")
	p.indent(false)
}

func (p *printer) arrayElementsWriter(al syntax.ArrayLiteral, items []cst.Element) func(*printer) {
	if len(items) == 0 {
		return nil
	}
	commas := directCommas(al.Node())
	return func(p *printer) {
		for k, item := range items {
			last := k == len(items)-1
			p.writeArrayElement(item, last)
			if !last && k < len(commas) {
				p.endToken(commas[k])
			}
		}
	}
}

func (p *printer) writeArrayElement(el cst.Element, last bool) {
	if tok, ok := el.AsToken(); ok {
		if last {
			p.entryScalarToken(tok, false)
		} else {
			p.openScalarToken(tok, false, false)
		}
		return
	}
	nd, ok := el.AsNode()
	if !ok {
		return
	}
	switch nd.Kind() {
	case cst.KindStringLiteral:
		sl, _ := syntax.CastStringLiteral(nd)
		parts := stringParts(sl)
		for i, pt := range parts {
			compact := i > 0
			if !last && i == len(parts)-1 {
				p.openScalarToken(pt, compact, false)
				return
			}
			p.entryScalarToken(pt, compact)
		}
	case cst.KindSignedNumber:
		sn, _ := syntax.CastSignedNumber(nd)
		minus, hasMinus := sn.Minus()
		lit, hasLit := sn.Literal()
		if hasMinus && hasLit {
			p.openScalarToken(minus, false, false)
			if last {
				p.endScalarToken(lit)
			} else {
				p.withinScalarToken(lit)
			}
		} else if hasLit {
			if last {
				p.entryScalarToken(lit, false)
			} else {
				p.openScalarToken(lit, false, false)
			}
		}
	case cst.KindMessageLiteral:
		ml, _ := syntax.CastMessageLiteral(nd)
		p.writeMessageLiteralInArray(ml, last)
	case cst.KindArrayLiteral:
		al, _ := syntax.CastArrayLiteral(nd)
		p.writeArrayLiteralInArray(al, last)
	}
}

func (p *printer) writeMessageLiteral(ml syntax.MessageLiteral) {
	openTok, okO := ml.OpenDelimiter()
	closeTok, okC := ml.CloseDelimiter()
	if !okO || !okC {
		return
	}
	fields := slices.Collect(ml.Fields())
	if p.compactMessageLiteral(ml, fields, false, false) {
		return
	}
	var elements func(*printer)
	if len(fields) > 0 {
		elements = func(p *printer) {
			p.writeMessageLiteralFields(fields)
		}
	}
	p.valueBody(openTok, "{", closeTok, "}", elements)
}

func (p *printer) writeMessageLiteralInArray(ml syntax.MessageLiteral, last bool) {
	openTok, okO := ml.OpenDelimiter()
	closeTok, okC := ml.CloseDelimiter()
	if !okO || !okC {
		return
	}
	fields := slices.Collect(ml.Fields())
	if p.compactMessageLiteral(ml, fields, true, last) {
		return
	}
	var elements func(*printer)
	if len(fields) > 0 {
		elements = func(p *printer) {
			p.writeMessageLiteralFields(fields)
		}
	}
	closing := p.closeInlineToken
	if last {
		closing = p.closeToken
	}
	p.body(openTok, "{", closeTok, "}", elements, p.openerOwnLine, closing)
}

func (p *printer) compactMessageLiteral(ml syntax.MessageLiteral, fields []syntax.MessageField, inArray, endsLine bool) bool {
	if len(fields) > 1 {
		return false
	}
	if len(fields) == 1 {
		val, ok := fields[0].ValueElement()
		if !ok || isNestedAggregateOrCompoundElement(val) {
			return false
		}
	}
	if p.hasInteriorComments(ml.Node()) {
		return false
	}
	openTok, _ := ml.OpenDelimiter()
	closeTok, _ := ml.CloseDelimiter()
	if inArray {
		p.openLineBeforeInArray(openTok)
	}
	p.withinTokenWithText(openTok, "{")
	if len(fields) == 1 {
		f := fields[0]
		if name, ok := f.Name(); ok {
			p.tokensWithin(name.Node())
		}
		if colon, ok := f.Colon(); ok {
			p.withinToken(colon)
		} else {
			p.text(":")
		}
		p.space()
		if val, ok := f.ValueElement(); ok {
			p.withinElement(val)
		}
	}
	if endsLine {
		p.endTokenWithText(closeTok, "}")
	} else {
		p.withinTokenWithText(closeTok, "}")
	}
	return true
}

func (p *printer) writeMessageLiteralFields(fields []syntax.MessageField) {
	for _, f := range fields {
		if val, ok := f.ValueElement(); ok {
			if sep, hasSep := f.Separator(); hasSep {
				p.moveSeparator(sep, val)
			}
		}
		p.writeMessageField(f)
	}
}

func (p *printer) writeMessageField(f syntax.MessageField) {
	if name, ok := f.Name(); ok {
		p.tokensOpening(name.Node())
	}
	if colon, ok := f.Colon(); ok {
		p.withinToken(colon)
	} else {
		p.text(":")
	}
	if val, ok := f.ValueElement(); ok {
		if parts, compound := isCompoundStringElement(val); compound {
			p.compoundString(parts, true, false)
			return
		}
		p.space()
		p.endElement(val)
	}
}

func (p *printer) compoundString(parts []cst.Token, indented, punctuated bool) {
	if p.deferIndent {
		p.deferIndent = false
	} else {
		p.line("")
	}
	if indented {
		p.level++
	}
	for k, pt := range parts {
		if punctuated && k == len(parts)-1 {
			p.openScalarToken(pt, true, true)
			break
		}
		p.entryScalarToken(pt, true)
	}
	if indented {
		p.level = max(0, p.level-1)
	}
}
