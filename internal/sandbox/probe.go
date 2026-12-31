package sandbox

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"syscall"
	"time"
)

// The exit codes of a probe
const (
	exitWorked  = 0
	exitBlocked = 10
	exitOther   = 11 // it failed for another reason, which proves nothing
)

const probeTimeout = 5 * time.Second

// Probe does one thing that the sandbox must allow or forbid, and returns its exit code. It runs in a process of its
// own, once outside and once inside the sandbox.
func Probe(arguments []string) int {
	if len(arguments) != 2 {
		return exitOther
	}
	action, found := actions[arguments[0]]
	if !found {
		return exitOther
	}
	err := action(arguments[1])
	switch {
	case err == nil:
		return exitWorked
	case slices.ContainsFunc(blocked, func(known error) bool { return errors.Is(err, known) }):
		return exitBlocked
	}
	return exitOther
}

var actions = map[string]func(target string) error{
	"nothing": func(string) error { return nil },
	"read":    readSomething,
	"write":   writeSomething,
	"change":  openForWriting,
	"scratch": writeAndRemove,
	"listen":  listenAndRemove,
	"tcp":     func(address string) error { return askEcho("tcp", address) },
	"udp":     func(address string) error { return askEcho("udp", address) },
	"unix":    func(address string) error { return askEcho("unix", address) },
	"connect": connectOnly,
	"signal":  signalProcess,
	"exec":    func(program string) error { return syscall.Exec(program, []string{program}, nil) },
	"start":   func(program string) error { return exec.Command(program).Run() },
	"replace": func(path string) error { return os.Symlink("/", path) },
	"rmdir":   syscall.Rmdir,
	"nest":    startInNamespace,
}

func readSomething(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Read(make([]byte, 1))
	return err
}

func writeSomething(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString("x")
	return errors.Join(err, file.Close())
}

// openForWriting changes nothing.
func openForWriting(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	return file.Close()
}

func writeAndRemove(path string) error {
	if err := writeSomething(path); err != nil {
		return err
	}
	return os.Remove(path)
}

func listenAndRemove(path string) error {
	listener, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	return listener.Close()
}

// askEcho counts only an answer, because a packet of UDP can be sent into nothing without an error.
func askEcho(network, address string) error {
	connection, err := net.DialTimeout(network, address, probeTimeout)
	if err != nil {
		return err
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(probeTimeout))
	if _, err := connection.Write([]byte("x")); err != nil {
		return err
	}
	_, err = connection.Read(make([]byte, 1))
	return err
}

func connectOnly(path string) error {
	connection, err := net.DialTimeout("unix", path, probeTimeout)
	if err != nil {
		return err
	}
	return connection.Close()
}

func signalProcess(id string) error {
	number, err := strconv.Atoi(id)
	if err != nil {
		return err
	}
	return syscall.Kill(number, 0) // checks the permission and does nothing
}
