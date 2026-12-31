package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/ostermayer/sparequeue/internal/text"
)

// The configuration of the user can say how to reach the hub, but this connection forwards nothing and runs nothing here.
var sshOptions = []string{
	"-T",
	"-o", "ClearAllForwardings=yes",
	"-o", "ForwardAgent=no",
	"-o", "ForwardX11=no",
	"-o", "Tunnel=no",
	"-o", "PermitLocalCommand=no",
	"-o", "RemoteCommand=none",
	"-o", "UpdateHostKeys=no",
	"-o", "ControlMaster=no",
	"-o", "ControlPath=none",
	"-o", "EscapeChar=none",
	"-o", "ConnectionAttempts=1",
	"-o", "ServerAliveInterval=15",
	"-o", "ServerAliveCountMax=3",
}

// OfferOverSSH connects to the hub once and serves until the connection ends. Messages of ssh go to problems.
func OfferOverSSH(ctx context.Context, hub, name string, handler http.Handler, problems io.Writer) error {
	arguments := append(append([]string{}, sshOptions...), "--", hub, "sq", "accept", name)
	command := exec.CommandContext(ctx, "ssh", arguments...)
	command.Cancel = func() error { return command.Process.Signal(os.Interrupt) }
	command.WaitDelay = 5 * time.Second
	command.Stderr = &cleanWriter{problems}
	connection, err := start(command)
	if err != nil {
		return err
	}
	lost := Offer(ctx, connection, handler)
	connection.Close()
	err = command.Wait()
	if ctx.Err() != nil {
		return nil
	}
	return errors.Join(lost, sshError(err))
}

func sshError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("ssh ended: %w", err)
}

func start(command *exec.Cmd) (net.Conn, error) {
	input, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	return &pipe{Reader: output, Writer: input, close: input.Close}, nil
}

// cleanWriter removes control characters, because the other computer can write here.
type cleanWriter struct{ to io.Writer }

func (w *cleanWriter) Write(data []byte) (int, error) {
	if _, err := io.WriteString(w.to, text.Clean(string(data))); err != nil {
		return 0, err
	}
	return len(data), nil
}
