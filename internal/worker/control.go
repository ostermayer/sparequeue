package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/setup"
)

type Status struct {
	History []history.WorkerJob `json:"history,omitempty"`
	Jobs    []Running           `json:"jobs,omitempty"`
	Setup   *setup.Progress     `json:"setup,omitempty"`
	Name    string              `json:"name"`
	Model   string              `json:"model"`
	State   llm.MachineState    `json:"state"`
	Phase   string              `json:"phase"`
	Detail  string              `json:"detail,omitempty"`
	Loaded  bool                `json:"loaded"`
	Hub     bool                `json:"hub"`
	Started time.Time           `json:"started"`
	Manual  bool                `json:"manual_pause"`
	Power   PowerState          `json:"power"`
	Joined  *pool.Joined        `json:"joined,omitempty"`
	Pending *pool.PendingJoin   `json:"pending,omitempty"`
	Models  []Model             `json:"models"`
	Missing []string            `json:"missing,omitempty"`
}

func (c *control) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if r.Method == "POST" && r.URL.Path == "/stop" {
		w.WriteHeader(http.StatusNoContent)
		_ = rc.Flush()
		c.stop()
		return
	}
	if c.ctx.Err() != nil {
		http.Error(w, "worker stopping", 503)
		return
	}
	if r.Method == "GET" {
		c.mu.Lock()
		if r.URL.Path == "/observe" {
			c.observer = time.Now().Add(4 * time.Second)
		}
		cfg, status, paths := c.worker.Config, c.status(), c.worker.Paths
		c.mu.Unlock()
		switch r.URL.Path {
		case "/models":
			writeJSON(w, c.models.get(cfg, paths.State))
		case "/status", "/observe":
			status.History = workerHistory(paths.State)
			if status.Joined != nil {
				if j, e := joined(paths); e == nil && j != nil {
					status.Joined = j
				}
			} else {
				status.Pending = pendingJoin(paths)
			}
			status.Models = c.models.get(cfg, paths.State)
			status.Missing = setupStepsFor(cfg, paths.State, status.Models)
			writeJSON(w, status)
		default:
			http.NotFound(w, r)
		}
		return
	}
	if r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	_ = rc.SetReadDeadline(time.Now().Add(3 * time.Second))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	decode := func(v any) error {
		if err := d.Decode(v); err != nil || d.Decode(new(any)) != io.EOF {
			return errors.New("invalid request")
		}
		return nil
	}
	c.lockChange()
	if c.ctx.Err() != nil || r.Context().Err() != nil {
		c.mu.Unlock()
		http.Error(w, "worker stopping", 503)
		return
	}
	reply, err := c.action(r.Context(), r.URL.Path, decode)
	c.lastAction = time.Now()
	c.mu.Unlock()
	_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if reply != nil {
		writeJSON(w, reply)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (c *control) action(ctx context.Context, path string, decode func(any) error) (any, error) {
	if c.joining != nil && (path == "/join" || path == "/join/poll" || path == "/leave" || path == "/available") {
		return nil, errors.New("wait for the current join to finish")
	}
	switch path {
	case "/available":
		var a struct {
			Available *bool
			Terminal  bool
		}
		if decode(&a) != nil || a.Available == nil {
			return nil, errors.New("set available to true or false")
		}
		if *a.Available && c.testing() {
			return nil, errors.New("wait for the model test to finish, then repeat sq start")
		}
		if *a.Available {
			return nil, c.available(a.Terminal)
		}
		c.inactive()
	case "/inactive":
		c.inactive()
	case "/model":
		var data struct{ Name string }
		if err := decode(&data); err != nil {
			return nil, err
		}
		return nil, c.selectModel(data.Name)
	case "/models/add":
		var data struct{ Path string }
		if err := decode(&data); err != nil {
			return nil, err
		}
		isDir, resolved, err := AddModelSource(c.worker.Paths.State, data.Path)
		if err != nil {
			return nil, err
		}
		return map[string]any{"dir": isDir, "path": resolved}, nil
	case "/models/remove":
		var data struct{ Name string }
		if err := decode(&data); err != nil {
			return nil, err
		}
		return nil, c.removeModelCtx(ctx, data.Name)
	case "/setup":
		var req setup.Request
		if err := decode(&req); err != nil {
			return nil, err
		}
		return nil, c.startSetup(req)
	case "/setup/cancel":
		c.cancelSetupAction()
		return nil, nil
	case "/join":
		var data struct {
			Invite string `json:"invite"`
			Name   string `json:"name"`
			Public bool   `json:"public"`
		}
		if err := decode(&data); err != nil {
			return nil, err
		}
		token := strings.TrimSpace(data.Invite)
		if inv, err := pool.ParseInvite(token); err == nil {
			if nonPriv, addrs := pool.InviteNeedsPublicConfirm(inv); nonPriv && !data.Public {
				return nil, fmt.Errorf("hub address %s is not on a private network; confirm it before joining", strings.Join(addrs, ", "))
			}
		}
		if c.proxy != nil && c.joined == nil {
			return nil, errors.New("switch to inactive and leave the previous pool first")
		}
		// Join can wait for the network. Keep status, stop and power responsive.
		state := c.worker.Paths.State
		c.joining = make(chan struct{})
		ctx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(c.ctx, cancel)
		c.mu.Unlock()
		res, err := pool.StartJoin(ctx, state, token, data.Name)
		stop()
		cancel()
		c.lockChange()
		close(c.joining)
		c.joining = nil
		if err != nil {
			return nil, err
		}
		if res.Joined != nil {
			c.joined, _ = joined(c.worker.Paths)
		}
		return res, nil
	case "/join/poll":
		state := c.worker.Paths.State
		c.joining = make(chan struct{})
		ctx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(c.ctx, cancel)
		c.mu.Unlock()
		st, _, err := pool.PollPending(ctx, state)
		stop()
		cancel()
		c.lockChange()
		close(c.joining)
		c.joining = nil
		if st == "approved" {
			j, jerr := joined(c.worker.Paths)
			if jerr != nil || j == nil {
				c.joined = nil
				return nil, pool.ErrNoPending
			}
			c.joined = j
			return map[string]any{"status": "approved", "joined": j}, nil
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": st}, nil
	case "/leave":
		c.inactive()
		if err := pool.ForgetJoined(c.worker.Paths.State); err != nil {
			return nil, err
		}
		c.joined = nil
	case "/pause", "/resume", "/power", "/power/answer":
		return nil, c.change(path, decode)
	default:
		return nil, errors.New("unknown worker action")
	}
	return nil, nil
}

func (c *control) change(path string, decode func(any) error) error {
	// Apply a low reading even if the answer below is late or invalid.
	s := c.readSupply(true)
	c.power.sample(time.Now(), s, true)
	c.apply()
	p := c.power
	switch path {
	case "/pause", "/resume":
		if !p.active {
			return errors.New("start the worker first")
		}
		p.manual = path == "/pause"
		p.Question = nil
		p.waiting = p.manual || p.low()
	case "/power":
		next := p.Settings
		if err := decode(&next); err != nil {
			return err
		}
		if err := next.Check(); err != nil {
			return err
		}
		p.applySettings(time.Now(), next, true)
	case "/power/answer":
		var a Answer
		if err := decode(&a); err != nil {
			return err
		}
		if err := p.answer(time.Now(), a); err != nil {
			return err
		}
	}
	if p.Settings != c.power.Settings {
		cfg := c.worker.Config
		cfg.Power = p.Settings
		if err := c.save(cfg); err != nil {
			return err
		}
	}
	c.power = p
	c.apply()
	return nil
}
