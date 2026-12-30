package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	PolicyAsk  = "ask"
	PolicyDeny = "deny"
	PolicyAuto = "auto"

	StatusPending  = "pending"
	StatusExecuted = "executed"
	StatusDenied   = "denied"
	StatusExpired  = "expired"
	StatusFailed   = "failed"

	ToolWebSearch = "web_search"

	maxPendingPerKey = 32
	maxTotalEntries  = 512
	decidedRetention = 15 * time.Minute
)

var (
	ErrNotFound  = errors.New("approval not found")
	ErrForbidden = errors.New("approval belongs to a different API key")
	ErrExpired   = errors.New("approval expired before confirmation")
	ErrDecided   = errors.New("approval has already been decided")
)

// PendingApproval represents a tool call held until explicit human approval.
// ExactPayload and Destination let the user inspect literally what would leave their machine.
type PendingApproval struct {
	ID           string         `json:"id"`
	KeyID        string         `json:"keyId"`
	ToolName     string         `json:"toolName"`
	Destination  string         `json:"destination"`
	ExactPayload map[string]any `json:"exactPayload"`
	Status       string         `json:"status"`
	CreatedAt    time.Time      `json:"createdAt"`
	ExpiresAt    time.Time      `json:"expiresAt"`
	DecidedAt    *time.Time     `json:"decidedAt,omitempty"`
	Provider     string         `json:"provider,omitempty"`
	References   []Reference    `json:"references,omitempty"`
	Error        string         `json:"error,omitempty"`
}

// Manager holds pending approvals and enforces the "never call without asking" invariant.
type Manager struct {
	search     SearchProvider
	ttl        time.Duration
	maxResults int
	logger     *slog.Logger
	now        func() time.Time

	mu        sync.Mutex
	approvals map[string]*PendingApproval
}

// ManagerOptions configures a tool approval Manager.
type ManagerOptions struct {
	Search     SearchProvider
	TTL        time.Duration
	MaxResults int
	Logger     *slog.Logger
	Now        func() time.Time
}

// NewManager creates a Manager. A nil Search provider is allowed (web_search stays unconfigured).
func NewManager(opts ManagerOptions) *Manager {
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(discardWriter{}, nil))
	}
	return &Manager{
		search:     opts.Search,
		ttl:        ttl,
		maxResults: clampResults(opts.MaxResults),
		logger:     logger,
		now:        nowFn,
		approvals:  make(map[string]*PendingApproval),
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// DestinationFor returns the exact outbound endpoint a tool will send data to.
func (m *Manager) DestinationFor(toolName string) string {
	if toolName == ToolWebSearch && m.search != nil {
		return m.search.Destination()
	}
	return "unconfigured"
}

// Submit queues a proposed tool call without executing any outbound request.
func (m *Manager) Submit(keyID, toolName string, rawArgs map[string]any) PendingApproval {
	now := m.now().UTC()
	idBytes := make([]byte, 16) // 128-bit unguessable approval ID
	if _, err := rand.Read(idBytes); err != nil {
		// Fail closed: never invent predictable IDs on RNG failure.
		m.logger.Error("approval_id_rng_failed", "err", err.Error())
		return PendingApproval{
			KeyID:       keyID,
			ToolName:    toolName,
			Destination: m.DestinationFor(toolName),
			Status:      StatusFailed,
			CreatedAt:   now,
			ExpiresAt:   now,
			Error:       "failed to generate approval id",
		}
	}
	id := "apr_" + hex.EncodeToString(idBytes)

	payload := make(map[string]any, len(rawArgs))
	for k, v := range rawArgs {
		payload[k] = v
	}
	if toolName == ToolWebSearch {
		if _, ok := payload["maxResults"]; !ok {
			payload["maxResults"] = m.maxResults
		}
	}

	ap := &PendingApproval{
		ID:           id,
		KeyID:        keyID,
		ToolName:     toolName,
		Destination:  m.DestinationFor(toolName),
		ExactPayload: payload,
		Status:       StatusPending,
		CreatedAt:    now,
		ExpiresAt:    now.Add(m.ttl),
	}

	m.mu.Lock()
	m.expireAndEvictLocked(now)
	if m.pendingCountLocked(keyID) >= maxPendingPerKey || len(m.approvals) >= maxTotalEntries {
		m.mu.Unlock()
		m.logger.Warn("tool_approval_cap_reached", "keyId", keyID, "toolName", toolName)
		ap.Status = StatusFailed
		ap.Error = "too many pending tool approvals"
		return cloneApproval(ap)
	}
	m.approvals[id] = ap
	snapshot := cloneApproval(ap)
	m.mu.Unlock()

	// Privacy invariant: never log query text or raw arguments.
	m.logger.Info("tool_approval_requested",
		"approvalId", id,
		"keyId", keyID,
		"toolName", toolName,
		"destination", ap.Destination,
	)
	return snapshot
}

// List returns approvals visible to ownerKeyID (empty ownerKeyID returns all).
// If pendingOnly is true, only non-expired pending approvals are returned.
func (m *Manager) List(ownerKeyID string, pendingOnly bool) []PendingApproval {
	now := m.now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireAndEvictLocked(now)

	var out []PendingApproval
	for _, ap := range m.approvals {
		if ownerKeyID != "" && ap.KeyID != ownerKeyID {
			continue
		}
		if pendingOnly && ap.Status != StatusPending {
			continue
		}
		out = append(out, cloneApproval(ap))
	}
	slices.SortFunc(out, func(a, b PendingApproval) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// Get returns a single approval if callerKeyID owns it (or callerKeyID == "").
func (m *Manager) Get(id, callerKeyID string) (PendingApproval, error) {
	now := m.now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireAndEvictLocked(now)

	ap, ok := m.approvals[id]
	if !ok {
		return PendingApproval{}, ErrNotFound
	}
	if callerKeyID != "" && ap.KeyID != callerKeyID {
		return PendingApproval{}, ErrNotFound
	}
	return cloneApproval(ap), nil
}

// Approve confirms a pending tool call, executes it once, and attaches structured references.
func (m *Manager) Approve(ctx context.Context, id, callerKeyID string) (PendingApproval, error) {
	start := m.now().UTC()

	m.mu.Lock()
	m.expireAndEvictLocked(start)
	ap, ok := m.approvals[id]
	if !ok {
		m.mu.Unlock()
		return PendingApproval{}, ErrNotFound
	}
	if callerKeyID != "" && ap.KeyID != callerKeyID {
		m.mu.Unlock()
		// Return ErrNotFound (not ErrForbidden) to avoid leaking whether an ID exists for another key.
		return PendingApproval{}, ErrNotFound
	}
	if ap.Status == StatusExpired {
		m.mu.Unlock()
		return cloneApproval(ap), ErrExpired
	}
	if ap.Status != StatusPending {
		m.mu.Unlock()
		return cloneApproval(ap), ErrDecided
	}

	// Claim atomically before releasing the lock so double-approvals can never execute twice.
	ap.DecidedAt = &start
	ap.Status = StatusExecuted
	toolName := ap.ToolName
	keyID := ap.KeyID
	payload := cloneMap(ap.ExactPayload)
	m.mu.Unlock()

	resp, execErr := m.execute(ctx, toolName, payload)

	m.mu.Lock()
	if execErr != nil {
		ap.Status = StatusFailed
		ap.Error = execErr.Error()
	} else {
		ap.Provider = resp.Provider
		ap.Destination = resp.Destination
		ap.References = resp.References
	}
	snapshot := cloneApproval(ap)
	m.mu.Unlock()

	// Privacy invariant: log only decision/counts/timing — never query text or snippets.
	m.logger.Info("tool_approval_decided",
		"approvalId", id,
		"keyId", keyID,
		"toolName", toolName,
		"decision", "approved",
		"status", snapshot.Status,
		"refCount", len(snapshot.References),
		"durationMs", m.now().UTC().Sub(start).Milliseconds(),
	)
	return snapshot, execErr
}

// Deny cancels a pending tool call with zero outbound requests.
func (m *Manager) Deny(id, callerKeyID string) (PendingApproval, error) {
	now := m.now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireAndEvictLocked(now)

	ap, ok := m.approvals[id]
	if !ok {
		return PendingApproval{}, ErrNotFound
	}
	if callerKeyID != "" && ap.KeyID != callerKeyID {
		return PendingApproval{}, ErrNotFound
	}
	if ap.Status == StatusExpired {
		return cloneApproval(ap), ErrExpired
	}
	if ap.Status != StatusPending {
		return cloneApproval(ap), ErrDecided
	}

	ap.Status = StatusDenied
	ap.DecidedAt = &now
	snapshot := cloneApproval(ap)

	m.logger.Info("tool_approval_decided",
		"approvalId", id,
		"keyId", ap.KeyID,
		"toolName", ap.ToolName,
		"decision", "denied",
		"status", StatusDenied,
		"refCount", 0,
	)
	return snapshot, nil
}

func (m *Manager) execute(ctx context.Context, toolName string, payload map[string]any) (SearchResponse, error) {
	if toolName != ToolWebSearch {
		return SearchResponse{}, fmt.Errorf("tool %q has no server-side executor configured", toolName)
	}
	if m.search == nil {
		return SearchResponse{}, errors.New("web_search provider is not configured")
	}

	query, _ := payload["query"].(string)
	maxResults := m.maxResults
	switch v := payload["maxResults"].(type) {
	case float64:
		maxResults = int(v)
	case int:
		maxResults = v
	}

	return m.search.Search(ctx, SearchRequest{
		Query:      query,
		MaxResults: maxResults,
	})
}

func (m *Manager) expireAndEvictLocked(now time.Time) {
	cutoff := now.Add(-decidedRetention)
	for id, ap := range m.approvals {
		if ap.Status == StatusPending && !now.Before(ap.ExpiresAt) {
			ap.Status = StatusExpired
		}
		if ap.Status == StatusExpired && ap.ExpiresAt.Before(cutoff) {
			delete(m.approvals, id)
			continue
		}
		if ap.DecidedAt != nil && ap.DecidedAt.Before(cutoff) {
			delete(m.approvals, id)
		}
	}
}

func (m *Manager) pendingCountLocked(keyID string) int {
	n := 0
	for _, ap := range m.approvals {
		if ap.KeyID == keyID && ap.Status == StatusPending {
			n++
		}
	}
	return n
}

func cloneApproval(ap *PendingApproval) PendingApproval {
	cp := *ap
	cp.ExactPayload = cloneMap(ap.ExactPayload)
	cp.References = slices.Clone(ap.References)
	if ap.DecidedAt != nil {
		t := *ap.DecidedAt
		cp.DecidedAt = &t
	}
	return cp
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// InterceptOpenAIToolCalls inspects a non-streaming OpenAI chat completion JSON payload.
//   - In PolicyAsk: queues each proposed tool call as a pending approval (zero execution!)
//     and attaches "x_7mi_approvals" to the response body so clients can show the exact query.
//   - In PolicyDeny: removes tool_calls and attaches "x_7mi_tools_blocked": true.
//   - In PolicyAuto: leaves the body unchanged.
func InterceptOpenAIToolCalls(body []byte, policy, keyID string, mgr *Manager) ([]byte, int, bool) {
	if policy == PolicyAuto || len(body) == 0 {
		return body, 0, false
	}

	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return body, 0, false
	}
	choices, ok := doc["choices"].([]any)
	if !ok || len(choices) == 0 {
		return body, 0, false
	}

	var queued []PendingApproval
	blocked := false

	for _, rawChoice := range choices {
		choice, ok := rawChoice.(map[string]any)
		if !ok {
			continue
		}
		msg, ok := choice["message"].(map[string]any)
		if !ok {
			continue
		}
		rawCalls, ok := msg["tool_calls"].([]any)
		if !ok || len(rawCalls) == 0 {
			continue
		}

		if policy == PolicyDeny {
			delete(msg, "tool_calls")
			blocked = true
			continue
		}

		// PolicyAsk: never execute — queue pending approval with exact payload.
		// Strip any call that fails to queue (cap reached / RNG error) so raw tool_calls never slip through.
		if mgr == nil {
			continue
		}
		var keptCalls []any
		for _, rc := range rawCalls {
			call, ok := rc.(map[string]any)
			if !ok {
				blocked = true
				continue
			}
			fn, ok := call["function"].(map[string]any)
			if !ok {
				blocked = true
				continue
			}
			name, _ := fn["name"].(string)
			args := map[string]any{}
			if argStr, ok := fn["arguments"].(string); ok && strings.TrimSpace(argStr) != "" {
				if err := json.Unmarshal([]byte(argStr), &args); err != nil {
					args["raw"] = argStr
				}
			}
			ap := mgr.Submit(keyID, name, args)
			if ap.ID != "" && ap.Status == StatusPending {
				queued = append(queued, ap)
				keptCalls = append(keptCalls, rc)
			} else {
				blocked = true
			}
		}
		if len(keptCalls) == 0 {
			delete(msg, "tool_calls")
		} else if len(keptCalls) < len(rawCalls) {
			msg["tool_calls"] = keptCalls
		}
	}

	if blocked || len(queued) > 0 {
		if blocked {
			doc["x_7mi_tools_blocked"] = true
		}
		if len(queued) > 0 {
			doc["x_7mi_approvals"] = queued
		}
		updated, err := json.Marshal(doc)
		if err != nil {
			return body, len(queued), blocked
		}
		return updated, len(queued), blocked
	}
	return body, 0, false
}
