package inbound

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// A box gets a second key of the gateway. The gateway makes a new city of it,
// with addresses of its own.

const erase = "DELETE /v1.0/subscriptions/sub"

var firstKey, secondKey = "tgc_" + strings.Repeat("x", 43), "tgc_" + strings.Repeat("y", 43)

// office is what the gateway keeps for one enrolment.
type office struct {
	key, address string
	live         bool
	hashes       []string
	rows         []object
}

// twoKeys is a gateway that enrols the box a second time, and a Microsoft that
// keeps one subscription for the same chats and answers 409 to another one, as
// its page says. A notice goes to the address of its subscription. Only the
// key of that address reads it there, and only its socket is woken.
type twoKeys struct {
	*quiet
	offices []*office
	at      *office // the one whose hashes and rows the fixture has now
	stand   map[string]object
	made    int
	mute    bool // Microsoft names no address in its answer to a renewal
}

func withTwoKeys(q *quiet) *twoKeys {
	first := &office{key: firstKey, address: q.sub["notificationUrl"].(string), live: true}
	g := &twoKeys{quiet: q, offices: []*office{first}, at: first, stand: map[string]object{"sub": q.sub}, made: 1}
	q.wakes, q.other = true, g.answer
	q.pass(time.Minute) // the wake socket stands
	return g
}

func (g *twoKeys) enter(o *office) {
	g.at.hashes, g.at.rows = g.hashes, g.rows
	g.at, g.hashes, g.rows = o, o.hashes, o.rows
}

func (g *twoKeys) office(match func(*office) bool) *office {
	if i := slices.IndexFunc(g.offices, match); i >= 0 {
		return g.offices[i]
	}
	return nil
}

func (g *twoKeys) answer(w http.ResponseWriter, r *http.Request) bool {
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	p := r.URL.Path
	if p == "/v1/enroll" {
		g.offices = append(g.offices, &office{key: secondKey, address: "https://ingress.invalid/second/notifications", live: true})
		send(object{"credential": secondKey, "city_id": "second"})
		return true
	}
	if strings.HasPrefix(p, "/v1/") {
		o := g.office(func(o *office) bool { return o.live && r.Header.Get("Authorization") == "Bearer "+o.key })
		if o == nil {
			w.WriteHeader(401)
			return true
		}
		if p == "/v1/addresses" {
			send(object{"notification_url": o.address, "lifecycle_url": strings.Replace(o.address, "notifications", "lifecycle", 1)})
			return true
		}
		g.enter(o)
		r.Header.Set("Authorization", "Bearer "+firstKey) // the one that the fixture knows
		return false
	}
	id, one := strings.CutPrefix(p, "/v1.0/subscriptions/")
	if !one && p != "/v1.0/subscriptions" {
		return false
	}
	var body object
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	switch {
	case !one && len(g.stand) > 0:
		w.WriteHeader(409)
	case !one:
		o := g.office(func(o *office) bool { return o.address == body["notificationUrl"] })
		g.enter(o)
		if !g.registered(body) {
			g.t.Error("subscription before registration")
		}
		g.made++
		id = fmt.Sprint("sub", g.made)
		g.stand[id] = body
		send(object{"id": id, "expirationDateTime": body["expirationDateTime"]})
	case g.stand[id] == nil:
		w.WriteHeader(404)
	case r.Method == "DELETE":
		delete(g.stand, id)
		w.WriteHeader(204)
	default: // a renewal, answered with the whole subscription
		answer := object{"id": id, "expirationDateTime": body["expirationDateTime"]}
		if !g.mute {
			answer["notificationUrl"] = g.stand[id]["notificationUrl"]
		}
		send(answer)
	}
	return true
}

func (g *twoKeys) registered(sub object) bool {
	return slices.Contains(g.hashes, fmt.Sprintf("%x", sha256.Sum256([]byte(sub["clientState"].(string)))))
}

// line is somebody writing into the chat.
func (g *twoKeys) line() {
	g.lines++
	m := g.message(fmt.Sprint(g.lines))
	g.messages = append(g.messages, m)
	for _, sub := range g.stand {
		g.enter(g.office(func(o *office) bool { return o.address == sub["notificationUrl"] }))
		if g.registered(sub) {
			g.sub = sub
			g.notice(g.lines, m, "created")
			if g.dialed == g.at.key {
				g.wake()
			}
		}
	}
}

// rekey is the operator's hand: the old key ends and its file goes, and the
// box enrols again.
func (g *twoKeys) rekey() {
	g.offices[0].live = false
	must(g.t, os.Remove(g.cfg.Credential))
	g.enrol()
}

func (g *twoKeys) enrol() {
	g.turn.Unlock()
	defer g.turn.Lock()
	must(g.t, Enroll(g.t.Context(), g.cfg, "second", "box"))
}

// move gives the rows of the old city to the new one, as the gateway's page
// says.
func (g *twoKeys) move() {
	g.enter(g.offices[1])
	g.rows = append(g.rows, g.offices[0].rows...)
	g.offices[0].rows = nil
}

func (g *twoKeys) want(lines int, when string) {
	g.t.Helper()
	if got := g.arrived(); !slices.Equal(got, numbers(lines)) {
		g.t.Errorf("%s: gc got %v, want each of %d lines once", when, got, lines)
	}
}

// moved says that one subscription stands, and that it is for the new key.
func (g *twoKeys) moved() {
	g.t.Helper()
	var to []any
	for _, sub := range g.stand {
		to = append(to, sub["notificationUrl"], sub["lifecycleNotificationUrl"])
	}
	if !slices.Equal(to, []any{"https://ingress.invalid/second/notifications", "https://ingress.invalid/second/lifecycle"}) {
		g.t.Errorf("Microsoft sends to %v", to)
	}
	if s := g.words(); s["not_hearing"] != nil || s["retrying"] != false || s["enrolled"] != true {
		g.t.Errorf("status %v", s)
	}
	if g.r.s.Ending != "" {
		g.t.Error("the end of the old subscription is still owed")
	}
}

func TestASecondKeyMovesTheSubscription(t *testing.T) {
	for name, change := range map[string]func(*twoKeys){
		"the service runs": (*twoKeys).rekey,
		"the service is off": func(g *twoKeys) {
			g.stop()
			g.rekey()
			g.start()
		},
		"the old key was not ended": (*twoKeys).enrol,
	} {
		for _, rows := range []string{"stay", "are moved at once", "are moved later"} {
			t.Run(name+", old rows "+rows, func(t *testing.T) {
				inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
					g := withTwoKeys(q)
					g.line()
					g.pass(5 * time.Second)
					g.want(1, "with the first key")

					change(g)
					g.line() // Microsoft still sends to the old city
					if rows == "are moved at once" {
						g.move()
					}
					g.pass(2 * time.Minute)
					g.want(2, "two minutes after the second key")
					g.moved()
					if rows == "are moved later" {
						g.move()
					}

					g.line()
					g.pass(5 * time.Second)
					g.want(3, "five seconds after a new line")
					g.pass(20 * time.Minute)
					g.want(3, "20 minutes later")
					g.enter(g.offices[1])
					if len(g.rows) != 0 || g.count(create) != 2 || g.count(erase) != 1 {
						t.Errorf("%d rows left, %d POST, %d DELETE", len(g.rows), g.count(create), g.count(erase))
					}
				})
			})
		}
	}
}

// Between the two keys somebody writes three lines, changes one of them and
// begins a chat. Each comes once, the changed line as it is by then. The rows
// of the old city stay there, as the gateway's page says for such a box.
func TestNothingBetweenTheKeysIsLostOrComesTwice(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		g := withTwoKeys(q)
		g.line()
		g.pass(5 * time.Second)
		g.offices[0].live = false
		must(t, os.Remove(g.cfg.Credential))
		for range 3 {
			g.pass(10 * time.Minute)
			g.line()
		}
		g.pass(time.Minute)
		g.messages[2]["lastModifiedDateTime"] = g.now.Format(time.RFC3339Nano)
		first := g.message("50")
		first["chatId"] = "second"
		g.began = []object{first}
		g.pass(time.Minute)
		g.want(1, "without a key")

		g.enrol()
		g.pass(2 * time.Minute)
		g.moved()
		g.pass(20 * time.Minute)
		got := g.arrived()
		slices.Sort(got)
		if want := []string{"1", "2", "3", "4", "teams:second/50"}; !slices.Equal(got, want) {
			t.Errorf("gc got %v, want %v", got, want)
		}
	})
}

// The operator takes the key file away and waits until the box says that it
// has no key, for teams-code.py gives none before. The ingress may have its
// wake turned off, so the reader has to look by itself.
func TestTheStatusFollowsTheKeyFile(t *testing.T) {
	for _, wakes := range []bool{true, false} {
		t.Run(fmt.Sprint("wakes ", wakes), func(t *testing.T) {
			inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
				g := withTwoKeys(q)
				if !wakes {
					g.stop()
					g.wakes = false
					g.start()
					g.pass(time.Minute)
				}
				must(t, os.Remove(g.cfg.Credential))
				g.pass(look + time.Second)
				if g.words()["enrolled"] != false {
					t.Errorf("after the file went: %v", g.words())
				}
				g.enrol()
				g.pass(3 * time.Second)
				g.moved()
				// Another key is written over the one that is there.
				must(t, os.WriteFile(g.cfg.Credential, []byte(firstKey+"\n"), 0600))
				g.pass(look + time.Second)
				if g.count(create) != 3 {
					t.Errorf("another key in the file: %d POST", g.count(create))
				}
			})
		})
	}
}

// older makes the state file one of a version that did not note the key. The
// service is off.
func (g *twoKeys) older() {
	g.t.Helper()
	data, err := os.ReadFile(g.r.path)
	must(g.t, err)
	var file map[string]any
	must(g.t, json.Unmarshal(data, &file))
	if key, _ := file["Enrolment"].(string); key == "" {
		g.t.Fatal("the state file does not note the key")
	}
	delete(file, "Enrolment")
	delete(file, "Ending")
	data, err = json.Marshal(file)
	must(g.t, err)
	must(g.t, os.WriteFile(g.r.path, data, 0600))
}

// The box got its second key while an older version ran, and has been deaf
// since. The next renewal of this version shows it.
func TestAnOlderFileOfADeafBoxIsMended(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		g := withTwoKeys(q)
		g.line()
		g.pass(5 * time.Second)
		g.stop()
		g.rekey()
		g.older()
		g.line()
		g.start()
		g.pass(30 * time.Minute)
		g.want(2, "after a renewal")
		g.moved()
		g.line()
		g.pass(5 * time.Second)
		g.want(3, "five seconds after a new line")
	})
}

// The key is still the one of the subscription, so nothing is made anew. The
// gateway is asked once, or again at the next renewal when it did not answer.
func TestAnOlderFileOfAHearingBoxStays(t *testing.T) {
	const ask = "GET /v1/addresses"
	for name, tc := range map[string]struct {
		fail  string
		mute  bool
		first int
	}{"": {"", false, 1}, "the gateway is away": {ask, false, 1}, "Microsoft names no address": {"", true, 0}} {
		t.Run(name, func(t *testing.T) {
			inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
				g := withTwoKeys(q)
				g.stop()
				g.older()
				g.fail, g.mute, g.events = tc.fail, tc.mute, nil
				g.start()
				g.pass(31 * time.Minute)
				if g.count(renew) != 1 || g.count(ask) != tc.first {
					t.Errorf("%d renewals, %d questions", g.count(renew), g.count(ask))
				}
				g.line()
				g.pass(5 * time.Second)
				g.want(1, "after the first renewal")
				g.fail, g.mute, g.events = "", false, nil
				g.pass(2 * time.Hour)
				again := 1
				if name == "" {
					again = 0
				}
				if g.count(ask) != again || g.count(renew) < 3 {
					t.Errorf("later: %d renewals, %d questions", g.count(renew), g.count(ask))
				}
				if g.count(create)+g.count(erase) != 0 || len(g.stand) != 1 {
					t.Errorf("made anew: %v", g.events)
				}
			})
		})
	}
}

// Microsoft or the gateway is away in the middle of the move, and the service
// may start again before they are back.
func TestAMoveThatFailsIsTriedAgain(t *testing.T) {
	for _, tc := range []struct {
		fail, says string
		code       int
	}{
		{erase, "HTTP 409", 503},
		{create, "HTTP 503", 503},
		{"GET /v1/addresses", "", 503},
		{"PUT /v1/client-states", "", 503},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restart %v", tc.fail, restart), func(t *testing.T) {
				inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
					g := withTwoKeys(q)
					g.line()
					g.pass(5 * time.Second)
					g.fail, g.failCode = tc.fail, tc.code
					g.rekey()
					g.line()
					g.pass(3 * time.Minute)
					s := g.words()
					if s["not_hearing"] != noSubscription || s["retrying"] != true || (tc.says != "" && s["renewal_failure"] != tc.says) {
						t.Errorf("during the failure the status says %v", s)
					}
					if restart {
						g.stop()
						g.start()
					}
					g.fail = ""
					g.pass(time.Minute)
					g.want(2, "after the failure")
					g.moved()
					g.line()
					g.pass(5 * time.Second)
					g.want(3, "five seconds after a new line")
				})
			})
		}
	}
}

// The old subscription is gone already: Microsoft answers 404 to its end.
func TestAMoveFromAMissingSubscription(t *testing.T) {
	inQuiet(t, 24*time.Hour, 24*time.Hour, func(q *quiet) {
		g := withTwoKeys(q)
		delete(g.stand, "sub")
		g.rekey()
		g.pass(2 * time.Minute)
		g.moved()
		if g.count(erase) != 1 || g.words()["renewal_failure"] != nil {
			t.Errorf("%d DELETE, status %v", g.count(erase), g.words())
		}
	})
}

// A first enrolment, a restart and the replacement of a subscription that is
// gone end nothing.
func TestTheSameKeyEndsNothing(t *testing.T) {
	f := setup(t)
	f.restart()
	f.poll()
	f.lifecycle(1, "subscriptionRemoved")
	f.poll()
	f.now = f.now.Add(24 * time.Hour) // past its date
	f.poll()
	if f.count(erase) != 0 || f.count(create) != 3 || f.count("GET /v1/addresses") != 3 {
		t.Error(f.events)
	}
}
