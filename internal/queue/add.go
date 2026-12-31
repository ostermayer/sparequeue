package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/kind"
)

const MaxBrief = 256 << 10

// New describes a job for Add.
type New struct {
	Name     string
	Kind     kind.Kind
	Brief    []byte
	Repo     string // empty without code
	Revision string
	Model    string // empty: any model may claim the job
	Worker   string // empty: any worker may claim the job (--on WORKER)
}

// Add exports the revision and puts the job in the queue.
func (s *Store) Add(ctx context.Context, job New) error {
	if err := s.validateNew(job); err != nil {
		return err
	}
	name := job.Name
	folder, err := os.MkdirTemp(s.folder, ".new-") // not visible until it is complete
	if err != nil {
		return err
	}
	busy, err := files.Lock(filepath.Join(folder, ".busy"))
	if err != nil {
		_ = files.RemoveTree(folder)
		return err
	}
	defer func() {
		_ = busy.Close()
		_ = files.RemoveTree(folder) // finds nothing after the rename
	}()
	if err := fill(ctx, folder, job, s.ExportLimits, s.now().UTC()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Recovery must see the lock until the staging folder leaves its namespace.
	return s.publish(folder, name, job.Repo != "")
}

func (s *Store) publish(folder, name string, syncTree bool) error {
	if syncTree {
		syscall.Sync() // one call for all files of the tree
	}
	// Fails if another add was faster, because the folder there is not empty.
	if err := os.Rename(folder, s.path(name)); err != nil {
		return err
	}
	_ = os.Remove(s.path(name, ".busy"))
	return files.SyncFolder(s.folder)
}

func (s *Store) validateNew(job New) error {
	name := job.Name
	if !config.ValidName(name) {
		return fmt.Errorf("%q is not a valid name: use a-z, 0-9 and -", name)
	}
	if err := job.Kind.Check(); err != nil {
		return err
	}
	if (job.Repo == "") != (job.Revision == "") {
		return errors.New("provide both a repository and a revision")
	}
	if len(job.Brief) > MaxBrief || strings.TrimSpace(string(job.Brief)) == "" {
		return fmt.Errorf("the brief needs 1 to %d bytes of text", MaxBrief)
	}
	if job.Repo == "" && job.Kind.NeedsCode {
		return fmt.Errorf("a job of the kind %q needs a repository and a revision", job.Kind.Name)
	}
	if job.Worker != "" && !config.ValidName(job.Worker) {
		return fmt.Errorf("%q is not a valid machine name", job.Worker)
	}
	if _, err := os.Lstat(s.path(name)); err == nil {
		return fmt.Errorf("there is already a job %q", name)
	}
	return nil
}

func fill(ctx context.Context, folder string, job New, limits ExportLimits, added time.Time) error {
	fixed := record{Kind: job.Kind, Model: job.Model, Added: added}
	if err := os.Mkdir(filepath.Join(folder, "sessions"), files.FolderMode); err != nil {
		return err
	}
	if job.Repo != "" {
		tree := filepath.Join(folder, "tree")
		if err := os.Mkdir(tree, files.FolderMode); err != nil {
			return err
		}
		commit, err := export(ctx, job.Repo, job.Revision, tree, limits)
		if err != nil {
			return err
		}
		fixed.Revision = commit
	}
	return errors.Join(
		files.Write(filepath.Join(folder, "brief.md"), job.Brief),
		files.WriteJSON(filepath.Join(folder, "job.json"), fixed),
		files.WriteJSON(filepath.Join(folder, "state.json"), progress{Phase: Waiting, PinnedWorker: job.Worker}),
	)
}

// SetPinnedWorker changes the target machine (--on WORKER, or "" for Any) of a waiting job.
func (s *Store) SetPinnedWorker(name, worker string) error {
	if err := s.mustExist(name); err != nil {
		return err
	}
	if worker != "" && !config.ValidName(worker) {
		return fmt.Errorf("%q is not a valid machine name", worker)
	}
	lock, err := s.lock(name)
	if err != nil {
		return errors.New("job is currently running; only waiting jobs can change machine")
	}
	defer lock.Close()
	state, err := s.progress(name)
	if err != nil {
		return err
	}
	if state.Phase != Waiting {
		return errors.New("only waiting jobs can change machine")
	}
	state.retarget(worker)
	return s.setProgress(name, state)
}
