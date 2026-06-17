package recall

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncClientServerRoundTrip(t *testing.T) {
	ctx := context.Background()
	key := testSyncKey(t)
	source := newFixture(t)
	if _, err := NewImporter(source.store, source.root).ImportAll(ctx); err != nil {
		t.Fatal(err)
	}

	serverStore := NewStore(filepath.Join(t.TempDir(), "server.sqlite3"))
	handler := NewSyncServer(serverStore, "secret").Handler()

	pushStats, err := newHandlerSyncClient(source.store, handler, "secret", key).Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pushStats.Built.RecordsCreated == 0 {
		t.Fatal("expected source sync to build records")
	}
	if pushStats.Uploaded == 0 {
		t.Fatal("expected source sync to upload records")
	}
	assertServerPayloadsEncrypted(t, ctx, serverStore)

	targetStore := NewStore(filepath.Join(t.TempDir(), "target.sqlite3"))
	pullStats, err := newHandlerSyncClient(targetStore, handler, "secret", key).Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pullStats.Downloaded == 0 || pullStats.Applied == 0 {
		t.Fatalf("expected target sync to download and apply records, got %#v", pullStats)
	}

	results, err := NewSearchEngine(targetStore).Search(ctx, "payment timeout", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 {
		t.Fatal("expected pulled data to be searchable")
	}
	if results[0].SessionID != "session-1" {
		t.Fatalf("expected session-1 result, got %s", results[0].SessionID)
	}

	commands, err := NewSearchEngine(targetStore).SearchCommands(ctx, "bundle exec rspec", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(commands) == 0 || !strings.Contains(commands[0].Command, "bundle exec rspec") {
		t.Fatalf("expected pulled command refs, got %#v", commands)
	}

	secondPull, err := newHandlerSyncClient(targetStore, handler, "secret", key).Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if secondPull.Uploaded != 0 || secondPull.Built.RecordsCreated != 0 {
		t.Fatalf("expected pulled records not to echo back, got %#v", secondPull)
	}

	wrongKey := testSyncKey(t)
	_, err = newHandlerSyncClient(NewStore(filepath.Join(t.TempDir(), "wrong-key.sqlite3")), handler, "secret", wrongKey).Sync(ctx)
	if err == nil || !strings.Contains(err.Error(), "sync key cannot decrypt remote records") {
		t.Fatalf("expected wrong-key sync failure, got %v", err)
	}
}

func TestSyncServerRejectsDivergentRecordAtSameIndex(t *testing.T) {
	ctx := context.Background()
	key := testSyncKey(t)
	source := newFixture(t)
	if _, err := NewImporter(source.store, source.root).ImportAll(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := source.store.BuildLocalSyncRecords(ctx, key); err != nil {
		t.Fatal(err)
	}
	status, err := source.store.LocalSyncStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Streams) != 1 {
		t.Fatalf("expected one local stream, got %#v", status.Streams)
	}
	records, err := source.store.LocalSyncRecordsAfter(ctx, status.Streams[0].DeviceID, status.Streams[0].Tag, -1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("expected one local record, got %d", len(records))
	}

	serverStore := NewStore(filepath.Join(t.TempDir(), "server.sqlite3"))
	handler := NewSyncServer(serverStore, "secret").Handler()

	client := newHandlerSyncClient(source.store, handler, "secret", key)
	if err := client.postRecords(ctx, records); err != nil {
		t.Fatal(err)
	}

	divergent := records[0]
	divergent.PayloadJSON = `{"different":true}`
	divergent.PayloadHash = sha256Text(divergent.PayloadJSON)
	divergent.RecordHash = syncRecordHash(divergent)
	divergent.ID = divergent.ID + "_other"

	err = client.postRecords(ctx, []SyncRecord{divergent})
	if err == nil {
		t.Fatal("expected divergent same-index record to be rejected")
	}
	if !strings.Contains(err.Error(), http.StatusText(http.StatusConflict)) && !strings.Contains(err.Error(), "409") {
		t.Fatalf("expected conflict response, got %v", err)
	}
}

func TestSyncClientRejectsNonLoopbackHTTPByDefault(t *testing.T) {
	client := NewSyncClient(NewStore(":memory:"), "http://example.com", "secret")
	if err := client.validateTransport(); err == nil {
		t.Fatal("expected non-loopback http endpoint to be rejected")
	}
	client.AllowInsecureHTTP = true
	if err := client.validateTransport(); err != nil {
		t.Fatalf("expected explicit insecure opt-in to pass, got %v", err)
	}
	loopback := NewSyncClient(NewStore(":memory:"), "http://127.0.0.1:8765", "secret")
	if err := loopback.validateTransport(); err != nil {
		t.Fatalf("expected loopback http endpoint to pass, got %v", err)
	}
}

func newHandlerSyncClient(store *Store, handler http.Handler, token string, key []byte) *SyncClient {
	client := NewSyncClient(store, "http://recall.test", token)
	client.SyncKey = key
	client.AllowInsecureHTTP = true
	client.HTTPClient = &http.Client{Transport: handlerRoundTripper{handler: handler}}
	return client
}

func testSyncKey(t *testing.T) []byte {
	t.Helper()
	key, _, err := GenerateSyncKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func assertServerPayloadsEncrypted(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	db, err := store.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var leaks int
	if err := db.QueryRowContext(
		ctx,
		`SELECT COUNT(*)
		 FROM sync_server_records
		 WHERE payload_json LIKE '%sync_smoke%'
		    OR payload_json LIKE '%payment timeout%'
		    OR payload_json LIKE '%bundle exec%'`,
	).Scan(&leaks); err != nil {
		t.Fatal(err)
	}
	if leaks != 0 {
		t.Fatalf("server payloads leaked plaintext markers in %d rows", leaks)
	}
}

type handlerRoundTripper struct {
	handler http.Handler
}

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	clone := req.Clone(req.Context())
	clone.RequestURI = ""
	rt.handler.ServeHTTP(recorder, clone)
	return recorder.Result(), nil
}
