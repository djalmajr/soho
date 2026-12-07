package dispatch

import (
	"fmt"
	"strings"
	"testing"
)

// SOH-530: the pure checker that links each expected-behavior entry to a
// mutation naming the same claim ID. The cases pin IDs and line numbers: the
// checker never matches by order, proximity or prefix, and it never reads the
// brief title, fences, quoted lines or other sections as claims.

func TestBriefMutationClaimCoverage(t *testing.T) {
	type testCase struct {
		name               string
		body               string
		aliases            map[string][]string
		want               []mutationClaimMiss
		claimsTruncated    bool
		mutationsTruncated bool
	}
	cases := []testCase{
		{
			name: "matched claims",
			body: `## Expected result
- [E1] The lock stays held until cleanup
- [E2] The lock is released on error
## Mutations
- [E2] Return the lock on the error path
- [E1] Release the lock before cleanup
`,
		},
		{
			name: "one uncovered amid covered",
			body: `## Expected result
- [E1] a
- [E2] b
- [E3] c
## Mutations
- [E1] x
- [E3] z
`,
			want: []mutationClaimMiss{{Line: 3, ID: "E2"}},
		},
		{
			name: "wrong ID covers nothing",
			body: `## Expected result
- [E1] a
## Mutations
- [E2] x
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "ID identity, not prefix",
			body: `## Expected result
- [E1] a
- [E10] b
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 3, ID: "E10"}},
		},
		{
			name: "no result section",
			body: `## Mutations
- [E1] x
`,
		},
		{
			name: "no mutations section",
			body: `## Expected result
- [E1] a
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "result section n/a",
			body: `## Expected result
n/a: no behavior changed
## Mutations
- [E1] x
`,
		},
		{
			name: "duplicate claim ID",
			body: `## Expected result
- [E1] first
- [E1] second
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}, {Line: 3, ID: "E1"}},
		},
		{
			name: "malformed claim IDs",
			body: `## Expected result
- [E01] leading zero
- [e1] lowercase
- [E0] not positive
- [E-1] sign
- [E] no number
- [E1] good
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{
				{Line: 2}, {Line: 3}, {Line: 4}, {Line: 5}, {Line: 6},
			},
		},
		{
			name: "unlabelled bullets and non-claim labels",
			body: `## Expected result
- [note] not a claim
- no label at all
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 2}, {Line: 3}},
		},
		{
			name: "empty mutation",
			body: `## Expected result
- [E1] a
## Mutations
- [E1]
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "empty mutation beside a described one",
			body: `## Expected result
- [E1] a
## Mutations
- [E1]
- [E1] x
`,
		},
		{
			name: "unknown mutation ID",
			body: `## Expected result
- [E1] a
## Mutations
- [E9] x
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "claim without a description",
			body: `## Expected result
- [E1]
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "unstructured prose is one result per paragraph",
			body: `## Expected result
The lock stays held
until cleanup.

- [E1] listed
Trailing prose.
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 2}, {Line: 6}},
		},
		{
			name: "fenced, quoted and other sections are ignored",
			body: "## Expected result\n- [E1] real\n- [E2] real\n```\n- [E3] fenced\n```\n> - [E4] quoted\n## Other\n- [E5] other section\n## Mutations\n- [E1] x\n- [E2] y\n",
		},
		{
			name: "unfenced counterpart is a claim",
			body: `## Expected result
- [E1] real
- [E3] not fenced
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 3, ID: "E3"}},
		},
		{
			name: "mutation in another section does not cover",
			body: `## Expected result
- [E1] real
- [E2] real
## Other
- [E2] mutation in another section
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 3, ID: "E2"}},
		},
		{
			name: "mutation prose and table rows do not cover",
			body: `## Expected result
- [E1] a
## Mutations
[E1] is released before cleanup.
| [E1] table row | case |
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "title is a summary, not a claim",
			body: `# Brief — [E1] the lock stays held

## Mutations
- [E2] Release the lock
`,
			// A title read as a claim would miss E1 at line 1.
		},
		{
			name: "built-in heading aliases",
			body: `## Acceptance
- [E1] a
## Mutações
- [E1] x
`,
		},
		{
			name:    "caller alias",
			body:    "## Entrega\n- [E1] a\n## Mutations\n- [E2] x\n",
			aliases: map[string][]string{"Expected result": {"Entrega"}},
			want:    []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "numbered list items",
			body: `## Expected result
1. [E1] a
## Mutations
1) [E1] x
`,
		},
		{
			name: "commented sample result heading does not satisfy or hide the real section",
			body: `<!--
## Expected result
- [E9] sample
-->
## Expected result
- [E1] real
## Mutations
- [E2] x
`,
			want: []mutationClaimMiss{{Line: 6, ID: "E1"}},
		},
		{
			name: "commented sample mutations heading does not satisfy or hide the real section",
			body: `<!--
## Mutations
- [E9] sample
-->
## Expected result
- [E1] real
## Mutations
- [E1] x
`,
		},
		{
			name: "heading in a comment does not terminate the section",
			body: `## Expected result
- [E1] real
## Mutations
<!--
## Later
- [E1] commented sample
-->
- [E1] real mutation
`,
		},
		{
			name: "fence marker inside a comment stays inert",
			body: `## Expected result
<!--
~~~
- [E2] hidden
-->
- [E1] real
## Mutations
- [E2] x
`,
			want: []mutationClaimMiss{{Line: 6, ID: "E1"}},
		},
		{
			name: "comment opener inside a fence stays inert",
			body: `## Expected result
- [E1] real
~~~
<!--
- [E2] fenced
~~~
- [E3] real after
## Mutations
- [E1] x
- [E3] y
`,
		},
		{
			name: "indented code in Mutations covers no claim",
			body: `## Expected result
- [E1] real
## Mutations

    - [E1] sample

- [E2] unrelated
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "indented code in Expected result is not a claim or prose",
			body: `## Expected result
- [E1] real

    - [E2] sample
    prose sample

## Mutations
- [E1] x
`,
		},
		{
			name: "indented fence sample opens no comment",
			body: `## Expected result

    ~~~
    <!--
    - [E2] hidden sample
    ~~~

- [E1] real
## Mutations
- [E2] x
`,
			want: []mutationClaimMiss{{Line: 8, ID: "E1"}},
		},
		{
			name: "nested supporting list item covers no claim",
			body: `## Expected result
- [E1] real
## Mutations
- [E2] top-level
    - [E1] nested support
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "a bullet after an inline comment is not an entry",
			body: `## Expected result
- [E1] real
## Mutations
<!-- sample -->    - [E1] inline comment residue
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "leading n/a does not hide a later claim",
			body: `## Expected result
n/a: no change
- [E1] actual behavior
## Mutations
`,
			want: []mutationClaimMiss{{Line: 3, ID: "E1"}},
		},
		{
			name: "leading n/a is not itself a claim",
			body: `## Expected result
n/a: no change
- [E1] covered
## Mutations
- [E1] x
`,
		},
		{
			name: "leading n/a does not hide a later mutation",
			body: `## Expected result
- [E1] real
## Mutations
n/a: nothing mutated
- [E1] real mutation
`,
		},
		{
			name: "sole n/a survives blank and hidden lines",
			body: `## Expected result

<!-- sample -->
n/a: no behavior changed

## Mutations
- [E1] x
`,
		},
		{
			name: "invalid standalone n/a does not exempt",
			body: `## Expected result
n/a:
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 2}},
		},
		{
			name: "repeated n/a is not one exemption",
			body: `## Expected result

n/a: first exemption
<!-- hidden -->
n/a: second exemption

## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 3}},
		},
		{
			name: "repeated n/a across a fence is not one exemption",
			body: `## Expected result
n/a: first
~~~
n/a: hidden
~~~
n/a: second
## Mutations
`,
			want: []mutationClaimMiss{{Line: 2}},
		},
		{
			name: "repeated n/a across a quoted example is not one exemption",
			body: `## Expected result
n/a: first
> quoted example
n/a: second
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 2}},
		},
		{
			name: "repeated n/a across a subordinate heading is not one exemption",
			body: `## Expected result
n/a: first
### Subordinate heading
n/a: second
## Mutations
`,
			want: []mutationClaimMiss{{Line: 2}},
		},
		{
			name: "repeated n/a across an indented example is not one exemption",
			body: `## Expected result
n/a: first

    indented example

n/a: second
## Mutations
`,
			want: []mutationClaimMiss{{Line: 2}},
		},
		{
			name: "same-level heading ends the section before the second n/a",
			body: `## Expected result
n/a: first
## Other
n/a: second
## Mutations
- [E1] x
`,
		},
		{
			name: "intervening claim keeps normal coverage",
			body: `## Expected result
n/a: first
- [E1] real claim
n/a: second
## Mutations
- [E1] x
`,
		},
		{
			name: "intervening prose is the result, not the markers",
			body: `## Expected result
n/a: first
prose between markers
n/a: second
## Mutations
`,
			want: []mutationClaimMiss{{Line: 3}},
		},
		{
			name: "sole n/a survives a fence",
			body: `## Expected result
~~~
n/a: hidden sample
~~~
n/a: no behavior changed
## Mutations
- [E1] x
`,
		},
		{
			name: "n/a between claims neither hides nor creates one",
			body: `## Expected result
- [E1] covered
n/a: no change here
- [E2] uncovered
## Mutations
- [E1] x
`,
			want: []mutationClaimMiss{{Line: 4, ID: "E2"}},
		},
		{
			name: "repeated n/a in mutations covers nothing",
			body: `## Expected result
- [E1] real
## Mutations
n/a: first
n/a: second
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "indented section headings open with the existing aliases",
			body: `  ## Acceptance
- [E1] a
   ## Mutações
- [E2] x
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "indented heading ends a same-level section",
			body: `## Expected result
- [E1] claim
## Mutations
- [E2] unrelated
  ## Other
- [E1] in another section
`,
			want: []mutationClaimMiss{{Line: 2, ID: "E1"}},
		},
		{
			name: "indented code heading does not end a section",
			body: `## Expected result
- [E1] claim
## Mutations
- [E1] real mutation

    ## Other

- [E2] still in mutations
`,
		},
	}
	// Bound cases, built so the expected misses are exact: the inventory
	// keeps the first 64 attempted entries of each section.
	numbered := func(from, to int, format string) []string {
		var lines []string
		for i := from; i <= to; i++ {
			lines = append(lines, fmt.Sprintf(format, i, i))
		}
		return lines
	}
	{
		lines := []string{"## Expected result"}
		lines = append(lines, numbered(1, 70, "- [E%d] behavior %d")...)
		lines = append(lines, "## Mutations")
		lines = append(lines, numbered(1, 70, "- [E%d] mutation %d")...)
		cases = append(cases, testCase{
			name:               "bound signals truncation of both sections",
			body:               strings.Join(lines, "\n"),
			claimsTruncated:    true,
			mutationsTruncated: true,
		})
	}
	{
		lines := []string{"## Expected result", "- [E1] a", "## Mutations"}
		lines = append(lines, numbered(2, 65, "- [E%d] mutation %d")...)
		lines = append(lines, "- [E1] mutation 1")
		cases = append(cases, testCase{
			name:               "bound hides the 65th mutation",
			body:               strings.Join(lines, "\n"),
			want:               []mutationClaimMiss{{Line: 2, ID: "E1"}},
			mutationsTruncated: true,
		})
	}
	{
		lines := []string{"## Expected result"}
		lines = append(lines, numbered(1, 70, "- [E%d] behavior %d")...)
		lines = append(lines, "## Mutations", "- [E1] mutation 1")
		var want []mutationClaimMiss
		for i := 2; i <= 64; i++ {
			want = append(want, mutationClaimMiss{Line: i + 1, ID: fmt.Sprintf("E%d", i)})
		}
		cases = append(cases, testCase{
			name:            "bound keeps 64 claims and hides the rest",
			body:            strings.Join(lines, "\n"),
			want:            want,
			claimsTruncated: true,
		})
	}
	{
		lines := []string{"## Expected result"}
		lines = append(lines, numbered(1, 64, "- [E%d] behavior %d")...)
		lines = append(lines, "## Mutations")
		lines = append(lines, numbered(1, 64, "- [E%d] mutation %d")...)
		cases = append(cases, testCase{
			name: "bound exact 64 is not truncated",
			body: strings.Join(lines, "\n"),
		})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := briefMutationClaimCoverage(tc.body, tc.aliases)
			if len(got.Uncovered) != len(tc.want) {
				t.Fatalf("Uncovered = %+v, want %+v", got.Uncovered, tc.want)
			}
			for i, want := range tc.want {
				if got.Uncovered[i] != want {
					t.Fatalf("Uncovered[%d] = %+v, want %+v (all: %+v)", i, got.Uncovered[i], want, got.Uncovered)
				}
			}
			if got.ClaimsTruncated != tc.claimsTruncated {
				t.Fatalf("ClaimsTruncated = %v, want %v", got.ClaimsTruncated, tc.claimsTruncated)
			}
			if got.MutationsTruncated != tc.mutationsTruncated {
				t.Fatalf("MutationsTruncated = %v, want %v", got.MutationsTruncated, tc.mutationsTruncated)
			}
		})
	}
}
