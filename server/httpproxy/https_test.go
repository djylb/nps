package httpproxy

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/djylb/nps/lib/acl"
	"github.com/djylb/nps/lib/proxy"
)

func TestHttpsListenerPushAfterCloseDoesNotPanic(t *testing.T) {
	l := NewHttpsListener(nil)
	_ = l.Close()

	client, server := net.Pipe()
	defer func() { _ = client.Close() }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		l.push(tls.Server(server, &tls.Config{}))
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("push blocked on a closed listener")
	}

	_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := client.Read(make([]byte, 1)); err == nil {
		t.Fatal("pushed connection was not closed")
	}

	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Accept() error = %v, want net.ErrClosed", err)
	}
}

// startHTTPS serves e's server on a loopback HTTPS listener, answering
// requests for unknown hosts with the error page.
func startHTTPS(t *testing.T, e *certSelectEnv) string {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &trackingListener{Listener: inner}
	s := e.s.HttpsServer
	s.BaseServer = &proxy.BaseServer{Bridge: listlessBridge{}, ErrorContent: []byte("nps 404")}
	s.ErrorAlways = true
	s.tlsNextProtos = []string{"h2", "http/1.1"}
	s.httpsListener = l
	s.httpsServeListener = NewHttpsListener(l)
	s.httpsServer = s.newServer(0)
	served := make(chan struct{})
	started := make(chan struct{})
	go func() { defer close(served); _ = s.httpsServer.Serve(s.httpsServeListener) }()
	go func() { defer close(started); _ = s.Start() }()
	t.Cleanup(func() {
		_ = l.Close()
		_ = s.httpsServer.Close()
		<-served
		<-started
		l.conns.Wait()
	})
	return l.Addr().String()
}

// listlessBridge is a server bridge without global source lists; the tests
// that use it open no links to clients.
type listlessBridge struct{ proxy.NetBridge }

func (listlessBridge) IsServer() bool { return true }

func (listlessBridge) GlobalSource() *acl.Source { return nil }

// trackingListener counts the connections it accepted until they close, so
// a test can wait for every connection handler to finish.
type trackingListener struct {
	net.Listener
	conns sync.WaitGroup
}

func (listlessBridge) LinkCert() *tls.Certificate { return &tls.Certificate{} }

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.conns.Add(1)
	return &trackedConn{Conn: c, done: l.conns.Done}, nil
}

type trackedConn struct {
	net.Conn
	once sync.Once
	done func()
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.done)
	return err
}

func httpsGet(addr, sni string, cert testCert) (*http.Response, []byte, error) {
	pool := x509.NewCertPool()
	leaf, err := x509.ParseCertificate(cert.der)
	if err != nil {
		return nil, nil, err
	}
	pool.AddCert(leaf)
	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{ServerName: sni, RootCAs: pool},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequest(http.MethodGet, "https://"+addr+"/", nil)
	if err != nil {
		return nil, nil, err
	}
	req.Host = sni
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp, body, err
}

func TestHttpsNoEntryClosesEvenIfDefaultCertCovers(t *testing.T) {
	e := newCertSelectEnv(t)
	addr := startHTTPS(t, e)
	if _, _, err := httpsGet(addr, "default.test", e.deflt); err == nil {
		t.Fatal("handshake succeeded for a name without an entry")
	}
}

func TestHttpsNoEntryWithoutDefaultCertCloses(t *testing.T) {
	e := newCertSelectEnv(t)
	e.s.hasDefaultCert = false
	addr := startHTTPS(t, e)
	if _, _, err := httpsGet(addr, "default.test", e.deflt); err == nil {
		t.Fatal("handshake succeeded without an entry or a default certificate")
	}
}

// h2Statuses sends one request per authority over a single HTTP/2
// connection established for sni and returns their status codes.
func h2Statuses(t *testing.T, addr, sni string, cert testCert, authorities ...string) []int {
	t.Helper()
	pool := x509.NewCertPool()
	leaf, err := x509.ParseCertificate(cert.der)
	if err != nil {
		t.Fatal(err)
	}
	pool.AddCert(leaf)
	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{ServerName: sni, RootCAs: pool},
		ForceAttemptHTTP2: true,
	}
	defer tr.CloseIdleConnections()
	var codes []int
	for _, a := range authorities {
		req, err := http.NewRequest(http.MethodGet, "https://"+addr+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = a
		resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.ProtoMajor != 2 {
			t.Fatalf("%s: protocol %s, want HTTP/2", a, resp.Proto)
		}
		codes = append(codes, resp.StatusCode)
	}
	return codes
}

func TestHttp2CoalescedAuthorityMisdirected(t *testing.T) {
	e := newCertSelectEnv(t)
	wild := newTestCert(t, "*.example.com")
	narrow := newTestCert(t, "n.example.net")
	e.addHost(1, 1, "a.example.com", "/", &wild)
	e.addHost(2, 2, "c.other.test", "/", nil)
	e.addHost(3, 3, "n.example.net", "/", &narrow)
	addr := startHTTPS(t, e)
	// Covered names get past the check (unknown ones answer the 404 page);
	// names the certificate does not cover, sites of their own included,
	// are misdirected.
	got := h2Statuses(t, addr, "a.example.com", wild, "X.Example.Com:443", "x.example.com.", "c.other.test", "d.example.org")
	want := []int{404, 404, http.StatusMisdirectedRequest, http.StatusMisdirectedRequest}
	if !slices.Equal(got, want) {
		t.Fatalf("wildcard certificate: statuses %v, want %v", got, want)
	}
	got = h2Statuses(t, addr, "n.example.net", narrow, "x.example.com", "a.example.com")
	want = []int{http.StatusMisdirectedRequest, http.StatusMisdirectedRequest}
	if !slices.Equal(got, want) {
		t.Fatalf("narrow certificate: statuses %v, want %v", got, want)
	}
}
