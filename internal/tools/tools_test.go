package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const secret = "canary-outside-the-tree"

// testTree has two links that leave it. A real export has no links, so this tests the second wall.
func testTree(t testing.TB) *Tree {
	t.Helper()
	base := t.TempDir()
	folder := filepath.Join(base, "tree")
	files := map[string]string{
		"main.go":            "package main\n\nfunc main() {}\n",
		"src/deep/a.ts":      "const Answer = 42;\n",
		"src/b.ts":           "let x\n",
		"empty":              "",
		"binary":             "\x00Answer",
		"long":               strings.Repeat("x", 300_000) + "\nend\n",
		"many":               strings.Repeat("line\n", 5000),
		"../secret/file.txt": secret,
	}
	for name, content := range files {
		path := filepath.Join(folder, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink("../secret", filepath.Join(folder, "link"))
	_ = os.Symlink(filepath.Join(base, "secret", "file.txt"), filepath.Join(folder, "filelink"))
	tree, err := Open(folder)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tree.Close() })
	return tree
}

func run(t *testing.T, tree *Tree, name string, args map[string]any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	return tree.Run(t.Context(), name, string(raw))
}

func TestTools(t *testing.T) {
	tree := testTree(t)
	for _, test := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"read", map[string]any{"path": "./main.go"}, "1: package main\n2: \n3: func main() {}\n"},
		{"read", map[string]any{"path": "main.go", "offset": 3}, "3: func main() {}\n"},
		{"read", map[string]any{"path": "main.go", "limit": 1}, "1: package main\n[Cut here. Read on with offset 2.]"},
		{"read", map[string]any{"path": "empty"}, "(empty file)"},
		{"grep", map[string]any{"pattern": "answer", "ignore_case": true, "glob": "*.ts"}, "src/deep/a.ts:1: const Answer = 42;\n"},
		{"grep", map[string]any{"pattern": "main", "path": "main.go"}, "main.go:1: package main\nmain.go:3: func main() {}\n"},
		{"grep", map[string]any{"pattern": "a", "glob": "nothing"}, "No match."},
		{"find", map[string]any{"pattern": "*.ts"}, "src/b.ts\nsrc/deep/a.ts\n"},
		{"find", map[string]any{"pattern": "src/**/*.ts"}, "src/b.ts\nsrc/deep/a.ts\n"},
		{"find", map[string]any{"pattern": "src/*.ts"}, "src/b.ts\n"},
		{"find", map[string]any{"path": "src", "pattern": "deep/*.ts"}, "src/deep/a.ts\n"},
		{"grep", map[string]any{"path": "src", "glob": "deep/*.ts", "pattern": "Answer"}, "src/deep/a.ts:1: const Answer = 42;\n"},
		{"ls", map[string]any{"path": "src"}, "b.ts\ndeep/\n"},
	} {
		got, err := run(t, tree, test.tool, test.args)
		if err != nil || got != test.want {
			t.Errorf("%s %v = %q, %v", test.tool, test.args, got, err)
		}
	}
}

func TestLargeResultsAreCut(t *testing.T) {
	tree := testTree(t)
	for name, args := range map[string]map[string]any{
		"read": {"path": "many", "limit": 1 << 40},
		"grep": {"pattern": "line"},
	} {
		got, err := run(t, tree, name, args)
		if err != nil || len(got) > maxOutputBytes+200 || !strings.Contains(got, "[Cut here.") {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
	}
	got, err := run(t, tree, "read", map[string]any{"path": "long"})
	if err != nil || len(got) > maxLineBytes+100 || !strings.Contains(got, "2: end") {
		t.Errorf("long line: %d bytes, %v", len(got), err)
	}
}

func TestNothingLeavesTheTree(t *testing.T) {
	tree := testTree(t)
	paths := []string{"../secret/file.txt", "/etc/passwd", "link/file.txt", "filelink", "src/../../secret/file.txt", "link", ".."}
	for _, path := range paths {
		for _, tool := range []string{"read", "ls", "grep", "find"} {
			got, err := run(t, tree, tool, map[string]any{"path": path, "pattern": ".*"})
			if strings.Contains(got, secret) || strings.Contains(got, "file.txt") {
				t.Errorf("%s %s left the tree: %q", tool, path, got)
			}
			if tool == "read" && err == nil {
				t.Errorf("read %s gave no error", path)
			}
		}
		if _, err := tree.CountLines(t.Context(), path); err == nil {
			t.Errorf("CountLines %s gave no error", path)
		}
	}
	if got, _ := run(t, tree, "grep", map[string]any{"pattern": "canary"}); got != "No match." && !strings.Contains(got, "No match.\n[Note:") {
		t.Errorf("grep followed a link: %q", got)
	}
	// Searching the long-line file must note that the >64 KiB tail was not searched.
	if got, err := run(t, tree, "grep", map[string]any{"path": "long", "pattern": "needle"}); err != nil || !strings.Contains(got, "long:1") || !strings.Contains(got, "exceeded") {
		t.Errorf("expected long-line notice, got %q err=%v", got, err)
	}
	// Canceled context stops CountLines.
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := tree.CountLines(canceled, "many"); err == nil {
		t.Error("CountLines ignored canceled context")
	}
	// Unknown JSON arguments must be refused.
	if _, err := tree.Run(t.Context(), "ls", `{"extra":1}`); err == nil || !strings.Contains(err.Error(), "wrong arguments") {
		t.Errorf("unknown field accepted: %v", err)
	}
}

func TestErrorsExplain(t *testing.T) {
	tree := testTree(t)
	for want, call := range map[string][2]string{
		"does not exist": {"read", `{"path":"nope"}`},
		"is a folder":    {"read", `{"path":"src"}`},
		"binary":         {"read", `{"path":"binary"}`},
		"only 3 lines":   {"read", `{"path":"main.go","offset":9}`},
		"missing":        {"grep", `{"pattern":"("}`},
		"pattern needs":  {"find", `{}`},
		"no tool":        {"write", `{}`},
		"wrong argument": {"read", `{"path":5}`},
	} {
		if _, err := tree.Run(t.Context(), call[0], call[1]); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", call, err, want)
		}
	}
}

func FuzzArguments(f *testing.F) {
	tree := testTree(f)
	f.Add("read", `{"path":"main.go","offset":-1,"limit":-5}`)
	f.Add("grep", `{"pattern":"(a*)*b","path":"link"}`)
	f.Add("find", `{"pattern":"**/../**","path":"src/.."}`)
	f.Fuzz(func(t *testing.T, name, raw string) {
		got, _ := tree.Run(context.Background(), name, raw)
		if strings.Contains(got, secret) || len(got) > maxOutputBytes+200 {
			t.Errorf("%d bytes, left the tree: %v", len(got), strings.Contains(got, secret))
		}
	})
}
