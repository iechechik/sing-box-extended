//go:build !with_urltest_ext

package group

import (
	"context"
	"sync"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	"github.com/sagernet/sing-box/log"
)

// Сборка без тега with_urltest_ext: ext не создаётся, работает upstream-алгоритм.
// Заглушки нужны только для компиляции швов в urltest.go; методы вызываются на
// nil-приёмнике (s.group.ext == nil), поэтому они ничего не делают.

const urlTestExtEnabled = false

var urltestExtOnce sync.Once

type urlTestExt struct{}

func newURLTestExt(g *URLTestGroup, penalties map[string]uint16) *urlTestExt {
	urltestExtOnce.Do(func() {
		g.logger.Info("urltest: upstream algorithm (built without with_urltest_ext)")
	})
	if len(penalties) > 0 {
		g.logger.Warn("penalties ignored: built without with_urltest_ext")
	}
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

func (x *urlTestExt) noteDialSuccess(tag string) {}

func (x *urlTestExt) handleDialError(ctx context.Context, outbound adapter.Outbound, network string, dialErr error) bool {
	return false
}
