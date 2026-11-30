package session

import (
	"context"
	"testing"

	"github.com/zmuxio/zmux-go"
)

func TestHTTPLabel(t *testing.T) {
	at := func(tls bool, major int) context.Context {
		return context.WithValue(context.Background(), httpKey{}, httpReq{tls: tls, major: major})
	}
	for _, c := range []struct {
		ctx  context.Context
		want string
		kind zmux.CarrierKind
	}{
		{at(false, 1), "ws", zmux.CarrierWebSocket},
		{at(true, 2), "wss h2", zmux.CarrierWebSocket},
		{at(true, 2), "https h2 streaming", zmux.CarrierStream},
		{at(false, 1), "http http/1.1 split", zmux.CarrierSplit},
		{at(true, 1), "https http/1.1 exchange", zmux.CarrierExchange},
		{at(true, 3), "https h3 streaming", zmux.CarrierHTTP3},
		{context.Background(), "http", zmux.CarrierStream},
		{at(true, 1), "quic", zmux.CarrierQUIC},
	} {
		if got := httpLabel(c.ctx, zmux.PipeIO{Carrier: c.kind}); got != c.want {
			t.Errorf("%v: %q, want %q", c.kind, got, c.want)
		}
	}
	for _, c := range []struct {
		ctx  context.Context
		want string
		kind zmux.CarrierKind
	}{
		{at(true, 2), "https", zmux.CarrierStream},
		{at(false, 1), "http", zmux.CarrierSplit},
		{at(true, 2), "wss", zmux.CarrierWebSocket},
		{at(true, 3), "h3", zmux.CarrierHTTP3},
		{context.Background(), "http", zmux.CarrierStream},
	} {
		if got := shortLabel(c.ctx, zmux.PipeIO{Carrier: c.kind}); got != c.want {
			t.Errorf("short %v: %q, want %q", c.kind, got, c.want)
		}
	}
}
