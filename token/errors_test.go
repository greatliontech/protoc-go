package token

import (
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestUnescapeErrorNilSafetyFormattingAndUnwrap(t *testing.T) {
	t.Parallel()

	var nilErr *UnescapeError
	if got := nilErr.Error(); got != "" {
		t.Fatalf("(*UnescapeError)(nil).Error() = %q, want empty", got)
	}
	if got := nilErr.Unwrap(); got != nil {
		t.Fatalf("(*UnescapeError)(nil).Unwrap() = %v, want nil", got)
	}

	cases := []struct {
		name       string
		err        *UnescapeError
		wantString string
		wantIs     error
	}{
		{
			name: "full_fields",
			err: &UnescapeError{
				Offset: 7,
				Reason: "hex escape exceeds 0xff",
				Err:    ErrInvalidEscape,
			},
			wantString: "token: offset 7: hex escape exceeds 0xff",
			wantIs:     ErrInvalidEscape,
		},
		{
			name: "empty_reason_uses_wrapped_err",
			err: &UnescapeError{
				Offset: 3,
				Err:    ErrInvalidEscape,
			},
			wantString: "token: offset 3: token: invalid escape sequence",
			wantIs:     ErrInvalidEscape,
		},
		{
			name: "empty_reason_and_nil_err_uses_default_text",
			err: &UnescapeError{
				Offset: 12,
			},
			wantString: "token: offset 12: invalid escape sequence",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.err.Error(); got != tc.wantString {
				t.Fatalf("Error() = %q, want %q", got, tc.wantString)
			}
			if tc.wantIs != nil && !errors.Is(tc.err, tc.wantIs) {
				t.Fatalf("errors.Is(%v, %v) = false, want true", tc.err, tc.wantIs)
			}
			if tc.wantIs == nil && errors.Is(tc.err, ErrInvalidEscape) {
				t.Fatalf("errors.Is(%v, ErrInvalidEscape) = true with nil Err", tc.err)
			}
		})
	}
}

func TestCUnescapeBytesAllNineErrorSitesAndExactOffsets(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		input      string
		wantOffset int
		wantReason string
	}{
		{
			name:       "trailing_backslash_at_start",
			input:      `\`,
			wantOffset: 0,
			wantReason: "trailing backslash in C-escaped bytes",
		},
		{
			name:       "trailing_backslash_after_prefix",
			input:      `abc\n\`,
			wantOffset: 5,
			wantReason: "trailing backslash in C-escaped bytes",
		},
		{
			name:       "octal_exceeds_0xff",
			input:      `ab\400z`,
			wantOffset: 2,
			wantReason: `octal escape \400 exceeds 0xff`,
		},
		{
			name:       "octal_777_exceeds_0xff",
			input:      `x\777`,
			wantOffset: 1,
			wantReason: `octal escape \777 exceeds 0xff`,
		},
		{
			name:       "missing_hex_digits_at_eof",
			input:      `pre\x`,
			wantOffset: 3,
			wantReason: `missing hex digits after \x`,
		},
		{
			name:       "missing_hex_digits_non_hex_follow",
			input:      `\t\Xz`,
			wantOffset: 2,
			wantReason: `missing hex digits after \x`,
		},
		{
			name:       "hex_exceeds_0xff",
			input:      `0123\x100`,
			wantOffset: 4,
			wantReason: "hex escape exceeds 0xff",
		},
		{
			name:       "short_lower_u_escape",
			input:      `a\u12`,
			wantOffset: 1,
			wantReason: `invalid \u escape in C-escaped bytes`,
		},
		{
			name:       "surrogate_lower_u_escape",
			input:      `hi\ud800!`,
			wantOffset: 2,
			wantReason: "surrogate rune U+D800 invalid in C-escaped bytes",
		},
		{
			name:       "short_upper_U_escape",
			input:      `zz\U000123`,
			wantOffset: 2,
			wantReason: `invalid \U escape in C-escaped bytes`,
		},
		{
			name:       "out_of_range_upper_U_escape",
			input:      `k\U00110000`,
			wantOffset: 1,
			wantReason: `invalid \U escape in C-escaped bytes`,
		},
		{
			name:       "surrogate_upper_U_escape",
			input:      `ok\U0000dfff`,
			wantOffset: 2,
			wantReason: "surrogate rune U+DFFF invalid in C-escaped bytes",
		},
		{
			name:       "unknown_escape_code",
			input:      `hello\qworld`,
			wantOffset: 5,
			wantReason: `unknown escape sequence \q`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := CUnescapeBytes(tc.input)
			if err == nil {
				t.Fatalf("CUnescapeBytes(%q) = %x, want error", tc.input, got)
			}
			if !errors.Is(err, ErrInvalidEscape) {
				t.Fatalf("errors.Is(%v, ErrInvalidEscape) = false", err)
			}
			var ue *UnescapeError
			if !errors.As(err, &ue) {
				t.Fatalf("errors.As(%T, *UnescapeError) = false", err)
			}
			if ue.Offset != tc.wantOffset {
				t.Fatalf("ue.Offset = %d, want %d (input=%q)", ue.Offset, tc.wantOffset, tc.input)
			}
			if ue.Reason != tc.wantReason {
				t.Fatalf("ue.Reason = %q, want %q", ue.Reason, tc.wantReason)
			}
			if tc.input[ue.Offset] != '\\' {
				t.Fatalf("input[%d] = %q, want '\\\\'", ue.Offset, tc.input[ue.Offset])
			}
		})
	}
}

func TestUnescapeErrorOffsetRapid(t *testing.T) {
	t.Parallel()

	badEscapes := []string{
		`\`,
		`\400`,
		`\777`,
		`\x`,
		`\xz`,
		`\x100`,
		`\u12`,
		`\ud800`,
		`\U1234`,
		`\U00110000`,
		`\U0000dc00`,
		`\q`,
	}
	type unescapeErrCase struct {
		input      string
		wantOffset int
	}
	errGen := rapid.Custom(func(rt *rapid.T) unescapeErrCase {
		prefixBytes := rapid.SliceOfN(rapid.Byte(), 0, 16).Draw(rt, "prefix_raw")
		safePrefix := CEscapeBytes(prefixBytes)
		bad := rapid.SampledFrom(badEscapes).Draw(rt, "bad_escape")
		// Start non-empty suffixes with non-hex 'z' so incomplete \x, \u12, and
		// \U1234 sequences stay invalid.
		rawSuffix := rapid.SampledFrom([]string{"", "z_tail", `z\n`}).Draw(rt, "suffix")
		suffix := ""
		if bad != `\` {
			suffix = rawSuffix
		}
		return unescapeErrCase{
			input:      safePrefix + bad + suffix,
			wantOffset: len(safePrefix),
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		tc := errGen.Draw(rt, "case")
		input, wantOffset := tc.input, tc.wantOffset
		_, err := CUnescapeBytes(input)
		if !errors.Is(err, ErrInvalidEscape) {
			rt.Fatalf("CUnescapeBytes(%q) err = %v, want ErrInvalidEscape", input, err)
		}
		var ue *UnescapeError
		if !errors.As(err, &ue) {
			rt.Fatalf("errors.As(%v, *UnescapeError) = false", err)
		}
		if ue.Offset != wantOffset {
			rt.Fatalf("CUnescapeBytes(%q) Offset = %d, want %d", input, ue.Offset, wantOffset)
		}
		if ue.Reason == "" || !strings.Contains(ue.Error(), ue.Reason) {
			rt.Fatalf("UnescapeError formatting invalid: Reason=%q Error=%q", ue.Reason, ue.Error())
		}
	})
}
