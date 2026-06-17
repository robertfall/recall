package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/robertherbst/recall/internal/recall"
)

const resultVisibleRows = 12

type ResultsScene struct {
	env     Env
	query   string
	results []recall.SearchResult
	cursor  int
	offset  int
	width   int
	height  int
}

func NewResultsScene(env Env, query string, results []recall.SearchResult) ResultsScene {
	return ResultsScene{env: env, query: query, results: results}
}

func (r ResultsScene) Init() tea.Cmd   { return nil }
func (r ResultsScene) Title() string   { return "results" }
func (r ResultsScene) FullWidth() bool { return true }

func (r ResultsScene) HelpKeys() []KeyHint {
	return []KeyHint{{"up/down", "move"}, {"enter", "open"}, {"esc", "back"}, {"ctrl+c", "quit"}}
}

func (r ResultsScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.WindowSizeMsg:
		r.width = ev.Width
		r.height = ev.Height
	case tea.KeyMsg:
		switch ev.String() {
		case "esc":
			return r, popScene()
		case "up", "k":
			if r.cursor > 0 {
				r.cursor--
			}
		case "down", "j":
			if r.cursor < len(r.results)-1 {
				r.cursor++
			}
		case "enter":
			if len(r.results) == 0 {
				return r, nil
			}
			selected := r.results[r.cursor]
			return r, pushScene(NewDetailScene(r.env, selected.SessionID, selected.ChunkID))
		}
	}
	r.keepCursorVisible()
	return r, nil
}

func (r ResultsScene) View() string {
	if len(r.results) == 0 {
		return strings.Join([]string{
			subtitleStyle.Render("query: " + r.query),
			"",
			rowDisabledStyle.Render("No results. Import transcripts first or broaden the query."),
		}, "\n")
	}
	available := r.width - 8
	if available <= 0 {
		available = panelWidth
	}
	if available < 112 {
		return r.compactView()
	}

	leftWidth := 24
	rightWidth := 42
	middleWidth := max(36, available-leftWidth-rightWidth-4)
	height := max(14, r.height-10)
	left := paneBorderStyle.Width(leftWidth).Height(height).Render(r.scopePane(leftWidth - 4))
	middle := selectedPaneBorderStyle.Width(middleWidth).Height(height).Render(r.resultsPane(middleWidth - 4))
	right := paneBorderStyle.Width(rightWidth).Height(height).Render(r.previewPane(rightWidth - 4))
	return lipgloss.JoinHorizontal(lipgloss.Top, left, " ", middle, " ", right)
}

func (r ResultsScene) compactView() string {
	lines := []string{subtitleStyle.Render(fmt.Sprintf("query: %s  results: %d", r.query, len(r.results))), ""}
	end := min(len(r.results), r.offset+visibleRowsForHeight(r.height))
	for index := r.offset; index < end; index++ {
		result := r.results[index]
		marker := "  "
		style := rowDefaultStyle
		if index == r.cursor {
			marker = "> "
			style = rowCursorStyle
		}
		line := fmt.Sprintf("%s%s  %s", marker, result.SessionID, oneLine(cleanSnippet(result.Snippet), 76))
		meta := fmt.Sprintf("    %s  %s  %s", nullString(result.ProjectPath, "-"), nullString(result.Kind, "-"), strings.Join(result.Why, ", "))
		lines = append(lines, style.Render(line), dimStyle.Render(meta))
	}
	if len(r.results) > resultVisibleRows {
		lines = append(lines, "", dimStyle.Render(fmt.Sprintf("%d-%d of %d", r.offset+1, end, len(r.results))))
	}
	return strings.Join(lines, "\n")
}

func (r ResultsScene) scopePane(width int) string {
	parsed := recall.ParseQuery(r.query)
	lines := []string{
		paneTitleStyle.Render("scope"),
		"",
		okStyle.Render("LOCAL ONLY"),
		oneLine("query: "+r.query, width),
		fmt.Sprintf("results: %d", len(r.results)),
	}
	if len(parsed.Filters) > 0 {
		lines = append(lines, "", paneTitleStyle.Render("filters"))
		for _, key := range []string{"project", "path", "session", "kind", "tool", "after", "before"} {
			for _, value := range parsed.Filters[key] {
				lines = append(lines, oneLine(key+":"+value, width))
			}
		}
	}
	if len(parsed.Terms) > 0 {
		lines = append(lines, "", paneTitleStyle.Render("terms"))
		for _, term := range parsed.Terms {
			lines = append(lines, oneLine(term, width))
		}
	}
	lines = append(lines, "", dimStyle.Render("enter opens session"), dimStyle.Render("esc returns"))
	return strings.Join(lines, "\n")
}

func (r ResultsScene) resultsPane(width int) string {
	lines := []string{paneTitleStyle.Render("evidence"), ""}
	end := min(len(r.results), r.offset+visibleRowsForHeight(r.height))
	for index := r.offset; index < end; index++ {
		result := r.results[index]
		style := rowDefaultStyle
		marker := "  "
		if index == r.cursor {
			style = rowCursorStyle
			marker = "> "
		}
		title := firstNonEmpty(nullString(result.SessionName, ""), result.SessionID)
		lines = append(lines, style.Render(oneLine(fmt.Sprintf("%s%s", marker, title), width)))
		lines = append(lines, dimStyle.Render(oneLine(resultMeta(result), width)))
		lines = append(lines, oneLine(cleanSnippet(result.Snippet), width))
		if len(result.Files) > 0 {
			lines = append(lines, dimStyle.Render(oneLine("file: "+result.Files[0].Path, width)))
		}
		if len(result.Commands) > 0 {
			lines = append(lines, dimStyle.Render(oneLine("cmd: "+result.Commands[0], width)))
		}
		lines = append(lines, "")
	}
	if len(r.results) > 0 {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("%d-%d of %d", r.offset+1, end, len(r.results))))
	}
	return strings.Join(lines, "\n")
}

func (r ResultsScene) previewPane(width int) string {
	if len(r.results) == 0 {
		return rowDisabledStyle.Render("No selected result.")
	}
	result := r.results[r.cursor]
	lines := []string{
		paneTitleStyle.Render("preview"),
		"",
		oneLine(firstNonEmpty(nullString(result.SessionName, ""), result.SessionID), width),
		dimStyle.Render(oneLine(nullString(result.SourceKind, "-"), width)),
		dimStyle.Render(oneLine(nullString(result.ProjectPath, "-"), width)),
		"",
		"matched: " + strings.Join(result.Why, ", "),
		"event: " + result.EventID,
		fmt.Sprintf("turn: %d", result.EventSeq),
		"type: " + nullString(result.Kind, "-"),
		"tool: " + nullString(result.ToolName, "-"),
		"time: " + nullString(result.Timestamp, "-"),
		"",
		paneTitleStyle.Render("snippet"),
		oneLine(cleanSnippet(result.Snippet), width),
	}
	if len(result.Files) > 0 {
		lines = append(lines, "", paneTitleStyle.Render("files"))
		for _, file := range result.Files[:min(len(result.Files), 4)] {
			label := file.Path
			if file.Operation != "" {
				label += " (" + file.Operation + ")"
			}
			lines = append(lines, oneLine(label, width))
		}
	}
	if len(result.Commands) > 0 {
		lines = append(lines, "", paneTitleStyle.Render("commands"))
		for _, command := range result.Commands[:min(len(result.Commands), 3)] {
			lines = append(lines, oneLine(command, width))
		}
	}
	lines = append(lines, "", dimStyle.Render("enter: session timeline"))
	return strings.Join(lines, "\n")
}

func (r *ResultsScene) keepCursorVisible() {
	window := visibleRowsForHeight(r.height)
	if r.cursor < r.offset {
		r.offset = r.cursor
	}
	if r.cursor >= r.offset+window {
		r.offset = r.cursor - window + 1
	}
}

func visibleRowsForHeight(height int) int {
	if height <= 0 {
		return resultVisibleRows
	}
	return max(4, min(14, (height-12)/4))
}

func resultMeta(result recall.SearchResult) string {
	parts := []string{
		nullString(result.SourceKind, "-"),
		nullString(result.Kind, "-"),
		"turn " + fmt.Sprint(result.EventSeq),
		nullString(result.Timestamp, "-"),
		strings.Join(result.Why, ","),
	}
	if len(result.Files) > 0 {
		parts = append(parts, fmt.Sprintf("%d files", len(result.Files)))
	}
	if len(result.Commands) > 0 {
		parts = append(parts, fmt.Sprintf("%d cmds", len(result.Commands)))
	}
	return strings.Join(parts, "  ")
}
