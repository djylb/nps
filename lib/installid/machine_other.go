//go:build !linux && !windows && !darwin && !freebsd

package installid

func osMachineID() string { return "" }
