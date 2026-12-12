// Package outbound owns one account's send queue. Both entry points use
// this sender, so retries, direct commands and gc callbacks share one clock.
package outbound

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"teams-adapter/internal/graph"
	"teams-adapter/internal/token"
)

type Receipt struct {
	Delivered   bool   `json:"delivered"`
	MessageID   string `json:"message_id,omitempty"`
	FailureKind string `json:"failure_kind,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

type Status struct {
	Sent      int    `json:"sent"`
	Queued    int    `json:"queued"`
	LastError string `json:"last_error"`
}

type Sender struct {
	source    *token.Source
	base, dir string
	service   context.Context

	mu      sync.Mutex
	status  Status
	tail    chan struct{}
	next    time.Time // only accessed by the head of the queue
	records sync.Mutex
}

func New(ctx context.Context, source *token.Source, base, stateFile string) *Sender {
	s := &Sender{source: source, base: base, dir: stateFile + ".outbound", service: ctx}
	// A previous process may have posted just before it stopped.
	if _, err := os.Stat(s.dir); err == nil {
		s.next = time.Now().Add(time.Second)
	}
	return s
}

func (s *Sender) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Account is the immutable user id, never a principal name. The key holder
// may omit its subject, in which case Graph can identify the current user.
func (s *Sender) Account(ctx context.Context) string {
	if id := s.source.Status().SubjectID; id != "" {
		return id
	}
	tok, err := s.source.Token(ctx)
	if err != nil {
		return ""
	}
	me, err := graph.GetMe(ctx, s.base, tok)
	if err != nil {
		return ""
	}
	return me.ID
}

var chatID = regexp.MustCompile(`^[a-zA-Z0-9._:@+-]+$`)

func failure(kind, reason string) Receipt { return Receipt{FailureKind: kind, Reason: reason} }

func canceled(ctx context.Context) Receipt {
	if err := context.Cause(ctx); err != nil {
		return failure("auth", err.Error())
	}
	return failure("transient", "the Teams service stopped")
}

var storageFailure = failure("transient", "cannot verify the Teams delivery record; retry with the same key")

// Send takes a position by linking to the previous request under the mutex.
// No network call holds it. Once accepted, a send belongs to the service,
// even if its caller loses the connection and comes back with the same key.
func (s *Sender) Send(chat, text, key, expectedAccount string) (out Receipt) {
	if !chatID.MatchString(chat) || chat == "." || chat == ".." || strings.TrimSpace(text) == "" || key == "" {
		return failure("permanent", "a valid chat id, text and idempotency key are required")
	}
	path := filepath.Join(s.dir, digest(key)+".json")
	fp := digest(chat + "\x00" + text)
	signIn := s.source.SignIn()
	if signIn.Err() != nil {
		out = canceled(signIn)
		s.records.Lock()
		r, err := load(path)
		if err == nil && r.Fingerprint == "" {
			err = (record{Fingerprint: fp, Outcome: &out}).save(path)
		}
		s.records.Unlock()
		if err != nil {
			return storageFailure
		}
		s.mu.Lock()
		s.status.LastError = out.Reason
		s.mu.Unlock()
		return out
	}

	turn := make(chan struct{})
	s.mu.Lock()
	prev := s.tail
	s.tail = turn
	if prev != nil {
		s.status.Queued++
	}
	s.mu.Unlock()
	if prev != nil {
		<-prev
		s.mu.Lock()
		s.status.Queued--
		s.mu.Unlock()
	}
	defer func() {
		s.mu.Lock()
		if s.tail == turn {
			s.tail = nil
		}
		close(turn)
		s.mu.Unlock()
	}()

	ctx, cancel := context.WithCancel(signIn)
	defer cancel()
	stop := context.AfterFunc(s.service, cancel)
	defer stop()
	s.records.Lock()
	r, err := load(path)
	s.records.Unlock()
	if err != nil {
		return storageFailure
	}
	if r.Fingerprint != "" && r.Fingerprint != fp {
		return failure("permanent", "this key belongs to another message")
	}
	current := s.source.Status().SubjectID
	if r.Account != "" && ((expectedAccount != "" && r.Account != expectedAccount) ||
		(current != "" && r.Account != current)) {
		return failure("permanent", "this key belongs to another Teams account")
	}
	if r.Outcome != nil {
		return *r.Outcome
	}
	r.Fingerprint = fp

	out, summary, final := s.deliver(ctx, signIn, path, &r, chat, text, expectedAccount)
	if final {
		r.Outcome = &out
		if err := s.save(path, r); err != nil {
			out, summary = storageFailure, storageFailure.Reason
		}
	}
	s.mu.Lock()
	if out.Delivered {
		s.status.Sent++
	} else {
		s.status.LastError = summary
	}
	s.mu.Unlock()
	return out
}

func (s *Sender) save(path string, r record) error {
	s.records.Lock()
	defer s.records.Unlock()
	return r.save(path)
}

func wait(ctx context.Context, until time.Time) bool {
	if d := time.Until(until); d > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
		}
	}
	return ctx.Err() == nil
}

// deliver returns a caller receipt, a body-free status summary and whether
// the key is settled. A transient read failure leaves the attempt on disk.
func (s *Sender) deliver(ctx, signIn context.Context, path string, r *record, chat, text, expected string) (Receipt, string, bool) {
	backoff := time.Second
	retryAt := s.next
	for attempts := 0; ; {
		if !wait(ctx, retryAt) {
			out := canceled(signIn)
			return out, out.Reason, signIn.Err() != nil
		}
		// A renewal can itself discover a lapse. Its account lookup and
		// notice must be able to finish after the sign-in is canceled.
		tok, err := s.source.Token(s.service)
		if ctx.Err() != nil {
			continue
		}
		if err != nil {
			return failure("transient", "the key holder could not supply a Graph token"), "token unavailable", false
		}
		account := s.Account(ctx)
		if account == "" {
			return failure("transient", "cannot identify the Teams account"), "account unavailable", false
		}
		if (expected != "" && expected != account) || (r.Account != "" && r.Account != account) {
			return failure("permanent", "this message belongs to another Teams account"), "account mismatch", false
		}
		r.Account = account
		if !r.Attempt.IsZero() {
			id, err := graph.Find(ctx, s.base, tok, chat, account, text, r.Attempt)
			if ctx.Err() != nil {
				continue
			}
			if err != nil {
				return failure("transient", err.Error()), "cannot verify delivery", false
			}
			if id != "" {
				return Receipt{Delivered: true, MessageID: id}, "", true
			}
			if attempts >= 3 {
				return failure("transient", "Graph did not confirm delivery; retry with the same key"), "delivery unconfirmed", false
			}
		}
		if r.Attempt.IsZero() {
			r.Attempt = time.Now().UTC().Truncate(time.Millisecond)
		}
		if err := s.save(path, *r); err != nil {
			return storageFailure, storageFailure.Reason, false
		}
		if ctx.Err() != nil {
			continue
		}
		result := graph.Post(ctx, s.base, tok, chat, text)
		// Measure from the answer so even variable network latency cannot
		// compress adjacent writes at the service.
		s.next = time.Now().Add(time.Second)
		switch {
		case result.ID != "":
			return Receipt{Delivered: true, MessageID: result.ID}, "", true
		case result.Status == 429:
			r.Attempt = time.Time{} // a definite refusal, no reconciliation needed
			retryAt = time.Now().Add(max(time.Second, result.RetryAfter))
		case result.Status >= 400 && result.Status < 500:
			summary := fmt.Sprintf("Graph HTTP %d", result.Status)
			reason := strings.TrimSpace(summary + " " + result.Code + " " + result.Message)
			kind := "permanent"
			switch result.Status {
			case 401, 403:
				kind = "auth"
			case 404:
				kind = "not_found"
			}
			return failure(kind, reason), summary, true
		default:
			attempts++
			retryAt = time.Now().Add(backoff)
			backoff *= 2
		}
	}
}
