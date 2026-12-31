package worker

import (
	"net/http"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
)

// The two optional headers contain labels only. They never select a file,
// model, limit or command. Older hubs only send the job name.
func (p *proxy) beginJob(c *cycle, h http.Header) {
	name := h.Get("Sparequeue-Job")
	if len(name) > 63 || !config.ValidName(name) {
		return
	}
	kind := h.Get("Sparequeue-Kind")
	if len(kind) > 63 || !config.ValidName(kind) {
		kind = ""
	}
	p.jobsMu.Lock()
	defer p.jobsMu.Unlock()
	if _, known := p.jobs[name]; p.cycle.Load() == c && !known && len(p.jobs) < int(p.slots) {
		p.jobs[name] = history.WorkerJob{Name: name, Model: p.name, Kind: kind, Started: time.Now().UTC()}
	}
}
func (p *proxy) finish(job history.WorkerJob, outcome string) {
	if p.record == nil {
		return
	}
	job.Ended = time.Now().UTC()
	job.DurationMS = max(0, job.Ended.Sub(job.Started).Milliseconds())
	job.Outcome = history.OutcomeEnded
	if outcome == history.OutcomeInterrupted {
		job.Outcome = outcome
	}
	p.record(job)
}
func (p *proxy) clearJobs() {
	p.jobsMu.Lock()
	jobs := p.jobs
	p.jobs = make(map[string]history.WorkerJob)
	if p.jobsDone != nil {
		close(p.jobsDone)
		p.jobsDone = nil
	}
	c := p.cycle.Load()
	p.jobsMu.Unlock()
	for _, job := range jobs {
		p.finish(job, history.OutcomeInterrupted)
	}
	if len(jobs) > 0 && c != nil {
		c.release()
	}
}
func (w *Worker) recordJob(job history.WorkerJob) {
	if w.Paths.State == "" {
		return
	}
	store, err := history.OpenWorker(w.Paths.State)
	if err == nil {
		err = store.Record(job)
	}
	if err != nil && w.Out != nil {
		w.say("Could not save worker history: %v", err)
	}
}
func workerHistory(state string) []history.WorkerJob {
	if state == "" {
		return nil
	}
	store, err := history.OpenWorker(state)
	if err != nil {
		return nil
	}
	list, _ := store.List()
	return list
}
func (w *Worker) pruneHistory() {
	if w.Paths.State == "" {
		return
	}
	store, err := history.OpenWorker(w.Paths.State)
	if err == nil {
		var settings config.History
		settings, err = history.LoadSettings(w.Paths.State, config.History{})
		if err == nil {
			_, err = store.Prune(settings)
		}
	}
	if err != nil && w.Out != nil {
		w.say("Could not clear worker history: %v", err)
	}
}
