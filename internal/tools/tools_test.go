package tools

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestSearXNGAndBraveProvidersReturnReferences(t *testing.T) {
	var searxHits int
	searxClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			searxHits++
			if req.URL.Query().Get("format") != "json" {
				t.Errorf("expected format=json query param, got %s", req.URL.RawQuery)
			}
			body := `{"results":[{"title":"Example Docs","url":"https://example.org/docs","content":"Helpful snippet"},{"title":"No URL","url":""}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
	}
	sx, err := NewSearXNGProvider("http://127.0.0.1:8888", searxClient)
	if err != nil {
		t.Fatalf("NewSearXNGProvider() error: %v", err)
	}
	resp, err := sx.Search(context.Background(), SearchRequest{Query: "golang slog", MaxResults: 5})
	if err != nil {
		t.Fatalf("SearXNG Search() error: %v", err)
	}
	if searxHits != 1 || len(resp.References) != 1 || resp.References[0].URL != "https://example.org/docs" {
		t.Fatalf("unexpected SearXNG response: %+v", resp)
	}

	var gotToken string
	braveClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			gotToken = req.Header.Get("X-Subscription-Token")
			body := `{"web":{"results":[{"title":"Brave Hit","url":"https://brave.example/a","description":"Fast desc"}]}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     make(http.Header),
				Request:    req,
			}, nil
		}),
	}
	br, err := NewBraveProvider("brave-secret-123", braveClient)
	if err != nil {
		t.Fatalf("NewBraveProvider() error: %v", err)
	}
	bResp, err := br.Search(context.Background(), SearchRequest{Query: "llama.cpp", MaxResults: 3})
	if err != nil {
		t.Fatalf("Brave Search() error: %v", err)
	}
	if gotToken != "brave-secret-123" || len(bResp.References) != 1 || bResp.References[0].Title != "Brave Hit" {
		t.Fatalf("unexpected Brave response: token=%q resp=%+v", gotToken, bResp)
	}
}

type countingProvider struct {
	calls int
}

func (c *countingProvider) Name() string        { return ProviderSearXNG }
func (c *countingProvider) Destination() string { return "http://127.0.0.1:8888/search" }
func (c *countingProvider) Search(_ context.Context, _ SearchRequest) (SearchResponse, error) {
	c.calls++
	return SearchResponse{
		Provider:    c.Name(),
		Destination: c.Destination(),
		References: []Reference{
			{Title: "Ref 1", URL: "https://example.com/1", Snippet: "Snippet 1", FetchedAt: time.Now().UTC()},
		},
	}, nil
}

func TestApprovalGateNeverCallsBeforeApprovalAndNeverLogsQuery(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	provider := &countingProvider{}
	mgr := NewManager(ManagerOptions{
		Search: provider,
		TTL:    time.Minute,
		Logger: logger,
	})

	const secretQuery = "super-sensitive-search-query-999"
	raw := []byte(`{"id":"chat-1","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"` + secretQuery + `\"}"}}]}}]}`)

	updated, queued, blocked := InterceptOpenAIToolCalls(raw, PolicyAsk, "keyA", mgr)
	if queued != 1 || blocked {
		t.Fatalf("expected 1 queued approval and not blocked, got queued=%d blocked=%t", queued, blocked)
	}
	if !strings.Contains(string(updated), `"x_7mi_approvals"`) {
		t.Fatalf("expected x_7mi_approvals in response: %s", updated)
	}
	if provider.calls != 0 {
		t.Fatalf("outbound search executed before approval! calls=%d", provider.calls)
	}

	pending := mgr.List("keyA", true)
	if len(pending) != 1 || pending[0].Destination != "http://127.0.0.1:8888/search" {
		t.Fatalf("unexpected pending approval: %+v", pending)
	}
	if pending[0].ExactPayload["query"] != secretQuery {
		t.Fatalf("exact payload missing query: %+v", pending[0].ExactPayload)
	}

	// Owner isolation: keyB gets ErrNotFound (not ErrForbidden) so ID existence is not leaked.
	if _, err := mgr.Approve(context.Background(), pending[0].ID, "keyB"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for wrong key, got: %v", err)
	}
	if len(pending[0].ID) < 36 {
		t.Fatalf("expected 128-bit approval ID (>=36 chars), got %q", pending[0].ID)
	}
	if provider.calls != 0 {
		t.Fatalf("outbound search executed on unauthorized approve!")
	}

	// Approved once -> executes once and returns references.
	res, err := mgr.Approve(context.Background(), pending[0].ID, "keyA")
	if err != nil {
		t.Fatalf("Approve() error: %v", err)
	}
	if provider.calls != 1 || res.Status != StatusExecuted || len(res.References) != 1 {
		t.Fatalf("unexpected approved result: calls=%d res=%+v", provider.calls, res)
	}

	// Second approve must fail without executing again.
	if _, err := mgr.Approve(context.Background(), pending[0].ID, "keyA"); !errors.Is(err, ErrDecided) {
		t.Fatalf("expected ErrDecided on second approve, got: %v", err)
	}
	if provider.calls != 1 {
		t.Fatalf("double-approve executed search twice! calls=%d", provider.calls)
	}

	// Privacy invariant: search query must never appear in logs.
	if strings.Contains(logs.String(), secretQuery) {
		t.Fatalf("privacy leak: search query appeared in logs:\n%s", logs.String())
	}
}

func TestDenyAndExpiryPreventExecution(t *testing.T) {
	provider := &countingProvider{}
	now := time.Now().UTC()
	mgr := NewManager(ManagerOptions{
		Search: provider,
		TTL:    30 * time.Second,
		Now:    func() time.Time { return now },
	})

	ap1 := mgr.Submit("keyA", ToolWebSearch, map[string]any{"query": "blocked"})
	if _, err := mgr.Deny(ap1.ID, "keyA"); err != nil {
		t.Fatalf("Deny() error: %v", err)
	}
	if provider.calls != 0 {
		t.Fatal("search executed on denied approval")
	}

	ap2 := mgr.Submit("keyA", ToolWebSearch, map[string]any{"query": "stale"})
	now = now.Add(time.Minute)
	if _, err := mgr.Approve(context.Background(), ap2.ID, "keyA"); !errors.Is(err, ErrExpired) {
		t.Fatalf("expected ErrExpired, got: %v", err)
	}
	if provider.calls != 0 {
		t.Fatal("search executed on expired approval")
	}
}

func TestDenyPolicyStripsToolCalls(t *testing.T) {
	raw := []byte(`{"id":"chat-1","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"nope\"}"}}]}}]}`)
	updated, queued, blocked := InterceptOpenAIToolCalls(raw, PolicyDeny, "keyA", nil)
	if !blocked || queued != 0 {
		t.Fatalf("expected blocked=true queued=0, got blocked=%t queued=%d", blocked, queued)
	}
	if strings.Contains(string(updated), `"tool_calls"`) || !strings.Contains(string(updated), `"x_7mi_tools_blocked":true`) {
		t.Fatalf("expected tool_calls stripped, got: %s", updated)
	}
}

func TestAskPolicyStripsToolCallsWhenCapReached(t *testing.T) {
	mgr := NewManager(ManagerOptions{TTL: time.Minute})
	for range maxPendingPerKey {
		ap := mgr.Submit("capKey", ToolWebSearch, map[string]any{"query": "fill"})
		if ap.Status != StatusPending {
			t.Fatalf("expected pending before cap, got %s", ap.Status)
		}
	}

	raw := []byte(`{"id":"chat-cap","choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"web_search","arguments":"{\"query\":\"overflow\"}"}}]}}]}`)
	updated, queued, blocked := InterceptOpenAIToolCalls(raw, PolicyAsk, "capKey", mgr)
	if !blocked || queued != 0 {
		t.Fatalf("expected blocked=true queued=0 when cap hit, got blocked=%t queued=%d", blocked, queued)
	}
	if strings.Contains(string(updated), `"tool_calls"`) || !strings.Contains(string(updated), `"x_7mi_tools_blocked":true`) {
		t.Fatalf("expected overflow tool_call stripped in ask mode, got: %s", updated)
	}
}
