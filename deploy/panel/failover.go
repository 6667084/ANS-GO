package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultSingBoxAPIPort    = 19090
	defaultFailoverInterval  = 15 * time.Second
	defaultFailoverTimeout   = 4 * time.Second
	defaultFailThreshold     = 2
	defaultRecoverThreshold  = 3
	backupProbeEveryCycles   = 4
)

type failoverCandidate struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Tag  string `json:"tag"`
}

type failoverNodeState struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Tag       string `json:"tag"`
	Healthy   bool   `json:"healthy"`
	Checked   bool   `json:"checked"`
	DelayMS   int64  `json:"delay_ms"`
	LastError string `json:"last_error,omitempty"`
}

type failoverState struct {
	LandingID  string              `json:"landing_id"`
	ActiveTag  string              `json:"active_tag"`
	ActiveID   string              `json:"active_id"`
	ActiveName string              `json:"active_name"`
	FailedOver bool                `json:"failed_over"`
	AllDown    bool                `json:"all_down"`
	LastCheck  int64               `json:"last_check"`
	SwitchedAt int64               `json:"switched_at,omitempty"`
	Nodes      []failoverNodeState `json:"nodes"`
}

type landingFailoverTracker struct {
	activeTag      string
	failedOver     bool
	allDown        bool
	lastCheck      int64
	switchedAt     int64
	cycle          int
	failStreaks    map[string]int
	recoverStreaks map[string]int
	nodeStates     map[string]failoverNodeState
}

func newLandingTracker(primaryTag string) *landingFailoverTracker {
	return &landingFailoverTracker{
		activeTag:      primaryTag,
		failStreaks:    map[string]int{},
		recoverStreaks: map[string]int{},
		nodeStates:     map[string]failoverNodeState{},
	}
}

func landingOutboundTag(id string) string {
	if id == "direct" {
		return "direct"
	}
	return "landing-out-" + id
}

func landingSelectorTag(id string) string {
	return "landing-failover-" + id
}

func serviceSelectorTag(id string) string {
	return "svc-failover-" + id
}

func serviceFailoverKey(id string) string {
	return "svc:" + id
}

// resolveServiceFailoverChain 展开代理服务的有序故障转移候选链：
// 主落地（s.LandingID）-> 兜底落地列表（s.FailoverIDs，可含 "direct"，去重且防环）。
// 仅对启用、非 NaiveProxy、已绑定有效主落地且至少存在 1 个有效兜底节点的服务返回长度 >= 2 的候选链。
func resolveServiceFailoverChain(c Config, s ProxyService) []failoverCandidate {
	normalizeProxyService(&s)
	if !s.Enabled || s.Type == "naive" || s.LandingID == "" {
		return nil
	}
	byID := make(map[string]LandingService, len(c.Landings))
	for _, item := range c.Landings {
		normalizeLanding(&item)
		byID[item.ID] = item
	}
	primary, ok := byID[s.LandingID]
	if !ok || !primary.RemoteEnabled {
		return nil
	}
	trialPrimary := primary
	if validateLandingRemote(&trialPrimary) != "" {
		return nil
	}
	primaryName := strings.TrimSpace(primary.Name)
	if primaryName == "" {
		primaryName = "落地 #" + primary.ID
	}
	primaryTag := landingOutboundTag(primary.ID)
	chain := []failoverCandidate{{
		ID:   primary.ID,
		Name: primaryName,
		Tag:  primaryTag,
	}}
	seenTags := map[string]bool{primaryTag: true}
	visited := map[string]bool{primary.ID: true}
	queue := []LandingService{}
	hitDirect := false

	appendTargets := func(ids []string) {
		for _, fid := range ids {
			if len(chain) >= 64 || hitDirect {
				return
			}
			if fid == "direct" {
				if !seenTags["direct"] {
					seenTags["direct"] = true
					chain = append(chain, failoverCandidate{ID: "direct", Name: "本机直连", Tag: "direct"})
				}
				hitDirect = true
				return
			}
			if visited[fid] {
				continue
			}
			target, ok := byID[fid]
			if !ok || !target.RemoteEnabled {
				continue
			}
			trial := target
			if validateLandingRemote(&trial) != "" {
				continue
			}
			visited[fid] = true
			name := strings.TrimSpace(target.Name)
			if name == "" {
				name = "落地 #" + target.ID
			}
			ttag := landingOutboundTag(target.ID)
			if !seenTags[ttag] {
				seenTags[ttag] = true
				chain = append(chain, failoverCandidate{
					ID:   target.ID,
					Name: name,
					Tag:  ttag,
				})
				queue = append(queue, target)
			}
		}
	}

	// 与 ansgo-genconf 保持一致：先展开服务显式 failover_ids[]，再按 BFS 级联备节点下游兜底（防环，遇 direct 终止）
	appendTargets(s.FailoverIDs)
	for !hitDirect && len(queue) > 0 && len(chain) < 64 {
		cur := queue[0]
		queue = queue[1:]
		appendTargets(effectiveFailoverIDs(cur))
	}
	if len(chain) < 2 {
		return nil
	}
	return chain
}

// resolveLandingFailoverChain 展开无环有序候选链：主远端 -> 显式 failover_ids[] -> 按 BFS 级联下游兜底（防环，遇 direct 终止）。
// 仅对启用且开启远端出口、且至少存在 1 个有效备节点的落地返回长度 >= 2 的候选链。
func resolveLandingFailoverChain(c Config, l LandingService) []failoverCandidate {
	normalizeLanding(&l)
	if !l.Enabled || !l.RemoteEnabled || strings.TrimSpace(l.RemoteHost) == "" || !validPort(l.RemotePort) {
		return nil
	}
	byID := make(map[string]LandingService, len(c.Landings))
	for _, item := range c.Landings {
		normalizeLanding(&item)
		byID[item.ID] = item
	}
	primaryName := strings.TrimSpace(l.Name)
	if primaryName == "" {
		primaryName = "落地 #" + l.ID
	}
	primaryTag := landingOutboundTag(l.ID)
	chain := []failoverCandidate{{
		ID:   l.ID,
		Name: primaryName,
		Tag:  primaryTag,
	}}
	seenTags := map[string]bool{primaryTag: true}
	visited := map[string]bool{l.ID: true}
	queue := []LandingService{}
	hitDirect := false

	appendTargets := func(ids []string) {
		for _, fid := range ids {
			if len(chain) >= 64 || hitDirect {
				return
			}
			if fid == "direct" {
				if !seenTags["direct"] {
					seenTags["direct"] = true
					chain = append(chain, failoverCandidate{ID: "direct", Name: "本机直连", Tag: "direct"})
				}
				hitDirect = true
				return
			}
			if visited[fid] {
				continue
			}
			target, ok := byID[fid]
			if !ok || !target.RemoteEnabled {
				continue
			}
			trial := target
			if validateLandingRemote(&trial) != "" {
				continue
			}
			visited[fid] = true
			name := strings.TrimSpace(target.Name)
			if name == "" {
				name = "落地 #" + target.ID
			}
			ttag := landingOutboundTag(target.ID)
			if !seenTags[ttag] {
				seenTags[ttag] = true
				chain = append(chain, failoverCandidate{
					ID:   target.ID,
					Name: name,
					Tag:  ttag,
				})
				queue = append(queue, target)
			}
		}
	}

	appendTargets(effectiveFailoverIDs(l))
	for !hitDirect && len(queue) > 0 && len(chain) < 64 {
		cur := queue[0]
		queue = queue[1:]
		appendTargets(effectiveFailoverIDs(cur))
	}
	if len(chain) < 2 {
		return nil
	}
	return chain
}

func hasActiveFailover(c Config) bool {
	for _, l := range c.Landings {
		if len(resolveLandingFailoverChain(c, l)) >= 2 {
			return true
		}
	}
	for _, s := range effectiveServices(c) {
		if len(resolveServiceFailoverChain(c, s)) >= 2 {
			return true
		}
	}
	return false
}

func effectiveSingBoxAPIPort(c Config) int {
	if validPort(c.SingBoxAPIPort) {
		return c.SingBoxAPIPort
	}
	return defaultSingBoxAPIPort
}

func usedPortsWithoutAPI(c Config) map[int]bool {
	used := map[int]bool{}
	add := func(p int) {
		if p > 0 {
			used[p] = true
		}
	}
	add(c.PanelPort)
	if c.CaddyEnable == "true" {
		add(80)
		add(443)
	}
	for _, s := range effectiveServices(c) {
		if s.Enabled {
			add(s.Port)
		}
	}
	for _, l := range c.Landings {
		if l.Enabled {
			add(l.Port)
		}
	}
	return used
}

// ensureSingBoxAPIPort 在启用故障转移时确保 singbox_api_port 已分配且不与其他端口冲突。
func ensureSingBoxAPIPort(c *Config) {
	if !hasActiveFailover(*c) {
		return
	}
	used := usedPortsWithoutAPI(*c)
	if validPort(c.SingBoxAPIPort) && !used[c.SingBoxAPIPort] {
		return
	}
	for p := defaultSingBoxAPIPort; p < 20000; p++ {
		if !used[p] {
			c.SingBoxAPIPort = p
			return
		}
	}
	for p := 10000; p <= 65535; p++ {
		if !used[p] {
			c.SingBoxAPIPort = p
			return
		}
	}
}

func readSingBoxAPISecret() string {
	return readAllSecretsMap()["SINGBOX_API_SECRET"]
}

func ensureSingBoxAPISecret() error {
	if strings.TrimSpace(readSingBoxAPISecret()) != "" {
		return nil
	}
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	return setSecret("SINGBOX_API_SECRET", hex.EncodeToString(b[:]))
}

type controlPlaneError struct {
	err error
}

func (e *controlPlaneError) Error() string { return e.err.Error() }
func (e *controlPlaneError) Unwrap() error { return e.err }

func isControlPlaneOrCancelErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	var cpe *controlPlaneError
	return errors.As(err, &cpe)
}

type failoverManager struct {
	mu               sync.RWMutex
	trackers         map[string]*landingFailoverTracker
	landingLocks     map[string]*sync.Mutex
	configEpoch      atomic.Int64
	triggerCh        chan struct{}
	interval         time.Duration
	probeTimeout     time.Duration
	failThreshold    int
	recoverThreshold int
	probeURLs        []string
	client           *http.Client
	apiBaseOverride  string // 仅测试注入
	singBoxActiveFn  func() bool
	notifySwitchFn   func(l LandingService, fromName, toName, reason string)
	notifyRecoverFn  func(l LandingService, fromName, toName string, delayMS int64)
	notifyAllDownFn  func(l LandingService, reason string)
}

func newFailoverManager() *failoverManager {
	return &failoverManager{
		trackers:         map[string]*landingFailoverTracker{},
		landingLocks:     map[string]*sync.Mutex{},
		triggerCh:        make(chan struct{}, 1),
		interval:         defaultFailoverInterval,
		probeTimeout:     defaultFailoverTimeout,
		failThreshold:    defaultFailThreshold,
		recoverThreshold: defaultRecoverThreshold,
		probeURLs: []string{
			"http://cp.cloudflare.com/generate_204",
			"https://www.gstatic.com/generate_204",
		},
		client: newDirectHTTPClient(6*time.Second, false),
		singBoxActiveFn: func() bool {
			return svcActive("sing-box") == "active"
		},
		notifySwitchFn: func(l LandingService, fromName, toName, reason string) {
			notifyMgr.EmitFailoverSwitch(l, fromName, toName, reason)
		},
		notifyRecoverFn: func(l LandingService, fromName, toName string, delayMS int64) {
			notifyMgr.EmitFailoverRecover(l, fromName, toName, delayMS)
		},
		notifyAllDownFn: func(l LandingService, reason string) {
			notifyMgr.EmitFailoverAllDown(l, reason)
		},
	}
}

var failoverMgr = newFailoverManager()

func (m *failoverManager) lockLanding(id string) func() {
	m.mu.Lock()
	if m.landingLocks == nil {
		m.landingLocks = map[string]*sync.Mutex{}
	}
	lmu, ok := m.landingLocks[id]
	if !ok {
		lmu = &sync.Mutex{}
		m.landingLocks[id] = lmu
	}
	m.mu.Unlock()
	lmu.Lock()
	return lmu.Unlock
}

func (m *failoverManager) NotifyConfigChanged() {
	m.configEpoch.Add(1)
	m.pruneRemoved(configGet())
	select {
	case m.triggerCh <- struct{}{}:
	default:
	}
}

func (m *failoverManager) pruneRemoved(c Config) {
	chains := map[string][]failoverCandidate{}
	for _, l := range c.Landings {
		if chain := resolveLandingFailoverChain(c, l); len(chain) >= 2 {
			chains[l.ID] = chain
		}
	}
	for _, s := range effectiveServices(c) {
		if chain := resolveServiceFailoverChain(c, s); len(chain) >= 2 {
			chains[serviceFailoverKey(s.ID)] = chain
		}
	}
	m.mu.Lock()
	for id, tr := range m.trackers {
		chain, ok := chains[id]
		if !ok {
			delete(m.trackers, id)
			continue
		}
		allowed := make(map[string]bool, len(chain))
		for _, cand := range chain {
			allowed[cand.Tag] = true
		}
		for tag := range tr.nodeStates {
			if !allowed[tag] {
				delete(tr.nodeStates, tag)
			}
		}
		for tag := range tr.failStreaks {
			if !allowed[tag] {
				delete(tr.failStreaks, tag)
			}
		}
		for tag := range tr.recoverStreaks {
			if !allowed[tag] {
				delete(tr.recoverStreaks, tag)
			}
		}
		if !allowed[tr.activeTag] {
			tr.activeTag = chain[0].Tag
			tr.failedOver = false
			tr.allDown = false
		}
	}
	m.mu.Unlock()
}

func (m *failoverManager) apiBase(c Config) string {
	if m.apiBaseOverride != "" {
		return strings.TrimRight(m.apiBaseOverride, "/")
	}
	return fmt.Sprintf("http://127.0.0.1:%d", effectiveSingBoxAPIPort(c))
}

func (m *failoverManager) Run(ctx context.Context) {
	// 启动稍候片刻待 sing-box 就绪后再开始巡检
	select {
	case <-ctx.Done():
		return
	case <-time.After(5 * time.Second):
	}
	m.CheckAll(ctx)
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.CheckAll(ctx)
		case <-m.triggerCh:
			// 配置刚变更时给 sing-box 短暂启动缓冲
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			m.CheckAll(ctx)
		}
	}
}

type cycleProbeResult struct {
	done chan struct{}
	ms   int64
	err  error
}

type cycleProbeCache struct {
	mu      sync.Mutex
	entries map[string]*cycleProbeResult
}

func (c *cycleProbeCache) Do(tag string, fn func() (int64, error)) (int64, error) {
	if c == nil {
		return fn()
	}
	c.mu.Lock()
	if ent, ok := c.entries[tag]; ok {
		c.mu.Unlock()
		<-ent.done
		return ent.ms, ent.err
	}
	ent := &cycleProbeResult{done: make(chan struct{})}
	c.entries[tag] = ent
	c.mu.Unlock()

	ent.ms, ent.err = fn()
	close(ent.done)
	return ent.ms, ent.err
}

type failoverTarget struct {
	Key         string
	Kind        string // "landing" | "service"
	ID          string
	Name        string
	Port        int
	SelectorTag string
	Landing     LandingService
}

func targetFromLanding(l LandingService) failoverTarget {
	return failoverTarget{
		Key:         l.ID,
		Kind:        "landing",
		ID:          l.ID,
		Name:        l.Name,
		Port:        l.Port,
		SelectorTag: landingSelectorTag(l.ID),
		Landing:     l,
	}
}

func targetFromService(s ProxyService) failoverTarget {
	return failoverTarget{
		Key:         serviceFailoverKey(s.ID),
		Kind:        "service",
		ID:          s.ID,
		Name:        s.Name,
		Port:        s.Port,
		SelectorTag: serviceSelectorTag(s.ID),
		Landing:     LandingService{ID: "svc-" + s.ID, Name: s.Name, Port: s.Port},
	}
}

func (m *failoverManager) CheckAll(ctx context.Context) {
	c := configGet()
	m.pruneRemoved(c)
	if !hasActiveFailover(c) {
		return
	}
	if m.singBoxActiveFn != nil && !m.singBoxActiveFn() {
		return
	}
	secret := readSingBoxAPISecret()
	base := m.apiBase(c)
	type job struct {
		target failoverTarget
		chain  []failoverCandidate
	}
	var jobs []job
	for _, l := range c.Landings {
		chain := resolveLandingFailoverChain(c, l)
		if len(chain) >= 2 {
			jobs = append(jobs, job{target: targetFromLanding(l), chain: chain})
		}
	}
	for _, s := range effectiveServices(c) {
		chain := resolveServiceFailoverChain(c, s)
		if len(chain) >= 2 {
			jobs = append(jobs, job{target: targetFromService(s), chain: chain})
		}
	}
	if len(jobs) == 0 {
		return
	}
	cache := &cycleProbeCache{entries: map[string]*cycleProbeResult{}}
	if len(jobs) == 1 {
		m.checkTarget(ctx, base, secret, jobs[0].target, jobs[0].chain, false, cache)
		return
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			m.checkTarget(ctx, base, secret, j.target, j.chain, false, cache)
		}(j)
	}
	wg.Wait()
}

func (m *failoverManager) CheckLandingNow(ctx context.Context, landingID string) (*failoverState, error) {
	c := configGet()
	var found *LandingService
	for i := range c.Landings {
		if c.Landings[i].ID == landingID {
			found = &c.Landings[i]
			break
		}
	}
	if found == nil {
		return nil, errors.New("未找到落地服务")
	}
	chain := resolveLandingFailoverChain(c, *found)
	if len(chain) < 2 {
		return nil, errors.New("该落地未启用故障转移")
	}
	if m.singBoxActiveFn != nil && !m.singBoxActiveFn() {
		return nil, errors.New("sing-box 未运行")
	}
	m.checkTarget(ctx, m.apiBase(c), readSingBoxAPISecret(), targetFromLanding(*found), chain, true, nil)
	return m.Snapshot(c, *found), nil
}

func (m *failoverManager) CheckServiceNow(ctx context.Context, svcID string) (*failoverState, error) {
	c := configGet()
	svc, ok := findServiceByID(c, svcID)
	if !ok {
		return nil, errors.New("未找到代理服务")
	}
	chain := resolveServiceFailoverChain(c, svc)
	if len(chain) < 2 {
		return nil, errors.New("该代理服务未启用故障转移")
	}
	if m.singBoxActiveFn != nil && !m.singBoxActiveFn() {
		return nil, errors.New("sing-box 未运行")
	}
	m.checkTarget(ctx, m.apiBase(c), readSingBoxAPISecret(), targetFromService(svc), chain, true, nil)
	return m.SnapshotForService(c, svc), nil
}

func (m *failoverManager) manualSwitchTarget(ctx context.Context, c Config, target failoverTarget, chain []failoverCandidate, targetTag string) (*failoverState, error) {
	var chosen *failoverCandidate
	for i := range chain {
		if chain[i].Tag == targetTag || chain[i].ID == targetTag {
			chosen = &chain[i]
			break
		}
	}
	if chosen == nil {
		return nil, errors.New("目标不在该故障转移候选链中")
	}
	if m.singBoxActiveFn != nil && !m.singBoxActiveFn() {
		return nil, errors.New("sing-box 未运行")
	}
	unlock := m.lockLanding(target.Key)
	defer unlock()
	base := m.apiBase(c)
	secret := readSingBoxAPISecret()
	if err := m.clashSelect(ctx, base, secret, target.SelectorTag, chosen.Tag); err != nil {
		return nil, fmt.Errorf("切换出口失败: %w", err)
	}
	now := time.Now().Unix()
	m.mu.Lock()
	tr := m.getOrCreateLocked(target.Key, chain[0].Tag)
	tr.activeTag = chosen.Tag
	tr.failedOver = chosen.Tag != chain[0].Tag
	tr.allDown = false
	tr.switchedAt = now
	tr.lastCheck = now
	tr.failStreaks = map[string]int{}
	tr.recoverStreaks = map[string]int{}
	m.mu.Unlock()
	return m.snapshotForTarget(target.Key, target.ID, chain), nil
}

func (m *failoverManager) ManualSwitch(ctx context.Context, landingID, targetTag string) (*failoverState, error) {
	c := configGet()
	var found *LandingService
	for i := range c.Landings {
		if c.Landings[i].ID == landingID {
			found = &c.Landings[i]
			break
		}
	}
	if found == nil {
		return nil, errors.New("未找到落地服务")
	}
	chain := resolveLandingFailoverChain(c, *found)
	if len(chain) < 2 {
		return nil, errors.New("该落地未启用故障转移")
	}
	return m.manualSwitchTarget(ctx, c, targetFromLanding(*found), chain, targetTag)
}

func (m *failoverManager) ManualSwitchService(ctx context.Context, svcID, targetTag string) (*failoverState, error) {
	c := configGet()
	svc, ok := findServiceByID(c, svcID)
	if !ok {
		return nil, errors.New("未找到代理服务")
	}
	chain := resolveServiceFailoverChain(c, svc)
	if len(chain) < 2 {
		return nil, errors.New("该代理服务未启用故障转移")
	}
	return m.manualSwitchTarget(ctx, c, targetFromService(svc), chain, targetTag)
}

func (m *failoverManager) getOrCreateLocked(id, primaryTag string) *landingFailoverTracker {
	tr, ok := m.trackers[id]
	if !ok {
		tr = newLandingTracker(primaryTag)
		m.trackers[id] = tr
	}
	return tr
}

func candidateByTag(chain []failoverCandidate, tag string) (int, failoverCandidate) {
	for i, cand := range chain {
		if cand.Tag == tag {
			return i, cand
		}
	}
	return 0, chain[0]
}

func (m *failoverManager) checkTarget(ctx context.Context, base, secret string, target failoverTarget, chain []failoverCandidate, probeAll bool, cache *cycleProbeCache) {
	unlock := m.lockLanding(target.Key)
	defer unlock()
	startEpoch := m.configEpoch.Load()

	selTag := target.SelectorTag
	primary := chain[0]

	// 1. 同步 sing-box 当前实际选中的出站（处理 sing-box 重启复位到 default 的情况）
	activeTag := primary.Tag
	if nowTag, err := m.clashCurrent(ctx, base, secret, selTag); err == nil && nowTag != "" {
		for _, cand := range chain {
			if cand.Tag == nowTag {
				activeTag = nowTag
				break
			}
		}
	} else {
		m.mu.RLock()
		if tr, ok := m.trackers[target.Key]; ok && tr.activeTag != "" {
			activeTag = tr.activeTag
		}
		m.mu.RUnlock()
	}

	activeIdx, activeCand := candidateByTag(chain, activeTag)
	now := time.Now().Unix()

	m.mu.Lock()
	tr := m.getOrCreateLocked(target.Key, primary.Tag)
	tr.activeTag = activeTag
	tr.failedOver = activeTag != primary.Tag
	tr.cycle++
	cycle := tr.cycle
	m.mu.Unlock()

	probed := map[string]bool{}
	probeNode := func(cand failoverCandidate) (bool, int64, string, bool) {
		probed[cand.Tag] = true
		ms, err := cache.Do(cand.Tag, func() (int64, error) {
			return m.clashProbeDelay(ctx, base, secret, cand.Tag)
		})
		if err == nil {
			m.mu.Lock()
			tr := m.getOrCreateLocked(target.Key, primary.Tag)
			tr.nodeStates[cand.Tag] = failoverNodeState{
				ID: cand.ID, Name: cand.Name, Tag: cand.Tag,
				Healthy: true, Checked: true, DelayMS: ms,
			}
			tr.failStreaks[cand.Tag] = 0
			m.mu.Unlock()
			return true, ms, "", false
		}
		if isControlPlaneOrCancelErr(err) {
			// 请求取消或控制面错误（401/403/127.0.0.1 连不上）不污染真实节点失败计数。
			return false, 0, err.Error(), true
		}
		errMsg := err.Error()
		m.mu.Lock()
		tr := m.getOrCreateLocked(target.Key, primary.Tag)
		tr.nodeStates[cand.Tag] = failoverNodeState{
			ID: cand.ID, Name: cand.Name, Tag: cand.Tag,
			Healthy: false, Checked: true, LastError: errMsg,
		}
		tr.recoverStreaks[cand.Tag] = 0
		m.mu.Unlock()
		return false, 0, errMsg, false
	}

	probeDirect := func() {
		probed["direct"] = true
		m.mu.Lock()
		tr := m.getOrCreateLocked(target.Key, primary.Tag)
		tr.nodeStates["direct"] = failoverNodeState{
			ID: "direct", Name: "本机直连", Tag: "direct",
			Healthy: true, Checked: true,
		}
		m.mu.Unlock()
	}

	// probeRemaining 确保本次尚未探测的候选节点（主节点及全部备用节点）也被更新状态。
	probeRemaining := func() {
		for _, cand := range chain {
			if probed[cand.Tag] || ctx.Err() != nil {
				continue
			}
			if cand.Tag == "direct" {
				probeDirect()
				continue
			}
			probeNode(cand)
		}
	}
	if probeAll {
		defer probeRemaining()
	}

	// 2. 检查当前激活节点健康状态
	activeHealthy := true
	activeErr := ""
	activeCtrlErr := false
	if activeCand.Tag == "direct" {
		probeDirect()
	} else {
		ok, _, errMsg, ctrlErr := probeNode(activeCand)
		activeHealthy = ok
		activeErr = errMsg
		activeCtrlErr = ctrlErr
	}

	if activeCtrlErr {
		return
	}

	if !activeHealthy {
		m.mu.Lock()
		tr := m.getOrCreateLocked(target.Key, primary.Tag)
		tr.failStreaks[activeCand.Tag]++
		streak := tr.failStreaks[activeCand.Tag]
		tr.lastCheck = now
		m.mu.Unlock()

		if streak >= m.failThreshold {
			if m.configEpoch.Load() != startEpoch {
				return
			}
			// 按优先级寻找第一个健康的候选节点（跳过当前已失效节点）
			var chosen *failoverCandidate
			for i := range chain {
				cand := chain[i]
				if cand.Tag == activeCand.Tag {
					continue
				}
				if cand.Tag == "direct" {
					chosen = &cand
					probeDirect()
					break
				}
				if ok, _, _, _ := probeNode(cand); ok {
					chosen = &cand
					break
				}
			}
			if m.configEpoch.Load() != startEpoch {
				return
			}
			if chosen != nil {
				if err := m.clashSelect(ctx, base, secret, selTag, chosen.Tag); err != nil {
					log.Printf("failover: 切换 %s -> %s 失败: %v", selTag, chosen.Tag, err)
				} else {
					log.Printf("failover: %s(%s) 自动故障转移 %s -> %s (%s)", target.Key, target.Name, activeCand.Name, chosen.Name, activeErr)
					m.mu.Lock()
					tr := m.getOrCreateLocked(target.Key, primary.Tag)
					tr.activeTag = chosen.Tag
					tr.failedOver = chosen.Tag != primary.Tag
					tr.allDown = false
					tr.switchedAt = now
					tr.lastCheck = now
					tr.failStreaks = map[string]int{}
					tr.recoverStreaks = map[string]int{}
					m.mu.Unlock()
					if m.notifySwitchFn != nil {
						m.notifySwitchFn(target.Landing, activeCand.Name, chosen.Name, activeErr)
					}
					return
				}
			} else {
				shouldAlert := false
				m.mu.Lock()
				tr := m.getOrCreateLocked(target.Key, primary.Tag)
				if !tr.allDown {
					tr.allDown = true
					shouldAlert = true
				}
				tr.lastCheck = now
				m.mu.Unlock()
				if shouldAlert {
					log.Printf("failover: %s(%s) 全部候选出口不可用: %s", target.Key, target.Name, activeErr)
					if m.notifyAllDownFn != nil {
						m.notifyAllDownFn(target.Landing, activeErr)
					}
				}
				return
			}
		}
		return
	}

	// 当前节点健康，清除 allDown
	m.mu.Lock()
	tr = m.getOrCreateLocked(target.Key, primary.Tag)
	tr.allDown = false
	tr.lastCheck = now
	m.mu.Unlock()

	// 3. 若当前处于非主节点（故障转移态），探测更高优先级节点，连续恢复达阈值则平滑回切
	if activeIdx > 0 {
		for i := 0; i < activeIdx; i++ {
			cand := chain[i]
			if cand.Tag == "direct" {
				continue
			}
			ok, ms, _, _ := probeNode(cand)
			if !ok {
				continue
			}
			m.mu.Lock()
			tr := m.getOrCreateLocked(target.Key, primary.Tag)
			tr.recoverStreaks[cand.Tag]++
			rStreak := tr.recoverStreaks[cand.Tag]
			m.mu.Unlock()
			if rStreak >= m.recoverThreshold {
				if m.configEpoch.Load() != startEpoch {
					return
				}
				if err := m.clashSelect(ctx, base, secret, selTag, cand.Tag); err != nil {
					log.Printf("failover: 回切 %s -> %s 失败: %v", selTag, cand.Tag, err)
				} else {
					log.Printf("failover: %s(%s) 已恢复回切 %s -> %s (%dms)", target.Key, target.Name, activeCand.Name, cand.Name, ms)
					m.mu.Lock()
					tr := m.getOrCreateLocked(target.Key, primary.Tag)
					tr.activeTag = cand.Tag
					tr.failedOver = cand.Tag != primary.Tag
					tr.switchedAt = now
					tr.lastCheck = now
					tr.recoverStreaks = map[string]int{}
					m.mu.Unlock()
					if m.notifyRecoverFn != nil {
						m.notifyRecoverFn(target.Landing, activeCand.Name, cand.Name, ms)
					}
				}
				return
			}
		}
		if !probeAll && (cycle == 1 || cycle%backupProbeEveryCycles == 0) {
			probeRemaining()
		}
		return
	}

	// 4. 当前在主节点且健康：每 N 轮顺手探测备节点以便 UI 展示备节点状态（probeAll 已由 defer 统一覆盖）
	if !probeAll && (cycle == 1 || cycle%backupProbeEveryCycles == 0) {
		probeRemaining()
	}
}

func (m *failoverManager) snapshotForTarget(key, id string, chain []failoverCandidate) *failoverState {
	if len(chain) < 2 {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	tr := m.trackers[key]
	activeTag := chain[0].Tag
	failedOver := false
	allDown := false
	var lastCheck, switchedAt int64
	if tr != nil {
		if tr.activeTag != "" {
			activeTag = tr.activeTag
		}
		failedOver = tr.failedOver
		allDown = tr.allDown
		lastCheck = tr.lastCheck
		switchedAt = tr.switchedAt
	}
	_, activeCand := candidateByTag(chain, activeTag)
	nodes := make([]failoverNodeState, 0, len(chain))
	for _, cand := range chain {
		if tr != nil {
			if st, ok := tr.nodeStates[cand.Tag]; ok {
				st.ID = cand.ID
				st.Name = cand.Name
				st.Tag = cand.Tag
				nodes = append(nodes, st)
				continue
			}
		}
		nodes = append(nodes, failoverNodeState{
			ID: cand.ID, Name: cand.Name, Tag: cand.Tag,
		})
	}
	return &failoverState{
		LandingID:  id,
		ActiveTag:  activeCand.Tag,
		ActiveID:   activeCand.ID,
		ActiveName: activeCand.Name,
		FailedOver: failedOver,
		AllDown:    allDown,
		LastCheck:  lastCheck,
		SwitchedAt: switchedAt,
		Nodes:      nodes,
	}
}

func (m *failoverManager) Snapshot(c Config, l LandingService) *failoverState {
	chain := resolveLandingFailoverChain(c, l)
	return m.snapshotForTarget(l.ID, l.ID, chain)
}

func (m *failoverManager) SnapshotForService(c Config, s ProxyService) *failoverState {
	chain := resolveServiceFailoverChain(c, s)
	return m.snapshotForTarget(serviceFailoverKey(s.ID), s.ID, chain)
}

func (m *failoverManager) clashRequest(ctx context.Context, method, rawURL, secret string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, r)
	if err != nil {
		return 0, nil, err
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	return resp.StatusCode, data, err
}

func (m *failoverManager) clashCurrent(ctx context.Context, base, secret, selectorTag string) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	u := base + "/proxies/" + url.PathEscape(selectorTag)
	code, data, err := m.clashRequest(reqCtx, http.MethodGet, u, secret, nil)
	if err != nil {
		return "", err
	}
	if code != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", code)
	}
	var out struct {
		Now string `json:"now"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", err
	}
	return out.Now, nil
}

func (m *failoverManager) clashSelect(ctx context.Context, base, secret, selectorTag, targetTag string) error {
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	u := base + "/proxies/" + url.PathEscape(selectorTag)
	code, data, err := m.clashRequest(reqCtx, http.MethodPut, u, secret, map[string]string{"name": targetTag})
	if err != nil {
		return err
	}
	if code != http.StatusNoContent && code != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", code, strings.TrimSpace(string(data)))
	}
	return nil
}

func (m *failoverManager) clashProbeDelay(ctx context.Context, base, secret, outboundTag string) (int64, error) {
	timeoutMS := m.probeTimeout.Milliseconds()
	if timeoutMS < 500 {
		timeoutMS = 500
	}
	var lastErr error
	for _, probeURL := range m.probeURLs {
		reqCtx, cancel := context.WithTimeout(ctx, m.probeTimeout+1500*time.Millisecond)
		q := url.Values{}
		q.Set("url", probeURL)
		q.Set("timeout", strconv.FormatInt(timeoutMS, 10))
		u := base + "/proxies/" + url.PathEscape(outboundTag) + "/delay?" + q.Encode()
		code, data, err := m.clashRequest(reqCtx, http.MethodGet, u, secret, nil)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			if strings.Contains(strings.ToLower(err.Error()), "connection refused") {
				return 0, &controlPlaneError{err: err}
			}
			lastErr = err
			continue
		}
		if code == http.StatusUnauthorized || code == http.StatusForbidden {
			return 0, &controlPlaneError{err: fmt.Errorf("Clash API 鉴权失败（HTTP %d）", code)}
		}
		if code == http.StatusOK {
			var out struct {
				Delay int64 `json:"delay"`
			}
			if err := json.Unmarshal(data, &out); err == nil {
				return out.Delay, nil
			}
		}
		var errResp struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &errResp) == nil && errResp.Message != "" {
			lastErr = errors.New(errResp.Message)
		} else {
			lastErr = fmt.Errorf("探测返回 HTTP %d", code)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("探测失败")
	}
	return 0, lastErr
}

// landingFailoverSwitchHandler 处理手动切换出口或立即执行一次故障转移检测。
// POST {id, target?}
func landingFailoverSwitchHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var b struct {
		ID     string `json:"id"`
		Target string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误")
		return
	}
	b.ID = strings.TrimSpace(b.ID)
	b.Target = strings.TrimSpace(b.Target)
	if b.ID == "" {
		jerr(w, 400, "缺少落地 id")
		return
	}
	var (
		st  *failoverState
		err error
	)
	if b.Target == "" {
		st, err = failoverMgr.CheckLandingNow(r.Context(), b.ID)
	} else {
		st, err = failoverMgr.ManualSwitch(r.Context(), b.ID, b.Target)
	}
	if err != nil {
		jerr(w, 400, err.Error())
		return
	}
	jwrite(w, 200, map[string]any{"ok": true, "failover_state": st})
}

// serviceFailoverSwitchHandler 处理代理服务的故障转移立即探测或手动切换出口。
// POST {id, target?}
func serviceFailoverSwitchHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var b struct {
		ID     string `json:"id"`
		Target string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误")
		return
	}
	b.ID = strings.TrimSpace(b.ID)
	b.Target = strings.TrimSpace(b.Target)
	if b.ID == "" {
		jerr(w, 400, "缺少代理服务 id")
		return
	}
	var (
		st  *failoverState
		err error
	)
	if b.Target == "" {
		st, err = failoverMgr.CheckServiceNow(r.Context(), b.ID)
	} else {
		st, err = failoverMgr.ManualSwitchService(r.Context(), b.ID, b.Target)
	}
	if err != nil {
		jerr(w, 400, err.Error())
		return
	}
	jwrite(w, 200, map[string]any{"ok": true, "failover_state": st})
}
