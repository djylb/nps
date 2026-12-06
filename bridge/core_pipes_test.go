package bridge

import "testing"

func TestPipeSummary(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{"tls"}, "tls"},
		{[]string{"quic", "tls", "tls"}, "tls×2 + quic"},
		{[]string{"ws", "tls", "quic"}, "quic + tls + ws"},
	} {
		if got := pipeSummary(tc.in); got != tc.want {
			t.Errorf("pipeSummary(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDropSummary(t *testing.T) {
	if got := dropSummary(map[string]uint64{}); got != "" {
		t.Fatalf("no drops: %q", got)
	}
	got := dropSummary(map[string]uint64{"expiry": 3, "queue_overflow": 12, "codel": 3})
	if want := "queue_overflow 12, codel 3, expiry 3"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
