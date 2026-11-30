package session

import (
	"context"
	"errors"
	"math"
	"net"
	"sync/atomic"
	"time"

	"github.com/djylb/compress"
	lsnappy "github.com/djylb/compress/snappy"
	lzstd "github.com/djylb/compress/zstd"
	"github.com/djylb/nps/internal/coreproto/wire"
)

// Compression of a stream (§7). The framing, windows, limits, pools and idle
// frame ends are the compress library's; this file maps the wire numbers to
// it and gives the stream its net.Conn.
const (
	// DefaultCompressMaxWindow is compress_max_window (§7.4).
	DefaultCompressMaxWindow = 8 << 20
	// DefaultCompressMaxRatio is compress_max_ratio (§7.4).
	DefaultCompressMaxRatio = 4096

	// compressFinishTimeout bounds writing the end of a compressed stream.
	// A session may be suspended for its resume timeout meanwhile, default
	// 30 s: the bound is for a peer that stopped reading, above that.
	compressFinishTimeout = 2 * time.Minute
)

// CompressLimits are the receive limits of §7.4.
type CompressLimits struct {
	MaxWindow uint64 // 0 is DefaultCompressMaxWindow
	MaxRatio  int64  // 0 is DefaultCompressMaxRatio, negative disables the check
}

func (l CompressLimits) normalized() CompressLimits {
	if l.MaxWindow == 0 {
		l.MaxWindow = DefaultCompressMaxWindow
	}
	if l.MaxRatio == 0 {
		l.MaxRatio = DefaultCompressMaxRatio
	}
	return l
}

func (l CompressLimits) streamLimits() compress.StreamLimits {
	return compress.StreamLimits{RecvWindow: int64(min(l.MaxWindow, math.MaxInt64)), MaxRatio: l.MaxRatio}
}

// compressNames are the configured names of the algorithms, by wire number.
// Wire number 1 was flate and stays reserved.
var compressNames = map[string]uint64{
	"zstd":   wire.CompressZstd,
	"snappy": wire.CompressSnappy,
}

// codecs is the compression state of the process, shared by all streams.
var codecs = newCodecs()

// compressAlgs is what Hello lists as decompressible (§7.2), in order of
// preference.
var compressAlgs = wireAlgs(codecs.Algs())

func newCodecs() *compress.Codecs {
	c, err := compress.NewCodecs(compress.Config{}, lzstd.Algorithm(), lsnappy.Algorithm())
	if err != nil {
		panic(err) // both engines are fixed
	}
	return c
}

func libAlg(id uint64) compress.Alg {
	switch id {
	case wire.CompressZstd:
		return compress.Zstd
	case wire.CompressSnappy:
		return compress.Snappy
	}
	return compress.None
}

func wireAlg(a compress.Alg) uint64 {
	switch a {
	case compress.Zstd:
		return wire.CompressZstd
	case compress.Snappy:
		return wire.CompressSnappy
	}
	return 0
}

func wireAlgs(as []compress.Alg) []uint64 {
	out := make([]uint64, 0, len(as))
	for _, a := range as {
		out = append(out, wireAlg(a))
	}
	return out
}

// libAlgs maps wire numbers to the library's, dropping the ones it lacks
// (flate among them).
func libAlgs(ids []uint64) []compress.Alg {
	out := make([]compress.Alg, 0, len(ids))
	for _, id := range ids {
		if a := libAlg(id); a != compress.None {
			out = append(out, a)
		}
	}
	return out
}

// localCompress reports whether this process can decompress alg.
func localCompress(alg uint64) bool { return codecs.Supported(libAlg(alg)) }

// The sweeper ends the idle zstd frames of the process. It runs while a zstd
// stream is open and exits once none is.
var sweeper struct {
	live    atomic.Int64 // open zstd streams
	running atomic.Bool
}

func startSweeper() {
	if !sweeper.running.CompareAndSwap(false, true) {
		return
	}
	go func() {
		t := time.NewTicker(codecs.SweepPeriod())
		defer t.Stop()
		for range t.C {
			codecs.Sweep(func(f func()) { go f() })
			if sweeper.live.Load() > 0 {
				continue
			}
			sweeper.running.Store(false)
			// A stream opened between the check and the store saw it running.
			if sweeper.live.Load() == 0 || !sweeper.running.CompareAndSwap(false, true) {
				return
			}
		}
	}()
}

// Cancel resets the stream: NPS_COMPRESS_ERROR for what the compressor found
// invalid, a plain cancel for anything else.
func (c *linkConn) Cancel(cause error) {
	if errors.Is(cause, compress.ErrCorrupt) {
		c.abort(wire.CodeCompressError)
		return
	}
	c.abort(uint64(streamCancelled))
}

// compressConn is a link carrying one compressed stream in each direction
// (§7.3). The link is only reached through the compressor, so that nothing
// writes around it.
type compressConn struct {
	compress.Stream
	c       *linkConn
	alg     uint64
	writing atomic.Int32 // Writes in progress
	zstd    bool
	closed  atomic.Bool
}

// newCompressConn wraps c; nothing is read before the first Read, so that a
// want_reply head before it stays plain (§7.3).
func newCompressConn(c *linkConn, alg uint64, limits CompressLimits) (*compressConn, error) {
	s, err := codecs.Wrap(c, libAlg(alg), nil, limits.normalized().streamLimits())
	if err != nil {
		return nil, err
	}
	cc := &compressConn{Stream: s, c: c, alg: alg, zstd: alg == wire.CompressZstd}
	if cc.zstd {
		sweeper.live.Add(1)
		startSweeper()
	}
	return cc, nil
}

func (c *compressConn) release() {
	if c.zstd && c.closed.CompareAndSwap(false, true) {
		sweeper.live.Add(-1)
	}
}

func (c *compressConn) Write(p []byte) (int, error) {
	c.writing.Add(1)
	defer c.writing.Add(-1)
	return c.Stream.Write(p)
}

// CloseWrite ends the compressed stream of this direction and sends FIN; the
// other direction goes on.
func (c *compressConn) CloseWrite() error {
	_ = c.c.SetWriteDeadline(time.Now().Add(compressFinishTimeout))
	return c.Stream.CloseWrite()
}

// Close ends both directions. A Write still in progress is stuck on a peer
// that does not read, and then the stream is reset rather than finished.
func (c *compressConn) Close() error {
	defer c.release()
	if c.writing.Load() > 0 {
		c.Cancel(context.Canceled)
		return nil
	}
	_ = c.c.SetWriteDeadline(time.Now().Add(compressFinishTimeout))
	err := c.Stream.Close()
	if err != nil {
		c.c.abort(uint64(streamCancelled))
	}
	return err
}

func (c *compressConn) LocalAddr() net.Addr                { return c.c.LocalAddr() }
func (c *compressConn) RemoteAddr() net.Addr               { return c.c.RemoteAddr() }
func (c *compressConn) SetDeadline(t time.Time) error      { return c.c.SetDeadline(t) }
func (c *compressConn) SetReadDeadline(t time.Time) error  { return c.c.SetReadDeadline(t) }
func (c *compressConn) SetWriteDeadline(t time.Time) error { return c.c.SetWriteDeadline(t) }
