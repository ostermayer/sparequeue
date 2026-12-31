# Decisions

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Standard Library

Go provides HTTP/2, rooted file access and the terminal primitives. One binary covers both roles. We keep the module free of third-party packages and build with cgo off.

## Worker Connection

A forwarding key could reach other UNIX sockets of the hub user. Instead, a forced command names one worker. It carries HTTP/2 streams on SSH standard input and output. The local HTTP server permits simultaneous reads and writes so an early reply leaves the upload intact.

The worker opens one connection. An SSH login can need a hardware key, so the worker never retries SSH automatically. A joined worker uses mutual TLS and retries a lost connection after ten seconds.

## Model Access

The worker makes a fresh key for each server start. It keeps that key out of the hub protocol. The hub sends the expected model name with each chat request. A replacement worker with a different model declines it.

## Job Records

We read Git blobs directly. This includes committed files marked `export-ignore` and avoids working tree filters. A regular file holds each link target.

Kinds choose from fixed capabilities. We copy a kind at submission so later edits leave queued work unchanged. A model submits structured tool calls. Saving each finding immediately preserves partial work when a later step fails.

## Recovery

A single log records answers and replies for each session. Live execution and replay apply the same events. Separate marks let a person check claims during work. A crash releases locks. The next hub reconciles completed logs with queue state.

## Sandbox Checks

Probes use the same paths inside and outside the sandbox. A working outside control rules out a broken probe. Network checks use local listeners. The proof includes the model contents because a replacement can retain a timestamp and size.

## Local Interface

The hub runs in the foreground. The worker starts a detached process with its own session. Login services supervise the worker directly. Closing the terminal leaves the worker running. The terminal and JSON stream read the same snapshots. Neither needs a browser, a TCP listener for control or a second copy of queue state.

The Linux launcher opens the tray icon. The icon starts with the graphical session because the user service can start before the session bus exists. A single bus name prevents duplicate icons. A small standard library client handles the required StatusNotifierItem and D-Bus menu messages. It limits headers to 16 KiB and bodies to 1 MiB.

## Power Decisions

Only the worker reads the local supply and accepts answers. A pause leaves the proxy online so the hub can distinguish a stopped stream from a failed attempt. The hub saves the model name with the waiting job before releasing its lock. A matching name alone gives a new worker no access to a previous conversation.

## Terminal Setup

A private control socket tells the launcher when a detached hub or worker is ready. Both use the installed executable and the same foreground services as login startup. A terminal waits for the receipt of its own invite. The random receipt is independent of the invite secret. A pipeline gets one token without prompts.

The hub listens only on chosen addresses. Each listener retries independently because VPNs and wireless links can start late. A worker tries the addresses in order and checks the pinned hub key before it sends the invite. An enrolled worker can prove its identity to the same hub and update the addresses without taking a second slot. This uses up the invite.

## Pinned llama.cpp Releases

`sq setup` downloads one pinned `llama.cpp` release whose asset names, byte sizes, and SHA-256 digests are compiled into `internal/setup/releases.go` (updated explicitly with `go run scripts/update-llama.go VERSION`). SpareQueue never resolves `"latest"` at run time: pinning keeps installations reproducible, prevents unreviewed upstream changes or silent rollbacks from landing on workers, and avoids unprompted API lookups when checking status. Each new version unpacks into `STATE/llama/VERSION` and replaces the previous managed version only after passing the sandbox test.
