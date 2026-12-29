package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// busNames are the only services a worker given the session bus can talk to: the
// keyrings a CLI keeps its sign-in in. The bus also carries services that start programs
// (systemd's user manager, D-Bus activation), which would run outside the sandbox.
var busNames = []string{
	"org.freedesktop.secrets", "org.kde.kwalletd", "org.kde.kwalletd5", "org.kde.kwalletd6",
}

// busProxy starts a filtering proxy in front of the session bus at busSock and returns
// the proxy's socket, for the sandbox to bind in the bus's place, and a function that
// stops it. It is xdg-dbus-proxy, the one Flatpak uses. Tests replace it.
var busProxy = func(busSock string) (sock string, stop func(), err error) {
	bin, err := exec.LookPath("xdg-dbus-proxy")
	if err != nil {
		return "", nil, fmt.Errorf("this worker's CLI keeps its sign-in in the keyring, which needs xdg-dbus-proxy to reach safely: install the xdg-dbus-proxy package")
	}
	dir, err := os.MkdirTemp("", "baton-bus-")
	if err != nil {
		return "", nil, err
	}
	sock = filepath.Join(dir, "bus")
	// The proxy writes a byte to the pipe once it listens, and exits when the other end
	// closes: also when baton is killed.
	r, w, err := os.Pipe()
	if err != nil {
		os.RemoveAll(dir)
		return "", nil, err
	}
	args := []string{"--fd=3", "unix:path=" + busSock, sock, "--filter"}
	for _, n := range busNames {
		args = append(args, "--talk="+n)
	}
	cmd := exec.Command(bin, args...)
	cmd.ExtraFiles = []*os.File{w}
	err = cmd.Start()
	w.Close()
	if err == nil {
		if _, err = r.Read(make([]byte, 1)); err != nil {
			cmd.Wait()
			err = fmt.Errorf("xdg-dbus-proxy did not start: %w", err)
		}
	}
	if err != nil {
		r.Close()
		os.RemoveAll(dir)
		return "", nil, err
	}
	return sock, func() {
		r.Close()
		cmd.Process.Kill()
		cmd.Wait()
		os.RemoveAll(dir)
	}, nil
}
