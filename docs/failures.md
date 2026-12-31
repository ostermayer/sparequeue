# Failure Handling and Recovery

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

No work ends, hangs, or degrades in silence. When an attempt fails, the hub classifies the reason with a fixed code, inspects machine and job history without invoking a model, retries where recovery can help, and alerts you only when human action is needed.

## Failure Table

| What happened | Code | What SpareQueue does | What you do |
|---|---|---|---|
| Worker disconnected mid-turn | `worker_lost` | Moves the job at once to another eligible machine, or waits for this worker if none exists | Wait for the other machine, or check the disconnected worker with `sq workers` |
| Model server crashed | `model_crashed` | Moves the job at once to another eligible machine; quarantines a machine after 3 consecutive failures across at least 2 jobs | Check worker logs or restart the worker; run `sq workers resume NAME` |
| Answer cut off at output limit (`finish_reason: "length"`) | `cut_off` | Retries once on the same machine from the saved session with a short hint for a concise answer, then tries another machine | If it still fails, shorten the brief or check `sq show NAME` and run `sq retry` |
| Invalid stream or unknown `finish_reason` | `wrong_format` | Retries once on the same machine with a short format hint, then tries another machine | Inspect `sq show NAME` or try another model with `sq retry NAME --model MODEL` |
| Model stalled past idle timeout | `no_progress` | Retries once on the same machine from the saved session, then tries another machine | Check machine load or try another machine with `sq retry NAME --on WORKER` |
| Prompt exceeded model context window | `context_full` | Retries on a connected machine with a larger context; an unknown worker context counts against that worker so another able machine can continue; fails when no larger-context machine exists | Connect a machine with larger context or shorten the brief, then run `sq retry NAME` |
| Job hit step, token, repeat, or hint limit | `limit_reached` | Repeated tool calls count against the worker so another able machine can continue; otherwise ends the job without automatic retries so budgets are not spent twice | Inspect `sq show NAME` or raise hub limits before `sq retry NAME` |
| Worker sandbox check failed | `sandbox_failed` | Moves the job at once to another eligible machine; counts toward machine quarantine | Run `sq worker test` on that computer, then `sq workers resume NAME` |
| Worker reported a local problem | `machine_problem` | Moves the job at once to another eligible machine; counts toward machine quarantine | Check the worker and run `sq workers resume NAME` |
| Power pause, busy slot, model switch, deliberate stop, or hub restart | `power`, `stopped` | Keeps session progress and spends no retry; after three deliberate stops on one job by one worker, that worker yields to another able machine | No action needed |
| Any other unexpected error | `other` | Records sanitized detail and retries within the 3-try limit | Inspect `sq show NAME` |

## Retry Rules and Budgets

- **Automatic limit:** A hard limit of at most `attempts` automatic retries after the first try per job across all machines and restarts (default `3`), with growing waits when waiting on the same machine.
- **Persistent counters:** The retry count survives progress between crashes and survives hub restarts.
- **Shared budgets:** Step and token limits remain shared across retries and model switches. Incomplete output consumes reported tokens with an estimated minimum, and partial tool calls never enter session replay. Findings already saved in earlier sessions stay visible and are not counted twice.
- **Model pinning:** A job with a requested model never switches models automatically.
- **Manual retries:** Run `sq retry NAME [--on WORKER] [--model MODEL]`, or open a failed job in `sq ui` and press `t` (Try Again) or `x` (Try on Another Machine). A user-chosen `--on WORKER` holds until the job finishes or you change it; if that machine is away, the queue displays `waits for WORKER`.

## Bad Machine Quarantine

Three machine failures in a row across at least two different jobs (with no completed job between them) mark that machine as `problem`. The hub stops sending it work until you run `sq workers resume NAME`, or until it goes offline (`gone`) and then stays continuously connected and `available` or `asleep` for 10 minutes without interruption. Loading a model or flapping connections never clear quarantine early.

If the quarantined machine is the only machine, waiting jobs stay queued instead of failing, and the hub alerts you.

## Notifications and Incomplete Results

- **During retries:** The job stays in **Now** or **Next** with its retry status (`Trying again on worker-1 (2 of 3): ...`). `sq wait` keeps waiting and writes each status change to stderr. No desktop notification fires while automatic recovery is underway.
- **When attention is needed:** A permanently failed job, a `problem` machine, or a job with no able machine for 10 continuous minutes (excluding paused hubs and machines that are loading or busy) sets hub attention (`Problem` tray icon, fixed-text notifications such as `"A job failed. Open SpareQueue for details."`, top line of `sq ui` and `sq status`, and `attention` in `sq watch --json`). New failures within 10 minutes join into one notification; later new failures notify again; the same failure never notifies twice across hub restarts.
- **Persistence:** Attention and quarantine state are saved in `STATE/hub-alerts.json` (a damaged file is moved aside with one log line), so missed problems remain visible after restarts until resolved. Opening all failed jobs (`Enter` in `sq ui` or `sq show NAME`) clears the failed-job `Problem` state.
- **Incomplete findings:** Findings saved before a job fails remain visible and are labeled `incomplete`. A failed or cut-off review never appears as `"0 findings"`.
