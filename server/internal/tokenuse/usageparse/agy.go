package usageparse

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

// Antigravity (agy) keeps each conversation as JSONL steps under
// <config dir>/brain/<id>/.system_generated/logs/transcript.jsonl (or transcript_full.jsonl).
// Terminal PLANNER_RESPONSE steps carry the model and per-request token counts (input_tokens is
// exclusive of cache_read_tokens, matching tokenuse.Tokens); terminal CHECKPOINT steps carry compaction
// call token counts (inheriting the session's latest model when omitted).

const agyAgent = "agy"

// lineParser adapts a line-reading function to tokenuse.Parser.
type lineParser func([]byte) (tokenuse.Record, bool)

func (f lineParser) Line(line []byte) (tokenuse.Record, bool) { return f(line) }

// NewAgyParser reads an Antigravity transcript (transcript.jsonl or transcript_full.jsonl).
func NewAgyParser() tokenuse.Parser {
	var model string
	return lineParser((agyParser{model: &model}).line)
}

type agyParser struct {
	model *string // the session's latest model, for compaction checkpoints without one
}

const (
	agyPlannerMark    = `PLANNER_RESPONSE"`
	agyCheckpointMark = `CHECKPOINT`
)

const (
	agyTokIn = iota
	agyTokOut
	agyTokCacheRead
	agyTokCacheReadInput
	agyTokCacheWrite
	agyTokCacheCreationInput
	agyTokCacheWrite1h
	agyTokFields
)

func (p agyParser) line(line []byte) (tokenuse.Record, bool) {
	if !bytes.Contains(line, []byte(agyPlannerMark)) && !bytes.Contains(line, []byte(agyCheckpointMark)) {
		return tokenuse.NewRecord(), false
	}
	if rec, ok, handled := p.lineFast(line); handled {
		return rec, ok
	}
	return p.lineSlow(line)
}

func (p agyParser) lineSlow(line []byte) (tokenuse.Record, bool) {
	type stepUsage struct {
		InputTokens              int64 `json:"input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
		CacheReadTokens          int64 `json:"cache_read_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		CacheWriteTokens         int64 `json:"cache_write_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheWrite1hTokens       int64 `json:"cache_write_1h_tokens"`
	}
	var e struct {
		Index                    *int       `json:"step_index"`
		Type                     string     `json:"type"`
		Status                   string     `json:"status"`
		CreatedAt                string     `json:"created_at"`
		UpdatedAt                string     `json:"updated_at"`
		Model                    string     `json:"model"`
		InputTokens              int64      `json:"input_tokens"`
		OutputTokens             int64      `json:"output_tokens"`
		CacheReadTokens          int64      `json:"cache_read_tokens"`
		CacheReadInputTokens     int64      `json:"cache_read_input_tokens"`
		CacheWriteTokens         int64      `json:"cache_write_tokens"`
		CacheCreationInputTokens int64      `json:"cache_creation_input_tokens"`
		CacheWrite1hTokens       int64      `json:"cache_write_1h_tokens"`
		Usage                    *stepUsage `json:"usage"`
	}
	if json.Unmarshal(line, &e) != nil {
		return tokenuse.NewRecord(), false
	}
	top := [agyTokFields]int64{
		e.InputTokens, e.OutputTokens, e.CacheReadTokens, e.CacheReadInputTokens,
		e.CacheWriteTokens, e.CacheCreationInputTokens, e.CacheWrite1hTokens,
	}
	var nested [agyTokFields]int64
	if e.Usage != nil {
		nested = [agyTokFields]int64{
			e.Usage.InputTokens, e.Usage.OutputTokens, e.Usage.CacheReadTokens, e.Usage.CacheReadInputTokens,
			e.Usage.CacheWriteTokens, e.Usage.CacheCreationInputTokens, e.Usage.CacheWrite1hTokens,
		}
	}
	hasIndex, idxVal := false, 0
	if e.Index != nil {
		hasIndex, idxVal = true, *e.Index
	}
	return p.finishAgy(hasIndex, idxVal, e.Type, e.Status, e.CreatedAt, e.UpdatedAt, e.Model, top, nested)
}

func (p agyParser) finishAgy(hasIndex bool, idxVal int, stepType, status, createdAt, updatedAt, rawModel string, top, nested [agyTokFields]int64) (tokenuse.Record, bool) {
	stepType = strings.TrimPrefix(stepType, "CORTEX_STEP_TYPE_")
	if stepType != "PLANNER_RESPONSE" && stepType != "CHECKPOINT" {
		return tokenuse.NewRecord(), false
	}
	switch strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(status)), "CORTEX_STEP_STATUS_") {
	case "RUNNING", "PENDING", "IN_PROGRESS", "QUEUED":
		return tokenuse.NewRecord(), false
	}
	model := strings.TrimSpace(rawModel)
	if strings.HasPrefix(model, "<") && strings.HasSuffix(model, ">") {
		model = ""
	}
	if stepType == "PLANNER_RESPONSE" && model != "" && p.model != nil {
		*p.model = model
	}
	if stepType == "CHECKPOINT" && model == "" && p.model != nil {
		model = *p.model
	}

	in := firstPositive(top[agyTokIn], nested[agyTokIn])
	out := firstPositive(top[agyTokOut], nested[agyTokOut])
	cacheRead := firstPositive(top[agyTokCacheRead], top[agyTokCacheReadInput], nested[agyTokCacheRead], nested[agyTokCacheReadInput])
	cacheWrite := firstPositive(top[agyTokCacheWrite], top[agyTokCacheCreationInput], nested[agyTokCacheWrite], nested[agyTokCacheCreationInput])
	cacheWrite1h := firstPositive(top[agyTokCacheWrite1h], nested[agyTokCacheWrite1h])
	if cacheWrite1h > cacheWrite {
		cacheWrite = cacheWrite1h
	}
	t := tokenuse.NewTokens()
	t.Input = in
	t.Output = out
	t.CacheRead = cacheRead
	t.CacheWrite = cacheWrite
	t.CacheWrite1h = cacheWrite1h
	if t.Zero() {
		return tokenuse.NewRecord(), false
	}
	ts, rawTime := agyTime(createdAt, updatedAt)
	r := tokenuse.NewRecord()
	r.TimeNanos = timeNanos(ts)
	r.Agent = agyAgent
	r.Model = model
	r.Tokens = t
	if rawTime != "" {
		var buf [160]byte
		kb := append(buf[:0], "agy:"...)
		kb = append(kb, stepType...)
		kb = append(kb, ':')
		if hasIndex {
			kb = strconv.AppendInt(kb, int64(idxVal), 10)
		} else {
			kb = append(kb, '-')
		}
		kb = append(kb, ':')
		kb = append(kb, rawTime...)
		kb = append(kb, ':')
		kb = strconv.AppendInt(kb, t.Input, 10)
		kb = append(kb, ':')
		kb = strconv.AppendInt(kb, t.CacheRead, 10)
		kb = append(kb, ':')
		kb = strconv.AppendInt(kb, t.CacheWrite, 10)
		kb = append(kb, ':')
		kb = strconv.AppendInt(kb, t.Output, 10)
		r.Key = string(kb)
	}
	return r, true
}

func (p agyParser) lineFast(line []byte) (tokenuse.Record, bool, bool) {
	i, okObj := jsonEnterObject(line, 0)
	if !okObj {
		return tokenuse.NewRecord(), false, false
	}
	var (
		hasIndex  bool
		idxVal    int
		typeRaw   []byte
		statusRaw []byte
		created   []byte
		updated   []byte
		modelRaw  []byte
		top       [agyTokFields]int64
		nested    [agyTokFields]int64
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
		case "step_index":
			v, n, isNull, ok := jsonReadInt64(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if isNull {
				hasIndex, idxVal = false, 0
			} else {
				hasIndex, idxVal = true, int(v)
			}
		case "type":
			raw, n, isNull, ok := jsonReadPlainString(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if !isNull {
				typeRaw = raw
			}
		case "status":
			raw, n, isNull, ok := jsonReadPlainString(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if !isNull {
				statusRaw = raw
			}
		case "created_at":
			raw, n, isNull, ok := jsonReadPlainString(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if !isNull {
				created = raw
			}
		case "updated_at":
			raw, n, isNull, ok := jsonReadPlainString(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if !isNull {
				updated = raw
			}
		case "model":
			raw, n, isNull, ok := jsonReadPlainString(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if !isNull {
				modelRaw = raw
			}
		case "input_tokens", "output_tokens", "cache_read_tokens", "cache_read_input_tokens",
			"cache_write_tokens", "cache_creation_input_tokens", "cache_write_1h_tokens":
			n, ok := readAgyUsageField(line, i, string(key), &top)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
		case "usage":
			if n, isNull := jsonIsNullAt(line, i); isNull {
				i = n
				nested = [agyTokFields]int64{}
				continue
			}
			n, ok := scanAgyUsage(line, i, &nested)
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
	var stepType string
	switch string(typeRaw) {
	case "PLANNER_RESPONSE", "CORTEX_STEP_TYPE_PLANNER_RESPONSE":
		stepType = "PLANNER_RESPONSE"
	case "CHECKPOINT", "CORTEX_STEP_TYPE_CHECKPOINT":
		stepType = "CHECKPOINT"
	default:
		return tokenuse.NewRecord(), false, true
	}
	rec, ok := p.finishAgy(hasIndex, idxVal, stepType, string(statusRaw), string(created), string(updated), string(modelRaw), top, nested)
	return rec, ok, true
}

func scanAgyUsage(b []byte, i int, u *[agyTokFields]int64) (int, bool) {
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
		case "input_tokens", "output_tokens", "cache_read_tokens", "cache_read_input_tokens",
			"cache_write_tokens", "cache_creation_input_tokens", "cache_write_1h_tokens":
			n, okRead := readAgyUsageField(b, i, string(key), u)
			if !okRead {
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

func readAgyUsageField(b []byte, i int, key string, u *[agyTokFields]int64) (int, bool) {
	v, n, isNull, ok := jsonReadInt64(b, i)
	if !ok {
		return n, false
	}
	if isNull {
		return n, true
	}
	switch key {
	case "input_tokens":
		u[agyTokIn] = v
	case "output_tokens":
		u[agyTokOut] = v
	case "cache_read_tokens":
		u[agyTokCacheRead] = v
	case "cache_read_input_tokens":
		u[agyTokCacheReadInput] = v
	case "cache_write_tokens":
		u[agyTokCacheWrite] = v
	case "cache_creation_input_tokens":
		u[agyTokCacheCreationInput] = v
	case "cache_write_1h_tokens":
		u[agyTokCacheWrite1h] = v
	}
	return n, true
}

func agyTime(createdAt, updatedAt string) (time.Time, string) {
	for _, raw := range []string{createdAt, updatedAt} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if t, ok := parseRFC3339Fast([]byte(raw)); ok {
			return t, raw
		}
	}
	return time.Time{}, ""
}

func firstPositive(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}
