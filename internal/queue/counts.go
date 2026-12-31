package queue

import (
	"cmp"
	"slices"
)

// Count says how often the results of one model were useful.
type Count struct {
	Model     string `json:"model"`
	Jobs      int    `json:"jobs"`
	Unchecked int    `json:"unchecked"`
	Real      int    `json:"real"`
	Wrong     int    `json:"wrong"`
	Good      int    `json:"good"`
	Bad       int    `json:"bad"`
}

// CountByModel adds up all marks, sorted by model.
func CountByModel(jobs []Job) []Count {
	counts := map[string]*Count{}
	for _, job := range jobs {
		seen := map[string]bool{}
		latestText := -1
		for i, one := range job.Sessions {
			if one.Text != "" || one.Verdict != "" {
				latestText = i
			}
		}
		for i, one := range job.Sessions {
			if one.Model == "" {
				continue
			}
			if counts[one.Model] == nil {
				counts[one.Model] = &Count{Model: one.Model}
			}
			if !seen[one.Model] {
				counts[one.Model].Jobs++
				seen[one.Model] = true
			}
			// Superseded unmarked older text sessions do not stay stuck as unmarkable unchecked items.
			counts[one.Model].add(one, i == latestText)
		}
	}
	result := make([]Count, 0, len(counts))
	for _, count := range counts {
		result = append(result, *count)
	}
	slices.SortFunc(result, func(a, b Count) int { return cmp.Compare(a.Model, b.Model) })
	return result
}

func (c *Count) add(one Session, countUncheckedText bool) {
	if one.Verdict != Unchecked || countUncheckedText {
		c.addVerdict(one.Verdict)
	}
	for _, finding := range one.Findings {
		c.addVerdict(finding.Verdict)
	}
}

func (c *Count) addVerdict(verdict Verdict) {
	switch verdict {
	case Unchecked:
		c.Unchecked++
	case Real:
		c.Real++
	case Wrong:
		c.Wrong++
	case Good:
		c.Good++
	case Bad:
		c.Bad++
	}
}
