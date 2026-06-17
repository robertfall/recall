package recall

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const evidencePackSchema = "recall.evidence-pack.v0"

type PackOptions struct {
	Intent     string
	Topic      string
	SessionID  string
	CWD        string
	Budget     string
	ScopePaths []string
	Limit      int
}

type EvidencePack struct {
	Schema         string         `json:"schema"`
	PackID         string         `json:"pack_id"`
	GeneratedAt    string         `json:"generated_at"`
	Request        PackRequest    `json:"request"`
	Status         PackStatus     `json:"status"`
	Scope          PackScope      `json:"scope"`
	Safety         PackSafety     `json:"safety"`
	Limits         PackLimits     `json:"limits"`
	Summary        PackSummary    `json:"summary"`
	Facts          []PackFact     `json:"facts"`
	Files          []PackFile     `json:"files,omitempty"`
	Commands       []PackCommand  `json:"commands,omitempty"`
	Failures       []PackFailure  `json:"failures,omitempty"`
	Evidence       []PackEvidence `json:"evidence"`
	RequiredChecks []string       `json:"required_checks"`
	Notices        []PackNotice   `json:"notices"`
}

type PackRequest struct {
	Intent     string   `json:"intent"`
	Topic      string   `json:"topic"`
	SessionID  string   `json:"session_id,omitempty"`
	CWD        string   `json:"cwd,omitempty"`
	Budget     string   `json:"budget"`
	ScopePaths []string `json:"scope_paths,omitempty"`
}

type PackStatus struct {
	Confidence string   `json:"confidence"`
	Staleness  string   `json:"staleness"`
	Warnings   []string `json:"warnings,omitempty"`
}

type PackScope struct {
	CWD         string   `json:"cwd,omitempty"`
	ScopePaths  []string `json:"scope_paths,omitempty"`
	ScopeResult string   `json:"scope_result"`
}

type PackSafety struct {
	LocalOnly             bool   `json:"local_only"`
	RawTranscriptIncluded bool   `json:"raw_transcript_included"`
	RedactionProfile      string `json:"redaction_profile"`
	InjectionState        string `json:"injection_state"`
}

type PackLimits struct {
	Tier          string `json:"tier"`
	MaxItems      int    `json:"max_items"`
	EvidenceCount int    `json:"evidence_count"`
}

type PackSummary struct {
	Brief string `json:"brief"`
}

type PackFact struct {
	Kind       string   `json:"kind"`
	Text       string   `json:"text"`
	Confidence string   `json:"confidence"`
	Staleness  string   `json:"staleness"`
	Evidence   []string `json:"evidence"`
}

type PackFile struct {
	Path      string   `json:"path"`
	Operation string   `json:"operation,omitempty"`
	Evidence  []string `json:"evidence"`
}

type PackCommand struct {
	Command  string   `json:"command"`
	Evidence []string `json:"evidence"`
}

type PackFailure struct {
	Command       string   `json:"command"`
	Status        string   `json:"status"`
	ExitCode      *int64   `json:"exit_code,omitempty"`
	ResultExcerpt string   `json:"result_excerpt,omitempty"`
	Evidence      []string `json:"evidence"`
}

type PackEvidence struct {
	ID          string `json:"id"`
	Handle      string `json:"handle"`
	Kind        string `json:"kind"`
	SessionID   string `json:"session_id"`
	EventID     string `json:"event_id"`
	EventSeq    int    `json:"event_seq"`
	ChunkID     string `json:"chunk_id,omitempty"`
	Timestamp   string `json:"timestamp,omitempty"`
	ProjectPath string `json:"project_path,omitempty"`
	Excerpt     string `json:"excerpt"`
	Redacted    bool   `json:"redacted"`
}

type PackNotice struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

func (e *SearchEngine) BuildEvidencePack(ctx context.Context, opts PackOptions) (EvidencePack, error) {
	opts = normalizePackOptions(opts)
	query := packQuery(opts)
	limit := opts.Limit

	results, err := e.Search(ctx, query, limit)
	if err != nil {
		return EvidencePack{}, err
	}
	var commandResults []CommandResult
	if strings.TrimSpace(opts.Topic) != "" {
		commandResults, err = e.SearchCommands(ctx, opts.Topic, min(limit, 5))
		if err != nil {
			return EvidencePack{}, err
		}
	}
	var fileResults []FileResult
	if len(opts.ScopePaths) > 0 {
		fileResults, err = e.SearchFiles(ctx, strings.Join(opts.ScopePaths, " "), min(limit, 5))
		if err != nil {
			return EvidencePack{}, err
		}
	}

	pack := EvidencePack{
		Schema:      evidencePackSchema,
		PackID:      packID(opts),
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Request: PackRequest{
			Intent:     opts.Intent,
			Topic:      opts.Topic,
			SessionID:  opts.SessionID,
			CWD:        opts.CWD,
			Budget:     opts.Budget,
			ScopePaths: opts.ScopePaths,
		},
		Status: PackStatus{
			Confidence: packConfidence(len(results)),
			Staleness:  "needs_live_check",
		},
		Scope: PackScope{
			CWD:         opts.CWD,
			ScopePaths:  opts.ScopePaths,
			ScopeResult: "caller_supplied",
		},
		Safety: PackSafety{
			LocalOnly:             true,
			RawTranscriptIncluded: false,
			RedactionProfile:      "agent-default",
			InjectionState:        "injectable_context",
		},
		Limits: PackLimits{
			Tier:     opts.Budget,
			MaxItems: limit,
		},
		RequiredChecks: []string{
			"Verify current git state before acting on this pack.",
			"Inspect current files before editing.",
			"Rerun current validation; prior command observations are not proof of current status.",
		},
		Notices: []PackNotice{
			{Code: "local_only", Text: "Pack was generated from local transcript indexes only."},
			{Code: "needs_live_check", Text: "Evidence is historical until current repo state is checked."},
			{Code: "raw_transcript_excluded", Text: "Raw transcript JSON is not included."},
		},
		Facts:    []PackFact{},
		Files:    []PackFile{},
		Commands: []PackCommand{},
		Evidence: []PackEvidence{},
	}

	seenEvidence := map[string]string{}
	for _, result := range results {
		evidence := evidenceFromSearchResult(len(pack.Evidence)+1, result)
		evidence.Excerpt, evidence.Redacted = redactForAgent(cleanPackText(evidence.Excerpt))
		pack.Evidence = append(pack.Evidence, evidence)
		seenEvidence[result.EventID] = evidence.ID
		pack.Facts = append(pack.Facts, PackFact{
			Kind:       "match",
			Text:       fmt.Sprintf("Matched prior session turn %d: %s", result.EventSeq, evidence.Excerpt),
			Confidence: "medium",
			Staleness:  "needs_live_check",
			Evidence:   []string{evidence.ID},
		})
		for _, file := range result.Files {
			pack.addFile(file.Path, file.Operation, evidence.ID)
		}
		for _, command := range result.Commands {
			pack.addCommand(command, evidence.ID)
		}
	}

	for _, result := range commandResults {
		evidenceID, ok := seenEvidence[result.EventID]
		if !ok {
			if len(pack.Evidence) >= limit {
				continue
			}
			evidence := evidenceFromCommandResult(len(pack.Evidence)+1, result)
			evidence.Excerpt, evidence.Redacted = redactForAgent(cleanPackText(evidence.Excerpt))
			pack.Evidence = append(pack.Evidence, evidence)
			evidenceID = evidence.ID
			seenEvidence[result.EventID] = evidenceID
		}
		pack.addCommand(result.Command, evidenceID)
		for _, file := range result.Files {
			pack.addFile(file.Path, file.Operation, evidenceID)
		}
	}

	for _, result := range fileResults {
		evidenceID, ok := seenEvidence[result.EventID]
		if !ok {
			if len(pack.Evidence) >= limit {
				continue
			}
			evidence := evidenceFromFileResult(len(pack.Evidence)+1, result)
			evidence.Excerpt, evidence.Redacted = redactForAgent(cleanPackText(evidence.Excerpt))
			pack.Evidence = append(pack.Evidence, evidence)
			evidenceID = evidence.ID
			seenEvidence[result.EventID] = evidenceID
		}
		pack.addFile(result.Path, nullString(result.Operation), evidenceID)
		for _, command := range result.Commands {
			pack.addCommand(command, evidenceID)
		}
	}

	pack.Limits.EvidenceCount = len(pack.Evidence)
	pack.Summary.Brief = packBrief(opts, pack)
	if len(pack.Evidence) == 0 {
		pack.Status.Confidence = "unknown"
		pack.Status.Warnings = append(pack.Status.Warnings, "No matching local evidence found.")
	}
	return pack, nil
}

func (p EvidencePack) Markdown() string {
	var lines []string
	lines = append(lines, "# Recall Evidence Pack", "")
	lines = append(lines, "## Status")
	lines = append(lines, "- Pack: "+p.PackID)
	lines = append(lines, "- Intent: "+p.Request.Intent)
	lines = append(lines, "- Topic: "+emptyFallback(p.Request.Topic, "-"))
	if p.Request.SessionID != "" {
		lines = append(lines, "- Session: "+p.Request.SessionID)
	}
	lines = append(lines, "- Confidence: "+p.Status.Confidence)
	lines = append(lines, "- Staleness: "+p.Status.Staleness)
	lines = append(lines, "- Injection state: "+p.Safety.InjectionState)
	lines = append(lines, "- Raw transcript included: false")
	lines = append(lines, "")
	lines = append(lines, "## Summary")
	lines = append(lines, p.Summary.Brief, "")
	lines = append(lines, "## Required Checks")
	for _, check := range p.RequiredChecks {
		lines = append(lines, "- "+check)
	}
	lines = append(lines, "")
	if len(p.Facts) > 0 {
		lines = append(lines, "## Relevant Evidence")
		for _, fact := range p.Facts {
			lines = append(lines, fmt.Sprintf("- %s [%s]", fact.Text, strings.Join(fact.Evidence, ", ")))
		}
		lines = append(lines, "")
	}
	if len(p.Files) > 0 {
		lines = append(lines, "## Files")
		for _, file := range p.Files {
			label := file.Path
			if file.Operation != "" {
				label += " (" + file.Operation + ")"
			}
			lines = append(lines, fmt.Sprintf("- %s [%s]", label, strings.Join(file.Evidence, ", ")))
		}
		lines = append(lines, "")
	}
	if len(p.Commands) > 0 {
		lines = append(lines, "## Commands")
		for _, command := range p.Commands {
			lines = append(lines, fmt.Sprintf("- `%s` [%s]", command.Command, strings.Join(command.Evidence, ", ")))
		}
		lines = append(lines, "")
	}
	lines = append(lines, "## Notices")
	for _, notice := range p.Notices {
		lines = append(lines, "- "+notice.Code+": "+notice.Text)
	}
	lines = append(lines, "", "## Evidence Index")
	for _, evidence := range p.Evidence {
		lines = append(lines, fmt.Sprintf("- %s `%s` session=%s turn=%d", evidence.ID, evidence.Handle, evidence.SessionID, evidence.EventSeq))
	}
	return strings.Join(lines, "\n")
}

func normalizePackOptions(opts PackOptions) PackOptions {
	opts.Intent = emptyFallback(strings.TrimSpace(opts.Intent), "brief")
	opts.Topic = strings.TrimSpace(opts.Topic)
	opts.SessionID = strings.TrimSpace(opts.SessionID)
	opts.CWD = strings.TrimSpace(opts.CWD)
	opts.Budget = emptyFallback(strings.TrimSpace(opts.Budget), "brief")
	opts.ScopePaths = cleanStrings(opts.ScopePaths)
	if opts.Limit <= 0 {
		opts.Limit = budgetLimit(opts.Budget)
	}
	return opts
}

func packQuery(opts PackOptions) string {
	parts := []string{opts.Topic}
	if opts.SessionID != "" {
		parts = append(parts, "session:"+opts.SessionID)
	}
	for _, path := range opts.ScopePaths {
		if strings.TrimSpace(path) != "" {
			parts = append(parts, "path:"+path)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func budgetLimit(budget string) int {
	switch budget {
	case "tiny":
		return 3
	case "standard":
		return 10
	case "deep":
		return 16
	default:
		return 6
	}
}

func packConfidence(results int) string {
	if results >= 3 {
		return "medium"
	}
	if results > 0 {
		return "low"
	}
	return "unknown"
}

func packID(opts PackOptions) string {
	hash := sha1.Sum([]byte(opts.Intent + "\x00" + opts.Topic + "\x00" + opts.SessionID + "\x00" + strings.Join(opts.ScopePaths, "\x00") + "\x00" + time.Now().UTC().Format("20060102150405")))
	return "ep_" + hex.EncodeToString(hash[:])[:12]
}

func evidenceFromSearchResult(index int, result SearchResult) PackEvidence {
	excerpt := result.Snippet
	return PackEvidence{
		ID:          fmt.Sprintf("ev-%03d", index),
		Handle:      evidenceHandle(result.SessionID, result.EventSeq, result.EventID, result.ChunkID),
		Kind:        "chunk",
		SessionID:   result.SessionID,
		EventID:     result.EventID,
		EventSeq:    result.EventSeq,
		ChunkID:     result.ChunkID,
		Timestamp:   nullString(result.Timestamp),
		ProjectPath: nullString(result.ProjectPath),
		Excerpt:     excerpt,
	}
}

func evidenceFromCommandResult(index int, result CommandResult) PackEvidence {
	return PackEvidence{
		ID:          fmt.Sprintf("ev-%03d", index),
		Handle:      evidenceHandle(result.SessionID, result.EventSeq, result.EventID, ""),
		Kind:        "command",
		SessionID:   result.SessionID,
		EventID:     result.EventID,
		EventSeq:    result.EventSeq,
		Timestamp:   nullString(result.Timestamp),
		ProjectPath: nullString(result.ProjectPath),
		Excerpt:     result.Command,
	}
}

func evidenceFromFileResult(index int, result FileResult) PackEvidence {
	excerpt := result.Path
	if result.Operation.Valid && result.Operation.String != "" {
		excerpt += " (" + result.Operation.String + ")"
	}
	return PackEvidence{
		ID:          fmt.Sprintf("ev-%03d", index),
		Handle:      evidenceHandle(result.SessionID, result.EventSeq, result.EventID, ""),
		Kind:        "file",
		SessionID:   result.SessionID,
		EventID:     result.EventID,
		EventSeq:    result.EventSeq,
		Timestamp:   nullString(result.Timestamp),
		ProjectPath: nullString(result.ProjectPath),
		Excerpt:     excerpt,
	}
}

func evidenceHandle(sessionID string, eventSeq int, eventID, chunkID string) string {
	handle := fmt.Sprintf("recall://session/%s/event/%d", sessionID, eventSeq)
	if chunkID != "" {
		handle += "/chunk/" + chunkID
	}
	if eventID != "" {
		handle += "?event=" + eventID
	}
	return handle
}

func (p *EvidencePack) addFile(path, operation, evidenceID string) {
	if path == "" {
		return
	}
	for index := range p.Files {
		if p.Files[index].Path == path && p.Files[index].Operation == operation {
			p.Files[index].Evidence = appendUnique(p.Files[index].Evidence, evidenceID)
			return
		}
	}
	p.Files = append(p.Files, PackFile{Path: path, Operation: operation, Evidence: []string{evidenceID}})
}

func (p *EvidencePack) addCommand(command, evidenceID string) {
	if command == "" {
		return
	}
	command, redacted := redactForAgent(cleanPackText(command))
	if redacted {
		p.Notices = appendUniqueNotice(p.Notices, PackNotice{Code: "redacted", Text: "Sensitive-looking command content was redacted."})
	}
	for index := range p.Commands {
		if p.Commands[index].Command == command {
			p.Commands[index].Evidence = appendUnique(p.Commands[index].Evidence, evidenceID)
			return
		}
	}
	p.Commands = append(p.Commands, PackCommand{Command: command, Evidence: []string{evidenceID}})
}

func packBrief(opts PackOptions, pack EvidencePack) string {
	if len(pack.Evidence) == 0 {
		return "No matching local Recall evidence was found for this request."
	}
	return fmt.Sprintf("Found %d local evidence items for %q. Treat them as historical context until live repo state and current files are checked.", len(pack.Evidence), emptyFallback(opts.Topic, opts.Intent))
}

func cleanPackText(value string) string {
	value = strings.ReplaceAll(value, "[", "")
	value = strings.ReplaceAll(value, "]", "")
	return strings.Join(strings.Fields(value), " ")
}

var redactionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(authorization)(\s*[:=]\s*(?:bearer\s+)?)[^"'\s]+`),
	regexp.MustCompile(`(?i)(api[_-]?key|token|secret|password|passwd)(\s*[:=]\s*)["']?[^"'\s]+`),
	regexp.MustCompile(`(?i)(bearer\s+)[a-z0-9._~+/=-]{16,}`),
}

func redactForAgent(value string) (string, bool) {
	redacted := false
	for _, pattern := range redactionPatterns {
		next := pattern.ReplaceAllStringFunc(value, func(match string) string {
			redacted = true
			if strings.Contains(strings.ToLower(match), "bearer") {
				return "Bearer [REDACTED]"
			}
			key, _, ok := strings.Cut(match, "=")
			if ok {
				return strings.TrimSpace(key) + "=[REDACTED]"
			}
			key, _, ok = strings.Cut(match, ":")
			if ok {
				return strings.TrimSpace(key) + ": [REDACTED]"
			}
			return "[REDACTED]"
		})
		value = next
	}
	return value, redacted
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func appendUniqueNotice(values []PackNotice, value PackNotice) []PackNotice {
	for _, existing := range values {
		if existing.Code == value.Code && existing.Text == value.Text {
			return values
		}
	}
	return append(values, value)
}

func cleanStrings(values []string) []string {
	var cleaned []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			cleaned = append(cleaned, value)
		}
	}
	return cleaned
}

func emptyFallback(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func nullString(value sql.NullString) string {
	if value.Valid && value.String != "" {
		return value.String
	}
	return ""
}
