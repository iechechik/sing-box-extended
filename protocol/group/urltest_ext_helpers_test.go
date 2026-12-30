//go:build with_urltest_ext

package group

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/urltest"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
)

// testLogger — минимальный логгер (log.Logger + log.ContextLogger), копит сообщения по уровням.
type testLogger struct {
	mu      sync.Mutex
	notices []string
	infos   []string
	warns   []string
	debugs  []string
}

func (l *testLogger) add(dst *[]string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*dst = append(*dst, fmt.Sprint(args...))
}

func (l *testLogger) Trace(args ...any)  {}
func (l *testLogger) Debug(args ...any)  { l.add(&l.debugs, args...) }
func (l *testLogger) Info(args ...any)   { l.add(&l.infos, args...) }
func (l *testLogger) Notice(args ...any) { l.add(&l.notices, args...) }
func (l *testLogger) Warn(args ...any)   { l.add(&l.warns, args...) }
func (l *testLogger) Error(args ...any)  {}
func (l *testLogger) Fatal(args ...any)  { panic(fmt.Sprint(args...)) }
func (l *testLogger) Panic(args ...any)  { panic(fmt.Sprint(args...)) }

func (l *testLogger) TraceContext(ctx context.Context, args ...any)  {}
func (l *testLogger) DebugContext(ctx context.Context, args ...any)  {}
func (l *testLogger) InfoContext(ctx context.Context, args ...any)   {}
func (l *testLogger) NoticeContext(ctx context.Context, args ...any) {}
func (l *testLogger) WarnContext(ctx context.Context, args ...any)   {}
func (l *testLogger) ErrorContext(ctx context.Context, args ...any)  {}
func (l *testLogger) FatalContext(ctx context.Context, args ...any)  { panic(fmt.Sprint(args...)) }
func (l *testLogger) PanicContext(ctx context.Context, args ...any)  { panic(fmt.Sprint(args...)) }

func (l *testLogger) Notices() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.notices...)
}

func (l *testLogger) ResetNotices() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.notices = nil
}

var (
	_ log.Logger        = (*testLogger)(nil)
	_ log.ContextLogger = (*testLogger)(nil)
)

// testServer — локальный HTTP-сервер для проб: отвечает 204, может спать delay мс.
type testServer struct {
	*httptest.Server
	delay    atomic.Int64
	requests atomic.Int32
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	s := &testServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		if d := s.delay.Load(); d > 0 {
			time.Sleep(time.Duration(d) * time.Millisecond)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(s.Server.Close)
	return s
}

// addr — host:port сервера (куда дозвоняется фейковый outbound).
func (s *testServer) addr() string {
	return strings.TrimPrefix(s.Server.URL, "http://")
}

// link — URL для проб.
func (s *testServer) link() string {
	return s.Server.URL + "/"
}

// fakeOutbound — фейковый outbound: дозвоняется до testServer, задержку/ошибки можно задавать.
type fakeOutbound struct {
	outbound.Adapter
	serverAddr string
	dialDelay  time.Duration // задержка перед возвратом соединения (управляемая латентность)
	failFirst  int32         // первые N попыток завершаются ошибкой
	alwaysFail bool
	err        error
	block      chan struct{} // если не nil — дозвон ждёт закрытия канала или отмены ctx
	attempts   atomic.Int32
}

func newFakeOutbound(tag string, srv *testServer) *fakeOutbound {
	return newFakeOutboundNet(tag, srv, []string{N.NetworkTCP, N.NetworkUDP})
}

func newFakeOutboundNet(tag string, srv *testServer, networks []string) *fakeOutbound {
	return &fakeOutbound{
		Adapter:    outbound.NewAdapter("fake", tag, networks, nil),
		serverAddr: srv.addr(),
	}
}

func (f *fakeOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	n := f.attempts.Add(1)
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.dialDelay > 0 {
		timer := time.NewTimer(f.dialDelay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
	if f.alwaysFail || n <= f.failFirst {
		if f.err != nil {
			return nil, f.err
		}
		return nil, errors.New("fake dial failure")
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", f.serverAddr)
}

func (f *fakeOutbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return nil, errors.New("fake listen packet failure")
}

// newTestGroup — группа с ext, без pause/PostStart (их нет в тестах).
func newTestGroup(t *testing.T, logger log.Logger, outbounds []adapter.Outbound, link string, interval time.Duration, tolerance uint16, penalties map[string]uint16) *URLTestGroup {
	t.Helper()
	if interval == 0 {
		interval = 5 * time.Minute
	}
	history := urltest.NewHistoryStorage()
	ctx := service.ContextWithPtr(context.Background(), history)
	if tolerance == 0 {
		tolerance = 50
	}
	g, err := NewURLTestGroup(ctx, nil, logger, outbounds, link, interval, tolerance, 24*time.Hour, false)
	if err != nil {
		t.Fatalf("NewURLTestGroup: %v", err)
	}
	g.ext = newURLTestExt(g, penalties)
	return g
}

func storeHistory(g *URLTestGroup, tag string, delay uint16, when time.Time) {
	g.history.StoreURLTestHistory(tag, &adapter.URLTestHistory{Time: when, Delay: delay})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

// shortenRetry укорачивает паузу перед retry пробы на время теста.
func shortenRetry(t *testing.T) {
	t.Helper()
	old := urlTestRetryDelay
	urlTestRetryDelay = 5 * time.Millisecond
	t.Cleanup(func() { urlTestRetryDelay = old })
}

var _ = C.TCPTimeout
