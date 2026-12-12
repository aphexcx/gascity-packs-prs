// Package notice sends the operator one notice per credential outage.
//
// An outage runs from the key holder's first permanent refusal until a token
// is served again. Its start and whether its notice went out are kept in a
// small state file, so a restart inside the outage sends nothing new, and gc's
// --dedup key names the outage by its start, as gchat's does.
package notice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"teams-adapter/internal/keyholder"
)

// Sender delivers one notice. GCMail is the production sender.
type Sender func(ctx context.Context, agent, subject, message, dedup string) error

// Subject is the subject line of the credentials notice.
const Subject = "teams: credentials"

type persisted struct {
	CredentialOutage time.Time `json:"credential_outage,omitzero"`
	NoticeSent       bool      `json:"credential_notice_sent,omitempty"`
}

// Notifier keeps the outage record and sends its notice once.
type Notifier struct {
	path  string
	agent string
	send  Sender
	log   *slog.Logger

	mu    sync.Mutex
	state persisted
}

// New loads the outage record from path. A missing file is no outage; an
// unreadable one is logged and replaced, never a reason to stop the service.
func New(path, agent string, send Sender, log *slog.Logger) (*Notifier, error) {
	if path == "" {
		return nil, errors.New("notice: state file path is required")
	}
	n := &Notifier{path: path, agent: agent, send: send, log: log}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		log.Warn("state file unreadable; starting with no outage on record", "operation", "notice", "error", err.Error())
	default:
		if err := json.Unmarshal(raw, &n.state); err != nil {
			n.state = persisted{}
			log.Warn("state file malformed; starting with no outage on record", "operation", "notice")
		}
	}
	return n, nil
}

// Outage is the start of the running outage, or zero.
func (n *Notifier) Outage() time.Time {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.state.CredentialOutage
}

// Refused records a permanent refusal: it starts an outage if none is running
// and sends its notice if that has not gone out yet. A failed send is retried
// at the next refusal.
func (n *Notifier) Refused(ctx context.Context, code string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.state.CredentialOutage.IsZero() {
		n.state = persisted{CredentialOutage: time.Now().UTC()}
		if err := n.save(); err != nil {
			n.log.Warn("credential outage not saved; a restart inside it may notify again", "operation", "notice", "error", err.Error())
		}
	}
	if n.state.NoticeSent {
		return
	}
	dedup := "teams:credentials:" + n.state.CredentialOutage.Format(time.RFC3339Nano)
	sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := n.send(sendCtx, n.agent, Subject, Message(code), dedup); err != nil {
		n.log.Warn("operator notice failed; retried at the next refusal", "operation", "notice", "error", err.Error())
		return
	}
	n.state.NoticeSent = true
	if err := n.save(); err != nil {
		n.log.Warn("notice not recorded; a restart inside this outage may notify again", "operation", "notice", "error", err.Error())
	}
}

// Recovered ends the running outage, if any, with one log line and no notice.
func (n *Notifier) Recovered() {
	n.mu.Lock()
	defer n.mu.Unlock()
	since := n.state.CredentialOutage
	if since.IsZero() {
		return
	}
	n.state = persisted{}
	if err := n.save(); err != nil {
		n.state.CredentialOutage = since
		n.log.Warn("credential recovery not saved; retried at the next token", "operation", "notice", "error", err.Error())
		return
	}
	n.log.Info("credentials recovered", "operation", "notice", "outage", time.Since(since).Round(time.Second).String())
}

// Message is the notice body for a refusal code.
func Message(code string) string {
	return fmt.Sprintf("The box's Teams sign-in does not work: the key holder answered %s (%s). "+
		"The adapter asks again every 30 seconds and recovers without a restart; gc teams status shows its state.",
		quoted(code), keyholder.Explain(code))
}

func quoted(code string) string {
	if code == "" {
		return "without a code"
	}
	return code
}

func (n *Notifier) save() error {
	raw, err := json.Marshal(n.state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(n.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(n.path), ".state-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, n.path)
}

// GCMail sends one notice with gc mail, through GC_BIN when it is set. gc
// holds back a mail while an earlier one with the same dedup key is unread.
func GCMail(ctx context.Context, agent, subject, message, dedup string) error {
	bin := os.Getenv("GC_BIN")
	if bin == "" {
		bin = "gc"
	}
	return exec.CommandContext(ctx, bin, "mail", "send", agent, "--dedup", dedup, "-s", subject, "-m", message).Run()
}
