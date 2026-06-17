package recall

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveProjectUpdatesIndexAndMovesClaudeTranscriptDir(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	oldProject := filepath.Join(dir, "projects", "recall-old")
	newProject := filepath.Join(dir, "projects", "recall-new")
	oldClaudeDir := filepath.Join(TranscriptRoot(claudeDir), ClaudeProjectDirName(oldProject))
	newClaudeDir := filepath.Join(TranscriptRoot(claudeDir), ClaudeProjectDirName(newProject))
	if err := os.MkdirAll(oldClaudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(oldClaudeDir, "session-move.jsonl")
	writeJSONL(t, transcript, []map[string]any{
		{
			"type":      "user",
			"sessionId": "session-move",
			"timestamp": "2026-06-17T10:00:00Z",
			"cwd":       oldProject,
			"message": map[string]any{
				"role":    "user",
				"content": "Find the path rename behavior",
			},
		},
		{
			"type":      "assistant",
			"sessionId": "session-move",
			"timestamp": "2026-06-17T10:01:00Z",
			"cwd":       oldProject,
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{
						"type": "tool_use",
						"name": "Bash",
						"input": map[string]any{
							"command": "go test ./...",
						},
					},
				},
			},
		},
	})

	store := NewStore(filepath.Join(dir, "recall.sqlite3"))
	if _, err := NewImporter(store, TranscriptRoot(claudeDir)).ImportAll(ctx); err != nil {
		t.Fatal(err)
	}
	db := openTestDB(t, ctx, store)
	if _, err := db.ExecContext(ctx, `UPDATE command_runs SET cwd = ? WHERE session_id = ?`, filepath.Join(oldProject, "internal"), "session-move"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	if _, err := store.BuildLocalSyncRecords(ctx, testSyncKey(t)); err != nil {
		t.Fatal(err)
	}

	stats, err := store.MoveProject(ctx, ProjectMoveOptions{
		OldPath:   oldProject,
		NewPath:   newProject,
		ClaudeDir: claudeDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !stats.ClaudeProjectDirMoved {
		t.Fatalf("expected Claude transcript directory move, got %#v", stats)
	}
	if stats.SessionsUpdated != 1 || stats.EventsUpdated != 2 || stats.IngestSourcesUpdated != 1 {
		t.Fatalf("unexpected move stats: %#v", stats)
	}
	if stats.SyncSessionsInvalidated == 0 || stats.SyncEventsInvalidated == 0 {
		t.Fatalf("expected sync invalidation, got %#v", stats)
	}
	if _, err := os.Stat(oldClaudeDir); !os.IsNotExist(err) {
		t.Fatalf("expected old Claude directory to be gone, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(newClaudeDir, "session-move.jsonl")); err != nil {
		t.Fatalf("expected transcript at new Claude path: %v", err)
	}

	db = openTestDB(t, ctx, store)
	defer db.Close()
	var projectPath, sourcePath, cwd string
	if err := db.QueryRowContext(ctx, `SELECT project_path, source_path FROM sessions WHERE id = ?`, "session-move").Scan(&projectPath, &sourcePath); err != nil {
		t.Fatal(err)
	}
	if projectPath != newProject {
		t.Fatalf("expected project path %q, got %q", newProject, projectPath)
	}
	if !strings.HasPrefix(sourcePath, newClaudeDir) {
		t.Fatalf("expected source path under %q, got %q", newClaudeDir, sourcePath)
	}
	if err := db.QueryRowContext(ctx, `SELECT cwd FROM command_runs WHERE session_id = ?`, "session-move").Scan(&cwd); err != nil {
		t.Fatal(err)
	}
	if cwd != filepath.Join(newProject, "internal") {
		t.Fatalf("expected command cwd to move, got %q", cwd)
	}
}

func TestMoveProjectDryRunDoesNotMutate(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	oldProject := filepath.Join(dir, "projects", "dry-old")
	newProject := filepath.Join(dir, "projects", "dry-new")
	oldClaudeDir := filepath.Join(TranscriptRoot(claudeDir), ClaudeProjectDirName(oldProject))
	if err := os.MkdirAll(oldClaudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(oldClaudeDir, "dry-session.jsonl")
	writeJSONL(t, transcript, []map[string]any{
		{
			"type":      "user",
			"sessionId": "dry-session",
			"timestamp": "2026-06-17T10:00:00Z",
			"cwd":       oldProject,
			"message": map[string]any{
				"role":    "user",
				"content": "Plan a dry run",
			},
		},
	})

	store := NewStore(filepath.Join(dir, "recall.sqlite3"))
	if _, err := NewImporter(store, TranscriptRoot(claudeDir)).ImportAll(ctx); err != nil {
		t.Fatal(err)
	}
	stats, err := store.MoveProject(ctx, ProjectMoveOptions{
		OldPath:   oldProject,
		NewPath:   newProject,
		ClaudeDir: claudeDir,
		DryRun:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !stats.ClaudeProjectDirMovePlanned || stats.ClaudeProjectDirMoved {
		t.Fatalf("expected planned but unmoved Claude directory, got %#v", stats)
	}
	if _, err := os.Stat(transcript); err != nil {
		t.Fatalf("expected dry run to leave transcript in place: %v", err)
	}
	db := openTestDB(t, ctx, store)
	defer db.Close()
	var projectPath string
	if err := db.QueryRowContext(ctx, `SELECT project_path FROM sessions WHERE id = ?`, "dry-session").Scan(&projectPath); err != nil {
		t.Fatal(err)
	}
	if projectPath != oldProject {
		t.Fatalf("expected dry run to keep project path %q, got %q", oldProject, projectPath)
	}
}

func TestMoveProjectUpdatesCodexState(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	codexDir := filepath.Join(dir, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateDB, err := sql.Open("sqlite3", filepath.Join(codexDir, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stateDB.ExecContext(ctx, `CREATE TABLE threads(id TEXT PRIMARY KEY, cwd TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	oldProject := filepath.Join(dir, "projects", "codex-old")
	newProject := filepath.Join(dir, "projects", "codex-new")
	if _, err := stateDB.ExecContext(
		ctx,
		`INSERT INTO threads(id, cwd) VALUES (?, ?), (?, ?), (?, ?)`,
		"root",
		oldProject,
		"child",
		filepath.Join(oldProject, "subdir"),
		"sibling",
		oldProject+"-sibling",
	); err != nil {
		t.Fatal(err)
	}
	stateDB.Close()

	store := NewStore(filepath.Join(dir, "recall.sqlite3"))
	stats, err := store.MoveProject(ctx, ProjectMoveOptions{
		OldPath:          oldProject,
		NewPath:          newProject,
		CodexDir:         codexDir,
		UpdateCodexState: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !stats.CodexStateFound || stats.CodexStateUpdated != 2 {
		t.Fatalf("expected two Codex cwd updates, got %#v", stats)
	}

	stateDB, err = sql.Open("sqlite3", filepath.Join(codexDir, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer stateDB.Close()
	cwds := map[string]string{}
	rows, err := stateDB.QueryContext(ctx, `SELECT id, cwd FROM threads`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, cwd string
		if err := rows.Scan(&id, &cwd); err != nil {
			t.Fatal(err)
		}
		cwds[id] = cwd
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if cwds["root"] != newProject {
		t.Fatalf("expected root cwd %q, got %q", newProject, cwds["root"])
	}
	if cwds["child"] != filepath.Join(newProject, "subdir") {
		t.Fatalf("expected child cwd under new project, got %q", cwds["child"])
	}
	if cwds["sibling"] != oldProject+"-sibling" {
		t.Fatalf("expected sibling to remain unchanged, got %q", cwds["sibling"])
	}
}

func openTestDB(t *testing.T, ctx context.Context, store *Store) *sql.DB {
	t.Helper()
	db, err := store.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return db
}
