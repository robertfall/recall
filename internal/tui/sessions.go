package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/robertherbst/recall/internal/recall"
)

type SessionScene struct {
	env      Env
	input    textinput.Model
	query    string
	sessions []recall.SessionSummary
	cursor   int
	offset   int
	width    int
	height   int
	loading  bool
	err      string
	editing  bool
}

type sessionsLoadedMsg struct {
	query    string
	sessions []recall.SessionSummary
	err      error
}

func NewSessionScene(env Env) SessionScene {
	input := textinput.New()
	input.Prompt = "session > "
	input.PromptStyle = formPromptStyle
	input.TextStyle = formTextStyle
	input.PlaceholderStyle = formPlaceholderStyle
	input.Placeholder = "filter by title, project, or session id"
	input.CharLimit = 200
	input.Width = 58
	input.Blur()
	return SessionScene{env: env, input: input, loading: true}
}

func (s SessionScene) Init() tea.Cmd {
	return tea.Batch(textinput.Blink, loadSessions(s.env, ""))
}

func (s SessionScene) Title() string   { return "sessions" }
func (s SessionScene) FullWidth() bool { return true }

func (s SessionScene) HelpKeys() []KeyHint {
	if s.editing {
		return []KeyHint{{"type", "filter"}, {"enter", "search"}, {"esc", "cancel"}, {"up/down", "move"}, {"ctrl+c", "quit"}}
	}
	return []KeyHint{{"/", "filter"}, {"enter", "open"}, {"c", "context"}, {"t", "teleport"}, {"r", "rescue"}, {"up/down", "move"}, {"esc", "back"}, {"ctrl+c", "quit"}}
}

func (s SessionScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.WindowSizeMsg:
		s.width = ev.Width
		s.height = ev.Height
	case tea.KeyMsg:
		if s.editing {
			switch ev.String() {
			case "esc":
				s.input.SetValue(s.query)
				s.input.Blur()
				s.editing = false
				return s, nil
			case "enter":
				current := strings.TrimSpace(s.input.Value())
				s.loading = true
				s.err = ""
				s.query = current
				s.cursor = 0
				s.offset = 0
				s.input.Blur()
				s.editing = false
				return s, loadSessions(s.env, current)
			case "up", "k":
				if len(s.sessions) > 0 && s.cursor > 0 {
					s.cursor--
					s.keepCursorVisible()
					return s, nil
				}
			case "down", "j":
				if len(s.sessions) > 0 && s.cursor < len(s.sessions)-1 {
					s.cursor++
					s.keepCursorVisible()
					return s, nil
				}
			}
			var cmd tea.Cmd
			s.input, cmd = s.input.Update(msg)
			return s, cmd
		}
		switch ev.String() {
		case "esc":
			return s, popScene()
		case "/":
			s.input.Focus()
			s.editing = true
			return s, textinput.Blink
		case "up", "k":
			if len(s.sessions) > 0 && s.cursor > 0 {
				s.cursor--
				s.keepCursorVisible()
				return s, nil
			}
		case "down", "j":
			if len(s.sessions) > 0 && s.cursor < len(s.sessions)-1 {
				s.cursor++
				s.keepCursorVisible()
				return s, nil
			}
		case "enter":
			if len(s.sessions) > 0 {
				selected := s.sessions[s.cursor]
				return s, pushScene(NewDetailScene(s.env, selected.ID, ""))
			}
		case "c":
			if len(s.sessions) > 0 {
				selected := s.sessions[s.cursor]
				return s, pushScene(NewContextPackScene(s.env, selected.ID))
			}
		case "t":
			if len(s.sessions) > 0 {
				selected := s.sessions[s.cursor]
				return s, pushScene(NewTeleportScene(s.env, selected.ID))
			}
		case "r":
			if len(s.sessions) > 0 {
				selected := s.sessions[s.cursor]
				return s, pushScene(NewRescuePlanScene(s.env, selected.ID))
			}
		}
	case sessionsLoadedMsg:
		s.loading = false
		s.query = ev.query
		if ev.err != nil {
			s.err = ev.err.Error()
			return s, nil
		}
		s.sessions = ev.sessions
		if s.cursor >= len(s.sessions) {
			s.cursor = max(0, len(s.sessions)-1)
		}
	}
	var cmd tea.Cmd
	s.input, cmd = s.input.Update(msg)
	return s, cmd
}

func (s SessionScene) View() string {
	header := []string{
		subtitleStyle.Render("Browse recent agent sessions, then open the transcript timeline with file and command evidence."),
		s.input.View(),
	}
	if s.loading {
		header = append(header, mutedStyle.Render("loading sessions..."))
	}
	if s.err != "" {
		header = append(header, errStyle.Render("error: ")+s.err)
	}
	if len(s.sessions) == 0 {
		return strings.Join(append(header, "", rowDisabledStyle.Render("No sessions found. Run import first or clear the filter.")), "\n")
	}

	available := s.width - 8
	if available <= 0 {
		available = panelWidth
	}
	if available < 104 {
		return strings.Join(append(header, "", s.sessionList(available)), "\n")
	}
	leftWidth := max(52, available-46)
	rightWidth := available - leftWidth - 2
	height := max(14, s.height-12)
	left := selectedPaneBorderStyle.Width(leftWidth).Height(height).Render(strings.Join(append(header, "", s.sessionList(leftWidth-4)), "\n"))
	right := paneBorderStyle.Width(rightWidth).Height(height).Render(s.sessionPreview(rightWidth - 4))
	return lipgloss.JoinHorizontal(lipgloss.Top, left, " ", right)
}

func (s SessionScene) sessionList(width int) string {
	end := min(len(s.sessions), s.offset+visibleRowsForHeight(s.height))
	lines := []string{paneTitleStyle.Render(fmt.Sprintf("recent work  %d sessions", len(s.sessions))), ""}
	for index := s.offset; index < end; index++ {
		session := s.sessions[index]
		style := rowDefaultStyle
		marker := "  "
		if index == s.cursor {
			style = rowCursorStyle
			marker = "> "
		}
		title := firstNonEmpty(nullString(session.Name, ""), session.ID)
		lines = append(lines, style.Render(oneLine(marker+title, width)))
		lines = append(lines, dimStyle.Render(oneLine(sessionSummaryMeta(session), width)))
		lines = append(lines, "")
	}
	if len(s.sessions) > 0 {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("%d-%d of %d", s.offset+1, end, len(s.sessions))))
	}
	return strings.Join(lines, "\n")
}

func (s SessionScene) sessionPreview(width int) string {
	if len(s.sessions) == 0 {
		return ""
	}
	session := s.sessions[s.cursor]
	lines := []string{
		paneTitleStyle.Render("preview"),
		"",
		oneLine(firstNonEmpty(nullString(session.Name, ""), session.ID), width),
		"",
		"session: " + session.ID,
		"source: " + nullString(session.SourceKind, "-"),
		"project: " + oneLine(nullString(session.ProjectPath, "-"), max(8, width-9)),
		"thread: " + nullString(session.ThreadSource, "-"),
		"model: " + sessionModelLabel(session),
		"agent: " + sessionAgentLabel(session),
		"branch: " + nullString(session.GitBranch, "-"),
		"started: " + nullString(session.StartedAt, "-"),
		"updated: " + nullString(session.UpdatedAt, "-"),
		fmt.Sprintf("messages: %d", session.MessageCount),
		fmt.Sprintf("files: %d", session.FileCount),
		fmt.Sprintf("commands: %d", session.CommandCount),
	}
	if summary := nullString(session.Summary, ""); summary != "" {
		lines = append(lines, "", paneTitleStyle.Render("summary"), oneLine(summary, width))
	}
	lines = append(lines, "", paneTitleStyle.Render("source"), oneLine(session.SourcePath, width))
	lines = append(lines, "", dimStyle.Render("enter: timeline  c: context  t: teleport  r: rescue"))
	return strings.Join(lines, "\n")
}

func (s *SessionScene) keepCursorVisible() {
	window := visibleRowsForHeight(s.height)
	if s.cursor < s.offset {
		s.offset = s.cursor
	}
	if s.cursor >= s.offset+window {
		s.offset = s.cursor - window + 1
	}
}

func loadSessions(env Env, query string) tea.Cmd {
	return func() tea.Msg {
		sessions, err := recall.NewSearchEngine(env.Store).ListSessions(context.Background(), query, 50)
		return sessionsLoadedMsg{query: query, sessions: sessions, err: err}
	}
}

func sessionSummaryMeta(session recall.SessionSummary) string {
	parts := []string{
		nullString(session.SourceKind, "-"),
		nullString(session.ProjectPath, "-"),
		"updated " + nullString(session.UpdatedAt, "-"),
		fmt.Sprintf("%d msgs", session.MessageCount),
	}
	if model := sessionModelLabel(session); model != "-" {
		parts = append(parts, model)
	}
	if agent := sessionAgentLabel(session); agent != "-" {
		parts = append(parts, agent)
	}
	if session.FileCount > 0 {
		parts = append(parts, fmt.Sprintf("%d files", session.FileCount))
	}
	if session.CommandCount > 0 {
		parts = append(parts, fmt.Sprintf("%d cmds", session.CommandCount))
	}
	return strings.Join(parts, "  ")
}

func sessionModelLabel(session recall.SessionSummary) string {
	provider := nullString(session.ModelProvider, "")
	model := nullString(session.Model, "")
	if provider == "" {
		if model == "" {
			return "-"
		}
		return model
	}
	if model == "" {
		return provider
	}
	return provider + "/" + model
}

func sessionAgentLabel(session recall.SessionSummary) string {
	name := nullString(session.AgentNickname, "")
	role := nullString(session.AgentRole, "")
	if name == "" {
		if role == "" {
			return "-"
		}
		return role
	}
	if role == "" {
		return name
	}
	return name + ":" + role
}
