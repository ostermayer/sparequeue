# Overview and History

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Overview

SpareQueue shows work in three groups (`Now`, `Next`, `Done`) in the same order across `sq ui`, `sq list`, and the tray icon. `sq status` prints local service status, problem attention, and the next step.

On the hub:

- **Now**: running jobs with worker, model, elapsed time, and findings so far, plus paused jobs with the pause reason.
- **Next**: waiting jobs in run order, noting `"waits for model X"` when no worker fits.
- **Done**: ended jobs with the newest first, result summary, age, and `"new"` until a person opens the job.

On a worker, the same three groups show only this computer:

- **Now**: the job running on this computer.
- **Next**: `"The hub decides"`.
- **Done**: recent local job facts for this computer.

Empty groups take one line with the next useful command.

## Rolling Retention

Only ended jobs (`done` and `failed`) belong to history. SpareQueue never clears waiting, running, or paused jobs automatically or during a manual clear.

By default, the hub removes each ended job 7 days after it finishes. The age limit rolls per job rather than wiping history on a fixed weekday.

A second default limit caps total history storage at 5 GB. When history passes the space limit, the hub removes the oldest ended jobs first. Whichever limit comes first triggers removal.

To prevent a freshly finished large result from vanishing before anyone reads it, the space limit never removes a job that ended less than 24 hours ago and has not been opened. While those fresh unopened jobs keep storage above the limit, the history view shows `"Over the limit: N new results are kept until you open them or for 24 hours."`. Manual clearing (`Clear Now` or `sq history clear`) still removes them.

The hub checks history at startup, every hour, and after each job ends. It writes one line to the hub log for each cleared job:

```text
Cleared history job review-auth (age).
Cleared history job review-cache (limit).
```

If `STATE/history-settings.json` cannot be read, the hub logs the error and the UI displays the error instead of pretending defaults were saved.

## Unseen Results

A finished job stays marked `"new"` until a person opens it with `Enter` in `sq ui` or runs `sq show NAME`.

Machine reads with `sq show --json NAME` do not mark a job as seen.

Unopened results still expire under your retention limits. When an age limit is active, an unopened job displays `"clears tomorrow"` during its final 24 hours before removal.

## Commands

Manage retention settings and clear history from the command line, the settings screen in `sq ui`, or the `History` menu in the tray.

| Command | Action |
|---|---|
| `sq history` | Show current retention settings, ended job count, unseen count, and disk usage |
| `sq history keep 7d\|forever [--yes]` | Set age retention (`1d`, `7d`, `30d`, any positive day count, or `forever`) |
| `sq history limit 5GB\|off [--yes]` | Set total history size limit (such as `500MB`, `5GB`, `10GiB`) or `off` |
| `sq history clear [--all] [--yes]` | Delete all ended jobs now |

`sq history clear` prints the job count, total size, and number of unopened results before asking to confirm. Changing `keep` or `limit` to a value that would clear jobs right away also asks to confirm (default No). Pass `--yes` in scripts to skip the prompt. Pass `--all` with `clear` to also reset archived model counts.

## Worker History

A worker records minimal local facts in `STATE/worker-history.json`: job name, kind, model, start time, end time, duration, and outcome (`ended` or `interrupted`).

With permanent retention (`keep_days: -1`), worker history has no age or entry-count limit; only a safety cap of 8 MiB of stored JSON applies so the status reply stays bounded. A settings read error never removes worker history entries.

A worker never stores code, prompts, briefs, or model results.

Hub and worker history stay strictly separate. A worker cannot read or clear the hub queue or hub history. The hub cannot read or clear a worker's local history.

## Model Counts

Model mark totals (`jobs`, `real`, `wrong`, `good`, and `bad`) stay after jobs clear. SpareQueue saves archived totals in `STATE/model-counts.json`.

This file holds only per-model numbers. It never contains job names, file names, briefs, or results.

`sq history clear` keeps model counts without extra prompts. Run `sq history clear --all` to reset archived model counts too.

## Safe Removal

Clearing a job removes its exported code tree, brief, session logs, text result, marks, and seen marker.

Before removing a job folder, SpareQueue takes the job's exclusive lock, verifies that the job is still ended, and checks that `STATE/model-counts.json` is readable and writable (moving a damaged counts file aside with one log line). Interactive clearing in the CLI, terminal UI, and tray removes only the confirmed results whose end times are unchanged; jobs that finish or are retried after the prompt stay in the queue.

Removal writes the job's verdict counts into a temporary `.removed-*` directory inside `STATE/jobs`, renames the job folder into it, updates `STATE/model-counts.json`, and deletes the temporary directory. If the hub crashes between the rename and updating model counts, startup recovery applies the saved counts once before cleaning the `.removed-*` folder.

When a job ends, SpareQueue records its directory size in `state.json` so periodic status and UI refreshes do not walk job exports on disk. Disk usage checks and folder removal never follow symlinks outside the job folder.

## Backups and Snapshots

Clearing history deletes files from SpareQueue's state directory only. It does not erase copies stored in system backups, disk images, or filesystem snapshots (such as ZFS, Btrfs, or Time Machine).
