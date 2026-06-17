package recall

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type ProjectMoveOptions struct {
	OldPath          string
	NewPath          string
	ClaudeDir        string
	CodexDir         string
	DryRun           bool
	IndexOnly        bool
	UpdateCodexState bool
}

type ProjectMoveStats struct {
	OldPath                     string `json:"old_path"`
	NewPath                     string `json:"new_path"`
	OldClaudeProjectDir         string `json:"old_claude_project_dir"`
	NewClaudeProjectDir         string `json:"new_claude_project_dir"`
	DryRun                      bool   `json:"dry_run"`
	IndexOnly                   bool   `json:"index_only"`
	ClaudeProjectDirFound       bool   `json:"claude_project_dir_found"`
	ClaudeProjectDirMovePlanned bool   `json:"claude_project_dir_move_planned"`
	ClaudeProjectDirMoved       bool   `json:"claude_project_dir_moved"`
	CodexStatePath              string `json:"codex_state_path"`
	CodexStateFound             bool   `json:"codex_state_found"`
	CodexStateUpdated           int    `json:"codex_state_updated"`
	SessionsMatched             int    `json:"sessions_matched"`
	SessionsUpdated             int    `json:"sessions_updated"`
	EventsUpdated               int    `json:"events_updated"`
	CommandRunsUpdated          int    `json:"command_runs_updated"`
	IngestSourcesUpdated        int    `json:"ingest_sources_updated"`
	IngestErrorsUpdated         int    `json:"ingest_errors_updated"`
	SyncSessionsInvalidated     int    `json:"sync_sessions_invalidated"`
	SyncEventsInvalidated       int    `json:"sync_events_invalidated"`
}

func (s ProjectMoveStats) String() string {
	return fmt.Sprintf(
		"move old=%s new=%s dry_run=%t index_only=%t claude_dir_found=%t claude_dir_planned=%t claude_dir_moved=%t codex_state_found=%t codex_state_updated=%d sessions=%d sessions_updated=%d events_updated=%d command_runs_updated=%d sources_updated=%d errors_updated=%d sync_sessions_invalidated=%d sync_events_invalidated=%d",
		s.OldPath,
		s.NewPath,
		s.DryRun,
		s.IndexOnly,
		s.ClaudeProjectDirFound,
		s.ClaudeProjectDirMovePlanned,
		s.ClaudeProjectDirMoved,
		s.CodexStateFound,
		s.CodexStateUpdated,
		s.SessionsMatched,
		s.SessionsUpdated,
		s.EventsUpdated,
		s.CommandRunsUpdated,
		s.IngestSourcesUpdated,
		s.IngestErrorsUpdated,
		s.SyncSessionsInvalidated,
		s.SyncEventsInvalidated,
	)
}

func (s *Store) MoveProject(ctx context.Context, opts ProjectMoveOptions) (ProjectMoveStats, error) {
	oldPath, err := normalizeProjectPath(opts.OldPath)
	if err != nil {
		return ProjectMoveStats{}, err
	}
	newPath, err := normalizeProjectPath(opts.NewPath)
	if err != nil {
		return ProjectMoveStats{}, err
	}
	if oldPath == newPath {
		return ProjectMoveStats{}, fmt.Errorf("old and new project paths are the same: %s", oldPath)
	}

	oldClaudeDir := filepath.Join(TranscriptRoot(opts.ClaudeDir), ClaudeProjectDirName(oldPath))
	newClaudeDir := filepath.Join(TranscriptRoot(opts.ClaudeDir), ClaudeProjectDirName(newPath))
	stats := ProjectMoveStats{
		OldPath:             oldPath,
		NewPath:             newPath,
		OldClaudeProjectDir: oldClaudeDir,
		NewClaudeProjectDir: newClaudeDir,
		CodexStatePath:      CodexStatePath(opts.CodexDir),
		DryRun:              opts.DryRun,
		IndexOnly:           opts.IndexOnly,
	}

	claudeMove, err := planClaudeProjectDirMove(oldClaudeDir, newClaudeDir, opts)
	if err != nil {
		return stats, err
	}
	stats.ClaudeProjectDirFound = claudeMove.found
	stats.ClaudeProjectDirMovePlanned = claudeMove.planned

	if err := s.Migrate(ctx); err != nil {
		return stats, err
	}
	db, err := s.Open(ctx)
	if err != nil {
		return stats, err
	}
	defer db.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()

	sessionIDs, eventIDs, err := moveProjectIndex(ctx, tx, oldPath, newPath, oldClaudeDir, newClaudeDir, &stats)
	if err != nil {
		return stats, err
	}
	if stats.SyncSessionsInvalidated, err = deleteSyncMarkers(ctx, tx, syncSessionPayloadV1, sessionIDs); err != nil {
		return stats, err
	}
	if stats.SyncEventsInvalidated, err = deleteSyncMarkers(ctx, tx, syncEventPayloadV1, eventIDs); err != nil {
		return stats, err
	}

	if opts.UpdateCodexState && !opts.IndexOnly {
		codexFound, codexUpdated, err := updateCodexStateProjectPath(ctx, opts.CodexDir, oldPath, newPath, opts.DryRun)
		if err != nil {
			return stats, err
		}
		stats.CodexStateFound = codexFound
		stats.CodexStateUpdated = codexUpdated
	}

	if opts.DryRun {
		return stats, nil
	}

	moved := false
	if claudeMove.planned {
		if err := os.MkdirAll(filepath.Dir(newClaudeDir), 0o700); err != nil {
			return stats, err
		}
		if err := os.Rename(oldClaudeDir, newClaudeDir); err != nil {
			return stats, err
		}
		moved = true
		stats.ClaudeProjectDirMoved = true
	}
	if err := tx.Commit(); err != nil {
		if moved {
			_ = os.Rename(newClaudeDir, oldClaudeDir)
			stats.ClaudeProjectDirMoved = false
		}
		return stats, err
	}
	return stats, nil
}

type claudeMovePlan struct {
	found   bool
	planned bool
}

func planClaudeProjectDirMove(oldDir, newDir string, opts ProjectMoveOptions) (claudeMovePlan, error) {
	if opts.IndexOnly {
		return claudeMovePlan{}, nil
	}
	oldInfo, err := os.Stat(oldDir)
	if errors.Is(err, os.ErrNotExist) {
		return claudeMovePlan{}, nil
	}
	if err != nil {
		return claudeMovePlan{}, err
	}
	if !oldInfo.IsDir() {
		return claudeMovePlan{found: true}, fmt.Errorf("Claude project transcript path is not a directory: %s", oldDir)
	}
	if oldDir == newDir {
		return claudeMovePlan{found: true}, nil
	}
	if _, err := os.Stat(newDir); err == nil {
		return claudeMovePlan{found: true}, fmt.Errorf("destination Claude project transcript directory already exists: %s", newDir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return claudeMovePlan{found: true}, err
	}
	return claudeMovePlan{found: true, planned: true}, nil
}

func moveProjectIndex(ctx context.Context, tx *sql.Tx, oldPath, newPath, oldClaudeDir, newClaudeDir string, stats *ProjectMoveStats) ([]string, []string, error) {
	oldClaudeName := ClaudeProjectDirName(oldPath)
	sessionIDs, err := updateMovedSessions(ctx, tx, oldPath, newPath, oldClaudeName, oldClaudeDir, newClaudeDir, stats)
	if err != nil {
		return nil, nil, err
	}
	eventSourceIDs, err := updateMovedEventSources(ctx, tx, oldClaudeDir, newClaudeDir, stats)
	if err != nil {
		return nil, nil, err
	}
	if err := updateMovedCommandRuns(ctx, tx, oldPath, newPath, stats); err != nil {
		return nil, nil, err
	}
	if err := updateMovedIngestSources(ctx, tx, oldClaudeDir, newClaudeDir, stats); err != nil {
		return nil, nil, err
	}
	if err := updateMovedIngestErrors(ctx, tx, oldClaudeDir, newClaudeDir, stats); err != nil {
		return nil, nil, err
	}
	sessionEventIDs, err := eventIDsForSessions(ctx, tx, sessionIDs)
	if err != nil {
		return nil, nil, err
	}
	return sessionIDs, uniqueStrings(append(eventSourceIDs, sessionEventIDs...)), nil
}

func updateMovedSessions(ctx context.Context, tx *sql.Tx, oldPath, newPath, oldClaudeName, oldClaudeDir, newClaudeDir string, stats *ProjectMoveStats) ([]string, error) {
	rows, err := tx.QueryContext(
		ctx,
		`SELECT id, project_path, source_path
		 FROM sessions
		 WHERE project_path = ?
		    OR project_path LIKE ?
		    OR project_path = ?
		    OR source_path = ?
		    OR source_path LIKE ?`,
		oldPath,
		pathLikePrefix(oldPath),
		oldClaudeName,
		oldClaudeDir,
		pathLikePrefix(oldClaudeDir),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var changed []string
	for rows.Next() {
		var id, sourcePath string
		var projectPath sql.NullString
		if err := rows.Scan(&id, &projectPath, &sourcePath); err != nil {
			return nil, err
		}
		stats.SessionsMatched++
		newProjectPath := nullStringValue(projectPath)
		projectChanged := false
		if moved, ok := movedProjectPath(newProjectPath, oldPath, newPath, oldClaudeName); ok {
			newProjectPath = moved
			projectChanged = true
		}
		newSourcePath, sourceChanged := replacePathPrefix(sourcePath, oldClaudeDir, newClaudeDir)
		if !projectChanged && !sourceChanged {
			continue
		}
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE sessions
			 SET project_path = ?, source_path = ?
			 WHERE id = ?`,
			nullEmpty(newProjectPath),
			newSourcePath,
			id,
		); err != nil {
			return nil, err
		}
		stats.SessionsUpdated++
		changed = append(changed, id)
	}
	return uniqueStrings(changed), rows.Err()
}

func updateMovedEventSources(ctx context.Context, tx *sql.Tx, oldClaudeDir, newClaudeDir string, stats *ProjectMoveStats) ([]string, error) {
	rows, err := tx.QueryContext(
		ctx,
		`SELECT id, source_path
		 FROM events
		 WHERE source_path = ? OR source_path LIKE ?`,
		oldClaudeDir,
		pathLikePrefix(oldClaudeDir),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var changed []string
	for rows.Next() {
		var id, sourcePath string
		if err := rows.Scan(&id, &sourcePath); err != nil {
			return nil, err
		}
		newSourcePath, ok := replacePathPrefix(sourcePath, oldClaudeDir, newClaudeDir)
		if !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE events SET source_path = ? WHERE id = ?`, newSourcePath, id); err != nil {
			return nil, err
		}
		stats.EventsUpdated++
		changed = append(changed, id)
	}
	return changed, rows.Err()
}

func updateMovedCommandRuns(ctx context.Context, tx *sql.Tx, oldPath, newPath string, stats *ProjectMoveStats) error {
	rows, err := tx.QueryContext(
		ctx,
		`SELECT id, cwd
		 FROM command_runs
		 WHERE cwd = ? OR cwd LIKE ?`,
		oldPath,
		pathLikePrefix(oldPath),
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var id string
		var cwd sql.NullString
		if err := rows.Scan(&id, &cwd); err != nil {
			return err
		}
		newCWD, ok := replacePathPrefix(nullStringValue(cwd), oldPath, newPath)
		if !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE command_runs SET cwd = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, nullEmpty(newCWD), id); err != nil {
			return err
		}
		stats.CommandRunsUpdated++
	}
	return rows.Err()
}

func updateMovedIngestSources(ctx context.Context, tx *sql.Tx, oldClaudeDir, newClaudeDir string, stats *ProjectMoveStats) error {
	return updateMovedPathTable(ctx, tx, "ingest_sources", "path", oldClaudeDir, newClaudeDir, func() {
		stats.IngestSourcesUpdated++
	})
}

func updateMovedIngestErrors(ctx context.Context, tx *sql.Tx, oldClaudeDir, newClaudeDir string, stats *ProjectMoveStats) error {
	return updateMovedPathTable(ctx, tx, "ingest_errors", "path", oldClaudeDir, newClaudeDir, func() {
		stats.IngestErrorsUpdated++
	})
}

func updateMovedPathTable(ctx context.Context, tx *sql.Tx, table, column, oldPrefix, newPrefix string, changed func()) error {
	query := fmt.Sprintf("SELECT %s FROM %s WHERE %s = ? OR %s LIKE ?", column, table, column, column)
	rows, err := tx.QueryContext(ctx, query, oldPrefix, pathLikePrefix(oldPrefix))
	if err != nil {
		return err
	}
	defer rows.Close()

	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return err
		}
		paths = append(paths, path)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	update := fmt.Sprintf("UPDATE %s SET %s = ? WHERE %s = ?", table, column, column)
	for _, path := range paths {
		newPath, ok := replacePathPrefix(path, oldPrefix, newPrefix)
		if !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, update, newPath, path); err != nil {
			return err
		}
		changed()
	}
	return nil
}

func eventIDsForSessions(ctx context.Context, tx *sql.Tx, sessionIDs []string) ([]string, error) {
	var eventIDs []string
	for _, sessionID := range uniqueStrings(sessionIDs) {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM events WHERE session_id = ?`, sessionID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			eventIDs = append(eventIDs, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return uniqueStrings(eventIDs), nil
}

func deleteSyncMarkers(ctx context.Context, tx *sql.Tx, payloadType string, entityIDs []string) (int, error) {
	deleted := 0
	for _, id := range uniqueStrings(entityIDs) {
		res, err := tx.ExecContext(ctx, `DELETE FROM sync_record_entities WHERE payload_type = ? AND entity_id = ?`, payloadType, id)
		if err != nil {
			return deleted, err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return deleted, err
		}
		deleted += int(affected)
	}
	return deleted, nil
}

func updateCodexStateProjectPath(ctx context.Context, codexDir, oldPath, newPath string, dryRun bool) (bool, int, error) {
	statePath := CodexStatePath(codexDir)
	if _, err := os.Stat(statePath); errors.Is(err, os.ErrNotExist) {
		return false, 0, nil
	} else if err != nil {
		return false, 0, err
	}

	dsnURL := url.URL{Scheme: "file", Path: statePath}
	query := dsnURL.Query()
	query.Set("mode", "rw")
	query.Set("_busy_timeout", "5000")
	query.Set("_foreign_keys", "on")
	dsnURL.RawQuery = query.Encode()

	db, err := sql.Open("sqlite3", dsnURL.String())
	if err != nil {
		return true, 0, err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout = 5000"); err != nil {
		return true, 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return true, 0, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(
		ctx,
		`SELECT id, cwd
		 FROM threads
		 WHERE cwd = ? OR cwd LIKE ?`,
		oldPath,
		pathLikePrefix(oldPath),
	)
	if err != nil {
		return true, 0, err
	}
	defer rows.Close()

	type threadMove struct {
		id  string
		cwd string
	}
	var moves []threadMove
	for rows.Next() {
		var id, cwd string
		if err := rows.Scan(&id, &cwd); err != nil {
			return true, 0, err
		}
		newCWD, ok := replacePathPrefix(cwd, oldPath, newPath)
		if ok {
			moves = append(moves, threadMove{id: id, cwd: newCWD})
		}
	}
	if err := rows.Err(); err != nil {
		return true, 0, err
	}
	if dryRun {
		return true, len(moves), nil
	}
	for _, move := range moves {
		if _, err := tx.ExecContext(ctx, `UPDATE threads SET cwd = ? WHERE id = ?`, move.cwd, move.id); err != nil {
			return true, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return true, 0, err
	}
	return true, len(moves), nil
}

func normalizeProjectPath(path string) (string, error) {
	path = strings.TrimSpace(ExpandHome(path))
	if path == "" {
		return "", errors.New("project path is required")
	}
	abs, err := filepath.Abs(path)
	if err == nil {
		path = abs
	}
	return filepath.Clean(path), nil
}

func ClaudeProjectDirName(projectPath string) string {
	path := filepath.ToSlash(filepath.Clean(ExpandHome(projectPath)))
	return strings.ReplaceAll(path, "/", "-")
}

func movedProjectPath(value, oldPath, newPath, oldClaudeName string) (string, bool) {
	if value == oldClaudeName {
		return newPath, true
	}
	return replacePathPrefix(value, oldPath, newPath)
}

func replacePathPrefix(value, oldPrefix, newPrefix string) (string, bool) {
	if strings.TrimSpace(value) == "" {
		return value, false
	}
	cleanValue := filepath.Clean(value)
	cleanOld := filepath.Clean(oldPrefix)
	if cleanValue == cleanOld {
		return filepath.Clean(newPrefix), true
	}
	rel, err := filepath.Rel(cleanOld, cleanValue)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return value, false
	}
	return filepath.Join(filepath.Clean(newPrefix), rel), true
}

func pathLikePrefix(path string) string {
	return filepath.Clean(path) + string(os.PathSeparator) + "%"
}
