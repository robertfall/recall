package recall

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	syncTagTranscript    = "transcript"
	syncVersion          = "v1"
	syncSessionPayloadV1 = "session.v1"
	syncEventPayloadV1   = "event.v1"
	defaultSyncPageSize  = 100
)

type SyncRecord struct {
	ID          string `json:"id"`
	DeviceID    string `json:"device_id"`
	Tag         string `json:"tag"`
	Idx         int64  `json:"idx"`
	Timestamp   string `json:"timestamp"`
	Version     string `json:"version"`
	PayloadType string `json:"payload_type"`
	PayloadJSON string `json:"payload_json"`
	PayloadHash string `json:"payload_hash"`
	PrevHash    string `json:"prev_hash"`
	RecordHash  string `json:"record_hash"`
}

type SyncStreamStatus struct {
	DeviceID string `json:"device_id"`
	Tag      string `json:"tag"`
	MaxIdx   int64  `json:"max_idx"`
	Count    int64  `json:"count"`
	TailHash string `json:"tail_hash"`
}

type SyncStatus struct {
	Streams []SyncStreamStatus `json:"streams"`
}

type SyncBuildStats struct {
	RecordsCreated  int
	SessionsCreated int
	EventsCreated   int
	DeviceID        string
}

type SyncStats struct {
	Built      SyncBuildStats
	Uploaded   int
	Downloaded int
	Applied    int
}

type SyncClient struct {
	Store             *Store
	Endpoint          string
	Token             string
	SyncKey           []byte
	SyncKeyPath       string
	AllowInsecureHTTP bool
	PageSize          int
	HTTPClient        *http.Client
}

type SyncServer struct {
	Store *Store
	Token string
}

type syncSessionPayload struct {
	ID               string `json:"id"`
	SourceKind       string `json:"source_kind,omitempty"`
	ProjectPath      string `json:"project_path,omitempty"`
	SourcePath       string `json:"source_path"`
	StartedAt        string `json:"started_at,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
	Name             string `json:"name,omitempty"`
	Summary          string `json:"summary,omitempty"`
	HostID           string `json:"host_id,omitempty"`
	GitBranch        string `json:"git_branch,omitempty"`
	ThreadSource     string `json:"thread_source,omitempty"`
	ModelProvider    string `json:"model_provider,omitempty"`
	Model            string `json:"model,omitempty"`
	ReasoningEffort  string `json:"reasoning_effort,omitempty"`
	AgentNickname    string `json:"agent_nickname,omitempty"`
	AgentRole        string `json:"agent_role,omitempty"`
	Preview          string `json:"preview,omitempty"`
	FirstUserMessage string `json:"first_user_message,omitempty"`
	SandboxPolicy    string `json:"sandbox_policy,omitempty"`
	ApprovalMode     string `json:"approval_mode,omitempty"`
	GitSHA           string `json:"git_sha,omitempty"`
	GitOriginURL     string `json:"git_origin_url,omitempty"`
	Archived         bool   `json:"archived,omitempty"`
	ArchivedAt       string `json:"archived_at,omitempty"`
	MessageCount     int    `json:"message_count"`
}

type syncEventPayload struct {
	ID          string    `json:"id"`
	SessionID   string    `json:"session_id"`
	SourceKind  string    `json:"source_kind,omitempty"`
	SourcePath  string    `json:"source_path"`
	Seq         int       `json:"seq"`
	ByteStart   int64     `json:"byte_start"`
	ByteEnd     int64     `json:"byte_end"`
	Timestamp   string    `json:"timestamp,omitempty"`
	Role        string    `json:"role,omitempty"`
	Kind        string    `json:"kind,omitempty"`
	ToolName    string    `json:"tool_name,omitempty"`
	CallID      string    `json:"call_id,omitempty"`
	Text        string    `json:"text"`
	RawJSONHash string    `json:"raw_json_hash,omitempty"`
	FileRefs    []FileRef `json:"file_refs,omitempty"`
	CommandRefs []string  `json:"command_refs,omitempty"`
	ProjectPath string    `json:"project_path,omitempty"`
}

func NewSyncClient(store *Store, endpoint, token string) *SyncClient {
	return &SyncClient{
		Store:       store,
		Endpoint:    strings.TrimRight(endpoint, "/"),
		Token:       token,
		SyncKeyPath: DefaultSyncKeyPath(),
		PageSize:    defaultSyncPageSize,
		HTTPClient:  &http.Client{Timeout: 30 * time.Second},
	}
}

func NewSyncServer(store *Store, token string) *SyncServer {
	return &SyncServer{Store: store, Token: token}
}

func (s *SyncServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/api/v0/record", s.handleRecords)
	mux.HandleFunc("/api/v0/record/next", s.handleNextRecords)
	return mux
}

func (s *SyncServer) handleRecords(w http.ResponseWriter, r *http.Request) {
	accountID, ok := s.accountID(w, r)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		status, err := s.serverStatus(r.Context(), accountID)
		writeJSONResponse(w, status, err)
	case http.MethodPost:
		defer r.Body.Close()
		var records []SyncRecord
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&records); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		inserted, err := s.storeServerRecords(r.Context(), accountID, records)
		if err != nil {
			var conflict syncConflictError
			if errors.As(err, &conflict) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSONResponse(w, map[string]int{"inserted": inserted}, nil)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *SyncServer) handleNextRecords(w http.ResponseWriter, r *http.Request) {
	accountID, ok := s.accountID(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	query := r.URL.Query()
	deviceID := strings.TrimSpace(query.Get("device"))
	tag := strings.TrimSpace(query.Get("tag"))
	if deviceID == "" || tag == "" {
		http.Error(w, "device and tag are required", http.StatusBadRequest)
		return
	}
	after, err := parseInt64Default(query.Get("after"), -1)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	limit, err := parseIntDefault(query.Get("limit"), defaultSyncPageSize)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	records, err := s.serverNextRecords(r.Context(), accountID, deviceID, tag, after, limit)
	writeJSONResponse(w, records, err)
}

func (s *SyncServer) accountID(w http.ResponseWriter, r *http.Request) (string, bool) {
	token := authToken(r)
	if s.Token != "" && token != s.Token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return "", false
	}
	if token == "" {
		token = "local"
	}
	return sha256Text(token), true
}

func (c *SyncClient) Sync(ctx context.Context) (SyncStats, error) {
	if c.PageSize <= 0 {
		c.PageSize = defaultSyncPageSize
	}
	if err := c.validateTransport(); err != nil {
		return SyncStats{}, err
	}
	if err := c.Store.Migrate(ctx); err != nil {
		return SyncStats{}, err
	}
	key, err := c.syncKey()
	if err != nil {
		return SyncStats{}, err
	}
	stats := SyncStats{}
	built, err := c.Store.BuildLocalSyncRecords(ctx, key)
	if err != nil {
		return stats, err
	}
	stats.Built = built

	local, err := c.Store.LocalSyncStatus(ctx)
	if err != nil {
		return stats, err
	}
	remote, err := c.remoteStatus(ctx)
	if err != nil {
		return stats, err
	}
	if err := c.checkRemoteKey(ctx, key, remote); err != nil {
		return stats, err
	}

	localMap := streamStatusMap(local)
	remoteMap := streamStatusMap(remote)

	for streamKey, localStream := range localMap {
		remoteStream, exists := remoteMap[streamKey]
		if exists && remoteStream.MaxIdx == localStream.MaxIdx && remoteStream.TailHash != localStream.TailHash {
			return stats, fmt.Errorf("remote tail hash mismatch for %s/%s", localStream.DeviceID, localStream.Tag)
		}
		after := int64(-1)
		if exists {
			after = remoteStream.MaxIdx
		}
		for after < localStream.MaxIdx {
			page, err := c.Store.LocalSyncRecordsAfter(ctx, localStream.DeviceID, localStream.Tag, after, c.PageSize)
			if err != nil {
				return stats, err
			}
			if len(page) == 0 {
				break
			}
			if err := c.postRecords(ctx, page); err != nil {
				return stats, err
			}
			stats.Uploaded += len(page)
			after = page[len(page)-1].Idx
		}
	}

	for streamKey, remoteStream := range remoteMap {
		localStream, exists := localMap[streamKey]
		if exists && localStream.MaxIdx == remoteStream.MaxIdx && localStream.TailHash != remoteStream.TailHash {
			return stats, fmt.Errorf("local tail hash mismatch for %s/%s", remoteStream.DeviceID, remoteStream.Tag)
		}
		after := int64(-1)
		if exists {
			after = localStream.MaxIdx
		}
		for after < remoteStream.MaxIdx {
			page, err := c.remoteNext(ctx, remoteStream.DeviceID, remoteStream.Tag, after, c.PageSize)
			if err != nil {
				return stats, err
			}
			if len(page) == 0 {
				break
			}
			applied, err := c.Store.StoreRemoteSyncRecords(ctx, page, key)
			if err != nil {
				return stats, err
			}
			stats.Downloaded += len(page)
			stats.Applied += applied
			after = page[len(page)-1].Idx
		}
	}

	return stats, nil
}

func (c *SyncClient) syncKey() ([]byte, error) {
	if len(c.SyncKey) > 0 {
		if len(c.SyncKey) != 32 {
			return nil, fmt.Errorf("sync key must be 32 bytes")
		}
		return c.SyncKey, nil
	}
	key, _, err := LoadOrCreateSyncKey(c.SyncKeyPath)
	return key, err
}

func (c *SyncClient) validateTransport() error {
	parsed, err := url.Parse(c.Endpoint)
	if err != nil {
		return err
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
		return nil
	case "http":
		if c.AllowInsecureHTTP || isLoopbackHost(parsed.Hostname()) {
			return nil
		}
		return fmt.Errorf("refusing insecure sync endpoint %q; use https or --allow-insecure-http for development", c.Endpoint)
	default:
		return fmt.Errorf("unsupported sync endpoint scheme %q", parsed.Scheme)
	}
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(strings.Trim(host, "[]")) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

func (c *SyncClient) checkRemoteKey(ctx context.Context, key []byte, status SyncStatus) error {
	for _, stream := range status.Streams {
		records, err := c.remoteNext(ctx, stream.DeviceID, stream.Tag, -1, 1)
		if err != nil {
			return err
		}
		if len(records) == 0 {
			continue
		}
		if _, err := decryptSyncPayload(records[0], key); err != nil {
			return fmt.Errorf("sync key cannot decrypt remote records: %w", err)
		}
		return nil
	}
	return nil
}

func (s *Store) BuildLocalSyncRecords(ctx context.Context, key []byte) (SyncBuildStats, error) {
	if err := s.Migrate(ctx); err != nil {
		return SyncBuildStats{}, err
	}
	db, err := s.Open(ctx)
	if err != nil {
		return SyncBuildStats{}, err
	}
	defer db.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return SyncBuildStats{}, err
	}
	defer tx.Rollback()

	deviceID, err := ensureDeviceID(ctx, tx)
	if err != nil {
		return SyncBuildStats{}, err
	}
	stats := SyncBuildStats{DeviceID: deviceID}

	sessions, err := pendingSyncSessions(ctx, tx)
	if err != nil {
		return stats, err
	}
	for _, payload := range sessions {
		record, err := buildSyncRecord(ctx, tx, deviceID, syncSessionPayloadV1, payload.ID, payload, key)
		if err != nil {
			return stats, err
		}
		if err := insertLocalSyncRecord(ctx, tx, record, syncSessionPayloadV1, payload.ID, true); err != nil {
			return stats, err
		}
		stats.RecordsCreated++
		stats.SessionsCreated++
	}

	events, err := pendingSyncEvents(ctx, tx)
	if err != nil {
		return stats, err
	}
	for _, payload := range events {
		record, err := buildSyncRecord(ctx, tx, deviceID, syncEventPayloadV1, payload.ID, payload, key)
		if err != nil {
			return stats, err
		}
		if err := insertLocalSyncRecord(ctx, tx, record, syncEventPayloadV1, payload.ID, true); err != nil {
			return stats, err
		}
		stats.RecordsCreated++
		stats.EventsCreated++
	}

	if err := tx.Commit(); err != nil {
		return stats, err
	}
	return stats, nil
}

func (s *Store) LocalSyncStatus(ctx context.Context) (SyncStatus, error) {
	if err := s.Migrate(ctx); err != nil {
		return SyncStatus{}, err
	}
	db, err := s.Open(ctx)
	if err != nil {
		return SyncStatus{}, err
	}
	defer db.Close()

	rows, err := db.QueryContext(
		ctx,
		`SELECT sr.device_id, sr.tag, sr.idx, stream.count, sr.record_hash
		 FROM sync_records sr
		 JOIN (
		   SELECT device_id, tag, MAX(idx) AS max_idx, COUNT(*) AS count
		   FROM sync_records
		   GROUP BY device_id, tag
		 ) stream ON stream.device_id = sr.device_id
		  AND stream.tag = sr.tag
		  AND stream.max_idx = sr.idx
		 ORDER BY sr.device_id, sr.tag`,
	)
	if err != nil {
		return SyncStatus{}, err
	}
	defer rows.Close()
	var status SyncStatus
	for rows.Next() {
		var stream SyncStreamStatus
		if err := rows.Scan(&stream.DeviceID, &stream.Tag, &stream.MaxIdx, &stream.Count, &stream.TailHash); err != nil {
			return status, err
		}
		status.Streams = append(status.Streams, stream)
	}
	return status, rows.Err()
}

func (s *Store) LocalSyncRecordsAfter(ctx context.Context, deviceID, tag string, after int64, limit int) ([]SyncRecord, error) {
	if limit <= 0 {
		limit = defaultSyncPageSize
	}
	if err := s.Migrate(ctx); err != nil {
		return nil, err
	}
	db, err := s.Open(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	return loadLocalSyncRecordsAfter(ctx, db, deviceID, tag, after, limit)
}

func (s *Store) StoreRemoteSyncRecords(ctx context.Context, records []SyncRecord, key []byte) (int, error) {
	if len(records) == 0 {
		return 0, nil
	}
	if err := s.Migrate(ctx); err != nil {
		return 0, err
	}
	db, err := s.Open(ctx)
	if err != nil {
		return 0, err
	}
	defer db.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	applied := 0
	for _, record := range records {
		if err := validateSyncRecord(record); err != nil {
			return applied, err
		}
		inserted, err := insertDownloadedSyncRecord(ctx, tx, record)
		if err != nil {
			return applied, err
		}
		if !inserted {
			continue
		}
		if err := applySyncRecord(ctx, tx, record, key); err != nil {
			return applied, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE sync_records SET applied_at = CURRENT_TIMESTAMP WHERE id = ?", record.ID); err != nil {
			return applied, err
		}
		applied++
	}
	if err := tx.Commit(); err != nil {
		return applied, err
	}
	if err := backfillCommandRuns(ctx, db); err != nil {
		return applied, err
	}
	return applied, nil
}

func pendingSyncSessions(ctx context.Context, tx *sql.Tx) ([]syncSessionPayload, error) {
	rows, err := tx.QueryContext(
		ctx,
		`SELECT s.id, s.source_kind, s.project_path, s.source_path, s.started_at, s.updated_at, s.name,
		        s.summary, s.host_id, s.git_branch, s.thread_source, s.model_provider, s.model,
		        s.reasoning_effort, s.agent_nickname, s.agent_role, s.preview, s.first_user_message,
		        s.sandbox_policy, s.approval_mode, s.git_sha, s.git_origin_url, s.archived,
		        s.archived_at, s.message_count
		 FROM sessions s
		 LEFT JOIN sync_record_entities e
		   ON e.payload_type = ? AND e.entity_id = s.id
		 WHERE e.entity_id IS NULL
		 ORDER BY COALESCE(s.updated_at, s.started_at, ''), s.id`,
		syncSessionPayloadV1,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var payloads []syncSessionPayload
	for rows.Next() {
		var payload syncSessionPayload
		var projectPath, startedAt, updatedAt, name, summary, hostID, gitBranch sql.NullString
		var threadSource, modelProvider, model, reasoningEffort, agentNickname, agentRole sql.NullString
		var preview, firstUserMessage, sandboxPolicy, approvalMode, gitSHA, gitOriginURL, archivedAt sql.NullString
		if err := rows.Scan(
			&payload.ID,
			&payload.SourceKind,
			&projectPath,
			&payload.SourcePath,
			&startedAt,
			&updatedAt,
			&name,
			&summary,
			&hostID,
			&gitBranch,
			&threadSource,
			&modelProvider,
			&model,
			&reasoningEffort,
			&agentNickname,
			&agentRole,
			&preview,
			&firstUserMessage,
			&sandboxPolicy,
			&approvalMode,
			&gitSHA,
			&gitOriginURL,
			&payload.Archived,
			&archivedAt,
			&payload.MessageCount,
		); err != nil {
			return nil, err
		}
		payload.ProjectPath = nullStringValue(projectPath)
		payload.StartedAt = nullStringValue(startedAt)
		payload.UpdatedAt = nullStringValue(updatedAt)
		payload.Name = nullStringValue(name)
		payload.Summary = nullStringValue(summary)
		payload.HostID = nullStringValue(hostID)
		payload.GitBranch = nullStringValue(gitBranch)
		payload.ThreadSource = nullStringValue(threadSource)
		payload.ModelProvider = nullStringValue(modelProvider)
		payload.Model = nullStringValue(model)
		payload.ReasoningEffort = nullStringValue(reasoningEffort)
		payload.AgentNickname = nullStringValue(agentNickname)
		payload.AgentRole = nullStringValue(agentRole)
		payload.Preview = nullStringValue(preview)
		payload.FirstUserMessage = nullStringValue(firstUserMessage)
		payload.SandboxPolicy = nullStringValue(sandboxPolicy)
		payload.ApprovalMode = nullStringValue(approvalMode)
		payload.GitSHA = nullStringValue(gitSHA)
		payload.GitOriginURL = nullStringValue(gitOriginURL)
		payload.ArchivedAt = nullStringValue(archivedAt)
		payloads = append(payloads, payload)
	}
	return payloads, rows.Err()
}

func pendingSyncEvents(ctx context.Context, tx *sql.Tx) ([]syncEventPayload, error) {
	rows, err := tx.QueryContext(
		ctx,
		`SELECT e.id, e.session_id, e.source_kind, e.source_path, e.seq, e.byte_start, e.byte_end, e.ts,
		        e.role, e.kind, e.tool_name, e.call_id, e.text, e.raw_json_hash, s.project_path
		 FROM events e
		 JOIN sessions s ON s.id = e.session_id
		 LEFT JOIN sync_record_entities se
		   ON se.payload_type = ? AND se.entity_id = e.id
		 WHERE se.entity_id IS NULL
		 ORDER BY e.session_id, e.seq`,
		syncEventPayloadV1,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var payloads []syncEventPayload
	for rows.Next() {
		var payload syncEventPayload
		var ts, role, kind, toolName, callID, rawHash, projectPath sql.NullString
		if err := rows.Scan(
			&payload.ID,
			&payload.SessionID,
			&payload.SourceKind,
			&payload.SourcePath,
			&payload.Seq,
			&payload.ByteStart,
			&payload.ByteEnd,
			&ts,
			&role,
			&kind,
			&toolName,
			&callID,
			&payload.Text,
			&rawHash,
			&projectPath,
		); err != nil {
			return nil, err
		}
		payload.Timestamp = nullStringValue(ts)
		payload.Role = nullStringValue(role)
		payload.Kind = nullStringValue(kind)
		payload.ToolName = nullStringValue(toolName)
		payload.CallID = nullStringValue(callID)
		payload.RawJSONHash = nullStringValue(rawHash)
		payload.ProjectPath = nullStringValue(projectPath)
		files, err := loadEventFilesTx(ctx, tx, payload.ID)
		if err != nil {
			return nil, err
		}
		commands, err := loadEventCommandsTx(ctx, tx, payload.ID)
		if err != nil {
			return nil, err
		}
		payload.FileRefs = files
		payload.CommandRefs = commands
		payloads = append(payloads, payload)
	}
	return payloads, rows.Err()
}

func buildSyncRecord(ctx context.Context, tx *sql.Tx, deviceID, payloadType, entityID string, payload any, key []byte) (SyncRecord, error) {
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return SyncRecord{}, err
	}
	idx, prevHash, err := nextSyncStreamPosition(ctx, tx, deviceID, syncTagTranscript)
	if err != nil {
		return SyncRecord{}, err
	}
	record := SyncRecord{
		DeviceID:    deviceID,
		Tag:         syncTagTranscript,
		Idx:         idx,
		Timestamp:   time.Now().UTC().Format(time.RFC3339Nano),
		Version:     syncVersion,
		PayloadType: payloadType,
		PrevHash:    prevHash,
	}
	record.ID = "rec_" + sha256Text(deviceID + "\x00" + payloadType + "\x00" + entityID + "\x00" + sha256Bytes(payloadBytes))[:24]
	encryptedPayload, err := encryptSyncPayload(payloadBytes, key, record)
	if err != nil {
		return SyncRecord{}, err
	}
	record.PayloadJSON = encryptedPayload
	record.PayloadHash = sha256Text(encryptedPayload)
	record.RecordHash = syncRecordHash(record)
	return record, nil
}

func insertLocalSyncRecord(ctx context.Context, tx *sql.Tx, record SyncRecord, payloadType, entityID string, applied bool) error {
	if err := validateSyncRecord(record); err != nil {
		return err
	}
	appliedAt := any(nil)
	if applied {
		appliedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO sync_records(
		   id, device_id, tag, idx, timestamp, version, payload_type, payload_json,
		   payload_hash, prev_hash, record_hash, applied_at
		 )
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.ID,
		record.DeviceID,
		record.Tag,
		record.Idx,
		record.Timestamp,
		record.Version,
		record.PayloadType,
		record.PayloadJSON,
		record.PayloadHash,
		record.PrevHash,
		record.RecordHash,
		appliedAt,
	); err != nil {
		return err
	}
	_, err := tx.ExecContext(
		ctx,
		`INSERT INTO sync_record_entities(payload_type, entity_id, record_id)
		 VALUES (?, ?, ?)
		 ON CONFLICT(payload_type, entity_id) DO NOTHING`,
		payloadType,
		entityID,
		record.ID,
	)
	return err
}

func insertDownloadedSyncRecord(ctx context.Context, tx *sql.Tx, record SyncRecord) (bool, error) {
	var existingHash string
	err := tx.QueryRowContext(
		ctx,
		"SELECT record_hash FROM sync_records WHERE device_id = ? AND tag = ? AND idx = ?",
		record.DeviceID,
		record.Tag,
		record.Idx,
	).Scan(&existingHash)
	if err == nil {
		if existingHash == record.RecordHash {
			return false, nil
		}
		if _, insertErr := tx.ExecContext(
			ctx,
			`INSERT INTO sync_conflicts(device_id, tag, idx, existing_record_hash, incoming_record_hash)
			 VALUES (?, ?, ?, ?, ?)`,
			record.DeviceID,
			record.Tag,
			record.Idx,
			existingHash,
			record.RecordHash,
		); insertErr != nil {
			return false, insertErr
		}
		return false, syncConflictError{DeviceID: record.DeviceID, Tag: record.Tag, Idx: record.Idx}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	res, err := tx.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO sync_records(
		   id, device_id, tag, idx, timestamp, version, payload_type, payload_json,
		   payload_hash, prev_hash, record_hash
		 )
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.ID,
		record.DeviceID,
		record.Tag,
		record.Idx,
		record.Timestamp,
		record.Version,
		record.PayloadType,
		record.PayloadJSON,
		record.PayloadHash,
		record.PrevHash,
		record.RecordHash,
	)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected == 1, err
}

func applySyncRecord(ctx context.Context, tx *sql.Tx, record SyncRecord, key []byte) error {
	switch record.PayloadType {
	case syncSessionPayloadV1:
		plaintext, err := decryptSyncPayload(record, key)
		if err != nil {
			return err
		}
		var payload syncSessionPayload
		if err := json.Unmarshal(plaintext, &payload); err != nil {
			return err
		}
		if err := ensureSessionRecord(ctx, tx, sessionRecord{
			SourceKind:       payload.SourceKind,
			SessionID:        payload.ID,
			ProjectPath:      payload.ProjectPath,
			StartedAt:        payload.StartedAt,
			UpdatedAt:        payload.UpdatedAt,
			Name:             payload.Name,
			Summary:          payload.Summary,
			GitBranch:        payload.GitBranch,
			ThreadSource:     payload.ThreadSource,
			ModelProvider:    payload.ModelProvider,
			Model:            payload.Model,
			ReasoningEffort:  payload.ReasoningEffort,
			AgentNickname:    payload.AgentNickname,
			AgentRole:        payload.AgentRole,
			Preview:          payload.Preview,
			FirstUserMessage: payload.FirstUserMessage,
			SandboxPolicy:    payload.SandboxPolicy,
			ApprovalMode:     payload.ApprovalMode,
			GitSHA:           payload.GitSHA,
			GitOriginURL:     payload.GitOriginURL,
			Archived:         &payload.Archived,
			ArchivedAt:       payload.ArchivedAt,
		}, payload.SourcePath, firstNonEmpty(payload.HostID, record.DeviceID)); err != nil {
			return err
		}
		return markSyncEntity(ctx, tx, syncSessionPayloadV1, payload.ID, record.ID)
	case syncEventPayloadV1:
		plaintext, err := decryptSyncPayload(record, key)
		if err != nil {
			return err
		}
		var payload syncEventPayload
		if err := json.Unmarshal(plaintext, &payload); err != nil {
			return err
		}
		if payload.SessionID == "" || payload.ID == "" {
			return fmt.Errorf("event payload missing id or session_id")
		}
		if err := ensureSession(ctx, tx, normalizedEvent{
			SourceKind:  payload.SourceKind,
			SessionID:   payload.SessionID,
			EventID:     payload.ID,
			ProjectPath: payload.ProjectPath,
			Timestamp:   payload.Timestamp,
			Role:        payload.Role,
			Kind:        payload.Kind,
			ToolName:    payload.ToolName,
			CallID:      payload.CallID,
			Text:        payload.Text,
			FileRefs:    payload.FileRefs,
			CommandRefs: payload.CommandRefs,
		}, payload.SourcePath, record.DeviceID); err != nil {
			return err
		}
		event := normalizedEvent{
			SourceKind:  payload.SourceKind,
			SessionID:   payload.SessionID,
			EventID:     payload.ID,
			ProjectPath: payload.ProjectPath,
			Timestamp:   payload.Timestamp,
			Role:        payload.Role,
			Kind:        payload.Kind,
			ToolName:    payload.ToolName,
			CallID:      payload.CallID,
			Text:        payload.Text,
			FileRefs:    payload.FileRefs,
			CommandRefs: payload.CommandRefs,
		}
		rawLine := payload.PayloadLine()
		inserted, err := insertEvent(ctx, tx, event, payload.SourcePath, payload.Seq, payload.ByteStart, payload.ByteEnd, rawLine)
		if err != nil {
			return err
		}
		if inserted {
			if _, err := insertChunks(ctx, tx, event); err != nil {
				return err
			}
			if _, err := insertFileRefs(ctx, tx, event); err != nil {
				return err
			}
			if _, _, err := insertCommandRefs(ctx, tx, event); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(
			ctx,
			`UPDATE sessions
			 SET message_count = (SELECT COUNT(*) FROM events WHERE events.session_id = sessions.id)
			 WHERE id = ?`,
			payload.SessionID,
		)
		if err != nil {
			return err
		}
		return markSyncEntity(ctx, tx, syncEventPayloadV1, payload.ID, record.ID)
	default:
		return fmt.Errorf("unsupported sync payload type %q", record.PayloadType)
	}
}

func markSyncEntity(ctx context.Context, tx *sql.Tx, payloadType, entityID, recordID string) error {
	_, err := tx.ExecContext(
		ctx,
		`INSERT INTO sync_record_entities(payload_type, entity_id, record_id)
		 VALUES (?, ?, ?)
		 ON CONFLICT(payload_type, entity_id) DO NOTHING`,
		payloadType,
		entityID,
		recordID,
	)
	return err
}

func (p syncEventPayload) PayloadLine() string {
	encoded, err := json.Marshal(p)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func ensureDeviceID(ctx context.Context, tx *sql.Tx) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, "SELECT value FROM sync_meta WHERE key = 'device_id'").Scan(&id)
	if err == nil && strings.TrimSpace(id) != "" {
		return id, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id = "dev_" + randomHex(16)
	_, err = tx.ExecContext(
		ctx,
		`INSERT INTO sync_meta(key, value, updated_at)
		 VALUES ('device_id', ?, CURRENT_TIMESTAMP)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP`,
		id,
	)
	return id, err
}

func nextSyncStreamPosition(ctx context.Context, tx *sql.Tx, deviceID, tag string) (int64, string, error) {
	var idx sql.NullInt64
	var prevHash sql.NullString
	err := tx.QueryRowContext(
		ctx,
		`SELECT idx, record_hash
		 FROM sync_records
		 WHERE device_id = ? AND tag = ?
		 ORDER BY idx DESC
		 LIMIT 1`,
		deviceID,
		tag,
	).Scan(&idx, &prevHash)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	return idx.Int64 + 1, nullStringValue(prevHash), nil
}

func loadLocalSyncRecordsAfter(ctx context.Context, db *sql.DB, deviceID, tag string, after int64, limit int) ([]SyncRecord, error) {
	rows, err := db.QueryContext(
		ctx,
		`SELECT id, device_id, tag, idx, timestamp, version, payload_type, payload_json,
		        payload_hash, prev_hash, record_hash
		 FROM sync_records
		 WHERE device_id = ? AND tag = ? AND idx > ?
		 ORDER BY idx ASC
		 LIMIT ?`,
		deviceID,
		tag,
		after,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSyncRecords(rows)
}

func scanSyncRecords(rows *sql.Rows) ([]SyncRecord, error) {
	var records []SyncRecord
	for rows.Next() {
		var record SyncRecord
		if err := rows.Scan(
			&record.ID,
			&record.DeviceID,
			&record.Tag,
			&record.Idx,
			&record.Timestamp,
			&record.Version,
			&record.PayloadType,
			&record.PayloadJSON,
			&record.PayloadHash,
			&record.PrevHash,
			&record.RecordHash,
		); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

func (s *SyncServer) serverStatus(ctx context.Context, accountID string) (SyncStatus, error) {
	if err := s.Store.Migrate(ctx); err != nil {
		return SyncStatus{}, err
	}
	db, err := s.Store.Open(ctx)
	if err != nil {
		return SyncStatus{}, err
	}
	defer db.Close()
	rows, err := db.QueryContext(
		ctx,
		`SELECT sr.device_id, sr.tag, sr.idx, stream.count, sr.record_hash
		 FROM sync_server_records sr
		 JOIN (
		   SELECT device_id, tag, MAX(idx) AS max_idx, COUNT(*) AS count
		   FROM sync_server_records
		   WHERE account_id = ?
		   GROUP BY device_id, tag
		 ) stream ON stream.device_id = sr.device_id
		  AND stream.tag = sr.tag
		  AND stream.max_idx = sr.idx
		 WHERE sr.account_id = ?
		 ORDER BY sr.device_id, sr.tag`,
		accountID,
		accountID,
	)
	if err != nil {
		return SyncStatus{}, err
	}
	defer rows.Close()
	var status SyncStatus
	for rows.Next() {
		var stream SyncStreamStatus
		if err := rows.Scan(&stream.DeviceID, &stream.Tag, &stream.MaxIdx, &stream.Count, &stream.TailHash); err != nil {
			return status, err
		}
		status.Streams = append(status.Streams, stream)
	}
	return status, rows.Err()
}

func (s *SyncServer) serverNextRecords(ctx context.Context, accountID, deviceID, tag string, after int64, limit int) ([]SyncRecord, error) {
	if limit <= 0 {
		limit = defaultSyncPageSize
	}
	if err := s.Store.Migrate(ctx); err != nil {
		return nil, err
	}
	db, err := s.Store.Open(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(
		ctx,
		`SELECT client_id, device_id, tag, idx, timestamp, version, payload_type, payload_json,
		        payload_hash, prev_hash, record_hash
		 FROM sync_server_records
		 WHERE account_id = ? AND device_id = ? AND tag = ? AND idx > ?
		 ORDER BY idx ASC
		 LIMIT ?`,
		accountID,
		deviceID,
		tag,
		after,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSyncRecords(rows)
}

func (s *SyncServer) storeServerRecords(ctx context.Context, accountID string, records []SyncRecord) (int, error) {
	if err := s.Store.Migrate(ctx); err != nil {
		return 0, err
	}
	db, err := s.Store.Open(ctx)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	inserted := 0
	for _, record := range records {
		if err := validateSyncRecord(record); err != nil {
			return inserted, err
		}
		var existingHash string
		err := tx.QueryRowContext(
			ctx,
			`SELECT record_hash FROM sync_server_records
			 WHERE account_id = ? AND device_id = ? AND tag = ? AND idx = ?`,
			accountID,
			record.DeviceID,
			record.Tag,
			record.Idx,
		).Scan(&existingHash)
		if err == nil {
			if existingHash == record.RecordHash {
				continue
			}
			return inserted, syncConflictError{DeviceID: record.DeviceID, Tag: record.Tag, Idx: record.Idx}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return inserted, err
		}
		res, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO sync_server_records(
			   id, account_id, client_id, device_id, tag, idx, timestamp, version,
			   payload_type, payload_json, payload_hash, prev_hash, record_hash
			 )
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			"srv_"+randomHex(16),
			accountID,
			record.ID,
			record.DeviceID,
			record.Tag,
			record.Idx,
			record.Timestamp,
			record.Version,
			record.PayloadType,
			record.PayloadJSON,
			record.PayloadHash,
			record.PrevHash,
			record.RecordHash,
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
	if err := tx.Commit(); err != nil {
		return inserted, err
	}
	return inserted, nil
}

func (c *SyncClient) remoteStatus(ctx context.Context) (SyncStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoint+"/api/v0/record", nil)
	if err != nil {
		return SyncStatus{}, err
	}
	c.addAuth(req)
	var status SyncStatus
	err = c.doJSON(req, &status)
	return status, err
}

func (c *SyncClient) remoteNext(ctx context.Context, deviceID, tag string, after int64, limit int) ([]SyncRecord, error) {
	endpoint, err := url.Parse(c.Endpoint + "/api/v0/record/next")
	if err != nil {
		return nil, err
	}
	query := endpoint.Query()
	query.Set("device", deviceID)
	query.Set("tag", tag)
	query.Set("after", strconv.FormatInt(after, 10))
	query.Set("limit", strconv.Itoa(limit))
	endpoint.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	c.addAuth(req)
	var records []SyncRecord
	err = c.doJSON(req, &records)
	return records, err
}

func (c *SyncClient) postRecords(ctx context.Context, records []SyncRecord) error {
	body, err := json.Marshal(records)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint+"/api/v0/record", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c.addAuth(req)
	var response map[string]int
	return c.doJSON(req, &response)
}

func (c *SyncClient) addAuth(req *http.Request) {
	if c.Token != "" {
		req.Header.Set("Authorization", "Token "+c.Token)
	}
}

func (c *SyncClient) doJSON(req *http.Request, out any) error {
	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s %s failed: %s: %s", req.Method, req.URL.String(), resp.Status, strings.TrimSpace(string(raw)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func authToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if auth == "" {
		return ""
	}
	parts := strings.Fields(auth)
	if len(parts) != 2 {
		return ""
	}
	if !strings.EqualFold(parts[0], "Token") && !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return parts[1]
}

func validateSyncRecord(record SyncRecord) error {
	if record.ID == "" || record.DeviceID == "" || record.Tag == "" || record.PayloadType == "" {
		return fmt.Errorf("sync record is missing required metadata")
	}
	if record.PayloadHash != sha256Text(record.PayloadJSON) {
		return fmt.Errorf("payload hash mismatch for record %s", record.ID)
	}
	if record.RecordHash != syncRecordHash(record) {
		return fmt.Errorf("record hash mismatch for record %s", record.ID)
	}
	return nil
}

func syncRecordHash(record SyncRecord) string {
	canonical := strings.Join([]string{
		record.DeviceID,
		record.Tag,
		strconv.FormatInt(record.Idx, 10),
		record.Timestamp,
		record.Version,
		record.PayloadType,
		record.PayloadHash,
		record.PrevHash,
	}, "\x00")
	return sha256Text(canonical)
}

func streamStatusMap(status SyncStatus) map[string]SyncStreamStatus {
	result := make(map[string]SyncStreamStatus, len(status.Streams))
	for _, stream := range status.Streams {
		result[stream.DeviceID+"\x00"+stream.Tag] = stream
	}
	return result
}

type syncConflictError struct {
	DeviceID string
	Tag      string
	Idx      int64
}

func (e syncConflictError) Error() string {
	return fmt.Sprintf("sync conflict for %s/%s idx %d", e.DeviceID, e.Tag, e.Idx)
}

func loadEventFilesTx(ctx context.Context, tx *sql.Tx, eventID string) ([]FileRef, error) {
	rows, err := tx.QueryContext(ctx, "SELECT path, operation FROM file_refs WHERE event_id = ? ORDER BY path", eventID)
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
		ref.Operation = nullStringValue(operation)
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}

func loadEventCommandsTx(ctx context.Context, tx *sql.Tx, eventID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT command FROM command_refs WHERE event_id = ? ORDER BY command", eventID)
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

func nullStringValue(value sql.NullString) string {
	if value.Valid {
		return value.String
	}
	return ""
}

func writeJSONResponse(w http.ResponseWriter, value any, err error) {
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func parseInt64Default(value string, fallback int64) (int64, error) {
	if strings.TrimSpace(value) == "" {
		return fallback, nil
	}
	return strconv.ParseInt(value, 10, 64)
}

func parseIntDefault(value string, fallback int) (int, error) {
	if strings.TrimSpace(value) == "" {
		return fallback, nil
	}
	return strconv.Atoi(value)
}

func randomHex(bytesLen int) string {
	raw := make([]byte, bytesLen)
	if _, err := rand.Read(raw); err != nil {
		sum := sha256.Sum256([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
		return hex.EncodeToString(sum[:])[:bytesLen*2]
	}
	return hex.EncodeToString(raw)
}
