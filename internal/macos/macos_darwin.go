//go:build darwin

// Package macos covers Safari sign-in, notifications, the folder picker and
// iCloud Drive.
package macos

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const Supported = true

const (
	// Sony redirects here after a successful sign-in.
	signInURL    = "https://my.account.sony.com/central/management/"
	ssoCookieURL = "https://ca.account.sony.com/api/v1/ssocookie"
)

var npssoRe = regexp.MustCompile(`"npsso"\s*:\s*"([A-Za-z0-9]+)"`)

var ErrCancelled = errors.New("cancelled")

// Login opens a Safari window, waits for the user to sign in and returns the
// NPSSO session token. Using the real browser means passkeys and 2FA just work.
func Login(ctx context.Context, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	win, err := osa(ctx, fmt.Sprintf(`tell application "Safari"
	make new document with properties {URL:%q}
	activate
	return id of front window
end tell`, signInURL))
	if err != nil {
		return "", fmt.Errorf("opening Safari: %w (allow your terminal to control Safari in System Settings → Privacy & Security → Automation)", err)
	}
	tab := "current tab of window id " + win
	defer osa(context.Background(), `tell application "Safari" to close window id `+win)

	for {
		select {
		case <-ctx.Done():
			return "", errors.New("timed out waiting for Safari sign-in")
		case <-time.After(2 * time.Second):
		}
		raw, err := osa(ctx, `tell application "Safari" to return URL of `+tab)
		if err != nil {
			return "", errors.New("the sign-in window was closed")
		}
		if !signedIn(raw) {
			continue
		}
		if _, err := osa(ctx, fmt.Sprintf(`tell application "Safari" to set URL of %s to %q`, tab, ssoCookieURL)); err != nil {
			return "", err
		}
		for range 10 {
			time.Sleep(time.Second)
			text, _ := osa(ctx, `tell application "Safari" to return text of `+tab)
			if m := npssoRe.FindStringSubmatch(text); m != nil {
				return m[1], nil
			}
		}
		osa(ctx, fmt.Sprintf(`tell application "Safari" to set URL of %s to %q`, tab, signInURL))
	}
}

func signedIn(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host == "my.account.sony.com" &&
		strings.HasPrefix(u.Path, "/central/management") &&
		!strings.Contains(strings.ToLower(raw), "signin")
}

func Notify(title, msg string) {
	exec.Command("osascript", "-e", fmt.Sprintf(`display notification %q with title %q`, msg, title)).Run()
}

func ChooseFolder(ctx context.Context, prompt, start string) (string, error) {
	script := fmt.Sprintf(`activate
POSIX path of (choose folder with prompt %q default location (POSIX file %q))`, prompt, start)
	out, err := osa(ctx, script)
	if err != nil {
		if strings.Contains(err.Error(), "-128") {
			return "", ErrCancelled
		}
		return "", err
	}
	return filepath.Clean(out), nil
}

// ICloudDrive returns the iCloud Drive folder, or "" if iCloud Drive is off.
func ICloudDrive() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	dir := filepath.Join(home, "Library", "Mobile Documents", "com~apple~CloudDocs")
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return ""
	}
	return dir
}

func osa(ctx context.Context, script string) (string, error) {
	out, err := exec.CommandContext(ctx, "osascript", "-e", script).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
