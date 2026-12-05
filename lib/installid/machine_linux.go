//go:build linux

package installid

import (
	"os"
	"strings"
)

func osMachineID() string {
	// A container shares the machine-id baked into its image with every
	// other container of that image, so it uses the state file instead.
	if inContainer() {
		return ""
	}
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil {
			if id := strings.TrimSpace(string(b)); valid(id) && id != "uninitialized" {
				return id
			}
		}
	}
	return ""
}

// inContainer reports whether the process runs in a container: the marker
// files of Docker and Podman, the variable systemd-nspawn, LXC and Podman
// set, or a Kubernetes pod.
func inContainer() bool {
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return os.Getenv("container") != "" || os.Getenv("KUBERNETES_SERVICE_HOST") != ""
}
