package inbound

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	tokenMissing = "token missing"
	tokenTime    = "token time"
)

// thrown counts the notices that were thrown away since the last message that
// was taken. Every message can go that way while the sign-in, the enrolment
// and the subscription look well, so the status shows it.
type thrown struct {
	Count         int
	Reason        string    // of the last one
	Since         time.Time // when the first one came
	Received, Row int64     // of the last one
	Item          int       // its place in that row
	By            map[string]int
	Late          map[string]int // of tokenTime, by chat: what came while the box was away
}

// away is longer than any pause of a box that reads. A token that ended since
// the last read is then no fault of the token or of the box's clock.
const away = 10 * time.Minute

// counts says that a notice of this box, thrown away for this reason, is a
// sign that messages do not arrive. A lifecycle notice is no message, and
// Microsoft's own request to confirm was seen to come without a company on a
// box that hears well: only another company's shows. A message that Graph does
// not give says nothing about other chats.
func counts(kind, reason string) bool {
	switch reason {
	case notOurs, tokenCompany, tokenIssuer:
		return true
	}
	return kind == "notification" && !strings.HasPrefix(reason, refusedByGraph)
}

func (t *thrown) add(v row, item int, reason string) {
	if t.Count == 0 {
		t.Since = time.Unix(v.Received, 0).UTC()
	}
	if t.By == nil {
		t.By = map[string]int{}
		if t.Count > 0 { // from a version that kept the last reason alone
			t.By[t.Reason] = t.Count
		}
	}
	t.Count++
	t.By[reason]++
	t.Reason = reason
	if t.before(v, item) {
		t.Received, t.Row, t.Item = v.Received, v.ID, item
	}
}

// late says that the drop for its token's time was for the box's absence: the
// chat's history still has the line.
func (t *thrown) late(chat string) {
	if t.Late == nil {
		t.Late = map[string]int{}
	}
	t.Late[chat]++
}

// caughtUp takes back what was late in a chat whose history was read since:
// these lines have come.
func (t *thrown) caughtUp(chat string) {
	n := t.Late[chat]
	if n == 0 {
		return
	}
	delete(t.Late, chat)
	t.Count -= n
	if t.By[tokenTime] -= n; t.By[tokenTime] == 0 {
		delete(t.By, tokenTime)
	}
	if t.Count == 0 {
		*t = thrown{}
	}
}

// taken forgets them at a message that came later, and says whether there were
// any. A row that gc holds is read again at every cycle, and says nothing
// about what came after it.
func (t *thrown) taken(v row, item int) bool {
	if t.Count == 0 || !t.before(v, item) {
		return false
	}
	*t = thrown{}
	return true
}

func (t *thrown) before(v row, item int) bool {
	if v.Received != t.Received {
		return v.Received > t.Received
	}
	return v.ID > t.Row || (v.ID == t.Row && item > t.Item)
}

// copied shares nothing with the reader, which goes on counting.
func (t thrown) copied() thrown {
	t.By, t.Late = maps.Clone(t.By), nil
	return t
}

// String tells the most frequent reason in plain words, with its name in the
// log, and names the others.
func (t thrown) String() string {
	lead, count, others := t.Reason, t.Count, ""
	reasons := slices.Sorted(maps.Keys(t.By))
	for _, reason := range reasons {
		if t.By[reason] > t.By[lead] {
			lead = reason
		}
	}
	if len(reasons) > 1 {
		count = t.By[lead]
		var names []string
		for _, reason := range reasons {
			if reason != lead {
				names = append(names, strconv.Quote(reason))
			}
		}
		others = fmt.Sprintf(", and %d more for other reasons (%s)", t.Count-count, strings.Join(names, ", "))
	}
	came, step := "failed a check of this pack", "Tell whoever runs the box."
	switch lead {
	case tokenMissing:
		came = "came without Microsoft's proof token"
		step = "Microsoft names one cause: the company's administrator has limited the app to certain accounts. " +
			`Tell whoever runs the box: the pack's README has the step, under "Notices without a proof token".`
	case notOurs, tokenCompany:
		came = "did not name the company that this box is set to"
		step = "Check that company at the key holder (after a change restart the service), and if it is right, tell whoever runs the box."
	case tokenIssuer:
		came = "had a token whose issuer or version this pack does not know"
	}
	notices, were := "notices", "were"
	if count == 1 {
		notices, were = "notice", "was"
	}
	return fmt.Sprintf("%d Teams %s %s (%q) and %s dropped%s, the newest at %s, so messages may not arrive. %s The next message that gets through clears this",
		count, notices, came, lead, were, others, time.Unix(t.Received, 0).UTC().Format(time.RFC3339), step)
}
