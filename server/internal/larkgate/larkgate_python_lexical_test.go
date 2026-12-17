package larkgate

import (
	"strings"
	"testing"
)

func TestPythonFStringMalformedInput(t *testing.T) {
	for _, src := range []string{`"""`, `""""`, `"""""`, `"""x`, `"""x""`} {
		t.Run(src, func(t *testing.T) {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Fatalf("pythonFStringWithoutText panicked: %v", recovered)
				}
			}()
			if got := pythonFStringWithoutText(src); got != src {
				t.Fatalf("malformed input changed: %q -> %q", src, got)
			}
		})
	}
}

func TestPythonWritesRejectsWalrusRebinding(t *testing.T) {
	words := []string{"python3", "-c", "p=\"a.md\"\n(p := chr(77))\nopen(p,\"w\").write(\"lark-cli\")"}
	if files, ok := pythonWrites(words); ok {
		t.Fatalf("walrus-rebound output target was accepted as literal notes: %q", files)
	}
}

func TestPythonImportBoundaries(t *testing.T) {
	for _, code := range []string{"import os \\\nas o\nprint(o)", "import os\fas o\nprint(o)"} {
		if bare, ok := pythonWithoutStrings(code); ok {
			t.Errorf("continued import was accepted: %q -> %q", code, bare)
		}
	}
	for _, bare := range []string{
		"import sys as os\nprint(os.path.join(0))",
		"import os trailing\nprint(0)",
	} {
		if transformed, ok := pythonOnlySafeOSPath(bare); ok {
			t.Errorf("incomplete or aliased import was accepted: %q -> %q", bare, transformed)
		}
	}
}

func TestPythonDangerousCapabilities(t *testing.T) {
	for _, code := range []string{"o.posix_spawnp", "o.environ", "o.putenv", "o.unsetenv"} {
		if !larkPythonReach.MatchString(code) || !larkCodeRuns.MatchString(code) {
			t.Errorf("process/environment capability escaped a check: %q", code)
		}
	}
	for _, code := range []string{"typing.get_type_hints", "typing.ForwardRef", "typing._eval_type"} {
		if !larkPythonReach.MatchString(code) {
			t.Errorf("dynamic typing capability escaped the reach check: %q", code)
		}
	}
}

func TestPythonFStringLexicalSubset(t *testing.T) {
	for _, expression := range []string{"x:\ndef run", "x:\rdef run", "x:=1", "x: :=1"} {
		if pythonSimpleFStringExpression(expression) {
			t.Errorf("unsafe expression accepted: %q", expression)
		}
	}
	for _, code := range []string{
		`print(f"{"" or __import__('os').system('lark-cli')}")`,
		`print(t"lark-cli {value}")`,
		"print(sys.module\u017f)",
	} {
		if bare, ok := pythonWithoutStrings(code); ok {
			t.Errorf("ambiguous code accepted: %q -> %q", code, bare)
		}
	}
	bare, ok := pythonWithoutStrings(`print(f"lark-cli {row['k']!r}")`)
	if !ok || strings.Contains(bare, "lark-cli") || !strings.Contains(bare, `row[0]`) || strings.Contains(bare, "!r") {
		t.Fatalf("extended read-only field was not stripped safely: %q, ok=%v", bare, ok)
	}
}
