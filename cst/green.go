package cst

import (
	"bytes"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/token"
)

// GreenTrivia is an immutable, position-independent trivia piece attached to a
// GreenToken.
type GreenTrivia struct {
	kind token.TriviaKind
	text string
}

// NewGreenTrivia constructs an immutable GreenTrivia value.
func NewGreenTrivia(kind token.TriviaKind, text string) GreenTrivia {
	return GreenTrivia{kind: kind, text: text}
}

// Kind returns the lexical TriviaKind of tr.
func (tr GreenTrivia) Kind() token.TriviaKind {
	return tr.kind
}

// Text returns the raw verbatim bytes of tr as an immutable string.
func (tr GreenTrivia) Text() string {
	return tr.text
}

// Len returns the byte length of tr.
func (tr GreenTrivia) Len() int {
	return len(tr.text)
}

// GreenToken is an immutable, position-independent syntax leaf carrying its
// Leading trivia, token Text, and same-line Trailing trivia without absolute
// file offsets.
type GreenToken struct {
	kind       token.Kind
	text       string
	leading    []GreenTrivia
	trailing   []GreenTrivia
	leadingLen int
	fullLen    int
}

// NewGreenToken constructs an immutable GreenToken, cloning leading and
// trailing slices defensively so callers cannot mutate shared CST leaves.
func NewGreenToken(kind token.Kind, text string, leading, trailing []GreenTrivia) *GreenToken {
	leadCopy := slices.Clone(leading)
	trailCopy := slices.Clone(trailing)
	leadLen := 0
	for _, tr := range leadCopy {
		leadLen += len(tr.text)
	}
	trailLen := 0
	for _, tr := range trailCopy {
		trailLen += len(tr.text)
	}
	return &GreenToken{
		kind:       kind,
		text:       text,
		leading:    leadCopy,
		trailing:   trailCopy,
		leadingLen: leadLen,
		fullLen:    leadLen + len(text) + trailLen,
	}
}

// Kind returns the lexical token.Kind of t.
func (t *GreenToken) Kind() token.Kind {
	return t.kind
}

// Text returns the raw token text (excluding Leading and Trailing trivia).
func (t *GreenToken) Text() string {
	return t.text
}

// TextLen returns len(t.Text()).
func (t *GreenToken) TextLen() int {
	return len(t.text)
}

// LeadingLen returns the total byte width of t's Leading trivia.
func (t *GreenToken) LeadingLen() int {
	return t.leadingLen
}

// TrailingLen returns the total byte width of t's Trailing trivia.
func (t *GreenToken) TrailingLen() int {
	return t.fullLen - t.leadingLen - len(t.text)
}

// FullLen returns LeadingLen() + TextLen() + TrailingLen().
func (t *GreenToken) FullLen() int {
	return t.fullLen
}

// LeadingCount returns the number of Leading trivia items on t.
func (t *GreenToken) LeadingCount() int {
	return len(t.leading)
}

// LeadingAt returns the i-th Leading trivia item on t.
func (t *GreenToken) LeadingAt(i int) GreenTrivia {
	return t.leading[i]
}

// TrailingCount returns the number of Trailing trivia items on t.
func (t *GreenToken) TrailingCount() int {
	return len(t.trailing)
}

// TrailingAt returns the i-th Trailing trivia item on t.
func (t *GreenToken) TrailingAt(i int) GreenTrivia {
	return t.trailing[i]
}

// WriteTo appends t's Leading trivia, Text, and Trailing trivia verbatim to w.
func (t *GreenToken) WriteTo(w *bytes.Buffer) {
	for _, tr := range t.leading {
		w.WriteString(tr.text)
	}
	w.WriteString(t.text)
	for _, tr := range t.trailing {
		w.WriteString(tr.text)
	}
}

func (t *GreenToken) writeStringBuilder(b *strings.Builder) {
	for _, tr := range t.leading {
		b.WriteString(tr.text)
	}
	b.WriteString(t.text)
	for _, tr := range t.trailing {
		b.WriteString(tr.text)
	}
}

// GreenElement is a tagged union holding either a child *GreenNode or a child
// *GreenToken without interface-boxing heap allocations.
type GreenElement struct {
	node *GreenNode
	tok  *GreenToken
}

// NodeElement wraps n as a GreenElement. Panics if n is nil.
func NodeElement(n *GreenNode) GreenElement {
	if n == nil {
		panic("cst.NodeElement: nil *GreenNode")
	}
	return GreenElement{node: n}
}

// TokenElement wraps t as a GreenElement. Panics if t is nil.
func TokenElement(t *GreenToken) GreenElement {
	if t == nil {
		panic("cst.TokenElement: nil *GreenToken")
	}
	return GreenElement{tok: t}
}

// IsNode reports whether e holds a *GreenNode.
func (e GreenElement) IsNode() bool {
	return e.node != nil
}

// IsToken reports whether e holds a *GreenToken.
func (e GreenElement) IsToken() bool {
	return e.tok != nil
}

// AsNode returns the underlying *GreenNode if e.IsNode().
func (e GreenElement) AsNode() (*GreenNode, bool) {
	return e.node, e.node != nil
}

// AsToken returns the underlying *GreenToken if e.IsToken().
func (e GreenElement) AsToken() (*GreenToken, bool) {
	return e.tok, e.tok != nil
}

// FullLen returns the total byte width (including trivia) of e.
func (e GreenElement) FullLen() int {
	if e.node != nil {
		return e.node.fullLen
	}
	if e.tok != nil {
		return e.tok.fullLen
	}
	return 0
}

// GreenNode is an immutable, position-independent interior syntax node that
// may be structurally shared across CST revisions and workspace snapshots.
type GreenNode struct {
	kind         NodeKind
	children     []GreenElement
	relOffsets   []int
	nodeChildCnt int
	fullLen      int
	leadTrim     int
	trimEnd      int
}

// NewGreenNode constructs an immutable GreenNode from children, cloning the
// child slice and precomputing O(1) full and trivia-trimmed relative spans.
func NewGreenNode(kind NodeKind, children []GreenElement) *GreenNode {
	elems := slices.Clone(children)
	for _, e := range elems {
		if e.node == nil && e.tok == nil {
			panic("cst.NewGreenNode: zero GreenElement")
		}
	}
	var dst GreenNode
	initGreenNodeOwned(&dst, kind, elems, make([]int, len(elems)))
	return &dst
}

func initGreenNodeOwned(dst *GreenNode, kind NodeKind, elems []GreenElement, relOffsets []int) {
	runningOff := 0
	firstStart := -1
	lastEnd := -1
	nodeCnt := 0

	for i, e := range elems {
		relOffsets[i] = runningOff
		if e.tok != nil {
			if e.tok.kind != token.KindEOF && len(e.tok.text) > 0 {
				ts := runningOff + e.tok.leadingLen
				te := ts + len(e.tok.text)
				if firstStart < 0 {
					firstStart = ts
				}
				lastEnd = te
			}
			runningOff += e.tok.fullLen
		} else {
			nodeCnt++
			sub := e.node
			if sub.HasTokens() {
				ss := runningOff + sub.leadTrim
				se := runningOff + sub.trimEnd
				if firstStart < 0 {
					firstStart = ss
				}
				lastEnd = se
			}
			runningOff += sub.fullLen
		}
	}

	leadTrim := runningOff
	trimEnd := runningOff
	if firstStart >= 0 {
		leadTrim = firstStart
		trimEnd = lastEnd
	}
	*dst = GreenNode{
		kind:         kind,
		children:     elems,
		relOffsets:   relOffsets,
		nodeChildCnt: nodeCnt,
		fullLen:      runningOff,
		leadTrim:     leadTrim,
		trimEnd:      trimEnd,
	}
}

// Kind returns n's NodeKind.
func (n *GreenNode) Kind() NodeKind {
	return n.kind
}

// NumChildren returns the number of direct child elements in n.
func (n *GreenNode) NumChildren() int {
	return len(n.children)
}

// Child returns n's i-th direct GreenElement.
func (n *GreenNode) Child(i int) GreenElement {
	return n.children[i]
}

// FullLen returns the total byte width of n including all Leading and Trailing
// trivia on descendant tokens.
func (n *GreenNode) FullLen() int {
	return n.fullLen
}

// HasTokens reports whether n contains at least one non-EOF substantive token.
func (n *GreenNode) HasTokens() bool {
	return n.leadTrim < n.trimEnd
}

// WithChildReplaced returns a new immutable *GreenNode with child i replaced by
// replacement, reusing all sibling subtrees by pointer without copying them.
func (n *GreenNode) WithChildReplaced(i int, replacement GreenElement) *GreenNode {
	if replacement.node == nil && replacement.tok == nil {
		panic("cst.GreenNode.WithChildReplaced: zero GreenElement")
	}
	next := slices.Clone(n.children)
	next[i] = replacement
	var dst GreenNode
	initGreenNodeOwned(&dst, n.kind, next, make([]int, len(next)))
	return &dst
}

// WriteTo writes all token and trivia leaves under n verbatim into w.
func (n *GreenNode) WriteTo(w *bytes.Buffer) {
	for _, e := range n.children {
		if e.tok != nil {
			e.tok.WriteTo(w)
		} else {
			e.node.WriteTo(w)
		}
	}
}

func (n *GreenNode) writeStringBuilder(b *strings.Builder) {
	for _, e := range n.children {
		if e.tok != nil {
			e.tok.writeStringBuilder(b)
		} else {
			e.node.writeStringBuilder(b)
		}
	}
}

// Bytes materializes the concatenated byte slice of all leaves under n.
func (n *GreenNode) Bytes() []byte {
	var buf bytes.Buffer
	buf.Grow(n.fullLen)
	n.WriteTo(&buf)
	return buf.Bytes()
}

// Text materializes the concatenated string of all leaves under n.
func (n *GreenNode) Text() string {
	var b strings.Builder
	b.Grow(n.fullLen)
	n.writeStringBuilder(&b)
	return b.String()
}

// Checkpoint records a child-stack position in a Builder so parsers can
// retroactively wrap already-parsed prefixes in an enclosing GreenNode (for
// example wrapping a parsed prefix expression or recovering an Error node).
type Checkpoint int

type openFrame struct {
	kind  NodeKind
	start int
}

// Builder constructs an immutable GreenNode tree over a single detached copy of
// src so all GreenToken and GreenTrivia strings share one immutable backing
// allocation without retaining the caller's byte slice.
type Builder struct {
	source    string
	elems     []GreenElement
	frames    []openFrame
	tokSlab   []GreenToken
	trivSlab  []GreenTrivia
	nodeSlab  []GreenNode
	childSlab []GreenElement
	offSlab   []int
}

// NewBuilder initializes a CST Builder over an immutable snapshot of src.
func NewBuilder(src []byte) *Builder {
	estToks := max(len(src)/10+8, 16)
	estNodes := max(estToks/3+4, 8)
	estElems := estToks + estNodes
	return &Builder{
		source:    string(src),
		elems:     make([]GreenElement, 0, max(estToks/4, 16)),
		frames:    make([]openFrame, 0, 16),
		tokSlab:   make([]GreenToken, 0, estToks),
		trivSlab:  make([]GreenTrivia, 0, estToks),
		nodeSlab:  make([]GreenNode, 0, estNodes),
		childSlab: make([]GreenElement, 0, estElems),
		offSlab:   make([]int, 0, estElems),
	}
}

func nextSlabCap(curCap, minNeed, floorCap int) int {
	grown := max(curCap*2, floorCap)
	const maxSlabCap = 16384
	if grown > maxSlabCap {
		grown = maxSlabCap
	}
	return max(minNeed, grown)
}

func (b *Builder) allocTrivia(n int) []GreenTrivia {
	if n == 0 {
		return nil
	}
	if cap(b.trivSlab)-len(b.trivSlab) < n {
		b.trivSlab = make([]GreenTrivia, 0, nextSlabCap(cap(b.trivSlab), n, 128))
	}
	start := len(b.trivSlab)
	end := start + n
	b.trivSlab = b.trivSlab[:end]
	return b.trivSlab[start:end:end]
}

func (b *Builder) allocToken() *GreenToken {
	if len(b.tokSlab) == cap(b.tokSlab) {
		b.tokSlab = make([]GreenToken, 0, nextSlabCap(cap(b.tokSlab), 1, 128))
	}
	idx := len(b.tokSlab)
	b.tokSlab = b.tokSlab[:idx+1]
	return &b.tokSlab[idx]
}

func (b *Builder) allocNode() *GreenNode {
	if len(b.nodeSlab) == cap(b.nodeSlab) {
		b.nodeSlab = make([]GreenNode, 0, nextSlabCap(cap(b.nodeSlab), 1, 64))
	}
	idx := len(b.nodeSlab)
	b.nodeSlab = b.nodeSlab[:idx+1]
	return &b.nodeSlab[idx]
}

func (b *Builder) allocChildren(src []GreenElement) ([]GreenElement, []int) {
	n := len(src)
	if n == 0 {
		return nil, nil
	}
	if cap(b.childSlab)-len(b.childSlab) < n {
		b.childSlab = make([]GreenElement, 0, nextSlabCap(cap(b.childSlab), n, 128))
	}
	cStart := len(b.childSlab)
	cEnd := cStart + n
	b.childSlab = b.childSlab[:cEnd]
	children := b.childSlab[cStart:cEnd:cEnd]
	copy(children, src)

	if cap(b.offSlab)-len(b.offSlab) < n {
		b.offSlab = make([]int, 0, nextSlabCap(cap(b.offSlab), n, 128))
	}
	oStart := len(b.offSlab)
	oEnd := oStart + n
	b.offSlab = b.offSlab[:oEnd]
	offs := b.offSlab[oStart:oEnd:oEnd]
	return children, offs
}

// Slice returns the immutable substring of the Builder's snapshotted source for sp.
func (b *Builder) Slice(sp span.Span) string {
	return b.source[sp.Start:sp.End]
}

// Mark returns a Checkpoint at the current position on the top frame's child
// stack.
func (b *Builder) Mark() Checkpoint {
	return Checkpoint(len(b.elems))
}

// StartNode opens a new interior node of kind at the current stack position.
func (b *Builder) StartNode(kind NodeKind) {
	b.frames = append(b.frames, openFrame{kind: kind, start: len(b.elems)})
}

// StartNodeAt opens a new interior node of kind wrapping all elements pushed
// since cp. Panics if cp precedes the active open frame's start or exceeds the
// current stack depth.
func (b *Builder) StartNodeAt(cp Checkpoint, kind NodeKind) {
	idx := int(cp)
	minIdx := 0
	if len(b.frames) > 0 {
		minIdx = b.frames[len(b.frames)-1].start
	}
	if idx < minIdx || idx > len(b.elems) {
		panic("cst.Builder.StartNodeAt: checkpoint out of active frame bounds")
	}
	b.frames = append(b.frames, openFrame{kind: kind, start: idx})
}

// AddToken converts a lexical token.Token (whose spans index the Builder's
// source) into a position-independent *GreenToken and pushes it onto the
// current frame.
func (b *Builder) AddToken(tok token.Token) *GreenToken {
	lead := b.allocTrivia(len(tok.Leading))
	leadLen := 0
	for i, tr := range tok.Leading {
		s := b.source[tr.Span.Start:tr.Span.End]
		lead[i] = GreenTrivia{kind: tr.Kind, text: s}
		leadLen += len(s)
	}
	trail := b.allocTrivia(len(tok.Trailing))
	trailLen := 0
	for i, tr := range tok.Trailing {
		s := b.source[tr.Span.Start:tr.Span.End]
		trail[i] = GreenTrivia{kind: tr.Kind, text: s}
		trailLen += len(s)
	}
	txt := b.source[tok.Span.Start:tok.Span.End]
	gt := b.allocToken()
	*gt = GreenToken{
		kind:       tok.Kind,
		text:       txt,
		leading:    lead,
		trailing:   trail,
		leadingLen: leadLen,
		fullLen:    leadLen + len(txt) + trailLen,
	}
	b.elems = append(b.elems, GreenElement{tok: gt})
	return gt
}

// AddGreenToken pushes an existing *GreenToken onto the current frame.
func (b *Builder) AddGreenToken(gt *GreenToken) {
	b.elems = append(b.elems, TokenElement(gt))
}

// AddNode pushes an existing *GreenNode subtree onto the current frame,
// sharing it structurally without copying its descendants.
func (b *Builder) AddNode(gn *GreenNode) {
	b.elems = append(b.elems, NodeElement(gn))
}

// FinishNode closes the innermost open frame, materializes its *GreenNode, and
// replaces its children on the stack with the finished *GreenNode.
func (b *Builder) FinishNode() *GreenNode {
	if len(b.frames) == 0 {
		panic("cst.Builder.FinishNode: no open frame")
	}
	top := b.frames[len(b.frames)-1]
	b.frames = b.frames[:len(b.frames)-1]

	children, relOffsets := b.allocChildren(b.elems[top.start:])
	b.elems = b.elems[:top.start]
	gn := b.allocNode()
	initGreenNodeOwned(gn, top.kind, children, relOffsets)
	b.elems = append(b.elems, GreenElement{node: gn})
	return gn
}

// FinishRoot closes the root frame and returns its *GreenNode, panicking if
// outer frames remain open or multiple root elements exist.
func (b *Builder) FinishRoot() *GreenNode {
	if len(b.frames) != 1 {
		panic("cst.Builder.FinishRoot: expected exactly 1 open root frame")
	}
	root := b.FinishNode()
	if len(b.elems) != 1 {
		panic("cst.Builder.FinishRoot: stray elements before root frame")
	}
	return root
}
