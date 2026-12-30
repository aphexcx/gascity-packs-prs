package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
)

// seat_admin.go: what an operator can do with the copies owed to named seats, and which of
// two targets a name means. gc slack seat-copies lists the copies from the records
// themselves; this ends one.

type seatCopyEndRequest struct {
	Receipt string `json:"receipt"`
	Session string `json:"session"` // gc's id, for a copy that is owed
	// While nobody said yet whose a name is: the name, or the question as the listing has it
	// (SeatAsk.question). One name can stand for several questions.
	Name     string `json:"name"`
	Question string `json:"question"`
}

// picks lists the open rows that the request can mean.
func (body seatCopyEndRequest) picks(r *IngressReceipt) (rows []SeatRow) {
	for _, row := range r.SeatRows {
		switch {
		case body.Session != "":
			if row.Session != body.Session {
				continue
			}
		case !row.asked() || (body.Question != "" && row.Names[0].question() != body.Question) ||
			(body.Name != "" && !strings.EqualFold(row.Names[0].Name, body.Name)):
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

// handleSeatCopyEnd serves POST /internal/company/seat-copy: it sets one copy aside, by a
// person's command, and never more than one. The adapter does not post it any more. A text
// that gc has already stays where it is.
func (g *companyGateway) handleSeatCopyEnd(w http.ResponseWriter, req *http.Request) {
	var body seatCopyEndRequest
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<16)).Decode(&body)
	given := slices.DeleteFunc([]string{body.Session, body.Name, body.Question}, func(s string) bool { return s == "" })
	if err != nil || body.Receipt == "" || len(given) != 1 {
		writeAdminError(w, http.StatusBadRequest, "give receipt, and one of session, name and question")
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
	// The rows can change under the command. It counts them on the record that it writes.
	var fit []SeatRow
	now := mentionOnlyNow()
	if fit = body.picks(r); len(fit) == 1 {
		if err := g.commitReceipt(r, func(cur *IngressReceipt) {
			if fit = body.picks(cur); len(fit) == 1 {
				cur.endSeatRow(fit[0].Session, fit[0].Names[0], seatSetAside, seatWhyPerson, "by a command", now)
			}
		}); err != nil {
			writeAdminError(w, http.StatusInternalServerError, "write the record: "+err.Error())
			return
		}
	}
	switch len(fit) {
	case 0:
		writeAdminError(w, http.StatusNotFound, "the line owes no such copy")
		return
	case 1:
	default:
		var questions []string
		for _, row := range fit {
			questions = append(questions, row.Names[0].question())
		}
		writeAdminError(w, http.StatusConflict, fmt.Sprintf("nothing was ended: %d questions of the line fit %q. Give one of them with --question: %s", len(fit), given[0], strings.Join(questions, ", ")))
		return
	}
	log.Printf("named seat: record %s: the copy for %s set aside by a command", r.ID, given[0])
	writeAdminJSON(w, http.StatusOK, map[string]any{"receipt": r.ID, "set_aside": 1})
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

func (g *companyGateway) destination(r *IngressReceipt, c redriveChoice) string {
	key, _ := companyTargetIdentity(r.ID, g.farCity(c.dest.City), c.dest.Session)
	return key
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
// chosen one.
func (g *companyGateway) occupied(r *IngressReceipt, chosen []redriveChoice) (out []string) {
	taken := map[string]bool{}
	for _, c := range chosen {
		key := g.destination(r, c)
		other, there := r.Targets[key]
		leaves := slices.ContainsFunc(chosen, func(o redriveChoice) bool { return o.key == key })
		switch {
		case taken[key]:
			out = append(out, fmt.Sprintf("two targets would go to %s", g.inCity(c.dest)))
		case there && !leaves:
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
