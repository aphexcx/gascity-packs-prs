// Package inbound reads the Teams gateway and hands verified messages to gc.
// One goroutine owns the complete durable state. Status publishes a snapshot.
package inbound

import (
	"context"
	"crypto/rsa"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"teams-adapter/internal/config"
	"teams-adapter/internal/token"
)

type Status struct {
	Enabled     bool      `json:"enabled"`
	Gateway     string    `json:"gateway"` // the origin of the ingress this service speaks to; "" is no address
	Enrolled    bool      `json:"enrolled"`
	Expires     time.Time `json:"expires,omitzero"`
	Confirmed   time.Time `json:"last_confirmed,omitzero"`    // the last good POST or PATCH
	FailedAt    time.Time `json:"renewal_failed_at,omitzero"` // the last failed one
	Failure     string    `json:"renewal_failure,omitempty"`
	NotHearing  string    `json:"not_hearing,omitempty"`      // why, in plain words
	Since       time.Time `json:"not_hearing_since,omitzero"` // when it is known
	LastNotice  time.Time `json:"last_notice,omitzero"`
	LastAck     time.Time `json:"last_ack,omitzero"`
	Held        int       `json:"held"`
	Dropped     int       `json:"dropped"`
	Waiting     int       `json:"waiting"`     // messages gc is still working on
	Kept        int       `json:"kept"`        // chats with a message gc holds
	Unconfirmed int       `json:"unconfirmed"` // gc cannot say whether they were read
	Rejected    int       `json:"rejected"`    // not delivered, or a notice that failed a check
	Stalled     bool      `json:"retrying"`
	lost        string    // why no message is read, in plain words
	thrown      drops
}

// pause is the longest wait before the next read. A wake can end it sooner.
func (s Status) pause() time.Duration {
	if s.Stalled || s.Waiting+s.Kept > 0 {
		return 30 * time.Second
	}
	return 5 * time.Minute
}

type Reader struct {
	cfg              config.Config
	source           *token.Source
	log              *slog.Logger
	path, me, bearer string
	account          token.Account // as the key holder reports it
	domain, company  string        // the domain it names, if it is one, and the company's id
	lost             string        // why no message is read, in plain words
	unanswered       unanswered
	registered       bool
	wait             time.Duration // what Microsoft's last refusal asked for
	now              func() time.Time
	up               func() time.Duration // how long this process has run, whatever the clock says
	mark             atomic.Int64         // up at the last good POST or PATCH
	top              int64                // the highest row that was read from the inbox
	answered         int64                // top at the last good POST or PATCH, -1 before the first one of this process
	relist           time.Duration        // no list of chats before up is this, after one that failed
	asks             chan chan Resubscribed
	ask              chan Resubscribed // whom this cycle has to answer
	isRoot           func(fs.FileInfo) bool
	sync             func(*os.File) error // tests of many hours leave it out
	s                state
	key              *rsa.PrivateKey
	keys             keySet
	signIn           string // the base address of Microsoft's sign-in service
	mu               sync.Mutex
	status           Status
}

func New(cfg config.Config, source *token.Source, log *slog.Logger) *Reader {
	start := time.Now()
	return &Reader{cfg: cfg, source: source, log: log, now: time.Now, up: func() time.Duration { return time.Since(start) },
		answered: -1, asks: make(chan chan Resubscribed), isRoot: ownedByRoot, sync: (*os.File).Sync,
		path: filepath.Join(filepath.Dir(cfg.StateFile), "inbound.json"), keys: keySet{endpoint: signingKeys}, signIn: signInService, lost: unsettled,
		status: Status{Enabled: cfg.GatewayURL != "" && cfg.Credential != "", Gateway: origin(cfg.GatewayURL), lost: unsettled}}
}

const hasEnded = "The subscription with Microsoft has ended and there is no new one yet; messages may not arrive"

// Status is worked out when it is asked for, so that a reader at a standstill
// does not go on saying that it hears.
func (r *Reader) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.status
	st.NotHearing, st.Since = "", time.Time{}
	switch {
	case st.Enabled && st.lost != "":
		// Before the enrolment too: such a box could not hear after it.
		st.NotHearing = st.lost
	case !st.Enabled || !st.Enrolled:
	case st.thrown.Count > 0:
		st.NotHearing, st.Since = st.thrown.String(), st.thrown.Since
		if !st.Expires.After(r.now()) {
			st.NotHearing += ". " + hasEnded
		}
	case st.Confirmed.IsZero():
		st.NotHearing = "Microsoft has not confirmed a subscription yet; messages may not arrive"
	case !st.Expires.After(r.now()):
		// However fresh the last good call is.
		st.NotHearing = hasEnded
		st.Since = st.Expires
	case st.Confirmed.After(r.now()):
		st.NotHearing = "The box's clock was set back, so the age of Microsoft's last confirmation is not known; messages may not arrive"
	case r.silent(st.Confirmed):
		st.NotHearing = "Microsoft has not confirmed the subscription since " + st.Confirmed.Format(time.RFC3339) + "; messages may not arrive"
		st.Since = st.Confirmed.Add(quietAfter)
	}
	return st
}

func (r *Reader) cycle(ctx context.Context) (err error) {
	st := r.Status()
	if !st.Enabled {
		return nil
	}
	show := func() {
		st.Confirmed, st.FailedAt, st.Failure = r.s.Confirmed, r.s.RenewalFailed, r.s.RenewalFailure
		st.LastNotice, st.LastAck, st.Expires = r.s.LastNotice, r.s.LastAck, r.s.Expires
		st.Waiting, st.Kept, st.Unconfirmed = len(r.s.Waiting), len(r.s.Kept), r.s.Unconfirmed
		st.lost, st.thrown = r.lost, r.s.Foreign.all()
		st.Rejected = 0
		for reason, count := range r.s.Drops {
			// Nobody lost the box's own answers or Teams' system events.
			if reason != "self" && reason != "system event" {
				st.Rejected += count
			}
		}
		r.mu.Lock()
		r.status = st
		r.mu.Unlock()
	}
	defer func() {
		st.Stalled = err != nil || r.s.Owed || r.wanted()
		show()
		r.reply(Resubscribed{Reason: "the service could not begin, so nothing was changed. gc teams status and the service's log say more"})
	}()
	cred, err := credential(r.cfg)
	st.Enrolled = err == nil
	if err != nil {
		return err
	}
	if r.bearer != cred {
		r.registered = false
		r.bearer = cred
	}
	if err = r.load(); err != nil {
		return err
	}
	// The rest of a first cycle can take a minute. The status says at once
	// that the box is enrolled, and when it was last confirmed.
	show()
	if !validBase(r.cfg.GCBase) || r.cfg.City == "" {
		return errRemote
	}
	if err = r.tell(r.identify(ctx)); err != nil {
		return err
	}
	if r.ask != nil {
		if err = r.resubscribe(ctx); err != nil {
			return err
		}
	}
	if err = r.maintain(ctx); err != nil {
		return err
	}
	show()
	if r.now().Sub(r.s.LastRead) > 4*time.Hour && !r.s.LastGap.After(r.s.LastRead) {
		r.s.Gap = true
	}
	if err = r.drain(ctx); err != nil {
		return err
	}
	if err = r.retire(ctx); err != nil {
		return err
	}
	r.s.LastRead = r.wall()
	if err = r.save(); err != nil {
		return err
	}
	var stats struct{ Held, Dropped int }
	if err = r.gateway(ctx, "GET", "status", nil, &stats); err != nil {
		return err
	}
	st.Held, st.Dropped = stats.Held, stats.Dropped
	return nil
}

// enrollment waits for the file that gc teams enroll writes while the service
// runs, so that no restart is needed. It is empty only when ctx ends first.
func (r *Reader) enrollment(ctx context.Context) string {
	for {
		if cred, err := credential(r.cfg); err == nil {
			return cred
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(2 * time.Second):
		}
	}
}

// await waits for the enrolment. Meanwhile it looks for the company, so that
// the status says before anybody enrols the box that it could not hear. The
// look never holds the enrolment up: what people write is read from then on.
func (r *Reader) await(ctx context.Context) {
	look, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for look.Err() == nil {
			// The account comes with the key holder's first answer.
			if st := r.source.Status(); st.Tenant != "" || st.State == token.Ready {
				_ = r.tell(r.findCompany(look, st.Tenant))
			}
			select {
			case <-look.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}()
	r.enrollment(ctx)
	stop()
	<-done
}

func (r *Reader) Run(ctx context.Context) {
	if !r.Status().Enabled {
		return
	}
	wake := make(chan struct{}, 1)
	go r.listen(ctx, wake)
	for ctx.Err() == nil {
		err := r.cycle(ctx)
		if !r.Status().Enrolled {
			r.log.Info("Teams inbound waits for gc teams enroll")
			r.await(ctx)
			continue
		}
		if err != nil {
			r.log.Warn("Teams inbound will retry")
		}
		r.rest(ctx, wake)
	}
}

// rest waits for the next cycle: a wake, the pause, somebody who asks for a new
// subscription, or a renewal or another reading of a new chat that is due. One
// that has failed waits for the pause.
func (r *Reader) rest(ctx context.Context, wake <-chan struct{}) {
	pause := time.After(r.Status().pause())
	ticker := time.NewTicker(look)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			return
		case r.ask = <-r.asks:
			return
		case <-pause:
			return
		case <-ticker.C:
			if !r.Status().Stalled && (r.due() || r.again()) {
				return
			}
		}
	}
}

func (r *Reader) listen(ctx context.Context, wake chan<- struct{}) {
	for ctx.Err() == nil {
		r.socket(ctx, r.enrollment(ctx), wake)
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

// The ingress speaks application-level text ping/pong. A missing pong or
// a disabled wake endpoint leaves the independent safety read in place.
func (r *Reader) socket(ctx context.Context, cred string, wake chan<- struct{}) {
	endpoint := "ws" + strings.TrimPrefix(r.cfg.GatewayURL, "http") + "/v1/wake"
	dial, cancel := context.WithTimeout(ctx, 15*time.Second)
	conn, _, err := websocket.Dial(dial, endpoint, &websocket.DialOptions{
		HTTPClient: httpClient, HTTPHeader: http.Header{"Authorization": {"Bearer " + cred}},
	})
	cancel()
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(32)
	signal := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	signal()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			if conn.Write(ctx, websocket.MessageText, []byte("ping")) != nil {
				stop()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	for ctx.Err() == nil {
		read, cancelRead := context.WithTimeout(ctx, time.Minute)
		kind, msg, err := conn.Read(read)
		cancelRead()
		if err != nil || kind != websocket.MessageText {
			return
		}
		switch string(msg) {
		case "wake":
			signal()
		case "pong":
		default:
			return
		}
	}
}
