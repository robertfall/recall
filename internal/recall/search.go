package recall

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type ParsedQuery struct {
	Terms   []string
	Filters map[string][]string
}

type SearchResult struct {
	ChunkID     string
	SessionID   string
	EventID     string
	EventSeq    int
	SourceKind  sql.NullString
	ProjectPath sql.NullString
	UpdatedAt   sql.NullString
	SessionName sql.NullString
	Timestamp   sql.NullString
	Role        sql.NullString
	Kind        sql.NullString
	ToolName    sql.NullString
	Files       []FileRef
	Commands    []string
	Snippet     string
	Score       float64
	Why         []string
}

type CommandResult struct {
	Command     string
	SessionID   string
	EventID     string
	EventSeq    int
	SourceKind  sql.NullString
	ProjectPath sql.NullString
	SessionName sql.NullString
	Timestamp   sql.NullString
	ToolName    sql.NullString
	Files       []FileRef
}

type CommandRunResult struct {
	ID             string
	Command        string
	Status         string
	ExitCode       sql.NullInt64
	ResultExcerpt  sql.NullString
	SessionID      string
	CommandEventID string
	ResultEventID  sql.NullString
	EventSeq       int
	SourceKind     sql.NullString
	ProjectPath    sql.NullString
	SessionName    sql.NullString
	Timestamp      sql.NullString
}

type FileResult struct {
	Path        string
	Operation   sql.NullString
	SessionID   string
	EventID     string
	EventSeq    int
	SourceKind  sql.NullString
	ProjectPath sql.NullString
	SessionName sql.NullString
	Timestamp   sql.NullString
	ToolName    sql.NullString
	Commands    []string
}

type Session struct {
	ID               string
	SourceKind       sql.NullString
	ProjectPath      sql.NullString
	SourcePath       string
	StartedAt        sql.NullString
	UpdatedAt        sql.NullString
	Name             sql.NullString
	Summary          sql.NullString
	GitBranch        sql.NullString
	ThreadSource     sql.NullString
	ModelProvider    sql.NullString
	Model            sql.NullString
	ReasoningEffort  sql.NullString
	AgentNickname    sql.NullString
	AgentRole        sql.NullString
	Preview          sql.NullString
	FirstUserMessage sql.NullString
	SandboxPolicy    sql.NullString
	ApprovalMode     sql.NullString
	GitSHA           sql.NullString
	GitOriginURL     sql.NullString
	Archived         bool
	MessageCount     int
}

type SessionSummary struct {
	Session
	FileCount    int
	CommandCount int
}

type Event struct {
	ID        string
	Seq       int
	Timestamp sql.NullString
	Role      sql.NullString
	Kind      sql.NullString
	ToolName  sql.NullString
	Text      string
	Files     []FileRef
	Commands  []string
}

type DBStats struct {
	Sessions int
	Events   int
	Chunks   int
	Files    int
	Commands int
	Runs     int
	Sources  int
	Errors   int
}

type SearchEngine struct {
	Store *Store
}

func NewSearchEngine(store *Store) *SearchEngine {
	return &SearchEngine{Store: store}
}

func (e *SearchEngine) Search(ctx context.Context, query string, limit int) ([]SearchResult, error) {
	if limit <= 0 {
		limit = 10
	}
	if err := e.Store.Migrate(ctx); err != nil {
		return nil, err
	}
	db, err := e.Store.Open(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	parsed := ParseQuery(query)
	var sqlText strings.Builder
	var args []any

	if fts := parsed.FTSQuery(); fts != "" {
		sqlText.WriteString(`
SELECT
  c.id AS chunk_id,
  c.session_id,
  c.event_id,
  e.seq,
  s.source_kind,
  s.project_path,
  s.updated_at,
  s.name AS session_name,
  e.ts,
  e.role,
  e.kind,
  e.tool_name,
  snippet(chunks_fts, 0, '[', ']', '...', 18) AS snippet,
  bm25(chunks_fts) AS score
FROM chunks_fts
JOIN chunks c ON c.rowid = chunks_fts.rowid
JOIN sessions s ON s.id = c.session_id
JOIN events e ON e.id = c.event_id
WHERE chunks_fts MATCH ?`)
		args = append(args, fts)
		appendFilters(&sqlText, &args, parsed)
		sqlText.WriteString("\nORDER BY score ASC, e.ts DESC\nLIMIT ?")
		args = append(args, limit)
	} else {
		sqlText.WriteString(`
SELECT
  c.id AS chunk_id,
  c.session_id,
  c.event_id,
  e.seq,
  s.source_kind,
  s.project_path,
  s.updated_at,
  s.name AS session_name,
  e.ts,
  e.role,
  e.kind,
  e.tool_name,
  substr(c.text, 1, 260) AS snippet,
  0.0 AS score
FROM chunks c
JOIN sessions s ON s.id = c.session_id
JOIN events e ON e.id = c.event_id
WHERE 1 = 1`)
		appendFilters(&sqlText, &args, parsed)
		sqlText.WriteString("\nORDER BY e.ts DESC, e.seq DESC\nLIMIT ?")
		args = append(args, limit)
	}

	rows, err := db.QueryContext(ctx, sqlText.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []SearchResult
	for rows.Next() {
		var result SearchResult
		if err := rows.Scan(
			&result.ChunkID,
			&result.SessionID,
			&result.EventID,
			&result.EventSeq,
			&result.SourceKind,
			&result.ProjectPath,
			&result.UpdatedAt,
			&result.SessionName,
			&result.Timestamp,
			&result.Role,
			&result.Kind,
			&result.ToolName,
			&result.Snippet,
			&result.Score,
		); err != nil {
			return nil, err
		}
		result.Why = parsed.Why()
		result.Files, err = loadEventFiles(ctx, db, result.EventID)
		if err != nil {
			return nil, err
		}
		result.Commands, err = loadEventCommands(ctx, db, result.EventID)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, rows.Err()
}

func (e *SearchEngine) ShowSession(ctx context.Context, sessionPrefix, around string, contextEvents int, full bool) (Session, []Event, error) {
	if contextEvents <= 0 {
		contextEvents = 8
	}
	if err := e.Store.Migrate(ctx); err != nil {
		return Session{}, nil, err
	}
	db, err := e.Store.Open(ctx)
	if err != nil {
		return Session{}, nil, err
	}
	defer db.Close()

	session, err := resolveSession(ctx, db, sessionPrefix)
	if err != nil {
		return Session{}, nil, err
	}

	var rows *sql.Rows
	if around == "" {
		rows, err = db.QueryContext(
			ctx,
			`SELECT id, seq, ts, role, kind, tool_name, text
			 FROM events
			 WHERE session_id = ?
			 ORDER BY seq ASC
			 LIMIT ?`,
			session.ID,
			contextEvents,
		)
	} else {
		seq, err := resolveAroundSeq(ctx, db, session.ID, around)
		if err != nil {
			return Session{}, nil, err
		}
		rows, err = db.QueryContext(
			ctx,
			`SELECT id, seq, ts, role, kind, tool_name, text
			 FROM events
			 WHERE session_id = ?
			   AND seq BETWEEN ? AND ?
			 ORDER BY seq ASC`,
			session.ID,
			max(1, seq-contextEvents),
			seq+contextEvents,
		)
	}
	if err != nil {
		return Session{}, nil, err
	}
	defer rows.Close()

	var events []Event
	for rows.Next() {
		var event Event
		if err := rows.Scan(&event.ID, &event.Seq, &event.Timestamp, &event.Role, &event.Kind, &event.ToolName, &event.Text); err != nil {
			return Session{}, nil, err
		}
		if !full {
			event.Text = truncate(event.Text, 1200)
		}
		event.Files, err = loadEventFiles(ctx, db, event.ID)
		if err != nil {
			return Session{}, nil, err
		}
		event.Commands, err = loadEventCommands(ctx, db, event.ID)
		if err != nil {
			return Session{}, nil, err
		}
		events = append(events, event)
	}
	return session, events, rows.Err()
}

func (e *SearchEngine) ResolveSession(ctx context.Context, sessionPrefix string) (Session, error) {
	if err := e.Store.Migrate(ctx); err != nil {
		return Session{}, err
	}
	db, err := e.Store.Open(ctx)
	if err != nil {
		return Session{}, err
	}
	defer db.Close()
	return resolveSession(ctx, db, sessionPrefix)
}

func (e *SearchEngine) SearchCommands(ctx context.Context, query string, limit int) ([]CommandResult, error) {
	if limit <= 0 {
		limit = 25
	}
	if err := e.Store.Migrate(ctx); err != nil {
		return nil, err
	}
	db, err := e.Store.Open(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	var sqlText strings.Builder
	sqlText.WriteString(`
SELECT
  cr.command,
  cr.session_id,
  cr.event_id,
  e.seq,
  s.source_kind,
  s.project_path,
  s.name,
  e.ts,
  e.tool_name
FROM command_refs cr
JOIN events e ON e.id = cr.event_id
JOIN sessions s ON s.id = cr.session_id
WHERE 1 = 1`)
	var args []any
	for _, term := range strings.Fields(query) {
		sqlText.WriteString("\nAND lower(cr.command) LIKE lower(?)")
		args = append(args, "%"+term+"%")
	}
	sqlText.WriteString("\nORDER BY e.ts DESC, e.seq DESC\nLIMIT ?")
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, sqlText.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []CommandResult
	for rows.Next() {
		var result CommandResult
		if err := rows.Scan(
			&result.Command,
			&result.SessionID,
			&result.EventID,
			&result.EventSeq,
			&result.SourceKind,
			&result.ProjectPath,
			&result.SessionName,
			&result.Timestamp,
			&result.ToolName,
		); err != nil {
			return nil, err
		}
		result.Files, err = loadEventFiles(ctx, db, result.EventID)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, rows.Err()
}

func (e *SearchEngine) SearchFailures(ctx context.Context, query string, limit int) ([]CommandRunResult, error) {
	if limit <= 0 {
		limit = 25
	}
	if err := e.Store.Migrate(ctx); err != nil {
		return nil, err
	}
	db, err := e.Store.Open(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	var sqlText strings.Builder
	sqlText.WriteString(`
SELECT
  cr.id,
  cr.command,
  cr.status,
  cr.exit_code,
  cr.result_excerpt,
  cr.session_id,
  cr.command_event_id,
  cr.result_event_id,
  e.seq,
  s.source_kind,
  s.project_path,
  s.name,
  e.ts
FROM command_runs cr
JOIN events e ON e.id = cr.command_event_id
JOIN sessions s ON s.id = cr.session_id
WHERE cr.status = 'failed'`)
	var args []any
	for _, term := range strings.Fields(query) {
		sqlText.WriteString("\nAND lower(cr.command || ' ' || COALESCE(cr.result_excerpt, '')) LIKE lower(?)")
		args = append(args, "%"+term+"%")
	}
	sqlText.WriteString("\nORDER BY e.ts DESC, e.seq DESC\nLIMIT ?")
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, sqlText.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []CommandRunResult
	for rows.Next() {
		var result CommandRunResult
		if err := rows.Scan(
			&result.ID,
			&result.Command,
			&result.Status,
			&result.ExitCode,
			&result.ResultExcerpt,
			&result.SessionID,
			&result.CommandEventID,
			&result.ResultEventID,
			&result.EventSeq,
			&result.SourceKind,
			&result.ProjectPath,
			&result.SessionName,
			&result.Timestamp,
		); err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, rows.Err()
}

func (e *SearchEngine) SearchFiles(ctx context.Context, query string, limit int) ([]FileResult, error) {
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

	var sqlText strings.Builder
	sqlText.WriteString(`
SELECT
  fr.path,
  fr.operation,
  fr.session_id,
  fr.event_id,
  e.seq,
  s.source_kind,
  s.project_path,
  s.name,
  e.ts,
  e.tool_name
FROM file_refs fr
JOIN events e ON e.id = fr.event_id
JOIN sessions s ON s.id = fr.session_id
WHERE 1 = 1`)
	var args []any
	for _, term := range strings.Fields(query) {
		sqlText.WriteString("\nAND lower(fr.path) LIKE lower(?)")
		args = append(args, "%"+term+"%")
	}
	sqlText.WriteString("\nORDER BY e.ts DESC, e.seq DESC\nLIMIT ?")
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, sqlText.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []FileResult
	for rows.Next() {
		var result FileResult
		if err := rows.Scan(
			&result.Path,
			&result.Operation,
			&result.SessionID,
			&result.EventID,
			&result.EventSeq,
			&result.SourceKind,
			&result.ProjectPath,
			&result.SessionName,
			&result.Timestamp,
			&result.ToolName,
		); err != nil {
			return nil, err
		}
		result.Commands, err = loadEventCommands(ctx, db, result.EventID)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, rows.Err()
}

func (e *SearchEngine) ListSessions(ctx context.Context, query string, limit int) ([]SessionSummary, error) {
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

	var sqlText strings.Builder
	sqlText.WriteString(`
SELECT
  s.id,
  s.source_kind,
  s.project_path,
  s.source_path,
  s.started_at,
  s.updated_at,
  s.name,
  s.summary,
  s.git_branch,
  s.thread_source,
  s.model_provider,
  s.model,
  s.reasoning_effort,
  s.agent_nickname,
  s.agent_role,
  s.preview,
  s.first_user_message,
  s.sandbox_policy,
  s.approval_mode,
  s.git_sha,
  s.git_origin_url,
  s.archived,
  s.message_count,
  COALESCE((SELECT COUNT(DISTINCT fr.path) FROM file_refs fr WHERE fr.session_id = s.id), 0) AS file_count,
  COALESCE((SELECT COUNT(*) FROM command_refs cr WHERE cr.session_id = s.id), 0) AS command_count
FROM sessions s
WHERE 1 = 1`)
	var args []any
	for _, term := range strings.Fields(query) {
		sqlText.WriteString(`
AND (
  lower(s.id) LIKE lower(?)
  OR lower(COALESCE(s.name, '')) LIKE lower(?)
  OR lower(COALESCE(s.project_path, '')) LIKE lower(?)
  OR lower(s.source_path) LIKE lower(?)
  OR lower(COALESCE(s.thread_source, '')) LIKE lower(?)
  OR lower(COALESCE(s.model_provider, '')) LIKE lower(?)
  OR lower(COALESCE(s.model, '')) LIKE lower(?)
  OR lower(COALESCE(s.agent_nickname, '')) LIKE lower(?)
  OR lower(COALESCE(s.agent_role, '')) LIKE lower(?)
  OR lower(COALESCE(s.preview, '')) LIKE lower(?)
  OR lower(COALESCE(s.first_user_message, '')) LIKE lower(?)
)`)
		like := "%" + term + "%"
		args = append(args, like, like, like, like, like, like, like, like, like, like, like)
	}
	sqlText.WriteString("\nORDER BY COALESCE(s.updated_at, s.started_at, '') DESC, s.id DESC\nLIMIT ?")
	args = append(args, limit)

	rows, err := db.QueryContext(ctx, sqlText.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sessions []SessionSummary
	for rows.Next() {
		var summary SessionSummary
		if err := rows.Scan(
			&summary.ID,
			&summary.SourceKind,
			&summary.ProjectPath,
			&summary.SourcePath,
			&summary.StartedAt,
			&summary.UpdatedAt,
			&summary.Name,
			&summary.Summary,
			&summary.GitBranch,
			&summary.ThreadSource,
			&summary.ModelProvider,
			&summary.Model,
			&summary.ReasoningEffort,
			&summary.AgentNickname,
			&summary.AgentRole,
			&summary.Preview,
			&summary.FirstUserMessage,
			&summary.SandboxPolicy,
			&summary.ApprovalMode,
			&summary.GitSHA,
			&summary.GitOriginURL,
			&summary.Archived,
			&summary.MessageCount,
			&summary.FileCount,
			&summary.CommandCount,
		); err != nil {
			return nil, err
		}
		sessions = append(sessions, summary)
	}
	return sessions, rows.Err()
}

func (e *SearchEngine) Stats(ctx context.Context) (DBStats, error) {
	if err := e.Store.Migrate(ctx); err != nil {
		return DBStats{}, err
	}
	db, err := e.Store.Open(ctx)
	if err != nil {
		return DBStats{}, err
	}
	defer db.Close()

	count := func(table string) (int, error) {
		var value int
		err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&value)
		return value, err
	}

	var stats DBStats
	if stats.Sessions, err = count("sessions"); err != nil {
		return stats, err
	}
	if stats.Events, err = count("events"); err != nil {
		return stats, err
	}
	if stats.Chunks, err = count("chunks"); err != nil {
		return stats, err
	}
	if stats.Files, err = count("file_refs"); err != nil {
		return stats, err
	}
	if stats.Commands, err = count("command_refs"); err != nil {
		return stats, err
	}
	if stats.Runs, err = count("command_runs"); err != nil {
		return stats, err
	}
	if stats.Sources, err = count("ingest_sources"); err != nil {
		return stats, err
	}
	if stats.Errors, err = count("ingest_errors"); err != nil {
		return stats, err
	}
	return stats, nil
}

func ParseQuery(query string) ParsedQuery {
	filters := make(map[string][]string)
	var terms []string
	for _, token := range strings.Fields(query) {
		key, value, ok := strings.Cut(token, ":")
		if ok && isFilterKey(key) && value != "" {
			filters[key] = append(filters[key], value)
			continue
		}
		terms = append(terms, token)
	}
	return ParsedQuery{Terms: terms, Filters: filters}
}

func (q ParsedQuery) FTSQuery() string {
	var terms []string
	for _, term := range q.Terms {
		if strings.TrimSpace(term) != "" {
			terms = append(terms, `"`+strings.ReplaceAll(term, `"`, `""`)+`"`)
		}
	}
	return strings.Join(terms, " ")
}

func (q ParsedQuery) Why() []string {
	var reasons []string
	if len(q.Terms) > 0 {
		reasons = append(reasons, "fts")
	}
	for _, key := range []string{"project", "path", "session", "kind", "tool", "after", "before"} {
		for _, value := range q.Filters[key] {
			reasons = append(reasons, key+":"+value)
		}
	}
	return reasons
}

func appendFilters(sqlText *strings.Builder, args *[]any, parsed ParsedQuery) {
	for _, value := range parsed.Filters["project"] {
		sqlText.WriteString("\nAND s.project_path LIKE ?")
		*args = append(*args, "%"+value+"%")
	}
	for _, value := range parsed.Filters["session"] {
		sqlText.WriteString("\nAND c.session_id LIKE ?")
		*args = append(*args, value+"%")
	}
	for _, value := range parsed.Filters["kind"] {
		sqlText.WriteString("\nAND e.kind LIKE ?")
		*args = append(*args, value)
	}
	for _, value := range parsed.Filters["tool"] {
		sqlText.WriteString("\nAND e.tool_name LIKE ?")
		*args = append(*args, "%"+value+"%")
	}
	for _, value := range parsed.Filters["after"] {
		sqlText.WriteString("\nAND e.ts >= ?")
		*args = append(*args, value)
	}
	for _, value := range parsed.Filters["before"] {
		sqlText.WriteString("\nAND e.ts <= ?")
		*args = append(*args, value)
	}
	for _, value := range parsed.Filters["path"] {
		sqlText.WriteString(`
AND EXISTS (
  SELECT 1 FROM file_refs fr
  WHERE fr.session_id = c.session_id AND fr.path LIKE ?
)`)
		*args = append(*args, "%"+value+"%")
	}
}

func resolveSession(ctx context.Context, db *sql.DB, prefix string) (Session, error) {
	row := db.QueryRowContext(
		ctx,
		`SELECT id, source_kind, project_path, source_path, started_at, updated_at,
		        name, summary, git_branch, thread_source, model_provider, model,
		        reasoning_effort, agent_nickname, agent_role, preview,
		        first_user_message, sandbox_policy, approval_mode, git_sha,
		        git_origin_url, archived, message_count
		 FROM sessions
		 WHERE id = ?`,
		prefix,
	)
	session, err := scanSession(row)
	if err == nil {
		return session, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Session{}, err
	}

	rows, err := db.QueryContext(
		ctx,
		`SELECT id, source_kind, project_path, source_path, started_at, updated_at,
		        name, summary, git_branch, thread_source, model_provider, model,
		        reasoning_effort, agent_nickname, agent_role, preview,
		        first_user_message, sandbox_policy, approval_mode, git_sha,
		        git_origin_url, archived, message_count
		 FROM sessions
		 WHERE id LIKE ?
		 ORDER BY updated_at DESC
		 LIMIT 2`,
		prefix+"%",
	)
	if err != nil {
		return Session{}, err
	}
	defer rows.Close()

	var matches []Session
	for rows.Next() {
		var match Session
		if err := scanSessionColumns(rows, &match); err != nil {
			return Session{}, err
		}
		matches = append(matches, match)
	}
	if err := rows.Err(); err != nil {
		return Session{}, err
	}
	switch len(matches) {
	case 0:
		return Session{}, fmt.Errorf("no session matches %q", prefix)
	case 1:
		return matches[0], nil
	default:
		return Session{}, fmt.Errorf("session prefix %q is ambiguous: %s, %s", prefix, matches[0].ID, matches[1].ID)
	}
}

func scanSession(row *sql.Row) (Session, error) {
	var session Session
	err := row.Scan(
		&session.ID,
		&session.SourceKind,
		&session.ProjectPath,
		&session.SourcePath,
		&session.StartedAt,
		&session.UpdatedAt,
		&session.Name,
		&session.Summary,
		&session.GitBranch,
		&session.ThreadSource,
		&session.ModelProvider,
		&session.Model,
		&session.ReasoningEffort,
		&session.AgentNickname,
		&session.AgentRole,
		&session.Preview,
		&session.FirstUserMessage,
		&session.SandboxPolicy,
		&session.ApprovalMode,
		&session.GitSHA,
		&session.GitOriginURL,
		&session.Archived,
		&session.MessageCount,
	)
	return session, err
}

func scanSessionColumns(rows *sql.Rows, session *Session) error {
	return rows.Scan(
		&session.ID,
		&session.SourceKind,
		&session.ProjectPath,
		&session.SourcePath,
		&session.StartedAt,
		&session.UpdatedAt,
		&session.Name,
		&session.Summary,
		&session.GitBranch,
		&session.ThreadSource,
		&session.ModelProvider,
		&session.Model,
		&session.ReasoningEffort,
		&session.AgentNickname,
		&session.AgentRole,
		&session.Preview,
		&session.FirstUserMessage,
		&session.SandboxPolicy,
		&session.ApprovalMode,
		&session.GitSHA,
		&session.GitOriginURL,
		&session.Archived,
		&session.MessageCount,
	)
}

func resolveAroundSeq(ctx context.Context, db *sql.DB, sessionID, prefix string) (int, error) {
	var seq int
	err := db.QueryRowContext(
		ctx,
		`SELECT e.seq
		 FROM chunks c
		 JOIN events e ON e.id = c.event_id
		 WHERE c.session_id = ? AND c.id = ?`,
		sessionID,
		prefix,
	).Scan(&seq)
	if err == nil {
		return seq, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}

	rows, err := db.QueryContext(
		ctx,
		`SELECT e.seq
		 FROM chunks c
		 JOIN events e ON e.id = c.event_id
		 WHERE c.session_id = ? AND c.id LIKE ?
		 ORDER BY e.seq ASC
		 LIMIT 2`,
		sessionID,
		prefix+"%",
	)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var seqs []int
	for rows.Next() {
		var candidate int
		if err := rows.Scan(&candidate); err != nil {
			return 0, err
		}
		seqs = append(seqs, candidate)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(seqs) == 1 {
		return seqs[0], nil
	}
	if len(seqs) > 1 {
		return 0, fmt.Errorf("chunk prefix %q is ambiguous", prefix)
	}

	err = db.QueryRowContext(ctx, "SELECT seq FROM events WHERE session_id = ? AND id = ?", sessionID, prefix).Scan(&seq)
	if err == nil {
		return seq, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return 0, fmt.Errorf("no chunk or event matches %q in %s", prefix, sessionID)
}

func loadEventFiles(ctx context.Context, db *sql.DB, eventID string) ([]FileRef, error) {
	rows, err := db.QueryContext(ctx, "SELECT path, operation FROM file_refs WHERE event_id = ? ORDER BY path", eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []FileRef
	for rows.Next() {
		var ref FileRef
		var operation sql.NullString
		if err := rows.Scan(&ref.Path, &operation); err != nil {
			return nil, err
		}
		if operation.Valid {
			ref.Operation = operation.String
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

func loadEventCommands(ctx context.Context, db *sql.DB, eventID string) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT command FROM command_refs WHERE event_id = ? ORDER BY command", eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var commands []string
	for rows.Next() {
		var command string
		if err := rows.Scan(&command); err != nil {
			return nil, err
		}
		commands = append(commands, command)
	}
	return commands, rows.Err()
}

func isFilterKey(key string) bool {
	switch key {
	case "project", "path", "session", "kind", "tool", "after", "before":
		return true
	default:
		return false
	}
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return strings.TrimSpace(text[:limit-1]) + "..."
}
