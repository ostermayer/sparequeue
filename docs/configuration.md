# Configuration

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

Run `sq invite` or `sq join` for automatic setup. Edit the file only for options such as a local worker on the hub, a custom server path or SSH. Run `sq stop` before you edit and `sq start` afterward.

## Paths

| Name | Linux default | macOS |
|---|---|---|
| `CONFIG` | `~/.config/sparequeue` | `~/Library/Application Support/sparequeue` |
| `STATE` | `~/.local/state/sparequeue` | `CONFIG` |
| `RUN` | `$XDG_RUNTIME_DIR/sparequeue` | `CONFIG/run` |

Linux uses `XDG_CONFIG_HOME` and `XDG_STATE_HOME` when set to absolute paths. Without a runtime directory it tries `/run/user/UID/sparequeue`, then `STATE/run`. Use the same environment for a service, its commands and SSH sessions. Keep socket paths within 103 bytes.

Put one JSON object in `CONFIG/config.json`. Use mode `0700` for private directories and `0600` for the file. The configuration and local kind files must be regular files owned by your user. The worker and hub reject final symlinks and files that other users can write. Unknown fields, trailing data and files over 1 MiB cause errors. Use absolute file paths. JSON strings do not expand `~` or shell variables.

## Roles

Include `hub`, `worker` or both. For a local worker, omit `worker.hub` and list its name on the hub. Pool workers use `pool_only: true` and save the pinned hub key separately. An SSH worker uses an SSH destination. Here the hub also runs `worker-1`.

```json
{
  "hub": {
    "workers": [{"name":"worker-1","slots":1},{"name":"worker-2","slots":2}],
    "limits": {"attempts":3,"min_reads":5}
  },
  "worker": {
    "name":"worker-1",
    "llama_folder":"/opt/llama",
    "model":"/srv/models/local.gguf",
    "context":32768,
    "slots":1,
    "arguments":[],
    "extra_read_only":[],
    "min_free_memory_gib":8,
    "mains_power_only":false,
    "sleep_minutes":0
  }
}
```

Job, worker and kind names use 1 to 63 lowercase ASCII letters, digits or hyphens. Start with a letter or digit. Worker names must be unique on a hub. Each side defaults to one slot and allows up to 64. Match the hub count to the worker capacity.

## Worker Settings

| Field | Meaning |
|---|---|
| `name` | Configured worker name |
| `hub` | SSH destination such as `hub`, empty for a local worker |
| `llama_folder` | Dedicated directory with `llama-server` and its libraries |
| `model` | GGUF file or first shard. The base name without `.gguf` identifies the model |
| `model_folder` | Folder for `sq models`. Defaults to the selected model’s folder |
| `pool_only` | Require a joined hub. A fresh installation uses this mode |
| `idle_minutes` | Unload the server this many minutes after the last job. Default 2. Zero unloads at once |
| `context` | Tokens per slot, default 131072. The server gets the product of context and slots |
| `arguments` | Extra server arguments, one string per argument. The worker appends its own |
| `extra_read_only` | Additional files or directories visible to the model. Leave empty when possible |
| `min_free_memory_gib` | Required free memory before loading, default 0 |
| `mains_power_only` | Require AC power during tests, loading and work. Unknown power on a laptop counts as battery. Default false |
| `on_battery`, `on_power`, `start_on_battery`, `min_battery`, `ask_seconds` | See [Worker Power](power.md) for defaults and choices |
| `sleep_minutes` | Ask the server to release idle memory after this many minutes. Zero leaves the setting off |

## Hub Limits

Omit a limit or use zero for its default. Negative values fail. The hub keeps findings if a job fails.

| Field | Default | Scope |
|---|---:|---|
| `attempts` | 3 | Maximum automatic retries per job after the first try, across all machines (see [Failure Handling](failures.md)) |
| `steps` | 400 | Model answers per run |
| `repeats` | 20 | Identical function and arguments in one session |
| `tokens` | 1000000 | Generated tokens per run |
| `answer_kib` | 1024 | Answer content, reasoning and tool calls in KiB |
| `idle_minutes` | 60 | Time without new answer content |
| `min_reads` | 5 | Distinct successful file tool calls before a findings session can finish |

A model switch shares step and token budgets. Token counts use reported completion usage or a byte estimate when usage is absent. They are approximate. A retry after a completed session starts a new run. A retry after lost connections can resume unfinished work.

Restart a role after manual file edits. The worker checks changed inputs automatically.
