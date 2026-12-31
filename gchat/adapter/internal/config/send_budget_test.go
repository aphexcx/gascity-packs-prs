package config

import (
	"strings"
	"testing"
	"time"
)

func TestSendBudgetSettingBounds(t *testing.T) {
	for _, row := range []struct {
		value string
		want  time.Duration // 0: refused
	}{
		{"", 5 * time.Minute}, {`"25s"`, 25 * time.Second}, {`"5m"`, 5 * time.Minute}, {`"10m"`, 10 * time.Minute},
		{`"24s"`, 0}, {`"0s"`, 0}, {`"-1m"`, 0}, {`"10m1s"`, 0}, {"300", 0}, {`"300"`, 0}, {`""`, 0},
	} {
		t.Run(row.value, func(t *testing.T) {
			env, settings, dir := configFixture(t)
			body := ""
			if row.value != "" {
				body = "send_budget = " + row.value
			}
			writeFixture(t, settings, body)
			cfg, err := Load(env, settings, dir)
			if row.want == 0 {
				if err == nil || !strings.Contains(err.Error(), "send_budget") || !strings.Contains(err.Error(), settings) {
					t.Fatalf("invalid setting: %v", err)
				}
				return
			}
			if err != nil || cfg.SendBudget() != row.want {
				t.Fatalf("send budget: %v, want %s", err, row.want)
			}
		})
	}
}
