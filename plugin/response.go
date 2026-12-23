package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/greatliontech/protoc-go/descriptor"
	"github.com/greatliontech/protoc-go/edition"
	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
)

// Standard CodeGeneratorResponse.Feature bitmask constants.
const (
	FeatureNone             uint64 = uint64(pluginpb.CodeGeneratorResponse_FEATURE_NONE)
	FeatureProto3Optional   uint64 = uint64(pluginpb.CodeGeneratorResponse_FEATURE_PROTO3_OPTIONAL)
	FeatureSupportsEditions uint64 = uint64(pluginpb.CodeGeneratorResponse_FEATURE_SUPPORTS_EDITIONS)
)

const (
	emptyGeneratorErrorReason = "code generator returned empty error"
	maxInsertionOutputBytes   = 64 << 20
)

func validateOutputPath(name string) error {
	if err := source.ValidatePath(name); err != nil {
		return err
	}
	rest := name
	for {
		seg, tail, hasMore := strings.Cut(rest, "/")
		for i := range len(seg) {
			b := seg[i]
			if b < 0x20 || b == ':' || b == '<' || b == '>' || b == '"' || b == '|' || b == '?' || b == '*' {
				return fmt.Errorf("output path segment %q contains non-portable character %q", seg, b)
			}
		}
		if last := seg[len(seg)-1]; last == ' ' || last == '.' {
			return fmt.Errorf("output path segment %q must not end with space or '.'", seg)
		}
		if isWindowsReservedDeviceName(seg) {
			return fmt.Errorf("output path segment %q uses a reserved device name", seg)
		}
		if !hasMore {
			break
		}
		rest = tail
	}
	return nil
}

func isWindowsReservedDeviceName(seg string) bool {
	stem, _, _ := strings.Cut(seg, ".")
	stem = strings.TrimRight(stem, " ")
	switch strings.ToUpper(stem) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"COM¹", "COM²", "COM³",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
		"LPT¹", "LPT²", "LPT³":
		return true
	default:
		return false
	}
}

// Capabilities declares the feature bitmask and edition range supported by a
// code-generator plugin. Use DefaultCapabilities() for full Proto2 through
// Edition 2026 support.
type Capabilities struct {
	SupportedFeatures uint64
	MinimumEdition    edition.Edition
	MaximumEdition    edition.Edition
}

// DefaultCapabilities returns full capability support across Proto2, Proto3
// (including proto3_optional), and Editions 2023 through 2026.
func DefaultCapabilities() Capabilities {
	return Capabilities{
		SupportedFeatures: FeatureProto3Optional | FeatureSupportsEditions,
		MinimumEdition:    edition.Proto2,
		MaximumEdition:    edition.Edition2026,
	}
}

// InsertionPointMarker returns the canonical insertion-point marker string
// `@@protoc_insertion_point(<name>)` for embedding inside generated comments.
func InsertionPointMarker(name string) string {
	return "@@protoc_insertion_point(" + name + ")"
}

// GeneratedFile buffers target-language-neutral generated text or an
// insertion-point patch along with optional byte-offset GeneratedCodeInfo
// annotations.
type GeneratedFile struct {
	name           string
	insertionPoint string
	buf            bytes.Buffer
	skipped        bool
	annotations    []*descriptorpb.GeneratedCodeInfo_Annotation
}

// Name returns the canonical relative forward-slash output path.
func (g *GeneratedFile) Name() string {
	if g == nil {
		return ""
	}
	return g.name
}

// InsertionPoint returns the target insertion-point name, or "" for a regular file.
func (g *GeneratedFile) InsertionPoint() string {
	if g == nil {
		return ""
	}
	return g.insertionPoint
}

// Write appends p to g, satisfying io.Writer.
func (g *GeneratedFile) Write(p []byte) (int, error) {
	if g == nil {
		return 0, &Error{Reason: "nil GeneratedFile", Err: ErrInvalidResponse}
	}
	return g.buf.Write(p)
}

// WriteString appends s to g, satisfying io.StringWriter.
func (g *GeneratedFile) WriteString(s string) (int, error) {
	if g == nil {
		return 0, &Error{Reason: "nil GeneratedFile", Err: ErrInvalidResponse}
	}
	return g.buf.WriteString(s)
}

// P formats each argument via fmt.Sprint with no separator and appends a
// trailing '\n' newline.
func (g *GeneratedFile) P(args ...any) {
	if g == nil {
		return
	}
	for _, a := range args {
		_, _ = fmt.Fprint(&g.buf, a)
	}
	_ = g.buf.WriteByte('\n')
}

// Printf appends fmt.Sprintf(format, args...) to g without adding an implicit newline.
func (g *GeneratedFile) Printf(format string, args ...any) {
	if g == nil {
		return
	}
	_, _ = fmt.Fprintf(&g.buf, format, args...)
}

// Len returns the current buffered byte length of g.
func (g *GeneratedFile) Len() int {
	if g == nil {
		return 0
	}
	return g.buf.Len()
}

// Bytes returns a defensive copy of g's buffered content.
func (g *GeneratedFile) Bytes() []byte {
	if g == nil {
		return nil
	}
	return bytes.Clone(g.buf.Bytes())
}

// String returns g's buffered content as a string.
func (g *GeneratedFile) String() string {
	if g == nil {
		return ""
	}
	return g.buf.String()
}

// Skip marks g to be omitted from the final CodeGeneratorResponse.
func (g *GeneratedFile) Skip() {
	if g != nil {
		g.skipped = true
	}
}

// Unskip clears a previous Skip() mark on g.
func (g *GeneratedFile) Unskip() {
	if g != nil {
		g.skipped = false
	}
}

// IsSkipped reports whether g is currently marked skipped.
func (g *GeneratedFile) IsSkipped() bool {
	return g != nil && g.skipped
}

// Annotate records a GeneratedCodeInfo.Annotation linking byte span sp in g to desc.
func (g *GeneratedFile) Annotate(desc protoreflect.Descriptor, sp span.Span) {
	g.AnnotateSemantic(desc, descriptorpb.GeneratedCodeInfo_Annotation_NONE, sp)
}

// AnnotateSemantic records a GeneratedCodeInfo.Annotation with an explicit
// semantic classification (`NONE`, `SET`, or `ALIAS`) linking byte span sp in g to desc.
func (g *GeneratedFile) AnnotateSemantic(
	desc protoreflect.Descriptor,
	semantic descriptorpb.GeneratedCodeInfo_Annotation_Semantic,
	sp span.Span,
) {
	if g == nil || desc == nil || desc.ParentFile() == nil || sp.Start < 0 || sp.End < sp.Start || sp.End > math.MaxInt32 {
		return
	}
	ann := &descriptorpb.GeneratedCodeInfo_Annotation{
		Path:       slices.Clone([]int32(SourcePath(desc))),
		SourceFile: proto.String(desc.ParentFile().Path()),
		Begin:      proto.Int32(int32(sp.Start)),
		End:        proto.Int32(int32(sp.End)),
	}
	if semantic != descriptorpb.GeneratedCodeInfo_Annotation_NONE {
		ann.Semantic = semantic.Enum()
	}
	g.annotations = append(g.annotations, ann)
}

// Annotations returns a defensive copy of g's recorded GeneratedCodeInfo annotations.
func (g *GeneratedFile) Annotations() []*descriptorpb.GeneratedCodeInfo_Annotation {
	if g == nil || len(g.annotations) == 0 {
		return nil
	}
	out := make([]*descriptorpb.GeneratedCodeInfo_Annotation, len(g.annotations))
	for i, a := range g.annotations {
		out[i] = proto.Clone(a).(*descriptorpb.GeneratedCodeInfo_Annotation)
	}
	return out
}

// Response accumulates generated files, insertion patches, capability flags,
// and semantic generator errors for a single plugin invocation.
type Response struct {
	caps   Capabilities
	files  []*GeneratedFile
	errMsg string
}

// NewResponse constructs an empty *Response advertising caps.
func NewResponse(caps Capabilities) *Response {
	return &Response{caps: caps}
}

// Capabilities returns r's configured Capabilities.
func (r *Response) Capabilities() Capabilities {
	if r == nil {
		return Capabilities{}
	}
	return r.caps
}

// SetCapabilities updates r's advertised Capabilities.
func (r *Response) SetCapabilities(caps Capabilities) {
	if r != nil {
		r.caps = caps
	}
}

// NewGeneratedFile allocates and registers a new regular output file at canonical
// relative forward-slash path name.
func (r *Response) NewGeneratedFile(name string) (*GeneratedFile, error) {
	if r == nil {
		return nil, &Error{Reason: "nil Response", Err: ErrInvalidResponse}
	}
	if err := validateOutputPath(name); err != nil {
		return nil, &Error{
			File:  name,
			Err:   ErrInvalidResponse,
			Cause: err,
		}
	}
	gf := &GeneratedFile{name: name}
	r.files = append(r.files, gf)
	return gf, nil
}

// NewInsertion allocates and registers an insertion-point patch targeting
// `@@protoc_insertion_point(<insertionPoint>)` inside existing output file name.
func (r *Response) NewInsertion(name, insertionPoint string) (*GeneratedFile, error) {
	if r == nil {
		return nil, &Error{Reason: "nil Response", Err: ErrInvalidResponse}
	}
	if err := validateOutputPath(name); err != nil {
		return nil, &Error{
			File:           name,
			InsertionPoint: insertionPoint,
			Err:            ErrInvalidResponse,
			Cause:          err,
		}
	}
	if insertionPoint == "" {
		return nil, &Error{
			File:   name,
			Reason: "insertion_point must not be empty",
			Err:    ErrInvalidResponse,
		}
	}
	gf := &GeneratedFile{
		name:           name,
		insertionPoint: insertionPoint,
	}
	r.files = append(r.files, gf)
	return gf, nil
}

// EmitMetadataSidecar creates a `<gf.Name()>.pb.meta` sidecar file containing
// the textformat encoding of gf's GeneratedCodeInfo annotations, matching the
// public subprocess plugin metadata convention expected by external CLI hosts.
func (r *Response) EmitMetadataSidecar(gf *GeneratedFile) (*GeneratedFile, error) {
	if gf == nil {
		return nil, &Error{Reason: "nil GeneratedFile", Err: ErrInvalidResponse}
	}
	sidecarName := gf.Name() + ".pb.meta"
	formatted, err := encodeMetadataSidecar(
		sidecarName,
		&descriptorpb.GeneratedCodeInfo{Annotation: gf.Annotations()},
		prototext.MarshalOptions{
			Multiline: true,
			Resolver:  new(protoregistry.Types),
		}.Marshal,
	)
	if err != nil {
		return nil, err
	}
	sidecar, err := r.NewGeneratedFile(sidecarName)
	if err != nil {
		return nil, err
	}
	_, _ = sidecar.Write(formatted)
	return sidecar, nil
}

func encodeMetadataSidecar(
	sidecarName string,
	gci *descriptorpb.GeneratedCodeInfo,
	marshal func(proto.Message) ([]byte, error),
) ([]byte, error) {
	formatted, err := marshal(gci)
	if err != nil {
		return nil, &Error{
			File:   sidecarName,
			Reason: "marshaling GeneratedCodeInfo sidecar",
			Err:    ErrInvalidResponse,
			Cause:  err,
		}
	}
	return formatted, nil
}

// SetError records a semantic generator error message to be returned via
// CodeGeneratorResponse.error, substituting a non-empty fallback description
// when msg is empty.
func (r *Response) SetError(msg string) {
	if r != nil {
		if msg == "" {
			msg = emptyGeneratorErrorReason
		}
		r.errMsg = msg
	}
}

// Errorf formats and records a semantic generator error message on r.
func (r *Response) Errorf(format string, args ...any) {
	r.SetError(fmt.Sprintf(format, args...))
}

// ErrorText returns the generator error message currently recorded on r, if any.
func (r *Response) ErrorText() string {
	if r == nil {
		return ""
	}
	return r.errMsg
}

// Files returns a snapshot slice of all registered *GeneratedFile builders on r.
func (r *Response) Files() []*GeneratedFile {
	if r == nil {
		return nil
	}
	return slices.Clone(r.files)
}

// Build materializes r into a wire-ready *pluginpb.CodeGeneratorResponse,
// omitting any files marked Skip().
func (r *Response) Build() (*pluginpb.CodeGeneratorResponse, error) {
	if r == nil {
		return nil, &Error{Reason: "nil Response", Err: ErrInvalidResponse}
	}
	out := &pluginpb.CodeGeneratorResponse{
		SupportedFeatures: proto.Uint64(r.caps.SupportedFeatures),
	}
	if (r.caps.SupportedFeatures&FeatureSupportsEditions) != 0 ||
		r.caps.MinimumEdition != 0 || r.caps.MaximumEdition != 0 {
		out.MinimumEdition = proto.Int32(int32(r.caps.MinimumEdition))
		out.MaximumEdition = proto.Int32(int32(r.caps.MaximumEdition))
	}
	if r.errMsg != "" {
		out.Error = proto.String(r.errMsg)
	}
	for _, gf := range r.files {
		if gf.IsSkipped() {
			continue
		}
		f := &pluginpb.CodeGeneratorResponse_File{
			Name:    proto.String(gf.name),
			Content: proto.String(gf.buf.String()),
		}
		if gf.insertionPoint != "" {
			f.InsertionPoint = proto.String(gf.insertionPoint)
		}
		if len(gf.annotations) > 0 {
			f.GeneratedCodeInfo = &descriptorpb.GeneratedCodeInfo{
				Annotation: gf.Annotations(),
			}
		}
		out.File = append(out.File, f)
	}
	return out, nil
}

// RunOptions configures plugin execution via Execute or Run. Use
// DefaultRunOptions() for standard defaults.
type RunOptions struct {
	PluginName   string
	Capabilities Capabilities
	Hydrate      HydrateOptions
}

// DefaultRunOptions returns standard RunOptions (`DefaultCapabilities()`,
// `DefaultHydrateOptions()`).
func DefaultRunOptions() RunOptions {
	return RunOptions{
		Capabilities: DefaultCapabilities(),
		Hydrate:      DefaultHydrateOptions(),
	}
}

// Handler implements a pure, target-language-neutral code-generator plugin over
// an immutable *Request and *Response builder. Non-cancellation errors returned
// by Handler are recorded into CodeGeneratorResponse.error unless Response
// already set an explicit error message.
type Handler func(ctx context.Context, req *Request, resp *Response) error

// Execute runs handler in memory against rawReq and returns the materialized
// *pluginpb.CodeGeneratorResponse.
func Execute(
	ctx context.Context,
	rawReq *pluginpb.CodeGeneratorRequest,
	opts RunOptions,
	handler Handler,
) (*pluginpb.CodeGeneratorResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if handler == nil {
		return nil, &Error{
			Plugin: opts.PluginName,
			Reason: "nil Handler",
			Err:    ErrInvalidRequest,
		}
	}
	req, err := NewRequest(rawReq, opts.Hydrate)
	if err != nil {
		return nil, err
	}
	resp := NewResponse(opts.Capabilities)
	if hErr := handler(ctx, req, resp); hErr != nil {
		if errors.Is(hErr, context.Canceled) || errors.Is(hErr, context.DeadlineExceeded) {
			return nil, hErr
		}
		if resp.ErrorText() == "" {
			resp.SetError(hErr.Error())
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return resp.Build()
}

// Run decodes a wire-encoded CodeGeneratorRequest from r using an isolated
// empty extension registry, invokes Execute, and writes the deterministic
// wire-encoded CodeGeneratorResponse to w without touching ambient OS state.
func Run(
	ctx context.Context,
	r io.Reader,
	w io.Writer,
	opts RunOptions,
	handler Handler,
) error {
	if r == nil || w == nil {
		return &Error{
			Plugin: opts.PluginName,
			Reason: "Reader and Writer must not be nil",
			Err:    ErrInvalidRequest,
		}
	}
	inBytes, err := io.ReadAll(r)
	if err != nil {
		return &Error{
			Plugin: opts.PluginName,
			Reason: "reading CodeGeneratorRequest",
			Err:    ErrInvalidRequest,
			Cause:  err,
		}
	}
	rawReq := &pluginpb.CodeGeneratorRequest{}
	unmarshalOpts := proto.UnmarshalOptions{
		Resolver: new(protoregistry.Types),
	}
	if err := unmarshalOpts.Unmarshal(inBytes, rawReq); err != nil {
		return &Error{
			Plugin: opts.PluginName,
			Reason: "unmarshaling CodeGeneratorRequest",
			Err:    ErrInvalidRequest,
			Cause:  err,
		}
	}
	rawResp, err := Execute(ctx, rawReq, opts, handler)
	if err != nil {
		return err
	}
	return writeEncodedResponse(
		opts.PluginName,
		w,
		rawResp,
		proto.MarshalOptions{Deterministic: true}.Marshal,
	)
}

func writeEncodedResponse(
	pluginName string,
	w io.Writer,
	rawResp *pluginpb.CodeGeneratorResponse,
	marshal func(proto.Message) ([]byte, error),
) error {
	outBytes, err := marshal(rawResp)
	if err != nil {
		return &Error{
			Plugin: pluginName,
			Reason: "marshaling CodeGeneratorResponse",
			Err:    ErrInvalidResponse,
			Cause:  err,
		}
	}
	if _, err := w.Write(outBytes); err != nil {
		return &Error{
			Plugin: pluginName,
			Reason: "writing CodeGeneratorResponse",
			Err:    ErrInvalidResponse,
			Cause:  err,
		}
	}
	return nil
}

// OutputFile holds a materialized generated file after chunk assembly and
// insertion-point splicing.
type OutputFile struct {
	name    string
	content []byte
	info    *descriptorpb.GeneratedCodeInfo
}

// Name returns the canonical relative forward-slash path of f.
func (f *OutputFile) Name() string {
	if f == nil {
		return ""
	}
	return f.name
}

// Bytes returns a defensive copy of f's content bytes.
func (f *OutputFile) Bytes() []byte {
	if f == nil {
		return nil
	}
	return bytes.Clone(f.content)
}

// String returns f's content as a string.
func (f *OutputFile) String() string {
	if f == nil {
		return ""
	}
	return string(f.content)
}

// GeneratedCodeInfo returns a defensive copy of f's merged GeneratedCodeInfo, or nil.
func (f *OutputFile) GeneratedCodeInfo() *descriptorpb.GeneratedCodeInfo {
	if f == nil || f.info == nil {
		return nil
	}
	return proto.Clone(f.info).(*descriptorpb.GeneratedCodeInfo)
}

// OutputSet holds an immutable-on-return collection of generated OutputFiles
// across one or more sequential plugin responses.
type OutputSet struct {
	order  []string
	byName map[string]*OutputFile
	dirs   map[string]bool
}

// NewOutputSet constructs an empty *OutputSet.
func NewOutputSet() *OutputSet {
	return &OutputSet{
		byName: make(map[string]*OutputFile),
		dirs:   make(map[string]bool),
	}
}

// Clone returns a deep copy of s.
func (s *OutputSet) Clone() *OutputSet {
	out := NewOutputSet()
	if s == nil {
		return out
	}
	out.order = slices.Clone(s.order)
	out.dirs = maps.Clone(s.dirs)
	if out.dirs == nil {
		out.dirs = make(map[string]bool)
	}
	for k, v := range s.byName {
		var clonedInfo *descriptorpb.GeneratedCodeInfo
		if v.info != nil {
			clonedInfo = proto.Clone(v.info).(*descriptorpb.GeneratedCodeInfo)
		}
		out.byName[k] = &OutputFile{
			name:    v.name,
			content: bytes.Clone(v.content),
			info:    clonedInfo,
		}
	}
	return out
}

func (s *OutputSet) addFile(pluginName string, f *OutputFile) error {
	if _, exists := s.byName[f.name]; exists {
		return &Error{
			Plugin: pluginName,
			File:   f.name,
			Reason: "tried to write the same file twice",
			Err:    ErrDuplicateFile,
		}
	}
	if s.dirs[f.name] {
		return &Error{
			Plugin: pluginName,
			File:   f.name,
			Reason: "output path collides with existing directory",
			Err:    ErrInvalidResponse,
		}
	}
	for idx := strings.IndexByte(f.name, '/'); idx >= 0; {
		parent := f.name[:idx]
		if _, exists := s.byName[parent]; exists {
			return &Error{
				Plugin: pluginName,
				File:   f.name,
				Reason: fmt.Sprintf("output path parent %q collides with existing file", parent),
				Err:    ErrInvalidResponse,
			}
		}
		next := strings.IndexByte(f.name[idx+1:], '/')
		if next < 0 {
			break
		}
		idx += 1 + next
	}
	if s.byName == nil {
		s.byName = make(map[string]*OutputFile)
	}
	if s.dirs == nil {
		s.dirs = make(map[string]bool)
	}
	s.order = append(s.order, f.name)
	s.byName[f.name] = f
	for idx := strings.IndexByte(f.name, '/'); idx >= 0; {
		s.dirs[f.name[:idx]] = true
		next := strings.IndexByte(f.name[idx+1:], '/')
		if next < 0 {
			break
		}
		idx += 1 + next
	}
	return nil
}

// Files returns all OutputFiles in creation order.
func (s *OutputSet) Files() []*OutputFile {
	if s == nil {
		return nil
	}
	out := make([]*OutputFile, 0, len(s.order))
	for _, name := range s.order {
		if f, ok := s.byName[name]; ok {
			out = append(out, f)
		}
	}
	return out
}

// File looks up an OutputFile in s by canonical relative path.
func (s *OutputSet) File(name string) (*OutputFile, bool) {
	if s == nil {
		return nil, false
	}
	f, ok := s.byName[name]
	return f, ok
}

// UnmarshalResponse decodes a wire-encoded CodeGeneratorResponse using an
// isolated empty extension registry without touching GlobalTypes.
func UnmarshalResponse(wire []byte) (*pluginpb.CodeGeneratorResponse, error) {
	resp := &pluginpb.CodeGeneratorResponse{}
	unmarshalOpts := proto.UnmarshalOptions{
		Resolver: new(protoregistry.Types),
	}
	if err := unmarshalOpts.Unmarshal(wire, resp); err != nil {
		return nil, &Error{
			Reason: "unmarshaling CodeGeneratorResponse",
			Err:    ErrInvalidResponse,
			Cause:  err,
		}
	}
	return resp, nil
}

// CheckCapabilities enforces FEATURE_PROTO3_OPTIONAL and FEATURE_SUPPORTS_EDITIONS
// + [minimum_edition, maximum_edition] bounds declared by resp against filesToGenerate.
func CheckCapabilities(
	pluginName string,
	filesToGenerate []*descriptor.File,
	resp *pluginpb.CodeGeneratorResponse,
) error {
	if resp == nil {
		return &Error{
			Plugin: pluginName,
			Reason: "nil CodeGeneratorResponse",
			Err:    ErrInvalidResponse,
		}
	}
	features := resp.GetSupportedFeatures()
	if (features & FeatureProto3Optional) == 0 {
		for _, f := range filesToGenerate {
			if f != nil && f.EditionValue() == edition.Proto3 && fileContainsProto3Optional(f) {
				return &Error{
					Plugin: pluginName,
					File:   f.Path(),
					Reason: "is a proto3 file containing optional fields, but code generator does not support FEATURE_PROTO3_OPTIONAL",
					Err:    ErrUnsupportedFeature,
				}
			}
		}
	}

	minEd := edition.Edition(resp.GetMinimumEdition())
	maxEd := edition.Edition(resp.GetMaximumEdition())
	for _, f := range filesToGenerate {
		if f == nil {
			continue
		}
		ed := f.EditionValue()
		if ed < edition.Edition2023 || isEditionCheckExempt(f.Path()) {
			continue
		}
		if (features & FeatureSupportsEditions) == 0 {
			return &Error{
				Plugin: pluginName,
				File:   f.Path(),
				Reason: "is an editions file, but code generator does not advertise FEATURE_SUPPORTS_EDITIONS",
				Err:    ErrUnsupportedFeature,
			}
		}
		if ed < minEd {
			return &Error{
				Plugin: pluginName,
				File:   f.Path(),
				Reason: fmt.Sprintf("uses edition %v, below generator minimum edition %v", ed, minEd),
				Err:    ErrUnsupportedEdition,
			}
		}
		if ed > maxEd {
			return &Error{
				Plugin: pluginName,
				File:   f.Path(),
				Reason: fmt.Sprintf("uses edition %v, above generator maximum edition %v", ed, maxEd),
				Err:    ErrUnsupportedEdition,
			}
		}
	}
	return nil
}

func fileContainsProto3Optional(f *descriptor.File) bool {
	var checkMsg func(md protoreflect.MessageDescriptor) bool
	checkMsg = func(md protoreflect.MessageDescriptor) bool {
		fields := md.Fields()
		for i := range fields.Len() {
			fd := fields.Get(i)
			if oo := fd.ContainingOneof(); oo != nil && oo.IsSynthetic() {
				return true
			}
		}
		nested := md.Messages()
		for i := range nested.Len() {
			if checkMsg(nested.Get(i)) {
				return true
			}
		}
		return false
	}
	msgs := f.Messages()
	for i := range msgs.Len() {
		if checkMsg(msgs.Get(i)) {
			return true
		}
	}
	return false
}

func isEditionCheckExempt(path string) bool {
	return strings.HasPrefix(path, "google/protobuf/")
}

// ApplyResponse checks CodeGeneratorResponse.error first (returning
// ErrGeneratorFailure immediately when set), enforces CheckCapabilities against
// filesToGenerate, and applies resp's file chunks and insertion points onto a
// cloned copy of base (creating a fresh OutputSet when base is nil). On any
// error, base is never mutated.
func ApplyResponse(
	pluginName string,
	filesToGenerate []*descriptor.File,
	base *OutputSet,
	resp *pluginpb.CodeGeneratorResponse,
) (*OutputSet, error) {
	if resp == nil {
		return nil, &Error{
			Plugin: pluginName,
			Reason: "nil CodeGeneratorResponse",
			Err:    ErrInvalidResponse,
		}
	}
	if resp.Error != nil {
		reason := resp.GetError()
		if reason == "" {
			reason = emptyGeneratorErrorReason
		}
		return nil, &Error{
			Plugin: pluginName,
			Reason: reason,
			Err:    ErrGeneratorFailure,
		}
	}
	if err := CheckCapabilities(pluginName, filesToGenerate, resp); err != nil {
		return nil, err
	}

	out := base.Clone()

	type activeStream struct {
		name           string
		insertionPoint string
		data           bytes.Buffer
		info           *descriptorpb.GeneratedCodeInfo
	}
	var cur *activeStream

	flushCurrent := func() error {
		if cur == nil {
			return nil
		}
		st := cur
		cur = nil

		if st.insertionPoint == "" {
			var clonedInfo *descriptorpb.GeneratedCodeInfo
			if st.info != nil {
				clonedInfo = proto.Clone(st.info).(*descriptorpb.GeneratedCodeInfo)
			}
			return out.addFile(pluginName, &OutputFile{
				name:    st.name,
				content: bytes.Clone(st.data.Bytes()),
				info:    clonedInfo,
			})
		}

		return applyInsertionStream(pluginName, out, st.name, st.insertionPoint, st.data.Bytes(), st.info)
	}

	cloneGCI := func(fileName, insPoint string, info *descriptorpb.GeneratedCodeInfo) (*descriptorpb.GeneratedCodeInfo, error) {
		if info == nil {
			return nil, nil
		}
		for _, ann := range info.GetAnnotation() {
			if ann == nil {
				return nil, &Error{
					Plugin:         pluginName,
					File:           fileName,
					InsertionPoint: insPoint,
					Reason:         "nil GeneratedCodeInfo.Annotation entry",
					Err:            ErrInvalidResponse,
				}
			}
		}
		return proto.Clone(info).(*descriptorpb.GeneratedCodeInfo), nil
	}

	for _, f := range resp.GetFile() {
		if f == nil {
			return nil, &Error{
				Plugin: pluginName,
				Reason: "nil File entry in CodeGeneratorResponse",
				Err:    ErrInvalidResponse,
			}
		}
		if f.InsertionPoint != nil && f.GetInsertionPoint() == "" {
			return nil, &Error{
				Plugin: pluginName,
				File:   f.GetName(),
				Reason: "empty insertion_point in CodeGeneratorResponse.File",
				Err:    ErrInvalidResponse,
			}
		}
		if f.Name != nil && f.GetName() == "" {
			return nil, &Error{
				Plugin:         pluginName,
				InsertionPoint: f.GetInsertionPoint(),
				Reason:         "empty file name in CodeGeneratorResponse.File",
				Err:            ErrInvalidResponse,
			}
		}
		insPoint := f.GetInsertionPoint()
		name := f.GetName()

		switch {
		case insPoint != "":
			if err := flushCurrent(); err != nil {
				return nil, err
			}
			if err := validateOutputPath(name); err != nil {
				return nil, &Error{
					Plugin:         pluginName,
					File:           name,
					InsertionPoint: insPoint,
					Reason:         "invalid output file name",
					Err:            ErrInvalidResponse,
					Cause:          err,
				}
			}
			info, err := cloneGCI(name, insPoint, f.GetGeneratedCodeInfo())
			if err != nil {
				return nil, err
			}
			cur = &activeStream{
				name:           name,
				insertionPoint: insPoint,
				info:           info,
			}

		case name != "":
			if err := flushCurrent(); err != nil {
				return nil, err
			}
			if err := validateOutputPath(name); err != nil {
				return nil, &Error{
					Plugin: pluginName,
					File:   name,
					Reason: "invalid output file name",
					Err:    ErrInvalidResponse,
					Cause:  err,
				}
			}
			info, err := cloneGCI(name, "", f.GetGeneratedCodeInfo())
			if err != nil {
				return nil, err
			}
			cur = &activeStream{
				name: name,
				info: info,
			}

		default:
			if cur == nil {
				return nil, &Error{
					Plugin: pluginName,
					Reason: "first file chunk returned by plugin did not specify a file name",
					Err:    ErrInvalidResponse,
				}
			}
			if anns := f.GetGeneratedCodeInfo().GetAnnotation(); len(anns) > 0 {
				if cur.info == nil {
					cur.info = &descriptorpb.GeneratedCodeInfo{}
				}
				for _, ann := range anns {
					if ann == nil {
						return nil, &Error{
							Plugin:         pluginName,
							File:           cur.name,
							InsertionPoint: cur.insertionPoint,
							Reason:         "nil GeneratedCodeInfo.Annotation entry",
							Err:            ErrInvalidResponse,
						}
					}
					cur.info.Annotation = append(cur.info.Annotation, proto.Clone(ann).(*descriptorpb.GeneratedCodeInfo_Annotation))
				}
			}
		}

		_, _ = cur.data.WriteString(f.GetContent())
	}
	if err := flushCurrent(); err != nil {
		return nil, err
	}
	return out, nil
}

func applyInsertionStream(
	pluginName string,
	out *OutputSet,
	filename string,
	insertionPoint string,
	rawData []byte,
	infoToInsert *descriptorpb.GeneratedCodeInfo,
) error {
	targetFile, exists := out.byName[filename]
	if !exists {
		return &Error{
			Plugin:         pluginName,
			File:           filename,
			InsertionPoint: insertionPoint,
			Reason:         "tried to insert into file that does not exist",
			Err:            ErrInsertionTarget,
		}
	}

	if int64(len(rawData)) > maxInsertionOutputBytes {
		return &Error{
			Plugin:         pluginName,
			File:           filename,
			InsertionPoint: insertionPoint,
			Reason:         "insertion output exceeds maximum size",
			Err:            ErrInvalidResponse,
		}
	}

	data := bytes.Clone(rawData)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}

	magic := InsertionPointMarker(insertionPoint)
	pos := bytes.Index(targetFile.content, []byte(magic))
	if pos < 0 {
		return &Error{
			Plugin:         pluginName,
			File:           filename,
			InsertionPoint: insertionPoint,
			Reason:         fmt.Sprintf("insertion point %q not found", insertionPoint),
			Err:            ErrInsertionPoint,
		}
	}

	if pos > 3 && targetFile.content[pos-3] == '/' && targetFile.content[pos-2] == '*' {
		// Support inline `/* @@protoc_insertion_point(NAME) */` markers.
		pos -= 3
	} else {
		nl := bytes.LastIndexByte(targetFile.content[:pos], '\n')
		if nl < 0 {
			pos = 0
		} else {
			pos = nl + 1
		}
	}

	indentEnd := pos
	for indentEnd < len(targetFile.content) &&
		(targetFile.content[indentEnd] == ' ' || targetFile.content[indentEnd] == '\t') {
		indentEnd++
	}
	indent := targetFile.content[pos:indentEnd]

	var spliced []byte
	dataLen := int64(len(data))
	indentLen := int64(len(indent))
	if indentLen == 0 || dataLen == 0 {
		if dataLen > maxInsertionOutputBytes || int64(len(targetFile.content))+dataLen > maxInsertionOutputBytes {
			return &Error{
				Plugin:         pluginName,
				File:           filename,
				InsertionPoint: insertionPoint,
				Reason:         "insertion output exceeds maximum size",
				Err:            ErrInvalidResponse,
			}
		}
		spliced = data
	} else {
		lineCount := int64(bytes.Count(data, []byte{'\n'}))
		if dataLen > maxInsertionOutputBytes || lineCount > (maxInsertionOutputBytes-dataLen)/indentLen {
			return &Error{
				Plugin:         pluginName,
				File:           filename,
				InsertionPoint: insertionPoint,
				Reason:         "insertion output exceeds maximum size",
				Err:            ErrInvalidResponse,
			}
		}
		splicedLen := dataLen + lineCount*indentLen
		if int64(len(targetFile.content))+splicedLen > maxInsertionOutputBytes {
			return &Error{
				Plugin:         pluginName,
				File:           filename,
				InsertionPoint: insertionPoint,
				Reason:         "insertion output exceeds maximum size",
				Err:            ErrInvalidResponse,
			}
		}
		spliced = make([]byte, 0, int(splicedLen))
		dataPos := 0
		for dataPos < len(data) {
			spliced = append(spliced, indent...)
			relNL := bytes.IndexByte(data[dataPos:], '\n')
			lineLen := relNL + 1
			spliced = append(spliced, data[dataPos:dataPos+lineLen]...)
			dataPos += lineLen
		}
	}

	effIndent := len(indent)
	if len(data) == 0 {
		effIndent = 0
	}

	var updatedInfo *descriptorpb.GeneratedCodeInfo
	hasUpdatedInfo := targetFile.info != nil || len(infoToInsert.GetAnnotation()) > 0
	if hasUpdatedInfo {
		baseInfo := targetFile.info
		if baseInfo == nil {
			baseInfo = &descriptorpb.GeneratedCodeInfo{}
		}
		var err error
		updatedInfo, err = mergeShiftedGeneratedCodeInfo(
			pluginName, filename, insertionPoint,
			baseInfo, infoToInsert, data, pos, len(spliced), effIndent,
		)
		if err != nil {
			return err
		}
	}

	// Update an existing `<filename>.pb.meta` sidecar in place preserving wire vs
	// textformat encoding. Otherwise, when infoToInsert has annotations, create
	// `<filename>.pb.meta` with wire-encoded shifted metadata.
	metaName := filename + ".pb.meta"
	metaFile, hasMeta := out.byName[metaName]
	var nextMetaBytes []byte
	writeExistingMeta := false
	createMeta := false
	if hasMeta {
		parsedMeta, isText, ok := parseGeneratedCodeInfoSidecar(metaFile.content)
		if ok {
			merged, err := mergeShiftedGeneratedCodeInfo(
				pluginName, filename, insertionPoint,
				parsedMeta, infoToInsert, data, pos, len(spliced), effIndent,
			)
			if err != nil {
				return err
			}
			if isText {
				if formatted, err := (prototext.MarshalOptions{
					Multiline: true,
					Resolver:  new(protoregistry.Types),
				}).Marshal(merged); err == nil {
					nextMetaBytes = formatted
					writeExistingMeta = true
				}
			} else {
				if wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(merged); err == nil {
					nextMetaBytes = wire
					writeExistingMeta = true
				}
			}
		}
	} else if len(infoToInsert.GetAnnotation()) > 0 {
		if out.dirs[metaName] {
			return &Error{
				Plugin:         pluginName,
				File:           metaName,
				InsertionPoint: insertionPoint,
				Reason:         "metadata sidecar path collides with existing directory",
				Err:            ErrInvalidResponse,
			}
		}
		if wire, err := (proto.MarshalOptions{Deterministic: true}).Marshal(updatedInfo); err == nil {
			nextMetaBytes = wire
			createMeta = true
		}
	}

	updated := make([]byte, 0, len(targetFile.content)+len(spliced))
	updated = append(updated, targetFile.content[:pos]...)
	updated = append(updated, spliced...)
	updated = append(updated, targetFile.content[pos:]...)
	targetFile.content = updated
	if hasUpdatedInfo {
		targetFile.info = updatedInfo
	}
	if writeExistingMeta {
		metaFile.content = nextMetaBytes
	} else if createMeta {
		if err := out.addFile(pluginName, &OutputFile{
			name:    metaName,
			content: nextMetaBytes,
		}); err != nil {
			return err
		}
	}

	return nil
}

func parseGeneratedCodeInfoSidecar(raw []byte) (info *descriptorpb.GeneratedCodeInfo, isText bool, ok bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return &descriptorpb.GeneratedCodeInfo{}, true, true
	}
	wireMsg := &descriptorpb.GeneratedCodeInfo{}
	unmarshalWire := proto.UnmarshalOptions{Resolver: new(protoregistry.Types)}
	if err := unmarshalWire.Unmarshal(raw, wireMsg); err == nil && len(wireMsg.ProtoReflect().GetUnknown()) == 0 {
		return wireMsg, false, true
	}
	txtMsg := &descriptorpb.GeneratedCodeInfo{}
	unmarshalTxt := prototext.UnmarshalOptions{Resolver: new(protoregistry.Types)}
	if err := unmarshalTxt.Unmarshal(raw, txtMsg); err == nil {
		return txtMsg, true, true
	}
	return nil, false, false
}

func mergeShiftedGeneratedCodeInfo(
	pluginName string,
	filename string,
	insertionPoint string,
	base *descriptorpb.GeneratedCodeInfo,
	toInsert *descriptorpb.GeneratedCodeInfo,
	insertionContent []byte,
	insertionOffset int,
	insertionLength int,
	indentLength int,
) (*descriptorpb.GeneratedCodeInfo, error) {
	out := &descriptorpb.GeneratedCodeInfo{}
	crossedOffset := false

	checkSpan := func(b, e int64) (int32, int32, error) {
		if b < 0 || e < b || b > math.MaxInt32 || e > math.MaxInt32 {
			return 0, 0, &Error{
				Plugin:         pluginName,
				File:           filename,
				InsertionPoint: insertionPoint,
				Reason:         "GeneratedCodeInfo annotation span invalid or out of int32 range",
				Err:            ErrInvalidResponse,
			}
		}
		return int32(b), int32(e), nil
	}

	appendShiftedInserted := func() error {
		if toInsert == nil || len(toInsert.GetAnnotation()) == 0 {
			return nil
		}
		contentLimit := max(len(insertionContent)-1, 0)
		prefix := insertionContent[:contentLimit]
		for _, srcAnn := range toInsert.GetAnnotation() {
			if srcAnn == nil {
				return &Error{
					Plugin:         pluginName,
					File:           filename,
					InsertionPoint: insertionPoint,
					Reason:         "nil GeneratedCodeInfo.Annotation entry",
					Err:            ErrInvalidResponse,
				}
			}
			annBegin := int(srcAnn.GetBegin())
			annEnd := int(srcAnn.GetEnd())
			if annBegin < 0 || annEnd < annBegin {
				return &Error{
					Plugin:         pluginName,
					File:           filename,
					InsertionPoint: insertionPoint,
					Reason:         "GeneratedCodeInfo annotation span invalid or out of int32 range",
					Err:            ErrInvalidResponse,
				}
			}
			clampedBegin := min(annBegin, contentLimit)
			clampedEnd := min(annEnd, contentLimit)
			nlBegin := bytes.Count(prefix[:clampedBegin], []byte{'\n'})
			nlEnd := bytes.Count(prefix[:clampedEnd], []byte{'\n'})
			b32, e32, err := checkSpan(
				int64(annBegin)+int64(insertionOffset)+(1+int64(nlBegin))*int64(indentLength),
				int64(annEnd)+int64(insertionOffset)+(1+int64(nlEnd))*int64(indentLength),
			)
			if err != nil {
				return err
			}
			cloned := proto.Clone(srcAnn).(*descriptorpb.GeneratedCodeInfo_Annotation)
			cloned.Begin = proto.Int32(b32)
			cloned.End = proto.Int32(e32)
			out.Annotation = append(out.Annotation, cloned)
		}
		return nil
	}

	for _, srcAnn := range base.GetAnnotation() {
		if srcAnn == nil {
			return nil, &Error{
				Plugin:         pluginName,
				File:           filename,
				InsertionPoint: insertionPoint,
				Reason:         "nil GeneratedCodeInfo.Annotation entry",
				Err:            ErrInvalidResponse,
			}
		}
		b := int64(srcAnn.GetBegin())
		e := int64(srcAnn.GetEnd())
		if b < 0 || e < b {
			return nil, &Error{
				Plugin:         pluginName,
				File:           filename,
				InsertionPoint: insertionPoint,
				Reason:         "GeneratedCodeInfo annotation span invalid or out of int32 range",
				Err:            ErrInvalidResponse,
			}
		}
		if b >= int64(insertionOffset) && !crossedOffset {
			crossedOffset = true
			if err := appendShiftedInserted(); err != nil {
				return nil, err
			}
		}
		if b >= int64(insertionOffset) {
			b += int64(insertionLength)
			e += int64(insertionLength)
		} else if e > int64(insertionOffset) {
			e += int64(insertionLength)
		}
		b32, e32, err := checkSpan(b, e)
		if err != nil {
			return nil, err
		}
		cloned := proto.Clone(srcAnn).(*descriptorpb.GeneratedCodeInfo_Annotation)
		cloned.Begin = proto.Int32(b32)
		cloned.End = proto.Int32(e32)
		out.Annotation = append(out.Annotation, cloned)
	}
	if !crossedOffset {
		if err := appendShiftedInserted(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
