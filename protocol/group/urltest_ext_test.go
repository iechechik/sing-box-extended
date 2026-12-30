//go:build with_urltest_ext

package group

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	N "github.com/sagernet/sing/common/network"
)

// 1. Select: гистерезис (tolerance).
func TestSelectHysteresis(t *testing.T) {
	logger := &testLogger{}
	srv := newTestServer(t)
	a := newFakeOutbound("a", srv)
	b := newFakeOutbound("b", srv)
	g := newTestGroup(t, logger, []adapter.Outbound{a, b}, srv.link(), 0, 50, nil)
	now := time.Now()
	storeHistory(g, "a", 100, now)
	storeHistory(g, "b", 60, now)
	g.selectedOutboundTCP.Store(a)

	got, exists := g.Select(N.NetworkTCP)
	if got != adapter.Outbound(a) || !exists {
		t.Fatalf("лидер A=100, B=60, tolerance 50: ожидался A(true), получено %v(%v)", got, exists)
	}
	// Равенство на границе A == best+tolerance -> остаётся A.
	storeHistory(g, "b", 50, now)
	got, _ = g.Select(N.NetworkTCP)
	if got != adapter.Outbound(a) {
		t.Fatalf("A=100, B=50, tolerance 50: ожидался A, получено %v", got)
	}
	// Заметно быстрее -> переключение на B.
	storeHistory(g, "b", 40, now)
	got, _ = g.Select(N.NetworkTCP)
	if got != adapter.Outbound(b) {
		t.Fatalf("A=100, B=40, tolerance 50: ожидался B, получено %v", got)
	}
}

// 2. Select: penalties.
func TestSelectPenalties(t *testing.T) {
	logger := &testLogger{}
	srv := newTestServer(t)
	a := newFakeOutbound("a", srv)
	b := newFakeOutbound("b", srv)
	g := newTestGroup(t, logger, []adapter.Outbound{a, b}, srv.link(), 0, 10, map[string]uint16{"b": 100})
	now := time.Now()
	storeHistory(g, "a", 50, now)
	storeHistory(g, "b", 30, now)

	got, _ := g.Select(N.NetworkTCP)
	if got != adapter.Outbound(a) {
		t.Fatalf("A=50, B=30+penalty100: ожидался A, получено %v", got)
	}
	if d := g.ext.effectiveDelay(a, 50); d != 50 {
		t.Fatalf("effectiveDelay(A)=%d, ожидалось 50", d)
	}
	if d := g.ext.effectiveDelay(b, 30); d != 130 {
		t.Fatalf("effectiveDelay(B,30)=%d, ожидалось 130", d)
	}
	// penalty на неизвестный тег не влияет: effectiveDelay других outbound'ов = delay.
	if d := g.ext.effectiveDelay(a, 10); d != 10 {
		t.Fatalf("penalty на посторонний тег повлиял: %d", d)
	}
	// delay+penalty ограничено 65535.
	if d := g.ext.effectiveDelay(b, 65530); d != 65535 {
		t.Fatalf("effectiveDelay(B,65530)=%d, ожидалось 65535", d)
	}
}

// 3. Select без истории: первый подходящий член с exists=false; нет подходящих -> nil,false.
func TestSelectNoHistory(t *testing.T) {
	logger := &testLogger{}
	srv := newTestServer(t)
	a := newFakeOutbound("a", srv)
	tcpOnly := newFakeOutboundNet("tcp-only", srv, []string{N.NetworkTCP})
	g := newTestGroup(t, logger, []adapter.Outbound{tcpOnly, a}, srv.link(), 0, 50, nil)

	got, exists := g.Select(N.NetworkTCP)
	if got != adapter.Outbound(tcpOnly) || exists {
		t.Fatalf("без истории: ожидался первый член (tcp-only, false), получено %v(%v)", got, exists)
	}
	got, exists = g.Select(N.NetworkUDP)
	if got != adapter.Outbound(a) || exists {
		t.Fatalf("UDP: ожидался первый udp-член (a, false), получено %v(%v)", got, exists)
	}
	// Нет подходящих членов -> nil,false.
	g2 := newTestGroup(t, logger, []adapter.Outbound{tcpOnly}, srv.link(), 0, 50, nil)
	got, exists = g2.Select(N.NetworkUDP)
	if got != nil || exists {
		t.Fatalf("UDP при только TCP-членах: ожидалось nil,false, получено %v(%v)", got, exists)
	}
}

// 4. performUpdateCheck: первый выбор без Notice; смена -> один Notice; обобщение TCP+UDP.
func TestPerformUpdateCheckNotice(t *testing.T) {
	logger := &testLogger{}
	srv := newTestServer(t)
	a := newFakeOutbound("a", srv)
	b := newFakeOutbound("b", srv)
	c := newFakeOutbound("c", srv)
	d := newFakeOutboundNet("d", srv, []string{N.NetworkTCP}) // только TCP
	g := newTestGroup(t, logger, []adapter.Outbound{a, b, c, d}, srv.link(), 0, 10, nil)
	now := time.Now()
	storeHistory(g, "a", 100, now)

	logger.ResetNotices()
	if !g.ext.performUpdateCheckWithReason("scheduled check") {
		t.Fatal("первый выбор лидера: ожидался true")
	}
	if n := logger.Notices(); len(n) != 0 {
		t.Fatalf("первый выбор лидера не должен логироваться: %v", n)
	}
	// B чуть быстрее, но в пределах tolerance (100 <= 95+10) -> смены нет, Notice нет
	storeHistory(g, "b", 95, now)
	g.ext.performUpdateCheckWithReason("scheduled check")
	if n := logger.Notices(); len(n) != 0 {
		t.Fatalf("в пределах tolerance смены быть не должно: %v", n)
	}
	// Смена TCP и UDP одним обобщённым сообщением.
	storeHistory(g, "b", 40, now)
	g.ext.performUpdateCheckWithReason("scheduled check")
	notices := logger.Notices()
	if len(notices) != 1 {
		t.Fatalf("ожидался ровно один Notice, получено %d: %v", len(notices), notices)
	}
	for _, want := range []string{"a (100ms) -> b (40ms)", "(scheduled check)", "alive 2/4", "dead: c, d"} {
		if !strings.Contains(notices[0], want) {
			t.Fatalf("Notice %q не содержит %q", notices[0], want)
		}
	}
	// Смена только TCP: d — tcp-only и быстрее лидера; UDP остаётся на B.
	logger.Notices()
	logger.ResetNotices()
	storeHistory(g, "d", 20, now)
	g.ext.performUpdateCheckWithReason("scheduled check")
	notices = logger.Notices()
	if len(notices) != 1 || !strings.Contains(notices[0], "tcp:b (40ms) -> d (20ms)") {
		t.Fatalf("ожидалась смена только TCP: %v", notices)
	}
}

// 5. Условие exists: если история стёрта у всех, лидер не меняется на «первого члена».
func TestSelectExistsKeepsLeader(t *testing.T) {
	logger := &testLogger{}
	srv := newTestServer(t)
	a := newFakeOutbound("a", srv)
	b := newFakeOutbound("b", srv)
	g := newTestGroup(t, logger, []adapter.Outbound{a, b}, srv.link(), 0, 50, nil)
	g.selectedOutboundTCP.Store(a)
	g.selectedOutboundUDP.Store(a)
	g.history.DeleteURLTestHistory("a")
	g.history.DeleteURLTestHistory("b")

	if changed := g.ext.performUpdateCheckWithReason("scheduled check"); changed {
		t.Fatal("лидер не должен меняться, когда истории нет ни у кого")
	}
	if g.selectedOutboundTCP.Load() != adapter.Outbound(a) {
		t.Fatal("лидер сменился на первого члена без истории")
	}
}

// 6. Страйки noteDialFailure: порог 3 за 15 c, окно, cooldown 30 c, сброс успехом.
func TestNoteDialFailureStrikes(t *testing.T) {
	logger := &testLogger{}
	srv := newTestServer(t)
	a := newFakeOutbound("a", srv)
	g := newTestGroup(t, logger, []adapter.Outbound{a}, srv.link(), 0, 50, nil)
	x := g.ext
	var probes atomic.Int32
	x.probe = func(adapter.Outbound, string) { probes.Add(1) }
	ctx := context.Background()
	dialErr := errors.New("dial failed")

	x.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	x.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	time.Sleep(20 * time.Millisecond)
	if probes.Load() != 0 {
		t.Fatalf("после 2 ошибок проба не должна запускаться: %d", probes.Load())
	}
	x.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	waitFor(t, "одиночная проба после 3 ошибок", func() bool { return probes.Load() == 1 })
	time.Sleep(20 * time.Millisecond)
	if probes.Load() != 1 {
		t.Fatalf("ожидалась ровно одна проба, получено %d", probes.Load())
	}

	// cooldown 30 c блокирует вторую пробу.
	for i := 0; i < 4; i++ {
		x.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	}
	time.Sleep(20 * time.Millisecond)
	if probes.Load() != 1 {
		t.Fatalf("cooldown не удержал пробу: %d", probes.Load())
	}
	// Снимаем cooldown (время двигаем в state, не sleep) -> следующая серия даёт пробу.
	x.dialAccess.Lock()
	st := x.dialFails["a"]
	st.lastProbe = time.Now().Add(-urlTestDialFailCooldown - time.Second)
	st.since = time.Now()
	st.count = 0
	x.dialAccess.Unlock()
	for i := 0; i < 3; i++ {
		x.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	}
	waitFor(t, "вторая проба после cooldown", func() bool { return probes.Load() == 2 })

	// Окно 15 c: после истечения окна счётчик с нуля.
	g2 := newTestGroup(t, logger, []adapter.Outbound{a}, srv.link(), 0, 50, nil)
	x2 := g2.ext
	var probes2 atomic.Int32
	x2.probe = func(adapter.Outbound, string) { probes2.Add(1) }
	x2.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	x2.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	x2.dialAccess.Lock()
	x2.dialFails["a"].since = time.Now().Add(-urlTestDialFailWindow - time.Second)
	x2.dialAccess.Unlock()
	x2.noteDialFailure(ctx, a, N.NetworkTCP, dialErr) // окно истекло -> count с нуля (1)
	time.Sleep(20 * time.Millisecond)
	if probes2.Load() != 0 {
		t.Fatalf("после истёкшего окна проба не должна запускаться: %d", probes2.Load())
	}
	x2.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	x2.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	waitFor(t, "проба после 3 ошибок в новом окне", func() bool { return probes2.Load() == 1 })

	// Успех сбрасывает счётчик.
	g3 := newTestGroup(t, logger, []adapter.Outbound{a}, srv.link(), 0, 50, nil)
	x3 := g3.ext
	var probes3 atomic.Int32
	x3.probe = func(adapter.Outbound, string) { probes3.Add(1) }
	x3.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	x3.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	x3.noteDialSuccess("a")
	x3.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	x3.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	time.Sleep(20 * time.Millisecond)
	if probes3.Load() != 0 {
		t.Fatalf("после success счётчик должен был сброситься: %d", probes3.Load())
	}
	x3.noteDialFailure(ctx, a, N.NetworkTCP, dialErr)
	waitFor(t, "проба после сброса+3 ошибок", func() bool { return probes3.Load() == 1 })
}

type fakeTimeoutError struct{}

func (fakeTimeoutError) Error() string   { return "i/o timeout" }
func (fakeTimeoutError) Timeout() bool   { return true }
func (fakeTimeoutError) Temporary() bool { return true }

// 7. Классификация ошибок дозвона: отмена вызывающего не считается; таймаут/EOF/refused/reset — считаются.
func TestNoteDialFailureClassification(t *testing.T) {
	logger := &testLogger{}
	srv := newTestServer(t)
	outs := []*fakeOutbound{newFakeOutbound("t1", srv), newFakeOutbound("t2", srv), newFakeOutbound("t3", srv), newFakeOutbound("t4", srv)}
	list := make([]adapter.Outbound, 0, len(outs))
	for _, o := range outs {
		list = append(list, o)
	}
	g := newTestGroup(t, logger, list, srv.link(), 0, 50, nil)
	x := g.ext
	x.probe = func(adapter.Outbound, string) {}
	dialErr := errors.New("dial failed")

	// Отмена вызывающего: ctx уже отменён -> не считается.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	x.noteDialFailure(canceledCtx, outs[0], N.NetworkTCP, dialErr)
	if st := x.dialFails["t1"]; st != nil {
		t.Fatalf("отмена вызывающего (ctx.Err()!=nil) не должна считаться: %+v", st)
	}
	// dialErr == context.Canceled -> не считается.
	x.noteDialFailure(context.Background(), outs[0], N.NetworkTCP, context.Canceled)
	if st := x.dialFails["t1"]; st != nil {
		t.Fatalf("context.Canceled не должна считаться: %+v", st)
	}
	// Таймаут самого дозвона при живом ctx -> считается.
	timeoutErr := &net.OpError{Op: "dial", Net: "tcp", Err: fakeTimeoutError{}}
	x.noteDialFailure(context.Background(), outs[0], N.NetworkTCP, timeoutErr)
	if st := x.dialFails["t1"]; st == nil || st.count != 1 {
		t.Fatalf("таймаут дозвона при живом ctx должен считаться: %+v", st)
	}
	// EOF -> считается.
	x.noteDialFailure(context.Background(), outs[1], N.NetworkTCP, os.ErrClosed)
	if st := x.dialFails["t2"]; st == nil || st.count != 1 {
		t.Fatalf("EOF/closed должен считаться: %+v", st)
	}
	// refused -> считается.
	x.noteDialFailure(context.Background(), outs[2], N.NetworkTCP, &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}})
	if st := x.dialFails["t3"]; st == nil || st.count != 1 {
		t.Fatalf("ECONNREFUSED должен считаться: %+v", st)
	}
	// reset -> считается.
	x.noteDialFailure(context.Background(), outs[3], N.NetworkTCP, &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNRESET}})
	if st := x.dialFails["t4"]; st == nil || st.count != 1 {
		t.Fatalf("ECONNRESET должен считаться: %+v", st)
	}
}

// 8. handleDialError: dead-path -> удаление истории + перепроверка (dial failure); иначе — страйк.
func TestHandleDialError(t *testing.T) {
	logger := &testLogger{}
	srv := newTestServer(t)
	a := newFakeOutbound("a", srv)
	b := newFakeOutbound("b", srv)
	g := newTestGroup(t, logger, []adapter.Outbound{a, b}, srv.link(), 0, 10, nil)
	x := g.ext
	x.probe = func(adapter.Outbound, string) {}
	now := time.Now()
	storeHistory(g, "a", 100, now)
	storeHistory(g, "a", 100, now)
	storeHistory(g, "b", 50, now)
	g.selectedOutboundTCP.Store(a)
	logger.ResetNotices()

	deadErr := &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.EHOSTDOWN}}
	if !x.handleDialError(context.Background(), a, N.NetworkTCP, deadErr) {
		t.Fatal("dead-path: handleDialError должен вернуть true")
	}
	if g.history.LoadURLTestHistory("a") != nil {
		t.Fatal("dead-path: история outbound'а должна быть удалена")
	}
	notices := logger.Notices()
	if len(notices) != 1 || !strings.Contains(notices[0], "(dial failure)") {
		t.Fatalf("ожидался Notice с причиной dial failure: %v", notices)
	}
	// EHOSTUNREACH — ошибка назначения, не dead-path: только страйк, история остаётся.
	storeHistory(g, "a", 100, time.Now())
	unreach := &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.EHOSTUNREACH}}
	if !x.handleDialError(context.Background(), a, N.NetworkTCP, unreach) {
		t.Fatal("EHOSTUNREACH: handleDialError должен вернуть true (обработано)")
	}
	if g.history.LoadURLTestHistory("a") == nil {
		t.Fatal("EHOSTUNREACH не должен удалять историю")
	}
	x.dialAccess.Lock()
	st := x.dialFails["a"]
	x.dialAccess.Unlock()
	if st == nil || st.count != 1 {
		t.Fatalf("EHOSTUNREACH должен дать страйк: %+v", st)
	}
	// ECONNREFUSED — тоже только страйк.
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	if !x.handleDialError(context.Background(), a, N.NetworkTCP, refused) {
		t.Fatal("ECONNREFUSED: handleDialError должен вернуть true")
	}
	x.dialAccess.Lock()
	st = x.dialFails["a"]
	x.dialAccess.Unlock()
	if st == nil || st.count != 2 {
		t.Fatalf("ECONNREFUSED должен добавить страйк: %+v", st)
	}
	// nil-приёмник.
	var nilExt *urlTestExt
	nilExt.noteDialSuccess("a")
	if nilExt.handleDialError(context.Background(), a, N.NetworkTCP, deadErr) {
		t.Fatal("nil-приёмник: handleDialError должен вернуть false")
	}
}
