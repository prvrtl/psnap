// Package config reads and writes settings, tokens and sync state under
// ~/Library/Application Support/psnap.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prvrtl/psnap/internal/macos"
	"github.com/prvrtl/psnap/internal/psn"
)

type Config struct {
	Dir        string   `json:"dir"`
	Photos     bool     `json:"photos"`
	Videos     bool     `json:"videos"`
	ByGame     bool     `json:"by_game"`
	Interval   Duration `json:"interval"`
	AutoUpdate bool     `json:"auto_update"`
}

func Default() Config {
	home, _ := os.UserHomeDir()
	return Config{
		Dir:        filepath.Join(home, "Downloads", "PS5_Capture"),
		Photos:     true,
		Interval:   Duration(15 * time.Minute),
		AutoUpdate: true,
	}
}

func (c Config) Validate() error {
	if c.Dir == "" {
		return errors.New("dir is empty")
	}
	if !filepath.IsAbs(c.Dir) {
		return fmt.Errorf("dir must be an absolute path: %s", c.Dir)
	}
	if !c.Photos && !c.Videos {
		return errors.New("nothing to download: enable photos and/or videos")
	}
	// Sony deletes captures after 14 days.
	if time.Duration(c.Interval) < 15*time.Minute || time.Duration(c.Interval) > 7*24*time.Hour {
		return errors.New("interval must be between 15m and 168h")
	}
	return nil
}

// State doesn't look at files on disk, so moved or deleted downloads stay gone.
type State struct {
	// Upload time of the newest capture handled, per kind ("photo", "video").
	Newest     map[string]time.Time `json:"newest"`
	Downloaded map[string]time.Time `json:"downloaded"`
	LastSync   time.Time            `json:"last_sync"`
	LastError  string               `json:"last_error,omitempty"`
}

func Home() string {
	if d := os.Getenv("PSNAP_HOME"); d != "" {
		return d
	}
	d, err := os.UserConfigDir()
	if err != nil {
		d = filepath.Join(os.TempDir(), "psnap")
	}
	return filepath.Join(d, "psnap")
}

func path(name string) string { return filepath.Join(Home(), name) }

// Syncing reports whether another process is in the middle of a sync.
func Syncing() bool {
	unlock, err := Lock()
	if err != nil {
		return errors.Is(err, ErrLocked)
	}
	unlock()
	return false
}

func LoadConfig() (Config, bool, error) {
	c := Default()
	ok, err := load(path("config.json"), &c)
	return c, ok, err
}

func SaveConfig(c Config) error { return save(path("config.json"), c, 0o644) }

// UpdateState is kept apart from State so update checks never race a sync.
type UpdateState struct {
	Checked time.Time `json:"checked"`
	Latest  string    `json:"latest,omitempty"`
}

func LoadUpdateState() UpdateState {
	var u UpdateState
	load(path("update.json"), &u)
	return u
}

func SaveUpdateState(u UpdateState) error { return save(path("update.json"), u, 0o644) }

func LoadTokens() (psn.Tokens, bool, error) {
	var t psn.Tokens
	ok, err := load(path("tokens.json"), &t)
	return t, ok, err
}

func SaveTokens(t psn.Tokens) error { return save(path("tokens.json"), t, 0o600) }

func LoadState() (State, error) {
	var s State
	_, err := load(path("state.json"), &s)
	if s.Newest == nil {
		s.Newest = map[string]time.Time{}
	}
	if s.Downloaded == nil {
		s.Downloaded = map[string]time.Time{}
	}
	return s, err
}

func SaveState(s State) error { return save(path("state.json"), s, 0o644) }

func load(p string, v any) (bool, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return false, fmt.Errorf("%s: %w", p, err)
	}
	return true, nil
}

func save(p string, v any, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func ICloudFolder() string {
	if d := macos.ICloudDrive(); d != "" {
		return filepath.Join(d, "PS5 Captures")
	}
	return ""
}

// ResolveDir accepts a path, "~/path" or "icloud".
func ResolveDir(p string) (string, error) {
	p = strings.TrimSpace(p)
	if strings.EqualFold(p, "icloud") {
		if d := ICloudFolder(); d != "" {
			return d, nil
		}
		return "", errors.New("iCloud Drive is turned off on this Mac (System Settings → Apple Account → iCloud)")
	}
	return ExpandHome(p), nil
}

func DisplayPath(p string) string {
	if d := macos.ICloudDrive(); d != "" && (p == d || strings.HasPrefix(p, d+string(filepath.Separator))) {
		rest := strings.TrimPrefix(strings.TrimPrefix(p, d), string(filepath.Separator))
		if rest == "" {
			return "iCloud Drive"
		}
		return "iCloud Drive › " + strings.ReplaceAll(rest, string(filepath.Separator), " › ")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}

func FolderChangeNote(oldDir, newDir string, synced bool) string {
	if !synced || oldDir == "" || filepath.Clean(oldDir) == filepath.Clean(newDir) {
		return ""
	}
	return fmt.Sprintf("New captures go to %s. Ones already downloaded stay in %s; move them yourself if you like.",
		DisplayPath(newDir), DisplayPath(oldDir))
}

// IncomingDir holds partial downloads, so iCloud Drive or Dropbox never
// pick up half-written files.
func IncomingDir() string { return path("incoming") }

func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// Duration is stored as "15m0s" in JSON.
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	*d = Duration(v)
	return err
}

func (d Duration) String() string { return time.Duration(d).String() }
