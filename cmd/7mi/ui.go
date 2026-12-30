package main

import (
	"embed"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strings"
)

//go:embed ui/*
var embeddedUI embed.FS

const uiCSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// mountUI wraps gateHandler with the opt-in, loopback-only chat & tool-approval UI at /ui.
// All /v1/* requests pass straight through to gateHandler unchanged.
func mountUI(gateHandler http.Handler, gateListen string) (http.Handler, error) {
	if !isLoopbackListenAddr(gateListen) {
		return nil, fmt.Errorf("--ui is only allowed when gateListen is loopback (got %q)", gateListen)
	}
	sub, err := fs.Sub(embeddedUI, "ui")
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	serveAsset := func(name, contentType string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			data, readErr := fs.ReadFile(sub, name)
			if readErr != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Content-Security-Policy", uiCSP)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		}
	}

	mux.HandleFunc("GET /ui", serveAsset("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /ui/", serveAsset("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /ui/style.css", serveAsset("style.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /ui/app.js", serveAsset("app.js", "application/javascript; charset=utf-8"))
	mux.Handle("/", gateHandler)
	return mux, nil
}

func isLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
