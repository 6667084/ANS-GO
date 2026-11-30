#!/usr/bin/env node
// 原生 DOM 行为桩 + Node VM；不安装浏览器或 npm 依赖。
import { readFileSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { webcrypto } from 'node:crypto';
import vm from 'node:vm';
import assert from 'node:assert/strict';
import { createFixture } from './panel-ui-fixture.mjs';

const html = readFileSync(new URL('../deploy/panel/web/index.html', import.meta.url), 'utf8');
const script = html.match(/<script>\n([\s\S]*?)<\/script>/)?.[1];
assert.ok(script, '必须存在单一内联脚本');
assert.doesNotMatch(script, /innerHTML|outerHTML|insertAdjacentHTML|\.on(?:click|change|input)\s*=/, '禁止 HTML 字符串插入和内联事件');
assert.doesNotMatch(html, /\son(?:click|change|input|submit)=|<link[^>]+https?:|<script[^>]+https?:/i, '禁止内联事件和外部资源');
const syntax = spawnSync(process.execPath, ['--check', '-'], { input: script, encoding: 'utf8' });
assert.equal(syntax.status, 0, syntax.stderr);
console.log('ok - 内联脚本 node --check；无外部依赖和 HTML 注入入口');

class DOMEvent {
  constructor(type, options = {}) { this.type = type; Object.assign(this, options); }
  preventDefault() { this.defaultPrevented = true; }
}
class Node {
  constructor(tag = '', doc = null, text = null) {
    this.tagName = tag.toUpperCase(); this.ownerDocument = doc; this.childNodes = []; this.parentNode = null;
    this.attributes = new Map(); this.dataset = {}; this.style = {}; this.listeners = new Map(); this._text = text;
    this.value = ''; this.hidden = false; this.disabled = false; this.open = false; this.type = ''; this.checked = false;
    this.classList = {
      contains: c => this.className.split(/\s+/).includes(c),
      add: c => { if (!this.classList.contains(c)) this.className = [this.className, c].filter(Boolean).join(' '); },
      remove: c => { this.className = this.className.split(/\s+/).filter(v => v !== c).join(' '); },
      toggle: (c, force) => { const next = force ?? !this.classList.contains(c); next ? this.classList.add(c) : this.classList.remove(c); return next; },
    };
  }
  get children() { return this.childNodes.filter(n => n.tagName); }
  get lastChild() { return this.childNodes.at(-1); }
  get firstChild() { return this.childNodes[0]; }
  get nextElementSibling() { const siblings = this.parentNode?.children || []; return siblings[siblings.indexOf(this) + 1] || null; }
  get isConnected() { return this === this.ownerDocument?.documentElement || !!this.parentNode?.isConnected; }
  get className() { return this.attributes.get('class') || ''; }
  set className(v) { this.attributes.set('class', v); }
  get id() { return this.attributes.get('id') || ''; }
  set id(v) { this.attributes.set('id', v); }
  get textContent() { return (this._text ?? '') + this.childNodes.map(n => n.textContent).join(''); }
  set textContent(v) { this.childNodes.forEach(n => n.parentNode = null); this.childNodes = []; this._text = String(v ?? ''); }
  set innerHTML(_) { throw new Error('测试拒绝 innerHTML'); }
  set outerHTML(_) { throw new Error('测试拒绝 outerHTML'); }
  append(...nodes) { for (let n of nodes) { if (typeof n === 'string') n = this.ownerDocument.createTextNode(n); n.remove(); n.parentNode = this; this.childNodes.push(n); } }
  replaceChildren(...nodes) { this.textContent = ''; this.append(...nodes); }
  replaceWith(node) { const parent = this.parentNode; if (!parent) return; const index = parent.childNodes.indexOf(this); node.remove(); parent.childNodes[index] = node; node.parentNode = parent; this.parentNode = null; }
  remove() { if (this.parentNode) { const p = this.parentNode; p.childNodes.splice(p.childNodes.indexOf(this), 1); this.parentNode = null; } }
  after(node) { const p = this.parentNode; if (!p) return; node.remove(); p.childNodes.splice(p.childNodes.indexOf(this) + 1, 0, node); node.parentNode = p; }
  setAttribute(k, v) { this.attributes.set(k, String(v)); if (k.startsWith('data-')) this.dataset[k.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase())] = String(v); }
  getAttribute(k) { return this.attributes.get(k) ?? null; }
  removeAttribute(k) { this.attributes.delete(k); }
  addEventListener(type, fn) { if (!this.listeners.has(type)) this.listeners.set(type, []); this.listeners.get(type).push(fn); }
  dispatchEvent(e) { e.target ??= this; for (const fn of this.listeners.get(e.type) || []) fn(e); if (e.bubbles) this.parentNode?.dispatchEvent(e); return !e.defaultPrevented; }
  click() { if (!this.disabled) this.dispatchEvent(new DOMEvent('click')); }
  focus() { this.ownerDocument.activeElement = this; }
  matches(selector) {
    if (selector.includes(',')) return selector.split(',').some(s => this.matches(s.trim()));
    const attr = selector.match(/\[([^=\]]+)(?:="([^"]*)")?\]/);
    if (attr) { const value = attr[1].startsWith('data-') ? this.dataset[attr[1].slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase())] : this.getAttribute(attr[1]); if (value == null || (attr[2] !== undefined && value !== attr[2])) return false; selector = selector.replace(attr[0], ''); }
    if (selector.startsWith('#')) return this.id === selector.slice(1);
    const [tag, cls] = selector.split('.');
    return (!tag || this.tagName.toLowerCase() === tag) && (!cls || this.classList.contains(cls));
  }
  querySelectorAll(selector) { return this.children.flatMap(n => [...(n.matches(selector) ? [n] : []), ...n.querySelectorAll(selector)]); }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
}
function documentStub() {
  const doc = { createElement: tag => new Node(tag, doc), createTextNode: t => new Node('', doc, String(t)), createElementNS: (ns, tag) => { const n = new Node(tag, doc); n.namespaceURI = ns; return n; }, addEventListener() {}, title: '' };
  doc.documentElement = doc.createElement('html'); doc.body = doc.createElement('body'); doc.documentElement.append(doc.body);
  doc.querySelector = s => doc.documentElement.querySelector(s); doc.querySelectorAll = s => doc.documentElement.querySelectorAll(s); doc.getElementById = id => doc.querySelector('#' + id);
  // 仅解析固定静态骨架；动态界面必须由脚本真实 createElement 构建。
  const body = html.match(/<body>([\s\S]*?)<script>/)[1], stack = [doc.body];
  for (const m of body.matchAll(/<\/?[a-zA-Z][^>]*>/g)) {
    const token = m[0], tag = token.match(/^<\/?([\w-]+)/)[1];
    if (token.startsWith('</')) { if (stack.at(-1)?.tagName.toLowerCase() === tag) stack.pop(); continue; }
    const n = doc.createElement(tag);
    for (const a of token.matchAll(/([\w-]+)(?:="([^"]*)")?/g)) { if (a[1] === tag) continue; n.setAttribute(a[1], a[2] || ''); if (a[1] === 'hidden') n.hidden = true; if (a[1] === 'type') n.type = a[2]; }
    stack.at(-1).append(n); if (!['input', 'br', 'meta', 'img', 'hr'].includes(tag)) stack.push(n);
  }
  return doc;
}
const settle = async () => { for (let i = 0; i < 8; i++) await new Promise(resolve => setImmediate(resolve)); };
async function boot(options = {}) {
  const fixture = createFixture(options), posts = [], requests = [], document = documentStub(), storage = new Map(), timeouts = new Map(), qr = [], copies = [], events = new Map(); let timerId = 0;
  const lightMedia = { matches: Boolean(options.systemLight), listeners: [], addEventListener(t, fn) { if (t === 'change') this.listeners.push(fn); } };
  const otherMedia = { matches: false, addEventListener() {} };
  const context = {
    document, console, Event: DOMEvent, URL, Uint8Array, crypto: webcrypto, btoa, atob, confirm: () => true,
    navigator: { clipboard: { writeText: async v => copies.push(v) } }, location: { href: 'http://localhost/fixture01/' },
    localStorage: { getItem: k => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, String(v)) },
    setTimeout: (fn, ms) => { timeouts.set(++timerId, { fn, ms }); return timerId; }, clearTimeout: id => timeouts.delete(id), setInterval: () => 0, clearInterval() {},
    QRCode: class { constructor(_, o) { qr.push(o.text); } },
    fetch: async (url, opts = {}) => {
      const key = String(url).replace(/^api\//, ''), method = opts.method || 'GET', body = opts.body ? JSON.parse(opts.body) : {};
      requests.push({ key, method }); if (method === 'POST') posts.push({ key, body });
      const r = await (context.intercept?.(key, method, body) ?? fixture.request(key, method, body));
      return { status: r.status, ok: r.status >= 200 && r.status < 300, text: async () => JSON.stringify(r.body) };
    },
  };
  context.window = {
    addEventListener: (type, fn) => events.set(type, fn),
    matchMedia: q => String(q).includes('prefers-color-scheme: light') ? lightMedia : otherMedia,
  };
  context.globalThis = context;
  vm.createContext(context); vm.runInContext(script, context); await settle();
  const setSystemLight = v => { lightMedia.matches = Boolean(v); for (const fn of lightMedia.listeners) fn({ matches: lightMedia.matches }); };
  return { ctx: context, fixture, posts, requests, document, storage, timeouts, qr, copies, events, setSystemLight, get: expr => vm.runInContext(expr, context), tab: async t => { await context.showTab(t, { force: true }); await settle(); } };
}
function input(n, value) { n.value = String(value); n.dispatchEvent(new DOMEvent('input', { bubbles: true })); }
function change(n, value) { n.value = String(value); n.dispatchEvent(new DOMEvent('change', { bubbles: true })); }
function findButton(root, text) { const b = root.querySelectorAll('button').find(b => b.textContent.trim() === text); assert.ok(b, '按钮存在：' + text); return b; }
async function click(b) { b.click(); await settle(); }
let passed = 1;
async function test(name, fn) { try { await fn(); passed++; console.log('ok - ' + name); } catch (error) { console.error('FAIL - ' + name); throw error; } }

await test('登录前找回密码默认折叠，两种命令各自可复制且不查询部署形态', async () => {
  const b = await boot();
  b.fixture.data.auth.authed = false; b.requests.length = 0; await b.ctx.checkAuth();
  const details = b.document.querySelector('#passwordHelp'), commands = b.document.querySelector('#passwordCommands');
  assert.equal(details.tagName, 'DETAILS'); assert.equal(details.open, false);
  assert.match(html, /<summary>忘记密码？<\/summary>/);
  assert.equal(b.document.querySelector('#login').hidden, false);
  details.open = true;
  assert.deepEqual(commands.querySelectorAll('code').map(n => n.textContent), ['ansgo-admin panel-pass', 'docker exec -it ansgo ansgo-admin panel-pass']);
  assert.match(commands.textContent, /裸金属.*服务器 SSH.*Docker.*宿主机 SSH.*若改过容器名/);
  const buttons = commands.querySelectorAll('button');
  assert.equal(buttons.length, 2);
  for (const btn of buttons) await click(btn);
  assert.deepEqual(b.copies, ['ansgo-admin panel-pass', 'docker exec -it ansgo ansgo-admin panel-pass']);
  assert.deepEqual(b.requests.map(r => r.key), ['auth']);
  assert.ok(!('deploy_mode' in b.fixture.data.auth));
});
await test('登录后按 Docker/裸金属渲染 SSH 恢复命令，复制、停止确认与提示保持一致', async () => {
  for (const docker of [false, true]) {
    const b = await boot({ docker }); await b.tab('mgmt');
    const root = b.document.querySelector('[data-fold="mgmt.panel"]'), command = (docker ? 'docker exec ansgo ' : '') + 'ansgo-admin restart panel';
    assert.ok(b.requests.some(r => r.key === 'system/info'));
    assert.equal(root.querySelector('code').textContent, command);
    assert.equal(b.ctx.adminCmd('panel-pass'), (docker ? 'docker exec -it ansgo ' : '') + 'ansgo-admin panel-pass');
    assert.equal(b.ctx.adminCmd('restart all'), (docker ? 'docker exec ansgo ' : '') + 'ansgo-admin restart all');
    assert.equal(b.ctx.adminCmd('prune', true), (docker ? 'docker exec -it ansgo ' : '') + 'ansgo-admin prune');
    if (docker) assert.match(root.textContent, /宿主机 SSH.*若改过容器名/);
    else assert.ok(!root.textContent.includes('docker exec'));
    await click(findButton(root, '复制命令')); assert.equal(b.copies.at(-1), command);
    let confirmation;
    b.ctx.confirm = text => { confirmation = text; return false; };
    await click(findButton(root, '停止面板')); assert.ok(confirmation.includes(command)); assert.equal(b.posts.length, 0);
    b.ctx.confirm = () => true;
    await click(findButton(root, '停止面板'));
    assert.ok(b.document.querySelector('#toast').textContent.includes(command));
    assert.deepEqual(b.posts.at(-1).body, { target: 'panel', action: 'stop' });
  }
});
await test('部署形态加载失败时不显示错误的裸金属兜底命令', async () => {
  const b = await boot({ docker: true });
  b.ctx.intercept = key => key === 'system/info' ? { status: 500, body: { error: '部署信息暂不可用' } } : null;
  await b.tab('mgmt');
  assert.equal(b.document.querySelector('[data-fold="mgmt.panel"]'), null);
  assert.match(b.document.querySelector('#content').textContent, /部署信息暂不可用/);
});

await test('落地 SS↔SOCKS 切换保留双份值，显式关闭远端仍提交 false', async () => {
  const b = await boot(); await b.tab('landing'); const e = b.get('state.landings.get("1")');
  input(e.inputs.ss_host, 'your-domain.com'); input(e.inputs.ss_password, 'SS-draft');
  await click(e.segment.children[1]); input(e.inputs.socks_host, 'socks.your-domain.com'); input(e.inputs.socks_password, 'SOCKS-draft');
  await click(e.segment.children[0]); assert.equal(e.inputs.ss_password.value, 'SS-draft'); await click(e.segment.children[1]); change(e.inputs.remote_enabled, 'false');
  assert.equal(e.mark.hidden, false); assert.equal(e.ss.hidden, true); assert.equal(e.socks.hidden, false);
  await click(findButton(e.root, '保存修改'));
  const payload = b.posts.find(p => p.key === 'landings/update').body;
  assert.deepEqual(payload.remote_ss, { host: 'your-domain.com', port: 8388, method: '2022-blake3-aes-128-gcm', password: 'SS-draft' });
  assert.deepEqual(payload.remote_socks, { host: 'socks.your-domain.com', port: 1080, user: 'fake-user', password: 'SOCKS-draft' });
  assert.equal(payload.remote_type, 'socks'); assert.equal(payload.remote_enabled, false);
  const saved = b.get('state.landings.get("1")'); assert.equal(saved.mark.hidden, true); assert.match(saved.summary.textContent, /direct 直连/);
});
await test('创建/保存/重置/删除只操作对应落地卡，保留其他卡片草稿与 DOM', async () => {
  const b = await boot(); await b.tab('landing'); const other = b.get('state.landings.get("2")'); input(other.inputs.name, '尚未保存的名称'); input(other.inputs.ss_password, 'unsaved-SS');
  let first = b.get('state.landings.get("1")'); await click(findButton(first.root, '保存修改')); first = b.get('state.landings.get("1")');
  input(first.inputs.name, '本卡片也有草稿'); await click(findButton(first.root, '重置凭证')); assert.equal(first.inputs.name.value, '本卡片也有草稿'); assert.equal(first.inputs.password.value, 'fake-regenerated-password');
  const create = b.document.querySelector('[data-fold="landing.create"]'), fields = create.querySelectorAll('input'); input(fields[0], '新线路'); input(fields[1], 23463); await click(findButton(create, '创建落地'));
  await click(findButton(first.root, '删除'));
  assert.equal(other, b.get('state.landings.get("2")')); assert.equal(other.inputs.name.value, '尚未保存的名称'); assert.equal(other.inputs.ss_password.value, 'unsaved-SS'); assert.equal(other.mark.hidden, false); assert.equal(other.root.isConnected, true);
});
await test('落地草稿的离页确认与 beforeunload；取消离页保持原页面', async () => {
  const b = await boot(); await b.tab('landing'); input(b.get('state.landings.get("1").inputs.name'), 'draft'); b.ctx.confirm = () => false;
  await b.ctx.showTab('node'); assert.equal(b.get('state.tab'), 'landing');
  const event = new DOMEvent('beforeunload'); b.events.get('beforeunload')(event); assert.equal(event.defaultPrevented, true);
});
await test('仪表盘健康检测为次级按钮；内容焦点无青色边框，页面不透明度渐入', async () => {
  const b = await boot(); await b.tab('dash');
  const buttons = b.document.querySelector('[data-fold="dash.services"]').querySelectorAll('button').filter(n => n.textContent === '健康检测');
  assert.equal(buttons.length, 4); assert.ok(buttons.every(n => n.classList.contains('secondary')));
  assert.match(html, /\.content:focus-visible\{outline:none\}/);
  assert.doesNotMatch(html, /animation:appear|@keyframes appear/);
});
await test('仪表盘、服务与落地健康检测显示摘要、展开详情及 direct 提示', async () => {
  const b = await boot({ docker: true });
  for (const tab of ['dash', 'mgmt', 'landing']) {
    await b.tab(tab);
    const root = tab === 'dash' ? b.document.querySelector('[data-fold="dash.services"]')
      : b.get(tab === 'mgmt' ? 'state.services.get("ss").root' : 'state.landings.get("1").root');
    await click(findButton(root, '健康检测'));
    const box = root.querySelector('.diagnostic');
    assert.ok(box?.isConnected); assert.equal(box.hidden, false);
    assert.match(box.textContent, /假数据：入口与 TCP 握手正常/);
    const details = box.querySelector('details');
    assert.equal(details.open, false);
    assert.equal(details.querySelector('summary').textContent, '展开详情');
    details.open = true;
    assert.match(details.textContent, /端口监听.*TCP 握手/);
    assert.match(details.textContent, /Docker 共享宿主时间/);
    if (tab === 'landing') assert.match(box.textContent, /未启用远端出口（走 direct）/);
  }
  b.ctx.intercept = key => key === 'health' ? { status: 200, body: { ok: true, enabled: true, active: 'failed', summary: '<错误>：启动限速', landing_remote: 'no', landing_remote_reason: '远端不可达' } } : null;
  const root = b.get('state.landings.get("1").root');
  await click(findButton(root, '健康检测'));
  assert.match(root.querySelector('.diagnostic').textContent, /需要关注.*<错误>：启动限速.*远端不可达/);
});
await test('manual 填凭证后直接签发切换，失败日志可见且按钮恢复', async () => {
  const b = await boot({ certMode: 'manual', dynu: 'none' }); await b.tab('cert');
  const e = b.get('state.cert'), action = findButton(e.form.root, '签发并切换到 ACME');
  assert.equal(e.apiKey.wrap.parentNode.parentNode.hidden, false);
  input(e.apiKey.input, 'example-key'); input(e.email.input, 'admin@your-domain.com');
  b.ctx.intercept = (key, method) => key === 'cert/issue' && method === 'POST' ? { status: 500, body: { ok: false, error: '签发失败', log: '本次 DNS 校验失败' } } : null;
  await click(action);
  assert.equal(e.mode.input.value, 'manual'); assert.equal(e.log.hidden, false); assert.equal(e.log.textContent, '本次 DNS 校验失败'); assert.equal(e.actions.root.open, true); assert.equal(action.disabled, false);
  assert.equal(b.posts.at(-1).body.dynu_api_key, 'example-key');
  assert.equal(b.posts.at(-1).key, 'cert/issue'); assert.ok(!b.posts.some(p => p.key === 'cert/config'));
  b.ctx.intercept = (key, method) => key === 'cert/issue' && method === 'POST' ? { status: 200, body: { ok: true, log: '本次签发成功', restart_in: 3, new_url: 'https://your-domain.com/admin/' } } : null;
  await click(action); assert.equal(e.log.textContent, '本次签发成功'); assert.equal(b.document.querySelector('#overlay').hidden, false);
});
await test('证书脚本仅 Docker+manual 显示；未保存来源隐藏所有旧模式操作', async () => {
  for (const docker of [false, true]) for (const mode of ['acme', 'manual']) {
    const b = await boot({ docker, certMode: mode }); await b.tab('cert'); const sync = b.document.querySelector('#docker_sync_wrap'), entry = b.get('state.cert');
    if (docker) assert.equal(sync.hidden, mode !== 'manual'); else assert.equal(sync, null);
    change(entry.mode.input, mode === 'manual' ? 'acme' : 'manual');
    assert.equal(entry.acmeOps.hidden, true); assert.equal(entry.manualOps.hidden, true); assert.equal(entry.pending.hidden, false);
    if (docker) assert.equal(sync.hidden, mode === 'manual');
    await click(findButton(entry.form.root, '保存来源设置'));
    const payload = b.posts.find(p => p.key === 'cert/config').body; assert.equal(payload.mode, mode === 'manual' ? 'acme' : 'manual');
    assert.ok(!('dynu_client_id' in payload)); assert.equal(entry.pending.hidden, true);
  }
});
await test('证书 API Key/邮箱提交与 OAuth 兼容提示；同步脚本 Bash 语法/引号安全', async () => {
  const b = await boot({ docker: true, certMode: 'manual', dynu: 'oauth' }); await b.tab('cert');
  assert.match(b.document.querySelector('#content').textContent, /OAuth.*兼容.*迁移/);
  const path = "/etc/your-domain.com/a'quoted\nANSGO_SYNC_EOF\n$(touch /tmp/should-not-exist)";
  const script1 = b.ctx.dockerManualSyncScript(path, '/etc/key.pem'), script2 = b.ctx.dockerManualCronInstallScript(path, '/etc/key.pem');
  for (const text of [script1, script2]) { assert.ok(text.startsWith('#!/usr/bin/env bash\n')); const r = spawnSync('/bin/bash', ['-n'], { input: text, encoding: 'utf8' }); assert.equal(r.status, 0, r.stderr); }
  assert.match(script2, /root \/bin\/bash \/usr\/local\/bin\/ansgo-docker-sync-manual-cert/);
  const e = b.get('state.cert'); change(e.mode.input, 'acme'); input(b.document.querySelector('#dynu_api_key'), 'fake-api-key'); input(b.document.querySelector('#acme_email'), 'admin@your-domain.com');
  await click(findButton(e.form.root, '保存来源设置')); const payload = b.posts.find(p => p.key === 'cert/config').body; assert.equal(payload.dynu_api_key, 'fake-api-key'); assert.equal(payload.acme_email, 'admin@your-domain.com');
});
await test('节点 Naive 固定域名，其余含落地优先 IP；复制和二维码使用完整原始 URI', async () => {
  const b = await boot(); await b.tab('node'); const root = b.document.querySelector('#content'), naive = root.querySelector('[data-fold="node.naive"]'), anytls = root.querySelector('[data-fold="node.anytls"]'), landing = root.querySelector('[data-fold="node.landing.1"]');
  assert.match(naive.textContent, /your-domain\.com/); assert.ok(!naive.textContent.includes('203.0.113.7')); assert.match(anytls.textContent, /203\.0\.113\.7/); assert.match(landing.textContent, /203\.0\.113\.7/);
  await click(findButton(naive, '复制 URI')); await click(findButton(naive, '二维码')); assert.equal(b.copies.at(-1), b.fixture.data.node.naive.uri); assert.equal(b.qr.at(-1), b.copies.at(-1));
});
await test('节点/落地/设置/证书/日志恶意字符串只作为文本与 value，不生成标签', async () => {
  const b = await boot(), hostile = '<img onerror="alert(1)" src=x>\'" `${alert(2)}` & <svg/onload=alert(3)>';
  b.fixture.data.node.landings[0].name = hostile; b.fixture.data.node.landings[0].uri = hostile; b.fixture.data.node.anytls.password = hostile;
  b.fixture.data.landings.landings[0].name = hostile; b.fixture.data.settings.panel_title = hostile; b.fixture.data['cert/config'].fullchain = hostile; b.fixture.data['cert/config'].host_fullchain = hostile; b.fixture.data.logs.logs = hostile;
  for (const tab of ['node', 'landing', 'set', 'cert', 'log']) {
    await b.tab(tab); if (tab === 'log') await click(findButton(b.document.querySelector('#content'), '刷新日志'));
    assert.equal(b.document.querySelector('#content').querySelectorAll('img').length, 0);
    assert.ok(b.document.querySelector('#content').textContent.includes(hostile) || b.document.querySelectorAll('input').some(n => n.value === hostile), tab + ' 完整保留特殊字符');
  }
  await b.tab('set'); assert.equal(b.document.querySelector('#s_panel_title').value, hostile);
});
await test('统一 api 识别 401 并回登录，重新登录恢复当前卡片草稿', async () => {
  const b = await boot(); await b.tab('landing'); const first = b.get('state.landings.get("1")'); input(first.inputs.name, '失效会话草稿');
  b.ctx.intercept = key => key === 'logs' ? { status: 401, body: { error: 'unauthorized' } } : null;
  await assert.rejects(b.ctx.api('api/logs'), /会话已过期/); assert.equal(b.document.querySelector('#login').hidden, false); assert.equal(b.document.querySelector('#app').hidden, true);
  b.ctx.intercept = null; await b.ctx.doLogin(); await settle(); assert.equal(b.document.querySelector('#app').hidden, false); assert.equal(first.inputs.name.value, '失效会话草稿'); assert.equal(first.root.isConnected, true);
});
await test('加载新页面时遇到 401，登录后重新加载目标页面，不停在加载占位', async () => {
  const b = await boot();
  b.ctx.intercept = key => key === 'node' ? { status: 401, body: { error: 'expired' } } : null;
  await b.ctx.showTab('node'); assert.equal(b.document.querySelector('#app').hidden, true);
  b.ctx.intercept = null; await b.ctx.doLogin(); await settle();
  assert.equal(b.get('state.tab'), 'node'); assert.ok(b.document.querySelector('[data-fold="node.anytls"]')); assert.equal(b.document.querySelector('#app').hidden, false);
});
await test('统一 api 识别 ok:false / errors / error+hint / 日志错误；请求均相对路径', async () => {
  const b = await boot();
  for (const body of [{ ok: false, errors: ['first', 'second'] }, { error: 'bad', hint: 'repair' }, { ok: false, msg: '签发失败', log: 'safe-log' }, { ok: false }]) {
    b.ctx.intercept = () => ({ status: 200, body }); await assert.rejects(b.ctx.api('api/service')); const text = b.document.querySelector('#toast').textContent; if (body.hint) assert.match(text, /bad\nrepair/); if (body.errors) assert.match(text, /first；second/);
  }
  assert.ok(b.requests.every(r => !r.key.startsWith('/')));
});
await test('旧页面慢响应不会覆盖新页面', async () => {
  const b = await boot(); let resolve;
  b.ctx.intercept = key => key === 'node' ? new Promise(r => resolve = r) : null;
  const pending = b.ctx.showTab('node', { force: true }); await settle(); await b.tab('system'); resolve({ status: 200, body: b.fixture.data.node }); await pending;
  assert.equal(b.get('state.tab'), 'system'); assert.match(b.document.querySelector('#content').textContent, /系统维护/); assert.equal(b.document.querySelector('[data-fold="node.anytls"]'), null);
});
await test('服务只提交变化的凭证/端口；未安装服务先保存编辑值再安装', async () => {
  const b = await boot(); await b.tab('mgmt'); let e = b.get('state.services.get("anytls")'); input(e.inputs.pass, 'edited-password'); await click(findButton(e.root, '保存修改'));
  assert.equal(b.posts.filter(p => p.key === 'port').length, 0); assert.equal(b.posts.find(p => p.key === 'key').body.pass, 'edited-password');
  e = b.get('state.services.get("socks")'); input(e.inputs.port, 24500); input(e.inputs.pass, 'before-install'); await click(findButton(e.root, '保存参数并安装'));
  const posts = b.posts.slice(1); assert.deepEqual(posts.map(p => p.key), ['port', 'key', 'svc-install']); assert.equal(posts[0].body.port, 24500); assert.equal(posts[1].body.pass, 'before-install');
});
await test('SS256 随机密钥为 32 字节；非法凭证在端口提交前拦截', async () => {
  const b = await boot(); await b.tab('mgmt'); const e = b.get('state.services.get("ss")');
  input(e.inputs.method, '2022-blake3-aes-256-gcm');
  const random = e.inputs.key.parentNode.querySelector('button'); await click(random);
  assert.equal(Buffer.from(e.inputs.key.value, 'base64').length, 32);
  const naive = b.get('state.services.get("naive")'); input(naive.inputs.port, 25000); input(naive.inputs.pass, 'invalid password');
  await click(findButton(naive.root, '保存修改')); assert.equal(b.posts.length, 0); assert.match(b.document.querySelector('#toast').textContent, /不能包含/);
});
await test('服务保存按钮 loading 去重，失败保留草稿并给出 hint', async () => {
  const b = await boot(); await b.tab('mgmt'); const e = b.get('state.services.get("anytls")'), btn = findButton(e.root, '保存修改'); input(e.inputs.pass, 'draft'); let finish;
  b.ctx.intercept = (key, method) => key === 'key' && method === 'POST' ? new Promise(resolve => finish = resolve) : null;
  btn.click(); btn.click(); await settle(); assert.equal(btn.disabled, true); assert.equal(btn.getAttribute('aria-busy'), 'true'); assert.equal(b.posts.filter(p => p.key === 'key').length, 1);
  finish({ status: 500, body: { ok: false, error: 'failed', hint: 'restore configuration' } }); await settle(); assert.equal(btn.disabled, false); assert.equal(e.inputs.pass.value, 'draft'); assert.equal(e.mark.hidden, false); assert.match(b.document.querySelector('#toast').textContent, /restore configuration/);
});
await test('设置只发变更字段，空 IP 不覆盖自动值；no-caddy 不提交隐藏字段', async () => {
  const b = await boot(); b.fixture.data.settings.server_ip = ''; b.fixture.data.settings.caddy_enable = 'false'; await b.tab('set'); input(b.document.querySelector('#s_panel_title'), 'New-title');
  await click(findButton(b.document.querySelector('#content'), '保存设置')); assert.deepEqual(b.posts.at(-1).body, { panel_title: 'New-title' });
  input(b.document.querySelector('#s_server_ip'), '203.0.113.8'); await click(findButton(b.document.querySelector('#content'), '保存设置')); assert.equal(b.posts.at(-1).body.server_ip, '203.0.113.8');
  input(b.document.querySelector('#s_server_ip'), ''); await click(findButton(b.document.querySelector('#content'), '保存设置')); assert.equal(b.posts.at(-1).body.server_ip, '');
});
await test('系统维护显示资源/占用/上限，策略保存与清理显示释放空间', async () => {
  const b = await boot(); await b.tab('system'); const root = b.document.querySelector('#content');
  for (const text of ['系统维护', '物理内存', 'Journal', '配置备份', '64M', '96M', '80M']) assert.ok(root.textContent.includes(text));
  input(b.document.querySelector('#backup_keep'), 7); await click(findButton(root, '保存策略')); assert.equal(b.posts.at(-1).key, 'settings'); assert.equal(b.posts.at(-1).body.backup_keep, 7);
  await click(findButton(root, '一键清理')); assert.match(root.textContent, /已释放 22\.0 MB/); await click(findButton(root, '检查更新')); assert.match(root.textContent, /发现新版本/);
});
await test('Docker 禁用自动/一键升级并显示宿主升级命令', async () => {
  const b = await boot({ docker: true }); await b.tab('system'); const root = b.document.querySelector('#content'); assert.equal(findButton(root, '一键升级').disabled, true); assert.equal(root.querySelector('select').disabled, true); assert.match(root.textContent, /curl -fsSL https:\/\/raw\.githubusercontent\.com\/6667084\/ANS-GO\/main\/deploy\/upgrade\.sh \| bash/);
});
await test('升级轮询在面板离线时重试，恢复后展示结果并刷新版本', async () => {
  const b = await boot(); await b.tab('system'); const start = findButton(b.document.querySelector('#content'), '一键升级'); await click(start); assert.equal(b.get('state.upgrading'), true); assert.equal(start.disabled, true); await click(start); assert.equal(b.posts.filter(p => p.key === 'system/upgrade').length, 1);
  b.ctx.intercept = key => key === 'system/upgrade-status' ? Promise.reject(new Error('offline')) : null; await b.ctx.pollUpgrade(); assert.match(b.document.querySelector('#upgradeMessage').textContent, /自动重连/);
  b.ctx.intercept = null; await b.ctx.pollUpgrade(); await b.ctx.pollUpgrade(); assert.equal(b.get('state.upgrading'), false); assert.match(b.document.querySelector('#upgradeMessage').textContent, /升级成功/); assert.match(b.document.querySelector('#upgradeLog').textContent, /面板已恢复/);
});
await test('启动新升级后忽略旧 success 残留，必须观察到新任务状态', async () => {
  const b = await boot(), stale = { running: false, result: 'success', log: 'old success' };
  b.fixture.data['system/upgrade-status'] = stale; await b.tab('system');
  let phase = 'stale';
  b.ctx.intercept = key => key === 'system/upgrade-status' ? { status: 200, body: phase === 'stale' ? stale : phase === 'running' ? { running: true, result: '', log: 'new task' } : { running: false, result: 'success', log: 'new success' } } : null;
  await click(findButton(b.document.querySelector('#content'), '一键升级'));
  assert.equal(b.get('state.upgrading'), true); assert.match(b.document.querySelector('#upgradeMessage').textContent, /等待/);
  phase = 'running'; await b.ctx.pollUpgrade(); phase = 'success'; await b.ctx.pollUpgrade(); assert.equal(b.get('state.upgrading'), false);
});
await test('删除最后落地再创建时正确切换空态，不积累旧提示', async () => {
  const b = await boot(); await b.tab('landing');
  await click(findButton(b.get('state.landings.get("1").root'), '删除')); await click(findButton(b.get('state.landings.get("2").root'), '删除'));
  const empty = b.document.querySelector('#landingList').nextElementSibling; assert.equal(empty.hidden, false);
  const form = b.document.querySelector('[data-fold="landing.create"]'), inputs = form.querySelectorAll('input'); input(inputs[0], 'new'); input(inputs[1], 24500);
  await click(findButton(form, '创建落地')); assert.equal(empty.hidden, true); assert.equal(b.document.querySelector('#content').querySelectorAll('.empty').length, 1);
});
await test('折叠栏目/主题/侧栏本地记忆；服务和高级栏目默认折叠', async () => {
  const b = await boot(); await b.tab('mgmt'); const e = b.get('state.services.get("ss")'); assert.equal(e.root.open, false);
  await click(findButton(b.document.querySelector('#content'), '全部展开')); assert.equal(e.root.open, true); assert.equal(b.storage.get('ansgo_fold:service.ss'), 'open'); await b.tab('node'); await b.tab('mgmt'); assert.equal(b.get('state.services.get("ss").root.open'), true);
  b.ctx.toggleTheme(); assert.equal(b.storage.get('ansgo_theme'), 'light'); b.document.querySelector('#collapseBtn').click(); assert.equal(b.storage.get('ansgo_sidebar'), 'collapsed');
});
await test('默认主题跟随系统并实时响应切换，手动切换按三态循环并可回到跟随系统', async () => {
  assert.doesNotMatch(html, /<html[^>]+data-theme=/, 'HTML 根节点不得写死主题以防浅色系统首屏闪烁');
  assert.match(html, /@media\s*\(prefers-color-scheme:\s*light\)/, 'CSS 需含浅色系统媒体查询');
  // 浅色系统默认浅色
  const bl = await boot({ systemLight: true });
  assert.equal(bl.document.documentElement.getAttribute('data-theme'), 'light');
  assert.equal(bl.document.documentElement.getAttribute('data-theme-mode'), 'system');
  assert.match(bl.document.querySelector('#themeBtn').title, /跟随系统.*浅色/);
  // 系统切深色时自动联动
  bl.setSystemLight(false);
  assert.equal(bl.document.documentElement.getAttribute('data-theme'), 'dark');
  assert.equal(bl.document.documentElement.getAttribute('data-theme-mode'), 'system');
  // 切回浅色系统，点击三态循环：system(light) -> dark -> light -> system
  bl.setSystemLight(true);
  assert.equal(bl.document.documentElement.getAttribute('data-theme'), 'light');
  bl.ctx.toggleTheme();
  assert.equal(bl.storage.get('ansgo_theme'), 'dark');
  assert.equal(bl.document.documentElement.getAttribute('data-theme'), 'dark');
  // 手动锁定后系统变化不覆盖
  bl.setSystemLight(true);
  assert.equal(bl.document.documentElement.getAttribute('data-theme'), 'dark');
  bl.ctx.toggleTheme();
  assert.equal(bl.storage.get('ansgo_theme'), 'light');
  assert.equal(bl.document.documentElement.getAttribute('data-theme'), 'light');
  bl.ctx.toggleTheme();
  assert.equal(bl.storage.get('ansgo_theme'), 'system');
  assert.equal(bl.document.documentElement.getAttribute('data-theme-mode'), 'system');
  // 深色系统下：system(dark) -> light -> dark -> system
  const bd = await boot({ systemLight: false });
  assert.equal(bd.document.documentElement.getAttribute('data-theme'), 'dark');
  assert.equal(bd.document.documentElement.getAttribute('data-theme-mode'), 'system');
  bd.ctx.toggleTheme(); assert.equal(bd.storage.get('ansgo_theme'), 'light'); assert.equal(bd.document.documentElement.getAttribute('data-theme'), 'light');
  bd.ctx.toggleTheme(); assert.equal(bd.storage.get('ansgo_theme'), 'dark'); assert.equal(bd.document.documentElement.getAttribute('data-theme'), 'dark');
  bd.ctx.toggleTheme(); assert.equal(bd.storage.get('ansgo_theme'), 'system'); assert.equal(bd.document.documentElement.getAttribute('data-theme-mode'), 'system');
});
await test('极简 UI 回归：单卡日志页无多余折叠工具，设置页默认展开且校验范围并刷新顶栏用户', async () => {
  const b = await boot();
  await b.tab('log');
  assert.equal(b.document.querySelector('.fold-tools'), null);
  await b.tab('set');
  assert.equal(b.document.querySelector('[data-fold="settings.basic"]').open, true);
  input(b.document.querySelector('#s_panel_port'), 70000);
  await click(findButton(b.document.querySelector('#content'), '保存设置'));
  assert.equal(b.posts.length, 0);
  assert.match(b.document.querySelector('#toast').textContent, /1–65535/);
  input(b.document.querySelector('#s_panel_port'), 23456);
  input(b.document.querySelector('#s_admin_user'), 'ops_admin');
  await click(findButton(b.document.querySelector('#content'), '保存设置'));
  assert.equal(b.document.querySelector('#topuser').textContent, 'ops_admin');
});
await test('证书页动态更新签发切换按钮与概览；服务刷新保持展开状态；写后失效仪表盘缓存', async () => {
  const b = await boot({ certMode: 'acme', dynu: 'apikey' });
  await b.tab('cert');
  const ce = b.get('state.cert');
  assert.equal(findButton(ce.form.root, '签发并切换到 ACME').hidden, true);
  change(ce.mode.input, 'manual');
  await click(findButton(ce.form.root, '保存来源设置'));
  assert.equal(findButton(ce.form.root, '签发并切换到 ACME').hidden, false);
  b.requests.length = 0;
  await b.tab('dash');
  assert.ok(b.requests.some(r => r.key === 'dashboard'));
  await b.tab('mgmt');
  const ss = b.get('state.services.get("ss")');
  ss.root.open = true;
  await click(findButton(ss.root, '重启'));
  assert.equal(b.get('state.services.get("ss").root.open'), true);
});
await test('落地故障转移配置提交、状态条显示与手动切回主节点', async () => {
  const b = await boot();
  b.fixture.data.landings.landings[1].remote_enabled = true;
  b.fixture.data.landings.landings[0].failover_id = '2';
  b.fixture.data.landings.landings[0].failover_state = {
    landing_id: '1', active_tag: 'landing-out-2', active_id: '2', active_name: '备用线路',
    failed_over: true, all_down: false, last_check: 1795860000,
    nodes: [
      { id: '1', name: '远端出口', tag: 'landing-out-1', healthy: false, checked: true, delay_ms: 0 },
      { id: '2', name: '备用线路', tag: 'landing-out-2', healthy: true, checked: true, delay_ms: 42 },
    ],
  };
  await b.tab('landing');
  const first = b.get('state.landings.get("1")');
  assert.equal(first.inputs.failover_id.value, '2');
  assert.match(first.summary.textContent, /已转移 → 备用线路/);
  assert.equal(first.failoverBar.hidden, false);
  assert.match(first.failoverBar.textContent, /当前出口：备用线路 · 42 ms/);
  await click(findButton(first.failoverBar, '切回主节点'));
  assert.deepEqual(b.posts.at(-1), { key: 'landings/failover-switch', body: { id: '1', target: 'landing-out-1' } });
  assert.match(first.summary.textContent, /SS 远端 · 主备/);
  change(first.inputs.failover_id, 'direct');
  await click(findButton(first.root, '保存修改'));
  assert.equal(b.posts.at(-1).body.failover_id, 'direct');
});
await test('落地支持直接新增多个 Shadowsocks/SOCKS5 故障转移远端、排序、移除与提交', async () => {
  const b = await boot();
  await b.tab('landing');
  const first = b.get('state.landings.get("1")');
  assert.equal(first.failoverList.hidden, true);
  assert.equal(first.mark.hidden, true);

  // 新增一个 SS 转移节点 + 一个 SOCKS5 转移节点
  await click(findButton(first.root, '+ Shadowsocks'));
  await click(findButton(first.root, '+ SOCKS5'));
  assert.equal(first.failoverList.hidden, false);
  assert.equal(first.failoverItems.length, 2);
  assert.equal(first.mark.hidden, false);

  const [itemSS, itemSocks] = first.failoverItems;
  assert.equal(itemSS.type, 'ss');
  assert.equal(itemSS.upBtn.disabled, true);
  assert.equal(itemSS.downBtn.disabled, false);
  assert.equal(itemSocks.type, 'socks');
  assert.equal(itemSocks.upBtn.disabled, false);
  assert.equal(itemSocks.downBtn.disabled, true);

  input(itemSS.inputs.name, '日本 SS 备');
  input(itemSS.inputs.ss_host, '203.0.113.30');
  input(itemSS.inputs.ss_port, 8389);
  input(itemSS.inputs.ss_password, 'AAAAAAAAAAAAAAAAAAAAAA==');

  // 切换协议保留草稿
  await click(itemSS.segment.children[1]);
  assert.equal(itemSS.type, 'socks');
  input(itemSS.inputs.socks_host, 'draft-socks.example.com');
  await click(itemSS.segment.children[0]);
  assert.equal(itemSS.type, 'ss');
  assert.equal(itemSS.inputs.ss_host.value, '203.0.113.30');

  input(itemSocks.inputs.name, '香港 SOCKS 备');
  input(itemSocks.inputs.socks_host, '203.0.113.31');
  input(itemSocks.inputs.socks_port, 1081);
  input(itemSocks.inputs.socks_user, 'fbuser');
  input(itemSocks.inputs.socks_password, 'fbpass');

  // 将 SOCKS5 上移到第 1 位，验证边界禁用状态不被重置
  await click(itemSocks.upBtn);
  assert.equal(first.failoverItems[0], itemSocks);
  assert.equal(first.failoverItems[1], itemSS);
  assert.equal(itemSocks.idxEl.textContent, '备 1');
  assert.equal(itemSS.idxEl.textContent, '备 2');
  assert.equal(itemSocks.upBtn.disabled, true);
  assert.equal(itemSocks.downBtn.disabled, false);
  assert.equal(itemSS.upBtn.disabled, false);
  assert.equal(itemSS.downBtn.disabled, true);

  // 保存修改并验证请求体顺序和更新后的卡片状态
  await click(findButton(first.root, '保存修改'));
  const body = b.posts.at(-1).body;
  assert.equal(body.failover_remotes.length, 2);
  assert.deepEqual(body.failover_remotes[0], { id: '', name: '香港 SOCKS 备', type: 'socks', host: '203.0.113.31', port: 1081, user: 'fbuser', password: 'fbpass' });
  assert.deepEqual(body.failover_remotes[1], { id: '', name: '日本 SS 备', type: 'ss', host: '203.0.113.30', port: 8389, method: '2022-blake3-aes-128-gcm', password: 'AAAAAAAAAAAAAAAAAAAAAA==' });

  const saved = b.get('state.landings.get("1")');
  assert.equal(saved.mark.hidden, true);
  assert.equal(saved.failoverItems.length, 2);
  assert.match(saved.summary.textContent, /SS 远端 · 主备/);
  assert.equal(saved.failoverBar.hidden, false);
  assert.match(saved.failoverBar.textContent, /香港 SOCKS 备.*日本 SS 备/);

  // 移除一个转移节点并保存
  await click(saved.failoverItems[0].delBtn);
  assert.equal(saved.failoverItems.length, 1);
  assert.equal(saved.mark.hidden, false);
  await click(findButton(saved.root, '保存修改'));
  assert.equal(b.posts.at(-1).body.failover_remotes.length, 1);
  assert.equal(b.posts.at(-1).body.failover_remotes[0].name, '日本 SS 备');
});
await test('消息提醒页支持 Telegram/邮箱保存、留空保留密钥与测试发送', async () => {
  const b = await boot();
  await b.tab('notify');
  const root = b.document.querySelector('#content');
  assert.equal(b.document.querySelector('#n_tg_bot_token').placeholder, '已配置，留空保留');
  assert.equal(b.document.querySelector('#n_smtp_pass').placeholder, 'SMTP 密码或授权码');
  change(b.document.querySelector('#n_email_enabled'), 'true');
  input(b.document.querySelector('#n_smtp_pass'), 'fake-smtp-secret');
  await click(findButton(root, '保存提醒配置'));
  const saved = b.posts.find(p => p.key === 'notify').body;
  assert.equal(saved.email_enabled, true);
  assert.equal(saved.smtp_pass, 'fake-smtp-secret');
  assert.ok(!('tg_bot_token' in saved));
  assert.equal(b.document.querySelector('#n_smtp_pass').value, '');
  assert.equal(b.document.querySelector('#n_smtp_pass').placeholder, '已配置，留空保留');
  await click(findButton(root, '测试邮件'));
  assert.equal(b.posts.at(-1).key, 'notify/test');
  assert.equal(b.posts.at(-1).body.channel, 'email');
  assert.match(root.textContent, /测试提醒/);
});
await test('一步新增落地支持留空自动端口、URI导入、自动启远端、创建前检测与创建后展开', async () => {
  const b = await boot();
  await b.tab('landing');
  const create = b.get('state.landingCreate');
  assert.ok(create);
  assert.equal(create.inputs.remote_enabled.value, 'false');

  // 1. 通过 URI 一键解析填充主远端（SS），自动启用远端出口并同步填入空名称
  const ssURI = 'ss://' + Buffer.from('2022-blake3-aes-128-gcm:AAAAAAAAAAAAAAAAAAAAAA==').toString('base64url') + '@203.0.113.40:8388#SG-Primary';
  await click(create.uriImport.toggleBtn);
  assert.equal(create.uriImport.bar.hidden, false);
  input(create.uriImport.input, ssURI);
  await click(findButton(create.uriImport.bar, '解析填入'));
  assert.equal(create.inputs.name.value, 'SG-Primary');
  assert.equal(create.inputs.remote_enabled.value, 'true');
  assert.equal(create.inputs.ss_host.value, '203.0.113.40');
  assert.equal(create.inputs.ss_port.value, '8388');
  assert.equal(create.inputs.ss_password.value, 'AAAAAAAAAAAAAAAAAAAAAA==');

  // 2. 添加一个 SOCKS5 备用节点并通过 URI 导入，再选择 direct 兜底
  await click(findButton(create.root, '+ SOCKS5'));
  assert.equal(create.failoverItems.length, 1);
  const fb = create.failoverItems[0];
  await click(fb.uriImport.toggleBtn);
  input(fb.uriImport.input, 'socks5://u_bak:p_bak@203.0.113.41:1080#SG-Backup');
  await click(findButton(fb.uriImport.bar, '解析填入'));
  assert.equal(fb.inputs.name.value, 'SG-Backup');
  assert.equal(fb.inputs.socks_host.value, '203.0.113.41');
  assert.equal(fb.inputs.socks_port.value, '1080');
  assert.equal(fb.inputs.socks_user.value, 'u_bak');
  assert.equal(fb.inputs.socks_password.value, 'p_bak');
  change(create.inputs.failover_id, 'direct');

  // 3. 创建前一键检测主/备远端（不产生创建请求）
  await click(findButton(create.root, '检测主/备远端'));
  assert.equal(b.posts.at(-1).key, 'landings/probe');
  const probeBox = create.out.querySelector('.diagnostic');
  assert.ok(probeBox);
  assert.match(probeBox.textContent, /主节点.*SG-Primary.*备 1.*SG-Backup.*兜底.*本机直连/);
  assert.match(probeBox.textContent, /远端可用/);

  // 4. 端口和密码均留空，点击「创建落地」一步提交全部参数
  await click(findButton(create.root, '创建落地'));
  const postCreate = b.posts.at(-1);
  assert.equal(postCreate.key, 'landings');
  assert.equal(postCreate.body.name, 'SG-Primary');
  assert.equal('port' in postCreate.body, false, '留空端口不传 port 由后端自动分配');
  assert.equal('password' in postCreate.body, false, '留空密码不传 password 由后端自动生成');
  assert.equal(postCreate.body.remote_enabled, true);
  assert.equal(postCreate.body.remote_ss.host, '203.0.113.40');
  assert.equal(postCreate.body.failover_remotes.length, 1);
  assert.equal(postCreate.body.failover_remotes[0].type, 'socks');
  assert.equal(postCreate.body.failover_id, 'direct');

  // 5. 新建卡片自动展开且含故障转移条，新增表单自动清空复原
  const createdCard = b.get('state.landings.get("3")');
  assert.ok(createdCard);
  assert.equal(createdCard.root.open, true);
  assert.equal(createdCard.failoverBar.hidden, false);
  assert.match(createdCard.failoverBar.textContent, /SG-Primary.*SG-Backup.*本机直连/);
  assert.equal(create.inputs.name.value, '');
  assert.equal(create.inputs.remote_enabled.value, 'false');
  assert.equal(create.failoverItems.length, 0);
  assert.equal(create.mark.hidden, true);
});
await test('节点页与落地页健康检测均展示主节点和备用节点状态，备节点异常标警告并刷新状态条', async () => {
  const b = await boot();
  const mockHealth = {
    ok: true, target: 'landing-1', unit: 'sing-box', enabled: true, active: 'active',
    port: '23461', port_listening: 'yes', tcp_connect: 'yes', tcp_ms: 2,
    landing_remote: 'yes', landing_remote_ms: 31, landing_remote_addr: '203.0.113.20:8388',
    landing_remote_protocol: 'ss', landing_remote_reason: '远端 Shadowsocks 协议代理成功',
    summary: '主节点正常，但 1/2 个备用节点异常（备SOCKS：远端 SOCKS5 用户名或密码认证失败）',
    landing_nodes: [
      { role: 'primary', id: '1', name: '远端出口', tag: 'landing-out-1', protocol: 'ss', addr: '203.0.113.20:8388', status: 'yes', ms: 31, active: true, reason: '远端 Shadowsocks 协议代理成功' },
      { role: 'backup', id: '1-fb-1', name: '备SOCKS', tag: 'landing-out-1-fb-1', protocol: 'socks', addr: '203.0.113.21:1080', status: 'no', ms: 12, active: false, reason: '远端 SOCKS5 用户名或密码认证失败' },
      { role: 'fallback', id: 'direct', name: '本机直连', tag: 'direct', protocol: 'direct', status: 'yes', ms: 0, active: false, reason: '本机直连兜底' },
    ],
    failover_state: {
      landing_id: '1', active_tag: 'landing-out-1', active_id: '1', active_name: '远端出口',
      failed_over: false, all_down: false, last_check: 1796000000,
      nodes: [
        { id: '1', name: '远端出口', tag: 'landing-out-1', healthy: true, checked: true, delay_ms: 31 },
        { id: '1-fb-1', name: '备SOCKS', tag: 'landing-out-1-fb-1', healthy: false, checked: true, delay_ms: 0, last_error: '认证失败' },
        { id: 'direct', name: '本机直连', tag: 'direct', healthy: true, checked: true, delay_ms: 0 },
      ],
    },
  };
  b.ctx.intercept = key => key === 'health' ? { status: 200, body: mockHealth } : null;

  // 1. 节点信息页：基础节点和落地节点均有健康检测按钮，落地检测完整显示主/备状态
  await b.tab('node');
  const nodeLanding = b.document.querySelector('[data-fold="node.landing.1"]');
  await click(findButton(nodeLanding, '健康检测'));
  const nodeDiag = nodeLanding.querySelector('.diagnostic');
  assert.ok(nodeDiag);
  assert.match(nodeDiag.textContent, /需要关注.*主节点.*远端出口.*31 ms.*备 1.*备SOCKS.*异常.*用户名或密码认证失败.*兜底.*本机直连/);
  assert.equal(nodeDiag.querySelectorAll('.probe-row').length, 3);

  // 2. 落地服务页：健康检测同时刷新故障转移条并展示异常详情
  await b.tab('landing');
  const card = b.get('state.landings.get("1")');
  await click(findButton(card.root, '健康检测'));
  assert.equal(card.failoverBar.hidden, false);
  assert.match(card.failoverBar.textContent, /远端出口\(31ms\).*备SOCKS\(故障\).*异常详情：备SOCKS（认证失败）/);
});
await test('parseRemoteURI 覆盖 SIP002/Legacy SS 与 IPv6 SOCKS5 并在非法格式时报错', async () => {
  const b = await boot();
  const legacySS = 'ss://' + Buffer.from('2022-blake3-aes-128-gcm:AAAAAAAAAAAAAAAAAAAAAA==@203.0.113.50:8388').toString('base64') + '#Legacy';
  const r1 = b.ctx.parseRemoteURI(legacySS);
  assert.deepEqual({ ...r1 }, { type: 'ss', host: '203.0.113.50', port: 8388, method: '2022-blake3-aes-128-gcm', password: 'AAAAAAAAAAAAAAAAAAAAAA==', name: 'Legacy' });
  const r2 = b.ctx.parseRemoteURI('socks5://u%3A1:p%232@[2001:db8::1]:1080#V6');
  assert.deepEqual({ ...r2 }, { type: 'socks', host: '2001:db8::1', port: 1080, user: 'u:1', password: 'p#2', name: 'V6' });
  assert.throws(() => b.ctx.parseRemoteURI('vmess://invalid'), /仅支持 ss:\/\/ 或 socks5:\/\//);
});
console.log(`\nPASS=${passed} FAIL=0`);
