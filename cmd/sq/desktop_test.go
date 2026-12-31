package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func desktopHome(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for _, key := range []string{"HOME", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, d)
	}
	return d
}

func TestLoginFiles(t *testing.T) {
	for _, role := range []string{"worker", "hub"} {
		d := desktopHome(t)
		exe := filepath.Join(d, "New Folder", "$HOME%f & sq")
		var out bytes.Buffer
		unit := filepath.Join(d, "systemd/user/sparequeue-"+role+".service")
		link := filepath.Join(d, "systemd/user/default.target.wants", filepath.Base(unit))
		auto := filepath.Join(d, "autostart/sparequeue-"+role+".desktop")
		for _, systemd := range []bool{true, false, true} {
			out.Reset()
			if err := linuxLogin(d, role, exe, true, systemd, &out); err != nil {
				t.Fatal(err)
			}
			path, other := auto, unit
			if systemd {
				path, other = unit, auto
			}
			b, err := os.ReadFile(path)
			if err != nil || !bytes.Contains(b, []byte("%%f")) || !outContains(&out, path) {
				t.Fatalf("%s %v %s", b, err, out.String())
			}
			if _, err := os.Stat(other); !os.IsNotExist(err) {
				t.Errorf("another startup file remains at %s", other)
			}
			dst, err := os.Readlink(link)
			if systemd && (dst != unit || err != nil) || !systemd && !os.IsNotExist(err) {
				t.Errorf("link %q %v", dst, err)
			}
		}
		for range 2 {
			if err := linuxLogin(d, role, exe, false, false, &out); err != nil {
				t.Fatal(err)
			}
		}
		for _, path := range []string{link, unit, auto} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal(path)
			}
		}
		var plist struct {
			Args []string `xml:"dict>array>string"`
		}
		if err := xml.Unmarshal([]byte(launchAgent(role, exe)), &plist); err != nil || len(plist.Args) != 3 || plist.Args[2] != "run" || plist.Args[0] != exe || plist.Args[1] != role {
			t.Fatal(plist, err)
		}
	}
}

func outContains(out *bytes.Buffer, path string) bool {
	return strings.Contains(out.String(), path+"\n")
}

func TestLauncherFiles(t *testing.T) {
	d := desktopHome(t)
	entry := filepath.Join(d, "applications/sparequeue.desktop")
	iconPath := filepath.Join(d, "icons/hicolor/scalable/apps/sparequeue.svg")
	exe := filepath.Join(d, "My App", "sq")
	for range 2 {
		if err := launcher(exe, true, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"Name=SpareQueue", "Terminal=false", "Actions=Start;Pause;Stop;Open;", "Icon=sparequeue"} {
		if !strings.Contains(string(b), part) {
			t.Error(part)
		}
	}
	for _, action := range []string{"start", "pause", "stop", "open"} {
		if !strings.Contains(string(b), "Exec="+desktopPath(exe)+" desktop "+action+"\n") {
			t.Error(action)
		}
	}
	if bin, err := exec.LookPath("desktop-file-validate"); err == nil {
		if b, err := exec.Command(bin, entry).CombinedOutput(); err != nil {
			t.Fatalf("%s %v", b, err)
		}
	}
	for range 2 {
		if err := launcher(exe, false, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{entry, iconPath} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal(path)
		}
	}
}

func TestForeignDesktopFiles(t *testing.T) {
	d := desktopHome(t)
	unrelated := filepath.Join(d, "foreign")
	if err := os.WriteFile(unrelated, []byte("This is not Managed by SpareQueue"), 0600); err != nil {
		t.Fatal(err)
	}
	if managed(unrelated, "", false, io.Discard) == nil {
		t.Error("removed an unrelated file")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(d, "applications")); err != nil {
		t.Fatal(err)
	}
	if launcher("/opt/sq", true, io.Discard) == nil {
		t.Error("followed a link out of the data folder")
	}
}

func TestOpenDetailsUsesAbsolutePath(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux desktop")
	}
	d := desktopHome(t)
	t.Setenv("PATH", d)
	if err := os.WriteFile(filepath.Join(d, "xdg-terminal-exec"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$HOME/args\""), 0700); err != nil {
		t.Fatal(err)
	}
	if err := openTerminal(t.Context(), "/opt/New App/sq"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(d, "args"))
	if err != nil || string(b) != "/opt/New App/sq\nui\n" {
		t.Fatal(string(b), err)
	}
}
