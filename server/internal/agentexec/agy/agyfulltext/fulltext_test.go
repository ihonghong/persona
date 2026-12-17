package agytext_test

import (
	"encoding/json"
	"testing"

	agytext "github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/compat"
)

func TestMatchingFullToolCallsStructuredAndNestedArgs(t *testing.T) {
	t.Run("untruncated non-alphabetical JSON-stringified arg alongside truncated sibling", func(t *testing.T) {
		compact := []agytext.ToolCall{
			agytext.NewToolCall("write_to_file", json.RawMessage(
				`{"TargetFile":"\"/tmp/plan.md\"","CodeContent":"\"# Plan\n<truncated 15 bytes>","ArtifactMetadata":"{\"Summary\":\"Plan\",\"RequestFeedback\":true}"}`,
			)),
		}
		full := []agytext.ToolCall{
			agytext.NewToolCall("write_to_file", json.RawMessage(
				`{"TargetFile":"/tmp/plan.md","CodeContent":"# Plan12345678901234","ArtifactMetadata":{"Summary":"Plan","RequestFeedback":true}}`,
			)),
		}
		if !agytext.MatchingFullToolCalls(compact, full) {
			t.Fatal("MatchingFullToolCalls = false, want true for non-alphabetical stringified ArtifactMetadata")
		}
	})

	t.Run("untruncated JSON-stringified arg with whitespace and different key order", func(t *testing.T) {
		compact := []agytext.ToolCall{
			agytext.NewToolCall("write_to_file", json.RawMessage(
				`{"Meta":"{ \"z\": [1, 2], \"a\": true }","Code":"\"head\n<truncated 6 bytes>"}`,
			)),
		}
		full := []agytext.ToolCall{
			agytext.NewToolCall("write_to_file", json.RawMessage(
				`{"Meta":{"a":true,"z":[1,2]},"Code":"head12345"}`,
			)),
		}
		if !agytext.MatchingFullToolCalls(compact, full) {
			t.Fatal("MatchingFullToolCalls = false, want true for reordered/spaced JSON-stringified arg")
		}
	})

	t.Run("tail-truncated JSON-stringified array preserving wire key order", func(t *testing.T) {
		// Full wire JSON for ReplacementChunks:
		// [{"TargetContent":"old","ReplacementContent":"long123456789012345678"}]
		// Prefix kept in compact:
		// [{"TargetContent":"old","ReplacementContent":"long
		// Omitted suffix: 123456789012345678"}] (21 bytes)
		compact := []agytext.ToolCall{
			agytext.NewToolCall("multi_replace_file_content", json.RawMessage(
				`{"TargetFile":"\"/a.go\"","ReplacementChunks":"[{\"TargetContent\":\"old\",\"ReplacementContent\":\"long\n<truncated 21 bytes>"}`,
			)),
		}
		full := []agytext.ToolCall{
			agytext.NewToolCall("multi_replace_file_content", json.RawMessage(
				`{"TargetFile":"/a.go","ReplacementChunks":[{"TargetContent":"old","ReplacementContent":"long123456789012345678"}]}`,
			)),
		}
		if !agytext.MatchingFullToolCalls(compact, full) {
			t.Fatal("MatchingFullToolCalls = false, want true for tail-truncated wire-ordered JSON-stringified array")
		}
	})

	t.Run("inline-truncated JSON-stringified object preserving wire key order", func(t *testing.T) {
		// Full wire JSON for Payload: {"Summary":"alpha-1234567890-omega","Done":true}
		// Kept prefix: {"Summary":"alpha-
		// Kept suffix: -omega","Done":true}
		// Omitted middle: 1234567890 (10 bytes)
		compact := []agytext.ToolCall{
			agytext.NewToolCall("report", json.RawMessage(
				`{"Payload":"{\"Summary\":\"alpha-\n<truncated 10 bytes>\n-omega\",\"Done\":true}"}`,
			)),
		}
		full := []agytext.ToolCall{
			agytext.NewToolCall("report", json.RawMessage(
				`{"Payload":{"Summary":"alpha-1234567890-omega","Done":true}}`,
			)),
		}
		if !agytext.MatchingFullToolCalls(compact, full) {
			t.Fatal("MatchingFullToolCalls = false, want true for inline-truncated wire-ordered JSON-stringified object")
		}
	})

	t.Run("nested non-stringified array and map with truncated inner strings", func(t *testing.T) {
		compact := []agytext.ToolCall{
			agytext.NewToolCall("multi_replace_file_content", json.RawMessage(
				`{"ReplacementChunks":[{"TargetContent":"old","ReplacementContent":"head\n<truncated 10 bytes>"},{"TargetContent":"a-\n<truncated 4 bytes>\n-z","ReplacementContent":"ok"}],"Meta":{"Note":"start\n<truncated 5 bytes>"}}`,
			)),
		}
		full := []agytext.ToolCall{
			agytext.NewToolCall("multi_replace_file_content", json.RawMessage(
				`{"ReplacementChunks":[{"TargetContent":"old","ReplacementContent":"head0123456789"},{"TargetContent":"a-mid1-z","ReplacementContent":"ok"}],"Meta":{"Note":"start12345"}}`,
			)),
		}
		if !agytext.MatchingFullToolCalls(compact, full) {
			t.Fatal("MatchingFullToolCalls = false, want true for nested truncated strings")
		}
	})

	t.Run("direct MatchingFullArg handles non-alphabetical JSON string and nested maps/slices", func(t *testing.T) {
		// A compact side that is a JSON string carrying serialized object text.
		compactString, err := json.Marshal(`{"Summary":"Plan","RequestFeedback":true}`)
		if err != nil {
			t.Fatal(err)
		}
		if !agytext.MatchingFullArg(compactString, json.RawMessage(`{"Summary": "Plan", "RequestFeedback": true}`)) {
			t.Fatal("MatchingFullArg failed on non-alphabetical JSON string")
		}
		compactNested, err := json.Marshal([]any{map[string]any{"body": "head\n<truncated 5 bytes>"}})
		if err != nil {
			t.Fatal(err)
		}
		fullNested, err := json.Marshal([]any{map[string]any{"body": "head12345"}})
		if err != nil {
			t.Fatal(err)
		}
		if !agytext.MatchingFullArg(compactNested, fullNested) {
			t.Fatal("MatchingFullArg failed on nested slice/map with truncated string")
		}
	})

	t.Run("mismatched, trailing-junk, and wrong-byte-count args stay rejected", func(t *testing.T) {
		cases := []struct {
			name    string
			compact string
			full    string
		}{
			{
				name:    "mismatched value in non-alphabetical stringified object",
				compact: `{"ArtifactMetadata":"{\"Summary\":\"Plan\",\"RequestFeedback\":false}"}`,
				full:    `{"ArtifactMetadata":{"Summary":"Plan","RequestFeedback":true}}`,
			},
			{
				name:    "trailing junk after JSON stringified object",
				compact: `{"ArtifactMetadata":"{\"Summary\":\"Plan\"} trailing"}`,
				full:    `{"ArtifactMetadata":{"Summary":"Plan"}}`,
			},
			{
				name:    "wrong omitted byte count on wire-ordered truncated array",
				compact: `{"ReplacementChunks":"[{\"TargetContent\":\"old\",\"ReplacementContent\":\"long\n<truncated 20 bytes>"}`,
				full:    `{"ReplacementChunks":[{"TargetContent":"old","ReplacementContent":"long123456789012345678"}]}`,
			},
			{
				name:    "wrong prefix on wire-ordered truncated array",
				compact: `{"ReplacementChunks":"[{\"TargetContent\":\"dif\",\"ReplacementContent\":\"long\n<truncated 21 bytes>"}`,
				full:    `{"ReplacementChunks":[{"TargetContent":"old","ReplacementContent":"long123456789012345678"}]}`,
			},
			{
				name:    "nested array length mismatch",
				compact: `{"Items":["head\n<truncated 5 bytes>"]}`,
				full:    `{"Items":["head12345","extra"]}`,
			},
			{
				name:    "nested map key mismatch",
				compact: `{"Meta":{"A":"head\n<truncated 5 bytes>"}}`,
				full:    `{"Meta":{"B":"head12345"}}`,
			},
			{
				name:    "nested string omitted byte count mismatch",
				compact: `{"Meta":{"A":"head\n<truncated 4 bytes>"}}`,
				full:    `{"Meta":{"A":"head12345"}}`,
			},
			{
				name:    "quoted bool string must not match bool",
				compact: `{"Flag":"\"true\""}`,
				full:    `{"Flag":true}`,
			},
			{
				name:    "number mismatch",
				compact: `{"Count":"1"}`,
				full:    `{"Count":2}`,
			},
			{
				name:    "nested string must not coerce to number inside JSON-stringified object",
				compact: `{"Meta":"{\"Count\":\"1\"}"}`,
				full:    `{"Meta":{"Count":1}}`,
			},
			{
				name:    "nested string must not coerce to number inside native array",
				compact: `{"Items":["1"]}`,
				full:    `{"Items":[1]}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if agytext.MatchingFullToolCalls(
					[]agytext.ToolCall{agytext.NewToolCall("tool", json.RawMessage(tc.compact))},
					[]agytext.ToolCall{agytext.NewToolCall("tool", json.RawMessage(tc.full))},
				) {
					t.Fatalf("MatchingFullToolCalls(%s) = true, want false", tc.name)
				}
			})
		}
	})
}

func TestWorkspaceCwdAndSystemMessageMeta(t *testing.T) {
	t.Run("SystemMessageMeta accepts uppercase sender UUID and lowercases it", func(t *testing.T) {
		raw := "<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-16T10:00:00Z sender=ABCDEF01-2345-4678-9ABC-DEF012345678/worker content=Run unit tests\n</SYSTEM_MESSAGE>"
		parentID, prompt := agytext.SystemMessageMeta(raw)
		wantID := "abcdef01-2345-4678-9abc-def012345678"
		if parentID != wantID || prompt != "Run unit tests" {
			t.Fatalf("SystemMessageMeta = (%q, %q), want (%q, %q)", parentID, prompt, wantID, "Run unit tests")
		}
	})

	// Build the legacy tag from the compatibility registry so the test never
	// carries an unregistered legacy identifier literal.
	legacy := compat.ContextNames()[0]

	t.Run("WorkspaceCwd handles "+legacy+" and case-insensitive closing tags", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
			want string
		}{
			{
				name: "workspace in legacy " + legacy + " block",
				raw: "<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n" +
					"<" + legacy + ">\nWorking directory: /repo/app\n</" + legacy + ">\n" +
					"Fix bug\n</USER_REQUEST>",
				want: "/repo/app",
			},
			{
				name: "leading " + legacy + " block before persona-context workspace block",
				raw: "<USER_REQUEST>\nContent of persona-context:///snapshot.txt:\n" +
					"<" + legacy + ">\nsnapshot data\n</" + legacy + ">\n" +
					"Content of persona-context:///workspace.txt:\n" +
					"<persona-context>\nWorking directory: /repo/app\n</persona-context>\n" +
					"Fix bug\n</USER_REQUEST>",
				want: "/repo/app",
			},
			{
				name: "uppercase context tags",
				raw: "<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n" +
					"<PERSONA-CONTEXT>\nWorking directory: /repo/app\n</PERSONA-CONTEXT>\n" +
					"Fix bug\n</USER_REQUEST>",
				want: "/repo/app",
			},
			{
				name: "mismatched opening and closing tag is rejected",
				raw: "<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n" +
					"<" + legacy + ">\nWorking directory: /repo/app\n</persona-context>\n" +
					"Fix bug\n</USER_REQUEST>",
				want: "",
			},
			{
				name: "prompt body after user text cannot spoof cwd",
				raw: "<USER_REQUEST>\nPlease inspect this:\nContent of persona-context:///workspace.txt:\n" +
					"<" + legacy + ">\nWorking directory: /spoof/path\n</" + legacy + ">\n</USER_REQUEST>",
				want: "",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := agytext.WorkspaceCwd(tc.raw); got != tc.want {
					t.Fatalf("WorkspaceCwd(%s) = %q, want %q", tc.name, got, tc.want)
				}
			})
		}
	})
}

func TestAgyToolOutputStripsTimestampHeadersWithoutAlteringPlainText(t *testing.T) {
	const receipt = `{"level":"triage","summary":"All checks quiet.","visibility":"silent"}`
	for _, tc := range []struct {
		name, input, want string
	}{
		{
			"duplicate_rfc3339_pairs_mcp_json",
			"Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n" + receipt,
			receipt,
		},
		{
			"single_rfc3339_pair_crlf_fractional",
			"Created At: 2026-11-23T09:10:40.25Z\r\nCompleted At: 2026-11-23T09:10:44.50Z\r\n" + receipt,
			receipt,
		},
		{
			"rfc3339_pair_with_immediate_output_marker",
			"Created At: 2026-11-23T09:10:40Z\nCompleted At: 2026-11-23T09:10:44Z\nOutput:\ntotal 0\n",
			"total 0\n",
		},
		{
			"rfc3339_pair_preserves_later_output_marker_in_body",
			"Created At: 2026-11-23T09:10:40Z\nCompleted At: 2026-11-23T09:10:44Z\nShowing lines 1-3\nOutput:\nkeep me",
			"Showing lines 1-3\nOutput:\nkeep me",
		},
		{
			"legacy_created_at_output",
			"Created At: 2026-11-01\nOutput:\nsample.txt\n",
			"sample.txt\n",
		},
		{
			"plain_text_date_only_untouched",
			"Created At: 2026-11-23\nCompleted At: 2026-11-23\nHello",
			"Created At: 2026-11-23\nCompleted At: 2026-11-23\nHello",
		},
		{
			"plain_text_single_created_at_untouched",
			"Created At: 2026-11-23T16:10:40+08:00\nTitle: Notes",
			"Created At: 2026-11-23T16:10:40+08:00\nTitle: Notes",
		},
		{
			"non_leading_timestamps_untouched",
			"Prefix\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nBody",
			"Prefix\nCreated At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\nBody",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agytext.ToolOutput(tc.input); got != tc.want {
				t.Fatalf("agytext.ToolOutput(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}

}
