package compile

import (
	"crypto/sha256"
	"encoding/binary"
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

// DeclKindTag records the declaration kind at a source-order slot inside a file
// or message so cross-kind declaration swaps alter FileSummary.Fingerprint().
type DeclKindTag uint8

const (
	DeclTagEnum DeclKindTag = iota + 1
	DeclTagMessage
	DeclTagField
	DeclTagOneof
	DeclTagExtend
	DeclTagExtensions
	DeclTagReserved
	DeclTagService
	DeclTagOption
)

// FieldStub summarizes a regular, oneof, map, group, or extension field
// declaration independent of trivia and byte offsets.
type FieldStub struct {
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

// OneofStub summarizes a `oneof` declaration inside a message.
type OneofStub struct {
	Name          string
	HasOptions    bool
	OptionsDigest [32]byte
}

// ReservedRangeStub summarizes a numeric `reserved` range (`[Start, End]` as
// written in source, or `ToMax` when ending in `max`).
type ReservedRangeStub struct {
	Start int32
	End   int32
	ToMax bool
}

// ExtensionRangeStub summarizes an `extensions` range (`[Start, End]` as
// written in source, or `ToMax` when ending in `max`).
type ExtensionRangeStub struct {
	Start         int32
	End           int32
	ToMax         bool
	HasOptions    bool
	OptionsDigest [32]byte
}

// EnumValueStub summarizes an enum value declaration.
type EnumValueStub struct {
	Name          string
	Number        int32
	HasNumber     bool
	HasOptions    bool
	OptionsDigest [32]byte
}

// EnumStub summarizes an `enum` declaration.
type EnumStub struct {
	Name           string
	Visibility     syntax.VisibilityKind
	Values         []EnumValueStub
	ReservedRanges []ReservedRangeStub
	ReservedNames  []string
	HasOptions     bool
	OptionsDigest  [32]byte
}

// MessageStub summarizes a `message` (or `Proto2` `group` body) declaration.
type MessageStub struct {
	Name            string
	Visibility      syntax.VisibilityKind
	IsGroup         bool
	Fields          []FieldStub
	Oneofs          []OneofStub
	NestedMessages  []MessageStub
	NestedEnums     []EnumStub
	NestedExtends   []FieldStub
	ExtensionRanges []ExtensionRangeStub
	ReservedRanges  []ReservedRangeStub
	ReservedNames   []string
	DeclOrder       []DeclKindTag
	HasOptions      bool
	OptionsDigest   [32]byte
}

// MethodStub summarizes an `rpc` method declaration inside a `service`.
type MethodStub struct {
	Name            string
	InputType       string
	OutputType      string
	ClientStreaming bool
	ServerStreaming bool
	HasOptions      bool
	OptionsDigest   [32]byte
}

// ServiceStub summarizes a `service` declaration.
type ServiceStub struct {
	Name          string
	Methods       []MethodStub
	HasOptions    bool
	OptionsDigest [32]byte
}

// FileSummary is an immutable, trivia- and byte-offset-insensitive structural
// summary of a parsed .proto file. Edits that alter only comments, whitespace,
// blank lines, or statement-local syntax errors without changing declarations
// or options preserve FileSummary.Fingerprint() identically.
type FileSummary struct {
	Path              string
	Mode              syntax.SyntaxMode
	Edition           edition.Edition
	HasExplicitHeader bool
	HeaderValue       string
	Package           string
	Imports           []ImportSpec
	Messages          []MessageStub
	Enums             []EnumStub
	Extensions        []FieldStub
	Services          []ServiceStub
	DeclOrder         []DeclKindTag
	HasFileOptions    bool
	FileOptionsDigest [32]byte
	fingerprint       [32]byte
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
		s.Path == other.Path &&
		s.Mode == other.Mode &&
		s.Edition == other.Edition &&
		s.HasExplicitHeader == other.HasExplicitHeader &&
		s.HeaderValue == other.HeaderValue &&
		s.Package == other.Package &&
		s.HasFileOptions == other.HasFileOptions &&
		s.FileOptionsDigest == other.FileOptionsDigest &&
		slices.Equal(s.Imports, other.Imports) &&
		slices.Equal(s.DeclOrder, other.DeclOrder) &&
		slices.EqualFunc(s.Enums, other.Enums, equalEnumStub) &&
		slices.EqualFunc(s.Messages, other.Messages, equalMessageStub) &&
		slices.Equal(s.Extensions, other.Extensions) &&
		slices.EqualFunc(s.Services, other.Services, equalServiceStub)
}

func equalEnumStub(a, b EnumStub) bool {
	return a.Name == b.Name &&
		a.Visibility == b.Visibility &&
		a.HasOptions == b.HasOptions &&
		a.OptionsDigest == b.OptionsDigest &&
		slices.Equal(a.Values, b.Values) &&
		slices.Equal(a.ReservedRanges, b.ReservedRanges) &&
		slices.Equal(a.ReservedNames, b.ReservedNames)
}

func equalMessageStub(a, b MessageStub) bool {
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

func equalServiceStub(a, b ServiceStub) bool {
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
		Path:    tree.File(),
		Mode:    mode,
		Edition: ed,
	}

	if synDecl, ok := fv.Syntax(); ok {
		s.HasExplicitHeader = true
		if val, vOK := synDecl.Unquoted(); vOK {
			s.HeaderValue = val
		}
	} else if edDecl, ok := fv.Edition(); ok {
		s.HasExplicitHeader = true
		if val, vOK := edDecl.Unquoted(); vOK {
			s.HeaderValue = val
			if parsedEd, err := edition.ParseEditionHeader(val); err == nil {
				s.Edition = parsedEd
			}
		}
	}

	for pkgDecl := range fv.Packages() {
		if s.Package == "" {
			if q, ok := pkgDecl.Name(); ok {
				s.Package = q.Text()
			}
		}
	}

	for impDecl := range fv.Imports() {
		p, ok := impDecl.UnquotedPath()
		if !ok {
			continue
		}
		s.Imports = append(s.Imports, ImportSpec{
			Path:     p,
			Modifier: impDecl.Modifier(),
		})
	}

	fileOptHash := sha256.New()
	for ch := range fv.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			s.HasFileOptions = true
			s.DeclOrder = append(s.DeclOrder, DeclTagOption)
			hashNodeTokens(fileOptHash, ch)
		case cst.KindEnumDecl:
			s.DeclOrder = append(s.DeclOrder, DeclTagEnum)
			en, _ := syntax.CastEnumDecl(ch)
			s.Enums = append(s.Enums, extractEnumStub(en))
		case cst.KindMessageDecl:
			s.DeclOrder = append(s.DeclOrder, DeclTagMessage)
			md, _ := syntax.CastMessageDecl(ch)
			s.Messages = append(s.Messages, extractMessageStub(md))
		case cst.KindExtendDecl:
			s.DeclOrder = append(s.DeclOrder, DeclTagExtend)
			xd, _ := syntax.CastExtendDecl(ch)
			exts, groups := extractExtendStubs(xd)
			s.Extensions = append(s.Extensions, exts...)
			s.Messages = append(s.Messages, groups...)
		case cst.KindServiceDecl:
			s.DeclOrder = append(s.DeclOrder, DeclTagService)
			sd, _ := syntax.CastServiceDecl(ch)
			s.Services = append(s.Services, extractServiceStub(sd))
		}
	}
	if s.HasFileOptions {
		copy(s.FileOptionsDigest[:], fileOptHash.Sum(nil))
	}
	s.fingerprint = computeSummaryFingerprint(s)
	return s
}

func extractEnumStub(ed syntax.EnumDecl) EnumStub {
	var st EnumStub
	if nm, ok := ed.NameToken(); ok {
		st.Name = nm.Text()
	}
	st.Visibility = ed.Visibility()
	enumOptHash := sha256.New()
	for ch := range ed.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			st.HasOptions = true
			hashNodeTokens(enumOptHash, ch)
		case cst.KindEnumValueDecl:
			ev, _ := syntax.CastEnumValueDecl(ch)
			var vst EnumValueStub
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
				vh := sha256.New()
				hashNodeTokens(vh, opts.Node())
				copy(vst.OptionsDigest[:], vh.Sum(nil))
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
		copy(st.OptionsDigest[:], enumOptHash.Sum(nil))
	}
	return st
}

func extractMessageStub(md syntax.MessageDecl) MessageStub {
	var st MessageStub
	if nm, ok := md.NameToken(); ok {
		st.Name = nm.Text()
	}
	st.Visibility = md.Visibility()
	extractMessageBodyStubs(md.Node(), &st)
	return st
}

func extractGroupMessageStub(gd syntax.GroupDecl, oneofIdx int32, oneofName string) (FieldStub, MessageStub) {
	fst := FieldStub{
		IsGroup:    true,
		Label:      gd.Label(),
		OneofIndex: oneofIdx,
		OneofName:  oneofName,
	}
	mst := MessageStub{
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

func extractMessageBodyStubs(bodyNode cst.Node, st *MessageStub) {
	msgOptHash := sha256.New()
	for ch := range bodyNode.ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			st.HasOptions = true
			st.DeclOrder = append(st.DeclOrder, DeclTagOption)
			hashNodeTokens(msgOptHash, ch)
		case cst.KindFieldDecl:
			st.DeclOrder = append(st.DeclOrder, DeclTagField)
			fd, _ := syntax.CastFieldDecl(ch)
			st.Fields = append(st.Fields, extractFieldStub(fd, -1, "", ""))
		case cst.KindGroupDecl:
			st.DeclOrder = append(st.DeclOrder, DeclTagField)
			gd, _ := syntax.CastGroupDecl(ch)
			fst, mst := extractGroupMessageStub(gd, -1, "")
			st.Fields = append(st.Fields, fst)
			st.NestedMessages = append(st.NestedMessages, mst)
		case cst.KindOneofDecl:
			st.DeclOrder = append(st.DeclOrder, DeclTagOneof)
			od, _ := syntax.CastOneofDecl(ch)
			oneofIdx := int32(len(st.Oneofs))
			var ost OneofStub
			if nm, ok := od.NameToken(); ok {
				ost.Name = nm.Text()
			}
			oh := sha256.New()
			for och := range od.Node().ChildNodes() {
				switch och.Kind() {
				case cst.KindOptionDecl:
					ost.HasOptions = true
					hashNodeTokens(oh, och)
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
				copy(ost.OptionsDigest[:], oh.Sum(nil))
			}
			st.Oneofs = append(st.Oneofs, ost)
		case cst.KindMessageDecl:
			st.DeclOrder = append(st.DeclOrder, DeclTagMessage)
			nmd, _ := syntax.CastMessageDecl(ch)
			st.NestedMessages = append(st.NestedMessages, extractMessageStub(nmd))
		case cst.KindEnumDecl:
			st.DeclOrder = append(st.DeclOrder, DeclTagEnum)
			ned, _ := syntax.CastEnumDecl(ch)
			st.NestedEnums = append(st.NestedEnums, extractEnumStub(ned))
		case cst.KindExtendDecl:
			st.DeclOrder = append(st.DeclOrder, DeclTagExtend)
			xd, _ := syntax.CastExtendDecl(ch)
			exts, groups := extractExtendStubs(xd)
			st.NestedExtends = append(st.NestedExtends, exts...)
			st.NestedMessages = append(st.NestedMessages, groups...)
		case cst.KindExtensionsDecl:
			st.DeclOrder = append(st.DeclOrder, DeclTagExtensions)
			xd, _ := syntax.CastExtensionsDecl(ch)
			var rangeDigest [32]byte
			opts, hasOpts := xd.Options()
			if hasOpts {
				xh := sha256.New()
				hashNodeTokens(xh, opts.Node())
				copy(rangeDigest[:], xh.Sum(nil))
			}
			for rng := range xd.Ranges() {
				var xst ExtensionRangeStub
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
			st.DeclOrder = append(st.DeclOrder, DeclTagReserved)
			rd, _ := syntax.CastReservedDecl(ch)
			rrs, rns := extractReservedStubs(rd, false)
			st.ReservedRanges = append(st.ReservedRanges, rrs...)
			st.ReservedNames = append(st.ReservedNames, rns...)
		}
	}
	if st.HasOptions {
		copy(st.OptionsDigest[:], msgOptHash.Sum(nil))
	}
}

func extractExtendStubs(xd syntax.ExtendDecl) ([]FieldStub, []MessageStub) {
	var extendee string
	if tr, ok := xd.Extendee(); ok {
		extendee = tr.Text()
	}
	var exts []FieldStub
	var groups []MessageStub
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

func extractFieldStub(fd syntax.FieldDecl, oneofIdx int32, oneofName, extendee string) FieldStub {
	st := FieldStub{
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

func extractFieldCompactOptions(opts syntax.CompactOptions, st *FieldStub) {
	fh := sha256.New()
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
			hashNodeTokens(fh, entry.Node())
		}
	}
	if st.HasOptions {
		copy(st.OptionsDigest[:], fh.Sum(nil))
	}
}

func extractReservedStubs(rd syntax.ReservedDecl, allowSigned bool) ([]ReservedRangeStub, []string) {
	var ranges []ReservedRangeStub
	for rng := range rd.Ranges() {
		var rst ReservedRangeStub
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

func extractServiceStub(sd syntax.ServiceDecl) ServiceStub {
	var st ServiceStub
	if nm, ok := sd.NameToken(); ok {
		st.Name = nm.Text()
	}
	sh := sha256.New()
	for ch := range sd.Node().ChildNodes() {
		switch ch.Kind() {
		case cst.KindOptionDecl:
			st.HasOptions = true
			hashNodeTokens(sh, ch)
		case cst.KindMethodDecl:
			md, _ := syntax.CastMethodDecl(ch)
			var mst MethodStub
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
			mh := sha256.New()
			for opt := range md.Options() {
				mst.HasOptions = true
				hashNodeTokens(mh, opt.Node())
			}
			if mst.HasOptions {
				copy(mst.OptionsDigest[:], mh.Sum(nil))
			}
			st.Methods = append(st.Methods, mst)
		}
	}
	if st.HasOptions {
		copy(st.OptionsDigest[:], sh.Sum(nil))
	}
	return st
}

type hashWriter interface {
	Write([]byte) (int, error)
}

func hashStr(w hashWriter, s string) {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], uint32(len(s)))
	_, _ = w.Write(b[:])
	_, _ = w.Write([]byte(s))
}

func hashU32(w hashWriter, v uint32) {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], v)
	_, _ = w.Write(b[:])
}

func hashBool(w hashWriter, v bool) {
	if v {
		hashU32(w, 1)
	} else {
		hashU32(w, 0)
	}
}

func hashDeclOrder(w hashWriter, order []DeclKindTag) {
	hashU32(w, uint32(len(order)))
	for _, k := range order {
		hashU32(w, uint32(k))
	}
}

func hashNodeTokens(w hashWriter, n cst.Node) {
	for tok := range n.Tokens() {
		if tok.Kind() == token.KindEOF {
			continue
		}
		hashU32(w, uint32(tok.Kind()))
		if tok.Kind() == token.KindString {
			// Hash decoded bytes per string token so quote style ('ab' vs "ab")
			// and trivia between tokens do not perturb the option digest.
			decoded := token.AppendUnescapedString(nil, []byte(tok.Text()))
			hashStr(w, string(decoded))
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
	h := sha256.New()
	hashStr(h, s.Path)
	hashU32(h, uint32(s.Mode))
	hashU32(h, uint32(s.Edition))
	hashBool(h, s.HasExplicitHeader)
	hashStr(h, s.HeaderValue)
	hashStr(h, s.Package)
	hashU32(h, uint32(len(s.Imports)))
	for _, imp := range s.Imports {
		hashStr(h, imp.Path)
		hashU32(h, uint32(imp.Modifier))
	}
	hashDeclOrder(h, s.DeclOrder)
	hashBool(h, s.HasFileOptions)
	_, _ = h.Write(s.FileOptionsDigest[:])

	hashU32(h, uint32(len(s.Enums)))
	for _, e := range s.Enums {
		hashEnumStub(h, e)
	}
	hashU32(h, uint32(len(s.Messages)))
	for _, m := range s.Messages {
		hashMessageStub(h, m)
	}
	hashU32(h, uint32(len(s.Extensions)))
	for _, x := range s.Extensions {
		hashFieldStub(h, x)
	}
	hashU32(h, uint32(len(s.Services)))
	for _, svc := range s.Services {
		hashServiceStub(h, svc)
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

func hashEnumStub(h hashWriter, e EnumStub) {
	hashStr(h, e.Name)
	hashU32(h, uint32(e.Visibility))
	hashBool(h, e.HasOptions)
	_, _ = h.Write(e.OptionsDigest[:])
	hashU32(h, uint32(len(e.Values)))
	for _, v := range e.Values {
		hashStr(h, v.Name)
		hashU32(h, uint32(v.Number))
		hashBool(h, v.HasNumber)
		hashBool(h, v.HasOptions)
		_, _ = h.Write(v.OptionsDigest[:])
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

func hashMessageStub(h hashWriter, m MessageStub) {
	hashStr(h, m.Name)
	hashU32(h, uint32(m.Visibility))
	hashBool(h, m.IsGroup)
	hashDeclOrder(h, m.DeclOrder)
	hashBool(h, m.HasOptions)
	_, _ = h.Write(m.OptionsDigest[:])
	hashU32(h, uint32(len(m.Oneofs)))
	for _, o := range m.Oneofs {
		hashStr(h, o.Name)
		hashBool(h, o.HasOptions)
		_, _ = h.Write(o.OptionsDigest[:])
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
		_, _ = h.Write(xr.OptionsDigest[:])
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

func hashFieldStub(h hashWriter, f FieldStub) {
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
	_, _ = h.Write(f.OptionsDigest[:])
}

func hashServiceStub(h hashWriter, svc ServiceStub) {
	hashStr(h, svc.Name)
	hashBool(h, svc.HasOptions)
	_, _ = h.Write(svc.OptionsDigest[:])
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
		_, _ = h.Write(m.OptionsDigest[:])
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
