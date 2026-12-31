// security.go proxies security.gfonseca.site. The scanner streams findings
// via Server-Sent Events, so this handler must flush chunks in real time.
// Unlike paste and hook, this endpoint requires a valid token.
package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

type scanReq struct {
	Target string `json:"target"`
}

// securityScan streams findings for the requested target. The caller sees an
// SSE stream identical to what security.gfonseca.site serves at /api/scan-stream.
func (d *Deps) securityScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	if _, ok := d.tokenGate(w, r); !ok {
		return
	}

	var body scanReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	target := strings.TrimSpace(body.Target)
	if target == "" {
		writeError(w, http.StatusBadRequest, "target is required")
		return
	}

	// Upstream /api/scan-stream expects the target as a query parameter.
	up := securityUpstream + "/api/scan-stream?target=" + url.QueryEscape(target)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, up, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "build upstream request")
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-Forwarded-For", ClientIP(r))

	resp, err := upstreamClient.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "security upstream unreachable")
		return
	}
	defer resp.Body.Close()
	streamPassthrough(w, resp)
}
