package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// seat_ask.go: whose a name is now. The adapter's records say which names there are; only
// gc says which session has one, and an id comes from its answer about one record. A name
// may start a seat. Only an id gets a line.

type seatWord int

const (
	seatSilent seatWord = iota // gc did not say
	seatLives                  // rec is the live session that has the name
	seatNobody                 // no live session has it, and gc started none
)

type seatAnswer struct {
	word seatWord
	rec  gcSessionIdentityRecord // for seatNobody the lasting name alone, if there is one
}

// whoHas asks gc whose the name on one of the adapter's records is. A record can spell a
// session by its id or by a name. The name of an ended session leads to the live one with
// the lasting name in gc's own record of it, and to nobody else. With start, gc is asked
// to start a seat that has no session; without it that stays open. All the questions about
// one name share the wait, and a start has its own.
func whoHas(cfg config, record string, wait time.Duration, start bool) seatAnswer {
	until := time.Now().Add(wait)
	a := askGCSessionIdentity(cfg, record, wait)
	if a.found && !a.stored {
		a = askGCSessionIdentity(cfg, a.rec.ID, time.Until(until))
	}
	switch {
	case a.unread():
		return seatAnswer{}
	case !a.found:
		return startSeat(cfg, record, "", start)
	case a.rec.live():
		return seatAnswer{seatLives, a.rec}
	}
	return successorOf(cfg, a.rec, until, start)
}

// unread reports an answer that does not say enough: none, or one without the stored record.
// An ended seat would look like a worker there.
func (a sessionIdentityAnswer) unread() bool { return a.failed || (a.found && !a.stored) }

// successorOf finds the session that an ended seat has now.
func successorOf(cfg config, ended gcSessionIdentityRecord, until time.Time, start bool) seatAnswer {
	if ended.Lasting == "" {
		return seatAnswer{word: seatNobody}
	}
	a := askGCSessionIdentity(cfg, ended.Lasting, time.Until(until))
	switch {
	case a.failed:
		return seatAnswer{}
	case a.found && a.rec.live(): // gc can open the ended one again too
		a.rec.Lasting = ended.Lasting
		return seatAnswer{seatLives, a.rec}
	}
	return startSeat(cfg, ended.Lasting, ended.Lasting, start)
}

// startSeat asks gc to start the seat of that name, with no word of any line, and takes
// the id from its answer. lasting is that name where gc's own record has it.
func startSeat(cfg config, name, lasting string, start bool) seatAnswer {
	if !start {
		return seatAnswer{}
	}
	target := strings.TrimRight(cfg.gcAPIBase, "/") + "/v0/city/" + url.PathEscape(cfg.cityName) + "/session/" + url.PathEscape(name) + "/wake"
	req, err := http.NewRequest(http.MethodPost, target, nil)
	if err != nil {
		return seatAnswer{word: seatNobody}
	}
	req.Header.Set("X-GC-Request", "gc-slack-adapter-seat-start")
	resp, err := (&http.Client{Timeout: sessionIdentityAskTimeout}).Do(req)
	if err != nil {
		return seatAnswer{}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var started struct {
		ID string `json:"id"`
	}
	switch code := resp.StatusCode; {
	case code >= 500 || code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || gcCityIsDown.Match(body):
		return seatAnswer{}
	case code < 200 || code >= 300:
		log.Printf("named seat: gc starts no session for %s: %s", name, resp.Status)
		return seatAnswer{seatNobody, gcSessionIdentityRecord{Lasting: lasting}}
	case errors.Join(err, json.Unmarshal(body, &started)) != nil || started.ID == "":
		return seatAnswer{}
	}
	log.Printf("named seat: gc has session %s for %s", started.ID, name)
	if a := askGCSessionIdentity(cfg, started.ID, sessionIdentityAskTimeout); a.found && a.rec.live() {
		return seatAnswer{seatLives, a.rec}
	}
	return seatAnswer{seatLives, gcSessionIdentityRecord{ID: started.ID, Alias: name, Lasting: name}}
}

// lastingName is the first name of a session that its successor may bear too. The name of a
// worker's session holds its id: such a session has none, whatever else it is called. It
// tells a seat from a worker where gc's record does not (isSeat). A debt never follows it.
func lastingName(id string, names ...string) (lasting string) {
	for _, n := range names {
		if id != "" && n != id && strings.Contains(n, id) {
			return ""
		}
		lasting = cmp.Or(lasting, n)
	}
	return lasting
}

// isSeat tells a seat's session from a worker's.
func (r gcSessionIdentityRecord) isSeat() bool {
	return r.Lasting != "" || lastingName(r.ID, r.Alias, r.Name) != ""
}

// names are what gc calls the session now, its id first.
func (r gcSessionIdentityRecord) names() (names []string) {
	for _, n := range []string{r.ID, r.Alias, r.Name} {
		if n != "" {
			names = append(names, n)
		}
	}
	return names
}

// learnSeat puts the names gc has for a session beside its display name.
func learnSeat(cfg config, session string) {
	if cfg.gcAPIBase == "" || cfg.cityName == "" {
		return
	}
	a := askGCSessionIdentity(cfg, session, sessionIdentityAskTimeout)
	switch {
	case a.found && a.rec.live():
		cfg.identities.remember(a.rec)
	case !a.unread() && a.rec.Lasting == "":
		cfg.identities.end(session)
	}
}

// learnSeats does so for the display names an older version registered.
func learnSeats(cfg config) {
	for id, rec := range cfg.identities.all() {
		if rec.Alias == "" && rec.SessionName == "" {
			learnSeat(cfg, id)
		}
	}
}
