// Package history stores rolling history settings, archived model counts, and worker-side job facts.
package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
)

const (
	settingsFile = "history-settings.json"
	countsFile   = "model-counts.json"
	lockFile     = "history.lock"
)

func lockState(stateDir, name string) (*files.FileLock, error) {
	if err := files.PrivateFolder(stateDir); err != nil {
		return nil, err
	}
	path := filepath.Join(stateDir, name)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		lock, err := files.Lock(path)
		if err == nil || !errors.Is(err, files.ErrLocked) || time.Now().After(deadline) {
			return lock, err
		}
	}
}

// LoadSettings reads saved history settings from stateDir, falling back to fallback when absent.
func LoadSettings(stateDir string, fallback config.History) (config.History, error) {
	if stateDir == "" {
		return fallback, fallback.Check()
	}
	path := filepath.Join(stateDir, settingsFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fallback, fallback.Check()
	}
	if err != nil {
		return config.History{}, err
	}
	var saved config.History
	if err := json.Unmarshal(data, &saved); err != nil {
		return config.History{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := saved.Check(); err != nil {
		return config.History{}, err
	}
	return saved, nil
}

// SaveSettings persists history settings atomically in stateDir.
func SaveSettings(stateDir string, settings config.History) error {
	if err := settings.Check(); err != nil {
		return err
	}
	lock, err := lockState(stateDir, lockFile)
	if err != nil {
		return err
	}
	defer lock.Close()
	return files.WriteJSON(filepath.Join(stateDir, settingsFile), settings)
}
