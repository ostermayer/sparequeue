package worker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/sandbox"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/transport"
)

const (
	loadTimeout = 20 * time.Minute // a slow disk and a large model
	loadPoll    = 200 * time.Millisecond
	stopTimeout = 15 * time.Second
	tailBytes   = 8 << 10
)

// model is a running llama-server.
type model struct {
	spec      sandbox.Spec
	client    *http.Client
	key       string
	cancel    context.CancelFunc
	done      chan struct{} // closed when the process has ended
	log       tail
	guardDone chan struct{}
	limit     error
	groupErr  error // set before done closes
}

// prepare makes new folders. Nothing stays from an earlier start.
func prepare(spec sandbox.Spec) error {
	if err := clean(spec); err != nil {
		return err
	}
	return errors.Join(files.PrivateFolder(filepath.Dir(spec.Socket)), files.PrivateFolder(spec.Scratch))
}

func clean(spec sandbox.Spec) error {
	return errors.Join(files.RemoveTree(filepath.Dir(spec.Socket)), files.RemoveTree(spec.Scratch), os.RemoveAll(spec.Key))
}

// launch starts llama-server and waits until the model is loaded.
func (w *Worker) launch(ctx context.Context, spec sandbox.Spec) (*model, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := w.checkMemory(); err != nil {
		return nil, err
	}
	if err := prepare(spec); err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			_ = clean(spec)
		}
	}()
	m := &model{spec: spec, key: rand.Text(), done: make(chan struct{}), guardDone: make(chan struct{})}
	if err := files.Write(spec.Key, []byte(m.key)); err != nil {
		return nil, err
	}
	ctx, m.cancel = context.WithCancel(ctx)
	if err := checkWritten(sandbox.Writable(spec)); err != nil {
		m.cancel()
		return nil, err
	}
	if err := m.start(ctx, w.arguments(spec)); err != nil {
		m.cancel()
		return nil, err
	}
	started = true
	go m.guard(ctx)

	if err := m.waitUntilLoaded(ctx, filepath.Join(w.Paths.Run, "model.sock")); err != nil {
		if stopErr := m.stop(); stopErr != nil {
			return nil, errors.Join(err, stopErr)
		}
		if m.limit != nil {
			return nil, m.limit
		}
		return nil, err
	}
	return m, nil
}

func (m *model) start(ctx context.Context, arguments []string) error {
	command, err := sandbox.Command(ctx, m.spec, nil, m.spec.Server(), arguments...)
	if err != nil {
		return err
	}
	return m.startGroup(command)
}

func (m *model) waitUntilLoaded(ctx context.Context, private string) error {
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	ticks := time.NewTicker(loadPoll)
	defer ticks.Stop()
	for {
		select {
		case <-m.done:
			return m.failure()
		case <-ctx.Done():
			return fmt.Errorf("the model was not ready in time: %w", ctx.Err())
		case <-ticks.C:
		}
		if m.client == nil {
			socket, err := sandbox.PrivateSocket(m.spec, private)
			if err == nil {
				m.client = transport.Client(socket)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			continue
		}
		if status, err := m.status(ctx, http.MethodGet, "/health"); err == nil && status == http.StatusOK {
			return nil
		}
	}
}

// status makes a request without the key and returns only its HTTP status.
func (m *model) status(ctx context.Context, method, path string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := m.request(ctx, method, path, "", nil)
	if err != nil {
		return 0, err
	}
	response.Body.Close()
	return response.StatusCode, nil
}

func (m *model) request(ctx context.Context, method, path, key string, body io.Reader) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, "http://model"+path, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	return m.client.Do(request)
}

func (m *model) stop() error {
	m.cancel()
	<-m.done
	<-m.guardDone
	if m.client != nil {
		m.client.CloseIdleConnections()
	}
	_ = clean(m.spec)
	_ = os.Remove(filepath.Join(filepath.Dir(filepath.Dir(m.spec.Socket)), "model.sock"))
	return m.groupErr
}

// failure explains why the model ended. Keep the real last lines on one clean line
// so single-line surfaces (setup progress, sq model, nextStep) never lose the loader error.
func (m *model) failure() error {
	cleaned := strings.TrimSpace(text.Clean(m.log.String()))
	if cleaned == "" {
		return errors.New("llama-server ended by itself. It printed nothing.")
	}
	var lines []string
	for line := range strings.Lines(cleaned) {
		if s := strings.TrimSpace(line); s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) > 5 {
		lines = lines[len(lines)-5:]
	}
	summary := text.Cut(text.Line(strings.Join(lines, " | ")), 400)
	if summary == "" {
		return errors.New("llama-server ended by itself. It printed nothing.")
	}
	return fmt.Errorf("llama-server ended by itself. Its last lines: %s", summary)
}

// tail keeps only the end of the output, so that a model can't fill the disk with it.
type tail struct {
	mutex sync.Mutex
	data  []byte
}

func (t *tail) Write(data []byte) (int, error) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.data = append(t.data, data...)
	if extra := len(t.data) - tailBytes; extra > 0 {
		t.data = append([]byte{}, t.data[extra:]...)
	}
	return len(data), nil
}

func (t *tail) String() string {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return string(t.data)
}

// checkWritten finds a model that fills the disk, or hides what it writes.
func checkWritten(folder string) error {
	var fsInfo syscall.Statfs_t
	// On Linux only the private hard link remains after the initial bind.
	if err := syscall.Statfs(filepath.Dir(folder), &fsInfo); err != nil {
		return err
	}
	if uint64(fsInfo.Bavail)*uint64(fsInfo.Bsize) < 64<<20 {
		return errors.New("less than 64 MiB free in the model runtime folder")
	}
	var total int64
	entries := 0
	err := filepath.WalkDir(folder, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		entries++
		if entries > 4096 {
			return errors.New("too many files in the model folder")
		}
		info, err := entry.Info()
		if err == nil {
			total += info.Size()
			if total > sandbox.MaxWritten {
				return errors.New("the model wrote too much to the disk")
			}
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) { // a file can disappear during the walk
		return fmt.Errorf("the model locked its own folder: %w", err)
	}
	return nil
}

// This runs independently of health checks, loading and inference.
func (m *model) guard(ctx context.Context) {
	defer close(m.guardDone)
	tick := time.NewTicker(loadPoll)
	defer tick.Stop()
	for {
		if err := checkWritten(sandbox.Writable(m.spec)); err != nil {
			m.limit = err
			m.cancel()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-m.done:
			return
		case <-tick.C:
		}
	}
}
