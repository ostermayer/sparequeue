package worker

import (
	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalJobFacts(t *testing.T) {
	w := Worker{Paths: config.Paths{State: t.TempDir()}, Out: io.Discard}
	p := newProxy("local", 2)
	p.record = w.recordJob
	c := new(cycle)
	p.cycle.Store(c)
	for _, tc := range []struct{ name, kind, outcome string }{{"one", "review", "ended"}, {"two", "secret/hostile", "secret\ntext"}, {"three", strings.Repeat("a", 64), "interrupted"}, {"four", "", ""}} {
		h := http.Header{}
		h.Set("Sparequeue-Job", tc.name)
		h.Set("Sparequeue-Kind", tc.kind)
		h.Set("Sparequeue-Outcome", tc.outcome)
		p.beginJob(c, h)
		p.beginJob(c, h)
		r := httptest.NewRequest("POST", "/finished", nil)
		r.Header = h
		for range 2 {
			p.ServeHTTP(httptest.NewRecorder(), r)
		}
	}
	p.beginJob(c, http.Header{"Sparequeue-Job": {"bad!"}})
	p.beginJob(c, http.Header{"Sparequeue-Job": {"lost"}})
	p.clearJobs()
	s := Inactive(t.Context(), w.Paths, config.Worker{})
	if len(s.History) != 5 {
		t.Fatal(s.History)
	}
	for _, j := range s.History {
		if j.Name == "one" && j.Kind != "review" || j.Name != "one" && j.Kind != "" {
			t.Fatal(j)
		}
		if (j.Outcome == history.OutcomeInterrupted) != (j.Name == "three" || j.Name == "lost") {
			t.Fatal(j)
		}
		if j.Started.IsZero() || j.Ended.Before(j.Started) || j.DurationMS < 0 || j.Model != "local" {
			t.Fatal(j)
		}
	}
	b, err := os.ReadFile(filepath.Join(w.Paths.State, "worker-history.json"))
	if err != nil || strings.Contains(string(b), "secret") {
		t.Fatal("stored untrusted metadata", err)
	}
	remote := httptest.NewRecorder()
	p.ServeHTTP(remote, httptest.NewRequest("GET", "/status", nil))
	if strings.Contains(remote.Body.String(), "review") || strings.Contains(remote.Body.String(), "history") {
		t.Fatal("remote history")
	}
}
