package gate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/jenh/7minuteinference/internal/config"
	"github.com/jenh/7minuteinference/internal/driver"
	"github.com/jenh/7minuteinference/internal/keys"
	"github.com/jenh/7minuteinference/internal/tools"
)

const (
	maxJSONInspectBytes = 4 * 1024 * 1024
	maxUploadBytes      = 32 * 1024 * 1024
	maxLogModelLen      = 128
	maxInvalidBuckets   = 4096
	maxSeenIPsPerKey    = 256
)

// Options configures a Gate HTTP proxy instance.
type Options struct {
	Config       config.Config
	Keys         *keys.Store
	Tools        *tools.Manager
	Orchestrator *Orchestrator // Optional wake-on-request / idle auto-stop coordinator.
	UpstreamKey  string
	IPSalt       string
	Logger       *slog.Logger
	Alerter      *Alerter
	Transport    http.RoundTripper // Optional override for testing.
	Now          func() time.Time
}

// Gate is the privacy-first auth, rate-limit, accounting, and alerting proxy
// sitting in front of llama-swap.
type Gate struct {
	cfg            config.Config
	keys           *keys.Store
	tools          *tools.Manager
	orchestrator   *Orchestrator
	upstreamKey    string
	ipSalt         string
	trustedProxies []netip.Prefix
	logger         *slog.Logger
	alerter        *Alerter
	proxy          *httputil.ReverseProxy
	now            func() time.Time
	lastActivity   atomic.Int64
	inFlight       atomic.Int64
	reqSeq         atomic.Uint64

	mu             sync.Mutex
	invalidBuckets map[string][]time.Time
	rateBuckets    map[string][]time.Time
	tokenBuckets   map[string][]tokenSample
	seenIPs        map[string]map[string]struct{}
}

type ctxKeyType int

const reqMetaKey ctxKeyType = 1

type reqMeta struct {
	keyID         string
	toolPolicy    string
	allowedModels []string
	upstreamURL   *url.URL
}

type tokenSample struct {
	at     time.Time
	tokens int64
}

type routeSpec struct {
	jsonModel      bool
	multipartModel bool
	isModelsList   bool
	isChatOrComp   bool
}

// allowedProxyRoutes restricts proxying strictly to OpenAI-compatible inference endpoints.
// llama-swap's web UI, /logs, /logs/stream, /running, /unload, etc. are never exposed.
var allowedProxyRoutes = map[string]routeSpec{
	http.MethodGet + " /v1/models":                {isModelsList: true},
	http.MethodPost + " /v1/chat/completions":     {jsonModel: true, isChatOrComp: true},
	http.MethodPost + " /v1/completions":          {jsonModel: true, isChatOrComp: true},
	http.MethodPost + " /v1/embeddings":           {jsonModel: true},
	http.MethodPost + " /v1/audio/speech":         {jsonModel: true},
	http.MethodPost + " /v1/audio/transcriptions": {multipartModel: true},
	http.MethodPost + " /v1/audio/translations":   {multipartModel: true},
}

// New constructs a Gate handler targeting http://<cfg.LlamaSwapListen>.
func New(opts Options) (*Gate, error) {
	if opts.Keys == nil {
		return nil, fmt.Errorf("keys store is required")
	}
	target, err := url.Parse("http://" + opts.Config.LlamaSwapListen)
	if err != nil {
		return nil, fmt.Errorf("invalid llamaSwapListen %q: %w", opts.Config.LlamaSwapListen, err)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	alerter := opts.Alerter
	if alerter == nil {
		alerter = NewAlerter(logger, "")
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	salt := opts.IPSalt
	if salt == "" {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return nil, fmt.Errorf("generate IP salt: %w", err)
		}
		salt = hex.EncodeToString(b)
	}

	toolMgr := opts.Tools
	if toolMgr == nil {
		toolMgr = tools.NewManager(tools.ManagerOptions{
			TTL:        time.Duration(opts.Config.Tools.ApprovalTTLSeconds) * time.Second,
			MaxResults: opts.Config.Tools.MaxSearchResults,
			Logger:     logger,
			Now:        nowFn,
		})
	}

	g := &Gate{
		cfg:            opts.Config,
		keys:           opts.Keys,
		tools:          toolMgr,
		orchestrator:   opts.Orchestrator,
		upstreamKey:    opts.UpstreamKey,
		ipSalt:         salt,
		trustedProxies: ParseTrustedProxies(opts.Config.TrustedProxies),
		logger:         logger,
		alerter:        alerter,
		now:            nowFn,
		invalidBuckets: make(map[string][]time.Time),
		rateBuckets:    make(map[string][]time.Time),
		tokenBuckets:   make(map[string][]tokenSample),
		seenIPs:        make(map[string]map[string]struct{}),
	}

	rp := httputil.NewSingleHostReverseProxy(target)
	if opts.Transport != nil {
		rp.Transport = opts.Transport
	}
	origDirector := rp.Director
	rp.Director = func(req *http.Request) {
		origDirector(req)
		if meta, ok := req.Context().Value(reqMetaKey).(reqMeta); ok && meta.upstreamURL != nil {
			req.URL.Scheme = meta.upstreamURL.Scheme
			req.URL.Host = meta.upstreamURL.Host
			req.Host = meta.upstreamURL.Host
		}
		req.Header.Del("Authorization")
		// Force uncompressed responses so JSON allowlist filtering & tool interception cannot fail open on gzip.
		req.Header.Del("Accept-Encoding")
		if g.upstreamKey != "" {
			req.Header.Set("Authorization", "Bearer "+g.upstreamKey)
		}
	}
	rp.ModifyResponse = g.modifyUpstreamResponse
	rp.FlushInterval = -1 // Stream SSE tokens immediately without buffering.
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if g.orchestrator != nil {
			g.orchestrator.InvalidateCache()
		}
		logger.Error("upstream_error",
			"path", r.URL.Path,
			"err", err.Error(),
		)
		writeAPIError(w, http.StatusBadGateway, "upstream_error", "inference backend unavailable")
	}
	g.proxy = rp
	return g, nil
}

// LastActivity returns the timestamp of the most recent authenticated request.
func (g *Gate) LastActivity() time.Time {
	ns := g.lastActivity.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

// InFlight returns the number of proxy requests currently being served upstream.
func (g *Gate) InFlight() int64 {
	return g.inFlight.Load()
}

// ServeHTTP enforces auth, route allowlist, model allowlists, streaming tool safety,
// rate/token limits, privacy-first logging, and proxying.
func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
		return
	}

	start := g.now().UTC()
	reqID := fmt.Sprintf("r-%d", g.reqSeq.Add(1))
	resolvedIP := ResolveClientIP(r, g.trustedProxies)
	clientIP := FormatClientIP(resolvedIP, g.cfg.Logging.IPMode, g.ipSalt)

	// Authenticate bearer token.
	token := extractBearer(r.Header.Get("Authorization"))
	rec, keyIDHint, reason := g.keys.Verify(token, start)
	if reason != keys.RejectNone {
		g.handleAuthReject(w, r, reqID, clientIP, keyIDHint, reason, start)
		return
	}

	// Track per-key IP changes (useful for catching shared/leaked keys).
	if g.cfg.Logging.Alerts.AlertOnNewIP && g.recordAndCheckNewIP(rec.ID, clientIP) {
		g.alerter.Emit(AlertEvent{
			Type:      "new_ip_for_key",
			Severity:  "medium",
			KeyID:     rec.ID,
			Label:     rec.Label,
			ClientIP:  clientIP,
			Detail:    "API key used from a previously unseen client IP",
			Timestamp: start,
		})
	}

	// Check tool approval routes against the allowlist check below; enforce rate limits first!
	isToolApprovalRoute := strings.HasPrefix(r.URL.Path, "/v1/tools/approvals")
	var route routeSpec
	if !isToolApprovalRoute {
		var allowed bool
		route, allowed = allowedProxyRoutes[r.Method+" "+r.URL.Path]
		if !allowed {
			writeAPIError(w, http.StatusNotFound, "not_found", "endpoint not exposed")
			g.logger.Warn("request_rejected",
				"reqId", reqID,
				"keyId", rec.ID,
				"label", rec.Label,
				"clientIp", clientIP,
				"method", r.Method,
				"path", sanitizeLogField(r.URL.Path),
				"reason", "route_not_allowed",
				"status", http.StatusNotFound,
			)
			return
		}
	}

	// Per-minute request rate limit (covers both inference and tool approval endpoints).
	if rec.RatePerMin > 0 && !g.allowRequestRate(rec.ID, rec.RatePerMin, start) {
		w.Header().Set("Retry-After", "60")
		writeAPIError(w, http.StatusTooManyRequests, "rate_limit_exceeded", "per-minute request limit exceeded")
		g.logger.Warn("request_rejected",
			"reqId", reqID,
			"keyId", rec.ID,
			"label", rec.Label,
			"clientIp", clientIP,
			"path", sanitizeLogField(r.URL.Path),
			"reason", "rate_limited",
			"status", http.StatusTooManyRequests,
		)
		return
	}

	if isToolApprovalRoute {
		g.lastActivity.Store(g.now().UnixNano())
		g.handleToolApprovals(w, r, rec)
		return
	}

	// Per-hour token quota check before dispatching upstream.
	tokenLimit := rec.TokensPerHour
	if tokenLimit == 0 {
		tokenLimit = g.cfg.Logging.Alerts.TokensPerHourPerKey
	}
	if tokenLimit > 0 && g.recentTokens(rec.ID, start) >= tokenLimit {
		w.Header().Set("Retry-After", "300")
		writeAPIError(w, http.StatusTooManyRequests, "quota_exceeded", "hourly token limit exceeded")
		g.alerter.Emit(AlertEvent{
			Type:      "token_velocity",
			Severity:  "high",
			KeyID:     rec.ID,
			Label:     rec.Label,
			ClientIP:  clientIP,
			Detail:    fmt.Sprintf("key exceeded %d tokens/hour limit", tokenLimit),
			Timestamp: start,
		})
		g.logger.Warn("request_rejected",
			"reqId", reqID,
			"keyId", rec.ID,
			"label", rec.Label,
			"clientIp", clientIP,
			"path", r.URL.Path,
			"reason", "quota_exceeded",
			"status", http.StatusTooManyRequests,
		)
		return
	}

	toolPolicy := rec.ToolApproval
	if toolPolicy == "" {
		toolPolicy = g.cfg.Tools.ToolApproval
	}
	if toolPolicy == "" {
		toolPolicy = tools.PolicyAsk
	}

	restrictedModels := len(rec.AllowedModels) > 0
	var modelID string
	var bytesIn int64

	switch {
	case route.jsonModel:
		mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mediaType != "application/json" {
			writeAPIError(w, http.StatusUnsupportedMediaType, "invalid_request_error", "Content-Type must be application/json")
			return
		}
		if r.Body == nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "request body required")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxJSONInspectBytes)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeAPIError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request body too large or unreadable")
			return
		}
		bytesIn = int64(len(body))
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = bytesIn

		var rawObj map[string]json.RawMessage
		if err := json.Unmarshal(body, &rawObj); err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON request body")
			return
		}
		if rawModel, ok := rawObj["model"]; ok {
			if err := json.Unmarshal(rawModel, &modelID); err != nil {
				writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "model field must be a string")
				return
			}
		}
		if restrictedModels && (modelID == "" || !rec.AllowsModel(modelID)) {
			writeAPIError(w, http.StatusForbidden, "model_not_allowed", fmt.Sprintf("key is not authorized for model %q", sanitizeLogField(modelID)))
			g.logger.Warn("request_rejected",
				"reqId", reqID,
				"keyId", rec.ID,
				"label", rec.Label,
				"clientIp", clientIP,
				"path", r.URL.Path,
				"model", sanitizeLogField(modelID),
				"reason", "model_forbidden",
				"status", http.StatusForbidden,
			)
			return
		}
		// Finding #3: disallow streaming (or any non-boolean false stream value) when toolApproval is ask or deny.
		if route.isChatOrComp && toolPolicy != tools.PolicyAuto {
			if rawStream, ok := rawObj["stream"]; ok {
				var wantsStream bool
				if err := json.Unmarshal(rawStream, &wantsStream); err != nil || wantsStream {
					writeAPIError(w, http.StatusBadRequest, "streaming_disabled_for_tool_policy",
						"stream must be false or omitted when toolApproval is \"ask\" or \"deny\"; use a key with toolApproval=\"auto\" for streaming")
					g.logger.Warn("request_rejected",
						"reqId", reqID,
						"keyId", rec.ID,
						"label", rec.Label,
						"clientIp", clientIP,
						"path", r.URL.Path,
						"model", sanitizeLogField(modelID),
						"reason", "streaming_blocked_by_tool_policy",
						"status", http.StatusBadRequest,
					)
					return
				}
			}
		}

	case route.multipartModel:
		if r.Body == nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "multipart body required")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
		if restrictedModels {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				writeAPIError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "upload too large or unreadable")
				return
			}
			bytesIn = int64(len(body))
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = bytesIn

			extracted, err := extractMultipartModel(r.Header.Get("Content-Type"), body)
			if err != nil {
				writeAPIError(w, http.StatusBadRequest, "invalid_request_error", "invalid multipart/form-data upload")
				return
			}
			modelID = extracted
			if modelID == "" || !rec.AllowsModel(modelID) {
				writeAPIError(w, http.StatusForbidden, "model_not_allowed", fmt.Sprintf("key is not authorized for model %q", sanitizeLogField(modelID)))
				g.logger.Warn("request_rejected",
					"reqId", reqID,
					"keyId", rec.ID,
					"label", rec.Label,
					"clientIp", clientIP,
					"path", r.URL.Path,
					"model", sanitizeLogField(modelID),
					"reason", "model_forbidden",
					"status", http.StatusForbidden,
				)
				return
			}
		} else if r.ContentLength > 0 {
			bytesIn = r.ContentLength
		}
	}

	var dynamicUpstream *url.URL
	if g.orchestrator != nil {
		targetURL, ready, err := g.orchestrator.EnsureReady(r.Context())
		if err != nil {
			if errors.Is(err, driver.ErrBudgetExceeded) {
				writeAPIError(w, http.StatusTooManyRequests, "budget_exceeded", err.Error())
				return
			}
			g.logger.Error("worker_orchestration_error", "reqId", reqID, "err", err.Error())
			writeAPIError(w, http.StatusBadGateway, "worker_unavailable", "inference worker unavailable")
			return
		}
		if !ready {
			w.Header().Set("Retry-After", "30")
			writeAPIError(w, http.StatusServiceUnavailable, "worker_waking", "inference worker is waking up; retry shortly")
			g.logger.Info("worker_waking_response",
				"reqId", reqID,
				"keyId", rec.ID,
				"label", rec.Label,
				"path", r.URL.Path,
				"status", http.StatusServiceUnavailable,
			)
			return
		}
		dynamicUpstream = targetURL
	}

	g.lastActivity.Store(g.now().UnixNano())

	r = r.WithContext(context.WithValue(r.Context(), reqMetaKey, reqMeta{
		keyID:         rec.ID,
		toolPolicy:    toolPolicy,
		allowedModels: rec.AllowedModels,
		upstreamURL:   dynamicUpstream,
	}))

	cw := &usageCaptureWriter{ResponseWriter: w, status: http.StatusOK}
	g.inFlight.Add(1)
	func() {
		defer g.inFlight.Add(-1)
		g.proxy.ServeHTTP(cw, r)
	}()
	g.lastActivity.Store(g.now().UnixNano())

	promptTok, compTok, totalTok := cw.usage()
	if totalTok > 0 {
		totalUsed := g.addTokens(rec.ID, totalTok, g.now().UTC())
		if tokenLimit > 0 && totalUsed >= tokenLimit {
			g.alerter.Emit(AlertEvent{
				Type:      "token_velocity",
				Severity:  "high",
				KeyID:     rec.ID,
				Label:     rec.Label,
				ClientIP:  clientIP,
				Detail:    fmt.Sprintf("key reached %d/%d tokens in the last hour", totalUsed, tokenLimit),
				Timestamp: g.now().UTC(),
			})
		}
	}

	// Privacy invariant: strictly metadata and counts — never prompt/response/audio content.
	g.logger.Info("request_completed",
		"reqId", reqID,
		"method", r.Method,
		"path", r.URL.Path,
		"model", sanitizeLogField(modelID),
		"keyId", rec.ID,
		"label", rec.Label,
		"clientIp", clientIP,
		"status", cw.status,
		"bytesIn", bytesIn,
		"bytesOut", cw.bytesOut,
		"streamed", cw.isSSE,
		"promptTokens", promptTok,
		"completionTokens", compTok,
		"totalTokens", totalTok,
		"durationMs", g.now().UTC().Sub(start).Milliseconds(),
	)
}

func (g *Gate) handleAuthReject(w http.ResponseWriter, r *http.Request, reqID, clientIP, keyIDHint string, reason keys.RejectReason, now time.Time) {
	writeAPIError(w, http.StatusUnauthorized, "unauthorized", "invalid or missing API key")
	g.logger.Warn("auth_rejected",
		"reqId", reqID,
		"method", r.Method,
		"path", sanitizeLogField(r.URL.Path),
		"clientIp", clientIP,
		"keyId", keyIDHint,
		"reason", string(reason),
		"status", http.StatusUnauthorized,
	)

	if reason == keys.RejectRevoked || reason == keys.RejectExpired {
		g.alerter.Emit(AlertEvent{
			Type:      "key_" + string(reason) + "_attempt",
			Severity:  "medium",
			KeyID:     keyIDHint,
			ClientIP:  clientIP,
			Detail:    fmt.Sprintf("attempt using %s API key", reason),
			Timestamp: now,
		})
	}

	burst := g.cfg.Logging.Alerts.InvalidKeyBurstCount
	winSec := g.cfg.Logging.Alerts.InvalidKeyWindowSeconds
	if burst > 0 && winSec > 0 {
		count := g.recordInvalidAttempt(clientIP, now, time.Duration(winSec)*time.Second)
		if count >= burst {
			g.alerter.Emit(AlertEvent{
				Type:      "invalid_key_burst",
				Severity:  "high",
				KeyID:     keyIDHint,
				ClientIP:  clientIP,
				Detail:    fmt.Sprintf("%d rejected auth attempts within %ds", count, winSec),
				Timestamp: now,
			})
		}
	}
}

func (g *Gate) recordInvalidAttempt(clientIP string, now time.Time, window time.Duration) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	cutoff := now.Add(-window)
	if len(g.invalidBuckets) > maxInvalidBuckets {
		for ip, list := range g.invalidBuckets {
			pruned := pruneTimes(list, cutoff)
			if len(pruned) == 0 {
				delete(g.invalidBuckets, ip)
			} else {
				g.invalidBuckets[ip] = pruned
			}
		}
	}
	kept := pruneTimes(g.invalidBuckets[clientIP], cutoff)
	kept = append(kept, now)
	g.invalidBuckets[clientIP] = kept
	return len(kept)
}

func (g *Gate) allowRequestRate(keyID string, limit int, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	cutoff := now.Add(-time.Minute)
	kept := pruneTimes(g.rateBuckets[keyID], cutoff)
	if len(kept) >= limit {
		g.rateBuckets[keyID] = kept
		return false
	}
	kept = append(kept, now)
	g.rateBuckets[keyID] = kept
	return true
}

func (g *Gate) recentTokens(keyID string, now time.Time) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pruneTokensLocked(keyID, now)
}

func (g *Gate) addTokens(keyID string, tokens int64, now time.Time) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := g.pruneTokensLocked(keyID, now)
	g.tokenBuckets[keyID] = append(g.tokenBuckets[keyID], tokenSample{at: now, tokens: tokens})
	return total + tokens
}

func (g *Gate) pruneTokensLocked(keyID string, now time.Time) int64 {
	cutoff := now.Add(-time.Hour)
	prev := g.tokenBuckets[keyID]
	kept := prev[:0]
	var total int64
	for _, s := range prev {
		if s.at.After(cutoff) {
			kept = append(kept, s)
			total += s.tokens
		}
	}
	if len(kept) == 0 {
		delete(g.tokenBuckets, keyID)
	} else {
		g.tokenBuckets[keyID] = kept
	}
	return total
}

func (g *Gate) recordAndCheckNewIP(keyID, clientIP string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	set, exists := g.seenIPs[keyID]
	if !exists {
		g.seenIPs[keyID] = map[string]struct{}{clientIP: {}}
		return false // First IP seen for this key is baseline, not an anomaly.
	}
	if _, seen := set[clientIP]; seen {
		return false
	}
	if len(set) >= maxSeenIPsPerKey {
		// Prevent unbounded per-key growth during distributed token leaks.
		return true
	}
	set[clientIP] = struct{}{}
	return true
}

func pruneTimes(list []time.Time, cutoff time.Time) []time.Time {
	kept := list[:0]
	for _, ts := range list {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	return kept
}

func extractMultipartModel(contentType string, body []byte) (string, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", err
	}
	boundary, ok := params["boundary"]
	if !ok || boundary == "" {
		return "", errors.New("missing multipart boundary")
	}
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	var model string
	found := false
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return model, nil
		}
		if err != nil {
			return "", err
		}
		if part.FormName() == "model" {
			if found {
				_ = part.Close()
				return "", errors.New("duplicate model form field")
			}
			val, err := io.ReadAll(io.LimitReader(part, 1024))
			_ = part.Close()
			if err != nil {
				return "", err
			}
			model = strings.TrimSpace(string(val))
			found = true
			continue
		}
		_ = part.Close()
	}
}

func sanitizeLogField(s string) string {
	var b strings.Builder
	b.Grow(min(len(s), maxLogModelLen))
	count := 0
	for _, r := range s {
		if count >= maxLogModelLen {
			b.WriteString("...")
			break
		}
		if unicode.IsControl(r) {
			b.WriteRune('?')
		} else {
			b.WriteRune(r)
		}
		count++
	}
	return b.String()
}

// usageCaptureWriter intercepts status, byte count, and optional numeric "usage" fields
// without ever logging response text or breaking SSE streaming.
type usageCaptureWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	bytesOut    int64
	isJSON      bool
	isSSE       bool
	buf         bytes.Buffer
	sseTail     []byte
}

func (w *usageCaptureWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
		ct := strings.ToLower(w.Header().Get("Content-Type"))
		w.isJSON = strings.Contains(ct, "application/json")
		w.isSSE = strings.Contains(ct, "text/event-stream")
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *usageCaptureWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytesOut += int64(n)
	if w.isJSON && w.buf.Len() < maxJSONInspectBytes {
		remaining := maxJSONInspectBytes - w.buf.Len()
		if n > remaining {
			_, _ = w.buf.Write(p[:remaining])
		} else {
			_, _ = w.buf.Write(p[:n])
		}
	} else if w.isSSE {
		const keep = 4096
		w.sseTail = append(w.sseTail, p[:n]...)
		if len(w.sseTail) > keep {
			w.sseTail = w.sseTail[len(w.sseTail)-keep:]
		}
	}
	return n, err
}

func (w *usageCaptureWriter) Flush() {
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (w *usageCaptureWriter) usage() (prompt, completion, total int64) {
	type usageBlock struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
		TotalTokens      int64 `json:"total_tokens"`
	}
	type envelope struct {
		Usage *usageBlock `json:"usage"`
	}

	if w.isJSON && w.buf.Len() > 0 {
		var env envelope
		if json.Unmarshal(w.buf.Bytes(), &env) == nil && env.Usage != nil {
			t := env.Usage.TotalTokens
			if t == 0 {
				t = env.Usage.PromptTokens + env.Usage.CompletionTokens
			}
			return env.Usage.PromptTokens, env.Usage.CompletionTokens, t
		}
		return 0, 0, 0
	}

	if w.isSSE && len(w.sseTail) > 0 {
		for _, line := range strings.Split(string(w.sseTail), "\n") {
			line = strings.TrimSpace(line)
			payload, ok := strings.CutPrefix(line, "data:")
			if !ok {
				continue
			}
			payload = strings.TrimSpace(payload)
			if payload == "" || payload == "[DONE]" {
				continue
			}
			var env envelope
			if json.Unmarshal([]byte(payload), &env) == nil && env.Usage != nil {
				t := env.Usage.TotalTokens
				if t == 0 {
					t = env.Usage.PromptTokens + env.Usage.CompletionTokens
				}
				prompt, completion, total = env.Usage.PromptTokens, env.Usage.CompletionTokens, t
			}
		}
	}
	return prompt, completion, total
}

func extractBearer(authHeader string) string {
	if authHeader == "" {
		return ""
	}
	scheme, token, ok := strings.Cut(authHeader, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func writeAPIError(w http.ResponseWriter, status int, errType, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"type":    errType,
			"message": msg,
		},
	})
}

func (g *Gate) modifyUpstreamResponse(resp *http.Response) error {
	meta, ok := resp.Request.Context().Value(reqMetaKey).(reqMeta)
	if !ok {
		return nil
	}

	needsModelFilter := resp.Request.Method == http.MethodGet && resp.Request.URL.Path == "/v1/models" && len(meta.allowedModels) > 0
	needsToolIntercept := meta.toolPolicy != tools.PolicyAuto &&
		(strings.HasSuffix(resp.Request.URL.Path, "/v1/chat/completions") ||
			strings.HasSuffix(resp.Request.URL.Path, "/v1/completions"))

	if !needsModelFilter && !needsToolIntercept {
		return nil
	}

	// Fail closed on unexpected encoding or oversized/non-JSON bodies when interception is required.
	if enc := strings.TrimSpace(resp.Header.Get("Content-Encoding")); enc != "" && !strings.EqualFold(enc, "identity") {
		_ = resp.Body.Close()
		return fmt.Errorf("refusing encoded upstream response (%s) on intercepted route", enc)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if (needsToolIntercept || needsModelFilter) && !strings.Contains(ct, "application/json") && resp.StatusCode < 400 {
		_ = resp.Body.Close()
		return fmt.Errorf("unexpected non-JSON Content-Type %q on intercepted route", ct)
	}
	if !strings.Contains(ct, "application/json") {
		return nil
	}

	body, err := readBoundedExact(resp.Body, maxJSONInspectBytes)
	_ = resp.Body.Close()
	if err != nil {
		return fmt.Errorf("read intercepted upstream response: %w", err)
	}

	if needsModelFilter {
		filtered, err := filterModelsList(body, meta.allowedModels)
		if err != nil {
			return fmt.Errorf("filter /v1/models response: %w", err)
		}
		resp.Body = io.NopCloser(bytes.NewReader(filtered))
		resp.ContentLength = int64(len(filtered))
		resp.Header.Set("Content-Length", strconv.Itoa(len(filtered)))
		return nil
	}

	// Verify valid JSON before passing through under ask/deny policies.
	if !json.Valid(body) {
		return errors.New("unparseable JSON response on tool-intercepted route")
	}

	updated, queued, blocked := tools.InterceptOpenAIToolCalls(body, meta.toolPolicy, meta.keyID, g.tools)
	if queued > 0 || blocked {
		g.logger.Info("tool_calls_intercepted",
			"keyId", meta.keyID,
			"policy", meta.toolPolicy,
			"queuedApprovals", queued,
			"blocked", blocked,
		)
	}

	resp.Body = io.NopCloser(bytes.NewReader(updated))
	resp.ContentLength = int64(len(updated))
	resp.Header.Set("Content-Length", strconv.Itoa(len(updated)))
	return nil
}

func readBoundedExact(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response body exceeds %d byte inspection limit", limit)
	}
	return data, nil
}

func filterModelsList(body []byte, allowed []string) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	items, ok := doc["data"].([]any)
	if !ok {
		return nil, errors.New("missing data array in /v1/models response")
	}
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, id := range allowed {
		allowedSet[id] = struct{}{}
	}
	kept := make([]any, 0, len(items))
	for _, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if id, ok := m["id"].(string); ok {
			if _, ok := allowedSet[id]; ok {
				kept = append(kept, m)
			}
		}
	}
	doc["data"] = kept
	return json.Marshal(doc)
}

func (g *Gate) handleToolApprovals(w http.ResponseWriter, r *http.Request, rec keys.Record) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/tools/approvals")
	if rest == "" || rest == "/" {
		if r.Method != http.MethodGet {
			writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET to list pending tool approvals")
			return
		}
		items := g.tools.List(rec.ID, r.URL.Query().Get("all") != "1")
		writeJSON(w, http.StatusOK, map[string]any{"approvals": items})
		return
	}

	rest = strings.TrimPrefix(rest, "/")
	id, action, hasAction := strings.Cut(rest, "/")
	if !hasAction {
		if r.Method != http.MethodGet {
			writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET to inspect an approval")
			return
		}
		ap, err := g.tools.Get(id, rec.ID)
		if err != nil {
			writeApprovalError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ap)
		return
	}

	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST for approve/deny")
		return
	}

	switch action {
	case "approve":
		ap, err := g.tools.Approve(r.Context(), id, rec.ID)
		if err != nil && ap.ID == "" {
			writeApprovalError(w, err)
			return
		}
		if err != nil {
			writeJSON(w, approvalErrorStatus(err), ap)
			return
		}
		writeJSON(w, http.StatusOK, ap)
	case "deny":
		ap, err := g.tools.Deny(id, rec.ID)
		if err != nil && ap.ID == "" {
			writeApprovalError(w, err)
			return
		}
		if err != nil {
			writeJSON(w, approvalErrorStatus(err), ap)
			return
		}
		writeJSON(w, http.StatusOK, ap)
	default:
		writeAPIError(w, http.StatusNotFound, "not_found", "unknown approval action")
	}
}

func writeApprovalError(w http.ResponseWriter, err error) {
	writeAPIError(w, approvalErrorStatus(err), "approval_error", err.Error())
}

func approvalErrorStatus(err error) int {
	switch {
	case errors.Is(err, tools.ErrNotFound), errors.Is(err, tools.ErrForbidden):
		return http.StatusNotFound
	case errors.Is(err, tools.ErrExpired), errors.Is(err, tools.ErrDecided):
		return http.StatusConflict
	default:
		return http.StatusBadGateway
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
