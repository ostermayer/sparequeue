package queue

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/kind"
)

func TestATextJobNeedsNoCodeAndSavesItsResult(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	task, _ := kind.Load("", "task")
	if err := store.Add(t.Context(), New{Name: "one", Kind: task, Brief: []byte("Write a poem.")}); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), New{Name: "two", Kind: review, Brief: []byte("b")}); err == nil {
		t.Error("a review without code was accepted")
	}
	claim := take(t, store, "a")
	if claim.Tree != nil || claim.Kind.Result != kind.Text {
		t.Errorf("%+v", claim)
	}
	if store.MarkText("one", Good, "") == nil {
		t.Error("a mark without a text was accepted")
	}
	for _, event := range finishWith("Roses.") {
		if err := claim.Log.Append(event); err != nil {
			t.Fatal(err)
		}
	}
	_, serr := claim.SettleOutcome(Outcome{MaxRetries: 3})
	if err := errors.Join(serr, claim.Close(), store.MarkText("one", Good, "nice")); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(store.path("one", "result.txt")); string(data) != "Roses.\n" {
		t.Errorf("%q, %v", data, err)
	}
	job, _ := store.Get("one")
	if job.Phase != Done || job.Sessions[0].Text != "Roses." || job.Sessions[0].Verdict != Good || job.Kind != "task" {
		t.Errorf("%+v", job)
	}
	if counts := CountByModel([]Job{job}); counts[0] != (Count{Model: "a", Jobs: 1, Good: 1}) {
		t.Errorf("%+v", counts)
	}
	if store.MarkText("one", Real, "") == nil {
		t.Error("a text was marked real")
	}
}

func TestAJobWaitsForItsModel(t *testing.T) {
	t.Parallel()
	store := testStore(t)
	task, _ := kind.Load("", "task")
	for name, model := range map[string]string{"one": "large"} {
		if err := store.Add(t.Context(), New{Name: name, Kind: task, Brief: []byte("b"), Model: model}); err != nil {
			t.Fatal(err)
		}
	}
	if claim, err := store.ClaimNext("small"); claim != nil || err != nil {
		t.Errorf("another model claimed it: %v, %v", claim, err)
	}
	take(t, store, "large").Close()
}

// A newer version could add a job that this version must not guess about.
func TestAnUnknownKindIsRefused(t *testing.T) {
	t.Parallel()
	store := testStore(t, "one")
	data, _ := os.ReadFile(store.path("one", "job.json"))
	changed := strings.Replace(string(data), `"findings"`, `"patch"`, 1)
	_ = os.WriteFile(store.path("one", "job.json"), []byte(changed), 0o600)
	if claim, err := store.ClaimNext("a"); claim != nil || err != nil {
		t.Errorf("%v, %v", claim, err)
	}
	if job, _ := store.Get("one"); job.Phase != Failed || !strings.Contains(job.Reason, `does not know the result "patch"`) || len(job.Sessions) != 0 {
		t.Errorf("%+v", job)
	}
}
