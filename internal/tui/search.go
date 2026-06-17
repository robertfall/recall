package tui

import (
	"context"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/robertherbst/recall/internal/recall"
)

type SearchScene struct {
	env     Env
	input   textinput.Model
	loading bool
	err     string
}

type searchFinishedMsg struct {
	query   string
	results []recall.SearchResult
	err     error
}

func NewSearchScene(env Env) SearchScene {
	input := textinput.New()
	input.Prompt = "query > "
	input.PromptStyle = formPromptStyle
	input.TextStyle = formTextStyle
	input.PlaceholderStyle = formPlaceholderStyle
	input.Placeholder = `path:app/services timeout payment`
	input.CharLimit = 200
	input.Width = 58
	input.Focus()
	return SearchScene{env: env, input: input}
}

func (s SearchScene) Init() tea.Cmd { return textinput.Blink }
func (s SearchScene) Title() string { return "search" }

func (s SearchScene) HelpKeys() []KeyHint {
	return []KeyHint{{"type", "query"}, {"enter", "search"}, {"esc", "back"}, {"ctrl+c", "quit"}}
}

func (s SearchScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.KeyMsg:
		switch ev.String() {
		case "esc":
			return s, popScene()
		case "enter":
			query := strings.TrimSpace(s.input.Value())
			if query == "" || s.loading {
				return s, nil
			}
			s.loading = true
			s.err = ""
			return s, runSearch(s.env, query)
		}
	case searchFinishedMsg:
		s.loading = false
		if ev.err != nil {
			s.err = ev.err.Error()
			return s, nil
		}
		return s, pushScene(NewResultsScene(s.env, ev.query, ev.results))
	}
	var cmd tea.Cmd
	s.input, cmd = s.input.Update(msg)
	return s, cmd
}

func (s SearchScene) View() string {
	lines := []string{
		subtitleStyle.Render("Search is local FTS over imported chunks. Filters: path:, tool:, project:, session:, kind:, after:, before:."),
		"",
		s.input.View(),
	}
	if s.loading {
		lines = append(lines, "", mutedStyle.Render("searching..."))
	}
	if s.err != "" {
		lines = append(lines, "", errStyle.Render("error: ")+s.err)
	}
	return strings.Join(lines, "\n")
}

func runSearch(env Env, query string) tea.Cmd {
	return func() tea.Msg {
		results, err := recall.NewSearchEngine(env.Store).Search(context.Background(), query, 25)
		if err != nil {
			return searchFinishedMsg{query: query, err: fmt.Errorf("search: %w", err)}
		}
		return searchFinishedMsg{query: query, results: results}
	}
}
