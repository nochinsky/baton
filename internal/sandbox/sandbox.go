// Package sandbox builds the bubblewrap command every worker runs in: a read-only
// filesystem except the run's own paths, credentials hidden, secret-looking environment
// dropped. It is a port of vibe-readonly, built as data so tests can inspect it.
package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nochinsky/baton/internal/adapter"
)

// hiddenDirs are tmpfs-hidden when they exist: SSH/GPG keys, cloud and browser profiles.
var hiddenDirs = []string{
	".ssh", ".gnupg", ".config/gh", ".aws", ".azure", ".config/gcloud", ".docker", ".kube",
	".password-store", ".local/share/keyrings", ".mozilla", ".config/chromium",
	".config/google-chrome", ".config/BraveSoftware", ".config/vivaldi", ".thunderbird",
	".local/share/TelegramDesktop", ".config/Signal", ".config/rclone", ".pki",
}

// hiddenFiles are masked with /dev/null when they exist.
var hiddenFiles = []string{
	".claude/.credentials.json", ".git-credentials", ".netrc", ".vibe/.env",
	".config/git/credentials", ".npmrc", ".pypirc", ".cargo/credentials.toml",
	".gemini/oauth_creds.json", // Gemini CLI's Google sign-in; agy uses the keyring instead
	// Codex's and opencode's sign-ins. Their own workers still get them: Codex through
	// a mount into its private CODEX_HOME (bwrap binds from the host, not the masked
	// view), opencode through the writable bind of its data dir, which comes later.
	".codex/auth.json", ".local/share/opencode/auth.json",
}

// hiddenSockets are system sockets masked with /dev/null when they exist: --ro-bind
// does not stop connect() on a socket, and a container or VM daemon's socket gives
// whoever reaches it the host (a privileged container with / mounted). The user's
// own sockets live in XDG_RUNTIME_DIR, which is hidden whole.
var hiddenSockets = []string{
	"/run/docker.sock", "/var/run/docker.sock",
	"/run/podman/podman.sock", "/run/containerd/containerd.sock",
	"/run/libvirt/libvirt-sock", "/run/libvirt/virtqemud-sock",
	"/var/lib/incus/unix.socket", "/var/lib/lxd/unix.socket",
	"/var/snap/lxd/common/lxd/unix.socket",
}

// dropped reports whether the environment variable name looks like a secret, belongs
// to the coordinator's own tooling, or would let the worker open a window on the
// user's desktop, as vibe-readonly's case patterns did.
func dropped(name string) bool {
	// Case-insensitive: github_token is as secret as GITHUB_TOKEN.
	name = strings.ToUpper(name)
	if strings.HasPrefix(name, "CLAUDE") {
		return true
	}
	for _, pat := range []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "API_KEY", "ACCESS_KEY", "CREDENTIAL"} {
		if strings.Contains(name, pat) {
			return true
		}
	}
	// Any other key by name: STRIPE_KEY, ENCRYPTION_KEY, PRIVATE_KEY_PATH, SIGNING_KEYS.
	if strings.HasSuffix(name, "_KEY") || strings.HasSuffix(name, "_KEYS") || strings.Contains(name, "PRIVATE_KEY") {
		return true
	}
	if name == "SSH_AUTH_SOCK" || name == "GPG_AGENT_INFO" {
		return true
	}
	// Where a container daemon listens, which may be a TCP address no mask covers.
	if name == "DOCKER_HOST" || name == "CONTAINER_HOST" {
		return true
	}
	// The session bus reaches the unlocked keyring: Command sets the address itself for
	// a worker that is given the bus, and no other worker gets one.
	if strings.HasPrefix(name, "DBUS_SESSION_BUS") || strings.HasPrefix(name, "DBUS_STARTER") {
		return true
	}
	// No worker ever gets a display: a CLI that can't find its sign-in may try to open
	// a browser, which inside the read-only sandbox pops up a broken window on the
	// user's desktop.
	switch name {
	case "DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY":
		return true
	}
	return false
}

// Command builds the bubblewrap argv and environment for running argv (the worker CLI
// and its args) in the sandbox, with the working directory set to workdir inside it. rw
// are the run's writable paths (they must exist: a missing one is an error) and needs
// is what the adapter says the CLI needs for this run: its own writable paths (files or
// directories; a missing one is skipped, as in the script, and a listed path is not
// masked by the hidden lists below), mounts of host paths at another path (emitted
// after the run's own writable binds, which the mount's destination lives inside; a
// missing source is skipped), the environment to set, and whether the session D-Bus is
// bound (only when the socket exists: binding a missing one fails bwrap). It returns
// the argv to exec, the environment to run it with, and a cleanup function that removes
// the private temp dir.
func Command(workdir string, rw []string, needs adapter.Needs, argv []string) (full []string, env []string, cleanup func(), err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, nil, err
	}
	priv, err := os.MkdirTemp("", "baton-sandbox-")
	if err != nil {
		return nil, nil, nil, err
	}
	cleanup = func() { os.RemoveAll(priv) }
	for _, d := range []string{"cache", "npm"} {
		if err := os.MkdirAll(filepath.Join(priv, d), 0o755); err != nil {
			cleanup()
			return nil, nil, nil, err
		}
	}
	runDir := os.Getenv("XDG_RUNTIME_DIR")
	if runDir == "" {
		runDir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}

	full = []string{
		"bwrap",
		// A PID namespace of its own: when bwrap dies (baton's time limit), the kernel
		// kills every process in it, the worker's children and setsid'd daemons too.
		// Without it they would outlive the run, still writing to the worktree.
		"--unshare-pid",
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
	}
	// The user's runtime dir (sockets: the bus, the keyring, agents) is hidden whole. A
	// missing one has nothing to hide, and a tmpfs on a missing path fails bwrap under
	// the read-only root (no XDG_RUNTIME_DIR and no /run/user/<uid>: cron, su, sudo).
	if info, err := os.Stat(runDir); err == nil && info.IsDir() {
		full = append(full, "--tmpfs", runDir)
	}
	// The session bus only when the adapter asked for it and the socket exists: the bus
	// reaches the unlocked keyring, and binding a missing socket fails bwrap.
	busSock := filepath.Join(runDir, "bus")
	busBound := false
	if needs.Bus {
		if _, err := os.Stat(busSock); err == nil {
			full = append(full, "--bind", busSock, busSock)
			busBound = true
		}
	}
	// A path the adapter asks for writable must not be masked by the hidden lists:
	// a later bind would otherwise bind the mask (/dev/null or the tmpfs) over itself.
	adapterPath := make(map[string]bool, len(needs.RW))
	for _, p := range needs.RW {
		adapterPath[p] = true
	}
	for _, d := range hiddenDirs {
		p := filepath.Join(home, d)
		if adapterPath[p] {
			continue
		}
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			full = append(full, "--tmpfs", p)
		}
	}
	for _, f := range hiddenFiles {
		p := filepath.Join(home, f)
		if adapterPath[p] {
			continue
		}
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			full = append(full, "--ro-bind", "/dev/null", p)
		}
	}
	masked := map[string]bool{}
	for _, p := range hiddenSockets {
		// /var/run is usually a link to /run: mask the real path, once.
		real, err := filepath.EvalSymlinks(p)
		if err != nil || masked[real] {
			continue
		}
		if info, err := os.Stat(real); err == nil && info.Mode()&os.ModeSocket != 0 {
			full = append(full, "--ro-bind", "/dev/null", real)
			masked[real] = true
		}
	}
	for _, p := range needs.RW {
		// bwrap --bind works for files and directories alike; missing ones are skipped.
		if _, err := os.Stat(p); err == nil {
			full = append(full, "--bind", p, p)
		}
	}
	full = append(full, "--bind", priv, priv)
	for _, p := range rw {
		info, err := os.Stat(p)
		if err != nil {
			cleanup()
			return nil, nil, nil, fmt.Errorf("writable path %s: %v", p, err)
		}
		if !info.IsDir() {
			cleanup()
			return nil, nil, nil, fmt.Errorf("writable path %s is not a directory", p)
		}
		full = append(full, "--bind", p, p)
		// A linked worktree's .git is a regular file inside the writable path. Bind it
		// read-only right after the writable bind, so the worker can neither rewrite it
		// nor replace it (EROFS/EBUSY) to point host git at a gitdir it controls; the
		// rest of the worktree stays writable.
		gitFile := filepath.Join(p, ".git")
		if info, err := os.Lstat(gitFile); err == nil && info.Mode().IsRegular() {
			full = append(full, "--ro-bind", gitFile, gitFile)
		}
	}
	// The adapter's mounts come after all the writable binds above: a mount's
	// destination lives inside one of them (the run's export dir), and an earlier bind
	// would cover it. Read-only unless the mount says RW; a missing source is skipped.
	for _, m := range needs.Mounts {
		if _, err := os.Stat(m.Src); err != nil {
			continue
		}
		if m.RW {
			full = append(full, "--bind", m.Src, m.Dst)
		} else {
			full = append(full, "--ro-bind", m.Src, m.Dst)
		}
	}
	if workdir != "" {
		full = append(full, "--chdir", workdir)
	}
	full = append(full, "--die-with-parent", "--")
	full = append(full, argv...)

	// The environment: the parent's, minus secret-looking names, the display variables
	// and the ones set here, then the set names in sorted order: the private TMPDIR and
	// caches, BROWSER=false (no worker opens a browser on the user's desktop) and the
	// adapter's own.
	set := map[string]string{
		"BROWSER":                 "false",
		"PYTHONDONTWRITEBYTECODE": "1",
		"TMPDIR":                  priv,
		"XDG_CACHE_HOME":          filepath.Join(priv, "cache"),
		"npm_config_cache":        filepath.Join(priv, "npm"),
	}
	// The bus address is never inherited (dropped): a worker given the bus gets one
	// pointing at the socket bound above, so it works even when baton itself was started
	// without one; any other worker gets none, so an abstract-socket bus (which no tmpfs
	// hides) is not handed to it either.
	if busBound {
		set["DBUS_SESSION_BUS_ADDRESS"] = "unix:path=" + busSock
	}
	for k, v := range needs.Env {
		set[k] = v
	}
	for _, e := range os.Environ() {
		name, _, _ := strings.Cut(e, "=")
		if dropped(name) {
			continue
		}
		if _, ok := set[name]; ok {
			continue
		}
		env = append(env, e)
	}
	names := make([]string, 0, len(set))
	for k := range set {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		env = append(env, k+"="+set[k])
	}
	return full, env, cleanup, nil
}
