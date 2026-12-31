package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/files"
)

// DefaultMaxLogBytes caps one session log on disk so a hostile worker can't fill the hub.
var DefaultMaxLogBytes int64 = 64 << 20

// ErrLogTooLarge means appending another event would exceed the session log size cap.
var ErrLogTooLarge = errors.New("the session log reached its size limit")

// Log is a session that can grow. Only the owner of the job's lock may open it.
type Log struct {
	file        *os.File
	pendingPath string // non-empty until the first non-Start event creates the file
	state       State
	size        int64
	MaxBytes    int64 // 0 uses DefaultMaxLogBytes
	err         error // after a failed write, the end of the file is unknown
}

// Create starts a new session.
func Create(path, model string) (*Log, error) {
	return CreateFor(path, model, "")
}

// CreateFor starts a new session and records which worker created it.
func CreateFor(path, model, worker string) (*Log, error) {
	log, err := CreatePending(path, model, worker)
	if err != nil {
		return nil, err
	}
	if err := log.materialize(); err != nil {
		return nil, err
	}
	return log, nil
}

// CreatePending prepares a new session in memory without creating a file on disk until the first event is appended.
func CreatePending(path, model, worker string) (*Log, error) {
	log := &Log{pendingPath: path}
	start := Event{
		Time:  time.Now().UTC().Truncate(time.Millisecond),
		Start: &Start{Model: model, Worker: worker},
	}
	if err := log.state.apply(start); err != nil {
		return nil, err
	}
	return log, nil
}

func (l *Log) materialize() error {
	if l.file != nil {
		return nil
	}
	file, err := os.OpenFile(l.pendingPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, files.FileMode)
	if err != nil {
		l.err = err
		return err
	}
	start := Event{
		Time:  l.state.Started,
		Start: &Start{Model: l.state.Model, Worker: l.state.Worker},
	}
	line, err := json.Marshal(start)
	if err != nil {
		file.Close()
		l.err = err
		return err
	}
	line = append(line, '\n')
	_, err = file.Write(line)
	if err = errors.Join(err, file.Sync()); err != nil {
		file.Close()
		l.err = err
		return err
	}
	if err := files.SyncFolder(filepath.Dir(l.pendingPath)); err != nil {
		file.Close()
		l.err = err
		return err
	}
	l.file = file
	l.pendingPath = ""
	l.size = int64(len(line))
	return nil
}

// Resume opens a session again. It removes a half-written last line.
func Resume(path string) (*Log, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	state, good, err := replay(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, files.FileMode)
	if err != nil {
		return nil, err
	}
	if err := file.Truncate(int64(good)); err != nil {
		file.Close()
		return nil, err
	}
	return &Log{file: file, state: state, size: int64(good)}, nil
}

// Read only looks at a session, also while a job writes to it.
func Read(path string) (State, error) {
	state, _, err := ReadFrom(path, 0, State{})
	return state, err
}

// ReadFrom incrementally replays only the bytes appended after offset onto prev.
func ReadFrom(path string, offset int64, prev State) (State, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return State{}, 0, err
	}
	defer file.Close()
	if offset > 0 {
		if _, err := file.Seek(offset, io.SeekStart); err != nil {
			return State{}, 0, err
		}
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return State{}, 0, err
	}
	state := prev
	if offset == 0 {
		state = State{}
	}
	good, err := replayInto(&state, data, offset == 0)
	if err != nil {
		return State{}, 0, err
	}
	return state, offset + int64(good), nil
}

// State must not be changed by the caller.
func (l *Log) State() *State { return &l.state }

func (l *Log) Close() error {
	if l.file == nil {
		return nil
	}
	return l.file.Close()
}

func (l *Log) limit() int64 {
	if l.MaxBytes > 0 {
		return l.MaxBytes
	}
	return DefaultMaxLogBytes
}

// Append saves the event on the disk before it counts.
func (l *Log) Append(event Event) error {
	if l.err != nil {
		return l.err
	}
	event.Time = time.Now().UTC().Truncate(time.Millisecond)
	line, err := json.Marshal(event)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if event.End == nil && l.limit() > 0 && l.size+int64(len(line)) > l.limit() {
		return ErrLogTooLarge
	}
	if l.file == nil {
		if err := l.materialize(); err != nil {
			return err
		}
		if event.End == nil && l.limit() > 0 && l.size+int64(len(line)) > l.limit() {
			return ErrLogTooLarge
		}
	}
	_, err = l.file.Write(line)
	if err = errors.Join(err, l.file.Sync()); err != nil {
		l.err = err
		return err
	}
	l.size += int64(len(line))
	return l.state.apply(event)
}

// replay returns the state and the length of the good part. Only the last line may be damaged, by a crash.
func replay(data []byte) (state State, good int, err error) {
	good, err = replayInto(&state, data, true)
	return state, good, err
}

func replayInto(state *State, data []byte, requireStart bool) (good int, err error) {
	for number := 1; good < len(data); number++ {
		length := bytes.IndexByte(data[good:], '\n')
		if length < 0 {
			break
		}
		var event Event
		if err := json.Unmarshal(data[good:good+length], &event); err != nil {
			if good+length+1 == len(data) {
				break
			}
			return 0, fmt.Errorf("line %d is damaged: %w", number, err)
		}
		if err := state.apply(event); err != nil {
			return 0, fmt.Errorf("line %d: %w", number, err)
		}
		good += length + 1
	}
	if requireStart && state.Model == "" {
		return 0, ErrEmpty
	}
	return good, nil
}

// ErrEmpty means that a crash came before the first line was complete.
var ErrEmpty = errors.New("the session has no start")
