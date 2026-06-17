package tui

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/robertherbst/recall/internal/recall"
)

type importSource string

const (
	importClaude importSource = "claude"
	importCodex  importSource = "codex"
	importBoth   importSource = "both"
)

type ImportScene struct {
	env     Env
	menu    menu
	source  importSource
	loading bool
	results []importResult
	err     string
}

type importResult struct {
	Source     importSource
	Root       string
	Stats      recall.ImportStats
	CodexState recall.CodexStateStats
}

type importFinishedMsg struct {
	results []importResult
	err     error
}

func NewImportScene(env Env) ImportScene {
	return ImportScene{
		env: env,
		menu: menu{items: []menuItem{
			{Key: string(importClaude), Label: "claude  ~/.claude/projects", Help: "Import Claude Code transcripts only", Enabled: true},
			{Key: string(importCodex), Label: "codex   ~/.codex/sessions", Help: "Import Codex transcripts and enrich from state_5.sqlite", Enabled: true},
			{Key: string(importBoth), Label: "both    Claude and Codex", Help: "Refresh both local harness transcript stores", Enabled: true},
		}},
	}
}

func (i ImportScene) Init() tea.Cmd { return nil }
func (i ImportScene) Title() string { return "import" }

func (i ImportScene) HelpKeys() []KeyHint {
	if i.loading {
		return []KeyHint{{"ctrl+c", "quit"}}
	}
	return []KeyHint{{"up/down", "source"}, {"enter", "import"}, {"esc", "back"}, {"ctrl+c", "quit"}}
}

func (i ImportScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.KeyMsg:
		if i.loading {
			return i, nil
		}
		if ev.String() == "esc" {
			return i, popScene()
		}
		nextMenu, menuEvent := i.menu.handleKey(ev)
		i.menu = nextMenu
		if menuEvent.Selected != nil {
			i.source = importSource(menuEvent.Selected.Key)
			i.loading = true
			i.err = ""
			i.results = nil
			return i, runImport(i.env, i.source)
		}
	case importFinishedMsg:
		i.loading = false
		i.results = ev.results
		if ev.err != nil {
			i.err = ev.err.Error()
		}
	}
	return i, nil
}

func (i ImportScene) View() string {
	if i.loading {
		return strings.Join([]string{
			subtitleStyle.Render("Importing " + string(i.source) + " transcripts"),
			"",
			importRootLines(i.env, i.source),
			"",
			mutedStyle.Render("working..."),
		}, "\n")
	}
	lines := []string{
		subtitleStyle.Render("Choose a transcript source to refresh."),
		"",
		i.menu.view(),
	}
	if len(i.results) > 0 {
		lines = append(lines, "", paneTitleStyle.Render("last import"))
		for _, result := range i.results {
			lines = append(lines, renderImportResult(result)...)
		}
	}
	if i.err != "" {
		lines = append(lines, "", errStyle.Render("error: ")+i.err)
	} else if len(i.results) > 0 {
		lines = append(lines, "", okStyle.Render("ready"))
	}
	return strings.Join(lines, "\n")
}

func runImport(env Env, source importSource) tea.Cmd {
	return func() tea.Msg {
		results, err := importSources(context.Background(), env, source)
		return importFinishedMsg{results: results, err: err}
	}
}

func importSources(ctx context.Context, env Env, source importSource) ([]importResult, error) {
	switch source {
	case importClaude:
		result, err := importClaudeTranscripts(ctx, env)
		return []importResult{result}, err
	case importCodex:
		result, err := importCodexTranscripts(ctx, env)
		return []importResult{result}, err
	case importBoth:
		var results []importResult
		claudeResult, claudeErr := importClaudeTranscripts(ctx, env)
		results = append(results, claudeResult)
		codexResult, codexErr := importCodexTranscripts(ctx, env)
		results = append(results, codexResult)
		if claudeErr != nil && codexErr != nil {
			return results, fmt.Errorf("claude: %v; codex: %v", claudeErr, codexErr)
		}
		if claudeErr != nil {
			return results, fmt.Errorf("claude: %w", claudeErr)
		}
		if codexErr != nil {
			return results, fmt.Errorf("codex: %w", codexErr)
		}
		return results, nil
	default:
		return nil, fmt.Errorf("unsupported import source %q", source)
	}
}

func importClaudeTranscripts(ctx context.Context, env Env) (importResult, error) {
	result := importResult{Source: importClaude, Root: env.TranscriptRoot}
	stats, err := recall.NewImporter(env.Store, env.TranscriptRoot).ImportAllWithOptions(ctx, recall.DefaultImportOptions())
	result.Stats = stats
	return result, err
}

func importCodexTranscripts(ctx context.Context, env Env) (importResult, error) {
	root := env.CodexTranscriptRoot
	if root == "" {
		root = recall.CodexSessionRoot(env.CodexDir)
	}
	result := importResult{Source: importCodex, Root: root}
	importer := recall.NewImporter(env.Store, root)
	importer.Adapter = recall.CodexAdapter{}
	stats, err := importer.ImportAllWithOptions(ctx, recall.DefaultImportOptions())
	result.Stats = stats
	if err != nil {
		return result, err
	}
	stateStats, err := env.Store.EnrichCodexState(ctx, env.CodexDir)
	result.CodexState = stateStats
	return result, err
}

func renderImportResult(result importResult) []string {
	lines := []string{
		fmt.Sprintf("%s  %s", titleStyle.Render(string(result.Source)), mutedStyle.Render(result.Root)),
		"  " + result.Stats.String(),
	}
	if result.Source == importCodex {
		if result.CodexState.StateFound {
			lines = append(lines, "  "+result.CodexState.String())
		} else if result.CodexState.StatePath != "" {
			lines = append(lines, "  "+mutedStyle.Render(fmt.Sprintf("codex_state=%s found=false", result.CodexState.StatePath)))
		}
	}
	return lines
}

func importRootLines(env Env, source importSource) string {
	switch source {
	case importClaude:
		return "claude: " + env.TranscriptRoot
	case importCodex:
		return "codex:  " + firstNonEmpty(env.CodexTranscriptRoot, recall.CodexSessionRoot(env.CodexDir))
	case importBoth:
		return strings.Join([]string{
			"claude: " + env.TranscriptRoot,
			"codex:  " + firstNonEmpty(env.CodexTranscriptRoot, recall.CodexSessionRoot(env.CodexDir)),
		}, "\n")
	default:
		return string(source)
	}
}
