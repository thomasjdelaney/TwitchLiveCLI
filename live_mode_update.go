package main

import (
	"errors"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
)

func (m liveModeModel) updateBackground(msg tea.BackgroundColorMsg) (tea.Model, tea.Cmd) {
	if msg.IsDark() {
		m.palette = darkPalette()
	} else {
		m.palette = lightPalette()
	}
	m.spinner.Style = m.palette.titleStyle()
	m.notificationManager, _, _ = m.notificationManager.Update(msg)
	return m, nil
}

func (m liveModeModel) updateWindowSize(msg tea.WindowSizeMsg) (tea.Model, tea.Cmd) {
	m.width, m.height = msg.Width, msg.Height
	m.notificationManager, _, _ = m.notificationManager.Update(msg)
	m.clampScroll()
	return m, nil
}

func (m liveModeModel) updateKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.screen == notificationManagerScreen {
		return m.updateNotificationManager(msg)
	}
	if m.qualityPicker {
		switch msg.String() {
		case "esc", "q":
			m.qualityPicker = false
			m.availableQualities = nil
			return m, nil
		case "up", "k":
			if m.selectedQuality > 0 {
				m.selectedQuality--
			}
		case "down", "j":
			if m.selectedQuality+1 < len(m.availableQualities) {
				m.selectedQuality++
			}
		case "enter":
			if m.selectedQuality >= 0 && m.selectedQuality < len(m.availableQualities) {
				quality := m.availableQualities[m.selectedQuality]
				channel := m.qualityChannel
				m.qualityPicker = false
				m.launching = true
				return m, tea.Batch(func() tea.Msg {
					options := m.viewer
					options.Quality = quality
					plan, err := prepareLaunch(m.ctx, channel, options)
					return viewerPreparedMsg{channel: channel, plan: plan, err: err}
				}, m.startSpinner())
			}
		}
		return m, nil
	}

	switch msg.String() {
	case "q", "esc", "ctrl+c":
		return m, tea.Quit
	case "enter":
		if !m.launching {
			if cmd := m.openSelected(); cmd != nil {
				m.launching = true
				m.openErr = nil
				return m, tea.Batch(cmd, m.startSpinner())
			}
		}
	case "r":
		if !m.fetching {
			m.fetching = true
			m.refreshErr = nil
			return m, tea.Batch(m.fetch(), m.startSpinner())
		}
	case "n":
		m.screen = notificationManagerScreen
		var cmd tea.Cmd
		m.notificationManager, cmd = m.notificationManager.open()
		return m, cmd
	case "up", "k":
		m.moveSelection(-1)
	case "down", "j":
		m.moveSelection(1)
	case "pgup":
		m.scroll -= m.bodyHeight()
	case "pgdown":
		m.scroll += m.bodyHeight()
	case "home":
		m.selectStream(0)
	case "end":
		m.selectStream(len(m.streams) - 1)
	}
	m.clampScroll()
	return m, nil
}

func (m liveModeModel) updateSpinner(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.launching || m.fetching {
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	}
	m.spinnerTicking = false
	return m, nil
}

func (m liveModeModel) updatePlayback(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case streamOpenResultMsg:
		m.launching = false
		m.openErr = msg.err
	case streamFinishedMsg:
		if m.activeStreams > 0 {
			m.activeStreams--
		}
		if msg.err != nil {
			m.openErr = fmt.Errorf("Streamlink for %s: %w", msg.channel, msg.err)
		}
	case qualitiesDiscoveredMsg:
		m.launching = false
		if msg.err != nil {
			m.openErr = msg.err
			break
		}
		if len(msg.qualities) == 0 {
			m.openErr = errors.New("Streamlink returned no available qualities")
			break
		}
		m.availableQualities = msg.qualities
		m.qualityChannel = msg.channel
		m.selectedQuality = preferredQualityIndex(msg.qualities, m.viewer.Quality)
		m.qualityPicker = true
		m.openErr = nil
	case viewerPreparedMsg:
		if msg.err != nil {
			m.launching = false
			m.openErr = msg.err
			break
		}
		if err := startChat(msg.plan); err != nil {
			m.launching = false
			m.openErr = err
			break
		}
		if msg.plan.stream == nil {
			m.launching = false
			m.openErr = errors.New("Streamlink launch plan has no process")
			break
		}
		if err := m.startStreamProcess(msg.plan.stream); err != nil {
			m.launching = false
			m.openErr = fmt.Errorf("start Streamlink for %s: %w", msg.channel, err)
			break
		}
		m.launching = false
		m.activeStreams++
		return m, func() tea.Msg {
			err := m.waitForStream(msg.plan.stream)
			if err != nil {
				err = fmt.Errorf("run Streamlink: %w", err)
			}
			return streamFinishedMsg{channel: msg.channel, err: err}
		}
	}
	return m, nil
}

func (m liveModeModel) updateLiveResult(msg liveModeResultMsg) (tea.Model, tea.Cmd) {
	m.fetching = false
	m.deviceURL = ""
	m.deviceCode = ""
	if msg.err != nil {
		m.refreshErr = msg.err
	} else {
		toNotify, state := notificationsForRefresh(msg.streams, m.previousLive, m.liveSeen, m.prefs.NotifyOnStartup, m.prefs.NotificationChannels)
		m.previousLive = state
		m.liveSeen = true
		m.selected = reconcileSelectedStream(m.streams, m.selected, msg.streams)
		m.streams = msg.streams
		m.lastUpdate = time.Now()
		m.refreshErr = nil
		m.hasResult = true
		m.keepSelectedVisible()
		if cmd := m.notify(toNotify); cmd != nil {
			return m, tea.Batch(cmd, m.scheduleRefresh())
		}
	}
	m.clampScroll()
	return m, m.scheduleRefresh()
}
