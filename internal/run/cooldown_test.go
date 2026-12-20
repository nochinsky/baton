package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/types"
)

// cooldownPath is where worker's cooldown file lives under the test state dir.
func cooldownPath(t *testing.T, worker string) string {
	t.Helper()
	dir, err := cooldownsDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, worker+".json")
}

// TestSetAndCooldown is milestone 6a: SetCooldown writes the cooldown file (until,
// reason, set) and Cooldown reads it back while it is in the future.
func TestSetAndCooldown(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	until := float64(time.Now().Unix()) + 1800
	if err := SetCooldown("mistral", types.SpentQuota, until); err != nil {
		t.Fatal(err)
	}
	// the file carries until, reason and set
	data, err := os.ReadFile(cooldownPath(t, "mistral"))
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	if c["until"] != until || c["reason"] != "quota" {
		t.Errorf("file: %v", c)
	}
	if set, ok := c["set"].(float64); !ok || set <= 0 || set > float64(time.Now().Unix())+10 {
		t.Errorf("set: %v", c["set"])
	}
	// read back
	u, reason, ok := Cooldown("mistral")
	if !ok || u != until || reason != types.SpentQuota {
		t.Errorf("Cooldown: until %v reason %q ok %v", u, reason, ok)
	}
	// an unknown worker is not cooling
	if _, _, ok := Cooldown("nobody"); ok {
		t.Error("unknown worker reads as cooling")
	}
	// a name outside the config's pattern never reaches a file path
	if err := SetCooldown("../x", types.SpentQuota, until); err == nil {
		t.Error("SetCooldown accepted a bad worker name")
	}
	if _, _, ok := Cooldown("../x"); ok {
		t.Error("Cooldown accepted a bad worker name")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cooldownPath(t, "mistral")), "..", "x.json")); !os.IsNotExist(err) {
		t.Errorf("a bad name wrote a file: %v", err)
	}
	// setting again overwrites
	until2 := until + 600
	if err := SetCooldown("mistral", types.SpentRate, until2); err != nil {
		t.Fatal(err)
	}
	u, reason, ok = Cooldown("mistral")
	if !ok || u != until2 || reason != types.SpentRate {
		t.Errorf("overwritten Cooldown: until %v reason %q ok %v", u, reason, ok)
	}
	// no leftover temp files
	entries, err := os.ReadDir(filepath.Dir(cooldownPath(t, "mistral")))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "mistral.json" {
			t.Errorf("leftover file %q", e.Name())
		}
	}
}

// TestCooldownExpiryRemovesFile is milestone 6a: an expired cooldown reads as not ok
// and its file is removed.
func TestCooldownExpiryRemovesFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	past := float64(time.Now().Unix()) - 10
	if err := SetCooldown("mistral", types.SpentRate, past); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := Cooldown("mistral"); ok {
		t.Error("expired cooldown reads ok")
	}
	if _, err := os.Stat(cooldownPath(t, "mistral")); !os.IsNotExist(err) {
		t.Errorf("expired file not removed: %v", err)
	}
}

// TestCooldownUntil is milestone 6a: the defaults when the outcome gives no reset time
// (quota 30 min, rate 2 min) and the clamping of a given reset time to
// [now+1min, now+7days].
func TestCooldownUntil(t *testing.T) {
	now := float64(time.Now().Unix())
	for _, tc := range []struct {
		name    string
		spent   string
		resetAt float64
		want    float64
	}{
		{"quota default", types.SpentQuota, 0, now + 30*60},
		{"rate default", types.SpentRate, 0, now + 2*60},
		{"reset in range kept", types.SpentQuota, now + 3600, now + 3600},
		{"reset in the past clamped to now+1m", types.SpentQuota, now - 3600, now + 60},
		{"reset just ahead clamped up to now+1m", types.SpentRate, now + 30, now + 60},
		{"reset over 7d clamped to now+7d", types.SpentRate, now + 8*86400, now + 7*86400},
		{"reset at 7d kept", types.SpentQuota, now + 7*86400, now + 7*86400},
	} {
		if got := CooldownUntil(tc.spent, tc.resetAt, now); got != tc.want {
			t.Errorf("%s: CooldownUntil(%q, %v, now) = %v, want %v", tc.name, tc.spent, tc.resetAt, got, tc.want)
		}
	}
}
