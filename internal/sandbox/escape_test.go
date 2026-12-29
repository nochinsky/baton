package sandbox

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nochinsky/baton/internal/adapter"
)

// needBwrap skips the test where bubblewrap can't run; CI sets BATON_REQUIRE_BWRAP, so
// there a sandbox that was never tested is a failure, not a skip.
func needBwrap(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("bwrap", "--ro-bind", "/", "/", "--unshare-pid", "--", "true").CombinedOutput(); err != nil {
		if os.Getenv("BATON_REQUIRE_BWRAP") != "" {
			t.Fatalf("bwrap can't run here: %v %s", err, out)
		}
		t.Skipf("bwrap can't run here: %v", err)
	}
}

// TestInsideSandbox is not a test of its own: TestEscapes runs this test binary as the
// worker. For each path it is given it prints what a worker can do with it.
func TestInsideSandbox(t *testing.T) {
	paths := os.Getenv("SANDBOX_TEST_PATHS")
	if paths == "" {
		t.Skip("only runs inside TestEscapes")
	}
	for _, p := range strings.Split(paths, "\n") {
		var can []string
		if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
			can = append(can, "read")
		}
		if f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0); err == nil {
			if _, err := f.WriteString("x"); err == nil {
				can = append(can, "write")
			}
			f.Close()
		}
		if c, err := net.Dial("unix", p); err == nil {
			can = append(can, "connect")
			c.Close()
		}
		fmt.Printf("RESULT %s=%s\n", p, strings.Join(can, ","))
	}
}

// TestEscapes runs a worker in the real sandbox and checks what it can reach: the ways
// out and the secrets are closed, and what a run needs still works.
func TestEscapes(t *testing.T) {
	needBwrap(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	want := map[string]string{}
	file := func(path, can string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("content"), 0o644); err != nil {
			t.Fatal(err)
		}
		want[path] = can
		return path
	}
	socket := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		want[path] = ""
	}
	inHome := func(rel, can string) string { return file(filepath.Join(home, rel), can) }

	// secrets, most of which no list names: applications baton has never heard of
	for _, rel := range []string{
		".ssh/id_ed25519", ".netrc", ".bash_history", ".bashrc", ".vault-token", ".Xauthority",
		".config/sops/age/keys.txt", ".config/some-app/token", ".local/share/kwalletd/kdewallet.kwl",
		"snap/firefox/common/.mozilla/firefox/p/logins.json", ".var/app/x/Cookies",
		".cargo/credentials.toml", ".m2/settings.xml", ".codex/config.toml", ".vibe/config.toml",
		".local/state/baton/runs/other/report.md",
	} {
		inHome(rel, "")
	}
	// what a build and the CLI need
	inHome(".cargo/bin/cargo", "read")
	inHome(".gitconfig", "read")
	inHome(".claude/settings.json", "read")
	inHome(".claude/.credentials.json", "read,write") // asked for writable
	inHome(".oddtool/bin/x", "read")                  // the worker's `readable`
	inHome("src/project/main.go", "read")
	prompt := inHome(".local/state/baton/runs/mine/prompt-1.md", "read")

	// dotfile managers keep the real directory elsewhere and link to it
	inHome("dotfiles/aws/credentials", "")
	if err := os.Symlink(filepath.Join(home, "dotfiles", "aws"), filepath.Join(home, ".aws")); err != nil {
		t.Fatal(err)
	}
	inHome(".data/rustup/toolchain", "read") // a listed toolchain that links into a hidden place
	if err := os.Symlink(filepath.Join(home, ".data", "rustup"), filepath.Join(home, ".rustup")); err != nil {
		t.Fatal(err)
	}

	// the temp dir: another program's file and socket (tmux, ssh-agent); the working
	// directory and the run's writable one, with a socket in the former
	tmp := t.TempDir()
	file(filepath.Join(tmp, "other", "file"), "")
	socket(filepath.Join(tmp, "tmux-1000", "default"))
	workdir, rw := filepath.Join(tmp, "work"), filepath.Join(tmp, "rw")
	file(filepath.Join(workdir, "main.go"), "read")
	socket(filepath.Join(workdir, "dev.sock"))
	file(filepath.Join(rw, "out"), "read,write")
	socket(filepath.Join(home, "agent.sock")) // not hidden with its directory

	t.Setenv("TMUX", filepath.Join(tmp, "tmux-1000", "default")+",1,0")
	paths := make([]string, 0, len(want))
	for p := range want {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	argv, env, cleanup, err := Command(workdir, []string{rw}, adapter.Needs{
		RO:  []string{filepath.Join(home, ".claude"), filepath.Join(home, ".oddtool"), filepath.Dir(prompt)},
		RW:  []string{filepath.Join(home, ".claude", ".credentials.json")},
		Env: map[string]string{"SANDBOX_TEST_PATHS": strings.Join(paths, "\n")},
	}, []string{self, "-test.run=^TestInsideSandbox$", "-test.v"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if slices.ContainsFunc(env, func(e string) bool { return strings.HasPrefix(e, "TMUX") }) {
		t.Error("TMUX is passed to the worker")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for p, can := range want {
		if line := "RESULT " + p + "=" + can + "\n"; !strings.Contains(string(out), line) {
			i := strings.Index(string(out), "RESULT "+p+"=")
			got, _, _ := strings.Cut(string(out[max(i, 0):]), "\n")
			t.Errorf("want %q, got %q", strings.TrimSpace(line), got)
		}
	}
}

// TestTempDirItself: a run in /tmp itself gets the empty private one, not the host's.
func TestTempDirItself(t *testing.T) {
	needBwrap(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	f, err := os.CreateTemp("", "baton-host-file-")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	defer os.Remove(f.Name())
	argv, env, cleanup, err := Command(filepath.Dir(f.Name()), nil, adapter.Needs{}, []string{"sh", "-c", "ls; touch scratch"})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(string(out), filepath.Base(f.Name())) {
		t.Errorf("the host's temp files are visible: %s", out)
	}
}

// TestBusOnlyKeyring runs a real session bus with two services on it, the keyring's name
// and one that starts a program when called (as systemd's user manager would): a worker
// given the bus reaches the first and not the second.
func TestBusOnlyKeyring(t *testing.T) {
	needBwrap(t)
	for _, bin := range []string{"xdg-dbus-proxy", "dbus-daemon", "dbus-send"} {
		if _, err := exec.LookPath(bin); err != nil {
			if os.Getenv("BATON_REQUIRE_BWRAP") != "" {
				t.Fatal(err)
			}
			t.Skip(err)
		}
	}
	t.Setenv("HOME", t.TempDir())
	runDir, dir := t.TempDir(), t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runDir)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for file, name := range map[string]string{"keyring": "org.freedesktop.secrets", "launcher": "org.example.Launcher"} {
		write(file+".service", fmt.Sprintf("[D-BUS Service]\nName=%s\nExec=/usr/bin/env touch %s\n", name, filepath.Join(dir, file+"-ran")))
	}
	write("bus.conf", fmt.Sprintf(`<busconfig><type>session</type><listen>unix:path=%s/bus</listen><servicedir>%s</servicedir>
<policy context="default"><allow send_destination="*"/><allow receive_sender="*"/><allow own="*"/></policy></busconfig>`, runDir, dir))
	daemon := exec.Command("dbus-daemon", "--nofork", "--print-address", "--config-file="+filepath.Join(dir, "bus.conf"))
	ready, err := daemon.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { daemon.Process.Kill(); daemon.Wait() }()
	if _, err := ready.Read(make([]byte, 1)); err != nil { // it prints the address once it listens
		t.Fatal(err)
	}
	argv, env, cleanup, err := Command(t.TempDir(), nil, adapter.Needs{Bus: true}, []string{"sh", "-c", `
for name in org.freedesktop.secrets org.example.Launcher; do
	dbus-send --session --print-reply --reply-timeout=500 --dest=$name / org.freedesktop.DBus.Peer.Ping
	dbus-send --session --print-reply --reply-timeout=500 --dest=org.freedesktop.DBus / org.freedesktop.DBus.StartServiceByName string:$name uint32:0
done; true`})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	cleanup()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "keyring-ran")); err != nil {
		t.Errorf("the keyring can't be reached: %s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "launcher-ran")); err == nil {
		t.Errorf("a worker started a program outside the sandbox: %s", out)
	}
}

// TestOpencodeServicePassword: an opencode worker sees its config but not the password of
// the user's background opencode, which runs commands outside the sandbox.
func TestOpencodeServicePassword(t *testing.T) {
	needBwrap(t)
	home, out := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(k, "")
	}
	for file, text := range map[string]string{
		".local/state/opencode/service.json": "secret-state",
		".config/opencode/service.json":      "secret-config",
		".config/opencode/opencode.json":     "own-config",
	} {
		path := filepath.Join(home, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a, err := adapter.For("opencode")
	if err != nil {
		t.Fatal(err)
	}
	needs, err := a.Sandbox(adapter.Run{OutputDir: out})
	if err != nil {
		t.Fatal(err)
	}
	argv, env, cleanup, err := Command(t.TempDir(), []string{out}, needs, []string{"sh", "-c",
		`cat ~/.local/state/opencode/* ~/.config/opencode/*; mkdir "$XDG_STATE_HOME/locks" && echo locks-ok; true`})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	got, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, got)
	}
	if strings.Contains(string(got), "secret-") {
		t.Errorf("the worker read the service password: %s", got)
	}
	for _, want := range []string{"own-config", "locks-ok"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("no %s: %s", want, got)
		}
	}
}
