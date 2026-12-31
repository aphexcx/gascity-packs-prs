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

// drops counts notices that were thrown away.
type drops struct {
	Count         int
	Reason        string    // of the last one
	Since         time.Time // when the first one came
	Received, Row int64     // of the last one
	Item          int       // its place in that row
	By            map[string]int
}

// thrown is what was thrown away since the last message that was taken. Every
// message can go that way while the sign-in, the enrolment and the
// subscription look well, so the status shows it.
type thrown struct {
	drops
	// Late has, by chat, what was thrown away for tokenTime alone after an
	// absence of the box. The chat's history still has these lines.
	Late map[string]drops
}

// away is longer than any pause of a box that reads. A notice whose token
// ended since the last complete read can have waited for the box.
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

func (d *drops) add(v row, item int, reason string) {
	if d.Count == 0 {
		d.Since = time.Unix(v.Received, 0).UTC()
	}
	d.By = d.by()
	d.Count++
	d.By[reason]++
	if d.before(v, item) {
		d.Reason, d.Received, d.Row, d.Item = reason, v.Received, v.ID, item
	}
}

// by is a copy of the counts by reason. A version before kept the last reason
// alone.
func (d drops) by() map[string]int {
	if d.By == nil && d.Count > 0 {
		return map[string]int{d.Reason: d.Count}
	}
	by := map[string]int{}
	maps.Copy(by, d.By)
	return by
}

func (d drops) before(v row, item int) bool {
	if v.Received != d.Received {
		return v.Received > d.Received
	}
	return v.ID > d.Row || (v.ID == d.Row && item > d.Item)
}

// late counts one that came while the box was away.
func (t *thrown) late(chat string, v row, item int) {
	if t.Late == nil {
		t.Late = map[string]drops{}
	}
	d := t.Late[chat]
	d.add(v, item, tokenTime)
	t.Late[chat] = d
}

// caughtUp forgets what was late in a chat whose history was read since: these
// lines have come.
func (t *thrown) caughtUp(chat string) { delete(t.Late, chat) }

// all is both together. It shares nothing with the reader, which goes on
// counting.
func (t thrown) all() drops {
	sum := t.drops
	sum.By = t.by()
	for _, d := range t.Late {
		if sum.Count == 0 || d.Since.Before(sum.Since) {
			sum.Since = d.Since
		}
		sum.Count += d.Count
		for reason, n := range d.By {
			sum.By[reason] += n
		}
		if sum.before(row{Received: d.Received, ID: d.Row}, d.Item) {
			sum.Reason, sum.Received, sum.Row, sum.Item = d.Reason, d.Received, d.Row, d.Item
		}
	}
	return sum
}

// taken forgets them at a message that came later, and says whether there were
// any. A row that gc holds is read again at every cycle, and says nothing
// about what came after it.
func (t *thrown) taken(v row, item int) bool {
	if all := t.all(); all.Count == 0 || !all.before(v, item) {
		return false
	}
	*t = thrown{}
	return true
}

// String tells the most frequent reason in plain words, with its name in the
// log, and names the others.
func (d drops) String() string {
	lead, count, others := d.Reason, d.Count, ""
	reasons := slices.Sorted(maps.Keys(d.By))
	for _, reason := range reasons {
		if d.By[reason] > d.By[lead] {
			lead = reason
		}
	}
	if len(reasons) > 1 {
		count = d.By[lead]
		var names []string
		for _, reason := range reasons {
			if reason != lead {
				names = append(names, strconv.Quote(reason))
			}
		}
		others = fmt.Sprintf(", and %d more for other reasons (%s)", d.Count-count, strings.Join(names, ", "))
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
		count, notices, came, lead, were, others, time.Unix(d.Received, 0).UTC().Format(time.RFC3339), step)
}
