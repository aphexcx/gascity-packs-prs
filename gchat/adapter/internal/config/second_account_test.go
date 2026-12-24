package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// serviceFixture writes one service's folder in a city and returns its env
// file, settings and secrets folder.
func serviceFixture(t *testing.T, city, service, extra string) (env, settings, secrets string) {
	t.Helper()
	root := filepath.Join(city, ".gc", "services", service)
	secrets = filepath.Join(root, "secrets")
	if err := os.MkdirAll(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	env, settings = filepath.Join(secrets, "env"), filepath.Join(root, "config.toml")
	writeFixture(t, env, "GCHAT_PROJECT_ID=p\nGCHAT_PUBSUB_TOPIC=projects/p/topics/"+service+"\nGCHAT_PUBSUB_SUBSCRIPTION=projects/p/subscriptions/"+service+
		"\nGC_CITY_NAME=examplecity\nGC_API_BASE_URL=http://127.0.0.1:1\nGCHAT_OAUTH_CLIENT_FILE="+filepath.Join(secrets, "client.json")+"\n"+extra)
	writeFixture(t, settings, "[[identity]]\nname = '"+service+"-account'\nagent = 'mayor'\n")
	return env, settings, secrets
}

func TestSecondIdentityBlockIsRefused(t *testing.T) {
	env, settings, dir := configFixture(t)
	writeFixture(t, settings, "[[identity]]\nname='one'\nagent='mayor'\n[[identity]]\nname='two'\nagent='mayor'\n")
	_, err := Load(env, settings, dir)
	if err == nil {
		t.Fatal("a second [[identity]] block was accepted, and its account would never be served")
	}
	for _, want := range []string{settings, "2 [[identity]] blocks", "one adapter serves one Google Chat account", "second service"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
}

func TestEachServiceHasItsOwnPaths(t *testing.T) {
	city := t.TempDir()
	for _, tc := range []struct{ service, media string }{
		{"gchat", ".gc/gchat-media/inbound"}, // as it always was
		{"gchat-2", ".gc/gchat-2-media/inbound"},
	} {
		env, settings, secrets := serviceFixture(t, city, tc.service, "")
		for _, given := range []string{"", city} { // with and without gc's GC_CITY_PATH
			t.Setenv("GC_CITY_PATH", given)
			c, err := Load(env, settings, secrets)
			if err != nil {
				t.Fatal(err)
			}
			if c.City != city || c.Service != tc.service {
				t.Errorf("city %q service %q, want %q %q", c.City, c.Service, city, tc.service)
			}
			for what, pair := range map[string][2]string{
				"media":   {c.Endpoints.MediaDir, filepath.Join(city, tc.media)},
				"uploads": {c.Endpoints.UploadRoot, filepath.Join(city, ".gc/gchat-out")}, // read only, so shared
				"token":   {c.Identity().TokenFile, filepath.Join(secrets, "token.json")},
				"state":   {c.Endpoints.StateFile, filepath.Join(city, ".gc/services", tc.service, "state.json")},
			} {
				if pair[0] != pair[1] {
					t.Errorf("%s of %s: %s, want %s", what, tc.service, pair[0], pair[1])
				}
			}
		}
	}
}

func TestNoServiceReadsAnothersFiles(t *testing.T) {
	city := t.TempDir()
	for _, pair := range [][2]string{{"gchat-2", "gchat"}, {"gchat", "gchat-2"}} {
		self, other := pair[0], pair[1]
		_, _, otherSecrets := serviceFixture(t, city, other, "")
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(otherSecrets, link); err != nil {
			t.Fatal(err)
		}
		for what, extra := range map[string]string{
			"GCHAT_OAUTH_CLIENT_FILE": "GCHAT_OAUTH_CLIENT_FILE=" + otherSecrets + "/client.json\n",
			"the token file":          "GCHAT_TOKEN_FILE=" + otherSecrets + "/token.json\n",
			"GCHAT_STATE_FILE":        "GCHAT_STATE_FILE=" + filepath.Dir(otherSecrets) + "/state.json\n",
			"GCHAT_KEYHOLDER_SOCKET":  "GCHAT_TOKEN_SOURCE=keyholder\nGCHAT_KEYHOLDER_SOCKET=" + otherSecrets + "/keyholder.sock\n",
			"by a link":               "GCHAT_TOKEN_FILE=" + link + "/token.json\n",
			"by a relative path":      "GCHAT_TOKEN_FILE=../../" + other + "/secrets/token.json\n",
		} {
			env, settings, secrets := serviceFixture(t, city, self, extra)
			_, err := Load(env, settings, secrets)
			if err == nil {
				t.Errorf("%s took a path into %s: %s", self, other, what)
			} else if !strings.Contains(err.Error(), "the folder of the service "+other) {
				t.Errorf("%s, %s: %v", self, what, err)
			}
		}
		// The token file of the settings, and the whole secrets file.
		env, settings, secrets := serviceFixture(t, city, self, "")
		writeFixture(t, settings, "[[identity]]\nname='x'\nagent='mayor'\ntoken_file='"+otherSecrets+"/token.json'\n")
		if _, err := Load(env, settings, secrets); err == nil {
			t.Errorf("%s took the token file of %s from its settings", self, other)
		}
		if _, err := Load(filepath.Join(otherSecrets, "env"), "", secrets); err == nil {
			t.Errorf("%s read the secrets file of %s", self, other)
		}
		// Its own files, however they are named, stay allowed.
		if err := os.Symlink(secrets, link+"-own"); err != nil {
			t.Fatal(err)
		}
		env, settings, secrets = serviceFixture(t, city, self, "GCHAT_TOKEN_FILE="+link+"-own/token.json\n")
		if _, err := Load(env, settings, secrets); err != nil {
			t.Errorf("%s was refused its own file: %v", self, err)
		}
	}
}

func TestHintNamesTheAccountOfASecondServiceOnly(t *testing.T) {
	const text = "run gc gchat auth --check. Read: gc gchat read --space spaces/A; gc gchat reply-current --to M. The gchat adapter waits."
	for service, want := range map[string]string{
		"": text, "gchat": text,
		"gchat-2": "run gc gchat auth --account second --check. Read: gc gchat read --account second --space spaces/A; gc gchat reply-current --account second --to M. The gchat adapter waits.",
	} {
		c := &Config{Service: service}
		c.Settings.Identities = []Identity{{Name: "second", Agent: "mayor"}}
		if got := c.Hint(text); got != want {
			t.Errorf("service %q:\n got %s\nwant %s", service, got, want)
		}
	}
}
