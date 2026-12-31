# Pool Joining

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

Use pool joining to connect remote workers without SSH keys or hand-edited configuration files. Both sides use TLS 1.3 with pinned Ed25519 keys.

## Hub Setup

Run `sq invite` to create and start a background hub. Use `sq invite worker-1` to set a specific name. Send the invite privately. When the worker connects, it enters a pending list and shows a 6-digit matching code. The hub never displays that code; it shows the worker's name and address and asks you to type the code shown on the worker (3 tries, then refused; press Enter alone to leave it waiting). Ctrl-C ends the wait while keeping the invite valid until the time shown. A script receives only the token and returns immediately; approve later with `sq workers accept NAME CODE` or in `sq ui`.

## Networks

Use the same private network on both computers. The first invite offers private addresses on port 7429 and asks only when there is a choice. It prefers a VPN, then the default IPv4 LAN, then other local networks. IPv6 comes last. Other people on a shared network can reach the port and need an invite to join.

| Situation | Action |
|---|---|
| Home or office | Choose the wired or Wi-Fi address. The listener uses just that address. |
| Private VPN | Choose the VPN interface. Tailscale, Headscale, NetBird, WireGuard, ZeroTier, Nebula and OpenVPN need no special integration. |
| LAN and VPN | Set up to four addresses with `sq hub listen 10.0.0.5:7429 100.64.0.1:7429 [fd00::1]:7429`. The worker tries them in order and remembers the working one. |
| VPN starts later | Check `sq status`. The hub retries every three seconds. Local work continues. |
| Hub address changed | Set the new address with `sq hub listen ADDRESS:PORT`. Run `sq invite` and use `sq join` on the existing worker. A matching key updates addresses only. The worker keeps its name, key and settings. This uses up the invite. `sq status` names workers that still need to connect or refresh. |
| Public address inside a VPN | Use `sq hub listen --public ADDRESS:PORT` only after checking who can reach it. A wildcard bind cannot issue an invite. Disable the listener with `sq hub listen off`. |
| UFW | For a trusted interface, adapt `sudo ufw allow in on eth0 to 10.0.0.5 port 7429 proto tcp`. |
| firewalld | Check the interface zone with `firewall-cmd --get-zone-of-interface=eth0`. For a dedicated home zone use `sudo firewall-cmd --zone=home --add-rich-rule='rule family=ipv4 destination address=10.0.0.5 port port=7429 protocol=tcp accept'`. This rule lasts until reload. |
| macOS | In System Settings → Network → Firewall → Options, allow incoming connections for the installed `sq` binary. |

SpareQueue reads the local UFW enabled flag when available. It cannot see which rules apply. SpareQueue never changes firewall rules. Check the interface, zone and address before you use a suggested command.

## Invites

Each invite contains the hub address, the SHA-256 fingerprint of the hub public key, and a 192-bit random secret. An invite works once and expires after 10 minutes. The hub stores only a SHA-256 hash of the secret, compares hashes in constant time, and limits concurrent handshakes and failed attempts.

## Worker Joining

Run `sq join` and paste the invite at the hidden prompt. Confirm the address and key with the hub owner (`Join?` defaults to No; a public IP or host name asks separately with default No). The worker shows a 6-digit matching code (`Type this code on your hub: XXX YYY`) and waits visibly until you approve it on the hub, then continues to model choice and start automatically. Ctrl-C leaves the request pending so you can resume waiting later; if the hub refuses it, local pending state is removed. Until approval, the worker loads no model for that hub. The default name comes from the host name. A name in use (including another pending worker) gets a suffix such as `-2`. A named invite takes precedence.

Use `sq join -` to read one invite from standard input in a script (`--public` is required if any invite address is public or a host name). It prints the 6-digit code and waits for approval on the hub (`sq workers accept NAME CODE`). There is no automatic approval. Pass `--name worker-2` to request a name. Keep the invite out of command arguments, shell history and logs.

The worker verifies the hub key fingerprint during the TLS 1.3 handshake (`sparequeue-join-2`) before sending the secret, and presents its own Ed25519 key in TLS. Both sides run a commit-then-reveal nonce exchange (`SHA-256(nonceW)`, then `nonceH`, then `nonceW`) to compute the 6-digit code. Until approved, the worker stores only `STATE/pool/pending.json` and `pending-key.pem` (`0600`). After approval, the hub moves the entry atomically in `hub.json` and the worker writes `STATE/pool/worker-key.pem` and `joined.json` (`0600`). The private key never leaves the worker.

If a second computer tries an already-used invite before it expires, the hub alerts `"Someone used this invite: NAME from ADDRESS"` and offers to refuse it; the second user sees a hint to check the hub without details about the first.

After joining, both sides authenticate each other with pinned keys over mutual TLS 1.3. The invite becomes worthless. Above the connection, mutual TLS runs the exact same HTTP/2 tunnel as `sq accept`.

Use `sq models` and `sq model NAME` to pick a [local model](models.md). Run `sq start` when ready. Use `sq worker inactive` to unload and disconnect. Use `sq leave` to forget membership on the worker. The hub owner must still remove the enrolled name. Each name must occur in only one of the static configuration and the pool.

## Trust Disclosure

Check both directions before running jobs:

- **On the worker:** After joining, SpareQueue displays the hub address and key fingerprint and states plainly that jobs from this hub will run on your local model. The hub cannot log in to the worker or change worker settings.
- **On the hub:** When creating an invite and when a worker joins, SpareQueue states plainly that the worker will see the code of the jobs it claims. Add only computers and operators you trust with that code.

## Worker Management

A newly joined worker appears at once in `watch`, `list`, the terminal UI, and the hub log. A new worker never replaces an existing worker name.

```sh
sq workers
sq workers accept worker-1 482913
sq workers refuse worker-1
sq workers models worker-1 model-a
sq workers models worker-1
sq workers remove worker-1
```

`sq workers` lists enrolled workers and any pending join requests (name, address, remaining tries, expiry — never the matching code). `sq workers accept NAME CODE` approves a pending worker after verifying the 6-digit code shown on it; `sq workers refuse NAME` refuses it.

`sq workers models NAME [MODEL ...]` pins an enrolled worker to the listed models so it only claims those models and can resume matching paused sessions. Run `sq workers models NAME` with no models to clear the pin.

`sq workers remove NAME` asks for confirmation, deletes the worker's pinned key, closes its active connection at once, removes it from the board, and returns any active jobs to the queue. For a script, add `--yes`. A job that you sent to this worker with `--on` keeps waiting for it. SpareQueue does not send its code to a computer that you did not choose. Open the job in `sq ui` and press `m` to choose another one.

## Machine Order

The hub keeps an ordered list of machines so faster computers claim waiting work first. New machines start at the end. The order is saved in hub state (`STATE/machines-order.json`) and survives hub restarts with no configuration file needed.

```sh
sq machines
sq machines first fast-mac
```

You can also reorder machines in `sq ui` (`w` to open Machines, then `u` / `d` to move the selected machine up or down).

To send one job to a specific machine, pass `--on WORKER` to `sq review`, `sq ask`, `sq add`, or `sq retry` (or press `m` on a waiting job in `sq ui` to choose a known machine or `Any`). Only known machine names are accepted, and SpareQueue tells you if that machine is currently offline or running a different model.

A lower-ranked worker leaves a waiting job alone while a machine above it is connected, eligible (ready or able to load, free slot, not paused or on battery hold, not quarantined, matching model, enough context), and able to claim it now. To make sure no job ever stalls because of order, any eligible machine takes the job at most 10 seconds after it could first be claimed if the higher-ranked machine disappears or does not take it. Machine order never moves running work and never overrides `--on WORKER`, a saved session of a paused job, or retry worker preferences.

## SSH Alternative

You can still connect remote workers through SSH with a forced command (`sq accept NAME`) when you want zero listening ports on the hub. See [Linux Setup](setup-linux.md#remote-workers).
