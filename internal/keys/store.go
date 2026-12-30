package keys

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const keyPrefix = "7mi_"

// RejectReason identifies why authentication failed without revealing secret material.
type RejectReason string

const (
	RejectNone      RejectReason = ""
	RejectMissing   RejectReason = "missing"
	RejectMalformed RejectReason = "malformed"
	RejectInvalid   RejectReason = "invalid"
	RejectRevoked   RejectReason = "revoked"
	RejectExpired   RejectReason = "expired"
)

// Record stores only hashed credentials and policy metadata — never raw secrets.
type Record struct {
	ID            string     `json:"id"`
	Label         string     `json:"label"`
	Hash          string     `json:"hash"`
	CreatedAt     time.Time  `json:"createdAt"`
	RevokedAt     *time.Time `json:"revokedAt,omitempty"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
	RatePerMin    int        `json:"ratePerMin,omitempty"`
	TokensPerHour int64      `json:"tokensPerHour,omitempty"`
	AllowedModels []string   `json:"allowedModels,omitempty"`
	ToolApproval  string     `json:"toolApproval,omitempty"`
}

// Active reports whether the key is neither revoked nor expired at now.
func (r Record) Active(now time.Time) bool {
	if r.RevokedAt != nil {
		return false
	}
	if r.ExpiresAt != nil && !now.Before(*r.ExpiresAt) {
		return false
	}
	return true
}

// AllowsModel reports whether this key may request modelID.
func (r Record) AllowsModel(modelID string) bool {
	if len(r.AllowedModels) == 0 {
		return true
	}
	return slices.Contains(r.AllowedModels, modelID)
}

// CreateOptions configures a newly issued friend/app API key.
type CreateOptions struct {
	Label         string
	RatePerMin    int
	TokensPerHour int64
	AllowedModels []string
	ToolApproval  string
	ExpiresAt     *time.Time
}

type diskFormat struct {
	Version int      `json:"version"`
	Keys    []Record `json:"keys"`
}

// Store is a thread-safe, file-backed store of hashed API keys.
type Store struct {
	mu      sync.RWMutex
	path    string
	records map[string]Record
}

// Load opens a keys.json file, or initializes an empty in-memory store if it does not exist yet.
func Load(path string) (*Store, error) {
	s := &Store{
		path:    path,
		records: make(map[string]Record),
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("read key store %s: %w", path, err)
	}
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o077 != 0 {
		fmt.Fprintf(os.Stderr, "WARN: %s has loose permissions %04o (recommend: chmod 600 %s)\n", path, info.Mode().Perm(), path)
	}

	var df diskFormat
	if err := json.Unmarshal(data, &df); err != nil {
		return nil, fmt.Errorf("parse key store %s: %w", path, err)
	}
	if df.Version != 1 {
		return nil, fmt.Errorf("unsupported key store version %d (expected 1)", df.Version)
	}
	for _, r := range df.Keys {
		s.records[r.ID] = r
	}
	return s, nil
}

// Create mints a new high-entropy API key, persists only its SHA-256 hash,
// and returns the plaintext token once for display to the operator.
func (s *Store) Create(opts CreateOptions) (Record, string, error) {
	label := strings.TrimSpace(opts.Label)
	if label == "" {
		return Record{}, "", errors.New("key label must not be empty")
	}
	if opts.RatePerMin < 0 {
		return Record{}, "", errors.New("ratePerMin must be >= 0")
	}
	if opts.TokensPerHour < 0 {
		return Record{}, "", errors.New("tokensPerHour must be >= 0")
	}
	if opts.ToolApproval != "" && opts.ToolApproval != "ask" && opts.ToolApproval != "deny" && opts.ToolApproval != "auto" {
		return Record{}, "", fmt.Errorf("invalid toolApproval %q (valid: ask, deny, auto)", opts.ToolApproval)
	}

	idBytes := make([]byte, 4) // 8 hex chars
	if _, err := rand.Read(idBytes); err != nil {
		return Record{}, "", fmt.Errorf("generate key id: %w", err)
	}
	secretBytes := make([]byte, 32) // 256 bits of entropy
	if _, err := rand.Read(secretBytes); err != nil {
		return Record{}, "", fmt.Errorf("generate key secret: %w", err)
	}

	id := hex.EncodeToString(idBytes)
	secret := base64.RawURLEncoding.EncodeToString(secretBytes)
	plaintext := keyPrefix + id + "_" + secret

	rec := Record{
		ID:            id,
		Label:         label,
		Hash:          hashToken(plaintext),
		CreatedAt:     time.Now().UTC(),
		ExpiresAt:     opts.ExpiresAt,
		RatePerMin:    opts.RatePerMin,
		TokensPerHour: opts.TokensPerHour,
		AllowedModels: slices.Clone(opts.AllowedModels),
		ToolApproval:  opts.ToolApproval,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.records[id]; exists {
		return Record{}, "", errors.New("key id collision; please retry")
	}
	s.records[id] = rec
	if err := s.saveLocked(); err != nil {
		delete(s.records, id)
		return Record{}, "", err
	}
	return rec, plaintext, nil
}

// Revoke disables a key immediately by ID.
func (s *Store) Revoke(id string) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.records[id]
	if !ok {
		return Record{}, fmt.Errorf("key %q not found", id)
	}
	if rec.RevokedAt != nil {
		return rec, nil
	}
	now := time.Now().UTC()
	rec.RevokedAt = &now
	s.records[id] = rec
	if err := s.saveLocked(); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// List returns a deterministic snapshot of all key records (sorted by creation time, then ID).
func (s *Store) List() []Record {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]Record, 0, len(s.records))
	for _, r := range s.records {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Record) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// Verify checks a bearer token in constant time and returns (record, keyIDHint, reason).
// keyIDHint is safe to log (never contains the secret).
func (s *Store) Verify(token string, now time.Time) (Record, string, RejectReason) {
	if token == "" {
		return Record{}, "", RejectMissing
	}
	id, ok := extractID(token)
	if !ok {
		return Record{}, "", RejectMalformed
	}

	s.mu.RLock()
	rec, exists := s.records[id]
	s.mu.RUnlock()

	if !exists {
		return Record{}, id, RejectInvalid
	}

	want, err := hex.DecodeString(rec.Hash)
	if err != nil {
		return Record{}, id, RejectInvalid
	}
	gotSum := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(gotSum[:], want) != 1 {
		return Record{}, id, RejectInvalid
	}
	if rec.RevokedAt != nil {
		return rec, id, RejectRevoked
	}
	if rec.ExpiresAt != nil && !now.Before(*rec.ExpiresAt) {
		return rec, id, RejectExpired
	}
	return rec, id, RejectNone
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	records := make([]Record, 0, len(s.records))
	for _, r := range s.records {
		records = append(records, r)
	}
	slices.SortFunc(records, func(a, b Record) int {
		return strings.Compare(a.ID, b.ID)
	})

	data, err := json.MarshalIndent(diskFormat{Version: 1, Keys: records}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode key store: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create key store dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".keys-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp key store: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp key store: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp key store: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp key store: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("commit key store %s: %w", s.path, err)
	}
	cleanup = false
	return nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func extractID(token string) (string, bool) {
	rest, ok := strings.CutPrefix(token, keyPrefix)
	if !ok {
		return "", false
	}
	id, secret, ok := strings.Cut(rest, "_")
	if !ok || len(id) != 8 || len(secret) < 16 {
		return "", false
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", false
	}
	return id, true
}
