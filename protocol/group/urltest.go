package group

import (
	"context"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/interrupt"
	"github.com/sagernet/sing-box/common/urltest"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/batch"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/x/list"
	"github.com/sagernet/sing/service"
	"github.com/sagernet/sing/service/pause"
)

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

func RegisterURLTest(registry *outbound.Registry) {
	outbound.Register[option.URLTestOutboundOptions](registry, C.TypeURLTest, NewURLTest)
}

var (
	_ adapter.OutboundGroup           = (*URLTest)(nil)
	_ adapter.InterfaceUpdateListener = (*URLTest)(nil)
	_ adapter.Referrer                = (*URLTest)(nil)
)

type URLTest struct {
	outbound.Adapter
	ctx                          context.Context
	outbound                     adapter.OutboundManager
	logger                       log.ContextLogger
	tags                         []string
	link                         string
	interval                     time.Duration
	tolerance                    uint16
	idleTimeout                  time.Duration
	group                        *URLTestGroup
	checkAccess                  sync.Mutex
	interruptExternalConnections bool
	penalties                    map[string]uint16

	provider       adapter.ProviderManager
	providers      map[string]adapter.Provider
	outboundsCache map[string][]adapter.Outbound
	cancel         context.CancelFunc

	providerTags    []string
	exclude         *regexp.Regexp
	include         *regexp.Regexp
	useAllProviders bool
}

func NewURLTest(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.URLTestOutboundOptions) (adapter.Outbound, error) {
	outbound := &URLTest{
		Adapter:                      outbound.NewAdapter(C.TypeURLTest, tag, []string{N.NetworkTCP, N.NetworkUDP}, options.Outbounds),
		ctx:                          ctx,
		outbound:                     service.FromContext[adapter.OutboundManager](ctx),
		logger:                       logger,
		tags:                         options.Outbounds,
		link:                         options.URL,
		interval:                     time.Duration(options.Interval),
		tolerance:                    options.Tolerance,
		idleTimeout:                  time.Duration(options.IdleTimeout),
		interruptExternalConnections: options.InterruptExistConnections,
		penalties:                    options.Penalties,

		provider:       service.FromContext[adapter.ProviderManager](ctx),
		providers:      make(map[string]adapter.Provider),
		outboundsCache: make(map[string][]adapter.Outbound),

		providerTags:    options.Providers,
		exclude:         (*regexp.Regexp)(options.Exclude),
		include:         (*regexp.Regexp)(options.Include),
		useAllProviders: options.UseAllProviders,
	}
	tagSet := make(map[string]struct{}, len(outbound.tags))
	for _, tag := range outbound.tags {
		_, loaded := tagSet[tag]
		if loaded {
			return nil, E.New("duplicate tag: ", tag)
		}
		tagSet[tag] = struct{}{}
	}
	return outbound, nil
}

func (s *URLTest) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	switch stage {
	case adapter.StartStateStart:
		if s.useAllProviders {
			var providerTags []string
			for _, provider := range s.provider.Providers() {
				providerTags = append(providerTags, provider.Tag())
				s.providers[provider.Tag()] = provider
				provider.RegisterCallback(s.onProviderUpdated)
			}
			s.providerTags = providerTags
		} else {
			for i, tag := range s.providerTags {
				provider, loaded := s.provider.Get(tag)
				if !loaded {
					return E.New("outbound provider ", i, " not found: ", tag)
				}
				s.providers[tag] = provider
				provider.RegisterCallback(s.onProviderUpdated)
			}
		}
		if len(s.tags)+len(s.providerTags) == 0 {
			return E.New("missing outbound and provider tags")
		}
		outbounds := make([]adapter.Outbound, 0, len(s.tags))
		for i, tag := range s.tags {
			detour, loaded := s.outbound.Outbound(tag)
			if !loaded {
				return E.New("outbound ", i, " not found: ", tag)
			}
			outbounds = append(outbounds, detour)
		}
		if len(s.tags) == 0 {
			detour, _ := s.outbound.Outbound("Compatible")
			s.tags = append(s.tags, detour.Tag())
			outbounds = append(outbounds, detour)
		}

		// --- БЛОК ПРОВЕРКИ ПЕНАЛЬТИ ---
		if len(s.penalties) > 0 {
			known := make(map[string]bool, len(s.tags))
			for _, tag := range s.tags {
				known[tag] = true
			}
			for tag := range s.penalties {
				if !known[tag] {
					s.logger.Warn("penalty configured for unknown outbound: ", tag)
				}
			}
		}
		// -------------------------------

		group, err := NewURLTestGroup(s.ctx, s.outbound, s.logger, outbounds, s.link, s.interval, s.tolerance, s.idleTimeout, s.interruptExternalConnections, s.penalties)
		if err != nil {
			return err
		}
		s.group = group
	case adapter.StartStateStarted:
		s.group.PostStart()
		scope.Add(s.group.Close)
	}
	return nil
}

func (s *URLTest) All() []string {
	return s.tags
}

func (s *URLTest) Selected(network string) adapter.Outbound {
	var outbound adapter.Outbound
	if network == N.NetworkUDP {
		outbound = s.group.selectedOutboundUDP.Load()
	} else {
		outbound = s.group.selectedOutboundTCP.Load()
	}
	if outbound == nil {
		outbound, _ = s.group.Select(network)
	}
	return outbound
}

func (s *URLTest) AttachConnection(closer io.Closer) func() {
	s.group.Touch()
	return s.group.interruptGroup.Add(closer, true)
}

func (s *URLTest) References() ([]string, []string) {
	group := s.group
	if group == nil {
		return nil, nil
	}
	var references []string
	selectedOutboundTCP := group.selectedOutboundTCP.Load()
	selectedOutboundUDP := group.selectedOutboundUDP.Load()
	if selectedOutboundTCP != nil {
		references = append(references, selectedOutboundTCP.Tag())
	}
	if selectedOutboundUDP != nil && selectedOutboundUDP != selectedOutboundTCP {
		references = append(references, selectedOutboundUDP.Tag())
	}
	return references, nil
}

func (s *URLTest) URLTest(ctx context.Context) (map[string]uint16, error) {
	return s.group.URLTest(ctx)
}

func (s *URLTest) CheckOutbounds() {
	s.group.CheckOutbounds(s.ctx, true)
}

func (s *URLTest) PerformUpdateCheck() {
	if s.group.performUpdateCheck("forced check") {
		s.group.history.NotifyUpdated()
	}
}

func (s *URLTest) InterfaceUpdated(ctx context.Context) {
	group := s.group
	if group == nil {
		return
	}
	if group.pause.IsDevicePaused() || group.pause.IsNetworkPaused() {
		return
	}
	go func() {
		s.checkAccess.Lock()
		defer s.checkAccess.Unlock()
		if ctx.Err() != nil {
			return
		}
		group.CheckOutbounds(ctx, true)
	}()
}

func (s *URLTest) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	s.group.Touch()
	var outbound adapter.Outbound
	switch N.NetworkName(network) {
	case N.NetworkTCP:
		outbound = s.group.selectedOutboundTCP.Load()
	case N.NetworkUDP:
		outbound = s.group.selectedOutboundUDP.Load()
	default:
		return nil, E.Extend(N.ErrUnknownNetwork, network)
	}
	if outbound == nil {
		outbound, _ = s.group.Select(network)
	}
	if outbound == nil {
		return nil, E.New("missing supported outbound")
	}
	conn, err := outbound.DialContext(ctx, network, destination)
	if err == nil {
		s.group.noteDialSuccess(outbound.Tag())
		return s.group.interruptGroup.NewConn(conn, interrupt.IsExternalConnectionFromContext(ctx), interrupt.IsProviderConnectionFromContext(ctx)), nil
	}
	s.logger.ErrorContext(ctx, err)
	if urltest.IsPathDeadDialError(err) {
		s.group.history.DeleteURLTestHistory(RealTag(outbound, N.NetworkName(network)))
		if s.group.performUpdateCheck("dial failure") {
			s.group.history.NotifyUpdated()
		}
	} else {
		s.group.noteDialFailure(ctx, outbound, N.NetworkName(network), err)
	}
	return nil, err
}

func (s *URLTest) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	s.group.Touch()
	outbound := s.group.selectedOutboundUDP.Load()
	if outbound == nil {
		outbound, _ = s.group.Select(N.NetworkUDP)
	}
	if outbound == nil {
		return nil, E.New("missing supported outbound")
	}
	conn, err := outbound.ListenPacket(ctx, destination)
	if err == nil {
		s.group.noteDialSuccess(outbound.Tag())
		return s.group.interruptGroup.NewPacketConn(conn, interrupt.IsExternalConnectionFromContext(ctx), interrupt.IsProviderConnectionFromContext(ctx)), nil
	}
	s.logger.ErrorContext(ctx, err)
	if urltest.IsPathDeadDialError(err) {
		s.group.history.DeleteURLTestHistory(RealTag(outbound, N.NetworkUDP))
		if s.group.performUpdateCheck("dial failure") {
			s.group.history.NotifyUpdated()
		}
	} else {
		s.group.noteDialFailure(ctx, outbound, N.NetworkUDP, err)
	}
	return nil, err
}

func (s *URLTest) onProviderUpdated(tag string) error {
	_, loaded := s.providers[tag]
	if !loaded {
		return E.New("outbound provider not found: ", tag)
	}
	var (
		tags      = s.Dependencies()
		outbounds []adapter.Outbound
	)
	for _, tag := range tags {
		detour, _ := s.outbound.Outbound(tag)
		outbounds = append(outbounds, detour)
	}
	for _, providerTag := range s.providerTags {
		if providerTag != tag && s.outboundsCache[providerTag] != nil {
			for _, detour := range s.outboundsCache[providerTag] {
				tags = append(tags, detour.Tag())
				outbounds = append(outbounds, detour)
			}
			continue
		}
		provider := s.providers[providerTag]
		var cache []adapter.Outbound
		for _, detour := range provider.Outbounds() {
			tag := detour.Tag()
			if s.exclude != nil && s.exclude.MatchString(tag) {
				continue
			}
			if s.include != nil && !s.include.MatchString(tag) {
				continue
			}
			tags = append(tags, tag)
			cache = append(cache, detour)
		}
		outbounds = append(outbounds, cache...)
		s.outboundsCache[providerTag] = cache
	}
	if len(tags) == 0 {
		detour, _ := s.outbound.Outbound("Compatible")
		tags = append(tags, detour.Tag())
		outbounds = append(outbounds, detour)
	}
	s.tags, s.group.outbounds = tags, outbounds
	s.group.access.Lock()
	if s.group.ticker != nil {
		s.group.ticker.Reset(s.group.interval)
	}
	s.group.access.Unlock()
	ctx, cancel := context.WithCancel(s.ctx)
	if s.cancel != nil {
		s.cancel()
	}
	s.cancel = cancel
	s.URLTest(ctx)
	return nil
}

type URLTestGroup struct {
	ctx                          context.Context
	outbound                     adapter.OutboundManager
	pause                        pause.Manager
	pauseCallback                *list.Element[pause.Callback]
	logger                       log.Logger
	outbounds                    []adapter.Outbound
	link                         string
	interval                     time.Duration
	tolerance                    uint16
	idleTimeout                  time.Duration
	history                      *urltest.HistoryStorage
	checking                     atomic.Bool
	checkDone                    chan struct{}
	checkAccess                  sync.Mutex
	selectedOutboundTCP          common.TypedValue[adapter.Outbound]
	selectedOutboundUDP          common.TypedValue[adapter.Outbound]
	interruptGroup               *interrupt.Group
	interruptExternalConnections bool
	access                       sync.Mutex
	updateAccess                 sync.Mutex
	ticker                       *time.Ticker
	close                        chan struct{}
	started                      atomic.Bool
	closed                       atomic.Bool
	lastActive                   common.TypedValue[time.Time]
	penalties                    map[string]uint16
	dialAccess                   sync.Mutex
	dialFails                    map[string]*urlTestDialFailure
}

type urlTestDialFailure struct {
	count     int
	since     time.Time
	lastProbe time.Time
}

func NewURLTestGroup(ctx context.Context, outboundManager adapter.OutboundManager, logger log.Logger, outbounds []adapter.Outbound, link string, interval time.Duration, tolerance uint16, idleTimeout time.Duration, interruptExternalConnections bool, penalties map[string]uint16) (*URLTestGroup, error) {
	if interval == 0 {
		interval = C.DefaultURLTestInterval
	}
	if tolerance == 0 {
		tolerance = 50
	}
	if idleTimeout == 0 {
		idleTimeout = C.DefaultURLTestIdleTimeout
	}
	if interval > idleTimeout {
		return nil, E.New("interval must be less or equal than idle_timeout")
	}
	history := service.PtrFromContext[urltest.HistoryStorage](ctx)
	if history == nil {
		return nil, E.New("missing URL test history storage")
	}
	return &URLTestGroup{
		ctx:                          ctx,
		outbound:                     outboundManager,
		logger:                       logger,
		outbounds:                    outbounds,
		link:                         link,
		interval:                     interval,
		tolerance:                    tolerance,
		idleTimeout:                  idleTimeout,
		history:                      history,
		close:                        make(chan struct{}),
		pause:                        service.FromContext[pause.Manager](ctx),
		interruptGroup:               interrupt.NewGroup(),
		interruptExternalConnections: interruptExternalConnections,
		penalties:                    penalties,
		dialFails:                    make(map[string]*urlTestDialFailure),
	}, nil
}

// noteDialSuccess — успешный дозвон сбрасывает счётчик ошибок outbound'а.
func (g *URLTestGroup) noteDialSuccess(tag string) {
	g.dialAccess.Lock()
	if _, loaded := g.dialFails[tag]; loaded {
		delete(g.dialFails, tag)
	}
	g.dialAccess.Unlock()
}

// noteDialFailure — учёт ошибки дозвона, не являющейся dead-path (timeout,
// refused, reset, EOF...): в такой ошибке может быть виноват и один конкретный
// адрес назначения. Не удаляем историю сразу, а после порога ошибок подряд за
// короткое окно (и не чаще cooldown'а) запускаем одиночную пробу outbound'а;
// только её провал считается смертью outbound'а.
func (g *URLTestGroup) noteDialFailure(ctx context.Context, outbound adapter.Outbound, network string, dialErr error) {
	// Отмена/дедлайн самого вызывающего — не вина outbound'а; таймаут connect'а
	// outbound'а (и EOF) при живом ctx — настоящий отказ.
	if ctx.Err() != nil || E.IsCanceled(dialErr) {
		return
	}
	tag := outbound.Tag()
	now := time.Now()
	g.dialAccess.Lock()
	if g.dialFails == nil {
		g.dialFails = make(map[string]*urlTestDialFailure)
	}
	state := g.dialFails[tag]
	if state == nil || now.Sub(state.since) > urlTestDialFailWindow {
		state = &urlTestDialFailure{since: now}
		g.dialFails[tag] = state
	}
	state.count++
	if state.count < urlTestDialFailThreshold || (!state.lastProbe.IsZero() && now.Sub(state.lastProbe) < urlTestDialFailCooldown) {
		g.dialAccess.Unlock()
		return
	}
	state.count = 0
	state.since = now
	state.lastProbe = now
	g.dialAccess.Unlock()
	g.logger.Debug("outbound ", tag, " dial failures (", dialErr, "), probing")
	go g.probeDeadCandidate(outbound, RealTag(outbound, network))
}

// probeDeadCandidate — одиночная проба outbound'а после серии ошибок дозвона:
// успех сбрасывает счётчик, провал — outbound считается мёртвым (история
// удаляется, группа перепроверяется).
func (g *URLTestGroup) probeDeadCandidate(outbound adapter.Outbound, historyTag string) {
	probeCtx, cancel := context.WithTimeout(g.ctx, C.TCPTimeout)
	defer cancel()
	_, err := urltest.URLTest(probeCtx, g.link, outbound)
	if err == nil {
		g.noteDialSuccess(outbound.Tag())
		return
	}
	g.logger.Debug("outbound ", outbound.Tag(), " probe failed after dial failures: ", err)
	g.history.DeleteURLTestHistory(historyTag)
	if g.performUpdateCheck("dial failure") {
		g.history.NotifyUpdated()
	}
}

func (g *URLTestGroup) PostStart() {
	g.access.Lock()
	defer g.access.Unlock()
	g.started.Store(true)
	g.lastActive.Store(time.Now())
	go g.jitteredCheck(g.close)
}

// checkJitter — максимум случайной задержки перед плановой проверкой:
// 0.5 c на участника группы, но не больше 10 c.
func (g *URLTestGroup) checkJitter() time.Duration {
	jitter := time.Duration(len(g.outbounds)) * urlTestJitterPerMember
	if jitter > urlTestCheckJitterMax {
		jitter = urlTestCheckJitterMax
	}
	return jitter
}

// jitteredCheck — плановая (не UI) проверка с случайной задержкой 0..checkJitter.
func (g *URLTestGroup) jitteredCheck(closeChan <-chan struct{}) {
	if jitter := g.checkJitter(); jitter > 0 {
		timer := time.NewTimer(time.Duration(rand.Int64N(int64(jitter))))
		select {
		case <-timer.C:
		case <-closeChan:
			timer.Stop()
			return
		}
	}
	g.CheckOutbounds(g.ctx, false)
}

func (g *URLTestGroup) Touch() {
	if !g.started.Load() {
		return
	}
	g.access.Lock()
	defer g.access.Unlock()
	if g.closed.Load() {
		return
	}
	if g.ticker != nil {
		g.lastActive.Store(time.Now())
		return
	}
	ticker := time.NewTicker(g.interval)
	g.ticker = ticker
	g.pauseCallback = pause.RegisterTicker(g.pause, ticker, g.interval, nil)
	go g.loopCheck(ticker, g.close)
}

func (g *URLTestGroup) Close() error {
	g.access.Lock()
	defer g.access.Unlock()
	if g.closed.Swap(true) {
		return nil
	}
	if g.ticker != nil {
		g.ticker.Stop()
		g.ticker = nil
		g.pause.UnregisterCallback(g.pauseCallback)
		g.pauseCallback = nil
	}
	close(g.close)
	return nil
}

func (g *URLTestGroup) Select(network string) (adapter.Outbound, bool) {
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
		effDelay := g.effectiveDelay(detour, history.Delay)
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
				if uint32(g.effectiveDelay(selectedOutbound, history.Delay)) <= uint32(bestDelay)+uint32(g.tolerance) {
					return selectedOutbound, true
				}
			}
			break
		}
	}
	return bestOutbound, true
}

func (g *URLTestGroup) loopCheck(ticker *time.Ticker, closeChan <-chan struct{}) {
	if time.Since(g.lastActive.Load()) > g.interval {
		g.lastActive.Store(time.Now())
		g.CheckOutbounds(g.ctx, false)
	}
	for {
		select {
		case <-closeChan:
			return
		case <-ticker.C:
		}
		if time.Since(g.lastActive.Load()) > g.idleTimeout {
			g.access.Lock()
			if g.ticker == ticker {
				g.ticker.Stop()
				g.ticker = nil
				g.pause.UnregisterCallback(g.pauseCallback)
				g.pauseCallback = nil
			}
			g.access.Unlock()
			return
		}
		g.jitteredCheck(closeChan)
	}
}

func (g *URLTestGroup) CheckOutbounds(ctx context.Context, force bool) {
	_, _ = g.urlTest(ctx, force)
}

func (g *URLTestGroup) URLTest(ctx context.Context) (map[string]uint16, error) {
	return g.urlTest(ctx, true)
}

func (g *URLTestGroup) urlTest(ctx context.Context, force bool) (map[string]uint16, error) {
	g.checkAccess.Lock()
	if g.checking.Load() {
		wait := g.checkDone
		g.checkAccess.Unlock()
		// Проверка уже идёт (scheduled или чужой запрос): не отдаём пустую карту,
		// ждём её завершения и возвращаем актуальные замеры из истории.
		if wait != nil {
			select {
			case <-wait:
			case <-ctx.Done():
			}
		}
		return g.currentDelays(), nil
	}
	g.checking.Store(true)
	done := make(chan struct{})
	g.checkDone = done
	g.checkAccess.Unlock()
	defer func() {
		g.checkAccess.Lock()
		g.checking.Store(false)
		g.checkDone = nil
		close(done)
		g.checkAccess.Unlock()
	}()
	result := urlTestOutbounds(ctx, g.ctx, g.outbound, g.history, g.logger, g.outbounds, g.link, g.interval, force)
	if ctx.Err() == nil {
		reason := "scheduled check"
		if force {
			reason = "forced check"
		}
		g.performUpdateCheck(reason)
	}
	g.history.NotifyUpdated()
	return result, nil
}

// currentDelays — текущие замеры группы из истории (для ответа, когда проверка уже идёт).
func (g *URLTestGroup) currentDelays() map[string]uint16 {
	result := make(map[string]uint16)
	for _, detour := range g.outbounds {
		history := g.history.LoadURLTestHistory(RealTag(detour, N.NetworkTCP))
		if history != nil {
			result[detour.Tag()] = history.Delay
		}
	}
	return result
}

type urlTestResult struct {
	delay uint16
	err   error
}

type urlTestBatch struct {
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

func URLTestOutbounds(ctx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger, outbounds []adapter.Outbound, link string, interval time.Duration, force bool) map[string]uint16 {
	// Селекторный путь: дедлайн запроса ограничивает только ответ (снимок), пробы
	// дозавершаются в фоне под своим 15-секундным таймаутом.
	result := urlTestOutbounds(ctx, context.WithoutCancel(ctx), outboundManager, history, logger, outbounds, link, interval, force)
	history.NotifyUpdated()
	return result
}

// urlTestOutbounds: ctx — дедлайн ответа (может отмениться), probeCtx — время жизни
// группы/сервиса: пробы не рвутся при отмене запроса, но прекращаются при остановке
// группы или sing-box (для групп — g.ctx).
func urlTestOutbounds(ctx context.Context, probeCtx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger, outbounds []adapter.Outbound, link string, interval time.Duration, force bool) map[string]uint16 {
	b, _ := batch.New(ctx, batch.WithConcurrencyNum[any](16))
	testBatch := &urlTestBatch{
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

func (b *urlTestBatch) test(outbounds []adapter.Outbound, link string, interval time.Duration, force bool) {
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
func (b *urlTestBatch) runProbe(link string, detour adapter.Outbound) (uint16, error) {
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

func (g *URLTestGroup) performUpdateCheck(reason string) bool {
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
			summary = c.network + ":" + g.describeChange(c.prev, c.next, c.network)
		case changes[0].prev == changes[1].prev && changes[0].next == changes[1].next:
			c := changes[0]
			summary = g.describeChange(c.prev, c.next, c.network)
		case changes[0].prev == changes[1].prev:
			first, second := changes[0], changes[1]
			summary = g.describeOutbound(first.prev, first.network) + " -> " +
				first.network + ":" + g.describeOutbound(first.next, first.network) + ", " +
				second.network + ":" + g.describeOutbound(second.next, second.network)
		default:
			first, second := changes[0], changes[1]
			summary = first.network + ":" + g.describeChange(first.prev, first.next, first.network) + "; " +
				second.network + ":" + g.describeChange(second.prev, second.next, second.network)
		}
		g.logger.Notice(summary, " (", reason, "), ", g.describeAlive(changes[0].network))
	}
	return selected
}

func (g *URLTestGroup) delayString(detour adapter.Outbound, network string) string {
	history := g.history.LoadURLTestHistory(RealTag(detour, network))
	if history == nil {
		return "-"
	}
	return strconv.FormatUint(uint64(history.Delay), 10) + "ms"
}

func (g *URLTestGroup) describeOutbound(detour adapter.Outbound, network string) string {
	return detour.Tag() + " (" + g.delayString(detour, network) + ")"
}

func (g *URLTestGroup) describeChange(prev, next adapter.Outbound, network string) string {
	return g.describeOutbound(prev, network) + " -> " + g.describeOutbound(next, network)
}

func (g *URLTestGroup) describeAlive(network string) string {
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

func (g *URLTestGroup) effectiveDelay(detour adapter.Outbound, delay uint16) uint16 {
	if penalty, ok := g.penalties[detour.Tag()]; ok {
		total := uint32(delay) + uint32(penalty)
		if total > 65535 {
			return 65535
		}
		return uint16(total)
	}
	return delay
}
