// Package worker runs one model in the sandbox and offers it to the hub, until it is stopped.
package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/sandbox"
	"github.com/ostermayer/sparequeue/internal/transport"
)

// Worker is the configured model on this computer.
type Worker struct {
	Config        config.Worker
	Paths         config.Paths
	Home          string
	Out           io.Writer
	ReadPower     func(context.Context, bool) Supply
	PowerSettings func() config.Power
}

// ControlSocket is where a running worker answers `status` and `stop`.
func ControlSocket(paths config.Paths) string { return filepath.Join(paths.Run, "worker.sock") }

// HubSocket is where the hub finds a worker.
func HubSocket(paths config.Paths, name string) string {
	return filepath.Join(paths.Run, "workers", name+".sock")
}

// ModelName is the file name of the model without its ending. A session belongs to this name.
func ModelName(path string) string {
	if path == "" {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(path), ".gguf")
}

func (w *Worker) spec() (sandbox.Spec, error) {
	run, err := filepath.EvalSymlinks(w.Paths.Run)
	if err != nil {
		return sandbox.Spec{}, err
	}
	llamaDir, found := resolveLlamaDir(w.Config, w.Paths.State)
	return sandbox.Spec{
		Llama: llamaDir, LlamaSingleFiles: found, Model: w.Config.Model, Extra: w.Config.ExtraReadOnly,
		Key:     filepath.Join(run, "model-key"),
		Socket:  filepath.Join(run, "model", "llama.sock"),
		Scratch: filepath.Join(run, "model-scratch"),
	}.Resolve()
}

// arguments for llama-server. Ours come last, because the last one counts.
func (w *Worker) arguments(spec sandbox.Spec) []string {
	c := w.Config
	arguments := append([]string{}, c.Arguments...)
	if c.SleepMinutes > 0 {
		arguments = append(arguments, "--sleep-idle-seconds", strconv.Itoa(c.SleepMinutes*60))
	}
	return append(arguments, "--jinja", "-m", spec.Model, "-np", strconv.Itoa(c.Slots), "-c", strconv.Itoa(c.Slots*c.Context),
		"--host", spec.Socket, "--api-key-file", spec.Key)
}

func (w *Worker) say(format string, values ...any) { fmt.Fprintf(w.Out, format+"\n", values...) }

// begin takes the lock of the worker and makes its folders.
func (w *Worker) begin() (func(), sandbox.Spec, error) {
	unlock, err := w.lock()
	if err != nil {
		return nil, sandbox.Spec{}, err
	}
	spec, err := w.spec()
	if err != nil {
		unlock()
		return nil, spec, err
	}
	return unlock, spec, nil
}

func (w *Worker) lock() (func(), error) {
	if w.Config.Model != "" && !llm.ValidModel(ModelName(w.Config.Model)) {
		return nil, errors.New("invalid model file name")
	}
	for _, folder := range []string{w.Paths.State, w.Paths.Run} {
		if err := files.PrivateFolder(folder); err != nil {
			return nil, err
		}
	}
	lock, err := files.Lock(filepath.Join(w.Paths.Run, "worker.lock"))
	if errors.Is(err, files.ErrLocked) {
		return nil, errors.New("a worker already runs here. First: sq stop")
	} else if err != nil {
		return nil, err
	}
	return func() { lock.Close() }, nil
}

func (w *Worker) proofPath() string { return filepath.Join(w.Paths.State, "tested") }

// link offers the model to the hub until the connection ends.
func (w *Worker) link(ctx context.Context, proxy *proxy, joined bool) error {
	accepted := func() {
		proxy.offline.Store(false)
		proxy.accepted.Store(true)
		w.say("Ready. The hub can use this worker until: sq stop")
	}
	if joined {
		return pool.OfferOverTLS(ctx, w.Paths.State, onFirstRequest(proxy, accepted))
	}
	if w.Config.PoolOnly {
		return errors.New("join a pool first")
	}
	if w.Config.Hub != "" {
		w.say("Connecting to %s. A hardware key may need your touch.", w.Config.Hub)
		return transport.OfferOverSSH(ctx, w.Config.Hub, w.Config.Name, onFirstRequest(proxy, accepted), w.Out)
	}
	socket := HubSocket(w.Paths, w.Config.Name)
	lock, err := transport.LockSocket(socket)
	if err != nil {
		return err
	}
	defer lock.Close()
	listener, err := transport.Listen(socket)
	if err != nil {
		return err
	}
	accepted()
	return transport.Serve(ctx, listener, proxy)
}

func (w *Worker) checkMemory() error {
	free, err := freeMemoryGiB()
	if err != nil {
		return err
	}
	if free < w.Config.MinFreeMemoryGiB {
		return fmt.Errorf("only %d GiB of memory are free, but min_free_memory_gib is %d", free, w.Config.MinFreeMemoryGiB)
	}
	return nil
}
