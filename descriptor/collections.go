package descriptor

import (
	"slices"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

type (
	fileImportsPragma interface{ protoreflect.FileImports }
	messageListPragma interface {
		protoreflect.MessageDescriptors
	}
	fieldListPragma     interface{ protoreflect.FieldDescriptors }
	oneofListPragma     interface{ protoreflect.OneofDescriptors }
	enumListPragma      interface{ protoreflect.EnumDescriptors }
	enumValueListPragma interface {
		protoreflect.EnumValueDescriptors
	}
	extensionListPragma interface {
		protoreflect.ExtensionDescriptors
	}
	serviceListPragma interface {
		protoreflect.ServiceDescriptors
	}
	methodListPragma      interface{ protoreflect.MethodDescriptors }
	sourceLocationsPragma interface{ protoreflect.SourceLocations }
	namesPragma           interface{ protoreflect.Names }
	fieldNumbersPragma    interface{ protoreflect.FieldNumbers }
	fieldRangesPragma     interface{ protoreflect.FieldRanges }
	enumRangesPragma      interface{ protoreflect.EnumRanges }
)

type fileImports struct {
	fileImportsPragma
	items []protoreflect.FileImport
}

func (l *fileImports) Len() int                          { return len(l.items) }
func (l *fileImports) Get(i int) protoreflect.FileImport { return l.items[i] }

type messageDescriptors struct {
	messageListPragma
	items  []*Message
	byName map[protoreflect.Name]*Message
}

func newMessageDescriptors(items []*Message) messageDescriptors {
	var byName map[protoreflect.Name]*Message
	if len(items) > 0 {
		byName = make(map[protoreflect.Name]*Message, len(items))
		for _, m := range items {
			if _, exists := byName[m.name]; !exists {
				byName[m.name] = m
			}
		}
	}
	return messageDescriptors{items: items, byName: byName}
}

func (l *messageDescriptors) Len() int                                 { return len(l.items) }
func (l *messageDescriptors) Get(i int) protoreflect.MessageDescriptor { return l.items[i] }
func (l *messageDescriptors) ByName(s protoreflect.Name) protoreflect.MessageDescriptor {
	if m, ok := l.byName[s]; ok {
		return m
	}
	return nil
}

type fieldDescriptors struct {
	fieldListPragma
	items    []*Field
	byName   map[protoreflect.Name]*Field
	byJSON   map[string]*Field
	byText   map[string]*Field
	byNumber map[protoreflect.FieldNumber]*Field
}

func newFieldDescriptors(items []*Field) fieldDescriptors {
	if len(items) == 0 {
		return fieldDescriptors{}
	}
	byName := make(map[protoreflect.Name]*Field, len(items))
	byJSON := make(map[string]*Field, len(items))
	byText := make(map[string]*Field, len(items))
	byNumber := make(map[protoreflect.FieldNumber]*Field, len(items))
	for _, f := range items {
		if _, exists := byName[f.name]; !exists {
			byName[f.name] = f
		}
		if f.jsonName != "" {
			if _, exists := byJSON[f.jsonName]; !exists {
				byJSON[f.jsonName] = f
			}
		}
		if f.textName != "" {
			if _, exists := byText[f.textName]; !exists {
				byText[f.textName] = f
			}
		}
		if _, exists := byNumber[f.number]; !exists {
			byNumber[f.number] = f
		}
	}
	return fieldDescriptors{
		items:    items,
		byName:   byName,
		byJSON:   byJSON,
		byText:   byText,
		byNumber: byNumber,
	}
}

func (l *fieldDescriptors) Len() int                               { return len(l.items) }
func (l *fieldDescriptors) Get(i int) protoreflect.FieldDescriptor { return l.items[i] }
func (l *fieldDescriptors) ByName(s protoreflect.Name) protoreflect.FieldDescriptor {
	if f, ok := l.byName[s]; ok {
		return f
	}
	return nil
}
func (l *fieldDescriptors) ByJSONName(s string) protoreflect.FieldDescriptor {
	if f, ok := l.byJSON[s]; ok {
		return f
	}
	return nil
}
func (l *fieldDescriptors) ByTextName(s string) protoreflect.FieldDescriptor {
	if f, ok := l.byText[s]; ok {
		return f
	}
	return nil
}
func (l *fieldDescriptors) ByNumber(n protoreflect.FieldNumber) protoreflect.FieldDescriptor {
	if f, ok := l.byNumber[n]; ok {
		return f
	}
	return nil
}

type oneofDescriptors struct {
	oneofListPragma
	items  []*Oneof
	byName map[protoreflect.Name]*Oneof
}

func newOneofDescriptors(items []*Oneof) oneofDescriptors {
	var byName map[protoreflect.Name]*Oneof
	if len(items) > 0 {
		byName = make(map[protoreflect.Name]*Oneof, len(items))
		for _, o := range items {
			if _, exists := byName[o.name]; !exists {
				byName[o.name] = o
			}
		}
	}
	return oneofDescriptors{items: items, byName: byName}
}

func (l *oneofDescriptors) Len() int                               { return len(l.items) }
func (l *oneofDescriptors) Get(i int) protoreflect.OneofDescriptor { return l.items[i] }
func (l *oneofDescriptors) ByName(s protoreflect.Name) protoreflect.OneofDescriptor {
	if o, ok := l.byName[s]; ok {
		return o
	}
	return nil
}

type enumDescriptors struct {
	enumListPragma
	items  []*Enum
	byName map[protoreflect.Name]*Enum
}

func newEnumDescriptors(items []*Enum) enumDescriptors {
	var byName map[protoreflect.Name]*Enum
	if len(items) > 0 {
		byName = make(map[protoreflect.Name]*Enum, len(items))
		for _, e := range items {
			if _, exists := byName[e.name]; !exists {
				byName[e.name] = e
			}
		}
	}
	return enumDescriptors{items: items, byName: byName}
}

func (l *enumDescriptors) Len() int                              { return len(l.items) }
func (l *enumDescriptors) Get(i int) protoreflect.EnumDescriptor { return l.items[i] }
func (l *enumDescriptors) ByName(s protoreflect.Name) protoreflect.EnumDescriptor {
	if e, ok := l.byName[s]; ok {
		return e
	}
	return nil
}

type enumValueDescriptors struct {
	enumValueListPragma
	items    []*EnumValue
	byName   map[protoreflect.Name]*EnumValue
	byNumber map[protoreflect.EnumNumber]*EnumValue
}

func newEnumValueDescriptors(items []*EnumValue) enumValueDescriptors {
	var byName map[protoreflect.Name]*EnumValue
	var byNumber map[protoreflect.EnumNumber]*EnumValue
	if len(items) > 0 {
		byName = make(map[protoreflect.Name]*EnumValue, len(items))
		byNumber = make(map[protoreflect.EnumNumber]*EnumValue, len(items))
		for _, v := range items {
			if _, exists := byName[v.name]; !exists {
				byName[v.name] = v
			}
			// First defined wins for enum aliases sharing the same number.
			if _, exists := byNumber[v.number]; !exists {
				byNumber[v.number] = v
			}
		}
	}
	return enumValueDescriptors{items: items, byName: byName, byNumber: byNumber}
}

func (l *enumValueDescriptors) Len() int                                   { return len(l.items) }
func (l *enumValueDescriptors) Get(i int) protoreflect.EnumValueDescriptor { return l.items[i] }
func (l *enumValueDescriptors) ByName(s protoreflect.Name) protoreflect.EnumValueDescriptor {
	if v, ok := l.byName[s]; ok {
		return v
	}
	return nil
}
func (l *enumValueDescriptors) ByNumber(n protoreflect.EnumNumber) protoreflect.EnumValueDescriptor {
	if v, ok := l.byNumber[n]; ok {
		return v
	}
	return nil
}

type extensionDescriptors struct {
	extensionListPragma
	items  []*Field
	byName map[protoreflect.Name]*Field
}

func newExtensionDescriptors(items []*Field) extensionDescriptors {
	var byName map[protoreflect.Name]*Field
	if len(items) > 0 {
		byName = make(map[protoreflect.Name]*Field, len(items))
		for _, x := range items {
			if _, exists := byName[x.name]; !exists {
				byName[x.name] = x
			}
		}
	}
	return extensionDescriptors{items: items, byName: byName}
}

func (l *extensionDescriptors) Len() int                                   { return len(l.items) }
func (l *extensionDescriptors) Get(i int) protoreflect.ExtensionDescriptor { return l.items[i] }
func (l *extensionDescriptors) ByName(s protoreflect.Name) protoreflect.ExtensionDescriptor {
	if x, ok := l.byName[s]; ok {
		return x
	}
	return nil
}

type serviceDescriptors struct {
	serviceListPragma
	items  []*Service
	byName map[protoreflect.Name]*Service
}

func newServiceDescriptors(items []*Service) serviceDescriptors {
	var byName map[protoreflect.Name]*Service
	if len(items) > 0 {
		byName = make(map[protoreflect.Name]*Service, len(items))
		for _, s := range items {
			if _, exists := byName[s.name]; !exists {
				byName[s.name] = s
			}
		}
	}
	return serviceDescriptors{items: items, byName: byName}
}

func (l *serviceDescriptors) Len() int                                 { return len(l.items) }
func (l *serviceDescriptors) Get(i int) protoreflect.ServiceDescriptor { return l.items[i] }
func (l *serviceDescriptors) ByName(s protoreflect.Name) protoreflect.ServiceDescriptor {
	if sv, ok := l.byName[s]; ok {
		return sv
	}
	return nil
}

type methodDescriptors struct {
	methodListPragma
	items  []*Method
	byName map[protoreflect.Name]*Method
}

func newMethodDescriptors(items []*Method) methodDescriptors {
	var byName map[protoreflect.Name]*Method
	if len(items) > 0 {
		byName = make(map[protoreflect.Name]*Method, len(items))
		for _, m := range items {
			if _, exists := byName[m.name]; !exists {
				byName[m.name] = m
			}
		}
	}
	return methodDescriptors{items: items, byName: byName}
}

func (l *methodDescriptors) Len() int                                { return len(l.items) }
func (l *methodDescriptors) Get(i int) protoreflect.MethodDescriptor { return l.items[i] }
func (l *methodDescriptors) ByName(s protoreflect.Name) protoreflect.MethodDescriptor {
	if m, ok := l.byName[s]; ok {
		return m
	}
	return nil
}

type namesList struct {
	namesPragma
	items []protoreflect.Name
	set   map[protoreflect.Name]struct{}
}

func newNamesList(raw []string) namesList {
	if len(raw) == 0 {
		return namesList{}
	}
	items := make([]protoreflect.Name, len(raw))
	set := make(map[protoreflect.Name]struct{}, len(raw))
	for i, s := range raw {
		n := protoreflect.Name(s)
		items[i] = n
		set[n] = struct{}{}
	}
	return namesList{items: items, set: set}
}

func (l *namesList) Len() int                    { return len(l.items) }
func (l *namesList) Get(i int) protoreflect.Name { return l.items[i] }
func (l *namesList) Has(s protoreflect.Name) bool {
	_, ok := l.set[s]
	return ok
}

type fieldNumbers struct {
	fieldNumbersPragma
	items []protoreflect.FieldNumber
	set   map[protoreflect.FieldNumber]struct{}
}

func newFieldNumbers(nums []protoreflect.FieldNumber) fieldNumbers {
	if len(nums) == 0 {
		return fieldNumbers{}
	}
	set := make(map[protoreflect.FieldNumber]struct{}, len(nums))
	for _, n := range nums {
		set[n] = struct{}{}
	}
	return fieldNumbers{items: nums, set: set}
}

func (l *fieldNumbers) Len() int                           { return len(l.items) }
func (l *fieldNumbers) Get(i int) protoreflect.FieldNumber { return l.items[i] }
func (l *fieldNumbers) Has(n protoreflect.FieldNumber) bool {
	_, ok := l.set[n]
	return ok
}

type fieldRanges struct {
	fieldRangesPragma
	items [][2]protoreflect.FieldNumber
}

func (l *fieldRanges) Len() int                              { return len(l.items) }
func (l *fieldRanges) Get(i int) [2]protoreflect.FieldNumber { return l.items[i] }
func (l *fieldRanges) Has(n protoreflect.FieldNumber) bool {
	for _, r := range l.items {
		if r[0] <= n && n < r[1] {
			return true
		}
	}
	return false
}

type enumRanges struct {
	enumRangesPragma
	items [][2]protoreflect.EnumNumber
}

func (l *enumRanges) Len() int                             { return len(l.items) }
func (l *enumRanges) Get(i int) [2]protoreflect.EnumNumber { return l.items[i] }
func (l *enumRanges) Has(n protoreflect.EnumNumber) bool {
	for _, r := range l.items {
		if r[0] <= n && n <= r[1] {
			return true
		}
	}
	return false
}

type locChain struct {
	first int32
	last  int32
}

type sourceLocations struct {
	sourceLocationsPragma
	file       *File
	items      []protoreflect.SourceLocation
	hasSpan    []bool
	indexByKey map[string]locChain
}

func newSourceLocations(file *File, sci *descriptorpb.SourceCodeInfo) sourceLocations {
	if sci == nil || len(sci.GetLocation()) == 0 {
		return sourceLocations{file: file}
	}
	rawLocs := sci.GetLocation()
	totalPathInts := 0
	for _, rl := range rawLocs {
		totalPathInts += len(rl.GetPath())
	}
	var pathSlab []int32
	if totalPathInts > 0 {
		pathSlab = make([]int32, totalPathInts)
	}
	slabPos := 0

	items := make([]protoreflect.SourceLocation, len(rawLocs))
	hasSpan := make([]bool, len(rawLocs))
	indexByKey := make(map[string]locChain, max(len(rawLocs)*3/4, 4))

	for i, rl := range rawLocs {
		var p protoreflect.SourcePath
		if rp := rl.GetPath(); len(rp) > 0 {
			endPos := slabPos + len(rp)
			sub := pathSlab[slabPos:endPos:endPos]
			copy(sub, rp)
			p = protoreflect.SourcePath(sub)
			slabPos = endPos
		}
		sp := rl.GetSpan()
		var startLine, startCol, endLine, endCol int
		switch len(sp) {
		case 3:
			startLine, startCol, endLine, endCol = int(sp[0]), int(sp[1]), int(sp[0]), int(sp[2])
			hasSpan[i] = true
		case 4:
			startLine, startCol, endLine, endCol = int(sp[0]), int(sp[1]), int(sp[2]), int(sp[3])
			hasSpan[i] = true
		}
		var detached []string
		if rdc := rl.GetLeadingDetachedComments(); len(rdc) > 0 {
			detached = slices.Clone(rdc)
		}
		items[i] = protoreflect.SourceLocation{
			Path:                    p,
			StartLine:               startLine,
			StartColumn:             startCol,
			EndLine:                 endLine,
			EndColumn:               endCol,
			LeadingDetachedComments: detached,
			LeadingComments:         rl.GetLeadingComments(),
			TrailingComments:        rl.GetTrailingComments(),
		}
		key := pathKey(p)
		if ch, exists := indexByKey[key]; exists {
			items[ch.last].Next = i
			ch.last = int32(i)
			indexByKey[key] = ch
		} else {
			idx32 := int32(i)
			indexByKey[key] = locChain{first: idx32, last: idx32}
		}
	}
	return sourceLocations{
		file:       file,
		items:      items,
		hasSpan:    hasSpan,
		indexByKey: indexByKey,
	}
}

func (l *sourceLocations) Len() int                              { return len(l.items) }
func (l *sourceLocations) Get(i int) protoreflect.SourceLocation { return l.items[i] }

func (l *sourceLocations) ByPath(path protoreflect.SourcePath) protoreflect.SourceLocation {
	if len(l.items) == 0 {
		return protoreflect.SourceLocation{}
	}
	ch, ok := l.indexByKey[pathKey(path)]
	if !ok {
		return protoreflect.SourceLocation{}
	}
	return l.items[ch.first]
}

func (l *sourceLocations) ByDescriptor(desc protoreflect.Descriptor) protoreflect.SourceLocation {
	if desc == nil || desc.ParentFile() != l.file {
		return protoreflect.SourceLocation{}
	}
	if xtd, ok := desc.(protoreflect.ExtensionTypeDescriptor); ok {
		desc = xtd.Descriptor()
	}
	switch d := desc.(type) {
	case *File:
		return l.ByPath(nil)
	case *Message:
		return l.ByPath(d.sourcePath)
	case *Field:
		return l.ByPath(d.sourcePath)
	case *Oneof:
		return l.ByPath(d.sourcePath)
	case *Enum:
		return l.ByPath(d.sourcePath)
	case *EnumValue:
		return l.ByPath(d.sourcePath)
	case *Service:
		return l.ByPath(d.sourcePath)
	case *Method:
		return l.ByPath(d.sourcePath)
	default:
		return protoreflect.SourceLocation{}
	}
}

// SourcePathKey encodes a SourceCodeInfo / FileDescriptorProto path slice as a
// collision-free 4-byte big-endian binary map key.
func SourcePathKey(p []int32) string {
	if len(p) == 0 {
		return ""
	}
	var stackBuf [64]byte
	var buf []byte
	if len(p)*4 <= len(stackBuf) {
		buf = stackBuf[:len(p)*4]
	} else {
		buf = make([]byte, len(p)*4)
	}
	for i, v := range p {
		u := uint32(v)
		buf[i*4] = byte(u >> 24)
		buf[i*4+1] = byte(u >> 16)
		buf[i*4+2] = byte(u >> 8)
		buf[i*4+3] = byte(u)
	}
	return string(buf)
}

func pathKey(p []int32) string {
	return SourcePathKey(p)
}
