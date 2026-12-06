package bridge

import "testing"

// A build variant after the platform does not change the version read.
func TestAgentVersion(t *testing.T) {
	for _, a := range []string{"npc/0.35.7 windows/amd64", "npc/0.35.7 windows/amd64 win7", "npc/0.35.7"} {
		if v := agentVersion(a); v != "0.35.7" {
			t.Errorf("%q: %q", a, v)
		}
	}
}

func TestAgentPlatform(t *testing.T) {
	for a, want := range map[string]string{
		"npc/0.35.8 windows/amd64": "windows/amd64", "npc/0.35.8 windows/386 win7": "windows/386 win7", "npc/0.35.8": "",
	} {
		if p := agentPlatform(a); p != want {
			t.Errorf("%q: %q, want %q", a, p, want)
		}
	}
}
