package queue

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
)

func TestTargetResetsAutomaticRouting(t *testing.T) {
	s := testStore(t, "job")
	c := take(t, s, "m")
	if _, err := c.SettleOutcome(Outcome{Worker: "first", Code: llm.ReasonCutOff, RetryWait: time.Hour}); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if err := s.SetPinnedWorker("job", "second"); err != nil {
		t.Fatal(err)
	}
	p, err := s.progress("job")
	if err != nil || p.PreferWorker != "" || p.RetryHint != "" || p.SameMachineTry != 0 || p.RetryStatus != "" || !p.NextRetryAt.IsZero() || p.TotalFailures != 1 {
		t.Fatalf("automatic retry state survived a new target: %+v, %v", p, err)
	}
	next, err := s.ClaimNextFor("m", "second", false)
	if err != nil || next == nil {
		t.Fatalf("claim: %v %v", next, err)
	}
	next.Close()
}

func TestRetryLimitAlwaysEndsJob(t *testing.T) {
	for _, quarantine := range []bool{false, true} {
		s := testStore(t, "job")
		for i := range 3 {
			c := take(t, s, "m")
			_, err := c.SettleOutcome(Outcome{Worker: "first", Code: llm.ReasonCutOff, MaxRetries: 2, EligibleWorkers: 2, MachineQuarantined: quarantine && i == 2})
			c.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		j, err := s.Get("job")
		if err != nil || j.Phase != Failed || len(j.Tries) != 3 || !strings.Contains(j.Diagnosis, "first") || !strings.Contains(j.Diagnosis, "limit") {
			t.Fatalf("unbounded retries: %+v, %v", j, err)
		}
	}
}

func TestConcurrentReservationsRespectSlots(t *testing.T) {
	s, _ := newClockStore(t, time.Now())
	var claims []*Claim
	for i := range 8 {
		addTaskJob(t, s, fmt.Sprintf("job-%d", i), "go")
		c := take(t, s, "m")
		defer c.Close()
		report(t, c)
		claims = append(claims, c)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, c := range claims {
		wg.Go(func() {
			<-start
			if err := c.Pause("first", "m", 2); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	if jobs, err := s.PausedJobs(); err != nil || len(jobs) != 2 {
		t.Fatalf("reservations: %+v %v", jobs, err)
	}
}

func TestRetryLimitAfterSettingsChange(t *testing.T) {
	s := testStore(t, "job")
	for range 2 {
		c := take(t, s, "m")
		_, err := c.SettleOutcome(Outcome{Worker: "first", Code: llm.ReasonModelCrashed, MaxRetries: 3})
		c.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	s.Limits.Attempts = 1
	if c, err := s.ClaimNext("m"); err != nil || c != nil {
		if c != nil {
			c.Close()
		}
		t.Fatal("claimed past the new limit", err)
	}
	j, err := s.Get("job")
	if err != nil || j.Phase != Failed || len(j.Tries) != 2 || !strings.Contains(j.Diagnosis, "first") {
		t.Fatalf("did not finish existing job at its limit: %+v, %v", j, err)
	}
}

func TestLastRetryGoesToAnotherWorker(t *testing.T) {
	s := testStore(t, "job")
	c := take(t, s, "m")
	_, err := c.SettleOutcome(Outcome{Worker: "first", Code: llm.ReasonCutOff, MaxRetries: 1, EligibleWorkers: 2})
	c.Close()
	if err != nil {
		t.Fatal(err)
	}
	opts := ClaimOptions{Model: "m", Worker: "first", AbleWorkers: func(string, int, string) []string { return []string{"first", "second"} }}
	if again, err := s.ClaimNextWith(opts); err != nil || again != nil {
		if again != nil {
			again.Close()
		}
		t.Fatal("first worker took the last retry", err)
	}
	opts.Worker = "second"
	other, err := s.ClaimNextWith(opts)
	if err != nil || other == nil {
		t.Fatal("other worker missed the last retry", err)
	}
	other.Close()
}

func TestStopsYieldEvenToAPreviouslyFailedWorker(t *testing.T) {
	s := testStore(t, "job")
	c := take(t, s, "m")
	if _, err := c.SettleOutcome(Outcome{Worker: "second", Code: llm.ReasonModelCrashed}); err != nil {
		t.Fatal(err)
	}
	c.Close()
	stopThreeTimes(t, s)
	opts := ClaimOptions{Worker: "first", Model: "m", AbleWorkers: func(string, int, string) []string { return []string{"first", "second"} }}
	if c, err := s.ClaimNextWith(opts); c != nil || err != nil {
		t.Fatal("stopped worker got a fourth turn", err)
	}
	opts.Worker = "second"
	c, err := s.ClaimNextWith(opts)
	if c == nil || err != nil {
		t.Fatal("previously failed worker could not continue", err)
	}
	c.Close()
	opts.Worker = "first"
	opts.AbleWorkers = func(string, int, string) []string { return []string{"first"} }
	c, err = s.ClaimNextWith(opts)
	if err != nil || c == nil {
		t.Fatal("only worker was excluded", err)
	}
	c.Close()
}

func TestClearPauseComparesFullReservation(t *testing.T) {
	s := testStore(t, "job")
	paused := pauseWithFinding(t, s)
	old := paused
	old.At = old.At.Add(-time.Nanosecond)
	wrongModel := paused
	wrongModel.Model = "other"
	for _, expected := range []PausedJob{old, wrongModel} {
		if err := s.ClearPause(expected); err != nil {
			t.Fatal(err)
		}
		if j, err := s.Get("job"); err != nil || j.PausedBy != "first" {
			t.Fatal("lost fresh reservation", err)
		}
	}
	if err := s.ClearPause(paused); err != nil {
		t.Fatal(err)
	}
	next := take(t, s, "other")
	defer next.Close()
	if len(next.PriorFindings) != 1 {
		t.Fatal("lost prior finding")
	}
}

func stopThreeTimes(t *testing.T, s *Store) {
	t.Helper()
	for range 3 {
		c := take(t, s, "m")
		if err := c.Stopped("first"); err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
}

func pauseWithFinding(t *testing.T, s *Store) PausedJob {
	t.Helper()
	c := take(t, s, "m")
	report(t, c)
	if err := c.Pause("first", "m", 1); err != nil {
		t.Fatal(err)
	}
	c.Close()
	paused, err := s.PausedJobs()
	if err != nil || len(paused) != 1 {
		t.Fatalf("pause: %v %v", paused, err)
	}
	return paused[0]
}

func TestRetryKeepsTheChosenMachine(t *testing.T) {
	s := testStore(t, "job")
	if err := s.SetPinnedWorker("job", "first"); err != nil {
		t.Fatal(err)
	}
	fail := func() {
		t.Helper()
		c, err := s.ClaimNextFor("m", "first", false)
		if err != nil || c == nil {
			t.Fatalf("claim: %v %v", c, err)
		}
		defer c.Close()
		if err := c.Log.Append(session.Event{End: &session.End{Reason: "limit"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.SettleOutcome(Outcome{Worker: "first"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, one := range []struct {
		opts RetryOptions
		want string
	}{{RetryOptions{}, "first"}, {RetryOptions{ExcludeWorker: "first"}, ""}} {
		fail()
		if err := s.RetryWith("job", one.opts); err != nil {
			t.Fatal(err)
		}
		if p, err := s.progress("job"); err != nil || p.PinnedWorker != one.want {
			t.Errorf("%+v: pinned to %q, %v", one.opts, p.PinnedWorker, err)
		}
	}
}
