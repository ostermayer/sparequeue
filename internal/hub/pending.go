package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
)

// PendingState lists pending join requests (without codes) and used-invite alerts.
type PendingState struct {
	Pending []pool.PendingSummary  `json:"pending,omitempty"`
	Alerts  []pool.UsedInviteAlert `json:"alerts,omitempty"`
}

// AskPending queries pending join requests and used-invite alerts on the running hub.
func AskPending(ctx context.Context, paths config.Paths) (PendingState, error) {
	var st PendingState
	err := transport.Ask(ctx, ControlSocket(paths), http.MethodGet, "/pool/pending", &st)
	return st, err
}

// AskAcceptWorker approves a pending worker with the matching 6-digit code on the running hub.
func AskAcceptWorker(ctx context.Context, paths config.Paths, name, code string) (pool.EnrolledWorker, error) {
	var w pool.EnrolledWorker
	err := postHubControl(ctx, paths, "/pool/accept", map[string]string{"name": name, "code": code}, &w)
	return w, err
}

// AskRefuseWorker refuses a pending worker on the running hub.
func AskRefuseWorker(ctx context.Context, paths config.Paths, name string) error {
	return postHubControl(ctx, paths, "/pool/refuse", map[string]string{"name": name}, nil)
}

func postHubControl(ctx context.Context, paths config.Paths, path string, body, reply any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://local"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	client, err := transport.ControlClient(ControlSocket(paths))
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
		return transport.ErrNotRunning
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return errors.New(strings.TrimSpace(string(b)))
	}
	if reply != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(reply)
	}
	return nil
}

func (b *board) handlePending(w http.ResponseWriter) {
	if b.onPending == nil {
		_ = json.NewEncoder(w).Encode(PendingState{})
		return
	}
	st, err := b.onPending()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(st)
}

func (b *board) handleAccept(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		Code string `json:"code"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || !config.ValidName(req.Name) {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if b.onAccept == nil {
		http.Error(w, "pool not available", http.StatusInternalServerError)
		return
	}
	enrolled, err := b.onAccept(req.Name, req.Code)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(enrolled)
}

func (b *board) handleRefuse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || !config.ValidName(req.Name) {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if b.onRefuse == nil {
		http.Error(w, "pool not available", http.StatusInternalServerError)
		return
	}
	if err := b.onRefuse(req.Name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (b *board) handlePoolWorkerAction(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if !config.ValidName(name) {
		http.Error(w, "invalid worker name", http.StatusBadRequest)
		return
	}
	if r.URL.Path == "/pool/remove" {
		if b.onRemove != nil {
			if err := b.onRemove(name); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if b.onResume != nil {
		if err := b.onResume(name); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
	} else if !b.resumeWorker(name) {
		http.Error(w, "unknown worker", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
