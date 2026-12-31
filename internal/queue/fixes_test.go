package queue

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
)

func TestExportLimitsRejectOversizedRepos(t *testing.T) {
	t.Parallel()
	repo := testRepo(t)
	cases := []struct {
		name   string
		limits ExportLimits
		want   string
	}{
		{"listing", ExportLimits{MaxListingBytes: 10}, "output exceeded limit"},
		{"files", ExportLimits{MaxFiles: 2}, "more than 2 files"},
		{"single file", ExportLimits{MaxFileBytes: 5}, "exceeds limit of 5 bytes"},
		{"total size", ExportLimits{MaxTotalBytes: 20}, "total export size exceeds limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store, err := Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			store.ExportLimits = tc.limits
			err = store.Add(t.Context(), New{Name: "job", Kind: review, Repo: repo, Revision: "HEAD", Brief: []byte("check")})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if entries, _ := os.ReadDir(store.folder); len(entries) != 0 {
				t.Fatalf("leftover staging dirs: %d", len(entries))
			}
		})
	}
}

func TestAlternatesAndIncludesCannotExportOtherRepo(t *testing.T) {
	t.Parallel()
	// Create a second "secret" repo with a known object.
	secretRepo := t.TempDir()
	runGit := func(dir string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.org", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit(secretRepo, "init", "-q")
	_ = os.WriteFile(filepath.Join(secretRepo, "secret.txt"), []byte("top-secret-data"), 0o600)
	runGit(secretRepo, "add", "secret.txt")
	runGit(secretRepo, "commit", "-qm", "secret")

	// Point a hostile repo's objects/info/alternates at secretRepo.
	hostile := testRepo(t)
	altPath := filepath.Join(hostile, ".git", "objects", "info", "alternates")
	_ = os.MkdirAll(filepath.Dir(altPath), 0o700)
	_ = os.WriteFile(altPath, []byte(filepath.Join(secretRepo, ".git", "objects")+"\n"), 0o600)

	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), New{Name: "alt", Kind: review, Repo: hostile, Revision: "HEAD", Brief: []byte("check")}); err == nil || !strings.Contains(err.Error(), "alternates") {
		t.Fatalf("alternates should be rejected, got %v", err)
	}

	// Remove alternates, add [include] pointing to secretRepo/.git/config; export must not leak secretRepo objects.
	_ = os.Remove(altPath)
	cfgFile := filepath.Join(hostile, ".git", "config")
	f, _ := os.OpenFile(cfgFile, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString("\n[include]\n\tpath = " + filepath.Join(secretRepo, ".git", "config") + "\n")
	_ = f.Close()
	if err := store.Add(t.Context(), New{Name: "inc", Kind: review, Repo: hostile, Revision: "HEAD", Brief: []byte("check")}); err != nil {
		t.Fatalf("normal repo with include failed: %v", err)
	}
	if _, err := os.Stat(store.path("inc", "tree", "secret.txt")); err == nil {
		t.Fatal("secret.txt exported from other repo")
	}
}

func TestRecoverCleansOrphansAndRetryRecoversDamagedSession(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	// Orphan staging and removal folders must be deleted by Recover().
	orphanNew := filepath.Join(store.folder, ".new-orphan")
	orphanRem := filepath.Join(store.folder, ".removed-orphan")
	_ = os.MkdirAll(orphanNew, 0o700)
	_ = os.MkdirAll(orphanRem, 0o700)
	if err := store.Recover(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{orphanNew, orphanRem} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("orphan %s not cleaned", p)
		}
	}

	// Damaged middle session line -> claim fails -> Retry advances Old and fresh session succeeds.
	_ = os.WriteFile(store.sessionPath("one", 1), []byte("{\"start\":{\"model\":\"a\"}}\n{bad\n{\"hint\":{\"text\":\"x\"}}\n"), 0o600)
	if c, err := store.ClaimNext("a"); c != nil || err != nil {
		t.Fatalf("expected failed claim handled: c=%v err=%v", c, err)
	}
	if err := store.Retry("one"); err != nil {
		t.Fatalf("retry after damaged session: %v", err)
	}
	c := take(t, store, "a")
	defer c.Close()
	if c.Log.State().Steps != 0 {
		t.Fatalf("expected fresh session after retry")
	}
}

func TestAttemptsResetAfterProgressAcrossCrashAndSingleWorkerGuard(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	// Lose attempt 1 without progress.
	c := take(t, store, "a")
	_, _ = c.SettleOutcome(Outcome{Worker: "w1", Code: llm.ReasonWorkerLost, Detail: "lost", MaxRetries: 2, EligibleWorkers: 1})
	_ = c.Close()
	// Second claim makes progress, then "crashes" without SettleOutcome.
	c = take(t, store, "a")
	report(t, c)
	_ = c.Close()
	// Third claim fails: still within 2 automatic retries.
	c = take(t, store, "a")
	_, _ = c.SettleOutcome(Outcome{Worker: "w1", Code: llm.ReasonWorkerLost, Detail: "lost again", MaxRetries: 2, EligibleWorkers: 1})
	_ = c.Close()
	if job, _ := store.Get("one"); job.Phase != Waiting {
		t.Fatalf("job failed before exhausting retries: %+v", job)
	}

	// A machine cannot force an early failure while another worker can run the job.
	checkSingleWorkerGuard(t, 2)
	checkSingleWorkerGuard(t, 5)
}

func checkSingleWorkerGuard(t *testing.T, budget int) {
	t.Helper()
	store2 := testStore(t, "two")
	for i := range budget {
		c := take(t, store2, "a")
		settled, err := c.SettleOutcome(Outcome{Worker: "bad-worker", Code: llm.ReasonModelCrashed, Detail: "fail", MaxRetries: budget, EligibleWorkers: 2, ForceFail: true})
		_ = c.Close()
		if err != nil || settled.Failed || settled.RetryIndex != i+1 {
			t.Fatalf("worker forced an early failure on try %d: %+v, %v", i+1, settled, err)
		}
	}
	if job, _ := store2.Get("two"); job.Phase != Waiting {
		t.Fatalf("single worker failed job while other workers exist: %+v", job)
	}
	// Once a second distinct worker also fails it, MaxRetries can fail the job.
	c2 := take(t, store2, "a")
	_, _ = c2.SettleOutcome(Outcome{Worker: "worker-2", Code: llm.ReasonModelCrashed, Detail: "fail", MaxRetries: budget, EligibleWorkers: 2, ForceFail: true})
	_ = c2.Close()
	if job, _ := store2.Get("two"); job.Phase != Failed || len(job.Tries) != budget+1 {
		t.Fatalf("job did not fail after second worker also failed: %+v", job)
	}
}

func TestWaitWaitsForLockBeforeReturningSoRetrySucceeds(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	c := take(t, store, "a")
	// Write terminal state while still holding the job lock, then release after 80ms.
	_ = c.Log.Append(session.Event{End: &session.End{Reason: "limit"}})
	_, _ = c.SettleOutcome(Outcome{MaxRetries: 3})
	go func() {
		time.Sleep(80 * time.Millisecond)
		_ = c.Close()
	}()
	job, err := store.Wait(t.Context(), "one")
	if err != nil || job.Phase != Failed {
		t.Fatalf("Wait: %+v %v", job, err)
	}
	// Immediately calling Retry must succeed without ErrLocked.
	if err := store.Retry("one"); err != nil {
		t.Fatalf("Retry right after Wait failed: %v", err)
	}
}

func TestMarkTextSessionAndSupersededTextCounts(t *testing.T) {
	t.Parallel()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task, _ := kind.Load("", "task")
	_ = store.Add(t.Context(), New{Name: "t", Kind: task, Brief: []byte("go")})
	c1 := take(t, store, "m")
	for _, e := range finishWith("first") {
		_ = c1.Log.Append(e)
	}
	_, s1 := c1.SettleOutcome(Outcome{MaxRetries: 3})
	_ = errors.Join(s1, c1.Close())
	_ = store.Retry("t")
	c2 := take(t, store, "m")
	for _, e := range finishWith("second") {
		_ = c2.Log.Append(e)
	}
	_, s2 := c2.SettleOutcome(Outcome{MaxRetries: 3})
	_ = errors.Join(s2, c2.Close())

	// Marking latest text leaves older text superseded (not stuck as unchecked).
	if err := store.MarkText("t", Good, ""); err != nil {
		t.Fatal(err)
	}
	jobs, _ := store.List()
	counts := CountByModel(jobs)
	if len(counts) != 1 || counts[0].Unchecked != 0 || counts[0].Good != 1 {
		t.Fatalf("superseded text left unchecked: %+v", counts)
	}
	// Explicit MarkTextSession can still grade session 1.
	if err := store.MarkTextSession("t", 1, Bad, "old"); err != nil {
		t.Fatal(err)
	}
	jobs, _ = store.List()
	counts = CountByModel(jobs)
	if counts[0].Bad != 1 || counts[0].Good != 1 {
		t.Fatalf("explicit session mark not counted: %+v", counts)
	}
}
