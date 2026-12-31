package ui

import (
	"context"
	"errors"
	"fmt"

	"github.com/ostermayer/sparequeue/internal/queue"
)

func (s *State) handleJob(ctx context.Context, key Key, source Source) (bool, bool) {
	if key == KeyEsc {
		s.View = ViewMain
		s.Scroll = 0
		s.Notice = ""
		return false, false
	}
	job, ok := s.currentJob()
	if !ok {
		return false, false
	}
	findings := allFindings(job)
	textSess := lastTextSession(job)
	maxOff := s.maxJobScroll(job, findings, textSess)
	switch key {
	case KeyUp:
		if len(findings) > 0 && textSess == nil {
			s.SelectedFinding = clamp(s.SelectedFinding-1, 0, len(findings)-1)
			s.Scroll = 0
		} else {
			s.Scroll = clamp(s.Scroll-1, 0, maxOff)
		}
		s.Notice = ""
	case KeyDown:
		if len(findings) > 0 && textSess == nil {
			s.SelectedFinding = clamp(s.SelectedFinding+1, 0, len(findings)-1)
			s.Scroll = 0
		} else {
			s.Scroll = clamp(s.Scroll+1, 0, maxOff)
		}
		s.Notice = ""
	case KeyPageUp:
		s.Scroll = clamp(s.Scroll-8, 0, maxOff)
	case KeyPageDown:
		s.Scroll = clamp(s.Scroll+8, 0, maxOff)
	case KeyReal, KeyWrong:
		return false, s.markFinding(job, findings, key, source)
	case KeyGood, KeyBad:
		return false, s.markText(job, textSess, key, source)
	case KeyTryAgain:
		if job.Phase == queue.Failed {
			return false, s.retryFailedJob(ctx, job, source, false)
		}
	case KeyAlwaysPause:
		if job.Phase == queue.Failed {
			return false, s.retryFailedJob(ctx, job, source, true)
		}
	case KeyModel:
		if job.Phase == queue.Waiting {
			return false, s.cycleWaitingJobMachine(ctx, job, source)
		}
	}
	return false, false
}

func (s *State) cycleWaitingJobMachine(ctx context.Context, job queue.Job, source Source) bool {
	pc, ok := source.(JobPinController)
	if !ok {
		s.Notice = "Choosing a machine is not supported here."
		return false
	}
	choices := []string{""}
	for _, m := range s.Snapshot.Machines {
		choices = append(choices, m.Name)
	}
	next := ""
	for i, name := range choices {
		if name == job.PinnedWorker {
			next = choices[(i+1)%len(choices)]
			break
		}
	}
	if err := pc.SetJobWorker(ctx, job.Name, next); err != nil {
		s.Notice = "Set machine failed: " + err.Error()
		return false
	}
	for i := range s.Snapshot.Jobs {
		if s.Snapshot.Jobs[i].Name == job.Name {
			s.Snapshot.Jobs[i].PinnedWorker = next
		}
	}
	if next == "" {
		s.Notice = "Machine set to Any."
	} else {
		s.Notice = "Machine set to " + next + "."
	}
	return true
}

func (s *State) retryFailedJob(ctx context.Context, job queue.Job, source Source, otherMachine bool) bool {
	rc, ok := source.(RetryController)
	if !ok {
		s.Notice = "Retry is not supported here."
		return false
	}
	opts := queue.RetryOptions{}
	if otherMachine {
		for i := len(job.Tries) - 1; i >= 0; i-- {
			if job.Tries[i].Worker != "" {
				opts.ExcludeWorker = job.Tries[i].Worker
				break
			}
		}
	}
	if err := rc.RetryJob(ctx, job.Name, opts); err != nil {
		s.Notice = "Retry failed: " + err.Error()
		return false
	}
	s.View = ViewMain
	if otherMachine {
		s.Notice = fmt.Sprintf("Queued %s to try on another machine.", job.Name)
	} else {
		s.Notice = fmt.Sprintf("Queued %s to try again.", job.Name)
	}
	return true
}

func (s *State) markFinding(job queue.Job, findings []findingEntry, key Key, source Source) bool {
	if len(findings) == 0 {
		if lastTextSession(job) != nil {
			s.Notice = "Use g (good) or b (bad) for text results."
		} else {
			s.Notice = "No finding to mark."
		}
		return false
	}
	idx := clamp(s.SelectedFinding, 0, len(findings)-1)
	verdict := queue.Real
	if key == KeyWrong {
		verdict = queue.Wrong
	}
	id := findings[idx].finding.ID
	if err := source.Mark(job.Name, id, verdict); err != nil {
		s.Notice = "Mark failed: " + err.Error()
		return false
	}
	s.Notice = fmt.Sprintf("Marked %s %s.", id, verdict)
	return true
}

func (s *State) markText(job queue.Job, sess *queue.Session, key Key, source Source) bool {
	if sess == nil {
		if len(allFindings(job)) > 0 {
			s.Notice = "Use r (real) or w (wrong) for findings."
		} else {
			s.Notice = "No text result to mark."
		}
		return false
	}
	verdict := queue.Good
	if key == KeyBad {
		verdict = queue.Bad
	}
	var err error
	if marker, ok := source.(TextSessionMarker); ok {
		err = marker.MarkTextSession(job.Name, sess.Number, verdict)
	} else {
		err = source.MarkText(job.Name, verdict)
	}
	if err != nil {
		s.Notice = "Mark failed: " + err.Error()
		return errors.Is(err, ErrStaleText)
	}
	s.Notice = fmt.Sprintf("Marked session %d text %s.", sess.Number, verdict)
	return true
}

func (s *State) currentJob() (queue.Job, bool) {
	for _, job := range s.Snapshot.Jobs {
		if job.Name == s.OpenedJob {
			return job, true
		}
	}
	return queue.Job{}, false
}
