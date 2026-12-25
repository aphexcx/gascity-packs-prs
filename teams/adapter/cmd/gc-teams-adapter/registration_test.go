package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"
)

// gc's own schema for POST /extmsg/adapters, from its internal/api/openapi.json
// at 7826259f with the capabilities reference resolved and descriptions left out.
//
//go:embed testdata/gc-adapter-registration.schema.json
var registrationSchema []byte

type schema struct {
	Type                 string
	Properties           map[string]schema
	Required             []string
	AdditionalProperties *bool
	MinLength            int
	Enum                 []string
}

// faults names what gc would refuse with HTTP 422. It covers the keywords
// that this one schema uses.
func (s schema) faults(path string, v any) (out []string) {
	switch s.Type {
	case "object":
		fields, ok := v.(map[string]any)
		if !ok {
			return []string{path + ": not an object"}
		}
		for _, name := range s.Required {
			if _, ok := fields[name]; !ok {
				out = append(out, path+": missing "+name)
			}
		}
		for name, field := range fields {
			rule, known := s.Properties[name]
			if !known {
				if s.AdditionalProperties != nil && !*s.AdditionalProperties {
					out = append(out, path+": unexpected "+name)
				}
				continue
			}
			out = append(out, rule.faults(path+"."+name, field)...)
		}
	case "string":
		text, ok := v.(string)
		if !ok || len(text) < s.MinLength || (s.Enum != nil && !slices.Contains(s.Enum, text)) {
			out = append(out, path+": not an accepted string")
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			out = append(out, path+": not a boolean")
		}
	case "integer":
		if n, ok := v.(float64); !ok || n != float64(int64(n)) {
			out = append(out, path+": not an integer")
		}
	default:
		out = append(out, path+": the schema has a type this check does not know")
	}
	slices.Sort(out)
	return out
}

func registrationFaults(t *testing.T, body any) []string {
	t.Helper()
	var s schema
	if err := json.Unmarshal(registrationSchema, &s); err != nil {
		t.Fatal(err)
	}
	return s.faults("body", body)
}

func TestRegistrationFitsGCSchema(t *testing.T) {
	b := startBox(t, func(http.ResponseWriter, *http.Request) {})
	select {
	case reg := <-b.registered:
		want := map[string]any{"SupportsChildConversations": false, "SupportsAttachments": false, "MaxMessageLength": 80000.0}
		if fmt.Sprint(reg["capabilities"]) != fmt.Sprint(want) {
			t.Errorf("capabilities %v, want %v", reg["capabilities"], want)
		}
	case faults := <-b.refused:
		t.Fatalf("gc answers this registration with 422: %v", faults)
	case <-time.After(10 * time.Second):
		t.Fatal("no registration")
	}
}

// The check itself must refuse what gc refuses.
func TestRegistrationSchemaCheck(t *testing.T) {
	full := `{"SupportsChildConversations":false,"SupportsAttachments":false,"MaxMessageLength":1}`
	for body, ok := range map[string]bool{
		`{"provider":"teams","account_id":"a","capabilities":` + full + `}`:             true,
		`{"provider":"teams","account_id":"a"}`:                                         true,
		`{"provider":"teams","account_id":"a","capabilities":{}}`:                       false,
		`{"provider":"teams","account_id":"a","capabilities":{"max_message_length":1}}`: false,
		`{"provider":"teams","account_id":"","capabilities":` + full + `}`:              false,
		`{"provider":"teams","account_id":"a","capabilities":` + full + `,"extra":1}`:   false,
		`{"provider":"teams","account_id":"a","capabilities":{"SupportsChildConversations":false,
		  "SupportsAttachments":"no","MaxMessageLength":1.5}}`: false,
	} {
		var v any
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		if faults := registrationFaults(t, v); (len(faults) == 0) != ok {
			t.Errorf("%s: %v", body, faults)
		}
	}
}
