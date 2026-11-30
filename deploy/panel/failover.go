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
	"os"
	"strconv"
	"strings"
	"sync"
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

func landingFailoverRemoteTag(landingID, remoteID string) string {
	return "landing-out-" + landingID + "-fb-" + remoteID
}

func landingSelectorTag(id string) string {
	return "landing-failover-" + id
}

func failoverRemoteDisplayName(r FailoverRemote, idx int) string {
	if name := strings.TrimSpace(r.Name); name != "" {
		return name
	}
	proto := "SS"
	if strings.EqualFold(strings.TrimSpace(r.Type), "socks") {
		proto = "SOCKS5"
	}
	if host := strings.TrimSpace(r.Host); host != "" && r.Port > 0 {
		return fmt.Sprintf("备%d(%s %s:%d)", idx+1, proto, host, r.Port)
	}
	return fmt.Sprintf("备%d(%s)", idx+1, proto)
}

func failoverRemoteReady(r FailoverRemote) bool {
	trial := r
	return validateFailoverRemote(&trial, 0, true) == ""
}

// resolveLandingFailoverChain 展开无环有序候选链：主远端 -> 自身 failover_remotes[] -> failover_id（可级联或 direct）。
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

	appendInline := func(owner LandingService) {
		for idx, fr := range owner.FailoverRemotes {
			if len(chain) >= 64 {
				break
			}
			if !failoverRemoteReady(fr) {
				continue
			}
			tag := landingFailoverRemoteTag(owner.ID, fr.ID)
			if seenTags[tag] {
				continue
			}
			seenTags[tag] = true
			chain = append(chain, failoverCandidate{
				ID:   owner.ID + "-fb-" + fr.ID,
				Name: failoverRemoteDisplayName(fr, idx),
				Tag:  tag,
			})
		}
	}

	appendInline(l)

	visited := map[string]bool{l.ID: true}
	cur := strings.TrimSpace(l.FailoverID)
	for cur != "" && len(chain) < 64 {
		if cur == "direct" {
			if !seenTags["direct"] {
				seenTags["direct"] = true
				chain = append(chain, failoverCandidate{ID: "direct", Name: "本机直连", Tag: "direct"})
			}
			break
		}
		if visited[cur] {
			break
		}
		target, ok := byID[cur]
		if !ok || !target.RemoteEnabled {
			break
		}
		trial := target
		if validateLandingRemote(&trial) != "" {
			break
		}
		visited[cur] = true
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
		}
		appendInline(target)
		cur = strings.TrimSpace(target.FailoverID)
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
	if c.SvcNaiveEnabled == "true" {
		add(c.NaivePort)
	}
	if c.SvcSSEnabled == "true" {
		add(c.SSPort)
	}
	if c.SvcAnyTLSEnabled == "true" {
		add(c.AnyTLSPort)
	}
	if c.SvcSocksEnabled == "true" {
		add(c.SocksPort)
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
	data, err := os.ReadFile(secretsPath)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || !strings.Contains(line, "=") {
			continue
		}
		kv := strings.SplitN(line, "=", 2)
		if strings.TrimSpace(kv[0]) == "SINGBOX_API_SECRET" {
			return secretValue(kv[1])
		}
	}
	return ""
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

type failoverManager struct {
	mu               sync.RWMutex
	trackers         map[string]*landingFailoverTracker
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

func (m *failoverManager) NotifyConfigChanged() {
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
	for _, l := range c.Landings {
		chain := resolveLandingFailoverChain(c, l)
		if len(chain) < 2 {
			continue
		}
		m.checkLanding(ctx, base, secret, l, chain, false)
	}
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
	m.checkLanding(ctx, m.apiBase(c), readSingBoxAPISecret(), *found, chain, true)
	return m.Snapshot(c, *found), nil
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
	var target *failoverCandidate
	for i := range chain {
		if chain[i].Tag == targetTag || chain[i].ID == targetTag {
			target = &chain[i]
			break
		}
	}
	if target == nil {
		return nil, errors.New("目标不在该落地的故障转移候选链中")
	}
	if m.singBoxActiveFn != nil && !m.singBoxActiveFn() {
		return nil, errors.New("sing-box 未运行")
	}
	base := m.apiBase(c)
	secret := readSingBoxAPISecret()
	if err := m.clashSelect(ctx, base, secret, landingSelectorTag(found.ID), target.Tag); err != nil {
		return nil, fmt.Errorf("切换出口失败: %w", err)
	}
	now := time.Now().Unix()
	m.mu.Lock()
	tr := m.getOrCreateLocked(found.ID, chain[0].Tag)
	tr.activeTag = target.Tag
	tr.failedOver = target.Tag != chain[0].Tag
	tr.allDown = false
	tr.switchedAt = now
	tr.lastCheck = now
	tr.failStreaks = map[string]int{}
	tr.recoverStreaks = map[string]int{}
	m.mu.Unlock()
	return m.Snapshot(c, *found), nil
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

func (m *failoverManager) checkLanding(ctx context.Context, base, secret string, l LandingService, chain []failoverCandidate, probeAll bool) {
	selTag := landingSelectorTag(l.ID)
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
		if tr, ok := m.trackers[l.ID]; ok && tr.activeTag != "" {
			activeTag = tr.activeTag
		}
		m.mu.RUnlock()
	}

	activeIdx, activeCand := candidateByTag(chain, activeTag)
	now := time.Now().Unix()

	m.mu.Lock()
	tr := m.getOrCreateLocked(l.ID, primary.Tag)
	tr.activeTag = activeTag
	tr.failedOver = activeTag != primary.Tag
	tr.cycle++
	cycle := tr.cycle
	m.mu.Unlock()

	probed := map[string]bool{}
	probeNode := func(cand failoverCandidate) (bool, int64, string) {
		probed[cand.Tag] = true
		ms, err := m.clashProbeDelay(ctx, base, secret, cand.Tag)
		if err == nil {
			m.mu.Lock()
			tr := m.getOrCreateLocked(l.ID, primary.Tag)
			tr.nodeStates[cand.Tag] = failoverNodeState{
				ID: cand.ID, Name: cand.Name, Tag: cand.Tag,
				Healthy: true, Checked: true, DelayMS: ms,
			}
			tr.failStreaks[cand.Tag] = 0
			m.mu.Unlock()
			return true, ms, ""
		}
		errMsg := err.Error()
		m.mu.Lock()
		tr := m.getOrCreateLocked(l.ID, primary.Tag)
		tr.nodeStates[cand.Tag] = failoverNodeState{
			ID: cand.ID, Name: cand.Name, Tag: cand.Tag,
			Healthy: false, Checked: true, LastError: errMsg,
		}
		tr.recoverStreaks[cand.Tag] = 0
		m.mu.Unlock()
		return false, 0, errMsg
	}

	probeDirect := func() {
		probed["direct"] = true
		m.mu.Lock()
		tr := m.getOrCreateLocked(l.ID, primary.Tag)
		tr.nodeStates["direct"] = failoverNodeState{
			ID: "direct", Name: "本机直连", Tag: "direct",
			Healthy: true, Checked: true,
		}
		m.mu.Unlock()
	}

	// probeRemaining 确保本次尚未探测的候选节点（主节点及全部备用节点）也被更新状态。
	probeRemaining := func() {
		for _, cand := range chain {
			if probed[cand.Tag] {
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
	if activeCand.Tag == "direct" {
		probeDirect()
	} else {
		ok, _, errMsg := probeNode(activeCand)
		activeHealthy = ok
		activeErr = errMsg
	}

	if !activeHealthy {
		m.mu.Lock()
		tr := m.getOrCreateLocked(l.ID, primary.Tag)
		tr.failStreaks[activeCand.Tag]++
		streak := tr.failStreaks[activeCand.Tag]
		tr.lastCheck = now
		m.mu.Unlock()

		if streak >= m.failThreshold {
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
				if ok, _, _ := probeNode(cand); ok {
					chosen = &cand
					break
				}
			}
			if chosen != nil {
				if err := m.clashSelect(ctx, base, secret, selTag, chosen.Tag); err != nil {
					log.Printf("failover: 切换 %s -> %s 失败: %v", selTag, chosen.Tag, err)
				} else {
					log.Printf("failover: 落地 #%s(%s) 自动故障转移 %s -> %s (%s)", l.ID, l.Name, activeCand.Name, chosen.Name, activeErr)
					m.mu.Lock()
					tr := m.getOrCreateLocked(l.ID, primary.Tag)
					tr.activeTag = chosen.Tag
					tr.failedOver = chosen.Tag != primary.Tag
					tr.allDown = false
					tr.switchedAt = now
					tr.lastCheck = now
					tr.failStreaks = map[string]int{}
					tr.recoverStreaks = map[string]int{}
					m.mu.Unlock()
					if m.notifySwitchFn != nil {
						m.notifySwitchFn(l, activeCand.Name, chosen.Name, activeErr)
					}
					return
				}
			} else {
				shouldAlert := false
				m.mu.Lock()
				tr := m.getOrCreateLocked(l.ID, primary.Tag)
				if !tr.allDown {
					tr.allDown = true
					shouldAlert = true
				}
				tr.lastCheck = now
				m.mu.Unlock()
				if shouldAlert {
					log.Printf("failover: 落地 #%s(%s) 全部候选出口不可用: %s", l.ID, l.Name, activeErr)
					if m.notifyAllDownFn != nil {
						m.notifyAllDownFn(l, activeErr)
					}
				}
				return
			}
		}
		return
	}

	// 当前节点健康，清除 allDown
	m.mu.Lock()
	tr = m.getOrCreateLocked(l.ID, primary.Tag)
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
			ok, ms, _ := probeNode(cand)
			if !ok {
				continue
			}
			m.mu.Lock()
			tr := m.getOrCreateLocked(l.ID, primary.Tag)
			tr.recoverStreaks[cand.Tag]++
			rStreak := tr.recoverStreaks[cand.Tag]
			m.mu.Unlock()
			if rStreak >= m.recoverThreshold {
				if err := m.clashSelect(ctx, base, secret, selTag, cand.Tag); err != nil {
					log.Printf("failover: 回切 %s -> %s 失败: %v", selTag, cand.Tag, err)
				} else {
					log.Printf("failover: 落地 #%s(%s) 已恢复回切 %s -> %s (%dms)", l.ID, l.Name, activeCand.Name, cand.Name, ms)
					m.mu.Lock()
					tr := m.getOrCreateLocked(l.ID, primary.Tag)
					tr.activeTag = cand.Tag
					tr.failedOver = cand.Tag != primary.Tag
					tr.switchedAt = now
					tr.lastCheck = now
					tr.recoverStreaks = map[string]int{}
					m.mu.Unlock()
					if m.notifyRecoverFn != nil {
						m.notifyRecoverFn(l, activeCand.Name, cand.Name, ms)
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

func (m *failoverManager) Snapshot(c Config, l LandingService) *failoverState {
	chain := resolveLandingFailoverChain(c, l)
	if len(chain) < 2 {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	tr := m.trackers[l.ID]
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
		LandingID:  l.ID,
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
			lastErr = err
			continue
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
