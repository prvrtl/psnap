// Package agent downloads new captures, once or on a schedule.
package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/prvrtl/psnap/internal/config"
	"github.com/prvrtl/psnap/internal/launchd"
	"github.com/prvrtl/psnap/internal/macos"
	"github.com/prvrtl/psnap/internal/psn"
	"github.com/prvrtl/psnap/internal/update"
)

const updateEvery = 6 * time.Hour

var (
	ErrNotLoggedIn = errors.New("not signed in; run `psnap login`")
	ErrBusy        = config.ErrLocked
)

type Result struct{ Found, New, Unavailable, Failed int }

func (r Result) String() string {
	s := fmt.Sprintf("%d in cloud, %d new, %d failed", r.Found, r.New, r.Failed)
	if r.Unavailable > 0 {
		s += fmt.Sprintf(", %d unavailable (upload never finished on the console)", r.Unavailable)
	}
	return s
}

type Agent struct {
	PSN      *psn.Client
	Log      *slog.Logger
	Version  string
	Progress func(done, total int, r Result)
}

// Sync downloads captures uploaded since the last run.
func (a *Agent) Sync(ctx context.Context, cfg config.Config) (res Result, err error) {
	unlock, err := config.Lock()
	if err != nil {
		return res, err
	}
	defer unlock()

	tok, ok, err := config.LoadTokens()
	if err != nil {
		return res, err
	}
	if !ok {
		return res, ErrNotLoggedIn
	}
	state, err := config.LoadState()
	if err != nil {
		return res, err
	}
	defer func() {
		state.LastSync = time.Now()
		state.LastError = ""
		if err != nil {
			state.LastError = err.Error()
		}
		prune(&state)
		if e := config.SaveState(state); e != nil && err == nil {
			err = e
		}
	}()

	access := func(force bool) (string, error) {
		t, changed, err := a.PSN.Valid(ctx, tok, force)
		if err != nil {
			return "", err
		}
		if changed {
			tok = t
			if err := config.SaveTokens(tok); err != nil {
				return "", err
			}
		}
		return tok.AccessToken, nil
	}

	at, err := access(false)
	if err != nil {
		return res, err
	}
	gal, err := a.PSN.ListCaptures(ctx, at)
	if errors.Is(err, psn.ErrUnauthorized) {
		if at, err = access(true); err == nil {
			gal, err = a.PSN.ListCaptures(ctx, at)
		}
	}
	if errors.Is(err, psn.ErrUnauthorized) {
		err = psn.ErrReauth
	}
	if err != nil {
		return res, err
	}

	fresh := map[string][]psn.Capture{}
	var todo []psn.Capture
	for _, c := range gal.Captures {
		k := kind(c)
		if !wants(cfg, k) {
			continue
		}
		res.Found++
		if !c.Uploaded.After(state.Newest[k]) {
			continue
		}
		fresh[k] = append(fresh[k], c)
		if _, done := state.Downloaded[c.ID]; done {
			continue
		}
		if !c.Available {
			res.Unavailable++
			continue
		}
		todo = append(todo, c)
	}
	// Oldest first, they expire first.
	sort.Slice(todo, func(i, j int) bool { return todo[i].Uploaded.Before(todo[j].Uploaded) })

	pending := make(map[string]bool, len(todo))
	for _, c := range todo {
		pending[c.ID] = true
	}
	defer func() {
		for k, cs := range fresh {
			state.Newest[k] = advance(state.Newest[k], cs, pending)
		}
	}()

	cookiesRefreshed := false
	for i, c := range todo {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if a.Progress != nil {
			a.Progress(i, len(todo), res)
		}
		dest := filepath.Join(cfg.Dir, FileName(c))
		if cfg.ByGame {
			dest = filepath.Join(cfg.Dir, safeName(c.Game, "Unknown"), FileName(c))
		}
		err := a.download(ctx, gal, c, dest)
		if errors.Is(err, psn.ErrCDNForbidden) && !cookiesRefreshed {
			cookiesRefreshed = true
			if err = a.PSN.RefreshCookies(ctx, at, gal); err == nil {
				err = a.download(ctx, gal, c, dest)
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			res.Failed++
			a.Log.Error("download failed", "file", filepath.Base(dest), "err", err)
			continue
		}
		res.New++
		delete(pending, c.ID)
		state.Downloaded[c.ID] = time.Now()
		a.Log.Info("downloaded", "file", filepath.Base(dest))
		if err := config.SaveState(state); err != nil {
			return res, err
		}
	}
	if a.Progress != nil {
		a.Progress(len(todo), len(todo), res)
	}
	return res, nil
}

func (a *Agent) download(ctx context.Context, gal *psn.Gallery, c psn.Capture, dest string) error {
	m, err := a.PSN.Open(ctx, gal, c)
	if err != nil {
		return err
	}
	defer m.Body.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(config.IncomingDir(), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(config.IncomingDir(), "*.part")
	if err != nil {
		return err
	}
	tmp := f.Name()
	n, err := io.Copy(f, m.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && m.Size >= 0 && n != m.Size {
		err = fmt.Errorf("incomplete download: got %d of %d bytes", n, m.Size)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if !c.Uploaded.IsZero() {
		os.Chtimes(tmp, c.Uploaded, c.Uploaded)
	}
	return moveFile(tmp, dest)
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	part := dst + ".part"
	out, err := os.Create(part)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		os.Chtimes(part, st.ModTime(), st.ModTime())
		err = os.Rename(part, dst)
	}
	if err != nil {
		os.Remove(part)
		return err
	}
	return os.Remove(src)
}

// Run syncs every cfg.Interval until ctx is cancelled. The config is re-read
// each time, so changes apply without a restart.
func (a *Agent) Run(ctx context.Context) error {
	notified := false
	for {
		cfg, _, err := config.LoadConfig()
		if err == nil {
			err = cfg.Validate()
		}
		wait := 10 * time.Minute
		if err != nil {
			a.Log.Error("invalid config", "err", err)
		} else {
			wait = time.Duration(cfg.Interval)
			res, err := a.Sync(ctx, cfg)
			switch {
			case ctx.Err() != nil:
				return nil
			case errors.Is(err, psn.ErrReauth), errors.Is(err, ErrNotLoggedIn):
				a.Log.Warn("PSN sign-in needed", "err", err)
				if !notified {
					macos.Notify("psnap", "PlayStation sign-in expired. Run: psnap login")
					notified = true
				}
				wait = min(wait, 10*time.Minute)
			case errors.Is(err, ErrBusy):
				wait = min(wait, time.Minute)
			case err != nil:
				a.Log.Error("sync failed", "err", err, "result", res.String())
				wait = min(wait, 30*time.Minute)
			default:
				notified = false
				a.Log.Info("sync done", "result", res.String())
			}
		}
		if err == nil && cfg.AutoUpdate {
			a.autoUpdate(ctx)
		}
		if !sleepWall(ctx, wait) {
			return nil
		}
	}
}

func (a *Agent) autoUpdate(ctx context.Context) {
	if !update.Releasable(a.Version) {
		return
	}
	us := config.LoadUpdateState()
	if time.Since(us.Checked) < updateEvery {
		return
	}
	rel, err := update.Latest(ctx)
	us.Checked = time.Now()
	if err == nil {
		us.Latest = rel.Version
	}
	config.SaveUpdateState(us)
	if err != nil {
		a.Log.Warn("update check failed", "err", err)
		return
	}
	if !update.Newer(a.Version, rel.Version) {
		return
	}
	exe, err := launchd.Executable()
	if err == nil {
		err = update.Apply(ctx, rel, exe)
	}
	if errors.Is(err, update.ErrPermission) {
		a.Log.Warn("can't update automatically", "version", rel.Version, "err", err)
		macos.Notify("psnap", rel.Version+" is available. Run: sudo psnap upgrade")
		return
	}
	if err != nil {
		a.Log.Error("update failed", "version", rel.Version, "err", err)
		return
	}
	a.Log.Info("updated", "from", a.Version, "to", rel.Version)
	macos.Notify("psnap", "Updated to "+rel.Version)
	if launchd.IsAgent() {
		launchd.Restart()
	}
}

// sleepWall checks the wall clock, so a Mac waking from sleep syncs right away
// instead of finishing a paused timer.
func sleepWall(ctx context.Context, d time.Duration) bool {
	due := time.Now().Round(0).Add(d)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for time.Now().Round(0).Before(due) {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
	return true
}

// advance moves the marker forward, but not past a capture that still needs
// downloading.
func advance(marker time.Time, fresh []psn.Capture, pending map[string]bool) time.Time {
	var limit time.Time
	for _, c := range fresh {
		if pending[c.ID] && (limit.IsZero() || c.Uploaded.Before(limit)) {
			limit = c.Uploaded
		}
	}
	next := marker
	for _, c := range fresh {
		if !limit.IsZero() && !c.Uploaded.Before(limit) {
			continue
		}
		if c.Uploaded.After(next) {
			next = c.Uploaded
		}
	}
	return next
}

func wants(cfg config.Config, kind string) bool {
	return (kind == "photo" && cfg.Photos) || (kind == "video" && cfg.Videos)
}

func kind(c psn.Capture) string {
	switch {
	case c.IsPhoto():
		return "photo"
	case c.IsVideo():
		return "video"
	}
	return ""
}

// Captures are gone from the cloud after 14 days, so older IDs can be dropped.
func prune(s *config.State) {
	cutoff := time.Now().AddDate(0, 0, -30)
	for id, t := range s.Downloaded {
		if t.Before(cutoff) {
			delete(s.Downloaded, id)
		}
	}
}

var unsafeRe = regexp.MustCompile(`[\s\\/:*?"<>|\x00-\x1f]*[\\/:*?"<>|\x00-\x1f][\s\\/:*?"<>|\x00-\x1f]*`)

func safeName(s, fallback string) string {
	s = strings.Trim(unsafeRe.ReplaceAllString(s, " - "), " .-")
	if r := []rune(s); len(r) > 80 {
		s = string(r[:80])
	}
	if s == "" {
		return fallback
	}
	return s
}

// FileName looks like "Game_2026-11-28_22-33-18_33b6bffc.jpg" (UTC).
func FileName(c psn.Capture) string {
	ts := "nodate"
	if !c.Uploaded.IsZero() {
		ts = c.Uploaded.UTC().Format("2006-01-02_15-04-05")
	}
	id := safeName(c.ID, "")
	if len(id) > 8 {
		id = id[len(id)-8:]
	}
	return fmt.Sprintf("%s_%s_%s.%s", safeName(c.Game, "Unknown"), ts, id, ext(c))
}

func ext(c psn.Capture) string {
	// Clips are served as MP4 even when fileType says WEBM.
	if u := c.URL; u != "" {
		if i := strings.IndexAny(u, "?#"); i >= 0 {
			u = u[:i]
		}
		if e := strings.TrimPrefix(strings.ToLower(path.Ext(u)), "."); e != "" && len(e) <= 5 {
			return e
		}
	}
	switch e := strings.ToLower(c.FileType); e {
	case "jpeg", "":
		return "jpg"
	default:
		return e
	}
}
