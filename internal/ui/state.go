package ui

import (
	"context"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/watch"
)

// View selects which screen Render draws.
type View int

const (
	ViewMain View = iota
	ViewJob
	ViewHelp
	ViewJoin
	ViewInvite
	ViewApprove
	ViewModels
	ViewPower
	ViewMachines
	ViewHistory
	ViewModelInput
)

// State holds everything Render needs to draw a frame.
type State struct {
	Snapshot            watch.Snapshot
	Details             WorkerDetails
	Pending             []pool.PendingSummary
	UsedAlerts          []pool.UsedInviteAlert
	SelectedPending     int
	ApproveInput        string
	LastJoinPoll        time.Time
	PendingPollStart    time.Time
	PendingPollFailures int
	PendingPollStopped  string
	HistorySettings     config.History
	HistoryDraft        config.History
	HistoryDirty        bool
	HistoryErr          string
	HistorySummary      queue.HistorySummary
	Now                 time.Time
	View                View
	PrevView            View
	Err                 string
	Notice              string
	ConfirmStop         bool
	ConfirmAction       string
	ConfirmTarget       string
	ConfirmPruneCount   int
	ConfirmHistoryRefs  []history.Reference
	SelectedJob         string
	SelectedIdx         int
	OpenedJob           string
	SelectedFinding     int
	SelectedModel       int
	SelectedPower       int
	SelectedHistory     int
	SelectedMachine     int
	InviteInput         string
	JoinDraft           *pool.Invite
	JoinDraftToken      string
	JoinPublicAddrs     []string
	JoinPublicOK        bool
	ModelInput          string
	CreatedInvite       string
	InviteListen        string
	InviteExpires       time.Time
	Scroll              int
	Width               int
	Height              int
	Color               bool
}

// Apply installs a fresh snapshot while keeping selection stable by job name.
func (s *State) Apply(snap watch.Snapshot) {
	s.Snapshot = snap
	ordered := hubOrderedJobs(snap)
	if len(ordered) == 0 {
		s.SelectedIdx = 0
		s.SelectedJob = ""
		return
	}
	if s.SelectedJob != "" {
		for i, job := range ordered {
			if job.Name == s.SelectedJob {
				s.SelectedIdx = i
				return
			}
		}
	}
	s.SelectedIdx = clamp(s.SelectedIdx, 0, len(ordered)-1)
	s.SelectedJob = ordered[s.SelectedIdx].Name
}

// Handle updates state for one key press and reports whether to quit or refresh.
func (s *State) Handle(ctx context.Context, key Key, source Source) (quit, refresh bool) {
	if key == KeyCtrlC {
		return true, false
	}
	if s.hasConfirm() {
		return s.handleConfirm(ctx, key, source)
	}
	if key == KeyQuit {
		return true, false
	}
	if key == KeyHelp {
		if s.View == ViewHelp {
			s.View = s.PrevView
		} else {
			s.PrevView = s.View
			s.View = ViewHelp
		}
		s.Scroll = 0
		s.Notice = ""
		return false, false
	}
	switch s.View {
	case ViewHelp:
		return s.handleHelp(key)
	case ViewJob:
		return s.handleJob(ctx, key, source)
	case ViewJoin:
		if s.JoinDraft != nil {
			return s.handleJoinConfirm(ctx, key, source)
		}
		if key == KeyEsc {
			s.View = ViewMain
			s.InviteInput = ""
			s.Notice = "Join cancelled."
		} else if key == KeyEnter {
			return false, s.submitInvite(ctx, source)
		} else if key == KeyBackspace && len(s.InviteInput) > 0 {
			s.InviteInput = s.InviteInput[:len(s.InviteInput)-1]
		}
		return false, false
	case ViewInvite:
		if key == KeyEsc {
			s.View = ViewMain
			s.CreatedInvite = ""
			s.Notice = ""
		}
		return false, false
	case ViewApprove:
		return s.handleApprove(ctx, key, source)
	case ViewModels:
		return s.handleModels(ctx, key, source)
	case ViewModelInput:
		if key == KeyEsc {
			s.View, s.ModelInput, s.Notice = ViewModels, "", "Model download cancelled."
		} else if key == KeyEnter {
			return false, s.submitModelInput(ctx, source)
		} else if key == KeyBackspace && len(s.ModelInput) > 0 {
			s.ModelInput = s.ModelInput[:len(s.ModelInput)-1]
		}
		return false, false
	case ViewPower:
		return s.handlePower(ctx, key, source)
	case ViewMachines:
		return s.handleMachines(ctx, key, source)
	case ViewHistory:
		return s.handleHistory(ctx, key, source)
	default:
		return s.handleMain(ctx, key, source)
	}
}

func (s *State) handleHelp(key Key) (bool, bool) {
	maxOff := s.maxHelpScroll()
	switch key {
	case KeyEsc:
		s.View = s.PrevView
		s.Scroll = 0
	case KeyUp:
		s.Scroll = clamp(s.Scroll-1, 0, maxOff)
	case KeyDown:
		s.Scroll = clamp(s.Scroll+1, 0, maxOff)
	case KeyPageUp:
		s.Scroll = clamp(s.Scroll-8, 0, maxOff)
	case KeyPageDown:
		s.Scroll = clamp(s.Scroll+8, 0, maxOff)
	}
	return false, false
}

func (s *State) handleMain(ctx context.Context, key Key, source Source) (bool, bool) {
	if s.Snapshot.Role == watch.Worker {
		return s.handleWorkerMain(ctx, key, source)
	}
	switch key {
	case KeyInvite:
		return false, s.openHubInvite(ctx, source)
	case KeyApprove:
		return false, s.openApprove()
	case KeyWrong:
		s.View = ViewMachines
		s.SelectedMachine = 0
		s.Scroll = 0
		s.Notice = ""
		return false, false
	case KeyHistory:
		return false, s.openHistory(ctx, source)
	}
	ordered := hubOrderedJobs(s.Snapshot)
	if len(ordered) == 0 {
		return false, false
	}
	switch key {
	case KeyUp:
		s.moveJob(ordered, -1)
	case KeyDown:
		s.moveJob(ordered, 1)
	case KeyPageUp:
		s.moveJob(ordered, -5)
	case KeyPageDown:
		s.moveJob(ordered, 5)
	case KeyEnter:
		job := ordered[clamp(s.SelectedIdx, 0, len(ordered)-1)]
		s.OpenedJob = job.Name
		s.View = ViewJob
		s.SelectedFinding = 0
		s.Scroll = 0
		s.Notice = ""
		if job.Phase != queue.Waiting && !job.Seen {
			if marker, ok := source.(SeenMarker); ok {
				if err := marker.MarkSeen(job.Name); err != nil {
					s.Notice = "Mark seen failed: " + err.Error()
					return false, false
				}
				s.markJobSeenLocal(job.Name)
				return false, true
			}
			s.markJobSeenLocal(job.Name)
		}
	}
	return false, false
}

func (s *State) moveJob(ordered []queue.Job, delta int) {
	s.SelectedIdx = clamp(s.SelectedIdx+delta, 0, len(ordered)-1)
	s.SelectedJob = ordered[s.SelectedIdx].Name
	s.Notice = ""
}
