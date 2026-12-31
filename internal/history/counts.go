package history

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
)

// ModelCount holds cumulative verdict counts for one model across cleared jobs.
// It stores no job names, file names, prompts, or results.
type ModelCount struct {
	Model string `json:"model"`
	Jobs  int    `json:"jobs"`
	Real  int    `json:"real"`
	Wrong int    `json:"wrong"`
	Good  int    `json:"good"`
	Bad   int    `json:"bad"`
}

type totals struct {
	Counts  []ModelCount `json:"counts"`
	Applied []string     `json:"applied,omitempty"`
}

func decodeTotals(data []byte) (totals, error) {
	var t totals
	// Older stores saved only the list of model counts.
	if err := json.Unmarshal(data, &t.Counts); err == nil {
		return t, nil
	}
	if err := json.Unmarshal(data, &t); err != nil {
		return totals{}, err
	}
	if t.Counts == nil {
		return totals{}, errors.New("missing model counts")
	}
	return t, nil
}

func readTotals(stateDir string) (totals, error) {
	if stateDir == "" {
		return totals{}, nil
	}
	path := filepath.Join(stateDir, countsFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return totals{}, nil
	}
	if err != nil {
		return totals{}, err
	}
	t, err := decodeTotals(data)
	if err != nil {
		return totals{}, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}

// LoadCounts reads archived model counts from stateDir.
func LoadCounts(stateDir string) ([]ModelCount, error) {
	t, err := readTotals(stateDir)
	slices.SortFunc(t.Counts, func(a, b ModelCount) int { return cmp.Compare(a.Model, b.Model) })
	return t.Counts, err
}

func AddCounts(stateDir string, delta []ModelCount) error {
	return AddCountsOnce(stateDir, "", delta)
}

// AddCountsOnce records the removal ID in the same atomic write as the new totals.
// Keep earlier IDs while their removal folders could still need recovery.
func AddCountsOnce(stateDir, id string, delta []ModelCount) error {
	if stateDir == "" || len(delta) == 0 {
		return nil
	}
	lock, err := lockState(stateDir, lockFile)
	if err != nil {
		return err
	}
	defer lock.Close()
	t, err := readTotals(stateDir)
	if err != nil || slices.Contains(t.Applied, id) {
		return err
	}
	t.Applied = slices.DeleteFunc(t.Applied, func(old string) bool {
		if filepath.Base(old) != old || !filepath.IsLocal(old) {
			return true
		}
		_, err := os.Lstat(filepath.Join(stateDir, "jobs", old))
		return errors.Is(err, os.ErrNotExist)
	})
	if id != "" {
		t.Applied = append(t.Applied, id)
	}
	t.Counts = mergeCounts(t.Counts, delta)
	return files.WriteJSON(filepath.Join(stateDir, countsFile), t)
}

func mergeCounts(existing, delta []ModelCount) []ModelCount {
	byModel := map[string]ModelCount{}
	for _, c := range existing {
		if c.Model == "" {
			continue
		}
		byModel[c.Model] = c
	}
	for _, d := range delta {
		if d.Model == "" {
			continue
		}
		cur := byModel[d.Model]
		cur.Model = d.Model
		cur.Jobs += max(d.Jobs, 0)
		cur.Real += max(d.Real, 0)
		cur.Wrong += max(d.Wrong, 0)
		cur.Good += max(d.Good, 0)
		cur.Bad += max(d.Bad, 0)
		byModel[d.Model] = cur
	}
	merged := slices.AppendSeq(make([]ModelCount, 0, len(byModel)), maps.Values(byModel))
	slices.SortFunc(merged, func(a, b ModelCount) int { return cmp.Compare(a.Model, b.Model) })
	return merged
}

// PrepareCounts checks that STATE/model-counts.json can be read and updated.
// If the file holds damaged JSON, it is renamed aside and its new path is returned.
func PrepareCounts(stateDir string) (string, error) {
	if stateDir == "" {
		return "", nil
	}
	lock, err := lockState(stateDir, lockFile)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	quarantined, err := checkTotals(stateDir)
	if err != nil {
		return "", err
	}
	probe, err := os.CreateTemp(stateDir, ".counts-check-*")
	if err != nil {
		return quarantined, err
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())
	return quarantined, nil
}

func checkTotals(stateDir string) (string, error) {
	path := filepath.Join(stateDir, countsFile)
	var quarantined string
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err == nil {
		if _, jerr := decodeTotals(data); jerr != nil {
			corrupt := filepath.Join(stateDir, fmt.Sprintf("%s.corrupt-%d", countsFile, time.Now().UTC().UnixNano()))
			if rerr := os.Rename(path, corrupt); rerr != nil {
				return "", fmt.Errorf("quarantine damaged %s: %w", path, rerr)
			}
			quarantined = corrupt
		}
	}
	return quarantined, nil
}

// ResetCounts deletes STATE/model-counts.json.
func ResetCounts(stateDir string) error {
	if stateDir == "" {
		return nil
	}
	lock, err := lockState(stateDir, lockFile)
	if err != nil {
		return err
	}
	defer lock.Close()
	err = os.Remove(filepath.Join(stateDir, countsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
