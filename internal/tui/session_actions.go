package tui

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/robertherbst/recall/internal/recall"
)

var packBudgets = []string{"tiny", "brief", "standard", "deep"}

type ContextPackScene struct {
	env       Env
	sessionID string
	input     textinput.Model
	budget    string
	loading   bool
	err       string
	viewport  viewport.Model
	ready     bool
	content   string
}

type contextPackLoadedMsg struct {
	pack recall.EvidencePack
	err  error
}

func NewContextPackScene(env Env, sessionID string) ContextPackScene {
	input := textinput.New()
	input.Prompt = "topic > "
	input.PromptStyle = formPromptStyle
	input.TextStyle = formTextStyle
	input.PlaceholderStyle = formPlaceholderStyle
	input.Placeholder = "optional focus within this session"
	input.CharLimit = 200
	input.Width = 58
	input.Focus()
	return ContextPackScene{env: env, sessionID: sessionID, input: input, budget: "brief", loading: true}
}

func (c ContextPackScene) Init() tea.Cmd {
	return tea.Batch(textinput.Blink, loadContextPack(c.env, c.sessionID, c.input.Value(), c.budget))
}

func (c ContextPackScene) Title() string   { return "context" }
func (c ContextPackScene) FullWidth() bool { return true }

func (c ContextPackScene) HelpKeys() []KeyHint {
	return []KeyHint{{"type", "topic"}, {"enter", "build"}, {"tab", "budget"}, {"up/down", "scroll"}, {"esc", "back"}, {"ctrl+c", "quit"}}
}

func (c ContextPackScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.WindowSizeMsg:
		c.resizeViewport(ev.Width, ev.Height)
	case tea.KeyMsg:
		switch ev.String() {
		case "esc":
			return c, popScene()
		case "tab":
			c.budget = nextBudget(c.budget)
			c.loading = true
			c.err = ""
			return c, loadContextPack(c.env, c.sessionID, c.input.Value(), c.budget)
		case "enter":
			c.loading = true
			c.err = ""
			return c, loadContextPack(c.env, c.sessionID, c.input.Value(), c.budget)
		case "up", "down", "pgup", "pgdown":
			if c.ready {
				var cmd tea.Cmd
				c.viewport, cmd = c.viewport.Update(msg)
				return c, cmd
			}
		}
	case contextPackLoadedMsg:
		c.loading = false
		if ev.err != nil {
			c.err = ev.err.Error()
			return c, nil
		}
		c.content = renderContextPack(ev.pack, c.budget, c.input.Value())
		if c.ready {
			c.viewport.SetContent(c.content)
			c.viewport.GotoTop()
		}
	}
	var cmd tea.Cmd
	c.input, cmd = c.input.Update(msg)
	return c, cmd
}

func (c ContextPackScene) View() string {
	header := []string{
		subtitleStyle.Render("Build an agent-ready context pack from the selected session."),
		fmt.Sprintf("session: %s  budget: %s", c.sessionID, c.budget),
		c.input.View(),
	}
	if c.loading {
		header = append(header, mutedStyle.Render("building context pack..."))
	}
	if c.err != "" {
		header = append(header, errStyle.Render("error: ")+c.err)
	}
	if !c.ready {
		if c.content == "" {
			return strings.Join(header, "\n")
		}
		return strings.Join(append(header, "", c.content), "\n")
	}
	return strings.Join(append(header, "", c.viewport.View()), "\n")
}

func (c *ContextPackScene) resizeViewport(width, height int) {
	vw := max(40, width-4)
	vh := max(8, height-12)
	if !c.ready {
		c.viewport = viewport.New(vw, vh)
		c.ready = true
	} else {
		c.viewport.Width = vw
		c.viewport.Height = vh
	}
	if c.content != "" {
		c.viewport.SetContent(c.content)
	}
}

func loadContextPack(env Env, sessionID, topic, budget string) tea.Cmd {
	return func() tea.Msg {
		pack, err := recall.NewSearchEngine(env.Store).BuildEvidencePack(context.Background(), recall.PackOptions{
			Intent:    "context",
			Topic:     strings.TrimSpace(topic),
			SessionID: sessionID,
			Budget:    budget,
		})
		return contextPackLoadedMsg{pack: pack, err: err}
	}
}

func renderContextPack(pack recall.EvidencePack, budget, topic string) string {
	lines := []string{
		paneTitleStyle.Render("context pack"),
		fmt.Sprintf("budget: %s", budget),
		"topic: " + firstNonEmpty(strings.TrimSpace(topic), "-"),
		"",
		pack.Markdown(),
	}
	return strings.Join(lines, "\n")
}

func nextBudget(current string) string {
	for index, budget := range packBudgets {
		if budget == current {
			return packBudgets[(index+1)%len(packBudgets)]
		}
	}
	return "brief"
}

type TeleportScene struct {
	env       Env
	sessionID string
	loading   bool
	err       string
	content   string
	viewport  viewport.Model
	ready     bool
}

type teleportLoadedMsg struct {
	content string
	err     error
}

func NewTeleportScene(env Env, sessionID string) TeleportScene {
	return TeleportScene{env: env, sessionID: sessionID, loading: true}
}

func (t TeleportScene) Init() tea.Cmd { return loadTeleport(t.env, t.sessionID) }
func (t TeleportScene) Title() string { return "teleport" }
func (t TeleportScene) FullWidth() bool {
	return true
}

func (t TeleportScene) HelpKeys() []KeyHint {
	return []KeyHint{{"up/down", "scroll"}, {"pgup/pgdn", "page"}, {"esc", "back"}, {"ctrl+c", "quit"}}
}

func (t TeleportScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.WindowSizeMsg:
		t.resizeViewport(ev.Width, ev.Height)
	case tea.KeyMsg:
		if ev.String() == "esc" {
			return t, popScene()
		}
	case teleportLoadedMsg:
		t.loading = false
		if ev.err != nil {
			t.err = ev.err.Error()
			return t, nil
		}
		t.content = ev.content
		if t.ready {
			t.viewport.SetContent(t.content)
		}
	}
	var cmd tea.Cmd
	if t.ready {
		t.viewport, cmd = t.viewport.Update(msg)
	}
	return t, cmd
}

func (t TeleportScene) View() string {
	if t.loading {
		return mutedStyle.Render("building teleport continuation...")
	}
	if t.err != "" {
		return errStyle.Render("error: ") + t.err
	}
	if !t.ready {
		return t.content
	}
	return t.viewport.View()
}

func (t *TeleportScene) resizeViewport(width, height int) {
	vw := max(40, width-4)
	vh := max(8, height-8)
	if !t.ready {
		t.viewport = viewport.New(vw, vh)
		t.ready = true
	} else {
		t.viewport.Width = vw
		t.viewport.Height = vh
	}
	if t.content != "" {
		t.viewport.SetContent(t.content)
	}
}

func loadTeleport(env Env, sessionID string) tea.Cmd {
	return func() tea.Msg {
		cwd, err := os.Getwd()
		if err != nil {
			return teleportLoadedMsg{err: err}
		}
		pack, err := recall.NewSearchEngine(env.Store).BuildTeleportPack(context.Background(), recall.TeleportOptions{
			SessionID: sessionID,
			CWD:       cwd,
			Budget:    "brief",
		})
		if err != nil {
			return teleportLoadedMsg{err: err}
		}
		report := recall.ValidateTeleportPack(context.Background(), pack, cwd)
		return teleportLoadedMsg{content: report.AgentMarkdown(pack)}
	}
}

type RescuePlanScene struct {
	env       Env
	sessionID string
	loading   bool
	err       string
	content   string
	viewport  viewport.Model
	ready     bool
}

type rescuePlanLoadedMsg struct {
	plan recall.RescuePlan
	err  error
}

func NewRescuePlanScene(env Env, sessionID string) RescuePlanScene {
	return RescuePlanScene{env: env, sessionID: sessionID, loading: true}
}

func (r RescuePlanScene) Init() tea.Cmd { return loadRescuePlan(r.env, r.sessionID) }
func (r RescuePlanScene) Title() string { return "rescue" }
func (r RescuePlanScene) FullWidth() bool {
	return true
}

func (r RescuePlanScene) HelpKeys() []KeyHint {
	return []KeyHint{{"up/down", "scroll"}, {"pgup/pgdn", "page"}, {"esc", "back"}, {"ctrl+c", "quit"}}
}

func (r RescuePlanScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.WindowSizeMsg:
		r.resizeViewport(ev.Width, ev.Height)
	case tea.KeyMsg:
		if ev.String() == "esc" {
			return r, popScene()
		}
	case rescuePlanLoadedMsg:
		r.loading = false
		if ev.err != nil {
			r.err = ev.err.Error()
			return r, nil
		}
		r.content = renderRescuePlan(ev.plan)
		if r.ready {
			r.viewport.SetContent(r.content)
		}
	}
	var cmd tea.Cmd
	if r.ready {
		r.viewport, cmd = r.viewport.Update(msg)
	}
	return r, cmd
}

func (r RescuePlanScene) View() string {
	if r.loading {
		return mutedStyle.Render("building rescue plan...")
	}
	if r.err != "" {
		return errStyle.Render("error: ") + r.err
	}
	if !r.ready {
		return r.content
	}
	return r.viewport.View()
}

func (r *RescuePlanScene) resizeViewport(width, height int) {
	vw := max(40, width-4)
	vh := max(8, height-8)
	if !r.ready {
		r.viewport = viewport.New(vw, vh)
		r.ready = true
	} else {
		r.viewport.Width = vw
		r.viewport.Height = vh
	}
	if r.content != "" {
		r.viewport.SetContent(r.content)
	}
}

func loadRescuePlan(env Env, sessionID string) tea.Cmd {
	return func() tea.Msg {
		plan, err := recall.NewSearchEngine(env.Store).BuildRescuePlan(context.Background(), sessionID)
		return rescuePlanLoadedMsg{plan: plan, err: err}
	}
}

func renderRescuePlan(plan recall.RescuePlan) string {
	lines := []string{
		paneTitleStyle.Render("rescue plan"),
		fmt.Sprintf("session: %s", plan.Session.SessionID),
		fmt.Sprintf("risk: %s  tokens: %d  bytes: %d", plan.Session.Risk, plan.EstimatedTokens, plan.TranscriptBytes),
		fmt.Sprintf("exclude candidates: %d  estimated savings: %d", plan.Suggestions.ExcludeCandidates, plan.Suggestions.EstimatedSavings),
		"",
	}
	for _, note := range plan.Notes {
		lines = append(lines, "note: "+note)
	}
	lines = append(lines, "", paneTitleStyle.Render("events"))
	for _, event := range plan.Events {
		marker := " "
		if event.SuggestedAction == "exclude" {
			marker = "!"
		}
		lines = append(lines, fmt.Sprintf("%s seq=%d tokens=%d bytes=%d kind=%s tool=%s", marker, event.Seq, event.EstimatedTokens, event.Bytes, firstNonEmpty(event.Kind, "-"), firstNonEmpty(event.ToolName, "-")))
		if event.SuggestionReason != "" {
			lines = append(lines, "  suggestion="+event.SuggestedAction+" reason="+event.SuggestionReason)
		}
		if len(event.Files) > 0 {
			var files []string
			for _, file := range event.Files {
				files = append(files, file.Path)
			}
			lines = append(lines, "  files="+strings.Join(files, ", "))
		}
		if len(event.Commands) > 0 {
			lines = append(lines, "  commands="+oneLine(strings.Join(event.Commands, " | "), 180))
		}
		if event.Preview != "" {
			lines = append(lines, "  "+oneLine(event.Preview, 220))
		}
	}
	return strings.Join(lines, "\n")
}
