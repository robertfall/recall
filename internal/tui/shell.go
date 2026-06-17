package tui

import (
	"context"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type pushSceneMsg struct {
	scene Scene
}

type popSceneMsg struct{}

type Scene interface {
	tea.Model
	Title() string
}

type KeyHint struct {
	Key    string
	Action string
}

type HelpfulScene interface {
	HelpKeys() []KeyHint
}

type FullWidthScene interface {
	FullWidth() bool
}

type Shell struct {
	stack  []Scene
	ctx    context.Context
	width  int
	height int
}

type ShellOption func(*Shell)

func WithContext(ctx context.Context) ShellOption {
	return func(s *Shell) { s.ctx = ctx }
}

func NewShell(initial Scene, opts ...ShellOption) Shell {
	s := Shell{stack: []Scene{initial}, ctx: context.Background()}
	for _, opt := range opts {
		opt(&s)
	}
	return s
}

func (s Shell) Init() tea.Cmd {
	if len(s.stack) == 0 {
		return nil
	}
	return s.active().Init()
}

func (s Shell) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ev, ok := msg.(tea.WindowSizeMsg); ok {
		s.width = ev.Width
		s.height = ev.Height
	}
	if k, ok := msg.(tea.KeyMsg); ok && k.Type == tea.KeyCtrlC {
		return s, tea.Quit
	}

	switch ev := msg.(type) {
	case pushSceneMsg:
		s.stack = append(s.stack, ev.scene)
		sizeCmd := func() tea.Msg {
			return tea.WindowSizeMsg{Width: s.width, Height: s.height}
		}
		if init := ev.scene.Init(); init != nil {
			return s, tea.Batch(init, sizeCmd)
		}
		return s, sizeCmd
	case popSceneMsg:
		if len(s.stack) > 1 {
			s.stack = s.stack[:len(s.stack)-1]
		}
		return s, nil
	}

	if len(s.stack) == 0 {
		return s, nil
	}
	next, cmd := s.active().Update(msg)
	scene, ok := next.(Scene)
	if ok {
		s.stack[len(s.stack)-1] = scene
	}
	return s, cmd
}

func (s Shell) View() string {
	if len(s.stack) == 0 {
		return ""
	}
	brand := titleStyle.Render("recall")
	body := s.breadcrumb() + "\n\n" + s.active().View()
	panel := s.renderPanel(body)
	view := lipgloss.JoinVertical(lipgloss.Center, brand, "", panel, s.help())
	if s.width > 0 && s.height > 0 {
		return lipgloss.Place(s.width, s.height, lipgloss.Center, lipgloss.Center, view)
	}
	return view
}

func (s Shell) renderPanel(body string) string {
	if fw, ok := s.active().(FullWidthScene); ok && fw.FullWidth() && s.width > 0 {
		return fullWidthPanelStyle.Width(s.width).Render(body)
	}
	return panelStyle.Render(body)
}

func (s Shell) breadcrumb() string {
	parts := make([]string, 0, len(s.stack))
	for index, scene := range s.stack {
		style := breadcrumbPastStyle
		if index == len(s.stack)-1 {
			style = breadcrumbActiveStyle
		}
		parts = append(parts, style.Render(scene.Title()))
	}
	return strings.Join(parts, breadcrumbSepStyle.Render(" / "))
}

func (s Shell) help() string {
	keys := []KeyHint{
		{"up/down", "move"},
		{"enter", "select"},
		{"esc", "back"},
		{"ctrl+c", "quit"},
	}
	if helpful, ok := s.active().(HelpfulScene); ok {
		keys = helpful.HelpKeys()
	}
	parts := make([]string, 0, len(keys))
	for _, hint := range keys {
		parts = append(parts, helpKeyStyle.Render(hint.Key)+" "+helpStyle.Render(hint.Action))
	}
	return helpStyle.Render(strings.Join(parts, helpSepStyle.Render("  ")))
}

func (s Shell) active() Scene {
	return s.stack[len(s.stack)-1]
}

func pushScene(s Scene) tea.Cmd {
	return func() tea.Msg {
		return pushSceneMsg{scene: s}
	}
}

func popScene() tea.Cmd {
	return func() tea.Msg {
		return popSceneMsg{}
	}
}
