package recall

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportIsIdempotentAndSearchable(t *testing.T) {
	fixture := newFixture(t)
	importer := NewImporter(fixture.store, fixture.root)

	first, err := importer.ImportAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := importer.ImportAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if first.EventsInserted != 3 {
		t.Fatalf("expected 3 events inserted, got %d", first.EventsInserted)
	}
	if first.ChunksInserted < 2 {
		t.Fatalf("expected at least 2 chunks inserted, got %d", first.ChunksInserted)
	}
	if first.FileRefsInserted != 1 {
		t.Fatalf("expected 1 file ref, got %d", first.FileRefsInserted)
	}
	if first.CommandRefsInserted != 1 {
		t.Fatalf("expected 1 command ref, got %d", first.CommandRefsInserted)
	}
	if second.EventsInserted != 0 {
		t.Fatalf("expected idempotent import, got %d new events", second.EventsInserted)
	}

	engine := NewSearchEngine(fixture.store)
	results, err := engine.Search(context.Background(), "path:app/services/payments.rb timeout", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 {
		t.Fatal("expected path-filtered timeout result")
	}
	if results[0].SessionID != "session-1" {
		t.Fatalf("expected session-1, got %s", results[0].SessionID)
	}
	if !contains(results[0].Why, "fts") || !contains(results[0].Why, "path:app/services/payments.rb") {
		t.Fatalf("unexpected why values: %#v", results[0].Why)
	}

	toolResults, err := engine.Search(context.Background(), "tool:Bash rspec", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(toolResults) == 0 {
		t.Fatal("expected tool-filtered result")
	}
	if !contains(toolResults[0].Why, "tool:Bash") {
		t.Fatalf("unexpected tool why values: %#v", toolResults[0].Why)
	}
}

func TestImportWithExplicitParallelOptions(t *testing.T) {
	fixture := newFixture(t)
	second := filepath.Join(filepath.Dir(fixture.transcript), "session-2.jsonl")
	writeJSONL(t, second, []map[string]any{
		{
			"type":      "user",
			"sessionId": "session-2",
			"timestamp": "2026-06-11T11:00:00Z",
			"cwd":       "/tmp/project",
			"message": map[string]any{
				"role":    "user",
				"content": "Find Snowflake query executor errors",
			},
		},
	})

	stats, err := NewImporter(fixture.store, fixture.root).ImportPathsWithOptions(
		context.Background(),
		[]string{fixture.transcript, second},
		ImportOptions{Workers: 4, BatchSize: 1},
	)
	if err != nil {
		t.Fatal(err)
	}
	if stats.FilesSeen != 2 {
		t.Fatalf("expected 2 files seen, got %d", stats.FilesSeen)
	}
	if stats.FilesChanged != 2 {
		t.Fatalf("expected 2 files changed, got %d", stats.FilesChanged)
	}
	if stats.EventsInserted != 4 {
		t.Fatalf("expected 4 events inserted, got %d", stats.EventsInserted)
	}

	results, err := NewSearchEngine(fixture.store).Search(context.Background(), "Snowflake", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].SessionID != "session-2" {
		t.Fatalf("expected session-2 Snowflake result, got %#v", results)
	}
}

func TestImportCodexTranscript(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, ".codex", "sessions", "2026", "06", "17")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(root, "rollout-2026-06-17T10-00-00-019ed502-0000-7000-8000-000000000000.jsonl")
	writeJSONL(t, transcript, []map[string]any{
		{
			"timestamp": "2026-06-17T10:00:00Z",
			"type":      "session_meta",
			"payload": map[string]any{
				"id":             "019ed502-0000-7000-8000-000000000000",
				"timestamp":      "2026-06-17T10:00:00Z",
				"cwd":            "/tmp/project",
				"model_provider": "openai",
				"thread_source":  "primary",
			},
		},
		{
			"timestamp": "2026-06-17T10:00:05Z",
			"type":      "event_msg",
			"payload": map[string]any{
				"type":    "user_message",
				"message": "Find the multiselect dropdown work in the sales dashboard",
			},
		},
		{
			"timestamp": "2026-06-17T10:00:10Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message",
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "output_text", "text": "I found the sales dashboard dropdown component."},
				},
			},
		},
		{
			"timestamp": "2026-06-17T10:00:20Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":      "function_call",
				"name":      "exec_command",
				"call_id":   "call-test",
				"arguments": `{"cmd":"go test ./...","workdir":"/tmp/project"}`,
			},
		},
		{
			"timestamp": "2026-06-17T10:00:25Z",
			"type":      "event_msg",
			"payload": map[string]any{
				"type":      "exec_command_end",
				"call_id":   "call-test",
				"command":   "go test ./...",
				"cwd":       "/tmp/project",
				"exit_code": 1,
				"output":    "FAIL sales dashboard dropdown specs",
			},
		},
		{
			"timestamp": "2026-06-17T10:00:30Z",
			"type":      "event_msg",
			"payload": map[string]any{
				"type":    "patch_apply_end",
				"call_id": "call-patch",
				"stdout":  "Success. Updated the following files:\nM app/components/dropdown.go",
				"changes": map[string]any{
					"app/components/dropdown.go": map[string]any{"type": "update"},
				},
			},
		},
	})

	store := NewStore(filepath.Join(dir, "recall.sqlite3"))
	importer := NewImporter(store, filepath.Join(dir, ".codex", "sessions"))
	importer.Adapter = CodexAdapter{}
	stats, err := importer.ImportAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.EventsInserted != 6 {
		t.Fatalf("expected 6 codex events inserted, got %d", stats.EventsInserted)
	}

	engine := NewSearchEngine(store)
	results, err := engine.Search(context.Background(), "multiselect dashboard", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 || results[0].SessionID != "019ed502-0000-7000-8000-000000000000" {
		t.Fatalf("expected codex session search result, got %#v", results)
	}
	if !results[0].ProjectPath.Valid || results[0].ProjectPath.String != "/tmp/project" {
		t.Fatalf("expected codex cwd as project path, got %#v", results[0].ProjectPath)
	}

	commands, err := engine.SearchCommands(context.Background(), "go test", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(commands) == 0 {
		t.Fatal("expected codex command result")
	}

	failures, err := engine.SearchFailures(context.Background(), "dashboard", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(failures) == 0 || failures[0].Status != "failed" {
		t.Fatalf("expected failed codex command result, got %#v", failures)
	}

	files, err := engine.SearchFiles(context.Background(), "dropdown.go", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 || files[0].Path != "app/components/dropdown.go" {
		t.Fatalf("expected codex file result, got %#v", files)
	}
}

func TestEnrichCodexStateUpdatesImportedSessionsOnly(t *testing.T) {
	dir := t.TempDir()
	codexHome := filepath.Join(dir, ".codex")
	root := filepath.Join(codexHome, "sessions", "2026", "06", "17")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	threadID := "019ed502-1111-7000-8000-000000000000"
	transcript := filepath.Join(root, "rollout-2026-06-17T10-00-00-"+threadID+".jsonl")
	writeJSONL(t, transcript, []map[string]any{
		{
			"timestamp": "2026-06-17T10:00:00Z",
			"type":      "session_meta",
			"payload": map[string]any{
				"id":        threadID,
				"timestamp": "2026-06-17T10:00:00Z",
				"cwd":       "/tmp/project",
			},
		},
		{
			"timestamp": "2026-06-17T10:00:05Z",
			"type":      "event_msg",
			"payload": map[string]any{
				"type":    "user_message",
				"message": "Work on sales dashboard filters",
			},
		},
	})
	createCodexState(t, codexHome, transcript, threadID)

	store := NewStore(filepath.Join(dir, "recall.sqlite3"))
	importer := NewImporter(store, filepath.Join(codexHome, "sessions"))
	importer.Adapter = CodexAdapter{}
	if _, err := importer.ImportAll(context.Background()); err != nil {
		t.Fatal(err)
	}

	stats, err := store.EnrichCodexState(context.Background(), codexHome)
	if err != nil {
		t.Fatal(err)
	}
	if !stats.StateFound {
		t.Fatal("expected codex state to be found")
	}
	if stats.ThreadsSeen != 2 {
		t.Fatalf("expected 2 codex threads seen, got %d", stats.ThreadsSeen)
	}
	if stats.SessionsUpdated != 1 {
		t.Fatalf("expected only imported session to be enriched, got %d", stats.SessionsUpdated)
	}
	if stats.EdgesUpserted != 1 {
		t.Fatalf("expected one edge upserted, got %d", stats.EdgesUpserted)
	}

	sessions, err := NewSearchEngine(store).ListSessions(context.Background(), "Multiselect", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("expected enriched session lookup, got %#v", sessions)
	}
	session := sessions[0]
	if session.ID != threadID {
		t.Fatalf("expected thread %s, got %s", threadID, session.ID)
	}
	if !session.Name.Valid || session.Name.String != "Multiselect dropdown investigation" {
		t.Fatalf("expected enriched title, got %#v", session.Name)
	}
	if !session.ModelProvider.Valid || session.ModelProvider.String != "openai" {
		t.Fatalf("expected model provider, got %#v", session.ModelProvider)
	}
	if !session.AgentNickname.Valid || session.AgentNickname.String != "Bohr" {
		t.Fatalf("expected agent nickname, got %#v", session.AgentNickname)
	}

	db, err := store.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var sessionCount int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM sessions").Scan(&sessionCount); err != nil {
		t.Fatal(err)
	}
	if sessionCount != 1 {
		t.Fatalf("expected enrichment not to create empty sessions, got %d sessions", sessionCount)
	}
	var edgeCount int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM session_edges WHERE parent_session_id = ? AND child_session_id = ?", "parent-thread", threadID).Scan(&edgeCount); err != nil {
		t.Fatal(err)
	}
	if edgeCount != 1 {
		t.Fatalf("expected session edge, got %d", edgeCount)
	}
}

func TestSearchCommandsReturnsSessionContext(t *testing.T) {
	fixture := newFixture(t)
	importer := NewImporter(fixture.store, fixture.root)
	if _, err := importer.ImportAll(context.Background()); err != nil {
		t.Fatal(err)
	}

	results, err := NewSearchEngine(fixture.store).SearchCommands(context.Background(), "rspec payments", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected one command result, got %d", len(results))
	}
	if results[0].SessionID != "session-1" {
		t.Fatalf("expected session-1, got %s", results[0].SessionID)
	}
	if !strings.Contains(results[0].Command, "bundle exec rspec") {
		t.Fatalf("unexpected command: %s", results[0].Command)
	}
	if len(results[0].Files) != 1 || results[0].Files[0].Path != "app/services/payments.rb" {
		t.Fatalf("expected nearby file evidence, got %#v", results[0].Files)
	}
}

func TestSearchFailuresReturnsFailedCommandRuns(t *testing.T) {
	fixture := newFixture(t)
	transcript := filepath.Join(filepath.Dir(fixture.transcript), "session-failure.jsonl")
	writeJSONL(t, transcript, []map[string]any{
		{
			"type":      "assistant",
			"sessionId": "session-failure",
			"timestamp": "2026-06-11T12:00:00Z",
			"cwd":       "/tmp/project",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{
						"type": "tool_use",
						"name": "Bash",
						"input": map[string]any{
							"command": "bundle exec rspec spec/services/payments_spec.rb",
						},
					},
				},
			},
		},
		{
			"type":      "user",
			"sessionId": "session-failure",
			"timestamp": "2026-06-11T12:00:05Z",
			"cwd":       "/tmp/project",
			"message": map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type":    "tool_result",
						"content": "Command failed with exit code 1\nMissing RAILS_ENV=test",
					},
				},
			},
		},
		{
			"type":      "assistant",
			"sessionId": "session-failure",
			"timestamp": "2026-06-11T12:01:00Z",
			"cwd":       "/tmp/project",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{
						"type": "tool_use",
						"name": "Bash",
						"input": map[string]any{
							"command": "RAILS_ENV=test bundle exec rspec spec/services/payments_spec.rb",
						},
					},
				},
			},
		},
		{
			"type":      "user",
			"sessionId": "session-failure",
			"timestamp": "2026-06-11T12:01:05Z",
			"cwd":       "/tmp/project",
			"message": map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type":    "tool_result",
						"content": "Command completed with exit code 0\n2 examples, 0 failures",
					},
				},
			},
		},
	})

	stats, err := NewImporter(fixture.store, fixture.root).ImportPaths(context.Background(), []string{transcript})
	if err != nil {
		t.Fatal(err)
	}
	if stats.CommandRunsInserted != 2 {
		t.Fatalf("expected 2 command runs indexed, got %d", stats.CommandRunsInserted)
	}

	results, err := NewSearchEngine(fixture.store).SearchFailures(context.Background(), "payments_spec", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected one failed command result, got %d", len(results))
	}
	if results[0].Status != "failed" {
		t.Fatalf("expected failed status, got %s", results[0].Status)
	}
	if !results[0].ExitCode.Valid || results[0].ExitCode.Int64 != 1 {
		t.Fatalf("expected exit code 1, got %#v", results[0].ExitCode)
	}
	if !results[0].ResultExcerpt.Valid || !strings.Contains(results[0].ResultExcerpt.String, "RAILS_ENV=test") {
		t.Fatalf("expected failure excerpt with setup hint, got %#v", results[0].ResultExcerpt)
	}
}

func TestSearchFilesReturnsCommandContext(t *testing.T) {
	fixture := newFixture(t)
	importer := NewImporter(fixture.store, fixture.root)
	if _, err := importer.ImportAll(context.Background()); err != nil {
		t.Fatal(err)
	}

	results, err := NewSearchEngine(fixture.store).SearchFiles(context.Background(), "payments.rb", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected one file result, got %d", len(results))
	}
	if results[0].SessionID != "session-1" {
		t.Fatalf("expected session-1, got %s", results[0].SessionID)
	}
	if results[0].Path != "app/services/payments.rb" {
		t.Fatalf("unexpected path: %s", results[0].Path)
	}
	if !results[0].Operation.Valid || results[0].Operation.String != "Read" {
		t.Fatalf("expected Read operation, got %#v", results[0].Operation)
	}
	if len(results[0].Commands) != 1 || !strings.Contains(results[0].Commands[0], "bundle exec rspec") {
		t.Fatalf("expected nearby command evidence, got %#v", results[0].Commands)
	}
}

func TestListSessionsReturnsRecentWorkSummary(t *testing.T) {
	fixture := newFixture(t)
	importer := NewImporter(fixture.store, fixture.root)
	if _, err := importer.ImportAll(context.Background()); err != nil {
		t.Fatal(err)
	}

	results, err := NewSearchEngine(fixture.store).ListSessions(context.Background(), "Payment", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected one session summary, got %d", len(results))
	}
	if results[0].ID != "session-1" {
		t.Fatalf("expected session-1, got %s", results[0].ID)
	}
	if !results[0].Name.Valid || results[0].Name.String != "Payment timeout investigation" {
		t.Fatalf("expected imported title, got %#v", results[0].Name)
	}
	if results[0].FileCount != 1 {
		t.Fatalf("expected one file count, got %d", results[0].FileCount)
	}
	if results[0].CommandCount != 1 {
		t.Fatalf("expected one command count, got %d", results[0].CommandCount)
	}
}

func TestBuildEvidencePackReturnsCitedContext(t *testing.T) {
	fixture := newFixture(t)
	importer := NewImporter(fixture.store, fixture.root)
	if _, err := importer.ImportAll(context.Background()); err != nil {
		t.Fatal(err)
	}

	pack, err := NewSearchEngine(fixture.store).BuildEvidencePack(context.Background(), PackOptions{
		Intent:     "bootstrap",
		Topic:      "payment timeout",
		CWD:        "/tmp/project",
		Budget:     "brief",
		ScopePaths: []string{"app/services/payments.rb"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if pack.Schema != evidencePackSchema {
		t.Fatalf("unexpected schema: %s", pack.Schema)
	}
	if pack.Safety.RawTranscriptIncluded {
		t.Fatal("pack should not include raw transcript JSON")
	}
	if pack.Status.Staleness != "needs_live_check" {
		t.Fatalf("expected needs_live_check staleness, got %s", pack.Status.Staleness)
	}
	if len(pack.Evidence) == 0 {
		t.Fatal("expected cited evidence")
	}
	if len(pack.Facts) == 0 || len(pack.Facts[0].Evidence) == 0 {
		t.Fatalf("expected facts with evidence IDs, got %#v", pack.Facts)
	}
	if len(pack.Files) == 0 || pack.Files[0].Path != "app/services/payments.rb" {
		t.Fatalf("expected file context, got %#v", pack.Files)
	}
	if len(pack.Commands) == 0 || !strings.Contains(pack.Commands[0].Command, "bundle exec rspec") {
		t.Fatalf("expected command context, got %#v", pack.Commands)
	}
}

func TestBuildEvidencePackSupportsSessionOnlyContext(t *testing.T) {
	fixture := newFixture(t)
	importer := NewImporter(fixture.store, fixture.root)
	if _, err := importer.ImportAll(context.Background()); err != nil {
		t.Fatal(err)
	}

	pack, err := NewSearchEngine(fixture.store).BuildEvidencePack(context.Background(), PackOptions{
		Intent:    "context",
		SessionID: "session-1",
		Budget:    "tiny",
	})
	if err != nil {
		t.Fatal(err)
	}
	if pack.Request.SessionID != "session-1" {
		t.Fatalf("expected session request, got %#v", pack.Request)
	}
	if len(pack.Evidence) == 0 {
		t.Fatal("expected session-only evidence")
	}
	for _, evidence := range pack.Evidence {
		if evidence.SessionID != "session-1" {
			t.Fatalf("expected only session-1 evidence, got %#v", pack.Evidence)
		}
	}
}

func TestRedactForAgent(t *testing.T) {
	redacted, changed := redactForAgent("curl -H 'Authorization: Bearer abcdefghijklmnopqrstuvwxyz' api_key=supersecret")
	if !changed {
		t.Fatal("expected redaction")
	}
	if strings.Contains(redacted, "abcdefghijklmnopqrstuvwxyz") || strings.Contains(redacted, "supersecret") {
		t.Fatalf("secret-looking values leaked: %s", redacted)
	}
}

func TestDefaultImportWorkersUsesAvailableCPU(t *testing.T) {
	if DefaultImportWorkers() < 1 {
		t.Fatalf("expected at least one worker, got %d", DefaultImportWorkers())
	}
}

func TestIncrementalImportAppendsNewLines(t *testing.T) {
	fixture := newFixture(t)
	importer := NewImporter(fixture.store, fixture.root)
	if _, err := importer.ImportAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	appendJSONL(t, fixture.transcript, []map[string]any{
		{
			"type":      "user",
			"sessionId": "session-1",
			"timestamp": "2026-06-11T10:03:00Z",
			"cwd":       "/tmp/project",
			"message": map[string]any{
				"role":    "user",
				"content": "The failure says Net::ReadTimeout",
			},
		},
	})

	stats, err := importer.ImportAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.EventsInserted != 1 {
		t.Fatalf("expected 1 incremental event, got %d", stats.EventsInserted)
	}

	results, err := NewSearchEngine(fixture.store).Search(context.Background(), "Net::ReadTimeout", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("expected one timeout result, got %d", len(results))
	}
}

func TestShowSessionContext(t *testing.T) {
	fixture := newFixture(t)
	importer := NewImporter(fixture.store, fixture.root)
	if _, err := importer.ImportAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	engine := NewSearchEngine(fixture.store)
	results, err := engine.Search(context.Background(), "payment", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 {
		t.Fatal("expected search result")
	}

	session, events, err := engine.ShowSession(context.Background(), "session", results[0].ChunkID[:12], 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if session.ID != "session-1" {
		t.Fatalf("expected session-1, got %s", session.ID)
	}
	found := false
	for _, event := range events {
		if strings.Contains(strings.ToLower(event.Text), "payment") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected context event containing payment")
	}
}

func TestParseQueryFilters(t *testing.T) {
	parsed := ParseQuery("path:app/models project:ticketsolve payment timeout")
	if strings.Join(parsed.Terms, ",") != "payment,timeout" {
		t.Fatalf("unexpected terms: %#v", parsed.Terms)
	}
	if parsed.Filters["path"][0] != "app/models" {
		t.Fatalf("unexpected path filter: %#v", parsed.Filters)
	}
	if parsed.Filters["project"][0] != "ticketsolve" {
		t.Fatalf("unexpected project filter: %#v", parsed.Filters)
	}
}

type fixture struct {
	root       string
	transcript string
	store      *Store
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, ".claude", "projects")
	project := filepath.Join(root, "-tmp-project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(project, "session-1.jsonl")
	writeJSONL(t, transcript, []map[string]any{
		{
			"type":      "user",
			"sessionId": "session-1",
			"timestamp": "2026-06-11T10:00:00Z",
			"cwd":       "/tmp/project",
			"message": map[string]any{
				"role":    "user",
				"content": "Find the payment timeout in app/services/payments.rb",
			},
		},
		{
			"type":      "assistant",
			"sessionId": "session-1",
			"timestamp": "2026-06-11T10:01:00Z",
			"cwd":       "/tmp/project",
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "text", "text": "I will inspect the payment service."},
					map[string]any{
						"type":  "tool_use",
						"name":  "Read",
						"input": map[string]any{"file_path": "app/services/payments.rb"},
					},
					map[string]any{
						"type": "tool_use",
						"name": "Bash",
						"input": map[string]any{
							"command":     "bundle exec rspec spec/services/payments_spec.rb",
							"description": "Run focused payment specs",
						},
					},
				},
			},
		},
		{
			"type":      "ai-title",
			"sessionId": "session-1",
			"timestamp": "2026-06-11T10:02:00Z",
			"cwd":       "/tmp/project",
			"aiTitle":   "Payment timeout investigation",
		},
	})
	return fixture{
		root:       root,
		transcript: transcript,
		store:      NewStore(filepath.Join(dir, "recall.sqlite3")),
	}
}

func writeJSONL(t *testing.T, path string, rows []map[string]any) {
	t.Helper()
	var builder strings.Builder
	for _, row := range rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		builder.Write(encoded)
		builder.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(builder.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendJSONL(t *testing.T, path string, rows []map[string]any) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, row := range rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(append(encoded, '\n')); err != nil {
			t.Fatal(err)
		}
	}
}

func createCodexState(t *testing.T, codexHome, rolloutPath, threadID string) {
	t.Helper()
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", filepath.Join(codexHome, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
CREATE TABLE threads (
  id TEXT PRIMARY KEY,
  rollout_path TEXT NOT NULL,
  cwd TEXT NOT NULL,
  title TEXT NOT NULL,
  first_user_message TEXT NOT NULL DEFAULT '',
  preview TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  created_at_ms INTEGER,
  updated_at_ms INTEGER,
  archived INTEGER NOT NULL DEFAULT 0,
  archived_at INTEGER,
  source TEXT NOT NULL,
  thread_source TEXT,
  model_provider TEXT NOT NULL,
  model TEXT,
  reasoning_effort TEXT,
  agent_nickname TEXT,
  agent_role TEXT,
  agent_path TEXT,
  sandbox_policy TEXT NOT NULL,
  approval_mode TEXT NOT NULL,
  git_sha TEXT,
  git_branch TEXT,
  git_origin_url TEXT
);
CREATE TABLE thread_spawn_edges (
  parent_thread_id TEXT NOT NULL,
  child_thread_id TEXT NOT NULL PRIMARY KEY,
  status TEXT NOT NULL
);`); err != nil {
		t.Fatal(err)
	}
	insertThread := func(id, path, title string) {
		t.Helper()
		_, err := db.Exec(
			`INSERT INTO threads(
			   id, rollout_path, cwd, title, first_user_message, preview,
			   created_at, updated_at, created_at_ms, updated_at_ms, archived,
			   source, thread_source, model_provider, model, reasoning_effort,
			   agent_nickname, agent_role, sandbox_policy, approval_mode,
			   git_sha, git_branch, git_origin_url
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id,
			path,
			"/tmp/project",
			title,
			"Find multiselect dropdowns",
			"Sales dashboard multiselect dropdown work",
			int64(1781690400),
			int64(1781690460),
			int64(1781690400000),
			int64(1781690460000),
			0,
			"codex-tui",
			"subagent",
			"openai",
			"gpt-5.5",
			"medium",
			"Bohr",
			"explorer",
			"workspace-write",
			"on-request",
			"abc123",
			"main",
			"git@example.com:repo.git",
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	insertThread(threadID, rolloutPath, "Multiselect dropdown investigation")
	insertThread("019ed502-2222-7000-8000-000000000000", filepath.Join(filepath.Dir(rolloutPath), "rollout-other.jsonl"), "Unimported thread")
	if _, err := db.Exec(`INSERT INTO thread_spawn_edges(parent_thread_id, child_thread_id, status) VALUES (?, ?, ?)`, "parent-thread", threadID, "closed"); err != nil {
		t.Fatal(err)
	}
}

func contains(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}
