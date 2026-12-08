package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var (
	firewallMu        sync.Mutex
	fwLookPath        = exec.LookPath
	fwExec            = defaultFWExec
	fwSSHDConfigPaths = []string{"/etc/ssh/sshd_config"}
	fwSSHDConfigGlob  = "/etc/ssh/sshd_config.d/*.conf"
	procNetUDPPaths   = []string{"/proc/net/udp", "/proc/net/udp6"}
)

func defaultFWExec(name string, args ...string) (string, string, error) {
	c := command(name, args...)
	var stdout, stderr boundedBuffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	return stdout.String(), stderr.String(), err
}

func firewallAutoSyncEnabled(c Config) bool {
	return strings.ToLower(strings.TrimSpace(c.FirewallAutoSync)) != "false"
}

func firewallAutoCleanupEnabled(c Config) bool {
	return strings.ToLower(strings.TrimSpace(c.FirewallAutoCleanup)) != "false"
}

type fwPortProto struct {
	Port  int
	Proto string // "tcp" | "udp"
}

type fwRequiredPort struct {
	ID               string   `json:"id"`
	Kind             string   `json:"kind"` // "panel" | "caddy" | "service" | "landing"
	Name             string   `json:"name"`
	Port             int      `json:"port"`
	Protocols        []string `json:"protocols"`
	TCPListening     bool     `json:"tcp_listening"`
	UDPListening     bool     `json:"udp_listening"`
	FirewallAllowed  string   `json:"firewall_allowed"` // "yes" | "partial" | "no" | "unrestricted" | "unknown"
	MissingProtocols []string `json:"missing_protocols"`
}

type fwRule struct {
	ID        string `json:"id"`
	Port      string `json:"port"`
	PortStart int    `json:"port_start,omitempty"`
	PortEnd   int    `json:"port_end,omitempty"`
	Proto     string `json:"proto"`     // "tcp" | "udp" | "any"
	Action    string `json:"action"`    // "allow" | "deny" | "reject" | "limit"
	Direction string `json:"direction"` // "in" | "out" | "fwd"
	Source    string `json:"source"`
	IPv6      bool   `json:"ipv6"`
	Comment   string `json:"comment"`
	Managed   bool   `json:"managed"`
	Protected bool   `json:"protected"`
	Raw       string `json:"raw"`
	// 后端定位信息（不暴露给前端删除凭空伪造，仅用于匹配）
	ruleNum int
	handle  string
	family  string
	table   string
	chain   string
}

type fwNFTChain struct {
	Family          string
	Table           string
	Chain           string
	Policy          string
	FirstDropHandle string
	HasDropRule     bool
}

type fwHostCmdGroup struct {
	Tool     string `json:"tool"`
	Label    string `json:"label"`
	Commands string `json:"commands"`
}

type fwSnapshot struct {
	OK             bool             `json:"ok"`
	DeployMode     string           `json:"deploy_mode"`
	Supported      bool             `json:"supported"`
	Backend        string           `json:"backend"` // "ufw" | "firewalld" | "nftables" | "iptables" | "none" | "docker-host"
	BackendName    string           `json:"backend_name"`
	Active         bool             `json:"active"`
	Enforcing      bool             `json:"enforcing"`
	DefaultPolicy  string           `json:"default_policy"` // "deny" | "accept" | "unknown"
	AutoSync       bool             `json:"auto_sync"`
	AutoCleanup    bool             `json:"auto_cleanup"`
	ProtectedPorts []int            `json:"protected_ports"`
	RequiredPorts  []fwRequiredPort `json:"required_ports"`
	Rules          []fwRule         `json:"rules"`
	RawRuleset     string           `json:"raw_ruleset"`
	Summary        string           `json:"summary"`
	Hint           string           `json:"hint"`
	MissingCount   int              `json:"missing_count"`
	HostCommands   []fwHostCmdGroup `json:"host_commands,omitempty"`
	nftChain       *fwNFTChain
	iptDropLine    int
	ipt6Active     bool
	ipt6DropLine   int
}

type fwSyncSummary struct {
	Backend string   `json:"backend"`
	Skipped bool     `json:"skipped"`
	Opened  []string `json:"opened,omitempty"`
	Removed []string `json:"removed,omitempty"`
	Errors  []string `json:"errors,omitempty"`
	Msg     string   `json:"msg"`
}

// listeningPortsSnapshot 一次扫描 /proc/net/{tcp,tcp6,udp,udp6}，零子进程获取所有监听端口。
func listeningPortsSnapshot() (map[int]bool, map[int]bool) {
	tcpSet := map[int]bool{}
	udpSet := map[int]bool{}
	parseProc := func(paths []string, wantState string, dst map[int]bool) bool {
		readAny := false
		for _, p := range paths {
			f, err := os.Open(p)
			if err != nil {
				continue
			}
			readAny = true
			sc := bufio.NewScanner(f)
			sc.Scan() // 跳过表头
			for sc.Scan() {
				fields := strings.Fields(sc.Text())
				if len(fields) < 4 {
					continue
				}
				if wantState != "" && !strings.EqualFold(fields[3], wantState) {
					continue
				}
				colon := strings.LastIndexByte(fields[1], ':')
				if colon < 0 {
					continue
				}
				if port, err := strconv.ParseInt(fields[1][colon+1:], 16, 32); err == nil && port > 0 && port <= 65535 {
					dst[int(port)] = true
				}
			}
			_ = f.Close()
		}
		return readAny
	}
	if !parseProc(procNetTCPPaths, "0A", tcpSet) {
		if out, _, err := fwExec("ss", "-tln"); err == nil {
			parseSSPorts(out, tcpSet)
		}
	}
	if !parseProc(procNetUDPPaths, "07", udpSet) {
		if out, _, err := fwExec("ss", "-uln"); err == nil {
			parseSSPorts(out, udpSet)
		}
	}
	return tcpSet, udpSet
}

func parseSSPorts(out string, dst map[int]bool) {
	for i, line := range strings.Split(out, "\n") {
		if i == 0 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		local := fields[3]
		colon := strings.LastIndexByte(local, ':')
		if colon < 0 {
			continue
		}
		if p, err := strconv.Atoi(local[colon+1:]); err == nil && validPort(p) {
			dst[p] = true
		}
	}
}

func protectedFirewallPorts(c Config) []int {
	set := map[int]bool{22: true}
	if validPort(c.PanelPort) {
		set[c.PanelPort] = true
	}
	paths := append([]string{}, fwSSHDConfigPaths...)
	if fwSSHDConfigGlob != "" {
		if matches, err := filepath.Glob(fwSSHDConfigGlob); err == nil {
			paths = append(paths, matches...)
		}
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) >= 2 && strings.EqualFold(fields[0], "Port") {
				if port, err := strconv.Atoi(fields[1]); err == nil && validPort(port) {
					set[port] = true
				}
			}
		}
	}
	out := make([]int, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

func isProtectedPort(port int, protected []int) bool {
	for _, p := range protected {
		if p == port {
			return true
		}
	}
	return false
}

func serviceProtocols(svcType string) []string {
	switch strings.ToLower(strings.TrimSpace(svcType)) {
	case "ss", "naive", "socks":
		return []string{"tcp", "udp"}
	default:
		return []string{"tcp"}
	}
}

func requiredFirewallPorts(c Config) []fwRequiredPort {
	out := []fwRequiredPort{}
	if validPort(c.PanelPort) {
		out = append(out, fwRequiredPort{
			ID:        "panel",
			Kind:      "panel",
			Name:      "管理面板",
			Port:      c.PanelPort,
			Protocols: []string{"tcp"},
		})
	}
	if c.CaddyEnable == "true" {
		out = append(out,
			fwRequiredPort{
				ID:        "caddy-80",
				Kind:      "caddy",
				Name:      "HTTP 跳转 (:80)",
				Port:      80,
				Protocols: []string{"tcp"},
			},
			fwRequiredPort{
				ID:        "caddy-443",
				Kind:      "caddy",
				Name:      "HTTPS 伪装站 (:443)",
				Port:      443,
				Protocols: []string{"tcp", "udp"},
			},
		)
	}
	for _, s := range effectiveServices(c) {
		if !s.Enabled || !validPort(s.Port) {
			continue
		}
		name := s.Name
		protoName := defaultServiceName(s.Type)
		if name == "" {
			name = protoName
		} else if !strings.EqualFold(name, protoName) {
			name = name + " · " + protoName
		}
		out = append(out, fwRequiredPort{
			ID:        "svc-" + s.ID,
			Kind:      "service",
			Name:      name,
			Port:      s.Port,
			Protocols: serviceProtocols(s.Type),
		})
	}
	for _, l := range c.Landings {
		if !l.Enabled || !validPort(l.Port) {
			continue
		}
		name := strings.TrimSpace(l.Name)
		if name == "" {
			name = "落地 #" + l.ID
		}
		out = append(out, fwRequiredPort{
			ID:        "landing-" + l.ID,
			Kind:      "landing",
			Name:      "落地 · " + name,
			Port:      l.Port,
			Protocols: []string{"tcp"},
		})
	}
	return out
}

func requiredPortProtoSet(c Config) map[fwPortProto]bool {
	set := map[fwPortProto]bool{}
	for _, req := range requiredFirewallPorts(c) {
		for _, proto := range req.Protocols {
			set[fwPortProto{Port: req.Port, Proto: proto}] = true
		}
	}
	return set
}

func buildDockerHostFirewallCommands(reqs []fwRequiredPort) []fwHostCmdGroup {
	if len(reqs) == 0 {
		return nil
	}
	var ufwLines, fwLines, nftLines []string
	seen := map[fwPortProto]bool{}
	for _, req := range reqs {
		for _, proto := range req.Protocols {
			key := fwPortProto{Port: req.Port, Proto: proto}
			if seen[key] {
				continue
			}
			seen[key] = true
			ufwLines = append(ufwLines, fmt.Sprintf("ufw allow %d/%s comment ansgo", req.Port, proto))
			fwLines = append(fwLines, fmt.Sprintf("firewall-cmd --permanent --add-port=%d/%s", req.Port, proto))
			nftLines = append(nftLines, fmt.Sprintf("nft add rule inet filter input %s dport %d accept comment ansgo", proto, req.Port))
		}
	}
	if len(fwLines) > 0 {
		fwLines = append(fwLines, "firewall-cmd --reload")
	}
	return []fwHostCmdGroup{
		{Tool: "ufw", Label: "UFW（Ubuntu / Debian）", Commands: strings.Join(ufwLines, "\n")},
		{Tool: "firewalld", Label: "firewalld（CentOS / Rocky / Alma）", Commands: strings.Join(fwLines, "\n")},
		{Tool: "nftables", Label: "nftables（Debian / 通用）", Commands: strings.Join(nftLines, "\n")},
	}
}

func sanitizeFWComment(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "ansgo"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
			if b.Len() >= 32 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return "ansgo"
	}
	return b.String()
}

var (
	reUFWDefault = regexp.MustCompile(`(?i)Default:\s*(\w+)\s*\(incoming\)`)
	reUFWNumLine = regexp.MustCompile(`^\[\s*(\d+)\]\s+(.+)$`)
	reUFWPortTok = regexp.MustCompile(`^(\d+(?:[:,-]\d+)*)(?:/(tcp|udp))?$`)
	reUFWAction  = regexp.MustCompile(`\s+(ALLOW|DENY|REJECT|LIMIT)\s+(IN|OUT|FWD)\s+(.*)$`)
	reNFTTable   = regexp.MustCompile(`^table\s+(\w+)\s+([^\s{]+)\s*\{`)
	reNFTChain   = regexp.MustCompile(`^chain\s+([^\s{]+)\s*\{`)
	reNFTHookIn  = regexp.MustCompile(`type\s+filter\s+hook\s+input\b`)
	reNFTPolicy  = regexp.MustCompile(`\bpolicy\s+(accept|drop)\b`)
	reNFTDrop    = regexp.MustCompile(`\b(drop|reject)\b`)
	reNFTAccept  = regexp.MustCompile(`\baccept\b`)
	reNFTHandle  = regexp.MustCompile(`#\s*handle\s+(\d+)`)
	reNFTComment = regexp.MustCompile(`comment\s+"([^"]+)"`)
	reNFTDport   = regexp.MustCompile(`\b(tcp|udp|th)\s+dport\s+(\{[^}]+\}|\d+(?:-\d+)?)`)
	reNFTL4Set   = regexp.MustCompile(`\bmeta\s+l4proto\s+\{([^}]+)\}`)
	reIPTComment = regexp.MustCompile(`--comment\s+(?:"([^"]+)"|(\S+))`)
	reIPTDport   = regexp.MustCompile(`--(?:dport|dports)\s+([0-9,:]+)`)
	reIPTProto   = regexp.MustCompile(`(?:\s|^)-p\s+(tcp|udp|all)\b`)
)

func wellKnownServicePorts(svc string) []fwPortProto {
	switch strings.ToLower(strings.TrimSpace(svc)) {
	case "ssh", "openssh":
		return []fwPortProto{{22, "tcp"}}
	case "http", "www":
		return []fwPortProto{{80, "tcp"}}
	case "https":
		return []fwPortProto{{443, "tcp"}, {443, "udp"}}
	case "http3":
		return []fwPortProto{{443, "udp"}}
	case "nginx full", "apache full":
		return []fwPortProto{{80, "tcp"}, {443, "tcp"}}
	case "nginx http", "apache":
		return []fwPortProto{{80, "tcp"}}
	case "nginx https", "apache secure":
		return []fwPortProto{{443, "tcp"}}
	case "dns":
		return []fwPortProto{{53, "tcp"}, {53, "udp"}}
	}
	return nil
}

func parsePortRangeExpr(expr string) (int, int) {
	expr = strings.TrimSpace(expr)
	sep := ""
	if strings.Contains(expr, ":") {
		sep = ":"
	} else if strings.Contains(expr, "-") {
		sep = "-"
	}
	if sep != "" {
		parts := strings.SplitN(expr, sep, 2)
		a, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		b, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 == nil && err2 == nil && validPort(a) && validPort(b) && a <= b {
			return a, b
		}
		return 0, 0
	}
	if p, err := strconv.Atoi(expr); err == nil && validPort(p) {
		return p, p
	}
	return 0, 0
}

func ruleMatchesPortProto(r fwRule, port int, proto string) bool {
	if r.Action != "allow" || (r.Direction != "" && r.Direction != "in") {
		return false
	}
	if r.Proto != "any" && r.Proto != "both" && r.Proto != proto {
		return false
	}
	if r.PortStart > 0 && r.PortEnd >= r.PortStart {
		return port >= r.PortStart && port <= r.PortEnd
	}
	for _, seg := range strings.Split(r.Port, ",") {
		a, b := parsePortRangeExpr(seg)
		if a > 0 && port >= a && port <= b {
			return true
		}
	}
	return false
}

func markProtectedRules(rules []fwRule, protected []int) {
	for i := range rules {
		for _, p := range protected {
			if ruleMatchesPortProto(rules[i], p, "tcp") || ruleMatchesPortProto(rules[i], p, "udp") {
				rules[i].Protected = true
				break
			}
		}
	}
}

func parseUFW(verboseOut, numberedOut string, protected []int) (defaultPolicy string, rules []fwRule) {
	defaultPolicy = "deny"
	if m := reUFWDefault.FindStringSubmatch(verboseOut); len(m) >= 2 {
		p := strings.ToLower(m[1])
		if p == "allow" {
			defaultPolicy = "accept"
		} else {
			defaultPolicy = "deny"
		}
	}
	rules = []fwRule{}
	for _, rawLine := range strings.Split(numberedOut, "\n") {
		line := strings.TrimSpace(rawLine)
		m := reUFWNumLine.FindStringSubmatch(line)
		if len(m) < 3 {
			continue
		}
		num, _ := strconv.Atoi(m[1])
		rest := m[2]
		comment := ""
		if idx := strings.Index(rest, " # "); idx >= 0 {
			comment = strings.TrimSpace(rest[idx+3:])
			rest = strings.TrimSpace(rest[:idx])
		}
		// 拆分 ALLOW/DENY/REJECT/LIMIT + IN/OUT/FWD
		am := reUFWAction.FindStringSubmatchIndex(rest)
		if am == nil {
			continue
		}
		toPart := strings.TrimSpace(rest[:am[0]])
		action := strings.ToLower(rest[am[2]:am[3]])
		dir := strings.ToLower(rest[am[4]:am[5]])
		fromPart := strings.TrimSpace(rest[am[6]:am[7]])
		isV6 := strings.Contains(toPart, "(v6)") || strings.Contains(fromPart, "(v6)")
		cleanTo := strings.TrimSpace(strings.ReplaceAll(toPart, "(v6)", ""))
		cleanFrom := strings.TrimSpace(strings.ReplaceAll(fromPart, "(v6)", ""))
		if cleanFrom == "" {
			cleanFrom = "Anywhere"
		}
		managed := strings.Contains(strings.ToLower(comment), "ansgo")

		if pm := reUFWPortTok.FindStringSubmatch(cleanTo); len(pm) >= 2 {
			portExpr := pm[1]
			proto := strings.ToLower(pm[2])
			if proto == "" {
				proto = "any"
			}
			ps, pe := parsePortRangeExpr(portExpr)
			rules = append(rules, fwRule{
				ID:        fmt.Sprintf("ufw:%d", num),
				Port:      portExpr,
				PortStart: ps,
				PortEnd:   pe,
				Proto:     proto,
				Action:    action,
				Direction: dir,
				Source:    cleanFrom,
				IPv6:      isV6,
				Comment:   comment,
				Managed:   managed,
				Raw:       line,
				ruleNum:   num,
			})
		} else if svcPorts := wellKnownServicePorts(cleanTo); len(svcPorts) > 0 {
			for idx, sp := range svcPorts {
				rules = append(rules, fwRule{
					ID:        fmt.Sprintf("ufw:%d:%d", num, idx),
					Port:      strconv.Itoa(sp.Port),
					PortStart: sp.Port,
					PortEnd:   sp.Port,
					Proto:     sp.Proto,
					Action:    action,
					Direction: dir,
					Source:    cleanFrom,
					IPv6:      isV6,
					Comment:   strings.TrimSpace(cleanTo + " " + comment),
					Managed:   managed,
					Raw:       line,
					ruleNum:   num,
				})
			}
		} else {
			rules = append(rules, fwRule{
				ID:        fmt.Sprintf("ufw:%d", num),
				Port:      cleanTo,
				Proto:     "any",
				Action:    action,
				Direction: dir,
				Source:    cleanFrom,
				IPv6:      isV6,
				Comment:   comment,
				Managed:   managed,
				Raw:       line,
				ruleNum:   num,
			})
		}
	}
	markProtectedRules(rules, protected)
	return defaultPolicy, rules
}

func parseFirewalld(listAllOut string, protected []int) (defaultPolicy string, rules []fwRule) {
	defaultPolicy = "deny"
	rules = []fwRule{}
	for _, rawLine := range strings.Split(listAllOut, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "target:") {
			t := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "target:")))
			if t == "ACCEPT" {
				defaultPolicy = "accept"
			} else {
				defaultPolicy = "deny"
			}
		} else if strings.HasPrefix(line, "ports:") {
			for _, tok := range strings.Fields(strings.TrimPrefix(line, "ports:")) {
				parts := strings.SplitN(tok, "/", 2)
				if len(parts) != 2 {
					continue
				}
				ps, pe := parsePortRangeExpr(parts[0])
				proto := strings.ToLower(parts[1])
				rules = append(rules, fwRule{
					ID:        "firewalld:" + tok,
					Port:      parts[0],
					PortStart: ps,
					PortEnd:   pe,
					Proto:     proto,
					Action:    "allow",
					Direction: "in",
					Source:    "Anywhere",
					Comment:   "firewalld port",
					Raw:       "port " + tok,
				})
			}
		} else if strings.HasPrefix(line, "services:") {
			for _, svc := range strings.Fields(strings.TrimPrefix(line, "services:")) {
				if svcPorts := wellKnownServicePorts(svc); len(svcPorts) > 0 {
					for _, sp := range svcPorts {
						rules = append(rules, fwRule{
							ID:        fmt.Sprintf("firewalld:svc:%s:%d/%s", svc, sp.Port, sp.Proto),
							Port:      strconv.Itoa(sp.Port),
							PortStart: sp.Port,
							PortEnd:   sp.Port,
							Proto:     sp.Proto,
							Action:    "allow",
							Direction: "in",
							Source:    "Anywhere",
							Comment:   "service:" + svc,
							Raw:       "service " + svc,
						})
					}
				}
			}
		}
	}
	markProtectedRules(rules, protected)
	return defaultPolicy, rules
}

func parseNFTables(ruleset string, protected []int) (*fwNFTChain, []fwRule) {
	var chosen *fwNFTChain
	var curFamily, curTable, curChain string
	var curIsInput bool
	var curPolicy string
	var curHasDrop bool
	var curFirstDropHandle string
	rules := []fwRule{}

	flushChain := func() {
		if !curIsInput || curTable == "" || curChain == "" {
			return
		}
		cand := &fwNFTChain{
			Family:          curFamily,
			Table:           curTable,
			Chain:           curChain,
			Policy:          curPolicy,
			FirstDropHandle: curFirstDropHandle,
			HasDropRule:     curHasDrop,
		}
		// 优先选择 enforcing（policy drop 或有显式 drop/reject）的 inet filter input 链
		if chosen == nil {
			chosen = cand
		} else {
			candEnf := cand.Policy == "drop" || cand.HasDropRule
			chosenEnf := chosen.Policy == "drop" || chosen.HasDropRule
			if (candEnf && !chosenEnf) || (candEnf == chosenEnf && cand.Family == "inet" && chosen.Family != "inet") {
				chosen = cand
			}
		}
	}

	braceDepth := 0
	for _, rawLine := range strings.Split(ruleset, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if m := reNFTTable.FindStringSubmatch(line); len(m) >= 3 && braceDepth == 0 {
			curFamily, curTable = m[1], m[2]
			curChain, curIsInput, curPolicy, curHasDrop, curFirstDropHandle = "", false, "accept", false, ""
		} else if m := reNFTChain.FindStringSubmatch(line); len(m) >= 2 && braceDepth == 1 {
			curChain = m[1]
			curIsInput, curPolicy, curHasDrop, curFirstDropHandle = false, "accept", false, ""
		} else if braceDepth >= 2 && curChain != "" {
			if reNFTHookIn.MatchString(line) {
				curIsInput = true
				if pm := reNFTPolicy.FindStringSubmatch(line); len(pm) >= 2 {
					curPolicy = strings.ToLower(pm[1])
				}
			} else if curIsInput {
				handle := ""
				if hm := reNFTHandle.FindStringSubmatch(line); len(hm) >= 2 {
					handle = hm[1]
				}
				comment := ""
				if cm := reNFTComment.FindStringSubmatch(line); len(cm) >= 2 {
					comment = cm[1]
				}
				managed := strings.Contains(strings.ToLower(comment), "ansgo")
				isDrop := reNFTDrop.MatchString(line)
				isAccept := reNFTAccept.MatchString(line)
				if isDrop && !isAccept {
					curHasDrop = true
					if curFirstDropHandle == "" && handle != "" {
						curFirstDropHandle = handle
					}
				}
				if isAccept {
					if dm := reNFTDport.FindStringSubmatch(line); len(dm) >= 3 {
						l4 := dm[1]
						rawPorts := strings.Trim(dm[2], "{}")
						protos := []string{l4}
						if l4 == "th" {
							if l4m := reNFTL4Set.FindStringSubmatch(line); len(l4m) >= 2 {
								protos = nil
								for _, p := range strings.Split(l4m[1], ",") {
									p = strings.TrimSpace(p)
									if p == "tcp" || p == "udp" {
										protos = append(protos, p)
									}
								}
							}
							if len(protos) == 0 {
								protos = []string{"any"}
							}
						}
						for _, seg := range strings.Split(rawPorts, ",") {
							seg = strings.TrimSpace(seg)
							ps, pe := parsePortRangeExpr(seg)
							if ps <= 0 {
								continue
							}
							for _, pr := range protos {
								rules = append(rules, fwRule{
									ID:        fmt.Sprintf("nft:%s:%s:%s:%s:%s", curFamily, curTable, curChain, handle, seg),
									Port:      seg,
									PortStart: ps,
									PortEnd:   pe,
									Proto:     pr,
									Action:    "allow",
									Direction: "in",
									Source:    "Anywhere",
									IPv6:      curFamily == "ip6",
									Comment:   comment,
									Managed:   managed,
									Raw:       line,
									handle:    handle,
									family:    curFamily,
									table:     curTable,
									chain:     curChain,
								})
							}
						}
					}
				}
			}
		}

		opens := strings.Count(line, "{")
		closes := strings.Count(line, "}")
		braceDepth += opens - closes
		if braceDepth < 0 {
			braceDepth = 0
		}
		if closes > 0 && braceDepth <= 1 && curChain != "" {
			flushChain()
			curChain = ""
			curIsInput = false
		}
		if closes > 0 && braceDepth == 0 {
			curFamily, curTable = "", ""
		}
	}
	markProtectedRules(rules, protected)
	return chosen, rules
}

func parseIPTables(iptOut string, ipv6 bool, protected []int) (defaultPolicy string, hasDrop bool, dropLine int, rules []fwRule) {
	defaultPolicy = "accept"
	rules = []fwRule{}
	ruleIdx := 0
	for _, rawLine := range strings.Split(iptOut, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "-P INPUT ") {
			p := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "-P INPUT ")))
			if p == "DROP" || p == "REJECT" {
				defaultPolicy = "deny"
			} else {
				defaultPolicy = "accept"
			}
			continue
		}
		if !strings.HasPrefix(line, "-A INPUT ") {
			continue
		}
		ruleIdx++
		if strings.Contains(line, "-j DROP") || strings.Contains(line, "-j REJECT") {
			hasDrop = true
			if dropLine == 0 {
				dropLine = ruleIdx
			}
			continue
		}
		if !strings.Contains(line, "-j ACCEPT") {
			continue
		}
		pm := reIPTProto.FindStringSubmatch(line)
		dm := reIPTDport.FindStringSubmatch(line)
		if len(dm) < 2 {
			continue
		}
		proto := "any"
		if len(pm) >= 2 && pm[1] != "all" {
			proto = pm[1]
		}
		comment := ""
		if cm := reIPTComment.FindStringSubmatch(line); len(cm) >= 2 {
			comment = firstNonEmpty(cm[1], cm[2])
		}
		managed := strings.Contains(strings.ToLower(comment), "ansgo")
		for _, seg := range strings.Split(dm[1], ",") {
			seg = strings.TrimSpace(seg)
			ps, pe := parsePortRangeExpr(seg)
			if ps <= 0 {
				continue
			}
			rules = append(rules, fwRule{
				ID:        fmt.Sprintf("ipt%s:%d:%s/%s", map[bool]string{true: "6", false: "4"}[ipv6], ruleIdx, seg, proto),
				Port:      seg,
				PortStart: ps,
				PortEnd:   pe,
				Proto:     proto,
				Action:    "allow",
				Direction: "in",
				Source:    "Anywhere",
				IPv6:      ipv6,
				Comment:   comment,
				Managed:   managed,
				Raw:       line,
				ruleNum:   ruleIdx,
			})
		}
	}
	markProtectedRules(rules, protected)
	return defaultPolicy, hasDrop, dropLine, rules
}

func reconcileRequiredPorts(reqs []fwRequiredPort, tcpListen, udpListen map[int]bool, rules []fwRule, enforcing, supported bool) ([]fwRequiredPort, int) {
	missingCount := 0
	out := make([]fwRequiredPort, len(reqs))
	for i, req := range reqs {
		req.TCPListening = tcpListen[req.Port]
		req.UDPListening = udpListen[req.Port]
		req.MissingProtocols = []string{}
		if !supported {
			req.FirewallAllowed = "unknown"
		} else if !enforcing {
			req.FirewallAllowed = "unrestricted"
		} else {
			allowedCnt := 0
			for _, proto := range req.Protocols {
				matched := false
				for _, r := range rules {
					if ruleMatchesPortProto(r, req.Port, proto) {
						matched = true
						break
					}
				}
				if matched {
					allowedCnt++
				} else {
					req.MissingProtocols = append(req.MissingProtocols, proto)
				}
			}
			if allowedCnt == len(req.Protocols) {
				req.FirewallAllowed = "yes"
			} else if allowedCnt > 0 {
				req.FirewallAllowed = "partial"
				missingCount++
			} else {
				req.FirewallAllowed = "no"
				missingCount++
			}
		}
		out[i] = req
	}
	return out, missingCount
}

func inspectFirewallState(c Config) fwSnapshot {
	reqs := requiredFirewallPorts(c)
	protected := protectedFirewallPorts(c)
	tcpListen, udpListen := listeningPortsSnapshot()

	if isDockerMode() {
		reconciled, _ := reconcileRequiredPorts(reqs, tcpListen, udpListen, nil, false, false)
		return fwSnapshot{
			OK:             true,
			DeployMode:     "docker",
			Supported:      false,
			Backend:        "docker-host",
			BackendName:    "Docker 宿主机网络",
			Active:         false,
			Enforcing:      false,
			DefaultPolicy:  "unknown",
			AutoSync:       false,
			AutoCleanup:    false,
			ProtectedPorts: protected,
			RequiredPorts:  reconciled,
			Rules:          []fwRule{},
			Summary:        "Docker 容器使用 host 网络，防火墙由宿主机管理；下方展示容器内实时端口监听状态与宿主机放行命令。",
			Hint:           "请在宿主机 SSH 检查 UFW / firewalld / nftables 及云服务商安全组是否已放行下方所需端口。",
			HostCommands:   buildDockerHostFirewallCommands(reconciled),
		}
	}

	snap := fwSnapshot{
		OK:             true,
		DeployMode:     "metal",
		Supported:      true,
		Backend:        "none",
		BackendName:    "未启用（默认全放行）",
		Active:         false,
		Enforcing:      false,
		DefaultPolicy:  "accept",
		AutoSync:       firewallAutoSyncEnabled(c),
		AutoCleanup:    firewallAutoCleanupEnabled(c),
		ProtectedPorts: protected,
		Rules:          []fwRule{},
		Hint:           "若本机防火墙已放行或未启用但外部仍无法连接，请检查云服务商控制台的安全组 / 外部防火墙。",
	}

	var installedInactive []string

	// 1. UFW
	if _, err := fwLookPath("ufw"); err == nil {
		if verb, _, err := fwExec("ufw", "status", "verbose"); err == nil {
			if strings.Contains(strings.ToLower(verb), "status: active") {
				numOut, _, _ := fwExec("ufw", "status", "numbered")
				defPol, rules := parseUFW(verb, numOut, protected)
				snap.Backend = "ufw"
				snap.BackendName = "UFW"
				snap.Active = true
				snap.DefaultPolicy = defPol
				snap.Enforcing = defPol != "accept"
				snap.Rules = rules
				snap.RawRuleset = strings.TrimSpace(verb + "\n\n" + numOut)
			} else {
				installedInactive = append(installedInactive, "UFW")
			}
		}
	}

	// 2. firewalld
	if snap.Backend == "none" {
		if _, err := fwLookPath("firewall-cmd"); err == nil {
			if st, _, err := fwExec("firewall-cmd", "--state"); err == nil && strings.TrimSpace(st) == "running" {
				allOut, _, _ := fwExec("firewall-cmd", "--list-all")
				defPol, rules := parseFirewalld(allOut, protected)
				snap.Backend = "firewalld"
				snap.BackendName = "firewalld"
				snap.Active = true
				snap.DefaultPolicy = defPol
				snap.Enforcing = defPol != "accept"
				snap.Rules = rules
				snap.RawRuleset = strings.TrimSpace(allOut)
			} else {
				installedInactive = append(installedInactive, "firewalld")
			}
		}
	}

	// 3. nftables
	var nftChainFound *fwNFTChain
	var nftRulesFound []fwRule
	var nftRaw string
	if snap.Backend == "none" {
		if _, err := fwLookPath("nft"); err == nil {
			if out, _, err := fwExec("nft", "-a", "list", "ruleset"); err == nil {
				nftRaw = strings.TrimSpace(out)
				if nftRaw != "" {
					nftChainFound, nftRulesFound = parseNFTables(nftRaw, protected)
					if nftChainFound != nil && (nftChainFound.Policy == "drop" || nftChainFound.HasDropRule) {
						snap.Backend = "nftables"
						snap.BackendName = "nftables"
						snap.Active = true
						snap.Enforcing = true
						snap.DefaultPolicy = map[bool]string{true: "deny", false: "accept"}[nftChainFound.Policy == "drop"]
						snap.Rules = nftRulesFound
						snap.RawRuleset = nftRaw
						snap.nftChain = nftChainFound
					}
				}
			}
		}
	}

	// 4. iptables / ip6tables
	if snap.Backend == "none" {
		if _, err := fwLookPath("iptables"); err == nil {
			if out4, _, err := fwExec("iptables", "-S", "INPUT"); err == nil {
				defPol, hasDrop, dropLine, rules4 := parseIPTables(out4, false, protected)
				rawParts := []string{"# IPv4 (iptables -S INPUT)\n" + strings.TrimSpace(out4)}
				allRules := append([]fwRule{}, rules4...)
				var ipt6Active bool
				var ipt6DropLine int
				if _, err6 := fwLookPath("ip6tables"); err6 == nil {
					if out6, _, err6 := fwExec("ip6tables", "-S", "INPUT"); err6 == nil {
						p6, hd6, dl6, rules6 := parseIPTables(out6, true, protected)
						rawParts = append(rawParts, "# IPv6 (ip6tables -S INPUT)\n"+strings.TrimSpace(out6))
						allRules = append(allRules, rules6...)
						if p6 == "deny" || hd6 {
							ipt6Active = true
							ipt6DropLine = dl6
						}
					}
				}
				enforcing := defPol == "deny" || hasDrop || ipt6Active
				if enforcing || len(allRules) > 0 {
					snap.Backend = "iptables"
					snap.BackendName = "iptables"
					snap.Active = enforcing
					snap.Enforcing = enforcing
					snap.DefaultPolicy = defPol
					snap.Rules = allRules
					snap.RawRuleset = strings.Join(rawParts, "\n\n")
					snap.iptDropLine = dropLine
					snap.ipt6Active = ipt6Active
					snap.ipt6DropLine = ipt6DropLine
				}
			}
		}
	}

	// 5. 若无任何限制性防火墙但 nftables 有 accept input 链（含显式规则），展示 nftables 信息但不标为强制拦截
	if snap.Backend == "none" && nftChainFound != nil {
		snap.Backend = "nftables"
		snap.BackendName = "nftables（默认全放行）"
		snap.Active = false
		snap.Enforcing = false
		snap.DefaultPolicy = "accept"
		snap.Rules = nftRulesFound
		snap.RawRuleset = nftRaw
		snap.nftChain = nftChainFound
	}

	snap.RequiredPorts, snap.MissingCount = reconcileRequiredPorts(reqs, tcpListen, udpListen, snap.Rules, snap.Enforcing, true)

	// 生成人类可读摘要
	if !snap.Enforcing {
		if len(installedInactive) > 0 {
			snap.Summary = fmt.Sprintf("检测到 %s 未启用，当前本机入站默认全放行（共监测 %d 个 ANS-GO 所需端口）", strings.Join(installedInactive, "/"), len(snap.RequiredPorts))
		} else {
			snap.Summary = fmt.Sprintf("未检测到启用中的限制性本机防火墙，入站默认全放行（共监测 %d 个 ANS-GO 所需端口）", len(snap.RequiredPorts))
		}
	} else {
		okCnt := len(snap.RequiredPorts) - snap.MissingCount
		polLabel := "默认拒绝入站"
		if snap.DefaultPolicy == "accept" {
			polLabel = "含显式拦截规则"
		}
		if snap.MissingCount == 0 {
			snap.Summary = fmt.Sprintf("%s 运行中（%s）；%d/%d 个所需端口均已放行", snap.BackendName, polLabel, okCnt, len(snap.RequiredPorts))
		} else {
			snap.Summary = fmt.Sprintf("%s 运行中（%s）；%d/%d 个所需端口未放行，建议点击「一键同步」", snap.BackendName, polLabel, snap.MissingCount, len(snap.RequiredPorts))
		}
	}
	return snap
}

func openFirewallPortOnSnap(snap fwSnapshot, port int, proto, comment string) error {
	if !validPort(port) {
		return fmt.Errorf("端口非法（1-65535）")
	}
	proto = strings.ToLower(strings.TrimSpace(proto))
	if proto != "tcp" && proto != "udp" {
		return fmt.Errorf("协议必须为 tcp 或 udp")
	}
	comment = sanitizeFWComment(comment)
	for _, r := range snap.Rules {
		if ruleMatchesPortProto(r, port, proto) {
			return nil // 已放行，幂等跳过
		}
	}
	portStr := strconv.Itoa(port)
	switch snap.Backend {
	case "ufw":
		out, errOut, err := fwExec("ufw", "allow", portStr+"/"+proto, "comment", comment)
		if err != nil {
			return fmt.Errorf("ufw 放行 %d/%s 失败: %v (%s)", port, proto, err, strings.TrimSpace(out+" "+errOut))
		}
		return nil
	case "firewalld":
		if out, errOut, err := fwExec("firewall-cmd", "--add-port="+portStr+"/"+proto); err != nil {
			return fmt.Errorf("firewalld 运行时放行 %d/%s 失败: %v (%s)", port, proto, err, strings.TrimSpace(out+" "+errOut))
		}
		if out, errOut, err := fwExec("firewall-cmd", "--permanent", "--add-port="+portStr+"/"+proto); err != nil {
			return fmt.Errorf("firewalld 持久化放行 %d/%s 失败: %v (%s)", port, proto, err, strings.TrimSpace(out+" "+errOut))
		}
		return nil
	case "nftables":
		ch := snap.nftChain
		if ch == nil {
			ch = &fwNFTChain{Family: "inet", Table: "filter", Chain: "input"}
		}
		var args []string
		if ch.FirstDropHandle != "" {
			args = []string{"insert", "rule", ch.Family, ch.Table, ch.Chain, "position", ch.FirstDropHandle, proto, "dport", portStr, "accept", "comment", comment}
		} else {
			args = []string{"add", "rule", ch.Family, ch.Table, ch.Chain, proto, "dport", portStr, "accept", "comment", comment}
		}
		if out, errOut, err := fwExec("nft", args...); err != nil {
			return fmt.Errorf("nft 放行 %d/%s 失败: %v (%s)", port, proto, err, strings.TrimSpace(out+" "+errOut))
		}
		return nil
	case "iptables":
		if _, _, err := fwExec("iptables", "-C", "INPUT", "-p", proto, "--dport", portStr, "-j", "ACCEPT"); err != nil {
			args := []string{"-A", "INPUT", "-p", proto, "--dport", portStr, "-m", "comment", "--comment", comment, "-j", "ACCEPT"}
			if snap.iptDropLine > 0 {
				args = []string{"-I", "INPUT", strconv.Itoa(snap.iptDropLine), "-p", proto, "--dport", portStr, "-m", "comment", "--comment", comment, "-j", "ACCEPT"}
			}
			if _, _, err2 := fwExec("iptables", args...); err2 != nil {
				// 部分裁剪内核无 xt_comment 模块，回退为不带 comment 的标准规则
				plain := []string{"-A", "INPUT", "-p", proto, "--dport", portStr, "-j", "ACCEPT"}
				if snap.iptDropLine > 0 {
					plain = []string{"-I", "INPUT", strconv.Itoa(snap.iptDropLine), "-p", proto, "--dport", portStr, "-j", "ACCEPT"}
				}
				if out, errOut, err3 := fwExec("iptables", plain...); err3 != nil {
					return fmt.Errorf("iptables 放行 %d/%s 失败: %v (%s)", port, proto, err3, strings.TrimSpace(out+" "+errOut))
				}
			}
		}
		if snap.ipt6Active {
			if _, _, err := fwExec("ip6tables", "-C", "INPUT", "-p", proto, "--dport", portStr, "-j", "ACCEPT"); err != nil {
				args := []string{"-A", "INPUT", "-p", proto, "--dport", portStr, "-j", "ACCEPT"}
				if snap.ipt6DropLine > 0 {
					args = []string{"-I", "INPUT", strconv.Itoa(snap.ipt6DropLine), "-p", proto, "--dport", portStr, "-j", "ACCEPT"}
				}
				_, _, _ = fwExec("ip6tables", args...)
			}
		}
		return nil
	case "none":
		return nil
	default:
		return fmt.Errorf("不支持的防火墙后端: %s", snap.Backend)
	}
}

func deleteFirewallAllowRuleOnSnap(snap fwSnapshot, port int, proto string) (bool, error) {
	if !validPort(port) {
		return false, fmt.Errorf("端口非法（1-65535）")
	}
	if isProtectedPort(port, snap.ProtectedPorts) {
		return false, fmt.Errorf("端口 %d 为受保护端口（SSH 或当前面板端口），禁止移除放行规则", port)
	}
	proto = strings.ToLower(strings.TrimSpace(proto))
	if proto != "tcp" && proto != "udp" {
		return false, fmt.Errorf("协议必须为 tcp 或 udp")
	}
	portStr := strconv.Itoa(port)
	switch snap.Backend {
	case "ufw":
		// 从大到小删除精确匹配的编号，避免删前一条导致后续编号位移
		nums := []int{}
		seen := map[int]bool{}
		for _, r := range snap.Rules {
			if r.Action == "allow" && r.Direction == "in" && r.PortStart == port && r.PortEnd == port && (r.Proto == proto || r.Proto == "any") && r.ruleNum > 0 && !seen[r.ruleNum] {
				seen[r.ruleNum] = true
				nums = append(nums, r.ruleNum)
			}
		}
		if len(nums) == 0 {
			return false, nil
		}
		sort.Sort(sort.Reverse(sort.IntSlice(nums)))
		for _, n := range nums {
			if out, errOut, err := fwExec("ufw", "--force", "delete", strconv.Itoa(n)); err != nil {
				return false, fmt.Errorf("ufw 删除规则 #%d 失败: %v (%s)", n, err, strings.TrimSpace(out+" "+errOut))
			}
		}
		return true, nil
	case "firewalld":
		found := false
		for _, r := range snap.Rules {
			if r.Action == "allow" && r.PortStart == port && r.PortEnd == port && r.Proto == proto && !strings.HasPrefix(r.Comment, "service:") {
				found = true
				break
			}
		}
		if !found {
			return false, nil
		}
		if out, errOut, err := fwExec("firewall-cmd", "--remove-port="+portStr+"/"+proto); err != nil {
			return false, fmt.Errorf("firewalld 移除运行时规则 %d/%s 失败: %v (%s)", port, proto, err, strings.TrimSpace(out+" "+errOut))
		}
		if out, errOut, err := fwExec("firewall-cmd", "--permanent", "--remove-port="+portStr+"/"+proto); err != nil {
			return false, fmt.Errorf("firewalld 移除永久规则 %d/%s 失败: %v (%s)", port, proto, err, strings.TrimSpace(out+" "+errOut))
		}
		return true, nil
	case "nftables":
		deleted := false
		seen := map[string]bool{}
		for _, r := range snap.Rules {
			// 只删除精确单端口匹配且具 handle 的规则，绝不误删多端口集合或系统规则
			if r.Action == "allow" && r.PortStart == port && r.PortEnd == port && r.Proto == proto && r.handle != "" && !strings.Contains(r.Raw, "{") {
				key := r.family + ":" + r.table + ":" + r.chain + ":" + r.handle
				if seen[key] {
					continue
				}
				seen[key] = true
				if out, errOut, err := fwExec("nft", "delete", "rule", r.family, r.table, r.chain, "handle", r.handle); err != nil {
					return deleted, fmt.Errorf("nft 删除规则 handle %s 失败: %v (%s)", r.handle, err, strings.TrimSpace(out+" "+errOut))
				}
				deleted = true
			}
		}
		return deleted, nil
	case "iptables":
		deleted := false
		// 循环移除匹配的精确规则（兼容带 comment 或不带 comment）
		for _, r := range snap.Rules {
			if r.Action == "allow" && r.PortStart == port && r.PortEnd == port && r.Proto == proto && !strings.Contains(r.Raw, "multiport") {
				bin := "iptables"
				if r.IPv6 {
					bin = "ip6tables"
				}
				args := parseIPTablesDeleteArgs(r.Raw)
				if len(args) == 0 {
					args = []string{"-D", "INPUT", "-p", proto, "--dport", portStr, "-j", "ACCEPT"}
				}
				if _, _, err := fwExec(bin, args...); err == nil {
					deleted = true
				}
			}
		}
		return deleted, nil
	default:
		return false, nil
	}
}

// parseIPTablesDeleteArgs 将 `-A INPUT ...` 转为 `-D INPUT ...` 参数切片（安全拆引号，不走 shell）。
func parseIPTablesDeleteArgs(raw string) []string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "-A ") {
		return nil
	}
	s = "-D " + strings.TrimPrefix(s, "-A ")
	var args []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote && (ch == ' ' || ch == '\t') {
			if cur.Len() > 0 {
				args = append(args, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		args = append(args, cur.String())
	}
	return args
}

// syncFirewallForConfigChange 在裸金属配置变更（改端口、启停/增删服务或落地、导入配置）后自动同步防火墙。
// 严格遵循：只管理放行规则、绝不加 DROP、绝不删 SSH/当前面板端口、不因防火墙异常回滚已生效的代理配置。
func syncFirewallForConfigChange(oldCfg, newCfg Config) *fwSyncSummary {
	if isDockerMode() || !firewallAutoSyncEnabled(newCfg) {
		return nil
	}
	oldSet := requiredPortProtoSet(oldCfg)
	newSet := requiredPortProtoSet(newCfg)

	var toOpen []fwPortProto
	for pp := range newSet {
		if !oldSet[pp] {
			toOpen = append(toOpen, pp)
		}
	}
	var toRemove []fwPortProto
	if firewallAutoCleanupEnabled(newCfg) {
		protected := protectedFirewallPorts(newCfg)
		for pp := range oldSet {
			if !newSet[pp] && !isProtectedPort(pp.Port, protected) {
				toRemove = append(toRemove, pp)
			}
		}
	}
	if len(toOpen) == 0 && len(toRemove) == 0 {
		return nil
	}
	sort.Slice(toOpen, func(i, j int) bool {
		if toOpen[i].Port != toOpen[j].Port {
			return toOpen[i].Port < toOpen[j].Port
		}
		return toOpen[i].Proto < toOpen[j].Proto
	})
	sort.Slice(toRemove, func(i, j int) bool {
		if toRemove[i].Port != toRemove[j].Port {
			return toRemove[i].Port < toRemove[j].Port
		}
		return toRemove[i].Proto < toRemove[j].Proto
	})

	firewallMu.Lock()
	defer firewallMu.Unlock()

	snap := inspectFirewallState(newCfg)
	res := &fwSyncSummary{Backend: snap.Backend}
	if !snap.Enforcing {
		res.Skipped = true
		res.Msg = "本机未启用限制性防火墙，无需同步规则"
		return res
	}

	openFailed := false
	for _, pp := range toOpen {
		if err := openFirewallPortOnSnap(snap, pp.Port, pp.Proto, "ansgo"); err != nil {
			res.Errors = append(res.Errors, err.Error())
			openFailed = true
			log.Printf("防火墙自动放行失败 (%d/%s): %v", pp.Port, pp.Proto, err)
		} else {
			res.Opened = append(res.Opened, fmt.Sprintf("%d/%s", pp.Port, pp.Proto))
		}
	}

	// 若本次变更涉及面板端口且新端口放行失败，不清理旧端口，避免中断管理访问
	panelChanged := oldCfg.PanelPort != newCfg.PanelPort
	if len(toRemove) > 0 && !(panelChanged && openFailed) {
		// UFW / nft 删除依赖最新编号/handle，打开新规则后重新探测一次再删旧规则
		if len(res.Opened) > 0 && (snap.Backend == "ufw" || snap.Backend == "nftables" || snap.Backend == "iptables") {
			snap = inspectFirewallState(newCfg)
		}
		for _, pp := range toRemove {
			deleted, err := deleteFirewallAllowRuleOnSnap(snap, pp.Port, pp.Proto)
			if err != nil {
				res.Errors = append(res.Errors, err.Error())
				log.Printf("防火墙自动清理旧端口失败 (%d/%s): %v", pp.Port, pp.Proto, err)
			} else if deleted {
				res.Removed = append(res.Removed, fmt.Sprintf("%d/%s", pp.Port, pp.Proto))
				if snap.Backend == "ufw" {
					snap = inspectFirewallState(newCfg)
				}
			}
		}
	}

	var parts []string
	if len(res.Opened) > 0 {
		parts = append(parts, "已放行 "+strings.Join(res.Opened, ", "))
	}
	if len(res.Removed) > 0 {
		parts = append(parts, "已清理旧规则 "+strings.Join(res.Removed, ", "))
	}
	if len(res.Errors) > 0 {
		parts = append(parts, fmt.Sprintf("%d 项同步异常", len(res.Errors)))
	}
	if len(parts) == 0 {
		res.Msg = snap.BackendName + " 防火墙规则已最新"
	} else {
		res.Msg = snap.BackendName + "：" + strings.Join(parts, "；")
	}
	return res
}

// ===================== HTTP API 处理 =====================

func firewallHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		jerr(w, 405, "方法不允许")
		return
	}
	firewallMu.Lock()
	defer firewallMu.Unlock()
	snap := inspectFirewallState(configGet())
	jwrite(w, 200, snap)
}

func firewallSyncHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	if isDockerMode() {
		jerr(w, 400, "Docker 部署模式请在宿主机管理防火墙，可复制页面提供的宿主机命令执行")
		return
	}
	firewallMu.Lock()
	defer firewallMu.Unlock()
	c := configGet()
	snap := inspectFirewallState(c)
	if !snap.Enforcing {
		jwrite(w, 200, map[string]any{
			"ok":       true,
			"opened":   []string{},
			"errors":   []string{},
			"msg":      "当前本机未启用限制性防火墙（默认全放行），无需添加规则",
			"firewall": snap,
		})
		return
	}
	var opened, errs []string
	seen := map[fwPortProto]bool{}
	for _, req := range snap.RequiredPorts {
		for _, proto := range req.MissingProtocols {
			pp := fwPortProto{Port: req.Port, Proto: proto}
			if seen[pp] {
				continue
			}
			seen[pp] = true
			if err := openFirewallPortOnSnap(snap, req.Port, proto, "ansgo"); err != nil {
				errs = append(errs, err.Error())
			} else {
				opened = append(opened, fmt.Sprintf("%d/%s", req.Port, proto))
			}
		}
	}
	fresh := inspectFirewallState(c)
	msg := "全部所需端口已处于放行状态"
	if len(opened) > 0 {
		msg = fmt.Sprintf("已同步放行 %d 项：%s", len(opened), strings.Join(opened, ", "))
	}
	if len(errs) > 0 {
		jwrite(w, 500, map[string]any{
			"ok":       false,
			"error":    strings.Join(errs, "；"),
			"opened":   opened,
			"errors":   errs,
			"firewall": fresh,
		})
		return
	}
	jwrite(w, 200, map[string]any{
		"ok":       true,
		"opened":   opened,
		"errors":   []string{},
		"msg":      msg,
		"firewall": fresh,
	})
}

func firewallRuleHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	if isDockerMode() {
		jerr(w, 400, "Docker 部署模式请在宿主机管理防火墙")
		return
	}
	var b struct {
		Action  string `json:"action"` // "allow" | "delete"
		Port    int    `json:"port"`
		Proto   string `json:"proto"` // "tcp" | "udp" | "both"
		Comment string `json:"comment"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误")
		return
	}
	b.Action = strings.ToLower(strings.TrimSpace(b.Action))
	b.Proto = strings.ToLower(strings.TrimSpace(b.Proto))
	if b.Proto == "" {
		b.Proto = "tcp"
	}
	if b.Action != "allow" && b.Action != "delete" {
		jerr(w, 400, "action 仅支持 allow（放行）或 delete（移除放行规则）；严禁添加 DROP 规则")
		return
	}
	if !validPort(b.Port) {
		jerr(w, 400, "端口必须为 1-65535 的整数")
		return
	}
	var protos []string
	switch b.Proto {
	case "tcp":
		protos = []string{"tcp"}
	case "udp":
		protos = []string{"udp"}
	case "both", "any", "tcp+udp":
		protos = []string{"tcp", "udp"}
	default:
		jerr(w, 400, "proto 必须为 tcp、udp 或 both")
		return
	}

	firewallMu.Lock()
	defer firewallMu.Unlock()
	c := configGet()
	snap := inspectFirewallState(c)
	if snap.Backend == "none" {
		jerr(w, 400, "当前系统未检测到已启用的防火墙后端（UFW / firewalld / nftables / iptables），本机默认全放行")
		return
	}
	if b.Action == "delete" && isProtectedPort(b.Port, snap.ProtectedPorts) {
		jerr(w, 400, fmt.Sprintf("端口 %d 为受保护端口（SSH 或当前管理面板），为防止失联禁止移除", b.Port))
		return
	}

	var done []string
	for _, pr := range protos {
		if b.Action == "allow" {
			if err := openFirewallPortOnSnap(snap, b.Port, pr, b.Comment); err != nil {
				jerr(w, 500, err.Error())
				return
			}
			done = append(done, fmt.Sprintf("%d/%s", b.Port, pr))
		} else {
			deleted, err := deleteFirewallAllowRuleOnSnap(snap, b.Port, pr)
			if err != nil {
				jerr(w, 500, err.Error())
				return
			}
			if deleted {
				done = append(done, fmt.Sprintf("%d/%s", b.Port, pr))
				if snap.Backend == "ufw" {
					snap = inspectFirewallState(c)
				}
			}
		}
	}
	fresh := inspectFirewallState(c)
	msg := ""
	if b.Action == "allow" {
		msg = "已放行端口：" + strings.Join(done, ", ")
	} else if len(done) > 0 {
		msg = "已移除放行规则：" + strings.Join(done, ", ")
	} else {
		msg = fmt.Sprintf("未找到可安全移除的 %d/%s 独立放行规则（若属于系统服务组或多端口集合请手动处理）", b.Port, b.Proto)
	}
	jwrite(w, 200, map[string]any{"ok": true, "msg": msg, "firewall": fresh})
}

func firewallSettingsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	if isDockerMode() {
		jerr(w, 400, "Docker 部署模式不支持容器内配置宿主机防火墙策略")
		return
	}
	var b struct {
		AutoSync    *bool `json:"auto_sync"`
		AutoCleanup *bool `json:"auto_cleanup"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误")
		return
	}
	if b.AutoSync == nil && b.AutoCleanup == nil {
		jerr(w, 400, "缺少要修改的策略项")
		return
	}
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	next := cloneConfig(configGet())
	if b.AutoSync != nil {
		next.FirewallAutoSync = boolStr(*b.AutoSync)
	}
	if b.AutoCleanup != nil {
		next.FirewallAutoCleanup = boolStr(*b.AutoCleanup)
	}
	if err := configSet(next); err != nil {
		jerr(w, 500, "保存防火墙策略失败: "+err.Error())
		return
	}
	firewallMu.Lock()
	snap := inspectFirewallState(next)
	firewallMu.Unlock()
	jwrite(w, 200, map[string]any{"ok": true, "msg": "防火墙自动同步策略已保存", "firewall": snap})
}

type fwPortHealth struct {
	Backend string   `json:"backend"`
	Allowed string   `json:"allowed"` // "yes" | "partial" | "no" | "unrestricted" | "unknown"
	Missing []string `json:"missing,omitempty"`
}

func checkPortFirewallHealth(c Config, port int, protos []string) *fwPortHealth {
	if !validPort(port) || len(protos) == 0 {
		return nil
	}
	if isDockerMode() {
		return &fwPortHealth{Backend: "docker-host", Allowed: "unknown"}
	}
	firewallMu.Lock()
	snap := inspectFirewallState(c)
	firewallMu.Unlock()
	if !snap.Enforcing {
		return &fwPortHealth{Backend: snap.Backend, Allowed: "unrestricted"}
	}
	var missing []string
	allowedCnt := 0
	for _, pr := range protos {
		matched := false
		for _, r := range snap.Rules {
			if ruleMatchesPortProto(r, port, pr) {
				matched = true
				break
			}
		}
		if matched {
			allowedCnt++
		} else {
			missing = append(missing, pr)
		}
	}
	status := "no"
	if allowedCnt == len(protos) {
		status = "yes"
	} else if allowedCnt > 0 {
		status = "partial"
	}
	return &fwPortHealth{Backend: snap.Backend, Allowed: status, Missing: missing}
}

