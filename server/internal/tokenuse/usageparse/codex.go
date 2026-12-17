package usageparse

import (
	"bytes"
	"encoding/json"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

// Codex and the CLIs that write its rollouts (traex) end each model request with an event_msg token_count. This
// adapter parses those rollout lines into the core tokenuse model.

var (
	tokenCountMark  = []byte(`"token_count"`)
	turnContextMark = []byte(`"turn_context"`)
)

// CodexParser reads a rollout of agent's (Codex, or a CLI that writes its rollouts): a record for each request.
func CodexParser(agent string) tokenuse.Parser { return &codexParser{agent: agent} }

type codexParser struct {
	agent string
	model string // the latest turn_context's
	total tokenuse.CodexTotal
}

func (p *codexParser) Line(line []byte) (tokenuse.Record, bool) {
	if !bytes.Contains(line, tokenCountMark) && !bytes.Contains(line, turnContextMark) {
		return tokenuse.NewRecord(), false
	}
	if rec, ok, handled := codexLineFast(p, line); handled {
		return rec, ok
	}
	return codexLineSlow(p, line)
}

func codexLineSlow(p *codexParser, line []byte) (tokenuse.Record, bool) {
	var l struct {
		Timestamp time.Time `json:"timestamp"`
		Type      string    `json:"type"`
		Payload   struct {
			Type  string              `json:"type"`
			Model string              `json:"model"`
			Info  *tokenuse.CodexInfo `json:"info"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &l) != nil {
		return tokenuse.NewRecord(), false
	}
	return finishCodex(p, l.Timestamp, l.Type, l.Payload.Type, l.Payload.Model, l.Payload.Info)
}

func finishCodex(p *codexParser, ts time.Time, outerType, payloadType, payloadModel string, info *tokenuse.CodexInfo) (tokenuse.Record, bool) {
	if outerType == "turn_context" {
		if payloadModel != "" {
			p.model = payloadModel
		}
		return tokenuse.NewRecord(), false
	}
	if payloadType != "token_count" || info == nil || !p.total.Grew(info.Total.Total) {
		return tokenuse.NewRecord(), false
	}
	model := p.model
	if model == "" {
		model = tokenuse.Codex
	}
	// The time and the running total name the request: a fork's copy of it has both.
	var buf [96]byte
	kb := append(buf[:0], "codex:"...)
	kb = ts.UTC().AppendFormat(kb, time.RFC3339Nano)
	kb = append(kb, ':')
	kb = strconv.AppendInt(kb, info.Total.Total, 10)
	r := tokenuse.NewRecord()
	r.TimeNanos = timeNanos(ts)
	r.Agent = p.agent
	r.Model = model
	r.Key = string(kb)
	r.Tokens = info.Last.Tokens()
	return r, true
}

func codexLineFast(p *codexParser, line []byte) (tokenuse.Record, bool, bool) {
	i, okObj := jsonEnterObject(line, 0)
	if !okObj {
		return tokenuse.NewRecord(), false, false
	}
	var (
		ts           time.Time
		outerTypeRaw []byte
		payloadType  []byte
		payloadModel []byte
		hasInfo      bool
		info         tokenuse.CodexInfo
	)
	first := true
	for {
		key, next, more, okKey := jsonNextKey(line, i, &first)
		if !okKey {
			return tokenuse.NewRecord(), false, false
		}
		i = next
		if !more {
			break
		}
		switch string(key) {
		case "timestamp":
			raw, n, isNull, ok := jsonReadPlainString(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if isNull {
				ts = time.Time{}
			} else {
				parsed, okTS := parseRFC3339Fast(raw)
				if !okTS {
					return tokenuse.NewRecord(), false, false
				}
				ts = parsed
			}
		case "type":
			raw, n, isNull, ok := jsonReadPlainString(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if !isNull {
				outerTypeRaw = raw
			}
		case "payload":
			if n, isNull := jsonIsNullAt(line, i); isNull {
				i = n
				continue
			}
			n, ok := scanCodexPayload(line, i, &payloadType, &payloadModel, &hasInfo, &info)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
		default:
			n, ok := jsonSkipValue(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
		}
	}
	if !jsonFinish(line, i) {
		return tokenuse.NewRecord(), false, false
	}
	if string(outerTypeRaw) == "turn_context" {
		if len(payloadModel) > 0 {
			p.model = string(payloadModel)
		}
		return tokenuse.NewRecord(), false, true
	}
	if string(payloadType) != "token_count" || !hasInfo {
		return tokenuse.NewRecord(), false, true
	}
	rec, ok := finishCodex(p, ts, "", "token_count", "", &info)
	return rec, ok, true
}

func scanCodexPayload(b []byte, i int, payloadType, payloadModel *[]byte, hasInfo *bool, info *tokenuse.CodexInfo) (int, bool) {
	var ok bool
	i, ok = jsonEnterObject(b, i)
	if !ok {
		return i, false
	}
	first := true
	for {
		key, next, more, okKey := jsonNextKey(b, i, &first)
		if !okKey {
			return next, false
		}
		i = next
		if !more {
			return i, true
		}
		switch string(key) {
		case "type":
			raw, n, isNull, okRead := jsonReadPlainString(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				*payloadType = raw
			}
		case "model":
			raw, n, isNull, okRead := jsonReadPlainString(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				*payloadModel = raw
			}
		case "info":
			if n, isNull := jsonIsNullAt(b, i); isNull {
				i = n
				*hasInfo = false
				*info = tokenuse.NewCodexInfo()
				continue
			}
			n, okInfo := scanCodexInfo(b, i, info)
			if !okInfo {
				return n, false
			}
			i = n
			*hasInfo = true
		default:
			n, okSkip := jsonSkipValue(b, i)
			if !okSkip {
				return n, false
			}
			i = n
		}
	}
}

func scanCodexInfo(b []byte, i int, info *tokenuse.CodexInfo) (int, bool) {
	var ok bool
	i, ok = jsonEnterObject(b, i)
	if !ok {
		return i, false
	}
	first := true
	for {
		key, next, more, okKey := jsonNextKey(b, i, &first)
		if !okKey {
			return next, false
		}
		i = next
		if !more {
			return i, true
		}
		switch string(key) {
		case "total_token_usage":
			n, okC := scanCodexCounts(b, i, &info.Total)
			if !okC {
				return n, false
			}
			i = n
		case "last_token_usage":
			n, okC := scanCodexCounts(b, i, &info.Last)
			if !okC {
				return n, false
			}
			i = n
		default:
			n, okSkip := jsonSkipValue(b, i)
			if !okSkip {
				return n, false
			}
			i = n
		}
	}
}

func scanCodexCounts(b []byte, i int, c *tokenuse.CodexCounts) (int, bool) {
	if n, isNull := jsonIsNullAt(b, i); isNull {
		return n, true
	}
	var ok bool
	i, ok = jsonEnterObject(b, i)
	if !ok {
		return i, false
	}
	first := true
	for {
		key, next, more, okKey := jsonNextKey(b, i, &first)
		if !okKey {
			return next, false
		}
		i = next
		if !more {
			return i, true
		}
		switch string(key) {
		case "input_tokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				c.Input = v
			}
		case "cached_input_tokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				c.Cached = v
			}
		case "cache_write_input_tokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				c.CacheWrite = v
			}
		case "output_tokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				c.Output = v
			}
		case "reasoning_output_tokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				c.Reasoning = v
			}
		case "total_tokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				c.Total = v
			}
		default:
			n, okSkip := jsonSkipValue(b, i)
			if !okSkip {
				return n, false
			}
			i = n
		}
	}
}
