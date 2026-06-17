package tui

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/robertherbst/recall/internal/recall"
)

type DoctorScene struct {
	env     Env
	loading bool
	report  doctorReport
	err     string
}

type doctorReport struct {
	stats                recall.DBStats
	claudeTranscripts    int
	codexTranscripts     int
	claudeRootExists     bool
	codexRootExists      bool
	codexStateExists     bool
	fts5Available        bool
	claudeConfig         string
	codexConfig          string
	claudeTranscriptRoot string
	codexTranscriptRoot  string
	codexStatePath       string
	dbPath               string
}

type doctorFinishedMsg struct {
	report doctorReport
	err    error
}

func NewDoctorScene(env Env) DoctorScene {
	return DoctorScene{env: env, loading: true}
}

func (d DoctorScene) Init() tea.Cmd { return runDoctor(d.env) }
func (d DoctorScene) Title() string { return "doctor" }

func (d DoctorScene) HelpKeys() []KeyHint {
	return []KeyHint{{"esc", "back"}, {"ctrl+c", "quit"}}
}

func (d DoctorScene) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch ev := msg.(type) {
	case tea.KeyMsg:
		if ev.String() == "esc" {
			return d, popScene()
		}
	case doctorFinishedMsg:
		d.loading = false
		d.report = ev.report
		if ev.err != nil {
			d.err = ev.err.Error()
		}
	}
	return d, nil
}

func (d DoctorScene) View() string {
	if d.loading {
		return mutedStyle.Render("checking local setup...")
	}
	if d.err != "" {
		return errStyle.Render("error: ") + d.err
	}
	r := d.report
	status := okStyle.Render("ok")
	if (!r.claudeRootExists && !r.codexRootExists) || !r.fts5Available {
		status = errStyle.Render("attention")
	}
	lines := []string{
		"status: " + status,
		"db: " + r.dbPath,
		"claude_config_dir: " + r.claudeConfig,
		"claude_transcript_root: " + r.claudeTranscriptRoot,
		fmt.Sprintf("claude_transcript_root_exists: %t", r.claudeRootExists),
		fmt.Sprintf("claude_transcripts_found: %d", r.claudeTranscripts),
		"codex_config_dir: " + r.codexConfig,
		"codex_transcript_root: " + r.codexTranscriptRoot,
		fmt.Sprintf("codex_transcript_root_exists: %t", r.codexRootExists),
		fmt.Sprintf("codex_transcripts_found: %d", r.codexTranscripts),
		"codex_state_path: " + r.codexStatePath,
		fmt.Sprintf("codex_state_exists: %t", r.codexStateExists),
		fmt.Sprintf("sqlite_fts5: %t", r.fts5Available),
		"sqlite_vec: not configured",
		"",
		fmt.Sprintf("sessions: %d", r.stats.Sessions),
		fmt.Sprintf("events: %d", r.stats.Events),
		fmt.Sprintf("chunks: %d", r.stats.Chunks),
		fmt.Sprintf("files: %d", r.stats.Files),
		fmt.Sprintf("commands: %d", r.stats.Commands),
		fmt.Sprintf("sources: %d", r.stats.Sources),
		fmt.Sprintf("errors: %d", r.stats.Errors),
	}
	return strings.Join(lines, "\n")
}

func runDoctor(env Env) tea.Cmd {
	return func() tea.Msg {
		stats, err := recall.NewSearchEngine(env.Store).Stats(context.Background())
		if err != nil {
			return doctorFinishedMsg{err: err}
		}
		report := doctorReport{
			stats:                stats,
			claudeRootExists:     pathExists(env.TranscriptRoot),
			codexRootExists:      pathExists(env.CodexTranscriptRoot),
			codexStateExists:     pathExists(recall.CodexStatePath(env.CodexDir)),
			fts5Available:        fts5Available(),
			claudeConfig:         filepath.Dir(env.TranscriptRoot),
			codexConfig:          recall.CodexConfigDir(env.CodexDir),
			claudeTranscriptRoot: env.TranscriptRoot,
			codexTranscriptRoot:  env.CodexTranscriptRoot,
			codexStatePath:       recall.CodexStatePath(env.CodexDir),
			dbPath:               env.Store.Path,
		}
		if report.claudeRootExists {
			report.claudeTranscripts, err = countTranscripts(env.TranscriptRoot)
			if err != nil {
				return doctorFinishedMsg{err: err}
			}
		}
		if report.codexRootExists {
			report.codexTranscripts, err = countTranscripts(env.CodexTranscriptRoot)
			if err != nil {
				return doctorFinishedMsg{err: err}
			}
		}
		return doctorFinishedMsg{report: report}
	}
}

func fts5Available() bool {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return false
	}
	defer db.Close()
	_, err = db.Exec("CREATE VIRTUAL TABLE IF NOT EXISTS _fts5_check USING fts5(content)")
	return err == nil
}

func countTranscripts(root string) (int, error) {
	count := 0
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), ".jsonl") {
			count++
		}
		return nil
	})
	return count, err
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
