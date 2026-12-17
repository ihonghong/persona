package db

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func canonicalPGType(typ string) string {
	typ = strings.ToLower(strings.TrimSpace(typ))
	if typ == "bool" {
		return "boolean"
	}
	return typ
}

func extractJSONBBuildObjectArgs(sql string) ([][]string, error) {
	const marker = "jsonb_build_object("
	var calls [][]string
	pos := 0
	for {
		idx := strings.Index(sql[pos:], marker)
		if idx < 0 {
			break
		}
		start := pos + idx + len(marker)
		depth := 1
		inQuote := false
		inLineComment := false
		argStart := start
		var args []string
		i := start
		for i < len(sql) && depth > 0 {
			ch := sql[i]
			if inLineComment {
				if ch == '\n' {
					inLineComment = false
				}
				i++
				continue
			}
			if !inQuote && ch == '-' && i+1 < len(sql) && sql[i+1] == '-' {
				inLineComment = true
				i += 2
				continue
			}
			if ch == '\'' {
				inQuote = !inQuote
				i++
				continue
			}
			if !inQuote {
				switch ch {
				case '(':
					depth++
				case ')':
					depth--
					if depth == 0 {
						args = append(args, strings.TrimSpace(sql[argStart:i]))
					}
				case ',':
					if depth == 1 {
						args = append(args, strings.TrimSpace(sql[argStart:i]))
						argStart = i + 1
					}
				}
			}
			i++
		}
		calls = append(calls, args)
		pos = i
	}
	return calls, nil
}

// TestPutNodeSessionSQLParameterConsistency runs without a Postgres fixture so merge shifts in
// PutNodeSession's placeholder numbering (e.g. $53::boolean vs $53::jsonb) or exceeding
// PostgreSQL's 100-argument function limit fail immediately in unit tests.
func TestPutNodeSessionSQLParameterConsistency(t *testing.T) {
	castRe := regexp.MustCompile(`\$(\d+)::([a-zA-Z_]+)`)
	anyParamRe := regexp.MustCompile(`\$(\d+)`)
	optCastRe := regexp.MustCompile(`\$(\d+)(?:::([a-zA-Z_]+))?`)

	// 1. Every $N cast across the full statement must agree on one canonical PostgreSQL type.
	paramTypes := map[int]string{}
	for _, m := range castRe.FindAllStringSubmatch(putNodeSessionSQL, -1) {
		num, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatalf("bad param number %q: %v", m[1], err)
		}
		typ := canonicalPGType(m[2])
		if prev, ok := paramTypes[num]; ok && prev != typ {
			t.Fatalf("parameter $%d has conflicting SQL casts: %s vs %s", num, prev, typ)
		}
		paramTypes[num] = typ
	}

	// 2. Placeholders must form a contiguous 1..maxParam range with no gaps.
	seen := map[int]bool{}
	maxParam := 0
	for _, m := range anyParamRe.FindAllStringSubmatch(putNodeSessionSQL, -1) {
		num, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatalf("bad param number %q: %v", m[1], err)
		}
		seen[num] = true
		if num > maxParam {
			maxParam = num
		}
	}
	if maxParam == 0 {
		t.Fatal("putNodeSessionSQL contains no positional parameters")
	}
	for i := 1; i <= maxParam; i++ {
		if !seen[i] {
			t.Fatalf("putNodeSessionSQL is missing parameter $%d (max=$%d)", i, maxParam)
		}
	}

	// 3. The d.pool.Exec call inside PutNodeSession must pass exactly maxParam SQL arguments.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "node_sessions.go", nil, 0)
	if err != nil {
		t.Fatalf("parse node_sessions.go: %v", err)
	}
	execArgs := -1
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "PutNodeSession" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Exec" {
				return true
			}
			// Exec(ctx, putNodeSessionSQL, arg1, ..., argN)
			execArgs = len(call.Args) - 2
			return false
		})
	}
	if execArgs != maxParam {
		t.Fatalf("PutNodeSession Exec passes %d SQL arguments, but putNodeSessionSQL references $1..$%d", execArgs, maxParam)
	}

	// 4. Match updated values to their INSERT parameters. Check cross-field guards separately.
	parts := strings.SplitN(putNodeSessionSQL, "ON CONFLICT (key)", 2)
	if len(parts) != 2 {
		t.Fatal("putNodeSessionSQL missing ON CONFLICT (key) clause")
	}
	insertCalls, err := extractJSONBBuildObjectArgs(parts[0])
	if err != nil || len(insertCalls) == 0 {
		t.Fatalf("expected INSERT jsonb_build_object call(s), got %d (err=%v)", len(insertCalls), err)
	}

	insertFields := map[string]map[int]string{}
	for callIdx, args := range insertCalls {
		if len(args)%2 != 0 {
			t.Fatalf("INSERT jsonb_build_object[%d] has odd arg count %d", callIdx, len(args))
		}
		if len(args) > 100 {
			t.Fatalf("INSERT jsonb_build_object[%d] has %d arguments, exceeding PostgreSQL's 100-argument limit", callIdx, len(args))
		}
		for i := 0; i < len(args); i += 2 {
			key := strings.Trim(args[i], "'")
			if _, dup := insertFields[key]; dup {
				t.Fatalf("INSERT jsonb_build_object duplicates key %q", key)
			}
			refs := castRe.FindAllStringSubmatch(args[i+1], -1)
			if len(refs) == 0 {
				t.Fatalf("INSERT jsonb_build_object key %q value %q has no typed $N::type cast", key, args[i+1])
			}
			params := make(map[int]string, len(refs))
			for _, ref := range refs {
				num, _ := strconv.Atoi(ref[1])
				params[num] = canonicalPGType(ref[2])
			}
			insertFields[key] = params
		}
	}

	for _, required := range []string{
		"segment_operation", "segment_retired", "automatic_compacts", "fresh_fork", "inherited_title",
		"segment_inputs", "recovery_pending", "recovery_hook_pending", "stop_cause", "stop_cause_at",
		"discussion_ledger", "discussion_revision",
	} {
		if _, ok := insertFields[required]; !ok {
			t.Fatalf("INSERT jsonb_build_object missing expected key %q", required)
		}
	}

	singleParam := func(key string) string {
		params := insertFields[key]
		if len(params) != 1 {
			t.Fatalf("expected single param for %q, got %v", key, params)
		}
		for num := range params {
			return "$" + strconv.Itoa(num)
		}
		return ""
	}

	sawLedger := false
	updateCalls, err := extractJSONBBuildObjectArgs(parts[1])
	if err != nil || len(updateCalls) == 0 {
		t.Fatalf("expected ON CONFLICT jsonb_build_object calls, got %d (err=%v)", len(updateCalls), err)
	}
	for callIdx, args := range updateCalls {
		if len(args)%2 != 0 {
			t.Fatalf("ON CONFLICT jsonb_build_object[%d] has odd arg count %d: %v", callIdx, len(args), args)
		}
		if len(args) > 100 {
			t.Fatalf("ON CONFLICT jsonb_build_object[%d] has %d arguments, exceeding PostgreSQL's 100-argument limit", callIdx, len(args))
		}
		for i := 0; i < len(args); i += 2 {
			key := strings.Trim(args[i], "'")
			valExpr := args[i+1]
			if key == "discussion_ledger" {
				// The CASE compares revisions to preserve newer discussion state.
				// Exempt only this comparison, never another value using the revision.
				sawLedger = true
				revision := singleParam("discussion_revision") + "::bigint"
				ledger := singleParam(key) + "::text"
				guard := "COALESCE((settings.value->>'discussion_revision')::bigint, 0) >= GREATEST(1, " + revision + ")"
				valExpr = strings.Join(strings.Fields(valExpr), " ")
				when, branch, ok := strings.Cut(valExpr, " THEN ")
				if !ok || !strings.HasSuffix(when, guard) || !strings.HasSuffix(branch, " ELSE "+ledger+" END") {
					t.Fatalf("unexpected discussion ledger revision guard or value binding: %s", valExpr)
				}
				valExpr = strings.TrimSuffix(when, guard) + " THEN " + branch
			}
			refs := optCastRe.FindAllStringSubmatch(valExpr, -1)
			if key == "started_at_unknown" {
				// started_at_unknown checks $6::timestamptz (started_at) to preserve legacy unknown starts.
				if len(refs) != 1 || refs[0][1] != "6" || canonicalPGType(refs[0][2]) != "timestamptz" {
					t.Fatalf("ON CONFLICT started_at_unknown expression %q must reference only $6::timestamptz", valExpr)
				}
				continue
			}
			allowed, ok := insertFields[key]
			if !ok {
				t.Fatalf("ON CONFLICT updates unknown key %q not present in INSERT jsonb_build_object", key)
			}
			for _, ref := range refs {
				num, _ := strconv.Atoi(ref[1])
				wantTyp, ok := allowed[num]
				if !ok {
					t.Fatalf("ON CONFLICT key %q references $%d, allowed params from INSERT: %v", key, num, allowed)
				}
				if ref[2] != "" && canonicalPGType(ref[2]) != wantTyp {
					t.Fatalf("ON CONFLICT key %q casts $%d as %s, want %s", key, num, canonicalPGType(ref[2]), wantTyp)
				}
			}
		}
	}

	if !sawLedger {
		t.Fatal("ON CONFLICT is missing the discussion ledger update")
	}

	// Verify stop_cause / stop_cause_at tie-breaker in the CASE header references the right params.
	stopAtRef := singleParam("stop_cause_at")
	stopCauseRef := singleParam("stop_cause")
	if !strings.Contains(parts[1], "stop_cause_at')::bigint, 0) > "+stopAtRef) {
		t.Fatalf("ON CONFLICT stop_cause_at comparison does not use %s", stopAtRef)
	}
	if !strings.Contains(parts[1], "AND "+stopCauseRef+" <> 'user'") {
		t.Fatalf("ON CONFLICT stop_cause comparison does not use %s", stopCauseRef)
	}
}
