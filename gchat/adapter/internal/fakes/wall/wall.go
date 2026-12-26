// Package wall shuts the tests off from the machine they run on. The adapter
// writes to agents by running gc, so a test that forgets its stand-in would
// write to a real one, and a key in the caller's environment would be used.
package wall

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// The programs that the pack's scripts and the tests' stand-ins run by name,
// and what go build may ask for. gc is not one of them. A script that lacks one
// can go wrong without a word, so a new tool is added here.
var tools = strings.Fields(`awk basename bash cat chmod curl cut date dirname env find grep head jq ln ls mkdir mktemp mv od paste
	printenv rm sed sh sleep sort tail touch tr uniq wc go git as cc clang gcc ld`)

// The names of the caller's environment that a test may see: where Go keeps
// its things, how it runs, and the switches of single tests.
var kept = strings.Fields(`TMPDIR TZ GOROOT GOENV GOCACHE GOMODCACHE GOFLAGS GOTOOLCHAIN GOPROXY GOSUMDB
	GODEBUG GORACE GOMAXPROCS GOTRACEBACK GOCOVERDIR GCHAT_LEDGER_WRITE_FAILURE_TEST GCHAT_WITHDRAWAL_FIXTURES
	GCHAT_TEST_EXCHANGE_MODE GCHAT_TEST_EXCHANGE_FILE`)

// Run runs a package's tests behind the wall and returns their exit code. If
// the wall does not stand it runs none of them.
func Run(m interface{ Run() int }) int { return run(m, shut) }

func run(m interface{ Run() int }, shut func(dir string) error) int {
	dir, err := os.MkdirTemp("", "gchat-wall-")
	if err == nil {
		defer func() { _ = os.RemoveAll(dir) }()
		if err = shut(dir); err == nil {
			err = open(dir)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "gchat: no test runs, the wall around them does not stand:", err)
		return 1
	}
	return m.Run()
}

// shut leaves a search path of the tools and a gc that fails, an empty home
// folder, and the names in kept.
func shut(dir string) error {
	bin, home := filepath.Join(dir, "bin"), filepath.Join(dir, "home")
	for _, d := range []string{bin, home} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "gc"), []byte("#!/bin/sh\necho \"a test has no gc unless it brings one: gc $*\" >&2\nexit 1\n"), 0o700); err != nil {
		return err
	}
	for _, name := range tools {
		if path, err := exec.LookPath(name); err == nil {
			if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
				return err
			}
		}
	}
	env := map[string]string{"PATH": bin, "HOME": home}
	for _, name := range kept {
		if value, ok := os.LookupEnv(name); ok {
			env[name] = value
		}
	}
	// Some tests build the adapter, and Go finds its caches through HOME. The
	// flag stands against a -json in the caller's GOFLAGS.
	places := []string{"GOENV", "GOCACHE", "GOMODCACHE"}
	if out, err := exec.Command("go", append([]string{"env", "-json=false"}, places...)...).Output(); err == nil {
		for i, value := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
			env[places[i]] = value
		}
	}
	os.Clearenv()
	for name, value := range env {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	return nil
}

// open says what of the machine a test could still reach. It names a variable
// and never its value, which may be a key.
func open(dir string) error {
	bin, home := filepath.Join(dir, "bin"), filepath.Join(dir, "home")
	for _, pair := range os.Environ() {
		name, value, _ := strings.Cut(pair, "=")
		switch {
		case name == "PATH" && value == bin, name == "HOME" && value == home, slices.Contains(kept, name):
		default:
			return fmt.Errorf("%s is the caller's", name)
		}
	}
	if gc, err := os.Lstat(filepath.Join(bin, "gc")); err != nil || !gc.Mode().IsRegular() {
		return fmt.Errorf("gc in %s is not the stand-in", bin)
	}
	if left, err := os.ReadDir(home); err != nil || len(left) > 0 {
		return fmt.Errorf("the home folder %s is not an empty one", home)
	}
	return nil
}
