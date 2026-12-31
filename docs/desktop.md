# Desktop

SpareQueue is a multi-machine queue for local models. Each computer with a free GPU takes the next job and reports its work back to the hub.

## Linux Icon

On Omarchy, open **SpareQueue** from the application launcher. Click its icon in the bar. Other Linux desktops with a system tray use the same menu. The [launcher installation](#terminal-commands) is a one-time step.

### First Start

1. Copy the invite from the hub owner. Click **Join with Invite**. Open the menu again. Check the hub address and SHA-256 key fingerprint with the owner. Choose **Confirm** within two minutes. The tray displays a 6-digit matching code and polls until the hub approves it.
2. On the hub, enter that 6-digit code in `sq invite`, in `sq ui` (via the hub tray's **Approve** button), or with `sq workers accept NAME CODE`. Jobs from this hub will run on your local model.
3. Choose **Select Model** (or install `llama.cpp` from the tray menu or with `sq setup` and `sq model ORG/NAME`). A check mark identifies the selected model. **Fits** compares the file size with free system memory. GPU memory and the space for context can limit the model too.
4. Turn on **Available**. The worker checks new inputs in the background. The first job loads the model. By default, two idle minutes release its memory.

The menu shows the next missing step, an **Install llama.cpp** button when a compatible release exists, and the web address of this guide. Click the guide line to open it with `xdg-open` if available.

Install [Bubblewrap](setup-linux.md) with your package manager and let **Install llama.cpp** or `sq setup` install a verified build of [llama.cpp](models.md) (or point `worker.llama_folder` at your own build). SpareQueue stores downloaded models under `STATE/models` and also finds existing local models. The default [state folder](configuration.md#paths) is `~/.local/state/sparequeue`.

### Worker Controls

The icon changes shape with the state. Open the menu for **Inactive**, **Available**, **Loading**, **Working**, **Paused** or **Problem**. During work it shows a job name and elapsed time. A pause shows the reason.

- Clear **Available** to disconnect and unload the model. Changing the model also makes the worker inactive.
- **Pause** unloads the model and keeps the connection. A manual pause holds until **Resume**. Resume also permits work on battery until the supply changes. The charge and mains limits still apply.
- **Power** sets the [battery rules](power.md). Answer a power question in the menu or from an interactive notification. Without a listener the worker pauses.
- **Pool** shows the joined hub and its key fingerprint. **Leave** disconnects and forgets local membership. Ask the hub owner to remove the worker there too.
- **Start at Login** starts the worker and icon at the next graphical login. On a computer with both roles, it switches the hub and worker together. The check mark appears only when both are enabled. The default is off.
- **Open Details** opens the [terminal UI](ui.md). Closing that window leaves the worker running.
- **Quit** stops the local worker, unloads the model and closes the icon. A running hub stays up.

### Hub Controls

On a running hub, **Pool → Invite a Computer** copies a [single-use invite](pool.md) to the clipboard. Send it privately. It expires after ten minutes. When the worker redeems it, **Pool → Pending Approval** lists the request with **Approve in Terminal** (opens `sq ui` to type the 6-digit matching code, or run `sq workers accept NAME CODE`) and **Refuse**. The worker will see the code of the jobs it claims. Invite only people you trust with that code.

Open **Pool → Workers**, choose a joined computer and click **Remove**. Open the menu again and confirm. The hub closes the connection and takes back any active jobs. On a hub without a local worker, **Start at Login** controls the hub.

### Desktop Support

Use `wl-clipboard` on Wayland or `xclip` or `xsel` on X11. **Join with Invite** reads the clipboard on request. After a successful join, SpareQueue checks again and clears it only if it still holds that invite. If it cannot read the clipboard, it can ask you to paste the invite in a Zenity or KDialog window.

On plain GNOME, enable **AppIndicator and KStatusNotifierItem Support**. If the tray host is missing, SpareQueue sends one notice through `notify-send` when available. You can still use the launcher's **Start**, **Pause**, **Stop** and **Open** actions. A pool worker can use these actions without a configuration file. **Open** uses `xdg-terminal-exec` or a local terminal emulator. Notifications use fixed messages and local power readings.

## Terminal Commands

After [Linux setup](setup-linux.md), run `sq desktop install` to add the launcher and icon under `XDG_DATA_HOME` (normally `~/.local/share`). You can also start the icon directly with `sq tray`. A second instance exits. The launcher and login files use the absolute path to the binary. Reinstall them if you move it. Use `sq desktop remove` to remove the launcher and its icon.

| Command | Effect |
|---|---|
| `sq start` | Start the configured hub, worker or both in the background |
| `sq status` | Show local state and the next step |
| `sq pause`, `sq resume` | Pause or resume both roles. A paused hub lets active jobs finish |
| `sq worker inactive` | Unload and disconnect |
| `sq stop` | Stop both local roles |
| `sq ui` | Open Details in this terminal |

Enable each role separately with `sq worker login on` or `sq hub login on`. Use `off` to remove its startup files. These commands print the paths they manage. Linux uses a systemd user service where available and XDG autostart elsewhere. Worker login also adds an XDG autostart entry for the icon. Changes take effect at the next login.

## macOS

Follow [macOS Setup](setup-macos.md). Use the worker commands above and `sq ui`. The login commands write LaunchAgents for your account. The Go binary does not include a Mac menu bar app.
