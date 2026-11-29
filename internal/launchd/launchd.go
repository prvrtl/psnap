// Package launchd runs psnap as a LaunchAgent that starts at login.
package launchd

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const Label = "io.github.prvrtl.psnap"

func PlistPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", Label+".plist")
}

func LogPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "Logs", "psnap.log")
}

func Executable() (string, error) {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return "", err
	}
	if strings.Contains(exe, "go-build") {
		return "", errors.New("build the binary first (go build / make) instead of using `go run`")
	}
	return exe, nil
}

// IsAgent reports whether this process was started by the LaunchAgent.
func IsAgent() bool { return os.Getenv("XPC_SERVICE_NAME") == Label }

// Restart restarts the agent, which also stops the calling process if it is
// the agent itself.
func Restart() error {
	return exec.Command("launchctl", "kickstart", "-k", target()+"/"+Label).Run()
}

func target() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// Install writes the plist and (re)starts the agent.
func Install(exe string) error {
	if err := os.MkdirAll(filepath.Dir(PlistPath()), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(LogPath()), 0o755); err != nil {
		return err
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>%s</string>
	<key>ProgramArguments</key>
	<array><string>%s</string><string>run</string></array>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
	<key>ProcessType</key><string>Background</string>
	<key>LowPriorityIO</key><true/>
	<key>StandardOutPath</key><string>%s</string>
	<key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, esc(Label), esc(exe), esc(LogPath()), esc(LogPath()))
	if err := os.WriteFile(PlistPath(), []byte(plist), 0o644); err != nil {
		return err
	}
	exec.Command("launchctl", "bootout", target()+"/"+Label).Run()
	if out, err := exec.Command("launchctl", "bootstrap", target(), PlistPath()).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func Uninstall() error {
	exec.Command("launchctl", "bootout", target()+"/"+Label).Run()
	if err := os.Remove(PlistPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func Running() bool {
	return exec.Command("launchctl", "print", target()+"/"+Label).Run() == nil
}

func esc(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}
