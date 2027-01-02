package panel

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
)

func TestJobCronSpec(t *testing.T) {
	cases := []struct {
		d      time.Duration
		second int
		want   string
	}{
		{10 * time.Second, 0, "*/10 * * * * *"},
		{15 * time.Second, 0, "*/15 * * * * *"},
		{30 * time.Second, 0, "*/30 * * * * *"},
		// Sub-minute offsets stagger same-interval jobs: same period,
		// shifted phase, listed explicitly because "*/N" pins :00.
		{10 * time.Second, 3, "3,13,23,33,43,53 * * * * *"},
		{15 * time.Second, 7, "7,22,37,52 * * * * *"},
		{20 * time.Second, 12, "12,32,52 * * * * *"},
		{30 * time.Second, 14, "14,44 * * * * *"},
		{5 * time.Second, 2, "2,7,12,17,22,27,32,37,42,47,52,57 * * * * *"},
		// An offset that is a whole multiple of the interval is phase 0.
		{10 * time.Second, 20, "*/10 * * * * *"},
		{15 * time.Second, 45, "*/15 * * * * *"},
		// Offsets wrap into the minute instead of rendering an
		// out-of-range second field the cron parser would reject.
		{time.Minute, 75, "15 * * * * *"},
		{2 * time.Minute, -30, "30 */2 * * * *"},
		{time.Minute, 45, "45 * * * * *"},
		{time.Minute, 0, "0 * * * * *"},
		{2 * time.Minute, 30, "30 */2 * * * *"},
		{15 * time.Minute, 30, "30 */15 * * * *"},
	}
	for _, tc := range cases {
		if got := jobCronSpec(tc.d, tc.second); got != tc.want {
			t.Errorf("jobCronSpec(%v, %d) = %q, want %q", tc.d, tc.second, got, tc.want)
		}
	}
}

func TestJobCronSpecZeroInterval(t *testing.T) {
	// Regression: a zero interval used to render as "*/0 * * * * *",
	// which the cron parser rejects, so the job silently never ran.
	if got := jobCronSpec(0, 0); got != "*/10 * * * * *" {
		t.Errorf("jobCronSpec(0, 0) = %q, want \"*/10 * * * * *\"", got)
	}
}

func TestApplyJobDefaults(t *testing.T) {
	// Regression: a Config built in code (every test, any embedder)
	// never goes through LoadConfig, so its job intervals were zero and
	// startJobs scheduled nothing. New must fill the historical defaults.
	c := &Config{}
	c.Jobs.Settle = 30 * time.Second // an explicit value must survive
	c.applyJobDefaults()
	if c.Jobs.Settle != 30*time.Second {
		t.Errorf("settle = %v, want 30s (explicit value changed)", c.Jobs.Settle)
	}
	if c.Jobs.Health != time.Minute || c.Jobs.InboundProbe != 2*time.Minute || c.Jobs.Offline != 15*time.Second {
		t.Errorf("defaults not applied: health=%v inbound-probe=%v offline=%v", c.Jobs.Health, c.Jobs.InboundProbe, c.Jobs.Offline)
	}
}

func TestConfigJobsDefaults(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("secret_key: 0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]time.Duration{
		"settle": 10 * time.Second, "payment-recovery": 10 * time.Second, "latency-probes": 10 * time.Second,
		"offline": 15 * time.Second, "refund-recovery": 15 * time.Second, "rollouts": 15 * time.Second,
		"user-reminders": 15 * time.Second, "forward-failover": 20 * time.Second,
		"update-result": 20 * time.Second, "webhooks": 30 * time.Second, "plugin-cache": 30 * time.Second,
		"usdt": 30 * time.Second, "route-traces": 30 * time.Second, "health": time.Minute, "inbound-probe": 2 * time.Minute,
	}
	got := map[string]time.Duration{
		"settle": c.Jobs.Settle, "payment-recovery": c.Jobs.PaymentRecovery, "latency-probes": c.Jobs.LatencyProbes,
		"offline": c.Jobs.Offline, "refund-recovery": c.Jobs.RefundRecovery, "rollouts": c.Jobs.Rollouts,
		"user-reminders": c.Jobs.UserReminders, "forward-failover": c.Jobs.ForwardFailover,
		"update-result": c.Jobs.UpdateResult, "webhooks": c.Jobs.Webhooks, "plugin-cache": c.Jobs.PluginCache,
		"usdt": c.Jobs.USDT, "route-traces": c.Jobs.RouteTraces, "health": c.Jobs.Health, "inbound-probe": c.Jobs.InboundProbe,
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("jobs.%s = %v, want %v", name, got[name], w)
		}
	}
}

func TestConfigJobsEnvAndInvalid(t *testing.T) {
	t.Setenv("POLARIS_SECRET_KEY", "0123456789abcdef")
	t.Setenv("POLARIS_JOBS_SETTLE_INTERVAL", "30s")
	t.Setenv("POLARIS_JOBS_HEALTH_INTERVAL", "5m")
	c, err := LoadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Jobs.Settle != 30*time.Second {
		t.Fatalf("settle = %v, want 30s", c.Jobs.Settle)
	}
	if c.Jobs.Health != 5*time.Minute {
		t.Fatalf("health = %v, want 5m", c.Jobs.Health)
	}
	if c.Jobs.Offline != 15*time.Second {
		t.Fatalf("offline default changed: %v", c.Jobs.Offline)
	}

	t.Setenv("POLARIS_JOBS_SETTLE_INTERVAL", "7s") // does not divide 60
	if _, err := LoadConfig(""); err == nil {
		t.Fatal("7s settle interval accepted")
	}
	t.Setenv("POLARIS_JOBS_SETTLE_INTERVAL", "30s")
	t.Setenv("POLARIS_JOBS_OFFLINE_INTERVAL", "5m") // past the 90s heartbeat cutoff
	if _, err := LoadConfig(""); err == nil {
		t.Fatal("5m offline interval accepted")
	}
	t.Setenv("POLARIS_JOBS_OFFLINE_INTERVAL", "15s")
	t.Setenv("POLARIS_JOBS_HEALTH_INTERVAL", "1s") // below the 5s minimum
	if _, err := LoadConfig(""); err == nil {
		t.Fatal("1s health interval accepted")
	}
}

// Every spec jobCronSpec can render for a validated interval and any
// offset must parse: AddFunc rejects an invalid spec and the job would
// silently never run (startJobs logs it, but the schedule is still lost).
func TestJobCronSpecAlwaysParses(t *testing.T) {
	p := cron.NewParser(cron.Second | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	for _, d := range []time.Duration{5 * time.Second, 10 * time.Second, 15 * time.Second, 20 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 10 * time.Minute, time.Hour} {
		for second := -61; second <= 121; second++ {
			spec := jobCronSpec(d, second)
			if _, err := p.Parse(spec); err != nil {
				t.Errorf("jobCronSpec(%v, %d) = %q does not parse: %v", d, second, spec, err)
			}
		}
	}
}
