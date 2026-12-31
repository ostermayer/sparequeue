package setup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/fetch"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func makeTestServerArchive(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("#!/bin/sh\necho ok\n")
	hdr := &tar.Header{Name: "llama-" + Version + "/llama-server", Mode: 0o755, Size: int64(len(body))}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	return data, fmt.Sprintf("%x", sha256.Sum256(data))
}

func TestInterruptedServerInstallReusesOrUsesUniqueDir(t *testing.T) {
	archiveBytes, archiveSHA := makeTestServerArchive(t)
	build := Build{Name: "llama-" + Version + "-bin-ubuntu-x64.tar.gz", Size: int64(len(archiveBytes)), SHA256: archiveSHA}
	hits := 0
	client := fetch.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits++
			return &http.Response{
				StatusCode:    200,
				Body:          io.NopCloser(bytes.NewReader(archiveBytes)),
				ContentLength: int64(len(archiveBytes)),
				Header:        http.Header{"ETag": {`"v1"`}},
			}, nil
		}),
		Space: func(string) (int64, error) { return 1 << 30, nil },
	}

	// Case 1: leftover verified archive at STATE/llama/<name> must be reused without failing EEXIST.
	state1 := t.TempDir()
	base1 := filepath.Join(state1, "llama")
	if err := os.MkdirAll(base1, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base1, build.Name), archiveBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := InstallServerBuild(t.Context(), client, state1, build, nil)
	if err != nil {
		t.Fatalf("InstallServerBuild with leftover verified archive failed: %v", err)
	}
	if !Server(dir) {
		t.Fatalf("server missing at %s", dir)
	}
	if hits != 0 {
		t.Fatalf("expected verified archive reuse (0 downloads), got %d downloads", hits)
	}

	// Case 2: leftover mismatched file at STATE/llama/<name> must download via unique dir and succeed.
	state2 := t.TempDir()
	base2 := filepath.Join(state2, "llama")
	if err := os.MkdirAll(base2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base2, build.Name), []byte("corrupt-leftover"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir2, err := InstallServerBuild(t.Context(), client, state2, build, nil)
	if err != nil {
		t.Fatalf("InstallServerBuild with leftover corrupt archive failed: %v", err)
	}
	if !Server(dir2) {
		t.Fatalf("server missing at %s", dir2)
	}
}

func TestExplicitURLKeepsRevisionAndExactPath(t *testing.T) {
	rev := strings.Repeat("a", 40)
	raw := "https://huggingface.co/org/repo/resolve/" + rev + "/sub/model-Q4_K_M.gguf"
	src, err := ParseSource(raw)
	if err != nil {
		t.Fatalf("ParseSource(%q): %v", raw, err)
	}
	if src.File != "sub/model-Q4_K_M.gguf" {
		t.Fatalf("File=%q, want sub/model-Q4_K_M.gguf", src.File)
	}
	// Unsupported URL paths must be refused.
	for _, bad := range []string{
		"https://huggingface.co/org/repo/tree/main",
		"https://huggingface.co/org/repo/discussions/1",
		"https://github.com/org/repo/issues/1",
	} {
		if _, err := ParseSource(bad); err == nil {
			t.Fatalf("unsupported URL %q was accepted", bad)
		}
	}

	// Catalog matching must require the exact repository-relative path and query the requested revision.
	var requestedURL string
	client := fetch.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			requestedURL = r.URL.String()
			payload, _ := json.Marshal(map[string]any{
				"sha": rev,
				"siblings": []map[string]any{
					{"rfilename": "other/model-Q4_K_M.gguf", "size": 99999, "lfs": map[string]any{"sha256": strings.Repeat("b", 64)}},
					{"rfilename": "sub/model-Q4_K_M.gguf", "size": 1000, "lfs": map[string]any{"sha256": strings.Repeat("c", 64)}},
				},
			})
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(payload)), Header: http.Header{}}, nil
		}),
	}
	cat, err := Lookup(t.Context(), client, raw, Budget{RAM: 1 << 30})
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if !strings.Contains(requestedURL, "/revision/"+rev) {
		t.Fatalf("HF lookup dropped revision: requested %q", requestedURL)
	}
	if len(cat.Models) != 1 || cat.Models[0].Name != "sub/model-Q4_K_M.gguf" {
		t.Fatalf("Catalog matched wrong file(s): %+v", cat.Models)
	}
}

func TestStagingKeyPreventsCrossRevisionAndUnverifiedCollision(t *testing.T) {
	folder := t.TempDir()
	base := filepath.Join(folder, ".sparequeue-downloads")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	part1Rev1 := []byte("GGUF-rev1-part1-data")
	part1Rev2 := []byte("GGUF-rev2-part1-data")
	sha2 := fmt.Sprintf("%x", sha256.Sum256(part1Rev2))
	// Simulate interrupted multipart download from rev1 leaving a plain filename in .sparequeue-downloads.
	if err := os.WriteFile(filepath.Join(base, "demo-00001-of-00002.gguf"), part1Rev1, 0o600); err != nil {
		t.Fatal(err)
	}
	part2Rev2 := []byte("GGUF-rev2-part2-data")
	sha2b := fmt.Sprintf("%x", sha256.Sum256(part2Rev2))
	client := fetch.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			data := part1Rev2
			if strings.Contains(r.URL.Path, "-00002-of-") {
				data = part2Rev2
			}
			return &http.Response{
				StatusCode:    200,
				Body:          io.NopCloser(bytes.NewReader(data)),
				ContentLength: int64(len(data)),
				Header:        http.Header{"ETag": {`"r2"`}},
			}, nil
		}),
		Space: func(string) (int64, error) { return 1 << 30, nil },
	}
	cat2 := Catalog{Source: Source{ID: "org/repo"}, Revision: strings.Repeat("2", 40)}
	m2 := Model{
		Name: "demo-00001-of-00002.gguf",
		Size: int64(len(part1Rev2) + len(part2Rev2)),
		Files: []fetch.File{
			{URL: "https://huggingface.co/org/repo/resolve/r2/demo-00001-of-00002.gguf", Size: int64(len(part1Rev2)), SHA256: sha2},
			{URL: "https://huggingface.co/org/repo/resolve/r2/demo-00002-of-00002.gguf", Size: int64(len(part2Rev2)), SHA256: sha2b},
		},
	}
	got, err := Download(t.Context(), client, folder, cat2, m2, false, nil)
	if err != nil {
		t.Fatalf("Download rev2 failed because of stale rev1 staged file: %v", err)
	}
	raw, err := os.ReadFile(got)
	if err != nil || !bytes.Equal(raw, part1Rev2) {
		t.Fatalf("published rev2 part1 content=%q err=%v, want rev2 bytes", raw, err)
	}

	// Unverified models with same name and size from different sources must NOT reuse each other's file.
	dataA := []byte("GGUF-unverified-A")
	dataB := []byte("GGUF-unverified-B")
	curData := dataA
	uClient := fetch.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    200,
				Body:          io.NopCloser(bytes.NewReader(curData)),
				ContentLength: int64(len(curData)),
				Header:        http.Header{"ETag": {`"u"`}},
			}, nil
		}),
		Space: func(string) (int64, error) { return 1 << 30, nil },
	}
	mA := Model{Name: "same.gguf", Size: int64(len(dataA)), Unverified: true, Files: []fetch.File{{URL: "https://huggingface.co/org/a/resolve/1/same.gguf", Size: int64(len(dataA))}}}
	pathA, err := Download(t.Context(), uClient, folder, Catalog{Source: Source{ID: "org/a"}, Revision: "revA"}, mA, true, nil)
	if err != nil {
		t.Fatalf("Download unverified A: %v", err)
	}
	curData = dataB
	mB := Model{Name: "same.gguf", Size: int64(len(dataB)), Unverified: true, Files: []fetch.File{{URL: "https://huggingface.co/org/b/resolve/1/same.gguf", Size: int64(len(dataB))}}}
	pathB, err := Download(t.Context(), uClient, folder, Catalog{Source: Source{ID: "org/b"}, Revision: "revB"}, mB, true, nil)
	if err != nil {
		t.Fatalf("Download unverified B: %v", err)
	}
	if pathA == pathB {
		t.Fatalf("unverified model B reused model A's path %s", pathA)
	}
	gotB, _ := os.ReadFile(pathB)
	if !bytes.Equal(gotB, dataB) {
		t.Fatalf("model B content=%q, want %q", gotB, dataB)
	}
}
