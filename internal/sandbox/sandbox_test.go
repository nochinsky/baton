package sandbox

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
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

// fakeBusProxy stands in for xdg-dbus-proxy, which a test machine may not have.
func fakeBusProxy(t *testing.T) {
	old := busProxy
	busProxy = func(string) (string, func(), error) { return "/proxy/bus", func() {}, nil }
	t.Cleanup(func() { busProxy = old })
}

func TestCommand(t *testing.T) {
	fakeBusProxy(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	runDir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runDir)
	// the session bus socket exists, and the adapter wants it
	busSock := filepath.Join(runDir, "bus")
	if err := os.WriteFile(busSock, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MY_TOKEN", "secret")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "abc")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/agent")
	// no worker ever gets a display: a CLI that can't find its sign-in may try to open
	// a browser on the user's desktop
	t.Setenv("DISPLAY", ":0")
	t.Setenv("WAYLAND_DISPLAY", "wayland-1")
	t.Setenv("XAUTHORITY", filepath.Join(runDir, "xauth"))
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
		adapter.Needs{
			RW:  []string{extra, creds, missing},
			Env: map[string]string{"VIBE_SESSION_LOGGING__ENABLED": "false"},
			Bus: true, // the adapter wants the session bus, and the socket exists
		},
		[]string{"vibe", "--prompt-file", "p"},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	// the bwrap structure
	if argv[0] != "bwrap" {
		t.Errorf("argv[0] %q", argv[0])
	}
	for _, sub := range [][]string{
		{"--ro-bind", "/", "/"},
		{"--dev", "/dev"},
		{"--proc", "/proc"},
		{"--tmpfs", runDir},
		{"--bind", "/proxy/bus", busSock},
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
	if _, _, _, err := Command(workdir, []string{missing}, adapter.Needs{}, []string{"vibe"}); err == nil {
		t.Errorf("missing run rw path: expected an error")
	}

	// the environment: secret-looking names and the display variables dropped, the
	// adapter's env set, BROWSER=false so no worker opens a browser on the desktop
	for _, e := range env {
		for _, bad := range []string{"MY_TOKEN=", "CLAUDE_CODE_SESSION_ID=", "SSH_AUTH_SOCK=", "DISPLAY=", "WAYLAND_DISPLAY=", "XAUTHORITY="} {
			if strings.HasPrefix(e, bad) {
				t.Errorf("dropped var kept: %q", e)
			}
		}
	}
	if !slices.Contains(env, "BROWSER=false") {
		t.Errorf("BROWSER=false not set: %v", env)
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
	wantTail := []string{"BROWSER", "DBUS_SESSION_BUS_ADDRESS", "PYTHONDONTWRITEBYTECODE", "TMPDIR", "VIBE_SESSION_LOGGING__ENABLED", "XDG_CACHE_HOME", "npm_config_cache"}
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
		"STRIPE_KEY":                    true,
		"ENCRYPTION_KEY":                true,
		"SIGNING_KEYS":                  true,
		"PRIVATE_KEY_PATH":              true,
		"KEYBOARD_LAYOUT":               false,
		"XKB_DEFAULT_KEYMAP":            false,
		"MY_SECRET":                     true,
		"DB_PASSWORD":                   true,
		"DB_PASSWD":                     true,
		"CREDENTIALS":                   true,
		"CLAUDE_CODE_SESSION":           true,
		"CLAUDE":                        true,
		"SSH_AUTH_SOCK":                 true,
		"GPG_AGENT_INFO":                true,
		"DISPLAY":                       true, // no worker ever gets a display
		"WAYLAND_DISPLAY":               true,
		"XAUTHORITY":                    true,
		"token":                         true, // case-insensitive: github_token is a secret too
		"github_token":                  true,
		"MYTOKENIZING":                  true,
		"DOCKER_HOST":                   true,
		"TMUX":                          true,
		"TMUX_PANE":                     true,
		"CONTAINER_HOST":                true,
		"XDG_SESSION_TYPE":              false,
		"VIBE_SESSION_LOGGING__ENABLED": false,
	} {
		if got := dropped(name); got != want {
			t.Errorf("dropped(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestCommandBus is fixes 2 and 3: the session bus is bound only when the adapter asked
// for it AND the socket exists; the run dir is a tmpfs either way (binding a missing
// socket would fail bwrap on a bus-less machine).
func TestCommandBus(t *testing.T) {
	fakeBusProxy(t)
	t.Setenv("HOME", t.TempDir())
	workdir := t.TempDir()
	for _, tc := range []struct {
		name string
		bus  bool // the adapter wants the bus
		sock bool // the socket exists
		want bool // the bind is emitted
	}{
		{"wanted and exists", true, true, true},
		{"wanted but missing", true, false, false},
		{"not wanted though it exists", false, true, false},
		{"not wanted and missing", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runDir := t.TempDir()
			t.Setenv("XDG_RUNTIME_DIR", runDir)
			busSock := filepath.Join(runDir, "bus")
			if tc.sock {
				if err := os.WriteFile(busSock, []byte(""), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// the parent's own bus address (here an abstract socket no tmpfs hides) is
			// never inherited
			t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:abstract=/tmp/dbus-parent")
			t.Setenv("DBUS_STARTER_ADDRESS", "unix:abstract=/tmp/dbus-parent")
			argv, env, cleanup, err := Command(workdir, nil, adapter.Needs{Bus: tc.bus}, []string{"vibe"})
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			if !containsSubslice(argv, "--tmpfs", runDir) {
				t.Errorf("no tmpfs of the run dir: %q", argv)
			}
			if containsSubslice(argv, "--bind", busSock, busSock) {
				t.Errorf("the unfiltered bus is bound: %q", argv)
			}
			if got := containsSubslice(argv, "--bind", "/proxy/bus", busSock); got != tc.want {
				t.Errorf("bus bind present = %v, want %v: %q", got, tc.want, argv)
			}
			var busEnv []string
			for _, e := range env {
				if strings.HasPrefix(e, "DBUS_") {
					busEnv = append(busEnv, e)
				}
			}
			want := []string(nil)
			if tc.want {
				want = []string{"DBUS_SESSION_BUS_ADDRESS=unix:path=" + busSock}
			}
			if !slices.Equal(busEnv, want) {
				t.Errorf("bus env %q, want %q", busEnv, want)
			}
		})
	}
}

// TestCommandGitFileRoBind is fix 1's sandbox half: a regular .git file inside a
// writable path is bound read-only right after the writable bind, so the worker can
// neither rewrite it nor replace it to point host git at a gitdir it controls.
func TestCommandGitFileRoBind(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	rw := t.TempDir()
	gitFile := filepath.Join(rw, ".git")
	if err := os.WriteFile(gitFile, []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	argv, _, cleanup, err := Command(rw, []string{rw}, adapter.Needs{}, []string{"vibe"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	bound := false
	for i := 0; i+2 < len(argv); i++ {
		if argv[i] == "--bind" && argv[i+1] == rw && argv[i+2] == rw {
			bound = true
			if i+5 >= len(argv) || argv[i+3] != "--ro-bind" || argv[i+4] != gitFile || argv[i+5] != gitFile {
				t.Errorf("no ro-bind of the .git file right after the writable bind: %q", argv)
			}
		}
	}
	if !bound {
		t.Errorf("no writable bind of %s: %q", rw, argv)
	}
	// a .git that is a directory (a main checkout, not a linked worktree) is not bound
	rw2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(rw2, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	argv2, _, cleanup2, err := Command(rw2, []string{rw2}, adapter.Needs{}, []string{"vibe"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	if containsSubslice(argv2, "--ro-bind", filepath.Join(rw2, ".git"), filepath.Join(rw2, ".git")) {
		t.Errorf("a .git directory was bound read-only: %q", argv2)
	}
}

// TestCommandMounts is milestone 4a: the adapter's mounts are emitted after all the
// writable binds of the run's own paths (a mount's destination lives inside one of
// them, and an earlier bind would cover it), read-only unless the mount says RW; a
// missing source is skipped.
func TestCommandMounts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	outDir := t.TempDir() // the run's export dir, bound writable
	logs := t.TempDir()   // the adapter's own writable path
	roSrc := filepath.Join(home, "config.toml")
	rwSrc := filepath.Join(home, "auth.json")
	for _, f := range []string{roSrc, rwSrc} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	roDst := filepath.Join(outDir, "codex-home", "config.toml")
	rwDst := filepath.Join(outDir, "codex-home", "auth.json")
	missingDst := filepath.Join(outDir, "codex-home", "AGENTS.md")
	needs := adapter.Needs{
		RW: []string{logs},
		Mounts: []adapter.Mount{
			{Src: roSrc, Dst: roDst},
			{Src: rwSrc, Dst: rwDst, RW: true},
			{Src: filepath.Join(home, "no-such-file"), Dst: missingDst},
		},
	}
	argv, _, cleanup, err := Command(outDir, []string{outDir}, needs, []string{"codex", "exec"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if !containsSubslice(argv, "--ro-bind", roSrc, roDst) {
		t.Errorf("no read-only mount:\n%q", argv)
	}
	if !containsSubslice(argv, "--bind", rwSrc, rwDst) {
		t.Errorf("no writable mount:\n%q", argv)
	}
	if containsSubslice(argv, missingDst) {
		t.Errorf("missing mount source bound:\n%q", argv)
	}
	// every mount comes after all the writable binds of the run's own paths
	lastBind := -1
	for i := 0; i+2 < len(argv); i++ {
		if argv[i] == "--bind" && (argv[i+1] == outDir || argv[i+1] == logs) {
			lastBind = i
		}
	}
	if lastBind < 0 {
		t.Fatalf("no writable binds:\n%q", argv)
	}
	for i := 0; i+2 < len(argv); i++ {
		if (argv[i] == "--ro-bind" || argv[i] == "--bind") && (argv[i+2] == roDst || argv[i+2] == rwDst) && i < lastBind {
			t.Errorf("mount at %d before the last writable bind at %d:\n%q", i, lastBind, argv)
		}
	}
}

// TestCommandKillsWholeTree runs real bubblewrap: when baton kills bwrap at the time
// limit, the worker's children (a background job and a setsid'd one) must die with it,
// even when the worker itself ignores SIGTERM.
func TestCommandKillsWholeTree(t *testing.T) {
	needBwrap(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	// a sleep length no other process uses, to find the survivors by
	marker := fmt.Sprintf("%d.%d", 100000+os.Getpid()%100000, time.Now().UnixNano()%1000)
	script := fmt.Sprintf(`setsid sleep %[1]s & sleep %[1]s & trap "" TERM; sleep %[1]s`, marker)
	argv, env, cleanup, err := Command(t.TempDir(), nil, adapter.Needs{}, []string{"sh", "-c", script})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	alive := func() int {
		n := 0
		entries, _ := os.ReadDir("/proc")
		for _, e := range entries {
			b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
			if err == nil && string(b) == "sleep\x00"+marker+"\x00" {
				n++
			}
		}
		return n
	}
	deadline := time.Now().Add(5 * time.Second)
	for alive() < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := alive(); n < 3 {
		t.Fatalf("only %d of 3 sleeps started", n)
	}
	cmd.Process.Signal(syscall.SIGTERM)
	cmd.Wait()
	deadline = time.Now().Add(5 * time.Second)
	for alive() > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := alive(); n > 0 {
		t.Errorf("%d worker processes outlived bwrap", n)
	}
}

// TestCommandMasksSockets: a container daemon's socket is masked with /dev/null, since a
// read-only bind does not stop connect(); a path linking to one is masked once, at its
// real path, and a regular file or a missing path at a listed name is left alone.
func TestCommandMasksSockets(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	dir := t.TempDir()
	sock := filepath.Join(dir, "docker.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	link := filepath.Join(dir, "var-run-docker.sock")
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "plain.sock")
	if err := os.WriteFile(plain, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := hiddenSockets
	hiddenSockets = []string{sock, link, plain, filepath.Join(dir, "missing.sock")}
	t.Cleanup(func() { hiddenSockets = old })
	argv, _, cleanup, err := Command(t.TempDir(), nil, adapter.Needs{}, []string{"vibe"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	n := 0
	for i := range argv {
		if i+2 < len(argv) && argv[i] == "--ro-bind" && argv[i+1] == "/dev/null" && strings.HasPrefix(argv[i+2], dir) {
			n++
			if argv[i+2] != sock {
				t.Errorf("masked %s, want only %s", argv[i+2], sock)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d socket masks, want 1: %q", n, argv)
	}
}

// TestCommandMissingRunDir: with no runtime dir (no XDG_RUNTIME_DIR and no
// /run/user/<uid>: cron, su), no tmpfs is asked for, since a tmpfs on a missing path
// fails bwrap under the read-only root.
func TestCommandMissingRunDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	missing := filepath.Join(t.TempDir(), "no-run-dir")
	t.Setenv("XDG_RUNTIME_DIR", missing)
	argv, _, cleanup, err := Command(t.TempDir(), nil, adapter.Needs{Bus: true}, []string{"vibe"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if slices.Contains(argv, missing) {
		t.Errorf("argv names the missing run dir: %q", argv)
	}
}

// TestCommandHidesOtherCLIsSignIns: Codex's and opencode's sign-in files are masked in
// every worker's sandbox like the others'.
func TestCommandHidesOtherCLIsSignIns(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	var files []string
	for _, f := range []string{".codex/auth.json", ".local/share/opencode/auth.json"} {
		p := filepath.Join(home, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, p)
	}
	argv, _, cleanup, err := Command(t.TempDir(), nil, adapter.Needs{}, []string{"vibe"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, p := range files {
		if !containsSubslice(argv, "--ro-bind", "/dev/null", p) {
			t.Errorf("%s not masked: %q", p, argv)
		}
	}
}
