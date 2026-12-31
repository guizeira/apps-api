// paste.go proxies the burn-after-read paste at paste.gfonseca.site.
// The upstream paste container expects an application/x-www-form-urlencoded
// POST with a "content" field; we accept JSON here and translate, so MCP
// callers never see the legacy form shape.
package handlers

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type pasteCreateReq struct {
	Content string `json:"content"`
	Lang    string `json:"lang,omitempty"`
	// Expire is "1d" (default), "7d", "15d" or "burn".
	Expire string `json:"expire,omitempty"`
}

type pasteCreateResp struct {
	ID      string `json:"id"`
	URL     string `json:"url"`
	Raw     string `json:"raw_url"`
	Expire  string `json:"expire"`
	// DeleteToken is minted by the upstream in the Location/Set-Cookie chain,
	// but at this moment the upstream does NOT expose it to third-party POSTs.
	// We surface the empty string so clients know the field exists.
	DeleteToken string `json:"delete_token"`
}

const pasteMaxBytes = 512 * 1024 // 512 KiB — upstream limit is ~1 MiB

func (d *Deps) pasteCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	if !d.anonGate(w, r) {
		return
	}

	var body pasteCreateReq
	if err := json.NewDecoder(io.LimitReader(r.Body, pasteMaxBytes+4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.Content == "" {
		writeError(w, http.StatusBadRequest, "content is required")
		return
	}
	if len(body.Content) > pasteMaxBytes {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("content exceeds %d bytes", pasteMaxBytes))
		return
	}
	expire := body.Expire
	switch expire {
	case "", "1d", "7d", "15d", "burn":
	default:
		writeError(w, http.StatusBadRequest, "expire must be one of 1d, 7d, 15d, burn")
		return
	}

	// Upstream reads the paste content as the raw request body and takes
	// `expire` + `lang` from the URL query. Content-Type doesn't matter but
	// we send text/plain for clarity.
	q := url.Values{}
	if expire != "" {
		q.Set("expire", expire)
	}
	if body.Lang != "" {
		q.Set("lang", body.Lang)
	}
	upURL := pasteUpstream + "/paste"
	if encoded := q.Encode(); encoded != "" {
		upURL += "?" + encoded
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost,
		upURL, strings.NewReader(body.Content))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "build upstream request")
		return
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("Accept", "text/plain")
	req.Header.Set("X-Forwarded-For", ClientIP(r))

	resp, err := upstreamClient.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "paste upstream unreachable")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		writeError(w, resp.StatusCode, fmt.Sprintf("paste upstream: %s", strings.TrimSpace(string(b))))
		return
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	// Upstream returns the public viewer URL on its own origin; we rewrite
	// it so callers of apps-api never see a paste.gfonseca.site URL that
	// was meant for the browser flow — they get the raw-read URL instead.
	viewerURL := strings.TrimSpace(string(raw))
	id := extractPasteID(viewerURL)
	publicViewer := "https://paste.gfonseca.site/" + id
	if expire == "" {
		expire = "1d"
	}
	writeJSON(w, http.StatusOK, pasteCreateResp{
		ID:     id,
		URL:    publicViewer,
		Raw:    publicViewer + "/raw",
		Expire: expire,
	})
}

func extractPasteID(u string) string {
	i := strings.LastIndex(u, "/")
	if i < 0 || i == len(u)-1 {
		return u
	}
	return u[i+1:]
}

// pasteByID handles GET (reads and burns the paste) and DELETE (with token
// supplied as X-Delete-Token or ?token=).
func (d *Deps) pasteByID(w http.ResponseWriter, r *http.Request) {
	if !d.anonGate(w, r) {
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/paste/")
	if id == "" || strings.ContainsAny(id, "/?") {
		writeError(w, http.StatusBadRequest, "invalid paste id")
		return
	}

	switch r.Method {
	case http.MethodGet:
		// Upstream serves the HTML viewer at /{id} and the plain-text
		// payload at /{id}/raw; the /raw path also triggers the burn for
		// burn-after-read pastes. UA must look like curl because the
		// upstream still gates the burn behind a terminal heuristic.
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
			pasteUpstream+"/"+id+"/raw", nil)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "build upstream request")
			return
		}
		req.Header.Set("User-Agent", "curl/apps-api")
		req.Header.Set("Accept", "text/plain")
		req.Header.Set("X-Forwarded-For", ClientIP(r))
		resp, err := upstreamClient.Do(req)
		if err != nil {
			writeError(w, http.StatusBadGateway, "paste upstream unreachable")
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			writeError(w, http.StatusNotFound, "paste not found or expired")
			return
		}
		if resp.StatusCode != http.StatusOK {
			writeError(w, resp.StatusCode, "paste upstream error")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, pasteMaxBytes+4096))
		if err != nil {
			writeError(w, http.StatusBadGateway, "read upstream body")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":      id,
			"content": string(raw),
		})

	case http.MethodDelete:
		tok := r.Header.Get("X-Delete-Token")
		if tok == "" {
			tok = r.URL.Query().Get("token")
		}
		if tok == "" {
			writeError(w, http.StatusBadRequest, "delete token required (X-Delete-Token header or ?token=)")
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodDelete,
			pasteUpstream+"/"+id, nil)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "build upstream request")
			return
		}
		req.Header.Set("X-Delete-Token", tok)
		req.Header.Set("X-Forwarded-For", ClientIP(r))
		resp, err := upstreamClient.Do(req)
		if err != nil {
			writeError(w, http.StatusBadGateway, "paste upstream unreachable")
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNoContent {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeError(w, resp.StatusCode, "delete failed")

	default:
		writeError(w, http.StatusMethodNotAllowed, "GET or DELETE")
	}
}

var upstreamClient = &http.Client{Timeout: 30 * time.Second}
