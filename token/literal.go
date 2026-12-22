package token

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"
)

// maxFloat32Clamp is the rounded 7-digit double threshold (3.4028235e+38)
// within which finite doubles clamp to math.MaxFloat32 rather than +Inf during
// Protocol Buffers float narrowing.
const maxFloat32Clamp = 3.4028235677973366e+38

// IsIdent reports whether s is a non-empty ASCII lexical identifier matching
// [A-Za-z_][A-Za-z0-9_]*.
func IsIdent(s string) bool {
	if len(s) == 0 || !IsIdentStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !IsIdentContinue(s[i]) {
			return false
		}
	}
	return true
}

// IntBase returns the numeric radix (16, 8, or 10) implied by raw's prefix.
func IntBase(raw string) int {
	if len(raw) >= 2 && raw[0] == '0' {
		if raw[1] == 'x' || raw[1] == 'X' {
			return 16
		}
		return 8
	}
	return 10
}

// ParseUintLiteral evaluates an unsigned decimal, octal ("0..."), or
// hexadecimal ("0x..." / "0X...", evaluating error-recovered bare "0x"/"0X" to
// 0) KindInt literal against maxVal.
// It returns (0, false) on empty strings, signs, invalid digits (such as "08"
// or "09"), uint64 overflow, or values exceeding maxVal.
func ParseUintLiteral(raw string, maxVal uint64) (uint64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	base := uint64(10)
	i := 0
	if raw[0] == '0' && len(raw) > 1 {
		if raw[1] == 'x' || raw[1] == 'X' {
			base = 16
			i = 2
		} else {
			base = 8
		}
	}

	overflowBeforeMul := math.MaxUint64/base + 1
	var result uint64
	for ; i < len(raw); i++ {
		d, ok := digitValue(raw[i])
		if !ok || uint64(d) >= base {
			return 0, false
		}
		if result >= overflowBeforeMul {
			return 0, false
		}
		next := result*base + uint64(d)
		if next < result {
			return 0, false
		}
		result = next
	}
	if result > maxVal {
		return 0, false
	}
	return result, true
}

// ParseFloatLiteral evaluates a locale-independent decimal or scientific
// floating-point literal (including standalone textformat 'f'/'F' suffixes and
// error-recovered incomplete exponents like "1e" or "1.5e-").
// Magnitudes overflowing float64 evaluate to +Inf; magnitudes underflowing
// float64 evaluate to 0.0. Leading signs, underscores, hex floats, and
// "inf"/"nan" identifiers are rejected.
func ParseFloatLiteral(raw string) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	s := raw
	if last := s[len(s)-1]; last == 'f' || last == 'F' {
		s = s[:len(s)-1]
	}
	// Strip an incomplete trailing exponent ("1e", "1e+", "1e-") produced by
	// error recovery so the mantissa still evaluates deterministically.
	strippedIncompleteExp := false
	if len(s) > 0 && (s[len(s)-1] == '+' || s[len(s)-1] == '-') {
		if len(s) >= 2 && (s[len(s)-2] == 'e' || s[len(s)-2] == 'E') {
			s = s[:len(s)-2]
			strippedIncompleteExp = true
		} else {
			return 0, false
		}
	} else if len(s) > 0 && (s[len(s)-1] == 'e' || s[len(s)-1] == 'E') {
		s = s[:len(s)-1]
		strippedIncompleteExp = true
	}

	if len(s) == 0 || s[0] == '+' || s[0] == '-' {
		return 0, false
	}
	sawDigit := false
	sawDot := false
	sawExp := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case isDecimalDigit(c):
			sawDigit = true
		case c == '.':
			if sawDot || sawExp {
				return 0, false
			}
			sawDot = true
		case c == 'e' || c == 'E':
			if sawExp || strippedIncompleteExp || !sawDigit {
				return 0, false
			}
			sawExp = true
			if i+1 < len(s) && (s[i+1] == '+' || s[i+1] == '-') {
				i++
			}
		default:
			return 0, false
		}
	}
	if !sawDigit {
		return 0, false
	}

	val, err := strconv.ParseFloat(s, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	return val, true
}

// NarrowFloat32 converts a parsed float64 into float32, clamping values in
// (MaxFloat32, 3.4028235677973366e+38] to MaxFloat32 (and symmetrically for
// negative values) before overflowing to +-Inf.
func NarrowFloat32(v float64) float32 {
	if v > math.MaxFloat32 {
		if v <= maxFloat32Clamp {
			return math.MaxFloat32
		}
		return float32(math.Inf(1))
	}
	if v < -math.MaxFloat32 {
		if v >= -maxFloat32Clamp {
			return -math.MaxFloat32
		}
		return float32(math.Inf(-1))
	}
	return float32(v)
}

// IsTerminatedString reports whether raw is a single- or double-quoted string
// literal slice closed by a matching unescaped delimiter byte.
func IsTerminatedString(raw []byte) bool {
	if len(raw) < 2 || (raw[0] != '\'' && raw[0] != '"') || raw[len(raw)-1] != raw[0] {
		return false
	}
	backslashes := 0
	for i := len(raw) - 2; i >= 1 && raw[i] == '\\'; i-- {
		backslashes++
	}
	return backslashes%2 == 0
}

// UnescapeString decodes a single- or double-quoted .proto / textformat string
// token slice into raw bytes:
//   - Standard escapes: \a \b \f \n \r \t \v \\ \? \' \"
//   - Octal \[0-7]{1,3} truncated modulo 256 (\400..\777 valid)
//   - Hex \[xX][0-9a-fA-F]{1,2} (at most 2 hex digits)
//   - Unicode \uHHHH combining UTF-16 surrogate pairs ([D800..DBFF] followed
//     immediately by lowercase \u[DC00..DFFF]) into 4-byte UTF-8 and encoding
//     lone surrogates in 3-byte CESU-8
//   - Unicode \UHHHHHHHH (encoding <= 0x10FFFF as UTF-8 and preserving the
//     10-byte lowercase literal \U001xxxxx for 0x00110000..0x001FFFFF)
func UnescapeString(raw []byte) []byte {
	if len(raw) == 0 || (raw[0] != '\'' && raw[0] != '"') {
		return nil
	}
	return AppendUnescapedString(make([]byte, 0, len(raw)), raw)
}

// AppendUnescapedString appends the decoded bytes of a quoted KindString token
// slice raw onto dst and returns the extended slice.
func AppendUnescapedString(dst, raw []byte) []byte {
	if len(raw) == 0 || (raw[0] != '\'' && raw[0] != '"') {
		return dst
	}
	quote := raw[0]
	if bytes.IndexByte(raw[1:], '\\') < 0 {
		end := len(raw)
		if end > 1 && raw[end-1] == quote {
			end--
		}
		return append(dst, raw[1:end]...)
	}
	dst = slices.Grow(dst, len(raw)-1)
	for i := 1; i < len(raw); i++ {
		c := raw[i]
		if c == '\\' && i+1 < len(raw) {
			i++
			esc := raw[i]
			switch {
			case isOctalDigit(esc):
				code := int(esc - '0')
				if i+1 < len(raw) && isOctalDigit(raw[i+1]) {
					i++
					code = code*8 + int(raw[i]-'0')
				}
				if i+1 < len(raw) && isOctalDigit(raw[i+1]) {
					i++
					code = code*8 + int(raw[i]-'0')
				}
				dst = append(dst, byte(code))

			case esc == 'x' || esc == 'X':
				code := 0
				if i+1 < len(raw) {
					if d, ok := digitValue(raw[i+1]); ok {
						i++
						code = d
						if i+1 < len(raw) {
							if d2, ok2 := digitValue(raw[i+1]); ok2 {
								i++
								code = code*16 + d2
							}
						}
					}
				}
				dst = append(dst, byte(code))

			case esc == 'u' || esc == 'U':
				cp, consumed, ok := fetchUnicodeEscape(raw[i:])
				if !ok {
					dst = append(dst, esc)
				} else {
					dst = appendProtoUTF8(dst, cp)
					i += consumed - 1
				}

			default:
				dst = append(dst, translateSimpleEscape(esc))
			}
			continue
		}
		if c == quote && i == len(raw)-1 {
			break
		}
		dst = append(dst, c)
	}
	return dst
}

// ConcatStrings decodes and concatenates one or more adjacent KindString tokens.
func ConcatStrings(src []byte, tokens []Token) []byte {
	totalCap := 0
	for _, tok := range tokens {
		totalCap += tok.Span.Len()
	}
	dst := make([]byte, 0, totalCap)
	for _, tok := range tokens {
		dst = AppendUnescapedString(dst, tok.Bytes(src))
	}
	return dst
}

// CEscapeBytes encodes raw bytes into the canonical ASCII C-escaped form stored
// in FieldDescriptorProto.default_value for `bytes` fields (\n, \r, \t, \", \',
// \\, printable ASCII 0x20..0x7E verbatim, and 3-digit octal \ooo for all other
// bytes).
func CEscapeBytes(raw []byte) string {
	var b []byte
	for i, c := range raw {
		var esc string
		switch c {
		case '\n':
			esc = `\n`
		case '\r':
			esc = `\r`
		case '\t':
			esc = `\t`
		case '"':
			esc = `\"`
		case '\'':
			esc = `\'`
		case '\\':
			esc = `\\`
		default:
			if c >= 0x20 && c <= 0x7E {
				if b != nil {
					b = append(b, c)
				}
				continue
			}
		}
		if b == nil {
			b = make([]byte, 0, len(raw)+8)
			b = append(b, raw[:i]...)
		}
		if esc != "" {
			b = append(b, esc...)
		} else {
			b = append(b,
				'\\',
				'0'+(c>>6),
				'0'+((c>>3)&7),
				'0'+(c&7),
			)
		}
	}
	if b == nil {
		return string(raw)
	}
	return string(b)
}

// CUnescapeBytes decodes a C-escaped `FieldDescriptorProto.default_value`
// string for a `bytes` field back into raw bytes, rejecting trailing
// backslashes, octal escapes > \377, hex escapes > 0xFF, surrogates, and
// unknown escape codes.
func CUnescapeBytes(escaped string) ([]byte, error) {
	dst := make([]byte, 0, len(escaped))
	for i := 0; i < len(escaped); i++ {
		c := escaped[i]
		if c != '\\' {
			dst = append(dst, c)
			continue
		}
		slashOffset := i
		i++
		if i >= len(escaped) {
			return nil, unescapeErr(slashOffset, "trailing backslash in C-escaped bytes")
		}
		switch escaped[i] {
		case 'a':
			dst = append(dst, '\a')
		case 'b':
			dst = append(dst, '\b')
		case 'f':
			dst = append(dst, '\f')
		case 'n':
			dst = append(dst, '\n')
		case 'r':
			dst = append(dst, '\r')
		case 't':
			dst = append(dst, '\t')
		case 'v':
			dst = append(dst, '\v')
		case '\\':
			dst = append(dst, '\\')
		case '?':
			dst = append(dst, '?')
		case '\'':
			dst = append(dst, '\'')
		case '"':
			dst = append(dst, '"')
		case '0', '1', '2', '3', '4', '5', '6', '7':
			val := int(escaped[i] - '0')
			if i+1 < len(escaped) && isOctalDigit(escaped[i+1]) {
				i++
				val = val*8 + int(escaped[i]-'0')
			}
			if i+1 < len(escaped) && isOctalDigit(escaped[i+1]) {
				i++
				val = val*8 + int(escaped[i]-'0')
			}
			if val > 0xFF {
				return nil, unescapeErr(slashOffset, fmt.Sprintf("octal escape \\%o exceeds 0xff", val))
			}
			dst = append(dst, byte(val))
		case 'x', 'X':
			if i+1 >= len(escaped) || !isHexDigit(escaped[i+1]) {
				return nil, unescapeErr(slashOffset, "missing hex digits after \\x")
			}
			val := 0
			for i+1 < len(escaped) && isHexDigit(escaped[i+1]) {
				i++
				d, _ := digitValue(escaped[i])
				val = (val << 4) + d
				if val > 0xFF {
					return nil, unescapeErr(slashOffset, "hex escape exceeds 0xff")
				}
			}
			dst = append(dst, byte(val))
		case 'u':
			cp, ok := readFixedHex(escaped[i+1:], 4)
			if !ok {
				return nil, unescapeErr(slashOffset, "invalid \\u escape in C-escaped bytes")
			}
			i += 4
			r := rune(cp)
			if !utf8.ValidRune(r) {
				return nil, unescapeErr(slashOffset, fmt.Sprintf("surrogate rune U+%04X invalid in C-escaped bytes", cp))
			}
			dst = utf8.AppendRune(dst, r)
		case 'U':
			cp, ok := readFixedHex(escaped[i+1:], 8)
			if !ok || cp > 0x10FFFF {
				return nil, unescapeErr(slashOffset, "invalid \\U escape in C-escaped bytes")
			}
			i += 8
			r := rune(cp)
			if !utf8.ValidRune(r) {
				return nil, unescapeErr(slashOffset, fmt.Sprintf("surrogate rune U+%04X invalid in C-escaped bytes", cp))
			}
			dst = utf8.AppendRune(dst, r)
		default:
			return nil, unescapeErr(slashOffset, fmt.Sprintf("unknown escape sequence \\%c", escaped[i]))
		}
	}
	return dst, nil
}

// fetchUnicodeEscape parses a \uHHHH or \UHHHHHHHH sequence starting at s[0]
// ('u' or 'U').
func fetchUnicodeEscape(s []byte) (cp uint32, consumed int, ok bool) {
	width := 4
	if s[0] == 'U' {
		width = 8
	}
	val, valid := readFixedHex(s[1:], width)
	if !valid {
		return 0, 0, false
	}
	consumed = 1 + width
	// Combine a UTF-16 head surrogate [0xD800..0xDBFF] with an immediately
	// following lowercase \u[0xDC00..0xDFFF] trail surrogate (never \U).
	if val >= 0xD800 && val < 0xDC00 && len(s) >= consumed+6 && s[consumed] == '\\' && s[consumed+1] == 'u' {
		if trail, trailOK := readFixedHex(s[consumed+2:], 4); trailOK && trail >= 0xDC00 && trail < 0xE000 {
			val = 0x10000 + (((val - 0xD800) << 10) | (trail - 0xDC00))
			consumed += 6
		}
	}
	return val, consumed, true
}

func appendProtoUTF8(dst []byte, cp uint32) []byte {
	switch {
	case cp <= 0x7F:
		return append(dst, byte(cp))
	case cp <= 0x7FF:
		return append(dst,
			0xC0|byte(cp>>6),
			0x80|byte(cp&0x3F),
		)
	case cp <= 0xFFFF:
		// Encodes BMP scalars and unpaired surrogates (0xD800..0xDFFF -> 3-byte CESU-8).
		return append(dst,
			0xE0|byte(cp>>12),
			0x80|byte((cp>>6)&0x3F),
			0x80|byte(cp&0x3F),
		)
	case cp <= 0x10FFFF:
		return append(dst,
			0xF0|byte(cp>>18),
			0x80|byte((cp>>12)&0x3F),
			0x80|byte((cp>>6)&0x3F),
			0x80|byte(cp&0x3F),
		)
	default:
		return fmt.Appendf(dst, "\\U%08x", cp)
	}
}

func readFixedHex[S ~string | ~[]byte](s S, n int) (uint32, bool) {
	if len(s) < n {
		return 0, false
	}
	var out uint32
	for i := range n {
		d, ok := digitValue(s[i])
		if !ok {
			return 0, false
		}
		out = (out << 4) | uint32(d)
	}
	return out, true
}

func digitValue(b byte) (int, bool) {
	switch {
	case b >= '0' && b <= '9':
		return int(b - '0'), true
	case b >= 'a' && b <= 'f':
		return int(b-'a') + 10, true
	case b >= 'A' && b <= 'F':
		return int(b-'A') + 10, true
	default:
		return 0, false
	}
}

func translateSimpleEscape(c byte) byte {
	switch c {
	case 'a':
		return '\a'
	case 'b':
		return '\b'
	case 'f':
		return '\f'
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 't':
		return '\t'
	case 'v':
		return '\v'
	case '\\':
		return '\\'
	case '\'':
		return '\''
	case '"':
		return '"'
	default:
		// Covers '\?' and fallback replacement '?' for already-diagnosed invalid escapes.
		return '?'
	}
}
