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
// put its own file there, so a city with one account has no such folder. From
// then on it writes for as long as the folder is there, also while the second
// one is stopped: that one can come back, and must not tell a message again.
package accounts

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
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
	// An account that let one wait run out is not waited for again for quiet,
	// or until it is seen to tell a message: a backlog must not wait each time.
	yieldFor = 3 * time.Second
	quiet    = 15 * time.Second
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
	// Mentions are the spaces of these whose other messages it leaves alone.
	Mentions []string `json:"mentions,omitempty"`
	// Idle is empty for a service that runs. It is Waiting for a second one
	// until it has met the first, and for the first one while it writes down its
	// past. It is stopped for a second one that was refused or ended with an
	// error: that one keeps its file, by which gc gchat auth --account finds it.
	Idle string `json:"idle,omitempty"`
	// Heard is when the service was last ready for a message, or since when it
	// is at work on the one it has in hand. Free is since when it has had
	// nothing in hand, on end; it is not said while it has. An adapter from
	// before these says neither.
	Heard time.Time `json:"heard,omitzero"`
	Free  time.Time `json:"free,omitzero"`

	seen time.Time
}

const (
	Waiting = "waiting"
	stopped = "stopped"
)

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

// Alone reports whether the city has had this account only: there is no shared
// folder. Then nothing is written.
func (b *Book) Alone() bool {
	if b == nil {
		return true
	}
	if !b.First() {
		return false
	}
	_, err := os.Stat(b.dir)
	return err != nil
}

// SettingError is a setting that two services of one city must not share, or
// a name the shared folder cannot hold. The operator corrects it.
type SettingError struct {
	words string
	// User is set when it is the Google user both are signed in as.
	User bool
}

func (e *SettingError) Error() string { return e.words }

// Refuse makes a SettingError.
func Refuse(format string, args ...any) error {
	return &SettingError{words: fmt.Sprintf(format, args...)}
}

// said returns what a service's file says of it.
func (b *Book) said(service string) (a Account, ok bool) {
	path := filepath.Join(b.dir, service+".json")
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &a) != nil || a.Service != service || !serviceName.MatchString(service) || a.Name == "" {
		return Account{}, false
	}
	if info, err := os.Stat(path); err == nil {
		a.seen = info.ModTime()
	}
	return a, true
}

// Last is what this service's file says of it, also from before a restart.
func (b *Book) Last() Account {
	a, _ := b.said(b.service)
	return a
}

// Peers returns the city's other Google Chat services. A stopped one is among
// them: it still belongs to the city, with its user and with what it told.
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
		if a, ok := b.said(service); ok {
			peers = append(peers, a)
		}
	}
	return peers
}

// Runs reports whether the service has said within the last minutes that it is up.
func (a Account) Runs() bool { return a.Idle == "" && time.Since(a.seen) <= stale }

// Announce writes the service's own file, and reports a setting it shares
// with another service although each needs its own. A second service is then
// refused, and its file says that it is stopped. The first service writes
// nothing while it is alone.
func (b *Book) Announce(self Account) error {
	if b.Alone() {
		return nil
	}
	peers := b.Peers()
	self.Service = b.service
	refused := clash(self, peers)
	if !b.First() {
		if !accountName.MatchString(self.Name) {
			refused = Refuse("the account name %q may hold letters, digits, dot, dash and underscore only", self.Name)
		}
		if refused != nil {
			self.Idle = stopped
		}
		// Signed in as the other's user, or not yet sure of its own, it is still
		// the user it last was: what that one wrote is no stranger's.
		if self.UserID == "" || Ours(peers, self.UserID) {
			last, _ := b.said(b.service)
			if self.UserID = last.UserID; Ours(peers, self.UserID) {
				self.UserID = ""
			}
		}
	}
	if err := b.announce(self); err != nil {
		return errors.Join(refused, err)
	}
	return refused
}

func (b *Book) announce(self Account) error {
	slices.Sort(self.Spaces)
	slices.Sort(self.Mentions)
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
		if err := b.replace(b.service+".json", data); err != nil {
			return fmt.Errorf("accounts folder: %w", err)
		}
		b.written, b.writtenT = data, now
	}
	if now.Sub(b.pruned) >= 24*time.Hour {
		b.pruned = now
		b.prune(now.Add(-keep))
	}
	return nil
}

// Stopped marks a second service that ends with an error. One that is only
// restarted says nothing: the first one goes on counting it.
func (b *Book) Stopped() {
	if b.First() {
		return
	}
	if self, ok := b.said(b.service); ok {
		self.Idle = stopped
		_ = b.announce(self)
	}
}

// clash names what two services must not share. gc keeps one callback per
// account id, and Google hands each event of a subscription to one reader.
func clash(self Account, peers []Account) error {
	for _, peer := range peers {
		switch {
		case peer.Idle == stopped:
		case peer.Name == self.Name:
			return Refuse("service %s has the account name %q too; give each service its own identity name", peer.Service, self.Name)
		case peer.Subscription != "" && peer.Subscription == self.Subscription:
			return Refuse("service %s reads the same Pub/Sub subscription; give each service its own topic and subscription", peer.Service)
		case peer.UserID != "" && peer.UserID == self.UserID:
			return &SettingError{words: fmt.Sprintf("service %s is signed in as the same Google user; sign this service in as its own user", peer.Service), User: true}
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
// tells it (see meantFor). When that one does not ask in time, this one tells
// it. A folder that cannot be written
// never costs a message: then it is told, perhaps twice.
func (b *Book) Tell(ctx context.Context, m Message, self string, peers []Account) (bool, error) {
	space, id, ok := split(m.Name)
	if b.Alone() || !ok {
		return true, nil
	}
	path := "told/" + space + "/" + id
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
	teller, err := b.claim(path, b.service)
	if err != nil {
		b.warn("the shared accounts folder cannot be written; a message two accounts see can be told twice")
		return true, nil
	}
	return b.mine(teller, peers), nil
}

// LeavesTo names the service a new message is left to at once, or nobody: the
// one other account it tags, while that one hears it. An answer under the wrong
// name is worse than a late one. The caller keeps a note of the message, by
// which it asks Left.
func (b *Book) LeavesTo(m Message, self string, peers []Account) string {
	space, id, ok := split(m.Name)
	if b.Alone() || !ok || slices.Contains(m.Tagged, self) || b.read("told/"+space+"/"+id) != "" {
		return ""
	}
	service, now := "", b.now()
	for _, peer := range peers {
		if peer.UserID == "" || !slices.Contains(m.Tagged, peer.UserID) {
			continue
		}
		if service != "" || !b.hears(peer, m.Name, now) {
			return ""
		}
		service = peer.Service
	}
	return service
}

// Left says what became of a message that was left to a service: whether that
// one told it, and if not, whether it still hears it.
func (b *Book) Left(message, to string, since time.Time) (told, waits bool) {
	space, id, _ := split(message)
	if teller := b.read("told/" + space + "/" + id); teller != "" {
		return teller != b.service, false
	}
	a, ok := b.said(to)
	return false, ok && b.hears(a, message, since)
}

// Take claims a message that was left to another service, as Tell claims one,
// and reports whether this service tells it.
func (b *Book) Take(message string) bool {
	space, id, _ := split(message)
	teller, err := b.claim("told/"+space+"/"+id, b.service)
	return err != nil || teller == b.service
}

// hears reports whether an account can still be expected to take a message that
// was seen at since: it is in the room and was ready within the last stale. One
// that had nothing in hand all that time, for stale on end, does not hear of
// the message, as after it was taken out of a room that its list still names.
func (b *Book) hears(a Account, message string, since time.Time) bool {
	space, _, _ := strings.Cut(message, "/messages/")
	now := b.now()
	if a.Idle != "" || !slices.Contains(a.Spaces, space) || now.Sub(a.Heard) > stale {
		return false
	}
	if a.Free.After(since) {
		since = a.Free
	}
	return a.Free.IsZero() || now.Sub(since) <= stale
}

// mine also takes over from a service that is no longer in the folder, and not
// from a stopped one: that one tells the rest when it is back.
func (b *Book) mine(teller string, peers []Account) bool {
	b.mu.Lock()
	delete(b.silent, teller)
	b.mu.Unlock()
	return teller == b.service || !slices.ContainsFunc(peers, func(a Account) bool { return a.Service == teller })
}

// meantFor is the running peer a message is meant for, or nil: the one account
// it tags, else the one that last wrote in its thread. A message for neither or
// for both is the first account's, so that one room is not answered under two
// names.
func (b *Book) meantFor(m Message, self string, peers []Account) *Account {
	var meant []string // services
	if self != "" && slices.Contains(m.Tagged, self) {
		meant = append(meant, b.service)
	}
	for _, peer := range peers {
		if peer.UserID != "" && slices.Contains(m.Tagged, peer.UserID) {
			meant = append(meant, peer.Service)
		}
	}
	if len(meant) == 0 {
		if space, thread, ok := split(m.Thread); ok {
			speaker, _, _ := strings.Cut(b.read("spoke/"+space+"/"+thread), " ")
			if speaker == b.service || slices.ContainsFunc(peers, func(a Account) bool { return a.Service == speaker }) {
				meant = append(meant, speaker)
			}
		}
	}
	open := len(meant) == 0
	if len(meant) != 1 {
		meant = []string{DefaultService}
	}
	space, _, _ := strings.Cut(m.Name, "/messages/")
	for i := range peers {
		if peers[i].Service != meant[0] || peers[i].Idle != "" || b.now().Sub(peers[i].seen) > stale {
			continue
		}
		// An account that is not in the space, or listens there for tags only,
		// never takes a message that names nobody. One that names it, it takes,
		// also in a space it has not listed yet.
		if open && (!slices.Contains(peers[i].Spaces, space) || slices.Contains(peers[i].Mentions, space)) {
			continue
		}
		return &peers[i]
	}
	return nil
}

// Wrote records a post of this service's own account: a command that names the
// post goes out by this account, and an untagged answer in its thread is meant
// for it.
func (b *Book) Wrote(message, thread string, at time.Time) {
	if b.Alone() {
		return
	}
	var err error
	if space, id, ok := split(message); ok && b.read("told/"+space+"/"+id) == "" {
		_, err = b.claim("told/"+space+"/"+id, b.service)
	}
	if space, id, ok := split(thread); ok && !at.IsZero() {
		path := "spoke/" + space + "/" + id
		_, last, _ := strings.Cut(b.read(path), " ")
		if t, e := time.Parse(time.RFC3339Nano, last); e != nil || at.After(t) {
			err = errors.Join(err, b.replace(path, []byte(b.service+" "+at.UTC().Format(time.RFC3339Nano))))
		}
	}
	if err != nil {
		b.warn("the shared accounts folder cannot be written; an answer can go out by the other account")
	}
}

func (b *Book) isSilent(service string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	last, ok := b.silent[service]
	return ok && b.now().Sub(last) < quiet
}

// in opens the folder. os.Root keeps every path below it: no id and no link in
// the folder leads out of it.
func (b *Book) in(do func(*os.Root) error) error {
	root, err := os.OpenRoot(b.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return do(root)
}

func (b *Book) read(path string) (text string) {
	_ = b.in(func(root *os.Root) error {
		data, err := root.ReadFile(path)
		text = string(data)
		return err
	})
	return text
}

func (b *Book) prune(before time.Time) {
	_ = b.in(func(root *os.Root) error {
		for _, kind := range []string{"told", "spoke"} {
			files, _ := fs.Glob(root.FS(), kind+"/*/*")
			for _, file := range files {
				if info, err := root.Lstat(file); err == nil && info.Mode().IsRegular() && info.ModTime().Before(before) {
					_ = root.Remove(file)
				}
			}
		}
		return nil
	})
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
func (b *Book) claim(path, service string) (holds string, err error) {
	err = b.write(path, []byte(service), func(root *os.Root, tmp string) error {
		defer func() { _ = root.Remove(tmp) }()
		if err := root.Link(tmp, path); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		data, err := root.ReadFile(path)
		holds = string(data)
		return err
	})
	return holds, err
}

func (b *Book) replace(path string, data []byte) error {
	return b.write(path, data, func(root *os.Root, tmp string) error {
		err := root.Rename(tmp, path)
		if err != nil {
			_ = root.Remove(tmp)
		}
		return err
	})
}

// write makes a private file beside path and hands it to place. Its name
// starts with a dot: no account file, message or thread does.
func (b *Book) write(name string, data []byte, place func(root *os.Root, tmp string) error) error {
	return b.in(func(root *os.Root) error {
		dir := path.Dir(name)
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		tmp := path.Join(dir, ".new-"+rand.Text())
		f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		if err = errors.Join(err, f.Close()); err != nil {
			_ = root.Remove(tmp)
			return err
		}
		return place(root, tmp)
	})
}
