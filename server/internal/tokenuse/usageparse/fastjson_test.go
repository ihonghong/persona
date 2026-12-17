package usageparse

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

type wantTok struct {
	in, out, cr, cw, cw1h, reas int64
}

func sameTok(got tokenuse.Tokens, want wantTok) bool {
	return got.Input == want.in && got.Output == want.out &&
		got.CacheRead == want.cr && got.CacheWrite == want.cw &&
		got.CacheWrite1h == want.cw1h && got.Reasoning == want.reas
}

func TestFastJSONEdgeCasesClaude(t *testing.T) {
	bigText := strings.Repeat(`line with \"escaped\" quotes, \\backslash, \u003cscript\u003e, and prose. `, 200)
	cases := []struct {
		line  string
		ok    bool
		id    string
		model string
		tok   wantTok
		fast  bool
		ts    time.Time
	}{
		{
			line:  `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","content":"` + bigText + `","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":3,"cache_read_input_tokens":100,"cache_creation_input_tokens":20,"output_tokens":5,"cache_creation":{"ephemeral_1h_input_tokens":20}}}}`,
			ok:    true,
			id:    "m1",
			model: "claude-opus-5-5",
			tok:   wantTok{in: 3, cr: 100, cw: 20, cw1h: 20, out: 5},
			ts:    time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC),
		},
		{
			line:  `{"type":"assistant","timestamp":"2026-11-17T16:00:00.123456789+08:00","message":{"id":"m3","model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":20,"speed":"fast"}}}`,
			ok:    true,
			id:    "m3",
			model: "claude-opus-5-5",
			tok:   wantTok{in: 10, out: 20},
			fast:  true,
			ts:    time.Date(2026, 11, 17, 8, 0, 0, 123456789, time.UTC),
		},
		{
			line:  `{"type":"assistant","timestamp":null,"message":{"id":"m4","model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":2,"cache_creation":null}}}`,
			ok:    true,
			id:    "m4",
			model: "claude-opus-5-5",
			tok:   wantTok{in: 1, out: 2},
		},
		{
			line:  `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"m5","model":"claude-opus-5-5","usage":null}}`,
			ok:    false,
			id:    "m5",
			model: "claude-opus-5-5",
			ts:    time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC),
		},
		{
			line:  `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"m6","model":"<synthetic>","usage":{"input_tokens":1,"output_tokens":1}}}`,
			ok:    false,
			id:    "m6",
			model: "<synthetic>",
			ts:    time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC),
		},
		{
			line:  `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","isApiErrorMessage":true,"message":{"id":"m7","model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":1}}}`,
			ok:    false,
			id:    "m7",
			model: "claude-opus-5-5",
			ts:    time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC),
		},
		// Escaped id/model fallback to json.Unmarshal.
		{
			line:  `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"m\u0038","model":"claude\/opus","usage":{"input_tokens":4,"output_tokens":5}}}`,
			ok:    true,
			id:    "m8",
			model: "claude/opus",
			tok:   wantTok{in: 4, out: 5},
			ts:    time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC),
		},
		// Deeply nested skipped payload (>64 levels) triggering fallback.
		{
			line:  `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","nested":` + strings.Repeat("[", 70) + "0" + strings.Repeat("]", 70) + `,"message":{"id":"m12","model":"claude-opus-5-5","usage":{"input_tokens":7,"output_tokens":8}}}`,
			ok:    true,
			id:    "m12",
			model: "claude-opus-5-5",
			tok:   wantTok{in: 7, out: 8},
			ts:    time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC),
		},
		// Invalid timestamp, truncated JSON, trailing garbage, non-leap Feb 29.
		{line: `{"type":"assistant","timestamp":"2026-02-29T00:00:00Z","message":{"id":"bad","model":"m","usage":{"input_tokens":1,"output_tokens":1}}}`, ok: false},
		{line: `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"bad","model":"m","usage":{"input_tokens":1,"output_tokens":1}}`, ok: false},
		{line: `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":{"id":"bad","model":"m","usage":{"input_tokens":1,"output_tokens":1}}} junk`, ok: false},
		{line: `{"type":"assistant","timestamp":"2026-11-17T08:00:00Z","message":null}`, ok: false},
	}
	for i, c := range cases {
		ts, id, model, tok, fast, ok := claudeReply([]byte(c.line))
		if ok != c.ok || id != c.id || model != c.model || !sameTok(tok, c.tok) || fast != c.fast || !ts.Equal(c.ts) {
			t.Errorf("case %d: got (%v,%q,%q,%+v,%v,%v), want (%v,%q,%q,%+v,%v,%v)",
				i, ts, id, model, tok, fast, ok, c.ts, c.id, c.model, c.tok, c.fast, c.ok)
		}
	}
}

func TestFastJSONEdgeCasesCodexAgyPi(t *testing.T) {
	// Codex: skipped complex objects, escaped model fallback, null payload, truncated JSON.
	cp := CodexParser(tokenuse.Codex)
	if _, ok := cp.Line([]byte(`{"timestamp":"2026-11-17T08:00:00Z","type":"turn_context","payload":{"model":"gpt\/escaped","extra":[1,-2.5e+1,true,false,null]}}`)); ok {
		t.Fatal("turn_context must return false")
	}
	if r, ok := cp.Line([]byte(`{"timestamp":"2026-11-17T08:00:01.5Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":500},"last_token_usage":{"input_tokens":200,"cached_input_tokens":50,"cache_write_input_tokens":20,"output_tokens":40,"reasoning_output_tokens":15}},"rate_limits":{"primary":{"used_percent":12.5}}}}`)); !ok || r.Model != "gpt/escaped" || !sameTok(r.Tokens, wantTok{in: 130, cr: 50, cw: 20, out: 40, reas: 15}) {
		t.Fatalf("codex = (%+v, %v)", r, ok)
	}
	if _, ok := cp.Line([]byte(`{"timestamp":"2026-11-17T08:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":600}}`)); ok {
		t.Fatal("truncated codex line must return false")
	}

	// AGY: null step_index, offset timestamp, escaped model fallback, truncated JSON.
	ap := NewAgyParser()
	if r, ok := ap.Line([]byte(`{"step_index":null,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T16:54:18+08:00","model":"gemini\/escaped","thinking":"quote \"here\"","input_tokens":10,"output_tokens":5}`)); !ok || r.Model != "gemini/escaped" || r.Key != "agy:PLANNER_RESPONSE:-:2026-11-28T16:54:18+08:00:10:0:0:5" {
		t.Fatalf("agy = (%+v, %v)", r, ok)
	}
	if _, ok := ap.Line([]byte(`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T08:54:19Z","input_tokens":10,"output_tokens":5`)); ok {
		t.Fatal("truncated agy line must return false")
	}

	// Pi: integer timestamp, string timestamp, orchestration, null orchestration, escaped model, truncated JSON.
	pp := PiParser(tokenuse.Omp)
	if r, ok := pp.Line([]byte(`{"type":"model_usage","id":"u1","timestamp":1763366404000,"model":"m\/escaped","usage":{"input":7,"output":2,"reasoningTokens":1,"orchestration":{"input":5,"cacheRead":3,"output":1}}}`)); !ok || r.Model != "m/escaped" || !sameTok(r.Tokens, wantTok{in: 12, cr: 3, out: 3, reas: 1}) {
		t.Fatalf("pi = (%+v, %v)", r, ok)
	}
	if _, ok := pp.Line([]byte(`{"type":"usage","id":"bad","timestamp":1763366404000,"usage":{"input":1`)); ok {
		t.Fatal("truncated pi line must return false")
	}
}

func BenchmarkClaudeReplyLargeLine(b *testing.B) {
	payload := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 600) // ~27 KB
	line := []byte(fmt.Sprintf(`{"type":"assistant","uuid":"u1","parentUuid":"u0","timestamp":"2026-11-17T08:00:00.123Z","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"thinking","thinking":%q,"signature":"sig123"},{"type":"text","text":%q}],"usage":{"input_tokens":1200,"cache_read_input_tokens":45000,"cache_creation_input_tokens":300,"output_tokens":850,"cache_creation":{"ephemeral_1h_input_tokens":300}}}}`, payload, payload))

	b.Run("FastScanner", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			_, _, _, _, _, ok := claudeReply(line)
			if !ok {
				b.Fatal("expected ok")
			}
		}
	})
	b.Run("StdlibUnmarshalBaseline", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			var e struct {
				Type      string    `json:"type"`
				Timestamp time.Time `json:"timestamp"`
				APIError  bool      `json:"isApiErrorMessage"`
				Message   *struct {
					ID    string                `json:"id"`
					Model string                `json:"model"`
					Usage *tokenuse.ClaudeUsage `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &e) != nil || e.Type != "assistant" || e.Message == nil {
				b.Fatal("expected ok")
			}
		}
	})
}

func BenchmarkAgyLineLargeStep(b *testing.B) {
	payload := strings.Repeat("thinking step detail and tool output summary ", 600) // ~27 KB
	line := []byte(fmt.Sprintf(`{"step_index":42,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T08:54:18.250Z","model":"gemini-4-neon-medium","thinking":%q,"content":%q,"tool_calls":[{"name":"read_file","args":{"Path":"a.go","StartLine":1,"EndLine":200}}],"input_tokens":23514,"cache_read_tokens":41000,"output_tokens":795}`, payload, payload))

	b.Run("FastScanner", func(b *testing.B) {
		p := NewAgyParser()
		b.ReportAllocs()
		for range b.N {
			if _, ok := p.Line(line); !ok {
				b.Fatal("expected ok")
			}
		}
	})
	b.Run("StdlibUnmarshalBaseline", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			var e struct {
				Index        *int   `json:"step_index"`
				Type         string `json:"type"`
				Status       string `json:"status"`
				CreatedAt    string `json:"created_at"`
				Model        string `json:"model"`
				InputTokens  int64  `json:"input_tokens"`
				OutputTokens int64  `json:"output_tokens"`
			}
			if json.Unmarshal(line, &e) != nil || e.Type != "PLANNER_RESPONSE" {
				b.Fatal("expected ok")
			}
		}
	})
}

func BenchmarkCodexTokenCount(b *testing.B) {
	line := []byte(`{"timestamp":"2026-11-17T08:00:01.5Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":12000,"cached_input_tokens":8000,"output_tokens":900,"reasoning_output_tokens":200,"total_tokens":12900},"last_token_usage":{"input_tokens":1200,"cached_input_tokens":800,"cache_write_input_tokens":100,"output_tokens":90,"reasoning_output_tokens":20,"total_tokens":1290},"model_context_window":272000},"rate_limits":{"primary":{"used_percent":14.5,"window_minutes":300,"resets_at":1790000000}}}}`)
	b.Run("FastScanner", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			p := CodexParser(tokenuse.Codex)
			if _, ok := p.Line(line); !ok {
				b.Fatal("expected ok")
			}
		}
	})
	b.Run("StdlibUnmarshalBaseline", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			var l struct {
				Timestamp time.Time `json:"timestamp"`
				Type      string    `json:"type"`
				Payload   struct {
					Type  string              `json:"type"`
					Model string              `json:"model"`
					Info  *tokenuse.CodexInfo `json:"info"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &l) != nil || l.Payload.Info == nil {
				b.Fatal("expected ok")
			}
		}
	})
}
