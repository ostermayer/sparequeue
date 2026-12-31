package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/tools"
)

// This file is the result "findings": `report_finding` saves each one at once, and `finish` only ends the job.

const (
	reportName  = "report_finding"
	maxFindings = 200
	maxPlaces   = 200
	maxTitle    = 300
	maxField    = 20_000
)

var (
	reportTool = llm.NewTool(reportName, "Save one finding. Call it once for each finding, as soon as you are sure.", `{"type":"object","properties":{
		"severity":{"type":"string","enum":["high","medium","low"]},
		"title":{"type":"string","description":"One short line"},
		"file":{"type":"string","description":"Path in the repository"},
		"line":{"type":"integer","description":"Line number in the file, from 1"},
		"details":{"type":"string","description":"What is wrong, when it happens and what follows"},
		"evidence":{"type":"string","description":"The code that shows it"},
		"suggestion":{"type":"string","description":"How to improve it"}},
		"required":["severity","title","file","line","details","evidence","suggestion"]}`)
	finishFindingsTool = llm.NewTool(finishName, "End the job. Call it once, after the last finding.", `{"type":"object","properties":{
		"checked":{"type":"array","minItems":1,"description":"The files you checked, also those without a finding","items":{"type":"object","properties":{
			"file":{"type":"string"},
			"notes":{"type":"string","description":"What you checked there"}},"required":["file","notes"]}}},
		"required":["checked"]}`)
)

func (w *Work) report(ctx context.Context, raw string) (session.Result, error) {
	var finding session.Finding
	if err := json.Unmarshal([]byte(raw), &finding); err != nil {
		return session.Result{}, fmt.Errorf("wrong arguments, so nothing was saved: %w", err)
	}
	finding.Title = text.Cut(text.Line(finding.Title), maxTitle)
	for _, field := range []*string{&finding.Details, &finding.Evidence, &finding.Suggestion} {
		*field = text.Cut(strings.TrimSpace(text.Clean(*field)), maxField)
	}
	if cleaned, err := tools.CleanPath(finding.File); err == nil {
		finding.File = cleaned
	}
	if err := w.check(ctx, finding); err != nil {
		return session.Result{}, fmt.Errorf("the finding was not saved: %w", err)
	}
	finding.Number = len(w.Log.State().Findings) + 1
	return session.Result{Text: fmt.Sprintf("Saved as finding %d.", finding.Number), Finding: &finding}, nil
}

func (w *Work) check(ctx context.Context, finding session.Finding) error {
	switch finding.Severity {
	case session.High, session.Medium, session.Low:
	default:
		return errors.New("severity must be high, medium or low")
	}
	if finding.Title == "" || finding.Details == "" || finding.Evidence == "" || finding.Suggestion == "" {
		return errors.New("title, details, evidence and suggestion must not be empty")
	}
	lines, err := w.Tree.CountLines(ctx, finding.File)
	if err != nil {
		return fmt.Errorf("file: %w", err)
	}
	if finding.Line < 1 || finding.Line > lines {
		return fmt.Errorf("line %d does not exist: %s has %d lines", finding.Line, finding.File, lines)
	}
	saved := w.Log.State().Findings
	if len(w.PriorFindings)+len(saved) >= maxFindings {
		return fmt.Errorf("there are already %d findings. Call finish", maxFindings)
	}
	sameFinding := func(old session.Finding) bool {
		return old.File == finding.File && old.Line == finding.Line && old.Title == finding.Title
	}
	if slices.ContainsFunc(saved, sameFinding) || slices.ContainsFunc(w.PriorFindings, sameFinding) {
		return errors.New("you reported this already")
	}
	return nil
}

func (w *Work) finishFindings(raw string) (session.Result, error) {
	if reads := w.Log.State().Reads; reads < w.Limits.MinReads {
		return session.Result{}, fmt.Errorf("you made only %d different successful calls to read the code. "+
			"Make at least %d, then finish", reads, w.Limits.MinReads)
	}
	var arguments struct {
		Checked []session.Place `json:"checked"`
	}
	if err := json.Unmarshal([]byte(raw), &arguments); err != nil {
		return session.Result{}, fmt.Errorf("wrong arguments: %w", err)
	}
	places := arguments.Checked
	if len(places) == 0 || len(places) > maxPlaces {
		return session.Result{}, fmt.Errorf("checked needs 1 to %d entries", maxPlaces)
	}
	for i := range places {
		places[i].Notes = text.Cut(text.Line(places[i].Notes), maxField)
		if places[i].File == "" || places[i].Notes == "" {
			return session.Result{}, fmt.Errorf("checked, entry %d needs a file and notes", i+1)
		}
		if cleaned, err := tools.CleanPath(places[i].File); err == nil {
			places[i].File = cleaned
		}
		if err := w.Tree.Exists(places[i].File); err != nil {
			return session.Result{}, fmt.Errorf("checked, entry %d: %w", i+1, err)
		}
	}
	return session.Result{Text: "The job is complete.", Finish: &session.Finish{Checked: places}}, nil
}
