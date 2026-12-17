package usageparse

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
)

// pi and its fork omp (Oh My Pi) keep a session as JSONL entries. This adapter reads the usage on assistant
// messages, usage entries, model changes and compaction summaries into the core tokenuse model.

// piUsage is a usage object as pi and omp write it.
type piUsage struct {
	Input           int64 `json:"input"`
	Output          int64 `json:"output"`
	CacheRead       int64 `json:"cacheRead"`
	CacheWrite      int64 `json:"cacheWrite"`
	CacheWrite1h    int64 `json:"cacheWrite1h"`
	Reasoning       int64 `json:"reasoning"`       // pi
	ReasoningTokens int64 `json:"reasoningTokens"` // omp
	Orchestration   *struct {
		Input     int64 `json:"input"`
		CacheRead int64 `json:"cacheRead"`
		Output    int64 `json:"output"`
	} `json:"orchestration"` // omp
}

func (u *piUsage) tokens() tokenuse.Tokens {
	t := tokenuse.NewTokens()
	t.Input = max(u.Input, 0)
	t.Output = max(u.Output, 0)
	t.CacheRead = max(u.CacheRead, 0)
	t.CacheWrite = max(u.CacheWrite, 0)
	t.CacheWrite1h = max(u.CacheWrite1h, 0)
	t.Reasoning = max(u.Reasoning, u.ReasoningTokens, 0)
	if o := u.Orchestration; o != nil {
		t.Input += max(o.Input, 0)
		t.CacheRead += max(o.CacheRead, 0)
		t.Output += max(o.Output, 0)
	}
	return t
}

// PiParser reads a session file of agent's (pi, or omp: the same format).
func PiParser(agent string) tokenuse.Parser { return lineParser((&piParser{agent: agent}).line) }

type piParser struct {
	agent string
	model string // the session's latest, for a summary's usage
}

var (
	piUsageMark       = []byte(`"usage"`)
	piModelChangeMark = []byte(`"model_change"`)
)

func (p *piParser) line(line []byte) (tokenuse.Record, bool) {
	change := bytes.Contains(line, piModelChangeMark)
	if !change && !bytes.Contains(line, piUsageMark) {
		return tokenuse.NewRecord(), false
	}
	if rec, ok, handled := piLineFast(p, line); handled {
		return rec, ok
	}
	return piLineSlow(p, line)
}

func piLineSlow(p *piParser, line []byte) (tokenuse.Record, bool) {
	var e struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Timestamp json.RawMessage `json:"timestamp"`
		Model     string          `json:"model"`   // usage, model_usage; omp's model_change ("provider/model")
		ModelID   string          `json:"modelId"` // pi's model_change
		Usage     *piUsage        `json:"usage"`
		Message   *struct {
			Role  string   `json:"role"`
			Model string   `json:"model"`
			Usage *piUsage `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil {
		return tokenuse.NewRecord(), false
	}
	ts, raw := piTime(e.Timestamp)
	var msgRole, msgModel string
	var msgUsage *piUsage
	if e.Message != nil {
		msgRole, msgModel, msgUsage = e.Message.Role, e.Message.Model, e.Message.Usage
	}
	return finishPi(p, e.Type, e.ID, ts, raw, e.Model, e.ModelID, e.Usage, e.Message != nil, msgRole, msgModel, msgUsage)
}

func finishPi(p *piParser, entryType, id string, ts time.Time, rawTime, topModel, modelID string, topUsage *piUsage, hasMsg bool, msgRole, msgModel string, msgUsage *piUsage) (tokenuse.Record, bool) {
	var u *piUsage
	model := ""
	switch entryType {
	case "model_change":
		if m := firstNonEmpty(modelID, topModel); m != "" {
			if i := strings.LastIndexByte(m, '/'); i >= 0 && modelID == "" {
				m = m[i+1:] // omp's "provider/model"
			}
			p.model = m
		}
		return tokenuse.NewRecord(), false
	case "message":
		if !hasMsg || msgRole != "assistant" {
			return tokenuse.NewRecord(), false
		}
		u, model = msgUsage, msgModel
		if model != "" {
			p.model = model
		}
	case "usage", "model_usage":
		u, model = topUsage, topModel
	case "compaction", "branch_summary":
		u, model = topUsage, p.model
	default:
		return tokenuse.NewRecord(), false
	}
	if u == nil {
		return tokenuse.NewRecord(), false
	}
	t := u.tokens()
	if t.Zero() { // a failed request's message, or a summary nobody paid for
		return tokenuse.NewRecord(), false
	}
	r := tokenuse.NewRecord()
	r.TimeNanos = timeNanos(ts)
	r.Agent = p.agent
	r.Model = model
	r.Tokens = t
	if id != "" {
		r.Key = "pi:" + id + ":" + rawTime
	}
	return r, true
}

func piLineFast(p *piParser, line []byte) (tokenuse.Record, bool, bool) {
	i, okObj := jsonEnterObject(line, 0)
	if !okObj {
		return tokenuse.NewRecord(), false, false
	}
	var (
		typeRaw     []byte
		idRaw       []byte
		tsRaw       []byte
		tsIsString  bool
		hasTS       bool
		modelRaw    []byte
		modelIDRaw  []byte
		hasTopUsage bool
		topUsage    piUsage
		hasMsg      bool
		msgRoleRaw  []byte
		msgModelRaw []byte
		hasMsgUsage bool
		msgUsage    piUsage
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
		case "type":
			raw, n, isNull, ok := jsonReadPlainString(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if !isNull {
				typeRaw = raw
			}
		case "id":
			raw, n, isNull, ok := jsonReadPlainString(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if !isNull {
				idRaw = raw
			}
		case "timestamp":
			raw, n, isStr, isNull, ok := jsonReadRawTimestamp(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if isNull {
				hasTS, tsRaw, tsIsString = false, nil, false
			} else {
				hasTS, tsRaw, tsIsString = true, raw, isStr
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
		case "modelId":
			raw, n, isNull, ok := jsonReadPlainString(line, i)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			if !isNull {
				modelIDRaw = raw
			}
		case "usage":
			if n, isNull := jsonIsNullAt(line, i); isNull {
				i = n
				hasTopUsage, topUsage = false, piUsage{}
				continue
			}
			n, ok := scanPiUsage(line, i, &topUsage)
			if !ok {
				return tokenuse.NewRecord(), false, false
			}
			i = n
			hasTopUsage = true
		case "message":
			if n, isNull := jsonIsNullAt(line, i); isNull {
				i = n
				hasMsg, hasMsgUsage = false, false
				msgRoleRaw, msgModelRaw, msgUsage = nil, nil, piUsage{}
				continue
			}
			var okMsg bool
			i, okMsg = jsonEnterObject(line, i)
			if !okMsg {
				return tokenuse.NewRecord(), false, false
			}
			hasMsg = true
			mFirst := true
			for {
				mk, mn, mMore, okMK := jsonNextKey(line, i, &mFirst)
				if !okMK {
					return tokenuse.NewRecord(), false, false
				}
				i = mn
				if !mMore {
					break
				}
				switch string(mk) {
				case "role":
					raw, n, isNull, ok := jsonReadPlainString(line, i)
					if !ok {
						return tokenuse.NewRecord(), false, false
					}
					i = n
					if !isNull {
						msgRoleRaw = raw
					}
				case "model":
					raw, n, isNull, ok := jsonReadPlainString(line, i)
					if !ok {
						return tokenuse.NewRecord(), false, false
					}
					i = n
					if !isNull {
						msgModelRaw = raw
					}
				case "usage":
					if n, isNull := jsonIsNullAt(line, i); isNull {
						i = n
						hasMsgUsage, msgUsage = false, piUsage{}
						continue
					}
					n, ok := scanPiUsage(line, i, &msgUsage)
					if !ok {
						return tokenuse.NewRecord(), false, false
					}
					i = n
					hasMsgUsage = true
				default:
					n, ok := jsonSkipValue(line, i)
					if !ok {
						return tokenuse.NewRecord(), false, false
					}
					i = n
				}
			}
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
	entryType := string(typeRaw)
	if entryType != "model_change" && entryType != "message" && entryType != "usage" &&
		entryType != "model_usage" && entryType != "compaction" && entryType != "branch_summary" {
		return tokenuse.NewRecord(), false, true
	}
	if entryType == "message" && (!hasMsg || string(msgRoleRaw) != "assistant") {
		return tokenuse.NewRecord(), false, true
	}
	var ts time.Time
	rawTime := ""
	if hasTS {
		if tsIsString {
			rawTime = string(tsRaw)
			if parsed, ok := parseRFC3339Fast(tsRaw); ok {
				ts = parsed
			}
		} else if ms, ok := parseInt64Bytes(tsRaw); ok {
			ts = time.UnixMilli(ms)
			rawTime = string(tsRaw)
		}
	}
	var topPtr, msgPtr *piUsage
	if hasTopUsage {
		topPtr = &topUsage
	}
	if hasMsgUsage {
		msgPtr = &msgUsage
	}
	rec, ok := finishPi(p, entryType, string(idRaw), ts, rawTime, string(modelRaw), string(modelIDRaw), topPtr, hasMsg, string(msgRoleRaw), string(msgModelRaw), msgPtr)
	return rec, ok, true
}

func scanPiUsage(b []byte, i int, u *piUsage) (int, bool) {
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
		case "input":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.Input = v
			}
		case "output":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.Output = v
			}
		case "cacheRead":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.CacheRead = v
			}
		case "cacheWrite":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.CacheWrite = v
			}
		case "cacheWrite1h":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.CacheWrite1h = v
			}
		case "reasoning":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.Reasoning = v
			}
		case "reasoningTokens":
			v, n, isNull, okRead := jsonReadInt64(b, i)
			if !okRead {
				return n, false
			}
			i = n
			if !isNull {
				u.ReasoningTokens = v
			}
		case "orchestration":
			if n, isNull := jsonIsNullAt(b, i); isNull {
				i = n
				u.Orchestration = nil
				continue
			}
			i, ok = jsonEnterObject(b, i)
			if !ok {
				return i, false
			}
			if u.Orchestration == nil {
				u.Orchestration = &struct {
					Input     int64 `json:"input"`
					CacheRead int64 `json:"cacheRead"`
					Output    int64 `json:"output"`
				}{}
			}
			oFirst := true
			for {
				okKey, on, oMore, okOK := jsonNextKey(b, i, &oFirst)
				if !okOK {
					return on, false
				}
				i = on
				if !oMore {
					break
				}
				switch string(okKey) {
				case "input":
					v, n, isNull, okRead := jsonReadInt64(b, i)
					if !okRead {
						return n, false
					}
					i = n
					if !isNull {
						u.Orchestration.Input = v
					}
				case "cacheRead":
					v, n, isNull, okRead := jsonReadInt64(b, i)
					if !okRead {
						return n, false
					}
					i = n
					if !isNull {
						u.Orchestration.CacheRead = v
					}
				case "output":
					v, n, isNull, okRead := jsonReadInt64(b, i)
					if !okRead {
						return n, false
					}
					i = n
					if !isNull {
						u.Orchestration.Output = v
					}
				default:
					n, okSkip := jsonSkipValue(b, i)
					if !okSkip {
						return n, false
					}
					i = n
				}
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

// piTime is an entry's time, written as an ISO string or as Unix milliseconds, and the value as written.
func piTime(raw json.RawMessage) (time.Time, string) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		t, _ := time.Parse(time.RFC3339Nano, s)
		return t, s
	}
	if ms, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64); err == nil {
		return time.UnixMilli(ms), string(bytes.TrimSpace(raw))
	}
	return time.Time{}, ""
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
