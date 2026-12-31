// Package files writes files so that a crash can't damage them, and locks them against other processes.
package files

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

const (
	FileMode   = 0o600
	FolderMode = 0o700
)

// ErrLocked means that another process holds the lock.
var ErrLocked = errors.New("locked by another process")

// WriteJSON replaces path by the JSON form of value.
func WriteJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return Write(path, append(data, '\n'))
}

// Write replaces path in one step: after a crash, it holds either the old or the new data.
func Write(path string, data []byte) error {
	folder := filepath.Dir(path)
	temporary, err := os.CreateTemp(folder, ".new-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name()) // fails after the rename, which is fine
	_, err = temporary.Write(data)
	err = errors.Join(err, temporary.Sync(), temporary.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return err
	}
	return SyncFolder(folder)
}

// SyncFolder saves the names in a folder, which a rename or a new file changes.
func SyncFolder(path string) error {
	folder, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}

// FileLock owns an exclusive lock until Close or process exit.
type FileLock struct {
	file *os.File
	once sync.Once
	err  error
}

// Lock takes the lock on path without waiting.
func Lock(path string) (*FileLock, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, FileMode)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return &FileLock{file: file}, nil
}

// Close unlocks explicitly. A child between fork and exec can still hold
// a reference to the open file description after the parent closes it.
func (l *FileLock) Close() error {
	l.once.Do(func() {
		unlock := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
		l.err = errors.Join(unlock, l.file.Close())
	})
	return l.err
}

// PrivateFolder makes sure that path is a real folder of this user which nobody else can open.
func PrivateFolder(path string) error {
	if err := os.MkdirAll(path, FolderMode); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(owner.Uid) != os.Getuid() {
		return &fs.PathError{Op: "use", Path: path, Err: errors.New("it is not a folder of this user")}
	}
	return os.Chmod(path, FolderMode)
}

// RemoveTree deletes a folder, also if a program in it took away its own permissions.
func RemoveTree(path string) error {
	_ = filepath.WalkDir(path, func(entry string, info fs.DirEntry, err error) error {
		if err == nil && info.IsDir() { // never a link, because WalkDir doesn't follow links
			_ = os.Chmod(entry, FolderMode)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// OpenOwned checks the opened file, so a rename cannot change what we read.
// A FIFO must never hold up a command before the type check.
func OpenOwned(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !info.Mode().IsRegular() || !ok || int(owner.Uid) != os.Getuid() || info.Mode().Perm()&022 != 0 {
			err = &fs.PathError{Op: "open", Path: path, Err: errors.New("use a regular file owned by this user with mode 0600")}
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
