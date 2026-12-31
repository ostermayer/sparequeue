package main

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func loginConfigDir() (string, error) {
	if dir := os.Getenv("XDG_CONFIG_HOME"); runtime.GOOS == "linux" && dir != "" && !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".config"), nil
	}
	return os.UserConfigDir()
}

func checkSimpleExe(exe string) error {
	for _, r := range exe {
		if r < 0x20 || r == 0x7f {
			return errors.New("move sq to a simple path")
		}
	}
	return nil
}

func login(role string, on bool, exe string, out io.Writer) error {
	if err := checkSimpleExe(exe); err != nil {
		return err
	}
	dir, err := loginConfigDir()
	if err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		return managed(filepath.Join(home, "Library", "LaunchAgents", "org.sparequeue."+role+".plist"), launchAgent(role, exe), on, out)
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if !filepath.IsAbs(runtimeDir) {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	info, err := os.Stat(filepath.Join(runtimeDir, "systemd", "private"))
	return linuxLogin(dir, role, exe, on, err == nil && info.Mode()&os.ModeSocket != 0, out)
}

func launchAgent(role, exe string) string {
	var escaped strings.Builder
	_ = xml.EscapeText(&escaped, []byte(exe))
	args := "<string>" + role + "</string><string>run</string>"
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!-- Managed by SpareQueue -->
<plist version="1.0"><dict>
<key>Label</key><string>org.sparequeue.%s</string>
<key>ProgramArguments</key><array><string>%s</string>%s</array>
<key>RunAtLoad</key><true/>
</dict></plist>
`, role, escaped.String(), args)
}

func linuxLogin(dir, role, exe string, on, systemd bool, out io.Writer) error {
	trayPath := filepath.Join(dir, "autostart", "sparequeue-tray.desktop")
	if role == "worker" {
		if _, err := checkManaged(trayPath); err != nil {
			return err
		}
	}
	if err := loginRole(dir, role, exe, on, systemd, out); err != nil {
		return err
	}
	if role != "worker" {
		return nil
	}
	// The session bus and display belong to the graphical login. A systemd
	// user manager can start earlier and can outlive the desktop.
	entry := fmt.Sprintf(`[Desktop Entry]
# Managed by SpareQueue
Type=Application
Name=SpareQueue
Exec=%s tray
Terminal=false
`, desktopPath(exe))
	return managed(trayPath, entry, on, out)
}

func loginRole(dir, role, exe string, on, systemd bool, out io.Writer) error {
	name := "sparequeue-" + role
	unit := filepath.Join(dir, "systemd", "user", name+".service")
	link := filepath.Join(filepath.Dir(unit), "default.target.wants", filepath.Base(unit))
	auto := filepath.Join(dir, "autostart", name+".desktop")
	args := role + " run"
	for _, path := range []string{unit, auto} {
		if _, err := checkManaged(path); err != nil {
			return err
		}
	}
	enabled := on && systemd
	if dst, err := os.Readlink(link); err == nil {
		if dst != unit {
			return fmt.Errorf("unrelated link at %s", link)
		}
		if !enabled {
			if err := os.Remove(link); err != nil {
				return err
			}
			fmt.Fprintln(out, link)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	path := strings.NewReplacer("%", "%%", "$", "$$", "\\", "\\\\", "\"", "\\\"").Replace(exe)
	content := fmt.Sprintf(`# Managed by SpareQueue
[Unit]
Description=SpareQueue %s

[Service]
ExecStart="%s" %s

[Install]
WantedBy=default.target
`, role, path, args)
	if err := managed(unit, content, enabled, out); err != nil {
		return err
	}
	if enabled {
		if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
			return err
		}
		if err := os.Symlink(unit, link); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		fmt.Fprintln(out, link)
		return managed(auto, "", false, out)
	}
	content = fmt.Sprintf(`[Desktop Entry]
# Managed by SpareQueue
Type=Application
Name=SpareQueue %s
Exec=%s %s
Terminal=false
`, role, desktopPath(exe), args)
	return managed(auto, content, on, out)
}
