package protogen

import (
	"slices"
	"strings"

	"pgregory.net/rapid"
)

// SegmentKind classifies a contiguous lexical surface run of a .proto buffer.
type SegmentKind uint8

const (
	// SegmentOther covers non-whitespace, non-comment, non-string token runs.
	SegmentOther SegmentKind = iota
	// SegmentWhitespace covers contiguous ASCII space, tab, vertical tab, form
	// feed, CR, and LF runs.
	SegmentWhitespace
	// SegmentComment covers line comments and block comments.
	SegmentComment
	// SegmentString covers single-quoted and double-quoted string literals.
	SegmentString
	// SegmentBOM covers an optional file-initial UTF-8 byte-order mark.
	SegmentBOM
)

// Segment holds one lossless lexical surface slice produced by ScanSurface.
type Segment struct {
	Kind SegmentKind
	Text string
}

// IsBlockComment reports whether s is a closed /* ... */ block-comment segment
// containing no NUL byte.
func (s Segment) IsBlockComment() bool {
	return s.Kind == SegmentComment &&
		len(s.Text) >= 4 &&
		strings.HasPrefix(s.Text, "/*") &&
		strings.HasSuffix(s.Text, "*/") &&
		!strings.ContainsRune(s.Text, '\x00')
}

// TriviaOptions configures PerturbTrivia. Use DefaultTriviaOptions for standard
// whitespace, line-ending, and blank-line perturbation.
type TriviaOptions struct {
	// AllowBOM permits prepending an optional UTF-8 byte-order mark.
	AllowBOM bool
	// AllowCRLF permits substituting CRLF for LF line endings.
	AllowCRLF bool
	// AllowBlankLineExpansion permits expanding blank-line runs up to 4 breaks.
	AllowBlankLineExpansion bool
	// AllowBlockCommentTightening permits eliding horizontal whitespace right
	// after a closing block comment when followed by a non-slash token.
	AllowBlockCommentTightening bool
}

// DefaultTriviaOptions returns the standard trivia perturbation configuration.
func DefaultTriviaOptions() TriviaOptions {
	return TriviaOptions{
		AllowCRLF:                   true,
		AllowBlankLineExpansion:     true,
		AllowBlockCommentTightening: true,
	}
}

// HorizWSGen generates non-empty horizontal ASCII whitespace runs shrinking to
// a single space.
func HorizWSGen() *rapid.Generator[string] {
	return rapid.SampledFrom([]string{" ", "  ", "\t", " \t "})
}

// WhitespaceGen generates optional horizontal or vertical ASCII whitespace runs
// shrinking to the empty string.
func WhitespaceGen() *rapid.Generator[string] {
	return rapid.SampledFrom([]string{"", " ", "  ", "\t", " \t ", "\n", "\r\n", "\n\n"})
}

// CommentGen generates valid .proto line and block comments (including block
// closers embedded inside line comments and multi-line block comments),
// shrinking to a minimal single-line comment.
func CommentGen() *rapid.Generator[string] {
	lineGen := rapid.Custom(func(rt *rapid.T) string {
		body := rapid.SampledFrom([]string{
			"c",
			"doc note",
			"esc */ tail",
			"pb:ignore RULE",
		}).Draw(rt, "line_body")
		return "// " + body + "\n"
	})
	blockSingleGen := rapid.Custom(func(rt *rapid.T) string {
		body := rapid.SampledFrom([]string{
			"b",
			"inline note",
			"block detail",
		}).Draw(rt, "block_body")
		return "/* " + body + " */"
	})
	blockMultiGen := rapid.Custom(func(rt *rapid.T) string {
		head := rapid.SampledFrom([]string{"head", "summary"}).Draw(rt, "multi_head")
		tail := rapid.SampledFrom([]string{"tail", "details"}).Draw(rt, "multi_tail")
		return "/* " + head + "\n * " + tail + " */"
	})
	return rapid.OneOf(lineGen, blockSingleGen, blockMultiGen)
}

// ScanSurface partitions src into lossless lexical surface segments such that
// concatenating every returned Segment.Text reproduces src byte-for-byte.
func ScanSurface(src string) []Segment {
	if src == "" {
		return nil
	}
	segs := make([]Segment, 0, len(src)/8+2)
	k := 0
	if strings.HasPrefix(src, "\xEF\xBB\xBF") {
		segs = append(segs, Segment{Kind: SegmentBOM, Text: "\xEF\xBB\xBF"})
		k = 3
	}
	for k < len(src) {
		c := src[k]
		switch {
		case c == '"' || c == '\'':
			q, from := c, k
			for k++; k < len(src); k++ {
				if src[k] == '\\' && k+1 < len(src) && src[k+1] != '\n' && src[k+1] != 0x00 {
					k++
				} else if src[k] == q || src[k] == '\n' || src[k] == 0x00 {
					break
				}
			}
			if k < len(src) && src[k] == q {
				k++
			}
			segs = append(segs, Segment{Kind: SegmentString, Text: src[from:k]})

		case c == '/' && k+1 < len(src) && src[k+1] == '/':
			from := k
			for k < len(src) && src[k] != '\n' && src[k] != 0x00 {
				k++
			}
			segs = append(segs, Segment{Kind: SegmentComment, Text: src[from:k]})

		case c == '/' && k+1 < len(src) && src[k+1] == '*':
			tail := src[k+2:]
			if nul := strings.IndexByte(tail, 0x00); nul >= 0 {
				tail = tail[:nul]
			}
			stop := k + 2 + len(tail)
			if end := strings.Index(tail, "*/"); end >= 0 {
				stop = k + 2 + end + 2
			}
			segs = append(segs, Segment{Kind: SegmentComment, Text: src[k:stop]})
			k = stop

		case isSurfaceWhitespace(c):
			from := k
			for k < len(src) && isSurfaceWhitespace(src[k]) {
				k++
			}
			segs = append(segs, Segment{Kind: SegmentWhitespace, Text: src[from:k]})

		default:
			from := k
			for k < len(src) && !isSurfaceSpecialByte(src[k]) {
				k++
			}
			if k == from {
				k++
			}
			chunk := src[from:k]
			if n := len(segs); n > 0 && segs[n-1].Kind == SegmentOther {
				segs[n-1].Text += chunk
			} else {
				segs = append(segs, Segment{Kind: SegmentOther, Text: chunk})
			}
		}
	}
	return segs
}

func isSurfaceWhitespace(b byte) bool {
	switch b {
	case ' ', '\t', '\v', '\f', '\n', '\r':
		return true
	default:
		return false
	}
}

func isSurfaceSpecialByte(b byte) bool {
	switch b {
	case '"', '\'', '/':
		return true
	default:
		return isSurfaceWhitespace(b)
	}
}

// ExtractComments returns all comments from src normalized across line endings
// and surrounding whitespace in sorted deterministic order.
func ExtractComments(src string) []string {
	var out []string
	for _, seg := range ScanSurface(src) {
		if seg.Kind != SegmentComment {
			continue
		}
		text := strings.ReplaceAll(seg.Text, "\r\n", "\n")
		text = strings.TrimRight(text, "\r")
		text = strings.ReplaceAll(text, "\r", " ")
		if after, ok := strings.CutPrefix(text, "//"); ok {
			text = after
		} else {
			text = strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
		}
		lines := strings.Split(text, "\n")
		for i := range lines {
			lines[i] = strings.TrimSpace(lines[i])
		}
		out = append(out, strings.TrimSpace(strings.Join(lines, " ")))
	}
	slices.Sort(out)
	return out
}

type triviaLineBreak struct {
	beforeNL string
	crlf     bool
}

type triviaSlotSpec struct {
	horiz           string
	edgeHoriz       string
	tightAfterBlock bool
	lines           []triviaLineBreak
	afterLastNL     string
}

type triviaOverridePair struct {
	slotFrac uint16
	spec     triviaSlotSpec
}

func triviaLineBreakGen(opts TriviaOptions) *rapid.Generator[triviaLineBreak] {
	optHoriz := rapid.SampledFrom([]string{"", " ", "  ", "\t", " \t "})
	return rapid.Custom(func(rt *rapid.T) triviaLineBreak {
		before := optHoriz.Draw(rt, "before_nl")
		crlf := false
		if opts.AllowCRLF {
			crlf = rapid.Bool().Draw(rt, "crlf")
		}
		return triviaLineBreak{
			beforeNL: before,
			crlf:     crlf,
		}
	})
}

func triviaSlotSpecGen(opts TriviaOptions) *rapid.Generator[triviaSlotSpec] {
	optHoriz := rapid.SampledFrom([]string{"", " ", "  ", "\t", " \t "})
	maxBreaks := 2
	if opts.AllowBlankLineExpansion {
		maxBreaks = 4
	}
	return rapid.Custom(func(rt *rapid.T) triviaSlotSpec {
		horiz := HorizWSGen().Draw(rt, "horiz")
		edgeHoriz := optHoriz.Draw(rt, "edge_horiz")
		tight := false
		if opts.AllowBlockCommentTightening {
			tight = rapid.Bool().Draw(rt, "tight_after_block")
		}
		lines := rapid.SliceOfN(triviaLineBreakGen(opts), 1, maxBreaks).Draw(rt, "lines")
		afterLast := optHoriz.Draw(rt, "after_nl")
		return triviaSlotSpec{
			horiz:           horiz,
			edgeHoriz:       edgeHoriz,
			tightAfterBlock: tight,
			lines:           lines,
			afterLastNL:     afterLast,
		}
	})
}

// PerturbTrivia perturbs whitespace, blank-line runs, line endings, and
// optional UTF-8 BOM trivia across src using composable collection draws while
// preserving lexical token boundaries, string literals, comments, and
// single-vs-blank line topology. When fully shrunk, PerturbTrivia emits clean
// minimal ASCII spaces and LF newlines with no BOM.
func PerturbTrivia(rt *rapid.T, src string, opts TriviaOptions) string {
	rawSegs := ScanSurface(src)
	segs := rawSegs
	if len(segs) > 0 && segs[0].Kind == SegmentBOM {
		segs = segs[1:]
	}

	prependBOM := false
	if opts.AllowBOM {
		prependBOM = rapid.Bool().Draw(rt, "prepend_bom")
	}

	slotGen := triviaSlotSpecGen(opts)
	overridePairGen := rapid.Custom(func(rt *rapid.T) triviaOverridePair {
		return triviaOverridePair{
			slotFrac: FracGen().Draw(rt, "slot_frac"),
			spec:     slotGen.Draw(rt, "slot_spec"),
		}
	})
	cycle := rapid.SliceOfN(slotGen, 0, 16).Draw(rt, "trivia_cycle")
	overridePairs := rapid.SliceOfN(overridePairGen, 0, 8).Draw(rt, "trivia_overrides")

	wCount := 0
	for _, seg := range segs {
		if seg.Kind == SegmentWhitespace {
			wCount++
		}
	}

	overrides := make(map[int]triviaSlotSpec, len(overridePairs))
	for _, p := range overridePairs {
		overrides[ScaleFrac(p.slotFrac, wCount)] = p.spec
	}

	var b strings.Builder
	b.Grow(len(src) + 16)
	if prependBOM {
		b.WriteString("\xEF\xBB\xBF")
	}

	wIdx := 0
	for idx, cur := range segs {
		if cur.Kind != SegmentWhitespace {
			b.WriteString(cur.Text)
			continue
		}
		spec, hasSpec := overrides[wIdx]
		if !hasSpec && len(cycle) > 0 {
			spec = cycle[wIdx%len(cycle)]
			hasSpec = true
		}
		wIdx++

		var prevSeg, nextSeg Segment
		if idx > 0 {
			prevSeg = segs[idx-1]
		}
		if idx+1 < len(segs) {
			nextSeg = segs[idx+1]
		}
		isEdge := idx == 0 || idx == len(segs)-1
		renderWhitespaceSlot(&b, cur.Text, prevSeg, nextSeg, isEdge, opts, spec, hasSpec)
	}
	return b.String()
}

func renderWhitespaceSlot(
	b *strings.Builder,
	origWS string,
	prevSeg Segment,
	nextSeg Segment,
	isEdge bool,
	opts TriviaOptions,
	spec triviaSlotSpec,
	hasSpec bool,
) {
	nls := strings.Count(origWS, "\n")
	if !hasSpec {
		switch {
		case nls == 0:
			if !isEdge {
				b.WriteByte(' ')
			}
		case nls == 1:
			b.WriteByte('\n')
		default:
			b.WriteString("\n\n")
		}
		return
	}

	if nls == 0 {
		if isEdge {
			b.WriteString(spec.edgeHoriz)
			return
		}
		if spec.tightAfterBlock && canElideAfterBlockComment(prevSeg, nextSeg) {
			return
		}
		b.WriteString(spec.horiz)
		return
	}

	targetBreaks := 1
	if nls > 1 {
		targetBreaks = 2
		if opts.AllowBlankLineExpansion && len(spec.lines) > 2 {
			targetBreaks = len(spec.lines)
		}
	}
	for i := range targetBreaks {
		lb := spec.lines[i%len(spec.lines)]
		b.WriteString(lb.beforeNL)
		if lb.crlf && opts.AllowCRLF {
			b.WriteString("\r\n")
		} else {
			b.WriteByte('\n')
		}
	}
	b.WriteString(spec.afterLastNL)
}

func canElideAfterBlockComment(prevSeg, nextSeg Segment) bool {
	return prevSeg.IsBlockComment() && !strings.HasPrefix(nextSeg.Text, "/")
}
