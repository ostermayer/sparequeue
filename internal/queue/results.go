package queue

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/session"
)

type Verdict string

const (
	Unchecked Verdict = "unchecked"
	Real      Verdict = "real" // a finding
	Wrong     Verdict = "wrong"
	Good      Verdict = "good" // a text
	Bad       Verdict = "bad"
)

// Session is the work of one model on a job.
type Session struct {
	repeated bool
	Number   int             `json:"number"`
	Model    string          `json:"model"`
	Worker   string          `json:"worker,omitempty"`
	Steps    int             `json:"steps"`
	Tokens   int             `json:"tokens"`
	Speed    float64         `json:"speed"`
	Started  time.Time       `json:"started"`
	Last     time.Time       `json:"last"`
	Ended    bool            `json:"ended"`
	Problem  string          `json:"problem,omitempty"`
	Findings []Finding       `json:"findings"`
	Checked  []session.Place `json:"checked,omitempty"`
	Text     string          `json:"text,omitempty"`    // the result of a kind with the result "text"
	Verdict  Verdict         `json:"verdict,omitempty"` // about the text
	Note     string          `json:"note,omitempty"`
}

// Finding is a claim of a model with what a person says about it.
type Finding struct {
	ID string `json:"id"` // session and number, such as 1.3
	session.Finding
	Verdict Verdict `json:"verdict"`
	Note    string  `json:"note,omitempty"`
}

type mark struct {
	Verdict Verdict   `json:"verdict"`
	Note    string    `json:"note,omitempty"`
	Time    time.Time `json:"time"`
}

// Mark saves what a person says about one finding.
func (s *Store) Mark(name, id string, verdict Verdict, note string) error {
	if verdict != Real && verdict != Wrong {
		return errors.New("a finding is either real or wrong")
	}
	return s.saveMark(name, id, verdict, note, func(job Job) error {
		if !slices.ContainsFunc(job.Sessions, func(one Session) bool {
			return slices.ContainsFunc(one.Findings, func(f Finding) bool { return f.ID == id })
		}) {
			return fmt.Errorf("%s has no finding %q", name, id)
		}
		return nil
	})
}

// MarkText saves what a person says about the last text.
func (s *Store) MarkText(name string, verdict Verdict, note string) error {
	if verdict != Good && verdict != Bad {
		return errors.New("a text is either good or bad")
	}
	job, err := s.Get(name)
	if err != nil {
		return err
	}
	for _, one := range slices.Backward(job.Sessions) {
		if one.Text != "" {
			return s.MarkTextSession(name, one.Number, verdict, note)
		}
	}
	return fmt.Errorf("%s has no text as its result", name)
}

// MarkTextSession saves what a person says about one specific text session.
func (s *Store) MarkTextSession(name string, sessionNumber int, verdict Verdict, note string) error {
	if verdict != Good && verdict != Bad {
		return errors.New("a text is either good or bad")
	}
	id := strconv.Itoa(sessionNumber)
	return s.saveMark(name, id, verdict, note, func(job Job) error {
		for _, one := range job.Sessions {
			if one.Number == sessionNumber && one.Text != "" {
				return nil
			}
		}
		return fmt.Errorf("%s has no text in session %d", name, sessionNumber)
	})
}

func (s *Store) saveMark(name, id string, verdict Verdict, note string, verify func(Job) error) error {
	if err := s.mustExist(name); err != nil {
		return err
	}
	lock, err := s.lockMarks(name) // not the lock of the job, which may still run
	if err != nil {
		return err
	}
	defer lock.Close()
	if verify != nil {
		job, err := s.Get(name)
		if err != nil {
			return err
		}
		if err := verify(job); err != nil {
			return err
		}
	}
	marks, err := s.marks(name)
	if err != nil {
		return err
	}
	marks[id] = mark{verdict, note, time.Now().UTC()}
	return files.WriteJSON(s.path(name, "marks.json"), marks)
}

func (s *Store) marks(name string) (map[string]mark, error) {
	marks := map[string]mark{}
	err := readJSON(s.path(name, "marks.json"), &marks)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return marks, err
}

// sessionNumbers returns the numbers of the files N.jsonl, the oldest first.
func (s *Store) sessionNumbers(name string) ([]int, error) {
	entries, err := os.ReadDir(s.path(name, "sessions"))
	if err != nil {
		return nil, err
	}
	var numbers []int
	for _, entry := range entries {
		base, isLog := strings.CutSuffix(entry.Name(), ".jsonl")
		if number, err := strconv.Atoi(base); isLog && err == nil {
			numbers = append(numbers, number)
		}
	}
	slices.Sort(numbers)
	return numbers, nil
}

func (s *Store) sessionPath(name string, number int) string {
	return s.path(name, "sessions", strconv.Itoa(number)+".jsonl")
}

func (s *Store) sessions(name string) ([]Session, error) {
	numbers, err := s.sessionNumbers(name)
	if err != nil {
		return nil, err
	}
	marks, err := s.marks(name)
	if err != nil {
		return nil, err
	}
	sessions := []Session{}
	for _, number := range numbers {
		one, err := s.cache.read(s.sessionPath(name, number), number)
		if errors.Is(err, session.ErrEmpty) {
			continue
		} else if err != nil {
			one = Session{Number: number, Problem: err.Error()}
		}
		one.Findings = marked(one.Findings, marks)
		if one.Text != "" {
			one.Verdict = cmp.Or(marks[strconv.Itoa(number)].Verdict, Unchecked)
			one.Note = marks[strconv.Itoa(number)].Note
		}
		sessions = append(sessions, one)
	}
	return sessions, nil
}

func marked(findings []Finding, marks map[string]mark) []Finding {
	result := make([]Finding, 0, len(findings)) // a copy, because the cache keeps the original
	for _, finding := range findings {
		finding.Verdict = Unchecked
		if mark, found := marks[finding.ID]; found {
			finding.Verdict, finding.Note = mark.Verdict, mark.Note
		}
		result = append(result, finding)
	}
	return result
}

// cache avoids that the UI reads all logs again every few seconds. It replays only appended bytes.
type cache struct {
	mutex   sync.Mutex
	entries map[string]cached
}

type cached struct {
	size    int64
	changed time.Time
	offset  int64
	state   session.State
	session Session
}

func (c *cache) read(path string, number int) (Session, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Session{}, err
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	old, found := c.entries[path]
	if found && old.size == info.Size() && old.changed.Equal(info.ModTime()) {
		return old.session, nil
	}
	var state session.State
	var offset int64
	if found && info.Size() > old.size && old.offset > 0 {
		state, offset, err = session.ReadFrom(path, old.offset, old.state)
		if err != nil {
			state, offset, err = session.ReadFrom(path, 0, session.State{})
		}
	} else {
		state, offset, err = session.ReadFrom(path, 0, session.State{})
	}
	if err != nil {
		return Session{}, err
	}
	if c.entries == nil {
		c.entries = map[string]cached{}
	}
	one := summary(number, state)
	c.entries[path] = cached{info.Size(), info.ModTime(), offset, state, one}
	return one, nil
}

func (c *cache) dropPrefix(prefix string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	for path := range c.entries {
		if strings.HasPrefix(path, prefix) {
			delete(c.entries, path)
		}
	}
}

func summary(number int, state session.State) Session {
	one := Session{
		Number: number, Model: state.Model, Worker: state.Worker, Steps: state.Steps, Tokens: state.Tokens, Speed: state.Speed,
		Started: state.Started, Last: state.Last, Ended: state.End != nil,
	}
	if state.Finish != nil {
		one.Checked, one.Text = state.Finish.Checked, state.Finish.Text
	}
	if state.End != nil {
		one.Problem = state.End.Reason
		one.repeated = state.End.Repeated
	}
	for _, finding := range state.Findings {
		one.Findings = append(one.Findings, Finding{ID: fmt.Sprintf("%d.%d", number, finding.Number), Finding: finding})
	}
	return one
}
