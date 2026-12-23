package descriptor

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/cst"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/token"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

func cloneFeatureSet(fs *descriptorpb.FeatureSet) *descriptorpb.FeatureSet {
	if fs == nil {
		return nil
	}
	return proto.Clone(fs).(*descriptorpb.FeatureSet)
}

func cloneOptions[T interface {
	*M
	proto.Message
}, M any](opts T) T {
	if opts == nil {
		return nil
	}
	return proto.Clone(opts).(T)
}

// SourceMeta records optional CST span and node metadata attached to a
// materialized descriptor when compiled from .proto source.
type SourceMeta struct {
	Span     span.Span
	NameSpan span.Span
	Node     cst.Node
}

type (
	fileDescPragma      interface{ protoreflect.FileDescriptor }
	messageDescPragma   interface{ protoreflect.MessageDescriptor }
	fieldDescPragma     interface{ protoreflect.FieldDescriptor }
	oneofDescPragma     interface{ protoreflect.OneofDescriptor }
	enumDescPragma      interface{ protoreflect.EnumDescriptor }
	enumValueDescPragma interface {
		protoreflect.EnumValueDescriptor
	}
	serviceDescPragma interface{ protoreflect.ServiceDescriptor }
	methodDescPragma  interface{ protoreflect.MethodDescriptor }
)

// Set holds an immutable, topologically ordered graph of materialized *File
// descriptors together with isolated protoregistry.Files and *Types registries.
type Set struct {
	files         []*File
	byPath        map[string]*File
	allDescFiles  []protoreflect.FileDescriptor
	protoRegFiles []protoreflect.FileDescriptor
	allByPath     map[string]protoreflect.FileDescriptor
	protoReg      *protoregistry.Files
	extraByName   map[protoreflect.FullName]protoreflect.Descriptor
	types         *Types
}

// Files returns a fresh slice of the materialized *File descriptors in
// dependency-before-importer order.
func (s *Set) Files() []*File {
	if s == nil || len(s.files) == 0 {
		return nil
	}
	return slices.Clone(s.files)
}

// AllFiles returns a fresh slice of every non-placeholder FileDescriptor
// registered in s, including transitive and fallback dependency files resolved
// while constructing s, in deterministic registration order.
func (s *Set) AllFiles() []protoreflect.FileDescriptor {
	if s == nil || len(s.allDescFiles) == 0 {
		return nil
	}
	return slices.Clone(s.allDescFiles)
}

// FileByPath looks up a materialized *File in s by canonical virtual path.
func (s *Set) FileByPath(path string) (*File, bool) {
	if s == nil {
		return nil, false
	}
	f, ok := s.byPath[path]
	return f, ok
}

// ProtoRegistry returns a fresh isolated *protoregistry.Files populated with
// every file in s (and any fallback imports resolved while building s), ensuring
// caller registrations never mutate s.
func (s *Set) ProtoRegistry() *protoregistry.Files {
	reg := new(protoregistry.Files)
	if s == nil {
		return reg
	}
	for _, fd := range s.protoRegFiles {
		_ = reg.RegisterFile(fd)
	}
	return reg
}

// Types returns the isolated MessageSet-capable MessageTypeResolver and
// ExtensionTypeResolver for s.
func (s *Set) Types() *Types {
	if s == nil {
		return &Types{}
	}
	return s.types
}

// FindFileByPath satisfies FallbackResolver directly so a *Set can serve as a
// fallback dependency pool for downstream BuildFileDescriptorSet calls.
func (s *Set) FindFileByPath(path string) (protoreflect.FileDescriptor, error) {
	if s == nil {
		return nil, protoregistry.NotFound
	}
	if fd, ok := s.allByPath[path]; ok && fd != nil {
		return fd, nil
	}
	if s.protoReg == nil {
		return nil, protoregistry.NotFound
	}
	return s.protoReg.FindFileByPath(path)
}

// FindDescriptorByName looks up any registered descriptor in s (or its
// transitive fallback imports) by fully qualified name without cloning s's
// underlying file registry.
func (s *Set) FindDescriptorByName(name protoreflect.FullName) (protoreflect.Descriptor, error) {
	if s == nil {
		return nil, protoregistry.NotFound
	}
	if d, ok := s.extraByName[name]; ok && d != nil {
		return d, nil
	}
	if s.protoReg != nil {
		if d, err := s.protoReg.FindDescriptorByName(name); err == nil {
			return d, nil
		}
	}
	return nil, protoregistry.NotFound
}

// File is a canonical-pointer implementation of protoreflect.FileDescriptor.
type File struct {
	fileDescPragma

	path                   string
	pkg                    protoreflect.FullName
	ed                     edition.Edition
	syntax                 protoreflect.Syntax
	isPlaceholder          bool
	opts                   *descriptorpb.FileOptions
	resolvedFeatures       *descriptorpb.FeatureSet
	imports                fileImports
	optionImports          fileImports
	messages               messageDescriptors
	enums                  enumDescriptors
	extensions             extensionDescriptors
	services               serviceDescriptors
	hasSourceCodeInfo      bool
	locations              sourceLocations
	meta                   SourceMeta
	referencedSymbols      []protoreflect.FullName
	pass2OnlyFeaturesPaths [][]int32
	extResolver            protoregistry.ExtensionTypeResolver
}

func (f *File) ParentFile() protoreflect.FileDescriptor {
	if f == nil {
		return nil
	}
	return f
}
func (f *File) Parent() protoreflect.Descriptor { return nil }
func (f *File) Index() int                      { return 0 }
func (f *File) Syntax() protoreflect.Syntax {
	if f == nil {
		return 0
	}
	return f.syntax
}
func (f *File) Name() protoreflect.Name {
	if f == nil {
		return ""
	}
	return f.pkg.Name()
}
func (f *File) FullName() protoreflect.FullName {
	if f == nil {
		return ""
	}
	return f.pkg
}
func (f *File) IsPlaceholder() bool {
	if f == nil {
		return false
	}
	return f.isPlaceholder
}
func (f *File) Options() protoreflect.ProtoMessage {
	if f == nil {
		return (*descriptorpb.FileOptions)(nil)
	}
	return cloneOptions(f.opts)
}
func (f *File) Path() string {
	if f == nil {
		return ""
	}
	return f.path
}
func (f *File) Package() protoreflect.FullName {
	if f == nil {
		return ""
	}
	return f.pkg
}
func (f *File) Imports() protoreflect.FileImports {
	if f == nil {
		return &fileImports{}
	}
	return &f.imports
}
func (f *File) Enums() protoreflect.EnumDescriptors {
	if f == nil {
		return &enumDescriptors{}
	}
	return &f.enums
}
func (f *File) Messages() protoreflect.MessageDescriptors {
	if f == nil {
		return &messageDescriptors{}
	}
	return &f.messages
}
func (f *File) Extensions() protoreflect.ExtensionDescriptors {
	if f == nil {
		return &extensionDescriptors{}
	}
	return &f.extensions
}
func (f *File) Services() protoreflect.ServiceDescriptors {
	if f == nil {
		return &serviceDescriptors{}
	}
	return &f.services
}
func (f *File) SourceLocations() protoreflect.SourceLocations {
	if f == nil {
		return &sourceLocations{}
	}
	return &f.locations
}
func (f *File) ProtoType(protoreflect.FileDescriptor) {}
func (f *File) String() string                        { return fmt.Sprintf("FileDescriptor(%s)", f.Path()) }

// Edition returns the wire int32 value of the file's effective Edition,
// satisfying google.golang.org/protobuf's duck-typed FileDescriptor contract.
func (f *File) Edition() int32 {
	if f == nil {
		return 0
	}
	return int32(f.ed)
}

// EditionValue returns the typed edition.Edition of f.
func (f *File) EditionValue() edition.Edition {
	if f == nil {
		return edition.Unknown
	}
	return f.ed
}

// OptionImports returns the list of Edition 2024+ `import option` dependencies,
// satisfying google.golang.org/protobuf's duck-typed FileDescriptor contract.
func (f *File) OptionImports() protoreflect.FileImports {
	if f == nil {
		return &fileImports{}
	}
	return &f.optionImports
}

// ResolvedFeatures returns a defensive copy of the effective merged FeatureSet for f.
func (f *File) ResolvedFeatures() *descriptorpb.FeatureSet {
	if f == nil {
		return nil
	}
	return cloneFeatureSet(f.resolvedFeatures)
}

// Meta returns the CST span metadata recorded for f (zero value when built from .binpb).
func (f *File) Meta() SourceMeta {
	if f == nil {
		return SourceMeta{}
	}
	return f.meta
}

// ReferencedSymbols returns a copy of the fully qualified symbols referenced by f.
func (f *File) ReferencedSymbols() []protoreflect.FullName {
	if f == nil || len(f.referencedSymbols) == 0 {
		return nil
	}
	return slices.Clone(f.referencedSymbols)
}

// Pass2OnlyFeaturesPaths returns defensive copies of any FileDescriptorProto
// `*Options` paths on f whose `Features` submessage was populated exclusively
// during Pass-2 parenthesized option evaluation and therefore excluded from
// Pass-1 `FeatureSet` resolution.
func (f *File) Pass2OnlyFeaturesPaths() [][]int32 {
	if f == nil || len(f.pass2OnlyFeaturesPaths) == 0 {
		return nil
	}
	out := make([][]int32, len(f.pass2OnlyFeaturesPaths))
	for i, p := range f.pass2OnlyFeaturesPaths {
		out[i] = slices.Clone(p)
	}
	return out
}

// ToSourceProto serializes f into a lossless source-retention FileDescriptorProto.
func (f *File) ToSourceProto() *descriptorpb.FileDescriptorProto {
	return ToFileDescriptorProto(f)
}

// ToRuntimeProto serializes f into a runtime-retention FileDescriptorProto with
// all RETENTION_SOURCE options and their SourceCodeInfo paths stripped.
func (f *File) ToRuntimeProto() *descriptorpb.FileDescriptorProto {
	if f == nil {
		return nil
	}
	return StripSourceRetention(ToFileDescriptorProto(f), f.extResolver)
}

// Message is a canonical-pointer implementation of protoreflect.MessageDescriptor.
type Message struct {
	messageDescPragma

	file             *File
	parent           protoreflect.Descriptor
	index            int
	name             protoreflect.Name
	fullName         protoreflect.FullName
	sourcePath       protoreflect.SourcePath
	opts             *descriptorpb.MessageOptions
	resolvedFeatures *descriptorpb.FeatureSet
	visibility       descriptorpb.SymbolVisibility
	effectiveVis     descriptorpb.SymbolVisibility
	isMapEntry       bool
	isMessageSet     bool

	fields          fieldDescriptors
	oneofs          oneofDescriptors
	reservedNames   namesList
	reservedRanges  fieldRanges
	requiredNumbers fieldNumbers
	extRanges       fieldRanges
	extRangeOpts    []*descriptorpb.ExtensionRangeOptions
	extRangeFeats   []*descriptorpb.FeatureSet
	extRangeMetas   []SourceMeta
	enums           enumDescriptors
	messages        messageDescriptors
	extensions      extensionDescriptors
	meta            SourceMeta
}

func (m *Message) ParentFile() protoreflect.FileDescriptor       { return m.file }
func (m *Message) Parent() protoreflect.Descriptor               { return m.parent }
func (m *Message) Index() int                                    { return m.index }
func (m *Message) Syntax() protoreflect.Syntax                   { return m.file.syntax }
func (m *Message) Name() protoreflect.Name                       { return m.name }
func (m *Message) FullName() protoreflect.FullName               { return m.fullName }
func (m *Message) IsPlaceholder() bool                           { return false }
func (m *Message) Options() protoreflect.ProtoMessage            { return cloneOptions(m.opts) }
func (m *Message) IsMapEntry() bool                              { return m.isMapEntry }
func (m *Message) Fields() protoreflect.FieldDescriptors         { return &m.fields }
func (m *Message) Oneofs() protoreflect.OneofDescriptors         { return &m.oneofs }
func (m *Message) ReservedNames() protoreflect.Names             { return &m.reservedNames }
func (m *Message) ReservedRanges() protoreflect.FieldRanges      { return &m.reservedRanges }
func (m *Message) RequiredNumbers() protoreflect.FieldNumbers    { return &m.requiredNumbers }
func (m *Message) ExtensionRanges() protoreflect.FieldRanges     { return &m.extRanges }
func (m *Message) Enums() protoreflect.EnumDescriptors           { return &m.enums }
func (m *Message) Messages() protoreflect.MessageDescriptors     { return &m.messages }
func (m *Message) Extensions() protoreflect.ExtensionDescriptors { return &m.extensions }
func (m *Message) ProtoType(protoreflect.MessageDescriptor)      {}
func (m *Message) String() string                                { return fmt.Sprintf("MessageDescriptor(%s)", m.fullName) }

func (m *Message) ExtensionRangeOptions(i int) protoreflect.ProtoMessage {
	if m == nil || i < 0 || i >= len(m.extRangeOpts) {
		return (*descriptorpb.ExtensionRangeOptions)(nil)
	}
	return cloneOptions(m.extRangeOpts[i])
}

// Visibility returns the explicit SymbolVisibility wire int32 value (0 when unset),
// satisfying google.golang.org/protobuf's duck-typed MessageDescriptor contract.
func (m *Message) Visibility() int32 { return int32(m.visibility) }

// SymbolVisibility returns the explicitly authored SymbolVisibility modifier on m.
func (m *Message) SymbolVisibility() descriptorpb.SymbolVisibility { return m.visibility }

// EffectiveVisibility returns the resolved SymbolVisibility of m after applying
// default_symbol_visibility.
func (m *Message) EffectiveVisibility() descriptorpb.SymbolVisibility { return m.effectiveVis }

// IsMessageSet reports whether m uses legacy MessageSet wire framing, satisfying
// google.golang.org/protobuf's duck-typed MessageDescriptor contract.
func (m *Message) IsMessageSet() bool { return m.isMessageSet }

// ResolvedFeatures returns a defensive copy of the effective merged FeatureSet for m.
func (m *Message) ResolvedFeatures() *descriptorpb.FeatureSet {
	if m == nil {
		return nil
	}
	return cloneFeatureSet(m.resolvedFeatures)
}

// ExtensionRangeResolvedFeatures returns a defensive copy of the effective merged
// FeatureSet for the ith ExtensionRange on m, or nil if i is out of bounds.
func (m *Message) ExtensionRangeResolvedFeatures(i int) *descriptorpb.FeatureSet {
	if m == nil || i < 0 || i >= len(m.extRangeFeats) {
		return nil
	}
	return cloneFeatureSet(m.extRangeFeats[i])
}

// ExtensionRangeMeta returns the CST span metadata for the ith ExtensionRange on m.
func (m *Message) ExtensionRangeMeta(i int) SourceMeta {
	if m == nil || i < 0 || i >= len(m.extRangeMetas) {
		return SourceMeta{}
	}
	return m.extRangeMetas[i]
}

// Meta returns the CST span metadata recorded for m.
func (m *Message) Meta() SourceMeta { return m.meta }

// Field is a canonical-pointer implementation of protoreflect.FieldDescriptor
// (used for both regular message fields and `extend` extension fields).
type Field struct {
	fieldDescPragma

	file             *File
	parent           protoreflect.Descriptor
	index            int
	name             protoreflect.Name
	fullName         protoreflect.FullName
	sourcePath       protoreflect.SourcePath
	opts             *descriptorpb.FieldOptions
	resolvedFeatures *descriptorpb.FeatureSet

	number           protoreflect.FieldNumber
	cardinality      protoreflect.Cardinality
	kind             protoreflect.Kind
	hasJSONName      bool
	jsonName         string
	protoJSONName    string
	textName         string
	hasPresence      bool
	isExtension      bool
	isProto3Optional bool
	isPacked         bool
	isLazy           bool
	enforceUTF8      bool

	hasDefault      bool
	defaultVal      protoreflect.Value
	defaultBytes    []byte
	defaultEnumVal  protoreflect.EnumValueDescriptor
	containingOneof *Oneof
	containingMsg   protoreflect.MessageDescriptor
	msgDesc         protoreflect.MessageDescriptor
	enumDesc        protoreflect.EnumDescriptor
	meta            SourceMeta
}

func (f *Field) ParentFile() protoreflect.FileDescriptor { return f.file }
func (f *Field) Parent() protoreflect.Descriptor         { return f.parent }
func (f *Field) Index() int                              { return f.index }
func (f *Field) Syntax() protoreflect.Syntax             { return f.file.syntax }
func (f *Field) Name() protoreflect.Name                 { return f.name }
func (f *Field) FullName() protoreflect.FullName         { return f.fullName }
func (f *Field) IsPlaceholder() bool                     { return false }
func (f *Field) Options() protoreflect.ProtoMessage      { return cloneOptions(f.opts) }
func (f *Field) Number() protoreflect.FieldNumber        { return f.number }
func (f *Field) Cardinality() protoreflect.Cardinality   { return f.cardinality }
func (f *Field) Kind() protoreflect.Kind                 { return f.kind }
func (f *Field) HasJSONName() bool                       { return f.hasJSONName }
func (f *Field) JSONName() string                        { return f.jsonName }
func (f *Field) TextName() string                        { return f.textName }
func (f *Field) HasPresence() bool                       { return f.hasPresence }
func (f *Field) IsExtension() bool                       { return f.isExtension }
func (f *Field) IsWeak() bool                            { return false }
func (f *Field) IsPacked() bool                          { return f.isPacked }
func (f *Field) IsList() bool                            { return f.cardinality == protoreflect.Repeated && !f.IsMap() }
func (f *Field) IsMap() bool {
	if f.isExtension || f.cardinality != protoreflect.Repeated || f.kind != protoreflect.MessageKind || f.msgDesc == nil || !f.msgDesc.IsMapEntry() {
		return false
	}
	flds := f.msgDesc.Fields()
	kf, vf := flds.ByNumber(1), flds.ByNumber(2)
	return kf != nil && vf != nil &&
		kf.Cardinality() != protoreflect.Repeated &&
		vf.Cardinality() != protoreflect.Repeated &&
		IsValidMapKeyKind(kf.Kind()) &&
		vf.Kind() != protoreflect.GroupKind
}

// IsValidMapKeyKind reports whether k is one of the 12 protobuf scalar kinds
// permitted as a map entry key (all integer kinds, bool, and string).
func IsValidMapKeyKind(k protoreflect.Kind) bool {
	switch k {
	case protoreflect.BoolKind,
		protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind,
		protoreflect.Uint32Kind, protoreflect.Fixed32Kind,
		protoreflect.Uint64Kind, protoreflect.Fixed64Kind,
		protoreflect.StringKind:
		return true
	default:
		return false
	}
}
func (f *Field) HasDefault() bool                                   { return f.hasDefault }
func (f *Field) DefaultEnumValue() protoreflect.EnumValueDescriptor { return f.defaultEnumVal }
func (f *Field) ContainingMessage() protoreflect.MessageDescriptor  { return f.containingMsg }
func (f *Field) Enum() protoreflect.EnumDescriptor                  { return f.enumDesc }
func (f *Field) Message() protoreflect.MessageDescriptor            { return f.msgDesc }
func (f *Field) ProtoType(protoreflect.FieldDescriptor)             {}
func (f *Field) String() string                                     { return fmt.Sprintf("FieldDescriptor(%s)", f.fullName) }

func (f *Field) ContainingOneof() protoreflect.OneofDescriptor {
	if f.containingOneof == nil {
		return nil
	}
	return f.containingOneof
}

func (f *Field) HasOptionalKeyword() bool {
	if f.file.syntax == protoreflect.Proto2 {
		if f.isExtension {
			return f.cardinality == protoreflect.Optional
		}
		return f.cardinality == protoreflect.Optional && f.containingOneof == nil
	}
	return f.isProto3Optional
}

func (f *Field) MapKey() protoreflect.FieldDescriptor {
	if !f.IsMap() {
		return nil
	}
	return f.msgDesc.Fields().ByNumber(1)
}

func (f *Field) MapValue() protoreflect.FieldDescriptor {
	if !f.IsMap() {
		return nil
	}
	return f.msgDesc.Fields().ByNumber(2)
}

func (f *Field) Default() protoreflect.Value {
	if f.kind == protoreflect.BytesKind && f.hasDefault {
		return protoreflect.ValueOfBytes(bytes.Clone(f.defaultBytes))
	}
	return f.defaultVal
}

// IsMapEntry reports whether f is a key/value field inside a synthetic MapEntry message.
func (f *Field) IsMapEntry() bool {
	if f.isExtension {
		return false
	}
	md, ok := f.parent.(protoreflect.MessageDescriptor)
	return ok && md.IsMapEntry()
}

// IsLazy reports whether lazy or unverified_lazy is enabled on f, satisfying
// google.golang.org/protobuf's duck-typed FieldDescriptor contract.
func (f *Field) IsLazy() bool { return f.isLazy }

// EnforceUTF8 reports whether strict UTF-8 wire validation applies to f,
// satisfying google.golang.org/protobuf's duck-typed FieldDescriptor contract.
func (f *Field) EnforceUTF8() bool { return f.enforceUTF8 }

// RawDefaultValue returns the canonical descriptor default_value string when HasDefault is true.
func (f *Field) RawDefaultValue() string {
	if !f.hasDefault {
		return ""
	}
	return FormatDefaultValue(f.Default(), f.defaultEnumVal, f.kind)
}

// ResolvedFeatures returns a defensive copy of the effective merged FeatureSet for f.
func (f *Field) ResolvedFeatures() *descriptorpb.FeatureSet {
	if f == nil {
		return nil
	}
	return cloneFeatureSet(f.resolvedFeatures)
}

// Meta returns the CST span metadata recorded for f.
func (f *Field) Meta() SourceMeta { return f.meta }

// Oneof is a canonical-pointer implementation of protoreflect.OneofDescriptor.
type Oneof struct {
	oneofDescPragma

	file             *File
	parent           *Message
	index            int
	name             protoreflect.Name
	fullName         protoreflect.FullName
	sourcePath       protoreflect.SourcePath
	opts             *descriptorpb.OneofOptions
	resolvedFeatures *descriptorpb.FeatureSet
	isSynthetic      bool
	fields           fieldDescriptors
	meta             SourceMeta
}

func (o *Oneof) ParentFile() protoreflect.FileDescriptor { return o.file }
func (o *Oneof) Parent() protoreflect.Descriptor         { return o.parent }
func (o *Oneof) Index() int                              { return o.index }
func (o *Oneof) Syntax() protoreflect.Syntax             { return o.file.syntax }
func (o *Oneof) Name() protoreflect.Name                 { return o.name }
func (o *Oneof) FullName() protoreflect.FullName         { return o.fullName }
func (o *Oneof) IsPlaceholder() bool                     { return false }
func (o *Oneof) Options() protoreflect.ProtoMessage      { return cloneOptions(o.opts) }
func (o *Oneof) IsSynthetic() bool                       { return o.isSynthetic }
func (o *Oneof) Fields() protoreflect.FieldDescriptors   { return &o.fields }
func (o *Oneof) ProtoType(protoreflect.OneofDescriptor)  {}
func (o *Oneof) String() string                          { return fmt.Sprintf("OneofDescriptor(%s)", o.fullName) }

// ResolvedFeatures returns a defensive copy of the effective merged FeatureSet for o.
func (o *Oneof) ResolvedFeatures() *descriptorpb.FeatureSet {
	if o == nil {
		return nil
	}
	return cloneFeatureSet(o.resolvedFeatures)
}

// Meta returns the CST span metadata recorded for o.
func (o *Oneof) Meta() SourceMeta { return o.meta }

// Enum is a canonical-pointer implementation of protoreflect.EnumDescriptor.
type Enum struct {
	enumDescPragma

	file             *File
	parent           protoreflect.Descriptor
	index            int
	name             protoreflect.Name
	fullName         protoreflect.FullName
	sourcePath       protoreflect.SourcePath
	opts             *descriptorpb.EnumOptions
	resolvedFeatures *descriptorpb.FeatureSet
	visibility       descriptorpb.SymbolVisibility
	effectiveVis     descriptorpb.SymbolVisibility
	isClosed         bool
	values           enumValueDescriptors
	reservedNames    namesList
	reservedRanges   enumRanges
	meta             SourceMeta
}

func (e *Enum) ParentFile() protoreflect.FileDescriptor   { return e.file }
func (e *Enum) Parent() protoreflect.Descriptor           { return e.parent }
func (e *Enum) Index() int                                { return e.index }
func (e *Enum) Syntax() protoreflect.Syntax               { return e.file.syntax }
func (e *Enum) Name() protoreflect.Name                   { return e.name }
func (e *Enum) FullName() protoreflect.FullName           { return e.fullName }
func (e *Enum) IsPlaceholder() bool                       { return false }
func (e *Enum) Options() protoreflect.ProtoMessage        { return cloneOptions(e.opts) }
func (e *Enum) Values() protoreflect.EnumValueDescriptors { return &e.values }
func (e *Enum) ReservedNames() protoreflect.Names         { return &e.reservedNames }
func (e *Enum) ReservedRanges() protoreflect.EnumRanges   { return &e.reservedRanges }
func (e *Enum) IsClosed() bool                            { return e.isClosed }
func (e *Enum) ProtoType(protoreflect.EnumDescriptor)     {}
func (e *Enum) String() string                            { return fmt.Sprintf("EnumDescriptor(%s)", e.fullName) }

// Visibility returns the explicit SymbolVisibility wire int32 value (0 when unset),
// satisfying google.golang.org/protobuf's duck-typed EnumDescriptor contract.
func (e *Enum) Visibility() int32 { return int32(e.visibility) }

// SymbolVisibility returns the explicitly authored SymbolVisibility modifier on e.
func (e *Enum) SymbolVisibility() descriptorpb.SymbolVisibility { return e.visibility }

// EffectiveVisibility returns the resolved SymbolVisibility of e after applying
// default_symbol_visibility.
func (e *Enum) EffectiveVisibility() descriptorpb.SymbolVisibility { return e.effectiveVis }

// ResolvedFeatures returns a defensive copy of the effective merged FeatureSet for e.
func (e *Enum) ResolvedFeatures() *descriptorpb.FeatureSet {
	if e == nil {
		return nil
	}
	return cloneFeatureSet(e.resolvedFeatures)
}

// Meta returns the CST span metadata recorded for e.
func (e *Enum) Meta() SourceMeta { return e.meta }

// EnumValue is a canonical-pointer implementation of protoreflect.EnumValueDescriptor.
type EnumValue struct {
	enumValueDescPragma

	file             *File
	parent           *Enum
	index            int
	name             protoreflect.Name
	fullName         protoreflect.FullName
	sourcePath       protoreflect.SourcePath
	number           protoreflect.EnumNumber
	opts             *descriptorpb.EnumValueOptions
	resolvedFeatures *descriptorpb.FeatureSet
	meta             SourceMeta
}

func (v *EnumValue) ParentFile() protoreflect.FileDescriptor    { return v.file }
func (v *EnumValue) Parent() protoreflect.Descriptor            { return v.parent }
func (v *EnumValue) Index() int                                 { return v.index }
func (v *EnumValue) Syntax() protoreflect.Syntax                { return v.file.syntax }
func (v *EnumValue) Name() protoreflect.Name                    { return v.name }
func (v *EnumValue) FullName() protoreflect.FullName            { return v.fullName }
func (v *EnumValue) IsPlaceholder() bool                        { return false }
func (v *EnumValue) Options() protoreflect.ProtoMessage         { return cloneOptions(v.opts) }
func (v *EnumValue) Number() protoreflect.EnumNumber            { return v.number }
func (v *EnumValue) ProtoType(protoreflect.EnumValueDescriptor) {}
func (v *EnumValue) String() string                             { return fmt.Sprintf("EnumValueDescriptor(%s)", v.fullName) }

// ResolvedFeatures returns a defensive copy of the effective merged FeatureSet for v.
func (v *EnumValue) ResolvedFeatures() *descriptorpb.FeatureSet {
	if v == nil {
		return nil
	}
	return cloneFeatureSet(v.resolvedFeatures)
}

// Meta returns the CST span metadata recorded for v.
func (v *EnumValue) Meta() SourceMeta { return v.meta }

// Service is a canonical-pointer implementation of protoreflect.ServiceDescriptor.
type Service struct {
	serviceDescPragma

	file             *File
	index            int
	name             protoreflect.Name
	fullName         protoreflect.FullName
	sourcePath       protoreflect.SourcePath
	opts             *descriptorpb.ServiceOptions
	resolvedFeatures *descriptorpb.FeatureSet
	methods          methodDescriptors
	meta             SourceMeta
}

func (s *Service) ParentFile() protoreflect.FileDescriptor  { return s.file }
func (s *Service) Parent() protoreflect.Descriptor          { return s.file }
func (s *Service) Index() int                               { return s.index }
func (s *Service) Syntax() protoreflect.Syntax              { return s.file.syntax }
func (s *Service) Name() protoreflect.Name                  { return s.name }
func (s *Service) FullName() protoreflect.FullName          { return s.fullName }
func (s *Service) IsPlaceholder() bool                      { return false }
func (s *Service) Options() protoreflect.ProtoMessage       { return cloneOptions(s.opts) }
func (s *Service) Methods() protoreflect.MethodDescriptors  { return &s.methods }
func (s *Service) ProtoType(protoreflect.ServiceDescriptor) {}
func (s *Service) String() string                           { return fmt.Sprintf("ServiceDescriptor(%s)", s.fullName) }

// ResolvedFeatures returns a defensive copy of the effective merged FeatureSet for s.
func (s *Service) ResolvedFeatures() *descriptorpb.FeatureSet {
	if s == nil {
		return nil
	}
	return cloneFeatureSet(s.resolvedFeatures)
}

// Meta returns the CST span metadata recorded for s.
func (s *Service) Meta() SourceMeta { return s.meta }

// Method is a canonical-pointer implementation of protoreflect.MethodDescriptor.
type Method struct {
	methodDescPragma

	file              *File
	parent            *Service
	index             int
	name              protoreflect.Name
	fullName          protoreflect.FullName
	sourcePath        protoreflect.SourcePath
	opts              *descriptorpb.MethodOptions
	resolvedFeatures  *descriptorpb.FeatureSet
	input             protoreflect.MessageDescriptor
	output            protoreflect.MessageDescriptor
	isStreamingClient bool
	isStreamingServer bool
	meta              SourceMeta
}

func (m *Method) ParentFile() protoreflect.FileDescriptor { return m.file }
func (m *Method) Parent() protoreflect.Descriptor         { return m.parent }
func (m *Method) Index() int                              { return m.index }
func (m *Method) Syntax() protoreflect.Syntax             { return m.file.syntax }
func (m *Method) Name() protoreflect.Name                 { return m.name }
func (m *Method) FullName() protoreflect.FullName         { return m.fullName }
func (m *Method) IsPlaceholder() bool                     { return false }
func (m *Method) Options() protoreflect.ProtoMessage      { return cloneOptions(m.opts) }
func (m *Method) Input() protoreflect.MessageDescriptor   { return m.input }
func (m *Method) Output() protoreflect.MessageDescriptor  { return m.output }
func (m *Method) IsStreamingClient() bool                 { return m.isStreamingClient }
func (m *Method) IsStreamingServer() bool                 { return m.isStreamingServer }
func (m *Method) ProtoType(protoreflect.MethodDescriptor) {}
func (m *Method) String() string                          { return fmt.Sprintf("MethodDescriptor(%s)", m.fullName) }

// ResolvedFeatures returns a defensive copy of the effective merged FeatureSet for m.
func (m *Method) ResolvedFeatures() *descriptorpb.FeatureSet {
	if m == nil {
		return nil
	}
	return cloneFeatureSet(m.resolvedFeatures)
}

// Meta returns the CST span metadata recorded for m.
func (m *Method) Meta() SourceMeta { return m.meta }

func unwrapFileDescriptor(fd protoreflect.FileDescriptor) protoreflect.FileDescriptor {
	for fi, ok := fd.(protoreflect.FileImport); ok; fi, ok = fd.(protoreflect.FileImport) {
		fd = fi.FileDescriptor
	}
	if f, ok := fd.(*File); ok && f == nil {
		return nil
	}
	return fd
}

func unwrapResolvedFileDescriptor(fd protoreflect.FileDescriptor, wantPath string) protoreflect.FileDescriptor {
	if wantPath == "" {
		return nil
	}
	fd = unwrapFileDescriptor(fd)
	if fd == nil || fd.IsPlaceholder() || fd.Path() != wantPath {
		return nil
	}
	return fd
}

func isComparableValue(rv reflect.Value) bool {
	if !rv.IsValid() {
		return true
	}
	switch rv.Kind() {
	case reflect.Interface:
		return isComparableValue(rv.Elem())
	case reflect.Struct:
		for i := range rv.NumField() {
			if !isComparableValue(rv.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Array:
		if !rv.Type().Comparable() {
			return false
		}
		for i := range rv.Len() {
			if !isComparableValue(rv.Index(i)) {
				return false
			}
		}
		return true
	default:
		return rv.Type().Comparable()
	}
}

func sameFileDescriptor(a, b protoreflect.FileDescriptor) bool {
	a = unwrapFileDescriptor(a)
	b = unwrapFileDescriptor(b)
	if !isComparableValue(reflect.ValueOf(a)) {
		return false
	}
	return a == b
}

func unwrapExtensionDescriptor(xd protoreflect.ExtensionDescriptor) protoreflect.ExtensionDescriptor {
	for etd, ok := xd.(protoreflect.ExtensionTypeDescriptor); ok; etd, ok = xd.(protoreflect.ExtensionTypeDescriptor) {
		xd = etd.Descriptor()
	}
	if f, ok := xd.(*Field); ok && f == nil {
		return nil
	}
	return xd
}

// SameExtensionDescriptor reports whether a and b identify the same underlying
// ExtensionDescriptor after unwrapping any ExtensionTypeDescriptor layers and
// normalizing nil *Field pointers, returning false without panicking on
// uncomparable implementations.
func SameExtensionDescriptor(a, b protoreflect.ExtensionDescriptor) bool {
	a = unwrapExtensionDescriptor(a)
	b = unwrapExtensionDescriptor(b)
	if !isComparableValue(reflect.ValueOf(a)) {
		return false
	}
	return a == b
}

// OptionImports returns the Edition 2024+ `import option` FileImports declared
// on fd (supporting both *File and external duck-typed FileDescriptors), or an
// empty FileImports list when fd is nil or declares none.
func OptionImports(fd protoreflect.FileDescriptor) protoreflect.FileImports {
	if hasOpt, ok := unwrapFileDescriptor(fd).(interface {
		OptionImports() protoreflect.FileImports
	}); ok {
		if imps := hasOpt.OptionImports(); imps != nil {
			return imps
		}
	}
	return &fileImports{}
}

type closureDFS struct {
	publicOnly bool
	postOrder  bool
	lookup     func(path string) (protoreflect.FileDescriptor, bool)
	seen       map[string]bool
	out        []protoreflect.FileDescriptor
}

func (c *closureDFS) visit(fd protoreflect.FileDescriptor) {
	fd = unwrapFileDescriptor(fd)
	if fd == nil {
		return
	}
	p := fd.Path()
	if p == "" {
		return
	}
	if c.seen[p] {
		return
	}
	if c.lookup != nil {
		if resolved, ok := c.lookup(p); ok {
			if target := unwrapResolvedFileDescriptor(resolved, p); target != nil {
				fd = target
			}
		}
	}
	if fd.IsPlaceholder() {
		return
	}
	c.seen[p] = true
	if !c.postOrder {
		c.out = append(c.out, fd)
	}
	for i, imps := 0, fd.Imports(); i < imps.Len(); i++ {
		imp := imps.Get(i)
		if c.publicOnly && !imp.IsPublic {
			continue
		}
		c.visit(imp.FileDescriptor)
	}
	if !c.publicOnly {
		for i, oimps := 0, OptionImports(fd); i < oimps.Len(); i++ {
			c.visit(oimps.Get(i).FileDescriptor)
		}
	}
	if c.postOrder {
		c.out = append(c.out, fd)
	}
}

// TopologicalClosure traverses entries in deterministic post-order across both
// regular Imports() and Edition 2024+ OptionImports(), resolving overridden or
// placeholder paths via lookup when non-nil and returning each non-placeholder
// FileDescriptor once with dependencies strictly preceding importers.
func TopologicalClosure(
	entries []protoreflect.FileDescriptor,
	lookup func(path string) (protoreflect.FileDescriptor, bool),
) []protoreflect.FileDescriptor {
	if len(entries) == 0 {
		return nil
	}
	dfs := closureDFS{
		postOrder: true,
		lookup:    lookup,
		seen:      make(map[string]bool, len(entries)*2),
		out:       make([]protoreflect.FileDescriptor, 0, len(entries)*2),
	}
	for _, entry := range entries {
		dfs.visit(entry)
	}
	return dfs.out
}

// EditionOf returns the effective edition.Edition of elem's enclosing file
// (handling Proto2, Proto3, and Editions FileDescriptors).
func EditionOf(elem protoreflect.Descriptor) edition.Edition {
	if elem == nil {
		return edition.Unknown
	}
	pf := unwrapFileDescriptor(elem.ParentFile())
	if pf == nil {
		return edition.Unknown
	}
	if f, ok := pf.(*File); ok {
		return f.EditionValue()
	}
	switch pf.Syntax() {
	case protoreflect.Proto2:
		return edition.Proto2
	case protoreflect.Proto3:
		return edition.Proto3
	case protoreflect.Editions:
		if edIface, ok := pf.(interface{ Edition() int32 }); ok {
			return edition.FromProto(descriptorpb.Edition(edIface.Edition()))
		}
	}
	return edition.Unknown
}

func authoredFeaturesOf(d protoreflect.Descriptor) *descriptorpb.FeatureSet {
	if d == nil {
		return nil
	}
	opts := d.Options()
	if opts == nil {
		return nil
	}
	if hasFeat, ok := opts.(interface {
		GetFeatures() *descriptorpb.FeatureSet
	}); ok {
		return hasFeat.GetFeatures()
	}
	om := opts.ProtoReflect()
	if ff := om.Descriptor().Fields().ByName("features"); ff != nil && om.Has(ff) {
		if fs, ok := om.Get(ff).Message().Interface().(*descriptorpb.FeatureSet); ok {
			return fs
		}
	}
	return nil
}

func fieldFeatureSynthesisProto(fld protoreflect.FieldDescriptor) *descriptorpb.FieldDescriptorProto {
	fopts, _ := fld.Options().(*descriptorpb.FieldOptions)
	return &descriptorpb.FieldDescriptorProto{
		Label:   descriptorpb.FieldDescriptorProto_Label(fld.Cardinality()).Enum(),
		Type:    descriptorpb.FieldDescriptorProto_Type(fld.Kind()).Enum(),
		Options: fopts,
	}
}

func wrapDescriptorCause(elem protoreflect.Descriptor, sentinel, cause error) error {
	var filePath, fullName string
	if elem != nil {
		fullName = string(elem.FullName())
		if pf := unwrapFileDescriptor(elem.ParentFile()); pf != nil {
			filePath = pf.Path()
		}
	}
	return &Error{
		File:     filePath,
		FullName: fullName,
		Err:      sentinel,
		Cause:    cause,
	}
}

// ResolveStandardFeatureSet returns a fresh *descriptorpb.FeatureSet populated
// with all standard google.protobuf.FeatureSet fields resolved for elem, along
// with elem's effective file edition.
func ResolveStandardFeatureSet(elem protoreflect.Descriptor) (*descriptorpb.FeatureSet, edition.Edition, error) {
	ed := EditionOf(elem)
	if hasRF, ok := elem.(interface {
		ResolvedFeatures() *descriptorpb.FeatureSet
	}); ok {
		if rf := hasRF.ResolvedFeatures(); rf != nil {
			return rf, ed, nil
		}
	}
	if ed == edition.Unknown {
		return &descriptorpb.FeatureSet{}, ed, nil
	}
	res, err := edition.NewDefaultResolver(ed)
	if err != nil {
		return nil, ed, wrapDescriptorCause(elem, ErrInvalidDescriptor, err)
	}
	fs := res.Baseline()
	pf := unwrapFileDescriptor(elem.ParentFile())
	if pf != nil && pf.Syntax() == protoreflect.Editions {
		var chain []protoreflect.Descriptor
		for cur := elem; cur != nil; cur = edition.FeatureParent(cur) {
			chain = append(chain, cur)
		}
		for i := len(chain) - 1; i >= 0; i-- {
			cur := chain[i]
			layer := authoredFeaturesOf(cur)
			if i == 0 {
				if fld, isField := cur.(protoreflect.FieldDescriptor); isField {
					layer = edition.SynthesizeFieldFeatures(ed, fieldFeatureSynthesisProto(fld), layer)
				}
			}
			if layer == nil {
				continue
			}
			merged, mergeErr := res.Merge(fs, layer)
			if mergeErr != nil {
				return nil, ed, wrapDescriptorCause(cur, ErrInvalidDescriptor, mergeErr)
			}
			fs = merged
		}
		return fs, ed, nil
	}
	if fld, isField := elem.(protoreflect.FieldDescriptor); isField {
		if layer := edition.SynthesizeFieldFeatures(ed, fieldFeatureSynthesisProto(fld), nil); layer != nil {
			merged, mergeErr := res.Merge(fs, layer)
			if mergeErr != nil {
				return nil, ed, wrapDescriptorCause(fld, ErrInvalidDescriptor, mergeErr)
			}
			fs = merged
		}
	}
	return fs, ed, nil
}

// ScopeSymbolClass classifies a candidate symbol FullName during
// innermost-to-outermost lexical scope lookup.
type ScopeSymbolClass uint8

const (
	// ScopeSymbolNone indicates no visible symbol exists at the candidate FullName.
	ScopeSymbolNone ScopeSymbolClass = iota
	// ScopeSymbolType indicates a message or enum type (both a type and an aggregate).
	ScopeSymbolType
	// ScopeSymbolAggregate indicates a non-type aggregate container (package, subpackage, or service).
	ScopeSymbolAggregate
	// ScopeSymbolValue indicates a non-aggregate non-type declaration (field, extension, enum value, oneof, or method).
	ScopeSymbolValue
)

// IsAggregate reports whether c can qualify nested declarations in a dotted
// relative name (`A.B`).
func (c ScopeSymbolClass) IsAggregate() bool {
	return c == ScopeSymbolType || c == ScopeSymbolAggregate
}

// ResolveScopedName resolves raw relative to the enclosing anchor FullName
// (whose trailing leaf component is stripped before probing the innermost scope)
// using innermost-to-outermost lexical scope lookup with non-backtracking
// first-segment aggregate shadowing.
func ResolveScopedName(
	raw string,
	relativeTo protoreflect.FullName,
	typeOnly bool,
	classify func(protoreflect.FullName) ScopeSymbolClass,
) (cand protoreflect.FullName, matchedInScope bool, committedAggregate bool) {
	if raw == "" {
		return "", false, false
	}
	if raw[0] == '.' {
		return protoreflect.FullName(raw[1:]), false, false
	}

	firstPart := raw
	hasRest := false
	if dot := strings.IndexByte(raw, '.'); dot >= 0 {
		firstPart = raw[:dot]
		hasRest = true
	}

	scope := string(relativeTo)
	for {
		lastDot := strings.LastIndexByte(scope, '.')
		if lastDot < 0 {
			return protoreflect.FullName(raw), false, false
		}
		scope = scope[:lastDot]

		candFirst := protoreflect.FullName(scope + "." + firstPart)
		cls := classify(candFirst)
		if cls == ScopeSymbolNone {
			continue
		}
		if hasRest {
			if !cls.IsAggregate() {
				continue
			}
			return protoreflect.FullName(scope + "." + raw), true, true
		}
		if typeOnly && cls != ScopeSymbolType {
			continue
		}
		return candFirst, true, false
	}
}

const (
	// AnyFullName is the canonical full name of google.protobuf.Any.
	AnyFullName protoreflect.FullName = "google.protobuf.Any"
	// AnyTypeURLGoogleAPIs is the primary standard google.protobuf.Any type URL prefix.
	AnyTypeURLGoogleAPIs = "type.googleapis.com/"
	// AnyTypeURLGoogleProd is the secondary standard google.protobuf.Any type URL prefix.
	AnyTypeURLGoogleProd = "type.googleprod.com/"
)

// IsStandardAnyTypeURLDomain reports whether domain is one of the standard
// google.protobuf.Any type URL prefixes ("type.googleapis.com/" or "type.googleprod.com/").
func IsStandardAnyTypeURLDomain(domain string) bool {
	return domain == AnyTypeURLGoogleAPIs || domain == AnyTypeURLGoogleProd
}

// ParseStandardAnyTypeURL splits rawURL at its final '/' and validates that the
// prefix is a standard google.protobuf.Any domain and the type suffix is non-empty,
// stripping an optional leading '.'.
func ParseStandardAnyTypeURL(rawURL string) (domain string, typeName protoreflect.FullName, ok bool) {
	slash := strings.LastIndexByte(rawURL, '/')
	if slash < 0 || slash+1 >= len(rawURL) {
		return "", "", false
	}
	domain = rawURL[:slash+1]
	if !IsStandardAnyTypeURLDomain(domain) {
		return "", "", false
	}
	clean := strings.TrimPrefix(rawURL[slash+1:], ".")
	if clean == "" {
		return "", "", false
	}
	return domain, protoreflect.FullName(clean), true
}

// ForEachMessageInFile visits every top-level and nested MessageDescriptor declared
// in fd in deterministic pre-order (bounded by maxDescriptorMessageDepth),
// stopping early when yield returns false.
func ForEachMessageInFile(fd protoreflect.FileDescriptor, yield func(protoreflect.MessageDescriptor) bool) {
	fd = unwrapFileDescriptor(fd)
	if fd == nil || fd.IsPlaceholder() {
		return
	}
	var walkMsg func(md protoreflect.MessageDescriptor, depth int) bool
	walkMsg = func(md protoreflect.MessageDescriptor, depth int) bool {
		if md == nil || depth > maxDescriptorMessageDepth {
			return true
		}
		if !yield(md) {
			return false
		}
		nested := md.Messages()
		for i := range nested.Len() {
			if !walkMsg(nested.Get(i), depth+1) {
				return false
			}
		}
		return true
	}
	msgs := fd.Messages()
	for i := range msgs.Len() {
		if !walkMsg(msgs.Get(i), 0) {
			return
		}
	}
}

// ForEachEnumInFile visits every top-level and nested EnumDescriptor declared in
// fd in deterministic pre-order (bounded by maxDescriptorMessageDepth), stopping
// early when yield returns false.
func ForEachEnumInFile(fd protoreflect.FileDescriptor, yield func(protoreflect.EnumDescriptor) bool) {
	fd = unwrapFileDescriptor(fd)
	if fd == nil || fd.IsPlaceholder() {
		return
	}
	enums := fd.Enums()
	for i := range enums.Len() {
		if ed := enums.Get(i); ed != nil && !yield(ed) {
			return
		}
	}
	ForEachMessageInFile(fd, func(md protoreflect.MessageDescriptor) bool {
		mEnums := md.Enums()
		for i := range mEnums.Len() {
			if ed := mEnums.Get(i); ed != nil && !yield(ed) {
				return false
			}
		}
		return true
	})
}

// ForEachExtensionInFile visits every top-level and nested extension declared in
// fd in deterministic pre-order (bounded by maxDescriptorMessageDepth), stopping
// early when yield returns false.
func ForEachExtensionInFile(fd protoreflect.FileDescriptor, yield func(protoreflect.ExtensionDescriptor) bool) {
	fd = unwrapFileDescriptor(fd)
	if fd == nil || fd.IsPlaceholder() {
		return
	}
	exts := fd.Extensions()
	for i := range exts.Len() {
		if xd := exts.Get(i); xd != nil && !yield(xd) {
			return
		}
	}
	ForEachMessageInFile(fd, func(md protoreflect.MessageDescriptor) bool {
		mExts := md.Extensions()
		for i := range mExts.Len() {
			if xd := mExts.Get(i); xd != nil && !yield(xd) {
				return false
			}
		}
		return true
	})
}

// FindExtensionInFile returns the first extension in fd with FullName() == target, or nil.
func FindExtensionInFile(fd protoreflect.FileDescriptor, target protoreflect.FullName) protoreflect.ExtensionDescriptor {
	if target == "" {
		return nil
	}
	var found protoreflect.ExtensionDescriptor
	ForEachExtensionInFile(fd, func(xd protoreflect.ExtensionDescriptor) bool {
		if xd.FullName() == target {
			found = xd
			return false
		}
		return true
	})
	return found
}

// FindExtensionByNumberInFile returns the first extension in fd extending message
// with field number num, or nil.
func FindExtensionByNumberInFile(
	fd protoreflect.FileDescriptor,
	message protoreflect.FullName,
	num protoreflect.FieldNumber,
) protoreflect.ExtensionDescriptor {
	var found protoreflect.ExtensionDescriptor
	ForEachExtensionInFile(fd, func(xd protoreflect.ExtensionDescriptor) bool {
		if xd.Number() == num && xd.ContainingMessage() != nil && xd.ContainingMessage().FullName() == message {
			found = xd
			return false
		}
		return true
	})
	return found
}

// FindMessageInFile returns the top-level or nested MessageDescriptor in fd with
// FullName() == target, or nil.
func FindMessageInFile(fd protoreflect.FileDescriptor, target protoreflect.FullName) protoreflect.MessageDescriptor {
	if target == "" {
		return nil
	}
	var found protoreflect.MessageDescriptor
	ForEachMessageInFile(fd, func(md protoreflect.MessageDescriptor) bool {
		if md.FullName() == target {
			found = md
			return false
		}
		return true
	})
	return found
}

// FindEnumInFile returns the top-level or nested EnumDescriptor in fd with
// FullName() == target, or nil.
func FindEnumInFile(fd protoreflect.FileDescriptor, target protoreflect.FullName) protoreflect.EnumDescriptor {
	if target == "" {
		return nil
	}
	var found protoreflect.EnumDescriptor
	ForEachEnumInFile(fd, func(ed protoreflect.EnumDescriptor) bool {
		if ed.FullName() == target {
			found = ed
			return false
		}
		return true
	})
	return found
}

func walkFileDeclarations(fd protoreflect.FileDescriptor, visit func(protoreflect.Descriptor)) {
	fd = unwrapFileDescriptor(fd)
	if fd == nil || fd.IsPlaceholder() || visit == nil {
		return
	}
	walkEnum := func(ed protoreflect.EnumDescriptor) {
		if ed == nil {
			return
		}
		visit(ed)
		for i, vals := 0, ed.Values(); i < vals.Len(); i++ {
			if ev := vals.Get(i); ev != nil {
				visit(ev)
			}
		}
	}
	var walkMsg func(md protoreflect.MessageDescriptor, depth int)
	walkMsg = func(md protoreflect.MessageDescriptor, depth int) {
		if md == nil || depth > maxDescriptorMessageDepth {
			return
		}
		visit(md)
		for i, flds := 0, md.Fields(); i < flds.Len(); i++ {
			if fld := flds.Get(i); fld != nil {
				visit(fld)
			}
		}
		for i, oneofs := 0, md.Oneofs(); i < oneofs.Len(); i++ {
			if oo := oneofs.Get(i); oo != nil {
				visit(oo)
			}
		}
		for i, exts := 0, md.Extensions(); i < exts.Len(); i++ {
			if xd := exts.Get(i); xd != nil {
				visit(xd)
			}
		}
		for i, enums := 0, md.Enums(); i < enums.Len(); i++ {
			walkEnum(enums.Get(i))
		}
		for i, nested := 0, md.Messages(); i < nested.Len(); i++ {
			walkMsg(nested.Get(i), depth+1)
		}
	}
	for i, enums := 0, fd.Enums(); i < enums.Len(); i++ {
		walkEnum(enums.Get(i))
	}
	for i, msgs := 0, fd.Messages(); i < msgs.Len(); i++ {
		walkMsg(msgs.Get(i), 0)
	}
	for i, exts := 0, fd.Extensions(); i < exts.Len(); i++ {
		if xd := exts.Get(i); xd != nil {
			visit(xd)
		}
	}
	for i, svcs := 0, fd.Services(); i < svcs.Len(); i++ {
		sd := svcs.Get(i)
		if sd == nil {
			continue
		}
		visit(sd)
		for j, meths := 0, sd.Methods(); j < meths.Len(); j++ {
			if meth := meths.Get(j); meth != nil {
				visit(meth)
			}
		}
	}
}

// ResolveDescriptorsInFiles returns all descriptors (enums, enum values, messages,
// fields, oneofs, extensions, services, and methods) across files whose FullName()
// equals fn, preserving file and declaration order (including cross-enum sibling
// EnumValueDescriptors or partial-set duplicate FullNames).
func ResolveDescriptorsInFiles(files []protoreflect.FileDescriptor, fn protoreflect.FullName) []protoreflect.Descriptor {
	if fn == "" || len(files) == 0 {
		return nil
	}
	var out []protoreflect.Descriptor
	for _, rawFD := range files {
		fd := unwrapFileDescriptor(rawFD)
		if fd == nil || fd.IsPlaceholder() {
			continue
		}
		pkg := fd.Package()
		if pkg != "" && fn != pkg && !strings.HasPrefix(string(fn), string(pkg)+".") {
			continue
		}
		walkFileDeclarations(fd, func(d protoreflect.Descriptor) {
			if d.FullName() == fn {
				out = append(out, d)
			}
		})
	}
	return out
}

func appendUpperCamelCase(b *strings.Builder, s string, lowerInterior bool) {
	capNext := true
	for i := range len(s) {
		c := s[i]
		if c == '_' {
			capNext = true
			continue
		}
		if capNext {
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			b.WriteByte(c)
			capNext = false
		} else {
			if lowerInterior && c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			b.WriteByte(c)
		}
	}
}

// UpperCamelCase converts an underscore-delimited ASCII identifier to
// UpperCamelCase, capitalizing the first byte after the start or any '_'
// separator and lowercasing interior ASCII uppercase bytes when lowerInterior
// is true.
func UpperCamelCase(s string, lowerInterior bool) string {
	var b strings.Builder
	b.Grow(len(s))
	appendUpperCamelCase(&b, s, lowerInterior)
	return b.String()
}

// MapEntryName derives the synthesized Protocol Buffers MapEntry message name
// (`UpperCamelCase(fieldName, false) + "Entry"`) for a map field named fieldName.
func MapEntryName(fieldName string) string {
	var b strings.Builder
	b.Grow(len(fieldName) + len("Entry"))
	appendUpperCamelCase(&b, fieldName, false)
	b.WriteString("Entry")
	return b.String()
}

// JoinFullName appends name onto scope when both are non-empty, returning the
// non-empty argument otherwise.
func JoinFullName(scope protoreflect.FullName, name string) protoreflect.FullName {
	if scope == "" {
		return protoreflect.FullName(name)
	}
	if name == "" {
		return scope
	}
	return scope.Append(protoreflect.Name(name))
}

// ScopeAnchor constructs a relativeTo lookup anchor for ResolveScopedName under
// scope so the initial dot-chopped probe evaluates scope first, even when
// declName is empty in an incomplete declaration or file-scope option.
func ScopeAnchor(scope protoreflect.FullName, declName string) protoreflect.FullName {
	if declName == "" {
		if scope == "" {
			return ""
		}
		return scope + "."
	}
	if scope == "" {
		return protoreflect.FullName(declName)
	}
	return scope.Append(protoreflect.Name(declName))
}

// FirstScopeFromAnchor returns the initial lexical scope probed by
// ResolveScopedName for anchor.
func FirstScopeFromAnchor(anchor protoreflect.FullName) protoreflect.FullName {
	s := string(anchor)
	if lastDot := strings.LastIndexByte(s, '.'); lastDot >= 0 {
		return protoreflect.FullName(s[:lastDot])
	}
	return ""
}

// IsDescriptorOptionExtendee reports whether fn names one of the nine standard
// google.protobuf.*Options custom-option target messages.
func IsDescriptorOptionExtendee(fn protoreflect.FullName) bool {
	switch fn {
	case "google.protobuf.FileOptions",
		"google.protobuf.MessageOptions",
		"google.protobuf.FieldOptions",
		"google.protobuf.OneofOptions",
		"google.protobuf.EnumOptions",
		"google.protobuf.EnumValueOptions",
		"google.protobuf.ServiceOptions",
		"google.protobuf.MethodOptions",
		"google.protobuf.ExtensionRangeOptions":
		return true
	default:
		return false
	}
}

// MatchStandardOptionField reports whether an OptionNamePart (`rawPart`,
// `isExtension`) syntactically names a built-in regular field of optionsMsgFull
// (such as `"google.protobuf.FileOptions"`, `"google.protobuf.MessageOptions"`,
// `"google.protobuf.FieldOptions"`, or `"google.protobuf.FeatureSet"`),
// validating identifier syntax and delegating parenthesized resolution to
// non-backtracking [ResolveScopedName] across filePkg and optionsMsgFull.
func MatchStandardOptionField(
	optionsMsgFull protoreflect.FullName,
	filePkg protoreflect.FullName,
	rawPart string,
	isExtension bool,
) (string, bool) {
	if rawPart == "" {
		return "", false
	}
	if !isExtension {
		if !token.IsIdent(rawPart) {
			return "", false
		}
		return rawPart, true
	}
	pkgPrefixes := make(map[protoreflect.FullName]bool, 8)
	for cur := filePkg; cur != ""; cur = cur.Parent() {
		pkgPrefixes[cur] = true
	}
	for cur := optionsMsgFull.Parent(); cur != ""; cur = cur.Parent() {
		pkgPrefixes[cur] = true
	}
	fullPrefix := string(optionsMsgFull) + "."
	cand, _, _ := ResolveScopedName(rawPart, ScopeAnchor(filePkg, ""), false, func(fn protoreflect.FullName) ScopeSymbolClass {
		if fn == optionsMsgFull {
			return ScopeSymbolType
		}
		if rest, ok := strings.CutPrefix(string(fn), fullPrefix); ok && token.IsIdent(rest) {
			return ScopeSymbolValue
		}
		if pkgPrefixes[fn] {
			return ScopeSymbolAggregate
		}
		return ScopeSymbolNone
	})
	if rest, ok := strings.CutPrefix(string(cand), fullPrefix); ok && token.IsIdent(rest) {
		return rest, true
	}
	return "", false
}
