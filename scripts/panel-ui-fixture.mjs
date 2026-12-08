#!/usr/bin/env node
// 零依赖本地假后端；仅使用保留 IP、示例域名与假凭证。也供 VM 回归测试复用。
import { createServer } from 'node:http';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const ROOT = join(dirname(fileURLToPath(import.meta.url)), '..');
export function createFixture({ docker = false, certMode = 'acme', dynu = 'apikey' } = {}) {
  const domain = 'your-domain.com', ip = '203.0.113.7', password = 'fake-password', ssKey = 'AAAAAAAAAAAAAAAAAAAAAA==';
  const cert = { subject: domain, issuer: "Let's Encrypt", issuer_org: "Let's Encrypt", not_before: '2026-10-01', not_after: '2026-12-30', days_left: 67 };
  const landings = [
    { id: '1', name: '远端出口', enabled: true, port: 23461, has_keys: true, password, uuid: 'fake-uuid', remote_enabled: true, remote_type: 'ss', failover_ids: [], failover_id: '', remote_ss: { host: '203.0.113.20', port: 8388, method: '2022-blake3-aes-128-gcm', password: ssKey }, remote_socks: { host: '203.0.113.21', port: 1080, user: 'fake-user', password: 'fake-socks-password' }, remote_via: 'ss-landing' },
    { id: '2', name: '备用线路', enabled: false, port: 23462, has_keys: true, password, uuid: 'fake-uuid-2', remote_enabled: false, remote_type: 'socks', failover_ids: [], failover_id: '', remote_ss: {}, remote_socks: {}, remote_via: 'direct' },
  ];
  const data = {
    auth: { authed: true, user: 'admin', version: '1.11.0-dev' },
    dashboard: {
      deploy_mode: docker ? 'docker' : 'metal',
      services: { anytls: 'active', naive: 'active', ss: 'active', socks: 'inactive', panel: 'active', caddy: 'active', 'sing-box': 'active' },
      svc_enabled: { anytls: true, naive: true, ss: true, socks: false },
      ports: { anytls: 23458, naive: 23460, ss: 23457, socks: 23459, panel: 23456 },
      mem: { total: 262144, used: 82432, avail: 179712 }, load: [0.12, 0.08, 0.05], uptime: 72.5, tcp: 18, domain, cert, landings_enabled: 1,
    },
    node: {
      domain, server_ip: ip, server_ip_hint: '',
      anytls: { enabled: true, host: ip, port: 23458, sni: domain, password, uri: `anytls://${password}@${ip}:23458/?sni=${domain}#Demo-AT` },
      naive: { enabled: true, host: domain, port: 23460, user: 'fake-user', pass: password, password, sni: domain, uri: `naive+https://fake-user:${password}@${domain}:23460#Demo-NV` },
      ss: { enabled: true, host: ip, port: 23457, password: ssKey, method: '2022-blake3-aes-128-gcm', uri: `ss://${Buffer.from('2022-blake3-aes-128-gcm:' + ssKey).toString('base64url')}@${ip}:23457#Demo-SS` },
      socks: { enabled: false, host: ip, port: 23459, user: 'fake-user', pass: password, password, uri: '' }, landings: [],
    },
    settings: { domain, panel_title: 'Demo', url_path: '/fixture01/', admin_user: 'admin', session_hours: 8, panel_port: 23456, login_lock_threshold: 5, login_lock_minutes: 10, server_ip: ip, server_ip_resolved: ip, server_ip_hint: '', caddy_enable: 'true', disguise_panel: 'page', disguise_naive: 'proxy:https://your-domain.com', anytls_port: 23458, naive_port: 23460, ss_port: 23457, socks_port: 23459, backup_keep: 5 },
    landings: { landings }, cert,
    'cert/config': { mode: certMode, docker_mode: docker, domain, fullchain: '/etc/ssl/ansgo/fullchain.pem', privkey: '/etc/ssl/ansgo/privkey.pem', host_fullchain: '/etc/letsencrypt/live/your-domain.com/fullchain.pem', host_privkey: '/etc/letsencrypt/live/your-domain.com/privkey.pem', runtime_fullchain: '/etc/ssl/ansgo/fullchain.pem', runtime_privkey: '/etc/ssl/ansgo/privkey.pem', cert_info: cert, dynu: { has_api_key: dynu === 'apikey' }, acme_email: 'admin@your-domain.com' },
    'detect-public-ip': { ok: true, ip, source: 'fixture' },
    logs: { logs: 'Oct 24 12:00:01 ansgo-panel: 面板已启动（本地假数据）\nOct 24 12:00:02 sing-box: AnyTLS inbound ready\nOct 24 12:00:03 caddy: TLS certificate loaded' },
    'system/info': { version: 'v1.11.0-dev', deploy_mode: docker ? 'docker' : 'metal', arch: 'amd64', auto_upgrade: false, auto_upgrade_supported: !docker, upgrade_supported: !docker, mem_total_kb: 262144, disk: { total: 4 * 1024 ** 3, used: 1.2 * 1024 ** 3, avail: 2.8 * 1024 ** 3 }, usage: { backups_bytes: 42 * 1024 ** 2, backups_count: 5, journal_bytes: 8 * 1024 ** 2, logs_bytes: 128 * 1024, probe_tmp_bytes: 0 }, limits: { panel_mem_max: '64M', singbox_mem_max: '96M', caddy_mem_max: '80M' } },
    'system/upgrade-status': { running: false, result: '', log: '' },
    notify: {
      configured: true, enabled: true, on_failover: true, on_service: true, on_cert_expiry: true, on_login_lock: true, on_upgrade: true, cert_days_warn: 14,
      tg_enabled: true, has_tg_token: true, tg_chat_id: '-100123456789', tg_api_base: '',
      email_enabled: false, smtp_host: 'smtp.example.com', smtp_port: 465, smtp_tls: 'auto', smtp_user: 'ops@example.com', has_smtp_pass: false, email_from: '', email_to: 'alert@example.com',
      history: [{ id: 1, created: 1795860000, event: 'failover', channel: 'telegram', title: '[Demo | your-domain.com] 落地故障已自动转移', ok: true, detail: '已发送' }],
    },
  };
  let nextId = 3, nextSvcId = 1, upgradeStep = -1;
  const activeDefaults = new Set(['anytls', 'naive', 'ss', 'socks']);
  const extraServices = [];
  const fwState = {
    auto_sync: true,
    auto_cleanup: true,
    rules: [
      { id: 'ufw:1', port: '22', port_start: 22, port_end: 22, proto: 'tcp', action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment: 'OpenSSH', managed: false, protected: true, raw: '[ 1] 22/tcp ALLOW IN Anywhere # OpenSSH' },
      { id: 'ufw:2', port: '23456', port_start: 23456, port_end: 23456, proto: 'tcp', action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment: 'ansgo', managed: true, protected: true, raw: '[ 2] 23456/tcp ALLOW IN Anywhere # ansgo' },
      { id: 'ufw:3', port: '80', port_start: 80, port_end: 80, proto: 'tcp', action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment: 'ansgo', managed: true, protected: false, raw: '[ 3] 80/tcp ALLOW IN Anywhere # ansgo' },
      { id: 'ufw:4', port: '443', port_start: 443, port_end: 443, proto: 'tcp', action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment: 'ansgo', managed: true, protected: false, raw: '[ 4] 443/tcp ALLOW IN Anywhere # ansgo' },
      { id: 'ufw:5', port: '443', port_start: 443, port_end: 443, proto: 'udp', action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment: 'ansgo', managed: true, protected: false, raw: '[ 5] 443/udp ALLOW IN Anywhere # ansgo' },
      { id: 'ufw:6', port: '23458', port_start: 23458, port_end: 23458, proto: 'tcp', action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment: 'ansgo', managed: true, protected: false, raw: '[ 6] 23458/tcp ALLOW IN Anywhere # ansgo' },
      { id: 'ufw:7', port: '23457', port_start: 23457, port_end: 23457, proto: 'tcp', action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment: 'ansgo', managed: true, protected: false, raw: '[ 7] 23457/tcp ALLOW IN Anywhere # ansgo' },
      { id: 'ufw:8', port: '23460', port_start: 23460, port_end: 23460, proto: 'tcp', action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment: 'ansgo', managed: true, protected: false, raw: '[ 8] 23460/tcp ALLOW IN Anywhere # ansgo' },
      { id: 'ufw:9', port: '23460', port_start: 23460, port_end: 23460, proto: 'udp', action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment: 'ansgo', managed: true, protected: false, raw: '[ 9] 23460/udp ALLOW IN Anywhere # ansgo' },
      { id: 'ufw:10', port: '23461', port_start: 23461, port_end: 23461, proto: 'tcp', action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment: 'ansgo', managed: true, protected: false, raw: '[10] 23461/tcp ALLOW IN Anywhere # ansgo' },
    ],
  };
  let nextFWRule = 11;
  function buildFirewallSnap() {
    const reqs = [];
    const addReq = (id, kind, name, port, protocols) => {
      if (!port) return;
      const missing = [];
      let allowedCnt = 0;
      for (const pr of protocols) {
        const hit = fwState.rules.some(r => r.action === 'allow' && r.port_start === port && (r.proto === pr || r.proto === 'any'));
        if (hit) allowedCnt++;
        else missing.push(pr);
      }
      reqs.push({
        id, kind, name, port, protocols,
        tcp_listening: true,
        udp_listening: protocols.includes('udp'),
        firewall_allowed: docker ? 'unknown' : (allowedCnt === protocols.length ? 'yes' : allowedCnt > 0 ? 'partial' : 'no'),
        missing_protocols: docker ? [] : missing,
      });
    };
    addReq('panel', 'panel', '管理面板', Number(data.settings.panel_port), ['tcp']);
    if (data.settings.caddy_enable === 'true') {
      addReq('caddy-80', 'caddy', 'HTTP 跳转 (:80)', 80, ['tcp']);
      addReq('caddy-443', 'caddy', 'HTTPS 伪装站 (:443)', 443, ['tcp', 'udp']);
    }
    for (const s of data.dashboard.service_items || []) {
      if (!s.enabled) continue;
      const protos = (s.type === 'ss' || s.type === 'naive' || s.type === 'socks') ? ['tcp', 'udp'] : ['tcp'];
      addReq('svc-' + s.id, 'service', s.name, Number(s.port), protos);
    }
    for (const l of landings) {
      if (!l.enabled) continue;
      addReq('landing-' + l.id, 'landing', '落地 · ' + l.name, Number(l.port), ['tcp']);
    }
    const protectedPorts = [22, Number(data.settings.panel_port)].filter(Boolean);
    for (const r of fwState.rules) r.protected = protectedPorts.includes(r.port_start);
    if (docker) {
      return {
        ok: true, deploy_mode: 'docker', supported: false, backend: 'docker-host', backend_name: 'Docker 宿主机网络',
        active: false, enforcing: false, default_policy: 'unknown', auto_sync: false, auto_cleanup: false,
        protected_ports: protectedPorts, required_ports: reqs, rules: [], missing_count: 0,
        summary: 'Docker 容器使用 host 网络，防火墙由宿主机管理；下方展示容器内实时端口监听状态与宿主机放行命令。',
        hint: '请在宿主机 SSH 检查 UFW / firewalld / nftables 及云服务商安全组是否已放行下方所需端口。',
        host_commands: [
          { tool: 'ufw', label: 'UFW（Ubuntu / Debian）', commands: reqs.flatMap(q => q.protocols.map(p => `ufw allow ${q.port}/${p} comment ansgo`)).join('\n') },
          { tool: 'firewalld', label: 'firewalld（CentOS / Rocky / Alma）', commands: reqs.flatMap(q => q.protocols.map(p => `firewall-cmd --permanent --add-port=${q.port}/${p}`)).concat(['firewall-cmd --reload']).join('\n') },
          { tool: 'nftables', label: 'nftables（Debian / 通用）', commands: reqs.flatMap(q => q.protocols.map(p => `nft add rule inet filter input ${p} dport ${q.port} accept comment ansgo`)).join('\n') },
        ],
      };
    }
    const missingCount = reqs.filter(q => q.firewall_allowed === 'no' || q.firewall_allowed === 'partial').length;
    const rawRuleset = 'Status: active\nDefault: deny (incoming), allow (outgoing)\n\n' + fwState.rules.map(r => r.raw).join('\n');
    return {
      ok: true, deploy_mode: 'metal', supported: true, backend: 'ufw', backend_name: 'UFW',
      active: true, enforcing: true, default_policy: 'deny', auto_sync: fwState.auto_sync, auto_cleanup: fwState.auto_cleanup,
      protected_ports: protectedPorts, required_ports: reqs, rules: fwState.rules, raw_ruleset: rawRuleset, missing_count: missingCount,
      summary: missingCount > 0 ? `UFW 运行中（默认拒绝入站）；${missingCount}/${reqs.length} 个所需端口未放行，建议点击「一键同步」` : `UFW 运行中（默认拒绝入站）；${reqs.length}/${reqs.length} 个所需端口均已放行`,
      hint: '若本机防火墙已放行或未启用但外部仍无法连接，请检查云服务商控制台的安全组 / 外部防火墙。',
    };
  }
  function fwAllow(port, proto, comment = 'ansgo') {
    const protos = proto === 'both' ? ['tcp', 'udp'] : [proto];
    const added = [];
    for (const pr of protos) {
      if (fwState.rules.some(r => r.action === 'allow' && r.port_start === port && (r.proto === pr || r.proto === 'any'))) continue;
      const n = nextFWRule++;
      fwState.rules.push({
        id: 'ufw:' + n, port: String(port), port_start: port, port_end: port, proto: pr,
        action: 'allow', direction: 'in', source: 'Anywhere', ipv6: false, comment,
        managed: comment.toLowerCase().includes('ansgo'), protected: port === 22 || port === Number(data.settings.panel_port),
        raw: `[${n}] ${port}/${pr} ALLOW IN Anywhere${comment ? ' # ' + comment : ''}`,
      });
      added.push(`${port}/${pr}`);
    }
    return added;
  }
  function fwRemove(port, proto) {
    const protos = proto === 'both' ? ['tcp', 'udp'] : [proto];
    const removed = [];
    for (const pr of protos) {
      const before = fwState.rules.length;
      fwState.rules = fwState.rules.filter(r => !(r.action === 'allow' && r.port_start === port && (r.proto === pr || r.proto === 'any')));
      if (fwState.rules.length < before) removed.push(`${port}/${pr}`);
    }
    return removed;
  }
  function syncNodes() {
    for (const key of ['ss', 'anytls', 'socks', 'naive']) {
      const n = data.node[key], host = key === 'naive' ? domain : ip;
      n.host = host;
      if (!n.enabled) { n.uri = ''; continue; }
      const secret = encodeURIComponent(n.password), user = encodeURIComponent(n.user || '');
      if (key === 'ss') n.uri = `ss://${Buffer.from(n.method + ':' + n.password).toString('base64url')}@${host}:${n.port}#Demo-SS`;
      else if (key === 'anytls') n.uri = `anytls://${secret}@${host}:${n.port}/?sni=${domain}#Demo-AT`;
      else n.uri = `${key === 'socks' ? 'socks5' : 'naive+https'}://${user}:${secret}@${host}:${n.port}#Demo-${key === 'socks' ? 'SK' : 'NV'}`;
    }
    const defaultOrder = [['anytls', 'AnyTLS'], ['naive', 'NaiveProxy'], ['ss', 'Shadowsocks'], ['socks', 'SOCKS5']].filter(([key]) => activeDefaults.has(key));
    data.dashboard.services_schema = 1;
    data.dashboard.service_items = [
      ...defaultOrder.map(([key, name]) => ({
        id: key, type: key, name: data.node[key].name || name, enabled: !!data.dashboard.svc_enabled[key],
        active: data.dashboard.services[key] || 'inactive', port: data.dashboard.ports[key],
        unit: key === 'naive' ? 'caddy' : 'sing-box', is_default: true,
      })),
      ...extraServices.map(s => ({
        id: s.id, type: s.type, name: s.name, enabled: s.enabled,
        active: s.enabled ? 'active' : 'inactive', port: s.port,
        unit: s.type === 'naive' ? 'caddy' : 'sing-box', is_default: false,
      })),
    ];
    for (const s of extraServices) {
      const host = s.type === 'naive' ? domain : ip;
      s.host = host;
      const secret = encodeURIComponent(s.password || s.pass || s.key || '');
      const user = encodeURIComponent(s.user || '');
      if (s.type === 'ss') s.uri = `ss://${Buffer.from((s.method || '2022-blake3-aes-128-gcm') + ':' + (s.key || s.password)).toString('base64url')}@${host}:${s.port}#Demo-SS-${encodeURIComponent(s.name)}`;
      else if (s.type === 'anytls') s.uri = `anytls://${secret}@${host}:${s.port}/?sni=${domain}#Demo-AT-${encodeURIComponent(s.name)}`;
      else s.uri = `${s.type === 'socks' ? 'socks5' : 'naive+https'}://${user}:${secret}@${host}:${s.port}#Demo-${s.type === 'socks' ? 'SK' : 'NV'}-${encodeURIComponent(s.name)}`;
    }
    data.node.services_schema = 1;
    data.node.services = [
      ...defaultOrder.map(([key, name]) => ({ ...data.node[key], id: key, type: key, name: data.node[key].name || name, is_default: true })),
      ...extraServices.map(s => ({ ...s, is_default: false })),
    ];
    for (const l of landings) {
      l.remote_via = l.remote_enabled ? (l.remote_type === 'ss' ? 'ss-landing' : 'socks5-landing') : 'direct';
      l.host = ip;
      l.sni = domain;
      l.active = l.enabled ? 'active' : 'inactive';
      l.uri = l.enabled && l.port && l.password ? `anytls://${l.password}@${ip}:${l.port}/?sni=${domain}#Demo-LD-${encodeURIComponent(l.name)}` : '';
    }
    data.node.landings = landings.filter(l => l.enabled).map(l => ({ ...l, host: ip, sni: domain, via: l.remote_via, uri: l.uri }));
  }
  syncNodes();
  const response = (body, status = 200) => ({ status, body: structuredClone(body) });
  function request(key, method = 'GET', body = {}) {
    key = key.split('?')[0];
    if (method === 'GET') {
      if (key === 'auth') {
        const res = { ...data.auth };
        if (res.authed) res.deploy_mode = docker ? 'docker' : 'metal';
        else delete res.deploy_mode;
        return response(res);
      }
      if (key === 'system/upgrade-status' && upgradeStep >= 0) {
        upgradeStep++;
        data[key] = { running: upgradeStep < 3, result: upgradeStep < 3 ? '' : 'success', log: '[fixture] 下载与校验完成\n[fixture] 备份完成\n' + (upgradeStep < 3 ? '正在重新启动面板…' : '升级成功，面板已恢复') };
      }
      if (key === 'firewall') {
        return response(buildFirewallSnap());
      }
      if (key === 'config/overview') {
        const svcs = (data.node.services || []).map(s => ({
          id: s.id, type: s.type, name: s.name, enabled: !!s.enabled, port: s.port,
          is_default: !!s.is_default, has_uri: Boolean(s.enabled && s.uri),
        }));
        const lds = landings.map(l => ({
          id: l.id, name: l.name, enabled: !!l.enabled, port: l.port,
          remote_enabled: !!l.remote_enabled, remote_type: l.remote_type || 'ss',
          remote_addr: l.remote_enabled ? (l.remote_type === 'socks' ? `${l.remote_socks?.host || ''}:${l.remote_socks?.port || 0}` : `${l.remote_ss?.host || ''}:${l.remote_ss?.port || 0}`) : '',
          failover_ids: l.failover_ids || [],
          has_uri: Boolean(l.enabled && l.port),
        }));
        return response({
          version: '1.11.0-dev',
          deploy_mode: docker ? 'docker' : 'metal',
          domain,
          server_ip: ip,
          panel_title: data.settings.panel_title,
          services: svcs,
          landings: lds,
          settings_basic: {
            panel_title: data.settings.panel_title,
            disguise_panel: data.settings.disguise_panel,
            disguise_naive: data.settings.disguise_naive,
            session_hours: data.settings.session_hours,
            login_lock_threshold: data.settings.login_lock_threshold,
            login_lock_minutes: data.settings.login_lock_minutes,
            backup_keep: data.settings.backup_keep,
          },
          settings_access: {
            panel_port: data.settings.panel_port,
            url_path: data.settings.url_path,
            server_ip: data.settings.server_ip,
            admin_user: data.settings.admin_user,
            has_admin_pass: true,
          },
          notify: {
            configured: data.notify.configured,
            enabled: data.notify.enabled,
            tg_enabled: data.notify.tg_enabled,
            has_tg_token: data.notify.has_tg_token,
            email_enabled: data.notify.email_enabled,
            has_smtp_pass: data.notify.has_smtp_pass,
          },
          cert: {
            cert_mode: data['cert/config'].mode,
            acme_email: data['cert/config'].acme_email,
            has_dynu_api_key: data['cert/config'].dynu.has_api_key,
          },
        });
      }
      return data[key] ? response(data[key]) : response({ error: '未知夹具接口' }, 404);
    }
    switch (key) {
      case 'login': data.auth.authed = true; return response({ ok: true });
      case 'logout': data.auth.authed = false; return response({ ok: true });
      case 'settings': {
        const credChanged = ('admin_user' in body && body.admin_user !== data.settings.admin_user) || Boolean(body.admin_pass);
        Object.assign(data.settings, body);
        syncNodes();
        if (credChanged) {
          data.auth.user = data.settings.admin_user;
          return response({ ok: true, relogin: true, msg: '管理员账号或密码已修改，全部旧会话已失效，请重新登录。' });
        }
        return response({ ok: true });
      }
      case 'cert/config': {
        const { dynu_api_key, ...fields } = body;
        Object.assign(data[key], fields);
        if (dynu_api_key) data[key].dynu.has_api_key = true;
        break;
      }
      case 'cert/issue': case 'cert/renew': case 'cert/reload': return response({ ok: true, cert, log: 'fixture：证书操作完成（假数据）' });
      case 'landings': {
        const id = String(nextId++);
        const autoPort = 23460 + Number(id);
        const fids = Array.isArray(body.failover_ids) ? body.failover_ids.map(String).filter(Boolean) : (body.failover_id ? [String(body.failover_id)] : []);
        const l = {
          id,
          name: body.name || '新落地',
          enabled: body.enabled !== undefined ? Boolean(body.enabled) : true,
          port: Number(body.port) > 0 ? Number(body.port) : autoPort,
          has_keys: true,
          password: body.password ? String(body.password) : 'fake-new-password',
          uuid: 'fake-uuid-' + id,
          remote_enabled: Boolean(body.remote_enabled),
          remote_type: body.remote_type || 'ss',
          failover_ids: fids,
          failover_id: fids[0] || '',
          remote_ss: { host: '', port: 0, method: '2022-blake3-aes-128-gcm', password: '', ...(body.remote_ss || {}) },
          remote_socks: { host: '', port: 0, user: '', password: '', ...(body.remote_socks || {}) },
          remote_via: 'direct',
        };
        const nodes = [{ id: l.id, name: l.name, tag: 'landing-out-' + l.id, healthy: true, checked: true, delay_ms: 26 }];
        if (l.remote_enabled) {
          for (const fid of fids) {
            const target = fid === 'direct'
              ? { id: 'direct', name: '本机直连', tag: 'direct', delay_ms: 0 }
              : (() => { const t = landings.find(x => x.id === fid); return t ? { id: t.id, name: t.name, tag: 'landing-out-' + t.id, delay_ms: 48 } : null; })();
            if (target) nodes.push({ ...target, healthy: true, checked: true });
          }
          if (nodes.length >= 2) {
            l.failover_state = {
              landing_id: l.id, active_tag: 'landing-out-' + l.id, active_id: l.id, active_name: l.name,
              failed_over: false, all_down: false, last_check: Math.floor(Date.now() / 1000),
              nodes,
            };
          }
        }
        landings.push(l); syncNodes(); return response({ ok: true, landing: l });
      }
      case 'landings/probe': {
        if (!body.remote_enabled) {
          return response({ ok: true, remote_enabled: false, nodes: [], summary: '当前为 direct 直连模式，无需检测远端出口' });
        }
        const proto = body.remote_type === 'socks' ? 'socks' : 'ss';
        const src = proto === 'socks' ? (body.remote_socks || {}) : (body.remote_ss || {});
        const nodes = [{
          role: 'primary', id: body.id || 'draft', name: body.name || '主远端', protocol: proto,
          addr: src.host && src.port ? `${src.host}:${src.port}` : '',
          status: src.host && src.port ? 'yes' : 'no', ms: src.host && src.port ? 29 : 0, active: true,
          reason: src.host && src.port ? `远端 ${proto === 'socks' ? 'SOCKS5' : 'Shadowsocks'} 协议代理成功` : '远端配置缺少有效地址或端口',
        }];
        const fids = Array.isArray(body.failover_ids) ? body.failover_ids.map(String).filter(Boolean) : (body.failover_id ? [String(body.failover_id)] : []);
        for (const [i, fid] of fids.entries()) {
          if (fid === 'direct') {
            nodes.push({ role: 'fallback', id: 'direct', name: '本机直连', protocol: 'direct', status: 'yes', ms: 0, reason: '本机直连兜底' });
            break;
          }
          const t = landings.find(x => x.id === fid);
          if (t && t.remote_enabled) {
            const fp = t.remote_type === 'socks' ? 'socks' : 'ss';
            const tsrc = fp === 'socks' ? (t.remote_socks || {}) : (t.remote_ss || {});
            const ok = Boolean(tsrc.host && tsrc.port);
            nodes.push({
              role: 'backup', id: t.id, name: t.name, protocol: fp,
              addr: ok ? `${tsrc.host}:${tsrc.port}` : '', status: ok ? 'yes' : 'no', ms: ok ? 44 + i * 10 : 0,
              reason: ok ? `远端 ${fp === 'socks' ? 'SOCKS5' : 'Shadowsocks'} 协议代理成功` : '远端配置缺少有效地址或端口',
            });
          }
        }
        const allOK = nodes.every(n => n.status === 'yes');
        const backupCount = nodes.length - 1;
        return response({
          ok: true, remote_enabled: true, all_ok: allOK, nodes,
          summary: allOK ? (backupCount ? `主节点与全部 ${backupCount} 个备用节点均正常` : nodes[0].reason) : '存在异常远端节点',
        });
      }
      case 'landings/update': case 'landings/regen': case 'landings/delete': {
        const index = landings.findIndex(l => l.id === String(body.id));
        if (index < 0) return response({ error: '落地不存在' }, 404);
        let restarted = true;
        if (key.endsWith('delete')) landings.splice(index, 1);
        else if (key.endsWith('regen')) landings[index].password = 'fake-regenerated-password';
        else {
          const cur = landings[index];
          const keys = Object.keys(body).filter(k => k !== 'id');
          if (keys.length === 1 && keys[0] === 'name') restarted = false;
          const { remote_ss, remote_socks, ...rest } = body;
          Object.assign(cur, rest);
          if (remote_ss) cur.remote_ss = { ...(cur.remote_ss || {}), ...remote_ss };
          if (remote_socks) cur.remote_socks = { ...(cur.remote_socks || {}), ...remote_socks };
          const fids = Array.isArray(cur.failover_ids) ? cur.failover_ids.map(String).filter(Boolean) : (cur.failover_id ? [String(cur.failover_id)] : []);
          cur.failover_ids = fids;
          cur.failover_id = fids[0] || '';
          const nodes = [{ id: cur.id, name: cur.name, tag: 'landing-out-' + cur.id, healthy: true, checked: true, delay_ms: 28 }];
          if (cur.remote_enabled) {
            for (const fid of fids) {
              const target = fid === 'direct'
                ? { id: 'direct', name: '本机直连', tag: 'direct', delay_ms: 0 }
                : (() => { const t = landings.find(x => x.id === fid); return t ? { id: t.id, name: t.name, tag: 'landing-out-' + t.id, delay_ms: 46 } : null; })();
              if (target) nodes.push({ ...target, healthy: true, checked: true });
            }
          }
          if (cur.remote_enabled && nodes.length >= 2) {
            cur.failover_state = {
              landing_id: cur.id, active_tag: 'landing-out-' + cur.id, active_id: cur.id, active_name: cur.name,
              failed_over: false, all_down: false, last_check: Math.floor(Date.now() / 1000),
              nodes,
            };
          } else {
            delete cur.failover_state;
          }
        }
        syncNodes(); return response({ ok: true, restarted, landing: landings[index] });
      }
      case 'landings/failover-switch': {
        const cur = landings.find(l => l.id === String(body.id));
        if (!cur || !cur.failover_state) return response({ error: '该落地未启用故障转移' }, 400);
        const targetTag = body.target || cur.failover_state.active_tag;
        const targetNode = cur.failover_state.nodes.find(n => n.tag === targetTag) || cur.failover_state.nodes[0];
        cur.failover_state.active_tag = targetNode.tag;
        cur.failover_state.active_id = targetNode.id;
        cur.failover_state.active_name = targetNode.name;
        cur.failover_state.failed_over = targetNode.tag !== 'landing-out-' + cur.id;
        cur.failover_state.last_check = Math.floor(Date.now() / 1000);
        return response({ ok: true, failover_state: cur.failover_state });
      }
      case 'notify': {
        const { tg_bot_token, smtp_pass, ...fields } = body;
        Object.assign(data.notify, fields, { configured: true });
        if (tg_bot_token) data.notify.has_tg_token = true;
        if (smtp_pass) data.notify.has_smtp_pass = true;
        return response({ ok: true, ...data.notify });
      }
      case 'notify/test': {
        const ch = body.channel === 'email' ? 'email' : 'telegram';
        data.notify.history.unshift({ id: data.notify.history.length + 1, created: Math.floor(Date.now() / 1000), event: 'test', channel: ch, title: '[Demo] 测试提醒', ok: true, detail: '测试发送成功' });
        return response({ ok: true, results: { [ch]: { ok: true } }, history: data.notify.history });
      }
      case 'port': data.dashboard.ports[body.target] = body.port; if (data.node[body.target]) data.node[body.target].port = body.port; break;
      case 'key': {
        const n = data.node[body.target]; if (!n) return response({ error: '未知服务' }, 400);
        Object.assign(n, { ...body, password: body.key || body.pass || n.password }); break;
      }
      case 'services': {
        const id = String(nextSvcId++);
        const type = body.type || 'anytls';
        const enabled = body.enabled !== undefined ? Boolean(body.enabled) : true;
        const svc = {
          id, type,
          name: body.name || (type.toUpperCase() + '-' + id),
          enabled,
          port: Number(body.port) > 0 ? Number(body.port) : (24600 + Number(id)),
          active: enabled ? 'active' : 'inactive',
          method: type === 'ss' ? (body.method || '2022-blake3-aes-128-gcm') : undefined,
          key: type === 'ss' ? (body.key || ssKey) : undefined,
          user: (type === 'socks' || type === 'naive') ? (body.user || 'svcuser' + id) : undefined,
          pass: type !== 'ss' ? (body.pass || 'svcpass-' + id) : undefined,
          password: type === 'ss' ? (body.key || ssKey) : (body.pass || 'svcpass-' + id),
          sni: (type === 'anytls' || type === 'naive') ? domain : undefined,
          disguise: type === 'naive' ? (body.disguise || '') : undefined,
          is_default: false,
        };
        extraServices.push(svc);
        syncNodes();
        return response({ ok: true, service: svc });
      }
      case 'services/update': {
        const sid = String(body.id);
        const defaultNames = { anytls: 'AnyTLS', naive: 'NaiveProxy', ss: 'Shadowsocks', socks: 'SOCKS5' };
        if (defaultNames[sid] && activeDefaults.has(sid)) {
          const n = data.node[sid];
          const oldPort = Number(n.port);
          const keys = Object.keys(body).filter(k => k !== 'id');
          const restarted = !(keys.length === 1 && keys[0] === 'name');
          if (body.name !== undefined) n.name = body.name;
          if (body.port !== undefined) { data.dashboard.ports[sid] = Number(body.port); n.port = Number(body.port); }
          if (body.enabled !== undefined) {
            const en = Boolean(body.enabled);
            data.dashboard.svc_enabled[sid] = en;
            data.dashboard.services[sid] = en ? 'active' : 'inactive';
            n.enabled = en;
          }
          if (body.method !== undefined) n.method = body.method;
          if (body.key !== undefined) { n.key = body.key; n.password = body.key; }
          if (body.user !== undefined) n.user = body.user;
          if (body.pass !== undefined) { n.pass = body.pass; n.password = body.pass; }
          if (body.password !== undefined) { n.pass = body.password; n.password = body.password; }
          let fwSync = null;
          if (!docker && fwState.auto_sync && body.port !== undefined && Number(body.port) !== oldPort && n.enabled) {
            const pr = (sid === 'ss' || sid === 'naive' || sid === 'socks') ? 'both' : 'tcp';
            const opened = fwAllow(Number(body.port), pr, 'ansgo');
            const removed = fwState.auto_cleanup ? fwRemove(oldPort, pr) : [];
            fwSync = { backend: 'ufw', skipped: false, opened, removed, msg: 'UFW：已放行 ' + opened.join(', ') + (removed.length ? '；已清理旧规则 ' + removed.join(', ') : '') };
          }
          syncNodes();
          const out = { ...data.node[sid], id: sid, type: sid, name: n.name || defaultNames[sid], active: data.dashboard.services[sid], is_default: true };
          return response({ ok: true, restarted, service: out, ...(fwSync ? { firewall: fwSync } : {}) });
        }
        const s = extraServices.find(x => x.id === sid);
        if (!s) return response({ error: '未找到服务' }, 404);
        const keys = Object.keys(body).filter(k => k !== 'id');
        const restarted = !(keys.length === 1 && keys[0] === 'name');
        if (body.name !== undefined) s.name = body.name;
        if (body.port !== undefined) s.port = Number(body.port);
        if (body.enabled !== undefined) { s.enabled = Boolean(body.enabled); s.active = s.enabled ? 'active' : 'inactive'; }
        if (body.method !== undefined) s.method = body.method;
        if (body.key !== undefined) { s.key = body.key; s.password = body.key; }
        if (body.user !== undefined) s.user = body.user;
        if (body.pass !== undefined) { s.pass = body.pass; s.password = body.pass; }
        if (body.disguise !== undefined) s.disguise = body.disguise;
        syncNodes();
        return response({ ok: true, restarted, service: s });
      }
      case 'services/regen': {
        const sid = String(body.id);
        const defaultNames = { anytls: 'AnyTLS', naive: 'NaiveProxy', ss: 'Shadowsocks', socks: 'SOCKS5' };
        if (defaultNames[sid] && activeDefaults.has(sid)) {
          const n = data.node[sid];
          if (sid === 'ss') { n.key = ssKey; n.password = ssKey; }
          else { n.pass = 'regen-pass-' + sid; n.password = n.pass; }
          syncNodes();
          const out = { ...data.node[sid], id: sid, type: sid, name: n.name || defaultNames[sid], active: data.dashboard.services[sid], is_default: true };
          return response({ ok: true, service: out });
        }
        const s = extraServices.find(x => x.id === sid);
        if (!s) return response({ error: '未找到服务' }, 404);
        if (s.type === 'ss') { s.key = ssKey; s.password = ssKey; }
        else { s.pass = 'regen-pass-' + s.id; s.password = s.pass; }
        syncNodes();
        return response({ ok: true, service: s });
      }
      case 'services/delete': {
        const sid = String(body.id);
        if (activeDefaults.has(sid)) {
          const oldPort = Number(data.node[sid]?.port || 0);
          activeDefaults.delete(sid);
          data.dashboard.svc_enabled[sid] = false;
          data.dashboard.services[sid] = 'inactive';
          data.node[sid].enabled = false;
          data.node[sid].uri = '';
          let fwSync = null;
          if (!docker && fwState.auto_sync && fwState.auto_cleanup && oldPort) {
            const removed = fwRemove(oldPort, (sid === 'ss' || sid === 'naive' || sid === 'socks') ? 'both' : 'tcp');
            if (removed.length) fwSync = { backend: 'ufw', skipped: false, removed, msg: 'UFW：已清理旧规则 ' + removed.join(', ') };
          }
          syncNodes();
          return response({ ok: true, deleted: sid, ...(fwSync ? { firewall: fwSync } : {}) });
        }
        const idx = extraServices.findIndex(x => x.id === sid);
        if (idx < 0) return response({ error: '未找到服务' }, 404);
        extraServices.splice(idx, 1);
        syncNodes();
        return response({ ok: true, deleted: sid });
      }
      case 'firewall/sync': {
        if (docker) return response({ error: 'Docker 部署模式请在宿主机管理防火墙' }, 400);
        const snap = buildFirewallSnap();
        const opened = [];
        for (const q of snap.required_ports) {
          for (const pr of q.missing_protocols) opened.push(...fwAllow(q.port, pr, 'ansgo'));
        }
        return response({ ok: true, opened, errors: [], msg: opened.length ? ('已同步放行 ' + opened.length + ' 项：' + opened.join(', ')) : '全部所需端口已处于放行状态', firewall: buildFirewallSnap() });
      }
      case 'firewall/rule': {
        if (docker) return response({ error: 'Docker 部署模式请在宿主机管理防火墙' }, 400);
        const port = Number(body.port), proto = body.proto || 'tcp';
        if (body.action === 'delete' && (port === 22 || port === Number(data.settings.panel_port))) {
          return response({ error: `端口 ${port} 为受保护端口（SSH 或当前管理面板），为防止失联禁止移除` }, 400);
        }
        if (body.action === 'allow') {
          const added = fwAllow(port, proto, body.comment || 'ansgo');
          return response({ ok: true, msg: '已放行端口：' + (added.join(', ') || `${port}/${proto}`), firewall: buildFirewallSnap() });
        }
        if (body.action === 'delete') {
          const removed = fwRemove(port, proto);
          return response({ ok: true, msg: removed.length ? ('已移除放行规则：' + removed.join(', ')) : '未找到对应规则', firewall: buildFirewallSnap() });
        }
        return response({ error: 'action 仅支持 allow 或 delete' }, 400);
      }
      case 'firewall/settings': {
        if (docker) return response({ error: 'Docker 部署模式不支持容器内配置宿主机防火墙策略' }, 400);
        if (body.auto_sync !== undefined) fwState.auto_sync = Boolean(body.auto_sync);
        if (body.auto_cleanup !== undefined) fwState.auto_cleanup = Boolean(body.auto_cleanup);
        return response({ ok: true, msg: '防火墙自动同步策略已保存', firewall: buildFirewallSnap() });
      }
      case 'service': data.dashboard.services[body.target] = body.action === 'stop' ? 'inactive' : 'active'; break;
      case 'svc-install': data.dashboard.svc_enabled[body.service] = body.action === 'install'; data.dashboard.services[body.service] = body.action === 'install' ? 'active' : 'inactive'; data.node[body.service].enabled = body.action === 'install'; break;
      case 'regen': data.node[body.target].password = 'fake-regenerated-password'; break;
      case 'repair': return response({ ok: true, results: { 'sing-box': { ok: true, active: 'active' }, caddy: { ok: true, active: 'active' } } });
      case 'health': return response({ ok: true, target: body.target, unit: body.target === 'naive' ? 'caddy' : 'sing-box', enabled: true, active: 'active', port: '23458', port_listening: 'yes', tcp_connect: 'yes', tcp_ms: 3, firewall: docker ? { backend: 'docker-host', allowed: 'unknown' } : { backend: 'ufw', allowed: 'yes' }, landing_remote: body.target.startsWith('landing-') ? 'skip' : '', time_diag: { now_local: '2026-10-24 12:00:00', now_utc: '2026-10-24 04:00:00', timezone: 'Asia/Singapore', offset: '+08:00', ntp_synchronized: docker ? 'host' : 'yes' }, summary: '假数据：入口与 TCP 握手正常' });
      case 'config/export': {
        const includeSecrets = body.include_secrets !== false;
        const secSet = new Set(body.sections || []);
        const svcIDs = new Set((body.service_ids || []).map(String));
        const ldIDs = new Set((body.landing_ids || []).map(String));
        const selectAll = Boolean(body.select_all);
        const wantServices = selectAll || secSet.has('services') || svcIDs.size > 0;
        const wantLandings = selectAll || secSet.has('landings') || ldIDs.size > 0;
        const bundle = {
          format: 'ansgo-config-bundle',
          schema_version: 1,
          exported_at: '2026-12-02T07:00:00Z',
          source_version: '1.11.0-dev',
          includes_secrets: includeSecrets,
          source_meta: { domain, server_ip: ip, panel_title: data.settings.panel_title, deploy_mode: docker ? 'docker' : 'metal' },
          sections: [],
        };
        const uris = [];
        if (wantServices) {
          const picked = (data.node.services || []).filter(s => selectAll || !svcIDs.size || svcIDs.has(String(s.id))).map(s => {
            const out = { id: s.id, type: s.type, name: s.name, enabled: !!s.enabled, port: s.port, method: s.method, disguise: s.disguise };
            if (includeSecrets) {
              if (s.type === 'ss') out.key = s.key || s.password;
              else if (s.type === 'anytls') out.pass = s.pass || s.password;
              else { out.user = s.user; out.pass = s.pass || s.password; }
              if (s.uri) out.uri = s.uri;
              if (s.enabled && s.uri) uris.push({ kind: 'service', id: s.id, name: s.name, type: s.type, port: s.port, enabled: true, uri: s.uri });
            }
            return out;
          });
          bundle.services = picked;
          bundle.sections.push('services');
        }
        if (wantLandings) {
          const picked = landings.filter(l => selectAll || !ldIDs.size || ldIDs.has(String(l.id))).map(l => {
            const out = {
              id: l.id, name: l.name, enabled: !!l.enabled, port: l.port,
              remote_enabled: !!l.remote_enabled, remote_type: l.remote_type || 'ss',
              remote_ss: includeSecrets ? { ...(l.remote_ss || {}) } : { ...(l.remote_ss || {}), password: '' },
              remote_socks: includeSecrets ? { ...(l.remote_socks || {}) } : { ...(l.remote_socks || {}), password: '' },
              failover_ids: [...(l.failover_ids || [])],
            };
            if (includeSecrets) {
              out.password = l.password;
              out.uuid = l.uuid;
              const uri = `anytls://${l.password}@${ip}:${l.port}/?sni=${domain}#Demo-LD-${encodeURIComponent(l.name)}`;
              if (l.enabled) {
                out.uri = uri;
                uris.push({ kind: 'landing', id: l.id, name: l.name, type: 'anytls', port: l.port, enabled: true, uri });
              }
            }
            return out;
          });
          bundle.landings = picked;
          bundle.sections.push('landings');
        }
        if (selectAll || secSet.has('settings_basic')) {
          bundle.settings_basic = {
            panel_title: data.settings.panel_title,
            disguise_panel: data.settings.disguise_panel,
            disguise_naive: data.settings.disguise_naive,
            session_hours: data.settings.session_hours,
            login_lock_threshold: data.settings.login_lock_threshold,
            login_lock_minutes: data.settings.login_lock_minutes,
            backup_keep: data.settings.backup_keep,
          };
          bundle.sections.push('settings_basic');
        }
        if (selectAll || secSet.has('settings_access')) {
          bundle.settings_access = {
            panel_port: data.settings.panel_port,
            url_path: data.settings.url_path,
            server_ip: data.settings.server_ip,
            admin_user: data.settings.admin_user,
            admin_pass_hash: includeSecrets ? '$2a$10$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' : '',
          };
          bundle.sections.push('settings_access');
        }
        if (selectAll || secSet.has('notify')) {
          bundle.notify = { ...data.notify, tg_bot_token: includeSecrets ? '123456:fake-tg-token' : '', smtp_pass: '' };
          bundle.sections.push('notify');
        }
        if (selectAll || secSet.has('cert')) {
          bundle.cert = {
            cert_mode: data['cert/config'].mode,
            acme_email: data['cert/config'].acme_email,
            dynu_api_key: includeSecrets ? 'fake-dynu-key' : '',
          };
          bundle.sections.push('cert');
        }
        if (!bundle.sections.length) return response({ error: '请至少选择一项要导出的配置或节点' }, 400);
        return response({ ok: true, filename: 'ansgo-config-Demo-20261202-070000.json', bundle, uris });
      }
      case 'config/import': {
        const b = body.bundle;
        if (!b || b.format !== 'ansgo-config-bundle') return response({ error: '不支持的配置包格式' }, 400);
        const mode = body.mode || 'replace';
        const secSet = new Set(body.sections || []);
        const svcIDs = new Set((body.service_ids || []).map(String));
        const ldIDs = new Set((body.landing_ids || []).map(String));
        const selectAll = Boolean(body.select_all);
        const pickedSvcs = (b.services || []).filter(s => selectAll || !svcIDs.size || svcIDs.has(String(s.id)));
        const pickedLds = (b.landings || []).filter(l => selectAll || !ldIDs.size || ldIDs.has(String(l.id)));
        const sections = [];
        if ((b.services?.length || 0) > 0 && (selectAll || secSet.has('services') || svcIDs.size > 0)) sections.push('services');
        if ((b.landings?.length || 0) > 0 && (selectAll || secSet.has('landings') || ldIDs.size > 0)) sections.push('landings');
        for (const k of ['settings_basic', 'settings_access', 'notify', 'cert']) {
          if (b[k] && (selectAll || secSet.has(k))) sections.push(k);
        }
        const portChanges = [];
        const warnings = [];
        if (mode === 'merge' && body.auto_resolve_ports && sections.includes('landings') && pickedLds.length) {
          portChanges.push({ kind: 'landing', id: String(nextId), name: pickedLds[0].name || '落地', old_port: pickedLds[0].port, new_port: 24901 });
          warnings.push(`落地服务「${pickedLds[0].name || '落地'}」端口 ${pickedLds[0].port} 冲突，已自动重分配为 24901`);
        }
        const impact = {
          added_services: [],
          updated_services: [],
          disabled_services: [],
          removed_services: [],
          added_landings: [],
          removed_landings: [],
        };
        if (sections.includes('services')) {
          if (mode === 'merge') {
            for (const s of pickedSvcs) impact.added_services.push(`${s.name || s.id} (:${s.port})`);
          } else {
            const pickedSet = new Set(pickedSvcs.map(s => String(s.id)));
            for (const s of pickedSvcs) impact.updated_services.push(`${s.name || s.id} (:${s.port})`);
            for (const cur of data.node.services || []) {
              if (!pickedSet.has(String(cur.id))) {
                if (cur.is_default && cur.enabled) impact.disabled_services.push(`${cur.name} (:${cur.port})`);
                else if (!cur.is_default) impact.removed_services.push(`${cur.name} (:${cur.port})`);
              }
            }
          }
        }
        if (sections.includes('landings')) {
          if (mode === 'merge') {
            for (const l of pickedLds) impact.added_landings.push(`${l.name || '#' + l.id} (:${l.port})`);
          } else {
            for (const l of pickedLds) impact.added_landings.push(`${l.name || '#' + l.id} (:${l.port})`);
            for (const cur of landings) impact.removed_landings.push(`${cur.name || '#' + cur.id} (:${cur.port})`);
          }
        }
        const summary = {
          sections,
          services_count: sections.includes('services') ? pickedSvcs.length : 0,
          landings_count: sections.includes('landings') ? pickedLds.length : 0,
          will_reload_singbox: sections.includes('services') || sections.includes('landings'),
          will_reload_caddy: sections.includes('services') || sections.includes('settings_basic'),
          will_restart_panel: false,
        };
        if (body.dry_run) {
          return response({ ok: true, dry_run: true, can_apply: true, mode, conflicts: [], port_changes: portChanges, warnings, impact, summary });
        }
        if (sections.includes('settings_basic') && b.settings_basic?.panel_title) {
          data.settings.panel_title = b.settings_basic.panel_title;
        }
        if (sections.includes('landings') && mode === 'merge') {
          for (const l of pickedLds) {
            const nid = String(nextId++);
            landings.push({ ...l, id: nid, port: portChanges[0]?.new_port || l.port, has_keys: true });
          }
          syncNodes();
        }
        return response({ ok: true, mode, port_changes: portChanges, warnings, impact, summary, msg: '配置与节点已导入并生效。' });
      }
      case 'system/check-update': return response({ ok: true, current: 'v1.11.0-dev', latest: 'v1.11.0', has_update: true, url: '' });
      case 'system/upgrade': if (docker) return response({ ok: false, error: 'Docker 请在宿主升级', hint: '使用宿主升级命令' }); upgradeStep = 0; return response({ ok: true, started: true });
      case 'system/auto-upgrade': if (docker) return response({ ok: false, error: 'Docker 不支持自动升级' }); data['system/info'].auto_upgrade = body.enabled; return response({ ok: true, enabled: body.enabled });
      case 'system/cleanup': data['system/info'].usage.backups_bytes = 20 * 1024 ** 2; return response({ ok: true, freed_bytes: 22 * 1024 ** 2, log: 'fixture：清理旧备份和过期日志完成' });
      default: return response({ error: '未知夹具接口' }, 404);
    }
    syncNodes();
    return response({ ok: true });
  }
  return { data, request };
}

export function startFixture(port = Number(process.env.PORT || 8788)) {
  const fixture = createFixture({ docker: process.env.ANSGO_FIXTURE_DOCKER === '1', certMode: process.env.ANSGO_FIXTURE_CERT_MODE || 'acme', dynu: process.env.ANSGO_FIXTURE_DYNU || 'apikey' });
  const server = createServer((req, res) => {
    const url = new URL(req.url, 'http://localhost');
    let path = url.pathname.replace(/^\/fixture01(?=\/)/, '');
    const send = (status, body, type = 'application/json; charset=utf-8') => { res.writeHead(status, { 'Content-Type': type, 'Cache-Control': 'no-store' }); res.end(typeof body === 'string' ? body : JSON.stringify(body)); };
    if (path === '/' || path === '/index.html') return send(200, readFileSync(join(ROOT, 'deploy/panel/web/index.html'), 'utf8'), 'text/html; charset=utf-8');
    if (path === '/static/qrcode.min.js') return send(200, readFileSync(join(ROOT, 'deploy/panel/web/qrcode.min.js'), 'utf8'), 'application/javascript');
    if (!path.startsWith('/api/')) return send(404, 'not found', 'text/plain');
    let body = '';
    req.on('data', c => { body += c; if (body.length > 2 * 1024 * 1024) req.destroy(); });
    req.on('end', () => { try { const r = fixture.request(path.slice(5), req.method, body ? JSON.parse(body) : {}); send(r.status, r.body); } catch { send(400, { error: '无效 JSON' }); } });
  });
  server.listen(port, '127.0.0.1', () => console.log(`ANS-GO v1.11.0 UI 夹具（假数据） http://127.0.0.1:${port}/fixture01/`));
  return server;
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) startFixture();
