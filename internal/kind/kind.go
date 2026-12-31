// Package kind describes the kinds of jobs. A kind is data: it chooses from what this program offers, and can never add
// a tool, a program, a path, an address or a higher limit.
package kind

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ostermayer/sparequeue/internal/files"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/tools"
)

// Result is the form in which a model reports its work.
type Result string

const (
	Findings Result = "findings" // each with a file and a line
	Text     Result = "text"     // one text
)

// Kind is one file. Each job keeps a copy of its kind.
type Kind struct {
	Name         string   `json:"name"`
	Instructions string   `json:"instructions"` // for the model, before the brief
	Tools        []string `json:"tools"`        // the model gets them only if the job has code
	NeedsCode    bool     `json:"needs_code"`
	Result       Result   `json:"result"`
}

const (
	maxFileBytes = 64 << 10
	ending       = ".json"
)

//go:embed builtin/*.json
var builtinFiles embed.FS

// Folder is where the user keeps own kinds: beside the configuration file.
func Folder(paths config.Paths) string { return filepath.Join(filepath.Dir(paths.Config), "kinds") }

// Load finds a kind by its name. A file of the user can't replace a built-in kind.
func Load(folder, name string) (Kind, error) {
	if !config.ValidName(name) {
		return Kind{}, fmt.Errorf("%q is not a valid name for a kind", name)
	}
	data, err := builtinFiles.ReadFile("builtin/" + name + ending)
	if errors.Is(err, fs.ErrNotExist) {
		data, err = readFile(filepath.Join(folder, name+ending))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return Kind{}, fmt.Errorf("there is no kind %q. `sq kinds` lists all", name)
	} else if err != nil {
		return Kind{}, err
	}
	kind, err := Parse(data)
	if err == nil && kind.Name != name {
		err = fmt.Errorf("the file has the name %q inside", kind.Name)
	}
	if err != nil {
		return Kind{}, fmt.Errorf("kind %s: %w", name, err)
	}
	return kind, nil
}

func readFile(path string) ([]byte, error) {
	file, err := files.OpenOwned(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, maxFileBytes+1))
}

// Parse decodes a kind strictly.
func Parse(data []byte) (Kind, error) {
	if len(data) > maxFileBytes {
		return Kind{}, errors.New("the file is too large")
	}
	var kind Kind
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&kind); err != nil {
		return Kind{}, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Kind{}, errors.New("there is more text after the end")
	}
	return kind, kind.Check()
}

// Check refuses what this version does not know. It runs again before a job starts, because a newer version could have
// added the job.
func (k Kind) Check() error {
	if !config.ValidName(k.Name) {
		return fmt.Errorf("the name %q is not valid: use a-z, 0-9 and -", k.Name)
	}
	if strings.TrimSpace(k.Instructions) == "" {
		return errors.New("it needs instructions")
	}
	for _, name := range k.Tools {
		if !tools.Has(name) {
			return fmt.Errorf("there is no tool %q. Choose from read, grep, find and ls", name)
		}
	}
	if k.NeedsCode && len(k.Tools) == 0 {
		return errors.New("it needs code, but has no tool to read it")
	}
	switch k.Result {
	case Text:
	case Findings:
		if !k.NeedsCode {
			return errors.New(`the result "findings" needs code, because each finding names a file and a line`)
		}
	default:
		return fmt.Errorf(`this version does not know the result %q. Use "findings" or "text"`, k.Result)
	}
	return nil
}

// Listed is a kind for `sq kinds`. A file with an error is listed too.
type Listed struct {
	Name    string
	Builtin bool
	Kind    Kind
	Err     error
}

// List returns the built-in kinds and those of the user.
func List(folder string) ([]Listed, error) {
	var all []Listed
	for _, builtin := range []bool{true, false} {
		var entries []fs.DirEntry
		var err error
		if builtin {
			entries, err = builtinFiles.ReadDir("builtin")
		} else {
			entries, err = os.ReadDir(folder)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, entry := range entries {
			name, isKind := strings.CutSuffix(entry.Name(), ending)
			if !isKind {
				continue
			}
			if !builtin && slices.ContainsFunc(all, func(l Listed) bool { return l.Builtin && l.Name == name }) {
				all = append(all, Listed{Name: name, Err: errors.New("a file can't replace a built-in kind")})
				continue
			}
			kind, err := Load(folder, name)
			all = append(all, Listed{Name: name, Builtin: builtin, Kind: kind, Err: err})
		}
	}
	return all, nil
}
