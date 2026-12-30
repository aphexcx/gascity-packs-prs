package inbound

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// signInService is Microsoft's public sign-in service. It says without a
// sign-in which company a domain belongs to: the issuer in the domain's OpenID
// configuration carries the company's id
// (learn.microsoft.com/entra/identity-platform/v2-protocols-oidc).
const signInService = "https://login.microsoftonline.com/"

var (
	companyID     = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	companyDomain = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
	companyIssuer = regexp.MustCompile(`^https://login\.microsoftonline\.com/([^/]+)/v2\.0$`)
)

// findCompany settles which company this box takes notices of. Microsoft names
// a company by its id alone, and the key holder can be set to the id or to one
// of the company's domains. An id that was found once stays in the state file,
// so no later question can make the box deaf.
func (r *Reader) findCompany(ctx context.Context, setting string) error {
	name := strings.ToLower(setting)
	switch {
	case companyID.MatchString(name):
		r.domain, r.company, r.lost = "", name, ""
		return nil
	case r.company != "" && r.domain == name:
		r.lost = ""
		return nil
	case r.s.Domain == name && companyID.MatchString(r.s.Company):
		r.domain, r.company, r.lost = name, r.s.Company, ""
		return nil
	}
	const cure = "so no message from Teams is read; set the key holder to the company's id or to one of its domains"
	if len(name) > 253 || !companyDomain.MatchString(name) {
		return r.lose("neither an id nor a domain", fmt.Sprintf("The key holder is set to %q, which is neither a company's id nor a domain, %s", setting, cure))
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var about struct{ Issuer string }
	err := request(ctx, "GET", r.signIn+name+"/v2.0/.well-known/openid-configuration", "", nil, &about)
	if err == responseCode(400) || err == responseCode(404) {
		return r.lose("unknown to Microsoft", fmt.Sprintf("Microsoft knows no company by the domain %q that the key holder is set to, %s", setting, cure))
	}
	found := companyIssuer.FindStringSubmatch(strings.ToLower(about.Issuer))
	if err != nil || found == nil || !companyID.MatchString(found[1]) {
		return r.lose("no answer from Microsoft", fmt.Sprintf("Microsoft did not say which company the domain %q belongs to, so no message from Teams is read yet; "+
			"the adapter asks again by itself every half minute, and nobody has to act unless this lasts", setting))
	}
	r.domain, r.company, r.lost = name, found[1], ""
	r.log.Info("Teams company found by its domain")
	return nil
}

// lose keeps the sentence for a person. The log has the cause alone, once.
func (r *Reader) lose(cause, sentence string) error {
	if r.lost != sentence {
		r.log.Warn("Teams company not known", "reason", cause)
	}
	r.lost = sentence
	return errRemote
}

// ours says that an id is the box's company. Capital letters say nothing.
func (r *Reader) ours(id string) bool { return r.company != "" && strings.EqualFold(id, r.company) }

// The checks that compare with the box's company.
const (
	notOurs      = "company not ours"
	tokenCompany = "token company"
	tokenIssuer  = "token issuer or version"
)

// foreign counts the notices that were thrown away because they are not for
// the box's company, since the last message that was taken. Every message can
// go that way while all else looks well, so the status shows it.
type foreign struct {
	Count         int
	Reason        string    // of the last one
	Since         time.Time // when the first one came
	Received, Row int64     // of the last one
}

func (f *foreign) refused(v row, reason string) {
	if !slices.Contains([]string{notOurs, tokenCompany, tokenIssuer}, reason) {
		return
	}
	if f.Count == 0 {
		f.Since = time.Unix(v.Received, 0).UTC()
	}
	f.Count++
	f.Reason = reason
	if f.before(v) {
		f.Received, f.Row = v.Received, v.ID
	}
}

// taken forgets them at a message that came later, and says whether there were
// any. A row that gc holds is read again at every cycle, and says nothing
// about what came after it.
func (f *foreign) taken(v row) bool {
	if f.Count == 0 || !f.before(v) {
		return false
	}
	*f = foreign{}
	return true
}

func (f *foreign) before(v row) bool {
	return v.Received > f.Received || (v.Received == f.Received && v.ID > f.Row)
}

func (f foreign) String() string {
	return fmt.Sprintf("Teams notices are thrown away (%d so far, %q): they are not for the company that this box is set to, so messages may not arrive; "+
		"check that company at the key holder, and if it is right, tell whoever runs the box. The next message that gets through clears this", f.Count, f.Reason)
}
