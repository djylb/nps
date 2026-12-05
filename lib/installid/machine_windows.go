//go:build windows

package installid

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

func osMachineID() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return ""
	}
	defer func() { _ = k.Close() }()
	s, _, err := k.GetStringValue("MachineGuid")
	if err != nil || !valid(s) {
		return ""
	}
	return strings.TrimSpace(s)
}
