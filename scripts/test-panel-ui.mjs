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
assert.match(html, /<title>ANS-GO 管理面板<\/title>/, '必须保留默认标题供服务端替换');
const syntax = spawnSync(process.execPath, ['--check', '-'], { input: script, encoding: 'utf8' });
assert.equal(syntax.status, 0, syntax.stderr);
console.log('ok - 内联脚本 node --check；无外部依赖和 HTML 注入入口');

class DOMEvent {
  constructor(type, options = {}) { this.type = type; Object.assign(this, options); }
  preventDefault() { this.defaultPrevented = true; }
  stopPropagation() { this.propagationStopped = true; }
}
class Node {
  constructor(tag = '', doc = null, text = null) {
    this.tagName = tag.toUpperCase(); this.ownerDocument = doc; this.childNodes = []; this.parentNode = null;
    this.attributes = new Map(); this.dataset = {}; this.style = {}; this.listeners = new Map(); this._text = text;
    this.value = ''; this.hidden = false; this.disabled = false; this.open = false; this.type = ''; this.checked = false;
    this.scrollTop = 0; this.scrollHeight = 0; this.clientHeight = 0;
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
  dispatchEvent(e) { e.target ??= this; for (const fn of this.listeners.get(e.type) || []) fn(e); if (e.bubbles && !e.propagationStopped) this.parentNode?.dispatchEvent(e); return !e.defaultPrevented; }
  click() { if (!this.disabled) this.dispatchEvent(new DOMEvent('click')); }
  focus() { this.ownerDocument.activeElement = this; this.dispatchEvent(new DOMEvent('focus')); }
  scrollIntoView() {}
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
  const listeners = new Map();
  const doc = {
    createElement: tag => new Node(tag, doc),
    createTextNode: t => new Node('', doc, String(t)),
    createElementNS: (ns, tag) => { const n = new Node(tag, doc); n.namespaceURI = ns; return n; },
    addEventListener(type, fn) { if (!listeners.has(type)) listeners.set(type, []); listeners.get(type).push(fn); },
    dispatchEvent(e) { for (const fn of listeners.get(e.type) || []) fn(e); },
    title: '',
    visibilityState: 'visible',
    activeElement: null,
  };
  doc.documentElement = doc.createElement('html'); doc.body = doc.createElement('body'); doc.documentElement.append(doc.body);
  doc.querySelector = s => doc.documentElement.querySelector(s); doc.querySelectorAll = s => doc.documentElement.querySelectorAll(s); doc.getElementById = id => doc.querySelector('#' + id);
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
const settle = async () => { for (let i = 0; i < 10; i++) await new Promise(resolve => setImmediate(resolve)); };
async function boot(options = {}) {
  const fixture = createFixture(options), posts = [], requests = [], document = documentStub(), storage = new Map(), timeouts = new Map(), qr = [], copies = [], events = new Map(); let timerId = 0;
  const lightMedia = { matches: Boolean(options.systemLight), listeners: [], addEventListener(t, fn) { if (t === 'change') this.listeners.push(fn); } };
  const otherMedia = { matches: false, addEventListener() {} };
  const context = {
    document, console, Event: DOMEvent, URL, Uint8Array, TextDecoder, AbortController, crypto: webcrypto, btoa, atob, confirm: () => true,
    navigator: { clipboard: { writeText: async v => { if (context.clipboardFail) throw new Error('denied'); copies.push(v); } } },
    location: { href: 'http://localhost/fixture01/' },
    localStorage: { getItem: k => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, String(v)) },
    setTimeout: (fn, ms) => { timeouts.set(++timerId, { fn, ms }); return timerId; }, clearTimeout: id => timeouts.delete(id), setInterval: () => 0, clearInterval() {},
    QRCode: class { constructor(_, o) { qr.push(o.text); } },
    fetch: async (url, opts = {}) => {
      const key = String(url).replace(/^api\//, ''), method = opts.method || 'GET', body = opts.body ? JSON.parse(opts.body) : {};
      requests.push({ key, method, signal: opts.signal }); if (method === 'POST') posts.push({ key, body });
      const r = await (context.intercept?.(key, method, body, opts) ?? fixture.request(key, method, body));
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
  return { ctx: context, fixture, posts, requests, document, storage, timeouts, qr, copies, events, setSystemLight, get: expr => vm.runInContext(expr, context), tab: async (t, opts = {}) => { await context.showTab(t, { force: true, ...opts }); await settle(); } };
}
function input(n, value) { n.value = String(value); n.dispatchEvent(new DOMEvent('input', { bubbles: true })); }
function change(n, value) { n.value = String(value); n.dispatchEvent(new DOMEvent('change', { bubbles: true })); }
function findButton(root, text) { const b = root.querySelectorAll('button').find(b => b.textContent.trim() === text); assert.ok(b, '按钮存在：' + text); return b; }
async function click(b) { b.click(); await settle(); }
let passed = 1;
async function test(name, fn) { try { await fn(); passed++; console.log('ok - ' + name); } catch (error) { console.error('FAIL - ' + name); throw error; } }

// ==================== 1. 三页整合架构与导航 ====================

await test('侧边栏精简为 3 个核心标签页，兼容旧路由别名且点击当前页不重建 DOM', async () => {
  const b = await boot();
  const navButtons = b.document.querySelector('#nav').querySelectorAll('button');
  assert.deepEqual(navButtons.map(n => n.dataset.tab), ['nodes', 'panel', 'system']);
  assert.deepEqual(navButtons.map(n => n.textContent.trim()), ['节点与服务', '面板与证书', '系统维护']);
  assert.equal(b.get('state.tab'), 'nodes');

  // 节点与服务页绝不调用沉重的 /api/system/info
  assert.ok(!b.requests.some(r => r.key === 'system/info'), '节点与服务页不应请求 system/info');

  // 点击当前已激活标签跳过 DOM 重建与重复请求
  const beforeCard = b.get('state.services.get("anytls").root');
  const reqCount = b.requests.length;
  await click(navButtons[0]);
  assert.equal(b.get('state.services.get("anytls").root'), beforeCard);
  assert.equal(b.requests.length, reqCount);

  // 旧路由别名自动映射至 3 页
  await b.tab('cert');
  assert.equal(b.get('state.tab'), 'panel');
  assert.ok(!b.requests.some(r => r.key === 'system/info'), '面板与证书页不应请求 system/info');
  await b.tab('transfer');
  assert.equal(b.get('state.tab'), 'system');
  await b.tab('landing');
  assert.equal(b.get('state.tab'), 'nodes');
});

await test('登录前找回密码默认折叠，两种命令各自可复制且不暴露部署形态', async () => {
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
  const unauthResp = b.fixture.request('auth', 'GET').body;
  assert.ok(!('deploy_mode' in unauthResp));
});

await test('面板与证书页按 Docker/裸金属渲染 SSH 恢复命令，且为面板端口唯一修改入口', async () => {
  for (const docker of [false, true]) {
    const b = await boot({ docker }); await b.tab('panel');
    const root = b.document.querySelector('#panelLifecycle'), command = (docker ? 'docker exec ansgo ' : '') + 'ansgo-admin restart panel';
    assert.ok(!b.requests.some(r => r.key === 'system/info'), '无需 system/info 即可准确获取部署形态');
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

await test('证书配置加载失败时不显示错误的裸金属兜底命令', async () => {
  const b = await boot({ docker: true });
  b.ctx.intercept = key => key === 'cert/config' ? { status: 500, body: { error: '部署信息暂不可用' } } : null;
  await b.tab('panel');
  assert.equal(b.document.querySelector('#panelLifecycle'), null);
  assert.match(b.document.querySelector('#content').textContent, /部署信息暂不可用/);
});

// ==================== 2. 节点与服务一体化同卡操作 ====================

await test('代理与落地同卡展示连接地址、完整 URI、复制/二维码、已停用状态及日志直达', async () => {
  const b = await boot();
  await b.tab('nodes');
  const naive = b.get('state.services.get("naive")');
  const anytls = b.get('state.services.get("anytls")');
  const socks = b.get('state.services.get("socks")');
  const landing = b.get('state.landings.get("1")');

  // 停用默认服务显示“已停用”而非“未安装”
  assert.match(socks.summary.textContent, /已停用/);
  assert.ok(!socks.summary.textContent.includes('未安装'));

  // Naive 固定域名，AnyTLS 与落地优先 IP
  assert.match(naive.root.textContent, /your-domain\.com/);
  assert.ok(!naive.root.textContent.includes('203.0.113.7'));
  assert.match(anytls.root.textContent, /203\.0\.113\.7/);
  assert.match(landing.root.textContent, /203\.0\.113\.7/);

  // 同卡直接复制 URI 与弹出二维码
  await click(findButton(naive.root, '复制 URI'));
  await click(findButton(naive.root, '二维码'));
  assert.equal(b.copies.at(-1), b.fixture.data.node.naive.uri);
  assert.equal(b.qr.at(-1), b.fixture.data.node.naive.uri);

  // 落地卡同卡复制入站 URI
  await click(findButton(landing.root, '复制 URI'));
  assert.equal(b.copies.at(-1), b.fixture.data.landings.landings[0].uri);

  // 点击服务卡「查看日志」直达系统维护日志区并自动选中对应进程并刷新
  b.ctx.closeOverlay();
  await click(findButton(anytls.root, '查看日志'));
  assert.equal(b.get('state.tab'), 'system');
  assert.equal(b.document.querySelector('[data-fold="logs"]').open, true);
  assert.equal(b.document.querySelector('#logTargetSelect').value, 'ss');
  assert.match(b.document.querySelector('[data-fold="logs"]').textContent, /AnyTLS inbound ready/);
});

await test('默认代理服务统一走单事务 services/update，支持无变更拦截与一键保存并启用', async () => {
  const b = await boot();
  await b.tab('nodes');

  // 1. 无修改点保存不发请求
  let e = b.get('state.services.get("anytls")');
  await click(findButton(e.root, '保存修改'));
  assert.equal(b.posts.length, 0);
  assert.match(b.document.querySelector('#toast').textContent, /没有需要保存的修改/);

  // 2. 仅改密码只提交变更字段（单次 services/update，不发 port/key）
  input(e.inputs.pass, 'edited-password');
  await click(findButton(e.root, '保存修改'));
  assert.equal(b.posts.length, 1);
  assert.equal(b.posts[0].key, 'services/update');
  assert.deepEqual(b.posts[0].body, { id: 'anytls', pass: 'edited-password' });

  // 3. 停用服务同时改端口+密码+启用 → 单次 services/update 原子提交
  e = b.get('state.services.get("socks")');
  input(e.inputs.port, 24500);
  input(e.inputs.pass, 'before-install');
  await click(findButton(e.root, '保存并启用'));
  assert.equal(b.posts.length, 2);
  assert.equal(b.posts[1].key, 'services/update');
  assert.deepEqual(b.posts[1].body, { id: 'socks', port: 24500, pass: 'before-install', enabled: true });
  assert.match(b.get('state.services.get("socks").root').textContent, /socks5:\/\//);
});

await test('SS256 随机密钥为 32 字节；非法凭证在提交前拦截', async () => {
  const b = await boot(); await b.tab('nodes'); const e = b.get('state.services.get("ss")');
  input(e.inputs.method, '2022-blake3-aes-256-gcm');
  const random = e.inputs.key.parentNode.querySelector('button'); await click(random);
  assert.equal(Buffer.from(e.inputs.key.value, 'base64').length, 32);
  const naive = b.get('state.services.get("naive")'); input(naive.inputs.port, 25000); input(naive.inputs.pass, 'invalid password');
  await click(findButton(naive.root, '保存修改')); assert.equal(b.posts.length, 0); assert.match(b.document.querySelector('#toast').textContent, /不能包含/);
});

await test('服务保存按钮 loading 去重，失败保留草稿并给出 hint', async () => {
  const b = await boot(); await b.tab('nodes'); const e = b.get('state.services.get("anytls")'), btn = findButton(e.root, '保存修改'); input(e.inputs.pass, 'draft'); let finish;
  b.ctx.intercept = (key, method) => key === 'services/update' && method === 'POST' ? new Promise(resolve => finish = resolve) : null;
  btn.click(); btn.click(); await settle(); assert.equal(btn.disabled, true); assert.equal(btn.getAttribute('aria-busy'), 'true'); assert.equal(b.posts.filter(p => p.key === 'services/update').length, 1);
  finish({ status: 500, body: { ok: false, error: 'failed', hint: 'restore configuration' } }); await settle(); assert.equal(btn.disabled, false); assert.equal(e.inputs.pass.value, 'draft'); assert.equal(e.mark.hidden, false); assert.match(b.document.querySelector('#toast').textContent, /restore configuration/);
});

await test('扩展服务多端口新增、仅改名称不重启、重置凭证保留草稿及删除', async () => {
  const b = await boot();
  await b.tab('nodes');
  const anytlsCard = b.get('state.services.get("anytls")');
  await click(findButton(anytlsCard.root, '+ 加端口'));
  const create = b.get('state.serviceCreate');
  assert.equal(create.root.open, true);
  assert.equal(create.inputs.type.value, 'anytls');

  input(create.inputs.name, 'AnyTLS 专线');
  input(create.inputs.port, 24800);
  await click(findButton(create.root, '创建服务'));
  assert.equal(b.posts.at(-1).key, 'services');
  assert.equal(b.posts.at(-1).body.type, 'anytls');
  assert.equal(b.posts.at(-1).body.port, 24800);

  // 仅修改名称只提交 { id, name }，不发 pass 且不重启进程
  let extra = b.get('state.services.get("1")');
  assert.ok(extra && extra.root.open);
  input(extra.inputs.name, 'AnyTLS 港线');
  await click(findButton(extra.root, '保存修改'));
  assert.deepEqual(b.posts.at(-1), { key: 'services/update', body: { id: '1', name: 'AnyTLS 港线' } });
  assert.match(b.document.querySelector('#toast').textContent, /未重启运行进程/);

  // 重置凭证仅更新密码与 URI，保留同卡未保存的端口和名称草稿（回归 P2 #1）
  extra = b.get('state.services.get("1")');
  input(extra.inputs.name, '未保存草稿名');
  input(extra.inputs.port, 24899);
  await click(findButton(extra.root, '重置凭证'));
  assert.equal(b.posts.at(-1).key, 'services/regen');
  assert.equal(extra.inputs.name.value, '未保存草稿名');
  assert.equal(extra.inputs.port.value, '24899');
  assert.equal(extra.inputs.pass.value, 'regen-pass-1');
  assert.equal(extra.mark.hidden, false);
  assert.match(extra.root.textContent, /regen-pass-1/);

  await click(findButton(extra.root, '删除'));
  assert.equal(b.posts.at(-1).key, 'services/delete');
  assert.equal(b.get('state.services.has("1")'), false);
});

// ==================== 3. 落地服务、兜底懒加载、并发与试测防陈旧 ====================

await test('落地 SS↔SOCKS 切换保留双份值，显式关闭远端仅提交变更字段', async () => {
  const b = await boot(); await b.tab('nodes'); const e = b.get('state.landings.get("1")');
  input(e.inputs.ss_host, 'your-domain.com'); input(e.inputs.ss_password, 'SS-draft');
  await click(e.segment.children[1]); input(e.inputs.socks_host, 'socks.your-domain.com'); input(e.inputs.socks_password, 'SOCKS-draft');
  await click(e.segment.children[0]); assert.equal(e.inputs.ss_password.value, 'SS-draft'); await click(e.segment.children[1]); change(e.inputs.remote_enabled, 'false');
  assert.equal(e.mark.hidden, false); assert.equal(e.ss.hidden, true); assert.equal(e.socks.hidden, false);
  await click(findButton(e.root, '保存修改'));
  const payload = b.posts.find(p => p.key === 'landings/update').body;
  assert.deepEqual(payload.remote_ss, { host: 'your-domain.com', port: 8388, method: '2022-blake3-aes-128-gcm', password: 'SS-draft' });
  assert.deepEqual(payload.remote_socks, { host: 'socks.your-domain.com', port: 1080, user: 'fake-user', password: 'SOCKS-draft' });
  assert.equal(payload.remote_type, 'socks'); assert.equal(payload.remote_enabled, false);
  assert.ok(!('password' in payload), '未改动入站密码不应下发 password 字段');
  const saved = b.get('state.landings.get("1")'); assert.equal(saved.mark.hidden, true); assert.match(saved.summary.textContent, /direct 直连/);
});

await test('创建/保存/重置/删除只操作对应落地卡，保留其他卡片草稿与 DOM', async () => {
  const b = await boot(); await b.tab('nodes'); const other = b.get('state.landings.get("2")'); input(other.inputs.name, '尚未保存的名称'); input(other.inputs.ss_password, 'unsaved-SS');
  let first = b.get('state.landings.get("1")');
  input(first.inputs.name, '远端出口-改');
  await click(findButton(first.root, '保存修改'));
  assert.deepEqual(b.posts.at(-1), { key: 'landings/update', body: { id: '1', name: '远端出口-改' } });
  first = b.get('state.landings.get("1")');
  input(first.inputs.name, '本卡片也有草稿'); await click(findButton(first.root, '重置凭证'));
  assert.equal(first.inputs.name.value, '本卡片也有草稿'); assert.equal(first.inputs.password.value, 'fake-regenerated-password');
  assert.match(first.root.textContent, /fake-regenerated-password/);
  const create = b.document.querySelector('[data-fold="landing.create"]'), fields = create.querySelectorAll('input'); input(fields[0], '新线路'); input(fields[1], 23463); await click(findButton(create, '创建落地'));
  await click(findButton(first.root, '删除'));
  assert.equal(other, b.get('state.landings.get("2")')); assert.equal(other.inputs.name.value, '尚未保存的名称'); assert.equal(other.inputs.ss_password.value, 'unsaved-SS'); assert.equal(other.mark.hidden, false); assert.equal(other.root.isConnected, true);
});

await test('落地兜底选择器默认收起时懒加载（0 个 option），展开或聚焦时构建', async () => {
  const b = await boot();
  await b.tab('nodes');
  const first = b.get('state.landings.get("1")');
  assert.equal(first.root.open, false);
  assert.equal(first.failoverSelect.children.length, 0, '收起卡片不应提前构建兜底 option');
  first.failoverSelect.focus();
  assert.ok(first.failoverSelect.children.length >= 2, '聚焦后按需构建兜底 option');
});

await test('落地卡保存忙碌期间跳过 refreshFailoverSelects 重绘，完成后再补刷（P2 #3）', async () => {
  const b = await boot();
  b.fixture.data.landings.landings[1].remote_enabled = true;
  await b.tab('nodes');
  const first = b.get('state.landings.get("1")');
  const second = b.get('state.landings.get("2")');
  first.root.open = true;
  b.ctx.ensureFailoverSelectOptions(first);
  change(first.failoverSelect, 'direct');
  await click(findButton(first.root, '添加兜底'));

  let releaseFirst;
  b.ctx.intercept = (key, method, body) => {
    if (key === 'landings/update' && body.id === '1') return new Promise(r => { releaseFirst = r; });
    return null;
  };
  const save1Btn = findButton(first.root, '保存修改');
  save1Btn.click();
  await settle();
  assert.equal(first.form.busy, true);
  // 此时卡 1 内部所有兜底按钮都被禁用
  const rowButtonsBefore = first.failoverList.querySelectorAll('button');
  assert.ok(rowButtonsBefore.every(btn => btn.disabled));

  // 同时保存卡 2 触发全局 refreshFailoverSelects
  input(second.inputs.name, '备用线路-更新');
  await click(findButton(second.root, '保存修改'));
  // 卡 1 处于忙碌中，其兜底按钮绝不能被重绘成可点击状态
  assert.equal(first.pendingFailoverRefresh, true);
  assert.ok(first.failoverList.querySelectorAll('button').every(btn => btn.disabled));

  // 释放卡 1 保存响应
  releaseFirst(b.fixture.request('landings/update', 'POST', { id: '1', failover_ids: ['direct'] }));
  await settle();
  assert.equal(b.get('state.landings.get("1").form.busy'), false);
});

await test('落地试测结果绑定草稿版本：编辑输入清空旧结果且丢弃迟到响应（P2 #4）', async () => {
  const b = await boot();
  await b.tab('nodes');
  const first = b.get('state.landings.get("1")');
  let resolveProbe;
  b.ctx.intercept = key => key === 'landings/probe' ? new Promise(r => { resolveProbe = r; }) : null;
  findButton(first.root, '试测主/备远端').click();
  await settle();
  // 在响应到达前修改了远端地址
  input(first.inputs.ss_host, '203.0.113.99');
  resolveProbe({ status: 200, body: { ok: true, remote_enabled: true, all_ok: true, nodes: [{ role: 'primary', name: '旧结果', protocol: 'ss', status: 'yes', ms: 10 }], summary: '旧草稿试测结果' } });
  await settle();
  assert.equal(first.out.textContent, '', '迟到的旧草稿试测结果必须被丢弃');

  // 新草稿试测完成后再编辑，应立即清空旧诊断结果
  b.ctx.intercept = null;
  await click(findButton(first.root, '试测主/备远端'));
  assert.match(first.out.textContent, /远端可用/);
  input(first.inputs.ss_host, '203.0.113.100');
  assert.equal(first.out.textContent, '', '编辑远端字段后应立即清空旧试测结果');
});

await test('落地草稿与未解析 URI 均触发离页确认与 beforeunload', async () => {
  const b = await boot(); await b.tab('nodes');
  const first = b.get('state.landings.get("1")');
  await click(first.uriImport.toggleBtn);
  input(first.uriImport.input, 'socks5://u:p@203.0.113.55:1080');
  b.ctx.confirm = () => false;
  await b.ctx.showTab('panel'); assert.equal(b.get('state.tab'), 'nodes');
  const event = new DOMEvent('beforeunload'); b.events.get('beforeunload')(event); assert.equal(event.defaultPrevented, true);
});

await test('落地故障转移配置、有序调整保持键盘焦点、状态条显示与切回主节点', async () => {
  const b = await boot();
  b.fixture.data.landings.landings[1].remote_enabled = true;
  b.fixture.data.landings.landings[0].failover_ids = ['2'];
  b.fixture.data.landings.landings[0].failover_state = {
    landing_id: '1', active_tag: 'landing-out-2', active_id: '2', active_name: '备用线路',
    failed_over: true, all_down: false, last_check: 1795860000,
    nodes: [
      { id: '1', name: '远端出口', tag: 'landing-out-1', healthy: false, checked: true, delay_ms: 0 },
      { id: '2', name: '备用线路', tag: 'landing-out-2', healthy: true, checked: true, delay_ms: 42 },
    ],
  };
  await b.tab('nodes');
  const first = b.get('state.landings.get("1")');
  assert.deepEqual([...first.failoverIDs], ['2']);
  assert.match(first.summary.textContent, /已转移 → 备用线路/);
  assert.equal(first.failoverBar.hidden, false);
  assert.match(first.failoverBar.textContent, /当前出口：备用线路 · 42 ms/);
  await click(findButton(first.failoverBar, '切回主节点'));
  assert.deepEqual(b.posts.at(-1), { key: 'landings/failover-switch', body: { id: '1', target: 'landing-out-1' } });
  assert.match(first.summary.textContent, /SS 远端 · 主备/);

  first.failoverSelect.focus();
  change(first.failoverSelect, 'direct');
  await click(findButton(first.root, '添加兜底'));
  assert.deepEqual([...first.failoverIDs], ['2', 'direct']);

  // 上移第 2 项后焦点保持在移动后的行操作按钮上（P2 #8）
  const rows = first.failoverList.querySelectorAll('.failover-item');
  await click(findButton(rows[1], '↑'));
  assert.deepEqual([...first.failoverIDs], ['direct', '2']);
  assert.ok(b.document.activeElement?.isConnected, '重排后焦点不得丢失');

  await click(findButton(first.failoverList.querySelectorAll('.failover-item')[0], '↓'));
  assert.deepEqual([...first.failoverIDs], ['2', 'direct']);
  await click(findButton(first.root, '保存修改'));
  assert.deepEqual(b.posts.at(-1).body.failover_ids, ['2', 'direct']);
  assert.ok(!('failover_remotes' in b.posts.at(-1).body));

  const saved = b.get('state.landings.get("1")');
  await click(findButton(saved.failoverList.querySelectorAll('.failover-item')[0], '移除'));
  assert.deepEqual([...saved.failoverIDs], ['direct']);
  assert.ok(b.document.activeElement?.isConnected, '移除后焦点应落至邻近按钮');
  await click(findButton(saved.root, '保存修改'));
  assert.deepEqual(b.posts.at(-1).body.failover_ids, ['direct']);
});

await test('一步新增落地支持留空自动端口、URI导入、自动启远端、创建前检测与创建后展开', async () => {
  const b = await boot();
  await b.tab('nodes');
  const create = b.get('state.landingCreate');
  assert.ok(create);
  assert.equal(create.inputs.remote_enabled.value, 'false');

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

  create.failoverSelect.focus();
  change(create.failoverSelect, '1');
  await click(findButton(create.root, '添加兜底'));
  change(create.failoverSelect, 'direct');
  await click(findButton(create.root, '添加兜底'));
  assert.deepEqual([...create.failoverIDs], ['1', 'direct']);

  await click(findButton(create.root, '检测主/备远端'));
  assert.equal(b.posts.at(-1).key, 'landings/probe');
  const probeBox = create.out.querySelector('.diagnostic');
  assert.ok(probeBox);
  assert.match(probeBox.textContent, /主节点.*SG-Primary.*备 1.*远端出口.*兜底.*本机直连/);
  assert.match(probeBox.textContent, /远端可用/);

  await click(findButton(create.root, '创建落地'));
  const postCreate = b.posts.at(-1);
  assert.equal(postCreate.key, 'landings');
  assert.equal(postCreate.body.name, 'SG-Primary');
  assert.equal('port' in postCreate.body, false);
  assert.equal('password' in postCreate.body, false);
  assert.equal(postCreate.body.remote_enabled, true);
  assert.deepEqual(postCreate.body.failover_ids, ['1', 'direct']);

  const createdCard = b.get('state.landings.get("3")');
  assert.ok(createdCard && createdCard.root.open);
  assert.equal(createdCard.failoverBar.hidden, false);
  assert.equal(create.inputs.name.value, '');
  assert.equal(create.failoverIDs.length, 0);
  assert.equal(create.mark.hidden, true);
});

await test('parseRemoteURI 覆盖 SIP002/Legacy SS、非 ASCII UTF-8 密码及 IPv6 SOCKS5（P2 #6）', async () => {
  const b = await boot();
  const legacySS = 'ss://' + Buffer.from('2022-blake3-aes-128-gcm:AAAAAAAAAAAAAAAAAAAAAA==@203.0.113.50:8388').toString('base64') + '#Legacy';
  const r1 = b.ctx.parseRemoteURI(legacySS);
  assert.deepEqual({ ...r1 }, { type: 'ss', host: '203.0.113.50', port: 8388, method: '2022-blake3-aes-128-gcm', password: 'AAAAAAAAAAAAAAAAAAAAAA==', name: 'Legacy' });
  const utf8SS = 'ss://' + Buffer.from('aes-256-gcm:中文密码!@#').toString('base64url') + '@203.0.113.50:8388#UTF8';
  const rUtf8 = b.ctx.parseRemoteURI(utf8SS);
  assert.equal(rUtf8.password, '中文密码!@#');
  const r2 = b.ctx.parseRemoteURI('socks5://u%3A1:p%232@[2001:db8::1]:1080#V6');
  assert.deepEqual({ ...r2 }, { type: 'socks', host: '2001:db8::1', port: 1080, user: 'u:1', password: 'p#2', name: 'V6' });
  assert.throws(() => b.ctx.parseRemoteURI('vmess://invalid'), /仅支持 ss:\/\/ 或 socks5:\/\//);
});

await test('删除最后落地再创建时正确切换空态，不积累旧提示', async () => {
  const b = await boot(); await b.tab('nodes');
  await click(findButton(b.get('state.landings.get("1").root'), '删除')); await click(findButton(b.get('state.landings.get("2").root'), '删除'));
  const empty = b.document.querySelector('#landingList').nextElementSibling; assert.equal(empty.hidden, false);
  const form = b.document.querySelector('[data-fold="landing.create"]'), inputs = form.querySelectorAll('input'); input(inputs[0], 'new'); input(inputs[1], 24500);
  await click(findButton(form, '创建落地')); assert.equal(empty.hidden, true); assert.equal(b.document.querySelector('#landingList').parentNode.querySelectorAll('.empty').length, 1);
});

await test('健康检测显示摘要、展开详情、主/备节点状态与异常详情并刷新故障转移条', async () => {
  const b = await boot({ docker: true });
  await b.tab('nodes');
  const ssRoot = b.get('state.services.get("ss").root');
  await click(findButton(ssRoot, '健康检测'));
  const ssBox = ssRoot.querySelector('.diagnostic');
  assert.ok(ssBox?.isConnected);
  assert.match(ssBox.textContent, /假数据：入口与 TCP 握手正常/);
  const details = ssBox.querySelector('details');
  assert.equal(details.open, false);
  details.open = true;
  assert.match(details.textContent, /端口监听.*TCP 握手.*Docker 共享宿主时间/);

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
  const card = b.get('state.landings.get("1")');
  await click(findButton(card.root, '健康检测'));
  const diag = card.root.querySelector('.diagnostic');
  assert.match(diag.textContent, /需要关注.*主节点.*远端出口.*31 ms.*备 1.*备SOCKS.*异常.*用户名或密码认证失败.*兜底.*本机直连/);
  assert.equal(diag.querySelectorAll('.probe-row').length, 3);
  assert.equal(card.failoverBar.hidden, false);
  assert.match(card.failoverBar.textContent, /远端出口\(31ms\).*备SOCKS\(故障\).*异常详情：备SOCKS（认证失败）/);
});

// ==================== 4. 面板与证书页 ====================

await test('面板设置只发变更字段、校验 URL 路径与范围、改账号触发重新登录且 IP 迟到不覆盖手工输入（P1 #2/#11, P2 #2）', async () => {
  const b = await boot();
  b.fixture.data.settings.server_ip = '';
  b.fixture.data.settings.caddy_enable = 'false';
  await b.tab('panel');

  // 非法 URL 路径在提交前拦截
  input(b.document.querySelector('#s_url_path'), '/bad?x=1');
  await click(findButton(b.document.querySelector('#content'), '保存设置'));
  assert.equal(b.posts.length, 0);
  assert.match(b.document.querySelector('#toast').textContent, /URL 路径/);
  input(b.document.querySelector('#s_url_path'), '/fixture01/');

  // 非法端口拦截
  input(b.document.querySelector('#s_panel_port'), 70000);
  await click(findButton(b.document.querySelector('#content'), '保存设置'));
  assert.equal(b.posts.length, 0);
  assert.match(b.document.querySelector('#toast').textContent, /1–65535/);
  input(b.document.querySelector('#s_panel_port'), 23456);

  // 公网 IP 自动检测迟到响应不覆盖手工输入（P2 #2）
  let resolveIP;
  b.ctx.intercept = key => key === 'detect-public-ip' ? new Promise(r => { resolveIP = r; }) : null;
  findButton(b.document.querySelector('#sec-network'), '自动检测').click();
  await settle();
  input(b.document.querySelector('#s_server_ip'), '203.0.113.88');
  resolveIP({ status: 200, body: { ok: true, ip: '203.0.113.7' } });
  await settle();
  assert.equal(b.document.querySelector('#s_server_ip').value, '203.0.113.88', '迟到检测结果不得覆盖手工输入');
  assert.match(b.document.querySelector('#toast').textContent, /已保留你手工输入/);
  b.ctx.intercept = null;

  // 只发变更字段
  input(b.document.querySelector('#s_panel_title'), 'New-title');
  await click(findButton(b.document.querySelector('#content'), '保存设置'));
  assert.deepEqual(b.posts.at(-1).body, { panel_title: 'New-title', server_ip: '203.0.113.88' });

  // 修改管理员账号返回 relogin 后自动跳回登录页
  input(b.document.querySelector('#s_admin_user'), 'ops_admin');
  await click(findButton(b.document.querySelector('#content'), '保存设置'));
  assert.equal(b.document.querySelector('#topuser').textContent, 'ops_admin');
  assert.equal(b.document.querySelector('#login').hidden, false);
});

await test('manual 填凭证后直接签发切换，失败日志可见且按钮恢复', async () => {
  const b = await boot({ certMode: 'manual', dynu: 'none' }); await b.tab('panel');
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
    const b = await boot({ docker, certMode: mode }); await b.tab('panel'); const sync = b.document.querySelector('#docker_sync_wrap'), entry = b.get('state.cert');
    if (docker) assert.equal(sync.hidden, mode !== 'manual'); else assert.equal(sync, null);
    change(entry.mode.input, mode === 'manual' ? 'acme' : 'manual');
    assert.equal(entry.acmeOps.hidden, true); assert.equal(entry.manualOps.hidden, true); assert.equal(entry.pending.hidden, false);
    if (docker) assert.equal(sync.hidden, mode === 'manual');
    await click(findButton(entry.form.root, '保存来源设置'));
    const payload = b.posts.find(p => p.key === 'cert/config').body; assert.equal(payload.mode, mode === 'manual' ? 'acme' : 'manual');
    assert.ok(!('dynu_client_id' in payload)); assert.equal(entry.pending.hidden, true);
  }
});

await test('证书 API Key/邮箱提交与未配置提示；同步脚本 Bash 语法/引号安全', async () => {
  const b = await boot({ docker: true, certMode: 'manual', dynu: 'none' }); await b.tab('panel');
  assert.match(b.document.querySelector('#content').textContent, /未配置 Dynu API Key/);
  const path = "/etc/your-domain.com/a'quoted\nANSGO_SYNC_EOF\n$(touch /tmp/should-not-exist)";
  const script1 = b.ctx.dockerManualSyncScript(path, '/etc/key.pem'), script2 = b.ctx.dockerManualCronInstallScript(path, '/etc/key.pem');
  for (const text of [script1, script2]) { assert.ok(text.startsWith('#!/usr/bin/env bash\n')); const r = spawnSync('/bin/bash', ['-n'], { input: text, encoding: 'utf8' }); assert.equal(r.status, 0, r.stderr); }
  assert.match(script2, /root \/bin\/bash \/usr\/local\/bin\/ansgo-docker-sync-manual-cert/);
  const e = b.get('state.cert'); change(e.mode.input, 'acme'); input(b.document.querySelector('#dynu_api_key'), 'fake-api-key'); input(b.document.querySelector('#acme_email'), 'admin@your-domain.com');
  await click(findButton(e.form.root, '保存来源设置')); const payload = b.posts.find(p => p.key === 'cert/config').body; assert.equal(payload.dynu_api_key, 'fake-api-key'); assert.equal(payload.acme_email, 'admin@your-domain.com');
});

// ==================== 5. 系统维护、消息提醒、导入导出与运行日志 ====================

await test('系统维护显示资源/占用/上限，策略保存、清理、检查更新（has_update=false 不缓存旧版）', async () => {
  const b = await boot(); await b.tab('system'); const root = b.document.querySelector('#content');
  for (const text of ['系统维护', '物理内存', 'Journal', '配置备份', '64M', '96M', '80M']) assert.ok(root.textContent.includes(text));
  input(b.document.querySelector('#backup_keep'), 7); await click(findButton(root, '保存策略')); assert.equal(b.posts.at(-1).key, 'settings'); assert.equal(b.posts.at(-1).body.backup_keep, 7);
  await click(findButton(root, '一键清理')); assert.match(root.textContent, /已释放 22\.0 MB/);

  // has_update=false 时清空目标版本，点击一键升级提交 {} 而非旧版本（P2 #7）
  b.ctx.intercept = key => key === 'system/check-update' ? { status: 200, body: { ok: true, current: 'v1.10.0', latest: 'v1.9.0', has_update: false } } : null;
  await click(findButton(root, '检查更新'));
  assert.match(root.textContent, /当前已是最新稳定版本/);
  b.ctx.intercept = null;
  await click(findButton(root, '一键升级'));
  assert.deepEqual(b.posts.at(-1), { key: 'system/upgrade', body: {} });
});

await test('Docker 禁用自动/一键升级并显示宿主升级命令', async () => {
  const b = await boot({ docker: true }); await b.tab('system'); const root = b.document.querySelector('#content');
  assert.equal(findButton(root, '一键升级').disabled, true);
  assert.equal(b.document.querySelector('[data-fold="system.policy"]').querySelector('select').disabled, true);
  assert.match(root.textContent, /curl -fsSL https:\/\/raw\.githubusercontent\.com\/6667084\/ANS-GO\/main\/deploy\/upgrade\.sh \| bash/);
});

await test('升级轮询带超时 signal、离线重试、非活跃标签退避且恢复后刷新版本', async () => {
  const b = await boot(); await b.tab('system'); const start = findButton(b.document.querySelector('#content'), '一键升级');
  await click(start); assert.equal(b.get('state.upgrading'), true); assert.equal(start.disabled, true);
  await click(start); assert.equal(b.posts.filter(p => p.key === 'system/upgrade').length, 1);
  // 校验轮询携带 AbortSignal
  const lastStatusReq = [...b.requests].reverse().find(r => r.key === 'system/upgrade-status');
  assert.ok(lastStatusReq.signal, '升级轮询应携带 AbortController signal');
  assert.equal(b.ctx.upgradePollDelay(), 2000);
  b.document.visibilityState = 'hidden';
  assert.equal(b.ctx.upgradePollDelay(), 8000, '页面隐藏时轮询退避至 8s');
  b.document.visibilityState = 'visible';

  b.ctx.intercept = key => key === 'system/upgrade-status' ? Promise.reject(new Error('offline')) : null;
  await b.ctx.pollUpgrade(); assert.match(b.document.querySelector('#upgradeMessage').textContent, /自动重连/);
  b.ctx.intercept = null; await b.ctx.pollUpgrade(); await b.ctx.pollUpgrade();
  assert.equal(b.get('state.upgrading'), false); assert.match(b.document.querySelector('#upgradeMessage').textContent, /升级成功/);
  assert.match(b.document.querySelector('#upgradeLog').textContent, /面板已恢复/);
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

await test('消息提醒分区仅发变更字段、留空保留密钥且测试按钮明确标注草稿', async () => {
  const b = await boot();
  await b.tab('notify');
  const root = b.document.querySelector('#sec-notify');
  assert.equal(b.document.querySelector('#n_tg_bot_token').placeholder, '已配置，留空保留');
  assert.equal(b.document.querySelector('#n_smtp_pass').placeholder, 'SMTP 密码或授权码');
  change(b.document.querySelector('#n_email_enabled'), 'true');
  input(b.document.querySelector('#n_smtp_pass'), 'fake-smtp-secret');
  await click(findButton(root, '保存提醒配置'));
  const saved = b.posts.find(p => p.key === 'notify').body;
  assert.equal(saved.email_enabled, true);
  assert.equal(saved.smtp_pass, 'fake-smtp-secret');
  assert.ok(!('tg_bot_token' in saved));
  assert.ok(!('tg_enabled' in saved), '未变更字段不发送');
  assert.equal(b.document.querySelector('#n_smtp_pass').value, '');
  assert.equal(b.document.querySelector('#n_smtp_pass').placeholder, '已配置，留空保留');
  await click(findButton(root, '测试邮件草稿'));
  assert.equal(b.posts.at(-1).key, 'notify/test');
  assert.equal(b.posts.at(-1).body.channel, 'email');
  assert.match(root.textContent, /测试提醒/);
});

await test('导出分区支持可选/全选导出、复制 URI、脱敏切换及剪贴板失败不谎报已复制（P2 #6）', async () => {
  const b = await boot();
  await b.tab('transfer');
  const exportPanel = b.document.querySelector('[data-fold="transfer.export"]');
  assert.ok(exportPanel && exportPanel.open);
  const tr = b.get('state.transfer');
  assert.equal(tr.exportSelector.getSelection().select_all, true);

  await click(findButton(exportPanel, '复制 JSON'));
  const expReq = b.posts.at(-1);
  assert.equal(expReq.key, 'config/export');
  assert.equal(expReq.body.select_all, true);
  assert.equal(expReq.body.include_secrets, true);
  const copiedBundle = JSON.parse(b.copies.at(-1));
  assert.equal(copiedBundle.format, 'ansgo-config-bundle');
  assert.equal(copiedBundle.services.length, 4);
  assert.equal(copiedBundle.landings.length, 2);

  await click(findButton(exportPanel, '复制所选节点 URI'));
  assert.match(b.copies.at(-1), /anytls:\/\/.*naive\+https:\/\/.*ss:\/\//s);

  // 剪贴板写入失败时绝不显示“已复制”
  b.ctx.clipboardFail = true;
  await click(findButton(exportPanel, '复制 JSON'));
  assert.match(exportPanel.textContent, /剪贴板写入失败/);
  assert.ok(!exportPanel.textContent.includes('已复制 JSON 配置包'));
  b.ctx.clipboardFail = false;

  await click(findButton(exportPanel, '取消全选'));
  assert.equal(tr.exportSelector.getSelection().hasSelection, false);
  const prevPosts = b.posts.length;
  await click(findButton(exportPanel, '下载 JSON 配置包'));
  assert.equal(b.posts.length, prevPosts);
  assert.match(b.document.querySelector('#toast').textContent, /请至少勾选一项/);

  await click(findButton(exportPanel, '仅选节点'));
  tr.includeSecrets.checked = false;
  tr.includeSecrets.dispatchEvent(new DOMEvent('change', { bubbles: true }));
  await click(findButton(exportPanel, '复制 JSON'));
  const selReq = b.posts.at(-1);
  assert.equal(selReq.body.select_all, false);
  assert.equal(selReq.body.include_secrets, false);
  assert.deepEqual(selReq.body.sections, ['services', 'landings']);
});

await test('导入分区：编辑/失败立即清空旧包（P1 #13）、离页保护（P2 #7）、展示 impact 明细（P1 #14）与导入期间阻塞切页（P1 #15）', async () => {
  const b = await boot();
  b.fixture.data.landings.landings[0].failover_ids = ['2'];
  b.fixture.data.landings.landings[1].remote_enabled = true;
  await b.tab('transfer');
  const exportPanel = b.document.querySelector('[data-fold="transfer.export"]');
  const importPanel = b.document.querySelector('[data-fold="transfer.import"]');

  await click(findButton(exportPanel, '复制 JSON'));
  const bundle = JSON.parse(b.copies.at(-1));
  const hostile = '<img onerror="alert(1)" src=x>&"quoted"';
  bundle.source_meta.panel_title = hostile;
  bundle.services[0].name = hostile;

  const tr = b.get('state.transfer');
  input(tr.jsonArea, JSON.stringify(bundle));
  // 粘贴 JSON 后即触发脏表单离页保护（P2 #7）
  assert.equal(b.ctx.dirtyForms(), true);

  await click(findButton(importPanel, '解析配置包'));
  assert.equal(b.document.querySelector('#importParsedWrap').hidden, false);
  assert.equal(importPanel.querySelectorAll('img').length, 0);
  assert.ok(importPanel.textContent.includes(hostile));

  // 编辑文本框或解析坏 JSON 立即作废旧解析包（P1 #13）
  input(tr.jsonArea, '{bad json');
  assert.equal(b.document.querySelector('#importParsedWrap').hidden, true);
  assert.equal(tr.bundle, null);
  await click(findButton(importPanel, '解析配置包'));
  assert.equal(b.document.querySelector('#importParsedWrap').hidden, true);
  assert.equal(tr.bundle, null);

  // 重新解析有效包，验证 replace 精选导入展示将被停用/删除的 impact 明细（P1 #14）
  input(tr.jsonArea, JSON.stringify(bundle));
  await click(findButton(importPanel, '解析配置包'));
  const ld2Box = tr.importSelector.landingBoxes.get('2');
  ld2Box.checked = false;
  ld2Box.dispatchEvent(new DOMEvent('change', { bubbles: true }));
  assert.match(importPanel.textContent, /依赖提示.*远端出口.*依赖兜底.*备用线路/);

  // 取消勾选 naive，以 replace 预检应明确列出将被停用的 NaiveProxy 及将被删除的原有落地
  const naiveBox = tr.importSelector.serviceBoxes.get('naive');
  naiveBox.checked = false;
  naiveBox.dispatchEvent(new DOMEvent('change', { bubbles: true }));
  await click(findButton(importPanel, '预检变更'));
  assert.match(importPanel.textContent, /将被停用的原有代理.*NaiveProxy/);
  assert.match(importPanel.textContent, /将被删除的原有落地/);

  // 切换为增量合并会清空旧预检结果，重新预检后正式导入期间 busyForms() 阻止切页（P1 #15）
  change(tr.modeInput, 'merge');
  tr.autoPorts.checked = true;
  tr.autoPorts.dispatchEvent(new DOMEvent('change', { bubbles: true }));
  await click(findButton(importPanel, '预检变更'));
  assert.match(importPanel.textContent, /预检通过.*24901/);

  let confirmMsg = '';
  b.ctx.confirm = msg => { confirmMsg = msg; return true; };
  let releaseImport;
  b.ctx.intercept = (key, method, body) => {
    if (key === 'config/import' && !body.dry_run) return new Promise(r => { releaseImport = r; });
    return null;
  };
  await click(findButton(b.document.querySelector('#importParsedWrap'), '全选'));
  // 全选后 dryRun 已失效，点击确认导入会自动预检并在 confirm 展示 impact
  findButton(importPanel, '确认导入并应用').click();
  await settle();
  assert.match(confirmMsg, /具体变更影响/);
  assert.equal(b.ctx.busyForms(), true, '正式导入执行期间 busyForms() 必须为 true');
  await b.ctx.showTab('nodes');
  assert.equal(b.get('state.tab'), 'system', '正式导入执行期间禁止切页');

  releaseImport(b.fixture.request('config/import', 'POST', { bundle, mode: 'merge', dry_run: false, auto_resolve_ports: true, select_all: true, sections: ['services', 'landings', 'settings_basic', 'settings_access', 'notify', 'cert'], service_ids: ['anytls', 'naive', 'ss', 'socks'], landing_ids: ['1', '2'] }));
  await settle();
  assert.equal(b.ctx.busyForms(), false);
  assert.match(importPanel.textContent, /导入成功/);
});

// ==================== 6. 安全、认证、竞态与外观 ====================

await test('恶意字符串在 3 页内只作为文本与 value，不生成任何标签', async () => {
  const b = await boot(), hostile = '<img onerror="alert(1)" src=x>\'" `${alert(2)}` & <svg/onload=alert(3)>';
  b.fixture.data.node.anytls.password = hostile;
  b.fixture.data.landings.landings[0].name = hostile;
  b.fixture.data.landings.landings[0].uri = hostile;
  b.fixture.data.settings.panel_title = hostile;
  b.fixture.data['cert/config'].fullchain = hostile;
  b.fixture.data['cert/config'].host_fullchain = hostile;
  b.fixture.data.logs.logs = hostile;
  for (const tab of ['nodes', 'panel', 'system']) {
    await b.tab(tab);
    if (tab === 'system') await click(findButton(b.document.querySelector('[data-fold="logs"]'), '刷新日志'));
    assert.equal(b.document.querySelector('#content').querySelectorAll('img').length, 0);
    assert.ok(b.document.querySelector('#content').textContent.includes(hostile) || b.document.querySelectorAll('input').some(n => n.value === hostile), tab + ' 完整保留特殊字符');
  }
  await b.tab('panel'); assert.equal(b.document.querySelector('#s_panel_title').value, hostile);
});

await test('统一 api 识别 401 并回登录，重新登录恢复草稿；旧会话迟到 401 不踢出新会话（P2 #5）', async () => {
  const b = await boot(); await b.tab('nodes'); const first = b.get('state.landings.get("1")'); input(first.inputs.name, '失效会话草稿');
  let resolveStale401;
  b.ctx.intercept = key => key === 'logs' ? new Promise(r => { resolveStale401 = r; }) : null;
  const stalePromise = b.ctx.api('api/logs', { quiet: true }).catch(e => e);
  await settle();

  // 另一请求触发 401 登出
  b.ctx.intercept = key => key === 'node' ? { status: 401, body: { error: 'unauthorized' } } : null;
  await assert.rejects(b.ctx.api('api/node'), /会话已过期/);
  assert.equal(b.document.querySelector('#login').hidden, false);
  assert.equal(b.document.querySelector('#app').hidden, true);

  // 重新登录后草稿恢复
  b.ctx.intercept = null;
  await b.ctx.doLogin(); await settle();
  assert.equal(b.document.querySelector('#app').hidden, false);
  assert.equal(first.inputs.name.value, '失效会话草稿');
  assert.equal(first.root.isConnected, true);

  // 旧会话的迟到 401 此时到达，绝不能把刚登录的新会话踢回登录页
  resolveStale401({ status: 401, body: { error: 'stale unauthorized' } });
  const staleErr = await stalePromise;
  assert.equal(staleErr.staleAuth, true);
  assert.equal(b.document.querySelector('#app').hidden, false);
  assert.equal(b.document.querySelector('#login').hidden, true);
});

await test('加载新页面时遇到 401，登录后重新加载目标页面，不停在加载占位', async () => {
  const b = await boot();
  b.ctx.intercept = key => key === 'settings' ? { status: 401, body: { error: 'expired' } } : null;
  await b.ctx.showTab('panel'); assert.equal(b.document.querySelector('#app').hidden, true);
  b.ctx.intercept = null; await b.ctx.doLogin(); await settle();
  assert.equal(b.get('state.tab'), 'panel'); assert.ok(b.document.querySelector('[data-fold="settings.basic"]')); assert.equal(b.document.querySelector('#app').hidden, false);
});

await test('统一 api 识别 ok:false / errors / error+hint；请求均相对路径', async () => {
  const b = await boot();
  for (const body of [{ ok: false, errors: ['first', 'second'] }, { error: 'bad', hint: 'repair' }, { ok: false, msg: '签发失败', log: 'safe-log' }, { ok: false }]) {
    b.ctx.intercept = () => ({ status: 200, body }); await assert.rejects(b.ctx.api('api/service')); const text = b.document.querySelector('#toast').textContent; if (body.hint) assert.match(text, /bad\nrepair/); if (body.errors) assert.match(text, /first；second/);
  }
  assert.ok(b.requests.every(r => !r.key.startsWith('/')));
});

await test('旧页面慢响应不会覆盖新页面', async () => {
  const b = await boot(); let resolve;
  b.ctx.intercept = key => key === 'cert' ? new Promise(r => resolve = r) : null;
  const pending = b.ctx.showTab('panel', { force: true }); await settle(); await b.tab('system'); resolve({ status: 200, body: b.fixture.data.cert }); await pending;
  assert.equal(b.get('state.tab'), 'system'); assert.match(b.document.querySelector('#content').textContent, /系统维护/); assert.equal(b.document.querySelector('[data-fold="settings.basic"]'), null);
});

await test('折叠记忆、内容焦点无青色边框、无渐入动画、服务重启保持展开与写后失效仪表盘缓存', async () => {
  assert.match(html, /\.content:focus-visible\{outline:none\}/);
  assert.doesNotMatch(html, /animation:appear|@keyframes appear/);

  const b = await boot({ certMode: 'acme', dynu: 'apikey' });
  await b.tab('nodes');
  const ss = b.get('state.services.get("ss")');
  assert.equal(ss.root.open, false);
  await click(findButton(b.document.querySelector('#content'), '全部展开'));
  assert.equal(ss.root.open, true); assert.equal(b.storage.get('ansgo_fold:service.ss'), 'open');
  await click(findButton(ss.root, '重启'));
  assert.equal(b.get('state.services.get("ss").root.open'), true);

  await b.tab('panel');
  const ce = b.get('state.cert');
  assert.equal(findButton(ce.form.root, '签发并切换到 ACME').hidden, true);
  change(ce.mode.input, 'manual');
  await click(findButton(ce.form.root, '保存来源设置'));
  assert.equal(findButton(ce.form.root, '签发并切换到 ACME').hidden, false);
  b.requests.length = 0;
  await b.tab('nodes');
  assert.ok(b.requests.some(r => r.key === 'dashboard'));

  b.ctx.toggleTheme(); assert.equal(b.storage.get('ansgo_theme'), 'light');
  b.document.querySelector('#collapseBtn').click(); assert.equal(b.storage.get('ansgo_sidebar'), 'collapsed');
});

await test('默认主题跟随系统并实时响应切换，手动切换按三态循环并可回到跟随系统', async () => {
  assert.doesNotMatch(html, /<html[^>]+data-theme=/, 'HTML 根节点不得写死主题以防浅色系统首屏闪烁');
  assert.match(html, /@media\s*\(prefers-color-scheme:\s*light\)/, 'CSS 需含浅色系统媒体查询');
  const bl = await boot({ systemLight: true });
  assert.equal(bl.document.documentElement.getAttribute('data-theme'), 'light');
  assert.equal(bl.document.documentElement.getAttribute('data-theme-mode'), 'system');
  assert.match(bl.document.querySelector('#themeBtn').title, /跟随系统.*浅色/);
  bl.setSystemLight(false);
  assert.equal(bl.document.documentElement.getAttribute('data-theme'), 'dark');
  bl.setSystemLight(true);
  bl.ctx.toggleTheme(); assert.equal(bl.storage.get('ansgo_theme'), 'dark');
  bl.ctx.toggleTheme(); assert.equal(bl.storage.get('ansgo_theme'), 'light');
  bl.ctx.toggleTheme(); assert.equal(bl.storage.get('ansgo_theme'), 'system');
  const bd = await boot({ systemLight: false });
  assert.equal(bd.document.documentElement.getAttribute('data-theme'), 'dark');
  bd.ctx.toggleTheme(); assert.equal(bd.storage.get('ansgo_theme'), 'light');
  bd.ctx.toggleTheme(); assert.equal(bd.storage.get('ansgo_theme'), 'dark');
  bd.ctx.toggleTheme(); assert.equal(bd.storage.get('ansgo_theme'), 'system');
});

console.log(`\nPASS=${passed} FAIL=0`);
