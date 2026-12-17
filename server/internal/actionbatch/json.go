package actionbatch

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// gateJSONExponentMax bounds the exponent a JSON number in a compared body may be written with. Past it a number
// matches nothing, not even itself: no message the phone confirms needs one, and the bound keeps an exponent the
// sender chose from deciding how much work a comparison is.
const gateJSONExponentMax = 1000

// DepthMax bounds nesting while decoding JSON bodies for grant matching and rule inspection.
const DepthMax = 256

// canonicalFoldKey maps s to a canonical string such that strings.EqualFold(a, b) iff
// canonicalFoldKey(a) == canonicalFoldKey(b), including Unicode fold cycles (e.g. 's'/'S'/'ſ', 'k'/'K'/'K').
func canonicalFoldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < utf8.RuneSelf {
			if r >= 'a' && r <= 'z' {
				r -= 'a' - 'A'
			}
			b.WriteByte(byte(r))
			continue
		}
		min := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < min {
				min = f
			}
		}
		b.WriteRune(min)
	}
	return b.String()
}

func parseHex4(data []byte, at int) (uint16, bool) {
	if at+4 > len(data) {
		return 0, false
	}
	var v uint16
	for i := 0; i < 4; i++ {
		c := data[at+i]
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint16(c - 'a' + 10)
		case c >= 'A' && c <= 'F':
			v |= uint16(c - 'A' + 10)
		default:
			return 0, false
		}
	}
	return v, true
}

// hasUnpairedJSONSurrogate reports whether data contains an unpaired UTF-16 surrogate escape (\uD800-\uDFFF)
// inside a JSON string literal. Go's encoding/json silently maps lone surrogates to U+FFFD, masking payload
// differences against non-Go upstreams.
func hasUnpairedJSONSurrogate(data []byte) bool {
	inStr := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if !inStr {
			if c == '"' {
				inStr = true
			}
			continue
		}
		if c == '"' {
			inStr = false
			continue
		}
		if c != '\\' {
			continue
		}
		i++
		if i >= len(data) {
			return false
		}
		if data[i] != 'u' {
			continue
		}
		u1, ok := parseHex4(data, i+1)
		if !ok {
			continue
		}
		i += 4
		if u1 >= 0xD800 && u1 <= 0xDBFF {
			if i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
				return true
			}
			u2, ok := parseHex4(data, i+3)
			if !ok || u2 < 0xDC00 || u2 > 0xDFFF {
				return true
			}
			i += 6
		} else if u1 >= 0xDC00 && u1 <= 0xDFFF {
			return true
		}
	}
	return false
}

// DecodeJSON reads data as exactly one valid UTF-8 JSON value with nothing but whitespace after it, rejecting
// duplicate or case-folded duplicate object keys at any nesting level, unpaired UTF-16 surrogates, and keeping
// numbers as written (json.Number) so EqualJSON compares them exactly rather than as float64.
func DecodeJSON(data []byte) (any, bool) {
	if !utf8.Valid(data) || hasUnpairedJSONSurrogate(data) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, ok := decodeValue(dec, 0)
	if !ok {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return v, true
}

func decodeValue(dec *json.Decoder, depth int) (any, bool) {
	if depth > DepthMax {
		return nil, false
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	switch d := tok.(type) {
	case json.Delim:
		switch d {
		case '{':
			obj := map[string]any{}
			folded := map[string]struct{}{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, false
				}
				key, ok := kt.(string)
				if !ok {
					return nil, false
				}
				fk := canonicalFoldKey(key)
				if _, dup := folded[fk]; dup {
					return nil, false
				}
				folded[fk] = struct{}{}
				val, ok := decodeValue(dec, depth+1)
				if !ok {
					return nil, false
				}
				obj[key] = val
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim('}') {
				return nil, false
			}
			return obj, true
		case '[':
			arr := []any{}
			for dec.More() {
				val, ok := decodeValue(dec, depth+1)
				if !ok {
					return nil, false
				}
				arr = append(arr, val)
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim(']') {
				return nil, false
			}
			return arr, true
		default:
			return nil, false
		}
	default:
		return tok, true
	}
}

// EqualJSON reports whether two values DecodeJSON made are the same JSON: objects whatever their key order,
// numbers by their exact decimal value (gateJSONNumbersEqual).
func EqualJSON(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	case json.Number:
		y, ok := b.(json.Number)
		return ok && gateJSONNumbersEqual(string(x), string(y))
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !EqualJSON(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, xv := range x {
			yv, ok := y[k]
			if !ok || !EqualJSON(xv, yv) {
				return false
			}
		}
		return true
	}
	return false
}

// gateJSONNumbersEqual compares two JSON numbers by exact decimal value: 1 and 1.0, 100 and 1e2, 0 and -0.0 are equal,
// 9007199254740992 and 9007199254740993 are not. A number written with an exponent past gateJSONExponentMax, or one
// that is not a JSON number, equals nothing.
func gateJSONNumbersEqual(a, b string) bool {
	x, ok := gateJSONDecimalOf(a)
	if !ok {
		return false
	}
	y, ok := gateJSONDecimalOf(b)
	return ok && x == y
}

// gateJSONDecimal is a JSON number's exact value as digits × 10^exponent: no leading or trailing zeros in digits, and
// the zero value for zero of either sign.
type gateJSONDecimal struct {
	negative bool
	digits   string
	exponent int64
}

func gateJSONDecimalOf(s string) (gateJSONDecimal, bool) {
	negative := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var exponent int64
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		e, err := strconv.ParseInt(s[i+1:], 10, 64)
		if err != nil || e > gateJSONExponentMax || e < -gateJSONExponentMax {
			return gateJSONDecimal{}, false
		}
		exponent, s = e, s[:i]
	}
	whole, fraction, _ := strings.Cut(s, ".")
	if whole == "" || strings.Trim(whole+fraction, "0123456789") != "" {
		return gateJSONDecimal{}, false
	}
	digits := strings.TrimLeft(whole+fraction, "0")
	significant := strings.TrimRight(digits, "0")
	if significant == "" {
		return gateJSONDecimal{}, true
	}
	exponent += int64(len(digits)-len(significant)) - int64(len(fraction))
	return gateJSONDecimal{negative: negative, digits: significant, exponent: exponent}, true
}
