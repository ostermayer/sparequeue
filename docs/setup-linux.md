# Linux Setup

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

Sequoia PGP also installs a command named `sq`. Check `command -v sq` before use. SpareQueue launchers and login files use the full path to this binary.

## Installation

Build one static binary with Go 1.27 for x86-64 or arm64, then run `sq setup`. A new worker needs only the `sq` binary. `sq setup` installs the pinned official `llama.cpp` release into `STATE/llama/VERSION` (Vulkan build when a GPU and Vulkan loader are present, CPU build otherwise) without root, and shows the exact package-manager command for Bubblewrap (`bwrap`), `git` on a hub, and optional tray clipboard tools (`wl-clipboard` or `xclip`). It also names the packages for missing system libraries that `llama.cpp` needs, such as OpenSSL 3. Any step that uses `sudo` defaults to No. Systems where the official build cannot run (musl, NixOS, or old glibc) are detected before download and shown the exact package command or `worker.llama_folder` setting. An own `worker.llama_folder` always wins and is never modified.

```sh
mkdir -p "$HOME/.local/bin"
CGO_ENABLED=0 go build -trimpath -o "$HOME/.local/bin/sq" ./cmd/sq
export PATH="$HOME/.local/bin:$PATH"
sq setup
```

For a desktop worker, run `sq desktop install` and open SpareQueue in the launcher. Follow the [icon setup](desktop.md#first-start) to join a pool.

## First Connection

Run `sq invite` on the hub and send the invite privately. Run `sq join` on the worker: it checks the hub key and displays a 6-digit matching code. Approve the worker on the hub by typing that code in `sq invite`, in `sq ui`, or with `sq workers accept NAME CODE`. Back on the worker, `sq join` finishes, offers any missing dependencies (`llama.cpp` and Bubblewrap), and lets you choose a local model or enter a Hugging Face or GitHub ID (`sq model ORG/NAME`). On the hub, run `sq review "Check the retry logic"` from a Git repository. Use `sq ask "Explain a retry limit"` for a text task. See [Pool Joining](pool.md) for networks, trust and scripts.

## Setup by an Agent

Only the local user on a computer installs software on it; the hub never installs anything on a worker. A person or coding agent with a login on the worker computer can run setup non-interactively, with one approval step on the hub:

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

`--yes` accepts safe non-sudo defaults (such as installing the pinned `llama.cpp` release and picking the best-fitting GGUF quantization). It **never** runs `sudo`: if Bubblewrap, `git`, or a NixOS package is missing, `sq setup --yes` prints the exact package-manager command and exits with a non-zero code so you know a manual system step remains. Repeat `sq setup --yes` after completing that step until it prints `Everything is ready.`.

## Optional Local Worker

Save the [example configuration](configuration.md#roles) with your own absolute paths. Keep only `worker-1` for one computer. Set the file mode to `0600`. Start with one slot.

The worker checks new inputs automatically. For a manual check on a stopped worker, run `sq worker test`. Expect `PASS` after all checks. Check the named probe if a test fails. Verify that your account can use the required namespaces and GPU devices. Do not run the worker as root.

Run `sq start` to start both roles in the background. Check `sq list`. The worker requests a sleep inhibitor while working. To inhibit sleep throughout a foreground session, use `systemd-inhibit --what=sleep sq worker run` instead of starting a background worker.

## Distributions

| System | Local details |
|---|---|
| Omarchy / Arch | Install `bubblewrap`. Use the Vulkan driver for your GPU or the matching CUDA or ROCm runtime. |
| Debian / Ubuntu | Keep the multiarch libraries installed. Check [User Namespaces](#user-namespaces) on Ubuntu 24.04 and later. |
| Fedora / openSUSE | Keep the distribution's 64-bit loader and GPU libraries. Check policy logs if sandbox startup fails. |
| Alpine | Use a musl build of the server and its libraries. Run both roles in the foreground or with your service manager. |
| NixOS / Nix / Guix | Put Bubblewrap in the worker's profile. Use a real server binary with its store references intact. On NixOS check the drivers in `/run/opengl-driver`. |

The worker follows the ELF loader and library names. For plugins loaded only at run time, use a dedicated server folder or list the specific files in `extra_read_only`. Check [what the model can read](security.md#model-sandbox). The worker checks changed inputs again.

With no `XDG_RUNTIME_DIR`, the worker and hub try `/run/user/UID` and then the state directory. Keep [paths](configuration.md#paths) consistent across logins. The memory check uses Linux MemAvailable and the remaining capacity of visible memory cgroups at standard v1 and v2 mount points. It measures system memory, not GPU memory.

## User Namespaces

Run `sq worker test` as your normal user. Use a current [Bubblewrap](https://github.com/containers/bubblewrap/blob/main/bwrap.xml) with `--disable-userns`. The worker needs permission to create the sandbox. Inside it, further user namespaces must be blocked.

If the first check fails, read the error and check the kernel audit log. On [Ubuntu 24.04 and later](https://documentation.ubuntu.com/release-notes/24.04/) AppArmor can restrict user namespaces. Prefer the distribution's Bubblewrap profile. If the log names `bwrap`, ask the administrator to review a narrow [AppArmor profile](https://documentation.ubuntu.com/security/security-features/privilege-restriction/apparmor/) for the exact installed executable with the required `userns` permission. Keep the system-wide restriction. If the host denies a direct namespace check, the worker runs the same probe through Bubblewrap with nesting enabled. That control must succeed. The probe must still fail inside the normal sandbox.

A hardened kernel may disable unprivileged user namespaces. A container may disallow nesting or exhaust the namespace quota. Use a host whose policy permits these checks. Run the test again before starting. SpareQueue makes no system policy changes and offers no unsandboxed fallback.

## Test Coverage

Earlier tests used the same static amd64 binary in a rootless filesystem. The test ran queue commands, the full sandbox checks, a local text task and worker stop. A launcher used the image's dynamic shell and libraries to start the bundled fake server.

| Filesystem | Loader | Result |
|---|---|---|
| Arch Linux | glibc, merged /usr | Pass |
| Debian 13 stable | glibc, multiarch | Pass |
| Ubuntu 24.04 LTS | glibc, multiarch | Pass |
| Fedora 45 | glibc | Pass |
| openSUSE Tumbleweed | glibc | Pass |
| Alpine 3.25 | musl | Pass |
| NixOS 26.11 | glibc in the Nix store | Pass |

All rows used the same Omarchy kernel and a supplied Bubblewrap 0.13.1. They check user space and nested sandbox startup. These checks predate the narrower sysfs mounts and socket cleanup. They do not test each distribution's kernel policy, installed Bubblewrap package, GPU or real model. Test your actual worker.

## Remote Workers

On the hub, add `{"name":"worker-2","slots":1}` to `hub.workers` and restart the hub. Install a dedicated worker public key in the hub account's `~/.ssh/authorized_keys`. Use one line. Replace the example path and key. The command path must point to the installed binary on the hub.

```text
restrict,command="/opt/sparequeue/bin/sq accept worker-2" ssh-ed25519 PUBLIC_KEY worker-2
```

Keep the forced name fixed. Never authorize the same key for a shell. Use private SSH directories and key files. Disable user-controlled login hooks for this account. Keep all command startup output off standard output.

On the remote computer configure an SSH destination `hub` that selects the dedicated key. Verify the host key through a trusted channel. Use a worker-only configuration.

```json
{
  "worker": {
    "name": "worker-2",
    "hub": "hub",
    "llama_folder": "/opt/llama",
    "model": "/srv/models/local.gguf"
  }
}
```

Test and start the worker on its own computer. Check `worker-2` on the hub with `sq list`. Each start opens one SSH connection. A disconnect ends the worker. Start it again when ready. A hardware key can require a touch.

## Login Services

Use [Start at Login](desktop.md) for automatic setup. For a custom unit follow the example below.

For optional automatic startup on a systemd host, save this user unit as `~/.config/systemd/user/sparequeue-hub.service`.

```ini
[Unit]
Description=SpareQueue hub

[Service]
ExecStart=%h/.local/bin/sq hub run
Restart=on-failure
RestartSec=10

[Install]
WantedBy=default.target
```

For a local worker, copy the file to `sparequeue-worker.service`. Change the description and set `ExecStart=%h/.local/bin/sq worker run`. Set `Restart=no` on remote workers that need an interactive login. Check that the user service sees `bwrap` on its path and the same XDG folders as the shell.

Stop the foreground processes first. After a successful sandbox test, enable the roles on this computer.

```sh
systemctl --user daemon-reload
systemctl --user enable --now sparequeue-hub.service sparequeue-worker.service
sq list
```

Use `systemctl --user stop sparequeue-worker.service` before a new test. Local login services start with your user manager. They do not require a system-wide service.
