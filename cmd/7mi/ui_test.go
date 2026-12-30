package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMountUIEnforcesLoopbackAndStrictCSP(t *testing.T) {
	fallback := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})

	if _, err := mountUI(fallback, "0.0.0.0:8080"); err == nil {
		t.Fatal("expected mountUI to reject non-loopback gateListen")
	}

	h, err := mountUI(fallback, "127.0.0.1:8080")
	if err != nil {
		t.Fatalf("mountUI() error: %v", err)
	}

	for _, tc := range []struct {
		path string
		ct   string
		want string
	}{
		{"/ui", "text/html", "7mi"},
		{"/ui/style.css", "text/css", "--accent"},
		{"/ui/app.js", "application/javascript", "WEB_SEARCH_TOOL"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s expected 200, got %d", tc.path, rec.Code)
		}
		if !strings.Contains(rec.Header().Get("Content-Type"), tc.ct) {
			t.Fatalf("%s unexpected content-type: %q", tc.path, rec.Header().Get("Content-Type"))
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe-inline") {
			t.Fatalf("%s weak CSP: %q", tc.path, csp)
		}
		if !strings.Contains(rec.Body.String(), tc.want) {
			t.Fatalf("%s missing expected body marker %q", tc.path, tc.want)
		}
	}

	// API requests still pass straight through to gateHandler unchanged.
	apiRec := httptest.NewRecorder()
	h.ServeHTTP(apiRec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))
	if apiRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected /v1/models to hit gateHandler (401), got %d", apiRec.Code)
	}
}
