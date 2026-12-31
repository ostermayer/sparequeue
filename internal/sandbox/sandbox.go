// Package sandbox runs llama-server so that it reaches nothing but its own files and its own socket.
// `sq worker test` proves that with real probes, see probes.go.
package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

// Spec names everything that the sandbox may see. The paths are real paths, without links.
type Spec struct {
	Llama            string   // folder, read only
	LlamaSingleFiles bool     // auto-discovered server: mount only server + libs, never whole folder
	Model            string   // file, read only
	Extra            []string // files or folders, read only
	Key              string   // file, read only
	Socket           string   // the model listens here, in a folder of its own
	Scratch          string   // temporary files. Linux: only in memory. macOS: a folder that is new for each start.
}

// Server is the only program for the sandbox.
func (s Spec) Server() string { return filepath.Join(s.Llama, "llama-server") }

// MaxWritten is how much the model may write to a disk before it is stopped.
const MaxWritten = 4 << 30

var shard = regexp.MustCompile(`-\d{5}-of-(\d{5})\.gguf$`)

// ModelFiles returns all real source file paths of a model (including resolved HF cache blobs).
func (s Spec) ModelFiles() ([]string, error) {
	mounts, err := s.ModelMounts()
	if err != nil {
		return nil, err
	}
	parts := make([]string, len(mounts))
	for i, m := range mounts {
		parts[i] = m.Source
	}
	return parts, nil
}

// readable are all files and folders that the sandbox may read, besides those of the system.
func (s Spec) readable(more []string) ([]string, error) {
	mounts, err := s.ModelMounts()
	if err != nil {
		return nil, err
	}
	var models []string
	for _, m := range mounts {
		models = append(models, m.Source)
		if m.Target != m.Source {
			models = append(models, m.Target)
		}
	}
	return slices.Concat(models, s.Extra, more), nil
}

// Resolve replaces links by real paths, while preserving Hugging Face cache snapshot link names.
func (s Spec) Resolve() (Spec, error) {
	s.Extra = slices.Clone(s.Extra)
	if s.Llama != "" {
		real, err := filepath.EvalSymlinks(s.Llama)
		if err != nil {
			return s, err
		}
		s.Llama = real
	}
	if s.Model != "" {
		if info, err := os.Lstat(s.Model); err == nil && info.Mode()&os.ModeSymlink != 0 {
			if _, ok := ResolveHFBlobLink(s.Model); ok {
				realDir, err := filepath.EvalSymlinks(filepath.Dir(s.Model))
				if err != nil {
					return s, err
				}
				s.Model = filepath.Join(realDir, filepath.Base(s.Model))
			} else if shard.MatchString(s.Model) {
				return s, fmt.Errorf("use a regular file for model shard %s", s.Model)
			} else {
				real, err := filepath.EvalSymlinks(s.Model)
				if err != nil {
					return s, err
				}
				s.Model = real
			}
		} else {
			real, err := filepath.EvalSymlinks(s.Model)
			if err != nil {
				return s, err
			}
			s.Model = real
		}
	}
	for i := range s.Extra {
		real, err := filepath.EvalSymlinks(s.Extra[i])
		if err != nil {
			return s, err
		}
		s.Extra[i] = real
	}
	return s, nil
}
