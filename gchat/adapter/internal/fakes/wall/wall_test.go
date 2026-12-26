package wall

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(Run(m)) }

// A caller with a gc on the path, in GC_BIN and in the home folder, and with
// keys in each place the adapter reads one from. gc only writes down that it ran.
func caller(t *testing.T) (env []string, ran string) {
	t.Helper()
	dir := t.TempDir()
	home, ran := filepath.Join(dir, "home"), filepath.Join(dir, "ran")
	for name, text := range map[string]string{
		"home/.local/bin/gc":                "#!/bin/sh\necho \"$*\" >> '" + ran + "'\n",
		"home/.gc/keys/city.ed25519":        "key",
		"home/.config/gc-gchat-adapter/env": "GCHAT_PROJECT_ID=key\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	gc := filepath.Join(home, ".local/bin/gc")
	return append(os.Environ(), "PATH="+filepath.Dir(gc)+string(os.PathListSeparator)+os.Getenv("PATH"), "HOME="+home, "GC_BIN="+gc,
		"GC_HOME="+filepath.Join(home, ".gc"), "GC_SERVICE_SECRETS_DIR="+filepath.Join(home, ".config/gc-gchat-adapter"),
		"GC_API_BASE_URL=http://127.0.0.1:1", "JEV_API_KEY=key", "GOOGLE_APPLICATION_CREDENTIALS="+filepath.Join(home, ".gc/keys/city.ed25519")), ran
}

func TestNoTestReachesTheCallersGCOrKeys(t *testing.T) {
	env, ran := caller(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestBehindTheWall$", "-test.v")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestBehindTheWall") {
		t.Fatalf("behind the wall: %v\n%s", err, out)
	}
	if calls, err := os.ReadFile(ran); !os.IsNotExist(err) {
		t.Fatalf("the caller's gc ran: %q %v", calls, err)
	}
}

// TestBehindTheWall is a test that forgot its stand-in.
func TestBehindTheWall(t *testing.T) {
	// As the adapter runs it, and as a script under test does.
	if out, err := exec.Command(cmp.Or(os.Getenv("GC_BIN"), "gc"), "mail", "send", "mayor").CombinedOutput(); err == nil || !strings.Contains(string(out), "a test has no gc unless it brings one") {
		t.Errorf("gc by its name: %v %s", err, out)
	}
	if out, err := exec.Command("sh", "-c", `"${GC_BIN:-gc}" mail send mayor || PATH="$HOME/.local/bin:$PATH" gc mail send mayor`).CombinedOutput(); err == nil {
		t.Errorf("gc in a script: %s", out)
	}
	for _, key := range []string{".gc/keys/city.ed25519", ".config/gc-gchat-adapter/env"} {
		if _, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), key)); !os.IsNotExist(err) {
			t.Errorf("%s can be read: %v", key, err)
		}
	}
	for _, name := range []string{"GC_BIN", "GC_HOME", "GC_SERVICE_SECRETS_DIR", "GC_API_BASE_URL", "JEV_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"} {
		if _, set := os.LookupEnv(name); set {
			t.Errorf("%s is set", name)
		}
	}
}

func TestAWallWithAHoleIsFound(t *testing.T) {
	dir := filepath.Dir(os.Getenv("PATH"))
	if err := open(dir); err != nil {
		t.Fatalf("the wall as it stands: %v", err)
	}
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "gc"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, hole := range []struct{ name, value, want string }{
		{"PATH", os.Getenv("PATH") + string(os.PathListSeparator) + elsewhere, "PATH is the caller's"},
		{"HOME", elsewhere, "HOME is the caller's"},
		{"GC_BIN", filepath.Join(elsewhere, "gc"), "GC_BIN is the caller's"},
		{"JEV_API_KEY", "a-key", "JEV_API_KEY is the caller's"},
	} {
		t.Run(hole.name, func(t *testing.T) {
			t.Setenv(hole.name, hole.value)
			if err := open(dir); err == nil || err.Error() != hole.want {
				t.Fatalf("got %v, want %q", err, hole.want)
			}
		})
	}
	t.Run("a file in the home folder", func(t *testing.T) {
		file := filepath.Join(os.Getenv("HOME"), "key")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Remove(file) }()
		if err := open(dir); err == nil {
			t.Fatal("not found")
		}
	})
	t.Run("no stand-in, or a link to a real gc", func(t *testing.T) {
		gc := filepath.Join(dir, "bin/gc")
		if err := os.Rename(gc, gc+".away"); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Rename(gc+".away", gc) }()
		if err := open(dir); err == nil {
			t.Fatal("none: not found")
		}
		if err := os.Symlink(filepath.Join(elsewhere, "gc"), gc); err != nil {
			t.Fatal(err)
		}
		if err := open(dir); err == nil {
			t.Fatal("a link: not found")
		}
	})
}

type tests struct{ ran bool }

func (m *tests) Run() int { m.ran = true; return 0 }

func TestWithoutTheWallNoTestRuns(t *testing.T) {
	for name, shut := range map[string]func(string) error{
		"it cannot be built":      func(string) error { return os.ErrPermission },
		"a gc can still be found": func(string) error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			env, ran := caller(t)
			for _, pair := range env {
				name, value, _ := strings.Cut(pair, "=")
				t.Setenv(name, value)
			}
			m := new(tests)
			if code := run(m, shut); code == 0 || m.ran {
				t.Fatalf("code %d, ran %v", code, m.ran)
			}
			if _, err := os.Stat(ran); !os.IsNotExist(err) {
				t.Fatalf("the caller's gc ran: %v", err)
			}
		})
	}
}

// A package without a TestMain of its own would run its tests in the open.
func TestEveryPackageRunsBehindTheWall(t *testing.T) {
	behind := map[string]bool{}
	err := filepath.WalkDir("../../..", func(path string, entry os.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, "_test.go") {
			return err
		}
		text, err := os.ReadFile(path)
		dir := filepath.Dir(path)
		behind[dir] = behind[dir] || strings.Contains(string(text), "\nfunc TestMain(") && strings.Contains(string(text), "wall.Run(m)")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(behind) < 20 {
		t.Fatalf("found only %d packages with tests", len(behind))
	}
	for dir, ok := range behind {
		if !ok {
			t.Errorf("%s: its tests do not start through wall.Run", dir)
		}
	}
}
