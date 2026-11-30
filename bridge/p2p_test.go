package bridge

import (
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/djylb/nps/lib/model"

	"github.com/djylb/holepunch"
	"github.com/djylb/holepunch/coord"
	"github.com/djylb/nps/bridge/legacy"
	"github.com/djylb/nps/lib/conn"
	"github.com/djylb/nps/lib/crypt"
	"github.com/djylb/nps/lib/file"
	"github.com/djylb/nps/lib/version"
)

// testCert is the certificate of the test bridges.
var testCert = sync.OnceValue(func() tls.Certificate {
	id, err := crypt.NewIdentity(tls.Certificate{})
	if err != nil {
		panic(err)
	}
	return id.Cert
})

// newTestP2PBridge returns a bridge with a P2P service on loopback.
func newTestP2PBridge(t *testing.T, db *file.DbUtils) *Bridge {
	t.Helper()
	b := NewTunnel(db, &sync.Map{}, Options{CoreEntry: stubEntry{}, DisconnectTime: 30, Cert: testCert()})
	err := b.StartP2P(P2PConfig{IP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.StopP2P)
	return b
}

// useTestDb returns an empty store in a temporary directory.
func useTestDb(t *testing.T) *file.DbUtils {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	return file.New(root)
}

// visitorRequest sends req on a WorkP2P stream served by b and returns the
// reply.
func visitorRequest(t *testing.T, b *Bridge, vs string, req legacy.P2PRequest) (legacy.P2PReply, error) {
	t.Helper()
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.handleP2PVisitor(conn.NewConn(server), 1, legacy.CapsOf(legacy.LatestIndex, vs), "node-1", "tcp")
	}()
	c := conn.NewConn(client)
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	var reply legacy.P2PReply
	err := legacy.WriteP2P(c, req)
	if err == nil {
		err = legacy.ReadP2P(c, &reply)
	}
	_ = client.Close()
	<-done
	return reply, err
}

// A disabled task grants nothing, and a P2P request needs a live grant.
func TestP2PVisitorRefusedForDisabledTask(t *testing.T) {
	db := useTestDb(t)
	b := newTestP2PBridge(t, db)
	task := &model.Tunnel{Id: 7, Mode: "secret", Password: "secret", Status: false, Client: &model.Client{Id: 2}}
	if err := db.NewTask(task); err != nil {
		t.Fatal(err)
	}
	granted, _ := attachTest(t, b, "secret", "node-1", nil)
	if granted.Code != legacy.P2PCodeRefused || !strings.Contains(granted.Message, "disabled") {
		t.Fatalf("attach = %+v, want a refusal for the disabled task", granted)
	}
	reply, err := visitorRequest(t, b, version.VERSION, legacy.P2PRequest{Grant: "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Code != legacy.P2PCodeRefused || !strings.Contains(reply.Message, "grant") {
		t.Fatalf("reply = %+v, want a refusal of the unknown grant", reply)
	}
	if svc := b.p2p.Load(); svc.succeeded.Load()+svc.failed.Load() != 0 {
		n := svc.succeeded.Load() + svc.failed.Load()
		t.Fatalf("%d sessions created for a disabled task", n)
	}
}

// A task that is not a secret task grants nothing; one whose target the
// server reaches itself gets no direct path: the visitor relays.
func TestP2PVisitorRefusedWithoutDirectAccess(t *testing.T) {
	db := useTestDb(t)
	b := newTestP2PBridge(t, db)
	tcp := &model.Tunnel{Id: 8, Mode: "tcp", Port: 1, Password: "tcp-task", Status: true, Client: &model.Client{Id: 2}, Target: &model.Target{TargetStr: "127.0.0.1:1"}}
	own := &model.Tunnel{Id: 9, Mode: "secret", Password: "own-client", Status: true, Client: &model.Client{Id: -1}, Target: &model.Target{TargetStr: "127.0.0.1:1"}}
	for _, task := range []*model.Tunnel{tcp, own} {
		if err := db.NewTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if granted, _ := attachTest(t, b, tcp.Password, "node-1", nil); granted.Code != legacy.P2PCodeRefused {
		t.Fatalf("tcp task: attach = %+v, want a refusal", granted)
	}
	granted, _ := attachTest(t, b, own.Password, "node-1", nil)
	if granted.Grant == "" || granted.Direct {
		t.Fatalf("own client: attach = %+v, want a relay-only grant", granted)
	}
	reply, err := visitorRequest(t, b, version.VERSION, legacy.P2PRequest{Grant: granted.Grant})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Code != legacy.P2PCodeRefused || !strings.Contains(reply.Message, "relay only") {
		t.Fatalf("reply = %+v, want a refusal", reply)
	}
	if svc := b.p2p.Load(); svc.succeeded.Load()+svc.failed.Load() != 0 {
		n := svc.succeeded.Load() + svc.failed.Load()
		t.Fatalf("%d sessions created", n)
	}
}

func TestP2PVisitorWithOldNpcIsClosed(t *testing.T) {
	db := file.New(t.TempDir())
	b := newTestP2PBridge(t, db)
	if _, err := visitorRequest(t, b, "0.34.10", legacy.P2PRequest{}); err == nil {
		t.Fatal("old npc got a reply")
	}
	if svc := b.p2p.Load(); svc.succeeded.Load()+svc.failed.Load() != 0 {
		n := svc.succeeded.Load() + svc.failed.Load()
		t.Fatalf("%d sessions created for an old npc", n)
	}
}

func TestP2PJoinClaim(t *testing.T) {
	db := file.New(t.TempDir())
	b := newTestP2PBridge(t, db)
	svc := b.p2p.Load()
	id, token, inv, drop, err := svc.invite(2)
	if err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	joined := p2pJoined{c: conn.NewConn(server), serverIP: "198.51.100.1"}
	for _, tc := range []struct {
		name     string
		id       string
		provider int
		token    string
		want     error
	}{
		{"unknown invitation", "other", 2, token, errP2PUnknownInvite},
		{"other client", id, 3, token, errP2PUnknownInvite},
		{"wrong token", id, 2, strings.Repeat("A", len(token)), errP2PBadToken},
		{"token prefix", id, 2, token[:len(token)-1], errP2PBadToken},
		{"empty token", id, 2, "", errP2PBadToken},
	} {
		if err := svc.claim(tc.id, tc.provider, tc.token, joined); !errors.Is(err, tc.want) {
			t.Fatalf("%s: claim = %v, want %v", tc.name, err, tc.want)
		}
	}
	if err := svc.claim(id, 2, token, joined); err != nil {
		t.Fatalf("claim = %v", err)
	}
	if err := svc.claim(id, 2, token, joined); !errors.Is(err, errP2PJoined) {
		t.Fatalf("second join = %v, want %v", err, errP2PJoined)
	}
	if got := <-inv.join; got.serverIP != "198.51.100.1" {
		t.Fatalf("handed over %+v", got)
	}

	// A join handed over to a visitor that gave up is closed with the
	// invitation.
	id2, token2, _, drop2, err := svc.invite(2)
	if err != nil {
		t.Fatal(err)
	}
	c2, s2 := net.Pipe()
	defer func() { _ = c2.Close() }()
	if err := svc.claim(id2, 2, token2, p2pJoined{c: conn.NewConn(s2)}); err != nil {
		t.Fatal(err)
	}
	drop2()
	_ = c2.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := c2.Read(make([]byte, 1)); err == nil {
		t.Fatal("abandoned join stream still open")
	}
	drop()
	if err := svc.claim(id, 2, token, joined); !errors.Is(err, errP2PUnknownInvite) {
		t.Fatalf("join after the invitation ended = %v", err)
	}
}

// A visitor that leaves while its provider is invited ends the wait at once,
// not at the join timeout.
func TestP2PWaitJoinSeesVisitorLeave(t *testing.T) {
	svc := newTestP2PBridge(t, file.New(t.TempDir())).p2p.Load()
	_, _, inv, drop, err := svc.invite(2)
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	visitor, peer := net.Pipe()
	pp, release, err := svc.open(t.Context(), coord.Peer{ID: holepunch.PeerID("client:1/a"), Signal: holepunch.StreamSignal(visitor)}, "client:2", false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_ = peer.Close()
	start := time.Now()
	if _, state := waitJoin(svc, pp, inv); state != joinPairEnded {
		t.Fatalf("wait = %v, want the pair ended", state)
	}
	if d := time.Since(start); d >= p2pJoinTimeout {
		t.Fatalf("the visitor's leave was seen after %v", d)
	}
	// the library names the outcome and the session for the log
	res, err := pp.Result()
	var he *holepunch.Error
	if !errors.As(err, &he) || he.Reason == "" || res.SessionID == "" {
		t.Fatalf("result after the leave: %+v, %v", res, err)
	}
}
