package worker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/llm"
)

const (
	maxRequest = 64 << 20
)

// proxy is all that the hub can reach: the status and the chat. It adds the key, so the hub never needs it.
type proxy struct {
	name                      string
	slots                     int64
	contextSize               int
	current                   atomic.Pointer[phase]
	cycle                     atomic.Pointer[cycle]
	accepted, loaded, offline atomic.Bool
	before                    func()
	record                    func(history.WorkerJob)
	jobsMu                    sync.Mutex
	jobs                      map[string]history.WorkerJob
	jobsDone                  chan struct{}
}

func newProxy(name string, slots int) *proxy {
	p := &proxy{name: name, slots: int64(slots), jobs: make(map[string]history.WorkerJob)}
	p.set(llm.Loading, "Checking files")
	return p
}

func (p *proxy) state() llm.MachineState {
	return p.machineState(p.current.Load())
}
func (p *proxy) machineState(s *phase) llm.MachineState {
	state := s.state
	if c := p.cycle.Load(); state == llm.Available && c != nil && (c.active.Load() > 0 || p.hasJobs()) {
		return llm.Working
	}
	return state
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /status":
		s := p.current.Load()
		writeJSON(w, llm.Status{Model: p.name, State: p.machineState(s), Reason: s.code, Context: p.contextSize})
	case "POST /finished":
		p.jobsMu.Lock()
		job := r.Header.Get("Sparequeue-Job")
		fact, known := p.jobs[job]
		delete(p.jobs, job)
		if len(p.jobs) == 0 && p.jobsDone != nil {
			close(p.jobsDone)
			p.jobsDone = nil
		}
		c := p.cycle.Load()
		p.jobsMu.Unlock()
		if known {
			p.finish(fact, r.Header.Get("Sparequeue-Outcome"))
		}
		if known && c != nil {
			c.release()
		}
		w.WriteHeader(http.StatusNoContent)
	case "POST /v1/chat/completions":
		p.chat(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (p *proxy) chat(w http.ResponseWriter, r *http.Request) {
	// A new worker could have taken over the socket since the last status.
	if expected := r.Header.Get("Sparequeue-Model"); expected != "" && expected != p.name {
		http.Error(w, "the model changed", http.StatusConflict)
		return
	}
	c := p.cycle.Load()
	if c == nil || p.current.Load().state != llm.Available {
		p.addReason(w)
		http.Error(w, "worker unavailable", http.StatusServiceUnavailable)
		return
	}
	if !c.reserve(p.slots) {
		http.Error(w, "all slots are busy", http.StatusServiceUnavailable)
		return
	}
	defer func() { c.active.Add(-1); c.release() }()
	if p.before != nil {
		p.before()
	}
	ctx, cancel := context.WithCancel(c.ctx)
	stop := context.AfterFunc(r.Context(), cancel)
	defer func() { stop(); cancel() }()
	server := c.acquire(r.Context())
	if server == nil || ctx.Err() != nil || r.Context().Err() != nil {
		p.addReason(w)
		http.Error(w, "worker unavailable", http.StatusServiceUnavailable)
		return
	}
	p.beginJob(c, r.Header)
	response, err := server.request(ctx, http.MethodPost, r.URL.Path, server.key, http.MaxBytesReader(w, r.Body, maxRequest))
	if err != nil {
		p.addReason(w)
		if c.ctx.Err() != nil {
			http.Error(w, "paused", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "the model does not answer", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
	w.WriteHeader(response.StatusCode)
	copyAtOnce(w, response.Body)
}

// copyAtOnce passes each piece on when it arrives.
func copyAtOnce(w http.ResponseWriter, body io.Reader) {
	flusher := http.NewResponseController(w)
	buffer := make([]byte, 32<<10)
	for {
		count, err := body.Read(buffer)
		if count > 0 {
			// Only bound a blocked write. A model can take longer between tokens.
			_ = flusher.SetWriteDeadline(time.Now().Add(15 * time.Second))
			if _, writeErr := w.Write(buffer[:count]); writeErr != nil {
				return
			}
			_ = flusher.Flush()
			_ = flusher.SetWriteDeadline(time.Time{})
		}
		if err != nil {
			return
		}
	}
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func onFirstRequest(next http.Handler, do func()) http.Handler {
	var once sync.Once
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(do)
		next.ServeHTTP(w, r)
	})
}

func (p *proxy) hasJobs() bool { p.jobsMu.Lock(); defer p.jobsMu.Unlock(); return len(p.jobs) > 0 }

func (p *proxy) activeRequests() int64 {
	if c := p.cycle.Load(); c != nil {
		return c.active.Load()
	}
	return 0
}

func (p *proxy) waitFinished(linkDone <-chan struct{}, limit time.Duration) {
	p.jobsMu.Lock()
	if len(p.jobs) == 0 {
		p.jobsMu.Unlock()
		return
	}
	if p.jobsDone == nil {
		p.jobsDone = make(chan struct{})
	}
	ch := p.jobsDone
	p.jobsMu.Unlock()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-ch:
	case <-linkDone:
	case <-timer.C:
	}
}

func (c *cycle) release() {
	select {
	case c.released <- struct{}{}:
	default:
	}
}

type Running struct {
	Name  string    `json:"name"`
	Since time.Time `json:"since"`
}

func (p *proxy) running() []Running {
	p.jobsMu.Lock()
	defer p.jobsMu.Unlock()
	var jobs []Running
	for name, since := range p.jobs {
		jobs = append(jobs, Running{name, since.Started})
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].Name < jobs[j].Name })
	return jobs
}

func (p *proxy) addReason(w http.ResponseWriter) {
	if code := p.current.Load().code; code != "" {
		w.Header().Set("Sparequeue-Reason", string(code))
	}
}
