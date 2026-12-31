package queue

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
)

// testRepo has everything that an export can get wrong.
func testRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	write := func(name, content string) {
		path := filepath.Join(repo, name)
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(arguments ...string) {
		command := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.org", "-c", "commit.gpgsign=false"}, arguments...)...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", arguments, err, output)
		}
	}
	run("init", "-q")
	write("main.go", "package main\n")
	write("dir/with space\nand line", "x")
	write("hidden.go", "package hidden\n")
	write("filtered.txt", "original")
	write(".gitattributes", "hidden.go export-ignore\nfiltered.txt filter=bad\n")
	_ = os.Symlink("/etc/passwd", filepath.Join(repo, "link"))
	run("add", "-A")
	run("commit", "-q", "-m", "one")
	run("config", "filter.bad.smudge", "echo smudged")
	write("untracked-secret", "canary")
	write("main.go", "changed after the commit")
	return repo
}

func testStore(t *testing.T, names ...string) *Store {
	t.Helper()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := testRepo(t)
	for _, name := range names {
		if err := store.Add(t.Context(), New{Name: name, Kind: review, Repo: repo, Revision: "HEAD", Brief: []byte("Find bugs.")}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func TestAddExportsExactlyTheCommit(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	tree := store.path("one", "tree")
	for name, want := range map[string]string{
		"main.go": "package main\n", "hidden.go": "package hidden\n", "filtered.txt": "original",
		"link": "/etc/passwd", "dir/with space\nand line": "x",
	} {
		path := filepath.Join(tree, name)
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Errorf("%q = %q, %v", name, data, err)
		}
		if info, err := os.Lstat(path); err == nil && info.Mode() != 0o600 {
			t.Errorf("%q has the mode %v", name, info.Mode())
		}
	}
	for _, name := range []string{"untracked-secret", ".git"} {
		if _, err := os.Lstat(filepath.Join(tree, name)); err == nil {
			t.Errorf("%s was exported", name)
		}
	}
}

func TestAddRefusesAndLeavesNothing(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	repo := testRepo(t)
	for name, arguments := range map[string][3]string{
		"name twice":    {"one", "HEAD", "b"},
		"wrong name":    {"../x", "HEAD", "b"},
		"no revision":   {"two", "nope", "b"},
		"an option":     {"two", "--all", "b"},
		"an empty text": {"two", "HEAD", " \n"},
	} {
		if err := store.Add(t.Context(), New{Name: arguments[0], Kind: review, Repo: repo, Revision: arguments[1], Brief: []byte(arguments[2])}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if entries, _ := os.ReadDir(store.folder); len(entries) != 1 {
		t.Errorf("%d entries are left", len(entries))
	}
}

func take(t *testing.T, store *Store, model string) *Claim {
	t.Helper()
	claim, err := store.ClaimNext(model)
	if err != nil || claim == nil {
		t.Fatalf("ClaimNext = %v, %v", claim, err)
	}
	return claim
}

func report(t *testing.T, claim *Claim) {
	t.Helper()
	state := claim.Log.State()
	call := session.Result{Finding: &session.Finding{Number: len(state.Findings) + 1, Severity: session.High, Title: "t", File: "main.go", Line: 1}}
	for _, event := range []session.Event{answerWithCall(), {Result: &call}} {
		if err := claim.Log.Append(event); err != nil {
			t.Fatal(err)
		}
	}
}

func end(t *testing.T, claim *Claim, reason string) {
	t.Helper()
	if err := claim.Log.Append(session.Event{End: &session.End{Reason: reason}}); err != nil {
		t.Fatal(err)
	}
	_, serr := claim.SettleOutcome(Outcome{MaxRetries: 3})
	if err := errors.Join(serr, claim.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestAClaimGivesTheOldestReviewOnce(t *testing.T) {
	t.Parallel()
	store := testStore(t, "zebra", "ant")
	first, second := take(t, store, "a"), take(t, store, "a")
	if first.Name != "zebra" || second.Name != "ant" {
		t.Errorf("%s, then %s", first.Name, second.Name)
	}
	if third, err := store.ClaimNext("a"); third != nil || err != nil {
		t.Errorf("a third one: %v, %v", third, err)
	}
	if err := store.Remove("zebra"); err == nil {
		t.Error("a running job was removed")
	}
	end(t, first, "")
	end(t, second, "a limit")
	jobs, _ := store.List()
	if jobs[0].Phase != Done || jobs[1].Phase != Failed || jobs[1].Reason != "a limit" {
		t.Errorf("%+v", jobs)
	}
}

func TestOnlyTheSameModelContinues(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	lost := func(model string, wantSteps int) {
		claim := take(t, store, model)
		if got := claim.Log.State().Steps; got != wantSteps {
			t.Errorf("%s began with %d steps, want %d", model, got, wantSteps)
		}
		report(t, claim)
		_, serr := claim.SettleOutcome(Outcome{Code: llm.ReasonWorkerLost, Detail: "lost", MaxRetries: 3})
		if err := errors.Join(serr, claim.Close()); err != nil {
			t.Fatal(err)
		}
	}
	lost("a", 0)
	lost("b", 0)
	lost("a", 1)
	job, _ := store.Get("one")
	if len(job.Sessions) != 2 || len(job.Sessions[0].Findings) != 2 || len(job.Sessions[1].Findings) != 1 || job.Phase != Waiting {
		t.Errorf("%+v", job)
	}
}

func TestAttemptsWithoutProgressAreBounded(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	for range 4 {
		claim := take(t, store, "a")
		_, serr := claim.SettleOutcome(Outcome{Code: llm.ReasonWorkerLost, Detail: "lost", MaxRetries: 3})
		if err := errors.Join(serr, claim.Close()); err != nil {
			t.Fatal(err)
		}
	}
	if job, _ := store.Get("one"); job.Phase != Failed || len(job.Tries) != 4 {
		t.Errorf("%+v", job)
	}
}

func TestRetryStartsAfreshAndKeepsTheOldFindings(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	claim := take(t, store, "a")
	report(t, claim)
	end(t, claim, "a limit")
	if err := store.Retry("one"); err != nil {
		t.Fatal(err)
	}
	if err := store.Retry("one"); err == nil {
		t.Error("a waiting job was retried")
	}
	claim = take(t, store, "a")
	if claim.Log.State().Steps != 0 {
		t.Error("the closed session went on")
	}
	end(t, claim, "")
	if job, _ := store.Get("one"); len(job.Sessions) != 2 || len(job.Sessions[0].Findings) != 1 {
		t.Errorf("%+v", job)
	}
}

func TestACrashBetweenTheTwoEndsLosesNothing(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	claim := take(t, store, "a")
	_ = claim.Log.Append(session.Event{End: &session.End{}})
	claim.Close() // without Settle
	if again, err := store.ClaimNext("b"); again != nil || err != nil {
		t.Errorf("%v, %v", again, err)
	}
	if job, _ := store.Get("one"); job.Phase != Done || len(job.Sessions) != 1 {
		t.Errorf("%+v", job)
	}
}

func TestMarksAreCountedByModel(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	claim := take(t, store, "a")
	for range 3 {
		report(t, claim)
	}
	if err := errors.Join(store.Mark("one", "1.1", Real, "yes"), store.Mark("one", "1.2", Wrong, "")); err != nil {
		t.Fatal(err)
	}
	end(t, claim, "")
	if store.Mark("one", "1.9", Real, "") == nil || store.Mark("one", "1.1", "maybe", "") == nil {
		t.Error("a wrong mark was accepted")
	}
	jobs, _ := store.List()
	counts := CountByModel(jobs)
	if len(counts) != 1 || counts[0] != (Count{Model: "a", Jobs: 1, Unchecked: 1, Real: 1, Wrong: 1}) {
		t.Errorf("%+v", counts)
	}
	if err := store.Remove("one"); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(store.folder); len(entries) != 0 {
		t.Error("something is left")
	}
}

func TestADamagedReviewHidesNoOther(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one", "two")
	_ = os.WriteFile(store.path("one", "state.json"), []byte("{"), 0o600)
	claim := take(t, store, "a")
	defer claim.Close()
	if claim.Name != "two" {
		t.Errorf("took %s", claim.Name)
	}
	if jobs, err := store.List(); err != nil || len(jobs) != 2 {
		t.Errorf("%+v, %v", jobs, err)
	}
}
