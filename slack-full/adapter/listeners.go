package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// A start waits this long for what the adapter it replaces still holds: its
// port, and then its spool. A shutdown takes a minute and more while gc does
// not answer.
var (
	handoverPause = time.Second
	handoverWait  = 3 * time.Minute
)

// startListeners serves both listeners once their ports are free. gc's private
// socket is new for each process and is served first, so that health answers
// during the wait. The channel reports an error that ends a listener later.
func startListeners(cfg config, publicSrv, internalSrv *http.Server) (<-chan error, error) {
	errCh := make(chan error, 2)
	serve := func(srv *http.Server, lis net.Listener) { errCh <- srv.Serve(lis) }
	if cfg.serviceSocket != "" {
		lis, err := listenUDS(cfg.serviceSocket)
		if err != nil {
			return nil, err
		}
		log.Printf("internal listener serving on UDS %s (gc proxy_process)", cfg.serviceSocket)
		go serve(internalSrv, lis)
	}
	lis, err := listenWhenFree(cfg.publicListen, handoverPause, handoverWait)
	if err != nil {
		return nil, err
	}
	log.Printf("public listener serving on %s (Slack events)", cfg.publicListen)
	go serve(publicSrv, lis)
	if cfg.serviceSocket == "" {
		lis, err := listenWhenFree(cfg.internalListen, handoverPause, handoverWait)
		if err != nil {
			return nil, err
		}
		log.Printf("internal listener serving on %s (gc publish only)", cfg.internalListen)
		go serve(internalSrv, lis)
	}
	return errCh, nil
}

// listenWhenFree listens on a TCP address as soon as no other process does: a
// new adapter that quit on the port of the old one stayed down until a person
// started it (gp-57rt3).
func listenWhenFree(addr string, pause, wait time.Duration) (lis net.Listener, err error) {
	if addr == "" {
		addr = ":http" // as http.Server.ListenAndServe
	}
	err = whenFree(addr, syscall.EADDRINUSE, pause, wait, func() (err error) {
		lis, err = net.Listen("tcp", addr)
		return err
	})
	return lis, err
}

// spoolLock is held until this process is gone. The kernel gives it back.
var spoolLock *os.File

// lockSpool waits until no other adapter uses the spool. One that shuts down
// gives its port back first and writes the lines it could not deliver to the
// spool last. A start in between read an empty spool, and those lines lay there
// until the start after it, without a mail (gp-57rt3). Where no lock can be made
// at all the start goes on without one: an adapter that is down loses more.
func lockSpool(path string, pause, wait time.Duration) (lock *os.File, err error) {
	if path == "" {
		return nil, nil // spooling is off
	}
	path += ".lock"
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		lock, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	}
	if err == nil {
		err = whenFree(path, syscall.EWOULDBLOCK, pause, wait, func() error {
			return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		})
		if err == nil {
			return lock, nil
		}
		lock.Close()
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, err
	}
	log.Printf("start: no lock on the spool: %v; a line that the old adapter still spools waits for the next start", err)
	return nil, nil
}

// whenFree calls take until it succeeds. While that fails with busy, another
// process holds what is taken, and it tries again, for at most wait.
func whenFree(what string, busy error, pause, wait time.Duration, take func() error) error {
	for begun, waited := time.Now(), false; ; waited = true {
		err := take()
		switch {
		case err == nil:
			if waited {
				log.Printf("start: %s came free after %s", what, time.Since(begun).Round(time.Millisecond))
			}
			return nil
		case !errors.Is(err, busy):
			return err
		case time.Since(begun)+pause > wait:
			return fmt.Errorf("%s is still taken after %s: %w", what, wait, err)
		case !waited:
			log.Printf("start: %s is taken, most likely by the adapter this one replaces; trying again every %s for up to %s", what, pause, wait)
		}
		time.Sleep(pause)
	}
}
