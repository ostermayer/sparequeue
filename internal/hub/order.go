package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
)

const machineOrderFile = "machines-order.json"

type machineOrderState struct {
	Order []string `json:"order"`
}

// LoadMachineOrder reads the saved machine order from hub state.
func LoadMachineOrder(stateDir string) ([]string, error) {
	if stateDir == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, machineOrderFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st machineOrderState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("read %s: %w", machineOrderFile, err)
	}
	return cleanOrder(st.Order), nil
}

// SaveMachineOrder persists the machine order atomically in hub state.
func SaveMachineOrder(stateDir string, order []string) error {
	if stateDir == "" {
		return errors.New("state folder is not configured")
	}
	if err := files.PrivateFolder(stateDir); err != nil {
		return err
	}
	path := filepath.Join(stateDir, machineOrderFile)
	lock, err := files.Lock(path + ".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	return files.WriteJSON(path, machineOrderState{Order: cleanOrder(order)})
}

func cleanOrder(order []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range order {
		if !config.ValidName(name) || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// OrderNames returns known ordered by saved, with any new names appended at the end.
func OrderNames(known, saved []string) []string {
	present := map[string]bool{}
	for _, name := range known {
		if config.ValidName(name) {
			present[name] = true
		}
	}
	var out []string
	used := map[string]bool{}
	for _, name := range saved {
		if present[name] && !used[name] {
			out = append(out, name)
			used[name] = true
		}
	}
	for _, name := range known {
		if present[name] && !used[name] {
			out = append(out, name)
			used[name] = true
		}
	}
	return out
}

// MoveMachineFirst puts name at the front of the hub's machine order and saves it.
func MoveMachineFirst(stateDir string, known []string, name string) ([]string, error) {
	if !config.ValidName(name) {
		return nil, fmt.Errorf("invalid machine name %q", name)
	}
	if !slices.Contains(known, name) {
		return nil, fmt.Errorf("unknown machine %q", name)
	}
	saved, err := LoadMachineOrder(stateDir)
	if err != nil {
		return nil, err
	}
	full := OrderNames(known, saved)
	next := make([]string, 0, len(full))
	next = append(next, name)
	for _, m := range full {
		if m != name {
			next = append(next, m)
		}
	}
	// Preserve any previously saved names that are currently offline/not in known at the end.
	for _, m := range saved {
		if !slices.Contains(next, m) {
			next = append(next, m)
		}
	}
	if err := SaveMachineOrder(stateDir, next); err != nil {
		return nil, err
	}
	return OrderNames(known, next), nil
}

// MoveMachineStep moves name up (delta < 0) or down (delta > 0) by one position and saves it.
func MoveMachineStep(stateDir string, known []string, name string, delta int) ([]string, error) {
	if !config.ValidName(name) {
		return nil, fmt.Errorf("invalid machine name %q", name)
	}
	saved, err := LoadMachineOrder(stateDir)
	if err != nil {
		return nil, err
	}
	full := OrderNames(known, saved)
	idx := slices.Index(full, name)
	if idx < 0 {
		return nil, fmt.Errorf("unknown machine %q", name)
	}
	target := idx + delta
	if target < 0 {
		target = 0
	}
	if target >= len(full) {
		target = len(full) - 1
	}
	if target != idx {
		full[idx], full[target] = full[target], full[idx]
	}
	toSave := append([]string{}, full...)
	for _, m := range saved {
		if !slices.Contains(toSave, m) {
			toSave = append(toSave, m)
		}
	}
	if err := SaveMachineOrder(stateDir, toSave); err != nil {
		return nil, err
	}
	return full, nil
}

func (b *board) applyOrder(order []string) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	b.order = cleanOrder(order)
	if len(b.entries) < 2 || len(b.order) == 0 {
		return
	}
	byName := make(map[string]boardEntry, len(b.entries))
	known := make([]string, len(b.entries))
	for i, e := range b.entries {
		byName[e.name] = e
		known[i] = e.name
	}
	sorted := OrderNames(known, b.order)
	next := make([]boardEntry, 0, len(sorted))
	for _, name := range sorted {
		next = append(next, byName[name])
	}
	b.entries = next
}

func (b *board) reloadOrder(stateDir string) error {
	order, err := LoadMachineOrder(stateDir)
	if err != nil {
		return err
	}
	b.applyOrder(order)
	return nil
}

func (b *board) handleOrder(w http.ResponseWriter) {
	if b.onOrder != nil {
		if err := b.onOrder(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// The pool stores workers alphabetically, so a restart needs the live join order.
func (rt *poolRuntime) saveEnrollmentOrder() {
	machines := rt.board.snapshotMachines()
	names := make([]string, len(machines))
	for i, m := range machines {
		names[i] = m.Name
	}
	if err := SaveMachineOrder(rt.hub.Paths.State, names); err != nil && rt.hub.Out != nil {
		fmt.Fprintln(rt.hub.Out, err)
	}
}
