package cst

import (
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/token"
)

// AttachedComments holds the canonical SourceCodeInfo documentation comments
// harvested for a declaration or block location.
type AttachedComments struct {
	LeadingDetached []string
	Leading         string
	Trailing        string
}

// IsEmpty reports whether c carries zero leading, trailing, and detached
// comments.
func (c AttachedComments) IsEmpty() bool {
	return c.Leading == "" && c.Trailing == "" && len(c.LeadingDetached) == 0
}

// StripLineComment strips the leading "//" (or "#") prefix from a single
// TriviaLineComment text and appends "\n" iff hasTrailingNewline is true,
// preserving leading spaces after "//" verbatim.
func StripLineComment(raw string, hasTrailingNewline bool) string {
	body := raw
	if strings.HasPrefix(body, "//") {
		body = body[2:]
	} else if strings.HasPrefix(body, "#") {
		body = body[1:]
	}
	if hasTrailingNewline {
		return body + "\n"
	}
	return body
}

// StripBlockComment strips the opening "/*" and closing "*/" (if present) from
// a TriviaBlockComment text and normalizes interior lines: line 0 after "/*" is
// kept verbatim, while after each '\n' all leading horizontal ASCII whitespace
// (' ', '\t', '\v', '\f', '\r') and at most one '*' are stripped (terminating
// without appending anything from the closing line if that '*' is immediately
// followed by '/').
func StripBlockComment(raw string) string {
	s := raw
	if strings.HasPrefix(s, "/*") {
		s = s[2:]
	}
	hasCloser := strings.HasSuffix(s, "*/")

	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		if hasCloser && i == len(s)-2 {
			break
		}
		if s[i] != '\n' {
			b.WriteByte(s[i])
			i++
			continue
		}
		b.WriteByte('\n')
		i++
		for i < len(s) && isHorizWS(s[i]) {
			if hasCloser && i >= len(s)-2 {
				break
			}
			i++
		}
		if hasCloser && i == len(s)-2 {
			// Line ended with "<horiz_ws>*/": nothing from the closing line is appended.
			break
		}
		if i < len(s) && s[i] == '*' {
			i++
		}
	}
	return b.String()
}

func isHorizWS(c byte) bool {
	return c == ' ' || c == '\t' || c == '\v' || c == '\f' || c == '\r'
}

type commentCollector struct {
	prevTrailing       strings.Builder
	detached           []string
	buf                strings.Builder
	numFlushed         int
	hasTrailingComment bool
	hasComment         bool
	isLineComment      bool
	canAttachToPrev    bool
}

func (c *commentCollector) addLineComment(stripped string) {
	if c.hasComment && !c.isLineComment {
		c.flush()
	}
	c.hasComment = true
	c.isLineComment = true
	c.buf.WriteString(stripped)
}

func (c *commentCollector) addBlockComment(stripped string) {
	if c.hasComment {
		c.flush()
	}
	c.hasComment = true
	c.isLineComment = false
	c.buf.WriteString(stripped)
}

func (c *commentCollector) flush() {
	if !c.hasComment {
		return
	}
	text := c.buf.String()
	if c.canAttachToPrev {
		c.prevTrailing.WriteString(text)
		c.hasTrailingComment = true
		c.canAttachToPrev = false
	} else {
		c.detached = append(c.detached, text)
	}
	c.buf.Reset()
	c.hasComment = false
	c.numFlushed++
}

func (c *commentCollector) maybeDetachSingleComment() {
	count := c.numFlushed
	if c.hasComment {
		count++
	}
	if count == 1 {
		if c.hasTrailingComment {
			trail := c.prevTrailing.String()
			c.detached = slices.Insert(c.detached, 0, trail)
			c.prevTrailing.Reset()
			c.hasTrailingComment = false
		}
		c.flush()
	}
}

// HarvestBetween partitions the trivia stream between declaration-boundary
// token prev (pass a zero Token at file start before the first token) and next
// into (prevTrailing, detached, nextLeading) following the exact Protocol
// Buffers SourceCodeInfo comment attachment state machine.
func HarvestBetween(prev Token, next Token) (prevTrailing string, detached []string, nextLeading string) {
	hasComment := false
	if !prev.IsZero() {
		for tr := range prev.Trailing() {
			if k := tr.Kind(); k == token.TriviaLineComment || k == token.TriviaBlockComment {
				hasComment = true
				break
			}
		}
	}
	if !hasComment {
		for tr := range next.Leading() {
			if k := tr.Kind(); k == token.TriviaLineComment || k == token.TriviaBlockComment {
				hasComment = true
				break
			}
		}
	}
	if !hasComment {
		return "", nil, ""
	}

	var triviaBuf [16]Trivia
	trivia := triviaBuf[:0]
	if !prev.IsZero() {
		for tr := range prev.Trailing() {
			trivia = append(trivia, tr)
		}
	}
	for tr := range next.Leading() {
		trivia = append(trivia, tr)
	}

	col := commentCollector{
		canAttachToPrev: !prev.IsZero(),
	}

	prevLine := -1
	if !prev.IsZero() {
		prevLine = 0
	}
	line := 0
	trailingEndLine := -1

	cur := 0
	if !prev.IsZero() {
		// Step 1: remainder of prev's line.
		for cur < len(trivia) && isIgnorableInlineTrivia(trivia[cur].Kind()) {
			cur++
		}
		if cur >= len(trivia) {
			return "", nil, ""
		}
		switch trivia[cur].Kind() {
		case token.TriviaLineComment:
			trailingEndLine = line
			hasNL := cur+1 < len(trivia) && trivia[cur+1].Kind() == token.TriviaNewline
			col.addLineComment(StripLineComment(trivia[cur].Text(), hasNL))
			cur++
			if hasNL {
				line++
				cur++
			}
			col.flush()

		case token.TriviaBlockComment:
			bc := trivia[cur]
			line += strings.Count(bc.Text(), "\n")
			trailingEndLine = line
			col.addBlockComment(StripBlockComment(bc.Text()))
			cur++
			for cur < len(trivia) && isIgnorableInlineTrivia(trivia[cur].Kind()) {
				cur++
			}
			col.flush()

		case token.TriviaNewline:
			line++
			cur++

		default:
			return "", nil, ""
		}
	}

	// Step 2: subsequent lines up to next.
	for cur < len(trivia) {
		for cur < len(trivia) && isIgnorableInlineTrivia(trivia[cur].Kind()) {
			cur++
		}
		if cur >= len(trivia) {
			break
		}
		switch trivia[cur].Kind() {
		case token.TriviaLineComment:
			hasNL := cur+1 < len(trivia) && trivia[cur+1].Kind() == token.TriviaNewline
			col.addLineComment(StripLineComment(trivia[cur].Text(), hasNL))
			cur++
			if hasNL {
				line++
				cur++
			}

		case token.TriviaBlockComment:
			bc := trivia[cur]
			line += strings.Count(bc.Text(), "\n")
			col.addBlockComment(StripBlockComment(bc.Text()))
			cur++
			for cur < len(trivia) && isIgnorableInlineTrivia(trivia[cur].Kind()) {
				cur++
			}
			// Consume at most one trailing '\n' on the block comment's closing
			// line so it is not treated as a blank line on the next iteration.
			if cur < len(trivia) && trivia[cur].Kind() == token.TriviaNewline {
				line++
				cur++
			}

		case token.TriviaNewline:
			col.flush()
			col.canAttachToPrev = false
			line++
			cur++

		default:
			cur++
		}
	}

	nextIsEOF := next.IsZero() || next.Kind() == token.KindEOF
	nextText := next.Text()
	if nextIsEOF || nextText == "}" || nextText == "]" || nextText == ")" {
		col.flush()
	}

	if !nextIsEOF && nextText != "/" {
		if line == prevLine || line == trailingEndLine {
			col.maybeDetachSingleComment()
		}
	}

	if col.hasComment {
		nextLeading = col.buf.String()
	}
	return col.prevTrailing.String(), col.detached, nextLeading
}

func isIgnorableInlineTrivia(k token.TriviaKind) bool {
	return k == token.TriviaWhitespace || k == token.TriviaBOM || k == token.TriviaInvalidControl
}

// CommentTracker maintains the upcoming detached and leading comment buffers
// across declaration-ending ';', block-opening '{', block-closing '}', and
// bare ';' transitions during a pre-order walk of a parsed .proto CST.
type CommentTracker struct {
	upcomingDetached []string
	upcomingLeading  string
}

// NewCommentTracker constructs a CommentTracker and harvests any file-initial
// comments preceding firstTok.
func NewCommentTracker(firstTok Token) *CommentTracker {
	_, detached, leading := HarvestBetween(Token{}, firstTok)
	return &CommentTracker{
		upcomingDetached: detached,
		upcomingLeading:  leading,
	}
}

// OnDeclarationEnd attaches the buffered leading/detached comments to the
// declaration ending at endTok (';' or '{'), harvests comments between endTok
// and nextTok for endTok's trailing comments, and buffers detached/leading
// comments for the next declaration.
func (ct *CommentTracker) OnDeclarationEnd(endTok Token, nextTok Token) AttachedComments {
	trailing, nextDetached, nextLeading := HarvestBetween(endTok, nextTok)
	out := AttachedComments{
		LeadingDetached: ct.upcomingDetached,
		Leading:         ct.upcomingLeading,
		Trailing:        trailing,
	}
	ct.upcomingDetached = nextDetached
	ct.upcomingLeading = nextLeading
	return out
}

// OnCloseBrace advances past a block-closing '}' (dropping any orphaned
// comments before '}' and any trailing comment on the '}' line) and buffers
// detached/leading comments after '}' for the next declaration in the
// enclosing scope.
func (ct *CommentTracker) OnCloseBrace(rbraceTok Token, nextTok Token) {
	_, nextDetached, nextLeading := HarvestBetween(rbraceTok, nextTok)
	ct.upcomingDetached = nextDetached
	ct.upcomingLeading = nextLeading
}

// OnEmptySemicolon advances past a bare ';' empty statement: leading and
// trailing comments attached directly to ';' are dropped, while prior detached
// comments are preserved and extended with any detached paragraphs following ';'.
func (ct *CommentTracker) OnEmptySemicolon(semiTok Token, nextTok Token) {
	_, nextDetached, nextLeading := HarvestBetween(semiTok, nextTok)
	ct.upcomingDetached = append(ct.upcomingDetached, nextDetached...)
	ct.upcomingLeading = nextLeading
}
