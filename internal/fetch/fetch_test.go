package fetch

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const origin = "https://huggingface.co"

type testRoundTrip func(*http.Request) (*http.Response, error)

func (f testRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func local(t *testing.T, h http.HandlerFunc) Client {
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	tr := s.Client().Transport
	return Client{Transport: testRoundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Host = r.URL.Host
		r.URL.Host = s.Listener.Addr().String()
		return tr.RoundTrip(r)
	}), Token: "secret"}
}
func TestRequestPolicy(t *testing.T) {
	c := local(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/first" && r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("no token")
		}
		if r.Host != "huggingface.co" && r.Header.Get("Authorization") != "" {
			t.Error("token followed redirect")
		}
		switch r.URL.Path {
		case "/first":
			http.Redirect(w, r, "https://cdn.huggingface.co/final", 302)
		case "/final":
			fmt.Fprint(w, "ok")
		case "/bad":
			http.Redirect(w, r, "http://example.org/", 302)
		case "/loop":
			http.Redirect(w, r, "https://huggingface.co/loop", 302)
		case "/gated":
			w.WriteHeader(401)
		default:
			for {
				if _, err := io.WriteString(w, strings.Repeat("x", 8192)); err != nil {
					return
				}
			}
		}
	})
	for _, a := range []string{origin + "/long", origin + "/bad", origin + "/loop", "http://github.com", "https://example.org/"} {
		if _, err := c.Read(t.Context(), a, 50); err == nil {
			t.Fatal(a)
		}
	}
	if _, err := c.Read(t.Context(), origin+"/gated", 50); err != ErrGated {
		t.Fatal(err)
	}
	if b, err := c.Read(t.Context(), origin+"/first", 50); err != nil || string(b) != "ok" {
		t.Fatal(string(b), err)
	}
}
func TestResume(t *testing.T) {
	for _, mode := range []string{"resume", "changed", "digest", "full"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "f")
			n := 0
			c := local(t, func(w http.ResponseWriter, r *http.Request) {
				n++
				w.Header().Set("ETag", `"one"`)
				if n == 1 {
					w.Header().Set("Content-Length", "6")
					io.WriteString(w, "abc")
					return
				}
				if r.Header.Get("Range") != "bytes=3-" || r.Header.Get("If-Range") != `"one"` {
					t.Error("missing resume headers")
				}
				if mode == "changed" {
					w.Header().Set("ETag", `"two"`)
				}
				w.Header().Set("Content-Range", "bytes 3-5/6")
				w.WriteHeader(206)
				io.WriteString(w, "def")
			})
			f := File{URL: origin + "/file", Size: 6, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("abcdef")))}
			if mode == "digest" {
				f.SHA256 = strings.Repeat("a", 64)
			}
			if mode == "full" {
				c.Space = func(string) (int64, error) { return 2, nil }
			}
			if err := c.Download(t.Context(), f, path, nil); err == nil {
				t.Fatal("partial download succeeded")
			}
			if mode == "full" {
				if n != 0 {
					t.Fatal("started without space")
				}
				return
			}
			err := c.Download(t.Context(), f, path, nil)
			if (err == nil) != (mode == "resume") {
				t.Fatal(err)
			}
			if b, e := os.ReadFile(path); mode == "resume" && string(b) != "abcdef" || mode != "resume" && !os.IsNotExist(e) {
				t.Fatal("publication", e)
			}
		})
	}
}

func TestUnpack(t *testing.T) {
	for _, h := range []tar.Header{
		{Name: "../out"}, {Name: "/out"}, {Name: "x", Typeflag: tar.TypeChar}, {Name: "x", Mode: 04755}, {Name: "x", Typeflag: tar.TypeSymlink, Linkname: "../escape"}, {Name: "x", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}, {Name: "bin/lib.so", Typeflag: tar.TypeSymlink, Linkname: "library"}, {Name: "bin/library"},
	} {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		w := tar.NewWriter(z)
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		w.Close()
		z.Close()
		err := Unpack(t.Context(), &b, t.TempDir())
		if (err == nil) != strings.HasPrefix(h.Name, "bin/") {
			t.Fatal(h.Name, err)
		}
	}
}
