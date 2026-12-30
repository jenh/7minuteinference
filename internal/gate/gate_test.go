package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jenh/7minuteinference/internal/config"
	"github.com/jenh/7minuteinference/internal/keys"
	"github.com/jenh/7minuteinference/internal/tools"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestFormatClientIPPrivacyModes(t *testing.T) {
	if got := FormatClientIP("192.0.2.42:54321", config.IPModeMasked, "salt"); got != "192.0.2.0" {
		t.Fatalf("masked IPv4 got %q, want 192.0.2.0", got)
	}
	if got := FormatClientIP("[2001:db8:abcd:1234::1]:443", config.IPModeMasked, "salt"); got != "2001:db8:abcd::" {
		t.Fatalf("masked IPv6 got %q, want 2001:db8:abcd::", got)
	}
	hashed := FormatClientIP("192.0.2.42:54321", config.IPModeHashed, "my-salt")
	if !strings.HasPrefix(hashed, "ip:") || strings.Contains(hashed, "192.0.2") {
		t.Fatalf("unexpected hashed IP: %q", hashed)
	}
	if got := FormatClientIP("192.0.2.42:54321", config.IPModeFull, "salt"); got != "192.0.2.42" {
		t.Fatalf("full IP got %q, want 192.0.2.42", got)
	}
}

func TestGateSwapsAuthAndNeverLogsPromptsOrSecrets(t *testing.T) {
	store, err := keys.Load(filepath.Join(t.TempDir(), "keys.json"))
	if err != nil {
		t.Fatalf("keys.Load() error: %v", err)
	}
	rec, friendToken, err := store.Create(keys.CreateOptions{
		Label:         "sam",
		AllowedModels: []string{"chat-tiny"},
	})
	if err != nil {
		t.Fatalf("keys.Create() error: %v", err)
	}

	var gotUpstreamAuth string
	const secretPrompt = "MY-SUPER-PRIVATE-PROMPT-XYZ"
	const secretReply = "MY-SUPER-PRIVATE-REPLY-ABC"

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	cfg := config.Default()

	g, err := New(Options{
		Config:      cfg,
		Keys:        store,
		UpstreamKey: "upstream-secret-token",
		Logger:      logger,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			gotUpstreamAuth = req.Header.Get("Authorization")
			body := `{"id":"chatcmpl-1","choices":[{"message":{"content":"` + secretReply + `"}}],"usage":{"prompt_tokens":12,"completion_tokens":8,"total_tokens":20}}`
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        hdr,
				Body:          io.NopCloser(strings.NewReader(body)),
				ContentLength: int64(len(body)),
				Request:       req,
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("gate.New() error: %v", err)
	}

	reqBody := `{"model":"chat-tiny","messages":[{"role":"user","content":"` + secretPrompt + `"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
	req.RemoteAddr = "198.51.100.77:44321"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+friendToken)
	w := httptest.NewRecorder()

	g.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if gotUpstreamAuth != "Bearer upstream-secret-token" {
		t.Fatalf("upstream received wrong auth header: %q", gotUpstreamAuth)
	}

	logOut := logs.String()
	for _, forbidden := range []string{secretPrompt, secretReply, friendToken, "upstream-secret-token", "198.51.100.77"} {
		if strings.Contains(logOut, forbidden) {
			t.Fatalf("privacy/security leak: %q appeared in logs:\n%s", forbidden, logOut)
		}
	}
	for _, expected := range []string{rec.ID, `"totalTokens":20`, `"clientIp":"198.51.100.0"`} {
		if !strings.Contains(logOut, expected) {
			t.Fatalf("expected %q in logs:\n%s", expected, logOut)
		}
	}
	if g.LastActivity().IsZero() {
		t.Fatal("expected LastActivity to be updated")
	}
}

func TestGateRejectsBadKeysAndEmitsBurstAndNewIPAlerts(t *testing.T) {
	store, _ := keys.Load(filepath.Join(t.TempDir(), "keys.json"))
	_, friendToken, _ := store.Create(keys.CreateOptions{
		Label:         "taylor",
		AllowedModels: []string{"chat-tiny"},
	})

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	cfg := config.Default()
	cfg.Logging.Alerts.InvalidKeyBurstCount = 3
	cfg.Logging.Alerts.InvalidKeyWindowSeconds = 60

	g, err := New(Options{
		Config: cfg,
		Keys:   store,
		Logger: logger,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     hdr,
				Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"chat-tiny"}]}`)),
				Request:    req,
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("gate.New() error: %v", err)
	}

	// 3 invalid attempts should trigger invalid_key_burst alert.
	for range 3 {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.RemoteAddr = "203.0.113.5:1234"
		req.Header.Set("Authorization", "Bearer bad-key")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", w.Code)
		}
	}
	if !strings.Contains(logs.String(), `"alertType":"invalid_key_burst"`) {
		t.Fatalf("expected invalid_key_burst alert in logs:\n%s", logs.String())
	}

	// Disallowed model returns 403.
	reqModel := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"giant-70b"}`))
	reqModel.RemoteAddr = "198.51.100.10:1111"
	reqModel.Header.Set("Content-Type", "application/json")
	reqModel.Header.Set("Authorization", "Bearer "+friendToken)
	wModel := httptest.NewRecorder()
	g.ServeHTTP(wModel, reqModel)
	if wModel.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed model, got %d", wModel.Code)
	}

	// Valid request from a second IP triggers new_ip_for_key alert.
	req2 := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req2.RemoteAddr = "192.0.2.88:2222"
	req2.Header.Set("Authorization", "Bearer "+friendToken)
	w2 := httptest.NewRecorder()
	g.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w2.Code)
	}
	if !strings.Contains(logs.String(), `"alertType":"new_ip_for_key"`) {
		t.Fatalf("expected new_ip_for_key alert in logs:\n%s", logs.String())
	}
}

type fakeSearch struct {
	hits int
}

func (f *fakeSearch) Name() string        { return tools.ProviderSearXNG }
func (f *fakeSearch) Destination() string { return "http://127.0.0.1:8888/search" }
func (f *fakeSearch) Search(_ context.Context, req tools.SearchRequest) (tools.SearchResponse, error) {
	f.hits++
	return tools.SearchResponse{
		Provider:    f.Name(),
		Destination: f.Destination(),
		References: []tools.Reference{
			{Title: "Official Docs", URL: "https://example.org/" + req.Query, Snippet: "Verified snippet", FetchedAt: time.Now().UTC()},
		},
	}, nil
}

func TestGateToolApprovalFlowAndOwnerIsolation(t *testing.T) {
	store, _ := keys.Load(filepath.Join(t.TempDir(), "keys.json"))
	_, tokenA, _ := store.Create(keys.CreateOptions{Label: "owner", ToolApproval: tools.PolicyAsk})
	_, tokenB, _ := store.Create(keys.CreateOptions{Label: "other", ToolApproval: tools.PolicyAsk})

	search := &fakeSearch{}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	cfg := config.Default()
	toolMgr := tools.NewManager(tools.ManagerOptions{
		Search:     search,
		TTL:        time.Minute,
		MaxResults: 5,
		Logger:     logger,
	})

	const secretQuery = "private-search-term-42"
	g, err := New(Options{
		Config: cfg,
		Keys:   store,
		Tools:  toolMgr,
		Logger: logger,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			body := `{"id":"c1","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"tc1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"` + secretQuery + `\"}"}}]}}]}`
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        hdr,
				Body:          io.NopCloser(strings.NewReader(body)),
				ContentLength: int64(len(body)),
				Request:       req,
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("gate.New() error: %v", err)
	}

	// 1. Chat completion returns a proposed web_search tool call -> queued, NOT executed.
	chatReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"chat-tiny","messages":[{"role":"user","content":"look it up"}]}`))
	chatReq.RemoteAddr = "198.51.100.1:1234"
	chatReq.Header.Set("Content-Type", "application/json")
	chatReq.Header.Set("Authorization", "Bearer "+tokenA)
	chatW := httptest.NewRecorder()
	g.ServeHTTP(chatW, chatReq)

	if chatW.Code != http.StatusOK {
		t.Fatalf("chat expected 200, got %d: %s", chatW.Code, chatW.Body.String())
	}
	if search.hits != 0 {
		t.Fatalf("search ran before approval! hits=%d", search.hits)
	}

	var chatResp struct {
		Approvals []tools.PendingApproval `json:"x_7mi_approvals"`
	}
	if err := json.Unmarshal(chatW.Body.Bytes(), &chatResp); err != nil || len(chatResp.Approvals) != 1 {
		t.Fatalf("expected 1 queued approval in x_7mi_approvals, got body=%s err=%v", chatW.Body.String(), err)
	}
	apID := chatResp.Approvals[0].ID

	// 2. Other key gets 404 (not 403) so ID existence cannot be probed.
	badApprove := httptest.NewRequest(http.MethodPost, "/v1/tools/approvals/"+apID+"/approve", nil)
	badApprove.RemoteAddr = "198.51.100.2:1234"
	badApprove.Header.Set("Authorization", "Bearer "+tokenB)
	badW := httptest.NewRecorder()
	g.ServeHTTP(badW, badApprove)
	if badW.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when wrong key approves, got %d", badW.Code)
	}
	if search.hits != 0 {
		t.Fatalf("search ran on forbidden approve!")
	}

	// 3. Owner approves -> executes once and returns structured references.
	okApprove := httptest.NewRequest(http.MethodPost, "/v1/tools/approvals/"+apID+"/approve", nil)
	okApprove.RemoteAddr = "198.51.100.1:1234"
	okApprove.Header.Set("Authorization", "Bearer "+tokenA)
	okW := httptest.NewRecorder()
	g.ServeHTTP(okW, okApprove)
	if okW.Code != http.StatusOK {
		t.Fatalf("expected 200 on approve, got %d: %s", okW.Code, okW.Body.String())
	}
	if search.hits != 1 {
		t.Fatalf("expected exactly 1 search execution, got %d", search.hits)
	}
	var approved tools.PendingApproval
	if err := json.Unmarshal(okW.Body.Bytes(), &approved); err != nil || len(approved.References) != 1 {
		t.Fatalf("expected 1 reference in approved response, got %s (err=%v)", okW.Body.String(), err)
	}

	// 4. Privacy invariant: search query must never appear in logs.
	if strings.Contains(logs.String(), secretQuery) {
		t.Fatalf("privacy leak: search query appeared in logs:\n%s", logs.String())
	}
}

func TestGateSecurityAuditFixes(t *testing.T) {
	store, _ := keys.Load(filepath.Join(t.TempDir(), "keys.json"))
	_, restrictedToken, _ := store.Create(keys.CreateOptions{
		Label:         "restricted",
		AllowedModels: []string{"chat-tiny"},
		ToolApproval:  tools.PolicyAsk,
	})

	cfg := config.Default()
	cfg.TrustedProxies = []string{"127.0.0.1"}

	var logs bytes.Buffer
	g, err := New(Options{
		Config: cfg,
		Keys:   store,
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			body := `{"data":[{"id":"chat-tiny"},{"id":"secret-70b"}]}`
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        hdr,
				Body:          io.NopCloser(strings.NewReader(body)),
				ContentLength: int64(len(body)),
				Request:       req,
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("gate.New() error: %v", err)
	}

	// Finding #2: block llama-swap UI / log endpoints.
	for _, path := range []string{"/", "/logs", "/logs/stream", "/running", "/api/unload"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "198.51.100.1:1234"
		req.Header.Set("Authorization", "Bearer "+restrictedToken)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for disallowed route %s, got %d", path, w.Code)
		}
	}

	// Finding #1: reject missing model, non-string model, and non-JSON content-type.
	for _, tc := range []struct {
		name string
		ct   string
		body string
		want int
	}{
		{"missing model", "application/json", `{"messages":[]}`, http.StatusForbidden},
		{"non-string model", "application/json", `{"model":123}`, http.StatusBadRequest},
		{"wrong content-type", "text/plain", `{"model":"chat-tiny"}`, http.StatusUnsupportedMediaType},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(tc.body))
		req.RemoteAddr = "198.51.100.1:1234"
		req.Header.Set("Content-Type", tc.ct)
		req.Header.Set("Authorization", "Bearer "+restrictedToken)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("%s: expected %d, got %d (%s)", tc.name, tc.want, w.Code, w.Body.String())
		}
	}

	// Finding #1: GET /v1/models filters out disallowed models.
	mReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	mReq.RemoteAddr = "198.51.100.1:1234"
	mReq.Header.Set("Authorization", "Bearer "+restrictedToken)
	mW := httptest.NewRecorder()
	g.ServeHTTP(mW, mReq)
	if mW.Code != http.StatusOK || strings.Contains(mW.Body.String(), "secret-70b") || !strings.Contains(mW.Body.String(), "chat-tiny") {
		t.Fatalf("expected filtered /v1/models, got %d: %s", mW.Code, mW.Body.String())
	}

	// Finding #3: block stream=true when toolApproval is ask/deny.
	sReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"chat-tiny","stream":true,"messages":[]}`))
	sReq.RemoteAddr = "198.51.100.1:1234"
	sReq.Header.Set("Content-Type", "application/json")
	sReq.Header.Set("Authorization", "Bearer "+restrictedToken)
	sW := httptest.NewRecorder()
	g.ServeHTTP(sW, sReq)
	if sW.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 blocking stream=true under ask policy, got %d: %s", sW.Code, sW.Body.String())
	}

	// Finding #5: trust X-Forwarded-For only from configured trustedProxies.
	trusted := ParseTrustedProxies([]string{"127.0.0.1"})
	rTrusted := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rTrusted.RemoteAddr = "127.0.0.1:5000"
	rTrusted.Header.Set("X-Forwarded-For", "203.0.113.9, 127.0.0.1")
	if got := ResolveClientIP(rTrusted, trusted); got != "203.0.113.9" {
		t.Fatalf("trusted XFF got %q, want 203.0.113.9", got)
	}
	rUntrusted := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rUntrusted.RemoteAddr = "198.51.100.55:5000"
	rUntrusted.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := ResolveClientIP(rUntrusted, trusted); got != "198.51.100.55:5000" {
		t.Fatalf("untrusted XFF must be ignored, got %q", got)
	}
}

func TestGateResidualFixes(t *testing.T) {
	store, _ := keys.Load(filepath.Join(t.TempDir(), "keys.json"))
	_, token, _ := store.Create(keys.CreateOptions{
		Label:         "strict",
		RatePerMin:    2,
		AllowedModels: []string{"stt-tiny"},
		ToolApproval:  tools.PolicyAsk,
	})

	// 1. Tool approval endpoints enforce per-key rate limits and update LastActivity.
	gRate, err := New(Options{
		Config: config.Default(),
		Keys:   store,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			return &http.Response{StatusCode: http.StatusOK, Header: hdr, Body: io.NopCloser(strings.NewReader(`{}`)), Request: req}, nil
		}),
	})
	if err != nil {
		t.Fatalf("gate.New() error: %v", err)
	}
	for i := range 3 {
		req := httptest.NewRequest(http.MethodGet, "/v1/tools/approvals", nil)
		req.RemoteAddr = "198.51.100.1:1234"
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		gRate.ServeHTTP(w, req)
		if i < 2 && w.Code != http.StatusOK {
			t.Fatalf("attempt %d expected 200, got %d", i+1, w.Code)
		}
		if i == 2 && w.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt 3 expected 429 on tool approvals endpoint, got %d", w.Code)
		}
	}
	if gRate.LastActivity().IsZero() {
		t.Fatal("expected tool approval request to update LastActivity")
	}

	// 2. Non-bool stream values blocked; multipart allowlist + duplicate model rejected.
	store2, _ := keys.Load(filepath.Join(t.TempDir(), "keys.json"))
	_, tok2, _ := store2.Create(keys.CreateOptions{
		Label:         "m2",
		AllowedModels: []string{"stt-tiny"},
		ToolApproval:  tools.PolicyAsk,
	})
	g2, _ := New(Options{
		Config: config.Default(),
		Keys:   store2,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			return &http.Response{StatusCode: http.StatusOK, Header: hdr, Body: io.NopCloser(strings.NewReader(`{"text":"ok"}`)), Request: req}, nil
		}),
	})

	for _, badStream := range []string{`{"model":"stt-tiny","stream":"true"}`, `{"model":"stt-tiny","stream":1}`} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(badStream))
		req.RemoteAddr = "198.51.100.1:1234"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok2)
		w := httptest.NewRecorder()
		g2.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d", badStream, w.Code)
		}
	}

	buildMultipart := func(models ...string) (string, *bytes.Buffer) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		for _, m := range models {
			_ = mw.WriteField("model", m)
		}
		_ = mw.Close()
		return mw.FormDataContentType(), &buf
	}
	// Disallowed model in multipart rejected with 403.
	ct1, body1 := buildMultipart("whisper-huge")
	mp1 := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", body1)
	mp1.RemoteAddr = "198.51.100.1:1234"
	mp1.Header.Set("Content-Type", ct1)
	mp1.Header.Set("Authorization", "Bearer "+tok2)
	wMP1 := httptest.NewRecorder()
	g2.ServeHTTP(wMP1, mp1)
	if wMP1.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed multipart model, got %d", wMP1.Code)
	}
	// Duplicate model fields rejected with 400.
	ct2, body2 := buildMultipart("stt-tiny", "whisper-huge")
	mp2 := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", body2)
	mp2.RemoteAddr = "198.51.100.1:1234"
	mp2.Header.Set("Content-Type", ct2)
	mp2.Header.Set("Authorization", "Bearer "+tok2)
	wMP2 := httptest.NewRecorder()
	g2.ServeHTTP(wMP2, mp2)
	if wMP2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate multipart model fields, got %d", wMP2.Code)
	}

	// 3. Fail closed (502) on encoded (gzip) upstream response and verify Accept-Encoding stripped.
	var gotAcceptEnc string
	gGzip, _ := New(Options{
		Config: config.Default(),
		Keys:   store2,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			gotAcceptEnc = req.Header.Get("Accept-Encoding")
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			hdr.Set("Content-Encoding", "gzip")
			return &http.Response{StatusCode: http.StatusOK, Header: hdr, Body: io.NopCloser(strings.NewReader("compressed")), Request: req}, nil
		}),
	})
	gzReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"stt-tiny","messages":[]}`))
	gzReq.RemoteAddr = "198.51.100.1:1234"
	gzReq.Header.Set("Content-Type", "application/json")
	gzReq.Header.Set("Accept-Encoding", "gzip")
	gzReq.Header.Set("Authorization", "Bearer "+tok2)
	gzW := httptest.NewRecorder()
	gGzip.ServeHTTP(gzW, gzReq)
	if gotAcceptEnc != "" {
		t.Fatalf("expected Accept-Encoding stripped upstream, got %q", gotAcceptEnc)
	}
	if gzW.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 fail-closed on gzip response, got %d", gzW.Code)
	}
}
