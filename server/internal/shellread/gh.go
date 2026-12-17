package shellread

import (
	"net/url"
	"strings"
	"time"
)

func ghShortValueFlags(cmd, sub string) string {
	switch cmd + " " + sub {
	case "pr view", "pr status", "issue view", "issue status":
		return "Rqt"
	case "pr diff":
		return "Re"
	case "pr list":
		return "RqtAaBHlLSs"
	case "pr checks":
		return "Rqti"
	case "issue list":
		return "RqtAalLSsm"
	case "repo view":
		return "qtb"
	case "repo list":
		return "qlLt"
	case "label list":
		return "RqLSt"
	case "search code", "search commits", "search issues", "search repos":
		return "RqLt"
	case "search prs":
		return "RqLBHt"
	case "run view":
		return "Rqtaj"
	case "run list":
		return "RqtbceLsuw"
	case "release list":
		return "RqtLO"
	case "release view":
		return "Rqt"
	case "workflow list":
		return "RqtL"
	case "workflow view":
		return "Rr"
	case "auth status":
		return "h"
	case "gist list":
		return "L"
	case "gist view":
		return "f"
	case "project list", "project item-list", "project field-list":
		return "qLt"
	case "project view":
		return "qt"
	case "ruleset list":
		return "RLo"
	case "ruleset view":
		return "Ro"
	case "ruleset check":
		return "R"
	case "cache list":
		return "RqkLOrSt"
	default:
		return ""
	}
}

// ghLongValueFlag reports whether flag consumes the next argument for the
// given gh <cmd> <sub> subcommand. Boolean [=true|false] flags are excluded so
// they never skip a subsequent --web/-w/--watch/--output/-o flag.
func ghLongValueFlag(cmd, sub, flag string) bool {
	key := cmd + " " + sub
	switch flag {
	case "--jq", "--template":
		switch key {
		case "pr diff", "workflow view", "gist list", "gist view",
			"ruleset list", "ruleset view", "ruleset check", "alias list", "extension list":
			return false
		default:
			return true
		}
	case "--json":
		switch key {
		case "pr diff", "workflow view", "gist list", "gist view",
			"project list", "project view", "project item-list", "project field-list",
			"ruleset list", "ruleset view", "ruleset check", "alias list", "extension list":
			return false
		default:
			return true
		}
	case "--repo":
		switch key {
		case "repo view", "repo list", "search repos", "auth status",
			"gist list", "gist view", "project list", "project view",
			"project item-list", "project field-list", "alias list", "extension list":
			return false
		default:
			return true
		}
	case "--limit":
		switch key {
		case "pr list", "issue list", "repo list", "label list", "gist list",
			"project list", "project item-list", "project field-list",
			"ruleset list", "cache list",
			"search code", "search commits", "search issues", "search prs", "search repos",
			"run list", "release list", "workflow list":
			return true
		default:
			return false
		}
	}
	switch key {
	case "pr diff":
		return flag == "--color" || flag == "--exclude"
	case "pr list":
		switch flag {
		case "--app", "--assignee", "--author", "--base", "--head", "--label", "--search", "--state":
			return true
		}
	case "pr checks":
		return flag == "--interval"
	case "issue list":
		switch flag {
		case "--app", "--assignee", "--author", "--label", "--mention", "--milestone", "--search", "--state", "--type":
			return true
		}
	case "repo view":
		return flag == "--branch"
	case "repo list":
		return flag == "--language" || flag == "--topic" || flag == "--visibility"
	case "label list":
		return flag == "--order" || flag == "--search" || flag == "--sort"
	case "search code":
		switch flag {
		case "--extension", "--filename", "--language", "--match", "--owner", "--size":
			return true
		}
	case "search commits":
		switch flag {
		case "--author", "--author-date", "--author-email", "--author-name",
			"--committer", "--committer-date", "--committer-email", "--committer-name",
			"--hash", "--order", "--owner", "--parent", "--sort", "--tree", "--visibility":
			return true
		}
	case "search issues":
		switch flag {
		case "--app", "--assignee", "--author", "--closed", "--commenter", "--comments",
			"--created", "--interactions", "--involves", "--label", "--language", "--match",
			"--mentions", "--milestone", "--order", "--owner", "--project", "--reactions",
			"--search-type", "--sort", "--state", "--team-mentions", "--updated", "--visibility":
			return true
		}
	case "search prs":
		switch flag {
		case "--app", "--assignee", "--author", "--base", "--checks", "--closed", "--commenter",
			"--comments", "--created", "--head", "--interactions", "--involves", "--label",
			"--language", "--match", "--mentions", "--merged-at", "--milestone", "--order",
			"--owner", "--project", "--reactions", "--review", "--review-requested", "--reviewed-by",
			"--sort", "--state", "--team-mentions", "--updated", "--visibility":
			return true
		}
	case "search repos":
		switch flag {
		case "--created", "--followers", "--forks", "--good-first-issues", "--help-wanted-issues",
			"--include-forks", "--language", "--license", "--match", "--number-topics", "--order",
			"--owner", "--size", "--sort", "--stars", "--topic", "--updated", "--visibility":
			return true
		}
	case "run view":
		return flag == "--attempt" || flag == "--job"
	case "run list":
		switch flag {
		case "--branch", "--commit", "--created", "--event", "--status", "--user", "--workflow":
			return true
		}
	case "release list":
		return flag == "--order"
	case "workflow view":
		return flag == "--ref"
	case "auth status":
		return flag == "--hostname"
	case "gist list":
		return flag == "--filter"
	case "gist view":
		return flag == "--filename"
	case "project list", "project view", "project field-list":
		return flag == "--format" || flag == "--owner"
	case "project item-list":
		switch flag {
		case "--field", "--field-id", "--format", "--owner", "--query":
			return true
		}
	case "ruleset list", "ruleset view":
		return flag == "--org"
	case "cache list":
		switch flag {
		case "--key", "--order", "--ref", "--sort":
			return true
		}
	}
	return false
}

func safeReadonlyGHStatus(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-e" || a == "-o" || a == "--exclude" || a == "--org":
			if i+1 >= len(args) {
				return false
			}
			i++
		case strings.HasPrefix(a, "--exclude=") || strings.HasPrefix(a, "--org="):
		case (strings.HasPrefix(a, "-e") || strings.HasPrefix(a, "-o")) && len(a) > 2:
		default:
			return false
		}
	}
	return true
}

// GitHubQuery validates the GitHub CLI subcommand and any value-consuming flags.
func GitHubQuery(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version") {
		return true
	}
	if args[0] == "api" {
		return apiRead(args[1:])
	}
	if args[0] == "status" {
		return safeReadonlyGHStatus(args[1:])
	}
	if len(args) < 2 {
		return false
	}
	switch args[0] {
	case "auth":
		if args[1] != "status" {
			return false
		}
	case "pr":
		switch args[1] {
		case "view", "diff", "list", "status", "checks":
		default:
			return false
		}
	case "issue":
		switch args[1] {
		case "view", "list", "status":
		default:
			return false
		}
	case "repo", "gist", "run", "release", "workflow":
		switch args[1] {
		case "view", "list":
		default:
			return false
		}
	case "project":
		switch args[1] {
		case "list", "view", "item-list", "field-list":
		default:
			return false
		}
	case "ruleset":
		switch args[1] {
		case "list", "view", "check":
		default:
			return false
		}
	case "label", "cache", "alias", "extension":
		if args[1] != "list" {
			return false
		}
	case "search":
		switch args[1] {
		case "code", "commits", "issues", "prs", "repos":
		default:
			return false
		}
	default:
		return false
	}
	isRunList := args[0] == "run" && args[1] == "list"
	isAuthStatus := args[0] == "auth" && args[1] == "status"
	isRulesetOrg := args[0] == "ruleset" && (args[1] == "list" || args[1] == "view")
	valFlags := ghShortValueFlags(args[0], args[1])
	for j := 2; j < len(args); j++ {
		a := args[j]
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "--") {
			flag, _, inline := strings.Cut(a, "=")
			if flag == "--web" || flag == "--output" || flag == "--watch" || (isAuthStatus && flag == "--show-token") {
				return false
			}
			// Only advance when a following token exists: trailing flags such as
			// `gh pr list --json` have no subsequent token to mask and list fields.
			if !inline && ghLongValueFlag(args[0], args[1], flag) && j+1 < len(args) {
				j++
			}
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			short, _, _ := strings.Cut(a[1:], "=")
			for k := 0; k < len(short); k++ {
				ch := short[k]
				if (ch == 'w' && !isRunList) || (ch == 'o' && !isRulesetOrg) || (isAuthStatus && ch == 't') {
					return false
				}
				// Stop scanning only when a short flag actually takes a value for this subcommand
				// so boolean flags (e.g. `gh run view -e`) cannot skip a following --web/-w/--watch.
				if strings.ContainsRune(valFlags, rune(ch)) {
					if k == len(short)-1 && !strings.ContainsRune(a, '=') {
						if j+1 >= len(args) {
							return false
						}
						j++
					}
					break
				}
			}
		}
	}
	return true
}

func isSafeGHAPIHeader(v string) bool {
	if v == "" || strings.HasPrefix(v, "@") || strings.ContainsAny(v, "\r\n") {
		return false
	}
	name, _, ok := strings.Cut(v, ":")
	if !ok {
		return false
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || strings.ContainsAny(name, " \t") {
		return false
	}
	switch name {
	case "authorization", "proxy-authorization", "cookie", "x-http-method-override":
		return false
	}
	return true
}

func apiRead(args []string) bool {
	endpoint := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			if endpoint || a == "" || strings.HasPrefix(a, "//") || strings.ContainsAny(a, "\\ \r\n") {
				return false
			}
			u, err := url.Parse(a)
			if err != nil || u.User != nil || u.IsAbs() && (u.Scheme != "https" || u.Host != "api.github.com" && u.Host != "github.com") {
				return false
			}
			endpoint = true
			continue
		}
		key, v, inline := strings.Cut(a, "=")
		switch key {
		case "--paginate", "--include", "-i", "--silent", "--slurp":
			if inline {
				return false
			}
			continue
		case "-X", "--method", "--jq", "-q", "--preview", "-p", "--cache", "-H", "--header":
		default:
			return false
		}
		if !inline {
			i++
			if i == len(args) {
				return false
			}
			v = args[i]
		}
		if v == "" || strings.HasPrefix(v, "-") {
			return false
		}
		switch key {
		case "-X", "--method":
			if !strings.EqualFold(v, "GET") && !strings.EqualFold(v, "HEAD") {
				return false
			}
		case "--cache":
			d, err := time.ParseDuration(v)
			if err != nil || d < 0 {
				return false
			}
		case "-H", "--header":
			if !isSafeGHAPIHeader(v) {
				return false
			}
		case "--jq", "-q":
			if !isSafeJqFilterExpr(v) {
				return false
			}
		}
	}
	return endpoint
}
