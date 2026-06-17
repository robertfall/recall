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

type FileScene struct {
	env     Env
	input   textinput.Model
	query   string
	results []recall.FileResult
	cursor  int
	offset  int
	width   int
	height  int
	loading bool
	err     string
}

type filesLoadedMsg struct {
	query   string
	results []recall.FileResult
	err     error
}

func NewFileScene(env Env) FileScene {
	input := textinput.New()
	input.Prompt = "path > "
	input.PromptStyle = formPromptStyle
	input.TextStyle = formTextStyle
	input.PlaceholderStyle = formPlaceholderStyle
	input.Placeholder = "app/models/user.rb"
	input.CharLimit = 240
	input.Width = 58
	input.Focus()
	return FileScene{env: env, input: input}
}

func (f FileScene) Init() tea.Cmd   { return textinput.Blink }
func (f FileScene) Title() string   { return "files" }
func (f FileScene) FullWidth() bool { return true }

func (f FileScene) HelpKeys() []KeyHint {
	return []KeyHint{{"type", "path"}, {"enter", "search/open"}, {"up/down", "move"}, {"esc", "back"}, {"ctrl+c", "quit"}}
}

func (f FileScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.WindowSizeMsg:
		f.width = ev.Width
		f.height = ev.Height
	case tea.KeyMsg:
		switch ev.String() {
		case "esc":
			return f, popScene()
		case "up", "k":
			if len(f.results) > 0 && f.cursor > 0 {
				f.cursor--
				f.keepCursorVisible()
				return f, nil
			}
		case "down", "j":
			if len(f.results) > 0 && f.cursor < len(f.results)-1 {
				f.cursor++
				f.keepCursorVisible()
				return f, nil
			}
		case "enter":
			current := strings.TrimSpace(f.input.Value())
			if len(f.results) > 0 && current == f.query {
				selected := f.results[f.cursor]
				return f, pushScene(NewDetailScene(f.env, selected.SessionID, selected.EventID))
			}
			f.loading = true
			f.err = ""
			f.query = current
			f.cursor = 0
			f.offset = 0
			return f, loadFiles(f.env, current)
		}
	case filesLoadedMsg:
		f.loading = false
		f.query = ev.query
		if ev.err != nil {
			f.err = ev.err.Error()
			return f, nil
		}
		f.results = ev.results
	}
	var cmd tea.Cmd
	f.input, cmd = f.input.Update(msg)
	return f, cmd
}

func (f FileScene) View() string {
	header := []string{subtitleStyle.Render("Search file paths and open sessions where an agent touched or discussed them."), f.input.View()}
	if f.loading {
		header = append(header, mutedStyle.Render("searching files..."))
	}
	if f.err != "" {
		header = append(header, errStyle.Render("error: ")+f.err)
	}
	if len(f.results) == 0 {
		return strings.Join(append(header, "", rowDisabledStyle.Render("Enter searches file history. Try: app/, spec/, db/migrate, internal/tui")), "\n")
	}

	available := f.width - 8
	if available <= 0 {
		available = panelWidth
	}
	if available < 100 {
		return strings.Join(append(header, "", f.fileList(available)), "\n")
	}
	leftWidth := max(50, available-44)
	rightWidth := available - leftWidth - 2
	height := max(14, f.height-12)
	left := selectedPaneBorderStyle.Width(leftWidth).Height(height).Render(strings.Join(append(header, "", f.fileList(leftWidth-4)), "\n"))
	right := paneBorderStyle.Width(rightWidth).Height(height).Render(f.filePreview(rightWidth - 4))
	return lipgloss.JoinHorizontal(lipgloss.Top, left, " ", right)
}

func (f FileScene) fileList(width int) string {
	end := min(len(f.results), f.offset+visibleRowsForHeight(f.height))
	lines := []string{paneTitleStyle.Render(fmt.Sprintf("files  %d results", len(f.results))), ""}
	for index := f.offset; index < end; index++ {
		result := f.results[index]
		style := rowDefaultStyle
		marker := "  "
		if index == f.cursor {
			style = rowCursorStyle
			marker = "> "
		}
		lines = append(lines, style.Render(oneLine(marker+result.Path, width)))
		lines = append(lines, dimStyle.Render(oneLine(fileMeta(result), width)))
		if len(result.Commands) > 0 {
			lines = append(lines, dimStyle.Render(oneLine("cmd: "+result.Commands[0], width)))
		}
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

func (f FileScene) filePreview(width int) string {
	if len(f.results) == 0 {
		return ""
	}
	result := f.results[f.cursor]
	lines := []string{
		paneTitleStyle.Render("preview"),
		"",
		oneLine(result.Path, width),
		"",
		"operation: " + nullString(result.Operation, "-"),
		"session: " + result.SessionID,
		"source: " + nullString(result.SourceKind, "-"),
		fmt.Sprintf("turn: %d", result.EventSeq),
		"project: " + oneLine(nullString(result.ProjectPath, "-"), width-9),
		"time: " + nullString(result.Timestamp, "-"),
		"tool: " + nullString(result.ToolName, "-"),
	}
	if len(result.Commands) > 0 {
		lines = append(lines, "", paneTitleStyle.Render("nearby commands"))
		for _, command := range result.Commands[:min(len(result.Commands), 5)] {
			lines = append(lines, oneLine(command, width))
		}
	}
	lines = append(lines, "", dimStyle.Render("enter: session timeline"))
	return strings.Join(lines, "\n")
}

func (f *FileScene) keepCursorVisible() {
	window := visibleRowsForHeight(f.height)
	if f.cursor < f.offset {
		f.offset = f.cursor
	}
	if f.cursor >= f.offset+window {
		f.offset = f.cursor - window + 1
	}
}

func loadFiles(env Env, query string) tea.Cmd {
	return func() tea.Msg {
		results, err := recall.NewSearchEngine(env.Store).SearchFiles(context.Background(), query, 50)
		return filesLoadedMsg{query: query, results: results, err: err}
	}
}

func fileMeta(result recall.FileResult) string {
	parts := []string{
		nullString(result.Operation, "-"),
		nullString(result.ProjectPath, "-"),
		"turn " + fmt.Sprint(result.EventSeq),
		nullString(result.Timestamp, "-"),
	}
	if len(result.Commands) > 0 {
		parts = append(parts, fmt.Sprintf("%d cmds", len(result.Commands)))
	}
	return strings.Join(parts, "  ")
}
