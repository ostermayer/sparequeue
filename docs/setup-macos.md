# macOS Setup

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

Sequoia PGP also installs a command named `sq`. Check `command -v sq` before use. SpareQueue launchers and login files use the full path to this binary.

## Installation

Use an Apple silicon Mac with Go 1.27 for the build. A hub needs Git. A worker uses `/usr/bin/sandbox-exec` (built into macOS) and installs the pinned official Apple silicon `llama.cpp` release into `STATE/llama/VERSION` when you run `sq setup`. An own `worker.llama_folder` always wins and is never modified. An SSH worker also needs an SSH client.

```sh
mkdir -p "$HOME/.local/bin"
CGO_ENABLED=0 go build -trimpath -o "$HOME/.local/bin/sq" ./cmd/sq
export PATH="$HOME/.local/bin:$PATH"
sq setup
```

## First Connection

Run `sq invite` on the hub and send the invite privately. Run `sq join` on the worker: it checks the hub key and displays a 6-digit matching code. Approve the worker on the hub by typing that code in `sq invite`, in `sq ui`, or with `sq workers accept NAME CODE`. Back on the worker, `sq join` finishes, offers to install `llama.cpp` if missing, and lets you select a local model or enter a Hugging Face or GitHub ID (`sq model ORG/NAME`). On the hub, run `sq review "Check the retry logic"` from a Git repository. Use `sq ask "Explain a retry limit"` for a text task. See [Pool Joining](pool.md) for networks, trust and scripts.

## Setup by an Agent

Only the local user on a Mac installs software on it; the hub never installs anything on a worker. A person or coding agent with a login on the Mac can run setup non-interactively, with one approval step on the hub:

```sh
# On the worker:
sq setup --yes
sq model ORG/NAME --yes
printf '%s\n' "$INVITE" | sq join -
# sq join prints a 6-digit matching code and waits for hub approval.
# On the hub, approve the worker with that code:
#   sq workers accept NAME CODE
# Back on the worker, once approved:
sq start
```

`--yes` accepts safe non-sudo defaults (installing the pinned `llama.cpp` release and picking the best-fitting GGUF quantization). It **never** runs `sudo`: if a system step remains (such as installing `git` on a hub), `sq setup --yes` prints the required command and exits with a non-zero code. Repeat `sq setup --yes` until it prints `Everything is ready.`.

## Optional Local Configuration

Save [config.json](configuration.md) in `~/Library/Application Support/sparequeue`. Set mode `0600`. Use full paths for the server folder and model. Keep the server in a dedicated directory. Short worker names leave room for UNIX socket paths.

Run `sq worker test`. The sandbox profile depends on macOS and GPU services. Require a pass on this Mac before starting a worker. A cross-build cannot check the profile. The worker calls `vm_stat` for memory, `pmset` for battery status when requested and `caffeinate` to inhibit idle sleep while running.

Run `sq start` for both local roles. Use `sq ui` for status. For a remote worker follow the [SSH instructions](setup-linux.md#remote-workers) with the Mac configuration path.

## Login Agent

Use [Start at Login](desktop.md) for automatic setup. For a custom agent follow the example below.

Save the following as `~/Library/LaunchAgents/org.example.sparequeue.hub.plist`. Replace the binary path with the absolute path on this Mac. Launch agents do not expand shell variables in arguments.

```xml
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
  <key>Label</key><string>org.example.sparequeue.hub</string>
  <key>ProgramArguments</key>
  <array>
    <string>/opt/sparequeue/bin/sq</string>
    <string>hub</string>
    <string>run</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key>
  <dict><key>SuccessfulExit</key><false/></dict>
  <key>ThrottleInterval</key><integer>30</integer>
</dict>
</plist>
```

For a local worker, copy the file and change the label and file suffix from `hub` to `worker`. Replace the `hub` argument with `worker`. Test the worker first. Leave interactive remote connections in a terminal.

Stop foreground copies. Check and load each file for your login.

```sh
agent="$HOME/Library/LaunchAgents/org.example.sparequeue.hub.plist"
plutil -lint "$agent"
launchctl bootstrap "gui/$(id -u)" "$agent"
sq list
```

Use `launchctl bootout "gui/$(id -u)" "$agent"` to unload the agent. A worker needs a new test after a system or model update.
