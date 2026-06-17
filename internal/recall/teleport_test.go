package recall

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildTeleportPackFindsPriorWorkAndCapturesRepo(t *testing.T) {
	ctx := context.Background()
	fixture := newFixture(t)
	if _, err := NewImporter(fixture.store, fixture.root).ImportAll(ctx); err != nil {
		t.Fatal(err)
	}
	engine := NewSearchEngine(fixture.store)
	results, err := engine.Search(ctx, "payment timeout", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 {
		t.Fatal("expected search result before teleport selection")
	}
	if results[0].SessionID != "session-1" {
		t.Fatalf("expected session-1 result, got %s", results[0].SessionID)
	}
	if results[0].ChunkID == "" || results[0].Snippet == "" {
		t.Fatalf("expected search evidence for selection, got %#v", results[0])
	}
	repo := newUnbornGitRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, "app", "services"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "app", "services", "payments.rb"), []byte("class Payments\nend\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pack, err := engine.BuildTeleportPack(ctx, TeleportOptions{
		Topic:     "payment timeout",
		SessionID: results[0].SessionID,
		CWD:       repo,
	})
	if err != nil {
		t.Fatal(err)
	}

	if pack.Schema != teleportPackSchema {
		t.Fatalf("unexpected schema: %s", pack.Schema)
	}
	if pack.Mode != "bootstrap_context" || pack.LiveProcess {
		t.Fatalf("unexpected mode/live process fields: mode=%q live=%v", pack.Mode, pack.LiveProcess)
	}
	if pack.Session.SessionID != "session-1" {
		t.Fatalf("expected session-1, got %s", pack.Session.SessionID)
	}
	if pack.Evidence.Request.SessionID != "session-1" {
		t.Fatalf("expected evidence to be constrained to session-1, got %q", pack.Evidence.Request.SessionID)
	}
	if len(pack.Evidence.Evidence) == 0 {
		t.Fatal("expected embedded evidence")
	}
	if mustEvalSymlink(t, pack.Repo.Root) != mustEvalSymlink(t, repo) {
		t.Fatalf("expected repo root %q, got %q", repo, pack.Repo.Root)
	}
	if !pack.Repo.Dirty {
		t.Fatal("expected dirty unborn repo to be captured")
	}
	if pack.Repo.Commit != "" {
		t.Fatalf("expected unborn repo commit to be empty, got %q", pack.Repo.Commit)
	}
	if !containsText(pack.Warnings, "uncommitted changes") {
		t.Fatalf("expected dirty source warning, got %#v", pack.Warnings)
	}

	report := ValidateTeleportPack(ctx, pack, repo)
	if !report.Ready {
		t.Fatalf("expected dirty target to warn but remain resumable, got %#v", report)
	}
	if report.Confidence != "medium" || report.Score >= 100 {
		t.Fatalf("expected warning to reduce confidence/score, got confidence=%s score=%d", report.Confidence, report.Score)
	}
	if report.LiveProcess {
		t.Fatal("teleport should not claim to move a live process")
	}
	if !strings.Contains(report.AgentMarkdown(pack), "not a moved live process") {
		t.Fatal("agent markdown should explicitly describe continuation semantics")
	}
}

func TestBuildTeleportPackRequiresExplicitSession(t *testing.T) {
	fixture := newFixture(t)
	_, err := NewSearchEngine(fixture.store).BuildTeleportPack(context.Background(), TeleportOptions{
		Topic: "payment timeout",
		CWD:   t.TempDir(),
	})
	if err == nil || !strings.Contains(err.Error(), "session id") {
		t.Fatalf("expected missing session error, got %v", err)
	}
}

func TestValidateTeleportPackBlocksSchemaMismatch(t *testing.T) {
	repo := newUnbornGitRepo(t)
	pack := TeleportPack{
		Schema: "wrong",
		Repo: TeleportRepo{
			Root:   repo,
			Branch: gitOutput(repo, "branch", "--show-current"),
		},
	}

	report := ValidateTeleportPack(context.Background(), pack, repo)
	if report.Ready {
		t.Fatalf("expected schema mismatch to block resume, got %#v", report)
	}
	if report.Confidence != "blocked" {
		t.Fatalf("expected blocked confidence, got %s", report.Confidence)
	}
}

func newUnbornGitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-b", "main", dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, output)
	}
	return dir
}

func containsText(values []string, needle string) bool {
	for _, value := range values {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}

func mustEvalSymlink(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
