package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"syscall"
	"time"
)

// A start waits this long for a port the adapter it replaces still holds.
const (
	portRetryPause = time.Second
	portWait       = time.Minute
)

// startListeners serves both listeners and reports the error that ends one.
func startListeners(cfg config, publicSrv, internalSrv *http.Server) <-chan error {
	errCh := make(chan error, 2)
	serve := func(srv *http.Server, addr, name, use string) {
		lis, err := listenWhenFree(addr, portRetryPause, portWait)
		if err != nil {
			errCh <- err
			return
		}
		log.Printf("%s listener serving on %s (%s)", name, addr, use)
		errCh <- srv.Serve(lis)
	}
	go serve(publicSrv, cfg.publicListen, "public", "Slack events")
	if cfg.serviceSocket == "" {
		go serve(internalSrv, cfg.internalListen, "internal", "gc publish only")
		return errCh
	}
	go func() {
		log.Printf("internal listener serving on UDS %s (gc proxy_process)", cfg.serviceSocket)
		lis, err := listenUDS(cfg.serviceSocket)
		if err != nil {
			errCh <- fmt.Errorf("listen unix %s: %w", cfg.serviceSocket, err)
			return
		}
		errCh <- internalSrv.Serve(lis)
	}()
	return errCh
}

// listenWhenFree listens on a TCP address. While another process holds the
// port it tries again, for at most wait: a new adapter that quit on the port of
// the old one stayed down until a person started it (gp-57rt3).
func listenWhenFree(addr string, pause, wait time.Duration) (net.Listener, error) {
	if addr == "" {
		addr = ":http" // as http.Server.ListenAndServe
	}
	for begun, waited := time.Now(), false; ; waited = true {
		lis, err := net.Listen("tcp", addr)
		switch {
		case err == nil:
			if waited {
				log.Printf("listener: %s came free after %s", addr, time.Since(begun).Round(time.Millisecond))
			}
			return lis, nil
		case !errors.Is(err, syscall.EADDRINUSE):
			return nil, err
		case time.Since(begun)+pause > wait:
			return nil, fmt.Errorf("still taken after %s: %w", wait, err)
		case !waited:
			log.Printf("listener: %s is taken, most likely by the adapter this one replaces; trying again every %s for up to %s", addr, pause, wait)
		}
		time.Sleep(pause)
	}
}
