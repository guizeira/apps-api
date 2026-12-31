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
}

type pasteCreateResp struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Raw   string `json:"raw_url"`
	Owner string `json:"viewer_url"`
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

	form := url.Values{"content": {body.Content}}
	if body.Lang != "" {
		form.Set("lang", body.Lang)
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost,
		pasteUpstream+"/paste", strings.NewReader(form.Encode()))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "build upstream request")
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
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
	// paste.gfonseca.site returns the public viewer URL as text/plain.
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	viewerURL := strings.TrimSpace(string(raw))
	id := extractPasteID(viewerURL)
	writeJSON(w, http.StatusOK, pasteCreateResp{
		ID:    id,
		URL:   viewerURL,
		Raw:   "https://paste.gfonseca.site/" + id + "?raw=1",
		Owner: viewerURL,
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
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
			pasteUpstream+"/"+id, nil)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "build upstream request")
			return
		}
		req.Header.Set("Accept", "text/plain")
		req.Header.Set("Accept-Language", "api") // forces plain text branch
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
		body, err := io.ReadAll(io.LimitReader(resp.Body, pasteMaxBytes+4096))
		if err != nil {
			writeError(w, http.StatusBadGateway, "read upstream body")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":      id,
			"content": string(body),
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
