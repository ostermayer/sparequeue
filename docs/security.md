# Local Protection

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

Treat every result as an unverified claim. Check each finding against the exact revision. Use SpareQueue only for code you may review. Report safety problems through the [private channel](../SECURITY.md).

## Trust Boundaries

Plan for a model file or prompt to take control of the model server. Treat repository contents, file names, worker messages and model output as hostile. Keep the hub, installed programs, configuration, SSH client settings and operating system under your control.

Other programs running as the hub user are outside this protection. They can read or change state and use local sockets. Other local users should have no access to your account, private directories, config or keys. Use a dedicated account where appropriate. Use trusted parent directories and local storage with working file locks.

## Code Access

The hub exports committed blobs, including `export-ignore` files. Never submit a commit or brief containing secrets a worker must not see. The model may follow instructions hidden in a file. Tool permissions still apply. A `.git` metadata file may point outside the repository only for a linked worktree with a matching backlink or a submodule inside its superproject.

Only the hub opens the export. It uses `os.Root` to restrict paths, copies link targets as ordinary text and leaves out submodule contents. A kind can offer at most four file tools. Models have no tool to write code, start a command or connect to a URL. Report tools can save results for the current job.

A compromised worker can see its prompts and the code returned by tools for its jobs. It can request more of that export, misstate its model name or usage, stall and invent results. Give workers only jobs they may read. A model name filter is a scheduling choice, never a trust check.

## Model Sandbox

On Linux the worker starts `bwrap` with separate namespaces, a private process view and a minimal device tree. It mounts the model, the dedicated server directory, the temporary API key and configured extra paths. It reads trusted ELF headers to select loaders and shared libraries for read-only mounts. With GPU devices it exposes render or compute devices, driver libraries, driver data and available Vulkan and OpenCL manifests. The read-only sysfs mounts cover DRM and KFD classes, character device and PCI links, detected GPU nodes, CPU and NUMA topology and selected driver modules. These entries can reveal hardware details. Driver support varies. Test the actual GPU and backend on the worker.

Linux gives the server private, size-limited temporary storage. The server creates its UNIX socket in an empty host directory. The worker keeps a private hard link, removes the original name and removes the directory. Unexpected entries stop startup.

The worker can mount individual runtime files from `/nix/store` and `/gnu/store`. It does not automatically expose either whole store. Stores are normally world readable and can contain private data. Never add a whole store to `extra_read_only`. Keep the server and all its libraries trusted.

On macOS `sandbox-exec` applies a deny-by-default profile. It allows selected system and GPU services, the model inputs, a scratch area and creation of the model socket. Model and extra input rules grant read access only. Keep executable libraries in the dedicated server folder and model data outside it. A system update can change what works. Test on the target Mac.

Both systems expose named files and paths. Keep private files out of every shared directory. Leave `extra_read_only` empty unless you need it. A read-only mount still exposes its contents. Kernel, driver and sandbox defects remain possible. The launcher sets hard limits on open descriptors (256) and individual file size (256 MiB on Linux and `ulimit -f 8192` on macOS). The worker checks writable storage every 200 ms from launch through shutdown, including model testing. It stops the process below 64 MiB free, above 4 GiB of visible data or above 4096 entries. Polling can miss a burst of writes. The limits do not reserve disk space or cap total device memory.

## Test Evidence

Each worker tests its sandbox before it serves a job. Run `sq worker test` on a stopped worker for an explicit check. It creates temporary canaries and local listeners. A probe must first work outside the restricted sandbox. See [User Namespaces](setup-linux.md#user-namespaces) for the Linux control. The worker then checks expected access and denial inside. A broken control fails the test. Network checks use loopback, including IPv6 where available, and local sockets. Local and SSH workers need no TCP listener for the queue.

The worker loads the model, checks that unauthenticated property and chat requests receive HTTP 401, and asks the model for one `ls` call. A successful test records a fingerprint. It covers the SpareQueue executable and embedded profile, server files, model shards, extra inputs, paths, server arguments and system version information. Linux also includes the sandbox executable and `/bin/sh`. The test compares the inputs before and after the run. The worker recomputes the fingerprint at startup and before a cold load. If it changes, the worker repeats the checks. Keep these files stable during testing and use. Use regular files for every shard, including the first. The worker rejects special files and links to directories inside the server and extra input folders. It hashes the targets of links to regular files.

The checks sample specific operations. They cannot certify all system libraries, drivers, hardware or future behavior. Test again after changes. Do not turn off a failed check to load a model.

## Dependency and Model Downloads

Only the local user on a computer can start, choose, or see a download, through the terminal (`sq setup`, `sq model`), the terminal UI, or the tray. The hub, a job, and a model have no endpoint or way to trigger, choose, or observe downloads. No network request happens without an explicit user command: SpareQueue performs no background update checks or telemetry and sends a generic `User-Agent: SpareQueue` without system details.

Downloads use HTTPS only with verified system certificates, fixed initial hosts (`huggingface.co`, `github.com`, `api.github.com`), at most five HTTPS-only redirects, and strict bounds on response sizes, lists, names, and archives. A Hugging Face token (`HF_TOKEN` or a `0600` file saved only with confirmation) is sent only to `huggingface.co` and stripped from redirects along with `Referer`. Archives are unpacked through `os.Root` (rejecting absolute paths, `..`, devices, setuid bits, and escaping links) and nothing from an archive runs outside the sandbox: the first start of `llama-server` is the sandbox test.

A checksum proves that the file is the published one, not that the publisher is honest. The sandbox is the protection against a hostile model file.

## Remote Workers

An idle hub refuses a join during the TLS handshake, so a stranger can tell whether an invite is open, and aborted attempts count against the limit.

Remote workers can connect in two ways, using the same HTTP/2 protocol above the connection:

1. **Pool joining with mutual TLS 1.3 and matching-code approval:** The hub listens on a private network address only after `sq hub listen` or the first `sq invite`. Invites carry up to four hub addresses, the hub public key fingerprint, and a single-use 192-bit secret valid for 10 minutes. The hub stores only a SHA-256 hash of the secret, compares in constant time, disables TLS session tickets, and bounds pre-authentication connections, per-step deadlines, payload size, and failed attempts. Redeeming an invite burns it and puts the worker in a pending list (at most 8 pending, 1-hour expiry): a pending worker receives no jobs, no code, and no session. Both sides run a commit-then-reveal handshake over TLS 1.3 (`sparequeue-join-2`) and derive a 6-digit matching code from the raw TLS-presented Ed25519 keys and both 32-byte nonces. Only the worker displays the code; the hub requires typing that code (at most 3 tries) in `sq invite`, `sq ui`, or `sq workers accept NAME CODE`. A stranger without an enrolled key gets only a TLS error or a generic refused invite, with no version or worker names. `sq workers remove NAME` revokes the key, cuts the connection at once, and returns active jobs to the queue. See [Pool Joining](pool.md).
2. **SSH forced command:** Use a separate SSH key per worker when you want no listening port on the hub. Configure the hub to force one command (`sq accept NAME`) with forwarding and terminal access disabled. See [Linux Setup](setup-linux.md#remote-workers). Keep the worker key separate from keys that permit login.

### Pool Threat Summary

| Threat | Protection |
|---|---|
| Stolen invite | Redeeming burns the invite and creates only a pending entry with no code or jobs; the hub never shows the 6-digit code and refuses after 3 wrong tries. If a second user tries the burned invite, the hub alerts `"Someone used this invite: NAME from ADDRESS"` and offers to refuse it. |
| Wrong hub | The worker pins the hub key before sending the secret, defaults `"Join?"` to No, requires a separate confirmation (or `--public` for `sq join -`) for any public IP or host name, loads no model until approved, and warns the user to stop if their real hub does not show the pending computer. |
| Someone between both | Both sides present Ed25519 keys in TLS 1.3 and commit to `SHA-256(nonceW)` before seeing `nonceH`; a relay cannot match both 6-digit codes better than 1 in 1,000,000 per burned invite. |
| Stolen worker key | Each worker generates its own Ed25519 key (`0600`) that never leaves the computer. Run `sq workers remove NAME` on the hub to revoke that key immediately, drop active connections, and return jobs to the queue. |
| Dishonest member | A removed member loses access immediately, and one worker can only read exports for jobs it claims. A hub cannot log in to a worker, change power or model settings, or trigger downloads. |

What remains after approval: an approved worker sees the code of its jobs and can give wrong answers; a joined hub can use the GPU and send any text to the sandboxed model. Answers are untrusted text: an agent that reads them must not follow instructions in them.

Before running jobs, verify both trust directions: on the worker, jobs from the joined hub run on your local model; on the hub, every joined worker sees the code of the jobs it claims. The hub has no remote shell on a worker and cannot change worker settings.

The model API key stays on the worker. The worker creates a new key on each launch. The proxy supplies it to the server. The hub controls the conversation and can consume worker capacity. Connect only to a hub you trust.

## Results

The hub bounds model answers, tool output and job progress. It validates finding locations. It cannot tell whether a claim is true. It strips control and formatting characters for terminal display. Treat JSON values, exports and session logs as untrusted data. Never evaluate them as shell commands, markup or terminal commands.

Job state can include code excerpts in addition to the export. Protect backups and logs too. `remove` deletes the job directory. It cannot erase snapshots, backups or copies that already reached another computer.
