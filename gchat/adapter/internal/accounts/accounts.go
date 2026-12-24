// Package accounts lets the Google Chat services of one city know each other.
//
// A city can run a second Google Chat account as a second service (the pack
// gchat-2). The two processes share one folder, <city>/.gc/gchat-accounts:
//
//	SERVICE.json              what each service says of itself (Account)
//	told/SPACE/MESSAGE        the service that tells the city of a message
//	spoke/SPACE/THREAD        the service whose account last wrote in a thread
//
// It holds names and ids, never a secret, a text or an address. The first
// service (DefaultService) makes and writes nothing until a second one has
// put its own file there, so a city with one account has no such folder.
package accounts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// DefaultService is the service of the gchat pack itself.
const DefaultService = "gchat"

const (
	// refresh is how often a service touches its file; a file older than
	// stale belongs to a service that is not running.
	refresh = 30 * time.Second
	stale   = 2 * time.Minute
	// yieldFor is how long a message waits for the account it is meant for.
	// An account that let one wait run out is not waited for again for quiet.
	yieldFor = 3 * time.Second
	quiet    = time.Minute
	step     = 50 * time.Millisecond
	// keep bounds the told and spoke files. The first edit of an older
	// message is told by whichever service sees it first.
	keep = 30 * 24 * time.Hour
)

var (
	serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	accountName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	// resource is a message or a thread; its two ids are file names here.
	resource = regexp.MustCompile(`^spaces/([A-Za-z0-9_-]+)/(?:messages|threads)/([A-Za-z0-9_-][A-Za-z0-9._-]*)$`)
)

// Account is what one service says of itself.
type Account struct {
	Service      string   `json:"service"`
	Name         string   `json:"account"`
	UserID       string   `json:"user_id,omitempty"` // users/ID, once Google has said it
	Subscription string   `json:"subscription"`
	Spaces       []string `json:"spaces"`

	seen time.Time
}

// Book is one service's view of the shared folder.
type Book struct {
	dir, service string
	now          func() time.Time
	warn         func(string)

	mu       sync.Mutex
	written  []byte
	writtenT time.Time
	pruned   time.Time
	silent   map[string]time.Time // service: when a wait for it last ran out
}

// Open names the folder; it makes nothing. warn takes a fixed sentence.
func Open(city, service string, warn func(string)) *Book {
	if warn == nil {
		warn = func(string) {}
	}
	if service == "" {
		service = DefaultService
	}
	return &Book{dir: filepath.Join(city, ".gc", "gchat-accounts"), service: service, now: time.Now, warn: warn, silent: map[string]time.Time{}}
}

// First reports whether this is the gchat pack's own service.
func (b *Book) First() bool { return b == nil || b.service == DefaultService }

// SettingError is a setting that two services of one city must not share, or
// a name the shared folder cannot hold. The operator corrects it.
type SettingError struct{ words string }

func (e *SettingError) Error() string { return e.words }

func settingError(format string, args ...any) error {
	return &SettingError{words: fmt.Sprintf(format, args...)}
}

// Peers returns the city's other Google Chat services.
func (b *Book) Peers() []Account {
	if b == nil {
		return nil
	}
	entries, err := os.ReadDir(b.dir)
	if err != nil {
		return nil
	}
	var peers []Account
	for _, entry := range entries {
		service, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || service == b.service || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(b.dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var a Account
		if json.Unmarshal(data, &a) != nil || a.Service != service || !serviceName.MatchString(service) || a.Name == "" {
			continue
		}
		if info, err := os.Stat(path); err == nil {
			a.seen = info.ModTime()
		}
		peers = append(peers, a)
	}
	return peers
}

// Announce writes the service's own file, and reports a setting it shares
// with another service although each needs its own. The first service writes
// nothing while it is alone.
func (b *Book) Announce(self Account) error {
	peers := b.Peers()
	if b.First() && len(peers) == 0 {
		return nil
	}
	if !b.First() && !accountName.MatchString(self.Name) {
		return settingError("the account name %q may hold letters, digits, dot, dash and underscore only", self.Name)
	}
	self.Service = b.service
	slices.Sort(self.Spaces)
	data, err := json.Marshal(self)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if string(data) != string(b.written) || now.Sub(b.writtenT) >= refresh {
		if err := os.MkdirAll(b.dir, 0o700); err != nil {
			return fmt.Errorf("accounts folder: %w", err)
		}
		if err := replace(filepath.Join(b.dir, b.service+".json"), data); err != nil {
			return fmt.Errorf("accounts folder: %w", err)
		}
		b.written, b.writtenT = data, now
	}
	if now.Sub(b.pruned) >= 24*time.Hour {
		b.pruned = now
		b.prune(now.Add(-keep))
	}
	return clash(self, peers)
}

// clash names what two services must not share. gc keeps one callback per
// account id, and Google hands each event of a subscription to one reader.
func clash(self Account, peers []Account) error {
	for _, peer := range peers {
		switch {
		case peer.Name == self.Name:
			return settingError("service %s has the account name %q too; give each service its own identity name", peer.Service, self.Name)
		case peer.Subscription != "" && peer.Subscription == self.Subscription:
			return settingError("service %s reads the same Pub/Sub subscription; give each service its own topic and subscription", peer.Service)
		case peer.UserID != "" && peer.UserID == self.UserID:
			return settingError("service %s is signed in as the same Google user; sign this service in as its own user", peer.Service)
		}
	}
	return nil
}

// Ours reports whether a Chat user is another account of this city.
func Ours(peers []Account, user string) bool {
	return user != "" && slices.ContainsFunc(peers, func(a Account) bool { return a.UserID == user })
}

// Message is what decides who tells the city of it.
type Message struct {
	Name, Thread string
	Tagged       []string // users/ID, everyone the message tags
}

// Tell reports whether this service is the one that tells the city of a
// message, and settles it for good: every later edit, deletion or repeated
// delivery of the message gets the same answer. The account it is meant for
// tells it: the one account it tags, or else the one that last wrote in its
// thread. Otherwise the first to ask does. When the account it is meant for
// does not ask in time, this one tells it. A folder that cannot be written
// never costs a message: then it is told, perhaps twice.
func (b *Book) Tell(ctx context.Context, m Message, self string, peers []Account) (bool, error) {
	space, id, ok := split(m.Name)
	if len(peers) == 0 && b.First() || !ok {
		return true, nil
	}
	path := filepath.Join(b.dir, "told", space, id)
	if teller := b.read(path); teller != "" {
		return b.mine(teller, peers), nil
	}
	if meant := b.meantFor(m, self, peers); meant != nil && !b.isSilent(meant.Service) {
		for deadline := b.now().Add(yieldFor); b.now().Before(deadline); {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(step):
			}
			if teller := b.read(path); teller != "" {
				return b.mine(teller, peers), nil
			}
		}
		b.mu.Lock()
		b.silent[meant.Service] = b.now()
		b.mu.Unlock()
	}
	teller, err := claim(path, b.service)
	if err != nil {
		b.warn("the shared accounts folder cannot be written; a message two accounts see can be told twice")
		return true, nil
	}
	return b.mine(teller, peers), nil
}

// mine also takes over from a service that is no longer in the folder.
func (b *Book) mine(teller string, peers []Account) bool {
	return teller == b.service || !slices.ContainsFunc(peers, func(a Account) bool { return a.Service == teller })
}

// meantFor is the running peer a message is meant for, or nil.
func (b *Book) meantFor(m Message, self string, peers []Account) *Account {
	tagged := 0
	var peer *Account
	if self != "" && slices.Contains(m.Tagged, self) {
		tagged++
	}
	for i := range peers {
		if peers[i].UserID != "" && slices.Contains(m.Tagged, peers[i].UserID) {
			tagged, peer = tagged+1, &peers[i]
		}
	}
	if tagged == 0 {
		if space, thread, ok := split(m.Thread); ok {
			speaker, _, _ := strings.Cut(b.read(filepath.Join(b.dir, "spoke", space, thread)), " ")
			for i := range peers {
				if peers[i].Service == speaker {
					tagged, peer = 1, &peers[i]
				}
			}
		}
	}
	if tagged != 1 || peer == nil || b.now().Sub(peer.seen) > stale {
		return nil
	}
	return peer
}

// Spoke records that this service's account wrote in a thread at a time.
func (b *Book) Spoke(thread string, at time.Time, peers []Account) {
	space, id, ok := split(thread)
	if len(peers) == 0 && b.First() || !ok || at.IsZero() {
		return
	}
	path := filepath.Join(b.dir, "spoke", space, id)
	if _, last, found := strings.Cut(b.read(path), " "); found {
		if t, err := time.Parse(time.RFC3339Nano, last); err == nil && !at.After(t) {
			return
		}
	}
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		err = replace(path, []byte(b.service+" "+at.UTC().Format(time.RFC3339Nano)))
	}
	if err != nil {
		b.warn("the shared accounts folder cannot be written; an untagged answer can go to the other account")
	}
}

func (b *Book) isSilent(service string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	last, ok := b.silent[service]
	return ok && b.now().Sub(last) < quiet
}

func (b *Book) read(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

func (b *Book) prune(before time.Time) {
	for _, kind := range []string{"told", "spoke"} {
		files, _ := filepath.Glob(filepath.Join(b.dir, kind, "*", "*"))
		for _, file := range files {
			if info, err := os.Lstat(file); err == nil && info.Mode().IsRegular() && info.ModTime().Before(before) {
				_ = os.Remove(file)
			}
		}
	}
}

func split(name string) (space, id string, ok bool) {
	m := resource.FindStringSubmatch(name)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// claim writes the service into a new file, whole or not at all, and returns
// what the file holds: this service, or the one that was first.
func claim(path, service string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	tmp, err := temporary(path, []byte(service))
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	if err := os.Link(tmp, path); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	data, err := os.ReadFile(path)
	return string(data), err
}

func replace(path string, data []byte) error {
	tmp, err := temporary(path, data)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// temporary is a private file beside path. Its name starts with a dot: no
// account file, message or thread does.
func temporary(path string, data []byte) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
