//go:build with_urltest_ext

package group

import (
	"context"
	"maps"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/interrupt"
	"github.com/sagernet/sing-box/common/urltest"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/batch"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// Форк-логика URLTest вынесена в этот файл, чтобы urltest.go оставался близок
// к апстриму и мержился без конфликтов (швы — в urltest.go, см. FORK_CHANGES.md).

const urlTestExtEnabled = true

const (
	urlTestRetryDelay = 1500 * time.Millisecond
	// Разброс (jitter) момента запуска плановых проверок: разные группы не должны
	// идти залпом в одну и ту же секунду по тем же VPS.
	// Размер джиттера = 0.5 c на участника группы, но не больше 10 c.
	urlTestJitterPerMember = 500 * time.Millisecond
	urlTestCheckJitterMax  = 10 * time.Second
	// Если новый замер больше чем вдвое от прошлого значения — это, скорее всего,
	// всплеск (очередь/CPU): перемеряем один раз и берём минимум.
	urlTestSpikeFactor = 2
	// Серия ошибок дозвона по outbound'у (не dead-path): порог, окно и cooldown
	// одиночной пробы, прежде чем считать outbound мёртвым.
	urlTestDialFailThreshold = 3
	urlTestDialFailWindow    = 15 * time.Second
	urlTestDialFailCooldown  = 30 * time.Second
)

type urlTestExt struct {
	g         *URLTestGroup
	penalties map[string]uint16

	checkAccess sync.Mutex
	checkDone   chan struct{}

	dialAccess sync.Mutex
	dialFails  map[string]*urlTestDialFailure
}

type urlTestDialFailure struct {
	count     int
	since     time.Time
	lastProbe time.Time
}

func newURLTestExt(g *URLTestGroup, penalties map[string]uint16) *urlTestExt {
	if len(penalties) > 0 {
		known := make(map[string]bool, len(g.outbounds))
		for _, detour := range g.outbounds {
			known[detour.Tag()] = true
		}
		for tag := range penalties {
			if !known[tag] {
				g.logger.Warn("penalty configured for unknown outbound: ", tag)
			}
		}
	}
	return &urlTestExt{
		g:         g,
		penalties: penalties,
		dialFails: make(map[string]*urlTestDialFailure),
	}
}

func (g *URLTestGroup) scheduledCheck(closeChan <-chan struct{}) {
	g.ext.jitteredCheck(closeChan)
}

// checkJitter — максимум случайной задержки перед плановой проверкой:
// 0.5 c на участника группы, но не больше 10 c.
func (x *urlTestExt) checkJitter() time.Duration {
	jitter := time.Duration(len(x.g.outbounds)) * urlTestJitterPerMember
	if jitter > urlTestCheckJitterMax {
		jitter = urlTestCheckJitterMax
	}
	return jitter
}

// jitteredCheck — плановая (не UI) проверка с случайной задержкой 0..checkJitter.
func (x *urlTestExt) jitteredCheck(closeChan <-chan struct{}) {
	if jitter := x.checkJitter(); jitter > 0 {
		timer := time.NewTimer(time.Duration(rand.Int64N(int64(jitter))))
		select {
		case <-timer.C:
		case <-closeChan:
			timer.Stop()
			return
		}
	}
	x.g.CheckOutbounds(x.g.ctx, false)
}

// noteDialSuccess — успешный дозвон сбрасывает счётчик ошибок outbound'а.
func (x *urlTestExt) noteDialSuccess(tag string) {
	x.dialAccess.Lock()
	if _, loaded := x.dialFails[tag]; loaded {
		delete(x.dialFails, tag)
	}
	x.dialAccess.Unlock()
}

// noteDialFailure — учёт ошибки дозвона, не являющейся dead-path (timeout,
// refused, reset, EOF...): в такой ошибке может быть виноват и один конкретный
// адрес назначения. Не удаляем историю сразу, а после порога ошибок подряд за
// короткое окно (и не чаще cooldown'а) запускаем одиночную пробу outbound'а;
// только её провал считается смертью outbound'а.
func (x *urlTestExt) noteDialFailure(ctx context.Context, outbound adapter.Outbound, network string, dialErr error) {
	// Отмена/дедлайн самого вызывающего — не вина outbound'а; таймаут connect'а
	// outbound'а (и EOF) при живом ctx — настоящий отказ.
	if ctx.Err() != nil || E.IsCanceled(dialErr) {
		return
	}
	tag := outbound.Tag()
	now := time.Now()
	x.dialAccess.Lock()
	if x.dialFails == nil {
		x.dialFails = make(map[string]*urlTestDialFailure)
	}
	state := x.dialFails[tag]
	if state == nil || now.Sub(state.since) > urlTestDialFailWindow {
		state = &urlTestDialFailure{since: now}
		x.dialFails[tag] = state
	}
	state.count++
	if state.count < urlTestDialFailThreshold || (!state.lastProbe.IsZero() && now.Sub(state.lastProbe) < urlTestDialFailCooldown) {
		x.dialAccess.Unlock()
		return
	}
	state.count = 0
	state.since = now
	state.lastProbe = now
	x.dialAccess.Unlock()
	x.g.logger.Debug("outbound ", tag, " dial failures (", dialErr, "), probing")
	go x.probeDeadCandidate(outbound, RealTag(outbound, network))
}

// probeDeadCandidate — одиночная проба outbound'а после серии ошибок дозвона:
// успех сбрасывает счётчик, провал — outbound считается мёртвым (история
// удаляется, группа перепроверяется).
func (x *urlTestExt) probeDeadCandidate(outbound adapter.Outbound, historyTag string) {
	g := x.g
	probeCtx, cancel := context.WithTimeout(g.ctx, C.TCPTimeout)
	defer cancel()
	_, err := urltest.URLTest(probeCtx, g.link, outbound)
	if err == nil {
		x.noteDialSuccess(outbound.Tag())
		return
	}
	g.logger.Debug("outbound ", outbound.Tag(), " probe failed after dial failures: ", err)
	g.history.DeleteURLTestHistory(historyTag)
	if x.performUpdateCheckWithReason("dial failure") {
		g.history.NotifyUpdated()
	}
}

func (x *urlTestExt) dialContext(s *URLTest, ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	g := x.g
	g.Touch()
	var outbound adapter.Outbound
	switch N.NetworkName(network) {
	case N.NetworkTCP:
		outbound = g.selectedOutboundTCP.Load()
	case N.NetworkUDP:
		outbound = g.selectedOutboundUDP.Load()
	default:
		return nil, E.Extend(N.ErrUnknownNetwork, network)
	}
	if outbound == nil {
		outbound, _ = g.Select(network)
	}
	if outbound == nil {
		return nil, E.New("missing supported outbound")
	}
	conn, err := outbound.DialContext(ctx, network, destination)
	if err == nil {
		x.noteDialSuccess(outbound.Tag())
		return g.interruptGroup.NewConn(conn, interrupt.IsExternalConnectionFromContext(ctx), interrupt.IsProviderConnectionFromContext(ctx)), nil
	}
	s.logger.ErrorContext(ctx, err)
	if urltest.IsPathDeadDialError(err) {
		g.history.DeleteURLTestHistory(RealTag(outbound, N.NetworkName(network)))
		if x.performUpdateCheckWithReason("dial failure") {
			g.history.NotifyUpdated()
		}
	} else {
		x.noteDialFailure(ctx, outbound, N.NetworkName(network), err)
	}
	return nil, err
}

func (x *urlTestExt) listenPacket(s *URLTest, ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	g := x.g
	g.Touch()
	outbound := g.selectedOutboundUDP.Load()
	if outbound == nil {
		outbound, _ = g.Select(N.NetworkUDP)
	}
	if outbound == nil {
		return nil, E.New("missing supported outbound")
	}
	conn, err := outbound.ListenPacket(ctx, destination)
	if err == nil {
		x.noteDialSuccess(outbound.Tag())
		return g.interruptGroup.NewPacketConn(conn, interrupt.IsExternalConnectionFromContext(ctx), interrupt.IsProviderConnectionFromContext(ctx)), nil
	}
	s.logger.ErrorContext(ctx, err)
	if urltest.IsPathDeadDialError(err) {
		g.history.DeleteURLTestHistory(RealTag(outbound, N.NetworkUDP))
		if x.performUpdateCheckWithReason("dial failure") {
			g.history.NotifyUpdated()
		}
	} else {
		x.noteDialFailure(ctx, outbound, N.NetworkUDP, err)
	}
	return nil, err
}

func (x *urlTestExt) Select(network string) (adapter.Outbound, bool) {
	g := x.g
	var selectedOutbound adapter.Outbound
	switch network {
	case N.NetworkTCP:
		selectedOutbound = g.selectedOutboundTCP.Load()
	case N.NetworkUDP:
		selectedOutbound = g.selectedOutboundUDP.Load()
	}
	var (
		bestOutbound adapter.Outbound
		bestDelay    uint16
	)
	for _, detour := range g.outbounds {
		if !common.Contains(detour.Network(), network) {
			continue
		}
		history := g.history.LoadURLTestHistory(RealTag(detour, network))
		if history == nil {
			continue
		}
		effDelay := x.effectiveDelay(detour, history.Delay)
		if bestOutbound == nil || effDelay < bestDelay {
			bestOutbound = detour
			bestDelay = effDelay
		}
	}
	if bestOutbound == nil {
		for _, detour := range g.outbounds {
			if !common.Contains(detour.Network(), network) {
				continue
			}
			return detour, false
		}
		return nil, false
	}
	if selectedOutbound != nil {
		for _, detour := range g.outbounds {
			if detour != selectedOutbound {
				continue
			}
			if history := g.history.LoadURLTestHistory(RealTag(selectedOutbound, network)); history != nil {
				if uint32(x.effectiveDelay(selectedOutbound, history.Delay)) <= uint32(bestDelay)+uint32(g.tolerance) {
					return selectedOutbound, true
				}
			}
			break
		}
	}
	return bestOutbound, true
}

func (x *urlTestExt) urlTest(ctx context.Context, force bool) (map[string]uint16, error) {
	g := x.g
	x.checkAccess.Lock()
	if g.checking.Load() {
		wait := x.checkDone
		x.checkAccess.Unlock()
		// Проверка уже идёт (scheduled или чужой запрос): не отдаём пустую карту,
		// ждём её завершения и возвращаем актуальные замеры из истории.
		if wait != nil {
			select {
			case <-wait:
			case <-ctx.Done():
			}
		}
		return x.currentDelays(), nil
	}
	g.checking.Store(true)
	done := make(chan struct{})
	x.checkDone = done
	x.checkAccess.Unlock()
	defer func() {
		x.checkAccess.Lock()
		g.checking.Store(false)
		x.checkDone = nil
		close(done)
		x.checkAccess.Unlock()
	}()
	result := urlTestOutboundsWithProbe(ctx, g.ctx, g.outbound, g.history, g.logger, g.outbounds, g.link, g.interval, force)
	if ctx.Err() == nil {
		reason := "scheduled check"
		if force {
			reason = "forced check"
		}
		x.performUpdateCheckWithReason(reason)
	}
	g.history.NotifyUpdated()
	return result, nil
}

// currentDelays — текущие замеры группы из истории (для ответа, когда проверка уже идёт).
func (x *urlTestExt) currentDelays() map[string]uint16 {
	g := x.g
	result := make(map[string]uint16)
	for _, detour := range g.outbounds {
		history := g.history.LoadURLTestHistory(RealTag(detour, N.NetworkTCP))
		if history != nil {
			result[detour.Tag()] = history.Delay
		}
	}
	return result
}

type urlTestExtBatch struct {
	ctx      context.Context
	probeCtx context.Context
	outbound adapter.OutboundManager
	history  *urltest.HistoryStorage
	logger   log.Logger
	batch    *batch.Batch[any]
	checked  map[string]bool
	groups   []adapter.OutboundGroup
	access   sync.Mutex
	result   map[string]uint16
	failed   map[string]bool
	deleted  []string
}

// urlTestOutboundsExt — шовный вариант экспортируемого URLTestOutbounds.
// Селекторный путь: дедлайн запроса ограничивает только ответ (снимок), пробы
// дозавершаются в фоне под своим 15-секундным таймаутом.
func urlTestOutboundsExt(ctx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger, outbounds []adapter.Outbound, link string, interval time.Duration, force bool) map[string]uint16 {
	result := urlTestOutboundsWithProbe(ctx, context.WithoutCancel(ctx), outboundManager, history, logger, outbounds, link, interval, force)
	history.NotifyUpdated()
	return result
}

// urlTestOutboundsWithProbe: ctx — дедлайн ответа (может отмениться), probeCtx —
// время жизни группы/сервиса: пробы не рвутся при отмене запроса, но прекращаются
// при остановке группы или sing-box (для групп — g.ctx).
func urlTestOutboundsWithProbe(ctx context.Context, probeCtx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger, outbounds []adapter.Outbound, link string, interval time.Duration, force bool) map[string]uint16 {
	b, _ := batch.New(ctx, batch.WithConcurrencyNum[any](16))
	testBatch := &urlTestExtBatch{
		ctx:      ctx,
		probeCtx: probeCtx,
		outbound: outboundManager,
		history:  history,
		logger:   logger,
		batch:    b,
		checked:  make(map[string]bool),
		result:   make(map[string]uint16),
		failed:   make(map[string]bool),
	}
	testBatch.test(outbounds, link, interval, force)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		b.Wait()
		testBatch.access.Lock()
		deleted := append([]string(nil), testBatch.deleted...)
		testBatch.access.Unlock()
		if len(deleted) > 0 {
			history.UpdateURLTestHistory(nil, deleted)
		}
		testBatch.access.Lock()
		for _, outboundGroup := range testBatch.groups {
			groupHistory := history.LoadURLTestHistory(RealTag(outboundGroup, N.NetworkTCP))
			if groupHistory != nil {
				testBatch.result[outboundGroup.Tag()] = groupHistory.Delay
			}
		}
		testBatch.access.Unlock()
		history.NotifyUpdated()
	}()
	select {
	case <-finished:
	case <-ctx.Done():
	}
	// Снимок: то, что успело замереть к этому моменту (пробы продолжают идти в фоне
	// под своим таймаутом и допишут history, когда завершатся).
	testBatch.access.Lock()
	result := maps.Clone(testBatch.result)
	failed := maps.Clone(testBatch.failed)
	testBatch.access.Unlock()
	for _, outboundGroup := range testBatch.groups {
		if _, loaded := result[outboundGroup.Tag()]; loaded {
			continue
		}
		if groupHistory := history.LoadURLTestHistory(RealTag(outboundGroup, N.NetworkTCP)); groupHistory != nil {
			result[outboundGroup.Tag()] = groupHistory.Delay
		}
	}
	// Кто не успел к моменту снимка — подставляем последнее известное значение из
	// истории (UI покажет прошлый замер вместо пустого места; если истории нет — не
	// добавляем). Упавшие пробы (после retry) не маскируем: они пусть остаются пустыми.
	for _, detour := range outbounds {
		if _, isGroup := detour.(adapter.OutboundGroup); isGroup {
			continue
		}
		tag := detour.Tag()
		if failed[tag] {
			continue
		}
		if _, loaded := result[tag]; loaded {
			continue
		}
		if historyEntry := history.LoadURLTestHistory(tag); historyEntry != nil {
			result[tag] = historyEntry.Delay
		}
	}
	return result
}

func (b *urlTestExtBatch) test(outbounds []adapter.Outbound, link string, interval time.Duration, force bool) {
	for _, detour := range outbounds {
		tag := detour.Tag()
		if b.checked[tag] {
			continue
		}
		switch nested := detour.(type) {
		case *URLTest:
			// Вложенная urltest-группа: пробуем её листья в этом же batch
			// (b.checked дедуплицирует пересечения с внешними членами), значение
			// самой группы возьмётся из истории после проб.
			b.checked[tag] = true
			b.groups = append(b.groups, nested)
			b.test(nested.group.outbounds, nested.group.link, interval, force)
		case adapter.OutboundGroup:
			b.checked[tag] = true
			b.groups = append(b.groups, nested)
			b.test(common.FilterNotNil(common.Map(nested.All(), func(it string) adapter.Outbound {
				member, _ := b.outbound.Outbound(it)
				return member
			})), link, interval, force)
		default:
			history := b.history.LoadURLTestHistory(tag)
			// Плановая проверка: пропускаем только замер, сделанный меньше половины
			// интервала назад. С прежним порогом == interval тик и «свежесть» попадали
			// на одну границу (проба завершается на несколько секунд позже старта
			// раунда) и часть outbound'ов пропускалась через раунд (~10 мин).
			if !force && history != nil && time.Since(history.Time) < interval/2 {
				continue
			}
			b.checked[tag] = true
			b.batch.Go(tag, func() (any, error) {
				prev := b.history.LoadURLTestHistory(tag)
				delay, testErr := b.runProbe(link, detour)
				if testErr != nil && prev != nil && b.probeCtx.Err() == nil {
					// Одна повторная попытка, но только для тех, кто был жив (есть
					// история): одиночный сбой пробы (snell timeout и т.п.) не должен
					// сразу помечать outbound мёртвым, а для уже мёртвого (без истории)
					// второй 15-секундный заход бесполезен и только тянет раунд.
					b.logger.Debug("outbound ", tag, " probe error: ", testErr, ", retry")
					timer := time.NewTimer(urlTestRetryDelay)
					select {
					case <-timer.C:
					case <-b.probeCtx.Done():
						timer.Stop()
						return nil, nil
					}
					delay, testErr = b.runProbe(link, detour)
				}
				if testErr != nil {
					if b.probeCtx.Err() != nil {
						// отмена/дедлайн контекста проб — не вина outbound'а
						return nil, nil
					}
					b.logger.Debug("outbound ", tag, " unavailable: ", testErr)
					b.access.Lock()
					b.failed[tag] = true
					if !force {
						// Историю удаляем только в плановой проверке; ручной (UI) тест
						// состояние группы не меняет.
						b.deleted = append(b.deleted, tag)
					}
					b.access.Unlock()
					return nil, nil
				}
				// Перемер один раз, берём минимум: на холодном старте (истории нет —
				// одиночный всплеск не должен стать единственным замером на весь
				// интервал) и при выбросе > 2× прошлого значения.
				remeasure := false
				if prev == nil {
					remeasure = true
					b.logger.Debug("outbound ", tag, " first delay ", delay, "ms, re-measure")
				} else if prev.Delay > 0 && uint32(delay) > uint32(prev.Delay)*urlTestSpikeFactor {
					remeasure = true
					b.logger.Debug("outbound ", tag, " delay spike: ", delay, "ms (prev ", prev.Delay, "ms), re-measure")
				}
				if remeasure {
					if again, againErr := b.runProbe(link, detour); againErr == nil && again < delay {
						delay = again
					}
				}
				b.logger.Debug("outbound ", tag, " available: ", delay, "ms")
				// Успешный замер пишем в историю сразу, не дожидаясь конца батча
				// (медленные пробы не должны задерживать свежие результаты).
				b.history.UpdateURLTestHistory(map[string]*adapter.URLTestHistory{
					tag: {
						Time:  time.Now(),
						Delay: delay,
					},
				}, nil)
				b.history.NotifyUpdated()
				b.access.Lock()
				b.result[tag] = delay
				b.access.Unlock()
				return nil, nil
			})
		}
	}
}

// runProbe — одна попытка пробы outbound'а (таймаут C.TCPTimeout, контекст не рвётся
// при отмене запроса: пробы дозавершаются в фоне и обновляют history).
func (b *urlTestExtBatch) runProbe(link string, detour adapter.Outbound) (uint16, error) {
	testCtx, cancel := context.WithTimeout(b.probeCtx, C.TCPTimeout)
	defer cancel()
	testChan := make(chan urlTestResult, 1)
	go func() {
		delay, testErr := urltest.URLTest(testCtx, link, detour)
		testChan <- urlTestResult{delay, testErr}
	}()
	var testResult urlTestResult
	select {
	case testResult = <-testChan:
	case <-testCtx.Done():
		testResult.err = testCtx.Err()
	}
	return testResult.delay, testResult.err
}

func (x *urlTestExt) performUpdateCheck() bool {
	return x.performUpdateCheckWithReason("forced check")
}

func (x *urlTestExt) performUpdateCheckWithReason(reason string) bool {
	g := x.g
	g.updateAccess.Lock()
	defer g.updateAccess.Unlock()
	type change struct {
		network string
		prev    adapter.Outbound
		next    adapter.Outbound
	}
	var (
		updated  bool
		selected bool
		changes  []change
	)
	selectedOutboundTCP := g.selectedOutboundTCP.Load()
	if outbound, exists := g.Select(N.NetworkTCP); outbound != nil && (selectedOutboundTCP == nil || (exists && outbound != selectedOutboundTCP)) {
		if selectedOutboundTCP != nil {
			updated = true
			changes = append(changes, change{network: N.NetworkTCP, prev: selectedOutboundTCP, next: outbound})
		}
		g.selectedOutboundTCP.Store(outbound)
		selected = true
	}
	selectedOutboundUDP := g.selectedOutboundUDP.Load()
	if outbound, exists := g.Select(N.NetworkUDP); outbound != nil && (selectedOutboundUDP == nil || (exists && outbound != selectedOutboundUDP)) {
		if selectedOutboundUDP != nil {
			updated = true
			changes = append(changes, change{network: N.NetworkUDP, prev: selectedOutboundUDP, next: outbound})
		}
		g.selectedOutboundUDP.Store(outbound)
		selected = true
	}
	if updated {
		g.interruptGroup.Interrupt(g.interruptExternalConnections)
		var summary string
		switch {
		case len(changes) == 1:
			c := changes[0]
			summary = c.network + ":" + x.describeChange(c.prev, c.next, c.network)
		case changes[0].prev == changes[1].prev && changes[0].next == changes[1].next:
			c := changes[0]
			summary = x.describeChange(c.prev, c.next, c.network)
		case changes[0].prev == changes[1].prev:
			first, second := changes[0], changes[1]
			summary = x.describeOutbound(first.prev, first.network) + " -> " +
				first.network + ":" + x.describeOutbound(first.next, first.network) + ", " +
				second.network + ":" + x.describeOutbound(second.next, second.network)
		default:
			first, second := changes[0], changes[1]
			summary = first.network + ":" + x.describeChange(first.prev, first.next, first.network) + "; " +
				second.network + ":" + x.describeChange(second.prev, second.next, second.network)
		}
		g.logger.Notice(summary, " (", reason, "), ", x.describeAlive(changes[0].network))
	}
	return selected
}

func (x *urlTestExt) delayString(detour adapter.Outbound, network string) string {
	history := x.g.history.LoadURLTestHistory(RealTag(detour, network))
	if history == nil {
		return "-"
	}
	return strconv.FormatUint(uint64(history.Delay), 10) + "ms"
}

func (x *urlTestExt) describeOutbound(detour adapter.Outbound, network string) string {
	return detour.Tag() + " (" + x.delayString(detour, network) + ")"
}

func (x *urlTestExt) describeChange(prev, next adapter.Outbound, network string) string {
	return x.describeOutbound(prev, network) + " -> " + x.describeOutbound(next, network)
}

func (x *urlTestExt) describeAlive(network string) string {
	g := x.g
	var (
		aliveCount int
		deadTags   []string
	)
	for _, outbound := range g.outbounds {
		if g.history.LoadURLTestHistory(RealTag(outbound, network)) == nil {
			deadTags = append(deadTags, outbound.Tag())
		} else {
			aliveCount++
		}
	}
	summary := "alive " + strconv.Itoa(aliveCount) + "/" + strconv.Itoa(len(g.outbounds))
	if len(deadTags) > 0 {
		summary += ", dead: " + strings.Join(deadTags, ", ")
	}
	return summary
}

func (x *urlTestExt) effectiveDelay(detour adapter.Outbound, delay uint16) uint16 {
	if penalty, ok := x.penalties[detour.Tag()]; ok {
		total := uint32(delay) + uint32(penalty)
		if total > 65535 {
			return 65535
		}
		return uint16(total)
	}
	return delay
}
