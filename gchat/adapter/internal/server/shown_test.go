package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gchat-adapter/internal/fakes/fakedoor"
)

// adapterAnswer is an adapter answer as a test reads it. A failure that
// prints one names its case and never a one-time code's value: its "code"
// prints as [code].
type adapterAnswer map[string]any

func (a adapterAnswer) String() string {
	shown := make(map[string]any, len(a))
	for key, value := range a {
		shown[key] = value
	}
	if _, ok := shown["code"]; ok {
		shown["code"] = "[code]"
	}
	return fmt.Sprint(shown)
}

// shownBody is a raw answer as a failure may print it: decoded and shown as
// adapterAnswer shows it, or only its length when it is not one JSON object.
func shownBody(b []byte) string {
	var v map[string]any
	if json.Unmarshal(b, &v) != nil {
		return fmt.Sprintf("[%d bytes, not shown]", len(b))
	}
	return adapterAnswer(v).String()
}

// TestChatOwnerFailuresNeverPrintACode: what a failing test prints of an
// adapter answer, a raw answer or the stand-in door's lines carries no
// one-time code's value. The code here is made up.
func TestChatOwnerFailuresNeverPrintACode(t *testing.T) {
	const code = "QRSTUVWX23"
	printed := []string{
		fmt.Sprintf("%v", adapterAnswer{"result": "requested", "code": code}),
		fmt.Sprintf("%+v", adapterAnswer{"result": "requested", "code": code}),
		shownBody([]byte(`{"result":"requested","code":"` + code + `"}`)),
		shownBody([]byte(`not json ` + code)),
		fmt.Sprintf("%v", fakedoor.Lines{{"request": "take", "code": code, "sender": "users/1"}}),
		fmt.Sprintf("%v", fakedoor.Lines{{"unparsed": `{"request":"take","code":"` + code + `"`}}),
	}
	for i, p := range printed {
		if strings.Contains(p, code) {
			t.Errorf("print %d carries the code", i)
		}
	}
	if !strings.Contains(printed[0], "requested") || !strings.Contains(printed[4], "users/1") {
		t.Error("the prints lost what is not a code")
	}
}
