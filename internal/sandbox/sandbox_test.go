package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// containsSubslice reports whether argv contains sub as a contiguous run of arguments.
func containsSubslice(argv []string, sub ...string) bool {
	for i := 0; i+len(sub) <= len(argv); i++ {
		if slices.Equal(argv[i:i+len(sub)], sub) {
			return true
		}
	}
	return false
}

func TestCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", "/tmp/xdg-run")
	t.Setenv("MY_TOKEN", "secret")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "abc")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".netrc"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// the adapter's credentials file: a file, and on the hidden list
	creds := filepath.Join(home, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(creds), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(creds, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	workdir := t.TempDir()
	rw := t.TempDir()
	extra := t.TempDir()
	missing := filepath.Join(home, "no-such-dir")
	argv, env, cleanup, err := Command(
		workdir,
		[]string{rw},
		[]string{extra, creds, missing},
		map[string]string{"VIBE_SESSION_LOGGING__ENABLED": "false"},
		[]string{"vibe", "--prompt-file", "p"},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	// the bwrap structure, as vibe-readonly built it
	if argv[0] != "bwrap" {
		t.Errorf("argv[0] %q", argv[0])
	}
	for _, sub := range [][]string{
		{"--ro-bind", "/", "/"},
		{"--dev", "/dev"},
		{"--proc", "/proc"},
		{"--tmpfs", "/tmp/xdg-run"},
		{"--bind", "/tmp/xdg-run/bus", "/tmp/xdg-run/bus"},
		{"--chdir", workdir},
		{"--die-with-parent", "--", "vibe", "--prompt-file", "p"},
	} {
		if !containsSubslice(argv, sub...) {
			t.Errorf("argv lacks %q:\n%q", sub, argv)
		}
	}
	// hidden dirs and files that exist are hidden; ones that don't are skipped
	if !containsSubslice(argv, "--tmpfs", filepath.Join(home, ".ssh")) {
		t.Errorf("no .ssh tmpfs:\n%q", argv)
	}
	if containsSubslice(argv, "--tmpfs", filepath.Join(home, ".aws")) {
		t.Errorf(".aws hidden though missing:\n%q", argv)
	}
	if !containsSubslice(argv, "--ro-bind", "/dev/null", filepath.Join(home, ".netrc")) {
		t.Errorf("no .netrc mask:\n%q", argv)
	}
	if containsSubslice(argv, "--ro-bind", "/dev/null", filepath.Join(home, ".npmrc")) {
		t.Errorf(".npmrc masked though missing:\n%q", argv)
	}
	// the rw binds are present; a missing adapter dir is skipped, a missing run dir is an error
	if !containsSubslice(argv, "--bind", rw, rw) {
		t.Errorf("no rw bind:\n%q", argv)
	}
	if !containsSubslice(argv, "--bind", extra, extra) {
		t.Errorf("no adapter rw bind:\n%q", argv)
	}
	if containsSubslice(argv, "--bind", missing, missing) {
		t.Errorf("missing dir bound:\n%q", argv)
	}
	// an adapter path may be a file, and it is not masked by the hidden list
	if !containsSubslice(argv, "--bind", creds, creds) {
		t.Errorf("adapter file not bound:\n%q", argv)
	}
	if containsSubslice(argv, "--ro-bind", "/dev/null", creds) {
		t.Errorf("adapter file masked by the hidden list:\n%q", argv)
	}
	if _, _, _, err := Command(workdir, []string{missing}, nil, nil, []string{"vibe"}); err == nil {
		t.Errorf("missing run rw path: expected an error")
	}

	// the environment: secret-looking names dropped, the adapter's env set
	for _, e := range env {
		for _, bad := range []string{"MY_TOKEN=", "CLAUDE_CODE_SESSION_ID=", "SSH_AUTH_SOCK="} {
			if strings.HasPrefix(e, bad) {
				t.Errorf("dropped var kept: %q", e)
			}
		}
	}
	if !slices.Contains(env, "VIBE_SESSION_LOGGING__ENABLED=false") {
		t.Errorf("adapter env not set: %v", env)
	}
	if !slices.Contains(env, "PYTHONDONTWRITEBYTECODE=1") {
		t.Errorf("PYTHONDONTWRITEBYTECODE not set")
	}
	var tmpdir string
	hasPath := false
	for _, e := range env {
		if strings.HasPrefix(e, "TMPDIR=") {
			tmpdir = strings.TrimPrefix(e, "TMPDIR=")
		}
		if strings.HasPrefix(e, "PATH=") {
			hasPath = true
		}
	}
	if !hasPath {
		t.Errorf("PATH not kept: %v", env)
	}
	if tmpdir == "" {
		t.Fatal("no TMPDIR in env")
	}
	if info, err := os.Stat(tmpdir); err != nil || !info.IsDir() {
		t.Errorf("TMPDIR %s not a dir: %v", tmpdir, err)
	}
	if !slices.Contains(env, "XDG_CACHE_HOME="+filepath.Join(tmpdir, "cache")) {
		t.Errorf("XDG_CACHE_HOME not under TMPDIR")
	}
	if !slices.Contains(env, "npm_config_cache="+filepath.Join(tmpdir, "npm")) {
		t.Errorf("npm_config_cache not under TMPDIR")
	}
	// the set names come last, in sorted order
	wantTail := []string{"PYTHONDONTWRITEBYTECODE", "TMPDIR", "VIBE_SESSION_LOGGING__ENABLED", "XDG_CACHE_HOME", "npm_config_cache"}
	if len(env) < len(wantTail) {
		t.Fatalf("env too short: %v", env)
	}
	for i, name := range wantTail {
		if got, _, _ := strings.Cut(env[len(env)-len(wantTail)+i], "="); got != name {
			t.Errorf("env tail %d is %q, want name %q", i, env[len(env)-len(wantTail)+i], name)
		}
	}
	cleanup()
	if _, err := os.Stat(tmpdir); !os.IsNotExist(err) {
		t.Errorf("cleanup left %s behind", tmpdir)
	}
}

func TestDropped(t *testing.T) {
	for name, want := range map[string]bool{
		"PATH":                          false,
		"HOME":                          false,
		"MY_TOKEN":                      true,
		"GITHUB_TOKEN":                  true,
		"API_KEY":                       true,
		"MISTRAL_API_KEY":               true,
		"AWS_ACCESS_KEY_ID":             true,
		"MY_SECRET":                     true,
		"DB_PASSWORD":                   true,
		"DB_PASSWD":                     true,
		"CREDENTIALS":                   true,
		"CLAUDE_CODE_SESSION":           true,
		"CLAUDE":                        true,
		"SSH_AUTH_SOCK":                 true,
		"GPG_AGENT_INFO":                true,
		"token":                         false, // the script's patterns are case-sensitive
		"MYTOKENIZING":                  true,
		"XDG_SESSION_TYPE":              false,
		"VIBE_SESSION_LOGGING__ENABLED": false,
	} {
		if got := dropped(name); got != want {
			t.Errorf("dropped(%q) = %v, want %v", name, got, want)
		}
	}
}
