package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ModelMount pairs the real regular file on disk (Source) with the read-only
// path presented inside the sandbox (Target). For regular files Source == Target;
// for verified Hugging Face cache blob symlinks, Target preserves the shard name.
type ModelMount struct {
	Source string
	Target string
}

// ResolveHFBlobLink checks whether path is a symlink inside a Hugging Face hub cache
// (<root>/models--<repo>/snapshots/<rev>/...) pointing to a regular file strictly inside
// the same repo's blobs directory (<root>/models--<repo>/blobs/<blob>).
func ResolveHFBlobLink(path string) (string, bool) {
	clean := filepath.Clean(path)
	info, err := os.Lstat(clean)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return "", false
	}
	repoRoot, ok := hfRepoRoot(clean)
	if !ok {
		return "", false
	}
	realRepo, err := filepath.EvalSymlinks(repoRoot)
	if err != nil {
		return "", false
	}
	blobsDir := filepath.Join(realRepo, "blobs")
	realTarget, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(blobsDir, realTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", false
	}
	tInfo, err := os.Stat(realTarget)
	if err != nil || !tInfo.Mode().IsRegular() {
		return "", false
	}
	return realTarget, true
}

func hfRepoRoot(cleanPath string) (string, bool) {
	parts := strings.Split(cleanPath, string(os.PathSeparator))
	for i := len(parts) - 3; i >= 1; i-- {
		if strings.HasPrefix(parts[i], "models--") && parts[i+1] == "snapshots" && parts[i+2] != "" && i+3 < len(parts) {
			prefix := strings.Join(parts[:i+1], string(os.PathSeparator))
			if filepath.IsAbs(cleanPath) && !strings.HasPrefix(prefix, string(os.PathSeparator)) {
				prefix = string(os.PathSeparator) + prefix
			}
			return prefix, true
		}
	}
	return "", false
}

// ModelMounts returns the exact file(s) to bind-mount read-only for s.Model.
// Only regular files and verified Hugging Face cache blob links are allowed.
func (s Spec) ModelMounts() ([]ModelMount, error) {
	part := shard.FindStringSubmatchIndex(s.Model)
	if part == nil {
		m, err := resolveOneModelFile(s.Model, false)
		if err != nil {
			return nil, err
		}
		return []ModelMount{m}, nil
	}
	prefix := s.Model[:part[0]]
	total, err := parseShardTotal(s.Model[part[2]:part[3]])
	if err != nil || s.Model != fmt.Sprintf("%s-00001-of-%05d.gguf", prefix, total) {
		return nil, fmt.Errorf("select the first model shard for %s", s.Model)
	}
	mounts := make([]ModelMount, 0, total)
	for _, name := range shardNames(prefix, total) {
		m, err := resolveOneModelFile(name, true)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, m)
	}
	return mounts, nil
}

func shardNames(prefix string, total int) []string {
	names := make([]string, total)
	for i := range names {
		names[i] = fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, i+1, total)
	}
	return names
}

// PresentShards lists the parts of a split model that exist. The first part must be one of them.
// Another model has only itself.
func PresentShards(first string) ([]string, error) {
	names := []string{first}
	if part := shard.FindStringSubmatchIndex(first); part != nil {
		total, err := parseShardTotal(first[part[2]:part[3]])
		if err != nil {
			return nil, err
		}
		names = shardNames(first[:part[0]], total)
		if names[0] != first {
			return nil, fmt.Errorf("select the first model shard for %s", first)
		}
	}
	var present []string
	for i, name := range names {
		if _, err := os.Lstat(name); err == nil {
			present = append(present, name)
		} else if i == 0 || !os.IsNotExist(err) {
			return nil, err
		}
	}
	return present, nil
}

func parseShardTotal(raw string) (int, error) {
	var total int
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, fmt.Errorf("invalid shard count %q", raw)
		}
		total = total*10 + int(raw[i]-'0')
	}
	if total < 1 {
		return 0, fmt.Errorf("invalid shard count %d", total)
	}
	return total, nil
}

func resolveOneModelFile(name string, isShard bool) (ModelMount, error) {
	info, err := os.Lstat(name)
	if err != nil {
		if !isShard {
			// Preserve pure path behavior when file is not inspected yet (e.g. non-existent single path in unit tests).
			return ModelMount{Source: name, Target: name}, nil
		}
		return ModelMount{}, err
	}
	if info.Mode().IsRegular() {
		realPath, err := filepath.EvalSymlinks(name)
		if err != nil {
			return ModelMount{}, err
		}
		return ModelMount{Source: realPath, Target: realPath}, nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		realBlob, ok := ResolveHFBlobLink(name)
		if !ok {
			if isShard {
				return ModelMount{}, fmt.Errorf("model shard %s must be a regular file (only Hugging Face cache blob links are allowed)", name)
			}
			return ModelMount{}, fmt.Errorf("model file %s is a symlink outside a Hugging Face cache; use the real GGUF file path", name)
		}
		realDir, err := filepath.EvalSymlinks(filepath.Dir(name))
		if err != nil {
			return ModelMount{}, err
		}
		return ModelMount{Source: realBlob, Target: filepath.Join(realDir, filepath.Base(name))}, nil
	}
	return ModelMount{}, fmt.Errorf("model file %s must be a regular file", name)
}

// isSharedBinDir reports whether dir is a folder such as /usr/bin that holds
// other programs too. Then only llama-server itself is mounted and hashed. A
// folder with libraries next to the server is a complete llama.cpp build.
func isSharedBinDir(dir string) bool {
	if filepath.Base(filepath.Clean(dir)) != "bin" {
		return false
	}
	for _, pattern := range []string{"*.so", "*.so.*", "*.dylib"} {
		if libs, _ := filepath.Glob(filepath.Join(dir, pattern)); len(libs) > 0 {
			return false
		}
	}
	return true
}
