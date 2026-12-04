package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/daviddwlee84/lazylongarm/internal/hubjournal"
)

const hubLogBuffer = 1000

type hubLogState struct {
	stream   *hubLogStream
	entries  []hubjournal.Entry
	err      error
	warnings bool
	match    string
	input    textinput.Model
}

type hubLogStream struct {
	cancel context.CancelFunc
	events chan hubLogEvent
}

type hubLogEvent struct {
	entry hubjournal.Entry
	err   error
}

type hubLogBatch struct {
	stream  *hubLogStream
	entries []hubjournal.Entry
	err     error
	first   bool
}

func (m *Model) openHubLog() tea.Cmd {
	if m.hubLog != nil {
		m.closeHubLog()
		return nil
	}
	input := textinput.New()
	input.Prompt = "/ "
	input.CharLimit = 256
	input.Placeholder = "filter by message or worker"
	input.SetStyles(textinput.Styles{Focused: textinput.StyleState{
		Text: m.th.Text, Prompt: m.th.Accent, Placeholder: m.th.Muted,
	}})
	m.hubLog = &hubLogState{input: input}
	return m.startHubLog()
}

func (m *Model) startHubLog() tea.Cmd {
	log := m.hubLog
	if log.stream != nil {
		log.stream.cancel()
	}
	log.err = nil
	ctx, cancel := context.WithCancel(m.opts.Ctx)
	stream := &hubLogStream{cancel: cancel, events: make(chan hubLogEvent, 128)}
	log.stream = stream
	m.focusDetail, m.detailFollow, m.detailScroll, m.drag = true, true, 0, nil
	host := m.hub.SSHHost
	go func() {
		defer close(stream.events)
		err := hubjournal.Read(ctx, host, hubjournal.Options{Lines: hubjournal.DefaultLines, Follow: true}, func(entry hubjournal.Entry) error {
			select {
			case stream.events <- hubLogEvent{entry: entry}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		select {
		case stream.events <- hubLogEvent{err: err}:
		case <-ctx.Done():
		}
	}()
	return waitHubLog(stream, true)
}

func waitHubLog(stream *hubLogStream, first bool) tea.Cmd {
	return func() tea.Msg {
		msg := hubLogBatch{stream: stream, first: first}
		for i := 0; i < 128; i++ {
			if i > 0 && len(stream.events) == 0 {
				break
			}
			event, ok := <-stream.events
			if !ok {
				break
			}
			if event.err != nil {
				msg.err = event.err
				break
			}
			msg.entries = append(msg.entries, event.entry)
		}
		return msg
	}
}

func (m *Model) addHubLogs(msg hubLogBatch) tea.Cmd {
	log := m.hubLog
	if log == nil || log.stream != msg.stream {
		return nil
	}
	if msg.first && len(msg.entries) > 0 {
		log.entries = nil // Replace the old snapshot only after reconnect yields data.
	}
	log.entries = append(log.entries, msg.entries...)
	overflow := len(log.entries) - hubLogBuffer
	if overflow > 0 {
		if !m.detailFollow {
			width := m.layout().detail.Inner().W
			removed := len(m.hubLogRows(log.entries[:overflow], width))
			m.detailScroll = max(0, m.detailScroll-removed)
			m.drag = nil
		}
		log.entries = slices.Delete(log.entries, 0, overflow)
	}
	if msg.err != nil {
		log.err = msg.err
		return nil
	}
	if len(msg.entries) == 0 {
		return nil
	}
	return waitHubLog(msg.stream, false)
}

func (m *Model) closeHubLog() {
	if m.hubLog == nil {
		return
	}
	if m.hubLog.stream != nil {
		m.hubLog.stream.cancel()
	}
	m.hubLog = nil
	m.detailFollow, m.detailScroll, m.drag = false, 0, nil
}

func (m *Model) hubLogKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	log := m.hubLog
	if log.input.Focused() {
		switch msg.String() {
		case "esc":
			log.input.Blur()
		case "enter":
			log.match = strings.TrimSpace(log.input.Value())
			log.input.Blur()
			m.detailScroll, m.detailFollow, m.drag = 0, true, nil
		default:
			var cmd tea.Cmd
			log.input, cmd = log.input.Update(msg)
			return true, cmd
		}
		return true, nil
	}
	switch msg.String() {
	case "esc", "L":
		m.closeHubLog()
	case "/":
		log.input.SetValue(log.match)
		log.input.CursorEnd()
		log.input.SetWidth(max(1, m.layout().detail.Inner().W-2))
		return true, log.input.Focus()
	case "w":
		log.warnings = !log.warnings
		m.detailScroll, m.detailFollow, m.drag = 0, true, nil
	case "f":
		m.detailScroll, m.detailFollow = m.layout().dOff, !m.detailFollow
	case "end", "G":
		m.detailFollow = true
	case "home":
		m.scrollDetail(m.layout(), -1<<30)
	case "r":
		return true, m.startHubLog()
	default:
		return false, nil
	}
	return true, nil
}

func (m *Model) hubLogRows(entries []hubjournal.Entry, width int) []string {
	log := m.hubLog
	level := ""
	if log.warnings {
		level = "warn"
	}
	filter, _ := hubjournal.NewFilter(level, log.match)
	var rows []string
	for _, entry := range entries {
		if filter.Matches(entry) {
			line := hubjournal.Render(entry, m.th, "Jan 02 15:04:05")
			rows = append(rows, strings.Split(ansi.Wrap(line, max(1, width), ""), "\n")...)
		}
	}
	return rows
}

func (m *Model) hubLogLines(width int) ([]string, int) {
	log := m.hubLog
	state := "Following"
	if !m.detailFollow {
		state = "Scroll paused"
	}
	if log.err != nil {
		state = "Disconnected · r reconnects"
	}
	level := "all levels"
	if log.warnings {
		level = "warnings + errors"
	}
	lines := []string{m.th.Accent.Render(state) + m.th.Muted.Render(" · "+level)}
	switch {
	case log.input.Focused():
		input := log.input
		input.SetWidth(max(1, width-2))
		lines = append(lines, input.View())
	case log.match != "":
		lines = append(lines, m.th.Muted.Render("Filter "+fmt.Sprintf("%q", log.match)))
	}
	if log.err != nil {
		lines = append(lines, m.th.Err.Render(shortErr(log.err)))
	}
	pin := len(lines)
	rows := m.hubLogRows(log.entries, width)
	if len(rows) == 0 {
		empty := "Waiting for journal entries…"
		if len(log.entries) > 0 {
			empty = "No matching entries."
		} else if log.err != nil {
			empty = "No entries received."
		}
		rows = append(rows, m.th.Muted.Render(empty))
	}
	return append(lines, rows...), pin
}
