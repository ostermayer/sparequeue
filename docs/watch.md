# Watch Protocol

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Stream

Run `sq watch --json`. Each UTF-8 line contains one JSON object. Standard error carries diagnostics. Read complete lines and discard any truncated tail. Treat decoded strings as untrusted plain text. Never send raw fields to a terminal.

The first snapshot emits existing jobs, model counts and a status record. Apply each later record as a replacement for its key. The source polls roughly once a second. It may combine rapid changes. A status record also appears about every 30 seconds. After a disconnect, start with an empty view and read a fresh snapshot. There is no event history or sequence number.

Each line has `version` and `type`. Version 1 permits additions only. Ignore unknown fields and new record types. Stop if the version is unsupported. Times use RFC 3339 with optional fractional seconds.

## Records

| Type | Fields | Action |
|---|---|---|
| `job` | `job` | Insert or replace one job by name |
| `removed` | `name` | Remove that job |
| `models` | `models` | Replace the whole array of model counts |
| `status` | `time`, `role`, `running`, `machines`, `attention` | Replace local service status, machines, and optional hub `attention` state (omitting `attention` clears any previous alert; stall checks use the hub's saved timer and model allowances) |

```json
{"version":1,"type":"models","models":[]}
{"version":1,"type":"status","time":"2026-01-01T00:00:00Z","role":"worker","running":false,"machines":[{"name":"worker-1","model":"local","state":"inactive","jobs":[]}]}
```

## Machines

`role` is `hub` on a hub, including a combined installation. Here `running` means the hub answered. A worker-only installation uses `worker`, shows itself and has no queue. Here `running` means the worker answered and its phase is not `inactive`. A paused worker still counts as running. During shutdown the stream can show the service as stopped and continue through a restart.

Each machine has `name`, `model`, `state` and `jobs`. States are `inactive`, `available`, `loading`, `working`, `paused`, `problem` and `gone`. Older workers may also send `starting`, `ready` and `asleep`. Model names can be empty. Active jobs have `name`, `since`, `steps`, `tokens` and `speed` in generated tokens per second for the last answer. A worker-only view sets unavailable counters to zero.

## Jobs

`sq show --json NAME` prints the same job object without the record wrapper.

- Required fields are `name`, `kind`, `added`, `phase` and `sessions`. Optional fields are `revision`, `wanted_model`, `reason`, `retry_status`, `diagnosis`, `next_step` and `tries` (structured failure history per attempt; see [Failure Handling](failures.md)).
- The phase is `waiting`, `done` or `failed`. Match a waiting job to a machine's jobs to show active work.
- Sessions have `number`, `model`, `steps`, `tokens`, `speed`, `started`, `last`, `ended` and `findings`. A session may include `problem`, `checked`, `text`, `verdict` and `note`. Treat a null findings list as empty.
- Findings have `id`, `number`, `severity`, `title`, `file`, `line`, `details`, `evidence`, `suggestion`, `verdict` and an optional `note`. The ID joins the session and finding numbers, for example `1.2`. Checked places have `file` and `notes`.
- Verdicts start at `unchecked`. A finding takes `real` or `wrong`. A text takes `good` or `bad`.

## Model Counts

Each entry has `model`, `jobs`, `unchecked`, `real`, `wrong`, `good` and `bad`. A job counts once for each model that worked on it. Results include earlier sessions and retries. Use the [normal commands](../README.md#commands) for changes. The stream is read-only.

## Local Power

When a local worker exists, the status record includes `local.power` with `has_battery`, `on_battery`, `percent` (−1 if unknown) and `settings` from [Worker Power](power.md). An open `question` adds `id`, `prompt` and an RFC 3339 `deadline`. Discard the question when its ID changes or its deadline passes. The stream alone does not register a listener. An interactive client polls `GET /observe` on the private worker socket each second. The registration lasts four seconds.

## Local Worker

A status record on a worker or combined installation includes `local`. It contains `name`, `model`, `state`, `phase`, optional `detail`, `loaded`, `hub`, `started`, `manual_pause`, `power` and `models`. The optional `jobs` array gives each current job's `name` and `since`. A model has `name`, `size_bytes`, `fits` and `selected`. Show the first item of `missing` for the next setup step. A joined worker includes `joined` with `worker_name`, `hub_address`, `hub_fingerprint` and `joined` time.

Display `phase` as Inactive, Available, Loading, Working, Paused or Problem. Use `detail` for check progress, pause reasons and errors. `hub` indicates a local offer or remote contact. An available worker can have `loaded` false. The control process can stay up while the worker is inactive.

## Worker Socket

Use HTTP on `RUN/worker.sock` on this computer only. Start `sq worker control` if the socket is absent and your app needs to manage an inactive worker. That command stays in the foreground. The other commands start it when needed. GET requests return JSON. POST requests take a JSON object where shown and return 204 on success except for Join. Treat error text as untrusted.

| Method and path | Body or result |
|---|---|
| GET `/status`, `/observe` | Local worker object. Only observe registers for questions |
| GET `/models` | Array of model choices |
| POST `/join` | `{"invite":"…","name":"worker-1","public":false}` returns `JoinResult`: `{"pending":…}` with the 6-digit matching code for a new join awaiting hub approval, or `{"joined":…}` for an address refresh. Name and `public` are optional; `public:true` is required for public IPs or hostnames. Show the hub and explain that its jobs use this model |
| POST `/join/poll` | Polls a pending join request. Returns `{"status":"pending"}` or `{"status":"approved","joined":…}` on approval, or HTTP 400 on refusal or unknown request |
| POST `/leave` | Disconnect and remove local membership and any pending join |
| POST `/model` | `{"name":"local"}` selects a listed model (by path or unique name) and returns to Inactive when switching models |
| POST `/models/add` | `{"path":"/path/to/file-or-dir"}` registers a local `.gguf` file or folder for discovery |
| POST `/models/remove` | `{"name":"local"}` deletes a SpareQueue-downloaded model (never external files) |
| POST `/setup` | Starts a background server install (`{"server":true}`), model download (`{"id":"…","revision":"…","name":"…","token":"…","unverified":false}`), or local model activation (`{"path":"…"}`) |
| POST `/setup/cancel` | Cancels an active setup download or test |
| POST `/available` | `{"available":true}` starts checks. Send false or POST `/inactive` to unload and disconnect |
| POST `/pause`, `/resume` | Pause until the user resumes. Resume permits work on battery until the supply changes. The [charge and mains limits](power.md) still apply |
| POST `/power` | One or more settings, such as `{"min_battery":50}` |
| POST `/power/answer` | `{"id":"…","choice":"continue"}`. Other choices are `pause`, `always-continue` and `always-pause` |
| POST `/stop` | Request shutdown. The CLI also waits for worker exit |

Read an invite from standard input for `sq join -`. Keep it out of arguments and logs. Use `sq models`, `sq model NAME`, `sq start`, `sq worker inactive` and `sq leave` for command-line control.

## Local Hub Control

Use the private `RUN/hub.sock` socket. `GET /paused` returns a boolean. `POST /pause` blocks new claims while current work finishes. `POST /resume` allows new claims. `POST /pool/resume?name=NAME` clears a quarantined machine's problem state. `GET /network` lists each configured address with its active and blocked flags. `POST /stop` starts a clean shutdown. Use `sq status` for a short summary.

## Worker Reports

The private worker control socket includes `history` with local job facts. A worker records job name, kind, local model, timestamps, duration and whether work ended or was interrupted. It never returns this history to the hub. The hub can send a valid kind name in `Sparequeue-Kind` and `ended` or `interrupted` in `Sparequeue-Outcome`. Both are optional. Idle control processes exit after 30 seconds without work or an observer.

The remote status response can include the context size per slot and a fixed `reason` of `model_crashed`, `sandbox_failed`, `machine_problem`, `power`, or `stopped`. A failed chat can carry the same code in `Sparequeue-Reason`. A manual pause has no failure code. Diagnostic details stay local.
