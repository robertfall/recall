package recall

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

type CodexStateStats struct {
	StatePath       string
	StateFound      bool
	ThreadsSeen     int
	SessionsUpdated int
	EdgesSeen       int
	EdgesUpserted   int
}

func (s CodexStateStats) String() string {
	if !s.StateFound {
		return fmt.Sprintf("codex_state=%s found=false", s.StatePath)
	}
	return fmt.Sprintf(
		"codex_state=%s threads=%d sessions_enriched=%d edges=%d edges_upserted=%d",
		s.StatePath,
		s.ThreadsSeen,
		s.SessionsUpdated,
		s.EdgesSeen,
		s.EdgesUpserted,
	)
}

func (s *Store) EnrichCodexState(ctx context.Context, codexDir string) (CodexStateStats, error) {
	statePath := CodexStatePath(codexDir)
	stats := CodexStateStats{StatePath: statePath}
	if _, err := os.Stat(statePath); errors.Is(err, os.ErrNotExist) {
		return stats, nil
	} else if err != nil {
		return stats, err
	}
	stats.StateFound = true

	if err := s.Migrate(ctx); err != nil {
		return stats, err
	}
	recallDB, err := s.Open(ctx)
	if err != nil {
		return stats, err
	}
	defer recallDB.Close()

	codexDB, err := openReadOnlySQLite(ctx, statePath)
	if err != nil {
		return stats, err
	}
	defer codexDB.Close()

	threadRows, err := codexDB.QueryContext(
		ctx,
		`SELECT
		   id, rollout_path, cwd, title, first_user_message, preview,
		   created_at, updated_at, created_at_ms, updated_at_ms,
		   archived, archived_at, source, thread_source, model_provider, model,
		   reasoning_effort, agent_nickname, agent_role, agent_path,
		   sandbox_policy, approval_mode, git_sha, git_branch, git_origin_url
		 FROM threads`,
	)
	if err != nil {
		return stats, err
	}
	defer threadRows.Close()

	tx, err := recallDB.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()

	for threadRows.Next() {
		var row codexThreadRow
		if err := row.Scan(threadRows); err != nil {
			return stats, err
		}
		stats.ThreadsSeen++
		updated, err := enrichCodexThread(ctx, tx, row)
		if err != nil {
			return stats, err
		}
		if updated {
			stats.SessionsUpdated++
		}
	}
	if err := threadRows.Err(); err != nil {
		return stats, err
	}

	edgeRows, err := codexDB.QueryContext(ctx, `SELECT parent_thread_id, child_thread_id, status FROM thread_spawn_edges`)
	if err != nil {
		return stats, err
	}
	defer edgeRows.Close()
	for edgeRows.Next() {
		var parentID, childID, status string
		if err := edgeRows.Scan(&parentID, &childID, &status); err != nil {
			return stats, err
		}
		stats.EdgesSeen++
		res, err := tx.ExecContext(
			ctx,
			`INSERT INTO session_edges(parent_session_id, child_session_id, source_kind, status, updated_at)
			 VALUES (?, ?, 'codex', ?, CURRENT_TIMESTAMP)
			 ON CONFLICT(parent_session_id, child_session_id) DO UPDATE SET
			   status = excluded.status,
			   source_kind = excluded.source_kind,
			   updated_at = CURRENT_TIMESTAMP`,
			parentID,
			childID,
			nullEmpty(status),
		)
		if err != nil {
			return stats, err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return stats, err
		}
		if affected > 0 {
			stats.EdgesUpserted++
		}
	}
	if err := edgeRows.Err(); err != nil {
		return stats, err
	}

	if err := tx.Commit(); err != nil {
		return stats, err
	}
	return stats, nil
}

func openReadOnlySQLite(ctx context.Context, path string) (*sql.DB, error) {
	dsnURL := url.URL{Scheme: "file", Path: path}
	query := dsnURL.Query()
	query.Set("mode", "ro")
	query.Set("_busy_timeout", "5000")
	query.Set("_foreign_keys", "on")
	dsnURL.RawQuery = query.Encode()

	db, err := sql.Open("sqlite3", dsnURL.String())
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, "PRAGMA query_only = ON"); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout = 5000"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

type codexThreadRow struct {
	ID               string
	RolloutPath      string
	CWD              string
	Title            string
	FirstUserMessage string
	Preview          string
	CreatedAt        sql.NullInt64
	UpdatedAt        sql.NullInt64
	CreatedAtMS      sql.NullInt64
	UpdatedAtMS      sql.NullInt64
	Archived         int
	ArchivedAt       sql.NullInt64
	Source           string
	ThreadSource     sql.NullString
	ModelProvider    string
	Model            sql.NullString
	ReasoningEffort  sql.NullString
	AgentNickname    sql.NullString
	AgentRole        sql.NullString
	AgentPath        sql.NullString
	SandboxPolicy    string
	ApprovalMode     string
	GitSHA           sql.NullString
	GitBranch        sql.NullString
	GitOriginURL     sql.NullString
}

func (r *codexThreadRow) Scan(rows *sql.Rows) error {
	return rows.Scan(
		&r.ID,
		&r.RolloutPath,
		&r.CWD,
		&r.Title,
		&r.FirstUserMessage,
		&r.Preview,
		&r.CreatedAt,
		&r.UpdatedAt,
		&r.CreatedAtMS,
		&r.UpdatedAtMS,
		&r.Archived,
		&r.ArchivedAt,
		&r.Source,
		&r.ThreadSource,
		&r.ModelProvider,
		&r.Model,
		&r.ReasoningEffort,
		&r.AgentNickname,
		&r.AgentRole,
		&r.AgentPath,
		&r.SandboxPolicy,
		&r.ApprovalMode,
		&r.GitSHA,
		&r.GitBranch,
		&r.GitOriginURL,
	)
}

func enrichCodexThread(ctx context.Context, tx *sql.Tx, row codexThreadRow) (bool, error) {
	startedAt := codexStateTime(row.CreatedAtMS, row.CreatedAt)
	updatedAt := codexStateTime(row.UpdatedAtMS, row.UpdatedAt)
	res, err := tx.ExecContext(
		ctx,
		`UPDATE sessions
		 SET source_kind = 'codex',
		     project_path = COALESCE(NULLIF(?, ''), project_path),
		     source_path = COALESCE(NULLIF(?, ''), source_path),
		     started_at = CASE
		       WHEN started_at IS NULL OR started_at = '' THEN ?
		       WHEN ? IS NULL OR ? = '' THEN started_at
		       WHEN ? < started_at THEN ?
		       ELSE started_at
		     END,
		     updated_at = CASE
		       WHEN updated_at IS NULL OR updated_at = '' THEN ?
		       WHEN ? IS NULL OR ? = '' THEN updated_at
		       WHEN ? > updated_at THEN ?
		       ELSE updated_at
		     END,
		     name = COALESCE(NULLIF(?, ''), name),
		     summary = COALESCE(NULLIF(?, ''), summary),
		     git_branch = COALESCE(NULLIF(?, ''), git_branch),
		     thread_source = COALESCE(NULLIF(?, ''), thread_source),
		     model_provider = COALESCE(NULLIF(?, ''), model_provider),
		     model = COALESCE(NULLIF(?, ''), model),
		     reasoning_effort = COALESCE(NULLIF(?, ''), reasoning_effort),
		     agent_nickname = COALESCE(NULLIF(?, ''), agent_nickname),
		     agent_role = COALESCE(NULLIF(?, ''), agent_role),
		     agent_path = COALESCE(NULLIF(?, ''), agent_path),
		     preview = COALESCE(NULLIF(?, ''), preview),
		     first_user_message = COALESCE(NULLIF(?, ''), first_user_message),
		     sandbox_policy = COALESCE(NULLIF(?, ''), sandbox_policy),
		     approval_mode = COALESCE(NULLIF(?, ''), approval_mode),
		     git_sha = COALESCE(NULLIF(?, ''), git_sha),
		     git_origin_url = COALESCE(NULLIF(?, ''), git_origin_url),
		     archived = ?,
		     archived_at = COALESCE(NULLIF(?, ''), archived_at)
		 WHERE id = ? OR source_path = ?`,
		row.CWD,
		row.RolloutPath,
		nullEmpty(startedAt),
		nullEmpty(startedAt),
		nullEmpty(startedAt),
		nullEmpty(startedAt),
		nullEmpty(startedAt),
		nullEmpty(updatedAt),
		nullEmpty(updatedAt),
		nullEmpty(updatedAt),
		nullEmpty(updatedAt),
		nullEmpty(updatedAt),
		nullEmpty(firstNonEmpty(row.Title, row.FirstUserMessage, row.Preview)),
		nullEmpty(row.Preview),
		nullEmpty(nullStringValue(row.GitBranch)),
		nullEmpty(firstNonEmpty(nullStringValue(row.ThreadSource), row.Source)),
		nullEmpty(row.ModelProvider),
		nullEmpty(nullStringValue(row.Model)),
		nullEmpty(nullStringValue(row.ReasoningEffort)),
		nullEmpty(nullStringValue(row.AgentNickname)),
		nullEmpty(nullStringValue(row.AgentRole)),
		nullEmpty(nullStringValue(row.AgentPath)),
		nullEmpty(row.Preview),
		nullEmpty(row.FirstUserMessage),
		nullEmpty(row.SandboxPolicy),
		nullEmpty(row.ApprovalMode),
		nullEmpty(nullStringValue(row.GitSHA)),
		nullEmpty(nullStringValue(row.GitOriginURL)),
		row.Archived,
		nullEmpty(codexStateTime(sql.NullInt64{}, row.ArchivedAt)),
		row.ID,
		row.RolloutPath,
	)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil || affected == 0 {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sync_record_entities WHERE payload_type = ? AND entity_id = ?`, syncSessionPayloadV1, row.ID); err != nil {
		return false, err
	}
	return true, nil
}

func codexStateTime(preferredMS, fallbackSeconds sql.NullInt64) string {
	if preferredMS.Valid && preferredMS.Int64 > 0 {
		return time.UnixMilli(preferredMS.Int64).UTC().Format(time.RFC3339Nano)
	}
	if fallbackSeconds.Valid && fallbackSeconds.Int64 > 0 {
		return time.Unix(fallbackSeconds.Int64, 0).UTC().Format(time.RFC3339Nano)
	}
	return ""
}

func CodexStatePath(override string) string {
	return filepath.Join(CodexConfigDir(override), "state_5.sqlite")
}
