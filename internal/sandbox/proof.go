package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ostermayer/sparequeue/internal/files"
)

// ErrNotTested means that `worker test` has not passed for what would start now.
var ErrNotTested = errors.New("the sandbox is not tested for this version. Run: sq worker test")

// Fingerprint changes with everything that a passed test depends on: this program, the sandbox, llama.cpp, the model,
// the paths, the arguments and the system.
func Fingerprint(spec Spec, arguments []string) (string, error) {
	return FingerprintContext(context.Background(), spec, arguments)
}

func FingerprintContext(ctx context.Context, spec Spec, arguments []string) (string, error) {
	own, err := os.Executable()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "linux" {
		// A package update can replace the path while this binary runs.
		own = "/proc/self/exe"
	}
	program, err := hashContext(ctx, own)
	if err != nil {
		return "", err
	}
	facts, err := systemFacts(spec)
	if err != nil {
		return "", err
	}
	total := sha256.New()
	fmt.Fprintf(total, "%q\n%q\n%q\n%q\n%q\n%t\n", program, facts, arguments,
		[]string{spec.Llama, spec.Model, spec.Key, spec.Socket, spec.Scratch}, spec.Extra, spec.singleLlamaFiles())
	if spec.singleLlamaFiles() {
		for _, p := range llamaProofFiles(spec) {
			if err := hashFolder(ctx, total, p); err != nil {
				return "", err
			}
		}
	} else {
		if err := hashFolder(ctx, total, spec.Llama); err != nil {
			return "", err
		}
	}
	mounts, err := spec.ModelMounts()
	if err != nil {
		return "", err
	}
	for _, m := range mounts {
		fmt.Fprintf(total, "model %q -> %q\n", m.Target, m.Source)
		if err := hashFolder(ctx, total, m.Source); err != nil {
			return "", err
		}
	}
	for _, path := range spec.Extra {
		if err := hashFolder(ctx, total, path); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(total.Sum(nil)), nil
}

// A replacement can keep a file's length and timestamp. Include the contents
// of each shard, library and explicitly shared file in the proof.
func hashFolder(ctx context.Context, to io.Writer, folder string) error {
	return filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var content string
		if entry.Type().IsRegular() {
			content, err = hashContext(ctx, path)
		} else if entry.Type()&fs.ModeSymlink != 0 { // a changed link is a changed library
			content, err = os.Readlink(path)
			if err == nil {
				info, statErr := os.Stat(path)
				if statErr != nil {
					return statErr
				}
				if !info.Mode().IsRegular() {
					return fmt.Errorf("remove the link to a folder or special file at %s", path)
				}
				var digest string
				digest, err = hashContext(ctx, path)
				content += " " + digest
			}
		} else if !entry.IsDir() {
			return fmt.Errorf("remove the special file at %s", path)
		}
		fmt.Fprintf(to, "%q %v %q\n", path, entry.Type(), content)
		return err
	})
}

func hashFile(path string) (string, error) {
	return hashContext(context.Background(), path)
}

type scan struct {
	ctx  context.Context
	file *os.File
}

func (s scan) Read(b []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.file.Read(b)
}
func hashContext(ctx context.Context, path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	sum := sha256.New()
	_, err = io.Copy(sum, scan{ctx, file})
	return hex.EncodeToString(sum.Sum(nil)), err
}

// SaveProof remembers that the test passed for this fingerprint.
func SaveProof(path, fingerprint string) error { return files.Write(path, []byte(fingerprint)) }

// CheckProof returns ErrNotTested unless the last passed test had this fingerprint.
func CheckProof(path, fingerprint string) error {
	saved, err := os.ReadFile(path)
	if fingerprint == "" || err != nil || string(saved) != fingerprint {
		return ErrNotTested
	}
	return nil
}

func mustBeSocket(path string) error {
	info, err := os.Lstat(path)
	if err == nil && info.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%s is not a socket", path)
	}
	return err
}
