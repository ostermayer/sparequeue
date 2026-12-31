// A program with the arguments and the socket of llama-server, for tests without a model. It reviews nothing: it reads
// a little and reports one finding that is not true.
package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/ostermayer/sparequeue/internal/fake"
)

func main() {
	socket := flag.String("host", "", "")
	keyFile := flag.String("api-key-file", "", "")
	hold := flag.Bool("fake-hold-second", false, "")
	delay := flag.Duration("fake-delay", 0, "")
	load := flag.Duration("fake-load", 0, "")
	crash := flag.Bool("fake-crash", false, "")
	for _, unused := range []string{"m", "np", "c", "sleep-idle-seconds"} {
		flag.String(unused, "", "")
	}
	flag.Bool("jinja", false, "")
	flag.Parse()
	time.Sleep(*load)
	if *crash {
		fail(errors.New("no such \x1b[31mmodel"))
	}
	key, err := os.ReadFile(*keyFile)
	if err != nil {
		fail(err)
	}
	listener, err := net.Listen("unix", *socket)
	if err != nil {
		fail(err)
	}
	fail(http.Serve(listener, &fake.Server{Key: string(key), Script: script(*delay, *hold), TextResult: "A short answer."}))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

func script(delay time.Duration, hold bool) fake.Script {
	replies := []fake.Reply{
		fake.Call("ls", map[string]any{}),
		fake.Call("find", map[string]any{"pattern": "*.go"}),
		fake.Call("grep", map[string]any{"pattern": "func"}),
		fake.Call("read", map[string]any{"path": "main.go"}),
		fake.Call("read", map[string]any{"path": "main.go", "offset": 2}),
		fake.Call("report_finding", map[string]any{
			"severity": "medium", "title": "The error of Close is ignored", "file": "main.go", "line": 3,
			"details":  "If the disk is full, the last bytes are lost and nobody sees it.",
			"evidence": "defer file.Close()", "suggestion": "Return the error of Close.",
		}),
		fake.Call("finish", map[string]any{"checked": []any{map[string]any{"file": "main.go", "notes": "All of it."}}}),
	}
	for i := range replies {
		replies[i].Delay = delay
	}
	if hold {
		replies[1].Hang = true
	}
	return fake.Steps(replies...)
}
