package tui

import (
	"context"
	"io"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/robertherbst/recall/internal/recall"
)

type Env struct {
	Store               *recall.Store
	TranscriptRoot      string
	CodexDir            string
	CodexTranscriptRoot string
}

func RunShell(ctx context.Context, store *recall.Store, transcriptRoot, codexDir string, in io.Reader, out io.Writer) error {
	shell := NewShell(
		NewActionScene(Env{
			Store:               store,
			TranscriptRoot:      transcriptRoot,
			CodexDir:            codexDir,
			CodexTranscriptRoot: recall.CodexSessionRoot(codexDir),
		}),
		WithContext(ctx),
	)
	p := tea.NewProgram(
		shell,
		tea.WithInput(in),
		tea.WithOutput(out),
		tea.WithContext(ctx),
		tea.WithAltScreen(),
	)
	_, err := p.Run()
	return err
}
