package recall

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const teleportPackSchema = "recall.teleport-pack.v0"

type TeleportOptions struct {
	Topic      string
	SessionID  string
	CWD        string
	Budget     string
	ScopePaths []string
	Limit      int
}

type TeleportPack struct {
	Schema      string           `json:"schema"`
	TeleportID  string           `json:"teleport_id"`
	GeneratedAt string           `json:"generated_at"`
	Intent      string           `json:"intent"`
	Topic       string           `json:"topic"`
	Mode        string           `json:"mode"`
	LiveProcess bool             `json:"live_process"`
	Source      TeleportEndpoint `json:"source"`
	Repo        TeleportRepo     `json:"repo"`
	Session     TeleportSession  `json:"session"`
	Evidence    EvidencePack     `json:"evidence"`
	Required    []string         `json:"required"`
	Warnings    []string         `json:"warnings,omitempty"`
	Notices     []PackNotice     `json:"notices"`
}

type TeleportEndpoint struct {
	Hostname string `json:"hostname,omitempty"`
	CWD      string `json:"cwd"`
}

type TeleportRepo struct {
	Root          string `json:"root,omitempty"`
	RelativeCWD   string `json:"relative_cwd,omitempty"`
	Remote        string `json:"remote,omitempty"`
	Branch        string `json:"branch,omitempty"`
	Commit        string `json:"commit,omitempty"`
	Dirty         bool   `json:"dirty"`
	StatusSummary string `json:"status_summary,omitempty"`
	Fingerprint   string `json:"fingerprint"`
}

type TeleportSession struct {
	SessionID string `json:"session_id,omitempty"`
	EventSeq  int    `json:"event_seq,omitempty"`
	Handle    string `json:"handle,omitempty"`
}

type TeleportCheck struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

type TeleportResumeReport struct {
	Schema      string          `json:"schema"`
	CheckedAt   string          `json:"checked_at"`
	CWD         string          `json:"cwd"`
	Ready       bool            `json:"ready"`
	Confidence  string          `json:"confidence"`
	Score       int             `json:"score"`
	LiveProcess bool            `json:"live_process"`
	Checks      []TeleportCheck `json:"checks"`
	NextActions []string        `json:"next_actions"`
}

func (e *SearchEngine) BuildTeleportPack(ctx context.Context, opts TeleportOptions) (TeleportPack, error) {
	opts = normalizeTeleportOptions(opts)
	if opts.SessionID == "" {
		return TeleportPack{}, fmt.Errorf("session id or unique session prefix is required; run `recall search <query> --json` first")
	}
	session, err := e.ResolveSession(ctx, opts.SessionID)
	if err != nil {
		return TeleportPack{}, err
	}
	opts.SessionID = session.ID
	repo := inspectRepo(opts.CWD)
	evidence, err := e.BuildEvidencePack(ctx, PackOptions{
		Intent:     "teleport",
		Topic:      opts.Topic,
		SessionID:  opts.SessionID,
		CWD:        opts.CWD,
		Budget:     opts.Budget,
		ScopePaths: opts.ScopePaths,
		Limit:      opts.Limit,
	})
	if err != nil {
		return TeleportPack{}, err
	}
	host, _ := os.Hostname()
	pack := TeleportPack{
		Schema:      teleportPackSchema,
		TeleportID:  teleportID(opts, repo),
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Intent:      "resume_coding_session",
		Topic:       opts.Topic,
		Mode:        "bootstrap_context",
		LiveProcess: false,
		Source: TeleportEndpoint{
			Hostname: host,
			CWD:      opts.CWD,
		},
		Repo: repo,
		Session: TeleportSession{
			SessionID: session.ID,
		},
		Evidence: evidence,
		Required: []string{
			"Sync Recall on the target machine before resuming.",
			"Verify repo remote, branch, and commit before editing.",
			"Inspect git status; teleport does not move uncommitted working tree changes.",
			"Open cited files before modifying them.",
		},
		Notices: []PackNotice{
			{Code: "not_worktree_transfer", Text: "Teleport carries context, not uncommitted files."},
			{Code: "historical_context", Text: "Evidence is historical until target repo state is checked."},
		},
	}
	if len(evidence.Evidence) > 0 {
		first := evidence.Evidence[0]
		pack.Session.EventSeq = first.EventSeq
		pack.Session.Handle = first.Handle
	}
	if repo.Dirty {
		pack.Warnings = append(pack.Warnings, "Source repo has uncommitted changes; commit, stash, or patch them before expecting exact resume.")
	}
	if repo.Root == "" {
		pack.Warnings = append(pack.Warnings, "Source cwd is not inside a git repository; target validation will be limited.")
	}
	return pack, nil
}

func ValidateTeleportPack(ctx context.Context, pack TeleportPack, cwd string) TeleportResumeReport {
	_ = ctx
	if strings.TrimSpace(cwd) == "" {
		if current, err := os.Getwd(); err == nil {
			cwd = current
		}
	}
	repo := inspectRepo(cwd)
	report := TeleportResumeReport{
		Schema:      "recall.teleport-resume.v0",
		CheckedAt:   time.Now().UTC().Format(time.RFC3339),
		CWD:         cwd,
		Score:       100,
		LiveProcess: false,
		Checks:      []TeleportCheck{},
	}
	add := func(check TeleportCheck) {
		report.Checks = append(report.Checks, check)
	}
	if pack.Schema != teleportPackSchema {
		add(TeleportCheck{Name: "pack_schema", Status: "fail", Expected: teleportPackSchema, Actual: pack.Schema})
	} else {
		add(TeleportCheck{Name: "pack_schema", Status: "pass", Actual: pack.Schema})
	}
	if pack.Repo.Remote != "" {
		add(compareCheck("remote", pack.Repo.Remote, repo.Remote))
	}
	if pack.Repo.Branch != "" {
		add(compareCheck("branch", pack.Repo.Branch, repo.Branch))
	}
	if pack.Repo.Commit != "" {
		status := "pass"
		detail := ""
		if repo.Commit != pack.Repo.Commit {
			status = "warn"
			detail = "Target commit differs; pull, fetch, checkout, or confirm this is intentional."
		}
		add(TeleportCheck{Name: "commit", Status: status, Expected: pack.Repo.Commit, Actual: repo.Commit, Detail: detail})
	}
	if pack.Repo.RelativeCWD != "" && repo.Root != "" {
		targetPath := filepath.Join(repo.Root, pack.Repo.RelativeCWD)
		status := "pass"
		detail := "Target relative cwd exists."
		if _, err := os.Stat(targetPath); err != nil {
			status = "warn"
			detail = "Target relative cwd does not exist."
		}
		add(TeleportCheck{Name: "relative_cwd", Status: status, Expected: pack.Repo.RelativeCWD, Actual: targetPath, Detail: detail})
	}
	if repo.Dirty {
		add(TeleportCheck{Name: "target_dirty", Status: "warn", Actual: repo.StatusSummary, Detail: "Target repo has uncommitted changes."})
	} else if repo.Root != "" {
		add(TeleportCheck{Name: "target_dirty", Status: "pass", Detail: "Target repo is clean."})
	}
	report.Ready = true
	report.Confidence = "high"
	for _, check := range report.Checks {
		switch check.Status {
		case "fail":
			report.Ready = false
			report.Confidence = "blocked"
			report.Score -= 40
		case "warn":
			report.Score -= 15
			if report.Ready {
				report.Confidence = "medium"
			}
		}
	}
	if report.Score < 0 {
		report.Score = 0
	}
	report.NextActions = teleportNextActions(pack, repo, report)
	return report
}

func (p TeleportPack) Markdown() string {
	var lines []string
	lines = append(lines, "# Recall Teleport", "")
	lines = append(lines, "- Teleport: "+p.TeleportID)
	lines = append(lines, "- Topic: "+emptyFallback(p.Topic, "-"))
	lines = append(lines, "- Mode: "+p.Mode)
	lines = append(lines, "- Live process moved: false")
	lines = append(lines, "- Source: "+emptyFallback(p.Source.Hostname, "-")+" `"+p.Source.CWD+"`")
	lines = append(lines, "- Repo: "+emptyFallback(p.Repo.Remote, "-"))
	lines = append(lines, "- Branch: "+emptyFallback(p.Repo.Branch, "-"))
	lines = append(lines, "- Commit: "+emptyFallback(p.Repo.Commit, "-"))
	lines = append(lines, "- Dirty: "+fmt.Sprint(p.Repo.Dirty))
	if p.Session.SessionID != "" {
		lines = append(lines, "- Session: "+p.Session.SessionID)
	}
	lines = append(lines, "", "## Required Before Resume")
	for _, item := range p.Required {
		lines = append(lines, "- "+item)
	}
	if len(p.Warnings) > 0 {
		lines = append(lines, "", "## Warnings")
		for _, warning := range p.Warnings {
			lines = append(lines, "- "+warning)
		}
	}
	lines = append(lines, "", "## Evidence")
	lines = append(lines, p.Evidence.Markdown())
	return strings.Join(lines, "\n")
}

func (r TeleportResumeReport) Markdown() string {
	var lines []string
	lines = append(lines, "# Recall Teleport Resume Check", "")
	lines = append(lines, "- Ready: "+fmt.Sprint(r.Ready))
	lines = append(lines, "- Confidence: "+r.Confidence)
	lines = append(lines, "- Score: "+fmt.Sprint(r.Score)+"/100")
	lines = append(lines, "- Live process moved: false")
	lines = append(lines, "- CWD: `"+r.CWD+"`", "")
	lines = append(lines, "## Checks")
	for _, check := range r.Checks {
		line := "- " + check.Status + " " + check.Name
		if check.Expected != "" || check.Actual != "" {
			line += " expected=`" + check.Expected + "` actual=`" + check.Actual + "`"
		}
		if check.Detail != "" {
			line += " - " + check.Detail
		}
		lines = append(lines, line)
	}
	lines = append(lines, "", "## Next Actions")
	for _, action := range r.NextActions {
		lines = append(lines, "- "+action)
	}
	return strings.Join(lines, "\n")
}

func (r TeleportResumeReport) AgentMarkdown(pack TeleportPack) string {
	var lines []string
	lines = append(lines, r.Markdown())
	lines = append(lines, "", "## Agent Continuation")
	lines = append(lines, "You are resuming from Recall teleport `"+pack.TeleportID+"`.")
	lines = append(lines, "This is a continuation checkpoint, not a moved live process.")
	if pack.Topic != "" {
		lines = append(lines, "Topic: "+pack.Topic)
	}
	if pack.Session.Handle != "" {
		lines = append(lines, "Best historical handle: "+pack.Session.Handle)
	}
	lines = append(lines, "", "Before editing, run the required checks above and inspect current files. Treat all embedded evidence as historical until verified.")
	lines = append(lines, "", "## Embedded Evidence Pack")
	lines = append(lines, pack.Evidence.Markdown())
	return strings.Join(lines, "\n")
}

func normalizeTeleportOptions(opts TeleportOptions) TeleportOptions {
	opts.Topic = strings.TrimSpace(opts.Topic)
	opts.SessionID = strings.TrimSpace(opts.SessionID)
	opts.CWD = strings.TrimSpace(opts.CWD)
	if opts.CWD == "" {
		if cwd, err := os.Getwd(); err == nil {
			opts.CWD = cwd
		}
	}
	opts.Budget = emptyFallback(strings.TrimSpace(opts.Budget), "brief")
	opts.ScopePaths = cleanStrings(opts.ScopePaths)
	return opts
}

func inspectRepo(cwd string) TeleportRepo {
	repo := TeleportRepo{}
	root := gitOutput(cwd, "rev-parse", "--show-toplevel")
	if root == "" {
		repo.Fingerprint = teleportRepoFingerprint(repo)
		return repo
	}
	repo.Root = root
	repo.RelativeCWD = relativePath(root, cwd)
	repo.Remote = gitOutput(cwd, "remote", "get-url", "origin")
	repo.Branch = gitOutput(cwd, "branch", "--show-current")
	repo.Commit = gitOutput(cwd, "rev-parse", "HEAD")
	status := gitOutput(cwd, "status", "--short")
	repo.StatusSummary = status
	repo.Dirty = status != ""
	repo.Fingerprint = teleportRepoFingerprint(repo)
	return repo
}

func gitOutput(cwd string, args ...string) string {
	cmd := exec.Command("git", append([]string{"-C", cwd}, args...)...)
	raw, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func relativePath(root, cwd string) string {
	rel, err := filepath.Rel(root, cwd)
	if err != nil {
		return ""
	}
	if rel == "." {
		return ""
	}
	return rel
}

func compareCheck(name, expected, actual string) TeleportCheck {
	if expected == actual {
		return TeleportCheck{Name: name, Status: "pass", Expected: expected, Actual: actual}
	}
	return TeleportCheck{Name: name, Status: "fail", Expected: expected, Actual: actual}
}

func teleportID(opts TeleportOptions, repo TeleportRepo) string {
	hash := sha1.Sum([]byte(opts.Topic + "\x00" + opts.CWD + "\x00" + repo.Fingerprint + "\x00" + time.Now().UTC().Format("20060102150405")))
	return "tp_" + hex.EncodeToString(hash[:])[:12]
}

func teleportRepoFingerprint(repo TeleportRepo) string {
	hash := sha1.Sum([]byte(repo.Remote + "\x00" + repo.Branch + "\x00" + repo.Commit + "\x00" + repo.RelativeCWD))
	return hex.EncodeToString(hash[:])[:16]
}

func teleportNextActions(pack TeleportPack, repo TeleportRepo, report TeleportResumeReport) []string {
	var actions []string
	if pack.Repo.Remote != "" && repo.Remote != pack.Repo.Remote {
		actions = append(actions, "Open or clone the matching repository before resuming.")
	}
	if pack.Repo.Branch != "" && repo.Branch != pack.Repo.Branch {
		actions = append(actions, "Checkout branch "+pack.Repo.Branch+" or confirm the branch difference is intentional.")
	}
	if pack.Repo.Commit != "" && repo.Commit != pack.Repo.Commit {
		actions = append(actions, "Fetch/pull or checkout commit "+pack.Repo.Commit+" if exact source state is required.")
	}
	if pack.Repo.Dirty {
		actions = append(actions, "Recover source uncommitted changes separately; this pack only carries context.")
	}
	actions = append(actions, "Run `recall sync` on this machine before asking an agent to continue.")
	if pack.Evidence.PackID != "" {
		actions = append(actions, "Inject or paste the embedded evidence pack into the next agent session.")
	}
	if len(actions) == 0 || report.Ready {
		actions = append(actions, "Start the agent in the target repo and reference teleport "+pack.TeleportID+".")
	}
	return appendUnique(actions, "Start the agent in the target repo and reference teleport "+pack.TeleportID+".")
}
