package recall

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "github.com/mattn/go-sqlite3"
)

const schemaVersion = 4

type Store struct {
	Path string
}

func NewStore(path string) *Store {
	return &Store{Path: ExpandHome(path)}
}

func (s *Store) Open(ctx context.Context) (*sql.DB, error) {
	if s.Path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(s.Path), 0o755); err != nil {
			return nil, err
		}
	}

	dsn := s.Path
	if s.Path != ":memory:" {
		dsnURL := url.URL{Scheme: "file", Path: s.Path}
		query := dsnURL.Query()
		query.Set("_busy_timeout", "5000")
		query.Set("_foreign_keys", "on")
		query.Set("_journal_mode", "WAL")
		dsnURL.RawQuery = query.Encode()
		dsn = dsnURL.String()
	}

	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout = 5000"); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func (s *Store) Migrate(ctx context.Context) error {
	db, err := s.Open(ctx)
	if err != nil {
		return err
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		return err
	}
	if err := migrateSchema(ctx, db); err != nil {
		return err
	}
	if err := backfillCommandRuns(ctx, db); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion))
	return err
}

func migrateSchema(ctx context.Context, db *sql.DB) error {
	columns := []struct {
		table string
		name  string
		ddl   string
	}{
		{"sessions", "source_kind", "source_kind TEXT NOT NULL DEFAULT 'claude'"},
		{"events", "source_kind", "source_kind TEXT NOT NULL DEFAULT 'claude'"},
		{"events", "call_id", "call_id TEXT"},
		{"command_runs", "call_id", "call_id TEXT"},
		{"command_runs", "cwd", "cwd TEXT"},
		{"command_runs", "duration_ms", "duration_ms INTEGER"},
		{"sessions", "thread_source", "thread_source TEXT"},
		{"sessions", "model_provider", "model_provider TEXT"},
		{"sessions", "model", "model TEXT"},
		{"sessions", "reasoning_effort", "reasoning_effort TEXT"},
		{"sessions", "agent_nickname", "agent_nickname TEXT"},
		{"sessions", "agent_role", "agent_role TEXT"},
		{"sessions", "agent_path", "agent_path TEXT"},
		{"sessions", "preview", "preview TEXT"},
		{"sessions", "first_user_message", "first_user_message TEXT"},
		{"sessions", "sandbox_policy", "sandbox_policy TEXT"},
		{"sessions", "approval_mode", "approval_mode TEXT"},
		{"sessions", "git_sha", "git_sha TEXT"},
		{"sessions", "git_origin_url", "git_origin_url TEXT"},
		{"sessions", "archived", "archived INTEGER NOT NULL DEFAULT 0"},
		{"sessions", "archived_at", "archived_at TEXT"},
	}
	for _, column := range columns {
		exists, err := columnExists(ctx, db, column.table, column.name)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", column.table, column.ddl)); err != nil {
			return err
		}
	}
	return nil
}

func columnExists(ctx context.Context, db *sql.DB, table, column string) (bool, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name string
		var columnType string
		var notNull int
		var defaultValue any
		var pk int
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

func backfillCommandRuns(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(
		ctx,
		`SELECT
		   cr.id,
		   result.id,
		   result.text
		 FROM command_runs cr
		 JOIN events command_event ON command_event.id = cr.command_event_id
		 JOIN events result ON result.session_id = cr.session_id
		  AND result.seq = (
		    SELECT MIN(candidate.seq)
		    FROM events candidate
		    WHERE candidate.session_id = cr.session_id
		      AND candidate.seq > command_event.seq
		      AND lower(candidate.text) LIKE '%tool_result%'
		  )
		 WHERE cr.result_event_id IS NULL`,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for rows.Next() {
		var runID string
		var resultEventID string
		var resultText string
		if err := rows.Scan(&runID, &resultEventID, &resultText); err != nil {
			return err
		}
		status, exitCode := classifyCommandResult(resultText)
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE command_runs
			 SET result_event_id = ?,
			     status = ?,
			     exit_code = ?,
			     result_excerpt = ?,
			     updated_at = CURRENT_TIMESTAMP
			 WHERE id = ? AND result_event_id IS NULL`,
			resultEventID,
			status,
			nullInt(exitCode),
			truncate(resultText, 1200),
			runID,
		); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return reclassifyCommandRuns(ctx, db)
}

func reclassifyCommandRuns(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(
		ctx,
		`SELECT cr.id, result.text
		 FROM command_runs cr
		 JOIN events result ON result.id = cr.result_event_id`,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for rows.Next() {
		var runID string
		var resultText string
		if err := rows.Scan(&runID, &resultText); err != nil {
			return err
		}
		status, exitCode := classifyCommandResult(resultText)
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE command_runs
			 SET status = ?,
			     exit_code = ?,
			     result_excerpt = ?,
			     updated_at = CURRENT_TIMESTAMP
			 WHERE id = ?`,
			status,
			nullInt(exitCode),
			truncate(resultText, 1200),
			runID,
		); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return tx.Commit()
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS sessions (
  id TEXT PRIMARY KEY,
  source_kind TEXT NOT NULL DEFAULT 'claude',
  project_path TEXT,
  source_path TEXT NOT NULL,
  started_at TEXT,
  updated_at TEXT,
  name TEXT,
  summary TEXT,
  host_id TEXT,
  git_branch TEXT,
  thread_source TEXT,
  model_provider TEXT,
  model TEXT,
  reasoning_effort TEXT,
  agent_nickname TEXT,
  agent_role TEXT,
  agent_path TEXT,
  preview TEXT,
  first_user_message TEXT,
  sandbox_policy TEXT,
  approval_mode TEXT,
  git_sha TEXT,
  git_origin_url TEXT,
  archived INTEGER NOT NULL DEFAULT 0,
  archived_at TEXT,
  message_count INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS events (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  source_kind TEXT NOT NULL DEFAULT 'claude',
  source_path TEXT NOT NULL,
  seq INTEGER NOT NULL,
  byte_start INTEGER NOT NULL,
  byte_end INTEGER NOT NULL,
  ts TEXT,
  role TEXT,
  kind TEXT,
  tool_name TEXT,
  call_id TEXT,
  text TEXT NOT NULL,
  raw_json_hash TEXT NOT NULL,
  raw_json TEXT NOT NULL,
  UNIQUE(session_id, seq),
  UNIQUE(source_path, byte_start, raw_json_hash)
);

CREATE INDEX IF NOT EXISTS idx_events_session_seq
  ON events(session_id, seq);

CREATE INDEX IF NOT EXISTS idx_events_kind_tool
  ON events(kind, tool_name);

CREATE TABLE IF NOT EXISTS chunks (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  event_id TEXT NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  chunk_index INTEGER NOT NULL,
  kind TEXT NOT NULL,
  text TEXT NOT NULL,
  token_count INTEGER NOT NULL,
  content_hash TEXT NOT NULL,
  chunker_version TEXT NOT NULL,
  created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
  UNIQUE(event_id, chunk_index, chunker_version, content_hash)
);

CREATE INDEX IF NOT EXISTS idx_chunks_session
  ON chunks(session_id);

CREATE VIRTUAL TABLE IF NOT EXISTS chunks_fts USING fts5(
  text,
  session_id UNINDEXED,
  event_id UNINDEXED,
  chunk_id UNINDEXED,
  kind UNINDEXED,
  tokenize = 'unicode61'
);

CREATE TABLE IF NOT EXISTS file_refs (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  event_id TEXT NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  path TEXT NOT NULL,
  operation TEXT,
  UNIQUE(event_id, path, operation)
);

CREATE INDEX IF NOT EXISTS idx_file_refs_path
  ON file_refs(path);

CREATE TABLE IF NOT EXISTS command_refs (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  event_id TEXT NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  command TEXT NOT NULL,
  UNIQUE(event_id, command)
);

CREATE TABLE IF NOT EXISTS command_runs (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  command_event_id TEXT NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  result_event_id TEXT REFERENCES events(id) ON DELETE SET NULL,
  call_id TEXT,
  command TEXT NOT NULL,
  cwd TEXT,
  status TEXT NOT NULL DEFAULT 'observed',
  exit_code INTEGER,
  duration_ms INTEGER,
  result_excerpt TEXT,
  created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
  UNIQUE(command_event_id, command)
);

CREATE INDEX IF NOT EXISTS idx_command_runs_status
  ON command_runs(status);

CREATE INDEX IF NOT EXISTS idx_command_runs_command
  ON command_runs(command);

CREATE TABLE IF NOT EXISTS session_edges (
  parent_session_id TEXT NOT NULL,
  child_session_id TEXT NOT NULL,
  source_kind TEXT NOT NULL DEFAULT 'codex',
  status TEXT,
  created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY(parent_session_id, child_session_id)
);

CREATE INDEX IF NOT EXISTS idx_session_edges_child
  ON session_edges(child_session_id);

INSERT OR IGNORE INTO command_runs(id, session_id, command_event_id, command, status)
SELECT id, session_id, event_id, command, 'observed'
FROM command_refs;

CREATE TABLE IF NOT EXISTS ingest_sources (
  path TEXT PRIMARY KEY,
  inode_or_file_id TEXT,
  size INTEGER NOT NULL,
  mtime REAL NOT NULL,
  last_offset INTEGER NOT NULL,
  last_seq INTEGER NOT NULL,
  last_seen_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS ingest_errors (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  path TEXT NOT NULL,
  byte_start INTEGER,
  error TEXT NOT NULL,
  created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS sync_meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS sync_records (
  id TEXT PRIMARY KEY,
  device_id TEXT NOT NULL,
  tag TEXT NOT NULL,
  idx INTEGER NOT NULL,
  timestamp TEXT NOT NULL,
  version TEXT NOT NULL,
  payload_type TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  payload_hash TEXT NOT NULL,
  prev_hash TEXT NOT NULL,
  record_hash TEXT NOT NULL,
  applied_at TEXT,
  created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
  UNIQUE(device_id, tag, idx)
);

CREATE INDEX IF NOT EXISTS idx_sync_records_stream
  ON sync_records(device_id, tag, idx);

CREATE TABLE IF NOT EXISTS sync_record_entities (
  payload_type TEXT NOT NULL,
  entity_id TEXT NOT NULL,
  record_id TEXT NOT NULL REFERENCES sync_records(id) ON DELETE CASCADE,
  PRIMARY KEY(payload_type, entity_id)
);

CREATE TABLE IF NOT EXISTS sync_conflicts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  device_id TEXT NOT NULL,
  tag TEXT NOT NULL,
  idx INTEGER NOT NULL,
  existing_record_hash TEXT NOT NULL,
  incoming_record_hash TEXT NOT NULL,
  created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS sync_server_records (
  id TEXT PRIMARY KEY,
  account_id TEXT NOT NULL,
  client_id TEXT NOT NULL,
  device_id TEXT NOT NULL,
  tag TEXT NOT NULL,
  idx INTEGER NOT NULL,
  timestamp TEXT NOT NULL,
  version TEXT NOT NULL,
  payload_type TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  payload_hash TEXT NOT NULL,
  prev_hash TEXT NOT NULL,
  record_hash TEXT NOT NULL,
  created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
  UNIQUE(account_id, client_id),
  UNIQUE(account_id, device_id, tag, idx)
);

CREATE INDEX IF NOT EXISTS idx_sync_server_records_stream
  ON sync_server_records(account_id, device_id, tag, idx);
`
