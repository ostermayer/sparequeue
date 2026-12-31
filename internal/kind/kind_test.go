package kind

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const good = `{"name":"summarize","instructions":"Summarize.","tools":["read"],"needs_code":true,"result":"text"}`

func TestTheBuiltinKindsAreValid(t *testing.T) {
	for name, result := range map[string]Result{"review": Findings, "task": Text} {
		if kind, err := Load("", name); err != nil || kind.Result != result {
			t.Errorf("%s: %+v, %v", name, kind, err)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string][2]string{
		"another tool":      {`"read"`, `"bash"`},
		"an unknown field":  {`"tools"`, `"command":"id","tools"`},
		"a higher limit":    {`"tools"`, `"limits":{"steps":9999},"tools"`},
		"an unknown result": {`"text"`, `"patch"`},
		"no instructions":   {`Summarize.`, ` `},
		"code without tool": {`["read"]`, `[]`},
		"a path as name":    {`summarize`, `../summarize`},
		"findings alone":    {`true,"result":"text"`, `false,"result":"findings"`},
	} {
		if _, err := Parse([]byte(strings.Replace(good, change[0], change[1], 1))); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestAFileCannotReplaceABuiltinKind(t *testing.T) {
	folder := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("summarize.json", good)
	write("other.json", good)
	write("review.json", strings.Replace(good, "summarize", "review", 1))
	if kind, err := Load(folder, "review"); err != nil || kind.Result != Findings {
		t.Errorf("%+v, %v", kind, err)
	}
	if _, err := Load(folder, "other"); err == nil {
		t.Error("a file with another name inside was accepted")
	}
	all, err := List(folder)
	if err != nil || len(all) != 5 {
		t.Fatalf("%+v, %v", all, err)
	}
	for _, one := range all {
		if bad := !one.Builtin && one.Name != "summarize"; bad != (one.Err != nil) {
			t.Errorf("%s: %v", one.Name, one.Err)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(good))
	f.Fuzz(func(t *testing.T, data []byte) {
		kind, err := Parse(data)
		if err != nil {
			return
		}
		for _, tool := range kind.Tools {
			if tool != "read" && tool != "grep" && tool != "find" && tool != "ls" {
				t.Errorf("the tool %q", tool)
			}
		}
	})
}
