package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

const modelCacheTime = 15 * time.Second

// modelCache keeps the last search for models. Status is asked several times
// a second, and a search can read thousands of folder entries.
type modelCache struct {
	mu   sync.Mutex
	key  string
	at   time.Time
	list []Model
}

func (m *modelCache) get(w config.Worker, stateDir string) []Model {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := modelCacheKey(w, stateDir)
	if key != m.key || time.Since(m.at) >= modelCacheTime {
		m.key, m.list = key, ModelsFor(w, stateDir)
		m.at = time.Now()
	}
	return slices.Clone(m.list)
}

// A new selection, a download, a removal or an added folder shows at once.
func modelCacheKey(w config.Worker, stateDir string) string {
	key := w.Model + "\x00" + w.ModelFolder
	for _, path := range []string{modelFolder(w), filepath.Join(stateDir, sourcesFileName)} {
		if info, err := os.Stat(path); err == nil {
			key += fmt.Sprintf("\x00%d", info.ModTime().UnixNano())
		}
	}
	return key
}
