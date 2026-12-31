package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func listKinds(out io.Writer, folder string) error {
	items, err := kind.List(folder)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "KIND\tSOURCE\tRESULT\tCODE REQUIRED\tTOOLS")
	for _, item := range items {
		if item.Err != nil {
			fmt.Fprintf(w, "%s\tinvalid\t%s\n", text.Line(item.Name), text.Line(item.Err.Error()))
			continue
		}
		origin := "file"
		if item.Builtin {
			origin = "built-in"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%t\t%s\n", item.Name, origin, item.Kind.Result, item.Kind.NeedsCode, strings.Join(item.Kind.Tools, ", "))
	}
	return w.Flush()
}

func list(out io.Writer, s watch.Snapshot, paths config.Paths, cfg *config.Config) error {
	now := time.Now()
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if s.Attention != nil && s.Attention.Problem {
		fmt.Fprintf(w, "Problem: %s\n", text.Line(s.Attention.Summary))
		if s.Attention.NextStep != "" {
			fmt.Fprintf(w, "Next: %s\n", text.Line(s.Attention.NextStep))
		}
	}
	roleLabel := "Hub"
	if s.Role == watch.Worker {
		roleLabel = "Worker"
	}
	stateWord := "stopped"
	if s.Running {
		stateWord = "running"
	}
	fmt.Fprintf(w, "%s %s.\n", roleLabel, stateWord)
	active := map[string]string{}
	onlineModels := map[string]bool{}
	onlineWorkers := map[string]bool{}
	if len(s.Machines) > 0 {
		fmt.Fprintln(w, "MACHINE\tMODEL\tSTATE\tJOBS")
		for _, m := range s.Machines {
			if m.State != "gone" && m.State != "inactive" && m.State != "problem" {
				onlineWorkers[m.Name] = true
				if m.Model != "" {
					onlineModels[m.Model] = true
				}
			}
			var names []string
			for _, j := range m.Jobs {
				active[j.Name] = m.Name
				names = append(names, j.Name)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", text.Line(m.Name), text.Line(m.Model), text.Line(string(m.State)), strings.Join(names, ", "))
		}
	} else if s.Role == watch.Hub {
		fmt.Fprintln(w, "No machines configured. Run sq invite to add a worker.")
	}
	if s.Role == watch.Worker {
		listWorkerOverview(w, s, now)
		return w.Flush()
	}

	var fallback config.History
	if cfg != nil && cfg.Hub != nil {
		fallback = cfg.Hub.History
	}
	settings, serr := history.LoadSettings(paths.State, fallback)
	if serr != nil {
		fmt.Fprintf(w, "\nHistory settings error: %s\n", text.Line(serr.Error()))
	}

	var nowJobs, nextJobs, doneJobs []queue.Job
	for _, j := range s.Jobs {
		if j.Phase != queue.Waiting {
			doneJobs = append(doneJobs, j)
		} else if active[j.Name] != "" || j.PausedBy != "" {
			nowJobs = append(nowJobs, j)
		} else {
			nextJobs = append(nextJobs, j)
		}
	}
	slices.SortStableFunc(doneJobs, func(a, b queue.Job) int {
		return cmp.Or(b.Ended.Compare(a.Ended), cmp.Compare(a.Name, b.Name))
	})

	fmt.Fprintln(w, "\nNow")
	if len(nowJobs) == 0 {
		fmt.Fprintln(w, `  No active work. Run sq review "TEXT" or sq ask "TEXT".`)
	} else {
		for _, j := range nowJobs {
			detail := "paused by " + text.Line(j.PausedBy)
			if worker := active[j.Name]; worker != "" {
				detail = "working on " + text.Line(worker)
			}
			fmt.Fprintf(w, "  %s\t%s\t%s\n", j.Name, text.Line(j.Kind), detail)
		}
	}

	fmt.Fprintln(w, "\nNext")
	if len(nextJobs) == 0 {
		fmt.Fprintln(w, `  Nothing queued. Run sq review "TEXT" or sq ask "TEXT".`)
	} else {
		for _, j := range nextJobs {
			detail := "waiting"
			if j.RetryStatus != "" {
				detail = text.Line(j.RetryStatus)
			} else if j.PinnedWorker != "" && !onlineWorkers[j.PinnedWorker] {
				detail = "waits for " + text.Line(j.PinnedWorker)
			} else if j.PinnedWorker != "" {
				detail = "on " + text.Line(j.PinnedWorker)
			} else if j.Wanted != "" && !onlineModels[j.Wanted] {
				detail = "waits for model " + text.Line(j.Wanted)
			} else if j.Wanted != "" {
				detail = "model " + text.Line(j.Wanted)
			}
			fmt.Fprintf(w, "  %s\t%s\t%s\n", j.Name, text.Line(j.Kind), detail)
		}
	}

	fmt.Fprintln(w, "\nDone")
	if len(doneJobs) == 0 {
		fmt.Fprintln(w, "  No finished work yet.")
	} else {
		for _, j := range doneJobs {
			var tags []string
			if j.Phase == queue.Failed {
				tags = append(tags, "failed: "+text.Line(j.Reason))
			} else {
				tags = append(tags, "done")
			}
			if !j.Seen {
				tags = append(tags, "new")
			}
			if serr == nil && queue.ClearsTomorrow(j, settings, now) {
				tags = append(tags, "clears tomorrow")
			}
			fmt.Fprintf(w, "  %s\t%s\t%s\n", j.Name, text.Line(j.Kind), strings.Join(tags, "  "))
		}
	}

	if len(s.Models) > 0 {
		fmt.Fprintln(w, "\nMODEL\tJOBS\tUNCHECKED\tREAL\tWRONG\tGOOD\tBAD")
		for _, n := range s.Models {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\n", text.Line(n.Model), n.Jobs, n.Unchecked, n.Real, n.Wrong, n.Good, n.Bad)
		}
	}
	return w.Flush()
}

func listWorkerOverview(w io.Writer, s watch.Snapshot, now time.Time) {
	fmt.Fprintln(w, "\nNow")
	if s.Local != nil && len(s.Local.Jobs) > 0 {
		for _, j := range s.Local.Jobs {
			fmt.Fprintf(w, "  %s\t%s\t%s\n", text.Line(j.Name), text.Line(s.Local.Model), max(time.Second, now.Sub(j.Since)).Truncate(time.Second))
		}
	} else {
		fmt.Fprintln(w, "  Idle.")
	}
	fmt.Fprintln(w, "\nNext")
	fmt.Fprintln(w, "  The hub decides")
	fmt.Fprintln(w, "\nDone")
	if s.Local == nil || len(s.Local.History) == 0 {
		fmt.Fprintln(w, "  No local history yet.")
		return
	}
	for _, h := range s.Local.History {
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", text.Line(h.Name), text.Line(h.Kind), text.Line(h.Model), text.Line(h.Outcome))
	}
}

func show(out io.Writer, j queue.Job, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(raw(out)).Encode(j)
	}
	var w strings.Builder
	added := j.Added.Local().Format("2006-01-02 15:04:05 MST")
	if j.Added.IsZero() {
		added = "-"
	}
	fmt.Fprintf(&w, "%s  %s  %s  %s\n", j.Name, j.Kind, j.Phase, added)
	if j.Wanted != "" {
		fmt.Fprintln(&w, "Requested model", text.Line(j.Wanted))
	}
	if j.Revision != "" {
		fmt.Fprintln(&w, "Revision", j.Revision)
	}
	if j.Reason != "" {
		fmt.Fprintln(&w, "Reason", text.Line(j.Reason))
	}
	if j.Diagnosis != "" && j.Diagnosis != j.Reason {
		fmt.Fprintln(&w, "Diagnosis", text.Line(j.Diagnosis))
	}
	if j.NextStep != "" {
		fmt.Fprintln(&w, "Next", text.Line(j.NextStep))
	}
	if j.RetryStatus != "" {
		fmt.Fprintln(&w, "Retry", text.Line(j.RetryStatus))
	}
	if len(j.Tries) > 0 {
		fmt.Fprintln(&w, "\nTries")
		for i, tr := range j.Tries {
			fmt.Fprintf(&w, "  %d. %s  worker=%s  model=%s  session=%d  steps=%d  %s\n",
				i+1, tr.Code, text.Line(tr.Worker), text.Line(tr.Model), tr.Session, tr.Steps, text.Line(tr.Detail))
		}
	}
	totalFindings := 0
	for _, s := range j.Sessions {
		totalFindings += len(s.Findings)
		fmt.Fprintf(&w, "\nSession %d  %s  %d steps  %d tokens  %.1f tokens/s\n", s.Number, text.Line(s.Model), s.Steps, s.Tokens, s.Speed)
		if s.Problem != "" {
			fmt.Fprintln(&w, text.Line(s.Problem))
		}
		if j.Phase == queue.Failed && len(s.Findings) > 0 {
			fmt.Fprintln(&w, "Findings (incomplete):")
		}
		for _, f := range s.Findings {
			fmt.Fprintf(&w, "\n%s  %s  %s:%d  %s  [%s] %s\n%s\nEvidence  %s\nSuggestion  %s\n", f.ID, f.Severity, text.Line(f.File), f.Line, text.Line(f.Title), f.Verdict, text.Line(f.Note), f.Details, f.Evidence, f.Suggestion)
		}
		for _, p := range s.Checked {
			fmt.Fprintf(&w, "Checked  %s  %s\n", text.Line(p.File), text.Line(p.Notes))
		}
		if s.Text != "" {
			fmt.Fprintf(&w, "\n[%s] %s\n%s\n", s.Verdict, text.Line(s.Note), s.Text)
		}
	}
	if j.Phase == queue.Failed && totalFindings == 0 {
		fmt.Fprintln(&w, "\nIncomplete — job failed (not a clean result).")
	}
	_, err := io.WriteString(out, w.String())
	return err
}
