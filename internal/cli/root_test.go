package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/robertherbst/recall/internal/recall"
)

func TestWriteSearchResultsJSONIncludesSessionSelectionFields(t *testing.T) {
	results := []recall.SearchResult{
		{
			ChunkID:     "chunk-1",
			SessionID:   "session-1",
			EventID:     "event-1",
			EventSeq:    7,
			SessionName: sql.NullString{String: "Snowflake investigation", Valid: true},
			ProjectPath: sql.NullString{String: "/repo/project", Valid: true},
			UpdatedAt:   sql.NullString{String: "2026-06-15T05:00:00Z", Valid: true},
			Snippet:     "worked on Snowflake query executor",
			Files:       []recall.FileRef{{Path: "internal/snowflake.go", Operation: "Edit"}},
			Commands:    []string{"go test ./..."},
			Why:         []string{"fts"},
		},
	}

	var out bytes.Buffer
	if err := writeSearchResultsJSON(&out, results); err != nil {
		t.Fatal(err)
	}
	var payload []map[string]any
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload) != 1 {
		t.Fatalf("expected one result, got %#v", payload)
	}
	item := payload[0]
	if item["session_id"] != "session-1" {
		t.Fatalf("expected session_id, got %#v", item)
	}
	if !strings.Contains(item["handle"].(string), "recall://session/session-1/event/7") {
		t.Fatalf("expected recall handle, got %#v", item["handle"])
	}
	if item["teleport_command"] != "recall teleport here session-1" {
		t.Fatalf("unexpected teleport command: %#v", item["teleport_command"])
	}
}

func TestImportTargetsSupportBothAndPathInference(t *testing.T) {
	dir := t.TempDir()
	opts := options{
		claudeDir: filepath.Join(dir, ".claude"),
		codexDir:  filepath.Join(dir, ".codex"),
	}
	targets, err := importTargets(opts, "both")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 || targets[0].Source != "claude" || targets[1].Source != "codex" {
		t.Fatalf("unexpected targets: %#v", targets)
	}

	claudePath := filepath.Join(recall.TranscriptRoot(opts.claudeDir), "-tmp-project", "session.jsonl")
	codexPath := filepath.Join(recall.CodexSessionRoot(opts.codexDir), "2026", "06", "17", "rollout.jsonl")
	groups, err := groupImportPaths(targets, []string{claudePath, codexPath})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups["claude"]) != 1 || groups["claude"][0] != claudePath {
		t.Fatalf("expected Claude path group, got %#v", groups)
	}
	if len(groups["codex"]) != 1 || groups["codex"][0] != codexPath {
		t.Fatalf("expected Codex path group, got %#v", groups)
	}
}

func TestImportSourceAliasesNormalize(t *testing.T) {
	if got := normalizeImportSource("codex-tui"); got != "codex" {
		t.Fatalf("expected codex alias, got %q", got)
	}
	if got := normalizeImportSource("claude-code"); got != "claude" {
		t.Fatalf("expected claude alias, got %q", got)
	}
	if got := normalizeImportSource("all"); got != "both" {
		t.Fatalf("expected both alias, got %q", got)
	}
}
