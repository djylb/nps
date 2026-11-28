package main

import (
	"path/filepath"
	"testing"

	flag "github.com/spf13/pflag"
)

func TestRunDirOf(t *testing.T) {
	for _, tc := range []struct{ cp, want string }{
		{filepath.FromSlash("/app/nps/conf/nps.conf"), filepath.FromSlash("/app/nps")},
		{filepath.FromSlash("/app/nps/nps.conf"), filepath.FromSlash("/app/nps")},
		{filepath.FromSlash("/app/nps/etc/nps.conf"), filepath.FromSlash("/app/nps/etc")},
		{filepath.FromSlash("/app/nps/myconf/nps.conf"), filepath.FromSlash("/app/nps/myconf")},
		{filepath.FromSlash("conf/nps.conf"), "."},
		{"nps.conf", "."},
	} {
		if got := runDirOf(tc.cp); got != tc.want {
			t.Errorf("runDirOf(%q) = %q, want %q", tc.cp, got, tc.want)
		}
	}
}

func TestHasServiceArg(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"service"}, true},
		{[]string{"install"}, false},
		{[]string{"update", "service"}, true},
	} {
		if got := hasServiceArg(tc.args); got != tc.want {
			t.Errorf("hasServiceArg(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// TestServiceArgAfterFlags parses the arguments newServiceConfig makes: the
// service command comes after the flags, and a flag's value named service is
// not the command.
func TestServiceArgAfterFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"-conf_path=/app/nps", "service"}, true},
		{[]string{"-c", "/app/nps", "service"}, true},
		{[]string{"-c", "service"}, false},
		{[]string{"--conf_path=service"}, false},
		{[]string{"-c", "service", "install"}, false},
	} {
		fs := flag.NewFlagSet("nps", flag.ContinueOnError)
		fs.StringP("conf_path", "c", "", "")
		if err := fs.Parse(tc.args); err != nil {
			t.Fatal(err)
		}
		if got := hasServiceArg(fs.Args()); got != tc.want {
			t.Errorf("%q: service = %v, want %v", tc.args, got, tc.want)
		}
	}
}
