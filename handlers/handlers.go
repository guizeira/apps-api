// Package handlers wires every HTTP route of apps-api and owns the shared
// helpers: client-IP resolution behind Cloudflare, JSON writers, rate-limit
// gates. Upstream addresses are the in-cluster IPs of the sibling services
// on prod_app_network — the facade never speaks their public hostnames.
package handlers

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/guizeira/apps-api/ratelimit"
	"github.com/guizeira/apps-api/token"
)

// upstreamAddr holds the internal docker IP:port pairs. These are the
// addresses on prod_app_network (/root/git/CLAUDE.md), not public hostnames,
// so that scans and paste traffic stay off the public internet.
const (
	pasteUpstream    = "http://172.25.0.120:8080"
	hookUpstream     = "http://172.25.0.170:8080"
	securityUpstream = "http://172.25.0.130:8080"
)

// Deps is what main.go hands to each handler group.
type Deps struct {
	AnonLimiter  *ratelimit.Limiter
	TokenLimiter *ratelimit.Limiter
	Tokens       *token.Store
}

//go:embed docs
var docsFS embed.FS

// Register binds every route. The grouping follows /v1/<app>/<resource>.
func Register(mux *http.ServeMux, d *Deps) {
	mux.HandleFunc("/healthz", health)
	mux.HandleFunc("/v1/apps", d.listApps)

	// paste — open, anon rate-limited
	mux.HandleFunc("/v1/paste", d.pasteCreate)
	mux.HandleFunc("/v1/paste/", d.pasteByID) // GET/DELETE /v1/paste/{id}

	// hook — open, anon rate-limited
	mux.HandleFunc("/v1/hook/buckets", d.hookCreateBucket)
	mux.HandleFunc("/v1/hook/buckets/", d.hookBucketByID)

	// security — token required
	mux.HandleFunc("/v1/security/scans", d.securityScan)

	// tokens — self-service
	mux.HandleFunc("/v1/tokens", d.tokensCreate)

	// Docs page at /.
	sub, _ := fs.Sub(docsFS, "docs")
	mux.Handle("/", http.FileServer(http.FS(sub)))
}

// ClientIP resolves the caller's address. Traefik is in front of us but
// Cloudflare is further out, so we trust CF-Connecting-IP first (the only
// header CF guarantees is the eyeball). We only accept it because the facade
// is only reachable via Traefik and Traefik is only reachable via the
// cf-origin-lock iptables chain — anyone bypassing Cloudflare is dropped
// before reaching us (see /root/git/CLAUDE.md "cf-origin-lock").
func ClientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" {
		return ip
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		// XFF may be a chain; take the first entry (the eyeball).
		if comma := strings.IndexByte(xff, ','); comma > 0 {
			return strings.TrimSpace(xff[:comma])
		}
		return strings.TrimSpace(xff)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func health(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// listApps returns the catalogue in a deterministic shape the MCP can
// introspect without parsing docs.
func (d *Deps) listApps(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"apps": []map[string]any{
			{"name": "paste", "title": "Burn-after-read paste", "auth": "none", "endpoints": []string{"POST /v1/paste", "GET /v1/paste/{id}", "DELETE /v1/paste/{id}"}},
			{"name": "hook", "title": "Webhook debugger", "auth": "none", "endpoints": []string{"POST /v1/hook/buckets", "GET /v1/hook/buckets/{id}/requests", "GET /v1/hook/buckets/{id}/stream", "DELETE /v1/hook/buckets/{id}"}},
			{"name": "security", "title": "Scanner", "auth": "token", "endpoints": []string{"POST /v1/security/scans"}},
		},
	})
}

// --- helpers -----------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// anonGate enforces the per-IP limit for open endpoints. Returns false if
// the caller was denied (response already written).
func (d *Deps) anonGate(w http.ResponseWriter, r *http.Request) bool {
	ip := ClientIP(r)
	ok, retry := d.AnonLimiter.Allow(ip)
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("rate limit %d/hour exceeded; retry in %s", d.AnonLimiter.Limit(), retry.Round(time.Second)))
		return false
	}
	setRateHeaders(w, d.AnonLimiter)
	return true
}

// tokenGate enforces authentication + per-token rate limit. Returns the token
// value when accepted; empty + false when denied (response already written).
func (d *Deps) tokenGate(w http.ResponseWriter, r *http.Request) (string, bool) {
	tok := extractBearer(r.Header.Get("Authorization"))
	if tok == "" {
		writeError(w, http.StatusUnauthorized, "missing Authorization: Bearer <token>")
		return "", false
	}
	rec, err := d.Tokens.Lookup(tok)
	if err != nil {
		if errors.Is(err, token.ErrUnknown) {
			writeError(w, http.StatusUnauthorized, "invalid or revoked token")
			return "", false
		}
		writeError(w, http.StatusInternalServerError, "token lookup failed")
		return "", false
	}
	ok, retry := d.TokenLimiter.Allow(rec.Value)
	if !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("token rate limit %d/hour exceeded; retry in %s", d.TokenLimiter.Limit(), retry.Round(time.Second)))
		return "", false
	}
	setRateHeaders(w, d.TokenLimiter)
	return rec.Value, true
}

func setRateHeaders(w http.ResponseWriter, l *ratelimit.Limiter) {
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(l.Limit()))
	w.Header().Set("X-RateLimit-Window", l.Window().String())
}

func extractBearer(h string) string {
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(h[len(prefix):])
}
