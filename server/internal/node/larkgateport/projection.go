package larkgateport

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/shellread"
)

var (
	headCount   = lazyre.New(`^[0-9]+$`)
	positionArg = lazyre.New(`\$[1-9]`)
)

// FileProjection recognizes one input file, separately from a stdin-only filter.
func FileProjection(words []string, prior []shellcmd.Segment, safePath func(string) bool) bool {
	if len(words) < 3 {
		return false
	}
	switch words[0] {
	case "head":
		if !boundedHeadProjection(words) {
			return false
		}
	case "jq":
		if !shellread.JqFilterWithExpr(words[:len(words)-1]) {
			return false
		}
	default:
		return false
	}
	path := words[len(words)-1]
	if strings.HasPrefix(path, "-") || strings.HasPrefix(path, "@") {
		return false
	}
	return safePath(path) || literalLoopOutput(path, prior, safePath)
}

func boundedHeadProjection(words []string) bool {
	switch len(words) {
	case 4:
		switch words[1] {
		case "-c", "-n", "--bytes", "--lines":
			return headCount.MatchString(words[2])
		}
	case 3:
		opt := words[1]
		for _, prefix := range []string{"-c", "-n", "--bytes=", "--lines=", "-"} {
			if v, ok := strings.CutPrefix(opt, prefix); ok && headCount.MatchString(v) {
				return true
			}
		}
	}
	return false
}

// A loop can split each literal row with `set -- $row`. Check the saved
// filename for every row without treating positional parameters as constants
// in the gated command itself.
func literalLoopOutput(path string, prior []shellcmd.Segment, safePath func(string) bool) bool {
	if len(prior) < 3 || !positionArg.MatchString(path) {
		return false
	}
	header := prior[0].Words
	if len(header) < 4 || header[0] != "for" || header[2] != "in" ||
		!slices.Equal(prior[1].Words, []string{"do", "set", "--", "$" + header[1]}) {
		return false
	}
	saved := false
	for _, s := range prior[2:] {
		if len(s.Words) == 0 || slices.Contains([]string{"set", "shift", "done"}, s.Words[0]) {
			return false
		}
		saved = saved || s.Redirect == ">"+path
	}
	if !saved {
		return false
	}
	for _, row := range header[3:] {
		if strings.ContainsAny(row, "$`*?[]{}") {
			return false
		}
		fields := strings.Fields(row)
		name := positionArg.ReplaceAllStringFunc(path, func(arg string) string {
			i := int(arg[1] - '1')
			if i >= len(fields) {
				return arg
			}
			return fields[i]
		})
		if strings.HasPrefix(name, "-") || !safePath(name) {
			return false
		}
	}
	return true
}

// FileReadSubstitution accepts plain file reads in CLI arguments (#9101).
func FileReadSubstitution(cmd string, safePath func(string) bool) bool {
	segs, ok := shellcmd.Split(cmd)
	if !ok || len(segs) != 1 || segs[0].Subst {
		return false
	}
	s := segs[0]
	if len(s.Words) == 0 {
		file, ok := strings.CutPrefix(s.Redirect, "<")
		return ok && file != "" && !strings.ContainsAny(file, "<>&| ")
	}
	if s.Redirect == "" && s.Words[0] == "head" {
		return FileProjection(s.Words, nil, safePath)
	}
	if s.Redirect != "" || s.Words[0] != "cat" || len(s.Words) < 2 {
		return false
	}
	for _, w := range s.Words[1:] {
		if strings.HasPrefix(w, "-") || strings.ContainsAny(w, "$`") {
			return false
		}
	}
	return true
}
