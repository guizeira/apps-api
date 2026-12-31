// tokens.go implements self-service token issuance. Anyone can POST a label
// and get a 32-hex secret back. Rate-limited per-IP via the anon limiter
// so a bot can't harvest tokens by looping.
package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

type tokenCreateReq struct {
	Label string `json:"label,omitempty"`
}

type tokenCreateResp struct {
	Token  string   `json:"token"`
	Label  string   `json:"label,omitempty"`
	Scopes []string `json:"scopes"`
	Quota  string   `json:"quota"`
}

const labelMax = 64

func (d *Deps) tokensCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	if !d.anonGate(w, r) {
		return
	}

	var body tokenCreateReq
	// Body is optional; an empty body means no label.
	if r.ContentLength > 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	body.Label = strings.TrimSpace(body.Label)
	if len(body.Label) > labelMax {
		writeError(w, http.StatusBadRequest, "label too long")
		return
	}

	tok, err := d.Tokens.Create(body.Label)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "token issuance failed")
		return
	}
	writeJSON(w, http.StatusOK, tokenCreateResp{
		Token:  tok.Value,
		Label:  tok.Label,
		Scopes: []string{"security"},
		Quota:  "1000 requests per hour",
	})
}
