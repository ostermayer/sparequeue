package queue

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/text"
)

// ExportLimits bounds what a single Git export can put into memory or on disk. Zero means default.
type ExportLimits struct {
	MaxListingBytes int64
	MaxFiles        int
	MaxFileBytes    int64
	MaxTotalBytes   int64
}

// DefaultExportLimits protects the hub against hostile Git tree/blob bombs.
var DefaultExportLimits = ExportLimits{
	MaxListingBytes: 32 << 20,  // 32 MiB ls-tree output
	MaxFiles:        50_000,    // 50,000 files
	MaxFileBytes:    32 << 20,  // 32 MiB per file
	MaxTotalBytes:   512 << 20, // 512 MiB total export
}

func (l ExportLimits) effective() ExportLimits {
	d := DefaultExportLimits
	if l.MaxListingBytes <= 0 {
		l.MaxListingBytes = d.MaxListingBytes
	}
	if l.MaxFiles <= 0 {
		l.MaxFiles = d.MaxFiles
	}
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = d.MaxFileBytes
	}
	if l.MaxTotalBytes <= 0 {
		l.MaxTotalBytes = d.MaxTotalBytes
	}
	return l
}

// blob is one file of a commit.
type blob struct{ id, path string }

// export writes the files of one commit into an empty folder, straight from the git objects. So no filter, hook or
// attribute of the repository has an effect. A symbolic link becomes a file with its target. Submodules are left out.
func export(ctx context.Context, repo, revision, folder string, limits ExportLimits) (commit string, err error) {
	limits = limits.effective()
	if err := checkGitDir(ctx, repo); err != nil {
		return "", err
	}
	output, err := gitLimited(ctx, repo, 4096, "rev-parse", "--verify", "--quiet", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("there is no commit %q in %s: %w", revision, repo, err)
	}
	commit = strings.TrimSpace(string(output))
	listing, err := gitLimited(ctx, repo, limits.MaxListingBytes, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return "", err
	}
	blobs, err := parseTree(listing, limits.MaxFiles)
	if err != nil {
		return "", err
	}
	if len(blobs) == 0 {
		return "", errors.New("the revision has no files")
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return "", err
	}
	defer root.Close()
	return commit, copyBlobs(ctx, repo, blobs, root, limits)
}

func gitCommand(ctx context.Context, repo string, arguments ...string) *exec.Cmd {
	prefix := []string{"--no-replace-objects", "-c", "core.fsmonitor=false", "-C", repo}
	command := exec.CommandContext(ctx, "git", append(prefix, arguments...)...)
	command.Env = append(os.Environ(),
		"GIT_NO_LAZY_FETCH=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=",
		"LC_ALL=C",
	)
	return command
}

func gitLimited(ctx context.Context, repo string, maxBytes int64, arguments ...string) ([]byte, error) {
	command := gitCommand(ctx, repo, arguments...)
	var problems bytes.Buffer
	command.Stderr = &problems
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	output, readErr := io.ReadAll(io.LimitReader(stdout, maxBytes+1))
	if int64(len(output)) > maxBytes {
		_ = command.Process.Kill()
		_ = command.Wait()
		return nil, fmt.Errorf("git %s output exceeded limit of %d bytes", arguments[0], maxBytes)
	}
	waitErr := command.Wait()
	if readErr != nil || waitErr != nil {
		return nil, fmt.Errorf("git %s: %w %s", arguments[0], errors.Join(readErr, waitErr), text.Cut(text.Line(problems.String()), 500))
	}
	return output, nil
}

// parseTree reads "MODE TYPE ID\tPATH\0" entries.
func parseTree(listing []byte, maxFiles int) ([]blob, error) {
	var blobs []blob
	for entry := range strings.SplitSeq(strings.TrimSuffix(string(listing), "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		facts, path, found := strings.Cut(entry, "\t")
		fields := strings.Fields(facts)
		if !found || len(fields) != 3 || !fs.ValidPath(path) {
			return nil, fmt.Errorf("git listed a wrong entry %q", entry)
		}
		if fields[1] == "blob" {
			if len(blobs) >= maxFiles {
				return nil, fmt.Errorf("the revision has more than %d files", maxFiles)
			}
			blobs = append(blobs, blob{fields[2], path})
		}
	}
	return blobs, nil
}

func copyBlobs(ctx context.Context, repo string, blobs []blob, root *os.Root, limits ExportLimits) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	command := gitCommand(ctx, repo, "cat-file", "--batch")
	questions, err := command.StdinPipe()
	if err != nil {
		return err
	}
	answers, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	reader := bufio.NewReader(answers)
	var total int64
	for _, b := range blobs {
		written, err := copyBlob(b, questions, reader, root, limits, total)
		if err != nil {
			cancel()
			_ = command.Wait()
			return fmt.Errorf("%s: %w", b.path, err)
		}
		total += written
	}
	return errors.Join(questions.Close(), command.Wait())
}

// copyBlob asks for one object. The answer is "ID blob SIZE\n", the content and "\n".
func copyBlob(b blob, questions io.Writer, answers *bufio.Reader, root *os.Root, limits ExportLimits, totalSoFar int64) (int64, error) {
	if _, err := fmt.Fprintln(questions, b.id); err != nil {
		return 0, err
	}
	head, err := answers.ReadString('\n')
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(head)
	if len(fields) != 3 || fields[1] != "blob" {
		return 0, fmt.Errorf("git has no such object: %s", text.Line(head))
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size < 0 {
		return 0, fmt.Errorf("git reported invalid object size %q", fields[2])
	}
	if size > limits.MaxFileBytes {
		return 0, fmt.Errorf("file size %d exceeds limit of %d bytes", size, limits.MaxFileBytes)
	}
	if totalSoFar+size > limits.MaxTotalBytes {
		return 0, fmt.Errorf("total export size exceeds limit of %d bytes", limits.MaxTotalBytes)
	}
	if err := root.MkdirAll(filepath.Dir(b.path), files.FolderMode); err != nil {
		return 0, err
	}
	// O_EXCL: on a disk that ignores case, two names could mean one file
	file, err := root.OpenFile(b.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, files.FileMode)
	if err != nil {
		return 0, err
	}
	_, err = io.CopyN(file, answers, size)
	if err = errors.Join(err, file.Close()); err != nil {
		return 0, err
	}
	_, err = answers.Discard(1)
	return size, err
}
