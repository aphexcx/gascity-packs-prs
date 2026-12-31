// Command gc-teams-adapter reports sign-in, reads chat notices and sends Teams messages.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"teams-adapter/internal/config"
	"teams-adapter/internal/graph"
	"teams-adapter/internal/inbound"
	"teams-adapter/internal/keyholder"
	"teams-adapter/internal/notice"
	"teams-adapter/internal/outbound"
	"teams-adapter/internal/server"
	"teams-adapter/internal/token"
)

// Version is set by build.sh from teams/pack.toml.
var Version = "dev"

const usage = "usage: gc-teams-adapter [serve|auth --check|enroll --code CODE --name NAME|version]"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, Version)
		return 0
	case "enroll":
		flags := flag.NewFlagSet("enroll", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		code := flags.String("code", "", "one-use enrollment code")
		name := flags.String("name", "", "box name")
		if flags.Parse(args[1:]) != nil || flags.NArg() != 0 || *code == "" || *name == "" {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		cfg, err := config.Load(getenv)
		if err == nil {
			err = inbound.Enroll(ctx, cfg, *code, *name)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintln(stdout, "Teams ingress enrolled")
		return 0
	case "auth":
		if len(args) != 2 || args[1] != "--check" {
			fmt.Fprintln(stderr, "The box's key holder signs the account in; this pack has no sign-in of its own. Sign in through the key holder, then run gc teams auth --check.")
			return 2
		}
		cfg, err := config.Load(getenv)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return checkAuth(ctx, cfg, stdout)
	case "serve":
		if len(args) != 1 {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		cfg, err := config.Load(getenv)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		log := slog.New(slog.NewTextHandler(stderr, nil))
		if err := serve(ctx, cfg, log, notice.GCMail, 0); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
}

// checkAuth asks the key holder for a token, then Graph who it signs in as.
func checkAuth(ctx context.Context, cfg config.Config, stdout io.Writer) int {
	kh, err := keyholder.New(cfg.KeyholderSocket)
	if err != nil {
		fmt.Fprintln(stdout, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tok, err := kh.Token(ctx, keyholder.GraphScopes)
	if err != nil {
		var refusal *keyholder.Refusal
		switch {
		case errors.As(err, &refusal) && refusal.Permanent():
			fmt.Fprintf(stdout, "%s: the key holder refused with %s: %s\n", token.NeedsSignIn, refusal.Code, keyholder.Explain(refusal.Code))
		case errors.As(err, &refusal):
			what := "no code"
			if refusal.Code != "" {
				what = refusal.Code
			}
			fmt.Fprintf(stdout, "%s: the key holder answered HTTP %d with %s: %s\n", token.Initializing, refusal.Status, what, keyholder.Explain(refusal.Code))
		default:
			fmt.Fprintf(stdout, "%s: %v\n", token.Initializing, err)
		}
		return 1
	}
	me, err := graph.GetMe(ctx, cfg.GraphBase, tok.AccessToken)
	if err != nil {
		fmt.Fprintf(stdout, "the key holder served a token, but %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, token.Ready)
	fmt.Fprintf(stdout, "id: %s\n", me.ID)
	fmt.Fprintf(stdout, "principal name: %s\n", me.UserPrincipalName)
	if info, err := kh.Info(ctx); err == nil {
		fmt.Fprintf(stdout, "client id: %s\n", orUnreported(info.ClientID))
		fmt.Fprintf(stdout, "tenant: %s\n", orUnreported(info.Tenant))
	}
	return 0
}

func orUnreported(v string) string {
	if v == "" {
		return "not reported by the key holder"
	}
	return v
}

// serve runs the service until ctx ends. retry overrides the 30-second
// needs-sign-in retry (tests only; zero keeps the default).
func serve(ctx context.Context, cfg config.Config, log *slog.Logger, send notice.Sender, retry time.Duration) error {
	kh, err := keyholder.New(cfg.KeyholderSocket)
	if err != nil {
		return err
	}
	notifier, err := notice.New(cfg.StateFile, cfg.Agent, send, log)
	if err != nil {
		return err
	}
	source := token.New(kh, token.Options{Scopes: keyholder.GraphScopes, Retry: retry, Log: log,
		Hooks: token.Hooks{Refused: notifier.Refused, Recovered: notifier.Recovered}})
	ln, err := server.Listen(cfg.ServiceSocket)
	if err != nil {
		return err
	}
	runCtx, stopRun := context.WithCancel(ctx)
	reader := inbound.New(cfg, source, log)
	sender := outbound.New(runCtx, source, cfg.GraphBase, cfg.StateFile)
	chats := outbound.NewChats(runCtx, kh, sender, cfg.StateFile)
	registered := make(chan struct{})
	go func() {
		defer close(registered)
		server.Register(runCtx, cfg, source, sender, log)
	}()
	srv := &http.Server{Handler: server.WithInbound(source.Status, reader.Status, reader.Resubscribe, cfg.CityName, sender, chats), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	ran := make(chan struct{})
	go func() { defer close(ran); source.Run(runCtx) }()
	readDone := make(chan struct{})
	go func() { defer close(readDone); reader.Run(runCtx) }()
	log.Info("teams adapter serving", "operation", "serve", "version", Version)
	var result error
	select {
	case <-ctx.Done():
	case err := <-served:
		if !errors.Is(err, http.ErrServerClosed) {
			result = err
		}
	}
	stopRun()
	<-ran
	<-registered
	<-readDone
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	return result
}
