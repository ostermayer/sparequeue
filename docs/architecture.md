# Architecture

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

```text
Hub                                        Worker
add ──► jobs/NAME ◄── hub                   worker start
          tree/       │                         │
          sessions/ ◄─work                      │
                      │                         │
             workers/NAME.sock                  │
                      │                         │
                   accept ◄── TLS/SSH + HTTP/2 ── proxy
                                                │ API key
                                            llama.sock
                                                │
                                        sandboxed llama-server
```

## Queue

`cmd/sq` loads the roles and paths from `internal/config`. `internal/kind` reads one built-in or local definition. `internal/queue` copies it into the job. The hub can be offline during `add`.

Git resolves the commit, lists its tree and streams blobs. A symlink becomes a regular file with the link target as text. The export skips submodules. The queue renames the complete folder into place. Readers ignore temporary folders.

## Claim

`internal/hub` polls each worker. Each configured slot tries the oldest eligible waiting job, with the name as a tie breaker. A model filter must match exactly. The slot holds an exclusive job lock. Process exit releases the lock.

A job stays `waiting` on disk during work. The hub tracks the active worker and start time in memory. `internal/watch` combines that view with job logs for `list`, `ui` and `watch --json`.

## Work

`internal/work` sends the kind instructions, brief and conversation to `internal/llm`. The worker proxy accepts a status query and chat requests. `internal/transport` carries them over a private socket. Remote workers run HTTP/2 over mutual TLS or the standard input and output of an SSH connection. A local worker serves the socket directly.

`internal/worker` starts and monitors the server. `internal/sandbox` builds its profile and tests it. Only the worker proxy adds the API key to chat requests.

The hub runs the permitted subset of `read`, `grep`, `find` and `ls` through `internal/tools`. A job without code has no file tools. Each tool reads through `os.Root`. Results have size limits and continuation hints.

## Availability

The local control socket stays available without a loaded model. The worker checks new inputs in the background. A job triggers a cold load. The server stays in memory between requests and unloads after the idle interval. Inactive stops the server and disconnects. A pause stops the server and retains the link. A restart defaults to Inactive unless login startup is enabled.

## Linux Icon

`internal/tray` exports a StatusNotifierItem and a D-Bus menu on the local session bus. The [icon](desktop.md) reads worker status once a second. It registers as a listener for power questions only while the tray host is present. Menu actions use the same private control sockets and pool store as the command line.

## Report

`report_finding` saves a finding and its tool reply as one event. The hub checks the file and line. A review ends with `finish` and a list of checked places. A text job ends with `finish` and a text result. A person records marks separately.

`internal/session` appends and syncs each event. Replay drops a partial final line. The same worker and model continue unanswered calls. A second worker needs a matching model pin to reuse a session. A power pause records the required model in state.json under the claim lock. Other models wait. The hub retains prior sessions and includes their work in the job budget. It can complete pending final disk writes at startup without a worker.

## Storage

```text
STATE/jobs/NAME/job.json       kind, revision, model filter, creation time
                brief.md       submitted brief
                tree/          optional export
                state.json     phase, reason and attempt counter
                sessions/1.jsonl
                marks.json     verdicts and notes
                result.txt     most recent completed text
STATE/tested                   local sandbox proof
RUN/hub.sock                   active machines and jobs
RUN/worker.sock                local status, settings and actions
RUN/workers/NAME.sock          model proxy for the hub
```

[Configuration](configuration.md) defines the folders. `internal/files` writes private files by atomic replacement. A retry keeps the last completed text until another text replaces it. Read the job phase before using it.

## Local Control

`sq invite` and `sq join` set up the local roles. `sq start` launches the configured services in the background. A hub pause blocks claims while current jobs finish. A worker pause applies the power rules and releases the model. `sq stop` waits for the local service locks.

Each configured pool address has a listener. All listeners share one hub key, worker table and handshake limits. Losing a network leaves the queue, local work and the other listeners running. See [Networks](pool.md#networks).
