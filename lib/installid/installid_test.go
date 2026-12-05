package installid

import (
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"

	"github.com/djylb/nps/internal/coreproto/wire"
)

// setup resets the package state and replaces the host sources.
func setup(t *testing.T, ov, machine string, dirs ...string) {
	t.Helper()
	oldM, oldD := machineID, stateDirs
	machineID = func() string { return machine }
	stateDirs = func() []string { return dirs }
	once, root, source, loaded = sync.Once{}, nil, SourceNone, false
	Configure(ov)
	t.Cleanup(func() {
		machineID, stateDirs = oldM, oldD
		once, root, source, loaded = sync.Once{}, nil, SourceNone, false
		Configure("")
	})
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestDeriveStableAndSeparated(t *testing.T) {
	setup(t, "", "4c4c4544-0042-3010-8051-b4c04f4b3132")
	a, b := Derive("nps:k1"), Derive("nps:k2")
	if !uuidRE.MatchString(a) || !wire.IsInstallID([]byte(a)) {
		t.Fatalf("not a canonical UUID: %q", a)
	}
	if a == b || a != Derive("nps:k1") || Kind() != SourceMachine {
		t.Fatalf("a=%s b=%s kind=%s", a, b, Kind())
	}
	if derive([]byte("other"), "nps:k1") == a {
		t.Fatal("different roots gave the same ID")
	}
}

func TestOverrideAndOff(t *testing.T) {
	setup(t, "my-install", "4c4c4544-0042-3010-8051-b4c04f4b3132")
	if Kind() != SourceOverride || Derive("x") != derive([]byte("my-install"), "x") {
		t.Fatal("override not used")
	}
	setup(t, "OFF", "4c4c4544-0042-3010-8051-b4c04f4b3132")
	if Kind() != SourceNone || Derive("x") != "" {
		t.Fatal("off still derives")
	}
}

func TestInvalidMachineIDs(t *testing.T) {
	for _, s := range []string{"", "0000", "00000000-0000-0000-0000-000000000000", "FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF"} {
		if valid(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestStateFileCreatedAndReused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "npc")
	setup(t, "", "", dir)
	a := Derive("x")
	if a == "" || Kind() != SourceFile {
		t.Fatalf("no file source: %q %s", a, Kind())
	}
	if fi, err := os.Stat(filepath.Join(dir, stateName)); err != nil || fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("state file: %v %v", fi, err)
	}
	setup(t, "", "", dir)
	if Derive("x") != a {
		t.Fatal("state file not reused")
	}
}

func TestUnwritableAndReadOnly(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	ro := t.TempDir()
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700) })
	setup(t, "", "", "", filepath.Join(ro, "npc"), ro)
	if Derive("x") != "" || Kind() != SourceNone {
		t.Fatal("unwritable dirs gave an ID")
	}

	// An existing file in a directory made read-only later is still read.
	dir := t.TempDir()
	setup(t, "", "", dir)
	a := Derive("x")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	setup(t, "", "", ro, dir)
	if a == "" || Derive("x") != a {
		t.Fatal("read-only state file not reused")
	}
}
