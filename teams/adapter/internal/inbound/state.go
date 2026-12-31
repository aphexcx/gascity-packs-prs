package inbound

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type retiring struct {
	State string
	Until time.Time
}

// No message text, display names, tokens or transport responses go to disk.
type state struct {
	Key, Certificate                                           []byte
	ClientState, Subscription, Account                         string
	Retiring                                                   []retiring
	Expires, Started, LastRead, LastDaily, LastAck, LastNotice time.Time
	Gap                                                        bool
	LastGap                                                    time.Time
	Cursor                                                     map[string]time.Time
	Results                                                    map[string]string
	Order                                                      []string
	Rows                                                       map[int64]bool
	Rejected                                                   map[int64]map[int]bool
	Drops                                                      map[string]int
	Waiting                                                    map[string]waiting // by delivery key
	Kept                                                       map[string]bool    // chats with a message gc holds
	Checked                                                    map[int64]bool     // rows whose tokens were good
	Unconfirmed                                                int
	Confirmed, TokenEnds                                       time.Time // the last good POST or PATCH, and the end of its token
	Owed                                                       bool      // a renewal that has to be tried again
	Asked                                                      bool      // Microsoft asked soon after the last good call
	Retry                                                      time.Time // after a failed call none before this
	Resubscribed                                               time.Time // the last use of gc teams resubscribe
	RenewalFailed                                              time.Time
	RenewalFailure                                             string          // fixed words
	Began                                                      bool            // a chat can have begun in the gap
	LastExtra                                                  time.Time       // the last discovery for such a chat
	Look                                                       bool            // gc teams resubscribe wants a discovery of its own
	Unread                                                     map[string]bool // chats to read again, after a gap or a discovery
	Domain, Company                                            string          // the domain that was last looked up, and its company's id
	Person                                                     string          // whose state this is: the app and the user
	Foreign                                                    thrown          // the notices thrown away; once only another company's counted

	Trail map[string]trail       // by chat
	Again map[string][]time.Time // when a chat is still to be read again
	Stay  map[string]stay        // by chat
}

// trail is where the next reading of a chat begins: behind From, some minutes
// before its newest version, because Microsoft's list can have a line later
// than one that is younger. Seen is what the box knows from there on. Results
// does not do for that: it is bounded for all chats together, and a quiet
// chat's last lines are the first ones that it forgets.
type trail struct {
	From time.Time
	Seen map[string]time.Time // by delivery key, the time of the version
}

func writePrivate(path string, data []byte) error {
	return replaceFile(path, data, (*os.File).Sync)
}

func replaceFile(path string, data []byte, sync func(*os.File) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".teams-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = sync(f)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return sync(d)
}

func randomState() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (r *Reader) load() error {
	if r.key != nil {
		return nil
	}
	var s state
	fi, err := os.Lstat(r.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return err
		}
		now := r.now()
		template := &x509.Certificate{SerialNumber: new(big.Int).SetBytes(key.N.Bytes()[:16]), NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(2, 0, 0), KeyUsage: x509.KeyUsageKeyEncipherment}
		der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
		if err != nil {
			return err
		}
		s = state{Key: x509.MarshalPKCS1PrivateKey(key), Certificate: der, ClientState: randomState(), Started: now, Gap: true,
			Cursor: map[string]time.Time{}, Results: map[string]string{}, Rows: map[int64]bool{}, Drops: map[string]int{}}
	case err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0600:
		return errors.New("untrusted inbound state")
	default:
		data, err := os.ReadFile(r.path)
		if err != nil || json.Unmarshal(data, &s) != nil || s.ClientState == "" || len(s.Certificate) == 0 || s.Cursor == nil || s.Rows == nil || s.Results == nil || s.Drops == nil {
			return errors.New("invalid inbound state")
		}
	}
	key, err := x509.ParsePKCS1PrivateKey(s.Key)
	if err != nil {
		return err
	}
	s.resume(r.now())
	r.s = s
	if r.silent(s.Confirmed) {
		r.missed()
	}
	if err = r.save(); err != nil {
		return err
	}
	r.key = key
	return nil
}

// resume completes a state file from a version that kept only the receipt of
// a message gc was still working on.
func (s *state) resume(now time.Time) {
	if s.Waiting == nil {
		s.Waiting = map[string]waiting{}
	}
	if s.Kept == nil {
		s.Kept = map[string]bool{}
	}
	if s.Unread == nil {
		s.Unread = map[string]bool{}
	}
	if s.Checked == nil {
		s.Checked = map[int64]bool{}
	}
	if s.Trail == nil {
		s.Trail = map[string]trail{}
	}
	if s.Again == nil {
		s.Again = map[string][]time.Time{}
	}
	if s.Stay == nil {
		s.Stay = map[string]stay{}
	}
	for key, result := range s.Results {
		id, pending := strings.CutPrefix(result, pendingPrefix)
		if _, ok := s.Waiting[key]; pending && !ok {
			s.Waiting[key] = waiting{Receipt: id, Since: now}
		}
	}
}

func (r *Reader) save() error {
	b, err := json.Marshal(r.s)
	if err != nil {
		return err
	}
	return replaceFile(r.path, b, r.sync)
}

const maxVersions = 16384

// forget has a version handed to gc again when it is read again.
func (r *Reader) forget(key string) {
	delete(r.s.Results, key)
	r.s.Order = slices.DeleteFunc(r.s.Order, func(k string) bool { return k == key })
}

// known says that this version of a message was dealt with before.
func (r *Reader) known(chat, key string) bool {
	if _, ok := r.s.Results[key]; ok {
		return true
	}
	_, ok := r.s.Trail[chat].Seen[key]
	return ok
}

func (r *Reader) remember(key, result string) error {
	s := &r.s
	if _, ok := s.Results[key]; !ok {
		s.Order = append(s.Order, key)
	}
	s.Results[key] = result
	if !strings.HasPrefix(result, pendingPrefix) {
		delete(s.Waiting, key)
	}
	if len(s.Order) > maxVersions {
		delete(s.Results, s.Order[0])
		s.Order = s.Order[1:]
	}
	return r.save()
}

// Retain the position of each rejected item until its row is complete.
// A different item may still need another cycle or a restart.
func (r *Reader) reject(row int64, index int, reason string, about ...any) {
	if r.s.Rejected[row][index] {
		return
	}
	if r.s.Rejected == nil {
		r.s.Rejected = make(map[int64]map[int]bool)
	}
	if r.s.Rejected[row] == nil {
		r.s.Rejected[row] = make(map[int]bool)
	}
	r.s.Rejected[row][index] = true
	r.drop(reason, about...)
}

func (r *Reader) drop(reason string, about ...any) {
	r.s.Drops[reason]++
	r.log.Warn("Teams item dropped", append([]any{"reason", reason}, about...)...)
}
