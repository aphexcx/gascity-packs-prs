package main

import (
	"encoding/json"
	"log"
	"os"
	"slices"
	"sync"
)

// currentTurns gives a session's pointer back when gc refused the try it was
// written for. The pointer is written before the post, and a refused line can
// wait for hours: meanwhile a command without a turn reference would act in the
// room of a line the session does not have.
type currentTurns struct {
	mu sync.Mutex
	// files holds, per pointer file, the turn the session has and the tries after
	// it whose end is open, oldest first. The file names the last of them.
	files map[string][]currentTurnTry
}

type currentTurnTry struct {
	companyCurrentTurn
	reached bool
}

// hand records a try that is about to be posted (persistCurrentTurn).
func (c *currentTurns) hand(turnsDir string, p companyCurrentTurn) (companyCurrentTurn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := currentTurnPointerPath(turnsDir, p.Kind, p.Session)
	tries, known := c.files[path]
	if !known { // the first try since the start: what the last run left there
		var had companyCurrentTurn
		if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &had) == nil {
			tries = []currentTurnTry{{had, true}}
		}
	}
	record, err := persistCurrentTurn(turnsDir, p)
	if err != nil {
		return record, err
	}
	if c.files == nil {
		c.files = make(map[string][]currentTurnTry)
	}
	tries = slices.DeleteFunc(tries, func(t currentTurnTry) bool { return !t.reached && t.TurnRef == p.TurnRef })
	c.files[path] = append(tries, currentTurnTry{p, false})
	return record, nil
}

// settle ends the open try of one turn. One that did not reach the session gives
// the pointer back to the turn before it, or removes it when there is none.
func (c *currentTurns) settle(turnsDir, turnRef, kind, session string, reached bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	path := currentTurnPointerPath(turnsDir, kind, session)
	tries := c.files[path]
	i := slices.IndexFunc(tries, func(t currentTurnTry) bool { return !t.reached && t.TurnRef == turnRef })
	if i < 0 {
		return
	}
	if reached {
		tries[i].reached = true
		c.files[path] = slices.Clone(tries[i:])
		return
	}
	tries = slices.Delete(tries, i, i+1)
	c.files[path] = tries
	var err error
	if len(tries) > 0 {
		err = writeCurrentTurnPointer(turnsDir, tries[len(tries)-1].companyCurrentTurn)
	} else {
		delete(c.files, path)
		err = os.Remove(path)
	}
	if err != nil {
		log.Printf("company: the current-turn pointer of session=%s still names a line that did not reach it: %v", session, err)
	}
}

// settleTurns settles the tries of r's targets whose end is known. The pointer is
// also what stops an upload or a reaction from going to an older room. So a line
// gives it up only when no copy can be in the session: gc refused the last post
// (PostedAt is zero then) and typed none before it. One that failed otherwise
// keeps it.
func (g *companyGateway) settleTurns(r *IngressReceipt) {
	for _, td := range r.Targets {
		if reached := td.arrived(); reached || (td.PostedAt.IsZero() && !td.EarlierSession) {
			g.turns.settle(g.turnsDir, companyTurnReference(r.ID, td), td.Kind, td.Session, reached)
		}
	}
}
