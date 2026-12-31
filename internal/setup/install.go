package setup

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ostermayer/sparequeue/internal/fetch"
	"github.com/ostermayer/sparequeue/internal/files"
)

func Server(folder string) bool {
	f, err := os.Stat(filepath.Join(folder, "llama-server"))
	return err == nil && f.Mode().IsRegular() && f.Mode().Perm()&0111 != 0
}
func Managed(state, folder string) bool {
	base := filepath.Join(state, "llama")
	if folder == "" || folder == base {
		return !Server(base)
	}
	_, err := os.Lstat(filepath.Join(folder, ".sparequeue-release"))
	return filepath.Dir(folder) == base && err == nil
}
func Installed(state string) string { return filepath.Join(state, "llama", Version) }
func InstallServer(ctx context.Context, state string, progress fetch.Progress) (string, error) {
	build, err := SystemBuild()
	if err != nil {
		return "", err
	}
	return InstallServerBuild(ctx, fetch.Client{}, state, build, progress)
}

// InstallServerBuild downloads, verifies, and unpacks build into STATE/llama/Version.
func InstallServerBuild(ctx context.Context, client fetch.Client, state string, build Build, progress fetch.Progress) (string, error) {
	dir := Installed(state)
	if Managed(state, dir) && Server(dir) {
		return dir, nil
	}
	base := filepath.Dir(dir)
	if err := files.PrivateFolder(base); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(base, ".install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	archive := filepath.Join(base, build.Name)
	src := fetch.File{URL: "https://github.com/ggml-org/llama.cpp/releases/download/" + Version + "/" + build.Name, Size: build.Size, SHA256: build.SHA256}
	if !verifiedArchive(ctx, archive, build) {
		if _, statErr := os.Lstat(archive); statErr == nil {
			archive = filepath.Join(tmp, build.Name)
		}
		if err = client.Download(ctx, src, archive, progress); err != nil {
			return "", err
		}
	}
	defer os.Remove(archive)
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err = fetch.Unpack(ctx, f, tmp); err != nil {
		return "", err
	}
	top := filepath.Join(tmp, "llama-"+Version)
	info, err := os.Lstat(top)
	if err != nil || !info.IsDir() || !Server(top) {
		return "", errors.New("no llama-server in release")
	}
	if err = files.Write(filepath.Join(top, ".sparequeue-release"), []byte(build.SHA256)); err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	var broken string
	if _, statErr := os.Lstat(dir); statErr == nil {
		if !Managed(state, dir) {
			return "", fmt.Errorf("existing folder %s is not managed by SpareQueue", dir)
		}
		broken = filepath.Join(base, ".broken-"+filepath.Base(tmp))
		if err = os.Rename(dir, broken); err != nil {
			return "", err
		}
	}
	if err = os.Rename(top, dir); err != nil {
		if broken != "" {
			_ = os.Rename(broken, dir)
		}
		return "", err
	}
	if broken != "" {
		_ = files.RemoveTree(broken)
	}
	return dir, nil
}

// PruneOldServers removes older SpareQueue-managed llama.cpp versions after activeDir passed verification.
func PruneOldServers(state, activeDir string) {
	base := filepath.Join(state, "llama")
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(base, entry.Name())
		if dir == activeDir || !Managed(state, dir) {
			continue
		}
		_ = files.RemoveTree(dir)
	}
}

func verifiedArchive(ctx context.Context, path string, build Build) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != build.Size {
		return false
	}
	got, err := fileSHA256(ctx, path)
	return err == nil && strings.EqualFold(got, build.SHA256)
}

func modelName(folder string, c Catalog, m Model) string {
	base := filepath.Base(m.Name)
	if !nameCollides(folder, base, c, m) {
		return base
	}
	key := sha256.Sum256([]byte(c.Source.ID + "\n" + c.Revision + "\n" + m.Name))
	return withSuffix(base, fmt.Sprintf("%x", key[:3]))
}
func modelPart(first string, i, total int) string {
	if total == 1 {
		return first
	}
	return strings.Replace(first, "-00001-of-", fmt.Sprintf("-%05d-of-", i+1), 1)
}
func Download(ctx context.Context, client fetch.Client, folder string, c Catalog, m Model, allow bool, progress fetch.Progress) (string, error) {
	if m.Unverified && !allow {
		return "", errors.New("confirm the missing SHA-256 before downloading")
	}
	if err := os.MkdirAll(folder, 0700); err != nil {
		return "", err
	}
	base := filepath.Join(folder, ".sparequeue-downloads")
	if err := files.PrivateFolder(base); err != nil {
		return "", err
	}
	canLink := supportsHardLink(base, folder)
	first := modelName(folder, c, m)
	var completed int64
	var publish []partInfo
	for i, f := range m.Files {
		name := modelPart(first, i, len(m.Files))
		staged := filepath.Join(base, stageKey(c.Source.ID, c.Revision, m.Name, i)+".gguf")
		pub := filepath.Join(folder, name)
		f.Unverified = allow
		if !canLink && ownedReceipt(folder, pub) && samePublishedModel(folder, name, c, m, f) {
			completed += f.Size
			publish = append(publish, partInfo{staged: staged, name: name, source: c.Source.ID, revision: c.Revision, path: m.Name, size: f.Size, sha: f.SHA256})
			continue
		}
		sum, err := ensureStagedPart(ctx, client, staged, f, completed, m.Size, progress)
		if err != nil {
			return "", err
		}
		completed += f.Size
		publish = append(publish, partInfo{staged: staged, name: name, source: c.Source.ID, revision: c.Revision, path: m.Name, size: f.Size, sha: sum})
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if canLink {
		if err := publishByLink(folder, base, publish); err != nil {
			return "", err
		}
		return filepath.Join(folder, first), nil
	}
	if err := publishByReceipt(folder, publish); err != nil {
		return "", err
	}
	return filepath.Join(folder, first), nil
}

func samePublishedModel(folder, name string, c Catalog, m Model, f fetch.File) bool {
	if f.SHA256 != "" {
		got, err := fileSHA256(context.Background(), filepath.Join(folder, name))
		return err == nil && strings.EqualFold(got, f.SHA256)
	}
	r, ok := readReceipt(folder, name)
	return ok && r.Source == c.Source.ID && r.Revision == c.Revision && r.Path == m.Name
}

func ensureStagedPart(ctx context.Context, client fetch.Client, staged string, f fetch.File, completed, total int64, progress fetch.Progress) (string, error) {
	if _, err := os.Lstat(staged); err == nil {
		if sum, cerr := checkGGUF(ctx, staged, f, true); cerr == nil {
			return sum, nil
		}
		_ = os.Remove(staged)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	err := client.Download(ctx, f, staged, func(n, _ int64) {
		if progress != nil {
			progress(completed+n, total)
		}
	})
	if err != nil {
		return "", err
	}
	return checkGGUF(ctx, staged, f, true)
}

func publishByLink(folder, base string, publish []partInfo) error {
	var created []string
	for i := len(publish) - 1; i >= 0; i-- {
		p := publish[i]
		dst := filepath.Join(folder, p.name)
		rec := filepath.Join(base, p.name)
		if ownedHardLink(rec, dst) {
			_ = os.Remove(p.staged)
			continue
		}
		if err := linkFunc(p.staged, dst); err != nil {
			for _, f := range created {
				_ = os.Remove(f)
			}
			return err
		}
		_ = writeReceipt(folder, p.name, p.source, p.revision, p.path, p.size, p.sha)
		_ = os.Rename(p.staged, rec)
		created = append(created, dst)
	}
	return nil
}
func checkGGUF(ctx context.Context, path string, f fetch.File, needHash bool) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != f.Size {
		return "", errors.New("invalid model file size")
	}
	var head [4]byte
	if _, err = io.ReadFull(file, head[:]); err != nil || string(head[:]) != "GGUF" {
		return "", errors.New("the publisher did not provide a GGUF file")
	}
	if f.SHA256 != "" || needHash {
		h := sha256.New()
		h.Write(head[:])
		for {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			_, e := io.CopyN(h, file, 8<<20)
			if e == io.EOF {
				break
			}
			if e != nil {
				return "", e
			}
		}
		sum := fmt.Sprintf("%x", h.Sum(nil))
		if f.SHA256 != "" && !strings.EqualFold(sum, f.SHA256) {
			return "", errors.New("local model checksum changed")
		}
		return sum, nil
	}
	return "", nil
}
func Remove(folder, name string) error {
	parts, infos, err := VerifyRemove(context.Background(), folder, name)
	if err != nil {
		return err
	}
	return DeleteVerified(folder, parts, infos)
}
