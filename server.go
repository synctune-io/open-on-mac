package main

import (
	_ "embed"
	"encoding/json"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const (
	// The phone apps look for these two, so they keep the project's first name.
	appSlug      = "open-on-mac"
	actionHeader = "X-Open-On-Mac"
	loginHeader  = "Tailscale-User-Login"
)

//go:embed page.html
var page []byte

//go:embed icon.svg
var icon []byte

//go:embed manifest.webmanifest
var manifest []byte

func newHandler(config Config, opener *Opener) http.Handler {
	private := http.NewServeMux()
	private.HandleFunc("GET /{$}", asset("text/html; charset=utf-8", page))
	private.HandleFunc("GET /icon.svg", asset("image/svg+xml", icon))
	private.HandleFunc("GET /api/v1/apps", func(w http.ResponseWriter, r *http.Request) {
		reply(w, http.StatusOK, map[string]any{"apps": opener.list(r.Context())})
	})
	private.HandleFunc("GET /api/v1/apps/{id}", func(w http.ResponseWriter, r *http.Request) {
		if app, ok := opener.find(r.PathValue("id")); ok {
			reply(w, http.StatusOK, opener.status(r.Context(), app))
			return
		}
		fail(w, http.StatusNotFound, "unknown_app", "This app is not on the Mac's list.")
	})
	act := func(action string, run func(App)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !intentional(r) {
				fail(w, http.StatusForbidden, "origin_denied", "This request did not come from the page or an app.")
				return
			}
			app, ok := opener.find(r.PathValue("id"))
			if !ok {
				fail(w, http.StatusNotFound, "unknown_app", "This app is not on the Mac's list.")
				return
			}
			if action == "close" && !app.canClose() {
				fail(w, http.StatusConflict, "cannot_close", "The settings on the Mac do not say how to stop "+app.Name+".")
				return
			}
			slog.Info("asked to "+action, "app", app.ID, "device", r.Header.Get("X-Forwarded-For"))
			run(app)
			reply(w, http.StatusAccepted, opener.status(r.Context(), app))
		}
	}
	private.HandleFunc("POST /api/v1/apps/{id}/open", act("open", opener.open))
	private.HandleFunc("POST /api/v1/apps/{id}/close", act("close", opener.close))

	root := http.NewServeMux()
	root.HandleFunc("GET /api/v1/identity", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]any{"app": appSlug, "apiVersion": 1})
	})
	// Browsers fetch the manifest without credentials, and it holds nothing private.
	root.HandleFunc("GET /manifest.webmanifest", asset("application/manifest+json", manifest))
	root.Handle("/", requireLogin(config.AllowedLogins, private))
	return passOn(config.PassOn, secure(root))
}

// passOn leaves the launcher's own API alone, and the other app checks the caller itself.
func passOn(rule *PassOn, next http.Handler) http.Handler {
	if rule == nil {
		return next
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = "http"
			r.Out.URL.Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(rule.Port))
			for _, name := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if values := r.In.Header.Values(name); len(values) > 0 {
					r.Out.Header[name] = values
				}
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.Warn("could not pass on a page", "path", r.URL.Path, "error", err)
			fail(w, http.StatusBadGateway, "app_not_running", "The app at this address is not running on the Mac.")
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		if read && trustedHost(r.Host) && !strings.HasPrefix(r.URL.Path, "/api/") && strings.Contains(r.UserAgent(), rule.UserAgent) {
			proxy.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("Cache-Control", "no-store")
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; "+
			"img-src 'self'; connect-src 'self'; manifest-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		if !trustedHost(r.Host) {
			fail(w, http.StatusForbidden, "host_denied", "Open this page at the Mac's Tailscale address.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// trustedHost keeps out other websites that point their own name at this Mac.
func trustedHost(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return host == "127.0.0.1" || host == "localhost" || strings.HasSuffix(strings.ToLower(host), ".ts.net")
}

// requireLogin trusts the header because Tailscale Serve sets it and removes
// copies sent by callers, and the server listens on the loopback address only.
func requireLogin(allowed []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, err := new(mime.WordDecoder).DecodeHeader(r.Header.Get(loginHeader))
		known := err == nil && login != "" &&
			slices.ContainsFunc(allowed, func(entry string) bool { return strings.EqualFold(entry, login) })
		if !known {
			slog.Warn("refused a caller", "path", r.URL.Path, "device", r.Header.Get("X-Forwarded-For"))
			fail(w, http.StatusForbidden, "identity_not_allowed", "Your Tailscale login may not use this Mac's apps.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// intentional refuses requests that another website makes in the phone's browser.
func intentional(r *http.Request) bool {
	if r.Header.Get(actionHeader) != "1" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && parsed.Host == r.Host
}

func asset(contentType string, data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		if _, err := w.Write(data); err != nil {
			slog.Warn("could not send a file", "error", err)
		}
	}
}

func fail(w http.ResponseWriter, status int, code, message string) {
	reply(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Warn("could not send an answer", "error", err)
	}
}
