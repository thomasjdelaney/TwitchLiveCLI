package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
)

type liveModeModel struct {
	ctx                 context.Context
	api                 *Twitch
	interval            time.Duration
	display             string
	sortBy              string
	sortOrder           string
	viewer              viewerOptions
	streams             []Stream
	lastUpdate          time.Time
	refreshErr          error
	fetching            bool
	hasResult           bool
	deviceURL           string
	deviceCode          string
	width               int
	height              int
	scroll              int
	selected            int
	openErr             error
	launching           bool
	qualityPicker       bool
	availableQualities  []string
	selectedQuality     int
	qualityChannel      string
	spinner             spinner.Model
	spinnerTicking      bool
	activeStreams       int
	palette             colorPalette
	startStream         func(*exec.Cmd) error
	waitStream          func(*exec.Cmd) error
	prefs               preferences
	notifier            desktopNotifier
	liveSeen            bool
	previousLive        map[string]bool
	notificationErr     error
	screen              liveModeScreen
	initialScreen       liveModeScreen
	notificationManager notificationManagerModel
}

type liveModeScreen uint8

const (
	liveScreen liveModeScreen = iota
	notificationManagerScreen
)

type liveModeOptions struct {
	interval      time.Duration
	display       string
	sortBy        string
	sortOrder     string
	viewer        viewerOptions
	preferences   preferences
	initialScreen liveModeScreen
}

type liveModeResultMsg struct {
	streams []Stream
	err     error
}

type notificationResultMsg struct{ err error }

type liveModeTickMsg time.Time

type deviceAuthorizationMsg struct {
	url  string
	code string
}

type streamOpenResultMsg struct {
	err error
}

type viewerPreparedMsg struct {
	channel string
	plan    launchPlan
	err     error
}

type qualitiesDiscoveredMsg struct {
	channel   string
	qualities []string
	err       error
}

type streamFinishedMsg struct {
	channel string
	err     error
}

var rectangularDotSpinner = spinner.Spinner{
	// The two Braille dots move around the perimeter of a 2x3 cell.
	Frames: []string{"⠃", "⠉", "⠘", "⠰", "⠤", "⠆"},
	FPS:    time.Second / 8,
}

func runLiveModeTUI(ctx context.Context, api *Twitch, options liveModeOptions) error {
	if api.Auth.LogWriter == nil {
		api.Auth.LogWriter = io.Discard
	}
	uiCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	model := newLiveModeModel(uiCtx, api, options)
	program := tea.NewProgram(model, tea.WithContext(uiCtx))
	api.Auth.OnDeviceAuthorization = func(verificationURL, userCode string) {
		program.Send(deviceAuthorizationMsg{url: verificationURL, code: userCode})
	}
	if _, err := program.Run(); err != nil {
		if uiCtx.Err() != nil || errors.Is(err, tea.ErrProgramKilled) {
			return nil
		}
		return fmt.Errorf("run live mode screen: %w", err)
	}
	return nil
}

func newLiveModeModel(ctx context.Context, api *Twitch, options liveModeOptions) liveModeModel {
	notificationManager := newNotificationManagerModel(ctx, api, options.preferences, 80, 24, colorPalette{})
	notificationManager.standalone = options.initialScreen == notificationManagerScreen
	model := liveModeModel{
		ctx: ctx, api: api, interval: options.interval, display: options.display,
		sortBy: options.sortBy, sortOrder: options.sortOrder, viewer: options.viewer,
		width: 80, height: 24, selected: -1, palette: colorPalette{},
		spinner: newLoadingSpinner(colorPalette{}), prefs: options.preferences,
		notifier: beeepNotifier{}, previousLive: make(map[string]bool),
		screen: options.initialScreen, initialScreen: options.initialScreen,
		notificationManager: notificationManager,
	}
	if options.initialScreen == liveScreen {
		model.fetching = true
		model.spinnerTicking = true
	} else {
		model.notificationManager.loading = true
	}
	return model
}

func (m liveModeModel) Init() tea.Cmd {
	if m.screen == notificationManagerScreen {
		return tea.Batch(m.notificationManager.Init(), tea.RequestBackgroundColor)
	}
	return tea.Batch(m.fetch(), m.nextSpinnerTick(), tea.RequestBackgroundColor)
}

func (m liveModeModel) notify(streams []Stream) tea.Cmd {
	if len(streams) == 0 {
		return nil
	}
	return func() tea.Msg {
		var notifyErr error
		for _, stream := range streams {
			if err := m.notifier.Notify("TwitchLiveCLI", notificationBody(stream, time.Now())); err != nil {
				notifyErr = errors.Join(notifyErr, fmt.Errorf("notify %s: %w", stream.Login, err))
			}
		}
		return notificationResultMsg{err: notifyErr}
	}
}

func newLoadingSpinner(palette colorPalette) spinner.Model {
	model := spinner.New(spinner.WithSpinner(rectangularDotSpinner))
	model.Style = palette.titleStyle()
	return model
}

func (m liveModeModel) nextSpinnerTick() tea.Cmd {
	return tea.Tick(m.spinner.Spinner.FPS, func(time.Time) tea.Msg { return m.spinner.Tick() })
}

func (m *liveModeModel) startSpinner() tea.Cmd {
	if m.spinnerTicking {
		return nil
	}
	if len(m.spinner.Spinner.Frames) == 0 {
		m.spinner = newLoadingSpinner(m.palette)
	}
	m.spinnerTicking = true
	return m.nextSpinnerTick()
}

func (m liveModeModel) fetch() tea.Cmd {
	return func() tea.Msg {
		streams, err := m.api.LiveFollowedSorted(m.ctx, m.sortBy, m.sortOrder)
		return liveModeResultMsg{streams: streams, err: err}
	}
}

func (m liveModeModel) scheduleRefresh() tea.Cmd {
	return tea.Tick(m.interval, func(t time.Time) tea.Msg { return liveModeTickMsg(t) })
}

func (m liveModeModel) launchStatus() string {
	status := m.spinner.View() + " Opening stream"
	if m.viewer.Chat {
		status += " and chat"
	}
	return status
}

func (m liveModeModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.BackgroundColorMsg:
		return m.updateBackground(msg)
	case tea.WindowSizeMsg:
		return m.updateWindowSize(msg)
	case tea.KeyPressMsg:
		return m.updateKey(msg)
	case deviceAuthorizationMsg:
		m.deviceURL, m.deviceCode = msg.url, msg.code
	case spinner.TickMsg:
		return m.updateSpinner(msg)
	case notificationManagerTickMsg, followedChannelsMsg:
		return m.updateNotificationManager(msg)
	case notificationResultMsg:
		m.notificationErr = msg.err
		m.notificationManager, _, _ = m.notificationManager.Update(msg)
	case streamOpenResultMsg, streamFinishedMsg, viewerPreparedMsg, qualitiesDiscoveredMsg:
		return m.updatePlayback(message)
	case liveModeResultMsg:
		return m.updateLiveResult(msg)
	case liveModeTickMsg:
		if !m.fetching {
			m.fetching = true
			m.refreshErr = nil
			return m, tea.Batch(m.fetch(), m.startSpinner())
		}
	}
	return m, nil
}

func (m liveModeModel) View() tea.View {
	if m.screen == notificationManagerScreen {
		return m.notificationManager.View()
	}
	width := m.width
	if width < 20 {
		width = 20
	}
	if width > 160 {
		width = 160
	}
	headerTitle := "  " + m.palette.titleStyle().Render("LIVE FOLLOWED CHANNELS")
	if !m.lastUpdate.IsZero() {
		updated := "updated " + m.lastUpdate.Format("15:04:05")
		headerTitle += " · " + m.palette.mutedStyle().Italic(true).Render(updated)
	}
	header := []string{headerTitle}
	status := ""
	if m.fetching {
		if m.hasResult {
			status += " · " + m.spinner.View() + " updating"
		}
	}
	if m.launching {
		status += " · " + m.launchStatus()
	}
	if m.activeStreams > 0 {
		players := "players"
		if m.activeStreams == 1 {
			players = "player"
		}
		status += fmt.Sprintf(" · %d Streamlink %s running", m.activeStreams, players)
	}
	if m.refreshErr != nil {
		status += " · refresh failed: " + m.refreshErr.Error()
	}
	if m.openErr != nil {
		status += " · open failed: " + m.openErr.Error()
	}
	if m.notificationErr != nil {
		status += " · notification failed: " + m.notificationErr.Error()
	}
	header = append(header, wrapText(status, width))
	if m.deviceURL != "" {
		header = append(header, "Sign in: "+m.deviceURL, "Enter code: "+m.deviceCode)
	}
	header = append(header, strings.Repeat("─", width))

	var body []string
	if m.qualityPicker {
		body = append(body, "Choose stream quality", "")
		for i, quality := range m.availableQualities {
			prefix := "  "
			if i == m.selectedQuality {
				prefix = "> "
			}
			body = append(body, prefix+quality)
		}
		body = append(body, "", "↑/k up · ↓/j down · enter launch · esc cancel")
		lines := append(header, body...)
		view := tea.NewView(strings.Join(lines, "\n"))
		view.AltScreen = true
		return view
	}

	switch {
	case !m.hasResult && m.refreshErr != nil:
		body = []string{"Could not load live channels. Press r to retry."}
	case !m.hasResult && m.fetching:
		body = []string{m.spinner.View() + " Loading followed channels…"}
	default:
		rendered, _ := m.renderedStreamList(width)
		body = strings.Split(rendered, "\n")
	}

	start := m.scroll
	end := start + m.bodyHeight()
	if end > len(body) {
		end = len(body)
	}
	visible := body[start:end]
	if len(visible) < m.bodyHeight() {
		visible = append(visible, make([]string, m.bodyHeight()-len(visible))...)
	}
	lines := append(header, visible...)
	if m.refreshErr != nil && m.hasResult {
		lines = append(lines, m.palette.mutedStyle().Faint(true).Render("Showing the last successful results."))
	}
	lines = append(lines,
		m.palette.mutedStyle().Faint(true).Render(fmt.Sprintf("Refreshes automatically every %s", formatRefreshInterval(m.interval))),
		m.palette.mutedStyle().Faint(true).Render("↑/k up · ↓/j down · enter open · n notifications · pgup/pgdn scroll · r refresh · q quit"),
	)
	view := tea.NewView(strings.Join(lines, "\n"))
	view.AltScreen = true
	return view
}

func (m liveModeModel) updateNotificationManager(message tea.Msg) (tea.Model, tea.Cmd) {
	manager, cmd, closed := m.notificationManager.Update(message)
	m.notificationManager = manager
	m.prefs = manager.prefs
	if closed {
		if m.initialScreen == notificationManagerScreen {
			return m, tea.Quit
		}
		m.screen = liveScreen
		if m.fetching || m.launching {
			m.spinnerTicking = false
			return m, tea.Batch(cmd, m.startSpinner())
		}
	}
	return m, cmd
}

func (m liveModeModel) bodyHeight() int {
	headerLines := 3
	if m.deviceURL != "" {
		headerLines += 2
	}
	footerLines := 2
	if m.refreshErr != nil && m.hasResult {
		footerLines++
	}
	height := m.height - headerLines - footerLines
	if height < 1 {
		return 1
	}
	return height
}

func (m liveModeModel) maxScroll() int {
	width := m.width
	if width < 20 {
		width = 20
	}
	rendered, _ := m.renderedStreamList(width)
	count := len(strings.Split(rendered, "\n"))
	if !m.hasResult && (m.fetching || m.refreshErr != nil) {
		count = 1
	}
	max := count - m.bodyHeight()
	if max < 0 {
		return 0
	}
	return max
}

func (m liveModeModel) renderedStreamList(width int) (string, []streamLineSpan) {
	if m.display == "table" {
		return renderStreamTableWithPaletteAndSpans(m.streams, width, m.selected, m.palette)
	}
	return renderStreamCardsWithPaletteAndSpans(m.streams, width-2, m.selected, m.palette)
}

func (m *liveModeModel) moveSelection(delta int) {
	if len(m.streams) == 0 {
		return
	}
	m.selectStream(m.selected + delta)
}

func (m *liveModeModel) selectStream(index int) {
	if len(m.streams) == 0 {
		m.selected = -1
		return
	}
	if index < 0 {
		index = 0
	}
	if index >= len(m.streams) {
		index = len(m.streams) - 1
	}
	m.selected = index
	m.openErr = nil
	m.keepSelectedVisible()
}

func (m liveModeModel) openSelected() tea.Cmd {
	if m.selected < 0 || m.selected >= len(m.streams) || m.launching {
		return nil
	}
	channel := m.streams[m.selected].Login
	if m.viewer.Viewer == "streamlink" {
		return func() tea.Msg {
			qualities, err := discoverStreamQualities(m.ctx, channel)
			return qualitiesDiscoveredMsg{channel: channel, qualities: qualities, err: err}
		}
	}
	return func() tea.Msg {
		return streamOpenResultMsg{err: launchChannel(m.ctx, channel, m.viewer)}
	}
}

func preferredQualityIndex(qualities []string, preferred string) int {
	for i, quality := range qualities {
		if quality == preferred {
			return i
		}
	}
	if preferred == "middle" {
		quality, err := middleVideoQuality(qualities)
		if err == nil {
			for i, available := range qualities {
				if available == quality {
					return i
				}
			}
		}
	}
	for i, quality := range qualities {
		if quality == "best" {
			return i
		}
	}
	return 0
}

func (m liveModeModel) startStreamProcess(cmd *exec.Cmd) error {
	// Keep child I/O away from Bubble Tea's terminal. Streamlink launches the
	// configured graphical player in its own window.
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if m.startStream != nil {
		return m.startStream(cmd)
	}
	return cmd.Start()
}

func (m liveModeModel) waitForStream(cmd *exec.Cmd) error {
	if m.waitStream != nil {
		return m.waitStream(cmd)
	}
	return cmd.Wait()
}

func reconcileSelectedStream(previous []Stream, selected int, refreshed []Stream) int {
	if len(refreshed) == 0 {
		return -1
	}
	if selected < 0 || selected >= len(previous) {
		return 0
	}
	login := previous[selected].Login
	for i, stream := range refreshed {
		if strings.EqualFold(stream.Login, login) {
			return i
		}
	}
	if selected >= len(refreshed) {
		return len(refreshed) - 1
	}
	return selected
}

func (m *liveModeModel) keepSelectedVisible() {
	if m.selected < 0 || m.selected >= len(m.streams) {
		return
	}
	width := m.width
	if width < 20 {
		width = 20
	}
	if width > 160 {
		width = 160
	}
	_, spans := m.renderedStreamList(width)
	if m.selected >= len(spans) {
		return
	}
	span := spans[m.selected]
	if span.start < m.scroll {
		m.scroll = span.start
	} else if span.end > m.scroll+m.bodyHeight() {
		m.scroll = span.end - m.bodyHeight()
	}
	m.clampScroll()
}

func (m *liveModeModel) clampScroll() {
	if m.scroll < 0 {
		m.scroll = 0
	}
	if max := m.maxScroll(); m.scroll > max {
		m.scroll = max
	}
}
