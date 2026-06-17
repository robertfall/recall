package recall

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	syncEnvelopeAlgorithm               = "recall-aes256gcm-envelope-v1"
	legacyReclaudeSyncEnvelopeAlgorithm = "reclaude-aes256gcm-envelope-v1"
	legacySyncEnvelopeAlgorithm         = "claude-recall-aes256gcm-envelope-v1"
)

type syncEncryptedEnvelope struct {
	Algorithm string `json:"alg"`
	Nonce     string `json:"nonce"`
	Data      string `json:"data"`
	CEKNonce  string `json:"cek_nonce"`
	CEK       string `json:"cek"`
}

func DefaultSyncKeyPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "sync.key"
	}
	return filepath.Join(home, ".local", "share", appName, "sync.key")
}

func GenerateSyncKey() ([]byte, string, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, "", err
	}
	return key, EncodeSyncKey(key), nil
}

func EncodeSyncKey(key []byte) string {
	return base64.StdEncoding.EncodeToString(key)
}

func DecodeSyncKey(encoded string) ([]byte, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return nil, fmt.Errorf("sync key is empty")
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		key, err = base64.RawURLEncoding.DecodeString(encoded)
	}
	if err != nil {
		return nil, fmt.Errorf("sync key is not valid base64: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("sync key must decode to 32 bytes, got %d", len(key))
	}
	return key, nil
}

func LoadOrCreateSyncKey(path string) ([]byte, string, error) {
	path = ExpandHome(path)
	if path == "" {
		path = DefaultSyncKeyPath()
	}
	if raw, err := os.ReadFile(path); err == nil {
		key, err := DecodeSyncKey(string(raw))
		if err != nil {
			return nil, "", err
		}
		return key, EncodeSyncKey(key), nil
	} else if !os.IsNotExist(err) {
		return nil, "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, "", err
	}
	key, encoded, err := GenerateSyncKey()
	if err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(path, []byte(encoded+"\n"), 0o600); err != nil {
		return nil, "", err
	}
	return key, encoded, nil
}

func encryptSyncPayload(plaintext []byte, masterKey []byte, record SyncRecord) (string, error) {
	if len(masterKey) != 32 {
		return "", fmt.Errorf("sync key must be 32 bytes")
	}
	cek := make([]byte, 32)
	if _, err := rand.Read(cek); err != nil {
		return "", err
	}
	payloadNonce := make([]byte, 12)
	if _, err := rand.Read(payloadNonce); err != nil {
		return "", err
	}
	wrapNonce := make([]byte, 12)
	if _, err := rand.Read(wrapNonce); err != nil {
		return "", err
	}
	payloadAEAD, err := aesGCM(cek)
	if err != nil {
		return "", err
	}
	wrapAEAD, err := aesGCM(masterKey)
	if err != nil {
		return "", err
	}
	aad := syncRecordAAD(record)
	ciphertext := payloadAEAD.Seal(nil, payloadNonce, plaintext, aad)
	wrappedCEK := wrapAEAD.Seal(nil, wrapNonce, cek, aad)
	envelope := syncEncryptedEnvelope{
		Algorithm: syncEnvelopeAlgorithm,
		Nonce:     base64.RawURLEncoding.EncodeToString(payloadNonce),
		Data:      base64.RawURLEncoding.EncodeToString(ciphertext),
		CEKNonce:  base64.RawURLEncoding.EncodeToString(wrapNonce),
		CEK:       base64.RawURLEncoding.EncodeToString(wrappedCEK),
	}
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func decryptSyncPayload(record SyncRecord, masterKey []byte) ([]byte, error) {
	if len(masterKey) != 32 {
		return nil, fmt.Errorf("sync key must be 32 bytes")
	}
	var envelope syncEncryptedEnvelope
	if err := json.Unmarshal([]byte(record.PayloadJSON), &envelope); err != nil {
		return nil, err
	}
	if envelope.Algorithm != syncEnvelopeAlgorithm &&
		envelope.Algorithm != legacyReclaudeSyncEnvelopeAlgorithm &&
		envelope.Algorithm != legacySyncEnvelopeAlgorithm {
		return nil, fmt.Errorf("unsupported sync payload algorithm %q", envelope.Algorithm)
	}
	payloadNonce, err := base64.RawURLEncoding.DecodeString(envelope.Nonce)
	if err != nil {
		return nil, fmt.Errorf("invalid payload nonce: %w", err)
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(envelope.Data)
	if err != nil {
		return nil, fmt.Errorf("invalid payload ciphertext: %w", err)
	}
	wrapNonce, err := base64.RawURLEncoding.DecodeString(envelope.CEKNonce)
	if err != nil {
		return nil, fmt.Errorf("invalid wrapped key nonce: %w", err)
	}
	wrappedCEK, err := base64.RawURLEncoding.DecodeString(envelope.CEK)
	if err != nil {
		return nil, fmt.Errorf("invalid wrapped key: %w", err)
	}
	wrapAEAD, err := aesGCM(masterKey)
	if err != nil {
		return nil, err
	}
	aad := syncRecordAAD(record)
	cek, err := wrapAEAD.Open(nil, wrapNonce, wrappedCEK, aad)
	if err != nil {
		return nil, fmt.Errorf("could not unwrap sync record key: %w", err)
	}
	payloadAEAD, err := aesGCM(cek)
	if err != nil {
		return nil, err
	}
	plaintext, err := payloadAEAD.Open(nil, payloadNonce, ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("could not decrypt sync record payload: %w", err)
	}
	return plaintext, nil
}

func syncRecordAAD(record SyncRecord) []byte {
	return []byte(strings.Join([]string{
		record.ID,
		record.DeviceID,
		record.Tag,
		strconv.FormatInt(record.Idx, 10),
		record.Version,
		record.PayloadType,
	}, "\x00"))
}

func aesGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
