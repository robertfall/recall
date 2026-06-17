package recall

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRescuePlanAndForkExcludeEventsAdditively(t *testing.T) {
	ctx := context.Background()
	fixture := newFixture(t)
	if _, err := NewImporter(fixture.store, fixture.root).ImportAll(ctx); err != nil {
		t.Fatal(err)
	}
	engine := NewSearchEngine(fixture.store)
	plan, err := engine.BuildRescuePlan(ctx, "session-1")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Schema != rescuePlanSchema {
		t.Fatalf("unexpected plan schema: %s", plan.Schema)
	}
	if plan.Session.SessionID != "session-1" {
		t.Fatalf("expected session-1 plan, got %s", plan.Session.SessionID)
	}
	if len(plan.Events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(plan.Events))
	}
	sourceBefore, err := os.ReadFile(fixture.transcript)
	if err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(t.TempDir(), "rescue")
	manifest, err := engine.ForkRescueSession(ctx, RescueForkOptions{
		SessionID: "session-1",
		Excludes:  []string{"event:2"},
		Title:     "Rescue: payment timeout",
		OutputDir: outDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Schema != rescueManifestSchema {
		t.Fatalf("unexpected manifest schema: %s", manifest.Schema)
	}
	if manifest.OriginalSessionID != "session-1" {
		t.Fatalf("unexpected original session: %s", manifest.OriginalSessionID)
	}
	if manifest.ForkSessionID == "" || manifest.ForkSessionID == manifest.OriginalSessionID {
		t.Fatalf("expected distinct fork id, got %q", manifest.ForkSessionID)
	}
	if manifest.EventsExcluded != 1 || len(manifest.Excluded) != 1 || manifest.Excluded[0].Seq != 2 {
		t.Fatalf("unexpected excluded manifest: %#v", manifest.Excluded)
	}
	if manifest.ManifestPath != filepath.Join(outDir, "manifest.json") {
		t.Fatalf("unexpected manifest path: %s", manifest.ManifestPath)
	}
	if _, err := os.Stat(manifest.ManifestPath); err != nil {
		t.Fatal(err)
	}
	sourceAfter, err := os.ReadFile(fixture.transcript)
	if err != nil {
		t.Fatal(err)
	}
	if string(sourceBefore) != string(sourceAfter) {
		t.Fatal("source transcript was modified")
	}

	forkRows := readJSONLRows(t, manifest.ForkPath)
	if len(forkRows) != 2 {
		t.Fatalf("expected 2 fork rows after excluding one source event, got %d", len(forkRows))
	}
	for _, row := range forkRows {
		if row["sessionId"] != manifest.ForkSessionID {
			t.Fatalf("fork row kept wrong sessionId: %#v", row)
		}
		if row["sessionId"] == manifest.OriginalSessionID {
			t.Fatalf("fork row kept original session id: %#v", row)
		}
	}
	if !jsonlRowsContainValue(forkRows, "aiTitle", "Rescue: payment timeout") {
		t.Fatalf("expected rescue title in fork, got %#v", forkRows)
	}
}

func TestRescueForkRechainsAroundExcludedParent(t *testing.T) {
	ctx := context.Background()
	fixture := newFixture(t)
	transcript := filepath.Join(filepath.Dir(fixture.transcript), "session-chain.jsonl")
	writeJSONL(t, transcript, []map[string]any{
		{
			"type":      "user",
			"sessionId": "session-chain",
			"uuid":      "uuid-1",
			"timestamp": "2026-06-11T10:00:00Z",
			"message":   map[string]any{"role": "user", "content": "Start rescue"},
		},
		{
			"type":       "assistant",
			"sessionId":  "session-chain",
			"uuid":       "uuid-2",
			"parentUuid": "uuid-1",
			"timestamp":  "2026-06-11T10:01:00Z",
			"message":    map[string]any{"role": "assistant", "content": "This middle event will be excluded"},
		},
		{
			"type":       "user",
			"sessionId":  "session-chain",
			"uuid":       "uuid-3",
			"parentUuid": "uuid-2",
			"timestamp":  "2026-06-11T10:02:00Z",
			"message":    map[string]any{"role": "user", "content": "Continue after exclusion"},
		},
	})
	if _, err := NewImporter(fixture.store, fixture.root).ImportAll(ctx); err != nil {
		t.Fatal(err)
	}

	manifest, err := NewSearchEngine(fixture.store).ForkRescueSession(ctx, RescueForkOptions{
		SessionID: "session-chain",
		Excludes:  []string{"2"},
		OutputDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	forkRows := readJSONLRows(t, manifest.ForkPath)
	if len(forkRows) != 3 {
		t.Fatalf("expected title plus 2 kept rows, got %#v", forkRows)
	}
	var kept []map[string]any
	for _, row := range forkRows {
		if _, ok := row["uuid"]; ok {
			kept = append(kept, row)
		}
	}
	if len(kept) != 2 {
		t.Fatalf("expected 2 kept conversation rows, got %#v", forkRows)
	}
	firstUUID, ok := kept[0]["uuid"].(string)
	if !ok || firstUUID == "" || firstUUID == "uuid-1" {
		t.Fatalf("expected first uuid to be remapped, got %#v", kept[0])
	}
	if _, ok := kept[0]["parentUuid"]; ok {
		t.Fatalf("first kept row should not point to an omitted/original parent: %#v", kept[0])
	}
	if kept[1]["parentUuid"] != firstUUID {
		t.Fatalf("expected child to rechain to previous kept uuid, got %#v", kept[1])
	}
}

func TestRescueForkRejectsMissingExcludedEvent(t *testing.T) {
	ctx := context.Background()
	fixture := newFixture(t)
	if _, err := NewImporter(fixture.store, fixture.root).ImportAll(ctx); err != nil {
		t.Fatal(err)
	}
	_, err := NewSearchEngine(fixture.store).ForkRescueSession(ctx, RescueForkOptions{
		SessionID: "session-1",
		Excludes:  []string{"99"},
		OutputDir: t.TempDir(),
	})
	if err == nil {
		t.Fatal("expected missing excluded event to fail")
	}
}

func readJSONLRows(t *testing.T, path string) []map[string]any {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var rows []map[string]any
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var row map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

func jsonlRowsContainValue(rows []map[string]any, key, value string) bool {
	for _, row := range rows {
		if row[key] == value {
			return true
		}
	}
	return false
}
