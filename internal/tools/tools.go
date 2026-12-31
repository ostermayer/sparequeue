// Package tools gives a model read-only access to one folder. os.Root refuses every path and link that leaves it.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/text"
)

const (
	maxOutputBytes = 50 << 10
	maxLineBytes   = 2000
	maxPattern     = 1000
	maxEntries     = 1000 // of ls and find
	maxMatches     = 200  // of grep
	defaultLines   = 1000 // of read
)

// Tree is the code of one review.
type Tree struct {
	root *os.Root
}

func Open(folder string) (*Tree, error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, err
	}
	return &Tree{root}, nil
}

func (t *Tree) Close() error { return t.root.Close() }

// Definitions describe the tools to the model.
var Definitions = []llm.Tool{
	llm.NewTool("read", "Read a text file. Each line starts with its number.", `{"type":"object","properties":{
		"path":{"type":"string","description":"File, relative to the repository"},
		"offset":{"type":"integer","description":"First line, from 1 (default: 1)"},
		"limit":{"type":"integer","description":"Number of lines (default: 1000)"}},"required":["path"]}`),
	llm.NewTool("grep", "Search the text of files for a regular expression (RE2). Prints path:line: text.", `{"type":"object","properties":{
		"pattern":{"type":"string"},
		"path":{"type":"string","description":"File or folder (default: the whole repository)"},
		"glob":{"type":"string","description":"Only files that match, such as *.go or src/**/*.ts"},
		"ignore_case":{"type":"boolean"}},"required":["pattern"]}`),
	llm.NewTool("find", "Find files by a glob pattern, such as *.go or src/**/*.ts. * ? and ** are special.", `{"type":"object","properties":{
		"pattern":{"type":"string"},
		"path":{"type":"string","description":"Folder (default: the whole repository)"}},"required":["pattern"]}`),
	llm.NewTool("ls", "List a folder. Folders end with /.", `{"type":"object","properties":{
		"path":{"type":"string","description":"Folder (default: the top of the repository)"}}}`),
}

type arguments struct {
	Path       string `json:"path"`
	Pattern    string `json:"pattern"`
	Glob       string `json:"glob"`
	IgnoreCase bool   `json:"ignore_case"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
}

// Has reports whether this package runs the tool.
func Has(name string) bool {
	return name == "read" || name == "grep" || name == "find" || name == "ls"
}

// Run executes one call. The model reads the result, and also the text of the error.
func (t *Tree) Run(ctx context.Context, name, raw string) (string, error) {
	if !Has(name) {
		return "", fmt.Errorf("there is no tool %q", name)
	}
	var args arguments
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return "", fmt.Errorf("wrong arguments: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("wrong arguments: trailing data")
	}
	where, err := CleanPath(args.Path)
	if err != nil {
		return "", err
	}
	args.Path = where
	switch name {
	case "read":
		return t.read(ctx, args)
	case "grep":
		return t.grep(ctx, args)
	case "find":
		return t.find(ctx, args)
	case "ls":
		return t.list(args)
	}
	return "", fmt.Errorf("there is no tool %q", name)
}

// CleanPath canonicalizes a repository-relative path. The wall is os.Root.
func CleanPath(name string) (string, error) {
	cleaned := path.Clean(name) // "" becomes "."
	if !fs.ValidPath(cleaned) {
		return "", errors.New("use a path inside the repository, relative to its top, without a leading /")
	}
	return cleaned, nil
}

// CountLines returns the number of text lines, including a final line without a newline.
func (t *Tree) CountLines(ctx context.Context, name string) (int, error) {
	where, err := CleanPath(name)
	if err != nil {
		return 0, err
	}
	file, err := t.openFile(where)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	count := 0
	err = eachLine(ctx, file, func(int, string, bool) bool { count++; return true })
	return count, err
}

func (t *Tree) openFile(name string) (*os.File, error) {
	// Look first: opening a pipe would wait for ever
	info, err := t.root.Stat(name)
	if err != nil {
		return nil, plainError(name, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s is a folder. Use ls", name)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", name)
	}
	file, err := t.root.Open(name)
	return file, plainError(name, err)
}

func plainError(name string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s does not exist. Use find or ls", text.Cut(name, 200))
	}
	return err
}

// output collects lines up to a limit.
type output struct {
	lines, maxLines int
	full            bool
	text            strings.Builder
}

func (o *output) add(line string) bool {
	if o.lines >= o.maxLines || o.text.Len()+len(line)+1 > maxOutputBytes {
		o.full = true
		return false
	}
	o.lines++
	o.text.WriteString(line)
	o.text.WriteByte('\n')
	return true
}

func (o *output) result(empty, whenFull string) string {
	if o.full {
		return o.text.String() + "[Cut here. " + whenFull + "]"
	}
	if o.lines == 0 {
		return empty
	}
	return o.text.String()
}

// Exists returns an error for the model if there is no such file or folder.
func (t *Tree) Exists(name string) error {
	where, err := CleanPath(name)
	if err != nil {
		return err
	}
	_, err = t.root.Stat(where)
	return plainError(where, err)
}
