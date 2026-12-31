# Terminal UI

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

`sq` opens the terminal interface on a configured hub or worker. `sq ui` opens it directly. The UI uses no browser, no HTTP port, and no external libraries.

## Screens

On the hub, the first screen shows compact machine status and three job groups in fixed order: **Now**, **Next**, and **Done**.

- **Now**: running jobs (name, worker, model, elapsed time, and findings so far) and paused jobs (who paused them and which model they wait for).
- **Next**: waiting jobs in the exact order they will run. If a job wants a model that no online machine has, the line says `waits for model X`.
- **Done**: ended jobs, newest first, with result (`3 findings`, `answer`, or `failed: reason`), age (`2m`, `3h`, `6d`), verdict marks, `new` until opened, and `clears tomorrow` on an unopened job's last day.
- **Empty groups**: each empty group takes one line with the next useful command (`sq review` or `sq ask`).
- **Machines and Models**: press `w` on the hub main screen to inspect every machine (state, model, current job, elapsed time, tokens per second) and model mark counts. Use `j` / `k` to select a machine and `u` / `d` to move it up or down in priority order (saved immediately; same as `sq machines first NAME`). Press `Esc` to return.
- **Job view**: press `Enter` on a job to inspect findings or text results. Opening an ended job clears its `new` badge (just like `sq show NAME`). On a waiting job, press `m` to choose a target machine (default `Any`). On a failed job, saved findings stay visible and marked `incomplete`, failure tries and diagnosis are shown, and `t` (Try Again) or `x` (Try on Another Machine) requeues the job. See [Failure Handling](failures.md).
- **Pool invite and approval**: press `i` on the hub to create a one-time invite and show the code-access disclosure. On the other computer, run `sq join` or press `i` in the UI. When a worker waits for approval, the hub shows an alert line; press `v` to type the 6-digit code shown on the worker (`Enter` alone leaves it waiting; `x` refuses it). The hub never displays the code.
- **History settings**: press `h` on the hub or on a worker to inspect used space, change `Keep` and `Limit`, or run `Clear Now`.
- **Help**: press `?` at any time to view keys, states, and marks. Press `?` or `Esc` to return.

On a worker, the first screen shows the same three groups for this computer, plus compact pool and power lines:

- **Now**: this worker's state (`+ available`, `~ loading`, `* working`, `= paused: <reason>`, `! problem: <what to do>`, `- inactive`), any active job with model and elapsed time, any open power question with its countdown, and the single next setup step when something is missing.
- **Next**: `The hub decides`.
- **Done**: this computer's local history (job name, kind, model, age, duration, and `ended` or `interrupted`). The worker keeps only these facts and never stores code, briefs, or results.

## Keys

| Key | Action |
|---|---|
| `Up` / `Down`, `j` / `k` | Move selection or scroll |
| `PgUp` / `PgDn` | Scroll by page |
| `Enter` | Open the selected job (marks ended job seen) or apply a setting |
| `Esc` | Return to the previous screen |
| `w` | Open Machines and Models on the hub; mark finding wrong in job view |
| `h` | Open History settings (hub and worker) |
| `r` | Mark the selected finding real (job view) |
| `g` / `b` | Mark a text result good or bad (job view) |
| `i` | Join a pool (worker; same as `sq join`) or create an invite (hub; same as `sq invite`) |
| `v` | Open pending join requests on the hub to approve by 6-digit code or refuse (`x`) |
| `l` | Leave the current pool (worker; asks first) |
| `m` | Select a local model or press `d` to download by Hugging Face / GitHub ID (worker; asks first while working) |
| `u` | Run dependency setup on a worker, or move the selected machine up in Machines view on the hub (`d` moves it down) |
| `a` | Switch worker between available and inactive (same as `sq start` / `sq stop`; asks first while working) |
| `p` | Pause or resume the worker (asks first while working; answers Pause on an open power question) |
| `o` | Edit worker power settings (`on_battery`, `on_power`, `start_on_battery`, `min_battery`, `ask_seconds`) |
| `c` / `d` / `x` | Answer an open power question (`c` also cancels an active setup download or opens Clear Now inside History settings) |
| `s` | Stop the worker (asks first) |
| `?` | Toggle the help screen |
| `q`, `Ctrl-C` | Quit |

## History Settings

Press `h` on the hub or on a worker to open **History Settings** (the terminal equivalent of `sq history`).

- **Keep**: use `Left` / `Right` to choose `1d`, `7d`, `30d`, or `forever`, then press `Enter` to save (`Esc` discards unsaved changes).
- **Limit**: use `Left` / `Right` to choose `500 MB`, `1 GB`, `5 GB`, `20 GB`, or `off`, then press `Enter` to save. If a tighter `Keep` or `Limit` would clear jobs right away, the UI shows how many and asks to confirm (default No; press `y` to save).
- **Clear Now**: asks for confirmation with the count, size, and (on the hub) how many results nobody has opened.

Only ended jobs (`done` and `failed`) clear. Waiting, running, and paused jobs stay. The space limit keeps unopened results that ended less than 24 hours ago and shows `"Over the limit: N new results are kept until you open them or for 24 hours."`; `Clear Now` still removes them. On the hub, clearing keeps model mark counts; run `sq history clear --all` to reset those too. If history settings cannot be read, the UI shows the error instead of showing defaults as saved. Clearing removes SpareQueue's job files only and does not cover backups or file-system snapshots. The hub cannot read or clear a worker's local history, and a worker cannot touch the hub's history.

## Marks

Findings start unchecked (`[ ]`). Mark each finding real (`[R]`) or wrong (`[W]`) after checking the code. Text results start unchecked (`[ ]`) and take good (`[G]`) or bad (`[B]`). Press `w` on the hub main screen (or run `sq workers` / `sq list`) to view model counts.

## Confirmations

Destructive actions ask for confirmation in the status line: `Clear Now`, saving a tighter history setting that would clear jobs now (default No: press `y` to confirm; `Enter`, `n`, or `Esc` cancels), worker `s` stop, `l` leave pool, and `a` going inactive, `m` switching models, or `p` pausing while a job runs. With no job running, `a` and model switches act at once. For other prompts, press `y` or `Enter` to confirm, or `n` or `Esc` to cancel.

## Colour and Size

The UI uses one accent colour (256-colour index 209) and never shows a state by colour alone. Every state, badge (`new`, `clears tomorrow`), and mark has text. Setting `NO_COLOR=1` or `TERM=dumb` disables all colour output.

At 80x24, all three groups (**Now**, **Next**, **Done**) stay visible at the same time, with `(+N more)` counts when rows are hidden. The layout adapts down to 40x20 and redraws on terminal resize. Over SSH, run `ssh -t hub sq ui`.

## Safety

All text from models, workers, and file names passes through `internal/text` before it reaches the terminal. Control characters, escape sequences, bidirectional overrides, and excess combining marks are removed, and every line is clipped to display width.

On exit, signal (`SIGINT`, `SIGTERM`, `SIGHUP`), or panic, the UI leaves the alternate screen, restores the cursor, and resets raw terminal mode.

## Linux Desktop Entry

Choose **Open Details** from the [tray icon](desktop.md). The launcher also offers an **Open** action.

Save this file as `~/.local/share/applications/sparequeue-ui.desktop` to launch the terminal UI from an application launcher:

```ini
[Desktop Entry]
Type=Application
Name=SpareQueue
Comment=Open the SpareQueue terminal UI
Exec=/opt/sparequeue/bin/sq ui
Terminal=true
Categories=Development;Utility;
```

For a hub on another computer, set `Exec=ssh -t hub sq ui`.
