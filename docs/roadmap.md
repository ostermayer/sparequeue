# Roadmap

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Current Scope

The command line and terminal UI cover read-only reviews and text jobs. Local kinds choose from existing tools. Linux and macOS use the same queue and watch protocol.

## Linux Releases

Plan static tar archives for amd64 and arm64 with checksums and signatures. Follow with an AUR package and a Nix flake. Add deb and rpm packages later.

## CUDA Builds

`sq setup` installs the pinned official `llama.cpp` Vulkan or CPU builds on Linux and Metal builds on macOS, and `sq model ID` downloads verified GGUF models from Hugging Face or GitHub. Official CUDA builds remain on the roadmap unless Vulkan proves unusable on NVIDIA GPUs; users can point `worker.llama_folder` at a custom CUDA build today.

## Mac Desktop

A future Swift menu bar app would expose worker controls without a Dock icon. It would use Apple frameworks and read `sq watch --json` from the installed binary. A remote view would open one SSH connection with no automatic reconnect. The app would keep no keys or queue state of its own.

## Linux Desktop

The [tray icon](desktop.md) covers setup, worker controls and pool membership. The launcher actions and notifications also work on desktops without an icon host. Test more panels and desktop environments before release.

## Coding Jobs

A future coding kind could work in a private copy and return a patch for a person to inspect and apply. It would need a separate design and safety review. Version 0.1 provides no write or command tool.

## Smart Routing

Routing starts by hand: the user picks a machine or a model for a job, or sets the machine order. Each worker advertises what it offers, and the hub matches jobs to these offers. Later, when more than one machine offers to take a job, the hub will route it to the best one. It will first suggest a machine, then choose by itself. It can compare the job kind and size with each offer, such as model, context, free slots and power state. It can add what it measured itself: speed, past results and marks. A worker's own claims alone never decide. The user will see the reason for each choice and can always override it.

## Remote Installation

Each worker installs its own parts today, and the hub cannot start a download on it. Later the user can install a model on a worker from the hub, directly or through an agent that acts on the user's command. Routing, a job, its model and its code can never start an installation. The worker's owner allows this once for a hub and can withdraw it. The same checksums, limits and sandbox test apply, and the hub can never run `sudo` on a worker. This needs its own safety review.

## Large Models

Test long reviews with large contexts on several machines. Test speculative decoding with a draft model beside the main model. `worker.arguments` and `worker.extra_read_only` allow it by hand today, and `sq setup` could find the draft file itself.

## Existing Model Stores

SpareQueue discovers GGUF files in LM Studio, Hugging Face, and `llama.cpp` caches and user-added folders. Discovering models stored by Ollama (blobs addressed through manifests) is planned for later. SpareQueue always loads the model files directly inside its own sandbox rather than connecting to a running Ollama or LM Studio server.

## Daily Use

Run SpareQueue as the only queue for several local models, machines and projects before a stable release. Fix what daily use shows.
