package setup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/fetch"
)

type tlsRoundTrip func(*http.Request) (*http.Response, error)

func (f tlsRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testTLSClient(t *testing.T, token string, h http.HandlerFunc) fetch.Client {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	tr := srv.Client().Transport
	return fetch.Client{
		Token: token,
		Transport: tlsRoundTrip(func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			r.Host = r.URL.Host
			r.URL.Host = srv.Listener.Addr().String()
			return tr.RoundTrip(r)
		}),
	}
}

func shaHex(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func TestHuggingFaceLookupDownloadAndRemove(t *testing.T) {
	part1 := append([]byte("GGUF"), bytes.Repeat([]byte("1"), 60)...)
	part2 := append([]byte("GGUF"), bytes.Repeat([]byte("2"), 40)...)
	sha1, sha2 := shaHex(part1), shaHex(part2)
	rev := strings.Repeat("a", 40)

	c := testTLSClient(t, "hf_secret", func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "cdn.example.net" && r.Header.Get("Authorization") != "" {
			t.Errorf("token leaked on redirect to %s", r.Host)
		}
		switch r.URL.Path {
		case "/api/models/org/demo":
			fmt.Fprintf(w, `{"sha":%q,"cardData":{"license":"apache-2.0"},"siblings":[{"rfilename":"demo-Q4_K_M-00001-of-00002.gguf","size":%d,"lfs":{"sha256":%q,"size":%d}},{"rfilename":"demo-Q4_K_M-00002-of-00002.gguf","size":%d,"lfs":{"sha256":%q,"size":%d}},{"rfilename":"model.safetensors","size":999},{"rfilename":"evil.pkl","size":12}]}`,
				rev, len(part1), sha1, len(part1), len(part2), sha2, len(part2))
		case "/org/demo/resolve/" + rev + "/demo-Q4_K_M-00001-of-00002.gguf":
			http.Redirect(w, r, "https://cdn.example.net/p1", http.StatusFound)
		case "/p1":
			w.Header().Set("ETag", `"p1"`)
			w.Write(part1)
		case "/org/demo/resolve/" + rev + "/demo-Q4_K_M-00002-of-00002.gguf":
			w.Header().Set("ETag", `"p2"`)
			w.Write(part2)
		default:
			http.NotFound(w, r)
		}
	})

	cat, err := Lookup(t.Context(), c, "org/demo", Budget{RAM: 1 << 30})
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if cat.Revision != rev || cat.License != "apache-2.0" || len(cat.Models) != 1 || cat.Default != 0 {
		t.Fatalf("unexpected catalog: %+v", cat)
	}
	if len(cat.Models[0].Files) != 2 || cat.Models[0].Unverified {
		t.Fatalf("unexpected split model: %+v", cat.Models[0])
	}

	dir := t.TempDir()
	installed, err := Download(t.Context(), c, dir, cat, cat.Models[0], false, nil)
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if !strings.HasSuffix(installed, "-00001-of-00002.gguf") {
		t.Fatalf("unexpected installed path: %s", installed)
	}
	name := strings.TrimSuffix(filepath.Base(installed), ".gguf")
	if err := Remove(dir, name); err != nil {
		t.Fatalf("Remove downloaded split model: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".gguf") {
			t.Fatalf("leftover gguf after Remove: %s", e.Name())
		}
	}
}

func TestHuggingFaceConversionsAndGated(t *testing.T) {
	rev := strings.Repeat("b", 40)
	c := testTLSClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/models/org/gated":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/api/models/org/base":
			fmt.Fprintf(w, `{"sha":%q,"siblings":[{"rfilename":"weights.safetensors","size":100}]}`, rev)
		case r.URL.Path == "/api/models" && r.URL.Query().Get("filter") == "base_model:quantized:org/base":
			fmt.Fprint(w, `[{"id":"pub1/base-gguf"},{"id":"pub2/base-gguf"},{"id":"pub3/base-gguf"},{"id":"pub4/base-gguf"},{"id":"pub5/base-gguf"},{"id":"pub6/base-gguf"}]`)
		default:
			http.NotFound(w, r)
		}
	})

	if _, err := Lookup(t.Context(), c, "org/gated", Budget{RAM: 1 << 30}); err != fetch.ErrGated {
		t.Fatalf("expected ErrGated, got %v", err)
	}
	cat, err := Lookup(t.Context(), c, "org/base", Budget{RAM: 1 << 30})
	if err != nil {
		t.Fatalf("Lookup base: %v", err)
	}
	if len(cat.Models) != 0 || cat.Default != -1 || len(cat.Conversions) != 5 {
		t.Fatalf("expected 5 conversions and no default, got models=%d default=%d conv=%v", len(cat.Models), cat.Default, cat.Conversions)
	}
}

func TestGitHubReleaseLookupAndUnverifiedGuard(t *testing.T) {
	good := append([]byte("GGUF"), bytes.Repeat([]byte("g"), 32)...)
	badMagic := []byte("NOTG" + strings.Repeat("x", 32))
	c := testTLSClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/rel/releases/tags/v1":
			fmt.Fprintf(w, `{"id":42,"tag_name":"v1","assets":[{"id":101,"name":"tiny-Q4_K_M.gguf","size":%d,"digest":"sha256:%s"},{"id":102,"name":"unverified-Q2_K.gguf","size":%d},{"id":103,"name":"badmagic-Q8_0.gguf","size":%d,"digest":"sha256:%s"}]}`,
				len(good), shaHex(good), len(good), len(badMagic), shaHex(badMagic))
		case "/repos/org/rel":
			fmt.Fprint(w, `{"license":{"spdx_id":"MIT"}}`)
		case "/repos/org/rel/releases/assets/102":
			if r.Header.Get("Accept") != "application/octet-stream" {
				t.Errorf("missing Accept: application/octet-stream on GitHub asset")
			}
			w.Header().Set("ETag", `"u1"`)
			w.Write(good)
		case "/repos/org/rel/releases/assets/103":
			w.Header().Set("ETag", `"b1"`)
			w.Write(badMagic)
		default:
			http.NotFound(w, r)
		}
	})

	cat, err := Lookup(t.Context(), c, "https://github.com/org/rel/releases/tag/v1", Budget{RAM: 1 << 30})
	if err != nil {
		t.Fatalf("GitHub Lookup: %v", err)
	}
	if cat.License != "MIT" || cat.Revision != "v1 (#42)" || len(cat.Models) != 3 {
		t.Fatalf("unexpected GitHub catalog: %+v", cat)
	}

	dir := t.TempDir()
	var unv, bad Model
	for _, m := range cat.Models {
		if m.Unverified {
			unv = m
		}
		if strings.Contains(m.Name, "badmagic") {
			bad = m
		}
	}
	if _, err := Download(t.Context(), c, dir, cat, unv, false, nil); err == nil {
		t.Fatal("expected unverified download without allow to fail")
	}
	if _, err := Download(t.Context(), c, dir, cat, unv, true, nil); err != nil {
		t.Fatalf("expected unverified download with allow=true to succeed: %v", err)
	}
	if _, err := Download(t.Context(), c, dir, cat, bad, false, nil); err == nil || !strings.Contains(err.Error(), "GGUF") {
		t.Fatalf("expected non-GGUF magic rejection, got %v", err)
	}
}

func TestInstallServerBuildAndPruneOld(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	payload := []byte("#!/bin/sh\necho ok\n")
	if err := tw.WriteHeader(&tar.Header{Name: "llama-" + Version + "/llama-server", Mode: 0755, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	archive := buf.Bytes()

	build := Build{Name: "llama-test.tar.gz", Size: int64(len(archive)), SHA256: shaHex(archive)}
	c := testTLSClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/"+build.Name) {
			w.Header().Set("ETag", `"srv"`)
			w.Write(archive)
			return
		}
		http.NotFound(w, r)
	})

	state := t.TempDir()
	// Create an old managed version and an unmanaged custom folder.
	oldDir := filepath.Join(state, "llama", "b10000")
	if err := os.MkdirAll(oldDir, 0700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(oldDir, ".sparequeue-release"), []byte("old"), 0600)
	customDir := filepath.Join(state, "llama", "custom")
	_ = os.MkdirAll(customDir, 0700)

	dir, err := InstallServerBuild(t.Context(), c, state, build, nil)
	if err != nil {
		t.Fatalf("InstallServerBuild: %v", err)
	}
	if !Managed(state, dir) || !Server(dir) {
		t.Fatalf("installed server not recognized: %s", dir)
	}
	PruneOldServers(state, dir)
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("old managed dir should be pruned, err=%v", err)
	}
	if _, err := os.Stat(customDir); err != nil {
		t.Fatalf("unmanaged custom dir should stay, err=%v", err)
	}

	// Broken managed dir (missing llama-server) is repaired; unmanaged dir at Version is refused.
	if err := os.Remove(filepath.Join(dir, "llama-server")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallServerBuild(t.Context(), c, state, build, nil); err != nil || !Server(dir) {
		t.Fatalf("expected broken managed dir to be repaired, err=%v", err)
	}
	if err := os.Remove(filepath.Join(dir, ".sparequeue-release")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "llama-server")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallServerBuild(t.Context(), c, state, build, nil); err == nil {
		t.Fatal("expected unmanaged dir at STATE/llama/Version to be left untouched")
	}
}
