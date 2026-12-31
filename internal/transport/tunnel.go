package transport

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"
)

const (
	pingAfter   = 15 * time.Second
	pingTimeout = 15 * time.Second
)

var (
	discardLog = log.New(io.Discard, "", 0)
	keepAlive  = &http.HTTP2Config{SendPingTimeout: pingAfter, PingTimeout: pingTimeout}
)

// ErrLost means that the connection between the hub and the worker is gone.
var ErrLost = errors.New("the connection is lost")

func onlyHTTP2() *http.Protocols {
	var protocols http.Protocols
	protocols.SetUnencryptedHTTP2(true) // ssh encrypts
	return &protocols
}

// watched tells when a connection ends.
type watched struct {
	net.Conn
	once sync.Once
	gone chan struct{}
}

func watch(connection net.Conn) *watched {
	return &watched{Conn: connection, gone: make(chan struct{})}
}

func (w *watched) Read(data []byte) (int, error) {
	n, err := w.Conn.Read(data)
	if err != nil {
		w.once.Do(func() { close(w.gone) })
	}
	return n, err
}

func (w *watched) Close() error {
	w.once.Do(func() { close(w.gone) })
	return w.Conn.Close()
}

// oneConnection is a listener with exactly one connection.
type oneConnection struct {
	next chan net.Conn
	conn *watched
}

func (l *oneConnection) Accept() (net.Conn, error) {
	select {
	case connection := <-l.next:
		return connection, nil
	case <-l.conn.gone:
		return nil, ErrLost
	}
}

func (l *oneConnection) Close() error   { return l.conn.Close() }
func (l *oneConnection) Addr() net.Addr { return pipeAddress{} }

// Offer is the end of the worker: it answers the requests that arrive on the connection, until that ends.
func Offer(ctx context.Context, connection net.Conn, handler http.Handler) error {
	listener := &oneConnection{next: make(chan net.Conn, 1), conn: watch(connection)}
	listener.next <- listener.conn
	server := newServer(handler)
	server.Protocols, server.HTTP2 = onlyHTTP2(), keepAlive
	stop := context.AfterFunc(ctx, func() { server.Close() })
	defer stop()
	err := server.Serve(listener)
	server.Close()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// Accept is the end of the hub: it sends the requests from the socket over the connection, until that ends.
// It takes the lock of this worker, so a second connection can't replace the first.
func Accept(ctx context.Context, socket string, input io.Reader, output io.WriteCloser) error {
	return AcceptConn(ctx, socket, &pipe{Reader: input, Writer: output, close: output.Close})
}

// AcceptConn serves requests from socket over one connection, whether an SSH pipe or mutual TLS.
func AcceptConn(ctx context.Context, socket string, raw net.Conn) error {
	lock, err := LockSocket(socket)
	if err != nil {
		_ = raw.Close()
		return err
	}
	defer lock.Close()
	listener, err := Listen(socket)
	if err != nil {
		_ = raw.Close()
		return err
	}
	connection := watch(raw)
	defer connection.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-connection.gone
		cancel()
	}()
	transport := overConnection(connection)
	go greet(ctx, transport)
	return Serve(ctx, listener, forward(transport))
}

// overConnection sends all requests over one connection and never opens another one.
func overConnection(connection *watched) *http.Transport {
	next := make(chan net.Conn, 1)
	next <- connection
	return &http.Transport{
		// The greeting and the first jobs can arrive together. Share the dial
		// as well as the streams: there is only one underlying pipe.
		MaxConnsPerHost: 1,
		Protocols:       onlyHTTP2(), HTTP2: keepAlive, DisableCompression: true, MaxResponseHeaderBytes: maxHeaderBytes,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			select {
			case connection := <-next:
				return connection, nil
			default:
				return nil, ErrLost
			}
		},
	}
}

// greet makes the first request, so that the worker knows that the hub accepted it. It also starts the pings.
func greet(ctx context.Context, transport *http.Transport) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://worker/status", nil)
	if err != nil {
		return
	}
	if response, err := transport.RoundTrip(request); err == nil {
		response.Body.Close()
	}
}

func forward(transport http.RoundTripper) http.Handler {
	target := &url.URL{Scheme: "http", Host: "worker"}
	proxy := &httputil.ReverseProxy{
		Rewrite:       func(request *httputil.ProxyRequest) { request.SetURL(target) },
		Transport:     transport,
		FlushInterval: -1, // each piece of an answer at once
		ErrorLog:      discardLog,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The HTTP/1 server on the local socket would drain the request
		// on the first flush, racing the HTTP/2 writer for the same bytes.
		if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
			http.Error(w, "cannot stream the request", http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}
