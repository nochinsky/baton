package run

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/types"
)

// cooldown is one worker's cooldown file, cooldown/<worker>.json: until when the
// worker cools down (unix seconds), why (quota or rate), and when it was set.
type cooldown struct {
	Until  float64 `json:"until"`
	Reason string  `json:"reason"`
	Set    float64 `json:"set"`
}

// cooldownNameRE matches a worker name, as config validates it. A name outside it
// cannot come from a loaded config and must never reach a file path.
var cooldownNameRE = regexp.MustCompile(`^[a-z0-9-]+$`)

// cooldownsDir is the directory the cooldown files live in.
func cooldownsDir() (string, error) {
	d, err := config.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "cooldown"), nil
}

// nowSeconds is the time as float64 unix seconds, as the run records keep it.
func nowSeconds() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// SetCooldown records worker as cooling down until until (unix seconds) for reason
// (types.SpentQuota or types.SpentRate). The write is atomic (temp file + rename), as
// Save is for result.json.
func SetCooldown(worker, reason string, until float64) error {
	if !cooldownNameRE.MatchString(worker) {
		return fmt.Errorf("bad worker name %q", worker)
	}
	dir, err := cooldownsDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(cooldown{Until: until, Reason: reason, Set: nowSeconds()})
	if err != nil {
		return err
	}
	// A unique temp file in the cooldown dir: a stale tmp file from a killed baton
	// cannot collide with it.
	tmp, err := os.CreateTemp(dir, worker+".json.tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	// CreateTemp makes the file 0600; the cooldown file is 0644, as result.json is.
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, worker+".json"))
}

// Cooldown returns a worker's cooldown: until when it ends (unix seconds), the reason,
// and ok — ok only when the file exists and until is still in the future. An expired
// file is removed.
func Cooldown(worker string) (until float64, reason string, ok bool) {
	if !cooldownNameRE.MatchString(worker) {
		return 0, "", false
	}
	dir, err := cooldownsDir()
	if err != nil {
		return 0, "", false
	}
	path := filepath.Join(dir, worker+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, "", false
	}
	var c cooldown
	if json.Unmarshal(data, &c) != nil {
		return 0, "", false
	}
	if c.Until <= nowSeconds() {
		os.Remove(path) // expired: forget it
		return 0, "", false
	}
	return c.Until, c.Reason, true
}

// The cooldown durations when the outcome gives no reset time, and the range a given
// reset time is clamped to.
const (
	quotaCooldown = 30 * time.Minute
	rateCooldown  = 2 * time.Minute
	minCooldown   = time.Minute
	maxCooldown   = 7 * 24 * time.Hour
)

// CooldownUntil returns when a worker whose run came back spent (types.SpentQuota or
// types.SpentRate) cools down until, given the outcome's resetAt (unix seconds, 0 when
// the CLI said nothing) and now. A resetAt outside [now+1m, now+7d] — in the past, or
// too far ahead to trust — is clamped to that range; with no resetAt the default for
// the kind applies: 30 minutes for quota, 2 minutes for rate.
func CooldownUntil(spent string, resetAt, now float64) float64 {
	if resetAt != 0 {
		lo := now + minCooldown.Seconds()
		hi := now + maxCooldown.Seconds()
		switch {
		case resetAt < lo:
			return lo
		case resetAt > hi:
			return hi
		default:
			return resetAt
		}
	}
	if spent == types.SpentRate {
		return now + rateCooldown.Seconds()
	}
	return now + quotaCooldown.Seconds()
}
