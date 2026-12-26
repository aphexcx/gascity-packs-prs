package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func nameStoreConfig(t *testing.T, extra map[string]string) config {
	t.Helper()
	env := baseSlackEnv()
	for k, v := range extra {
		env[k] = v
	}
	cfg, err := loadConfigFromEnv(stubEnv(env))
	if err != nil {
		t.Fatalf("loadConfigFromEnv: %v", err)
	}
	return cfg
}

// The names, pictures and handles of a city live in the city's folder: a
// reboot empties /tmp.
func TestNameStoresDefaultToTheCityFolder(t *testing.T) {
	cfg := nameStoreConfig(t, map[string]string{"GC_CITY_PATH": "/example/city"})
	if want := "/example/city/.gc/slack/identities.json"; cfg.identityStorePath != want {
		t.Errorf("identityStorePath = %q, want %q", cfg.identityStorePath, want)
	}
	if want := "/example/city/.gc/slack/handle-aliases.json"; cfg.handleAliasStorePath != want {
		t.Errorf("handleAliasStorePath = %q, want %q", cfg.handleAliasStorePath, want)
	}
}

func TestNameStorePathsThatAreGivenWin(t *testing.T) {
	cfg := nameStoreConfig(t, map[string]string{
		"GC_CITY_PATH": "/example/city", "IDENTITY_STORE_PATH": "/given/names.json", "HANDLE_ALIAS_STORE_PATH": "/given/handles.json",
	})
	if cfg.identityStorePath != "/given/names.json" || cfg.handleAliasStorePath != "/given/handles.json" {
		t.Errorf("stores = %q, %q, want the given paths", cfg.identityStorePath, cfg.handleAliasStorePath)
	}
}

// Without a city the stores stay where they were, and there a start in a city
// looks for what an older version left.
func TestNameStoresWithoutACityStayInTmp(t *testing.T) {
	cfg := nameStoreConfig(t, nil)
	if cfg.identityStorePath != "/tmp/gc-slack-adapter/identities.json" || cfg.handleAliasStorePath != "/tmp/gc-slack-adapter/handle-aliases.json" {
		t.Errorf("stores = %q, %q, want the two /tmp/gc-slack-adapter files", cfg.identityStorePath, cfg.handleAliasStorePath)
	}
	if productionOldStoreDir != filepath.Dir(cfg.identityStorePath) {
		t.Errorf("a start in a city looks in %q for the old stores", productionOldStoreDir)
	}
}

func writeTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// The whole start, main() in a process of its own. The old folder is one of
// the test's own.
func TestAStartTakesOverTheOldNameStores(t *testing.T) {
	const (
		oldNames   = `{"gc-1": {"username": "Example Seat", "icon_url": "https://example.com/seat.png"}}`
		oldHandles = `{"example": "gc-1"}`
		cityNames  = `{"gc-9": {"username": "City Seat"}}`
		cityAlias  = `{"city": "gc-9"}`
	)
	gc := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer gc.Close()
	for _, tc := range []struct {
		name                 string
		oldNames, oldHandles string // what the old folder holds, "" = no file
		cityNames, cityAlias string // what the city's folder holds
		given                bool   // both paths are given
		takes                bool   // the start itself fills both stores
		// What the two stores hold after one more name and one more handle.
		wantNames, wantHandles []string
		notWanted              []string
		wantLog                []string
	}{
		{name: "the city has none", takes: true, oldNames: oldNames, oldHandles: oldHandles,
			wantNames: []string{"Example Seat", "https://example.com/seat.png", "New Seat"}, wantHandles: []string{`"example": "gc-1"`, `"new": "gc-2"`}},
		{name: "the city has its own", oldNames: oldNames, oldHandles: oldHandles, cityNames: cityNames, cityAlias: cityAlias,
			wantNames: []string{"City Seat", "New Seat"}, wantHandles: []string{`"city": "gc-9"`, `"new": "gc-2"`}, notWanted: []string{"gc-1"}},
		{name: "one of each", oldNames: oldNames, oldHandles: oldHandles, cityAlias: cityAlias,
			wantNames: []string{"Example Seat", "New Seat"}, wantHandles: []string{`"city": "gc-9"`}, notWanted: []string{`"example"`}},
		{name: "no old files", wantNames: []string{"New Seat"}, wantHandles: []string{`"new": "gc-2"`}},
		{name: "old files that cannot be read", oldNames: "{broken", oldHandles: `["not", "a", "map"]`,
			wantNames: []string{"New Seat"}, wantHandles: []string{`"new": "gc-2"`}, wantLog: []string{"identities.json failed: ", "handle-aliases.json failed: "}},
		{name: "paths that are given", oldNames: oldNames, oldHandles: oldHandles, given: true,
			wantNames: []string{"New Seat"}, wantHandles: []string{`"new": "gc-2"`}, notWanted: []string{"gc-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			city, old := t.TempDir(), t.TempDir()
			state := filepath.Join(city, ".gc", "slack")
			names, handles := filepath.Join(state, "identities.json"), filepath.Join(state, "handle-aliases.json")
			env := []string{"GC_CITY_PATH=" + city, "SLACK_TEST_OLD_STORE_DIR=" + old, "IDENTITY_STORE_PATH=", "HANDLE_ALIAS_STORE_PATH="}
			if tc.given {
				names, handles = filepath.Join(city, "given", "names.json"), filepath.Join(city, "given", "handles.json")
				env = append(env, "IDENTITY_STORE_PATH="+names, "HANDLE_ALIAS_STORE_PATH="+handles)
			}
			oldFiles := map[string]string{filepath.Join(old, "identities.json"): tc.oldNames, filepath.Join(old, "handle-aliases.json"): tc.oldHandles}
			for path, content := range oldFiles {
				if content != "" {
					writeTestFile(t, path, content, 0o644)
				}
			}
			if tc.cityNames != "" {
				writeTestFile(t, names, tc.cityNames, 0o600)
			}
			if tc.cityAlias != "" {
				writeTestFile(t, handles, tc.cityAlias, 0o600)
			}

			p := startRegistrationProcess(t, gc.URL, env...)
			p.waitHealth(t, "ok", 20*time.Second)
			// The records are on disk before anybody writes one, and the running
			// adapter knows them: its next save keeps them.
			if tc.takes {
				for path, want := range map[string]string{names: "Example Seat", handles: "gc-1"} {
					if got := readFileString(t, path); !strings.Contains(got, want) {
						t.Errorf("%s after the start = %q, want %q in it", filepath.Base(path), got, want)
					}
				}
			}
			client := &http.Client{Transport: p.client.Transport, Timeout: 20 * time.Second}
			for path, body := range map[string]string{"/identity": `{"session_id":"gc-2","username":"New Seat"}`, "/handle-alias": `{"handle":"new","session_id":"gc-2"}`} {
				resp, err := client.Post("http://gc-service"+path, "application/json", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("POST %s = %d", path, resp.StatusCode)
				}
			}

			gotNames, gotHandles, log := readFileString(t, names), readFileString(t, handles), readFileString(t, p.log)
			for _, want := range tc.wantNames {
				if !strings.Contains(gotNames, want) {
					t.Errorf("names = %s\nwant %q in it", gotNames, want)
				}
			}
			for _, want := range tc.wantHandles {
				if !strings.Contains(gotHandles, want) {
					t.Errorf("handles = %s\nwant %q in it", gotHandles, want)
				}
			}
			for _, not := range tc.notWanted {
				if strings.Contains(gotHandles, not) || (not == "gc-1" && strings.Contains(gotNames, not)) {
					t.Errorf("%q was taken over: names = %s\nhandles = %s", not, gotNames, gotHandles)
				}
			}
			for _, want := range tc.wantLog {
				if !strings.Contains(log, want) {
					t.Errorf("the log lacks %q:\n%s", want, log)
				}
			}
			for path, mode := range map[string]os.FileMode{names: 0o600, handles: 0o600, filepath.Dir(names): 0o700} {
				if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
					t.Errorf("%s: mode %v, err %v, want %v", path, info.Mode().Perm(), err, mode)
				}
			}
			// The old files keep their content, for a way back and for another
			// city that shared them.
			for path, content := range oldFiles {
				if got, err := os.ReadFile(path); (content != "" && string(got) != content) || (content == "" && !os.IsNotExist(err)) {
					t.Errorf("%s = %q, err %v, want it untouched: %q", path, got, err, content)
				}
				if info, err := os.Stat(path); err == nil && !tc.given && info.Mode().Perm() != 0o600 {
					t.Errorf("%s: mode %v, want it private, as every start made it before", path, info.Mode().Perm())
				}
			}
		})
	}
}

// A folder that takes no file: the start goes on, and the adapter still knows
// the old records, so the first save that works has them.
func TestAnOldNameStoreIsKnownWhenTheSaveFails(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes to a read-only folder")
	}
	old, city := filepath.Join(t.TempDir(), "identities.json"), t.TempDir()
	writeTestFile(t, old, `{"gc-1": {"username": "Example Seat"}}`, 0o600)
	store := filepath.Join(city, "identities.json")
	reg, err := newIdentityRegistry(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(city, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(city, 0o700)
	takeOverOldStore("identity registry", old, store, reg.takeOver)
	if _, err := os.Stat(store); !os.IsNotExist(err) {
		t.Fatalf("the save did not fail: %v", err)
	}
	if err := os.Chmod(city, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := reg.Set("gc-2", identityRecord{Username: "New Seat"}); err != nil {
		t.Fatal(err)
	}
	if got := readFileString(t, store); !strings.Contains(got, "Example Seat") || !strings.Contains(got, "New Seat") {
		t.Errorf("store = %s, want both seats", got)
	}
}
