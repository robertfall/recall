package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/robertherbst/recall/internal/recall"
)

type DetailScene struct {
	env       Env
	sessionID string
	chunkID   string
	loading   bool
	err       string
	viewport  viewport.Model
	ready     bool
}

type detailLoadedMsg struct {
	session recall.Session
	events  []recall.Event
	err     error
}

func NewDetailScene(env Env, sessionID, chunkID string) DetailScene {
	return DetailScene{env: env, sessionID: sessionID, chunkID: chunkID, loading: true}
}

func (d DetailScene) Init() tea.Cmd {
	return loadDetail(d.env, d.sessionID, d.chunkID)
}

func (d DetailScene) Title() string   { return "detail" }
func (d DetailScene) FullWidth() bool { return true }

func (d DetailScene) HelpKeys() []KeyHint {
	return []KeyHint{{"up/down", "scroll"}, {"pgup/pgdn", "page"}, {"esc", "back"}, {"ctrl+c", "quit"}}
}

func (d DetailScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.WindowSizeMsg:
		height := max(8, ev.Height-8)
		width := max(40, ev.Width-4)
		if !d.ready {
			d.viewport = viewport.New(width, height)
			d.ready = true
		} else {
			d.viewport.Width = width
			d.viewport.Height = height
		}
	case tea.KeyMsg:
		if ev.String() == "esc" {
			return d, popScene()
		}
	case detailLoadedMsg:
		d.loading = false
		if ev.err != nil {
			d.err = ev.err.Error()
			return d, nil
		}
		d.viewport.SetContent(renderSession(ev.session, ev.events))
	}
	var cmd tea.Cmd
	if d.ready {
		d.viewport, cmd = d.viewport.Update(msg)
	}
	return d, cmd
}

func (d DetailScene) View() string {
	if d.loading {
		return mutedStyle.Render("loading session context...")
	}
	if d.err != "" {
		return errStyle.Render("error: ") + d.err
	}
	return d.viewport.View()
}

func loadDetail(env Env, sessionID, chunkID string) tea.Cmd {
	return func() tea.Msg {
		session, events, err := recall.NewSearchEngine(env.Store).ShowSession(context.Background(), sessionID, chunkID, 8, false)
		return detailLoadedMsg{session: session, events: events, err: err}
	}
}

func renderSession(session recall.Session, events []recall.Event) string {
	lines := []string{
		titleStyle.Render(session.ID),
		fmt.Sprintf("source: %s", nullString(session.SourceKind, "-")),
		fmt.Sprintf("project: %s", nullString(session.ProjectPath, "-")),
		fmt.Sprintf("path: %s", session.SourcePath),
		fmt.Sprintf("started: %s  updated: %s", nullString(session.StartedAt, "-"), nullString(session.UpdatedAt, "-")),
		"",
	}
	for _, event := range events {
		header := fmt.Sprintf("[%d] %s %s %s %s", event.Seq, nullString(event.Timestamp, "-"), nullString(event.Role, "-"), nullString(event.Kind, "-"), nullString(event.ToolName, ""))
		lines = append(lines, titleStyle.Render(header))
		for _, file := range event.Files {
			if file.Operation != "" {
				lines = append(lines, "  file: "+file.Path+" ("+file.Operation+")")
			} else {
				lines = append(lines, "  file: "+file.Path)
			}
		}
		for _, command := range event.Commands {
			lines = append(lines, "  cmd: "+oneLine(command, 160))
		}
		if event.Text != "" {
			lines = append(lines, indent(event.Text, "  "))
		}
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}
