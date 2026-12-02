// Package tui is the dashboard shown when psnap runs without arguments.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/progress"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/prvrtl/psnap/internal/agent"
	"github.com/prvrtl/psnap/internal/config"
	"github.com/prvrtl/psnap/internal/launchd"
	"github.com/prvrtl/psnap/internal/macos"
	"github.com/prvrtl/psnap/internal/psn"
	"github.com/prvrtl/psnap/internal/update"
)

func Run(version string) error {
	final, err := tea.NewProgram(newModel(version), tea.WithAltScreen()).Run()
	if err != nil {
		return err
	}
	if m, ok := final.(*model); ok && m.snap.agentRunning {
		fmt.Println("psnap keeps running in the background. Run `psnap` to open the dashboard again.")
	}
	return nil
}

var (
	psBlue = lipgloss.Color("#0070D1")
	accent = lipgloss.AdaptiveColor{Light: "#0055A5", Dark: "#4DA3FF"}
	green  = lipgloss.AdaptiveColor{Light: "#1A7F37", Dark: "#3FB950"}
	yellow = lipgloss.AdaptiveColor{Light: "#9A6700", Dark: "#D29922"}
	red    = lipgloss.AdaptiveColor{Light: "#CF222E", Dark: "#F85149"}
	muted  = lipgloss.AdaptiveColor{Light: "#6E7781", Dark: "#8B949E"}
	faint  = lipgloss.AdaptiveColor{Light: "#D0D7DE", Dark: "#30363D"}

	titleStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FFFFFF")).Background(psBlue).Padding(0, 1)
	dimStyle    = lipgloss.NewStyle().Foreground(muted)
	labelStyle  = lipgloss.NewStyle().Foreground(muted).Width(11)
	boxStyle    = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(faint).Padding(1, 2)
	tabOn       = lipgloss.NewStyle().Bold(true).Foreground(accent).Padding(0, 1).Border(lipgloss.NormalBorder(), false, false, true, false).BorderForeground(accent)
	tabOff      = lipgloss.NewStyle().Foreground(muted).Padding(0, 1).Border(lipgloss.NormalBorder(), false, false, true, false).BorderForeground(faint)
	keyStyle    = lipgloss.NewStyle().Bold(true).Foreground(accent)
	boldStyle   = lipgloss.NewStyle().Bold(true)
	okStyle     = lipgloss.NewStyle().Foreground(green)
	errStyle    = lipgloss.NewStyle().Foreground(red)
	cursorStyle = lipgloss.NewStyle().Foreground(accent).Bold(true)
)

const (
	tabStatus = iota
	tabSettings
	tabLog
)

var tabNames = []string{"Status", "Settings", "Log"}

var intervals = []time.Duration{
	15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 3 * time.Hour,
	6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

type snapshot struct {
	cfg          config.Config
	configured   bool
	tok          psn.Tokens
	signedIn     bool
	state        config.State
	agentRunning bool
	syncing      bool
	upd          config.UpdateState
	logTail      string
	err          error
}

type (
	snapMsg     snapshot
	tickMsg     struct{}
	logLineMsg  string
	progressMsg struct {
		done, total int
		res         agent.Result
	}
	syncDoneMsg struct {
		res agent.Result
		err error
	}
	loginDoneMsg struct {
		expiry time.Time
		err    error
	}
	closeTickMsg struct{}
	installedMsg struct{}
	actionMsg    struct {
		text string
		err  error
	}
	folderMsg struct {
		dir string
		err error
	}
)

type model struct {
	version string
	client  *psn.Client
	ag      *agent.Agent
	events  chan tea.Msg

	width, height int
	tab           int
	loaded        bool
	snap          snapshot
	cfg           config.Config

	busy   string
	cancel context.CancelFunc
	spin   spinner.Model
	bar    progress.Model
	prog   progressMsg

	flash    string
	flashErr bool
	closeIn  int // seconds until the dashboard closes itself; 0 = off

	cursor  int
	editing bool
	input   textinput.Model

	vp      viewport.Model
	session []string
}

func newModel(version string) *model {
	events := make(chan tea.Msg, 512)
	log := slog.New(slog.NewTextHandler(&lineWriter{events}, &slog.HandlerOptions{Level: slog.LevelInfo}))
	client := psn.New(psn.Options{Log: log})
	ag := &agent.Agent{PSN: client, Log: log}
	ag.Progress = func(done, total int, r agent.Result) {
		select {
		case events <- progressMsg{done, total, r}:
		default:
		}
	}

	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(lipgloss.NewStyle().Foreground(accent)))
	in := textinput.New()
	in.Prompt = ""
	in.CharLimit = 1024
	return &model{
		version: version,
		client:  client,
		ag:      ag,
		events:  events,
		spin:    sp,
		bar:     progress.New(progress.WithGradient("#0070D1", "#4DA3FF"), progress.WithoutPercentage()),
		input:   in,
		vp:      viewport.New(60, 12),
	}
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(loadSnapshot, tick(), m.spin.Tick, waitEvent(m.events), m.checkUpdate)
}

func tick() tea.Cmd {
	return tea.Tick(3*time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

func waitEvent(ch chan tea.Msg) tea.Cmd { return func() tea.Msg { return <-ch } }

func loadSnapshot() tea.Msg {
	var s snapshot
	var err error
	if s.cfg, s.configured, err = config.LoadConfig(); err != nil {
		s.err = err
	}
	if s.tok, s.signedIn, err = config.LoadTokens(); err != nil && s.err == nil {
		s.err = err
	}
	if s.state, err = config.LoadState(); err != nil && s.err == nil {
		s.err = err
	}
	s.agentRunning = launchd.Running()
	s.syncing = config.Syncing()
	s.upd = config.LoadUpdateState()
	s.logTail = tailFile(launchd.LogPath(), 64<<10, 300)
	return snapMsg(s)
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		w := m.innerWidth()
		m.vp.Width, m.vp.Height = w, max(5, m.height-12)
		m.bar.Width = max(10, w-14)
		m.input.Width = max(10, w-16)
		m.refreshLog()
		return m, nil

	case snapMsg:
		m.snap = snapshot(msg)
		if !m.editing {
			m.cfg = m.snap.cfg
		}
		m.loaded = true
		m.refreshLog()
		return m, nil

	case tickMsg:
		return m, tea.Batch(loadSnapshot, tick())

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case progress.FrameMsg:
		pm, cmd := m.bar.Update(msg)
		m.bar = pm.(progress.Model)
		return m, cmd

	case logLineMsg:
		m.session = append(m.session, string(msg))
		if len(m.session) > 500 {
			m.session = m.session[len(m.session)-500:]
		}
		m.refreshLog()
		return m, waitEvent(m.events)

	case progressMsg:
		m.prog = msg
		var cmd tea.Cmd
		if msg.total > 0 {
			cmd = m.bar.SetPercent(float64(msg.done) / float64(msg.total))
		}
		return m, tea.Batch(cmd, waitEvent(m.events))

	case syncDoneMsg:
		m.endBusy()
		switch {
		case errors.Is(msg.err, agent.ErrBusy):
			m.setFlash("The background agent is syncing right now. Try again in a minute.", true)
		case errors.Is(msg.err, context.Canceled):
			m.setFlash("Sync cancelled.", true)
		case msg.err != nil:
			m.setFlash("Sync failed: "+msg.err.Error(), true)
		default:
			m.setFlash("Sync done · "+msg.res.String(), false)
		}
		return m, loadSnapshot

	case loginDoneMsg:
		m.endBusy()
		if msg.err != nil {
			m.setFlash("Sign-in failed: "+msg.err.Error(), true)
		} else {
			m.setFlash("Signed in to PSN · valid until ~"+msg.expiry.Format("2 Jan"), false)
		}
		return m, loadSnapshot

	case folderMsg:
		m.endBusy()
		switch {
		case errors.Is(msg.err, macos.ErrCancelled):
			return m, nil
		case msg.err != nil:
			m.setFlash(msg.err.Error(), true)
			return m, nil
		}
		return m, m.saveDir(msg.dir)

	case installedMsg:
		m.endBusy()
		m.closeIn = 5
		return m, tea.Batch(loadSnapshot, closeTick())

	case closeTickMsg:
		if m.closeIn == 0 {
			return m, nil
		}
		if m.closeIn--; m.closeIn == 0 {
			return m, tea.Quit
		}
		return m, closeTick()

	case actionMsg:
		m.endBusy()
		if msg.err != nil {
			m.setFlash(msg.err.Error(), true)
		} else {
			m.setFlash(msg.text, false)
		}
		return m, loadSnapshot

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func closeTick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return closeTickMsg{} })
}

func (m *model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if m.closeIn > 0 {
		m.closeIn = 0
		m.setFlash("Staying open.", false)
		if k != "q" && k != "ctrl+c" {
			return m, nil
		}
	}
	if m.editing {
		switch k {
		case "enter":
			m.editing = false
			dir, err := config.ResolveDir(m.input.Value())
			if err != nil {
				m.setFlash(err.Error(), true)
				return m, nil
			}
			return m, m.saveDir(dir)
		case "esc":
			m.editing = false
			return m, nil
		case "ctrl+c":
			return m.quit()
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}

	switch k {
	case "ctrl+c", "q":
		return m.quit()
	case "esc":
		if m.busy != "" && m.cancel != nil {
			m.cancel()
		}
		return m, nil
	case "tab":
		m.tab = (m.tab + 1) % len(tabNames)
		return m, nil
	case "shift+tab":
		m.tab = (m.tab + len(tabNames) - 1) % len(tabNames)
		return m, nil
	case "1", "2", "3":
		m.tab = int(k[0] - '1')
		return m, nil
	}

	switch m.tab {
	case tabStatus:
		return m.statusKey(k)
	case tabSettings:
		return m.settingsKey(k)
	case tabLog:
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *model) quit() (tea.Model, tea.Cmd) {
	if m.cancel != nil {
		m.cancel()
	}
	return m, tea.Quit
}

func (m *model) statusKey(k string) (tea.Model, tea.Cmd) {
	if m.busy != "" && k != "r" && k != "o" {
		return m, nil
	}
	switch k {
	case "l":
		return m, m.startLogin()
	case "s":
		return m, m.startSync()
	case "i":
		return m, m.startBusy("Installing background agent", m.installAgent)
	case "u":
		if !m.snap.agentRunning {
			return m, nil
		}
		return m, m.startBusy("Removing background agent", func(context.Context) tea.Msg {
			return actionMsg{"Background agent removed. Settings and downloads are untouched.", launchd.Uninstall()}
		})
	case "o":
		dir := m.cfg.Dir
		return m, func() tea.Msg {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return actionMsg{err: err}
			}
			return actionMsg{"Opened " + dir, exec.Command("open", dir).Run()}
		}
	case "U":
		if !update.Newer(m.version, m.snap.upd.Latest) {
			return m, nil
		}
		return m, m.startBusy("Updating to "+m.snap.upd.Latest, m.upgrade)
	case "r":
		return m, loadSnapshot
	}
	return m, nil
}

// checkUpdate looks for a new release if nobody has checked recently.
func (m *model) checkUpdate() tea.Msg {
	if !update.Releasable(m.version) || time.Since(config.LoadUpdateState().Checked) < 6*time.Hour {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rel, err := update.Latest(ctx)
	if err != nil {
		return nil
	}
	config.SaveUpdateState(config.UpdateState{Checked: time.Now(), Latest: rel.Version})
	return loadSnapshot()
}

func (m *model) upgrade(ctx context.Context) tea.Msg {
	rel, err := update.Latest(ctx)
	if err != nil {
		return actionMsg{err: err}
	}
	exe, err := launchd.Executable()
	if err == nil {
		err = update.Apply(ctx, rel, exe)
	}
	if errors.Is(err, update.ErrPermission) {
		return actionMsg{err: errors.New("no permission to replace the binary; run: sudo psnap upgrade")}
	}
	if err != nil {
		return actionMsg{err: err}
	}
	if m.snap.agentRunning {
		launchd.Restart()
	}
	return actionMsg{text: "Updated to " + rel.Version + ". Quit and reopen psnap to use it."}
}

func (m *model) settingsKey(k string) (tea.Model, tea.Cmd) {
	const n = 6
	cfg := m.cfg
	switch k {
	case "up", "k":
		m.cursor = (m.cursor + n - 1) % n
		return m, nil
	case "down", "j":
		m.cursor = (m.cursor + 1) % n
		return m, nil
	}
	if m.cursor == 0 {
		return m.folderKey(k)
	}
	activate := k == "enter" || k == " "
	left, right := k == "left" || k == "h", k == "right" || k == "l"
	if !activate && !left && !right {
		return m, nil
	}
	switch m.cursor {
	case 1:
		cfg.Photos = !cfg.Photos
	case 2:
		cfg.Videos = !cfg.Videos
	case 3:
		cfg.ByGame = !cfg.ByGame
	case 4:
		i := nearestInterval(time.Duration(cfg.Interval))
		if left {
			i = max(0, i-1)
		} else {
			i = (i + 1) % len(intervals)
			if right && i == 0 {
				i = len(intervals) - 1
			}
		}
		cfg.Interval = config.Duration(intervals[i])
	case 5:
		cfg.AutoUpdate = !cfg.AutoUpdate
	}
	return m, m.save(cfg)
}

func (m *model) folderKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "enter", " ":
		if !macos.Supported || m.busy != "" {
			return m.folderKey("e")
		}
		start := m.cfg.Dir
		if _, err := os.Stat(start); err != nil {
			start = macos.ICloudDrive()
		}
		return m, m.startBusy("Choose a folder in the window that just opened", func(ctx context.Context) tea.Msg {
			dir, err := macos.ChooseFolder(ctx, "Where should PS5 captures be saved?", start)
			return folderMsg{dir, err}
		})
	case "c":
		dir, err := config.ResolveDir("icloud")
		return m, func() tea.Msg { return folderMsg{dir, err} }
	case "e":
		m.editing = true
		m.input.SetValue(config.DisplayPath(m.cfg.Dir))
		if strings.HasPrefix(m.input.Value(), "iCloud") {
			m.input.SetValue(m.cfg.Dir)
		}
		m.input.CursorEnd()
		return m, m.input.Focus()
	}
	return m, nil
}

func (m *model) save(cfg config.Config) tea.Cmd {
	if err := cfg.Validate(); err != nil {
		m.setFlash("Not saved: "+err.Error(), true)
		return nil
	}
	if err := config.SaveConfig(cfg); err != nil {
		m.setFlash("Not saved: "+err.Error(), true)
		return nil
	}
	m.cfg = cfg
	msg := "Saved."
	if m.snap.agentRunning {
		msg += " The background agent applies it on its next cycle."
	}
	m.setFlash(msg, false)
	return loadSnapshot
}

func (m *model) saveDir(dir string) tea.Cmd {
	cfg := m.cfg
	cfg.Dir = dir
	note := config.FolderChangeNote(m.cfg.Dir, dir, !m.snap.state.LastSync.IsZero())
	cmd := m.save(cfg)
	if cmd != nil && note != "" {
		m.setFlash("Saved. "+note, false)
	}
	return cmd
}

func (m *model) startBusy(label string, fn func(ctx context.Context) tea.Msg) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	m.busy, m.cancel, m.flash = label, cancel, ""
	m.prog = progressMsg{}
	return tea.Batch(m.bar.SetPercent(0), func() tea.Msg { return fn(ctx) })
}

func (m *model) endBusy() {
	if m.cancel != nil {
		m.cancel()
	}
	m.busy, m.cancel = "", nil
}

func (m *model) startSync() tea.Cmd {
	cfg := m.cfg
	if err := cfg.Validate(); err != nil {
		m.setFlash(err.Error(), true)
		return nil
	}
	if !m.snap.signedIn {
		m.setFlash("Sign in first (press l).", true)
		return nil
	}
	return m.startBusy("Syncing", func(ctx context.Context) tea.Msg {
		res, err := m.ag.Sync(ctx, cfg)
		return syncDoneMsg{res, err}
	})
}

func (m *model) startLogin() tea.Cmd {
	if !macos.Supported {
		m.setFlash("Safari sign-in needs macOS. Use: psnap login --npsso <token>", true)
		return nil
	}
	return m.startBusy("Waiting for you to sign in in the Safari window", func(ctx context.Context) tea.Msg {
		npsso, err := macos.Login(ctx, 10*time.Minute)
		if err != nil {
			return loginDoneMsg{err: err}
		}
		tok, err := m.client.ExchangeNPSSO(ctx, npsso)
		if err == nil {
			err = config.SaveTokens(tok)
		}
		return loginDoneMsg{tok.RefreshExpiry, err}
	})
}

func (m *model) installAgent(context.Context) tea.Msg {
	if !m.snap.signedIn {
		return actionMsg{err: errors.New("sign in first (press l)")}
	}
	if !m.snap.configured {
		if err := config.SaveConfig(m.cfg); err != nil {
			return actionMsg{err: err}
		}
	}
	exe, err := launchd.Executable()
	if err != nil {
		return actionMsg{err: err}
	}
	if err := launchd.Install(exe); err != nil {
		return actionMsg{err: err}
	}
	return installedMsg{}
}

func (m *model) setFlash(s string, isErr bool) { m.flash, m.flashErr = s, isErr }

func (m *model) innerWidth() int {
	w := min(max(m.width-2, 48), 92)
	return w - 6 // border and padding
}

func (m *model) View() string {
	if !m.loaded {
		return "\n  " + m.spin.View() + " Loading…"
	}
	header := titleStyle.Render("psnap") + " " + dimStyle.Render(m.version+" · cloud captures → your folder")

	var tabs []string
	for i, name := range tabNames {
		st := tabOff
		if i == m.tab {
			st = tabOn
		}
		tabs = append(tabs, st.Render(fmt.Sprintf("%d %s", i+1, name)))
	}

	var body string
	switch m.tab {
	case tabStatus:
		body = m.viewStatus()
	case tabSettings:
		body = m.viewSettings()
	case tabLog:
		body = m.viewLog()
	}
	box := boxStyle.Width(m.innerWidth() + 4).Render(body)

	flash := ""
	if m.flash != "" {
		st := okStyle
		if m.flashErr {
			st = errStyle
		}
		flash = lipgloss.NewStyle().Width(m.innerWidth() + 6).Render(st.Render(m.flash))
	}
	if m.closeIn > 0 {
		flash = okStyle.Render(fmt.Sprintf("Agent is running in the background. Closing in %ds · press any key to stay", m.closeIn))
	}
	out := lipgloss.JoinVertical(lipgloss.Left,
		"", header, "", lipgloss.JoinHorizontal(lipgloss.Bottom, tabs...), box, flash, m.viewHelp())
	return lipgloss.NewStyle().MarginLeft(1).Render(out)
}

func row(c lipgloss.TerminalColor, label, value string) string {
	dot := "  "
	if c != nil {
		dot = lipgloss.NewStyle().Foreground(c).Render("●") + " "
	}
	return dot + labelStyle.Render(label) + value
}

func (m *model) viewStatus() string {
	s := m.snap
	var lines []string

	switch left := time.Until(s.tok.RefreshExpiry); {
	case !s.signedIn:
		lines = append(lines, row(red, "PSN", "Not signed in · press "+keyStyle.Render("l")))
	case left <= 0:
		lines = append(lines, row(red, "PSN", "Sign-in expired · press "+keyStyle.Render("l")))
	case left < 3*24*time.Hour:
		lines = append(lines, row(yellow, "PSN", "Signed in · expires in "+human(left)+" · press "+keyStyle.Render("l")+" to renew"))
	default:
		lines = append(lines, row(green, "PSN", "Signed in · valid for "+human(left)))
	}

	if s.agentRunning {
		lines = append(lines, row(green, "Agent", "Running in background · checks every "+short(time.Duration(s.cfg.Interval))))
	} else {
		lines = append(lines, row(yellow, "Agent", "Not installed · press "+keyStyle.Render("i")+" to run in background"))
	}

	switch {
	case s.syncing && m.busy == "":
		n := 0
		for _, t := range s.state.Downloaded {
			if t.After(s.state.LastSync) {
				n++
			}
		}
		lines = append(lines, row(accent, "Sync", fmt.Sprintf("%s Syncing now · %d downloaded so far", m.spin.View(), n)))
	case s.state.LastSync.IsZero():
		lines = append(lines, row(muted, "Last sync", dimStyle.Render("never")))
	default:
		c := lipgloss.TerminalColor(green)
		if s.state.LastError != "" {
			c = red
		}
		lines = append(lines, row(c, "Last sync",
			ago(s.state.LastSync)))
		if s.agentRunning {
			next := s.state.LastSync.Add(time.Duration(s.cfg.Interval))
			when := "any moment now"
			if d := time.Until(next); d > time.Minute {
				when = "in " + short(d)
			}
			lines = append(lines, row(nil, "Next sync", when))
		}
	}
	if s.state.LastError != "" {
		lines = append(lines, row(nil, "Error", errStyle.Render(truncate(s.state.LastError, m.innerWidth()-13))))
	}
	if s.err != nil {
		lines = append(lines, row(red, "Problem", truncate(s.err.Error(), m.innerWidth()-13)))
	}

	lines = append(lines, "",
		row(nil, "Folder", truncate(config.DisplayPath(s.cfg.Dir), m.innerWidth()-13)),
		row(nil, "Saving", describe(s.cfg)),
		row(nil, "Version", m.versionLine()))

	lines = append(lines, "")
	if m.busy != "" {
		lines = append(lines, m.spin.View()+" "+boldStyle.Render(m.busy)+dimStyle.Render(" · esc to cancel"))
		if m.busy == "Syncing" && m.prog.total > 0 {
			lines = append(lines, m.bar.View()+dimStyle.Render(fmt.Sprintf("  %d/%d · %d new", m.prog.done, m.prog.total, m.prog.res.New)))
		}
	} else {
		login := "Sign in with Safari"
		if s.signedIn {
			login = "Sign in again"
		}
		install := "Install agent"
		if s.agentRunning {
			install = "Restart agent"
		}
		acts := [][2]string{{"s", "Sync now"}, {"l", login}, {"i", install}, {"o", "Open folder"}}
		if s.agentRunning {
			acts = append(acts, [2]string{"u", "Remove agent"})
		}
		if update.Newer(m.version, s.upd.Latest) {
			acts = append(acts, [2]string{"U", "Update psnap"})
		}
		lines = append(lines, actions(acts, m.innerWidth()))
	}
	return strings.Join(lines, "\n")
}

func (m *model) versionLine() string {
	switch {
	case !update.Releasable(m.version):
		return m.version + dimStyle.Render(" · development build")
	case update.Newer(m.version, m.snap.upd.Latest):
		return m.version + " · " + lipgloss.NewStyle().Foreground(yellow).Render(m.snap.upd.Latest+" available") +
			" · press " + keyStyle.Render("U")
	case !m.snap.cfg.AutoUpdate:
		return m.version + dimStyle.Render(" · auto-update off")
	default:
		return m.version + dimStyle.Render(" · updates automatically")
	}
}

func actions(acts [][2]string, width int) string {
	var cells []string
	for _, a := range acts {
		cells = append(cells, lipgloss.NewStyle().Width(22).Render(keyStyle.Render(a[0])+"  "+a[1]))
	}
	perRow := max(1, width/22)
	var rows []string
	for i := 0; i < len(cells); i += perRow {
		rows = append(rows, lipgloss.JoinHorizontal(lipgloss.Top, cells[i:min(i+perRow, len(cells))]...))
	}
	return strings.Join(rows, "\n")
}

func (m *model) viewSettings() string {
	cfg := m.cfg
	toggle := func(on bool) string {
		if on {
			return okStyle.Render("● On")
		}
		return dimStyle.Render("○ Off")
	}
	folder := truncate(config.DisplayPath(cfg.Dir), m.innerWidth()-16)
	if m.editing {
		folder = m.input.View()
	}
	items := []struct{ label, value, hint string }{
		{"Folder", folder, folderHint()},
		{"Photos", toggle(cfg.Photos), "Screenshots as full resolution JPEG, the best quality the cloud offers."},
		{"Videos", toggle(cfg.Videos), "Clips as 1080p60 MP4, the best version the cloud offers. Turning this on also fetches clips already in the cloud."},
		{"By game", toggle(cfg.ByGame), "Put each game's new captures in its own sub-folder. Files already downloaded aren't rearranged."},
		{"Interval", dimStyle.Render("‹ ") + boldStyle.Render(short(time.Duration(cfg.Interval))) + dimStyle.Render(" ›"),
			"How often the agent checks for new captures. Sony deletes them after 14 days."},
		{"Updates", toggle(cfg.AutoUpdate), "Install new psnap releases automatically. The agent checks GitHub a few times a day."},
	}
	var lines []string
	for i, it := range items {
		cur := "  "
		label := labelStyle.Render(it.label)
		if i == m.cursor {
			cur = cursorStyle.Render("› ")
			label = cursorStyle.Width(11).Render(it.label)
		}
		lines = append(lines, cur+label+"  "+it.value)
	}
	hint := items[m.cursor].hint
	lines = append(lines, "", lipgloss.NewStyle().Foreground(muted).Width(m.innerWidth()).Render(hint))
	return strings.Join(lines, "\n")
}

func (m *model) viewLog() string {
	return m.vp.View()
}

func (m *model) refreshLog() {
	atBottom := m.vp.AtBottom()
	var b strings.Builder
	if m.snap.logTail != "" {
		b.WriteString(dimStyle.Render("── background agent · "+tildify(launchd.LogPath())+" ──") + "\n")
		b.WriteString(m.snap.logTail)
	}
	if len(m.session) > 0 {
		b.WriteString("\n" + dimStyle.Render("── this session ──") + "\n")
		b.WriteString(strings.Join(m.session, "\n"))
	}
	if b.Len() == 0 {
		b.WriteString(dimStyle.Render("Nothing logged yet."))
	}
	wrap := lipgloss.NewStyle().Width(m.vp.Width)
	m.vp.SetContent(wrap.Render(b.String()))
	if atBottom || m.vp.YOffset == 0 {
		m.vp.GotoBottom()
	}
}

func (m *model) viewHelp() string {
	var keys [][2]string
	switch {
	case m.editing:
		keys = [][2]string{{"enter", "save"}, {"esc", "cancel"}}
	case m.tab == tabSettings && m.cursor == 0:
		keys = [][2]string{{"enter", "choose folder"}, {"c", "iCloud Drive"}, {"e", "type path"}, {"↑↓", "move"}, {"q", "quit"}}
	case m.tab == tabSettings:
		keys = [][2]string{{"↑↓", "move"}, {"enter/space", "change"}, {"←→", "adjust"}, {"tab", "switch"}, {"q", "quit"}}
	case m.tab == tabLog:
		keys = [][2]string{{"↑↓/pgup/pgdn", "scroll"}, {"tab", "switch"}, {"q", "quit"}}
	case m.snap.agentRunning:
		keys = [][2]string{{"tab", "switch"}, {"r", "refresh"}, {"q", "close · agent keeps running"}}
	default:
		keys = [][2]string{{"tab", "switch"}, {"r", "refresh"}, {"q", "quit"}}
	}
	var parts []string
	for _, k := range keys {
		parts = append(parts, dimStyle.Render(k[0])+" "+lipgloss.NewStyle().Foreground(faint).Render(k[1]))
	}
	return " " + strings.Join(parts, dimStyle.Render("  ·  "))
}

type lineWriter struct{ ch chan tea.Msg }

func (w *lineWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		select {
		case w.ch <- logLineMsg(line):
		default:
		}
	}
	return len(p), nil
}

func tailFile(path string, maxBytes int64, maxLines int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > maxBytes {
		f.Seek(-maxBytes, io.SeekEnd)
	}
	b, _ := io.ReadAll(f)
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

func describe(c config.Config) string {
	var what []string
	if c.Photos {
		what = append(what, "Photos")
	}
	if c.Videos {
		what = append(what, "Videos")
	}
	s := strings.Join(what, " + ")
	if c.ByGame {
		return s + " · a folder per game"
	}
	return s + " · one folder"
}

func nearestInterval(d time.Duration) int {
	best := 0
	for i, v := range intervals {
		if absDur(v-d) < absDur(intervals[best]-d) {
			best = i
		}
	}
	return best
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func short(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d >= 24*time.Hour || d%time.Hour < time.Minute:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

func human(d time.Duration) string {
	if days := int(d.Hours() / 24); days >= 1 {
		if days == 1 {
			return "1 day"
		}
		return fmt.Sprintf("%d days", days)
	}
	return short(d)
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < 24*time.Hour:
		return short(d) + " ago · " + t.Format("15:04")
	default:
		return t.Format("2 Jan 15:04")
	}
}

func folderHint() string {
	const base = "New captures go here; ones already downloaded stay where they are. "
	if macos.ICloudDrive() != "" {
		return base + "Pick a folder in iCloud Drive (press c) and they show up in the Files app on your iPhone."
	}
	return base + "A Dropbox or Google Drive folder uploads them automatically."
}

func tildify(p string) string {
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}

func truncate(s string, n int) string {
	r := []rune(s)
	if n < 4 || len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
