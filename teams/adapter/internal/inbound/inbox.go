package inbound

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type row struct {
	ID       int64
	Kind     string
	Received int64 `json:"received_at"`
	Payload  struct {
		Value            []json.RawMessage
		ValidationTokens json.RawMessage
	}
}

type notice struct {
	TenantID, SubscriptionID, ClientState string
	LifecycleEvent, ChangeType, Resource  string
	EncryptedContent                      encrypted
}

var (
	idPattern     = regexp.MustCompile(`^[A-Za-z0-9_:.@=-]+$`)
	odataResource = regexp.MustCompile(`^/?chats\('([^']+)'\)/messages\('([^']+)'\)$`)
	pathResource  = regexp.MustCompile(`^/?chats/([^/]+)/messages/([^/]+)$`)
)

// lifecycleFields are the fields that Microsoft's page shows for a lifecycle
// notice (learn.microsoft.com/graph/change-notifications-lifecycle-events).
var lifecycleFields = []string{"subscriptionId", "subscriptionExpirationDateTime", "tenantId", "clientState", "lifecycleEvent"}

// about is what the log may say of a refused item: fixed words and numbers.
// No value from the wire goes into it, and no field name that is not one of
// the five.
func (v row) about(raw json.RawMessage) []any {
	var n notice
	_ = json.Unmarshal(raw, &n) // what can be read of it is enough
	list := v.Payload.ValidationTokens
	listed := len(list) != 0 && string(list) != "null"
	switch v.Kind {
	case "lifecycle":
	case "notification":
		chat, _ := resource(n.Resource)
		return []any{"kind", v.Kind, "token_list", listed, "names_message", chat != "", "sealed_content", n.EncryptedContent.Data != ""}
	default:
		return []any{"kind", "other"}
	}
	event := "other"
	for _, known := range []string{"reauthorizationRequired", "subscriptionRemoved", "missed"} {
		if n.LifecycleEvent == known {
			event = known
		}
	}
	var item map[string]json.RawMessage
	_ = json.Unmarshal(raw, &item)
	var present []string
	others := len(item)
	for _, name := range lifecycleFields {
		there := false
		for field := range item {
			// The decoder above takes a name in any capitals.
			if strings.EqualFold(field, name) {
				there = true
				others--
			}
		}
		if there {
			present = append(present, name)
		}
	}
	return []any{"kind", v.Kind, "event", event, "fields", strings.Join(present, " "), "token_list", listed, "other_fields", others}
}

func validID(id string) bool { return idPattern.MatchString(id) && id != "." && id != ".." }

func resource(s string) (string, string) {
	m := odataResource.FindStringSubmatch(s)
	if m == nil {
		m = pathResource.FindStringSubmatch(s)
	}
	if m == nil || !validID(m[1]) || !validID(m[2]) {
		return "", ""
	}
	return m[1], m[2]
}

func (r *Reader) inbox(ctx context.Context) ([]row, error) {
	var rows []row
	var after int64
	for {
		var page struct {
			Notifications []row
			Cursor        int64
		}
		if err := r.gateway(ctx, "GET", fmt.Sprintf("inbox?after=%d&limit=200", after), nil, &page); err != nil {
			return nil, err
		}
		if len(page.Notifications) == 0 {
			return rows, nil
		}
		for _, v := range page.Notifications {
			if v.ID <= after {
				return nil, errRemote
			}
			after = v.ID
			r.top = max(r.top, v.ID)
			rows = append(rows, v)
		}
		if after != page.Cursor {
			return nil, errRemote
		}
	}
}

func (r *Reader) lifecycle(ctx context.Context, row int64, n notice, reject func(string)) error {
	if n.SubscriptionID == "" || n.SubscriptionID != r.s.Subscription {
		reject("obsolete subscription")
		return nil
	}
	switch n.LifecycleEvent {
	case "reauthorizationRequired":
		return r.confirm(ctx, row)
	case "subscriptionRemoved":
		return r.replace(ctx)
	default:
		reject("lifecycle")
	}
	return nil
}

func (r *Reader) resolve(ctx context.Context, n notice, reject func(string)) (message, error) {
	var m message
	chat, id := resource(n.Resource)
	e := n.EncryptedContent
	if chat == "" || e.EncryptionCertificateID == "" || (n.ChangeType != "created" && n.ChangeType != "updated" && n.ChangeType != "deleted") {
		reject("resource")
		return m, nil
	}
	if e.EncryptionCertificateID != digest(r.s.Certificate) {
		// Only Graph supplies content for retired keys. Construct a fresh,
		// constrained resource path from the two ids.
		reason, err := readResource(ctx, func() error {
			return r.graph(ctx, "GET", "chats/"+url.PathEscape(chat)+"/messages/"+url.PathEscape(id), nil, &m)
		})
		if err != nil {
			return message{}, err
		}
		if reason != "" {
			reject(reason)
			return message{}, nil
		}
		if m.ID != id || m.ChatID != chat || (m.LastModifiedDateTime.IsZero() && m.ETag == "") {
			return message{}, errRemote
		}
	} else {
		var reason string
		m, reason = e.open(r.key)
		if reason != "" {
			reject(reason)
			return message{}, nil
		}
		m.change = n.ChangeType
	}
	if m.ID != id || m.ChatID != chat {
		reject("identity")
		return message{}, nil
	}
	if m.LastModifiedDateTime.IsZero() && m.ETag == "" {
		reject("version")
		return message{}, nil
	}
	return m, nil
}

func (r *Reader) handle(ctx context.Context, v row, batch map[string][]message) error {
	if len(v.Payload.Value) == 0 {
		r.reject(v.ID, 0, "empty collection", v.about(nil)...)
		return nil
	}
	// Decode token shape per collection. A malformed field must never
	// prevent the rest of an inbox page from being read.
	var tokens []string
	list := v.Payload.ValidationTokens
	unread := len(list) != 0 && json.Unmarshal(list, &tokens) != nil
	// A row can stay longer than its tokens live. What was good once stays good.
	checked := r.s.Checked[v.ID]
	var fault string
	var ended time.Time
	if unread {
		fault = "token list shape"
	} else if !checked {
		var err error
		if fault, ended, err = r.validate(ctx, tokens); err != nil {
			return err
		}
	}
	for i, raw := range v.Payload.Value {
		if r.s.Rejected[v.ID][i] {
			continue
		}
		var n notice
		misshapen := json.Unmarshal(raw, &n) != nil // the fields that can be read are there all the same
		known := checked || r.matches(n.ClientState)
		reject := func(reason string) {
			// Without our clientState nothing shows that it was meant for this box.
			if known && counts(v.Kind, reason) {
				if last := r.s.LastRead; reason == tokenTime && ended.After(last) && r.now().Sub(last) >= away {
					chat, _ := resource(n.Resource)
					r.s.Foreign.late(chat, v, i)
				} else {
					r.s.Foreign.add(v, i, reason)
				}
			}
			r.reject(v.ID, i, reason, v.about(raw)...)
		}
		switch {
		case misshapen:
			reject("item shape")
			continue
		case !known:
			reject("clientState")
			continue
		case n.TenantID == "":
			reject("company absent")
			continue
		case !r.ours(n.TenantID):
			reject(notOurs)
			continue
		// Basic lifecycle collections carry clientState without rich data.
		case fault != "" && (v.Kind != "lifecycle" || unread || len(tokens) > 0):
			reject(fault)
			continue
		}
		switch v.Kind {
		case "lifecycle":
			if err := r.lifecycle(ctx, v.ID, n, reject); err != nil {
				return err
			}
		case "notification":
			m, err := r.resolve(ctx, n, reject)
			if err != nil {
				return err
			}
			if m.ID != "" {
				if r.s.Foreign.taken(v, i) {
					r.missed() // the chats' history still has what was thrown away
				}
				m.row, m.told = v.ID, n.ChangeType == "created"
				batch[m.ChatID] = append(batch[m.ChatID], m)
			}
		default:
			reject("kind")
		}
	}
	// Only now has every item been looked at.
	if fault == "" {
		r.s.Checked[v.ID] = true
	}
	return nil
}

func (r *Reader) drain(ctx context.Context) (err error) {
	rows, err := r.inbox(ctx)
	if err != nil {
		return err
	}
	batch := map[string][]message{}
	pending := map[int64]bool{}
	defer func() {
		if err != nil && len(r.s.Rejected)+len(r.s.Checked) != 0 {
			if saveErr := r.save(); saveErr != nil {
				err = saveErr
			}
		}
	}()
	// Ask first about what gc was still working on. A message it holds after
	// all goes back to its row and its chat, and is sent again below.
	for key := range r.s.Waiting {
		if err := r.receipt(ctx, key); err != nil && err != errHeld {
			return err
		}
	}
	for chat := range r.s.Kept {
		batch[chat] = nil
	}
	for _, life := range []bool{true, false} {
		for _, v := range rows {
			if (v.Kind == "lifecycle") != life {
				continue
			}
			pending[v.ID] = true
			if r.s.Rows[v.ID] {
				continue
			}
			if err := r.handle(ctx, v, batch); err != nil {
				return err
			}
			if received := time.Unix(v.Received, 0).UTC(); received.After(r.s.LastNotice) {
				r.s.LastNotice = received
			}
		}
	}
	stay, err := r.reconcile(ctx, batch)
	if err != nil {
		return err
	}
	// A row with a message that gc holds is read again. One with a message
	// that gc still works on only waits for its ack.
	for id := range stay {
		delete(pending, id)
	}
	for _, w := range r.s.Waiting {
		for _, id := range w.Rows {
			stay[id] = true
		}
	}
	// A lost ack answer or crash after this save can only repeat the ack.
	r.s.Rows = pending
	maps.DeleteFunc(r.s.Rejected, func(id int64, _ map[int]bool) bool { return !stay[id] })
	maps.DeleteFunc(r.s.Checked, func(id int64, _ bool) bool { return !stay[id] })
	if err := r.save(); err != nil {
		return err
	}
	rows = slices.DeleteFunc(rows, func(v row) bool { return stay[v.ID] })
	for len(rows) > 0 {
		n := min(500, len(rows))
		ids := make([]int64, n)
		for i, v := range rows[:n] {
			ids[i] = v.ID
		}
		var answer struct{ OK bool }
		if err := r.gateway(ctx, "POST", "inbox/ack", map[string][]int64{"ids": ids}, &answer); err != nil || !answer.OK {
			return errRemote
		}
		r.s.LastAck = r.now()
		for _, id := range ids {
			delete(r.s.Rows, id)
		}
		rows = rows[n:]
		if err := r.save(); err != nil {
			return err
		}
	}
	return nil
}

// wanted says that a chat can have begun while Microsoft was quiet, and that
// the one more discovery between two daily ones is still to be made, or the one
// that gc teams resubscribe asks for. It waits until Microsoft tells the box of
// new chats again.
func (r *Reader) wanted() bool {
	s := &r.s
	return (s.Look || s.Began && !s.LastExtra.After(s.LastDaily)) && !r.silent(s.Confirmed)
}

// readBack is how long before its newest version a chat is read again. It is
// longer than the last of the readings below, so that a lively new chat does
// not hide its opening line from that one.
const readBack = 10 * time.Minute

// readAgain is when a new chat is read again after its first notice. The
// opening line can be written a moment before the event with which Microsoft
// announces the chat. If its own notice does not come, and Microsoft's list
// did not have it yet at the first reading, only these two find it.
var readAgain = []time.Duration{30 * time.Second, 5 * time.Minute}

// twice has a chat read again two times from now.
func (r *Reader) twice(chat string) {
	r.s.Again[chat] = nil
	for _, wait := range readAgain {
		r.s.Again[chat] = append(r.s.Again[chat], r.now().Add(wait))
	}
}

// again says that one of these readings is due.
func (r *Reader) again() bool {
	for _, times := range r.s.Again {
		for _, at := range times {
			if !at.After(r.now()) {
				return true
			}
		}
	}
	return false
}

// Reserve the daily scan before any network I/O. A new gap within that
// window can catch up known chats once. Only a time without notices, in which
// a chat can have begun, adds one more discovery before the next daily one. It
// is spent when the list was read to its end.
// The chats to read are kept on disk until each is read: gc or Graph can fail
// in between. It returns the rows of the messages that gc holds.
func (r *Reader) reconcile(ctx context.Context, batch map[string][]message) (map[int64]bool, error) {
	s := &r.s
	now := r.now()
	daily := now.Sub(s.LastDaily) >= 24*time.Hour
	if s.Gap || daily {
		if s.Gap {
			s.LastGap = now
			for id := range s.Cursor {
				s.Unread[id] = true
			}
		}
		if daily {
			s.LastDaily = now
		}
		s.Gap = false
		if err := r.save(); err != nil {
			return nil, err
		}
	}
	if daily || (r.wanted() && r.up() >= r.relist) {
		if err := pages(ctx, r, "me/chats", func(c struct{ ID string }) error {
			if validID(c.ID) {
				s.Unread[c.ID] = true
			}
			return nil
		}); err != nil {
			// The chats that are known go on. A wake does not bring the next
			// try forward.
			r.relist = r.up() + retryAfter
			r.log.Warn("Teams chats not listed")
		} else {
			if !daily && !s.Look {
				s.LastExtra = now
			}
			s.Began, s.Look = false, false
		}
		if err := r.save(); err != nil {
			return nil, err
		}
	}
	for id, times := range s.Again {
		left := slices.DeleteFunc(slices.Clone(times), func(at time.Time) bool { return !at.After(now) })
		if len(left) < len(times) {
			s.Again[id], s.Unread[id] = left, true
		} else if len(left) == 0 && !s.Cursor[id].IsZero() && !s.Unread[id] {
			delete(s.Again, id) // the last reading was made
		}
	}
	for id := range s.Unread {
		if _, ok := batch[id]; !ok {
			batch[id] = nil
		}
	}
	rows := map[int64]bool{}
	for chat, live := range batch {
		// A chat that cannot be read stays without a cursor. It is a new one
		// only once.
		if _, ok := s.Again[chat]; !ok && len(live) > 0 && s.Cursor[chat].IsZero() {
			r.twice(chat)
		}
		switch err := r.catchUp(ctx, chat, live); err {
		case nil:
			delete(s.Kept, chat)
			delete(s.Unread, chat)
		case errHeld:
			// The rest of this chat waits behind that message. Others go on.
			if !s.Kept[chat] {
				r.log.Warn("Teams chat waits behind a draft in the agent's input line")
			}
			s.Kept[chat] = true
			for _, m := range live {
				if !r.known(chat, m.deliveryKey()) {
					rows[m.row] = true
				}
			}
		default:
			return nil, err
		}
	}
	return rows, nil
}

func older(a, b message) int { return a.LastModifiedDateTime.Compare(b.LastModifiedDateTime) }

func (r *Reader) catchUp(ctx context.Context, chat string, live []message) error {
	cursor := r.s.Cursor[chat]
	if cursor.IsZero() {
		cursor = r.s.Started
	}
	// A chat without a trail is a new one, or one that an older version read.
	// That version did not write down which of the last lines it had seen, so
	// this reading does not go back before the cursor.
	from := cursor.Add(-time.Millisecond)
	if t, ok := r.s.Trail[chat]; ok {
		from = t.From
	}
	filter := "lastModifiedDateTime gt " + from.UTC().Format(time.RFC3339Nano)
	query := url.Values{"$filter": {filter}, "$orderby": {"lastModifiedDateTime desc"}, "$top": {strconv.Itoa(50)}}
	path := "chats/" + url.PathEscape(chat) + "/messages?" + query.Encode()
	var all []message
	events := map[string]bool{} // by id, as the list has them
	reason, err := readResource(ctx, func() error {
		all = slices.Clone(live) // sorted below, and the caller still reads live
		return pages(ctx, r, path, func(m message) error {
			if m.ChatID != chat || !validID(m.ID) {
				return errRemote
			}
			all = append(all, m)
			events[m.ID] = events[m.ID] || m.event()
			return nil
		})
	})
	if err != nil {
		return err
	}
	// A notice can leave out what the list says, also a list that was refused
	// after its first page.
	named := func(m message) message {
		if events[m.ID] && !m.event() {
			m.MessageType = "systemEventMessage"
		}
		return m
	}
	if reason != "" {
		// Leave the cursor in place. Do not accidentally advance it past
		// unread pages or count an already delivered version as rejected.
		if len(live) == 0 {
			r.log.Warn("Teams chat unavailable", "reason", reason)
		}
		for i, m := range live {
			live[i] = named(m)
		}
		// Who was taken out of a chat learns it by this notice alone.
		stay := r.stayed(chat)
		stay.learn(r.me, live)
		r.s.Stay[chat] = stay
		for _, m := range live {
			key := m.deliveryKey()
			if r.known(chat, key) || m.event() {
				// A saved receipt can still be pending. Resume it before ack.
				// An event of the chat is no lost message.
				if err := r.deliver(ctx, m); err != nil {
					return err
				}
				continue
			}
			if stay.place(m) == history {
				continue // a like on an old line is no lost message
			}
			r.drop(reason)
			if err := r.remember(key, reason); err != nil {
				return err
			}
		}
		return nil
	}
	// The API orders newest first. Stable sorting prefers an equally recent
	// sealed change (which names its change type) over the list snapshot.
	slices.SortStableFunc(all, older)
	for i, m := range all {
		all[i] = named(m)
	}
	stay := r.stayed(chat)
	stay.learn(r.me, all)
	lines := slices.DeleteFunc(slices.Clone(all), message.event)
	// A chat that no notice told of was found by a look, and is read at once
	// also without an event. In one that a notice told of, a line can wait, and
	// a list without a line says nothing yet.
	if _, met := r.s.Stay[chat]; !met && len(live) == 0 && len(stay.Turns) == 0 {
		stay.Turns = []turn{always}
	}
	// Microsoft can list the event of an adding later than the lines around it.
	// A line that needs it waits for the two readings of a new chat, and no
	// longer: it may be a new one.
	switch waits := stay.waits(lines); {
	case !waits:
		stay.Waits = false
	case !stay.Waits:
		stay.Waits = true
		r.twice(chat)
	case len(r.s.Again[chat]) == 0:
		stay.Waits = false
		stay.giveUp(lines)
		r.log.Warn("Teams does not say since when the account is in a chat; the lines that waited for it are handed on")
	}
	r.s.Stay[chat] = stay
	_, fresh := r.s.Again[chat]
	for _, m := range all {
		// The list can open later than the first notice of a new chat or of a
		// second adding comes. What was refused with it is not lost any more.
		if key := m.deliveryKey(); fresh && strings.HasPrefix(r.s.Results[key], refusedByGraph) {
			r.s.Drops[r.s.Results[key]]--
			r.forget(key)
			delete(r.s.Trail[chat].Seen, key)
		}
		if stay.place(m) == mine {
			if err := r.deliver(ctx, m); err != nil {
				return err
			}
			if !m.event() {
				stay.Ours[m.ID] = m.written()
			}
		}
		if m.LastModifiedDateTime.After(cursor) {
			cursor = m.LastModifiedDateTime
		}
	}
	r.s.Cursor[chat] = cursor
	if back := cursor.Add(-readBack); back.After(from) && !stay.Waits {
		from = back
	}
	// What was seen before stays, also when this list did not have it. What was
	// not handed on is not kept: an event that is listed late can change that.
	seen := map[string]time.Time{}
	maps.Copy(seen, r.s.Trail[chat].Seen)
	for _, m := range all {
		if stay.place(m) == mine {
			seen[m.deliveryKey()] = m.LastModifiedDateTime
		}
	}
	maps.DeleteFunc(seen, func(_ string, at time.Time) bool { return !at.After(from) })
	r.s.Trail[chat] = trail{From: from, Seen: seen}
	// The event of a removal can be told after a line that came later. An older
	// line needs a word of its own only where the events speak against it.
	maps.DeleteFunc(stay.Ours, func(_ string, at time.Time) bool { return !at.After(from) && stay.in(at) })
	r.s.Foreign.caughtUp(chat)
	return r.save()
}
