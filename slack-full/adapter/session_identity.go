package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// session_identity.go — which session is posting (gp-bbsdg).
//
// A post carries a session id; the rows that name a seat carry session names.
// gc knows both, so the adapter remembers its answer by id. The id stays with
// its session but the names can change: gc clears them when a session closes,
// and an alias can come late. So only posts use the memory, and it is asked
// again in the background. Who is woken is asked of gc every time.

// seatSessionLookupTimeout bounds how long a post or an event waits for gc.
// A variable so tests can shorten it.
var seatSessionLookupTimeout = 3 * time.Second

// sessionIdentityAskTimeout bounds the question itself. It outlives the wait: a
// gc slower than the wait would otherwise never get an answer remembered, and
// every post would ask it again.
const sessionIdentityAskTimeout = 30 * time.Second

// sessionIdentityMaxAge is how old an answer may be before the next post asks
// gc again. That post does not wait: it uses the old answer.
const sessionIdentityMaxAge = 5 * time.Minute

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
	// State is "closed" for a session that has ended and "archived" for a seat's that gc
	// retired: its record stays open, but the seat has another session or none.
	State string `json:"state"`
	// Lasting is the configured seat's name, which its next session has too. A worker has
	// none: its alias goes to the next worker. gc keeps it in the stored record alone.
	Lasting string `json:"-"`
}

// live reports a session of gc's that has not ended.
func (r gcSessionIdentityRecord) live() bool {
	return r.ID != "" && r.State != "closed" && r.State != "archived"
}

// sessionIdentityAnswer is gc's answer about one session. Failed means gc gave
// none (no connection, timeout, an error status, an unreadable body); neither
// flag set means gc said it knows no such session.
type sessionIdentityAnswer struct {
	rec           gcSessionIdentityRecord
	found, failed bool
	stored        bool // from the stored record, which alone has the lasting name
}

type sessionIdentityQuestion struct {
	done   chan struct{}
	answer sessionIdentityAnswer // read only after done is closed
}

type knownSessionIdentity struct {
	rec gcSessionIdentityRecord
	at  time.Time
}

// sessionIdentities remembers gc's answers by session id. A nil one asks gc
// every time.
type sessionIdentities struct {
	mu     sync.Mutex
	known  map[string]knownSessionIdentity
	asking map[string]*sessionIdentityQuestion
}

func newSessionIdentities() *sessionIdentities {
	return &sessionIdentities{
		known:  make(map[string]knownSessionIdentity),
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
	k, known := s.known[session]
	if known && k.rec.Alias != "" && time.Since(k.at) < sessionIdentityMaxAge {
		s.mu.Unlock()
		return sessionIdentityAnswer{rec: k.rec, found: true}
	}
	q := s.asking[session]
	if q == nil {
		q = &sessionIdentityQuestion{done: make(chan struct{})}
		s.asking[session] = q
		go s.ask(cfg, session, q)
	}
	s.mu.Unlock()
	if known {
		return sessionIdentityAnswer{rec: k.rec, found: true}
	}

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
	switch {
	case q.answer.failed: // no answer changes nothing
	case q.answer.rec.ID == session:
		s.keep(q.answer.rec)
	default:
		// gc knows no such session, or session is a name or an alias, which
		// can move to a new session.
		s.mu.Lock()
		delete(s.known, session)
		s.mu.Unlock()
	}
	s.mu.Lock()
	delete(s.asking, session)
	s.mu.Unlock()
	close(q.done)
}

func (s *sessionIdentities) keep(rec gcSessionIdentityRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.known) >= sessionIdentitiesMax {
		for id := range s.known {
			delete(s.known, id)
			break
		}
	}
	s.known[rec.ID] = knownSessionIdentity{rec: rec, at: time.Now()}
}

// askGCSessionIdentity asks for the session's stored record first. gc's session
// endpoint reads its names from that same record and then adds live state, the
// active ticket and transcript facts, which can take far longer than a post
// waits. It alone knows names and aliases, so it is asked for whatever is not
// a session's record. Both questions share the one timeout.
func askGCSessionIdentity(cfg config, session string, timeout time.Duration) sessionIdentityAnswer {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var bead struct {
		ID       string            `json:"id"`
		Type     string            `json:"issue_type"`
		Status   string            `json:"status"`
		Labels   []string          `json:"labels"`
		Metadata map[string]string `json:"metadata"`
	}
	// gc takes a record without a type for a session's when it has the label.
	if status, err := getGCIdentity(ctx, cfg, "bead", session, &bead); err == nil && status == http.StatusOK && bead.ID == session &&
		(bead.Type == "session" || bead.Type == "" && slices.Contains(bead.Labels, "gc:session")) {
		state := bead.Status
		if state != "closed" {
			state = bead.Metadata["state"]
		}
		return sessionIdentityAnswer{found: true, stored: true, rec: gcSessionIdentityRecord{
			ID:      bead.ID,
			Alias:   strings.TrimSpace(bead.Metadata["alias"]),
			Name:    strings.TrimSpace(bead.Metadata["session_name"]),
			State:   state,
			Lasting: strings.TrimSpace(bead.Metadata["configured_named_identity"]),
		}}
	}

	var rec gcSessionIdentityRecord
	status, err := getGCIdentity(ctx, cfg, "session", session, &rec)
	if err == nil && status == http.StatusNotFound {
		return sessionIdentityAnswer{}
	}
	if err != nil || status < 200 || status >= 300 {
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

// getGCIdentity reads one record of gc's city API into out. A status outside
// 2xx is returned without an error and leaves out untouched.
func getGCIdentity(ctx context.Context, cfg config, kind, id string, out any) (int, error) {
	target := fmt.Sprintf("%s/v0/city/%s/%s/%s",
		strings.TrimRight(cfg.gcAPIBase, "/"),
		url.PathEscape(cfg.cityName),
		kind,
		url.PathEscape(id),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("X-GC-Request", "gc-slack-adapter-seat-resolve")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10)); gcCityIsDown.Match(body) {
			return resp.StatusCode, errors.New("the city is not up") // that is no word about the record
		}
		return resp.StatusCode, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return resp.StatusCode, err
	}
	return resp.StatusCode, json.Unmarshal(body, out)
}
