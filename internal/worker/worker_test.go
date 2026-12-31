package worker

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/sandbox"
	"github.com/ostermayer/sparequeue/internal/transport"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "probe" {
		os.Exit(sandbox.Probe(os.Args[2:]))
	}
	os.Exit(m.Run())
}

type output struct {
	mutex sync.Mutex
	bytes.Buffer
}

func (o *output) Write(data []byte) (int, error) {
	o.mutex.Lock()
	defer o.mutex.Unlock()
	return o.Buffer.Write(data)
}

func (o *output) text() string {
	o.mutex.Lock()
	defer o.mutex.Unlock()
	return o.Buffer.String()
}

// testWorker runs the fake llama-server in the real sandbox.
func testWorker(t *testing.T, arguments ...string) (*Worker, *output) {
	t.Helper()
	program := "bwrap"
	if runtime.GOOS == "darwin" {
		program = "/usr/bin/sandbox-exec"
	}
	if _, err := exec.LookPath(program); err != nil {
		if os.Getenv("SPAREQUEUE_NEED_SANDBOX") != "" {
			t.Fatal(err)
		}
		t.Skip("needs ", program)
	}
	base, err := os.MkdirTemp("", "w")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if base, err = filepath.EvalSymlinks(base); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"home", "llama"} {
		_ = os.Mkdir(filepath.Join(base, folder), 0o700)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(base, "llama", "llama-server"), "../fake/llama-server")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	model := filepath.Join(base, "fake-7b.gguf")
	_ = os.WriteFile(model, []byte("x"), 0o600)
	out := &output{}
	return &Worker{
		Config: config.Worker{Name: "worker-1", LlamaFolder: filepath.Join(base, "llama"), Model: model, Context: 100, Slots: 1, Arguments: arguments},
		Paths:  config.Paths{State: filepath.Join(base, "state"), Run: filepath.Join(base, "run")},
		Home:   filepath.Join(base, "home"), Out: out,
	}, out
}

func TestAutomaticTestBeforeOffer(t *testing.T) {
	worker, out := testWorker(t)
	ended := make(chan error, 1)
	go func() { ended <- worker.Start(t.Context()) }()
	client := &llm.Client{HTTP: transport.Client(HubSocket(worker.Paths, "worker-1")), MaxAnswer: 1000, Idle: time.Minute}
	waitFor(t, func() bool {
		status, err := client.Status(t.Context())
		return err == nil && status == llm.Status{Model: "fake-7b", State: llm.Available, Context: worker.Config.Context}
	})
	if !strings.Contains(out.text(), "the model calls a tool") || strings.Contains(out.text(), "WRONG") {
		t.Error(out.text())
	}
	if _, err := os.Stat(filepath.Join(worker.Paths.Run, "model-key")); !errors.Is(err, os.ErrNotExist) {
		t.Error("available worker held model")
	}
	if answer, err := client.Answer(t.Context(), nil, nil); err != nil || len(answer.Message.ToolCalls) != 1 {
		t.Errorf("%+v, %v", answer, err)
	}
	if response, err := client.HTTP.Get("http://worker/props"); err != nil || response.StatusCode != 404 {
		t.Errorf("the hub reaches more than it needs: %v, %v", response, err)
	}
	if err := worker.Test(t.Context()); err == nil {
		t.Error("a test ran beside the worker")
	}
	if status, err := AskStatus(t.Context(), worker.Paths); err != nil || !status.Hub || status.State != llm.Available {
		t.Errorf("%+v, %v", status, err)
	}
	if err := AskStop(t.Context(), worker.Paths); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Errorf("after a stop: %v", err)
	}
	if _, err := os.Stat(filepath.Join(worker.Paths.Run, "model-key")); err == nil {
		t.Error("the key is still there")
	}
	worker.Config.Context = 200
	spec, err := worker.spec()
	if err != nil {
		t.Fatal(err)
	}
	fp, err := sandbox.Fingerprint(spec, worker.arguments(spec))
	if err != nil || !errors.Is(sandbox.CheckProof(worker.proofPath(), fp), sandbox.ErrNotTested) {
		t.Error("old proof accepted for changed model")
	}
}

func waitFor(t *testing.T, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); {
		if ready() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("it did not become ready")
}

func TestACrashShowsTheLastLinesWithoutEscapes(t *testing.T) {
	worker, _ := testWorker(t, "-fake-crash")
	err := worker.Test(t.Context())
	if err == nil || !strings.Contains(err.Error(), "no such [31mmodel") {
		t.Errorf("got %q", err)
	}
}

func TestTooLittleMemoryStopsTheStart(t *testing.T) {
	worker, _ := testWorker(t)
	worker.Config.MinFreeMemoryGiB = 1 << 29
	if err := worker.Test(t.Context()); err == nil || !strings.Contains(err.Error(), "of memory are free") {
		t.Errorf("got %v", err)
	}
}

func TestAModelThatHidesFilesIsFound(t *testing.T) {
	folder := t.TempDir()
	if err := checkWritten(folder); err != nil {
		t.Error(err)
	}
	locked := filepath.Join(folder, "locked")
	_ = os.Mkdir(locked, 0)
	if err := checkWritten(folder); err == nil {
		t.Error("a locked folder was not found")
	}
	_ = os.Remove(locked)
	_ = os.WriteFile(filepath.Join(folder, "large"), nil, 0o600)
	_ = os.Truncate(filepath.Join(folder, "large"), sandbox.MaxWritten+1)
	if err := checkWritten(folder); err == nil {
		t.Error("a large file was not found")
	}
}
