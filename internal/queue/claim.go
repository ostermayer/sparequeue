package queue

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"os"

	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/tools"
)

// Claim is a job that this process works on. Its lock keeps everyone else away, and ends with the process.
type Claim struct {
	Name                    string
	Kind                    kind.Kind
	Brief                   string
	Wanted                  string // original or --model filter (never changed by automatic retry)
	PinnedWorker            string // user choice via --on WORKER
	Tree                    *tools.Tree
	Log                     *session.Log
	SessionNumber           int
	PriorSteps, PriorTokens int
	PriorFindings           []session.Finding
	RetryHint               string

	store *Store
	lock  *files.FileLock
	steps int // when the claim began
}

// ClaimNext claims the oldest waiting job for a model, or returns nil if there is none.
func (s *Store) ClaimNext(model string) (*Claim, error) {
	return s.ClaimNextFor(model, "", false)
}

// ClaimNextFor claims the oldest waiting job for workerName running model.
func (s *Store) ClaimNextFor(model, workerName string, modelPinned bool) (*Claim, error) {
	return s.ClaimNextWith(ClaimOptions{Worker: workerName, Model: model, ModelPinned: modelPinned})
}

// ClaimNextWith claims the oldest waiting job that matches opts (model, context, retry backoff, worker preference).
func (s *Store) ClaimNextWith(opts ClaimOptions) (*Claim, error) {
	jobs, err := s.List()
	if err != nil {
		return nil, err
	}
	now := s.now()
	for _, job := range jobs {
		if job.Phase != Waiting || (job.Wanted != "" && job.Wanted != opts.Model) {
			continue
		}
		if !job.NextRetryAt.IsZero() && now.Before(job.NextRetryAt) {
			continue
		}
		claim, err := s.tryClaim(job.Name, opts)
		if claim != nil || err != nil {
			return claim, err
		}
	}
	return nil, nil
}

func (s *Store) tryClaim(name string, opts ClaimOptions) (*Claim, error) {
	lock, err := s.lock(name)
	if err != nil { // Another slot has the job or it was removed.
		return nil, nil
	}
	claim, err := s.claim(name, opts)
	if claim != nil {
		claim.lock = lock
		return claim, nil
	}
	defer lock.Close()
	if err != nil {
		err = s.setProgress(name, progress{Phase: Failed, Reason: err.Error(), Ended: s.now().UTC(), EndedBytes: s.dirBytes(s.path(name))})
	}
	return nil, err
}

// claim returns nil without an error if the job needs no more work.
func (s *Store) claim(name string, opts ClaimOptions) (*Claim, error) {
	state, err := s.progress(name) // again, because it could change before we had the lock
	if err != nil || state.Phase != Waiting {
		return nil, err
	}
	if limit := s.Limits.Attempts; limit > 0 && state.TotalFailures > limit {
		_, err := s.fail(name, state, Outcome{MaxRetries: limit}, s.now().UTC())
		return nil, err
	}
	if !state.NextRetryAt.IsZero() && s.now().Before(state.NextRetryAt) {
		return nil, nil
	}
	var fixed record
	if err := readJSON(s.path(name, "job.json"), &fixed); err != nil {
		return nil, err
	}
	wanted := cmp.Or(state.ForceModel, fixed.Model)
	preferred := state.PreferWorker
	allowed := state.mayClaim(name, wanted, opts)
	if preferred != state.PreferWorker {
		if err := s.setProgress(name, state); err != nil {
			return nil, err
		}
	}
	if !allowed {
		return nil, nil
	}
	return s.openClaim(name, wanted, fixed, state, opts)
}

func (s *Store) openClaim(name, wanted string, fixed record, state progress, opts ClaimOptions) (*Claim, error) {
	if err := fixed.Kind.Check(); err != nil {
		return nil, fmt.Errorf("the kind of this job: %w", err)
	}
	brief, err := os.ReadFile(s.path(name, "brief.md"))
	if err != nil {
		return nil, err
	}
	claim := &Claim{Name: name, Kind: fixed.Kind, Brief: string(brief), Wanted: wanted, PinnedWorker: state.PinnedWorker, RetryHint: state.RetryHint, store: s}
	if err := claim.openSession(opts.Model, opts.Worker, opts.ModelPinned, state); err != nil || claim.Log == nil {
		return nil, err
	}
	claim.steps = claim.Log.State().Steps
	if fixed.Revision != "" {
		if claim.Tree, err = tools.Open(s.path(name, "tree")); err != nil {
			claim.Log.Close()
			return nil, err
		}
	}
	return claim, nil
}

func (s *Store) activeSessions(name string, old int) ([]Session, int, error) {
	numbers, err := s.sessionNumbers(name)
	if err != nil {
		return nil, 0, err
	}
	var active []Session
	next := 1
	for _, number := range numbers {
		next = number + 1
		if number <= old {
			continue
		}
		path := s.sessionPath(name, number)
		one, err := s.cache.read(path, number)
		if errors.Is(err, session.ErrEmpty) {
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		active = append(active, one)
	}
	return active, next, nil
}

// A repeat ends only the offending session. Its work still counts against the shared budget.
func (c *Claim) openSession(model, workerName string, modelPinned bool, state progress) error {
	s := c.store
	active, next, err := s.activeSessions(c.Name, state.Old)
	if err != nil {
		return err
	}
	resume := 0
	for _, one := range active {
		if one.completesRun() {
			c.sumPrior(active, one.Number)
			return s.recoverEnd(c.Name, one.Number, state.Old, c.PriorTokens)
		}
		if !one.Ended && one.Model == model && (one.Worker == "" || one.Worker == workerName || modelPinned) {
			resume = one.Number
		}
	}
	c.sumPrior(active, resume)
	if resume > 0 {
		c.SessionNumber = resume
		c.Log, err = session.Resume(s.sessionPath(c.Name, resume))
	} else {
		c.SessionNumber = next
		c.Log, err = session.CreatePending(s.sessionPath(c.Name, next), model, workerName)
	}
	return err
}

func (one Session) completesRun() bool {
	return !one.repeated && (one.Ended || one.Text != "" || len(one.Checked) > 0)
}

func (c *Claim) sumPrior(active []Session, resume int) {
	for _, one := range active {
		if one.Number == resume {
			continue
		}
		c.PriorSteps += one.Steps
		c.PriorTokens += min(one.Tokens, math.MaxInt-c.PriorTokens)
		for _, f := range one.Findings {
			c.PriorFindings = append(c.PriorFindings, f.Finding)
		}
	}
}

// A crash between finish, End and state.json needs no new model request,
// but still enforces the same token/repeat budget checks as work.step.
func (s *Store) recoverEnd(name string, number, old, priorTokens int) error {
	log, err := session.Resume(s.sessionPath(name, number))
	if err != nil {
		return err
	}
	defer log.Close()
	if log.State().End == nil {
		if log.State().Finish == nil {
			return errors.New("missing finish")
		}
		limits := s.effectiveLimits()
		reason := ""
		if log.State().Tokens > limits.Tokens-priorTokens {
			reason = fmt.Sprintf("the model exceeded the limit of %d tokens", limits.Tokens)
		} else if log.State().Repeats > limits.Repeats {
			reason = fmt.Sprintf("the model made the same tool call more than %d times", limits.Repeats)
		}
		if err := log.Append(session.Event{End: &session.End{Reason: reason}}); err != nil {
			return err
		}
	}
	return s.settle(name, log.State(), old)
}

func (s *Store) settle(name string, ended *session.State, old int) error {
	cur, _ := s.progress(name)
	return s.settleWithTries(name, ended, old, cur.Tries, "", "")
}

func (s *Store) settleWithTries(name string, ended *session.State, old int, tries []Try, diagnosis, nextStep string) error {
	phase := Done
	if ended.End.Reason != "" {
		phase = Failed
	}
	if phase == Done && ended.Finish != nil && ended.Finish.Text != "" {
		if err := files.Write(s.path(name, "result.txt"), []byte(ended.Finish.Text+"\n")); err != nil {
			return err
		}
	}
	_ = os.Remove(s.path(name, "seen"))
	chosen, err := s.progress(name)
	if err != nil {
		return err
	}
	return s.setProgress(name, progress{
		// The user's choice of machine and model holds for a later retry.
		PinnedWorker: chosen.PinnedWorker, ForceModel: chosen.ForceModel,
		Phase:      phase,
		Reason:     ended.End.Reason,
		Diagnosis:  diagnosis,
		NextStep:   nextStep,
		Tries:      tries,
		Ended:      s.now().UTC(),
		EndedBytes: s.dirBytes(s.path(name)),
		Old:        old,
	})
}

// Close releases the job.
func (c *Claim) Close() error {
	err := c.Log.Close()
	if c.Tree != nil {
		err = errors.Join(err, c.Tree.Close())
	}
	return errors.Join(err, c.lock.Close())
}
