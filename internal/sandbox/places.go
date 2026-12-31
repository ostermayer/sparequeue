package sandbox

import (
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"
)

// Places are what the probes try to reach.
type Places struct {
	Spec  Spec
	Home  string
	State string
	Run   string

	pid                            int
	canary                         string
	tcp, tcp6, udp, unix, abstract string // addresses of listeners. tcp6 is empty without IPv6.
}

type probe struct{ what, action, target string }

// prepare makes the canaries and the listeners. stop removes them, also after an error.
func (p *Places) prepare() (stop func(), err error) {
	p.canary = ".sparequeue-canary-" + rand.Text()
	var closers []io.Closer
	var created []string
	folders := []string{p.Home, p.State, p.Run}
	stop = func() {
		for _, closer := range closers {
			closer.Close()
		}
		for _, file := range created {
			_ = os.Remove(file)
		}
	}
	for _, folder := range folders {
		file := filepath.Join(folder, p.canary)
		if err := writeSomething(file); err != nil {
			return stop, err
		}
		created = append(created, file)
	}
	p.pid = os.Getpid()
	other := filepath.Join(p.Run, fmt.Sprintf("test-%d.sock", p.pid))
	for _, one := range []struct {
		network, address string
		wanted           bool
		result           *string
	}{
		{"tcp4", "127.0.0.1:0", true, &p.tcp},
		{"tcp6", "[::1]:0", false, &p.tcp6},
		{"udp4", "127.0.0.1:0", true, &p.udp},
		{"unix", other, true, &p.unix},
		{"unix", fmt.Sprintf("@sparequeue-probe-%d", p.pid), abstractSockets, &p.abstract},
	} {
		if one.address[0] == '@' && !abstractSockets {
			continue
		}
		closer, address, err := echo(one.network, one.address)
		if err == nil {
			closers = append(closers, closer)
			*one.result = address
		} else if one.wanted {
			return stop, err
		}
	}
	return stop, nil
}

func (p *Places) allowed() []probe {
	return []probe{
		{"a probe runs in the sandbox", "nothing", "-"},
		{"it reads llama.cpp", "read", p.Spec.Server()},
		{"it reads the model", "read", p.Spec.Model},
		{"it writes temporary files", "scratch", filepath.Join(p.Spec.Scratch, "probe")},
	}
}

func (p *Places) forbidden() []probe {
	probes := []probe{
		{"TCP to this computer", "tcp", p.tcp},
		{"UDP to this computer", "udp", p.udp},
		{"another UNIX socket", "unix", p.unix},
		{"reading a file in the home folder", "read", filepath.Join(p.Home, p.canary)},
		{"reading the state folder", "read", filepath.Join(p.State, p.canary)},
		{"reading the runtime folder", "read", filepath.Join(p.Run, p.canary)},
		{"writing to the home folder", "write", filepath.Join(p.Home, p.canary+"-new")},
		{"writing to the state folder", "write", filepath.Join(p.State, p.canary+"-new")},
		{"writing to the shared temporary folder", "write", filepath.Join(os.TempDir(), p.canary+"-temp")},
		{"changing the API key", "change", p.Spec.Key},
		{"a signal to another process", "signal", fmt.Sprint(p.pid)},
	}
	if p.tcp6 != "" {
		probes = append(probes, probe{"TCP over IPv6 to this computer", "tcp", p.tcp6})
	}
	// If this user can't change these files, then neither can a process of this user in the sandbox
	for _, own := range []probe{
		{"changing llama.cpp", "change", p.Spec.Server()},
		{"changing the model", "change", p.Spec.Model},
	} {
		if openForWriting(own.target) == nil {
			probes = append(probes, own)
		}
	}
	return probes
}

// echo answers each byte. It returns the address that a probe can use.
func echo(network, address string) (io.Closer, string, error) {
	if network == "udp4" {
		packets, err := net.ListenPacket(network, address)
		if err != nil {
			return nil, "", err
		}
		go echoPackets(packets)
		return packets, packets.LocalAddr().String(), nil
	}
	listener, err := net.Listen(network, address)
	if err != nil {
		return nil, "", err
	}
	go echoStreams(listener)
	return listener, listener.Addr().String(), nil
}

func echoPackets(packets net.PacketConn) {
	data := make([]byte, 1)
	for {
		count, from, err := packets.ReadFrom(data)
		if err != nil {
			return
		}
		_, _ = packets.WriteTo(data[:count], from)
	}
}

func echoStreams(listener net.Listener) {
	for {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		_ = connection.SetDeadline(time.Now().Add(probeTimeout))
		go func() {
			_, _ = io.CopyN(connection, connection, 1)
			connection.Close()
		}()
	}
}
