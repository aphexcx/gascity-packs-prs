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
	Name    string `json:"name"`    // the name, while nobody said yet whose it is
}

// handleSeatCopyEnd serves POST /internal/company/seat-copy: it sets one copy aside, by a
// person's command. The adapter does not post it any more. A text that gc has already
// stays where it is.
func (g *companyGateway) handleSeatCopyEnd(w http.ResponseWriter, req *http.Request) {
	var body seatCopyEndRequest
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<16)).Decode(&body); err != nil || body.Receipt == "" || (body.Session == "") == (body.Name == "") {
		writeAdminError(w, http.StatusBadRequest, "give receipt, and one of session and name")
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
	is := func(row SeatRow) bool {
		if body.Session != "" {
			return row.Session == body.Session
		}
		return row.asked() && strings.EqualFold(row.Names[0].Name, body.Name)
	}
	ended, now := 0, mentionOnlyNow()
	if err := g.commitReceipt(r, func(cur *IngressReceipt) {
		ended = 0
		for _, row := range slices.Clone(cur.SeatRows) {
			if is(row) && cur.endSeatRow(row.Session, row.Names[0], seatSetAside, seatWhyPerson, "by a command", now) {
				ended++
			}
		}
	}); err != nil {
		writeAdminError(w, http.StatusInternalServerError, "write the record: "+err.Error())
		return
	}
	if ended == 0 {
		writeAdminError(w, http.StatusNotFound, "the line owes no such copy")
		return
	}
	log.Printf("named seat: record %s: %d copy for %s set aside by a command", r.ID, ended, cmp.Or(body.Session, body.Name))
	writeAdminJSON(w, http.StatusOK, map[string]any{"receipt": r.ID, "set_aside": ended})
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

// selectsTarget reports whether a command's names pick the target. ambiguousTargets has
// the names that fit two.
func (g *companyGateway) selectsTarget(names map[string]bool, td TargetDelivery) bool {
	return len(names) == 0 || names[td.Session] || names[g.inCity(td)]
}

func (g *companyGateway) ambiguousTargets(r *IngressReceipt, names map[string]bool) (out []string) {
	for name := range names {
		var fit []string
		for _, td := range r.Targets {
			if td.Session == name && td.Status == companyTargetFailed && !slices.Contains(fit, g.inCity(td)) {
				fit = append(fit, g.inCity(td))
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
