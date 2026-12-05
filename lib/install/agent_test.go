package install

import (
	"runtime"
	"testing"

	"github.com/djylb/nps/lib/version"
)

func TestAgentStrings(t *testing.T) {
	orig := BuildTarget
	t.Cleanup(func() { BuildTarget = orig })
	p := runtime.GOOS + "/" + runtime.GOARCH
	BuildTarget = ""
	if got := Agent(); got != "npc/"+version.VERSION+" "+p {
		t.Fatal(got)
	}
	if got := LaunchUserAgent(); got != "npc-launch/"+version.VERSION+" ("+runtime.GOOS+"; "+runtime.GOARCH+")" {
		t.Fatal(got)
	}
	BuildTarget = "win7"
	if got := Agent(); got != "npc/"+version.VERSION+" "+p+" win7" {
		t.Fatal(got)
	}
	if got := LaunchUserAgent(); got != "npc-launch/"+version.VERSION+" ("+runtime.GOOS+"; "+runtime.GOARCH+"; win7)" {
		t.Fatal(got)
	}
}
