//go:build !with_urltest_ext

package group

import (
	"context"
	"net"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	"github.com/sagernet/sing-box/log"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
)

// Сборка без тега with_urltest_ext: ext не создаётся, работает upstream-алгоритм.
// Заглушки нужны только для компиляции швов в urltest.go.

const urlTestExtEnabled = false

type urlTestExt struct{}

func newURLTestExt(g *URLTestGroup, penalties map[string]uint16) *urlTestExt {
	return nil
}

func (g *URLTestGroup) scheduledCheck(closeChan <-chan struct{}) {
	g.CheckOutbounds(g.ctx, false)
}

func urlTestOutboundsExt(ctx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger, outbounds []adapter.Outbound, link string, interval time.Duration, force bool) map[string]uint16 {
	result := urlTestOutbounds(ctx, outboundManager, history, logger, outbounds, link, interval, force)
	history.NotifyUpdated()
	return result
}

func (x *urlTestExt) Select(network string) (adapter.Outbound, bool) {
	return nil, false
}

func (x *urlTestExt) urlTest(ctx context.Context, force bool) (map[string]uint16, error) {
	return nil, nil
}

func (x *urlTestExt) performUpdateCheck() bool {
	return false
}

func (x *urlTestExt) dialContext(s *URLTest, ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	return nil, E.New("urltest ext is not built")
}

func (x *urlTestExt) listenPacket(s *URLTest, ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return nil, E.New("urltest ext is not built")
}
