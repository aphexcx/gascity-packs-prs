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

// alone is how far back the first service writes down what it did before it met
// a second one: more than the hour a first read of a room can reach back, and
// short enough to be done while the second one waits.
const alone = 24 * time.Hour

// announce also writes down, when the first service meets a second one, what
// it wrote and told while it was alone. The second one goes on only after it
// has seen the first one's file, so it repeats none of it.
func (a *application) announce() error {
	a.announceMu.Lock() // nobody writes the file while the past is written down
	defer a.announceMu.Unlock()
	peers := a.accounts.Peers()
	if len(peers) != 0 && a.accounts.First() && !a.met {
		a.met = true
		a.mu.Lock()
		kept := inbound.Kept(a.l, time.Now().Add(-alone))
		a.mu.Unlock()
		for _, message := range kept {
			a.accounts.Wrote(message, "", time.Time{}, peers)
		}
	} else if len(peers) == 0 {
		a.met = false
	}
	return a.clash(a.accounts.Announce(a.self()))
}

// meetAccounts runs before a service registers with gc or asks Google
// anything. A second service gives the first one a moment to answer, because
// two services with one account name would take each other's callback at gc.
func (a *application) meetAccounts(ctx context.Context) error {
	if err := a.announce(); err != nil || a.accounts.First() {
		return err
	}
	if _, err := os.Stat(filepath.Join(a.cfg.City, ".gc", "services", accounts.DefaultService)); err != nil {
		return nil // alone in this city
	}
	met := func() bool {
		return slices.ContainsFunc(a.accounts.Peers(), func(p accounts.Account) bool { return p.Service == accounts.DefaultService })
	}
	for deadline := time.Now().Add(2 * a.accountsTick()); !met() && time.Now().Before(deadline); {
		if sleep(ctx, 50*time.Millisecond) != nil {
			return nil
		}
	}
	if !met() && runs(filepath.Join(a.cfg.City, ".gc", "services", accounts.DefaultService, "state.json.lock")) {
		return accounts.Refuse("the service %s answers but does not say its account: it is still starting, or it runs an adapter from before second accounts, which would tell every message again. This service tries again; if this line stays, restart the first with gc service restart %s", accounts.DefaultService, accounts.DefaultService)
	}
	return a.clash(a.accounts.Announce(a.self()))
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
	for sleep(ctx, a.accountsTick()) == nil {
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
		return err
	}
	if !a.clashWarned.Swap(true) {
		a.log.Warn("the city's Google Chat accounts are not in order", "operation", "accounts", "error", err)
	}
	return nil
}

func (a *application) accountsTick() time.Duration {
	if a.opts.accountsTick != 0 {
		return a.opts.accountsTick
	}
	return 5 * time.Second
}
