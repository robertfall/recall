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

type CommandScene struct {
	env     Env
	input   textinput.Model
	query   string
	results []recall.CommandResult
	cursor  int
	offset  int
	width   int
	height  int
	loading bool
	err     string
}

type commandsLoadedMsg struct {
	query   string
	results []recall.CommandResult
	err     error
}

func NewCommandScene(env Env) CommandScene {
	input := textinput.New()
	input.Prompt = "command > "
	input.PromptStyle = formPromptStyle
	input.TextStyle = formTextStyle
	input.PlaceholderStyle = formPlaceholderStyle
	input.Placeholder = "rspec payments"
	input.CharLimit = 200
	input.Width = 58
	input.Focus()
	return CommandScene{env: env, input: input}
}

func (c CommandScene) Init() tea.Cmd   { return textinput.Blink }
func (c CommandScene) Title() string   { return "commands" }
func (c CommandScene) FullWidth() bool { return true }

func (c CommandScene) HelpKeys() []KeyHint {
	return []KeyHint{{"type", "filter"}, {"enter", "search/open"}, {"up/down", "move"}, {"esc", "back"}, {"ctrl+c", "quit"}}
}

func (c CommandScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.WindowSizeMsg:
		c.width = ev.Width
		c.height = ev.Height
	case tea.KeyMsg:
		switch ev.String() {
		case "esc":
			return c, popScene()
		case "up", "k":
			if len(c.results) > 0 && c.cursor > 0 {
				c.cursor--
				c.keepCursorVisible()
				return c, nil
			}
		case "down", "j":
			if len(c.results) > 0 && c.cursor < len(c.results)-1 {
				c.cursor++
				c.keepCursorVisible()
				return c, nil
			}
		case "enter":
			current := strings.TrimSpace(c.input.Value())
			if len(c.results) > 0 && current == c.query {
				selected := c.results[c.cursor]
				return c, pushScene(NewDetailScene(c.env, selected.SessionID, selected.EventID))
			}
			c.loading = true
			c.err = ""
			c.query = current
			c.cursor = 0
			c.offset = 0
			return c, loadCommands(c.env, current)
		}
	case commandsLoadedMsg:
		c.loading = false
		c.query = ev.query
		if ev.err != nil {
			c.err = ev.err.Error()
			return c, nil
		}
		c.results = ev.results
	}
	var cmd tea.Cmd
	c.input, cmd = c.input.Update(msg)
	return c, cmd
}

func (c CommandScene) View() string {
	header := []string{subtitleStyle.Render("Search recorded shell commands with session, project, and file context."), c.input.View()}
	if c.loading {
		header = append(header, mutedStyle.Render("searching commands..."))
	}
	if c.err != "" {
		header = append(header, errStyle.Render("error: ")+c.err)
	}
	if len(c.results) == 0 {
		return strings.Join(append(header, "", rowDisabledStyle.Render("Enter searches recent command history. Try: rspec, rake, snowflake, git")), "\n")
	}

	available := c.width - 8
	if available <= 0 {
		available = panelWidth
	}
	if available < 100 {
		return strings.Join(append(header, "", c.commandList(available)), "\n")
	}
	leftWidth := max(48, available-44)
	rightWidth := available - leftWidth - 2
	height := max(14, c.height-12)
	left := selectedPaneBorderStyle.Width(leftWidth).Height(height).Render(strings.Join(append(header, "", c.commandList(leftWidth-4)), "\n"))
	right := paneBorderStyle.Width(rightWidth).Height(height).Render(c.commandPreview(rightWidth - 4))
	return lipgloss.JoinHorizontal(lipgloss.Top, left, " ", right)
}

func (c CommandScene) commandList(width int) string {
	end := min(len(c.results), c.offset+visibleRowsForHeight(c.height))
	lines := []string{paneTitleStyle.Render(fmt.Sprintf("commands  %d results", len(c.results))), ""}
	for index := c.offset; index < end; index++ {
		result := c.results[index]
		style := rowDefaultStyle
		marker := "  "
		if index == c.cursor {
			style = rowCursorStyle
			marker = "> "
		}
		lines = append(lines, style.Render(oneLine(marker+result.Command, width)))
		lines = append(lines, dimStyle.Render(oneLine(commandMeta(result), width)))
		if len(result.Files) > 0 {
			lines = append(lines, dimStyle.Render(oneLine("file: "+result.Files[0].Path, width)))
		}
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

func (c CommandScene) commandPreview(width int) string {
	if len(c.results) == 0 {
		return ""
	}
	result := c.results[c.cursor]
	lines := []string{
		paneTitleStyle.Render("preview"),
		"",
		oneLine(result.Command, width),
		"",
		"session: " + result.SessionID,
		"source: " + nullString(result.SourceKind, "-"),
		fmt.Sprintf("turn: %d", result.EventSeq),
		"project: " + oneLine(nullString(result.ProjectPath, "-"), width-9),
		"time: " + nullString(result.Timestamp, "-"),
		"tool: " + nullString(result.ToolName, "-"),
	}
	if len(result.Files) > 0 {
		lines = append(lines, "", paneTitleStyle.Render("nearby files"))
		for _, file := range result.Files[:min(len(result.Files), 5)] {
			label := file.Path
			if file.Operation != "" {
				label += " (" + file.Operation + ")"
			}
			lines = append(lines, oneLine(label, width))
		}
	}
	lines = append(lines, "", dimStyle.Render("enter: session timeline"))
	return strings.Join(lines, "\n")
}

func (c *CommandScene) keepCursorVisible() {
	window := visibleRowsForHeight(c.height)
	if c.cursor < c.offset {
		c.offset = c.cursor
	}
	if c.cursor >= c.offset+window {
		c.offset = c.cursor - window + 1
	}
}

func loadCommands(env Env, query string) tea.Cmd {
	return func() tea.Msg {
		results, err := recall.NewSearchEngine(env.Store).SearchCommands(context.Background(), query, 50)
		return commandsLoadedMsg{query: query, results: results, err: err}
	}
}

func commandMeta(result recall.CommandResult) string {
	parts := []string{
		nullString(result.ProjectPath, "-"),
		"turn " + fmt.Sprint(result.EventSeq),
		nullString(result.Timestamp, "-"),
	}
	if len(result.Files) > 0 {
		parts = append(parts, fmt.Sprintf("%d files", len(result.Files)))
	}
	return strings.Join(parts, "  ")
}
