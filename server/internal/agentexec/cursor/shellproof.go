package cursor

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"mvdan.cc/sh/v3/syntax"
)

const (
	inboxReadOnlyMaxBytes = 8192
	inboxReadOnlyMaxCmds  = 16
)

var timeoutArg = lazyre.New(`^[0-9.]+[smh]?$`)

func inboxReadOnlyRedirAllowed(r *syntax.Redirect) bool {
	if r == nil || r.Hdoc != nil || r.Word == nil {
		return false
	}
	target, ok := literalOnlyWord(r.Word)
	if !ok {
		return false
	}
	switch r.Op {
	case syntax.DplOut:
		if r.N == nil {
			return target == "2"
		}
		return (r.N.Value == "2" && target == "1") || (r.N.Value == "1" && target == "2")
	case syntax.RdrOut, syntax.AppOut, syntax.ClbOut:
		if r.N != nil && r.N.Value != "1" && r.N.Value != "2" {
			return false
		}
		return target == "/dev/null"
	case syntax.RdrAll, syntax.AppAll:
		return r.N == nil && target == "/dev/null"
	default:
		return false
	}
}

func literalOnlyWords(args []*syntax.Word) ([]string, bool) {
	out := make([]string, len(args))
	for i, arg := range args {
		w, ok := literalOnlyWord(arg)
		if !ok {
			return nil, false
		}
		out[i] = w
	}
	return out, true
}

func literalOnlyWord(word *syntax.Word) (string, bool) {
	if word == nil {
		return "", false
	}
	var out strings.Builder
	var walk func(parts []syntax.WordPart, inDblQuotes bool) bool
	walk = func(parts []syntax.WordPart, inDblQuotes bool) bool {
		for _, part := range parts {
			switch p := part.(type) {
			case *syntax.Lit:
				if !inDblQuotes && hasUnescapedShellGlobOrBrace(p.Value) {
					return false
				}
				if shellcmd.WriteUnescapedLiteral(&out, p.Value, inDblQuotes) {
					return false
				}
			case *syntax.SglQuoted:
				if p.Dollar || inDblQuotes {
					return false
				}
				out.WriteString(p.Value)
			case *syntax.DblQuoted:
				if p.Dollar || inDblQuotes {
					return false
				}
				if !walk(p.Parts, true) {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	if !walk(word.Parts, false) {
		return "", false
	}
	val := out.String()
	if strings.ContainsRune(val, 0) {
		return "", false
	}
	return val, true
}

func hasUnescapedShellGlobOrBrace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		switch s[i] {
		case '*', '?', '[', ']', '{', '}':
			return true
		}
	}
	return false
}
