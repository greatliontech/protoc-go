package descriptor

import (
	"errors"
	"fmt"
	"strings"
)

// Domain sentinel errors matched via errors.Is across descriptor graph
// construction, symbol linking, default-value decoding, registry registration,
// and MessageSet wire codecs.
var (
	// ErrInvalidDescriptor indicates a nil, nameless, or structurally malformed
	// descriptor proto, unsupported edition, or invalid feature configuration.
	ErrInvalidDescriptor = errors.New("descriptor: invalid descriptor")

	// ErrDuplicateFile indicates multiple FileDescriptorProto entries sharing
	// the same canonical virtual path inside a FileDescriptorSet.
	ErrDuplicateFile = errors.New("descriptor: duplicate file")

	// ErrUnresolvedImport indicates a missing runtime dependency or a missing
	// option_dependency when uninterpreted options remain on the file.
	ErrUnresolvedImport = errors.New("descriptor: unresolved import")

	// ErrImportCycle indicates a dependency cycle across regular or option
	// imports.
	ErrImportCycle = errors.New("descriptor: import cycle")

	// ErrDescriptorConflict indicates two distinct FileDescriptor instances
	// claiming the same canonical virtual file path in a strict Set.
	ErrDescriptorConflict = errors.New("descriptor: conflicting file descriptor")

	// ErrSymbolConflict indicates a duplicate package or declaration full name
	// across distinct files during strict Set registration.
	ErrSymbolConflict = errors.New("descriptor: symbol conflict")

	// ErrUnresolvedSymbol indicates an unresolved message, enum, extendee, or
	// service RPC type reference during file linking.
	ErrUnresolvedSymbol = errors.New("descriptor: unresolved symbol")

	// ErrInvalidDefault indicates a disallowed or unparseable explicit
	// FieldDescriptorProto.default_value literal.
	ErrInvalidDefault = errors.New("descriptor: invalid default value")

	// ErrMessageSetWire indicates malformed MessageSet wire data, non-singular
	// message extensions, or exceeded MessageSet recursion depth.
	ErrMessageSetWire = errors.New("descriptor: invalid MessageSet wire data")
)

// Error describes a structured failure during descriptor materialization,
// graph assembly, registry registration, or MessageSet wire framing.
type Error struct {
	// File is the canonical virtual path of the offending file when known.
	File string
	// FullName is the fully qualified descriptor symbol name when known.
	FullName string
	// ImportPath is the offending imported file path for unresolved-import or
	// import-cycle failures when known.
	ImportPath string
	// Reason describes the specific failure without redundant file prefixes.
	Reason string
	// Err is the domain sentinel classifying this failure.
	Err error
	// Cause is any underlying edition, lexical, registry, or wire error.
	Cause error
}

// Error formats e with any non-empty file, symbol, import-path, reason, and
// underlying cause context.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	var loc string
	switch {
	case e.File != "" && e.FullName != "":
		loc = fmt.Sprintf("descriptor: %s (%s)", e.File, e.FullName)
	case e.File != "":
		loc = fmt.Sprintf("descriptor: %s", e.File)
	case e.FullName != "":
		loc = fmt.Sprintf("descriptor: %s", e.FullName)
	default:
		loc = "descriptor"
	}

	var detail string
	switch {
	case e.Reason != "":
		detail = e.Reason
		if e.Cause != nil {
			detail += ": " + e.Cause.Error()
		}
	case e.ImportPath != "":
		if e.Err != nil {
			base := strings.TrimPrefix(e.Err.Error(), "descriptor: ")
			detail = fmt.Sprintf("%s %q", base, e.ImportPath)
		} else {
			detail = fmt.Sprintf("import %q", e.ImportPath)
		}
		if e.Cause != nil {
			detail += ": " + e.Cause.Error()
		}
	case e.Cause != nil:
		detail = e.Cause.Error()
	case e.Err != nil:
		detail = strings.TrimPrefix(e.Err.Error(), "descriptor: ")
	}

	if detail == "" {
		return loc
	}
	if loc == "descriptor" && strings.HasPrefix(detail, "descriptor: ") {
		return detail
	}
	return loc + ": " + detail
}

// Unwrap returns the non-nil domain sentinel and underlying cause so errors.Is
// and errors.As traverse both chains.
func (e *Error) Unwrap() []error {
	if e == nil {
		return nil
	}
	switch {
	case e.Err != nil && e.Cause != nil:
		return []error{e.Err, e.Cause}
	case e.Err != nil:
		return []error{e.Err}
	case e.Cause != nil:
		return []error{e.Cause}
	default:
		return nil
	}
}
