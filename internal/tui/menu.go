package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type menuItem struct {
	Key     string
	Label   string
	Help    string
	Enabled bool
}

type menu struct {
	items  []menuItem
	cursor int
}

type menuEvent struct {
	Back     bool
	Selected *menuItem
}

func (m menu) handleKey(k tea.KeyMsg) (menu, menuEvent) {
	switch k.String() {
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		if m.cursor < len(m.items)-1 {
			m.cursor++
		}
	case "esc":
		return m, menuEvent{Back: true}
	case "enter":
		if len(m.items) == 0 || !m.items[m.cursor].Enabled {
			return m, menuEvent{}
		}
		item := m.items[m.cursor]
		return m, menuEvent{Selected: &item}
	}
	return m, menuEvent{}
}

func (m menu) view() string {
	if len(m.items) == 0 {
		return rowDisabledStyle.Render("No actions available.")
	}
	lines := make([]string, 0, len(m.items)*2)
	for index, item := range m.items {
		marker := "  "
		style := rowDefaultStyle
		if !item.Enabled {
			style = rowDisabledStyle
		}
		if index == m.cursor {
			marker = "> "
			style = rowCursorStyle
		}
		lines = append(lines, style.Render(marker+item.Label))
		if item.Help != "" {
			lines = append(lines, dimStyle.Render("    "+oneLine(item.Help, 58)))
		}
	}
	return strings.Join(lines, "\n")
}
