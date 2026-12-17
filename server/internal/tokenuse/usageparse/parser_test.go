package usageparse

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

func claudeLine(id, model, usage string, extra string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-11-17T08:00:00Z"%s,"message":{"id":%q,"model":%q,"role":"assistant","content":[],"usage":%s}}`,
		extra, id, model, usage)
}

// A request is a record at the most its lines say: the first line's usage, then what later lines add (Claude Code up
// to 2.1.306 wrote the output so far on each content block), More; lines that add nothing, Claude Code's own error
// replies and zeros give none.
func TestClaudeParser(t *testing.T) {
	p := ClaudeParser()
	wantNanos := time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC).UnixNano()
	type want struct {
		ok   bool
		key  string
		more bool
		t    wantTok
		fast bool
	}
	for i, c := range []struct {
		line string
		want want
	}{
		{claudeLine("m1", "claude-opus-5-5", `{"input_tokens":3,"cache_read_input_tokens":100,"cache_creation_input_tokens":20,"output_tokens":5,"cache_creation":{"ephemeral_1h_input_tokens":20}}`, ""),
			want{true, "claude:m1", false, wantTok{in: 3, cr: 100, cw: 20, cw1h: 20, out: 5}, false}},
		{claudeLine("m1", "claude-opus-5-5", `{"input_tokens":3,"cache_read_input_tokens":100,"cache_creation_input_tokens":20,"output_tokens":5}`, ""),
			want{}}, // the next content block, the same usage
		{claudeLine("m1", "claude-opus-5-5", `{"input_tokens":3,"cache_read_input_tokens":100,"cache_creation_input_tokens":20,"output_tokens":9}`, ""),
			want{true, "claude:m1", true, wantTok{out: 4}, false}}, // more output on a later block
		{`{"type":"user","timestamp":"2026-11-17T08:00:01Z","message":{"role":"user","content":"the usage"}}`, want{}},
		{claudeLine("m2", "<synthetic>", `{"input_tokens":0,"output_tokens":0}`, ""), want{}},
		{claudeLine("m3", "claude-opus-5-5", `{"input_tokens":2,"output_tokens":9}`, `,"isApiErrorMessage":true`), want{}},
		{claudeLine("m4", "claude-opus-5-5", `{"input_tokens":0,"output_tokens":0}`, ""), want{}},
		{claudeLine("m4", "claude-opus-5-5", `{"input_tokens":1,"output_tokens":2}`, ""), // the request's first usage
			want{true, "claude:m4", false, wantTok{in: 1, out: 2}, false}},
		{claudeLine("", "claude-sonnet-5-5", `{"input_tokens":1,"output_tokens":1,"speed":"fast"}`, `,"isSidechain":true`),
			want{true, "", false, wantTok{in: 1, out: 1}, true}}, // no id: counted as it is
		{claudeLine("", "claude-sonnet-5-5", `{"input_tokens":1,"output_tokens":1}`, ""),
			want{true, "", false, wantTok{in: 1, out: 1}, false}}, // a request of its own again
	} {
		r, ok := p.Line([]byte(c.line))
		got := want{ok, r.Key, r.More, wantTok{in: r.Input, out: r.Output, cr: r.CacheRead, cw: r.CacheWrite, cw1h: r.CacheWrite1h, reas: r.Reasoning}, r.Fast}
		if got != c.want {
			t.Errorf("line %d: %+v, want %+v", i, got, c.want)
		}
		if ok && (r.Agent != tokenuse.Claude || r.TimeNanos != wantNanos) {
			t.Errorf("line %d: agent %q timeNanos %d", i, r.Agent, r.TimeNanos)
		}
	}
}

func codexLine(kind, payload string) string {
	return fmt.Sprintf(`{"timestamp":"2026-11-17T08:00:00.5Z","type":%q,"payload":%s}`, kind, payload)
}

func tokenCount(total, in, cached, write, out, reasoning int) string {
	return codexLine("event_msg", fmt.Sprintf(`{"type":"token_count","info":{"total_token_usage":{"total_tokens":%d},`+
		`"last_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":%d,"output_tokens":%d,"reasoning_output_tokens":%d}}}`,
		total, in, cached, write, out, reasoning))
}

// A grown running total is a request, in the four kinds: input without what was read from or written to the cache;
// a repeated token_count (a rate-limit update) and one without info are none; the model is the latest turn_context's.
func TestCodexParser(t *testing.T) {
	p := CodexParser(tokenuse.Traex)
	for i, c := range []struct {
		line  string
		ok    bool
		model string
		t     wantTok
	}{
		{tokenCount(100, 90, 40, 0, 10, 0), true, "codex", wantTok{in: 50, cr: 40, out: 10}},
		{codexLine("turn_context", `{"model":"gpt-6-codex","cwd":"/w"}`), false, "", wantTok{}},
		{tokenCount(100, 90, 40, 0, 10, 0), false, "", wantTok{}}, // the same total again
		{codexLine("event_msg", `{"type":"token_count","info":null}`), false, "", wantTok{}},
		{tokenCount(1000, 800, 500, 200, 100, 60), true, "gpt-6-codex", wantTok{in: 100, cr: 500, cw: 200, out: 100, reas: 60}},
		{tokenCount(1100, 50, 80, 0, 50, 0), true, "gpt-6-codex", wantTok{cr: 80, out: 50}}, // more cached than input: none fresh
		{codexLine("event_msg", `{"type":"agent_message","message":"token_count"}`), false, "", wantTok{}},
	} {
		r, ok := p.Line([]byte(c.line))
		if ok != c.ok || ok && (r.Model != c.model || !sameTok(r.Tokens, c.t) || r.Agent != tokenuse.Traex || r.More) {
			t.Errorf("line %d: %v %+v, want %v %q %+v", i, ok, r, c.ok, c.model, c.t)
		}
	}
	r, _ := CodexParser(tokenuse.Codex).Line([]byte(tokenCount(5, 5, 0, 0, 0, 0)))
	if r.Key != "codex:2026-11-17T08:00:00.5Z:5" {
		t.Errorf("key %q: the time and the running total", r.Key)
	}
}

// pi and omp: an assistant message's usage with its model; pi's usage entries and omp's model_usage with theirs; a
// compaction's with the session's latest model (pi's model_change, omp's "provider/model"); reasoning is part of the
// output, omp's orchestration tokens are added to their kinds; a failed request's zeros and other entries are none.
func TestPiParser(t *testing.T) {
	p := PiParser(tokenuse.Omp)
	for i, c := range []struct {
		line  string
		ok    bool
		model string
		key   string
		t     wantTok
	}{
		{`{"type":"session","version":3,"id":"s1","timestamp":"2026-11-17T08:00:00.000Z","cwd":"/w"}`, false, "", "", wantTok{}},
		{`{"type":"message","id":"a1b2c3d4","parentId":null,"timestamp":"2026-11-17T08:00:01.000Z","message":{"role":"user","content":"the usage"}}`, false, "", "", wantTok{}},
		{`{"type":"message","id":"e5f6a7b8","parentId":"a1b2c3d4","timestamp":"2026-11-17T08:00:02.000Z","message":{"role":"assistant","model":"model-a","provider":"p",` +
			`"usage":{"input":3,"output":40,"cacheRead":500,"cacheWrite":60,"cacheWrite1h":60,"reasoning":10,"totalTokens":603}}}`,
			true, "model-a", "pi:e5f6a7b8:2026-11-17T08:00:02.000Z", wantTok{in: 3, out: 40, cr: 500, cw: 60, cw1h: 60, reas: 10}},
		{`{"type":"message","id":"c9d0e1f2","timestamp":"2026-11-17T08:00:03.000Z","message":{"role":"assistant","model":"model-a","stopReason":"error",` +
			`"usage":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":0}}}`, false, "", "", wantTok{}},
		{`{"type":"model_usage","id":"u1","timestamp":1763366404000,"purpose":"title","provider":"p","model":"model-s",` +
			`"usage":{"input":7,"output":2,"cacheRead":0,"cacheWrite":0,"reasoningTokens":1,"orchestration":{"input":5,"output":1}}}`,
			true, "model-s", "pi:u1:1763366404000", wantTok{in: 12, out: 3, reas: 1}},
		{`{"type":"model_change","id":"m1","timestamp":"2026-11-17T08:00:05.000Z","model":"p/model-b"}`, false, "", "", wantTok{}},
		{`{"type":"compaction","id":"k1","timestamp":"2026-11-17T08:00:06.000Z","summary":"…","firstKeptEntryId":"a1b2c3d4","tokensBefore":9000,` +
			`"usage":{"input":900,"output":80,"cacheRead":0,"cacheWrite":0}}`, true, "model-b", "pi:k1:2026-11-17T08:00:06.000Z", wantTok{in: 900, out: 80}},
		{`{"type":"model_change","id":"m2","timestamp":"2026-11-17T08:00:07.000Z","provider":"p","modelId":"model-c"}`, false, "", "", wantTok{}},
		{`{"type":"usage","id":"w1","timestamp":"2026-11-17T08:00:08.000Z","kind":"cache_warm","provider":"p","model":"model-c","usage":{"input":1,"output":1,"cacheRead":2000,"cacheWrite":0}}`,
			true, "model-c", "pi:w1:2026-11-17T08:00:08.000Z", wantTok{in: 1, out: 1, cr: 2000}},
		{`{"type":"branch_summary","id":"b1","timestamp":"2026-11-17T08:00:09.000Z","fromId":"e5f6a7b8","summary":"…"}`, false, "", "", wantTok{}},
	} {
		r, ok := p.Line([]byte(c.line))
		if ok != c.ok || ok && (r.Model != c.model || r.Key != c.key || !sameTok(r.Tokens, c.t) || r.Agent != tokenuse.Omp || r.TimeNanos == 0) {
			t.Errorf("line %d: %v %+v, want %v %q %q %+v", i, ok, r, c.ok, c.model, c.key, c.t)
		}
	}
}

// Antigravity (agy): terminal PLANNER_RESPONSE and CHECKPOINT steps carry per-request usage with
// input_tokens exclusive of cache_read_tokens; running steps, unrelated step types, zero-token lines
// and malformed JSON are skipped; CHECKPOINT inherits the latest model when omitted.
func TestAgyParser(t *testing.T) {
	p := NewAgyParser()
	for i, c := range []struct {
		line  string
		ok    bool
		model string
		key   string
		t     wantTok
	}{
		{`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T08:54:17Z","content":"hi"}`,
			false, "", "", wantTok{}},
		{`{"step_index":1,"type":"PLANNER_RESPONSE","status":"RUNNING","created_at":"2026-11-28T08:54:18Z","model":"gemini-4-neon-medium","input_tokens":100,"output_tokens":5}`,
			false, "", "", wantTok{}},
		{`{"step_index":1,"type":"PLANNER_RESPONSE","status":"PENDING","created_at":"2026-11-28T08:54:18Z","model":"gemini-4-neon-medium","input_tokens":100,"output_tokens":5}`,
			false, "", "", wantTok{}},
		{`{"step_index":1,"type":"PLANNER_RESPONSE","status":"IN_PROGRESS","created_at":"2026-11-28T08:54:18Z","model":"gemini-4-neon-medium","input_tokens":100,"output_tokens":5}`,
			false, "", "", wantTok{}},
		{`{"step_index":1,"type":"PLANNER_RESPONSE","status":"QUEUED","created_at":"2026-11-28T08:54:18Z","model":"gemini-4-neon-medium","input_tokens":100,"output_tokens":5}`,
			false, "", "", wantTok{}},
		{`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T08:54:18Z","model":"gemini-4-neon-medium","input_tokens":23514,"cache_read_tokens":0,"output_tokens":795}`,
			true, "gemini-4-neon-medium", "agy:PLANNER_RESPONSE:1:2026-11-28T08:54:18Z:23514:0:0:795",
			wantTok{in: 23514, out: 795}},
		{`{"step_index":7,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T08:54:28Z","model":"gemini-4-neon-medium","input_tokens":7736,"cache_read_tokens":23515,"output_tokens":789}`,
			true, "gemini-4-neon-medium", "agy:PLANNER_RESPONSE:7:2026-11-28T08:54:28Z:7736:23515:0:789",
			wantTok{in: 7736, cr: 23515, out: 789}},
		// CHECKPOINT without model inherits the session's latest PLANNER_RESPONSE model.
		{`{"step_index":85,"type":"CHECKPOINT","status":"DONE","created_at":"2026-11-28T08:55:00Z","input_tokens":3455,"cache_read_tokens":453842,"output_tokens":6775}`,
			true, "gemini-4-neon-medium", "agy:CHECKPOINT:85:2026-11-28T08:55:00Z:3455:453842:0:6775",
			wantTok{in: 3455, cr: 453842, out: 6775}},
		// Nested usage fallback, cache_write_1h raising cache_write, updated_at fallback, bracketed model ignored.
		{`{"step_index":90,"type":"PLANNER_RESPONSE","status":"DONE","updated_at":"2026-11-28T08:56:00Z","model":"<synthetic>","usage":{"input_tokens":10,"cache_read_input_tokens":200,"cache_write_1h_tokens":30,"output_tokens":4}}`,
			true, "", "agy:PLANNER_RESPONSE:90:2026-11-28T08:56:00Z:10:200:30:4",
			wantTok{in: 10, cr: 200, cw: 30, cw1h: 30, out: 4}},
		// Zero-token step and malformed JSON are skipped.
		{`{"step_index":91,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T08:56:05Z","model":"gemini-4-neon-medium","input_tokens":0,"output_tokens":0}`,
			false, "", "", wantTok{}},
		{`{"step_index":92,"type":"PLANNER_RESPONSE", broken`,
			false, "", "", wantTok{}},
		{`{"step_index":93,"type":"GENERIC","status":"DONE","created_at":"2026-11-28T08:56:10Z","content":"PLANNER_RESPONSE"}`,
			false, "", "", wantTok{}},
	} {
		r, ok := p.Line([]byte(c.line))
		if ok != c.ok || ok && (r.Model != c.model || r.Key != c.key || !sameTok(r.Tokens, c.t) || r.Agent != agyAgent || r.TimeNanos == 0) {
			t.Errorf("line %d: %v %+v, want %v %q %q %+v", i, ok, r, c.ok, c.model, c.key, c.t)
		}
	}
}

func TestAgyParserCortexEnumPrefixes(t *testing.T) {
	p := NewAgyParser()
	for i, c := range []struct {
		line  string
		ok    bool
		model string
		key   string
		t     wantTok
	}{
		// Live CORTEX_STEP_STATUS_* steps must be skipped on both fast and slow JSON paths
		// and must not overwrite the tracked session model.
		{`{"step_index":1,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"2026-11-28T08:54:18Z","model":"stale-running-model","input_tokens":100,"output_tokens":5}`,
			false, "", "", wantTok{}},
		{`{"step_index":1,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_PENDING","created_at":"2026-11-28T08:54:18Z","model":"stale-running-model","input_tokens":100,"output_tokens":5}`,
			false, "", "", wantTok{}},
		{`{"step_index":1,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_IN_PROGRESS","created_at":"2026-11-28T08:54:18Z","model":"stale-running-model","input_tokens":100,"output_tokens":5}`,
			false, "", "", wantTok{}},
		{`{"step_index":1,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_QUEUED","created_at":"2026-11-28T08:54:18Z","model":"stale-running-model","input_tokens":100,"output_tokens":5}`,
			false, "", "", wantTok{}},
		{`{"step_index":1,"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":" cortex_step_status_running ","created_at":"2026-11-28T08:54:18Z","model":"stale\/escaped","input_tokens":100,"output_tokens":5}`,
			false, "", "", wantTok{}},
		// Terminal CORTEX_STEP_TYPE_PLANNER_RESPONSE + CORTEX_STEP_STATUS_DONE is counted with canonical key.
		{`{"step_index":1,"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-11-28T08:54:18Z","model":"gemini-4-neon-medium","input_tokens":23514,"cache_read_tokens":1000,"output_tokens":795}`,
			true, "gemini-4-neon-medium", "agy:PLANNER_RESPONSE:1:2026-11-28T08:54:18Z:23514:1000:0:795",
			wantTok{in: 23514, cr: 1000, out: 795}},
		// Terminal CORTEX_STEP_TYPE_CHECKPOINT inherits the session model on both fast and slow paths.
		{`{"step_index":2,"type":"CORTEX_STEP_TYPE_CHECKPOINT","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-11-28T08:55:00Z","input_tokens":3455,"cache_read_tokens":453842,"output_tokens":6775}`,
			true, "gemini-4-neon-medium", "agy:CHECKPOINT:2:2026-11-28T08:55:00Z:3455:453842:0:6775",
			wantTok{in: 3455, cr: 453842, out: 6775}},
		{`{"step_index":3,"type":"CORTEX_STEP_TYPE_CHECKPOINT","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-11-28T08:55:10Z","content":"escaped \"quote\"","input_tokens":120,"output_tokens":30}`,
			true, "gemini-4-neon-medium", "agy:CHECKPOINT:3:2026-11-28T08:55:10Z:120:0:0:30",
			wantTok{in: 120, out: 30}},
		// Escaped JSON forces lineSlow; live CORTEX_STEP_STATUS_RUNNING must still be skipped.
		{`{"step_index":4,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_RUNNING","created_at":"2026-11-28T08:55:20Z","model":"gemini\/escaped","input_tokens":50,"output_tokens":10}`,
			false, "", "", wantTok{}},
		// Unrelated prefixed step type containing PLANNER_RESPONSE text is still skipped.
		{`{"step_index":5,"type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-11-28T08:55:30Z","content":"PLANNER_RESPONSE","input_tokens":50,"output_tokens":10}`,
			false, "", "", wantTok{}},
	} {
		r, ok := p.Line([]byte(c.line))
		if ok != c.ok || ok && (r.Model != c.model || r.Key != c.key || !sameTok(r.Tokens, c.t) || r.Agent != agyAgent || r.TimeNanos == 0) {
			t.Errorf("line %d: %v %+v, want %v %q %q %+v", i, ok, r, c.ok, c.model, c.key, c.t)
		}
	}
}
