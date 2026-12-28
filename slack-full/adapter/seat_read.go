package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// seat_read.go: `gc slack read --as SEAT` (gp-24bd8).
//
// The company's app does not see a seat's direct messages, nor a room that only
// the seat's app is in. The command names a reading method of Slack and its
// arguments; the adapter calls it with the token of the seat's app and hands
// Slack's answer back. The command never holds that token, and the method list
// holds nothing that writes, marks as read or reacts.
//
// A post trusts the session id it is given. A read of somebody's direct messages
// does not: the session also gives the instance token gc started it with, and
// that must be the one in gc's record of the session. The names in that record
// then decide, by the same rows as for a post.

const (
	seatReadRoute = "POST /internal/seat-read"

	// seatReadRefused is the error code of a read the adapter did not make. Its
	// detail is the line for the caller.
	seatReadRefused = "seat_read_refused"

	// seatReadTimeout ends before the command stops waiting (30 seconds).
	seatReadTimeout = 25 * time.Second

	// seatReadMaxBytes bounds one answer. A longer one counts as cut, so the
	// command asks for a smaller page.
	seatReadMaxBytes = 32 << 20
)

// seatReadMethods are the methods a read may call, each with its arguments.
var seatReadMethods = map[string][]string{
	"conversations.history": {"channel", "cursor", "latest", "limit", "oldest"},
	"conversations.replies": {"channel", "cursor", "latest", "limit", "oldest", "ts"},
	"users.info":            {"user"},
}

type seatReadRequest struct {
	Seat          string            `json:"seat"`
	SessionID     string            `json:"session_id"`
	InstanceToken string            `json:"instance_token"`
	Method        string            `json:"method"`
	Params        map[string]string `json:"params"`
}

// seatReadFailure is the adapter's own answer, in the form of a Slack error.
type seatReadFailure struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error"`
	Detail string `json:"detail"`
	Read   int    `json:"read,omitempty"` // bytes that came before a cut
}

func handleSeatRead(cfg config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req seatReadRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			http.Error(w, "the request is not the JSON of a read", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), seatReadTimeout)
		defer cancel()
		token, refused := seatReadToken(ctx, cfg, req)
		if refused != "" {
			log.Printf("seat read: refused session=%q as=%q method=%q: %s", req.SessionID, req.Seat, req.Method, refused)
			answerSeatRead(w, seatReadFailure{Error: seatReadRefused, Detail: refused})
			return
		}
		if req.Method == "users.info" {
			// Only names, which the company's app shows every session anyway. A
			// seat's app may lack users:read.
			token = cfg.slackBotToken
		} else {
			log.Printf("seat read: session=%q as=%q method=%s channel=%q thread=%q", req.SessionID, req.Seat, req.Method, req.Params["channel"], req.Params["ts"])
		}
		forwardSeatRead(ctx, w, req, token)
	}
}

func answerSeatRead(w http.ResponseWriter, failure seatReadFailure) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(failure)
}

// seatReadToken returns the token of the seat's app when this session may read
// with it, and otherwise the one line that says why not.
func seatReadToken(ctx context.Context, cfg config, req seatReadRequest) (token, refused string) {
	arguments, known := seatReadMethods[req.Method]
	if !known {
		return "", fmt.Sprintf("%q is not a reading method of this command", req.Method)
	}
	for name := range req.Params {
		if !slices.Contains(arguments, name) {
			return "", fmt.Sprintf("%s takes no argument %q here", req.Method, name)
		}
	}
	keys, refused := provenSessionKeys(ctx, cfg, req.SessionID, req.InstanceToken)
	if refused != "" {
		return "", refused
	}
	if cfg.companyGateway == nil || cfg.companyGateway.dirStore == nil {
		return "", "this city has no seats with a Slack app of their own"
	}
	if !keys["mayor"] && !keys[canonicalSessionKey(cfg.cityName+"/mayor")] {
		apps, postsOnly, _ := seatAgents(cfg, keys)
		own := ""
		for own = range apps {
		}
		switch {
		case len(apps) == 0:
			return "", "this session has no Slack app of its own; without --as it reads with the company's app"
		case len(apps) > 1:
			return "", "this session's rows name more than one Slack app, so none counts as its own"
		case postsOnly:
			return "", fmt.Sprintf("this session may post with the app of %q, but not read with it", own)
		case own != req.Seat:
			return "", fmt.Sprintf("this session may read only with its own app, %q", own)
		}
	}
	agent, ok := cfg.companyGateway.dirStore.Snapshot().AgentByName(req.Seat)
	if !ok || agent == nil {
		return "", fmt.Sprintf("there is no seat %q with a Slack app", req.Seat)
	}
	token, err := loadOwnerBotToken(cfg.seatSecretsDir(), agent.Name)
	if err != nil {
		log.Printf("seat read: %v", err)
		return "", fmt.Sprintf("the token of the app of %q does not load; the adapter's log says why", agent.Name)
	}
	return token, ""
}

// provenSessionKeys returns the names in gc's record of the session, when the
// caller gave the instance token of that record. gc is asked every time: names
// move to other sessions, and each start of a session has a new token.
func provenSessionKeys(ctx context.Context, cfg config, sessionID, instanceToken string) (keys map[string]bool, refused string) {
	if sessionID == "" || instanceToken == "" {
		return nil, "it takes a session that gc started (GC_SESSION_ID and GC_INSTANCE_TOKEN)"
	}
	var bead gcSessionBead
	status, err := getGCIdentity(ctx, cfg, "bead", sessionID, &bead)
	if err != nil || status != http.StatusOK && status != http.StatusNotFound {
		log.Printf("seat read: gc's record of session %q: status %d: %v", sessionID, status, err)
		return nil, "gc did not say which session this is; try again"
	}
	if status != http.StatusOK || !bead.names(sessionID) || bead.Status == "closed" ||
		subtle.ConstantTimeCompare([]byte(bead.Metadata["instance_token"]), []byte(instanceToken)) != 1 {
		return nil, "this is not the session it says it is: gc's record of that session has another instance token, or there is no such session"
	}
	keys = map[string]bool{}
	for _, name := range []string{bead.ID, bead.Metadata["alias"], bead.Metadata["session_name"]} {
		if name = strings.TrimSpace(name); name != "" {
			keys[canonicalSessionKey(name)] = true
		}
	}
	return keys, ""
}

// forwardSeatRead makes the call and answers with what Slack answered: its status,
// its Retry-After and its body, without the token should the body repeat it.
func forwardSeatRead(ctx context.Context, w http.ResponseWriter, req seatReadRequest, token string) {
	q := url.Values{}
	for name, value := range req.Params {
		q.Set(name, value)
	}
	call, err := http.NewRequestWithContext(ctx, http.MethodGet, slackAPIBase+"/"+req.Method+"?"+q.Encode(), nil)
	if err != nil {
		answerSeatRead(w, seatReadFailure{Error: "transport", Detail: req.Method + ": the call to Slack could not be made"})
		return
	}
	call.Header.Set("Authorization", "Bearer "+token)
	call.Header.Set("Accept", "application/json")
	resp, err := slackAPIClient.Do(call)
	if err != nil {
		log.Printf("seat read: %s: %v", req.Method, unwrapURLError(err))
		answerSeatRead(w, seatReadFailure{Error: "transport", Detail: req.Method + ": the adapter did not reach Slack"})
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, seatReadMaxBytes+1))
	if errors.Is(err, io.ErrUnexpectedEOF) || len(body) > seatReadMaxBytes {
		answerSeatRead(w, seatReadFailure{Error: "response_cut", Read: len(body),
			Detail: fmt.Sprintf("%s: Slack's answer to the adapter ended after %d bytes", req.Method, len(body))})
		return
	}
	if err != nil {
		log.Printf("seat read: %s: %v", req.Method, err)
		answerSeatRead(w, seatReadFailure{Error: "transport", Detail: req.Method + ": the adapter lost Slack's answer"})
		return
	}
	if after := resp.Header.Get("Retry-After"); after != "" && resp.StatusCode == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", after)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(bytes.ReplaceAll(body, []byte(token), []byte("[token removed]")))
}
