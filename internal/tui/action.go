package tui

import tea "github.com/charmbracelet/bubbletea"

type ActionScene struct {
	env  Env
	menu menu
}

func NewActionScene(env Env) ActionScene {
	return ActionScene{
		env: env,
		menu: menu{items: []menuItem{
			{Key: "sessions", Label: "sessions recent agent work", Help: "Browse recent sessions with file and command counts", Enabled: true},
			{Key: "search", Label: "search   query agent history", Help: "Exact FTS search with filters like path:, tool:, project:", Enabled: true},
			{Key: "commands", Label: "commands recall shell commands", Help: "Atuin-style command history with session and file context", Enabled: true},
			{Key: "files", Label: "files    browse file-centric history", Help: "Find sessions where a path was read, edited, tested, or discussed", Enabled: true},
			{Key: "import", Label: "import   index local transcripts", Help: "Backfill or refresh Claude and Codex transcripts into SQLite", Enabled: true},
			{Key: "doctor", Label: "doctor   inspect local setup", Help: "Database counts, transcript roots, FTS availability", Enabled: true},
			{Key: "quit", Label: "quit     leave the shell", Enabled: true},
		}},
	}
}

func (a ActionScene) Init() tea.Cmd { return nil }
func (a ActionScene) Title() string { return "action" }
func (a ActionScene) View() string  { return a.menu.view() }

func (a ActionScene) HelpKeys() []KeyHint {
	return []KeyHint{{"up/down", "move"}, {"enter", "select"}, {"ctrl+c", "quit"}}
}

func (a ActionScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return a, nil
	}
	nextMenu, ev := a.menu.handleKey(k)
	a.menu = nextMenu
	if ev.Selected == nil {
		return a, nil
	}
	switch ev.Selected.Key {
	case "sessions":
		return a, pushScene(NewSessionScene(a.env))
	case "search":
		return a, pushScene(NewSearchScene(a.env))
	case "commands":
		return a, pushScene(NewCommandScene(a.env))
	case "files":
		return a, pushScene(NewFileScene(a.env))
	case "import":
		return a, pushScene(NewImportScene(a.env))
	case "doctor":
		return a, pushScene(NewDoctorScene(a.env))
	case "quit":
		return a, tea.Quit
	default:
		return a, nil
	}
}
