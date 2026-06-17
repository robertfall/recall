package tui

import "github.com/charmbracelet/lipgloss"

var (
	colorAccent    = lipgloss.Color("#a78bfa")
	colorAccent2   = lipgloss.Color("#22d3ee")
	colorSuccess   = lipgloss.Color("#34d399")
	colorDanger    = lipgloss.Color("#f87171")
	colorMuted     = lipgloss.Color("#a1a1aa")
	colorSubtle    = lipgloss.Color("#71717a")
	colorDim       = lipgloss.Color("#52525b")
	colorCursorFg  = lipgloss.Color("#ede9fe")
	colorPanelBord = lipgloss.Color("#7c3aed")
)

const panelWidth = 76

var (
	panelStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorPanelBord).
			Padding(1, 3).
			Width(panelWidth)

	fullWidthPanelStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder(), true, false, true, false).
				BorderForeground(colorPanelBord).
				Padding(1, 1)

	titleStyle = lipgloss.NewStyle().
			Foreground(colorAccent).
			Bold(true)

	subtitleStyle = lipgloss.NewStyle().
			Foreground(colorSubtle).
			Italic(true)

	breadcrumbPastStyle   = lipgloss.NewStyle().Foreground(colorSubtle)
	breadcrumbActiveStyle = lipgloss.NewStyle().
				Foreground(colorAccent).
				Bold(true)
	breadcrumbSepStyle = lipgloss.NewStyle().Foreground(colorDim)

	helpStyle    = lipgloss.NewStyle().Foreground(colorSubtle)
	helpKeyStyle = lipgloss.NewStyle().
			Foreground(colorAccent2).
			Bold(true)
	helpSepStyle = lipgloss.NewStyle().Foreground(colorDim)

	rowDefaultStyle = lipgloss.NewStyle().Foreground(colorMuted)
	rowCursorStyle  = lipgloss.NewStyle().
			Foreground(colorAccent).
			Bold(true)
	rowDisabledStyle = lipgloss.NewStyle().
				Foreground(colorDim).
				Italic(true)

	formPromptStyle      = lipgloss.NewStyle().Foreground(colorAccent)
	formTextStyle        = lipgloss.NewStyle().Foreground(colorCursorFg)
	formPlaceholderStyle = lipgloss.NewStyle().
				Foreground(colorDim).
				Italic(true)

	okStyle = lipgloss.NewStyle().
		Foreground(colorSuccess).
		Bold(true)
	errStyle = lipgloss.NewStyle().
			Foreground(colorDanger).
			Bold(true)
	mutedStyle = lipgloss.NewStyle().Foreground(colorMuted)
	dimStyle   = lipgloss.NewStyle().Foreground(colorDim)

	paneTitleStyle = lipgloss.NewStyle().
			Foreground(colorAccent2).
			Bold(true)
	paneBorderStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorDim).
			Padding(0, 1)
	selectedPaneBorderStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorAccent).
				Padding(0, 1)
)
