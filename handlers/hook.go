// hook.go proxies hook.gfonseca.site, the webhook debugger. Upstream already
// speaks JSON for bucket operations; the stream endpoint is Server-Sent
// Events and needs special plumbing to flush chunks as they arrive.
package handlers

import (
	"fmt"
	"io"
	"net/http"
	"strings"
)

// hookCreateBucket mints a throwaway capture URL.
func (d *Deps) hookCreateBucket(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	if !d.anonGate(w, r) {
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost,
		hookUpstream+"/new", nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "build upstream request")
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Forwarded-For", ClientIP(r))
	resp, err := upstreamClient.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "hook upstream unreachable")
		return
	}
	defer resp.Body.Close()
	passthrough(w, resp)
}

// hookBucketByID routes everything under /v1/hook/buckets/{id}/... to the
// upstream /b/{id}/... namespace. Supported sub-routes:
//   - GET  /v1/hook/buckets/{id}/requests  (list captures)
//   - GET  /v1/hook/buckets/{id}/stream    (SSE)
//   - POST /v1/hook/buckets/{id}/clear     (drop all captures)
//   - DEL  /v1/hook/buckets/{id}           (destroy the bucket)
func (d *Deps) hookBucketByID(w http.ResponseWriter, r *http.Request) {
	if !d.anonGate(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/v1/hook/buckets/")
	if rest == "" {
		writeError(w, http.StatusBadRequest, "bucket id required")
		return
	}
	parts := strings.SplitN(rest, "/", 2)
	id := parts[0]
	if id == "" || strings.Contains(id, "..") {
		writeError(w, http.StatusBadRequest, "invalid bucket id")
		return
	}
	sub := ""
	if len(parts) == 2 {
		sub = parts[1]
	}

	// Build the upstream URL as /b/{id}[/sub].
	upURL := hookUpstream + "/b/" + id
	if sub != "" {
		upURL += "/" + sub
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, upURL, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "build upstream request")
		return
	}
	req.Header.Set("X-Forwarded-For", ClientIP(r))
	if sub == "stream" {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}

	resp, err := upstreamClient.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "hook upstream unreachable")
		return
	}
	defer resp.Body.Close()

	if sub == "stream" {
		streamPassthrough(w, resp)
		return
	}
	passthrough(w, resp)
}

// passthrough copies the upstream status, content-type and body into w. Used
// for small JSON responses; for SSE use streamPassthrough.
func passthrough(w http.ResponseWriter, resp *http.Response) {
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 1<<20))
}

// streamPassthrough keeps the connection open and flushes bytes as they
// arrive so the SSE event feed reaches the client in real time.
func streamPassthrough(w http.ResponseWriter, resp *http.Response) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(resp.StatusCode)

	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			if err != io.EOF {
				_, _ = fmt.Fprintf(w, "event: error\ndata: upstream disconnected\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
			return
		}
	}
}
