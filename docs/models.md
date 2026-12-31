# Models

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Model Selection and Downloads

Run `sq models` to see available GGUF names, sizes, fit estimates, and where each model comes from. SpareQueue automatically looks in this user's common model folders (LM Studio `~/.lmstudio/models` and `~/.cache/lm-studio/models`, Hugging Face cache `~/.cache/huggingface/hub` / `HF_HOME` / `HF_HUB_CACHE`, `llama.cpp` cache `~/.cache/llama.cpp` / `LLAMA_CACHE`, and their macOS equivalents) with strict bounds on depth, entries, and time (2 seconds), never scanning `$HOME`, never running cache discovery as `root`, and never following symlinks outside known folders except Hugging Face cache blob links. Auxiliary `embedding`, `mmproj`, and `mtp-` draft files are skipped; if two folders hold a model with the same name, both are shown with their place.

Use `sq model /path/file.gguf` to test and select an existing GGUF file where it lives, or `sq model /path/folder` to save an extra model folder without editing `config.json`. Existing models are used in place: SpareQueue never copies, moves, edits, or deletes them, and `sq models remove NAME` refuses with a clear message for any file SpareQueue did not download. If a selected file disappears, SpareQueue says so and lets you choose again. During `sq join`, existing models appear first labeled `found on this computer`; pressing Enter selects a fitting one and runs the sandbox and tool-call test with no download. The sandbox mounts only the chosen model file(s) read-only (binding each Hugging Face cache blob under its shard name for split models) and never mounts the whole folder. The hub hears only the selected model name, never paths or other models on the computer.

Use `sq model NAME` to select a local model, or pass a remote source to download GGUF weights:

- Hugging Face repository: `sq model ORG/NAME`, `sq model ORG/NAME:QUANT`, or a `https://huggingface.co/ORG/NAME` URL.
- GitHub release: `sq model github:OWNER/REPO` or a `https://github.com/OWNER/REPO/releases/tag/TAG` URL.

Only GGUF files are downloaded (never `.safetensors`, pickle files, scripts, or repository code). Split models (`-00001-of-0000N.gguf`) are grouped together, verified part-by-part by SHA-256 and GGUF header before publication, and resumed automatically if interrupted. If a file has no published SHA-256 digest, SpareQueue says so and asks with default No (`--yes` refuses unverified downloads).

If a Hugging Face repository has no GGUF files, SpareQueue lists up to five community conversions (`base_model:quantized:ID`) sorted by downloads with their publishers and no default choice. For gated Hugging Face models, set `HF_TOKEN` or enter the token at the hidden prompt (sent only to `huggingface.co`, stripped on redirects, and saved to a mode `0600` file only if you confirm).

Downloads run in the background on the private local worker socket; closing the terminal does not stop them, progress appears in `sq status`, `sq ui`, the tray, and `sq watch --json`, and you can cancel from the UI or tray. After download, SpareQueue selects the model and automatically runs the sandbox test, including checking that the model can call tools.

### Default Quantization Rule

When choosing a default quantization for `sq model ID`, SpareQueue reserves 20% of memory (at least 1 GiB when more than 2 GiB is available) for context and KV cache. On a Linux computer with a separate GPU card whose memory can be read directly (AMD via `/sys/class/drm/card*/device/mem_info_vram_total`, or NVIDIA via `nvidia-smi` when installed), the default is chosen against GPU memory, and models that fit only in main memory are marked `fits, slow`. Otherwise (such as Apple silicon, AMD chips that share main memory, or computers without a GPU), SpareQueue uses free main memory.

Quantizations are ranked from highest to lowest (`F32`, `BF16`, `F16`, `Q8`, `Q7`, `Q6`, `Q5`, `Q4`, `Q3`, `Q2`, `Q1`, with `IQ*` at the matching bit level), breaking ties by larger file size then name. The default is the highest-ranked quantization **up to `Q8`** that fits; `F16`, `BF16`, and `F32` are only chosen automatically if no `Q8` or smaller quantization fits, or if you pick them explicitly (or link directly to a specific `.gguf` file URL).

## Server Requirements

If `llama-server` is already installed on `PATH`, Homebrew, or a distribution package and passes the sandbox test, SpareQueue uses it directly without downloading another copy. Otherwise run `sq setup` (or accept the prompt during `sq join`) to install the pinned official `llama.cpp` release into `STATE/llama/VERSION` with SHA-256 verification and atomic switch after the sandbox test passes (the previous managed version stays until the new one passes). Alternatively, supply your own dedicated server folder in `worker.llama_folder` in [configuration](configuration.md); a custom `llama_folder` always wins and is never changed by SpareQueue. Keep the model name unique across your computers.

Select a model and chat template that support structured tool calls. A server must support a UNIX socket as `--host`, `--api-key-file`, `--jinja`, parallel slots and streamed OpenAI-style chat completions. The worker checks readiness at `/health`. It expects `/props` and `/v1/chat/completions` to refuse requests without a key. Check compatibility with `sq worker test`.

## Model Identity

The base name of `/srv/models/local.gguf` gives the label `local`. Use `sq add --model local check . HEAD brief.md` to wait for it. The label must be nonempty and fit in 200 bytes without terminal controls or extra whitespace. For a split model, select the first `-00001-of-00003.gguf` shard and keep every part together. The label includes the shard suffix.

The hub matches labels. Two different models with the same label could share a conversation. Give different weights or incompatible templates different file names. The local proof checks file contents independently of the label.

## Capacity

Begin with one slot and a context that fits memory. The worker appends `-np SLOTS` and `-c TOTAL_CONTEXT`. It places your extra arguments first. Keep the hub and worker slot counts equal. The hub assigns work by slot and reported worker state. It does not measure spare GPU memory.

Set `min_free_memory_gib` for a system memory check before loading. Use `mains_power_only` on a laptop. A positive `sleep_minutes` requests `--sleep-idle-seconds` from the server. Check that your build supports this option. The next job may need time to reload the model.

## Checks

Use `sq status` on the worker. Use `sq list` on the hub. A running local worker can offer its socket while the hub is offline. If the hub shows `gone`, check the configured names and runtime directory.

A failed test revokes the old proof once testing begins. Large models take time to read and load. Stop the worker before retesting. A test with the bundled fake server exercises the protocol and sandbox only. It says nothing about model quality or GPU support.

The sandbox tool check only proves that a model can make one simple `ls` tool call. In our tests, very small models (`0.5B` and `1.5B`) passed that probe and answered short `sq ask` prompts, yet still looped on repeated tool calls during multi-step `sq review` jobs (while `Qwen2.5-Coder-1.5B` failed the tool probe altogether). Model size alone guarantees nothing; test your chosen model on a real review before relying on it.
