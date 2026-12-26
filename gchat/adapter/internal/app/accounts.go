package app

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gchat-adapter/internal/accounts"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/inbound"
)

// self is what this service says of itself to the city's other Google Chat
// services. A setting reload can change it, so it is read each time.
func (a *application) self() accounts.Account {
	cfg := a.s.Config()
	self := accounts.Account{Name: cfg.Identity().Name, Subscription: cfg.Secrets.Subscription}
	if a.waits && !a.ran {
		self.Idle = accounts.Waiting
	}
	self.Heard, self.Free = a.hears(time.Now())
	if c := a.chatClient.Load(); c != nil {
		self.UserID = c.IdentityUserID()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if self.UserID == "" {
		self.UserID = a.l.IdentityUserID
	}
	for name, space := range a.l.Spaces {
		self.Spaces = append(self.Spaces, name)
		wake := config.WakePolicy(space.Wake)
		if wake == "" {
			wake = cfg.Wake(name)
		}
		if space.Kind != "dm" && wake == config.WakeMentions {
			self.Mentions = append(self.Mentions, name)
		}
	}
	return self
}

// hand is told when this service takes a line in hand, one that arrives or one
// on its way to gc, and when it has none any more.
func (a *application) hand(in bool) {
	a.handMu.Lock()
	defer a.handMu.Unlock()
	a.inHand, a.free = time.Time{}, time.Time{}
	if in {
		a.inHand = time.Now()
	}
}

// hears is what this service says of itself to the other one: when it was last
// ready for a line, and since when it has had none in hand, on end. It is asked
// at every look, also while the service is signed out or a delivery hangs, so
// the first does not move then. That one goes by half minutes, and the file is
// not written at every look.
func (a *application) hears(now time.Time) (heard, free time.Time) {
	a.handMu.Lock()
	defer a.handMu.Unlock()
	switch {
	case a.s.Health().State != "ready":
		a.free = time.Time{}
	case !a.inHand.IsZero():
		a.heard = a.inHand
	default:
		a.heard = now
		if a.free.IsZero() {
			a.free = now
		}
	}
	return a.heard.UTC().Truncate(min(6*a.accountsTick(), 30*time.Second)), a.free.UTC()
}

// alone is how far back the first service writes down what it did before it met
// a second one: more than the hour a first read of a room can reach back, and
// mostly short enough to be done while the second one waits. If it is not, that
// one stops and tries again.
const alone = 24 * time.Hour

// announce also writes down, once the shared folder is there, what the first
// service wrote and told while it was alone. A second one goes on only after
// the first one's file says that it is ready, so it repeats none of it.
func (a *application) announce() error {
	a.announceMu.Lock() // nobody writes the file while the past is written down
	defer a.announceMu.Unlock()
	if a.accounts.Alone() {
		a.met = false
	} else if a.accounts.First() && !a.met {
		a.met = true
		// It is here, and not ready: what it writes down now is not the word of
		// a service that is gone.
		self := a.self()
		if !a.ran {
			self.Idle = accounts.Waiting
		}
		_ = a.accounts.Announce(self) // a folder that cannot be written is said below
		a.mu.Lock()
		kept := inbound.Kept(a.l, time.Now().Add(-alone))
		a.mu.Unlock()
		for _, message := range kept {
			a.accounts.Wrote(message, "", time.Time{})
		}
	}
	return a.clash(a.accounts.Announce(a.self()))
}

// meetAccounts runs before a service registers with gc or asks Google
// anything. A second service gives the first one a moment to answer, because
// two services with one account name would take each other's callback at gc.
func (a *application) meetAccounts(ctx context.Context) error {
	// After a restart its file still says that it hears, and a line for it is
	// left to it meanwhile. Its past stands in the folder already.
	defer func() { a.ran = false }()
	a.waits = !a.accounts.First()
	if err := a.announce(); err != nil || !a.waits {
		return err
	}
	// Its file can be from before a roll back to an older adapter.
	met := func() bool {
		return slices.ContainsFunc(a.accounts.Peers(), func(p accounts.Account) bool { return p.Service == accounts.DefaultService && p.Runs() })
	}
	if _, err := os.Stat(filepath.Join(a.cfg.City, ".gc", "services", accounts.DefaultService)); err != nil {
		met = func() bool { return true } // alone in this city
	}
	for deadline := time.Now().Add(2 * a.accountsTick()); !met() && time.Now().Before(deadline); {
		if sleep(ctx, 50*time.Millisecond) != nil {
			return nil
		}
	}
	if !met() && runs(filepath.Join(a.cfg.City, ".gc", "services", accounts.DefaultService, "state.json.lock")) {
		return accounts.Refuse("the service %s answers but does not say its account: it is still starting, or it runs an adapter from before second accounts, which would tell every message again. This service tries again; if this line stays, restart the first with gc service restart %s", accounts.DefaultService, accounts.DefaultService)
	}
	a.waits = false
	return a.announce()
}

// runs reports whether an adapter answers on the socket its state lock names.
func runs(lock string) bool {
	data, err := os.ReadFile(lock)
	socket := strings.TrimSpace(string(data))
	if err != nil || socket == "" {
		return false
	}
	c, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// keepAnnounced lives as long as the service, also while it is not signed in.
func (a *application) keepAnnounced(ctx context.Context, clash chan<- error) {
	t := time.NewTicker(a.accountsTick())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-a.turnedReady:
		}
		if err := a.announce(); err != nil {
			clash <- err
			return
		}
	}
}

// clash stops a second service that shares what each needs for itself. The
// first service goes on: it was there before, and the city depends on it. A
// folder that cannot be written now stops nobody.
func (a *application) clash(err error) error {
	if err == nil {
		a.clashWarned.Store(false)
		return nil
	}
	var setting *accounts.SettingError
	if errors.As(err, &setting) && !a.accounts.First() {
		if setting.User {
			a.forgetUser()
		}
		return err
	}
	if !a.clashWarned.Swap(true) {
		a.log.Warn("the city's Google Chat accounts are not in order", "operation", "accounts", "error", err)
	}
	return nil
}

// forgetUser takes the other account's Google user out of this one's state. It
// would be read at the next start, before the credential, and refuse a service
// that has been signed in as its own user since.
func (a *application) forgetUser() {
	if !a.loaded.Load() {
		return
	}
	state := a.settings().Endpoints.StateFile // before the ledger's lock: the server has its own
	a.mu.Lock()
	defer a.mu.Unlock()
	a.chatClient.Store(nil) // the state saved at the end asks it for the user
	a.l.IdentityUserID, a.l.IdentitySeed, a.l.IdentityDomainID = "", "", ""
	if err := a.l.Save(state); err != nil {
		a.log.Warn("the other account's user stays in the state file; this service is refused until it is out", "operation", "accounts")
	}
}

func (a *application) accountsTick() time.Duration {
	if a.opts.accountsTick != 0 {
		return a.opts.accountsTick
	}
	return 5 * time.Second
}
