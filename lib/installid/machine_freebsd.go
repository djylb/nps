//go:build freebsd

package installid

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func osMachineID() string {
	if s, err := unix.Sysctl("kern.hostuuid"); err == nil && valid(s) {
		return strings.TrimSpace(s)
	}
	if b, err := os.ReadFile("/etc/hostid"); err == nil {
		if s := strings.TrimSpace(string(b)); valid(s) {
			return s
		}
	}
	return ""
}
