package recall

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	rescuePlanSchema     = "recall.rescue-plan.v0"
	rescueManifestSchema = "recall.rescue-fork.v0"
)

type RescueSessionSummary struct {
	SessionID       string `json:"session_id"`
	Title           string `json:"title,omitempty"`
	ProjectPath     string `json:"project_path,omitempty"`
	SourcePath      string `json:"source_path"`
	UpdatedAt       string `json:"updated_at,omitempty"`
	MessageCount    int    `json:"message_count"`
	EventCount      int    `json:"event_count"`
	EstimatedTokens int    `json:"estimated_tokens"`
	TranscriptBytes int64  `json:"transcript_bytes"`
	Risk            string `json:"risk"`
}

type RescuePlan struct {
	Schema          string                `json:"schema"`
	GeneratedAt     string                `json:"generated_at"`
	Session         RescueSessionSummary  `json:"session"`
	Events          []RescuePlanEvent     `json:"events"`
	EstimatedTokens int                   `json:"estimated_tokens"`
	TranscriptBytes int64                 `json:"transcript_bytes"`
	Suggestions     RescuePlanSuggestions `json:"suggestions"`
	Notes           []string              `json:"notes"`
}

type RescuePlanSuggestions struct {
	ExcludeCandidates int `json:"exclude_candidates"`
	EstimatedSavings  int `json:"estimated_savings"`
}

type RescuePlanEvent struct {
	Seq              int       `json:"seq"`
	EventID          string    `json:"event_id"`
	Handle           string    `json:"handle"`
	Timestamp        string    `json:"timestamp,omitempty"`
	Role             string    `json:"role,omitempty"`
	Kind             string    `json:"kind,omitempty"`
	ToolName         string    `json:"tool_name,omitempty"`
	Preview          string    `json:"preview,omitempty"`
	Files            []FileRef `json:"files,omitempty"`
	Commands         []string  `json:"commands,omitempty"`
	EstimatedTokens  int       `json:"estimated_tokens"`
	Bytes            int64     `json:"bytes"`
	SuggestedAction  string    `json:"suggested_action"`
	SuggestionReason string    `json:"suggestion_reason,omitempty"`
}

type RescueForkOptions struct {
	SessionID string
	Excludes  []string
	Title     string
	OutputDir string
}

type RescueForkManifest struct {
	Schema             string                `json:"schema"`
	CreatedAt          string                `json:"created_at"`
	OriginalSessionID  string                `json:"original_session_id"`
	ForkSessionID      string                `json:"fork_session_id"`
	SourcePath         string                `json:"source_path"`
	ForkPath           string                `json:"fork_path"`
	ManifestPath       string                `json:"manifest_path"`
	Title              string                `json:"title,omitempty"`
	EventsTotal        int                   `json:"events_total"`
	EventsExcluded     int                   `json:"events_excluded"`
	EstimatedTokensIn  int                   `json:"estimated_tokens_in"`
	EstimatedTokensOut int                   `json:"estimated_tokens_out"`
	EstimatedSaved     int                   `json:"estimated_tokens_saved"`
	Excluded           []RescueExcludedEvent `json:"excluded"`
	Notes              []string              `json:"notes"`
}

type RescueExcludedEvent struct {
	Seq             int      `json:"seq"`
	EventID         string   `json:"event_id"`
	Handle          string   `json:"handle"`
	Kind            string   `json:"kind,omitempty"`
	ToolName        string   `json:"tool_name,omitempty"`
	EstimatedTokens int      `json:"estimated_tokens"`
	Bytes           int64    `json:"bytes"`
	Reason          string   `json:"reason,omitempty"`
	Files           []string `json:"files,omitempty"`
	Commands        []string `json:"commands,omitempty"`
}

func (e *SearchEngine) ListRescueSessions(ctx context.Context, limit int) ([]RescueSessionSummary, error) {
	if limit <= 0 {
		limit = 50
	}
	if err := e.Store.Migrate(ctx); err != nil {
		return nil, err
	}
	db, err := e.Store.Open(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, `
SELECT
  s.id,
  s.project_path,
  s.source_path,
  s.updated_at,
  s.name,
  s.message_count,
  COUNT(DISTINCT e.id) AS event_count,
  COALESCE(SUM(c.token_count), 0) AS estimated_tokens,
  COALESCE(MAX(e.byte_end), 0) AS transcript_bytes
FROM sessions s
LEFT JOIN events e ON e.session_id = s.id
LEFT JOIN chunks c ON c.event_id = e.id
GROUP BY s.id
ORDER BY estimated_tokens DESC, COALESCE(s.updated_at, '') DESC
LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sessions := []RescueSessionSummary{}
	for rows.Next() {
		var summary RescueSessionSummary
		var projectPath, updatedAt, title sql.NullString
		if err := rows.Scan(
			&summary.SessionID,
			&projectPath,
			&summary.SourcePath,
			&updatedAt,
			&title,
			&summary.MessageCount,
			&summary.EventCount,
			&summary.EstimatedTokens,
			&summary.TranscriptBytes,
		); err != nil {
			return nil, err
		}
		summary.ProjectPath = nullString(projectPath)
		summary.UpdatedAt = nullString(updatedAt)
		summary.Title = nullString(title)
		summary.Risk = rescueRisk(summary.EstimatedTokens)
		sessions = append(sessions, summary)
	}
	return sessions, rows.Err()
}

func (e *SearchEngine) BuildRescuePlan(ctx context.Context, sessionPrefix string) (RescuePlan, error) {
	if err := e.Store.Migrate(ctx); err != nil {
		return RescuePlan{}, err
	}
	db, err := e.Store.Open(ctx)
	if err != nil {
		return RescuePlan{}, err
	}
	defer db.Close()

	session, err := resolveSession(ctx, db, sessionPrefix)
	if err != nil {
		return RescuePlan{}, err
	}
	summary, err := rescueSessionSummary(ctx, db, session.ID)
	if err != nil {
		return RescuePlan{}, err
	}
	events, suggestions, err := rescuePlanEvents(ctx, db, session.ID)
	if err != nil {
		return RescuePlan{}, err
	}
	return RescuePlan{
		Schema:          rescuePlanSchema,
		GeneratedAt:     time.Now().UTC().Format(time.RFC3339),
		Session:         summary,
		Events:          events,
		EstimatedTokens: summary.EstimatedTokens,
		TranscriptBytes: summary.TranscriptBytes,
		Suggestions:     suggestions,
		Notes: []string{
			"Original Claude transcript is read-only and is not modified.",
			"Exclude means omit from the rescue fork only; the original event remains available by handle.",
			"Token counts are approximate and based on imported transcript text.",
		},
	}, nil
}

func (e *SearchEngine) ForkRescueSession(ctx context.Context, opts RescueForkOptions) (RescueForkManifest, error) {
	if strings.TrimSpace(opts.SessionID) == "" {
		return RescueForkManifest{}, fmt.Errorf("session id or unique prefix is required")
	}
	if err := e.Store.Migrate(ctx); err != nil {
		return RescueForkManifest{}, err
	}
	db, err := e.Store.Open(ctx)
	if err != nil {
		return RescueForkManifest{}, err
	}
	defer db.Close()

	session, err := resolveSession(ctx, db, opts.SessionID)
	if err != nil {
		return RescueForkManifest{}, err
	}
	plan, err := e.BuildRescuePlan(ctx, session.ID)
	if err != nil {
		return RescueForkManifest{}, err
	}
	excludeSet, err := parseExcludeSpecs(opts.Excludes)
	if err != nil {
		return RescueForkManifest{}, err
	}
	eventsBySeq, err := rescueEventRows(ctx, db, session.ID)
	if err != nil {
		return RescueForkManifest{}, err
	}
	excludedByHash := map[string]RescueExcludedEvent{}
	excludedBySeq := map[int]RescueExcludedEvent{}
	for seq := range excludeSet {
		event, ok := eventsBySeq[seq]
		if !ok {
			return RescueForkManifest{}, fmt.Errorf("excluded event seq %d does not exist in session %s", seq, session.ID)
		}
		excluded := RescueExcludedEvent{
			Seq:             event.Seq,
			EventID:         event.ID,
			Handle:          evidenceHandle(session.ID, event.Seq, event.ID, ""),
			Kind:            nullString(event.Kind),
			ToolName:        nullString(event.ToolName),
			EstimatedTokens: event.EstimatedTokens,
			Bytes:           event.ByteEnd - event.ByteStart,
			Reason:          event.SuggestionReason,
			Files:           fileRefPaths(event.Files),
			Commands:        event.Commands,
		}
		excludedByHash[event.RawJSONHash] = excluded
		excludedBySeq[seq] = excluded
	}

	lines, err := readTranscriptObjects(session.SourcePath)
	if err != nil {
		return RescueForkManifest{}, err
	}
	forkID := randomUUID()
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = "Rescue: " + emptyFallback(nullString(session.Name), session.ID)
	}
	forkPath := filepath.Join(filepath.Dir(session.SourcePath), forkID+".jsonl")
	if _, err := os.Stat(forkPath); err == nil {
		return RescueForkManifest{}, fmt.Errorf("fork path already exists: %s", forkPath)
	} else if !os.IsNotExist(err) {
		return RescueForkManifest{}, err
	}
	outDir := strings.TrimSpace(opts.OutputDir)
	if outDir == "" {
		outDir = defaultRescueOutputDir(session, forkID)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return RescueForkManifest{}, err
	}
	manifestPath := filepath.Join(outDir, "manifest.json")

	keptObjects, excluded, err := buildForkObjects(lines, session.ID, forkID, title, excludedByHash)
	if err != nil {
		return RescueForkManifest{}, err
	}
	if err := writeTranscriptObjects(forkPath, keptObjects); err != nil {
		return RescueForkManifest{}, err
	}
	sort.Slice(excluded, func(i, j int) bool { return excluded[i].Seq < excluded[j].Seq })
	saved := 0
	for _, event := range excluded {
		saved += event.EstimatedTokens
	}
	manifest := RescueForkManifest{
		Schema:             rescueManifestSchema,
		CreatedAt:          time.Now().UTC().Format(time.RFC3339),
		OriginalSessionID:  session.ID,
		ForkSessionID:      forkID,
		SourcePath:         session.SourcePath,
		ForkPath:           forkPath,
		ManifestPath:       manifestPath,
		Title:              title,
		EventsTotal:        len(plan.Events),
		EventsExcluded:     len(excluded),
		EstimatedTokensIn:  plan.EstimatedTokens,
		EstimatedTokensOut: max(0, plan.EstimatedTokens-saved),
		EstimatedSaved:     saved,
		Excluded:           excluded,
		Notes: []string{
			"Original transcript was not modified.",
			"Excluded events were omitted from the rescue fork only.",
			"Use handles to retrieve omitted context from the original session.",
		},
	}
	if err := writeJSONFile(manifestPath, manifest); err != nil {
		return RescueForkManifest{}, err
	}
	return manifest, nil
}

type rescueEventRow struct {
	ID               string
	Seq              int
	ByteStart        int64
	ByteEnd          int64
	Timestamp        sql.NullString
	Role             sql.NullString
	Kind             sql.NullString
	ToolName         sql.NullString
	Text             string
	RawJSONHash      string
	EstimatedTokens  int
	SuggestionReason string
	Files            []FileRef
	Commands         []string
}

func rescueSessionSummary(ctx context.Context, db *sql.DB, sessionID string) (RescueSessionSummary, error) {
	row := db.QueryRowContext(ctx, `
SELECT
  s.id,
  s.project_path,
  s.source_path,
  s.updated_at,
  s.name,
  s.message_count,
  COUNT(DISTINCT e.id) AS event_count,
  COALESCE(SUM(c.token_count), 0) AS estimated_tokens,
  COALESCE(MAX(e.byte_end), 0) AS transcript_bytes
FROM sessions s
LEFT JOIN events e ON e.session_id = s.id
LEFT JOIN chunks c ON c.event_id = e.id
WHERE s.id = ?
GROUP BY s.id`, sessionID)
	var summary RescueSessionSummary
	var projectPath, updatedAt, title sql.NullString
	if err := row.Scan(
		&summary.SessionID,
		&projectPath,
		&summary.SourcePath,
		&updatedAt,
		&title,
		&summary.MessageCount,
		&summary.EventCount,
		&summary.EstimatedTokens,
		&summary.TranscriptBytes,
	); err != nil {
		return RescueSessionSummary{}, err
	}
	summary.ProjectPath = nullString(projectPath)
	summary.UpdatedAt = nullString(updatedAt)
	summary.Title = nullString(title)
	summary.Risk = rescueRisk(summary.EstimatedTokens)
	return summary, nil
}

func rescuePlanEvents(ctx context.Context, db *sql.DB, sessionID string) ([]RescuePlanEvent, RescuePlanSuggestions, error) {
	rows, err := rescueEventRows(ctx, db, sessionID)
	if err != nil {
		return nil, RescuePlanSuggestions{}, err
	}
	seqs := make([]int, 0, len(rows))
	for seq := range rows {
		seqs = append(seqs, seq)
	}
	sort.Ints(seqs)
	var events []RescuePlanEvent
	var suggestions RescuePlanSuggestions
	for _, seq := range seqs {
		row := rows[seq]
		suggested, reason := rescueSuggestion(row)
		if suggested == "exclude" {
			suggestions.ExcludeCandidates++
			suggestions.EstimatedSavings += row.EstimatedTokens
		}
		events = append(events, RescuePlanEvent{
			Seq:              row.Seq,
			EventID:          row.ID,
			Handle:           evidenceHandle(sessionID, row.Seq, row.ID, ""),
			Timestamp:        nullString(row.Timestamp),
			Role:             nullString(row.Role),
			Kind:             nullString(row.Kind),
			ToolName:         nullString(row.ToolName),
			Preview:          truncate(cleanPackText(row.Text), 220),
			Files:            row.Files,
			Commands:         row.Commands,
			EstimatedTokens:  row.EstimatedTokens,
			Bytes:            row.ByteEnd - row.ByteStart,
			SuggestedAction:  suggested,
			SuggestionReason: reason,
		})
	}
	return events, suggestions, nil
}

func rescueEventRows(ctx context.Context, db *sql.DB, sessionID string) (map[int]rescueEventRow, error) {
	rows, err := db.QueryContext(ctx, `
SELECT
  e.id,
  e.seq,
  e.byte_start,
  e.byte_end,
  e.ts,
  e.role,
  e.kind,
  e.tool_name,
  e.text,
  e.raw_json_hash,
  COALESCE((SELECT SUM(c.token_count) FROM chunks c WHERE c.event_id = e.id), 0) AS estimated_tokens
FROM events e
WHERE e.session_id = ?
ORDER BY e.seq ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[int]rescueEventRow{}
	for rows.Next() {
		var row rescueEventRow
		if err := rows.Scan(
			&row.ID,
			&row.Seq,
			&row.ByteStart,
			&row.ByteEnd,
			&row.Timestamp,
			&row.Role,
			&row.Kind,
			&row.ToolName,
			&row.Text,
			&row.RawJSONHash,
			&row.EstimatedTokens,
		); err != nil {
			return nil, err
		}
		var err error
		row.Files, err = loadEventFiles(ctx, db, row.ID)
		if err != nil {
			return nil, err
		}
		row.Commands, err = loadEventCommands(ctx, db, row.ID)
		if err != nil {
			return nil, err
		}
		_, row.SuggestionReason = rescueSuggestion(row)
		result[row.Seq] = row
	}
	return result, rows.Err()
}

func rescueSuggestion(row rescueEventRow) (string, string) {
	kind := strings.ToLower(nullString(row.Kind))
	text := strings.ToLower(row.Text)
	if row.EstimatedTokens >= 2500 {
		if strings.Contains(kind, "tool") || strings.Contains(text, "tool_result") {
			return "exclude", "large tool result"
		}
		return "exclude", "large event"
	}
	if row.ByteEnd-row.ByteStart >= 20000 {
		return "exclude", "large raw transcript event"
	}
	return "include", ""
}

func parseExcludeSpecs(specs []string) (map[int]struct{}, error) {
	excluded := map[int]struct{}{}
	for _, spec := range specs {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		spec = strings.TrimPrefix(spec, "event:")
		startText, endText, hasRange := strings.Cut(spec, "-")
		start, err := strconv.Atoi(strings.TrimSpace(startText))
		if err != nil || start < 1 {
			return nil, fmt.Errorf("invalid exclude spec %q", spec)
		}
		end := start
		if hasRange {
			end, err = strconv.Atoi(strings.TrimSpace(endText))
			if err != nil || end < start {
				return nil, fmt.Errorf("invalid exclude range %q", spec)
			}
		}
		for seq := start; seq <= end; seq++ {
			excluded[seq] = struct{}{}
		}
	}
	return excluded, nil
}

type transcriptLine struct {
	Raw  string
	Hash string
	Data map[string]any
}

func readTranscriptObjects(path string) ([]transcriptLine, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var lines []transcriptLine
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
	for scanner.Scan() {
		raw := scanner.Text()
		if strings.TrimSpace(raw) == "" {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			return nil, fmt.Errorf("invalid transcript JSON in %s: %w", path, err)
		}
		lines = append(lines, transcriptLine{Raw: raw, Hash: sha256Text(strings.TrimSpace(raw)), Data: data})
	}
	return lines, scanner.Err()
}

func buildForkObjects(lines []transcriptLine, originalSessionID, forkID, title string, excludedByHash map[string]RescueExcludedEvent) ([]map[string]any, []RescueExcludedEvent, error) {
	uuidMap := map[string]string{}
	kept := make([]transcriptLine, 0, len(lines)+1)
	var excluded []RescueExcludedEvent
	for _, line := range lines {
		if event, ok := excludedByHash[line.Hash]; ok {
			excluded = append(excluded, event)
			continue
		}
		if uuidValue, ok := line.Data["uuid"].(string); ok && uuidValue != "" {
			uuidMap[uuidValue] = randomUUID()
		}
		kept = append(kept, line)
	}

	var objects []map[string]any
	var lastUUID string
	titleSeen := false
	for _, line := range kept {
		object := cloneMap(line.Data)
		if _, ok := object["sessionId"]; ok {
			object["sessionId"] = forkID
		}
		if aiTitle, ok := object["aiTitle"].(string); ok && aiTitle != "" {
			object["aiTitle"] = title
			titleSeen = true
		}
		if uuidValue, ok := object["uuid"].(string); ok && uuidValue != "" {
			nextUUID := uuidMap[uuidValue]
			object["uuid"] = nextUUID
			if parent, ok := object["parentUuid"].(string); ok && parent != "" {
				if mappedParent, ok := uuidMap[parent]; ok {
					object["parentUuid"] = mappedParent
				} else if lastUUID != "" {
					object["parentUuid"] = lastUUID
				} else {
					delete(object, "parentUuid")
				}
			}
			lastUUID = nextUUID
		}
		objects = append(objects, object)
	}
	for _, object := range objects {
		if _, ok := object["leafUuid"]; ok && lastUUID != "" {
			object["leafUuid"] = lastUUID
		}
	}
	if !titleSeen {
		titleObject := map[string]any{
			"type":      "ai-title",
			"sessionId": forkID,
			"timestamp": time.Now().UTC().Format(time.RFC3339),
			"aiTitle":   title,
		}
		objects = append([]map[string]any{titleObject}, objects...)
	}
	return objects, excluded, nil
}

func writeTranscriptObjects(path string, objects []map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := bufio.NewWriter(file)
	for _, object := range objects {
		encoded, err := json.Marshal(object)
		if err != nil {
			return err
		}
		if _, err := writer.Write(encoded); err != nil {
			return err
		}
		if err := writer.WriteByte('\n'); err != nil {
			return err
		}
	}
	return writer.Flush()
}

func writeJSONFile(path string, value any) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func defaultRescueOutputDir(session Session, forkID string) string {
	if projectPath := nullString(session.ProjectPath); projectPath != "" {
		return filepath.Join(projectPath, ".recall", "rescue", forkID)
	}
	return filepath.Join(filepath.Dir(session.SourcePath), ".recall", "rescue", forkID)
}

func rescueRisk(tokens int) string {
	switch {
	case tokens >= 120000:
		return "critical"
	case tokens >= 60000:
		return "watch"
	default:
		return "ok"
	}
}

func fileRefPaths(refs []FileRef) []string {
	var paths []string
	for _, ref := range refs {
		paths = appendUnique(paths, ref.Path)
	}
	return paths
}

func cloneMap(input map[string]any) map[string]any {
	output := make(map[string]any, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func randomUUID() string {
	hexText := randomHex(16)
	return fmt.Sprintf("%s-%s-%s-%s-%s", hexText[:8], hexText[8:12], hexText[12:16], hexText[16:20], hexText[20:])
}
