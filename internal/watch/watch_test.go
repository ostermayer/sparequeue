package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/queue"
)

func types(lines []line) []string {
	var result []string
	for _, line := range lines {
		result = append(result, line.Type+line.Name)
	}
	return result
}

func TestOnlyChangesBecomeLines(t *testing.T) {
	one := Snapshot{Role: Hub, Machines: []Machine{{Name: "worker-1"}}, Jobs: []queue.Job{{Name: "a"}, {Name: "b"}}, Models: []queue.Count{}}
	if got := types(changes(Snapshot{}, one, true)); !slices.Equal(got, []string{"job", "job", "models", "status"}) {
		t.Errorf("first: %v", got)
	}
	if got := changes(one, one, false); len(got) != 0 {
		t.Errorf("no change: %v", got)
	}
	two := one
	two.Jobs = []queue.Job{{Name: "b", Phase: queue.Done}}
	if got := types(changes(one, two, false)); !slices.Equal(got, []string{"job", "removeda"}) {
		t.Errorf("a change: %v", got)
	}
}

// The exact text is a promise to other programs.
func TestWriteDescribesAStoppedWorker(t *testing.T) {
	folder, err := os.MkdirTemp("", "v")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(folder)
	source := Source{
		Config: &config.Config{Worker: &config.Worker{Name: "worker-1", Model: "/m/a.gguf"}},
		Paths:  config.Paths{Run: filepath.Join(folder, "run")},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	out := onStatus{cancel: cancel}
	if err := source.Write(ctx, &out); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Type  string
		Local struct{ Phase, Name, Model string }
	}
	lines := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n"))
	if len(lines) != 2 || string(lines[0]) != `{"version":1,"type":"models","models":[]}` || json.Unmarshal(lines[1], &got) != nil || got.Type != "status" || got.Local.Phase != "inactive" || got.Local.Name != "worker-1" || got.Local.Model != "a" || !bytes.Contains(lines[1], []byte(`"machines":[{"name":"worker-1","model":"a","state":"inactive","jobs":[]}]`)) {
		t.Fatal(out.String())
	}
}

type onStatus struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (s *onStatus) Write(b []byte) (int, error) {
	n, e := s.Buffer.Write(b)
	if bytes.Contains(b, []byte(`"type":"status"`)) {
		s.cancel()
	}
	return n, e
}

func TestTheProgressComesFromTheNewestSession(t *testing.T) {
	now := time.Now()
	jobs := []queue.Job{{Name: "a", Sessions: []queue.Session{{Steps: 5, Last: now}, {Steps: 9, Last: now.Add(-time.Hour)}}}}
	machines := withProgress([]hub.Machine{{Name: "worker-1", Jobs: []hub.Running{{Name: "a"}, {Name: "gone"}}}}, jobs)
	if got := machines[0].Jobs; got[0].Steps != 5 || got[1].Steps != 0 {
		t.Errorf("%+v", got)
	}
}

func TestResumingAnOlderSessionShowsItsOwnProgress(t *testing.T) {
	jobs := []queue.Job{{Name: "x", Sessions: []queue.Session{{Model: "a", Steps: 2}, {Model: "b", Steps: 8, Last: time.Now()}}}}
	machines := withProgress([]hub.Machine{{Model: "a", Jobs: []hub.Running{{Name: "x"}}}}, jobs)
	if got := machines[0].Jobs[0].Steps; got != 2 {
		t.Fatalf("got %d steps", got)
	}
}
