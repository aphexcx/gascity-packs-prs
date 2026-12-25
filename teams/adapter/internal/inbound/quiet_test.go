package inbound

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"teams-adapter/internal/config"
	"teams-adapter/internal/keyholder"
	"teams-adapter/internal/token"
)

// holder is the box's key holder on the bubble's clock. It keeps one token
// and takes a new one when five minutes or less are left of it.
type holder struct {
	mu     sync.Mutex
	ends   time.Time
	life   time.Duration
	minted map[string]time.Time // when each token was first handed out
}

func (h *holder) Token(context.Context, []string) (keyholder.Token, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if time.Until(h.ends) <= 5*time.Minute {
		h.ends = time.Now().Add(h.life)
	}
	name := strconv.FormatInt(h.ends.UnixMilli(), 10)
	if _, ok := h.minted[name]; !ok {
		h.minted[name] = time.Now()
	}
	return keyholder.Token{AccessToken: name, ExpiresAt: h.ends}, nil
}

func (h *holder) Info(context.Context) (keyholder.Info, error) {
	yes := true
	return keyholder.Info{SignedIn: &yes, ClientID: "our-app", Tenant: "local", SubjectID: "self"}, nil
}

type confirmation struct {
	at    time.Time
	token string
}

// quiet is a Microsoft that stops storing notices when the token of the last
// good POST or PATCH has ended, or an hour after that call, and starts again
// at the next good one. The real reader and the real token source run against
// it, on the fake clock of a synctest bubble.
type quiet struct {
	*fixture
	holder    *holder
	until     time.Time
	confirmed []confirmation
	tried     []time.Time
	hang      string // Microsoft takes this call and never answers
	lines     int
	stop      func()
}

// RoundTrip answers without a network, so that the bubble's clock can move.
func (q *quiet) RoundTrip(req *http.Request) (*http.Response, error) {
	event := req.Method + " " + req.URL.Path
	rec := httptest.NewRecorder()
	if event == "GET /v1/wake" {
		rec.WriteHeader(http.StatusServiceUnavailable) // the safety read alone
		return rec.Result(), nil
	}
	if event == q.hang {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	q.now = time.Now()
	q.serve(rec, req)
	if event == create || event == renew {
		q.tried = append(q.tried, time.Now())
		if rec.Code == http.StatusOK {
			name := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
			ms, err := strconv.ParseInt(name, 10, 64)
			if err != nil {
				q.t.Error("not a token of the key holder")
			}
			q.confirmed = append(q.confirmed, confirmation{time.Now(), name})
			q.until = time.UnixMilli(ms)
			if hour := time.Now().Add(time.Hour); hour.Before(q.until) {
				q.until = hour
			}
		}
	}
	return rec.Result(), nil
}

// inQuiet runs a test in a bubble whose first token has first left to live.
func inQuiet(t *testing.T, first, life time.Duration, test func(*quiet)) {
	t.Helper()
	before := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = before })
	signer, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	synctest.Test(t, func(t *testing.T) {
		q := &quiet{fixture: &fixture{t: t, signer: signer}, holder: &holder{ends: time.Now().Add(first), life: life, minted: map[string]time.Time{}}}
		http.DefaultTransport = q
		q.src = token.New(q.holder, token.Options{Scopes: keyholder.GraphScopes})
		dir := t.TempDir()
		q.cfg = config.Config{StateFile: filepath.Join(dir, "state.json"), GraphBase: "https://graph.invalid", GatewayURL: "https://ingress.invalid",
			Credential: filepath.Join(dir, "credential"), City: "test", GCBase: "https://gc.invalid", Owners: filepath.Join(dir, "owners.json")}
		must(t, Enroll(t.Context(), q.cfg, "one-time", "box"))
		q.start()
		defer func() { q.stop() }()
		test(q)
	})
}

// start begins the service as serve does: the token source and the reader.
func (q *quiet) start() {
	q.restart()
	q.r.now = time.Now
	ctx, cancel := context.WithCancel(context.Background())
	var done sync.WaitGroup
	done.Go(func() { q.src.Run(ctx) })
	done.Go(func() { q.r.Run(ctx) })
	q.stop = func() { cancel(); done.Wait() }
	q.pass(0)
}

// pass lets the service run for d and leaves it at rest.
func (q *quiet) pass(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
	q.now = time.Now()
}

func (q *quiet) hears() bool { return time.Now().Before(q.until) }

// line is somebody writing into the chat. Microsoft keeps it in the chat's
// history, and tells the box only while it is not quiet.
func (q *quiet) line() {
	q.lines++
	m := q.message(strconv.Itoa(q.lines))
	q.messages = append(q.messages, m)
	if q.hears() {
		q.notice(q.lines, m, "created")
	}
}

// arrived lists the lines gc got, in order.
func (q *quiet) arrived() (ids []string) {
	for _, m := range q.sent {
		item, _, _ := strings.Cut(m["provider_message_id"].(string), "#")
		ids = append(ids, strings.TrimPrefix(item, "teams:"+chat+"/"))
	}
	return ids
}

func numbers(n int) (ids []string) {
	for i := range n {
		ids = append(ids, strconv.Itoa(i+1))
	}
	return ids
}

// words is the status as gc teams status --json shows it.
func (f *fixture) words() map[string]any {
	f.t.Helper()
	data, err := json.Marshal(f.r.Status())
	must(f.t, err)
	var out map[string]any
	must(f.t, json.Unmarshal(data, &out))
	return out
}

// The key holder hands out its own token near its end, so the first one has
// 17 minutes left.
func TestEveryLineOfThreeHoursArrives(t *testing.T) {
	inQuiet(t, 17*time.Minute, 70*time.Minute, func(q *quiet) {
		for range 9 {
			q.pass(20 * time.Minute)
			if !q.hears() {
				t.Errorf("Microsoft was quiet %v after the start", q.now.Sub(q.r.s.Started))
			}
			q.line()
		}
		q.pass(6 * time.Minute)
		if got := q.arrived(); !slices.Equal(got, numbers(9)) {
			t.Errorf("of nine lines in three hours gc got %v", got)
		}
	})
}

func TestRenewsWithEveryNewToken(t *testing.T) {
	inQuiet(t, 17*time.Minute, 70*time.Minute, func(q *quiet) {
		q.pass(3 * time.Hour)
		if len(q.holder.minted) != 4 {
			t.Fatalf("the key holder handed out %d tokens", len(q.holder.minted))
		}
		for name, at := range q.holder.minted {
			i := slices.IndexFunc(q.confirmed, func(c confirmation) bool { return c.token == name })
			if i < 0 {
				t.Errorf("Microsoft never heard of the token of %v after the start", at.Sub(q.confirmed[0].at))
			} else if late := q.confirmed[i].at.Sub(at); late > time.Minute {
				t.Errorf("a new token waited %v for its renewal", late)
			}
		}
	})
}

func TestRenewsByTheClock(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		q.pass(3 * time.Hour)
		last := q.confirmed[0].at
		for _, c := range append(q.confirmed[1:], confirmation{at: time.Now()}) {
			if wait := c.at.Sub(last); wait > 30*time.Minute {
				t.Errorf("%v without a renewal", wait)
			}
			last = c.at
		}
		if n := len(q.confirmed); n > 8 || q.count(create) != 1 {
			t.Errorf("%d calls in three hours, %d of them POST", n, q.count(create))
		}
	})
}

// A restart knows when Microsoft last heard from the box, and with which
// token.
func TestRestartKnowsTheLastRenewal(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		q.pass(40 * time.Minute) // 11 minutes after a renewal
		q.stop()
		n := len(q.confirmed)
		q.start()
		q.pass(10 * time.Minute)
		if len(q.confirmed) != n {
			t.Error("a restart alone sent a renewal")
		}
		q.stop()
		q.pass(time.Hour)
		q.start()
		q.pass(time.Second)
		if len(q.confirmed) != n+1 || q.count(create) != 1 {
			t.Errorf("a start after an hour away made %d calls", len(q.confirmed)-n)
		}
	})
}

// Microsoft answers 503 for ten minutes. The tries come one a cycle, and the
// service keeps on until one is good.
func TestFailedRenewalIsTriedOnceACycle(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		q.pass(25 * time.Minute)
		q.fail, q.tried = renew, nil
		q.pass(15 * time.Minute)
		q.line()
		q.pass(time.Minute)
		if got := q.arrived(); !slices.Equal(got, numbers(1)) {
			t.Errorf("during the failure gc got %v", got)
		}
		if n := len(q.tried); n < 10 || n > 26 {
			t.Errorf("%d tries in about twelve minutes", n)
		}
		for i := 1; i < len(q.tried); i++ {
			if q.tried[i].Sub(q.tried[i-1]) < 30*time.Second {
				t.Errorf("two tries within %v", q.tried[i].Sub(q.tried[i-1]))
			}
		}
		q.fail, q.tried = "", nil
		q.pass(5 * time.Minute)
		if len(q.tried) != 1 {
			t.Errorf("%d calls after Microsoft was back", len(q.tried))
		}
	})
}

func TestSilentMicrosoftDoesNotHoldUpTheReading(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		q.pass(25 * time.Minute)
		q.hang = renew
		q.pass(10 * time.Minute)
		q.line()
		q.pass(time.Minute + 5*time.Second)
		if got := q.arrived(); !slices.Equal(got, numbers(1)) || q.words()["renewal_failure"] != "no answer" {
			t.Errorf("gc got %v, status %v", got, q.words())
		}
	})
}

// The date Microsoft grants stays near the end. The renewals do not become
// more frequent than the reader's own five minutes.
func TestShortDateIsNoStormOfRenewals(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		q.grant = time.Hour
		q.pass(2 * time.Hour)
		if n := len(q.confirmed); n < 4 || n > 25 {
			t.Errorf("%d calls in two hours", n)
		}
	})
}

func TestFailedRenewalDoesNotStopTheReading(t *testing.T) {
	for name, tc := range map[string]struct {
		code int
		want string
	}{"503": {503, "HTTP 503"}, "429": {429, "HTTP 429"}, "no answer": {0, "no answer"}} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.now = f.now.Add(22 * time.Hour) // two hours or less are left
			f.fail, f.failCode = renew, tc.code
			if tc.code == 0 {
				f.fail = ""
				f.drop = renew
			}
			f.events = nil
			f.notice(1, f.message("41"), "created")
			f.notice(2, f.message("42"), "created")
			// Microsoft asks in the same inbox. That is no second try.
			f.lifecycle(3, "reauthorizationRequired")
			if err := f.r.cycle(t.Context()); err != nil {
				t.Errorf("a failed renewal ended the cycle: %v", err)
			}
			if len(f.sent) != 2 || len(f.rows) != 0 || f.count(renew) != 1 {
				t.Errorf("delivered %d of 2, left %d rows, tried %d times", len(f.sent), len(f.rows), f.count(renew))
			}
			s := f.words()
			if s["renewal_failure"] != tc.want || s["renewal_failed_at"] != f.now.Format(time.RFC3339) || s["retrying"] != true {
				t.Errorf("the status says %v", s)
			}
			if strings.Contains(f.log.String(), "private") || !strings.Contains(f.log.String(), tc.want) {
				t.Errorf("log %s", f.log.String())
			}
			// The next cycle tries again, also in a new process, although
			// Microsoft's request is acknowledged.
			f.restart()
			f.now = f.now.Add(30 * time.Second)
			failed := f.now.Add(-30 * time.Second).Format(time.RFC3339)
			f.fail, f.drop, f.events = "", "", nil
			f.poll()
			f.poll()
			s = f.words()
			if f.count(renew) != 1 || s["retrying"] != false || s["last_confirmed"] != f.now.Format(time.RFC3339) || s["renewal_failed_at"] != failed {
				t.Errorf("after Microsoft was back: %d tries, status %v", f.count(renew), s)
			}
		})
	}
}

// Every request to confirm is answered, by one PATCH for those that waited
// together, and never by /reauthorize.
func TestAnswersEveryRequestToConfirm(t *testing.T) {
	f := setup(t)
	id := 0
	for i := range 3 {
		f.now = f.now.Add(time.Minute)
		f.events = nil
		for range i + 1 {
			id++
			f.lifecycle(id, "reauthorizationRequired")
		}
		f.poll()
		if f.count(renew) != 1 || f.count(create) != 0 || len(f.rows) != 0 {
			t.Errorf("%d requests: %d PATCH, %d POST, %d rows left", i+1, f.count(renew), f.count(create), len(f.rows))
		}
		if got := f.words()["last_confirmed"]; got != f.now.Format(time.RFC3339) {
			t.Errorf("last confirmed %v", got)
		}
	}
	for _, e := range f.events {
		if strings.Contains(e, "reauthorize") {
			t.Errorf("sent %s", e)
		}
	}
}

// The subscription is gone at Microsoft's although its date is not reached.
func TestRenewalOfAMissingSubscriptionReplacesIt(t *testing.T) {
	f := setup(t)
	f.now = f.now.Add(31 * time.Minute)
	f.fail, f.failCode, f.events = renew, 404, nil
	f.poll()
	if f.count(renew) != 1 || f.count(create) != 1 {
		t.Fatal(fmt.Sprint(f.events))
	}
}
