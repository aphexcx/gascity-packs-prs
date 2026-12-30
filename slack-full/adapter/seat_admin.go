package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// seat_admin.go: what an operator can do with the copies owed to named seats, and which of
// two targets a name means. gc slack seat-copies lists the copies from the records
// themselves; this ends one.

type seatCopyEndRequest struct {
	Receipt string `json:"receipt"`
	Session string `json:"session"` // gc's id, for a copy that is owed
	// Question is a word that is asked, as the listing has it: w3 for the word at place 3, m1
	// for the first mention. w3:SESSION takes away one registration of it, by its session.
	Question string `json:"question"`
}

var seatSelectorRE = regexp.MustCompile(`^([wm])([0-9]{1,6})(?::(.+))?$`)

// parseSeatSelector reads SeatWord.selector, and what a person adds to it.
func parseSeatSelector(s string) (at int, not string, ok bool) {
	m := seatSelectorRE.FindStringSubmatch(s)
	if m == nil {
		return 0, "", false
	}
	at, _ = strconv.Atoi(m[2])
	if m[1] == "m" {
		at = -at
	}
	return at, m[3], m[1] == "w" || at < 0
}

// handleSeatCopyEnd serves POST /internal/company/seat-copy: it sets one copy or one word
// aside, by a person's command, and never more than one. The adapter does not post it any
// more. A text that gc has already stays where it is. It can also take one registration from
// a word that is asked: the word goes on without that one. No command adds a recipient.
func (g *companyGateway) handleSeatCopyEnd(w http.ResponseWriter, req *http.Request) {
	var body seatCopyEndRequest
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<16)).Decode(&body)
	if err != nil || body.Receipt == "" || (body.Session == "") == (body.Question == "") {
		writeAdminError(w, http.StatusBadRequest, "give receipt, and one of session and question")
		return
	}
	at, not, ok := parseSeatSelector(body.Question)
	if body.Question != "" && !ok {
		writeAdminError(w, http.StatusBadRequest, "a question is w and a place, or m and a place for a mention, as gc slack seat-copies lists it. A colon and a session behind it take that registration away alone")
		return
	}
	store := g.storeOrNil()
	if store == nil {
		writeAdminError(w, http.StatusServiceUnavailable, "receipt store unavailable")
		return
	}
	r, err := store.GetByID(body.Receipt)
	if err != nil || r == nil {
		writeAdminError(w, http.StatusNotFound, "receipt "+body.Receipt+" not found")
		return
	}
	if body.Question != "" && (r.SeatAskedAll || r.olderQuestions()) {
		writeAdminError(w, http.StatusConflict, "nothing was ended: an older adapter wrote this record, and its words have no places before the adapter has read the line again")
		return
	}
	// The record can change under the command. It looks on the record that it writes.
	done := ""
	now := mentionOnlyNow()
	if err := g.commitReceipt(r, func(cur *IngressReceipt) {
		done = ""
		if body.Session != "" {
			if cur.endSeatRow(body.Session, seatSetAside, seatWhyPerson, "by a command", now) {
				done = "set_aside"
			}
			return
		}
		i := slices.IndexFunc(cur.SeatAsked, func(word SeatWord) bool { return word.At == at })
		switch note := (SeatNote{At: at, Not: not}); {
		case i < 0:
		case not == "":
			cur.endWord(cur.SeatAsked[i], seatWhyPerson, "by a command", now)
			done = "set_aside"
		default:
			if !slices.Contains(cur.SeatNotes, note) {
				cur.SeatNotes = append(slices.Clone(cur.SeatNotes), note)
			}
			done = "noted"
		}
	}); err != nil {
		writeAdminError(w, http.StatusInternalServerError, "write the record: "+err.Error())
		return
	}
	if done == "" {
		writeAdminError(w, http.StatusNotFound, "the line owes no such copy")
		return
	}
	if !g.hasEventAtWork(r) {
		g.resumeSeats(r) // its keeper goes on at once with what the record says now
	}
	log.Printf("named seat: record %s: %s by a command: %s", r.ID, done, cmp.Or(body.Session, body.Question))
	writeAdminJSON(w, http.StatusOK, map[string]any{"receipt": r.ID, done: 1})
}

// ---- two targets of one session name ----

// sharesName reports a target whose session is spelled like one of another city.
func (r *IngressReceipt) sharesName(td TargetDelivery) bool {
	for _, o := range r.Targets {
		if o.Session == td.Session && o.City != td.City {
			return true
		}
	}
	return false
}

// targetName is the name under which somebody is told about a target: its session, and the
// city before it where the session alone could mean another target.
func (r *IngressReceipt) targetName(td TargetDelivery) string {
	if td.City != "" && r.sharesName(td) {
		return td.City + "/" + td.Session
	}
	return td.Session
}

// inCity spells a target with its city, as a command can name it.
func (g *companyGateway) inCity(td TargetDelivery) string {
	return cmp.Or(td.City, g.cfg.cityName) + "/" + td.Session
}

// redriveChoice is a failed target that a redrive can reset, with the destination it has by
// the bindings of today.
type redriveChoice struct {
	key  string
	td   TargetDelivery
	dest TargetDelivery // its session and city alone; empty for one that no binding names
}

// answersTo reports whether a command's name picks the target: by the session it was recorded
// for, or by the one it goes to now, each alone or with its city, and by its agent when it
// has no session on record. The same goes for every target.
func (g *companyGateway) answersTo(c redriveChoice, name string) bool {
	if c.td.Session == "" && name == c.td.Agent {
		return true
	}
	return slices.ContainsFunc([]TargetDelivery{c.td, c.dest}, func(td TargetDelivery) bool {
		return td.Session != "" && (name == td.Session || name == g.inCity(td))
	})
}

func (g *companyGateway) selectsTarget(names map[string]bool, c redriveChoice) bool {
	if len(names) == 0 {
		return true
	}
	for name := range names {
		if g.answersTo(c, name) {
			return true
		}
	}
	return false
}

// ambiguousTargets says which of a command's names fit targets of two destinations.
func (g *companyGateway) ambiguousTargets(choices []redriveChoice, names map[string]bool) (out []string) {
	for name := range names {
		var fit []string
		for _, c := range choices {
			at := c.dest
			if at.Session == "" {
				at = c.td
			}
			if !g.answersTo(c, name) {
				continue
			}
			if to := g.inCity(at); at.Session != "" && !slices.Contains(fit, to) {
				fit = append(fit, to)
			}
		}
		if len(fit) > 1 {
			slices.Sort(fit)
			out = append(out, fmt.Sprintf("%s can mean %s", name, strings.Join(fit, " or ")))
		}
	}
	slices.Sort(out)
	return out
}

// occupied says which of the chosen targets would take the place of another one: of a target
// that stands at its destination and does not leave it by the same command, or of a second
// chosen one. It goes by the destinations of all of them, whatever key an entry stands under.
func (g *companyGateway) occupied(r *IngressReceipt, chosen []redriveChoice) (out []string) {
	stays := map[string]TargetDelivery{}
	for key, td := range r.Targets {
		if !slices.ContainsFunc(chosen, func(c redriveChoice) bool { return c.key == key }) {
			stays[targetKey(r.ID, td, g.farCity)] = td
		}
	}
	taken := map[string]bool{}
	for _, c := range chosen {
		key := targetKey(r.ID, c.dest, g.farCity)
		if other, there := stays[key]; taken[key] {
			out = append(out, fmt.Sprintf("two targets would go to %s", g.inCity(c.dest)))
		} else if there {
			out = append(out, fmt.Sprintf("%s has a target of its own there, which is %s", g.inCity(c.dest), other.Status))
		}
		taken[key] = true
	}
	slices.Sort(out)
	return out
}

// seatHasTheLine reports whether a session of this city has its own copy of the line, or gets
// it (seat_rows.go), by gc's id of it at this moment. Every other road looks before its first
// post to a session. known is false when gc does not say whose the name is.
func (g *companyGateway) seatHasTheLine(r *IngressReceipt, session string) (has, known bool) {
	var own []string
	for _, row := range slices.Concat(r.SeatRows, r.SeatRowsDone) {
		if row.Own && row.Why == "" {
			own = append(own, row.Session)
		}
	}
	if len(own) == 0 {
		return false, true
	}
	a := askGCSessionIdentity(g.cfg, session, seatSessionLookupTimeout)
	return a.found && a.rec.live() && slices.Contains(own, a.rec.ID), !a.failed
}
