package install

import (
	"runtime"

	"github.com/djylb/nps/lib/version"
)

// platform is what this build tells servers it runs on: OS, architecture and
// the build variant when there is one.
func platform() (goos, goarch, target string) {
	return runtime.GOOS, runtime.GOARCH, BuildTarget
}

// Agent is the agent string npc sends in Hello:
// "npc/0.35.7 windows/amd64", with " win7" appended for a build variant.
func Agent() string {
	goos, goarch, target := platform()
	s := "npc/" + version.VERSION + " " + goos + "/" + goarch
	if target != "" {
		s += " " + target
	}
	return s
}

// LaunchUserAgent is the User-Agent of launch fetches:
// "npc-launch/0.35.7 (windows; amd64)", or "(windows; amd64; win7)" for a
// build variant.
func LaunchUserAgent() string {
	goos, goarch, target := platform()
	s := "npc-launch/" + version.VERSION + " (" + goos + "; " + goarch
	if target != "" {
		s += "; " + target
	}
	return s + ")"
}
