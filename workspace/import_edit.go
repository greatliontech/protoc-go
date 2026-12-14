package workspace

import (
	"bytes"
	"unicode"

	"github.com/greatliontech/protoc-go/source"
	"github.com/greatliontech/protoc-go/span"
	"github.com/greatliontech/protoc-go/syntax"
	"github.com/greatliontech/protoc-go/token"
)

// PlanImportEdit computes a non-overlapping `import "<importPath>";` insertion
// TextEdit for path in s, placing regular imports after the last non-option
// import, or before the first `import option` declaration (preserving Edition
// 2024+ grammar order), or after `package` / `edition` / `syntax` (preserving
// any leading UTF-8 BOM at byte offset 0). It returns `alreadyImported == true,
// ok == true` with a zero TextEdit when a non-option import of importPath is
// already present, and `ok == false` when importPath is invalid or unprintable,
// equals path, or conflicts with an existing `import option` of the same path.
func (s *Snapshot) PlanImportEdit(path, importPath string) (TextEdit, bool, bool, error) {
	if err := source.ValidatePath(path); err != nil {
		return TextEdit{}, false, false, err
	}
	u, err := s.parsedUnit(path)
	if err != nil {
		return TextEdit{}, false, false, err
	}
	ed, already, ok := planImportEdit(path, u.src, u.tree, importPath)
	return ed, already, ok, nil
}

// PlanImportEditInSource computes a non-overlapping `import "<importPath>";`
// insertion TextEdit directly over src without requiring a Workspace or
// Snapshot.
func PlanImportEditInSource(file string, src []byte, importPath string) (TextEdit, bool, bool) {
	tree := syntax.Parse(src, syntax.Options{File: file})
	return planImportEdit(file, src, tree, importPath)
}

func isValidImportLiteralPath(importPath string) bool {
	if err := source.ValidatePath(importPath); err != nil {
		return false
	}
	for _, r := range importPath {
		if r == '"' || r == '\'' || r < 0x20 || r == 0x7f || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func planImportEdit(file string, raw []byte, tree *syntax.Tree, importPath string) (TextEdit, bool, bool) {
	if !isValidImportLiteralPath(importPath) {
		return TextEdit{}, false, false
	}
	if file != "" && source.ValidatePath(file) == nil && file == importPath {
		return TextEdit{}, false, false
	}
	if tree == nil {
		return TextEdit{}, false, false
	}

	bomEnd := 0
	if bytes.HasPrefix(raw, []byte("\xef\xbb\xbf")) {
		bomEnd = 3
	}

	nl := "\n"
	if bytes.Contains(raw, []byte("\r\n")) {
		nl = "\r\n"
	}
	importStmt := "import \"" + importPath + "\";"

	lastRegImportBeforeOptEnd := -1
	lastRegImportEnd := -1
	firstOptImportStart := -1
	conflictOrAlready := false
	alreadyImported := false
	forEachEffectiveImport(tree, func(imp effectiveImportDecl) {
		if conflictOrAlready {
			return
		}
		if imp.modifier == syntax.ImportOption {
			if imp.hasPath && imp.unquotedPath == importPath {
				conflictOrAlready = true
				alreadyImported = false
				return
			}
			if firstOptImportStart < 0 {
				firstOptImportStart = imp.declSpan.Start
			}
			return
		}
		if imp.hasPath && imp.unquotedPath == importPath {
			conflictOrAlready = true
			alreadyImported = true
			return
		}
		lastRegImportEnd = imp.declSpan.End
		if firstOptImportStart < 0 {
			lastRegImportBeforeOptEnd = imp.declSpan.End
		}
	})
	if conflictOrAlready {
		return TextEdit{}, alreadyImported, alreadyImported
	}

	var insByte int
	var newText string

	insertAfterImportEnd := func(endByte int) {
		ce, _, hadNL := importLineContentEndAndNewline(raw, endByte)
		if canAdvanceAfterStatementOnLine(tree, raw, endByte, ce) {
			insByte = ce
			if hadNL {
				newText = nl + importStmt
			} else {
				newText = nl + importStmt + nl
			}
			return
		}
		insByte = endByte
		newText = nl + importStmt + nl
	}

	switch {
	case firstOptImportStart >= 0 && lastRegImportBeforeOptEnd >= 0:
		insertAfterImportEnd(lastRegImportBeforeOptEnd)

	case firstOptImportStart >= 0:
		ls := importLineStartAtOffset(raw, firstOptImportStart, bomEnd)
		if canInsertAtLineStartBeforeToken(tree, raw, bomEnd, ls, firstOptImportStart) {
			insByte = ls
			newText = importStmt + nl
		} else {
			insByte = firstOptImportStart
			newText = nl + importStmt + nl
		}

	case lastRegImportEnd >= 0:
		insertAfterImportEnd(lastRegImportEnd)

	default:
		headerEnd := -1
		forEachEffectivePackage(tree, func(pkg effectivePackageDecl) {
			headerEnd = pkg.declSpan.End
		})
		if headerEnd < 0 {
			if hdrSp, ok := effectiveSyntaxOrEditionSpan(tree); ok {
				headerEnd = hdrSp.End
			}
		}
		if headerEnd >= 0 {
			ce, afterNL, hadNL := importLineContentEndAndNewline(raw, headerEnd)
			if canAdvanceAfterStatementOnLine(tree, raw, headerEnd, ce) {
				insByte = ce
				hasBlankLineAfter := hadNL && afterNL < len(raw) &&
					(raw[afterNL] == '\n' || (raw[afterNL] == '\r' && afterNL+1 < len(raw) && raw[afterNL+1] == '\n'))
				if hasBlankLineAfter {
					newText = nl + nl + importStmt
				} else if hadNL && afterNL < len(raw) {
					newText = nl + nl + importStmt + nl
				} else if hadNL {
					newText = nl + nl + importStmt
				} else {
					newText = nl + nl + importStmt + nl
				}
			} else {
				insByte = headerEnd
				newText = nl + importStmt + nl
			}
		} else {
			insByte = bomEnd
			newText = importStmt + nl + nl
		}
	}

	return TextEdit{
		Span:    span.Span{Start: insByte, End: insByte},
		NewText: newText,
	}, false, true
}

func importLineStartAtOffset(raw []byte, offset, bomEnd int) int {
	offset = min(max(bomEnd, offset), len(raw))
	start := offset
	for start > bomEnd && raw[start-1] != '\n' {
		start--
	}
	return start
}

func importLineContentEndAndNewline(raw []byte, offset int) (contentEnd int, afterNL int, hadNL bool) {
	start := min(max(0, offset), len(raw))
	i := start
	for i < len(raw) && raw[i] != '\n' {
		i++
	}
	contentEnd = i
	if i < len(raw) && raw[i] == '\n' {
		if contentEnd > start && raw[contentEnd-1] == '\r' {
			contentEnd--
		}
		return contentEnd, i + 1, true
	}
	return contentEnd, i, false
}

func isOffsetStrictlyInsideBlockComment(tree *syntax.Tree, offset int) bool {
	kind, ok := commentKindAtOffset(tree, offset)
	return ok && kind == token.TriviaBlockComment
}

func canAdvanceAfterStatementOnLine(tree *syntax.Tree, raw []byte, stmtEnd, ce int) bool {
	if stmtEnd < 0 || ce < stmtEnd || ce > len(raw) {
		return false
	}
	for tok := range tree.Root().Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		sp := tok.Span()
		if sp.Start >= ce {
			break
		}
		if sp.End > stmtEnd && sp.Start < ce {
			return false
		}
	}
	return !isOffsetStrictlyInsideBlockComment(tree, ce)
}

func canInsertAtLineStartBeforeToken(tree *syntax.Tree, raw []byte, bomEnd, ls, tokStart int) bool {
	if ls < bomEnd || tokStart < ls || tokStart > len(raw) {
		return false
	}
	for i := ls; i < tokStart; i++ {
		if raw[i] != ' ' && raw[i] != '\t' && raw[i] != '\r' {
			return false
		}
	}
	for tok := range tree.Root().Tokens() {
		if tok.Kind() == token.KindEOF {
			break
		}
		sp := tok.Span()
		if sp.Start >= tokStart {
			break
		}
		if sp.End > ls {
			return false
		}
	}
	return !isOffsetStrictlyInsideBlockComment(tree, ls)
}
