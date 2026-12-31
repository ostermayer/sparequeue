package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
)

var (
	downloadIdleTimeout = 90 * time.Second
	beforeHashHook      func()
)

type File struct {
	URL, SHA256 string
	Size        int64
	Unverified  bool
}
type Progress func(done, total int64)

func Available(dir string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}

func (c Client) Download(ctx context.Context, src File, path string, update Progress) error {
	if src.Size <= 0 || src.Size > 1<<40 {
		return errors.New("invalid file size")
	}
	digest, err := hex.DecodeString(src.SHA256)
	if err != nil || len(digest) != sha256.Size && !(src.Unverified && src.SHA256 == "") {
		return errors.New("no valid published SHA-256")
	}
	f, err := os.OpenFile(path+".part", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return errors.New("invalid partial download")
	}
	start := stat.Size()
	tagPath := path + ".etag"
	old, _ := os.ReadFile(tagPath)
	tag := string(old)
	if start > src.Size || src.SHA256 == "" && tag == "" {
		start = 0
	}
	space := c.Space
	if space == nil {
		space = Available
	}
	if free, e := space(filepath.Dir(path)); e != nil || free < src.Size-start+(32<<20) {
		return errors.New("free more disk space before downloading")
	}
	ctx, cancel := context.WithTimeout(ctx, 24*time.Hour)
	defer cancel()
	if start < src.Size {
		resp, err := c.get(ctx, src.URL, start, tag)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		etag := resp.Header.Get("ETag")
		if len(etag) > 512 || !strings.HasPrefix(etag, `"`) {
			etag = ""
		}
		if resp.StatusCode == 206 {
			expected := fmt.Sprintf("bytes %d-%d/%d", start, src.Size-1, src.Size)
			if start == 0 || resp.Header.Get("Content-Range") != expected || tag != "" && etag != tag {
				f.Truncate(0)
				return errors.New("the remote file changed, restart the download")
			}
		} else {
			start = 0
		}
		if resp.ContentLength >= 0 && resp.ContentLength != src.Size-start {
			return errors.New("the download size changed")
		}
		if err = f.Truncate(start); err != nil {
			return err
		}
		if _, err = f.Seek(start, 0); err != nil {
			return err
		}
		if err = files.Write(tagPath, []byte(etag)); err != nil {
			return err
		}
		idle := time.AfterFunc(downloadIdleTimeout, cancel)
		b := make([]byte, 128<<10)
		for {
			n, e := resp.Body.Read(b)
			if n > 0 {
				idle.Reset(downloadIdleTimeout)
				start += int64(n)
				if start > src.Size {
					idle.Stop()
					f.Truncate(0)
					return errors.New("download exceeded the published size")
				}
				if _, err = f.Write(b[:n]); err != nil {
					idle.Stop()
					return err
				}
				if update != nil {
					update(start, src.Size)
				}
			}
			if e == io.EOF && start == src.Size {
				break
			}
			if e != nil {
				idle.Stop()
				return errors.New("download interrupted, repeat the command to resume")
			}
		}
		idle.Stop()
	}
	if beforeHashHook != nil {
		beforeHashHook()
	}
	if _, err = f.Seek(0, 0); err != nil {
		return err
	}
	hash := sha256.New()
	if _, err = io.Copy(hash, contextReader{ctx, f}); err != nil {
		return err
	}
	if src.SHA256 != "" && !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), src.SHA256) {
		_ = os.Remove(f.Name())
		_ = os.Remove(tagPath)
		return errors.New("SHA-256 mismatch, discarded the download")
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	// A link publishes the verified bytes without replacing a user's file.
	if err = os.Link(f.Name(), path); err != nil {
		if !hardlinkUnsupported(err) {
			return err
		}
		if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
			if statErr == nil {
				return os.ErrExist
			}
			return statErr
		}
		if err = os.Rename(f.Name(), path); err != nil {
			return err
		}
		_ = os.Remove(tagPath)
		return nil
	}
	_ = os.Remove(tagPath)
	return os.Remove(f.Name())
}

func hardlinkUnsupported(err error) bool {
	return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EXDEV)
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}
