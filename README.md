# SpareQueue

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

We recommend that the central hub uses your strongest model to coordinate the results.

Use `review` to collect findings about a Git commit. Use `task` for a single text answer, with or without code. You can define [other job kinds](docs/kinds.md) in JSON.

**Check every result.** Local models are often wrong. Use SpareQueue only for code you may review.

```text
                       Hub                         Workers
                 ┌──────────────┐
  Queue ───────► │ jobs on disk │ ◄── claim ──── worker-1
  brief + code   │              │ ◄── claim ──── worker-2
                 │ four readers │ ◄── work ───── local worker
  list, show ◄── │ results      │ ◄── report ─── any active slot
                 └──────────────┘
```

The hub runs up to four read-only file tools and reads the model output. Each remote worker opens one connection over SSH or [mutual TLS](docs/pool.md) and reports which model it offers. The hub never logs in to a worker. A local worker uses a UNIX socket. The terminal UI needs no web server.

## Quick Start

Install `sq` on both computers. Build it from this checkout with Go 1.27 or follow the [Linux](docs/setup-linux.md) or [macOS](docs/setup-macos.md) guide.

```sh
mkdir -p "$HOME/.local/bin"
CGO_ENABLED=0 go build -trimpath -o "$HOME/.local/bin/sq" ./cmd/sq
export PATH="$HOME/.local/bin:$PATH"
```

1. On the hub, run `sq invite`. Send the invite privately. The worker can read the code of jobs it takes.
2. On the worker, run `sq join`. Paste the invite, check the hub key, and note the 6-digit matching code shown on the worker.
3. On the hub, approve the worker by typing that 6-digit code in `sq invite`, in `sq ui`, or with `sq workers accept NAME CODE`.
4. Back on the worker, let SpareQueue install `llama.cpp` (and check Bubblewrap on Linux), and pick a local model or enter a Hugging Face or GitHub ID. You can also run `sq setup` and `sq model ORG/NAME` at any time.
5. On the hub, open a Git repository and run `sq review "Check the retry logic"`.

Both computers can use the same LAN or a private VPN such as Tailscale. See [Networks](docs/pool.md#networks) for address changes and firewalls.

Run `sq` to open the terminal interface. Use `sq status` for the next step and `sq show` for the newest job. The worker checks its sandbox and model automatically before the first job. [Manual configuration](docs/configuration.md) is optional.

## Code Reviews

Use a local Git repository with a commit. The hub exports committed files, including files marked `export-ignore`. It omits untracked files, local edits and submodule contents. Check the commit for secrets.

```sh
sq review --name check "Check the job retry logic and its tests."
sq list
sq wait check
sq show check
```

Use the actual finding ID from `show`. For example, `sq mark check 1.1 wrong "Covered by the lock"` records a decision. For a text job, use `sq mark first good` or `bad`.

## Commands

| Command after `sq` | Action |
|---|---|
| `invite [NAME]`, `join`, `workers` | Connect and manage [pool workers](docs/pool.md) |
| `start`, `pause`, `resume`, `stop`, `status` | Control the roles on this computer |
| `review "TEXT"`, `ask "TEXT"` | Send a review or a text task. Add `--wait` to read the result |
| `hub run`, `worker run` | Run a foreground service |
| `add [--kind KIND] [--model MODEL] NAME [REPO REVISION] BRIEF` | Queue a job. The default kind is `review`. Use `-` for standard input |
| `kinds` | List built-in and local kinds, including invalid files |
| `list` | Show machines, jobs and counts by model |
| `show [--json] [NAME]` | Show a job and its saved sessions |
| `wait NAME` | Wait for a terminal state and print the job |
| `mark NAME ID real\|wrong [NOTE]` | Mark one finding |
| `mark NAME good\|bad [NOTE]` | Mark the latest text |
| `retry NAME [--on WORKER] [--model MODEL]` | Requeue an ended job (optionally on a worker or model) and keep earlier results |
| `remove NAME` | Delete an inactive job, its export and all results |
| `worker test` | Test the sandbox and model |
| `join -`, `leave` | Join or leave a [pool](docs/pool.md) |
| `setup [--yes]` | Check and install `llama.cpp` and show system package commands |
| `models [remove NAME]` | List installed GGUF models or remove a SpareQueue-downloaded model |
| `model NAME\|ID [--yes]` | Select a local model or download a GGUF from Hugging Face or GitHub |
| `worker inactive` | Unload the model and disconnect |
| `worker power` | Inspect or change [power settings](docs/power.md) |
| `worker login on`, `hub login on` | Start the role at login. Use `off` to remove it |
| `desktop install`, `desktop remove` | Manage the [Linux launcher](docs/desktop.md) |
| `tray` | Open the [Linux tray icon](docs/desktop.md#linux-icon) for worker and pool controls |
| `accept NAME` | Serve a configured remote worker through an SSH forced command |
| `watch --json` | Stream [changes](docs/watch.md) to standard output |
| `ui` | Open the [terminal UI](docs/ui.md) |
| `help`, `version` | Print usage or the version |

Put options before the job name. Quote a note that contains spaces. Use `--model` with the exact name from `list`. A job can wait indefinitely if no worker matches.

## Exit Codes

| Code | Meaning |
|---|---|
| 0 | Success, including a normal shutdown of a foreground service |
| 1 | Configuration, data, worker or other operational error |
| 2 | Invalid command or arguments |
| 3 | `wait` saw a failed job. See its reason and any saved findings |
| 130 | A canceled operation, such as an interrupted `wait` |

`show` can read a failed job successfully. Use `wait` when a script needs the job outcome.

## Guides

- [Overview and history](docs/history.md) and [failure handling](docs/failures.md) (automatic retries, quarantine and alerts)
- [Local protection](docs/security.md) and [private reports](SECURITY.md)
- [Configuration](docs/configuration.md), [models](docs/models.md) and [briefs](docs/writing-briefs.md)
- [Architecture](docs/architecture.md), [decisions](docs/decisions.md) and [roadmap](docs/roadmap.md)
- [Contributions](CONTRIBUTING.md) and [MIT license](LICENSE)
