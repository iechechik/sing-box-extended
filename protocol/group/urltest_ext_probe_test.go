//go:build with_urltest_ext

package group

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
)

// 9. Успешная проба пишется в result и в history сразу, не дожидаясь медленных.
func TestProbeSuccessResultAndHistory(t *testing.T) {
	logger := &testLogger{}
	srv := newTestServer(t)
	fast := newFakeOutbound("fast", srv)
	slow := newFakeOutbound("slow", srv)
	block := make(chan struct{})
	slow.block = block
	release := sync.OnceFunc(func() { close(block) })
	t.Cleanup(release)
	g := newTestGroup(t, logger, []adapter.Outbound{fast, slow}, srv.link(), 5*time.Minute, 50, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	result := urlTestOutboundsWithProbe(ctx, context.Background(), nil, g.history, logger, g.outbounds, g.link, g.interval, true)
	if _, ok := result["fast"]; !ok {
		t.Fatalf("fast должен быть в result: %v", result)
	}
	if g.history.LoadURLTestHistory("fast") == nil {
		t.Fatal("fast должен быть записан в history сразу, до конца батча")
	}
	if _, ok := result["slow"]; ok {
		t.Fatalf("slow не должен успеть к снимку: %v", result)
	}
	release()
	waitFor(t, "slow дописывает замер в history после завершения", func() bool {
		return g.history.LoadURLTestHistory("slow") != nil
	})
}

// 10. Retry только для outbound'ов с историей.
func TestRetryOnlyWithHistory(t *testing.T) {
	shortenRetry(t)
	logger := &testLogger{}
	srv := newTestServer(t)

	withHist := newFakeOutbound("with", srv)
	withHist.failFirst = 1
	g := newTestGroup(t, logger, []adapter.Outbound{withHist}, srv.link(), 5*time.Minute, 50, nil)
	storeHistory(g, "with", 50, time.Now())
	result := urlTestOutboundsWithProbe(context.Background(), context.Background(), nil, g.history, logger, g.outbounds, g.link, g.interval, true)
	if n := withHist.attempts.Load(); n != 2 {
		t.Fatalf("с историей: ожидалось 2 попытки (retry), получено %d", n)
	}
	if _, ok := result["with"]; !ok {
		t.Fatalf("после успешного retry outbound должен быть жив: %v", result)
	}

	noHist := newFakeOutbound("nohist", srv)
	noHist.failFirst = 1
	g2 := newTestGroup(t, logger, []adapter.Outbound{noHist}, srv.link(), 5*time.Minute, 50, nil)
	result2 := urlTestOutboundsWithProbe(context.Background(), context.Background(), nil, g2.history, logger, g2.outbounds, g2.link, g2.interval, true)
	if n := noHist.attempts.Load(); n != 1 {
		t.Fatalf("без истории: retry не делается, ожидалась 1 попытка, получено %d", n)
	}
	if _, ok := result2["nohist"]; ok {
		t.Fatalf("упавший outbound не должен попасть в результат: %v", result2)
	}
}

// 11. Перемер выбросов: prev=20ms, замер ~80ms (>2x) -> второй замер; холодный старт тоже перемеряется.
func TestSpikeRemeasure(t *testing.T) {
	shortenRetry(t)
	logger := &testLogger{}
	srv := newTestServer(t)

	o := newFakeOutbound("o", srv)
	o.dialDelay = 80 * time.Millisecond
	g := newTestGroup(t, logger, []adapter.Outbound{o}, srv.link(), 5*time.Minute, 50, nil)
	storeHistory(g, "o", 20, time.Now().Add(-time.Hour))
	urlTestOutboundsWithProbe(context.Background(), context.Background(), nil, g.history, logger, g.outbounds, g.link, g.interval, true)
	if n := o.attempts.Load(); n != 2 {
		t.Fatalf("spike-перемер: ожидалось 2 попытки, получено %d", n)
	}
	if h := g.history.LoadURLTestHistory("o"); h == nil || h.Delay < 80 {
		t.Fatalf("в историю должен записаться минимум двух замеров (>=80ms), получено %+v", h)
	}

	cold := newFakeOutbound("cold", srv)
	cold.dialDelay = 5 * time.Millisecond
	g2 := newTestGroup(t, logger, []adapter.Outbound{cold}, srv.link(), 5*time.Minute, 50, nil)
	urlTestOutboundsWithProbe(context.Background(), context.Background(), nil, g2.history, logger, g2.outbounds, g2.link, g2.interval, true)
	if n := cold.attempts.Load(); n != 2 {
		t.Fatalf("холодный старт (prev=nil): ожидалось 2 попытки, получено %d", n)
	}
}

// 12. force=true — история упавшего не удаляется; force=false — удаляется в конце батча.
func TestForceKeepsHistoryOfFailedOutbound(t *testing.T) {
	shortenRetry(t)
	logger := &testLogger{}
	srv := newTestServer(t)
	bad := newFakeOutbound("bad", srv)
	bad.alwaysFail = true
	g := newTestGroup(t, logger, []adapter.Outbound{bad}, srv.link(), 5*time.Minute, 50, nil)

	storeHistory(g, "bad", 50, time.Now().Add(-time.Hour))
	urlTestOutboundsWithProbe(context.Background(), context.Background(), nil, g.history, logger, g.outbounds, g.link, g.interval, true)
	if g.history.LoadURLTestHistory("bad") == nil {
		t.Fatal("force=true: история упавшего outbound'а не должна удаляться")
	}

	storeHistory(g, "bad", 50, time.Now().Add(-time.Hour))
	urlTestOutboundsWithProbe(context.Background(), context.Background(), nil, g.history, logger, g.outbounds, g.link, g.interval, false)
	if g.history.LoadURLTestHistory("bad") != nil {
		t.Fatal("force=false: история упавшего outbound'а должна быть удалена")
	}
}

// 13. Свежесть: плановая проверка пропускает замер младше interval/2 и пробует старше.
func TestScheduledFreshness(t *testing.T) {
	shortenRetry(t)
	logger := &testLogger{}
	srv := newTestServer(t)
	o := newFakeOutbound("o", srv)
	g := newTestGroup(t, logger, []adapter.Outbound{o}, srv.link(), 10*time.Second, 50, nil)

	storeHistory(g, "o", 42, time.Now()) // свежий (< 5s)
	result := urlTestOutboundsWithProbe(context.Background(), context.Background(), nil, g.history, logger, g.outbounds, g.link, g.interval, false)
	if n := o.attempts.Load(); n != 0 {
		t.Fatalf("свежий замер (< interval/2) должен пропускаться: попыток %d", n)
	}
	if d, ok := result["o"]; !ok || d != 42 {
		t.Fatalf("пропущенный свежий outbound должен получить значение из истории: %v", result)
	}

	storeHistory(g, "o", 42, time.Now().Add(-6*time.Second)) // старше interval/2
	o.attempts.Store(0)
	urlTestOutboundsWithProbe(context.Background(), context.Background(), nil, g.history, logger, g.outbounds, g.link, g.interval, false)
	if n := o.attempts.Load(); n != 1 {
		t.Fatalf("замер старше interval/2 должен перепроверяться: попыток %d", n)
	}
}

// 14. Регрессия: дедлайн запроса не отменяет пробы (WithoutCancel); медленный outbound дописывает замер.
func TestURLTestOutboundsDeadlineDoesNotCancelProbes(t *testing.T) {
	shortenRetry(t)
	logger := &testLogger{}
	srv := newTestServer(t)
	fast := newFakeOutbound("fast", srv)
	slow := newFakeOutbound("slow", srv)
	slow.dialDelay = 400 * time.Millisecond
	g := newTestGroup(t, logger, []adapter.Outbound{fast, slow}, srv.link(), 5*time.Minute, 50, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	result := URLTestOutbounds(ctx, nil, g.history, logger, g.outbounds, g.link, g.interval, true)
	if _, ok := result["fast"]; !ok {
		t.Fatalf("fast должен быть в снимке ответа: %v", result)
	}
	waitFor(t, "медленный outbound дописывает замер в history после дедлайна", func() bool {
		return g.history.LoadURLTestHistory("slow") != nil
	})
}

// 15. Регрессия: отмена probeCtx — не отказ outbound'а (failed/история не трогаются).
func TestProbeCtxCancelIsNotFailure(t *testing.T) {
	logger := &testLogger{}
	srv := newTestServer(t)
	blocked := newFakeOutbound("blocked", srv)
	block := make(chan struct{})
	blocked.block = block
	release := sync.OnceFunc(func() { close(block) })
	t.Cleanup(release)
	g := newTestGroup(t, logger, []adapter.Outbound{blocked}, srv.link(), 10*time.Second, 50, nil)
	storeHistory(g, "blocked", 77, time.Now().Add(-time.Hour))

	probeCtx, cancelProbe := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		urlTestOutboundsWithProbe(context.Background(), probeCtx, nil, g.history, logger, g.outbounds, g.link, g.interval, false)
	}()
	time.Sleep(30 * time.Millisecond)
	cancelProbe()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("проверка не завершилась после отмены probeCtx")
	}
	if g.history.LoadURLTestHistory("blocked") == nil {
		t.Fatal("отмена probeCtx не должна удалять историю outbound'а")
	}
}

// 16. Stale-fill: не успевший к дедлайну получает прошлый замер; упавший — не маскируется.
func TestStaleFillOnDeadline(t *testing.T) {
	shortenRetry(t)
	logger := &testLogger{}
	srv := newTestServer(t)
	fast := newFakeOutbound("fast", srv)
	slow := newFakeOutbound("slow", srv)
	block := make(chan struct{})
	slow.block = block
	release := sync.OnceFunc(func() { close(block) })
	t.Cleanup(release)
	bad := newFakeOutbound("bad", srv)
	bad.alwaysFail = true
	g := newTestGroup(t, logger, []adapter.Outbound{fast, slow, bad}, srv.link(), 10*time.Second, 50, nil)
	storeHistory(g, "slow", 123, time.Now().Add(-time.Hour))
	storeHistory(g, "bad", 77, time.Now().Add(-time.Hour))

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	result := URLTestOutbounds(ctx, nil, g.history, logger, g.outbounds, g.link, g.interval, true)
	if _, ok := result["fast"]; !ok {
		t.Fatalf("fast должен быть в снимке: %v", result)
	}
	if d, ok := result["slow"]; !ok || d != 123 {
		t.Fatalf("stale-fill: slow должен получить прошлый замер 123: %v", result)
	}
	if _, ok := result["bad"]; ok {
		t.Fatalf("упавший outbound не должен маскироваться прошлым замером: %v", result)
	}
	release()
	waitFor(t, "медленный outbound дописывает новый замер", func() bool {
		h := g.history.LoadURLTestHistory("slow")
		return h != nil && h.Delay != 123
	})
}

// 17. Второй вызов urlTest во время идущей проверки ждёт и отдаёт currentDelays.
func TestURLTestWaitsOngoingCheck(t *testing.T) {
	shortenRetry(t)
	logger := &testLogger{}
	srv := newTestServer(t)
	slow := newFakeOutbound("slow", srv)
	slow.dialDelay = 200 * time.Millisecond
	g := newTestGroup(t, logger, []adapter.Outbound{slow}, srv.link(), 5*time.Minute, 50, nil)

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_, _ = g.urlTest(context.Background(), true)
	}()
	waitFor(t, "первая проверка началась", func() bool { return g.checking.Load() })

	second, err := g.urlTest(context.Background(), false)
	if err != nil {
		t.Fatalf("второй urlTest: %v", err)
	}
	if len(second) == 0 || second["slow"] == 0 {
		t.Fatalf("второй вызов должен вернуть замеры идущей проверки (currentDelays), получено %v", second)
	}
	<-firstDone
}
