package compile

import (
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"math"
	"slices"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
)

// ImportSpec summarizes a single `import` declaration in a .proto file.
type ImportSpec struct {
	Path     string
	Modifier syntax.ImportModifier
}

type declKindTag uint8

const (
	declTagEnum declKindTag = iota + 1
	declTagMessage
	declTagField
	declTagOneof
	declTagExtend
	declTagExtensions
	declTagReserved
	declTagService
	declTagOption
)

type fieldStub struct {
	Name          string
	Number        int32
	HasNumber     bool
	Label         syntax.FieldLabel
	TypeName      string
	IsMap         bool
	MapKey        string
	MapValue      string
	IsGroup       bool
	OneofIndex    int32 // -1 when not in a real oneof
	OneofName     string
	Extendee      string
	HasDefault    bool
	DefaultRaw    string
	HasJSONName   bool
	JSONName      string
	HasOptions    bool
	OptionsDigest [32]byte
}

type oneofStub struct {
	Name          string
	HasOptions    bool
	OptionsDigest [32]byte
}

type reservedRangeStub struct {
	Start int32
	End   int32
	ToMax bool
}

type extensionRangeStub struct {
	Start         int32
	End           int32
	ToMax         bool
	HasOptions    bool
	OptionsDigest [32]byte
}

type enumValueStub struct {
	Name          string
	Number        int32
	HasNumber     bool
	HasOptions    bool
	OptionsDigest [32]byte
}

type enumStub struct {
	Name           string
	Visibility     syntax.VisibilityKind
	Values         []enumValueStub
	ReservedRanges []reservedRangeStub
	ReservedNames  []string
	HasOptions     bool
	OptionsDigest  [32]byte
}

type messageStub struct {
	Name            string
	Visibility      syntax.VisibilityKind
	IsGroup         bool
	Fields          []fieldStub
	Oneofs          []oneofStub
	NestedMessages  []messageStub
	NestedEnums     []enumStub
	NestedExtends   []fieldStub
	ExtensionRanges []extensionRangeStub
	ReservedRanges  []reservedRangeStub
	ReservedNames   []string
	DeclOrder       []declKindTag
	HasOptions      bool
	OptionsDigest   [32]byte
}

type methodStub struct {
	Name            string
	InputType       string
	OutputType      string
	ClientStreaming bool
	ServerStreaming bool
	HasOptions      bool
	OptionsDigest   [32]byte
}

type serviceStub struct {
	Name          string
	Methods       []methodStub
	HasOptions    bool
	OptionsDigest [32]byte
}

// FileSummary is an immutable, trivia- and byte-offset-insensitive structural
// summary of a parsed .proto file. Edits that alter only comments, whitespace,
// blank lines, or statement-local syntax errors without changing declarations
// or options preserve FileSummary.Fingerprint() identically.
type FileSummary struct {
	path              string
	mode              syntax.SyntaxMode
	edition           edition.Edition
	hasExplicitHeader bool
	headerValue       string
	pkg               string
	imports           []ImportSpec
	messages          []messageStub
	enums             []enumStub
	extensions        []fieldStub
	services          []serviceStub
	declOrder         []declKindTag
	hasFileOptions    bool
	fileOptionsDigest [32]byte
	fingerprint       [32]byte
}

// Path returns the canonical virtual file path recorded on s.
func (s *FileSummary) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Mode returns the parsed syntax mode of s.
func (s *FileSummary) Mode() syntax.SyntaxMode {
	if s == nil {
		return 0
	}
	return s.mode
}

// Edition returns the effective file edition header of s.
func (s *FileSummary) Edition() edition.Edition {
	if s == nil {
		return edition.Unknown
	}
	return s.edition
}

// HasExplicitHeader reports whether the file declared an explicit `syntax` or
// `edition` header.
func (s *FileSummary) HasExplicitHeader() bool {
	return s != nil && s.hasExplicitHeader
}

// HeaderValue returns the unquoted `syntax` or `edition` header string when
// HasExplicitHeader is true.
func (s *FileSummary) HeaderValue() string {
	if s == nil {
		return ""
	}
	return s.headerValue
}

// Package returns the first declared `package` name in s, or "" if absent.
func (s *FileSummary) Package() string {
	if s == nil {
		return ""
	}
	return s.pkg
}

// Imports returns a defensive copy of all syntactically valid `import`
// declarations in s in source order.
func (s *FileSummary) Imports() []ImportSpec {
	if s == nil || len(s.imports) == 0 {
		return nil
	}
	return slices.Clone(s.imports)
}

// Fingerprint returns the deterministic SHA-256 digest of s's structural
// declarations, declaration order, imports, and per-entity option streams.
func (s *FileSummary) Fingerprint() [32]byte {
	if s == nil {
		return [32]byte{}
	}
	return s.fingerprint
}

// Equal reports whether s and other have identical structural summaries.
func (s *FileSummary) Equal(other *FileSummary) bool {
	if s == other {
		return true
	}
	if s == nil || other == nil {
		return false
	}
	return s.fingerprint == other.fingerprint &&
		s.path == other.path &&
		s.mode == other.mode &&
		s.edition == other.edition &&
		s.hasExplicitHeader == other.hasExplicitHeader &&
		s.headerValue == other.headerValue &&
		s.pkg == other.pkg &&
		s.hasFileOptions == other.hasFileOptions &&
		s.fileOptionsDigest == other.fileOptionsDigest &&
		slices.Equal(s.imports, other.imports) &&
		slices.Equal(s.declOrder, other.declOrder) &&
		slices.EqualFunc(s.enums, other.enums, equalEnumStub) &&
		slices.EqualFunc(s.messages, other.messages, equalMessageStub) &&
		slices.Equal(s.extensions, other.extensions) &&
		slices.EqualFunc(s.services, other.services, equalServiceStub)
}

func equalEnumStub(a, b enumStub) bool {
	return a.Name == b.Name &&
		a.Visibility == b.Visibility &&
		a.HasOptions == b.HasOptions &&
		a.OptionsDigest == b.OptionsDigest &&
		slices.Equal(a.Values, b.Values) &&
		slices.Equal(a.ReservedRanges, b.ReservedRanges) &&
		slices.Equal(a.ReservedNames, b.ReservedNames)
}

func equalMessageStub(a, b messageStub) bool {
	return a.Name == b.Name &&
		a.Visibility == b.Visibility &&
		a.IsGroup == b.IsGroup &&
		a.HasOptions == b.HasOptions &&
		a.OptionsDigest == b.OptionsDigest &&
		slices.Equal(a.DeclOrder, b.DeclOrder) &&
		slices.Equal(a.Fields, b.Fields) &&
		slices.Equal(a.Oneofs, b.Oneofs) &&
		slices.EqualFunc(a.NestedMessages, b.NestedMessages, equalMessageStub) &&
		slices.EqualFunc(a.NestedEnums, b.NestedEnums, equalEnumStub) &&
		slices.Equal(a.NestedExtends, b.NestedExtends) &&
		slices.Equal(a.ExtensionRanges, b.ExtensionRanges) &&
		slices.Equal(a.ReservedRanges, b.ReservedRanges) &&
		slices.Equal(a.ReservedNames, b.ReservedNames)
}

func equalServiceStub(a, b serviceStub) bool {
	return a.Name == b.Name &&
		a.HasOptions == b.HasOptions &&
		a.OptionsDigest == b.OptionsDigest &&
		slices.Equal(a.Methods, b.Methods)
}

// ExtractSummary extracts a trivia-insensitive FileSummary from tree. It is
// total over both valid and error-recovered CSTs.
func ExtractSummary(tree *syntax.Tree) *FileSummary {
	if tree == nil {
		return &FileSummary{}
	}
	fv := tree.View()
	mode := tree.Mode()
	ed := edition.FromSyntaxMode(mode)

	s := &FileSummary{
		path:    tree.File(),
		mode:    mode,
		edition: ed,
	}

	if synDecl, ok := fv.Syntax(); ok {
		s.hasExplicitHeader = true
		if val, vOK := synDecl.Unquoted(); vOK {
			s.headerValue = val
		}
	} else if edDecl, ok := fv.Edition(); ok {
		s.hasExplicitHeader = true
		if val, vOK := edDecl.Unquoted(); vOK {
			s.headerValue = val
			if parsedEd, err := edition.ParseEditionHeader(val); err == nil {
				s.edition = parsedEd
			}
		}
	}

	for pkgDecl := range fv.Packages() {
		if s.pkg == "" {
			if q, ok := pkgDecl.Name(); ok {
				s.pkg = q.Text()
			}
		}
	}

	for impDecl := range fv.Imports() {
		p, ok := impDecl.UnquotedPath()
		if !ok {
			continue
		}
		s.imports = append(s.imports, ImportSpec{
			Path:     p,
			Modifier: impDecl.Modifier(),
		})
	}

	var fileOptHash summaryHasher
	for ch := range fv.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			s.hasFileOptions = true
			s.declOrder = append(s.declOrder, declTagOption)
			hashNodeTokens(&fileOptHash, ch)
		case cst.KindEnumDecl:
			s.declOrder = append(s.declOrder, declTagEnum)
			en, _ := syntax.CastEnumDecl(ch)
			s.enums = append(s.enums, extractEnumStub(en))
		case cst.KindMessageDecl:
			s.declOrder = append(s.declOrder, declTagMessage)
			md, _ := syntax.CastMessageDecl(ch)
			s.messages = append(s.messages, extractMessageStub(md))
		case cst.KindExtendDecl:
			s.declOrder = append(s.declOrder, declTagExtend)
			xd, _ := syntax.CastExtendDecl(ch)
			exts, groups := extractExtendStubs(xd)
			s.extensions = append(s.extensions, exts...)
			s.messages = append(s.messages, groups...)
		case cst.KindServiceDecl:
			s.declOrder = append(s.declOrder, declTagService)
			sd, _ := syntax.CastServiceDecl(ch)
			s.services = append(s.services, extractServiceStub(sd))
		}
	}
	if s.hasFileOptions {
		s.fileOptionsDigest = fileOptHash.sum32()
	}
	s.fingerprint = computeSummaryFingerprint(s)
	return s
}

func extractEnumStub(ed syntax.EnumDecl) enumStub {
	var st enumStub
	if nm, ok := ed.NameToken(); ok {
		st.Name = nm.Text()
	}
	st.Visibility = ed.Visibility()
	var enumOptHash summaryHasher
	for ch := range ed.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			st.HasOptions = true
			hashNodeTokens(&enumOptHash, ch)
		case cst.KindEnumValueDecl:
			ev, _ := syntax.CastEnumValueDecl(ch)
			var vst enumValueStub
			if nm, ok := ev.NameToken(); ok {
				vst.Name = nm.Text()
			}
			if el, ok := ev.NumberElement(); ok {
				if n, nOK := parseSignedInt32Element(el); nOK {
					vst.Number = n
					vst.HasNumber = true
				}
			}
			if opts, ok := ev.Options(); ok {
				vst.HasOptions = true
				var vh summaryHasher
				hashNodeTokens(&vh, opts.Node())
				vst.OptionsDigest = vh.sum32()
			}
			st.Values = append(st.Values, vst)
		case cst.KindReservedDecl:
			rd, _ := syntax.CastReservedDecl(ch)
			rrs, rns := extractReservedStubs(rd, true)
			st.ReservedRanges = append(st.ReservedRanges, rrs...)
			st.ReservedNames = append(st.ReservedNames, rns...)
		}
	}
	if st.HasOptions {
		st.OptionsDigest = enumOptHash.sum32()
	}
	return st
}

func extractMessageStub(md syntax.MessageDecl) messageStub {
	var st messageStub
	if nm, ok := md.NameToken(); ok {
		st.Name = nm.Text()
	}
	st.Visibility = md.Visibility()
	extractMessageBodyStubs(md.Node(), &st)
	return st
}

func extractGroupMessageStub(gd syntax.GroupDecl, oneofIdx int32, oneofName string) (fieldStub, messageStub) {
	fst := fieldStub{
		IsGroup:    true,
		Label:      gd.Label(),
		OneofIndex: oneofIdx,
		OneofName:  oneofName,
	}
	mst := messageStub{
		IsGroup: true,
	}
	if nm, ok := gd.NameToken(); ok {
		groupName := nm.Text()
		mst.Name = groupName
		fst.TypeName = groupName
		fst.Name = asciiLower(groupName)
	}
	if tag, ok := gd.TagToken(); ok {
		if n, nOK := parsePositiveInt32Token(tag); nOK {
			fst.Number = n
			fst.HasNumber = true
		}
	}
	if opts, ok := gd.Options(); ok {
		extractFieldCompactOptions(opts, &fst)
	}
	extractMessageBodyStubs(gd.Node(), &mst)
	return fst, mst
}

func extractMessageBodyStubs(bodyNode cst.Node, st *messageStub) {
	var msgOptHash summaryHasher
	for ch := range bodyNode.ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			st.HasOptions = true
			st.DeclOrder = append(st.DeclOrder, declTagOption)
			hashNodeTokens(&msgOptHash, ch)
		case cst.KindFieldDecl:
			st.DeclOrder = append(st.DeclOrder, declTagField)
			fd, _ := syntax.CastFieldDecl(ch)
			st.Fields = append(st.Fields, extractFieldStub(fd, -1, "", ""))
		case cst.KindGroupDecl:
			st.DeclOrder = append(st.DeclOrder, declTagField)
			gd, _ := syntax.CastGroupDecl(ch)
			fst, mst := extractGroupMessageStub(gd, -1, "")
			st.Fields = append(st.Fields, fst)
			st.NestedMessages = append(st.NestedMessages, mst)
		case cst.KindOneofDecl:
			st.DeclOrder = append(st.DeclOrder, declTagOneof)
			od, _ := syntax.CastOneofDecl(ch)
			oneofIdx := int32(len(st.Oneofs))
			var ost oneofStub
			if nm, ok := od.NameToken(); ok {
				ost.Name = nm.Text()
			}
			var oh summaryHasher
			for och := range od.Node().ChildNodes() {
				switch och.Kind() {
				case cst.KindOptionDecl:
					ost.HasOptions = true
					hashNodeTokens(&oh, och)
				case cst.KindFieldDecl:
					fd, _ := syntax.CastFieldDecl(och)
					st.Fields = append(st.Fields, extractFieldStub(fd, oneofIdx, ost.Name, ""))
				case cst.KindGroupDecl:
					gd, _ := syntax.CastGroupDecl(och)
					fst, mst := extractGroupMessageStub(gd, oneofIdx, ost.Name)
					if fst.Label == syntax.LabelNone {
						fst.Label = syntax.LabelOptional
					}
					st.Fields = append(st.Fields, fst)
					st.NestedMessages = append(st.NestedMessages, mst)
				}
			}
			if ost.HasOptions {
				ost.OptionsDigest = oh.sum32()
			}
			st.Oneofs = append(st.Oneofs, ost)
		case cst.KindMessageDecl:
			st.DeclOrder = append(st.DeclOrder, declTagMessage)
			nmd, _ := syntax.CastMessageDecl(ch)
			st.NestedMessages = append(st.NestedMessages, extractMessageStub(nmd))
		case cst.KindEnumDecl:
			st.DeclOrder = append(st.DeclOrder, declTagEnum)
			ned, _ := syntax.CastEnumDecl(ch)
			st.NestedEnums = append(st.NestedEnums, extractEnumStub(ned))
		case cst.KindExtendDecl:
			st.DeclOrder = append(st.DeclOrder, declTagExtend)
			xd, _ := syntax.CastExtendDecl(ch)
			exts, groups := extractExtendStubs(xd)
			st.NestedExtends = append(st.NestedExtends, exts...)
			st.NestedMessages = append(st.NestedMessages, groups...)
		case cst.KindExtensionsDecl:
			st.DeclOrder = append(st.DeclOrder, declTagExtensions)
			xd, _ := syntax.CastExtensionsDecl(ch)
			var rangeDigest [32]byte
			opts, hasOpts := xd.Options()
			if hasOpts {
				var xh summaryHasher
				hashNodeTokens(&xh, opts.Node())
				rangeDigest = xh.sum32()
			}
			for rng := range xd.Ranges() {
				var xst extensionRangeStub
				xst.HasOptions = hasOpts
				xst.OptionsDigest = rangeDigest
				if startTok, ok := rng.StartToken(); ok {
					if n, nOK := parsePositiveInt32Token(startTok); nOK {
						xst.Start = n
						xst.End = n
					}
				}
				if rng.IsMax() {
					xst.ToMax = true
				} else if endTok, ok := rng.EndToken(); ok {
					if n, nOK := parsePositiveInt32Token(endTok); nOK {
						xst.End = n
					}
				}
				st.ExtensionRanges = append(st.ExtensionRanges, xst)
			}
		case cst.KindReservedDecl:
			st.DeclOrder = append(st.DeclOrder, declTagReserved)
			rd, _ := syntax.CastReservedDecl(ch)
			rrs, rns := extractReservedStubs(rd, false)
			st.ReservedRanges = append(st.ReservedRanges, rrs...)
			st.ReservedNames = append(st.ReservedNames, rns...)
		}
	}
	if st.HasOptions {
		st.OptionsDigest = msgOptHash.sum32()
	}
}

func extractExtendStubs(xd syntax.ExtendDecl) ([]fieldStub, []messageStub) {
	var extendee string
	if tr, ok := xd.Extendee(); ok {
		extendee = tr.Text()
	}
	var exts []fieldStub
	var groups []messageStub
	for ch := range xd.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindFieldDecl:
			fd, _ := syntax.CastFieldDecl(ch)
			exts = append(exts, extractFieldStub(fd, -1, "", extendee))
		case cst.KindGroupDecl:
			gd, _ := syntax.CastGroupDecl(ch)
			fst, mst := extractGroupMessageStub(gd, -1, "")
			fst.Extendee = extendee
			exts = append(exts, fst)
			groups = append(groups, mst)
		}
	}
	return exts, groups
}

func extractFieldStub(fd syntax.FieldDecl, oneofIdx int32, oneofName, extendee string) fieldStub {
	st := fieldStub{
		OneofIndex: oneofIdx,
		OneofName:  oneofName,
		Extendee:   extendee,
		Label:      fd.Label(),
	}
	if nm, ok := fd.NameToken(); ok {
		st.Name = nm.Text()
	}
	if tag, ok := fd.TagToken(); ok {
		if n, nOK := parsePositiveInt32Token(tag); nOK {
			st.Number = n
			st.HasNumber = true
		}
	}
	if mt, ok := fd.MapType(); ok {
		st.IsMap = true
		if kt, kOK := mt.KeyType(); kOK {
			st.MapKey = kt.Text()
		}
		if vt, vOK := mt.ValueType(); vOK {
			st.MapValue = vt.Text()
		}
	} else if tr, ok := fd.TypeRef(); ok {
		st.TypeName = tr.Text()
	}
	if opts, ok := fd.Options(); ok {
		extractFieldCompactOptions(opts, &st)
	}
	return st
}

func extractFieldCompactOptions(opts syntax.CompactOptions, st *fieldStub) {
	var fh summaryHasher
	for entry := range opts.Entries() {
		oname, ok := entry.Name()
		if !ok {
			continue
		}
		canon := oname.Canonical()
		switch canon {
		case "default":
			st.HasDefault = true
			if val, vOK := entry.ValueElement(); vOK {
				st.DefaultRaw = elementTokenString(val)
			}
		case "json_name":
			if val, vOK := entry.ValueElement(); vOK {
				if nd, nOK := val.AsNode(); nOK {
					if sl, sOK := syntax.CastStringLiteral(nd); sOK {
						if unq, uOK := sl.Unescaped(); uOK {
							st.HasJSONName = true
							st.JSONName = unq
						}
					}
				}
			}
		default:
			st.HasOptions = true
			hashNodeTokens(&fh, entry.Node())
		}
	}
	if st.HasOptions {
		st.OptionsDigest = fh.sum32()
	}
}

func extractReservedStubs(rd syntax.ReservedDecl, allowSigned bool) ([]reservedRangeStub, []string) {
	var ranges []reservedRangeStub
	for rng := range rd.Ranges() {
		var rst reservedRangeStub
		if startEl, ok := rng.StartElement(); ok {
			if allowSigned {
				if n, nOK := parseSignedInt32Element(startEl); nOK {
					rst.Start = n
					rst.End = n
				}
			} else if tok, tOK := startEl.AsToken(); tOK {
				if n, nOK := parsePositiveInt32Token(tok); nOK {
					rst.Start = n
					rst.End = n
				}
			}
		}
		if rng.IsMax() {
			rst.ToMax = true
		} else if endEl, ok := rng.EndElement(); ok {
			if allowSigned {
				if n, nOK := parseSignedInt32Element(endEl); nOK {
					rst.End = n
				}
			} else if tok, tOK := endEl.AsToken(); tOK {
				if n, nOK := parsePositiveInt32Token(tok); nOK {
					rst.End = n
				}
			}
		}
		ranges = append(ranges, rst)
	}
	var names []string
	for sl := range rd.StringNames() {
		if unq, ok := sl.Unescaped(); ok {
			names = append(names, unq)
		}
	}
	for id := range rd.IdentNames() {
		names = append(names, id.Text())
	}
	return ranges, names
}

func extractServiceStub(sd syntax.ServiceDecl) serviceStub {
	var st serviceStub
	if nm, ok := sd.NameToken(); ok {
		st.Name = nm.Text()
	}
	var sh summaryHasher
	for ch := range sd.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			st.HasOptions = true
			hashNodeTokens(&sh, ch)
		case cst.KindMethodDecl:
			md, _ := syntax.CastMethodDecl(ch)
			var mst methodStub
			if nm, ok := md.NameToken(); ok {
				mst.Name = nm.Text()
			}
			if inType, ok := md.Input(); ok {
				mst.ClientStreaming = inType.IsStreaming()
				if tr, tOK := inType.TypeRef(); tOK {
					mst.InputType = tr.Text()
				}
			}
			if outType, ok := md.Output(); ok {
				mst.ServerStreaming = outType.IsStreaming()
				if tr, tOK := outType.TypeRef(); tOK {
					mst.OutputType = tr.Text()
				}
			}
			var mh summaryHasher
			for opt := range md.Options() {
				mst.HasOptions = true
				hashNodeTokens(&mh, opt.Node())
			}
			if mst.HasOptions {
				mst.OptionsDigest = mh.sum32()
			}
			st.Methods = append(st.Methods, mst)
		}
	}
	if st.HasOptions {
		st.OptionsDigest = sh.sum32()
	}
	return st
}

type summaryHasher struct {
	h   hash.Hash
	buf [256]byte
	n   int
}

func (w *summaryHasher) flush() {
	if w.n == 0 {
		return
	}
	if w.h == nil {
		w.h = sha256.New()
	}
	_, _ = w.h.Write(w.buf[:w.n])
	w.n = 0
}

func (w *summaryHasher) writeBytes(p []byte) {
	if len(p) == 0 {
		return
	}
	if w.n+len(p) <= len(w.buf) {
		w.n += copy(w.buf[w.n:], p)
		return
	}
	w.flush()
	if len(p) < len(w.buf) {
		w.n = copy(w.buf[:], p)
		return
	}
	if w.h == nil {
		w.h = sha256.New()
	}
	_, _ = w.h.Write(p)
}

func (w *summaryHasher) writeString(s string) {
	if len(s) == 0 {
		return
	}
	if w.n+len(s) <= len(w.buf) {
		w.n += copy(w.buf[w.n:], s)
		return
	}
	for len(s) > 0 {
		if w.n == len(w.buf) {
			w.flush()
		}
		k := copy(w.buf[w.n:], s)
		w.n += k
		s = s[k:]
	}
}

func (w *summaryHasher) sum32() [32]byte {
	w.flush()
	if w.h == nil {
		w.h = sha256.New()
	}
	var sum [32]byte
	w.h.Sum(sum[:0])
	return sum
}

func hashStr(w *summaryHasher, s string) {
	hashU32(w, uint32(len(s)))
	w.writeString(s)
}

func hashBytesLenPrefixed(w *summaryHasher, p []byte) {
	hashU32(w, uint32(len(p)))
	w.writeBytes(p)
}

func hashU32(w *summaryHasher, v uint32) {
	if w.n+4 > len(w.buf) {
		w.flush()
	}
	binary.LittleEndian.PutUint32(w.buf[w.n:w.n+4], v)
	w.n += 4
}

func hashBool(w *summaryHasher, v bool) {
	if v {
		hashU32(w, 1)
	} else {
		hashU32(w, 0)
	}
}

func hashDeclOrder(w *summaryHasher, order []declKindTag) {
	hashU32(w, uint32(len(order)))
	for _, k := range order {
		hashU32(w, uint32(k))
	}
}

func hashNodeTokens(w *summaryHasher, n cst.Node) {
	var rawBuf [64]byte
	var decBuf [64]byte
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			continue
		}
		hashU32(w, uint32(tok.Kind()))
		if tok.Kind() == token.KindString {
			// Hash decoded bytes per string token so quote style ('ab' vs "ab")
			// and trivia between tokens do not perturb the option digest.
			raw := append(rawBuf[:0], tok.Text()...)
			decoded := token.AppendUnescapedString(decBuf[:0], raw)
			hashBytesLenPrefixed(w, decoded)
		} else {
			hashStr(w, tok.Text())
		}
	}
	hashU32(w, 0xFFFFFFFF)
}

func elementTokenString(el cst.Element) string {
	if tok, ok := el.AsToken(); ok {
		return tok.Text()
	}
	nd, ok := el.AsNode()
	if !ok {
		return ""
	}
	if sl, sOK := syntax.CastStringLiteral(nd); sOK {
		unq, _ := sl.Unescaped()
		return unq
	}
	var out []byte
	for tok := range nd.Tokens() {
		out = append(out, tok.Text()...)
	}
	return string(out)
}

func computeSummaryFingerprint(s *FileSummary) [32]byte {
	var h summaryHasher
	hashStr(&h, s.path)
	hashU32(&h, uint32(s.mode))
	hashU32(&h, uint32(s.edition))
	hashBool(&h, s.hasExplicitHeader)
	hashStr(&h, s.headerValue)
	hashStr(&h, s.pkg)
	hashU32(&h, uint32(len(s.imports)))
	for _, imp := range s.imports {
		hashStr(&h, imp.Path)
		hashU32(&h, uint32(imp.Modifier))
	}
	hashDeclOrder(&h, s.declOrder)
	hashBool(&h, s.hasFileOptions)
	h.writeBytes(s.fileOptionsDigest[:])

	hashU32(&h, uint32(len(s.enums)))
	for _, e := range s.enums {
		hashEnumStub(&h, e)
	}
	hashU32(&h, uint32(len(s.messages)))
	for _, m := range s.messages {
		hashMessageStub(&h, m)
	}
	hashU32(&h, uint32(len(s.extensions)))
	for _, x := range s.extensions {
		hashFieldStub(&h, x)
	}
	hashU32(&h, uint32(len(s.services)))
	for _, svc := range s.services {
		hashServiceStub(&h, svc)
	}
	return h.sum32()
}

func hashEnumStub(h *summaryHasher, e enumStub) {
	hashStr(h, e.Name)
	hashU32(h, uint32(e.Visibility))
	hashBool(h, e.HasOptions)
	h.writeBytes(e.OptionsDigest[:])
	hashU32(h, uint32(len(e.Values)))
	for _, v := range e.Values {
		hashStr(h, v.Name)
		hashU32(h, uint32(v.Number))
		hashBool(h, v.HasNumber)
		hashBool(h, v.HasOptions)
		h.writeBytes(v.OptionsDigest[:])
	}
	hashU32(h, uint32(len(e.ReservedRanges)))
	for _, r := range e.ReservedRanges {
		hashU32(h, uint32(r.Start))
		hashU32(h, uint32(r.End))
		hashBool(h, r.ToMax)
	}
	hashU32(h, uint32(len(e.ReservedNames)))
	for _, rn := range e.ReservedNames {
		hashStr(h, rn)
	}
}

func hashMessageStub(h *summaryHasher, m messageStub) {
	hashStr(h, m.Name)
	hashU32(h, uint32(m.Visibility))
	hashBool(h, m.IsGroup)
	hashDeclOrder(h, m.DeclOrder)
	hashBool(h, m.HasOptions)
	h.writeBytes(m.OptionsDigest[:])
	hashU32(h, uint32(len(m.Oneofs)))
	for _, o := range m.Oneofs {
		hashStr(h, o.Name)
		hashBool(h, o.HasOptions)
		h.writeBytes(o.OptionsDigest[:])
	}
	hashU32(h, uint32(len(m.Fields)))
	for _, f := range m.Fields {
		hashFieldStub(h, f)
	}
	hashU32(h, uint32(len(m.NestedEnums)))
	for _, ne := range m.NestedEnums {
		hashEnumStub(h, ne)
	}
	hashU32(h, uint32(len(m.NestedMessages)))
	for _, nm := range m.NestedMessages {
		hashMessageStub(h, nm)
	}
	hashU32(h, uint32(len(m.NestedExtends)))
	for _, nx := range m.NestedExtends {
		hashFieldStub(h, nx)
	}
	hashU32(h, uint32(len(m.ExtensionRanges)))
	for _, xr := range m.ExtensionRanges {
		hashU32(h, uint32(xr.Start))
		hashU32(h, uint32(xr.End))
		hashBool(h, xr.ToMax)
		hashBool(h, xr.HasOptions)
		h.writeBytes(xr.OptionsDigest[:])
	}
	hashU32(h, uint32(len(m.ReservedRanges)))
	for _, rr := range m.ReservedRanges {
		hashU32(h, uint32(rr.Start))
		hashU32(h, uint32(rr.End))
		hashBool(h, rr.ToMax)
	}
	hashU32(h, uint32(len(m.ReservedNames)))
	for _, rn := range m.ReservedNames {
		hashStr(h, rn)
	}
}

func hashFieldStub(h *summaryHasher, f fieldStub) {
	hashStr(h, f.Name)
	hashU32(h, uint32(f.Number))
	hashBool(h, f.HasNumber)
	hashU32(h, uint32(f.Label))
	hashStr(h, f.TypeName)
	hashBool(h, f.IsMap)
	hashStr(h, f.MapKey)
	hashStr(h, f.MapValue)
	hashBool(h, f.IsGroup)
	hashU32(h, uint32(f.OneofIndex))
	hashStr(h, f.OneofName)
	hashStr(h, f.Extendee)
	hashBool(h, f.HasDefault)
	if f.HasDefault {
		hashStr(h, f.DefaultRaw)
	}
	hashBool(h, f.HasJSONName)
	if f.HasJSONName {
		hashStr(h, f.JSONName)
	}
	hashBool(h, f.HasOptions)
	h.writeBytes(f.OptionsDigest[:])
}

func hashServiceStub(h *summaryHasher, svc serviceStub) {
	hashStr(h, svc.Name)
	hashBool(h, svc.HasOptions)
	h.writeBytes(svc.OptionsDigest[:])
	hashU32(h, uint32(len(svc.Methods)))
	for _, m := range svc.Methods {
		hashStr(h, m.Name)
		hashStr(h, m.InputType)
		hashStr(h, m.OutputType)
		var flags uint32
		if m.ClientStreaming {
			flags |= 1
		}
		if m.ServerStreaming {
			flags |= 2
		}
		hashU32(h, flags)
		hashBool(h, m.HasOptions)
		h.writeBytes(m.OptionsDigest[:])
	}
}

func asciiLower(s string) string {
	var b []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			if b == nil {
				b = []byte(s)
			}
			b[i] = c + ('a' - 'A')
		}
	}
	if b == nil {
		return s
	}
	return string(b)
}

func parsePositiveInt32Token(tok cst.Token) (int32, bool) {
	if tok.Kind() != token.KindInt {
		return 0, false
	}
	raw := tok.Text()
	if raw == "" || raw == "0x" || raw == "0X" {
		return 0, false
	}
	v, ok := token.ParseUintLiteral(raw, math.MaxInt32)
	if !ok {
		return 0, false
	}
	return int32(v), true
}

func parseSignedInt32Element(el cst.Element) (int32, bool) {
	if tok, ok := el.AsToken(); ok {
		return parsePositiveInt32Token(tok)
	}
	nd, ok := el.AsNode()
	if !ok {
		return 0, false
	}
	sn, ok := syntax.CastSignedNumber(nd)
	if !ok {
		return 0, false
	}
	_, neg := sn.Minus()
	lit, ok := sn.Literal()
	if !ok || lit.Kind() != token.KindInt {
		return 0, false
	}
	raw := lit.Text()
	if raw == "" || raw == "0x" || raw == "0X" {
		return 0, false
	}
	if neg {
		v, vOK := token.ParseUintLiteral(raw, 1<<31)
		if !vOK {
			return 0, false
		}
		return int32(-int64(v)), true
	}
	v, vOK := token.ParseUintLiteral(raw, math.MaxInt32)
	if !vOK {
		return 0, false
	}
	return int32(v), true
}
