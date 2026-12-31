// Package fetch retrieves explicitly requested, bounded HTTPS resources.
package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var ErrGated = errors.New("this model needs access on Hugging Face")
var ErrMissing = errors.New("repository or release not found")

type Client struct {
	Transport http.RoundTripper
	Token     string
	Space     func(string) (int64, error)
}

func (c Client) get(ctx context.Context, address string, start int64, tag string) (*http.Response, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.User != nil || len(address) > 4096 {
		return nil, errors.New("invalid download address")
	}
	switch u.Host {
	case "huggingface.co", "github.com", "api.github.com":
	default:
		return nil, errors.New("unknown download site")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, errors.New("invalid download address")
	}
	req.Header.Set("User-Agent", "SpareQueue")
	if u.Host == "api.github.com" && strings.Contains(u.Path, "/releases/assets/") {
		req.Header.Set("Accept", "application/octet-stream")
	}
	req.Header.Set("Accept-Encoding", "identity")
	if c.Token != "" && u.Host == "huggingface.co" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if start > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(start, 10)+"-")
		if tag != "" {
			req.Header.Set("If-Range", tag)
		}
	}
	client := http.Client{Transport: c.Transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 5 || r.URL.Scheme != "https" || r.URL.User != nil || len(r.URL.String()) > 16384 {
			return errors.New("invalid redirect")
		}
		r.Header.Del("Authorization")
		r.Header.Del("Referer")
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("could not connect to the download site over HTTPS")
	}
	switch resp.StatusCode {
	case 200, 206:
		return resp, nil
	default:
		resp.Body.Close()
	}
	switch resp.StatusCode {
	case 401, 403:
		if u.Host == "huggingface.co" {
			return nil, ErrGated
		}
	case 404:
		return nil, ErrMissing
	}
	return nil, fmt.Errorf("download failed with HTTP status %d", resp.StatusCode)
}
func (c Client) Read(ctx context.Context, address string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r, err := c.get(ctx, address, 0, "")
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(b)) > limit || r.StatusCode != 200 {
		return nil, errors.New("invalid or oversized catalog")
	}
	return b, nil
}
