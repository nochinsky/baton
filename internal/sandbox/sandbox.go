// Package sandbox builds the bubblewrap command every worker runs in: a read-only
// filesystem except the run's own paths, the user's dotfiles and temp directories hidden
// unless listed as readable, secret-looking environment dropped. It is built as data so
// tests can inspect it.
package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nochinsky/baton/internal/adapter"
)

// readableHome are the only dot-entries of the home directory a worker can read (paths
// relative to it): toolchains, and the git and shell-tool settings a build needs.
// Everything else starting with a dot is hidden, so an application baton has never heard
// of keeps its secrets. A directory on the way to an entry (.config, .local/share) shows
// only the listed entries. The running CLI's own config comes from its adapter
// (Needs.RO), and a worker's `readable` config key adds paths.
var readableHome = []string{
	".agents", ".asdf", ".bun", ".cabal", ".cargo", ".deno", ".elan", ".fnm", ".ghcup", ".gradle", ".jenv",
	".juliaup", ".local/bin", ".local/lib", ".local/share/fnm", ".local/share/mise",
	".local/share/pipx", ".local/share/pnpm", ".local/share/uv", ".local/share/virtualenvs",
	".local/state/nix", ".m2", ".nix-defexpr", ".nix-profile", ".npm-global", ".nvm", ".opam",
	".pyenv", ".rbenv", ".rustup", ".rvm", ".sdkman", ".stack", ".volta",
	".config/git", ".config/mise", ".gitconfig", ".gitignore", ".gitignore_global", ".tool-versions",
}

// hiddenDirs are hidden even when something asks to read them: SSH/GPG keys, cloud and
// browser profiles. Those starting with a dot are hidden by readableHome's rule already;
// here they also beat a `readable` entry or an --add-dir.
var hiddenDirs = []string{
	".ssh", ".gnupg", ".config/gh", ".aws", ".azure", ".config/gcloud", ".docker", ".kube",
	".password-store", ".local/share/keyrings", ".mozilla", ".config/chromium",
	".config/google-chrome", ".config/BraveSoftware", ".config/vivaldi", ".thunderbird",
	".local/share/TelegramDesktop", ".config/Signal", ".config/rclone", ".pki",
	"snap", // snap apps keep their profile here: Ubuntu's Firefox
}

// hiddenFiles are masked with /dev/null when they exist: sign-ins, and the files in a
// readable toolchain directory that hold registry passwords.
var hiddenFiles = []string{
	".claude/.credentials.json", ".git-credentials", ".netrc", ".vibe/.env",
	".config/git/credentials", ".npmrc", ".pypirc", ".cargo/credentials.toml", ".cargo/credentials",
	".m2/settings.xml", ".m2/settings-security.xml", ".gradle/gradle.properties",
	".gemini/oauth_creds.json", // Gemini CLI's Google sign-in; agy uses the keyring instead
	// Codex's and opencode's sign-ins. Their own workers still get them: Codex through
	// a mount into its private CODEX_HOME (bwrap binds from the host, not the masked
	// view), opencode through the writable bind of its data dir, which comes later.
	".codex/auth.json", ".local/share/opencode/auth.json",
}

// hiddenSockets are system sockets masked with /dev/null when they exist: --ro-bind
// does not stop connect() on a socket, and a container or VM daemon's socket gives
// whoever reaches it the host (a privileged container with / mounted). The user's
// own sockets live in XDG_RUNTIME_DIR and the temp directories, which are hidden whole;
// listeningSockets finds the ones kept elsewhere.
var hiddenSockets = []string{
	"/run/docker.sock", "/var/run/docker.sock",
	"/run/podman/podman.sock", "/run/containerd/containerd.sock",
	"/run/libvirt/libvirt-sock", "/run/libvirt/virtqemud-sock",
	"/var/lib/incus/unix.socket", "/var/lib/lxd/unix.socket",
	"/var/snap/lxd/common/lxd/unix.socket",
}

// dropped reports whether the environment variable name looks like a secret, belongs
// to the coordinator's own tooling, or would let the worker open a window on the
// user's desktop.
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
	// The terminal multiplexer baton runs in: typing into it runs commands outside the
	// sandbox. Its socket is hidden; without these a tool doesn't go looking for it.
	if strings.HasPrefix(name, "TMUX") {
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

// real is path with its symlinks resolved, or path itself when it can't be. bwrap can't
// mount on a path that goes through an absolute symlink (~/.ssh kept in ~/dotfiles).
func real(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	return path
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

func withinAny(path string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(d string) bool { return within(path, d) })
}

// tempDirs are the host's temp directories. Each is replaced by an empty one: they hold
// sockets that lead out of the sandbox (tmux takes keystrokes, ssh-agent signs) and
// other programs' files.
func tempDirs() []string {
	var dirs []string
	for _, d := range []string{"/tmp", "/var/tmp", os.TempDir()} {
		d = real(d)
		if info, err := os.Stat(d); err == nil && info.IsDir() && d != "/" && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// systemDirs hold no user's secrets: a dotfile linking into one is left alone, since
// hiding its target would hide a piece of the system.
var systemDirs = []string{"/usr", "/etc", "/nix", "/opt", "/bin", "/lib", "/lib64", "/sbin", "/gnu"}

// hiddenHome returns the dot-entries of home that readableHome does not list, as real
// paths: what a symlink points to is hidden, not the link.
func hiddenHome(home string) []string {
	var out []string
	var walk func(rel string)
	walk = func(rel string) {
		entries, _ := os.ReadDir(filepath.Join(home, rel))
		for _, e := range entries {
			r := filepath.Join(rel, e.Name())
			if rel == "" && !strings.HasPrefix(r, ".") || slices.Contains(readableHome, r) || slices.Contains(hiddenDirs, r) {
				continue
			}
			if slices.ContainsFunc(readableHome, func(k string) bool { return strings.HasPrefix(k, r+"/") }) {
				walk(r)
				continue
			}
			p, err := filepath.EvalSymlinks(filepath.Join(home, r))
			if err != nil || within(home, p) || withinAny(p, systemDirs) {
				continue
			}
			out = append(out, p)
		}
	}
	walk("")
	return out
}

// listeningSockets are the unix sockets processes on this machine have open now, outside
// /run (the resolver and other system services; the dangerous ones there are in
// hiddenSockets).
func listeningSockets() []string {
	data, _ := os.ReadFile("/proc/net/unix")
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		// Num RefCount Protocol Flags Type St Inode Path; an abstract socket's path
		// starts with '@' and is in no filesystem.
		i := strings.Index(line, " /")
		if i < 0 {
			continue
		}
		p := real(line[i+1:])
		if info, err := os.Stat(p); err != nil || info.Mode()&os.ModeSocket == 0 || within(p, "/run") {
			continue
		}
		out = append(out, p)
	}
	return out
}

// Command builds the bubblewrap argv and environment for running argv (the worker CLI
// and its args) in the sandbox, with the working directory set to workdir inside it. rw
// are the run's writable paths (they must exist: a missing one is an error) and needs
// is what the CLI and the run need: paths to read even where their parent is hidden,
// the CLI's own writable paths (files or directories; a missing one is skipped, and a
// listed path is not masked by the hidden lists), mounts of host paths at another path
// (emitted after the run's own writable binds, which the mount's destination lives
// inside; a missing source is skipped), the environment to set, and whether the session
// D-Bus is bound (only when the socket exists: binding a missing one fails bwrap).
//
// bwrap applies mounts in order and takes every source from the host, not from what is
// mounted so far. So: hide whole directories, bind back what may be read, mask the
// secrets inside that, bind what is writable, and mask sockets last.
//
// It returns the argv to exec, the environment to run it with, and a cleanup function
// that removes the private temp dir and stops the bus proxy.
func Command(workdir string, rw []string, needs adapter.Needs, argv []string) (full []string, env []string, cleanup func(), err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, nil, err
	}
	home = real(home)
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
	temps := tempDirs()
	for _, d := range temps {
		full = append(full, "--tmpfs", d)
	}
	homeInTemp := withinAny(home, temps)
	if homeInTemp {
		full = append(full, "--ro-bind", home, home)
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
			// Never the bus itself: a proxy that lets only the keyring through.
			proxy, stop, err := busProxy(busSock)
			if err != nil {
				cleanup()
				return nil, nil, nil, err
			}
			cleanup = func() { stop(); os.RemoveAll(priv) }
			full = append(full, "--bind", proxy, busSock)
			busBound = true
		}
	}
	hide := func(p string) {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			full = append(full, "--tmpfs", p)
		} else if err == nil {
			full = append(full, "--ro-bind", "/dev/null", p)
		}
	}
	hidden := hiddenHome(home)
	for _, p := range hidden {
		hide(p)
	}
	// covered reports whether p is out of sight so far. A temp directory itself never
	// counts, so asking to read /tmp gives the empty one, not the host's.
	covered := func(p string) bool {
		if withinAny(p, hidden) {
			return true
		}
		return withinAny(p, temps) && !slices.Contains(temps, p) && !(homeInTemp && within(p, home))
	}
	// What may be read although its parent is hidden: the working directory, what the
	// CLI and the run asked for, the CLI itself, and a listed toolchain that is a link
	// into a hidden place.
	readable := append([]string{workdir}, needs.RO...)
	if bin, err := exec.LookPath(argv[0]); err == nil && filepath.IsAbs(bin) {
		readable = append(readable, filepath.Dir(bin), filepath.Dir(real(bin)))
	}
	for _, r := range readableHome {
		readable = append(readable, filepath.Join(home, r))
	}
	var shown []string // bound back here, or writable below
	for _, p := range readable {
		p = real(p)
		if _, err := os.Stat(p); err == nil && p != "" && covered(p) && !slices.Contains(shown, p) {
			full = append(full, "--ro-bind", p, p)
			shown = append(shown, p)
		}
	}
	// A path the adapter asks for writable must not be masked by the hidden lists.
	adapterPath := make(map[string]bool, len(needs.RW))
	for _, p := range needs.RW {
		adapterPath[p] = true
	}
	for _, rel := range slices.Concat(hiddenDirs, hiddenFiles) {
		p := filepath.Join(home, rel)
		if !adapterPath[p] {
			hide(real(p))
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
	shown = append(append(shown, needs.RW...), rw...)
	masked := map[string]bool{}
	mask := func(p string) {
		if info, err := os.Stat(p); err == nil && info.Mode()&os.ModeSocket != 0 && !masked[p] {
			full = append(full, "--ro-bind", "/dev/null", p)
			masked[p] = true
		}
	}
	for _, p := range hiddenSockets {
		mask(real(p)) // /var/run is usually a link to /run: mask the real path, once
	}
	for _, p := range listeningSockets() {
		if !within(p, real(runDir)) && (!covered(p) || withinAny(p, shown)) {
			mask(p)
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
