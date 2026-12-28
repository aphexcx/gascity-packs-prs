package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// context_reset.go — POST /internal/session/context-reset, the adapter side of
// `gc slack context-reset`. A session's provider replaces its context under
// the same gc session at a compaction or /clear, and gc records nothing of it,
// so the provider's own hook is to say so: a SessionStart entry with the
// matcher compact|clear in gc's managed settings (not shipped by this pack) is
// to run the verb with no arguments, and the verb names the session by
// $GC_SESSION_ID. The adapter drops that session's delivered record, so its
// next reminder in each thread quotes the thread whole once.
//
// The contract with the hook line: the verb's name, that it needs no
// arguments, and that it exits 0 whatever happens (bounded and fail-open,
// like `gc slack drain-unacked`).

type contextResetRequest struct {
	SessionID string `json:"session_id"`
}

type contextResetResponse struct {
	OK        bool   `json:"ok"`
	SessionID string `json:"session_id,omitempty"`
	// Company counts the company record's session audiences dropped.
	Company int `json:"company"`
	// Channel counts the channel path's session contexts dropped.
	Channel int    `json:"channel"`
	Error   string `json:"error,omitempty"`
}

func handleContextReset(cfg config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var req contextResetRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(contextResetResponse{Error: "invalid JSON"})
			return
		}
		session := strings.TrimSpace(req.SessionID)
		if session == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(contextResetResponse{Error: "session_id is required"})
			return
		}
		resp := contextResetResponse{OK: true, SessionID: session}
		resp.Company = cfg.companyGateway.dropCompanySessionContext(session)
		resp.Channel = cfg.channelContext.dropSession(session)
		_ = json.NewEncoder(w).Encode(resp)
	}
}
