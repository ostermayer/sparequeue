package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestJoinThroughWorker(t *testing.T) {
	d, err := os.MkdirTemp("", "j")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(d)
	p := config.Paths{Run: d, State: d}
	ln, err := transport.Listen(worker.ControlSocket(p))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var posted atomic.Bool
	go transport.Serve(t.Context(), ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/join" {
			var req struct{ Invite, Name string }
			if json.NewDecoder(r.Body).Decode(&req) == nil && req.Invite == "sq1.example" && req.Name == "one" {
				posted.Store(true)
			}
			json.NewEncoder(w).Encode(pool.JoinResult{Joined: &pool.Joined{HubAddress: "hub\x1b[31m", WorkerName: "one"}})
			return
		}
		json.NewEncoder(w).Encode(worker.Status{Joined: &pool.Joined{HubAddress: "hub\x1b[31m"}})
	}))
	var out bytes.Buffer
	if err := (command{name: "one"}).runJoin(t.Context(), p, nil, strings.NewReader("sq1.example\n"), &out); err != nil || !posted.Load() {
		t.Error("join bypassed control", err)
	}
	if err := printStatus(t.Context(), p, config.Worker{}, &out, false); err != nil || strings.Contains(out.String(), "\x1b") {
		t.Error("unsafe status", err)
	}
}
