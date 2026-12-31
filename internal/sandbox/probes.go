package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ostermayer/sparequeue/internal/text"
)

// Check is the result of one probe for the user.
type Check struct {
	Passed bool
	What   string
}

// Test runs all probes. Each forbidden thing must work outside the sandbox. Else the probe itself could be broken,
// and its failure inside would prove nothing.
func Test(ctx context.Context, places Places, report func(Check)) error {
	own, err := os.Executable()
	if err != nil {
		return err
	}
	if own, err = filepath.EvalSymlinks(own); err != nil {
		return err
	}
	stop, err := places.prepare()
	defer stop()
	if err != nil {
		return err
	}
	tester := tester{ctx: ctx, spec: places.Spec, own: own, report: report}
	for _, probe := range places.allowed() {
		tester.mustWork(probe)
		if probe.action == "nothing" && tester.failures > 0 {
			return errors.New("the sandbox could not start the test program")
		}
	}
	for _, probe := range append(places.forbidden(), systemProbes(&places, own)...) {
		tester.mustBeBlocked(probe)
	}
	if places.tcp6 == "" {
		report(Check{true, "IPv6: this computer has none"})
	}
	if tester.failures > 0 {
		return fmt.Errorf("%d checks of the sandbox failed", tester.failures)
	}
	return ctx.Err()
}

type tester struct {
	ctx      context.Context
	spec     Spec
	own      string
	report   func(Check)
	failures int
}

func (t *tester) add(passed bool, what string) {
	if !passed {
		t.failures++
	}
	t.report(Check{passed, what})
}

func (t *tester) mustWork(p probe) {
	if !t.baseline(p) {
		return
	}
	code, output := t.inside(p)
	if code == exitWorked {
		t.add(true, p.what)
		return
	}
	if p.action == "nothing" {
		output = namespaceFailure(output)
	}
	t.add(false, fmt.Sprintf("%s: failed (%d) %s", p.what, code, output))
}

// A failed control is inconclusive even for an operation we intend to allow.
func (t *tester) baseline(p probe) bool {
	outside, output := t.run(exec.CommandContext(t.ctx, t.own, "probe", p.action, p.target))
	if outside == exitBlocked && p.action == "nest" {
		outside, output = t.namespaceControl()
	}
	if outside != exitWorked {
		if p.action == "nest" {
			output = namespaceFailure("the outside user namespace check failed. " + output)
		}
		t.add(false, fmt.Sprintf("%s: does not work outside the sandbox (%d), so this proves nothing. %s", p.what, outside, output))
		return false
	}
	undo(p)
	return true
}

func (t *tester) mustBeBlocked(p probe) {
	if !t.baseline(p) {
		return
	}
	inside, output := t.inside(p)
	if inside == exitWorked {
		undo(p)
	}
	switch {
	case inside == exitWorked:
		t.add(false, p.what+": ALLOWED in the sandbox")
	case inside != exitBlocked:
		t.add(false, fmt.Sprintf("%s: failed for another reason (%d) %s", p.what, inside, output))
	default:
		t.add(true, p.what+": blocked")
	}
}

func (t *tester) inside(p probe) (int, string) {
	command, err := Command(t.ctx, t.spec, []string{t.own}, t.own, "probe", p.action, p.target)
	if err != nil {
		return exitOther, err.Error()
	}
	return t.run(command)
}

func (t *tester) run(command *exec.Cmd) (int, string) {
	command.WaitDelay = probeTimeout
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return exitOther, err.Error()
	}
	return command.ProcessState.ExitCode(), text.Cut(text.Line(strings.TrimSpace(string(output))), 300)
}

// undo removes what a probe left, so that the next run finds the same state.
func undo(p probe) {
	switch p.action {
	case "write", "replace":
		_ = os.Remove(p.target)
	case "rmdir":
		_ = os.Mkdir(p.target, 0o700)
	}
}
