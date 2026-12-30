//go:build !with_urltest_ext

package group

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/urltest"
	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
)

type stubOutbound struct {
	outbound.Adapter
}

func (s *stubOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	return nil, errors.New("not used")
}

func (s *stubOutbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return nil, errors.New("not used")
}

// Сборка без with_urltest_ext: ext == nil, работает upstream-алгоритм, швы не паникуют.
func TestStubGroupUpstreamSelect(t *testing.T) {
	history := urltest.NewHistoryStorage()
	ctx := service.ContextWithPtr(context.Background(), history)
	a := &stubOutbound{Adapter: outbound.NewAdapter("fake", "a", []string{N.NetworkTCP, N.NetworkUDP}, nil)}
	b := &stubOutbound{Adapter: outbound.NewAdapter("fake", "b", []string{N.NetworkTCP, N.NetworkUDP}, nil)}
	g, err := NewURLTestGroup(ctx, nil, log.NewNOPFactory().Logger(), []adapter.Outbound{a, b}, "http://127.0.0.1:1/", 5*time.Minute, 50, time.Hour, false)
	if err != nil {
		t.Fatalf("NewURLTestGroup: %v", err)
	}
	if newURLTestExt(g, map[string]uint16{"ghost": 1}) != nil {
		t.Fatal("без with_urltest_ext newURLTestExt должен возвращать nil")
	}
	if g.ext != nil {
		t.Fatal("без with_urltest_ext g.ext должен быть nil")
	}
	now := time.Now()
	history.StoreURLTestHistory("a", &adapter.URLTestHistory{Time: now, Delay: 100})
	history.StoreURLTestHistory("b", &adapter.URLTestHistory{Time: now, Delay: 60})
	g.selectedOutboundTCP.Store(a)
	// tolerance 50: 100 <= 60+50 -> остаётся a.
	got, exists := g.Select(N.NetworkTCP)
	if got != adapter.Outbound(a) || !exists {
		t.Fatalf("upstream Select: ожидался a(true), получено %v(%v)", got, exists)
	}
	// b заметно быстрее -> b.
	history.StoreURLTestHistory("b", &adapter.URLTestHistory{Time: now, Delay: 40})
	got, _ = g.Select(N.NetworkTCP)
	if got != adapter.Outbound(b) {
		t.Fatalf("upstream Select: ожидался b, получено %v", got)
	}
	// Швы на nil-ext не паникуют.
	g.ext.noteDialSuccess("a")
	if g.ext.handleDialError(ctx, a, N.NetworkTCP, errors.New("x")) {
		t.Fatal("nil-ext: handleDialError должен вернуть false")
	}
}
