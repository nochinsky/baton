// Package config loads baton's configuration: the workers in config.toml and the state
// directory. With no config file there is one default worker, mistral (vibe, cheap tier,
// 3 at once).
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/nochinsky/baton/internal/adapter"
)

// Worker is one [[worker]] entry: a named CLI plus its defaults.
type Worker struct {
	Name     string   `toml:"name"`
	CLI      string   `toml:"cli"`
	Model    string   `toml:"model"`
	Thinking string   `toml:"thinking"`
	Tier     string   `toml:"tier"`
	Parallel int      `toml:"parallel"`
	Command  string   `toml:"command"`  // optional path to the CLI binary; default the adapter's name on PATH
	Args     []string `toml:"args"`     // extra arguments for the CLI, placed where the adapter documents
	Readable []string `toml:"readable"` // hidden paths this worker may read ("~/" is the home directory), e.g. a toolchain
}

// Config is baton's configuration.
type Config struct {
	Lead    string   `toml:"lead"` // optional: the worker `baton` and `baton lead` start; default the first
	Workers []Worker `toml:"worker"`
}

// Dir returns the config directory: $XDG_CONFIG_HOME/baton, default ~/.config/baton.
// It returns an error when there is no home directory (HOME unset): falling back to a
// relative path would write the config into the current directory.
func Dir() (string, error) {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "baton"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("no config directory (set HOME or XDG_CONFIG_HOME): %w", err)
	}
	return filepath.Join(home, ".config", "baton"), nil
}

// Path returns the config file's path: config.toml in Dir().
func Path() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.toml"), nil
}

// StateDir returns the state directory: $XDG_STATE_HOME/baton, default ~/.local/state/baton.
// Like Dir, it returns an error rather than a relative path when there is no home
// directory.
func StateDir() (string, error) {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "baton"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("no state directory (set HOME or XDG_STATE_HOME): %w", err)
	}
	return filepath.Join(home, ".local", "state", "baton"), nil
}

// Load reads config.toml from Dir(). With no file there is one default worker.
func Load() (Config, error) {
	dir, err := Dir()
	if err != nil {
		return Config{}, err
	}
	path := filepath.Join(dir, "config.toml")
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return Config{Workers: []Worker{{Name: "mistral", CLI: "vibe", Tier: "cheap", Parallel: 3}}}, nil
		}
		return Config{}, err
	}
	var cfg Config
	md, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %v", path, err)
	}
	// A key the struct has no field for is a typo (paralle = 3): fail instead of
	// silently falling back to the default.
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, 0, len(undecoded))
		for _, k := range undecoded {
			keys = append(keys, k.String())
		}
		return Config{}, fmt.Errorf("%s: unknown key(s) in config.toml: %s", path, strings.Join(keys, ", "))
	}
	if err := cfg.validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %v", path, err)
	}
	return cfg, nil
}

var nameRE = regexp.MustCompile(`^[a-z0-9-]+$`)

func (c *Config) validate() error {
	if len(c.Workers) == 0 {
		return fmt.Errorf("no [[worker]] entries")
	}
	seen := map[string]bool{}
	for i := range c.Workers {
		w := &c.Workers[i]
		if !nameRE.MatchString(w.Name) {
			return fmt.Errorf("worker %d: name %q must match [a-z0-9-]+", i+1, w.Name)
		}
		if w.Name == "auto" {
			return fmt.Errorf("worker %d: name %q is reserved: --to auto picks the worker", i+1, w.Name)
		}
		if seen[w.Name] {
			return fmt.Errorf("duplicate worker name %q", w.Name)
		}
		seen[w.Name] = true
		if _, err := adapter.For(w.CLI); err != nil {
			return fmt.Errorf("worker %q: %v", w.Name, err)
		}
		switch w.Tier {
		case "":
			w.Tier = "cheap"
		case "free", "cheap", "scarce":
		default:
			return fmt.Errorf("worker %q: tier must be free, cheap or scarce", w.Name)
		}
		if w.Parallel == 0 {
			w.Parallel = 1
		}
		if w.Parallel < 1 {
			return fmt.Errorf("worker %q: parallel must be at least 1", w.Name)
		}
	}
	for i := range c.Workers {
		for j, p := range c.Workers[i].Readable {
			if rest, ok := strings.CutPrefix(p, "~/"); ok {
				home, err := os.UserHomeDir()
				if err != nil {
					return err
				}
				p = filepath.Join(home, rest)
			}
			if !filepath.IsAbs(p) {
				return fmt.Errorf("worker %q: readable %q must start with / or ~/", c.Workers[i].Name, p)
			}
			c.Workers[i].Readable[j] = filepath.Clean(p)
		}
	}
	if c.Lead != "" && !seen[c.Lead] {
		return fmt.Errorf("lead %q does not name a worker", c.Lead)
	}
	return nil
}

// LeadWorker returns the worker `baton` and `baton lead` start: the one the top-level
// lead key names, or the first worker when it is unset. Load has already validated that
// a set lead names a worker.
func (c Config) LeadWorker() Worker {
	if c.Lead != "" {
		for _, w := range c.Workers {
			if w.Name == c.Lead {
				return w
			}
		}
	}
	return c.Workers[0]
}
