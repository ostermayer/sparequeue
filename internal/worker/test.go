package worker

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/sandbox"
	"github.com/ostermayer/sparequeue/internal/setup"
)

const (
	testTimeout = 10 * time.Minute
	testAnswer  = 1 << 20
)

// ErrNoToolCall reports that a model answered during the sandbox test without making the requested tool call.
var ErrNoToolCall = errors.New("the model did not call ls with the requested arguments")

// Test proves the sandbox and then the model. Only a full pass lets Start run.
func (w *Worker) Test(ctx context.Context) error {
	if w.Config.Model == "" {
		return errors.New("Select a model with sq model first.")
	}
	unlock, spec, err := w.begin()
	if err != nil {
		return err
	}
	defer unlock()
	return w.testWithSpec(ctx, spec, nil)
}

// testUnlocked runs the sandbox and model check from inside the worker control
// process, which already holds worker.lock and has no running model server.
func (w *Worker) testUnlocked(ctx context.Context, progress func(string)) error {
	if w.Config.Model == "" {
		return errors.New("Select a model with sq model first.")
	}
	if !llm.ValidModel(ModelName(w.Config.Model)) {
		return errors.New("invalid model file name")
	}
	for _, folder := range []string{w.Paths.State, w.Paths.Run} {
		if err := files.PrivateFolder(folder); err != nil {
			return err
		}
	}
	spec, err := w.spec()
	if err != nil {
		return err
	}
	return w.testWithSpec(ctx, spec, progress)
}

func (w *Worker) testWithSpec(ctx context.Context, spec sandbox.Spec, progress func(string)) error {
	if w.ReadPower == nil {
		w.ReadPower = supply
	}
	if err := w.Config.Power.Complete(); err != nil {
		return err
	}
	p := policy{PowerState: PowerState{Settings: w.Config.Power}, mainsOnly: w.Config.MainsPowerOnly}
	p.start(time.Now(), w.ReadPower(ctx, false), false)
	if reason := p.reason(); reason != "" {
		return fmt.Errorf("paused: %s", reason)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		ticks := time.NewTicker(time.Second)
		defer ticks.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticks.C:
				if w.PowerSettings != nil {
					p.applySettings(now, w.PowerSettings(), false)
				}
				p.sample(now, w.ReadPower(ctx, p.HasBattery), false)
				if p.reason() != "" {
					cancel()
					return
				}
			}
		}
	}()
	keepAwake(ctx)
	return w.verify(ctx, spec, true, progress)
}

func (w *Worker) verify(ctx context.Context, spec sandbox.Spec, force bool, progress func(string)) error {
	first, err := sandbox.FingerprintContext(ctx, spec, w.arguments(spec))
	if err != nil {
		return err
	}
	if !force && sandbox.CheckProof(w.proofPath(), first) == nil {
		return nil
	}
	if progress != nil {
		progress("Testing sandbox")
	}
	if err := sandbox.SaveProof(w.proofPath(), ""); err != nil {
		return err
	}
	if err := w.checkMemory(); err != nil {
		return err
	}
	if err := prepare(spec); err != nil {
		return err
	}
	defer clean(spec)
	if err := files.Write(spec.Key, []byte(rand.Text())); err != nil {
		return err
	}
	places := sandbox.Places{Spec: spec, Home: w.Home, State: w.Paths.State, Run: w.Paths.Run}
	if err := sandbox.Test(ctx, places, w.check); err != nil {
		return err
	}
	if progress != nil {
		progress("Loading model")
	}
	if err := w.testModel(ctx, spec, progress); err != nil {
		return errors.Join(err, w.noteServer(ctx, spec, err))
	}
	if progress != nil {
		progress("Checking tested files")
	}
	fingerprint, err := sandbox.FingerprintContext(ctx, spec, w.arguments(spec))
	if err != nil {
		return err
	}
	if fingerprint != first {
		return errors.New("the tested files changed during the test. Run worker test again")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := sandbox.SaveProof(w.proofPath(), fingerprint); err != nil {
		return err
	}
	w.say("PASS. Next: sq start")
	return w.noteServer(ctx, spec, nil)
}

// noteServer remembers whether a found server works, so that setup offers our own build only when needed.
// A cancelled test or a model without tool calls says nothing about the server.
func (w *Worker) noteServer(ctx context.Context, spec sandbox.Spec, result error) error {
	if !spec.LlamaSingleFiles || ctx.Err() != nil || errors.Is(result, ErrNoToolCall) {
		return nil
	}
	return setup.NoteServerTest(w.Paths.State, spec.Llama, result == nil)
}

func (w *Worker) check(check sandbox.Check) {
	word := "ok   "
	if !check.Passed {
		word = "WRONG"
	}
	w.say("%s %s", word, check.What)
}

func (w *Worker) passed(what string) { w.check(sandbox.Check{Passed: true, What: what}) }

func (w *Worker) testModel(ctx context.Context, spec sandbox.Spec, progress func(string)) (err error) {
	w.say("Loading %s", ModelName(spec.Model))
	model, err := w.launch(ctx, spec)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, model.stop()) }()
	w.passed("the model starts in the sandbox")
	if progress != nil {
		progress("Checking API key")
	}
	if err := model.refusesWithoutKey(ctx); err != nil {
		return err
	}
	w.passed("requests without the API key are refused")
	if progress != nil {
		progress("Testing tool call")
	}
	if err := model.callsATool(ctx); err != nil {
		return err
	}
	w.passed("the model calls a tool")
	return nil
}

func (m *model) refusesWithoutKey(ctx context.Context) error {
	for path, method := range map[string]string{"/props": http.MethodGet, "/v1/chat/completions": http.MethodPost} {
		status, err := m.status(ctx, method, path)
		if err != nil {
			return err
		}
		if status != http.StatusUnauthorized {
			return fmt.Errorf("%s without the API key gave the status %d, not 401", path, status)
		}
	}
	return nil
}

func (m *model) callsATool(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	client := llm.Client{HTTP: &http.Client{Transport: withKey{m}}, MaxAnswer: testAnswer, Idle: testTimeout}
	question := []llm.Message{{Role: llm.User, Content: "List the files of the top folder. Call ls once with an empty object {}."}}
	answer, err := client.Answer(ctx, question, []llm.Tool{llm.NewTool("ls", "List a folder", `{"type":"object","properties":{}}`)})
	if err != nil {
		return fmt.Errorf("the model does not answer: %w", err)
	}
	if len(answer.Message.ToolCalls) != 1 || answer.Message.ToolCalls[0].Function.Name != "ls" || answer.Message.ToolCalls[0].Function.Arguments != "{}" {
		return ErrNoToolCall
	}
	return nil
}

type withKey struct{ *model }

func (w withKey) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+w.key)
	return w.client.Transport.RoundTrip(request)
}
