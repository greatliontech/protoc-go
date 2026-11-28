package format_test

import (
	"bytes"
	"slices"
	"sort"
	"testing"

	"github.com/greatliontech/protoc-go/format"
)

func TestGoldenCorpusAndDeclarations(t *testing.T) {
	t.Parallel()

	pairs := loadGoldenPairs(t)
	names := make([]string, 0, len(pairs))
	for name := range pairs {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in, want := pairs[name][0], pairs[name][1]
			got, err := format.FormatWithOptions(in, format.Options{File: name})
			if err != nil {
				t.Fatalf("FormatWithOptions(%s) error: %v", name, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("%s differs from golden:\n%s", name, firstDiff(got, want))
			}
			fixed, err := format.FormatWithOptions(want, format.Options{File: name})
			if err != nil {
				t.Fatalf("FormatWithOptions(%s golden) error: %v", name, err)
			}
			if !bytes.Equal(fixed, want) {
				t.Fatalf("%s golden is not a fixed point:\n%s", name, firstDiff(fixed, want))
			}
			if a, b := extractComments(in), extractComments(got); !slices.Equal(a, b) {
				t.Fatalf("%s comments differ:\n  in:  %q\n  out: %q", name, a, b)
			}
		})
	}
}

func TestHeaderPreambleAndEditionDeclarations(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "preamble_pinned_with_attached_import_comment_and_dedup",
			in: `// Copyright 2026
// License header

// Attached to z.proto
import "z.proto";
import "a.proto";
import "a.proto";
`,
			want: `// Copyright 2026
// License header

import "a.proto";
// Attached to z.proto
import "z.proto";
`,
		},
		{
			name: "preamble_before_duplicate_import_still_deduplicates",
			in: `// License header

import "dup.proto";
import "dup.proto";
`,
			want: `// License header

import "dup.proto";
`,
		},
		{
			name: "both_commented_duplicate_imports_preserved",
			in: `// First comment
import "dup.proto";
// Second comment
import "dup.proto";
`,
			want: `// First comment
import "dup.proto";
// Second comment
import "dup.proto";
`,
		},
		{
			name: "uniform_header_blank_lines_and_source_ordered_file_options",
			in: `edition = "2024";
package foo.bar;
import "b.proto";
import option "a_opt.proto";
option (z.opt) = 1;
option java_package = "com.foo";
export enum TopEnum {
  TOP_ENUM_UNSPECIFIED = 0;
}
`,
			want: `edition = "2024";

package foo.bar;

import "b.proto";
import option "a_opt.proto";

option (z.opt) = 1;
option java_package = "com.foo";

export enum TopEnum {
  TOP_ENUM_UNSPECIFIED = 0;
}
`,
		},
		{
			name: "compound_string_in_header_declarations_and_reserved",
			in: `syntax = "proto" "2";
import "dir/" "file.proto";
message M {
  reserved "old_" "a", "b";
}
`,
			want: `syntax =
  "proto"
  "2";

import
  "dir/"
  "file.proto";

message M {
  reserved
    "old_"
    "a", "b";
}
`,
		},
		{
			name: "top_level_commented_vs_uncommented_body_spacing",
			in: `syntax = "proto3";
message A {}
message B {}
// Doc on C
message C {}

message D {}
`,
			want: `syntax = "proto3";

message A {}
message B {}

// Doc on C
message C {}

message D {}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := format.Format([]byte(tc.in))
			if err != nil {
				t.Fatalf("Format error: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("mismatch:\n%s", firstDiff(got, []byte(tc.want)))
			}
			again, err := format.Format(got)
			if err != nil || !bytes.Equal(again, got) {
				t.Fatalf("not idempotent: %v\n%s", err, firstDiff(again, got))
			}
		})
	}
}
