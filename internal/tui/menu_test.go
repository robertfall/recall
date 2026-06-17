package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

func TestActionMenuRowsStayNarrow(t *testing.T) {
	view := NewActionScene(Env{}).View()
	for _, line := range strings.Split(view, "\n") {
		if width := lipgloss.Width(line); width > 66 {
			t.Fatalf("menu line too wide (%d): %q", width, line)
		}
	}
}

func TestCursorStyleDoesNotUnderlineRows(t *testing.T) {
	rendered := rowCursorStyle.Render("> search")
	if strings.Contains(rendered, "\x1b[4") {
		t.Fatalf("cursor style should not use underline escape: %q", rendered)
	}
}
