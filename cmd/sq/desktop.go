package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func loginArgs(c command, args []string) (command, error) {
	if len(args) != 2 || args[1] != "on" && args[1] != "off" {
		return c, errors.New("use login on or off")
	}
	c.sub, c.name = "login", args[1]
	return c, nil
}
func (c command) desktop(ctx context.Context, p config.Paths, out io.Writer) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if strings.ContainsAny(exe, "\r\n\t") {
		return errors.New("move sq to a simple path")
	}
	if c.sub == "login" {
		return login(c.action, c.name == "on", exe, out)
	}
	if runtime.GOOS != "linux" {
		return errors.New("the desktop launcher is for Linux")
	}
	switch c.name {
	case "install", "remove":
		return launcher(exe, c.name == "install", out)
	case "open":
		err := openTerminal(ctx, exe)
		if err != nil {
			worker.Notify(ctx, "Cannot open details. Install xdg-terminal-exec.")
		}
		return err
	}
	if c.name == "stop" {
		err = worker.AskStop(ctx, p)
	} else {
		var cfg *config.Config
		cfg, err = localConfig(p)
		if err == nil {
			err = c.worker(ctx, p, cfg.Worker, out)
		}
	}
	if err != nil {
		worker.Notify(ctx, "Worker action failed. Open SpareQueue for details.")
		return err
	}
	// The worker already sends the pause event, including a pause at startup.
	switch c.name {
	case "start":
		if s, e := worker.AskStatus(ctx, p); e == nil && s.Phase != "paused" && s.Phase != "problem" {
			worker.Notify(ctx, "Worker started")
		}
	case "stop":
		worker.Notify(ctx, "Worker stopped")
	}
	return nil
}

func openTerminal(ctx context.Context, exe string) error {
	for _, name := range []string{"xdg-terminal-exec", "x-terminal-emulator", "foot", "kitty", "alacritty", "gnome-terminal", "konsole", "xterm"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		args := []string{exe, "ui"}
		switch name {
		case "xdg-terminal-exec", "foot", "kitty":
		case "gnome-terminal":
			args = append([]string{"--"}, args...)
		default:
			args = append([]string{"-e"}, args...)
		}
		return exec.CommandContext(ctx, path, args...).Run()
	}
	return errors.New("install xdg-terminal-exec or open sq ui in a terminal")
}

const marker = "Managed by SpareQueue"

func checkManaged(path string) (bool, error) {
	f, err := files.OpenOwned(path)
	if err == nil {
		b, e := io.ReadAll(io.LimitReader(f, 4096))
		f.Close()
		if e != nil || !(strings.HasPrefix(string(b), "# "+marker+"\n") ||
			strings.HasPrefix(string(b), "[Desktop Entry]\n# "+marker+"\n") ||
			strings.HasPrefix(string(b), `<?xml version="1.0" encoding="UTF-8"?>`+"\n<!-- "+marker+" -->\n") ||
			strings.HasPrefix(string(b), `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><!-- `+marker+" -->")) {
			return false, fmt.Errorf("another file exists at %s", path)
		}
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func managed(path, content string, on bool, out io.Writer) error {
	exists, err := checkManaged(path)
	if err != nil || !exists && !on {
		return err
	}
	if on {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		err = files.Write(path, []byte(content))
	} else {
		err = os.Remove(path)
	}
	if err == nil {
		fmt.Fprintln(out, path)
	}
	return err
}

func desktopPath(exe string) string {
	// Exec quoting is parsed after the desktop file's own escaping.
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", "\\$", string(rune(96)), "\\"+string(rune(96)), "%", "%%").Replace(exe)
	return `"` + strings.ReplaceAll(quoted, `\`, `\\`) + `"`
}

const icon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><!-- Managed by SpareQueue -->
<title>SpareQueue</title>
<path fill="#ff8b70" fill-rule="evenodd" d="M4 8h5.2l-4 20H0zm8 0h5.2l-4 20H8zm8.8-4H32l-4 20H16.8zm2.6 4-2.4 12h4.4l2.4-12z"/>
</svg>
`

// Check both destinations before touching either file.
func desktopFiles(base string, paths ...string) error {
	for _, path := range paths {
		for dir := filepath.Dir(path); dir != base; dir = filepath.Dir(dir) {
			info, err := os.Lstat(dir)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return fmt.Errorf("expected directory at %s", dir)
			}
		}
		if _, err := checkManaged(path); err != nil {
			return err
		}
	}
	return nil
}

func launcher(exe string, on bool, out io.Writer) error {
	if err := checkSimpleExe(exe); err != nil {
		return err
	}
	base := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		base = filepath.Join(home, ".local", "share")
	}
	base = filepath.Clean(base)
	image := filepath.Join(base, "icons/hicolor/scalable/apps/sparequeue.svg")
	app := filepath.Join(base, "applications/sparequeue.desktop")
	if err := desktopFiles(base, image, app); err != nil {
		return err
	}
	exe = desktopPath(exe)
	entry := fmt.Sprintf(`[Desktop Entry]
# Managed by SpareQueue
Name=SpareQueue
Type=Application
Icon=sparequeue
Exec=%s tray
Terminal=false
Categories=Utility;
Actions=Start;Pause;Stop;Open;
`, exe)
	for _, name := range []string{"Start", "Pause", "Stop", "Open"} {
		entry += fmt.Sprintf("\n[Desktop Action %s]\nName=%s\nExec=%s desktop %s\n", name, name, exe, strings.ToLower(name))
	}
	if err := managed(image, icon, on, out); err != nil {
		return err
	}
	return managed(app, entry, on, out)
}
