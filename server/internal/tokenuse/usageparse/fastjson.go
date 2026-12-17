package usageparse

import (
	"bytes"
	"strconv"
	"time"
)

// Pure stateless RFC 8259 byte-slice scanner primitives for extracting scalar
// usage fields from large transcript JSONL lines while skipping giant
// prose/tool/thinking payloads without reflection or heap allocations.
//
// Any escape sequence inside a needed string field, floating-point token count,
// nesting beyond maxSkipDepth, or malformed syntax returns ok=false so callers
// fall back cleanly to encoding/json.Unmarshal with identical semantics.

const maxSkipDepth = 64

func jsonSkipWS(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

func jsonEnterObject(b []byte, i int) (int, bool) {
	i = jsonSkipWS(b, i)
	if i >= len(b) || b[i] != '{' {
		return i, false
	}
	return i + 1, true
}

// jsonNextKey advances to the next key in a JSON object.
// When '}' is reached it returns (nil, nextPos, false, true).
// On syntax error or escaped key it returns (nil, i, false, false).
func jsonNextKey(b []byte, i int, first *bool) (key []byte, next int, more bool, ok bool) {
	i = jsonSkipWS(b, i)
	if i >= len(b) {
		return nil, i, false, false
	}
	if b[i] == '}' {
		return nil, i + 1, false, true
	}
	if !*first {
		if b[i] != ',' {
			return nil, i, false, false
		}
		i = jsonSkipWS(b, i+1)
	}
	*first = false
	var isNull bool
	key, i, isNull, ok = jsonReadPlainString(b, i)
	if !ok || isNull {
		return nil, i, false, false
	}
	i = jsonSkipWS(b, i)
	if i >= len(b) || b[i] != ':' {
		return nil, i, false, false
	}
	return key, i + 1, true, true
}

func jsonConsumeNull(b []byte, i int) (int, bool) {
	if i+4 <= len(b) && b[i] == 'n' && b[i+1] == 'u' && b[i+2] == 'l' && b[i+3] == 'l' {
		return i + 4, true
	}
	return i, false
}

func jsonIsNullAt(b []byte, i int) (int, bool) {
	i = jsonSkipWS(b, i)
	if i < len(b) && b[i] == 'n' {
		return jsonConsumeNull(b, i)
	}
	return i, false
}

// jsonReadPlainString reads a JSON string containing no backslash escapes or raw control bytes,
// or a JSON null literal. Strings with escapes return ok=false so callers fall back to json.Unmarshal.
func jsonReadPlainString(b []byte, i int) (raw []byte, next int, isNull bool, ok bool) {
	i = jsonSkipWS(b, i)
	if i >= len(b) {
		return nil, i, false, false
	}
	if b[i] == 'n' {
		next, ok = jsonConsumeNull(b, i)
		return nil, next, ok, ok
	}
	if b[i] != '"' {
		return nil, i, false, false
	}
	start := i + 1
	for j := start; j < len(b); j++ {
		c := b[j]
		if c == '"' {
			return b[start:j], j + 1, false, true
		}
		if c == '\\' || c < 0x20 {
			return nil, j, false, false
		}
	}
	return nil, len(b), false, false
}

// jsonReadInt64 reads an exact JSON integer (or null). Floats, exponents, or overflow return ok=false.
func jsonReadInt64(b []byte, i int) (val int64, next int, isNull bool, ok bool) {
	i = jsonSkipWS(b, i)
	if i >= len(b) {
		return 0, i, false, false
	}
	if b[i] == 'n' {
		next, ok = jsonConsumeNull(b, i)
		return 0, next, ok, ok
	}
	neg := false
	if b[i] == '-' {
		neg = true
		i++
		if i >= len(b) {
			return 0, i, false, false
		}
	}
	if b[i] < '0' || b[i] > '9' {
		return 0, i, false, false
	}
	if b[i] == '0' && i+1 < len(b) && b[i+1] >= '0' && b[i+1] <= '9' {
		return 0, i, false, false
	}
	var acc uint64
	const maxPos = 1<<63 - 1
	const maxNeg = 1 << 63
	limit := uint64(maxPos)
	if neg {
		limit = maxNeg
	}
	for i < len(b) && b[i] >= '0' && b[i] <= '9' {
		d := uint64(b[i] - '0')
		if acc > (limit-d)/10 {
			return 0, i, false, false
		}
		acc = acc*10 + d
		i++
	}
	if i < len(b) && (b[i] == '.' || b[i] == 'e' || b[i] == 'E') {
		return 0, i, false, false
	}
	if neg {
		if acc == maxNeg {
			return -1 << 63, i, false, true
		}
		return -int64(acc), i, false, true
	}
	return int64(acc), i, false, true
}

func jsonReadBool(b []byte, i int) (val bool, next int, isNull bool, ok bool) {
	i = jsonSkipWS(b, i)
	if i >= len(b) {
		return false, i, false, false
	}
	switch b[i] {
	case 't':
		if i+4 <= len(b) && string(b[i:i+4]) == "true" {
			return true, i + 4, false, true
		}
	case 'f':
		if i+5 <= len(b) && string(b[i:i+5]) == "false" {
			return false, i + 5, false, true
		}
	case 'n':
		next, ok = jsonConsumeNull(b, i)
		return false, next, ok, ok
	}
	return false, i, false, false
}

// jsonReadRawTimestamp reads a plain JSON string or integer token for polymorphic fields like pi timestamps.
func jsonReadRawTimestamp(b []byte, i int) (raw []byte, next int, isString bool, isNull bool, ok bool) {
	i = jsonSkipWS(b, i)
	if i >= len(b) {
		return nil, i, false, false, false
	}
	switch b[i] {
	case 'n':
		next, ok = jsonConsumeNull(b, i)
		return nil, next, false, ok, ok
	case '"':
		raw, next, isNull, ok = jsonReadPlainString(b, i)
		return raw, next, !isNull, isNull, ok
	default:
		start := i
		var parsed int64
		parsed, next, isNull, ok = jsonReadInt64(b, i)
		if !ok || isNull || parsed < -1<<63 {
			return nil, i, false, false, false
		}
		return b[start:next], next, false, false, true
	}
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func jsonSkipString(b []byte, i int) (int, bool) {
	if i >= len(b) || b[i] != '"' {
		return i, false
	}
	i++
	for i < len(b) {
		for i+8 <= len(b) {
			w := uint64(b[i]) | uint64(b[i+1])<<8 | uint64(b[i+2])<<16 | uint64(b[i+3])<<24 |
				uint64(b[i+4])<<32 | uint64(b[i+5])<<40 | uint64(b[i+6])<<48 | uint64(b[i+7])<<56
			hi3 := w & 0xe0e0e0e0e0e0e0e0
			xq := w ^ 0x2222222222222222
			xb := w ^ 0x5c5c5c5c5c5c5c5c
			mask := ((hi3 - 0x0101010101010101) &^ hi3) |
				((xq - 0x0101010101010101) &^ xq) |
				((xb - 0x0101010101010101) &^ xb)
			if mask&0x8080808080808080 != 0 {
				break
			}
			i += 8
		}
		for i < len(b) {
			c := b[i]
			if c == '"' {
				return i + 1, true
			}
			if c == '\\' {
				i++
				if i >= len(b) {
					return i, false
				}
				switch b[i] {
				case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
					i++
				case 'u':
					if i+4 >= len(b) || !isHexByte(b[i+1]) || !isHexByte(b[i+2]) || !isHexByte(b[i+3]) || !isHexByte(b[i+4]) {
						return i, false
					}
					i += 5
				default:
					return i, false
				}
				break // resume 8-byte SWAR scan after escape
			}
			if c < 0x20 {
				return i, false
			}
			i++
		}
	}
	return i, false
}

func jsonSkipNumber(b []byte, i int) (int, bool) {
	if i < len(b) && b[i] == '-' {
		i++
	}
	if i >= len(b) || b[i] < '0' || b[i] > '9' {
		return i, false
	}
	if b[i] == '0' {
		i++
		if i < len(b) && b[i] >= '0' && b[i] <= '9' {
			return i, false
		}
	} else {
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < len(b) && b[i] == '.' {
		i++
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return i, false
		}
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= len(b) || b[i] < '0' || b[i] > '9' {
			return i, false
		}
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	return i, true
}

// jsonSkipValue consumes any RFC 8259 value iteratively using a fixed stack buffer.
func jsonSkipValue(b []byte, i int) (int, bool) {
	const (
		expectValue    = 0
		expectObjFirst = 1
		expectObjNext  = 2
		expectArrFirst = 3
		expectArrNext  = 4
	)
	var stack [maxSkipDepth]byte
	depth := 0
	state := expectValue

	for {
		i = jsonSkipWS(b, i)
		if i >= len(b) {
			return i, false
		}
		switch state {
		case expectObjFirst:
			if b[i] == '}' {
				i++
				depth--
				if depth == 0 {
					return i, true
				}
				if stack[depth-1] == '{' {
					state = expectObjNext
				} else {
					state = expectArrNext
				}
				continue
			}
			var ok bool
			i, ok = jsonSkipString(b, i)
			if !ok {
				return i, false
			}
			i = jsonSkipWS(b, i)
			if i >= len(b) || b[i] != ':' {
				return i, false
			}
			i++
			state = expectValue
			continue

		case expectObjNext:
			switch b[i] {
			case '}':
				i++
				depth--
				if depth == 0 {
					return i, true
				}
				if stack[depth-1] == '{' {
					state = expectObjNext
				} else {
					state = expectArrNext
				}
				continue
			case ',':
				i = jsonSkipWS(b, i+1)
				var ok bool
				i, ok = jsonSkipString(b, i)
				if !ok {
					return i, false
				}
				i = jsonSkipWS(b, i)
				if i >= len(b) || b[i] != ':' {
					return i, false
				}
				i++
				state = expectValue
				continue
			default:
				return i, false
			}

		case expectArrFirst:
			if b[i] == ']' {
				i++
				depth--
				if depth == 0 {
					return i, true
				}
				if stack[depth-1] == '{' {
					state = expectObjNext
				} else {
					state = expectArrNext
				}
				continue
			}
			state = expectValue

		case expectArrNext:
			switch b[i] {
			case ']':
				i++
				depth--
				if depth == 0 {
					return i, true
				}
				if stack[depth-1] == '{' {
					state = expectObjNext
				} else {
					state = expectArrNext
				}
				continue
			case ',':
				i = jsonSkipWS(b, i+1)
				if i >= len(b) {
					return i, false
				}
				state = expectValue
			default:
				return i, false
			}
		}

		var ok bool
		switch b[i] {
		case '{':
			if depth >= maxSkipDepth {
				return i, false
			}
			stack[depth] = '{'
			depth++
			i++
			state = expectObjFirst
			continue
		case '[':
			if depth >= maxSkipDepth {
				return i, false
			}
			stack[depth] = '['
			depth++
			i++
			state = expectArrFirst
			continue
		case '"':
			i, ok = jsonSkipString(b, i)
		case 't':
			if i+4 <= len(b) && string(b[i:i+4]) == "true" {
				i, ok = i+4, true
			}
		case 'f':
			if i+5 <= len(b) && string(b[i:i+5]) == "false" {
				i, ok = i+5, true
			}
		case 'n':
			i, ok = jsonConsumeNull(b, i)
		default:
			i, ok = jsonSkipNumber(b, i)
		}
		if !ok {
			return i, false
		}
		if depth == 0 {
			return i, true
		}
		if stack[depth-1] == '{' {
			state = expectObjNext
		} else {
			state = expectArrNext
		}
	}
}

func jsonFinish(b []byte, i int) bool {
	return jsonSkipWS(b, i) == len(b)
}

func parse2Digits(b []byte) (int, bool) {
	if len(b) < 2 || b[0] < '0' || b[0] > '9' || b[1] < '0' || b[1] > '9' {
		return 0, false
	}
	return int(b[0]-'0')*10 + int(b[1]-'0'), true
}

func parse4Digits(b []byte) (int, bool) {
	hi, ok1 := parse2Digits(b)
	lo, ok2 := parse2Digits(b[2:])
	if !ok1 || !ok2 {
		return 0, false
	}
	return hi*100 + lo, true
}

func daysInMonth(year, month int) int {
	switch month {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	case 2:
		if (year%4 == 0 && year%100 != 0) || year%400 == 0 {
			return 29
		}
		return 28
	default:
		return 0
	}
}

// parseRFC3339Fast parses UTC RFC3339/RFC3339Nano timestamps (ending in 'Z'/'z') with zero allocations,
// and falls back to time.Parse for numeric timezone offsets.
func parseRFC3339Fast(b []byte) (time.Time, bool) {
	if len(b) < 20 {
		return time.Time{}, false
	}
	if b[4] != '-' || b[7] != '-' || (b[10] != 'T' && b[10] != 't') || b[13] != ':' || b[16] != ':' {
		return time.Time{}, false
	}
	year, okY := parse4Digits(b[0:4])
	month, okM := parse2Digits(b[5:7])
	day, okD := parse2Digits(b[8:10])
	hour, okH := parse2Digits(b[11:13])
	minute, okMin := parse2Digits(b[14:16])
	sec, okS := parse2Digits(b[17:19])
	if !okY || !okM || !okD || !okH || !okMin || !okS {
		return time.Time{}, false
	}
	if month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) ||
		hour > 23 || minute > 59 || sec > 59 {
		return time.Time{}, false
	}
	i := 19
	nsec := 0
	if i < len(b) && b[i] == '.' {
		i++
		digits := 0
		mult := 100_000_000
		for i < len(b) && b[i] >= '0' && b[i] <= '9' {
			if digits >= 9 {
				t, err := time.Parse(time.RFC3339Nano, string(b))
				return t, err == nil
			}
			nsec += int(b[i]-'0') * mult
			mult /= 10
			digits++
			i++
		}
		if digits == 0 {
			return time.Time{}, false
		}
	}
	if i == len(b)-1 && (b[i] == 'Z' || b[i] == 'z') {
		return time.Date(year, time.Month(month), day, hour, minute, sec, nsec, time.UTC), true
	}
	t, err := time.Parse(time.RFC3339Nano, string(b))
	return t, err == nil
}

func parseInt64Bytes(b []byte) (int64, bool) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return 0, false
	}
	v, err := strconv.ParseInt(string(b), 10, 64)
	return v, err == nil
}
