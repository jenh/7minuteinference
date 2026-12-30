package tools

import (
	"context"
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
	ProviderSearXNG = "searxng"
	ProviderBrave   = "brave"

	maxSearchResponseBytes = 2 * 1024 * 1024
)

func hardenedSearchClient(requireHTTPS bool) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			if requireHTTPS && req.URL.Scheme != "https" {
				return fmt.Errorf("refusing redirect to non-HTTPS URL scheme %q", req.URL.Scheme)
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				return fmt.Errorf("refusing cross-host redirect to %q", req.URL.Host)
			}
			return nil
		},
	}
}

// Reference is a structured citation returned alongside web search results.
type Reference struct {
	Title     string    `json:"title"`
	URL       string    `json:"url"`
	Snippet   string    `json:"snippet,omitempty"`
	FetchedAt time.Time `json:"fetchedAt"`
}

// SearchRequest describes the exact outbound search payload shown to the user before approval.
type SearchRequest struct {
	Query      string `json:"query"`
	MaxResults int    `json:"maxResults"`
}

// SearchResponse contains the structured search results and citations.
type SearchResponse struct {
	Provider    string      `json:"provider"`
	Destination string      `json:"destination"`
	References  []Reference `json:"references"`
}

// SearchProvider is a pluggable web search backend (e.g., SearXNG or Brave).
type SearchProvider interface {
	Name() string
	Destination() string
	Search(ctx context.Context, req SearchRequest) (SearchResponse, error)
}

// SearXNGProvider queries a self-hosted SearXNG instance's JSON API (no API key required).
type SearXNGProvider struct {
	baseURL string
	client  *http.Client
	now     func() time.Time
}

// NewSearXNGProvider constructs a SearXNG search provider pointing at baseURL.
func NewSearXNGProvider(baseURL string, client *http.Client) (*SearXNGProvider, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid searxngURL %q", baseURL)
	}
	if client == nil {
		client = hardenedSearchClient(u.Scheme == "https")
	}
	return &SearXNGProvider{baseURL: trimmed, client: client, now: time.Now}, nil
}

func (p *SearXNGProvider) Name() string        { return ProviderSearXNG }
func (p *SearXNGProvider) Destination() string { return p.baseURL + "/search" }

func (p *SearXNGProvider) Search(ctx context.Context, req SearchRequest) (SearchResponse, error) {
	q := strings.TrimSpace(req.Query)
	if q == "" {
		return SearchResponse{}, errors.New("search query must not be empty")
	}
	limit := clampResults(req.MaxResults)

	endpoint, err := url.Parse(p.Destination())
	if err != nil {
		return SearchResponse{}, err
	}
	params := endpoint.Query()
	params.Set("q", q)
	params.Set("format", "json")
	endpoint.RawQuery = params.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return SearchResponse{}, err
	}
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", "7minuteinference-tools/0.1")

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return SearchResponse{}, fmt.Errorf("searxng request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return SearchResponse{}, fmt.Errorf("searxng returned HTTP %s", resp.Status)
	}

	var payload struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSearchResponseBytes)).Decode(&payload); err != nil {
		return SearchResponse{}, fmt.Errorf("decode searxng response: %w", err)
	}

	now := p.now().UTC()
	refs := make([]Reference, 0, min(limit, len(payload.Results)))
	for _, item := range payload.Results {
		if len(refs) >= limit {
			break
		}
		if strings.TrimSpace(item.URL) == "" {
			continue
		}
		refs = append(refs, Reference{
			Title:     strings.TrimSpace(item.Title),
			URL:       strings.TrimSpace(item.URL),
			Snippet:   strings.TrimSpace(item.Content),
			FetchedAt: now,
		})
	}
	return SearchResponse{
		Provider:    p.Name(),
		Destination: p.Destination(),
		References:  refs,
	}, nil
}

// BraveProvider queries the Brave Search REST API using an API key from env.
type BraveProvider struct {
	endpoint string
	apiKey   string
	client   *http.Client
	now      func() time.Time
}

const defaultBraveEndpoint = "https://api.search.brave.com/res/v1/web/search"

// NewBraveProvider constructs a Brave Search provider.
func NewBraveProvider(apiKey string, client *http.Client) (*BraveProvider, error) {
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return nil, errors.New("brave search API key must not be empty")
	}
	if client == nil {
		client = hardenedSearchClient(true)
	}
	return &BraveProvider{
		endpoint: defaultBraveEndpoint,
		apiKey:   key,
		client:   client,
		now:      time.Now,
	}, nil
}

func (p *BraveProvider) Name() string        { return ProviderBrave }
func (p *BraveProvider) Destination() string { return p.endpoint }

func (p *BraveProvider) Search(ctx context.Context, req SearchRequest) (SearchResponse, error) {
	q := strings.TrimSpace(req.Query)
	if q == "" {
		return SearchResponse{}, errors.New("search query must not be empty")
	}
	limit := clampResults(req.MaxResults)

	endpoint, err := url.Parse(p.endpoint)
	if err != nil {
		return SearchResponse{}, err
	}
	params := endpoint.Query()
	params.Set("q", q)
	params.Set("count", strconv.Itoa(limit))
	endpoint.RawQuery = params.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return SearchResponse{}, err
	}
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("X-Subscription-Token", p.apiKey)
	httpReq.Header.Set("User-Agent", "7minuteinference-tools/0.1")

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return SearchResponse{}, fmt.Errorf("brave search request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return SearchResponse{}, fmt.Errorf("brave search returned HTTP %s", resp.Status)
	}

	var payload struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSearchResponseBytes)).Decode(&payload); err != nil {
		return SearchResponse{}, fmt.Errorf("decode brave search response: %w", err)
	}

	now := p.now().UTC()
	refs := make([]Reference, 0, min(limit, len(payload.Web.Results)))
	for _, item := range payload.Web.Results {
		if len(refs) >= limit {
			break
		}
		if strings.TrimSpace(item.URL) == "" {
			continue
		}
		refs = append(refs, Reference{
			Title:     strings.TrimSpace(item.Title),
			URL:       strings.TrimSpace(item.URL),
			Snippet:   strings.TrimSpace(item.Description),
			FetchedAt: now,
		})
	}
	return SearchResponse{
		Provider:    p.Name(),
		Destination: p.Destination(),
		References:  refs,
	}, nil
}

func clampResults(n int) int {
	if n <= 0 {
		return 5
	}
	if n > 20 {
		return 20
	}
	return n
}
