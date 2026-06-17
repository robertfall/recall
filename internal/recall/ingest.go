package recall

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	chunkerVersion = "fixed-4000-v1"
	maxChunkChars  = 4000
	overlapChars   = 400
)

var fileKeys = map[string]struct{}{
	"file_path":     {},
	"filepath":      {},
	"path":          {},
	"notebook_path": {},
}

type ImportStats struct {
	FilesSeen           int
	FilesChanged        int
	LinesRead           int
	EventsInserted      int
	ChunksInserted      int
	FileRefsInserted    int
	CommandRefsInserted int
	CommandRunsInserted int
	Errors              int
}

type ImportOptions struct {
	Workers   int
	BatchSize int
}

func DefaultImportWorkers() int {
	workers := runtime.NumCPU()
	if workers < 1 {
		return 1
	}
	return workers
}

func DefaultImportOptions() ImportOptions {
	return ImportOptions{
		Workers:   DefaultImportWorkers(),
		BatchSize: 500,
	}
}

func (o ImportOptions) normalized() ImportOptions {
	if o.Workers < 1 {
		o.Workers = DefaultImportWorkers()
	}
	if o.BatchSize < 1 {
		o.BatchSize = 500
	}
	return o
}

func (s ImportStats) String() string {
	return fmt.Sprintf(
		"files=%d changed=%d lines=%d events=%d chunks=%d files_indexed=%d commands_indexed=%d runs_indexed=%d errors=%d",
		s.FilesSeen,
		s.FilesChanged,
		s.LinesRead,
		s.EventsInserted,
		s.ChunksInserted,
		s.FileRefsInserted,
		s.CommandRefsInserted,
		s.CommandRunsInserted,
		s.Errors,
	)
}

func (s *ImportStats) Add(other ImportStats) {
	s.FilesSeen += other.FilesSeen
	s.FilesChanged += other.FilesChanged
	s.LinesRead += other.LinesRead
	s.EventsInserted += other.EventsInserted
	s.ChunksInserted += other.ChunksInserted
	s.FileRefsInserted += other.FileRefsInserted
	s.CommandRefsInserted += other.CommandRefsInserted
	s.CommandRunsInserted += other.CommandRunsInserted
	s.Errors += other.Errors
}

type Importer struct {
	Store          *Store
	TranscriptRoot string
	HostID         string
	Adapter        HarnessAdapter
}

type normalizedEvent struct {
	SourceKind  string
	SessionID   string
	EventID     string
	ProjectPath string
	Timestamp   string
	Role        string
	Kind        string
	ToolName    string
	CallID      string
	Text        string
	Name        string
	Summary     string
	GitBranch   string
	FileRefs    []FileRef
	CommandRefs []string
	CommandCWD  string
	DurationMS  *int
}

type NormalizeContext struct {
	SourcePath string
	Root       string
	SessionID  string
	Seq        int
	RawLine    []byte
}

type HarnessAdapter interface {
	Name() string
	Normalize(row map[string]any, ctx NormalizeContext) normalizedEvent
}

type ClaudeAdapter struct{}

func (ClaudeAdapter) Name() string {
	return "claude"
}

func (ClaudeAdapter) Normalize(row map[string]any, ctx NormalizeContext) normalizedEvent {
	return normalizeClaudeEvent(row, ctx.SourcePath, ctx.Root, ctx.SessionID, ctx.Seq, ctx.RawLine)
}

type CodexAdapter struct{}

func (CodexAdapter) Name() string {
	return "codex"
}

func (CodexAdapter) Normalize(row map[string]any, ctx NormalizeContext) normalizedEvent {
	return normalizeCodexEvent(row, ctx.SourcePath, ctx.Root, ctx.SessionID, ctx.Seq, ctx.RawLine)
}

type FileRef struct {
	Path      string
	Operation string
}

type sourceState struct {
	Inode      string
	Size       int64
	MTime      float64
	LastOffset int64
	LastSeq    int
}

type sourceFile struct {
	Path  string
	Inode string
	Size  int64
	MTime float64
}

type importPlan struct {
	Source      sourceFile
	Existing    sourceState
	HasExisting bool
	Reset       bool
	StartOffset int64
	StartSeq    int
	SessionID   string
}

type normalizedLine struct {
	Event     normalizedEvent
	Seq       int
	ByteStart int64
	ByteEnd   int64
	RawLine   string
}

type parseError struct {
	ByteStart int64
	Error     string
}

type sessionRecord struct {
	SourceKind       string
	SessionID        string
	ProjectPath      string
	StartedAt        string
	UpdatedAt        string
	Name             string
	Summary          string
	GitBranch        string
	ThreadSource     string
	ModelProvider    string
	Model            string
	ReasoningEffort  string
	AgentNickname    string
	AgentRole        string
	AgentPath        string
	Preview          string
	FirstUserMessage string
	SandboxPolicy    string
	ApprovalMode     string
	GitSHA           string
	GitOriginURL     string
	Archived         *bool
	ArchivedAt       string
}

type parsedFile struct {
	Plan         importPlan
	Stats        ImportStats
	Lines        []normalizedLine
	Errors       []parseError
	Session      sessionRecord
	ParsedOffset int64
	LastSeq      int
	Parsed       bool
	Err          error
}

type commandRunCandidate struct {
	ID      string
	Command string
}

func NewImporter(store *Store, transcriptRoot string) *Importer {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = net.JoinHostPort("localhost", "0")
	}
	return &Importer{Store: store, TranscriptRoot: transcriptRoot, HostID: host, Adapter: ClaudeAdapter{}}
}

func (i *Importer) ImportAll(ctx context.Context) (ImportStats, error) {
	var paths []string
	if _, err := os.Stat(i.TranscriptRoot); errors.Is(err, os.ErrNotExist) {
		return ImportStats{}, nil
	}
	err := filepath.WalkDir(i.TranscriptRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), ".jsonl") {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return ImportStats{}, err
	}
	sort.Strings(paths)
	return i.ImportPaths(ctx, paths)
}

func (i *Importer) ImportPaths(ctx context.Context, paths []string) (ImportStats, error) {
	return i.ImportPathsWithOptions(ctx, paths, DefaultImportOptions())
}

func (i *Importer) ImportAllWithOptions(ctx context.Context, opts ImportOptions) (ImportStats, error) {
	var paths []string
	if _, err := os.Stat(i.TranscriptRoot); errors.Is(err, os.ErrNotExist) {
		return ImportStats{}, nil
	}
	err := filepath.WalkDir(i.TranscriptRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(path), ".jsonl") {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return ImportStats{}, err
	}
	sort.Strings(paths)
	return i.ImportPathsWithOptions(ctx, paths, opts)
}

func (i *Importer) ImportPathsWithOptions(ctx context.Context, paths []string, opts ImportOptions) (ImportStats, error) {
	opts = opts.normalized()
	if err := i.Store.Migrate(ctx); err != nil {
		return ImportStats{}, err
	}

	files, stats := statImportFiles(paths)
	if len(files) == 0 {
		return stats, nil
	}

	db, err := i.Store.Open(ctx)
	if err != nil {
		return stats, err
	}
	defer db.Close()

	sources, err := loadSourceStates(ctx, db)
	if err != nil {
		return stats, err
	}
	plans, skipped := planImport(files, sources)
	stats.FilesChanged += len(plans)
	if len(plans) == 0 {
		if err := writeSkippedSources(ctx, db, skipped, opts); err != nil {
			return stats, err
		}
		return stats, nil
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := i.parsePlans(ctx, plans, opts)
	writeStats, err := i.writeImportResults(ctx, cancel, db, skipped, results, opts)
	stats.Add(writeStats)
	return stats, err
}

func (i *Importer) ImportPath(ctx context.Context, path string) (ImportStats, error) {
	return i.ImportPathsWithOptions(ctx, []string{path}, ImportOptions{Workers: 1, BatchSize: 1})
}

func statImportFiles(paths []string) ([]sourceFile, ImportStats) {
	stats := ImportStats{}
	files := make([]sourceFile, 0, len(paths))
	for _, path := range paths {
		stats.FilesSeen++
		path = ExpandHome(path)
		stat, err := os.Stat(path)
		if err != nil || !stat.Mode().IsRegular() {
			stats.Errors++
			continue
		}
		files = append(files, sourceFile{
			Path:  path,
			Inode: inodeFor(stat),
			Size:  stat.Size(),
			MTime: float64(stat.ModTime().UnixNano()) / 1e9,
		})
	}
	return files, stats
}

func loadSourceStates(ctx context.Context, db *sql.DB) (map[string]sourceState, error) {
	rows, err := db.QueryContext(ctx, "SELECT path, inode_or_file_id, size, mtime, last_offset, last_seq FROM ingest_sources")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sources := map[string]sourceState{}
	for rows.Next() {
		var path string
		var state sourceState
		if err := rows.Scan(&path, &state.Inode, &state.Size, &state.MTime, &state.LastOffset, &state.LastSeq); err != nil {
			return nil, err
		}
		sources[path] = state
	}
	return sources, rows.Err()
}

func planImport(files []sourceFile, sources map[string]sourceState) ([]importPlan, []sourceFile) {
	plans := make([]importPlan, 0, len(files))
	var skipped []sourceFile
	for _, file := range files {
		source, found := sources[file.Path]
		if found && source.Size == file.Size && source.MTime == file.MTime && source.LastOffset >= file.Size {
			skipped = append(skipped, file)
			continue
		}
		reset := found && (source.Inode != file.Inode || file.Size < source.LastOffset)
		plan := importPlan{
			Source:      file,
			Existing:    source,
			HasExisting: found,
			Reset:       reset,
			StartOffset: source.LastOffset,
			StartSeq:    source.LastSeq,
			SessionID:   sessionIDForPath(file.Path),
		}
		if reset {
			plan.Existing = sourceState{}
			plan.StartOffset = 0
			plan.StartSeq = 0
		}
		plans = append(plans, plan)
	}
	return plans, skipped
}

func (i *Importer) parsePlans(ctx context.Context, plans []importPlan, opts ImportOptions) <-chan parsedFile {
	workers := min(opts.Workers, len(plans))
	workCh := make(chan importPlan)
	resultCh := make(chan parsedFile, workers)

	var wg sync.WaitGroup
	wg.Add(workers)
	for worker := 0; worker < workers; worker++ {
		go func() {
			defer wg.Done()
			for plan := range workCh {
				select {
				case <-ctx.Done():
					return
				default:
				}
				result := i.parsePlan(ctx, plan)
				select {
				case <-ctx.Done():
					return
				case resultCh <- result:
				}
			}
		}()
	}
	go func() {
		defer close(workCh)
		for _, plan := range plans {
			select {
			case <-ctx.Done():
				return
			case workCh <- plan:
			}
		}
	}()
	go func() {
		wg.Wait()
		close(resultCh)
	}()
	return resultCh
}

func (i *Importer) parsePlan(ctx context.Context, plan importPlan) parsedFile {
	result := parsedFile{
		Plan:         plan,
		ParsedOffset: plan.StartOffset,
		LastSeq:      plan.StartSeq,
	}

	file, err := os.Open(plan.Source.Path)
	if err != nil {
		result.Stats.Errors++
		return result
	}
	defer file.Close()

	if _, err := file.Seek(plan.StartOffset, io.SeekStart); err != nil {
		result.Err = err
		return result
	}

	result.Parsed = true
	reader := bufio.NewReader(file)
	byteStart := plan.StartOffset
	seq := plan.StartSeq
	sessionID := plan.SessionID
	for {
		select {
		case <-ctx.Done():
			result.Err = ctx.Err()
			return result
		default:
		}
		lineStart := byteStart
		rawLine, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			result.Err = err
			return result
		}
		if rawLine == "" && errors.Is(err, io.EOF) {
			break
		}

		byteEnd := lineStart + int64(len(rawLine))
		if !strings.HasSuffix(rawLine, "\n") && byteEnd >= plan.Source.Size {
			break
		}

		result.ParsedOffset = byteEnd
		byteStart = byteEnd
		if strings.TrimSpace(rawLine) == "" {
			if errors.Is(err, io.EOF) {
				break
			}
			continue
		}

		var row map[string]any
		if err := json.Unmarshal([]byte(rawLine), &row); err != nil {
			result.Stats.Errors++
			result.Errors = append(result.Errors, parseError{ByteStart: lineStart, Error: err.Error()})
			if errors.Is(err, io.EOF) {
				break
			}
			continue
		}

		seq++
		result.LastSeq = seq
		result.Stats.LinesRead++
		adapter := i.Adapter
		if adapter == nil {
			adapter = ClaudeAdapter{}
		}
		event := adapter.Normalize(row, NormalizeContext{
			SourcePath: plan.Source.Path,
			Root:       i.TranscriptRoot,
			SessionID:  sessionID,
			Seq:        seq,
			RawLine:    []byte(strings.TrimSpace(rawLine)),
		})
		if event.SessionID != "" {
			sessionID = event.SessionID
		}
		result.Session.Add(event)
		result.Lines = append(result.Lines, normalizedLine{
			Event:     event,
			Seq:       seq,
			ByteStart: lineStart,
			ByteEnd:   byteEnd,
			RawLine:   rawLine,
		})

		if errors.Is(err, io.EOF) {
			break
		}
	}

	return result
}

func (s *sessionRecord) Add(event normalizedEvent) {
	if event.SessionID == "" {
		return
	}
	if event.SourceKind != "" {
		s.SourceKind = event.SourceKind
	}
	if s.SessionID == "" {
		s.SessionID = event.SessionID
	}
	if event.ProjectPath != "" {
		s.ProjectPath = event.ProjectPath
	}
	if event.Timestamp != "" {
		if s.StartedAt == "" || event.Timestamp < s.StartedAt {
			s.StartedAt = event.Timestamp
		}
		if s.UpdatedAt == "" || event.Timestamp > s.UpdatedAt {
			s.UpdatedAt = event.Timestamp
		}
	}
	if event.Name != "" {
		s.Name = event.Name
	}
	if event.Summary != "" {
		s.Summary = event.Summary
	}
	if event.GitBranch != "" {
		s.GitBranch = event.GitBranch
	}
}

func writeSkippedSources(ctx context.Context, db *sql.DB, skipped []sourceFile, opts ImportOptions) error {
	if len(skipped) == 0 {
		return nil
	}
	opts = opts.normalized()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	count := 0
	for _, file := range skipped {
		if _, err := tx.ExecContext(ctx, "UPDATE ingest_sources SET last_seen_at = CURRENT_TIMESTAMP WHERE path = ?", file.Path); err != nil {
			return err
		}
		count++
		if count >= opts.BatchSize {
			if err := tx.Commit(); err != nil {
				return err
			}
			tx, err = db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			count = 0
		}
	}
	return tx.Commit()
}

func (i *Importer) writeImportResults(
	ctx context.Context,
	cancel context.CancelFunc,
	db *sql.DB,
	skipped []sourceFile,
	results <-chan parsedFile,
	opts ImportOptions,
) (ImportStats, error) {
	opts = opts.normalized()
	var total ImportStats
	var firstErr error

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		cancel()
		for range results {
		}
		return total, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	fail := func(err error) {
		if firstErr != nil {
			return
		}
		firstErr = err
		cancel()
		if tx != nil {
			_ = tx.Rollback()
			tx = nil
		}
	}

	filesInBatch := 0
	commitBatch := func() bool {
		if firstErr != nil || tx == nil || filesInBatch < opts.BatchSize {
			return firstErr == nil
		}
		if err := tx.Commit(); err != nil {
			fail(err)
			return false
		}
		tx = nil
		var err error
		tx, err = db.BeginTx(ctx, nil)
		if err != nil {
			fail(err)
			return false
		}
		filesInBatch = 0
		return true
	}

	for _, file := range skipped {
		if firstErr != nil {
			break
		}
		if _, err := tx.ExecContext(ctx, "UPDATE ingest_sources SET last_seen_at = CURRENT_TIMESTAMP WHERE path = ?", file.Path); err != nil {
			fail(err)
			break
		}
		filesInBatch++
		commitBatch()
	}

	for result := range results {
		total.Add(result.Stats)
		if result.Err != nil {
			fail(result.Err)
			continue
		}
		if firstErr != nil || !result.Parsed {
			continue
		}
		stats, err := i.writeParsedFile(ctx, tx, result)
		total.Add(stats)
		if err != nil {
			fail(err)
			continue
		}
		filesInBatch++
		commitBatch()
	}

	if firstErr != nil {
		return total, firstErr
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return total, err
		}
		tx = nil
	}
	return total, nil
}

func (i *Importer) writeParsedFile(ctx context.Context, tx *sql.Tx, result parsedFile) (ImportStats, error) {
	var stats ImportStats
	plan := result.Plan
	if plan.Reset {
		if err := resetSource(ctx, tx, plan.Source.Path); err != nil {
			return stats, err
		}
	}
	if result.Session.SessionID != "" {
		if err := ensureSessionRecord(ctx, tx, result.Session, plan.Source.Path, i.HostID); err != nil {
			return stats, err
		}
	}
	for _, parseErr := range result.Errors {
		if _, err := tx.ExecContext(ctx, "INSERT INTO ingest_errors(path, byte_start, error) VALUES (?, ?, ?)", plan.Source.Path, parseErr.ByteStart, parseErr.Error); err != nil {
			return stats, err
		}
	}
	var pendingRuns []commandRunCandidate
	for _, line := range result.Lines {
		inserted, err := insertEvent(ctx, tx, line.Event, plan.Source.Path, line.Seq, line.ByteStart, line.ByteEnd, line.RawLine)
		if err != nil {
			return stats, err
		}
		if !inserted {
			continue
		}
		stats.EventsInserted++
		chunks, err := insertChunks(ctx, tx, line.Event)
		if err != nil {
			return stats, err
		}
		stats.ChunksInserted += chunks
		files, err := insertFileRefs(ctx, tx, line.Event)
		if err != nil {
			return stats, err
		}
		stats.FileRefsInserted += files
		runs, commands, err := insertCommandRefs(ctx, tx, line.Event)
		if err != nil {
			return stats, err
		}
		stats.CommandRefsInserted += commands
		stats.CommandRunsInserted += len(runs)
		pendingRuns = append(pendingRuns, runs...)
		if isToolResultEvent(line.Event) && len(pendingRuns) > 0 {
			if err := attachCommandResult(ctx, tx, pendingRuns, line.Event); err != nil {
				return stats, err
			}
			pendingRuns = nil
		}
	}
	if err := upsertIngestSource(ctx, tx, result); err != nil {
		return stats, err
	}
	if result.Session.SessionID != "" {
		if _, err := tx.ExecContext(
			ctx,
			`UPDATE sessions
			 SET message_count = (SELECT COUNT(*) FROM events WHERE events.session_id = sessions.id)
			 WHERE id = ?`,
			result.Session.SessionID,
		); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

func ensureSessionRecord(ctx context.Context, tx *sql.Tx, session sessionRecord, sourcePath, hostID string) error {
	_, err := tx.ExecContext(
		ctx,
		`INSERT INTO sessions(
		   id, source_kind, project_path, source_path, started_at, updated_at, name,
		   summary, host_id, git_branch, thread_source, model_provider, model,
		   reasoning_effort, agent_nickname, agent_role, agent_path, preview,
		   first_user_message, sandbox_policy, approval_mode, git_sha, git_origin_url,
		   archived, archived_at
		 )
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE(?, 0), ?)
		 ON CONFLICT(id) DO UPDATE SET
		   source_kind = COALESCE(NULLIF(excluded.source_kind, ''), sessions.source_kind),
		   project_path = COALESCE(NULLIF(excluded.project_path, ''), sessions.project_path),
		   source_path = excluded.source_path,
		   started_at = CASE
		     WHEN sessions.started_at IS NULL OR sessions.started_at = '' THEN excluded.started_at
		     WHEN excluded.started_at IS NULL OR excluded.started_at = '' THEN sessions.started_at
		     WHEN excluded.started_at < sessions.started_at THEN excluded.started_at
		     ELSE sessions.started_at
		   END,
		   updated_at = CASE
		     WHEN sessions.updated_at IS NULL OR sessions.updated_at = '' THEN excluded.updated_at
		     WHEN excluded.updated_at IS NULL OR excluded.updated_at = '' THEN sessions.updated_at
		     WHEN excluded.updated_at > sessions.updated_at THEN excluded.updated_at
		     ELSE sessions.updated_at
		   END,
		   name = COALESCE(NULLIF(excluded.name, ''), sessions.name),
		   summary = COALESCE(NULLIF(excluded.summary, ''), sessions.summary),
		   git_branch = COALESCE(NULLIF(excluded.git_branch, ''), sessions.git_branch),
		   thread_source = COALESCE(NULLIF(excluded.thread_source, ''), sessions.thread_source),
		   model_provider = COALESCE(NULLIF(excluded.model_provider, ''), sessions.model_provider),
		   model = COALESCE(NULLIF(excluded.model, ''), sessions.model),
		   reasoning_effort = COALESCE(NULLIF(excluded.reasoning_effort, ''), sessions.reasoning_effort),
		   agent_nickname = COALESCE(NULLIF(excluded.agent_nickname, ''), sessions.agent_nickname),
		   agent_role = COALESCE(NULLIF(excluded.agent_role, ''), sessions.agent_role),
		   agent_path = COALESCE(NULLIF(excluded.agent_path, ''), sessions.agent_path),
		   preview = COALESCE(NULLIF(excluded.preview, ''), sessions.preview),
		   first_user_message = COALESCE(NULLIF(excluded.first_user_message, ''), sessions.first_user_message),
		   sandbox_policy = COALESCE(NULLIF(excluded.sandbox_policy, ''), sessions.sandbox_policy),
		   approval_mode = COALESCE(NULLIF(excluded.approval_mode, ''), sessions.approval_mode),
		   git_sha = COALESCE(NULLIF(excluded.git_sha, ''), sessions.git_sha),
		   git_origin_url = COALESCE(NULLIF(excluded.git_origin_url, ''), sessions.git_origin_url),
		   archived = CASE WHEN ? THEN excluded.archived ELSE sessions.archived END,
		   archived_at = COALESCE(NULLIF(excluded.archived_at, ''), sessions.archived_at)`,
		session.SessionID,
		emptyFallback(session.SourceKind, "claude"),
		nullEmpty(session.ProjectPath),
		sourcePath,
		nullEmpty(session.StartedAt),
		nullEmpty(session.UpdatedAt),
		nullEmpty(session.Name),
		nullEmpty(session.Summary),
		hostID,
		nullEmpty(session.GitBranch),
		nullEmpty(session.ThreadSource),
		nullEmpty(session.ModelProvider),
		nullEmpty(session.Model),
		nullEmpty(session.ReasoningEffort),
		nullEmpty(session.AgentNickname),
		nullEmpty(session.AgentRole),
		nullEmpty(session.AgentPath),
		nullEmpty(session.Preview),
		nullEmpty(session.FirstUserMessage),
		nullEmpty(session.SandboxPolicy),
		nullEmpty(session.ApprovalMode),
		nullEmpty(session.GitSHA),
		nullEmpty(session.GitOriginURL),
		nullBool(session.Archived),
		nullEmpty(session.ArchivedAt),
		session.Archived != nil,
	)
	return err
}

func upsertIngestSource(ctx context.Context, tx *sql.Tx, result parsedFile) error {
	plan := result.Plan
	_, err := tx.ExecContext(
		ctx,
		`INSERT INTO ingest_sources(path, inode_or_file_id, size, mtime, last_offset, last_seq, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		 ON CONFLICT(path) DO UPDATE SET
		   inode_or_file_id = excluded.inode_or_file_id,
		   size = excluded.size,
		   mtime = excluded.mtime,
		   last_offset = excluded.last_offset,
		   last_seq = excluded.last_seq,
		   last_seen_at = CURRENT_TIMESTAMP`,
		plan.Source.Path,
		plan.Source.Inode,
		plan.Source.Size,
		plan.Source.MTime,
		result.ParsedOffset,
		result.LastSeq,
	)
	return err
}

func loadSource(ctx context.Context, tx *sql.Tx, path string) (sourceState, bool, error) {
	var state sourceState
	err := tx.QueryRowContext(ctx, "SELECT inode_or_file_id, size, mtime, last_offset, last_seq FROM ingest_sources WHERE path = ?", path).
		Scan(&state.Inode, &state.Size, &state.MTime, &state.LastOffset, &state.LastSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return sourceState{}, false, nil
	}
	return state, err == nil, err
}

func resetSource(ctx context.Context, tx *sql.Tx, path string) error {
	if _, err := tx.ExecContext(
		ctx,
		`DELETE FROM chunks_fts
		 WHERE rowid IN (
		   SELECT chunks.rowid
		   FROM chunks
		   JOIN events ON events.id = chunks.event_id
		   WHERE events.source_path = ?
		 )`,
		path,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE source_path = ?", path); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM events WHERE source_path = ?", path); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM ingest_sources WHERE path = ?", path)
	return err
}

func normalizeEvent(row map[string]any, sourcePath, root, sessionID string, seq int, rawLine []byte) normalizedEvent {
	return ClaudeAdapter{}.Normalize(row, NormalizeContext{
		SourcePath: sourcePath,
		Root:       root,
		SessionID:  sessionID,
		Seq:        seq,
		RawLine:    rawLine,
	})
}

func normalizeClaudeEvent(row map[string]any, sourcePath, root, sessionID string, seq int, rawLine []byte) normalizedEvent {
	message, _ := row["message"].(map[string]any)
	role := stringValue(message["role"])
	if role == "" {
		role = stringValue(row["type"])
	}
	kind := stringValue(row["type"])
	if kind == "" {
		kind = stringValue(message["type"])
	}

	var pieces []string
	var fileRefs []FileRef
	var commandRefs []string
	var toolNames []string
	collectContent(message["content"], &pieces, &fileRefs, &commandRefs, &toolNames)

	for _, key := range []string{"content", "aiTitle", "lastPrompt"} {
		if value, ok := row[key]; ok {
			addText(&pieces, value)
		}
	}
	if value, ok := row["toolUseResult"]; ok {
		pieces = append(pieces, "tool_result")
		addText(&pieces, value)
	}

	projectPath := stringValue(row["cwd"])
	if projectPath == "" {
		projectPath = projectPathForSource(sourcePath, root)
	}
	rawHash := sha256Bytes(rawLine)
	eventID := "evt_" + sha256Text(fmt.Sprintf("%s:%d:%s", sessionID, seq, rawHash))[:24]

	return normalizedEvent{
		SourceKind:  "claude",
		SessionID:   sessionID,
		EventID:     eventID,
		ProjectPath: projectPath,
		Timestamp:   stringValue(row["timestamp"]),
		Role:        role,
		Kind:        kind,
		ToolName:    strings.Join(uniqueStrings(toolNames), ","),
		Text:        strings.TrimSpace(strings.Join(nonEmpty(pieces), "\n")),
		Name:        firstNonEmpty(stringValue(row["aiTitle"]), stringValue(row["lastPrompt"])),
		Summary:     stringValue(row["summary"]),
		GitBranch:   stringValue(row["gitBranch"]),
		FileRefs:    uniqueFileRefs(fileRefs),
		CommandRefs: uniqueStrings(commandRefs),
	}
}

func normalizeCodexEvent(row map[string]any, sourcePath, root, sessionID string, seq int, rawLine []byte) normalizedEvent {
	payload, _ := row["payload"].(map[string]any)
	topType := stringValue(row["type"])
	payloadType := stringValue(payload["type"])
	kind := firstNonEmpty(payloadType, topType)
	ts := firstNonEmpty(stringValue(row["timestamp"]), stringValue(payload["timestamp"]))
	projectPath := stringValue(payload["cwd"])
	if topType == "session_meta" {
		sessionID = firstNonEmpty(stringValue(payload["id"]), sessionID)
	}

	event := normalizedEvent{
		SourceKind:  "codex",
		SessionID:   sessionID,
		ProjectPath: projectPath,
		Timestamp:   ts,
		Role:        "system",
		Kind:        kind,
		CallID:      stringValue(payload["call_id"]),
		GitBranch:   stringValue(payload["git_branch"]),
	}

	var pieces []string
	var fileRefs []FileRef
	var commandRefs []string
	var toolNames []string

	switch topType {
	case "session_meta":
		event.Kind = "session_meta"
		event.Name = firstNonEmpty(stringValue(payload["title"]), stringValue(payload["first_user_message"]))
		addKeyText(&pieces, "cwd", payload["cwd"])
		addKeyText(&pieces, "thread_source", payload["thread_source"])
		addKeyText(&pieces, "agent", firstNonEmpty(stringValue(payload["agent_nickname"]), stringValue(payload["agent_role"])))
		addKeyText(&pieces, "model_provider", payload["model_provider"])
		if git, ok := payload["git"].(map[string]any); ok {
			event.GitBranch = stringValue(git["branch"])
			addKeyText(&pieces, "git_branch", git["branch"])
			addKeyText(&pieces, "git_commit", git["commit_hash"])
			addKeyText(&pieces, "git_remote", git["repository_url"])
		}
	case "turn_context":
		event.Kind = "turn_context"
		addKeyText(&pieces, "cwd", payload["cwd"])
		addKeyText(&pieces, "model", payload["model"])
		addKeyText(&pieces, "effort", payload["effort"])
		addKeyText(&pieces, "current_date", payload["current_date"])
		addKeyText(&pieces, "timezone", payload["timezone"])
		collectContent(payload["summary"], &pieces, &fileRefs, &commandRefs, &toolNames)
	case "response_item":
		normalizeCodexResponseItem(payload, &event, &pieces, &fileRefs, &commandRefs, &toolNames)
	case "event_msg":
		normalizeCodexEventMsg(payload, &event, &pieces, &fileRefs, &commandRefs, &toolNames)
	default:
		addText(&pieces, payload)
	}

	if event.SessionID == "" {
		event.SessionID = sessionID
	}
	rawHash := sha256Bytes(rawLine)
	event.EventID = "evt_" + sha256Text(fmt.Sprintf("%s:%d:%s", event.SessionID, seq, rawHash))[:24]
	event.ToolName = strings.Join(uniqueStrings(toolNames), ",")
	event.Text = strings.TrimSpace(strings.Join(nonEmpty(pieces), "\n"))
	event.FileRefs = uniqueFileRefs(fileRefs)
	event.CommandRefs = uniqueStrings(commandRefs)
	return event
}

func normalizeCodexResponseItem(payload map[string]any, event *normalizedEvent, pieces *[]string, fileRefs *[]FileRef, commandRefs *[]string, toolNames *[]string) {
	itemType := stringValue(payload["type"])
	event.Kind = itemType
	event.Role = stringValue(payload["role"])
	if event.Role == "" {
		event.Role = "assistant"
	}
	event.CallID = stringValue(payload["call_id"])

	switch itemType {
	case "message":
		collectContent(payload["content"], pieces, fileRefs, commandRefs, toolNames)
	case "function_call", "custom_tool_call":
		name := stringValue(payload["name"])
		if name != "" {
			*toolNames = append(*toolNames, name)
			*pieces = append(*pieces, "tool:"+name)
		}
		arguments := stringValue(payload["arguments"])
		if arguments == "" {
			arguments = stringify(payload["input"])
		}
		addText(pieces, arguments)
		if parsed := parseJSONStringMap(arguments); parsed != nil {
			collectToolInput(parsed, name, pieces, fileRefs, commandRefs)
			if command := strings.TrimSpace(stringValue(parsed["cmd"])); command != "" {
				*commandRefs = append(*commandRefs, command)
			}
			if cwd := firstNonEmpty(stringValue(parsed["workdir"]), stringValue(parsed["cwd"])); cwd != "" {
				event.CommandCWD = cwd
			}
		}
	case "function_call_output":
		*pieces = append(*pieces, "tool_result")
		addText(pieces, payload["output"])
	case "reasoning":
		collectContent(payload["summary"], pieces, fileRefs, commandRefs, toolNames)
	default:
		addText(pieces, payload)
	}
}

func normalizeCodexEventMsg(payload map[string]any, event *normalizedEvent, pieces *[]string, fileRefs *[]FileRef, commandRefs *[]string, toolNames *[]string) {
	eventType := stringValue(payload["type"])
	event.Kind = eventType
	event.CallID = stringValue(payload["call_id"])

	switch eventType {
	case "user_message":
		event.Role = "user"
		addText(pieces, payload["message"])
	case "agent_message":
		event.Role = "assistant"
		addText(pieces, payload["message"])
	case "exec_command_end":
		event.Role = "tool"
		event.ToolName = "exec_command"
		*toolNames = append(*toolNames, "exec_command")
		command := firstNonEmpty(stringValue(payload["command"]), stringValue(payload["cmd"]))
		if command != "" {
			*commandRefs = append(*commandRefs, command)
			*pieces = append(*pieces, command)
		}
		event.CommandCWD = firstNonEmpty(stringValue(payload["cwd"]), stringValue(payload["workdir"]))
		if code, ok := intValue(payload["exit_code"]); ok {
			*pieces = append(*pieces, fmt.Sprintf("exit code %d", code))
		}
		if duration, ok := intValue(payload["duration_ms"]); ok {
			event.DurationMS = &duration
		}
		addText(pieces, payload["stdout"])
		addText(pieces, payload["stderr"])
		addText(pieces, payload["output"])
	case "patch_apply_end":
		event.Role = "tool"
		event.ToolName = "apply_patch"
		*toolNames = append(*toolNames, "apply_patch")
		addText(pieces, payload["stdout"])
		addText(pieces, payload["stderr"])
		if changes, ok := payload["changes"].(map[string]any); ok {
			for path, value := range changes {
				operation := "apply_patch"
				if change, ok := value.(map[string]any); ok {
					operation = firstNonEmpty(stringValue(change["type"]), operation)
				}
				*fileRefs = append(*fileRefs, FileRef{Path: path, Operation: operation})
				*pieces = append(*pieces, path)
			}
		}
	default:
		addText(pieces, payload["message"])
	}
}

func collectContent(value any, pieces *[]string, fileRefs *[]FileRef, commandRefs *[]string, toolNames *[]string) {
	switch typed := value.(type) {
	case nil:
		return
	case string:
		addText(pieces, typed)
	case []any:
		for _, item := range typed {
			collectContent(item, pieces, fileRefs, commandRefs, toolNames)
		}
	case map[string]any:
		blockType := stringValue(typed["type"])
		if blockType != "" {
			*pieces = append(*pieces, blockType)
		}
		switch blockType {
		case "tool_use":
			name := stringValue(typed["name"])
			if name != "" {
				*toolNames = append(*toolNames, name)
				*pieces = append(*pieces, "tool:"+name)
			}
			if input, ok := typed["input"].(map[string]any); ok {
				collectToolInput(input, name, pieces, fileRefs, commandRefs)
			} else {
				addText(pieces, typed["input"])
			}
		case "tool_result":
			addText(pieces, typed["content"])
		default:
			for _, key := range []string{"text", "thinking", "content"} {
				if nested, ok := typed[key]; ok {
					addText(pieces, nested)
				}
			}
		}
	default:
		addText(pieces, typed)
	}
}

func collectToolInput(input map[string]any, toolName string, pieces *[]string, fileRefs *[]FileRef, commandRefs *[]string) {
	if command := strings.TrimSpace(stringValue(input["command"])); command != "" {
		*commandRefs = append(*commandRefs, command)
		*pieces = append(*pieces, command)
	}
	if description := strings.TrimSpace(stringValue(input["description"])); description != "" {
		*pieces = append(*pieces, description)
	}
	for _, path := range collectFilePaths(input) {
		*fileRefs = append(*fileRefs, FileRef{Path: path, Operation: toolName})
		*pieces = append(*pieces, path)
	}
	addText(pieces, input)
}

func collectFilePaths(value any) []string {
	var paths []string
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			lowered := strings.ToLower(key)
			if _, ok := fileKeys[lowered]; ok {
				if path := strings.TrimSpace(stringValue(item)); path != "" {
					paths = append(paths, path)
				}
				continue
			}
			if lowered != "snapshot" && lowered != "content" {
				paths = append(paths, collectFilePaths(item)...)
			}
		}
	case []any:
		for _, item := range typed {
			paths = append(paths, collectFilePaths(item)...)
		}
	}
	return uniqueStrings(paths)
}

func ensureSession(ctx context.Context, tx *sql.Tx, event normalizedEvent, sourcePath, hostID string) error {
	_, err := tx.ExecContext(
		ctx,
		`INSERT INTO sessions(id, source_kind, project_path, source_path, started_at, updated_at, name, summary, host_id, git_branch)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   source_kind = COALESCE(NULLIF(excluded.source_kind, ''), sessions.source_kind),
		   project_path = COALESCE(NULLIF(excluded.project_path, ''), sessions.project_path),
		   source_path = excluded.source_path,
		   started_at = CASE
		     WHEN sessions.started_at IS NULL OR sessions.started_at = '' THEN excluded.started_at
		     WHEN excluded.started_at IS NULL OR excluded.started_at = '' THEN sessions.started_at
		     WHEN excluded.started_at < sessions.started_at THEN excluded.started_at
		     ELSE sessions.started_at
		   END,
		   updated_at = CASE
		     WHEN sessions.updated_at IS NULL OR sessions.updated_at = '' THEN excluded.updated_at
		     WHEN excluded.updated_at IS NULL OR excluded.updated_at = '' THEN sessions.updated_at
		     WHEN excluded.updated_at > sessions.updated_at THEN excluded.updated_at
		     ELSE sessions.updated_at
		   END,
		   name = COALESCE(NULLIF(excluded.name, ''), sessions.name),
		   summary = COALESCE(NULLIF(excluded.summary, ''), sessions.summary),
		   git_branch = COALESCE(NULLIF(excluded.git_branch, ''), sessions.git_branch)`,
		event.SessionID,
		emptyFallback(event.SourceKind, "claude"),
		nullEmpty(event.ProjectPath),
		sourcePath,
		nullEmpty(event.Timestamp),
		nullEmpty(event.Timestamp),
		nullEmpty(event.Name),
		nullEmpty(event.Summary),
		hostID,
		nullEmpty(event.GitBranch),
	)
	return err
}

func insertEvent(ctx context.Context, tx *sql.Tx, event normalizedEvent, sourcePath string, seq int, byteStart, byteEnd int64, rawLine string) (bool, error) {
	res, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO events(
		   id, session_id, source_kind, source_path, seq, byte_start, byte_end, ts, role,
		   kind, tool_name, call_id, text, raw_json_hash, raw_json
		 )
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		event.EventID,
		event.SessionID,
		emptyFallback(event.SourceKind, "claude"),
		sourcePath,
		seq,
		byteStart,
		byteEnd,
		nullEmpty(event.Timestamp),
		nullEmpty(event.Role),
		nullEmpty(event.Kind),
		nullEmpty(event.ToolName),
		nullEmpty(event.CallID),
		event.Text,
		sha256Text(strings.TrimSpace(rawLine)),
		strings.TrimSuffix(rawLine, "\n"),
	)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected == 1, err
}

func insertChunks(ctx context.Context, tx *sql.Tx, event normalizedEvent) (int, error) {
	inserted := 0
	for index, text := range chunkText(event.Text) {
		contentHash := sha256Text(text)
		chunkID := "chk_" + sha256Text(fmt.Sprintf("%s:%d:%s:%s", event.EventID, index, chunkerVersion, contentHash))[:24]
		var rowID int64
		err := tx.QueryRowContext(
			ctx,
			`INSERT OR IGNORE INTO chunks(
			   id, session_id, event_id, chunk_index, kind, text, token_count, content_hash, chunker_version
			 )
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 RETURNING rowid`,
			chunkID,
			event.SessionID,
			event.EventID,
			index,
			firstNonEmpty(event.Kind, "unknown"),
			text,
			estimateTokens(text),
			contentHash,
			chunkerVersion,
		).Scan(&rowID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return inserted, err
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO chunks_fts(rowid, text, session_id, event_id, chunk_id, kind)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			rowID,
			text,
			event.SessionID,
			event.EventID,
			chunkID,
			firstNonEmpty(event.Kind, "unknown"),
		); err != nil {
			return inserted, err
		}
		inserted++
	}
	return inserted, nil
}

func insertFileRefs(ctx context.Context, tx *sql.Tx, event normalizedEvent) (int, error) {
	inserted := 0
	for _, ref := range event.FileRefs {
		refID := "fil_" + sha256Text(event.EventID + ":" + ref.Path + ":" + ref.Operation)[:24]
		res, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO file_refs(id, session_id, event_id, path, operation)
			 VALUES (?, ?, ?, ?, ?)`,
			refID,
			event.SessionID,
			event.EventID,
			ref.Path,
			nullEmpty(ref.Operation),
		)
		if err != nil {
			return inserted, err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return inserted, err
		}
		if affected == 1 {
			inserted++
		}
	}
	return inserted, nil
}

func insertCommandRefs(ctx context.Context, tx *sql.Tx, event normalizedEvent) ([]commandRunCandidate, int, error) {
	inserted := 0
	var runs []commandRunCandidate
	for _, command := range event.CommandRefs {
		refID := "cmd_" + sha256Text(event.EventID + ":" + command)[:24]
		res, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO command_refs(id, session_id, event_id, command)
			 VALUES (?, ?, ?, ?)`,
			refID,
			event.SessionID,
			event.EventID,
			command,
		)
		if err != nil {
			return runs, inserted, err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return runs, inserted, err
		}
		if affected == 1 {
			inserted++
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO command_runs(id, session_id, command_event_id, call_id, command, cwd, duration_ms, status, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 'observed', CURRENT_TIMESTAMP)`,
			refID,
			event.SessionID,
			event.EventID,
			nullEmpty(event.CallID),
			command,
			nullEmpty(event.CommandCWD),
			nullInt(event.DurationMS),
		); err != nil {
			return runs, inserted, err
		}
		runs = append(runs, commandRunCandidate{ID: refID, Command: command})
	}
	return runs, inserted, nil
}

func isToolResultEvent(event normalizedEvent) bool {
	return event.Kind == "tool_result" ||
		event.Kind == "function_call_output" ||
		event.Kind == "exec_command_end" ||
		strings.Contains(strings.ToLower(event.Text), "tool_result")
}

func attachCommandResult(ctx context.Context, tx *sql.Tx, runs []commandRunCandidate, event normalizedEvent) error {
	status, exitCode := classifyCommandResult(event.Text)
	excerpt := truncate(event.Text, 1200)
	for _, run := range runs {
		_, err := tx.ExecContext(
			ctx,
			`UPDATE command_runs
			 SET result_event_id = ?,
			     status = ?,
			     exit_code = ?,
			     result_excerpt = ?,
			     updated_at = CURRENT_TIMESTAMP
			 WHERE id = ? AND result_event_id IS NULL`,
			event.EventID,
			status,
			nullInt(exitCode),
			excerpt,
			run.ID,
		)
		if err != nil {
			return err
		}
	}
	return nil
}

var exitCodePattern = regexp.MustCompile(`(?i)(exit code|exit status|status)\D+([0-9]+)`)
var uuidPattern = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

func classifyCommandResult(text string) (string, *int) {
	lowered := strings.ToLower(text)
	if match := exitCodePattern.FindStringSubmatch(text); len(match) == 3 {
		code, err := strconv.Atoi(match[2])
		if err == nil {
			if code == 0 {
				return "succeeded", &code
			}
			return "failed", &code
		}
	}
	if strings.Contains(lowered, "command failed") || strings.Contains(lowered, "failed with exit") {
		return "failed", nil
	}
	if strings.Contains(lowered, "command completed") || strings.Contains(lowered, "command succeeded") {
		return "succeeded", nil
	}
	return "observed", nil
}

func nullInt(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullBool(value *bool) any {
	if value == nil {
		return 0
	}
	if *value {
		return 1
	}
	return 0
}

func sessionIDForPath(path string) string {
	parent := filepath.Base(filepath.Dir(path))
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if strings.HasPrefix(stem, "rollout-") {
		if match := uuidPattern.FindString(stem); match != "" {
			return match
		}
	}
	if parent == "subagents" {
		return filepath.Base(filepath.Dir(filepath.Dir(path))) + ":" + stem
	}
	return stem
}

func projectPathForSource(sourcePath, root string) string {
	relative, err := filepath.Rel(root, sourcePath)
	if err != nil || strings.HasPrefix(relative, "..") {
		return ""
	}
	parts := strings.Split(relative, string(os.PathSeparator))
	if len(parts) == 0 {
		return ""
	}
	return parts[0]
}

func chunkText(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if len(text) <= maxChunkChars {
		return []string{text}
	}

	var chunks []string
	start := 0
	for start < len(text) {
		end := start + maxChunkChars
		if end > len(text) {
			end = len(text)
		}
		if end < len(text) {
			windowStart := start + maxChunkChars/2
			if newline := strings.LastIndex(text[windowStart:end], "\n"); newline >= 0 {
				end = windowStart + newline
			}
		}
		chunk := strings.TrimSpace(text[start:end])
		if chunk != "" {
			chunks = append(chunks, chunk)
		}
		if end >= len(text) {
			break
		}
		next := end - overlapChars
		if next <= start {
			next = start + 1
		}
		start = next
	}
	return chunks
}

func estimateTokens(text string) int {
	count := len(strings.Fields(text))
	if count < 1 {
		return 1
	}
	return count
}

func addText(pieces *[]string, value any) {
	if text := stringify(value); text != "" {
		*pieces = append(*pieces, text)
	}
}

func addKeyText(pieces *[]string, key string, value any) {
	if text := stringify(value); text != "" {
		*pieces = append(*pieces, key+": "+text)
	}
}

func parseJSONStringMap(value string) map[string]any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(value), &parsed); err != nil {
		return nil
	}
	return parsed
}

func intValue(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case float64:
		return int(typed), true
	case json.Number:
		parsed, err := strconv.Atoi(typed.String())
		return parsed, err == nil
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		return parsed, err == nil
	default:
		return 0, false
	}
}

func stringify(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case bool, float64, int, int64:
		return fmt.Sprint(typed)
	case []any:
		var parts []string
		for _, item := range typed {
			if text := stringify(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		slim := make(map[string]any, len(typed))
		for key, item := range typed {
			if key == "snapshot" {
				continue
			}
			slim[key] = item
		}
		encoded, err := json.Marshal(slim)
		if err != nil {
			return fmt.Sprint(slim)
		}
		return string(encoded)
	default:
		return fmt.Sprint(typed)
	}
}

func stringValue(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}

func nullEmpty(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func nonEmpty(values []string) []string {
	var result []string
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			result = append(result, value)
		}
	}
	return result
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	var result []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func uniqueFileRefs(values []FileRef) []FileRef {
	seen := make(map[FileRef]struct{}, len(values))
	var result []FileRef
	for _, value := range values {
		value.Path = strings.TrimSpace(value.Path)
		value.Operation = strings.TrimSpace(value.Operation)
		if value.Path == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func sha256Text(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func sha256Bytes(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func inodeFor(info os.FileInfo) string {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
	}
	return fmt.Sprintf("%s:%d", info.ModTime().Format("20060102150405.000000000"), info.Size())
}
