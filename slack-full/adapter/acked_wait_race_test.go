//go:build race

package main

import (
	"testing"
	"testing/synctest"
	"time"
)

func init() {
	ackedWaitFloor = 30 * time.Second
}

func TestAckedWaitForSlowState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ready := time.Now().Add(9 * time.Second)
		waitAckedUntil(t, 5*time.Second, "slow race build", func() bool {
			return !time.Now().Before(ready)
		})
	})
}
