package watch

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"time"

	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/worker"
)

// Version changes when a field changes its meaning or goes away. New fields don't change it.
const Version = 1

const (
	pollEvery  = time.Second
	aliveEvery = 30 * time.Second // also without a change, so that both sides notice a broken connection
)

// line is one line of `watch --json`. docs/watch.md describes it. Only the fields of its type are set.
type line struct {
	Version int    `json:"version"`
	Type    string `json:"type"`
	*status
	Job    *queue.Job     `json:"job,omitempty"`
	Name   string         `json:"name,omitempty"`
	Models *[]queue.Count `json:"models,omitempty"`
}

type status struct {
	Local     *worker.Status `json:"local,omitempty"`
	Time      time.Time      `json:"time"`
	Role      Role           `json:"role"`
	Running   bool           `json:"running"`
	Machines  []Machine      `json:"machines"`
	Attention *Attention     `json:"attention,omitempty"`
}

// changes compares two moments. With an empty old one, the lines describe everything.
func changes(old, now Snapshot, alive bool) []line {
	var lines []line
	before := map[string]queue.Job{}
	for _, job := range old.Jobs {
		before[job.Name] = job
	}
	for _, job := range now.Jobs {
		if known, found := before[job.Name]; !found || !reflect.DeepEqual(known, job) {
			lines = append(lines, line{Type: "job", Job: &job})
		}
		delete(before, job.Name)
	}
	for _, job := range old.Jobs {
		if _, gone := before[job.Name]; gone {
			lines = append(lines, line{Type: "removed", Name: job.Name})
		}
	}
	if !reflect.DeepEqual(old.Models, now.Models) {
		lines = append(lines, line{Type: "models", Models: &now.Models})
	}
	if alive || !reflect.DeepEqual(old.Local, now.Local) || old.Running != now.Running ||
		!reflect.DeepEqual(old.Machines, now.Machines) || !reflect.DeepEqual(old.Attention, now.Attention) {
		at := time.Now().UTC().Truncate(time.Second)
		lines = append(lines, line{Type: "status", status: &status{now.Local, at, now.Role, now.Running, now.Machines, now.Attention}})
	}
	return lines
}

// Write prints a line for each change until ctx ends or nobody reads any more.
func (s *Source) Write(ctx context.Context, out io.Writer) error {
	encoder := json.NewEncoder(out)
	var old Snapshot
	var last time.Time
	for {
		now, err := s.Snapshot(ctx)
		if ctx.Err() != nil {
			return nil
		} else if err != nil {
			return err
		}
		alive := time.Since(last) >= aliveEvery
		if alive {
			last = time.Now()
		}
		for _, line := range changes(old, now, alive) {
			line.Version = Version
			if err := encoder.Encode(line); err != nil {
				return err
			}
		}
		old = now
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pollEvery):
		}
	}
}
