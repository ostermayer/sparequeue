package fetch

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func safe(name string) bool {
	return len(name) <= 512 && filepath.IsLocal(name) && !strings.Contains(name, "\\") && !strings.Contains("/"+name+"/", "/../") && strings.IndexFunc(name, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

// Unpack uses a new private staging folder. Defer all links so that no
// archive member can change the destination of a later write.
func Unpack(ctx context.Context, in io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	gz, err := gzip.NewReader(contextReader{ctx, in})
	if err != nil {
		return err
	}
	defer gz.Close()
	limited := &io.LimitedReader{R: gz, N: 1 << 30}
	tr := tar.NewReader(limited)
	var links []tar.Header
	for i := 0; ; i++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if i >= 4096 || !safe(h.Name) || h.Mode&06000 != 0 || h.Size > 512<<20 {
			return errors.New("unsafe or oversized archive entry")
		}
		if err := root.MkdirAll(filepath.Dir(h.Name), 0700); err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(h.Name, 0700)
		case tar.TypeReg:
			mode := os.FileMode(0600)
			if h.Mode&0111 != 0 {
				mode = 0700
			}
			f, e := root.OpenFile(h.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if e != nil {
				return e
			}
			_, err = io.Copy(f, tr)
			err = errors.Join(err, f.Close())
		case tar.TypeSymlink, tar.TypeLink:
			if !safe(h.Linkname) {
				return errors.New("invalid archive link")
			}
			links = append(links, *h)
		default:
			return errors.New("unexpected archive entry")
		}
		if err != nil {
			return err
		}
	}
	if _, err = io.Copy(io.Discard, limited); err != nil || limited.N == 0 {
		return errors.New("invalid or oversized archive")
	}
	for _, h := range links {
		if h.Typeflag == tar.TypeSymlink {
			err = root.Symlink(h.Linkname, h.Name)
		} else {
			err = root.Link(h.Linkname, h.Name)
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}
