package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// session_identity.go — which session is posting (gp-78nmn).
//
// A post carries a session id; the rows that name a seat carry session names.
// gc knows both, and an id names the same session for as long as it exists, so
// the adapter asks gc once per id and remembers the answer.

// seatSessionLookupTimeout bounds how long a post or an event waits for gc.
// A variable so tests can shorten it.
var seatSessionLookupTimeout = 3 * time.Second

// sessionIdentityAskTimeout bounds the question itself. It outlives the wait: a
// gc slower than the wait would otherwise never get an answer remembered, and
// every post would ask it again.
const sessionIdentityAskTimeout = 30 * time.Second

// sessionIdentitiesMax caps the remembered ids. A city has far fewer sessions
// alive at once.
const sessionIdentitiesMax = 4096

// ownAppErrSessionLookup is the receipt's own_app word when gc did not say in
// time which session posted, so no row could name its app.
const ownAppErrSessionLookup = "session_lookup_failed"

type gcSessionIdentityRecord struct {
	ID    string `json:"id"`
	Alias string `json:"alias"`
	Name  string `json:"session_name"`
}

// sessionIdentityAnswer is gc's answer about one session. Failed means gc gave
// none (no connection, timeout, an error status, an unreadable body); neither
// flag set means gc said it knows no such session.
type sessionIdentityAnswer struct {
	rec           gcSessionIdentityRecord
	found, failed bool
}

type sessionIdentityQuestion struct {
	done   chan struct{}
	answer sessionIdentityAnswer // read only after done is closed
}

// sessionIdentities remembers gc's answers by session id. A nil one asks gc
// every time.
type sessionIdentities struct {
	mu     sync.Mutex
	known  map[string]gcSessionIdentityRecord
	asking map[string]*sessionIdentityQuestion
}

func newSessionIdentities() *sessionIdentities {
	return &sessionIdentities{
		known:  make(map[string]gcSessionIdentityRecord),
		asking: make(map[string]*sessionIdentityQuestion),
	}
}

// lookup returns gc's record for session, waiting at most
// seatSessionLookupTimeout. Callers asking about the same session share one
// request, which goes on after they give up.
func (s *sessionIdentities) lookup(cfg config, session string) sessionIdentityAnswer {
	if s == nil {
		return askGCSessionIdentity(cfg, session, seatSessionLookupTimeout)
	}
	s.mu.Lock()
	if rec, ok := s.known[session]; ok {
		s.mu.Unlock()
		return sessionIdentityAnswer{rec: rec, found: true}
	}
	q := s.asking[session]
	if q == nil {
		q = &sessionIdentityQuestion{done: make(chan struct{})}
		s.asking[session] = q
		go s.ask(cfg, session, q)
	}
	s.mu.Unlock()

	wait := time.NewTimer(seatSessionLookupTimeout)
	defer wait.Stop()
	select {
	case <-q.done:
		return q.answer
	case <-wait.C:
		return sessionIdentityAnswer{failed: true}
	}
}

func (s *sessionIdentities) ask(cfg config, session string, q *sessionIdentityQuestion) {
	q.answer = askGCSessionIdentity(cfg, session, sessionIdentityAskTimeout)
	s.mu.Lock()
	// Only an id is remembered: a name or an alias can move to a new session.
	if q.answer.found && q.answer.rec.ID == session {
		if len(s.known) >= sessionIdentitiesMax {
			s.known = make(map[string]gcSessionIdentityRecord)
		}
		s.known[session] = q.answer.rec
	}
	delete(s.asking, session)
	s.mu.Unlock()
	close(q.done)
}

func askGCSessionIdentity(cfg config, session string, timeout time.Duration) sessionIdentityAnswer {
	target := fmt.Sprintf("%s/v0/city/%s/session/%s",
		strings.TrimRight(cfg.gcAPIBase, "/"),
		url.PathEscape(cfg.cityName),
		url.PathEscape(session),
	)
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return sessionIdentityAnswer{failed: true}
	}
	req.Header.Set("X-GC-Request", "gc-slack-adapter-seat-resolve")
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return sessionIdentityAnswer{failed: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return sessionIdentityAnswer{}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return sessionIdentityAnswer{failed: true}
	}
	var rec gcSessionIdentityRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return sessionIdentityAnswer{failed: true}
	}
	rec.ID = strings.TrimSpace(rec.ID)
	rec.Alias = strings.TrimSpace(rec.Alias)
	rec.Name = strings.TrimSpace(rec.Name)
	if rec.ID == "" && rec.Alias == "" && rec.Name == "" {
		return sessionIdentityAnswer{failed: true}
	}
	return sessionIdentityAnswer{rec: rec, found: true}
}
