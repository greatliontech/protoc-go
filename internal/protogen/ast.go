package protogen

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/types/descriptorpb"
	"pgregory.net/rapid"
)

// SyntaxLevel identifies one of the five Protocol Buffers syntax and edition
// levels supported by protoc-go.
type SyntaxLevel uint8

const (
	// SyntaxUnspecified lets ASTConfig draw a SyntaxLevel via SyntaxLevelGen.
	SyntaxUnspecified SyntaxLevel = iota
	// Proto3 selects `syntax = "proto3"`.
	Proto3
	// Proto2 selects `syntax = "proto2"`.
	Proto2
	// Edition2023 selects `edition = "2023"`.
	Edition2023
	// Edition2024 selects `edition = "2024"`.
	Edition2024
	// Edition2026 selects `edition = "2026"`.
	Edition2026
)

const edition2026Number = descriptorpb.Edition(1002)

// String returns the canonical header literal ("proto2", "proto3", "2023",
// "2024", or "2026").
func (s SyntaxLevel) String() string {
	switch s {
	case Proto2:
		return "proto2"
	case Proto3:
		return "proto3"
	case Edition2023:
		return "2023"
	case Edition2024:
		return "2024"
	case Edition2026:
		return "2026"
	default:
		return "proto3"
	}
}

// HeaderLine formats the top-of-file syntax or edition statement.
func (s SyntaxLevel) HeaderLine() string {
	if s.IsEditions() {
		return fmt.Sprintf("edition = %q;", s.String())
	}
	return fmt.Sprintf("syntax = %q;", s.String())
}

// IsEditions reports whether s uses an edition header rather than syntax.
func (s SyntaxLevel) IsEditions() bool {
	return s == Edition2023 || s == Edition2024 || s == Edition2026
}

// SupportsVisibility reports whether s supports export and local modifiers.
func (s SyntaxLevel) SupportsVisibility() bool {
	return s == Edition2024 || s == Edition2026
}

// SupportsOptionImport reports whether s supports `import option`.
func (s SyntaxLevel) SupportsOptionImport() bool {
	return s == Edition2024 || s == Edition2026
}

// SupportsWeakImport reports whether s supports `import weak`.
func (s SyntaxLevel) SupportsWeakImport() bool {
	return s == Proto2 || s == Proto3 || s == Edition2023
}

// IsStrictVisibilityDefault reports whether s defaults symbol visibility to
// STRICT (forbidding nested export declarations).
func (s SyntaxLevel) IsStrictVisibilityDefault() bool {
	return s == Edition2026
}

// DescriptorEdition maps s to its descriptorpb.Edition value.
func (s SyntaxLevel) DescriptorEdition() descriptorpb.Edition {
	switch s {
	case Proto2:
		return descriptorpb.Edition_EDITION_PROTO2
	case Edition2023:
		return descriptorpb.Edition_EDITION_2023
	case Edition2024:
		return descriptorpb.Edition_EDITION_2024
	case Edition2026:
		return edition2026Number
	default:
		return descriptorpb.Edition_EDITION_PROTO3
	}
}

// SyntaxLevelGen generates supported syntax and edition levels shrinking toward
// Proto3.
func SyntaxLevelGen() *rapid.Generator[SyntaxLevel] {
	return rapid.SampledFrom([]SyntaxLevel{
		Proto3,
		Proto2,
		Edition2023,
		Edition2024,
		Edition2026,
	})
}

// EditionGen generates supported descriptorpb.Edition values in chronological
// order, shrinking toward EDITION_PROTO2.
func EditionGen() *rapid.Generator[descriptorpb.Edition] {
	return rapid.SampledFrom([]descriptorpb.Edition{
		Proto2.DescriptorEdition(),
		Proto3.DescriptorEdition(),
		Edition2023.DescriptorEdition(),
		Edition2024.DescriptorEdition(),
		Edition2026.DescriptorEdition(),
	})
}

var identWords = []string{
	"alpha", "beta", "gamma", "delta", "item", "node",
	"entry", "record", "token", "metric", "route", "state",
	"label", "count", "title", "owner", "payload", "target",
}

// IdentGen generates style-compliant lower_snake_case identifiers (avoiding
// reserved keywords, leading/trailing underscores, underscores before digits,
// and STYLE2026 accessor-collision prefixes/suffixes), shrinking toward
// "<prefix>_alpha", "p_<prefix>_alpha" (for accessor prefixes), or "alpha".
func IdentGen(prefix string) *rapid.Generator[string] {
	cleanPrefix := sanitizeLowerPrefix(prefix)
	return rapid.Custom(func(rt *rapid.T) string {
		parts := rapid.SliceOfN(rapid.SampledFrom(identWords), 1, 2).Draw(rt, "ident_parts")
		stem := strings.Join(parts, "_")
		if cleanPrefix == "" {
			return stem
		}
		return cleanPrefix + "_" + stem
	})
}

func sanitizeLowerPrefix(prefix string) string {
	var b strings.Builder
	for i := 0; i < len(prefix); i++ {
		c := prefix[i]
		switch {
		case c >= 'a' && c <= 'z':
			b.WriteByte(c)
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
		case c >= '0' && c <= '9':
			if b.Len() == 0 {
				b.WriteByte('p')
			}
			b.WriteByte(c)
		}
	}
	clean := b.String()
	if isForbiddenAccessorPrefix(clean) {
		return "p_" + clean
	}
	return clean
}

func isForbiddenAccessorPrefix(s string) bool {
	switch s {
	case "has", "clear", "get", "set", "mutable", "add", "release":
		return true
	default:
		return false
	}
}

const (
	protoReservedTagStart int32 = 19000
	protoReservedTagEnd   int32 = 19999
)

// NextFieldTag advances cur by max(step, 1), skipping Protocol Buffers'
// implementation-reserved field-number band 19000..19999.
func NextFieldTag(cur, step int32) int32 {
	next := cur + max(step, 1)
	if next >= protoReservedTagStart && next <= protoReservedTagEnd {
		return protoReservedTagEnd + 1
	}
	return next
}

// NextTagBand returns the smallest start >= floor such that the inclusive tag
// interval [start, start+max(width, 0)] does not overlap 19000..19999.
func NextTagBand(floor, width int32) int32 {
	if floor <= protoReservedTagEnd && floor+max(width, 0) >= protoReservedTagStart {
		return protoReservedTagEnd + 1
	}
	return floor
}

// alphaOrdinal maps non-negative ordinal n injectively to its bijective
// lowercase alphabetic suffix ("a".."z", "aa".."zz", "aaa"...).
func alphaOrdinal(n int) string {
	var buf [16]byte
	pos := len(buf)
	for x := n; ; {
		pos--
		buf[pos] = byte('a' + (x % 26))
		x = x/26 - 1
		if x < 0 {
			break
		}
	}
	return string(buf[pos:])
}

func uniqueSnakeStem(seen map[string]bool, base string) string {
	if !seen[base] {
		seen[base] = true
		return base
	}
	for k := 1; ; k++ {
		cand := base + "_" + alphaOrdinal(k)
		if !seen[cand] {
			seen[cand] = true
			return cand
		}
	}
}

func uniqueTitleStem(seen map[string]bool, base string) string {
	key := strings.ToLower(base)
	if !seen[key] {
		seen[key] = true
		return base
	}
	for k := 1; ; k++ {
		ord := alphaOrdinal(k)
		cand := base + strings.ToUpper(ord[:1]) + ord[1:]
		candKey := strings.ToLower(cand)
		if !seen[candKey] {
			seen[candKey] = true
			return cand
		}
	}
}

func sliceOfUniqueSnake[T any](
	elem *rapid.Generator[T],
	minLen, maxLen int,
	stemPtr func(*T) *string,
) *rapid.Generator[[]T] {
	return rapid.Custom(func(rt *rapid.T) []T {
		items := rapid.SliceOfN(elem, minLen, maxLen).Draw(rt, "items")
		seen := make(map[string]bool, len(items))
		for i := range items {
			p := stemPtr(&items[i])
			*p = uniqueSnakeStem(seen, *p)
		}
		return items
	})
}

func sliceOfUniqueTitle[T any](
	elem *rapid.Generator[T],
	minLen, maxLen int,
	stemPtr func(*T) *string,
) *rapid.Generator[[]T] {
	return rapid.Custom(func(rt *rapid.T) []T {
		items := rapid.SliceOfN(elem, minLen, maxLen).Draw(rt, "items")
		seen := make(map[string]bool, len(items))
		for i := range items {
			p := stemPtr(&items[i])
			*p = uniqueTitleStem(seen, *p)
		}
		return items
	})
}

// QualifiedNameGen generates style-compliant dotted package names shrinking
// toward "alpha".
func QualifiedNameGen() *rapid.Generator[string] {
	segGen := rapid.SampledFrom([]string{
		"alpha", "acme", "core", "api", "service", "model", "v1", "v2",
	})
	return rapid.Custom(func(rt *rapid.T) string {
		segs := rapid.SliceOfN(segGen, 1, 3).Draw(rt, "pkg_segs")
		return strings.Join(segs, ".")
	})
}

// ImportKind classifies a .proto import modifier.
type ImportKind uint8

const (
	// ImportNormal represents `import "path.proto"`.
	ImportNormal ImportKind = iota
	// ImportPublic represents `import public "path.proto"`.
	ImportPublic
	// ImportOption represents `import option "path.proto"` (Edition 2024+).
	ImportOption
	// ImportWeak represents `import weak "path.proto"` (pre-Edition 2024).
	ImportWeak
)

// ImportSpec describes one declared import statement.
type ImportSpec struct {
	Path string
	Kind ImportKind
}

// VisibilityKind classifies an Edition 2024+ message or enum visibility modifier.
type VisibilityKind uint8

const (
	// VisibilityDefault omits an explicit visibility keyword.
	VisibilityDefault VisibilityKind = iota
	// VisibilityExport emits `export`.
	VisibilityExport
	// VisibilityLocal emits `local`.
	VisibilityLocal
)

// Keyword returns "", "export ", or "local ".
func (v VisibilityKind) Keyword() string {
	switch v {
	case VisibilityExport:
		return "export "
	case VisibilityLocal:
		return "local "
	default:
		return ""
	}
}

// ReservedRangeSpec describes an inclusive .proto source reserved or extension
// tag range (`Start` alone when `Start == End && !ToMax`, `Start to End`, or
// `Start to max`).
type ReservedRangeSpec struct {
	Start int32
	End   int32
	ToMax bool
}

// FieldSpec describes a generated message, oneof, group, map, or extension field.
type FieldSpec struct {
	Name        string
	TypeName    string
	Number      int32
	Label       string
	IsMap       bool
	MapKey      string
	MapValue    string
	IsGroup     bool
	GroupFields []FieldSpec
	OptionsText string
}

// OneofSpec describes a generated oneof block inside a message.
type OneofSpec struct {
	Name   string
	Fields []FieldSpec
}

// EnumValueSpec describes one enum constant inside an EnumSpec.
type EnumValueSpec struct {
	Name   string
	Number int32
}

// EnumSpec describes a top-level or nested enum declaration.
type EnumSpec struct {
	Name           string
	Visibility     VisibilityKind
	AllowAlias     bool
	Values         []EnumValueSpec
	ReservedRanges []ReservedRangeSpec
	ReservedNames  []string
	LeadingComment string
}

// ExtendSpec describes a top-level or nested extend block.
type ExtendSpec struct {
	Extendee string
	Fields   []FieldSpec
}

// MessageSpec describes a top-level or recursively nested message declaration.
type MessageSpec struct {
	Name            string
	Visibility      VisibilityKind
	Fields          []FieldSpec
	Oneofs          []OneofSpec
	Maps            []FieldSpec
	Groups          []FieldSpec
	NestedMessages  []MessageSpec
	NestedEnums     []EnumSpec
	NestedExtends   []ExtendSpec
	ReservedRanges  []ReservedRangeSpec
	ReservedNames   []string
	ExtensionRanges []ReservedRangeSpec
	LeadingComment  string
}

// MethodSpec describes an RPC method inside a ServiceSpec.
type MethodSpec struct {
	Name            string
	InputType       string
	OutputType      string
	ClientStreaming bool
	ServerStreaming bool
	DeprecatedBody  bool
}

// ServiceSpec describes a top-level service declaration.
type ServiceSpec struct {
	Name           string
	Methods        []MethodSpec
	LeadingComment string
}

// DraftScope identifies the syntactic container where an editor draft line may
// be spliced by SpliceDraftFaults.
type DraftScope uint8

const (
	// DraftScopeTopLevel targets file scope outside declarations.
	DraftScopeTopLevel DraftScope = iota
	// DraftScopeMessage targets the interior of a message body.
	DraftScopeMessage
	// DraftScopeOneof targets the interior of a oneof body.
	DraftScopeOneof
	// DraftScopeEnum targets the interior of an enum body.
	DraftScopeEnum
	// DraftScopeService targets the interior of a service body.
	DraftScopeService
)

type draftAnchor struct {
	afterLine            int
	indent               string
	scope                DraftScope
	beforeUnlabeledField bool
}

// GeneratedFile holds a generated .proto source buffer together with its
// structured ground-truth AST metadata.
type GeneratedFile struct {
	Path     string
	Syntax   SyntaxLevel
	Package  string
	Imports  []ImportSpec
	Messages []MessageSpec
	Enums    []EnumSpec
	Services []ServiceSpec
	Extends  []ExtendSpec
	Source   string

	anchors []draftAnchor
}

// ASTConfig configures FileASTGen.
type ASTConfig struct {
	Path                       string
	Syntax                     SyntaxLevel
	AllowEmptyPackage          bool
	AllowStandaloneImports     bool
	MaxImports                 int
	MinMessages                int
	MaxMessages                int
	MinFieldsPerMessage        int
	MaxFieldsPerMessage        int
	MaxOneofs                  int
	MaxMaps                    int
	MaxGroups                  int
	MaxEnums                   int
	MaxNestedEnums             int
	MaxNestedMessages          int
	MaxDepth                   int
	MaxServices                int
	MaxMethodsPerService       int
	AllowExtensions            bool
	AllowReserved              bool
	AllowOptions               bool
	AllowUninterpretedOptions  bool
	IncludeComments            bool
	ForceExportFirstTopMessage bool
}

// DefaultASTConfig returns a rich, standalone-compilable AST generator
// configuration valid across all five supported syntax and edition levels.
func DefaultASTConfig() ASTConfig {
	return ASTConfig{
		Path:                 "generated.proto",
		MinMessages:          1,
		MaxMessages:          3,
		MinFieldsPerMessage:  1,
		MaxFieldsPerMessage:  4,
		MaxOneofs:            1,
		MaxMaps:              1,
		MaxGroups:            1,
		MaxEnums:             2,
		MaxNestedEnums:       1,
		MaxNestedMessages:    2,
		MaxDepth:             2,
		MaxServices:          1,
		MaxMethodsPerService: 2,
		AllowExtensions:      true,
		AllowReserved:        true,
		AllowOptions:         true,
	}
}

var allScalarTypes = []string{
	"int32", "string", "bool", "int64", "uint32", "uint64",
	"sint32", "sint64", "fixed32", "fixed64", "sfixed32", "sfixed64",
	"float", "double", "bytes",
}

var mapKeyScalarTypes = []string{
	"string", "int32", "int64", "uint32", "uint64",
	"sint32", "sint64", "fixed32", "fixed64", "sfixed32", "sfixed64", "bool",
}

var titleStems = []string{
	"Alpha", "Beta", "Gamma", "Delta", "Epsilon", "Zeta", "Theta", "Kappa",
}

var enumValueWords = []string{
	"ALPHA", "BETA", "GAMMA", "DELTA", "READY", "ACTIVE",
}

type externalTypeRef struct {
	fullName     string
	isEnum       bool
	isClosedEnum bool
}

type rawCommentPlan struct {
	leading      string
	trailing     string
	detachedHead bool
}

type rawFieldPlan struct {
	stem        string
	tagStep     int32
	scalarType  string
	refSlot     int
	useTypeRef  bool
	labelChoice int
	optChoice   int
	trailing    string
}

type rawOneofPlan struct {
	stem   string
	fields []rawFieldPlan
}

type rawMapPlan struct {
	stem      string
	tagStep   int32
	keyType   string
	valScalar string
	useValRef bool
	refSlot   int
}

type rawGroupPlan struct {
	stem    string
	tagStep int32
	fields  []rawFieldPlan
}

type rawEnumPlan struct {
	stem        string
	visChoice   int
	allowAlias  bool
	extraValues []string
	hasResRange bool
	negResRange bool
	hasResNames bool
	comments    rawCommentPlan
}

type rawMessagePlan struct {
	stem         string
	visChoice    int
	fields       []rawFieldPlan
	oneofs       []rawOneofPlan
	maps         []rawMapPlan
	groups       []rawGroupPlan
	nestedEnums  []rawEnumPlan
	nestedMsgs   []rawMessagePlan
	hasResRange  bool
	resToMax     bool
	hasResNames  bool
	hasExtRange  bool
	hasNestedExt bool
	extFieldStem string
	comments     rawCommentPlan
}

type rawMethodPlan struct {
	stem       string
	inSlot     int
	outSlot    int
	clientStr  bool
	serverStr  bool
	deprecated bool
}

type rawServicePlan struct {
	stem     string
	methods  []rawMethodPlan
	comments rawCommentPlan
}

type rawImportPlan struct {
	stem       string
	kindChoice int
}

type rawFileOptionPlan struct {
	kindChoice int
	negAgg     bool
	trailing   string
}

type rawFilePlan struct {
	syntax       SyntaxLevel
	pkg          string
	hasPreamble  bool
	imports      []rawImportPlan
	fileOpts     []rawFileOptionPlan
	enums        []rawEnumPlan
	messages     []rawMessagePlan
	services     []rawServicePlan
	topExtFields []rawFieldPlan
}

func commentPlanGen(enabled bool) *rapid.Generator[rawCommentPlan] {
	if !enabled {
		return rapid.Just(rawCommentPlan{})
	}
	leadGen := rapid.OneOf(
		rapid.Just(""),
		CommentGen(),
	)
	trailGen := rapid.SampledFrom([]string{
		"",
		" // trail",
		" /* inline */",
		" /* dt1 */ // dt2",
	})
	return rapid.Custom(func(rt *rapid.T) rawCommentPlan {
		return rawCommentPlan{
			leading:      leadGen.Draw(rt, "lead_comment"),
			trailing:     trailGen.Draw(rt, "trail_comment"),
			detachedHead: rapid.Bool().Draw(rt, "detached_comment"),
		}
	})
}

func rawFieldPlanGen(includeComments bool) *rapid.Generator[rawFieldPlan] {
	trailGen := rapid.Just("")
	if includeComments {
		trailGen = rapid.SampledFrom([]string{"", " // field-note", " /* f-blk */ // f-line"})
	}
	return rapid.Custom(func(rt *rapid.T) rawFieldPlan {
		return rawFieldPlan{
			stem:        rapid.SampledFrom(identWords).Draw(rt, "field_stem"),
			tagStep:     int32(rapid.IntRange(1, 5).Draw(rt, "tag_step")),
			scalarType:  rapid.SampledFrom(allScalarTypes).Draw(rt, "scalar_type"),
			useTypeRef:  rapid.Bool().Draw(rt, "use_type_ref"),
			refSlot:     rapid.IntRange(0, 15).Draw(rt, "ref_slot"),
			labelChoice: rapid.SampledFrom([]int{0, 1, 2}).Draw(rt, "label_choice"),
			optChoice:   rapid.SampledFrom([]int{0, 1, 2, 3, 4}).Draw(rt, "opt_choice"),
			trailing:    trailGen.Draw(rt, "field_trail"),
		}
	})
}

func rawEnumPlanGen(cfg ASTConfig) *rapid.Generator[rawEnumPlan] {
	resModeGen := rapid.Just(0)
	if cfg.AllowReserved {
		resModeGen = rapid.SampledFrom([]int{0, 1, 2})
	}
	return rapid.Custom(func(rt *rapid.T) rawEnumPlan {
		extra := rapid.SliceOfNDistinct(
			rapid.SampledFrom(enumValueWords),
			0,
			3,
			rapid.ID[string],
		).Draw(rt, "enum_vals")
		resMode := resModeGen.Draw(rt, "enum_res_mode")
		hasResNames := cfg.AllowReserved && rapid.Bool().Draw(rt, "enum_res_names")
		rawAlias := cfg.AllowOptions && rapid.Bool().Draw(rt, "enum_alias")
		return rawEnumPlan{
			stem:        rapid.SampledFrom(titleStems).Draw(rt, "enum_stem"),
			visChoice:   rapid.SampledFrom([]int{0, 1, 2}).Draw(rt, "enum_vis"),
			allowAlias:  rawAlias && len(extra) > 0,
			extraValues: extra,
			hasResRange: resMode != 0,
			negResRange: resMode == 2,
			hasResNames: hasResNames,
			comments:    commentPlanGen(cfg.IncludeComments).Draw(rt, "enum_comments"),
		}
	})
}

func rawMessagePlanGen(cfg ASTConfig, depth int) *rapid.Generator[rawMessagePlan] {
	minFields := max(cfg.MinFieldsPerMessage, 0)
	maxFields := max(cfg.MaxFieldsPerMessage, minFields)
	fieldGen := rawFieldPlanGen(cfg.IncludeComments)
	fieldStemPtr := func(f *rawFieldPlan) *string { return &f.stem }

	oneofGen := rapid.Custom(func(rt *rapid.T) rawOneofPlan {
		branches := sliceOfUniqueSnake(fieldGen, 1, 2, fieldStemPtr).Draw(rt, "oneof_branches")
		return rawOneofPlan{
			stem:   rapid.SampledFrom(identWords).Draw(rt, "oneof_stem"),
			fields: branches,
		}
	})

	mapGen := rapid.Custom(func(rt *rapid.T) rawMapPlan {
		return rawMapPlan{
			stem:      rapid.SampledFrom(identWords).Draw(rt, "map_stem"),
			tagStep:   int32(rapid.IntRange(1, 4).Draw(rt, "map_tag_step")),
			keyType:   rapid.SampledFrom(mapKeyScalarTypes).Draw(rt, "map_key"),
			valScalar: rapid.SampledFrom(allScalarTypes).Draw(rt, "map_val_scalar"),
			useValRef: rapid.Bool().Draw(rt, "map_val_ref"),
			refSlot:   rapid.IntRange(0, 15).Draw(rt, "map_ref_slot"),
		}
	})

	groupGen := rapid.Custom(func(rt *rapid.T) rawGroupPlan {
		gFields := sliceOfUniqueSnake(fieldGen, 1, 2, fieldStemPtr).Draw(rt, "group_fields")
		return rawGroupPlan{
			stem:    rapid.SampledFrom(titleStems).Draw(rt, "group_stem"),
			tagStep: int32(rapid.IntRange(1, 4).Draw(rt, "group_tag_step")),
			fields:  gFields,
		}
	})

	resModeGen := rapid.Just(0)
	if cfg.AllowReserved {
		resModeGen = rapid.SampledFrom([]int{0, 1, 2})
	}
	extModeGen := rapid.Just(0)
	if cfg.AllowExtensions {
		extModeGen = rapid.SampledFrom([]int{0, 1, 2})
	}

	return rapid.Custom(func(rt *rapid.T) rawMessagePlan {
		fields := sliceOfUniqueSnake(fieldGen, minFields, maxFields, fieldStemPtr).Draw(rt, "msg_fields")

		var oneofs []rawOneofPlan
		if cfg.MaxOneofs > 0 {
			oneofs = sliceOfUniqueSnake(
				oneofGen,
				0,
				cfg.MaxOneofs,
				func(o *rawOneofPlan) *string { return &o.stem },
			).Draw(rt, "msg_oneofs")
		}

		var maps []rawMapPlan
		if cfg.MaxMaps > 0 {
			maps = sliceOfUniqueSnake(
				mapGen,
				0,
				cfg.MaxMaps,
				func(m *rawMapPlan) *string { return &m.stem },
			).Draw(rt, "msg_maps")
		}

		var groups []rawGroupPlan
		if cfg.MaxGroups > 0 {
			groups = sliceOfUniqueTitle(
				groupGen,
				0,
				cfg.MaxGroups,
				func(g *rawGroupPlan) *string { return &g.stem },
			).Draw(rt, "msg_groups")
		}

		var nestedEnums []rawEnumPlan
		var nestedMsgs []rawMessagePlan
		if depth < cfg.MaxDepth {
			if cfg.MaxNestedEnums > 0 {
				nestedEnums = sliceOfUniqueTitle(
					rawEnumPlanGen(cfg),
					0,
					cfg.MaxNestedEnums,
					func(e *rawEnumPlan) *string { return &e.stem },
				).Draw(rt, "nested_enums")
			}
			if cfg.MaxNestedMessages > 0 {
				subMsgGen := rapid.Deferred(func() *rapid.Generator[rawMessagePlan] {
					return rawMessagePlanGen(cfg, depth+1)
				})
				nestedMsgs = sliceOfUniqueTitle(
					subMsgGen,
					0,
					cfg.MaxNestedMessages,
					func(m *rawMessagePlan) *string { return &m.stem },
				).Draw(rt, "nested_msgs")
			}
		}

		resMode := resModeGen.Draw(rt, "msg_res_mode")
		extMode := extModeGen.Draw(rt, "msg_ext_mode")
		hasResRange := resMode != 0
		hasExtRange := extMode != 0
		resToMax := resMode == 2 && !hasExtRange
		hasResNames := cfg.AllowReserved && rapid.Bool().Draw(rt, "msg_res_names")
		hasNestedExt := extMode == 2

		return rawMessagePlan{
			stem:         rapid.SampledFrom(titleStems).Draw(rt, "msg_stem"),
			visChoice:    rapid.SampledFrom([]int{0, 1, 2}).Draw(rt, "msg_vis"),
			fields:       fields,
			oneofs:       oneofs,
			maps:         maps,
			groups:       groups,
			nestedEnums:  nestedEnums,
			nestedMsgs:   nestedMsgs,
			hasResRange:  hasResRange,
			resToMax:     resToMax,
			hasResNames:  hasResNames,
			hasExtRange:  hasExtRange,
			hasNestedExt: hasNestedExt,
			extFieldStem: rapid.SampledFrom(identWords).Draw(rt, "nested_ext_stem"),
			comments:     commentPlanGen(cfg.IncludeComments).Draw(rt, "msg_comments"),
		}
	})
}

func rawServicePlanGen(cfg ASTConfig) *rapid.Generator[rawServicePlan] {
	maxMethods := max(cfg.MaxMethodsPerService, 1)
	methodGen := rapid.Custom(func(rt *rapid.T) rawMethodPlan {
		return rawMethodPlan{
			stem:       rapid.SampledFrom(titleStems).Draw(rt, "rpc_stem"),
			inSlot:     rapid.IntRange(0, 15).Draw(rt, "rpc_in"),
			outSlot:    rapid.IntRange(0, 15).Draw(rt, "rpc_out"),
			clientStr:  rapid.Bool().Draw(rt, "rpc_client_stream"),
			serverStr:  rapid.Bool().Draw(rt, "rpc_server_stream"),
			deprecated: cfg.AllowOptions && rapid.Bool().Draw(rt, "rpc_deprecated"),
		}
	})
	return rapid.Custom(func(rt *rapid.T) rawServicePlan {
		methods := sliceOfUniqueTitle(
			methodGen,
			1,
			maxMethods,
			func(m *rawMethodPlan) *string { return &m.stem },
		).Draw(rt, "svc_methods")
		return rawServicePlan{
			stem:     rapid.SampledFrom(titleStems).Draw(rt, "svc_stem"),
			methods:  methods,
			comments: commentPlanGen(cfg.IncludeComments).Draw(rt, "svc_comments"),
		}
	})
}

func rawFilePlanGen(cfg ASTConfig) *rapid.Generator[rawFilePlan] {
	minMsgs := max(cfg.MinMessages, 0)
	maxMsgs := max(cfg.MaxMessages, minMsgs)
	pkgGen := QualifiedNameGen()
	if cfg.AllowEmptyPackage {
		pkgGen = rapid.OneOf(rapid.Just(""), pkgGen)
	}
	return rapid.Custom(func(rt *rapid.T) rawFilePlan {
		level := cfg.Syntax
		if level == SyntaxUnspecified {
			level = SyntaxLevelGen().Draw(rt, "syntax")
		}
		pkg := pkgGen.Draw(rt, "package")
		hasPreamble := cfg.IncludeComments && rapid.Bool().Draw(rt, "preamble")

		var imports []rawImportPlan
		if cfg.AllowStandaloneImports && cfg.MaxImports > 0 {
			impGen := rapid.Custom(func(rt *rapid.T) rawImportPlan {
				return rawImportPlan{
					stem:       rapid.SampledFrom(identWords).Draw(rt, "imp_stem"),
					kindChoice: rapid.SampledFrom([]int{0, 1, 2, 3}).Draw(rt, "imp_kind"),
				}
			})
			imports = sliceOfUniqueSnake(
				impGen,
				0,
				cfg.MaxImports,
				func(im *rawImportPlan) *string { return &im.stem },
			).Draw(rt, "standalone_imports")
		}

		var fileOpts []rawFileOptionPlan
		if cfg.AllowOptions {
			maxOpts := 2
			if cfg.AllowUninterpretedOptions {
				maxOpts = 3
			}
			optGen := rapid.Custom(func(rt *rapid.T) rawFileOptionPlan {
				trail := ""
				if cfg.IncludeComments {
					trail = rapid.SampledFrom([]string{"", " // opt-note", " /* od1 */ // od2"}).Draw(rt, "opt_trail")
				}
				return rawFileOptionPlan{
					kindChoice: rapid.SampledFrom([]int{0, 1, 2}).Draw(rt, "file_opt_kind"),
					negAgg:     cfg.AllowUninterpretedOptions && rapid.Bool().Draw(rt, "neg_agg"),
					trailing:   trail,
				}
			})
			fileOpts = rapid.SliceOfNDistinct(
				optGen,
				0,
				maxOpts,
				func(o rawFileOptionPlan) int { return o.kindChoice },
			).Draw(rt, "file_opts")
		}

		var enums []rawEnumPlan
		if cfg.MaxEnums > 0 {
			enums = sliceOfUniqueTitle(
				rawEnumPlanGen(cfg),
				0,
				cfg.MaxEnums,
				func(e *rawEnumPlan) *string { return &e.stem },
			).Draw(rt, "top_enums")
		}

		messages := sliceOfUniqueTitle(
			rawMessagePlanGen(cfg, 0),
			minMsgs,
			maxMsgs,
			func(m *rawMessagePlan) *string { return &m.stem },
		).Draw(rt, "top_messages")

		var services []rawServicePlan
		if cfg.MaxServices > 0 {
			services = sliceOfUniqueTitle(
				rawServicePlanGen(cfg),
				0,
				cfg.MaxServices,
				func(s *rawServicePlan) *string { return &s.stem },
			).Draw(rt, "services")
		}

		var topExtFields []rawFieldPlan
		if cfg.AllowExtensions {
			topExtFields = sliceOfUniqueSnake(
				rawFieldPlanGen(cfg.IncludeComments),
				0,
				2,
				func(f *rawFieldPlan) *string { return &f.stem },
			).Draw(rt, "top_ext_fields")
		}

		return rawFilePlan{
			syntax:       level,
			pkg:          pkg,
			hasPreamble:  hasPreamble,
			imports:      imports,
			fileOpts:     fileOpts,
			enums:        enums,
			messages:     messages,
			services:     services,
			topExtFields: topExtFields,
		}
	})
}

// FileASTGen returns a composable, shrink-monotonic generator producing valid
// .proto files and their structured AST metadata across Proto2, Proto3, and
// Editions 2023 through 2026.
func FileASTGen(cfg ASTConfig) *rapid.Generator[*GeneratedFile] {
	filePath := cfg.Path
	if filePath == "" {
		filePath = "generated.proto"
	}
	return rapid.Custom(func(rt *rapid.T) *GeneratedFile {
		plan := rawFilePlanGen(cfg).Draw(rt, "file_plan")
		return materializeFileFromPlan(filePath, cfg, plan, nil, nil, "")
	})
}

type lineWriter struct {
	lines   []string
	anchors []draftAnchor
}

func (w *lineWriter) emit(line string) {
	if strings.Contains(line, "\n") {
		for _, part := range strings.Split(line, "\n") {
			w.lines = append(w.lines, part)
		}
		return
	}
	w.lines = append(w.lines, line)
}

func (w *lineWriter) emitCommentBlock(indent string, cp rawCommentPlan) {
	if cp.leading == "" {
		return
	}
	if cp.detachedHead {
		trimmed := strings.TrimSuffix(cp.leading, "\n")
		for _, ln := range strings.Split(trimmed, "\n") {
			w.emit(indent + ln)
		}
		w.emit("")
		return
	}
	trimmed := strings.TrimSuffix(cp.leading, "\n")
	for _, ln := range strings.Split(trimmed, "\n") {
		w.emit(indent + ln)
	}
}

func (w *lineWriter) markAnchor(indent string, scope DraftScope) {
	w.anchors = append(w.anchors, draftAnchor{
		afterLine: len(w.lines) - 1,
		indent:    indent,
		scope:     scope,
	})
}

func (w *lineWriter) markFieldBoundaryAnchor(indent string) {
	w.anchors = append(w.anchors, draftAnchor{
		afterLine:            len(w.lines) - 1,
		indent:               indent,
		scope:                DraftScopeMessage,
		beforeUnlabeledField: true,
	})
}

func (w *lineWriter) String() string {
	return strings.Join(w.lines, "\n") + "\n"
}

func materializeFileFromPlan(
	filePath string,
	cfg ASTConfig,
	plan rawFilePlan,
	explicitImports []ImportSpec,
	externalRefs []externalTypeRef,
	symbolPrefix string,
) *GeneratedFile {
	level := plan.syntax
	out := &GeneratedFile{
		Path:    filePath,
		Syntax:  level,
		Package: plan.pkg,
	}

	var imports []ImportSpec
	if len(explicitImports) > 0 {
		imports = slices.Clone(explicitImports)
	} else {
		for _, imp := range plan.imports {
			kind := resolveImportKind(level, imp.kindChoice, true, true)
			imports = append(imports, ImportSpec{
				Path: "dep_" + imp.stem + ".proto",
				Kind: kind,
			})
		}
	}
	// Edition 2024+ requires all non-option imports before any `import option`.
	slices.SortStableFunc(imports, func(a, b ImportSpec) int {
		aOpt := a.Kind == ImportOption
		bOpt := b.Kind == ImportOption
		if aOpt == bOpt {
			return 0
		}
		if aOpt {
			return 1
		}
		return -1
	})
	out.Imports = imports

	var w lineWriter
	if plan.hasPreamble {
		w.emit("// Preamble schema banner.")
		w.emit("")
	}
	w.emit(level.HeaderLine())
	if plan.pkg != "" {
		w.emit("")
		w.emit("package " + plan.pkg + ";")
	}
	if len(imports) > 0 {
		w.emit("")
		for _, imp := range imports {
			switch imp.Kind {
			case ImportPublic:
				w.emit(fmt.Sprintf("import public %q;", imp.Path))
			case ImportOption:
				w.emit(fmt.Sprintf("import option %q;", imp.Path))
			case ImportWeak:
				w.emit(fmt.Sprintf("import weak %q;", imp.Path))
			default:
				w.emit(fmt.Sprintf("import %q;", imp.Path))
			}
		}
	}

	emitFileOptions(&w, plan, cfg)
	w.markAnchor("", DraftScopeTopLevel)

	availTypes := make([]externalTypeRef, 0, len(externalRefs)+8)
	availTypes = append(availTypes, externalRefs...)
	var availMsgTypes []string
	for _, ext := range externalRefs {
		if !ext.isEnum {
			availMsgTypes = append(availMsgTypes, ext.fullName)
		}
	}

	for i, ep := range plan.enums {
		w.emit("")
		en := materializeEnum(&w, "", level, symbolPrefix+"Kind"+ep.stem, ep, false, cfg.ForceExportFirstTopMessage && i == 0)
		out.Enums = append(out.Enums, en)
		availTypes = append(availTypes, externalTypeRef{
			fullName:     en.Name,
			isEnum:       true,
			isClosedEnum: level == Proto2,
		})
	}

	var extendableMsgs []MessageSpec
	for i, mp := range plan.messages {
		w.emit("")
		forceExport := cfg.ForceExportFirstTopMessage && i == 0 && level.SupportsVisibility()
		var extraCrossRefs []externalTypeRef
		if i == 0 && len(externalRefs) > 0 {
			extraCrossRefs = externalRefs
		}
		msg := materializeMessage(
			&w,
			"",
			level,
			cfg,
			symbolPrefix+"Msg"+mp.stem,
			mp,
			false,
			forceExport,
			availTypes,
			extraCrossRefs,
		)
		out.Messages = append(out.Messages, msg)
		availTypes = append(availTypes, externalTypeRef{
			fullName: msg.Name,
			isEnum:   false,
		})
		availMsgTypes = append(availMsgTypes, msg.Name)
		if len(msg.ExtensionRanges) > 0 {
			extendableMsgs = append(extendableMsgs, msg)
		}
	}

	if level != Proto3 && len(extendableMsgs) > 0 && len(plan.topExtFields) > 0 {
		w.emit("")
		target := extendableMsgs[0]
		extSpec := materializeTopExtend(&w, level, target.Name, target.ExtensionRanges[0].Start, plan.topExtFields)
		out.Extends = append(out.Extends, extSpec)
	}

	if len(availMsgTypes) > 0 {
		for _, sp := range plan.services {
			w.emit("")
			svc := materializeService(&w, symbolPrefix+"Service"+sp.stem, sp, availMsgTypes)
			out.Services = append(out.Services, svc)
		}
	}

	out.Source = w.String()
	out.anchors = w.anchors
	return out
}

func resolveImportKind(level SyntaxLevel, choice int, allowOption, allowWeak bool) ImportKind {
	switch choice {
	case 1:
		return ImportPublic
	case 2:
		if allowOption && level.SupportsOptionImport() {
			return ImportOption
		}
		return ImportNormal
	case 3:
		if allowWeak && level.SupportsWeakImport() {
			return ImportWeak
		}
		return ImportNormal
	default:
		return ImportNormal
	}
}

func resolveVisibility(level SyntaxLevel, choice int, isNested bool, forceExport bool) VisibilityKind {
	if !level.SupportsVisibility() {
		return VisibilityDefault
	}
	if forceExport && !isNested {
		return VisibilityExport
	}
	switch choice {
	case 1:
		if isNested && level.IsStrictVisibilityDefault() {
			return VisibilityLocal
		}
		return VisibilityExport
	case 2:
		return VisibilityLocal
	default:
		return VisibilityDefault
	}
}

func emitFileOptions(w *lineWriter, plan rawFilePlan, cfg ASTConfig) {
	if len(plan.fileOpts) == 0 {
		return
	}
	wroteAny := false
	for i, fo := range plan.fileOpts {
		switch fo.kindChoice {
		case 0:
			if !wroteAny {
				w.emit("")
				wroteAny = true
			}
			w.emit(`option go_package = "example.com/gen/alpha";` + fo.trailing)
		case 1:
			if !wroteAny {
				w.emit("")
				wroteAny = true
			}
			if plan.syntax.IsEditions() {
				w.emit("option features.utf8_validation = VERIFY;" + fo.trailing)
			} else {
				w.emit(`option java_package = "com.example.gen";` + fo.trailing)
			}
		case 2:
			if !cfg.AllowUninterpretedOptions {
				continue
			}
			if !wroteAny {
				w.emit("")
				wroteAny = true
			}
			sign := ""
			if fo.negAgg {
				sign = "-"
			}
			w.emit(fmt.Sprintf(
				`option (gen.opt_%d) = %s{ k: %d, arr: [1, -2], [gen.ext]: 9, sub < x: "a" "b" > };%s`,
				i, sign, i+1, fo.trailing,
			))
		}
	}
}

func materializeEnum(
	w *lineWriter,
	indent string,
	level SyntaxLevel,
	name string,
	plan rawEnumPlan,
	isNested bool,
	forceExport bool,
) EnumSpec {
	vis := resolveVisibility(level, plan.visChoice, isNested, forceExport)
	spec := EnumSpec{
		Name:           name,
		Visibility:     vis,
		AllowAlias:     plan.allowAlias,
		LeadingComment: plan.comments.leading,
	}
	w.emitCommentBlock(indent, plan.comments)
	w.emit(indent + vis.Keyword() + "enum " + name + " {" + plan.comments.trailing)
	inner := indent + "  "
	if plan.allowAlias {
		w.emit(inner + "option allow_alias = true;")
	}

	upperStem := toUpperSnake(name)
	zeroVal := EnumValueSpec{Name: upperStem + "_ZERO", Number: 0}
	spec.Values = append(spec.Values, zeroVal)
	w.emit(inner + fmt.Sprintf("%s = 0;", zeroVal.Name))
	w.markAnchor(inner, DraftScopeEnum)

	for idx, word := range plan.extraValues {
		num := int32(idx + 1)
		ev := EnumValueSpec{
			Name:   upperStem + "_" + word,
			Number: num,
		}
		spec.Values = append(spec.Values, ev)
		w.emit(inner + fmt.Sprintf("%s = %d;", ev.Name, ev.Number))
	}
	if plan.allowAlias && len(plan.extraValues) > 0 {
		aliasEv := EnumValueSpec{
			Name:   upperStem + "_ALIAS",
			Number: 1,
		}
		spec.Values = append(spec.Values, aliasEv)
		w.emit(inner + fmt.Sprintf("%s = 1;", aliasEv.Name))
	}

	if plan.hasResRange {
		var rr ReservedRangeSpec
		if plan.negResRange {
			rr = ReservedRangeSpec{Start: -5, End: -1}
			w.emit(inner + "reserved -5 to -1;")
		} else {
			resStart := max(int32(100), int32(len(plan.extraValues))+10)
			rr = ReservedRangeSpec{Start: resStart, End: resStart + 10}
			w.emit(inner + fmt.Sprintf("reserved %d to %d;", rr.Start, rr.End))
		}
		spec.ReservedRanges = append(spec.ReservedRanges, rr)
	}
	if plan.hasResNames {
		rName := upperStem + "_RETIRED"
		spec.ReservedNames = append(spec.ReservedNames, rName)
		if level.IsEditions() {
			w.emit(inner + "reserved " + rName + ";")
		} else {
			w.emit(inner + fmt.Sprintf("reserved %q;", rName))
		}
	}

	w.emit(indent + "}")
	return spec
}

func materializeMessage(
	w *lineWriter,
	indent string,
	level SyntaxLevel,
	cfg ASTConfig,
	name string,
	plan rawMessagePlan,
	isNested bool,
	forceExport bool,
	outerTypes []externalTypeRef,
	mandatoryCrossRefs []externalTypeRef,
) MessageSpec {
	vis := resolveVisibility(level, plan.visChoice, isNested, forceExport)
	spec := MessageSpec{
		Name:           name,
		Visibility:     vis,
		LeadingComment: plan.comments.leading,
	}
	w.emitCommentBlock(indent, plan.comments)
	w.emit(indent + vis.Keyword() + "message " + name + " {" + plan.comments.trailing)
	inner := indent + "  "

	localTypes := slices.Clone(outerTypes)

	for _, nep := range plan.nestedEnums {
		ne := materializeEnum(w, inner, level, "Nested"+nep.stem, nep, true, false)
		spec.NestedEnums = append(spec.NestedEnums, ne)
		localTypes = append(localTypes, externalTypeRef{
			fullName:     ne.Name,
			isEnum:       true,
			isClosedEnum: level == Proto2,
		})
	}

	for _, nmp := range plan.nestedMsgs {
		nm := materializeMessage(w, inner, level, cfg, "Sub"+nmp.stem, nmp, true, false, localTypes, nil)
		spec.NestedMessages = append(spec.NestedMessages, nm)
		localTypes = append(localTypes, externalTypeRef{
			fullName: nm.Name,
			isEnum:   false,
		})
	}

	highTag := int32(0)
	xrefOrd := 0
	for _, ext := range mandatoryCrossRefs {
		if !canUseTypeInField(level, ext, false) {
			continue
		}
		highTag = NextFieldTag(highTag, 1)
		fName := "xref_" + alphaOrdinal(xrefOrd)
		xrefOrd++
		lbl := defaultFieldLabel(level, 0)
		fs := FieldSpec{
			Name:     fName,
			TypeName: ext.fullName,
			Number:   highTag,
			Label:    lbl,
		}
		spec.Fields = append(spec.Fields, fs)
		w.emit(inner + formatRegularFieldLine(fs, ""))
	}

	for idx, fp := range plan.fields {
		highTag = NextFieldTag(highTag, fp.tagStep)
		fName := "field_" + fp.stem
		lbl := defaultFieldLabel(level, fp.labelChoice)
		tpName, isScalar, isClosedEnum := pickFieldType(level, fp, localTypes)
		optsText := buildFieldOptionsText(level, cfg, lbl, tpName, isScalar, isClosedEnum, fp.optChoice)
		fs := FieldSpec{
			Name:        fName,
			TypeName:    tpName,
			Number:      highTag,
			Label:       lbl,
			OptionsText: optsText,
		}
		spec.Fields = append(spec.Fields, fs)
		w.emit(inner + formatRegularFieldLine(fs, fp.trailing))
		if idx == 0 && len(plan.fields) > 1 {
			w.markFieldBoundaryAnchor(inner)
		}
	}

	oneofTag := max(int32(100), highTag+10)
	for _, op := range plan.oneofs {
		oo := OneofSpec{Name: "pick_" + op.stem}
		w.emit(inner + "oneof " + oo.Name + " {")
		ooInner := inner + "  "
		w.markAnchor(ooInner, DraftScopeOneof)
		for _, bf := range op.fields {
			oneofTag = NextFieldTag(oneofTag, bf.tagStep)
			highTag = oneofTag
			tpName, _, _ := pickFieldType(level, bf, localTypes)
			fs := FieldSpec{
				Name:     "branch_" + oo.Name + "_" + bf.stem,
				TypeName: tpName,
				Number:   oneofTag,
			}
			oo.Fields = append(oo.Fields, fs)
			w.emit(ooInner + fmt.Sprintf("%s %s = %d;", fs.TypeName, fs.Name, fs.Number))
		}
		w.emit(inner + "}")
		spec.Oneofs = append(spec.Oneofs, oo)
	}

	mapTag := max(int32(200), highTag+10)
	for _, mp := range plan.maps {
		mapTag = NextFieldTag(mapTag, mp.tagStep)
		highTag = mapTag
		valType := mp.valScalar
		if mp.useValRef && len(localTypes) > 0 {
			cand := localTypes[mp.refSlot%len(localTypes)]
			if canUseTypeInField(level, cand, false) {
				valType = cand.fullName
			}
		}
		ms := FieldSpec{
			Name:     "map_" + mp.stem,
			TypeName: fmt.Sprintf("map<%s, %s>", mp.keyType, valType),
			Number:   mapTag,
			IsMap:    true,
			MapKey:   mp.keyType,
			MapValue: valType,
		}
		spec.Maps = append(spec.Maps, ms)
		w.emit(inner + fmt.Sprintf("map<%s, %s> %s = %d;", mp.keyType, valType, ms.Name, ms.Number))
	}

	if level == Proto2 {
		grpTag := max(int32(250), highTag+10)
		for _, gp := range plan.groups {
			grpTag = NextFieldTag(grpTag, gp.tagStep)
			highTag = grpTag
			grpName := "Group" + gp.stem
			gs := FieldSpec{
				Name:     strings.ToLower(grpName),
				TypeName: grpName,
				Number:   grpTag,
				Label:    "optional",
				IsGroup:  true,
			}
			w.emit(inner + fmt.Sprintf("optional group %s = %d {", grpName, grpTag))
			gInner := inner + "  "
			innerTag := int32(0)
			for _, gf := range gp.fields {
				innerTag = NextFieldTag(innerTag, gf.tagStep)
				gfs := FieldSpec{
					Name:     "g_" + gf.stem,
					TypeName: gf.scalarType,
					Number:   innerTag,
					Label:    "optional",
				}
				gs.GroupFields = append(gs.GroupFields, gfs)
				w.emit(gInner + formatRegularFieldLine(gfs, ""))
			}
			w.emit(inner + "}")
			spec.Groups = append(spec.Groups, gs)
		}
	}

	w.markAnchor(inner, DraftScopeMessage)

	if plan.hasResRange {
		resStart := NextTagBand(max(int32(500), highTag+50), 10)
		if plan.resToMax {
			spec.ReservedRanges = append(spec.ReservedRanges, ReservedRangeSpec{Start: resStart, ToMax: true})
			w.emit(inner + fmt.Sprintf("reserved %d to max;", resStart))
		} else {
			resEnd := resStart + 10
			spec.ReservedRanges = append(spec.ReservedRanges, ReservedRangeSpec{Start: resStart, End: resEnd})
			w.emit(inner + fmt.Sprintf("reserved %d to %d;", resStart, resEnd))
			highTag = resEnd
		}
	}
	if plan.hasResNames {
		r1, r2 := "legacy_alpha", "legacy_beta"
		spec.ReservedNames = append(spec.ReservedNames, r1, r2)
		if level.IsEditions() {
			w.emit(inner + fmt.Sprintf("reserved %s, %s;", r1, r2))
		} else {
			w.emit(inner + fmt.Sprintf("reserved %q, %q;", r1, r2))
		}
	}

	if level != Proto3 && plan.hasExtRange {
		extStart := NextTagBand(max(int32(1000), highTag+100), 999)
		extEnd := extStart + 999
		spec.ExtensionRanges = append(spec.ExtensionRanges, ReservedRangeSpec{Start: extStart, End: extEnd})
		w.emit(inner + fmt.Sprintf("extensions %d to %d;", extStart, extEnd))
		if plan.hasNestedExt && !isNested {
			extLbl := ""
			if level == Proto2 {
				extLbl = "optional"
			}
			extField := FieldSpec{
				Name:     "nested_ext_" + plan.extFieldStem,
				TypeName: "int32",
				Number:   extStart + 500,
				Label:    extLbl,
			}
			spec.NestedExtends = append(spec.NestedExtends, ExtendSpec{
				Extendee: name,
				Fields:   []FieldSpec{extField},
			})
			w.emit(inner + "extend " + name + " {")
			w.emit(inner + "  " + formatRegularFieldLine(extField, ""))
			w.emit(inner + "}")
		}
	}

	w.emit(indent + "}")
	return spec
}

func materializeTopExtend(w *lineWriter, level SyntaxLevel, target string, baseTag int32, fields []rawFieldPlan) ExtendSpec {
	spec := ExtendSpec{Extendee: target}
	w.emit("extend " + target + " {")
	tag := baseTag
	for _, fp := range fields {
		tag = NextFieldTag(tag, fp.tagStep)
		lbl := ""
		if level == Proto2 {
			lbl = "optional"
		} else if fp.labelChoice == 1 {
			lbl = "repeated"
		}
		fs := FieldSpec{
			Name:     "ext_" + fp.stem,
			TypeName: fp.scalarType,
			Number:   tag,
			Label:    lbl,
		}
		spec.Fields = append(spec.Fields, fs)
		w.emit("  " + formatRegularFieldLine(fs, fp.trailing))
	}
	w.emit("}")
	return spec
}

func materializeService(w *lineWriter, name string, plan rawServicePlan, msgTypes []string) ServiceSpec {
	spec := ServiceSpec{
		Name:           name,
		LeadingComment: plan.comments.leading,
	}
	w.emitCommentBlock("", plan.comments)
	w.emit("service " + name + " {" + plan.comments.trailing)
	w.markAnchor("  ", DraftScopeService)
	for _, mp := range plan.methods {
		inType := msgTypes[mp.inSlot%len(msgTypes)]
		outType := msgTypes[mp.outSlot%len(msgTypes)]
		ms := MethodSpec{
			Name:            "Call" + mp.stem,
			InputType:       inType,
			OutputType:      outType,
			ClientStreaming: mp.clientStr,
			ServerStreaming: mp.serverStr,
			DeprecatedBody:  mp.deprecated,
		}
		spec.Methods = append(spec.Methods, ms)
		cStr, sStr := "", ""
		if ms.ClientStreaming {
			cStr = "stream "
		}
		if ms.ServerStreaming {
			sStr = "stream "
		}
		if ms.DeprecatedBody {
			w.emit(fmt.Sprintf("  rpc %s(%s%s) returns (%s%s) {", ms.Name, cStr, ms.InputType, sStr, ms.OutputType))
			w.emit("    option deprecated = true;")
			w.emit("  }")
		} else {
			w.emit(fmt.Sprintf("  rpc %s(%s%s) returns (%s%s);", ms.Name, cStr, ms.InputType, sStr, ms.OutputType))
		}
	}
	w.emit("}")
	return spec
}

func defaultFieldLabel(level SyntaxLevel, choice int) string {
	switch level {
	case Proto2:
		switch choice {
		case 1:
			return "repeated"
		case 2:
			return "required"
		default:
			return "optional"
		}
	case Proto3:
		switch choice {
		case 1:
			return "repeated"
		case 2:
			return "optional"
		default:
			return ""
		}
	default:
		if choice == 1 {
			return "repeated"
		}
		return ""
	}
}

func canUseTypeInField(level SyntaxLevel, ref externalTypeRef, forceImplicit bool) bool {
	if !ref.isEnum || !ref.isClosedEnum {
		return true
	}
	if level == Proto3 || forceImplicit {
		return false
	}
	return true
}

func pickFieldType(level SyntaxLevel, fp rawFieldPlan, avail []externalTypeRef) (typeName string, isScalar bool, isClosedEnum bool) {
	if fp.useTypeRef && len(avail) > 0 {
		cand := avail[fp.refSlot%len(avail)]
		if canUseTypeInField(level, cand, false) {
			return cand.fullName, false, cand.isClosedEnum
		}
	}
	return fp.scalarType, true, false
}

func buildFieldOptionsText(
	level SyntaxLevel,
	cfg ASTConfig,
	label string,
	typeName string,
	isScalar bool,
	isClosedEnum bool,
	choice int,
) string {
	if !cfg.AllowOptions || choice == 0 {
		return ""
	}
	switch choice {
	case 1:
		return "[deprecated = true]"
	case 2:
		if level == Proto2 && label == "optional" && isScalar {
			switch typeName {
			case "bool":
				return "[default = true]"
			case "string":
				return `[default = "ok"]`
			case "bytes":
				return `[default = "raw"]`
			default:
				return "[default = 7]"
			}
		}
		if level.IsEditions() && label == "" && isScalar {
			return "[features.field_presence = EXPLICIT]"
		}
		return ""
	case 3:
		if level.IsEditions() && label == "" && isScalar && !isClosedEnum {
			return "[features.field_presence = IMPLICIT]"
		}
		if !level.IsEditions() && label == "repeated" && isScalar && isPackableScalarName(typeName) {
			return "[packed = true]"
		}
		if level.IsEditions() && label == "repeated" && isScalar && isPackableScalarName(typeName) {
			return "[features.repeated_field_encoding = PACKED]"
		}
		return ""
	case 4:
		if cfg.AllowUninterpretedOptions {
			return "[(gen.field_opt) = 42, deprecated = false]"
		}
		return ""
	default:
		return ""
	}
}

func isPackableScalarName(tp string) bool {
	return tp != "string" && tp != "bytes"
}

func formatRegularFieldLine(fs FieldSpec, trailing string) string {
	prefix := ""
	if fs.Label != "" {
		prefix = fs.Label + " "
	}
	opts := ""
	if fs.OptionsText != "" {
		opts = " " + fs.OptionsText
	}
	return fmt.Sprintf("%s%s %s = %d%s;%s", prefix, fs.TypeName, fs.Name, fs.Number, opts, trailing)
}

func toUpperSnake(title string) string {
	var b strings.Builder
	b.Grow(len(title) + 4)
	for i := 0; i < len(title); i++ {
		c := title[i]
		if c >= 'A' && c <= 'Z' {
			if i > 0 {
				prev := title[i-1]
				if prev >= 'a' && prev <= 'z' || (prev >= '0' && prev <= '9') {
					b.WriteByte('_')
				}
			}
			b.WriteByte(c)
		} else if c >= 'a' && c <= 'z' {
			b.WriteByte(c - ('a' - 'A'))
		} else if c >= '0' && c <= '9' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// DAGConfig configures SchemaDAGGen.
type DAGConfig struct {
	MinFiles           int
	MaxFiles           int
	MaxImportsPerFile  int
	Syntax             SyntaxLevel
	AllowOptionImports bool
	AllowWeakImports   bool
	IncludeComments    bool
	AST                ASTConfig
}

// DefaultDAGConfig returns a topologically valid multi-file schema DAG
// configuration whose generated closures compile cleanly across all supported
// syntax and edition levels.
func DefaultDAGConfig() DAGConfig {
	astCfg := DefaultASTConfig()
	astCfg.MinMessages = 1
	astCfg.MaxMessages = 2
	astCfg.MaxEnums = 1
	astCfg.MaxDepth = 1
	astCfg.MaxNestedMessages = 1
	return DAGConfig{
		MinFiles:           1,
		MaxFiles:           4,
		MaxImportsPerFile:  3,
		AllowOptionImports: false,
		AllowWeakImports:   false,
		AST:                astCfg,
	}
}

// GeneratedDAG holds a topologically ordered multi-file .proto schema DAG.
type GeneratedDAG struct {
	// Files lists every generated file in dependency-before-importer order.
	Files []*GeneratedFile
	// ByPath indexes Files by virtual path.
	ByPath map[string]*GeneratedFile
	// EntryPaths lists the virtual paths of all files in topological order.
	EntryPaths []string
}

// SourceMap returns a virtual path -> raw .proto bytes map suitable for
// virtual source resolvers.
func (d *GeneratedDAG) SourceMap() map[string][]byte {
	if d == nil {
		return nil
	}
	m := make(map[string][]byte, len(d.Files))
	for _, f := range d.Files {
		m[f.Path] = []byte(f.Source)
	}
	return m
}

type rawDAGEdgePlan struct {
	targetRank int
	kindChoice int
}

type rawDAGNodePlan struct {
	filePlan rawFilePlan
	edges    []rawDAGEdgePlan
}

// SchemaDAGGen generates topologically valid multi-file .proto DAGs with
// cross-file `import`, `import public`, optional `import option` (Edition
// 2024+), optional `import weak`, and cross-file message and enum type
// references.
func SchemaDAGGen(cfg DAGConfig) *rapid.Generator[*GeneratedDAG] {
	minFiles := max(cfg.MinFiles, 1)
	maxFiles := max(cfg.MaxFiles, minFiles)
	maxImps := max(cfg.MaxImportsPerFile, 0)

	astCfg := cfg.AST
	if astCfg.MinMessages < 1 {
		astCfg.MinMessages = 1
	}
	if astCfg.MaxMessages < astCfg.MinMessages {
		astCfg.MaxMessages = astCfg.MinMessages
	}
	if cfg.Syntax != SyntaxUnspecified {
		astCfg.Syntax = cfg.Syntax
	}
	if cfg.IncludeComments {
		astCfg.IncludeComments = true
	}
	astCfg.ForceExportFirstTopMessage = true
	astCfg.AllowStandaloneImports = false

	maxTargetRank := max(maxFiles-1, 15)
	edgeGen := rapid.Custom(func(rt *rapid.T) rawDAGEdgePlan {
		return rawDAGEdgePlan{
			targetRank: rapid.IntRange(0, maxTargetRank).Draw(rt, "dag_target"),
			kindChoice: rapid.SampledFrom([]int{0, 1, 2, 3}).Draw(rt, "dag_edge_kind"),
		}
	})

	nodeGen := rapid.Custom(func(rt *rapid.T) rawDAGNodePlan {
		fp := rawFilePlanGen(astCfg).Draw(rt, "dag_file")
		var edges []rawDAGEdgePlan
		if maxImps > 0 {
			edges = rapid.SliceOfN(edgeGen, 0, maxImps).Draw(rt, "dag_edges")
		}
		return rawDAGNodePlan{
			filePlan: fp,
			edges:    edges,
		}
	})

	return rapid.Custom(func(rt *rapid.T) *GeneratedDAG {
		nodes := rapid.SliceOfN(nodeGen, minFiles, maxFiles).Draw(rt, "dag_nodes")
		files := make([]*GeneratedFile, 0, len(nodes))
		byPath := make(map[string]*GeneratedFile, len(nodes))
		entryPaths := make([]string, 0, len(nodes))
		publicExports := make([][]int, len(nodes))

		for idx, np := range nodes {
			path := "gen/file_" + strconv.Itoa(idx) + ".proto"
			fp := np.filePlan
			fp.pkg = "gen.p" + strconv.Itoa(idx)
			symPrefix := "F" + strconv.Itoa(idx)

			var imps []ImportSpec
			var crossRefs []externalTypeRef
			if idx > 0 {
				seenTargets := make(map[int]bool, len(np.edges))
				visibleTargets := make(map[int]bool, len(np.edges)*2)
				seenPublic := make(map[int]bool, idx)
				addPublic := func(depIdx int) {
					if !seenPublic[depIdx] {
						seenPublic[depIdx] = true
						publicExports[idx] = append(publicExports[idx], depIdx)
					}
				}
				for _, e := range np.edges {
					tIdx := e.targetRank % idx
					if seenTargets[tIdx] {
						continue
					}
					seenTargets[tIdx] = true
					kind := resolveImportKind(fp.syntax, e.kindChoice, cfg.AllowOptionImports, cfg.AllowWeakImports)
					imps = append(imps, ImportSpec{
						Path: files[tIdx].Path,
						Kind: kind,
					})
					if kind == ImportPublic {
						addPublic(tIdx)
						for _, pubIdx := range publicExports[tIdx] {
							addPublic(pubIdx)
						}
					}
					if kind == ImportNormal || kind == ImportPublic {
						visibleTargets[tIdx] = true
						for _, pubIdx := range publicExports[tIdx] {
							visibleTargets[pubIdx] = true
						}
					}
				}
				for tIdx := range idx {
					if !visibleTargets[tIdx] {
						continue
					}
					dep := files[tIdx]
					for _, dm := range dep.Messages {
						if dep.Syntax.SupportsVisibility() && dm.Visibility == VisibilityLocal {
							continue
						}
						if dep.Syntax.IsStrictVisibilityDefault() && dm.Visibility != VisibilityExport {
							continue
						}
						crossRefs = append(crossRefs, externalTypeRef{
							fullName: "." + dep.Package + "." + dm.Name,
							isEnum:   false,
						})
						break
					}
					for _, de := range dep.Enums {
						if dep.Syntax.SupportsVisibility() && de.Visibility == VisibilityLocal {
							continue
						}
						if dep.Syntax.IsStrictVisibilityDefault() && de.Visibility != VisibilityExport {
							continue
						}
						crossRefs = append(crossRefs, externalTypeRef{
							fullName:     "." + dep.Package + "." + de.Name,
							isEnum:       true,
							isClosedEnum: dep.Syntax == Proto2,
						})
						break
					}
				}
			}

			gf := materializeFileFromPlan(path, astCfg, fp, imps, crossRefs, symPrefix)
			files = append(files, gf)
			byPath[path] = gf
			entryPaths = append(entryPaths, path)
		}

		return &GeneratedDAG{
			Files:      files,
			ByPath:     byPath,
			EntryPaths: entryPaths,
		}
	})
}

// InjectedFault records one incomplete editor draft line spliced into a
// GeneratedFile by SpliceDraftFaults.
type InjectedFault struct {
	Scope      DraftScope
	Snippet    string
	ByteOffset int
	Line       int
}

// DraftFile pairs a clean GeneratedFile with a fault-injected BrokenSource and
// the exact coordinates of every spliced incomplete editor line.
type DraftFile struct {
	Clean        *GeneratedFile
	CleanSource  string
	BrokenSource string
	Faults       []InjectedFault
}

// DraftConfig configures SpliceDraftFaults.
type DraftConfig struct {
	MinFaults int
	MaxFaults int
	AST       ASTConfig
}

// DefaultDraftConfig returns a standard draft-fault generator configuration
// exercising top-level, message, oneof, enum, and service error recovery.
func DefaultDraftConfig() DraftConfig {
	astCfg := DefaultASTConfig()
	astCfg.AllowStandaloneImports = true
	astCfg.MaxImports = 3
	astCfg.MinMessages = 1
	astCfg.MaxMessages = 3
	astCfg.MinFieldsPerMessage = 2
	astCfg.MaxFieldsPerMessage = 3
	astCfg.MaxOneofs = 1
	astCfg.MaxEnums = 1
	astCfg.MaxServices = 1
	astCfg.MaxMethodsPerService = 2
	return DraftConfig{
		MinFaults: 1,
		MaxFaults: 4,
		AST:       astCfg,
	}
}

var topDraftSnippets = []string{
	"import",
	`import "unterminated`,
	"package",
	"package broken.",
	"option",
	"option java_package =",
	`option java_package = "esc\"`,
	"extend broken.",
	"message",
	"enum",
	"service",
}

var messageBeforeFieldDraftSnippets = []string{
	"string draft_field",
	"repeated int32 draft_rep",
	"map<string,",
	"int32 bad_opt = 99 [(",
	"reserved 10 to",
	"oneof",
}

var messageDraftSnippets = []string{
	"string draft_field",
	"repeated",
	"optional Qual.",
	"dep.v1.",
	"map<string,",
	"int32 bad_opt = 99 [(",
	"reserved",
	"reserved 10 to",
	"option",
	"option (draft) =",
	"option deprecated =",
	"oneof",
}

var oneofDraftSnippets = []string{
	"string oneof_draft",
	"int32 oneof_eq =",
	"option (bad_oneof =",
}

var enumDraftSnippets = []string{
	"DRAFT_VAL",
	"DRAFT_EQ =",
	"DRAFT_OPT = 99 [",
	"reserved",
	"option deprecated =",
}

var serviceDraftSnippets = []string{
	"rpc",
	"rpc Draft(",
	"rpc DraftStream(stream",
	"option (svc_draft) =",
}

type rawDraftFaultPlan struct {
	anchorSlot  int
	snippetSlot int
}

// SpliceDraftFaults generates a valid GeneratedFile and splices one or more
// realistic incomplete editor draft lines at valid scope boundaries, recording
// both the clean source and every injected fault's byte offset and 0-based line.
func SpliceDraftFaults(cfg DraftConfig) *rapid.Generator[*DraftFile] {
	minFaults := max(cfg.MinFaults, 1)
	maxFaults := max(cfg.MaxFaults, minFaults)
	fileGen := FileASTGen(cfg.AST)

	faultPlanGen := rapid.Custom(func(rt *rapid.T) rawDraftFaultPlan {
		return rawDraftFaultPlan{
			anchorSlot:  rapid.IntRange(0, 31).Draw(rt, "anchor_slot"),
			snippetSlot: rapid.IntRange(0, 31).Draw(rt, "snippet_slot"),
		}
	})

	return rapid.Custom(func(rt *rapid.T) *DraftFile {
		clean := fileGen.Draw(rt, "clean_file")
		plans := rapid.SliceOfN(faultPlanGen, minFaults, maxFaults).Draw(rt, "draft_faults")

		anchors := clean.anchors
		if len(anchors) == 0 {
			anchors = []draftAnchor{{afterLine: 0, indent: "", scope: DraftScopeTopLevel}}
		}

		type scheduledInsert struct {
			anchor  draftAnchor
			snippet string
		}
		byAfterLine := make(map[int][]scheduledInsert, len(plans))
		for _, p := range plans {
			anc := anchors[p.anchorSlot%len(anchors)]
			pool := draftPoolForAnchor(anc)
			snip := pool[p.snippetSlot%len(pool)]
			byAfterLine[anc.afterLine] = append(byAfterLine[anc.afterLine], scheduledInsert{
				anchor:  anc,
				snippet: snip,
			})
		}

		cleanLines := strings.Split(strings.TrimSuffix(clean.Source, "\n"), "\n")
		var b strings.Builder
		b.Grow(len(clean.Source) + len(plans)*32)
		var faults []InjectedFault
		curLine := 0

		for lineIdx, ln := range cleanLines {
			b.WriteString(ln)
			b.WriteByte('\n')
			curLine++
			for _, ins := range byAfterLine[lineIdx] {
				b.WriteString(ins.anchor.indent)
				offset := b.Len()
				b.WriteString(ins.snippet)
				b.WriteByte('\n')
				faults = append(faults, InjectedFault{
					Scope:      ins.anchor.scope,
					Snippet:    ins.snippet,
					ByteOffset: offset,
					Line:       curLine,
				})
				curLine++
			}
		}

		return &DraftFile{
			Clean:        clean,
			CleanSource:  clean.Source,
			BrokenSource: b.String(),
			Faults:       faults,
		}
	})
}

func draftPoolForAnchor(anc draftAnchor) []string {
	switch anc.scope {
	case DraftScopeMessage:
		if anc.beforeUnlabeledField {
			return messageBeforeFieldDraftSnippets
		}
		return messageDraftSnippets
	case DraftScopeOneof:
		return oneofDraftSnippets
	case DraftScopeEnum:
		return enumDraftSnippets
	case DraftScopeService:
		return serviceDraftSnippets
	default:
		return topDraftSnippets
	}
}
