// Command psnap keeps a local folder in sync with your PS5 cloud captures.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/prvrtl/psnap/internal/agent"
	"github.com/prvrtl/psnap/internal/config"
	"github.com/prvrtl/psnap/internal/launchd"
	"github.com/prvrtl/psnap/internal/macos"
	"github.com/prvrtl/psnap/internal/psn"
	"github.com/prvrtl/psnap/internal/tui"
	"github.com/prvrtl/psnap/internal/update"

	"github.com/charmbracelet/x/term"
)

var version = "dev"

func init() {
	if version != "dev" {
		return
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		version = info.Main.Version
	}
}

const usage = `psnap: automatically download your PS5 captures from the PlayStation cloud.

Usage:
  psnap                   open the interactive dashboard
  psnap setup [flags]     configure (--dir, --photos, --videos, --by-game, --interval)
  psnap login             sign in to PSN in a Safari window (passkeys work)
  psnap sync              download new captures once
  psnap install           run in the background (starts at login)
  psnap uninstall         stop and remove the background agent
  psnap status            show configuration and last sync
  psnap upgrade           update to the latest release
  psnap run               run the agent in the foreground (used by install)
  psnap version

Quick start:
  psnap setup --dir icloud --videos
  psnap login
  psnap install
`

func main() {
	if len(os.Args) < 2 || os.Args[1] == "ui" {
		if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd()) {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		if err := tui.Run(version); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := psn.New(psn.Options{Log: log})
	ag := &agent.Agent{PSN: client, Log: log, Version: version}

	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "setup":
		err = cmdSetup(args)
	case "login":
		err = cmdLogin(ctx, client, args)
	case "sync":
		err = cmdSync(ctx, ag)
	case "run":
		err = ag.Run(ctx)
	case "install":
		err = cmdInstall()
	case "uninstall":
		if err = launchd.Uninstall(); err == nil {
			fmt.Println("Background agent removed. Your settings and downloads are untouched.")
		}
	case "status":
		err = cmdStatus()
	case "upgrade":
		err = cmdUpgrade(ctx)
	case "version", "--version", "-v":
		fmt.Println("psnap", version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func cmdSetup(args []string) error {
	cfg, _, err := config.LoadConfig()
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	dir := fs.String("dir", cfg.Dir, `folder to save captures in, or "icloud" for iCloud Drive/PS5 Captures`)
	photos := fs.Bool("photos", cfg.Photos, "download screenshots")
	videos := fs.Bool("videos", cfg.Videos, "download video clips")
	byGame := fs.Bool("by-game", cfg.ByGame, "sort into a sub-folder per game")
	autoUpdate := fs.Bool("auto-update", cfg.AutoUpdate, "install new releases automatically")
	interval := fs.Duration("interval", time.Duration(cfg.Interval), "how often to check (Sony deletes captures after 14 days)")
	fs.Parse(args)

	oldDir := cfg.Dir
	if cfg.Dir, err = config.ResolveDir(*dir); err != nil {
		return err
	}
	cfg.Photos, cfg.Videos, cfg.ByGame, cfg.AutoUpdate = *photos, *videos, *byGame, *autoUpdate
	cfg.Interval = config.Duration(*interval)
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := config.SaveConfig(cfg); err != nil {
		return err
	}
	fmt.Printf("Saved. Folder: %s · photos: %v · videos: %v · by game: %v · every %s\n",
		config.DisplayPath(cfg.Dir), cfg.Photos, cfg.Videos, cfg.ByGame, cfg.Interval)
	if state, err := config.LoadState(); err == nil {
		if note := config.FolderChangeNote(oldDir, cfg.Dir, !state.LastSync.IsZero()); note != "" {
			fmt.Println(note)
		}
	}
	if launchd.Running() {
		fmt.Println("The background agent picks this up on its next cycle.")
	}
	return nil
}

func cmdLogin(ctx context.Context, client *psn.Client, args []string) error {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	npsso := fs.String("npsso", "", "use this NPSSO token instead of opening Safari (from "+psn.SSOCookieURL+")")
	fs.Parse(args)

	token := strings.TrimSpace(*npsso)
	if token == "" {
		if !macos.Supported {
			return errors.New("Safari sign-in needs macOS. Sign in at playstation.com, open " +
				psn.SSOCookieURL + " and run: psnap login --npsso <value>")
		}
		fmt.Println("Opening Safari: sign in to your PlayStation account (passkey is fine)…")
		var err error
		if token, err = macos.Login(ctx, 10*time.Minute); err != nil {
			return err
		}
	}
	tok, err := client.ExchangeNPSSO(ctx, token)
	if err != nil {
		return err
	}
	if err := config.SaveTokens(tok); err != nil {
		return err
	}
	fmt.Printf("Signed in. Sony keeps this valid until about %s; you'll get a notification when it's time to sign in again.\n",
		tok.RefreshExpiry.Format("2 Jan 2006"))
	return nil
}

func cmdSync(ctx context.Context, ag *agent.Agent) error {
	cfg, _, err := config.LoadConfig()
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	res, err := ag.Sync(ctx, cfg)
	if errors.Is(err, agent.ErrBusy) {
		return errors.New("the background agent is syncing right now; try again in a minute")
	}
	fmt.Printf("%s\nFolder: %s\n", res, cfg.Dir)
	return err
}

func cmdInstall() error {
	cfg, saved, err := config.LoadConfig()
	if err != nil {
		return err
	}
	if !saved {
		if err := config.SaveConfig(cfg); err != nil {
			return err
		}
	}
	if _, ok, _ := config.LoadTokens(); !ok {
		return errors.New("sign in first: psnap login")
	}
	exe, err := launchd.Executable()
	if err != nil {
		return err
	}
	if err := launchd.Install(exe); err != nil {
		return err
	}
	fmt.Printf("Background agent running. It syncs every %s into %s.\nLog: %s\n",
		cfg.Interval, cfg.Dir, launchd.LogPath())
	fmt.Println("Note: if you move this binary, run `psnap install` again.")
	return nil
}

func cmdUpgrade(ctx context.Context) error {
	if !update.Releasable(version) {
		return fmt.Errorf("this is a development build (%s); install a release to use upgrade", version)
	}
	rel, err := update.Latest(ctx)
	if err != nil {
		return err
	}
	if !update.Newer(version, rel.Version) {
		fmt.Printf("psnap %s is the latest version.\n", version)
		return nil
	}
	exe, err := launchd.Executable()
	if err != nil {
		return err
	}
	fmt.Printf("Updating %s → %s…\n", version, rel.Version)
	if err := update.Apply(ctx, rel, exe); err != nil {
		if errors.Is(err, update.ErrPermission) {
			return fmt.Errorf("%w; try: sudo psnap upgrade", err)
		}
		return err
	}
	if launchd.Running() {
		launchd.Restart()
	}
	fmt.Println("Done.")
	return nil
}

func cmdStatus() error {
	cfg, saved, err := config.LoadConfig()
	if err != nil {
		return err
	}
	tok, loggedIn, err := config.LoadTokens()
	if err != nil {
		return err
	}
	state, err := config.LoadState()
	if err != nil {
		return err
	}
	if !saved {
		fmt.Println("Config:   not set up yet (defaults shown); run `psnap setup`")
	}
	fmt.Printf("Version:  %s\n", version)
	if u := config.LoadUpdateState(); update.Newer(version, u.Latest) {
		fmt.Printf("          %s is available (psnap upgrade)\n", u.Latest)
	}
	fmt.Printf("Folder:   %s\nContent:  photos=%v videos=%v by-game=%v\nInterval: %s\nUpdates:  automatic=%v\n",
		config.DisplayPath(cfg.Dir), cfg.Photos, cfg.Videos, cfg.ByGame, cfg.Interval, cfg.AutoUpdate)
	switch {
	case !loggedIn:
		fmt.Println("PSN:      not signed in (psnap login)")
	case time.Now().After(tok.RefreshExpiry):
		fmt.Println("PSN:      sign-in expired (psnap login)")
	default:
		fmt.Printf("PSN:      signed in, valid until ~%s\n", tok.RefreshExpiry.Format("2 Jan 2006"))
	}
	if state.LastSync.IsZero() {
		fmt.Println("Last run: never")
	} else {
		fmt.Printf("Last run: %s (%d captures tracked)\n", state.LastSync.Format("2 Jan 15:04"), len(state.Downloaded))
	}
	if state.LastError != "" {
		fmt.Println("Error:    " + state.LastError)
	}
	agentState := "not installed (psnap install)"
	if launchd.Running() {
		agentState = "running · log: " + launchd.LogPath()
	}
	fmt.Println("Agent:    " + agentState)
	fmt.Println("Files:    " + config.Home())
	return nil
}
