package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
)

// Machine is what the hub knows about a worker.
type Machine struct {
	Name    string           `json:"name"`
	Model   string           `json:"model"` // empty when the worker is gone
	State   llm.MachineState `json:"state"`
	Detail  string           `json:"detail,omitempty"`
	Reason  llm.Reason       `json:"reason,omitempty"`
	Context int              `json:"context,omitempty"`
	Jobs    []Running        `json:"jobs"`
}

// Running is a job that a worker does now.
type Running struct {
	Name  string    `json:"name"`
	Since time.Time `json:"since"`
}

type boardEntry struct {
	name        string
	last        llm.Status
	goneSince   time.Time
	seenOnline  bool
	activeModel string
	jobs        []Running
	health      machineHealth
}

func (e boardEntry) machine(now time.Time) Machine {
	state := e.last.State
	if state == "" {
		state = llm.Gone
	}
	model := e.last.Model
	detail := ""
	reason := e.last.Reason
	if e.health.quarantined {
		state = llm.Problem
		detail = e.health.quarantineDetail(e.name, now)
		reason = e.health.problemCode
	} else if len(e.jobs) > 0 {
		// A machine with an active job is always working, even between model turns.
		state = llm.Working
		model = cmp.Or(model, e.activeModel)
	}
	return Machine{
		Name:    e.name,
		Model:   model,
		State:   state,
		Detail:  detail,
		Reason:  reason,
		Context: e.last.Context,
		Jobs:    slices.Clone(e.jobs),
	}
}

// board holds the view of all machines. The commands and the UI read it over the control socket.
type board struct {
	claims      sync.RWMutex
	paused      bool
	stop        context.CancelFunc
	mutex       sync.Mutex
	alertMu     sync.Mutex
	alerts      AlertState
	alertDirty  bool
	entries     []boardEntry
	order       []string
	claimableAt map[string]time.Time
	nowFn       func() time.Time
	started     time.Time
	network     func() []Network
	onReload    func() error
	onRemove    func(name string) error
	onResume    func(name string) error
	onOrder     func() error
	onPending   func() (PendingState, error)
	onAccept    func(name, code string) (pool.EnrolledWorker, error)
	onRefuse    func(name string) error
}

func newBoard(workers []config.Machine) *board {
	return newBoardWithClock(workers, time.Now)
}

func newBoardWithClock(workers []config.Machine, nowFn func() time.Time) *board {
	if nowFn == nil {
		nowFn = time.Now
	}
	b := &board{entries: []boardEntry{}, nowFn: nowFn, started: nowFn()}
	for _, worker := range workers {
		b.add(worker.Name)
	}
	return b
}

func (b *board) now() time.Time {
	if b.nowFn != nil {
		return b.nowFn()
	}
	return time.Now()
}

func (b *board) add(name string) bool {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	if slices.ContainsFunc(b.entries, func(e boardEntry) bool { return e.name == name }) {
		return false
	}
	b.entries = append(b.entries, boardEntry{name: name, last: llm.Status{State: llm.Gone}, goneSince: b.now(), jobs: []Running{}})
	return true
}

func (b *board) remove(name string) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	b.entries = slices.DeleteFunc(b.entries, func(e boardEntry) bool { return e.name == name })
}

func (b *board) isPaused() bool {
	b.claims.RLock()
	defer b.claims.RUnlock()
	return b.paused
}

func (b *board) onlineCount() int {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	now := b.now()
	n := 0
	for _, e := range b.entries {
		st := e.machine(now).State
		if st != llm.Gone && st != llm.Inactive {
			n++
		}
	}
	return n
}

func (b *board) change(name string, fn func(*boardEntry)) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	for i := range b.entries {
		if b.entries[i].name == name {
			fn(&b.entries[i])
		}
	}
}

func (b *board) setStatus(name string, status llm.Status) (becameUnavailable bool) {
	now := b.now()
	b.change(name, func(e *boardEntry) {
		prev := e.last.State
		if prev == "" {
			prev = llm.Gone
		}
		if prev != llm.Gone && prev != llm.Problem && (status.State == llm.Gone || status.State == llm.Problem) {
			becameUnavailable = true
		}
		e.last = status
		if status.State != "" && status.State != llm.Gone {
			e.seenOnline = true
		}
		e.health.onStatus(now, status.State)
		if status.State == llm.Gone || status.State == llm.Problem {
			if e.goneSince.IsZero() {
				e.goneSince = now
			}
		} else {
			e.goneSince = time.Time{}
		}
	})
	return becameUnavailable
}

func (b *board) snapshotMachines() []Machine {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	now := b.now()
	machines := make([]Machine, len(b.entries))
	for i, e := range b.entries {
		machines[i] = e.machine(now)
	}
	return machines
}

func (b *board) snapshot(name string) (llm.Status, time.Time, bool) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	for _, e := range b.entries {
		if e.name == name {
			return e.last, e.goneSince, true
		}
	}
	return llm.Status{}, time.Time{}, false
}

func (b *board) begin(name, job, model string) (end func()) {
	b.change(name, func(e *boardEntry) {
		e.activeModel = model
		e.jobs = append(e.jobs, Running{job, time.Now().UTC()})
	})
	return func() {
		b.change(name, func(e *boardEntry) {
			e.jobs = slices.DeleteFunc(e.jobs, func(r Running) bool { return r.Name == job })
			if len(e.jobs) == 0 {
				e.activeModel = ""
			}
		})
	}
}

func (b *board) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /paused":
		b.claims.RLock()
		paused := b.paused
		b.claims.RUnlock()
		_, _ = w.Write([]byte(strconv.FormatBool(paused)))
	case "POST /pause", "POST /resume":
		b.claims.Lock()
		b.paused = r.URL.Path == "/pause"
		b.claims.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "POST /stop":
		w.WriteHeader(http.StatusNoContent)
		_ = http.NewResponseController(w).Flush()
		if b.stop != nil {
			b.stop()
		}
	case "GET /status":
		machines := b.snapshotMachines()
		data, err := json.Marshal(machines)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	case "GET /network":
		if b.network != nil {
			_ = json.NewEncoder(w).Encode(b.network())
		}
	case "POST /pool/reload":
		if b.onReload != nil {
			if err := b.onReload(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case "POST /pool/remove", "POST /pool/resume":
		b.handlePoolWorkerAction(w, r)
	case "POST /machines/order":
		b.handleOrder(w)
	case "GET /pool/pending":
		b.handlePending(w)
	case "POST /pool/accept":
		b.handleAccept(w, r)
	case "POST /pool/refuse":
		b.handleRefuse(w, r)
	default:
		http.NotFound(w, r)
	}
}
