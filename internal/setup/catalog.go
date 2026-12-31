// Package setup prepares local worker dependencies on explicit user request.
package setup

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ostermayer/sparequeue/internal/fetch"
)

var (
	segment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,159}$`)
	split   = regexp.MustCompile(`^(.+)-(\d{5})-of-(\d{5})\.gguf$`)
	quant   = regexp.MustCompile(`(?i)(?:^|[-_.])((?:I?Q[1-8]|BF16|F16|F32)(?:_[A-Z0-9]+)*)$`)
	digest  = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
	commit  = regexp.MustCompile(`^[a-f0-9]{40}$`)
)

type Source struct {
	ID, Quant, Release, Revision, File string
	GitHub                             bool
}
type Budget struct {
	VRAM int64 // >0 when a separate GPU card's VRAM was detected
	RAM  int64 // main memory budget
}
type Catalog struct {
	Source            Source
	Revision, License string
	Models            []Model
	Conversions       []string
	Default           int
}
type Model struct {
	Name, Quant            string
	Files                  []fetch.File
	Size                   int64
	Fits, Slow, Unverified bool
}
type asset struct {
	name     string
	size     int64
	sha, url string
}

func ParseSource(raw string) (Source, error) {
	invalid := errors.New("use sq model ORG/NAME[:QUANT] or sq model github:OWNER/REPO")
	if len(raw) > 512 {
		return Source{}, invalid
	}
	var src Source
	if strings.HasPrefix(raw, "https://") {
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || u.Fragment != "" || (u.RawQuery != "" && u.RawQuery != "download=true") || (u.Host != "huggingface.co" && u.Host != "github.com") {
			return src, invalid
		}
		src.GitHub = u.Host == "github.com"
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 {
			return src, invalid
		}
		raw = parts[0] + "/" + parts[1]
		if len(parts) > 2 {
			if err := parseSourceURLTail(&src, parts); err != nil {
				return src, invalid
			}
		}
	} else {
		raw, src.GitHub = strings.CutPrefix(raw, "github:")
	}
	id, q, has := strings.Cut(raw, ":")
	org, name, ok := strings.Cut(id, "/")
	if !ok || !segment.MatchString(org) || !segment.MatchString(name) || has && (!segment.MatchString(q) || len(q) > 32) {
		return src, invalid
	}
	src.ID, src.Quant = id, strings.ToUpper(q)
	return src, nil
}

func parseSourceURLTail(src *Source, parts []string) error {
	if src.GitHub {
		if len(parts) < 5 || parts[2] != "releases" || !segment.MatchString(parts[4]) {
			return errors.New("unsupported")
		}
		src.Release = parts[4]
		switch parts[3] {
		case "tag":
			if len(parts) != 5 {
				return errors.New("unsupported")
			}
			return nil
		case "download":
			if len(parts) != 6 || !segment.MatchString(parts[5]) || !strings.HasSuffix(parts[5], ".gguf") {
				return errors.New("unsupported")
			}
			src.File = parts[5]
			return nil
		default:
			return errors.New("unsupported")
		}
	}
	if len(parts) < 5 || (parts[2] != "blob" && parts[2] != "resolve") || !segment.MatchString(parts[3]) {
		return errors.New("unsupported")
	}
	fileParts := parts[4:]
	if slices.ContainsFunc(fileParts, func(s string) bool { return !segment.MatchString(s) }) {
		return errors.New("unsupported")
	}
	joined := strings.Join(fileParts, "/")
	if !strings.HasSuffix(joined, ".gguf") {
		return errors.New("unsupported")
	}
	src.Revision = parts[3]
	src.File = joined
	return nil
}
func rank(q string) int {
	for i, v := range []string{"F32", "BF16", "F16", "Q8", "Q7", "Q6", "Q5", "Q4", "Q3", "Q2", "Q1"} {
		if strings.HasPrefix(strings.TrimPrefix(q, "I"), v) {
			return 12 - i
		}
	}
	return 0
}
func highPrecision(q string) bool { return rank(q) >= 10 }

func canonicalModelKey(name string) string {
	base := path.Base(name)
	if parts := split.FindStringSubmatch(base); parts != nil {
		base = parts[1] + "-00001-of-" + parts[3] + ".gguf"
	}
	return path.Join(path.Dir(name), base)
}

func (c *Catalog) collect(list []asset, budget Budget) {
	groups := map[string][]asset{}
	c.Default = -1
	wantKey := ""
	if c.Source.File != "" {
		wantKey = canonicalModelKey(c.Source.File)
	}
	for _, a := range list {
		if len(a.name) > 240 || !strings.HasSuffix(a.name, ".gguf") || a.size <= 0 || a.size > 1<<40 || a.sha != "" && !digest.MatchString(a.sha) {
			continue
		}
		if slices.ContainsFunc(strings.Split(a.name, "/"), func(s string) bool { return !segment.MatchString(s) }) {
			continue
		}
		name := path.Base(a.name)
		if strings.Contains(strings.ToLower(name), "mmproj") {
			continue
		}
		if parts := split.FindStringSubmatch(name); parts != nil {
			total, _ := strconv.Atoi(parts[3])
			if total < 1 || total > 256 {
				continue
			}
			name = parts[1] + "-00001-of-" + parts[3] + ".gguf"
		}
		key := path.Join(path.Dir(a.name), name)
		groups[key] = append(groups[key], a)
	}
	for key, g := range groups {
		if wantKey != "" && key != wantKey {
			continue
		}
		slices.SortFunc(g, func(a, b asset) int { return strings.Compare(a.name, b.name) })
		name := path.Base(key)
		parts := split.FindStringSubmatch(name)
		base := strings.TrimSuffix(name, ".gguf")
		if parts == nil && len(g) != 1 {
			continue
		}
		if parts != nil {
			base = parts[1]
			total, _ := strconv.Atoi(parts[3])
			if total != len(g) {
				continue
			}
		}
		m := Model{Name: key}
		if v := quant.FindStringSubmatch(base); v != nil {
			m.Quant = strings.ToUpper(v[1])
		}
		if c.Source.Quant != "" && m.Quant != c.Source.Quant {
			continue
		}
		for i, a := range g {
			if parts != nil && path.Base(a.name) != fmt.Sprintf("%s-%05d-of-%s.gguf", base, i+1, parts[3]) {
				break
			}
			m.Size += a.size
			m.Unverified = m.Unverified || a.sha == ""
			m.Files = append(m.Files, fetch.File{URL: a.url, Size: a.size, SHA256: a.sha})
		}
		if len(m.Files) != len(g) || m.Size > 1<<40 {
			continue
		}
		if budget.VRAM > 0 {
			if m.Size <= budget.VRAM {
				m.Fits = true
			} else if m.Size <= budget.RAM {
				m.Fits = true
				m.Slow = true
			}
		} else {
			m.Fits = m.Size <= budget.RAM
		}
		c.Models = append(c.Models, m)
	}
	slices.SortFunc(c.Models, func(a, b Model) int {
		if d := rank(b.Quant) - rank(a.Quant); d != 0 {
			return d
		}
		if a.Size != b.Size {
			if a.Size > b.Size {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	if wantKey != "" && len(c.Models) > 0 {
		c.Default = 0
		return
	}
	// Default: best fit up to Q8 (preferring VRAM over RAM-only); F16/BF16/F32 only if nothing else exists.
	for _, match := range []func(Model) bool{
		func(m Model) bool { return m.Fits && !m.Slow && !highPrecision(m.Quant) },
		func(m Model) bool { return m.Fits && m.Slow && !highPrecision(m.Quant) },
		func(m Model) bool { return m.Fits && !m.Slow },
		func(m Model) bool { return m.Fits },
	} {
		if idx := slices.IndexFunc(c.Models, match); idx >= 0 {
			c.Default = idx
			return
		}
	}
}
