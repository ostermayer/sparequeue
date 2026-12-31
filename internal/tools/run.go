package tools

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/ostermayer/sparequeue/internal/text"
)

const bufferBytes = 64 << 10 // grep sees this much of a line

var errBinary = errors.New("this is a binary file")

func (t *Tree) read(ctx context.Context, args arguments) (string, error) {
	file, err := t.openFile(args.Path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	first := max(args.Offset, 1)
	out := output{maxLines: defaultLines}
	if args.Limit > 0 {
		out.maxLines = args.Limit
	}
	total := 0
	err = eachLine(ctx, file, func(number int, line string, _ bool) bool {
		total = number
		return number < first || out.add(fmt.Sprintf("%d: %s", number, shorten(line)))
	})
	if err != nil {
		return "", err
	}
	if total == 0 {
		return "(empty file)", nil
	}
	if first > total {
		return "", fmt.Errorf("the file has only %d lines", total)
	}
	return out.result("", fmt.Sprintf("Read on with offset %d.", first+out.lines)), nil
}

func (t *Tree) list(args arguments) (string, error) {
	entries, err := fs.ReadDir(t.root.FS(), args.Path)
	if err != nil {
		return "", plainError(args.Path, err)
	}
	out := output{maxLines: maxEntries}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			name += "/"
		}
		if !out.add(name) {
			break
		}
	}
	return out.result("(empty folder)", "Use find with a pattern to see the rest."), nil
}

func (t *Tree) find(ctx context.Context, args arguments) (string, error) {
	match, err := globMatcher(args.Pattern)
	if err != nil {
		return "", err
	}
	out := output{maxLines: maxEntries}
	err = t.eachFile(ctx, args.Path, func(name string) error {
		if matchesUnder(match, args.Path, name) && !out.add(name) {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return out.result("No file matches.", "Use a narrower pattern or path."), nil
}

func (t *Tree) grep(ctx context.Context, args arguments) (string, error) {
	pattern, err := compile(args.Pattern, args.IgnoreCase)
	if err != nil {
		return "", err
	}
	match := func(string) bool { return true }
	if args.Glob != "" {
		if match, err = globMatcher(args.Glob); err != nil {
			return "", err
		}
	}
	out := output{maxLines: maxMatches}
	var longLines []string
	longTotal := 0
	err = t.eachFile(ctx, args.Path, func(name string) error {
		if !matchesUnder(match, args.Path, name) {
			return nil
		}
		return t.grepFile(ctx, name, pattern, &out, &longLines, &longTotal)
	})
	if err != nil {
		return "", err
	}
	res := out.result("No match.", "Use a narrower pattern, path or glob.")
	if longTotal > 0 {
		note := fmt.Sprintf("[Note: %d line(s) exceeded %d KiB and their tails were not searched: %s]",
			longTotal, bufferBytes>>10, strings.Join(longLines, ", "))
		if out.lines == 0 {
			return "No match.\n" + note, nil
		}
		if strings.HasSuffix(res, "\n") {
			return res + note, nil
		}
		return res + "\n" + note, nil
	}
	return res, nil
}

func (t *Tree) grepFile(ctx context.Context, name string, pattern *regexp.Regexp, out *output, longLines *[]string, longTotal *int) error {
	file, err := t.openFile(name)
	if err != nil {
		return err
	}
	defer file.Close()
	err = eachLine(ctx, file, func(number int, line string, cut bool) bool {
		if pattern.MatchString(line) {
			return out.add(fmt.Sprintf("%s:%d: %s", name, number, shorten(line)))
		}
		if cut {
			*longTotal++
			if len(*longLines) < 5 {
				*longLines = append(*longLines, fmt.Sprintf("%s:%d", name, number))
			}
		}
		return true
	})
	if errors.Is(err, errBinary) {
		return nil
	}
	if out.full {
		return fs.SkipAll
	}
	return err
}

func matchesUnder(match func(string) bool, base, name string) bool {
	if match(name) {
		return true
	}
	if base != "" && base != "." {
		if rel, ok := strings.CutPrefix(name, base+"/"); ok {
			return match(rel)
		}
	}
	return false
}

// eachFile visits all regular files below a folder, or the one file.
func (t *Tree) eachFile(ctx context.Context, where string, visit func(name string) error) error {
	return fs.WalkDir(t.root.FS(), where, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return plainError(name, err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		return visit(name)
	})
}

// eachLine calls visit until it returns false. A very long line is cut, so it can't fill the memory.
func eachLine(ctx context.Context, file io.Reader, visit func(number int, line string, cut bool) bool) error {
	reader := bufio.NewReaderSize(file, bufferBytes)
	if start, _ := reader.Peek(8000); bytes.IndexByte(start, 0) >= 0 {
		return errBinary
	}
	for number := 1; ; number++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, more, err := reader.ReadLine()
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		kept := string(line)
		cut := more
		for more && err == nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			_, more, err = reader.ReadLine()
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !visit(number, kept, cut) {
			return nil
		}
	}
}

func shorten(line string) string {
	if len(line) <= maxLineBytes {
		return line
	}
	return text.Cut(line, maxLineBytes) + " [line cut]"
}

func compile(pattern string, ignoreCase bool) (*regexp.Regexp, error) {
	if pattern == "" || len(pattern) > maxPattern {
		return nil, fmt.Errorf("the pattern needs 1 to %d characters", maxPattern)
	}
	if ignoreCase {
		pattern = "(?i)" + pattern
	}
	return regexp.Compile(pattern)
}

// globMatcher compares a pattern without "/" with the file name, else with the whole path.
func globMatcher(pattern string) (func(name string) bool, error) {
	pattern = strings.TrimPrefix(pattern, "./")
	quoted := regexp.QuoteMeta(pattern)
	expression, err := compile(strings.NewReplacer(
		`\*\*/`, `(?:.*/)?`, `\*\*`, `.*`, `\*`, `[^/]*`, `\?`, `[^/]`,
	).Replace(quoted), false)
	if err != nil {
		return nil, err
	}
	whole := regexp.MustCompile("^(?:" + expression.String() + ")$")
	if strings.Contains(pattern, "/") {
		return whole.MatchString, nil
	}
	return func(name string) bool { return whole.MatchString(path.Base(name)) }, nil
}
