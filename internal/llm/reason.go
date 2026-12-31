package llm

import "errors"

// Reason is a fixed code describing why a job try or worker failed.
type Reason string

const (
	ReasonWorkerLost     Reason = "worker_lost"
	ReasonModelCrashed   Reason = "model_crashed"
	ReasonNoProgress     Reason = "no_progress"
	ReasonCutOff         Reason = "cut_off"
	ReasonWrongFormat    Reason = "wrong_format"
	ReasonContextFull    Reason = "context_full"
	ReasonLimitReached   Reason = "limit_reached"
	ReasonSandboxFailed  Reason = "sandbox_failed"
	ReasonPower          Reason = "power"
	ReasonStopped        Reason = "stopped"
	ReasonMachineProblem Reason = "machine_problem"
	ReasonOther          Reason = "other"
)

// AllReasons lists every valid fixed failure reason code.
var AllReasons = []Reason{
	ReasonWorkerLost,
	ReasonModelCrashed,
	ReasonNoProgress,
	ReasonCutOff,
	ReasonWrongFormat,
	ReasonContextFull,
	ReasonLimitReached,
	ReasonSandboxFailed,
	ReasonPower,
	ReasonStopped,
	ReasonMachineProblem,
	ReasonOther,
}

// Sentinel errors for fixed stream and worker failure codes.
var (
	ErrCutOff         = errors.New("the answer was cut off at the output limit")
	ErrWrongFormat    = errors.New("the model answered in an unexpected format")
	ErrStreamEnded    = errors.New("the answer ended too early")
	ErrModelCrashed   = errors.New("the model server crashed")
	ErrSandboxFailed  = errors.New("the worker sandbox failed")
	ErrStopped        = errors.New("the worker stopped")
	ErrPower          = errors.New("the worker paused for power")
	ErrMachineProblem = errors.New("the worker reported a problem")
)

// Valid reports whether r is one of the fixed failure reason codes.
func (r Reason) Valid() bool {
	switch r {
	case ReasonWorkerLost, ReasonModelCrashed, ReasonNoProgress, ReasonCutOff,
		ReasonWrongFormat, ReasonContextFull, ReasonLimitReached, ReasonSandboxFailed,
		ReasonPower, ReasonStopped, ReasonMachineProblem, ReasonOther:
		return true
	default:
		return false
	}
}

// ParseWorkerReason accepts only the fixed codes a worker is allowed to report for itself.
func ParseWorkerReason(raw string) Reason {
	switch Reason(raw) {
	case ReasonModelCrashed, ReasonSandboxFailed, ReasonPower, ReasonStopped, ReasonMachineProblem:
		return Reason(raw)
	default:
		return ""
	}
}

// Label returns a short plain-English description of r.
func (r Reason) Label() string {
	switch r {
	case ReasonWorkerLost:
		return "worker lost"
	case ReasonModelCrashed:
		return "model crashed"
	case ReasonNoProgress:
		return "no progress"
	case ReasonCutOff:
		return "cut off"
	case ReasonWrongFormat:
		return "wrong format"
	case ReasonContextFull:
		return "context full"
	case ReasonLimitReached:
		return "limit reached"
	case ReasonSandboxFailed:
		return "sandbox failed"
	case ReasonPower:
		return "power"
	case ReasonStopped:
		return "stopped"
	case ReasonMachineProblem:
		return "machine problem"
	default:
		return "other"
	}
}

// ReasonOfError maps a client/stream error to its fixed failure reason code.
func ReasonOfError(err error) Reason {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrCutOff), errors.Is(err, ErrTooLong):
		return ReasonCutOff
	case errors.Is(err, ErrWrongFormat):
		return ReasonWrongFormat
	case errors.Is(err, ErrStreamEnded):
		return ReasonWorkerLost
	case errors.Is(err, ErrContextFull):
		return ReasonContextFull
	case errors.Is(err, ErrIdle):
		return ReasonNoProgress
	case errors.Is(err, ErrModelCrashed):
		return ReasonModelCrashed
	case errors.Is(err, ErrSandboxFailed):
		return ReasonSandboxFailed
	case errors.Is(err, ErrStopped):
		return ReasonStopped
	case errors.Is(err, ErrPower):
		return ReasonPower
	case errors.Is(err, ErrMachineProblem):
		return ReasonMachineProblem
	default:
		return ReasonOther
	}
}
