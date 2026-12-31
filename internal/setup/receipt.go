package setup

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/sandbox"
)

var linkFunc = os.Link

type modelReceipt struct {
	Source   string `json:"source,omitempty"`
	Revision string `json:"revision,omitempty"`
	Path     string `json:"path,omitempty"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
}

func receiptPath(folder, baseName string) string {
	return filepath.Join(folder, ".sparequeue-downloads", baseName+".receipt")
}

// supportsHardLink probes with a tiny temporary file before a large download starts.
func supportsHardLink(base, folder string) bool {
	probe, err := os.CreateTemp(base, ".link-probe-")
	if err != nil {
		return false
	}
	src := probe.Name()
	_ = probe.Close()
	defer os.Remove(src)
	dst := filepath.Join(folder, ".sparequeue-link-probe-"+filepath.Base(src))
	if err := linkFunc(src, dst); err != nil {
		return false
	}
	_ = os.Remove(dst)
	return true
}

func writeReceipt(folder, baseName, source, revision, relPath string, size int64, digest string) error {
	r := modelReceipt{Source: source, Revision: revision, Path: relPath, Name: baseName, Size: size, SHA256: digest}
	return files.WriteJSON(receiptPath(folder, baseName), r)
}

func readReceipt(folder, baseName string) (modelReceipt, bool) {
	raw, err := os.ReadFile(receiptPath(folder, baseName))
	if err != nil {
		return modelReceipt{}, false
	}
	var r modelReceipt
	if json.Unmarshal(raw, &r) != nil || r.Name != baseName || r.Size <= 0 || !digest.MatchString(r.SHA256) {
		return modelReceipt{}, false
	}
	return r, true
}

func ownedHardLink(src, dst string) bool {
	a, e := os.Lstat(src)
	b, err := os.Lstat(dst)
	return e == nil && err == nil && a.Mode().IsRegular() && b.Mode().IsRegular() && os.SameFile(a, b)
}

func ownedReceipt(folder, file string) bool {
	return ownedReceiptContext(context.Background(), folder, file)
}

func ownedReceiptContext(ctx context.Context, folder, file string) bool {
	baseName := filepath.Base(file)
	raw, err := os.ReadFile(receiptPath(folder, baseName))
	if err != nil {
		return false
	}
	var r modelReceipt
	if json.Unmarshal(raw, &r) != nil || r.Name != baseName || r.Size <= 0 || !digest.MatchString(r.SHA256) {
		return false
	}
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() != r.Size {
		return false
	}
	got, err := fileSHA256(ctx, file)
	return err == nil && strings.EqualFold(got, r.SHA256)
}

func owned(folder, file string) bool {
	return ownedContext(context.Background(), folder, file)
}

func ownedContext(ctx context.Context, folder, file string) bool {
	src := filepath.Join(folder, ".sparequeue-downloads", filepath.Base(file))
	return ownedHardLink(src, file) || ownedReceiptContext(ctx, folder, file)
}

func fileSHA256(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		_, err := io.CopyN(h, f, 8<<20)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

type partInfo struct {
	staged, name, sha      string
	source, revision, path string
	size                   int64
}

func stageKey(source, revision, relPath string, part int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\n%s\n%s\n%d", source, revision, relPath, part)))
	return fmt.Sprintf("stage-%x", sum[:12])
}

func publishByReceipt(folder string, publish []partInfo) error {
	type moved struct{ src, dst, receipt string }
	var done []moved
	rollback := func() {
		for _, mv := range done {
			_ = os.Rename(mv.dst, mv.src)
			_ = os.Remove(mv.receipt)
		}
	}
	for i := len(publish) - 1; i >= 0; i-- {
		p := publish[i]
		src, dst := p.staged, filepath.Join(folder, p.name)
		if ownedReceipt(folder, dst) {
			continue
		}
		if _, statErr := os.Lstat(dst); !errors.Is(statErr, os.ErrNotExist) {
			rollback()
			if statErr == nil {
				return os.ErrExist
			}
			return statErr
		}
		if err := writeReceipt(folder, p.name, p.source, p.revision, p.path, p.size, p.sha); err != nil {
			rollback()
			return err
		}
		if err := os.Rename(src, dst); err != nil {
			_ = os.Remove(receiptPath(folder, p.name))
			rollback()
			return err
		}
		done = append(done, moved{src: src, dst: dst, receipt: receiptPath(folder, p.name)})
	}
	return nil
}

func withSuffix(base, tag string) string {
	if parts := split.FindStringSubmatch(base); parts != nil {
		return fmt.Sprintf("%s-%s-%s-of-%s.gguf", parts[1], tag, parts[2], parts[3])
	}
	return strings.TrimSuffix(base, ".gguf") + "-" + tag + ".gguf"
}

func nameCollides(folder, first string, c Catalog, m Model) bool {
	if folder == "" {
		return false
	}
	for i, f := range m.Files {
		name := modelPart(first, i, len(m.Files))
		pub := filepath.Join(folder, name)
		info, err := os.Lstat(pub)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() != f.Size || !owned(folder, pub) {
			return true
		}
		if f.SHA256 != "" {
			got, serr := fileSHA256(context.Background(), pub)
			if serr != nil || !strings.EqualFold(got, f.SHA256) {
				return true
			}
			continue
		}
		r, ok := readReceipt(folder, name)
		if !ok || r.Source != c.Source.ID || r.Revision != c.Revision || r.Path != m.Name {
			return true
		}
	}
	return false
}

// VerifyRemove checks ownership of a downloaded model without holding worker locks.
func VerifyRemove(ctx context.Context, folder, name string) ([]string, []os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if !segment.MatchString(name) || folder == "" {
		return nil, nil, errors.New("choose a downloaded model with sq models")
	}
	first := filepath.Join(folder, name+".gguf")
	// An earlier removal can have stopped halfway, so take the parts that are left.
	parts, err := sandbox.PresentShards(first)
	if err != nil {
		return nil, nil, err
	}
	infos := make([]os.FileInfo, len(parts))
	for i, file := range parts {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		info, err := os.Lstat(file)
		if err != nil {
			return nil, nil, err
		}
		if !ownedContext(ctx, folder, file) {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			return nil, nil, errors.New("SpareQueue can only remove its own downloads")
		}
		infos[i] = info
	}
	return parts, infos, nil
}

// DeleteVerified removes parts only if each file still matches the verified FileInfo.
func DeleteVerified(folder string, parts []string, infos []os.FileInfo) error {
	for i, file := range parts {
		cur, err := os.Lstat(file)
		if err != nil || !os.SameFile(cur, infos[i]) || cur.Size() != infos[i].Size() || !cur.ModTime().Equal(infos[i].ModTime()) {
			return errors.New("model file changed during removal, repeat the command")
		}
	}
	// Delete split shards in reverse order so part 1 is removed last.
	for i := len(parts) - 1; i >= 0; i-- {
		file := parts[i]
		if err := os.Remove(file); err != nil {
			return err
		}
		for _, meta := range []string{filepath.Join(folder, ".sparequeue-downloads", filepath.Base(file)), receiptPath(folder, filepath.Base(file))} {
			if err := os.Remove(meta); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
