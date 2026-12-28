package main

// extmsg_envelope.go — the two envelopes gc writes around an extmsg line
// (gascity internal/api/handler_extmsg.go formatExtmsgNotifyReminder): the
// long form, and the short form this adapter registers with
// envelope_format "short". The company renderer prints the short form
// itself (company_reminder.go), and the transcript matchers that prove a
// line was ingested (ingestion_observer.go, handoff_delivery.go) accept
// both: a gc that predates envelope_format keeps the long form, and a line
// delivered before the adapter's upgrade stays in the transcript in it.

// extmsgEnvelopeFormatShort is the envelope_format value this adapter
// registers: "Slack <C>:" for the header and "ts=<ts> (thread=<R>)" for the
// message line, gc's labels for the same fields.
const extmsgEnvelopeFormatShort = "short"

// extmsgEnvelope is one envelope form's labels.
type extmsgEnvelope struct {
	short bool
}

var (
	extmsgEnvelopeLong  = extmsgEnvelope{}
	extmsgEnvelopeShort = extmsgEnvelope{short: true}
	// extmsgEnvelopes lists every form a transcript may hold.
	extmsgEnvelopes = []extmsgEnvelope{extmsgEnvelopeShort, extmsgEnvelopeLong}
)

// header is the envelope's first line and the start of its sender line,
// from just after "<system-reminder>\n" to just after the sender's "- ".
func (e extmsgEnvelope) header(provider, channel string) string {
	if e.short {
		return extmsgProviderDisplay(provider) + " " + channel + ":\n\n- "
	}
	return "New message in shared conversation " + provider + "/" + channel + ":\n\n- "
}

// footerLabel starts the message line gc writes after the sender's text.
func (e extmsgEnvelope) footerLabel() string {
	if e.short {
		return "\n\nts="
	}
	return "\n\nMessage id: "
}

// footer is the message line naming ts and, for a thread reply, its root.
func (e extmsgEnvelope) footer(ts, threadTS string) string {
	f := e.footerLabel() + ts
	if threadTS != "" {
		if e.short {
			f += " (thread=" + threadTS + ")"
		} else {
			f += " (in thread " + threadTS + ")"
		}
	}
	return f
}

// extmsgProviderDisplay is gc's titleCaseProvider: the provider name with
// an ASCII lowercase first letter raised.
func extmsgProviderDisplay(provider string) string {
	if provider == "" {
		return ""
	}
	if first := provider[0]; first >= 'a' && first <= 'z' {
		return string(first-'a'+'A') + provider[1:]
	}
	return provider
}
