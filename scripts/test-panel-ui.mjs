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
assert.match(html, /<dialog id="modalDialog"/, '必须使用原生 <dialog> 模态弹窗');
assert.match(html, /dialog\.modal-dialog:modal[\s\S]*overscroll-behavior:\s*contain/, '原生 modal dialog 须包含防背景滚动穿透样式');
assert.match(html, /dialog\.modal-dialog::backdrop[\s\S]*overflow:\s*hidden[\s\S]*overscroll-behavior:\s*contain/, 'dialog::backdrop 须设置 overflow:hidden + overscroll-behavior:contain');
const syntax = spawnSync(process.execPath, ['--check', '-'], { input: script, encoding: 'utf8' });
assert.equal(syntax.status, 0, syntax.stderr);
console.log('ok - 内联脚本 node --check；原生 <dialog> 与零外部依赖/无 HTML 注入校验通过');

class DOMEvent {
  constructor(type, options = {}) { this.type = type; Object.assign(this, options); }
  preventDefault() { this.defaultPrevented = true; }
  stopPropagation() { this.propagationStopped = true; }
}
class Node {
  constructor(tag = '', doc = null, text = null) {
    this.tagName = tag.toUpperCase(); this.ownerDocument = doc; this.childNodes = []; this.parentNode = null;
    this.attributes = new Map(); this.dataset = {}; this.style = { setProperty(k, v) { this[k] = v; }, removeProperty(k) { delete this[k]; } }; this.listeners = new Map(); this._text = text;
    this.value = ''; this.hidden = false; this.disabled = false; this.open = false; this.checked = false;
    this.tabIndex = 0; this.returnValue = '';
    this.scrollTop = 0; this.scrollHeight = 0; this.clientHeight = 0;
    this.classList = {
      contains: c => this.className.split(/\s+/).includes(c),
      add: c => { if (!this.classList.contains(c)) this.className = [this.className, c].filter(Boolean).join(' '); },
      remove: c => { this.className = this.className.split(/\s+/).filter(v => v !== c).join(' '); },
      toggle: (c, force) => { const next = force ?? !this.classList.contains(c); next ? this.classList.add(c) : this.classList.remove(c); return next; },
    };
  }
  get type() { return this.attributes.get('type') || ''; }
  set type(v) { this.attributes.set('type', String(v)); }
  get children() { return this.childNodes.filter(n => n.tagName); }
  get lastChild() { return this.childNodes.at(-1); }
  get firstChild() { return this.childNodes[0]; }
  get nextElementSibling() { const siblings = this.parentNode?.children || []; return siblings[siblings.indexOf(this) + 1] || null; }
  get previousElementSibling() { const siblings = this.parentNode?.children || []; const i = siblings.indexOf(this); return i > 0 ? siblings[i - 1] : null; }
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
  before(node) { const p = this.parentNode; if (!p) return; node.remove(); p.childNodes.splice(p.childNodes.indexOf(this), 0, node); node.parentNode = p; }
  insertBefore(node, ref) { if (!ref) { this.append(node); return node; } node.remove(); const i = this.childNodes.indexOf(ref); this.childNodes.splice(i >= 0 ? i : this.childNodes.length, 0, node); node.parentNode = this; return node; }
  moveBefore(node, ref) { return this.insertBefore(node, ref); }
  closest(selector) { let cur = this; while (cur) { if (cur.tagName && cur.matches(selector)) return cur; cur = cur.parentNode; } return null; }
  setAttribute(k, v) { this.attributes.set(k, String(v)); if (k.startsWith('data-')) this.dataset[k.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase())] = String(v); }
  getAttribute(k) { return this.attributes.get(k) ?? null; }
  removeAttribute(k) { this.attributes.delete(k); }
  addEventListener(type, fn) { if (!this.listeners.has(type)) this.listeners.set(type, []); this.listeners.get(type).push(fn); }
  removeEventListener(type, fn) { const arr = this.listeners.get(type); if (arr) { const i = arr.indexOf(fn); if (i >= 0) arr.splice(i, 1); } }
  dispatchEvent(e) { e.target ??= this; for (const fn of this.listeners.get(e.type) || []) fn(e); if (e.bubbles && !e.propagationStopped) this.parentNode?.dispatchEvent(e); return !e.defaultPrevented; }
  click() { if (!this.disabled) this.dispatchEvent(new DOMEvent('click')); }
  focus() { this.ownerDocument.activeElement = this; this.dispatchEvent(new DOMEvent('focus')); }
  scrollIntoView() {}
  showModal() { this.open = true; this.hidden = false; }
  close(val = '') { if (val !== undefined) this.returnValue = String(val); this.open = false; this.dispatchEvent(new DOMEvent('close')); }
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
    removeEventListener(type, fn) { const arr = listeners.get(type); if (arr) { const i = arr.indexOf(fn); if (i >= 0) arr.splice(i, 1); } },
    dispatchEvent(e) { for (const fn of [...(listeners.get(e.type) || [])]) fn(e); },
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
  const fixture = createFixture(options), posts = [], requests = [], document = documentStub(), storage = new Map(), session = new Map(), timeouts = new Map(), qr = [], copies = [], events = new Map(); let timerId = 0;
  const lightMedia = { matches: Boolean(options.systemLight), listeners: [], addEventListener(t, fn) { if (t === 'change') this.listeners.push(fn); } };
  const otherMedia = { matches: false, addEventListener() {} };
  const context = {
    document, console, Event: DOMEvent, URL, Uint8Array, TextDecoder, AbortController, crypto: webcrypto, btoa, atob, confirm: () => true,
    navigator: { clipboard: { writeText: async v => { if (context.clipboardFail) throw new Error('denied'); copies.push(v); } } },
    location: { href: 'http://localhost/fixture01/' },
    localStorage: { getItem: k => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, String(v)) },
    sessionStorage: { getItem: k => session.get(k) ?? null, setItem: (k, v) => session.set(k, String(v)), removeItem: k => session.delete(k) },
    setTimeout: (fn, ms) => { timeouts.set(++timerId, { fn, ms }); return timerId; }, clearTimeout: id => timeouts.delete(id), setInterval: () => 0, clearInterval() {},
    QRCode: class { constructor(_, o) { qr.push(o.text); } },
    fetch: async (url, opts = {}) => {
      const key = String(url).replace(/^api\//, ''), method = opts.method || 'GET', body = opts.body ? JSON.parse(opts.body) : {};
      requests.push({ key, method, signal: opts.signal }); if (method === 'POST') posts.push({ key, body });
      const r = await (context.intercept?.(key, method, body, opts) ?? fixture.request(key, method, body));
      const hdrs = new Map(Object.entries(r.headers || {}));
      return { status: r.status, ok: r.status >= 200 && r.status < 300, headers: { get: k => hdrs.get(k) ?? null }, text: async () => JSON.stringify(r.body) };
    },
  };
  context.window = {
    addEventListener: (type, fn) => events.set(type, fn),
    matchMedia: q => String(q).includes('prefers-color-scheme: light') ? lightMedia : otherMedia,
  };
  context.globalThis = context;
  vm.createContext(context); vm.runInContext(script, context); await settle();
  const setSystemLight = v => { lightMedia.matches = Boolean(v); for (const fn of lightMedia.listeners) fn({ matches: lightMedia.matches }); };
  return { ctx: context, fixture, posts, requests, document, storage, session, timeouts, qr, copies, events, setSystemLight, get: expr => vm.runInContext(expr, context), tab: async (t, opts = {}) => { await context.showTab(t, { force: true, ...opts }); await settle(); } };
}
function input(n, value) { n.value = String(value); n.dispatchEvent(new DOMEvent('input', { bubbles: true })); }
function change(n, value) { n.value = String(value); n.dispatchEvent(new DOMEvent('change', { bubbles: true })); }
function findButton(root, text) { const b = root.querySelectorAll('button').find(b => b.textContent.trim() === text); assert.ok(b, '按钮存在：' + text); return b; }
function findTab(root, key) { const b = root.querySelector(`[data-subtab="${key}"]`); assert.ok(b, '选项卡存在：' + key); return b; }
async function click(b) { b.click(); await settle(); }
let passed = 1;
async function test(name, fn) { try { await fn(); passed++; console.log('ok - ' + name); } catch (error) { console.error('FAIL - ' + name); throw error; } }

// ==================== 1. 三页 + 页内真选项卡架构与导航 ====================

await test('侧边栏 3 页 + 页内 ARIA 选项卡切换（不再纵向堆叠），兼容全部旧路由别名', async () => {
  const b = await boot();
  const navButtons = b.document.querySelector('#nav').querySelectorAll('button');
  assert.deepEqual(navButtons.map(n => n.dataset.tab), ['nodes', 'panel', 'system']);
  assert.equal(b.get('state.tab'), 'nodes');
  assert.ok(!b.requests.some(r => r.key === 'system/info'), '节点与服务页不应请求 system/info');

  // 节点页默认显示「代理服务」面板，隐藏「落地服务」面板
  assert.equal(b.document.querySelector('#sec-services').hidden, false);
  assert.equal(b.document.querySelector('#sec-landings').hidden, true);
  await click(findTab(b.document, 'landings'));
  assert.equal(b.document.querySelector('#sec-services').hidden, true);
  assert.equal(b.document.querySelector('#sec-landings').hidden, false);

  // 点击当前已激活主标签不重建 DOM
  const beforeList = b.document.querySelector('#landingList');
  const reqCount = b.requests.length;
  await click(navButtons[0]);
  assert.equal(b.document.querySelector('#landingList'), beforeList);
  assert.equal(b.requests.length, reqCount);

  // 旧路由别名自动映射到正确主页面和子选项卡
  await b.tab('cert');
  assert.equal(b.get('state.tab'), 'panel');
  assert.equal(b.document.querySelector('#sec-cert').hidden, false);
  assert.equal(b.document.querySelector('#sec-access').hidden, true);
  assert.ok(!b.requests.some(r => r.key === 'system/info'));

  await b.tab('firewall');
  assert.equal(b.get('state.tab'), 'system');
  assert.equal(b.document.querySelector('#sec-firewall').hidden, false);
  assert.equal(b.document.querySelector('#sec-upgrade').hidden, true);

  await b.tab('transfer');
  assert.equal(b.get('state.tab'), 'system');
  assert.equal(b.document.querySelector('#sec-transfer').hidden, false);
});

await test('登录前找回密码默认折叠，两种命令各自可复制且不暴露部署形态', async () => {
  const b = await boot();
  b.fixture.data.auth.authed = false; b.requests.length = 0; await b.ctx.checkAuth();
  const details = b.document.querySelector('#passwordHelp'), commands = b.document.querySelector('#passwordCommands');
  assert.equal(details.tagName, 'DETAILS'); assert.equal(details.open, false);
  assert.equal(b.document.querySelector('#login').hidden, false);
  details.open = true;
  assert.deepEqual(commands.querySelectorAll('code').map(n => n.textContent), ['ansgo-admin panel-pass', 'docker exec -it ansgo ansgo-admin panel-pass']);
  const buttons = commands.querySelectorAll('button');
  assert.equal(buttons.length, 2);
  for (const btn of buttons) await click(btn);
  assert.deepEqual(b.copies, ['ansgo-admin panel-pass', 'docker exec -it ansgo ansgo-admin panel-pass']);
  assert.ok(!('deploy_mode' in b.fixture.request('auth', 'GET').body));
});

await test('面板与证书页按 Docker/裸金属渲染 SSH 恢复命令', async () => {
  for (const docker of [false, true]) {
    const b = await boot({ docker }); await b.tab('panel', { subTab: 'access' });
    const root = b.document.querySelector('#panelLifecycle'), command = (docker ? 'docker exec ansgo ' : '') + 'ansgo-admin restart panel';
    assert.ok(!b.requests.some(r => r.key === 'system/info'));
    assert.equal(root.querySelector('code').textContent, command);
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

// ==================== 2. 代理服务：查看/弹窗编辑/停用/删除清理/清空态 ====================

await test('代理服务卡片展示状态、一键复制、二维码弹窗、健康检测弹窗及日志直达', async () => {
  const b = await boot();
  b.fixture.syncNodes();
  await b.tab('nodes', { refresh: true });
  const naive = b.get('state.services.get("naive")');
  const anytls = b.get('state.services.get("anytls")');
  const socks = b.get('state.services.get("socks")');

  assert.match(socks.root.textContent, /已停用/);
  assert.match(naive.root.textContent, /your-domain\.com/);
  assert.match(anytls.root.textContent, /203\.0\.113\.7/);

  await click(findButton(naive.root, '复制 URI'));
  assert.equal(b.copies.at(-1), b.fixture.data.node.naive.uri);

  await click(findButton(naive.root, '节点与二维码'));
  assert.equal(b.document.querySelector('#modalDialog').open, true);
  assert.equal(b.qr.at(-1), b.fixture.data.node.naive.uri);
  b.ctx.closeOverlay(true);

  await click(findButton(anytls.root, '健康检测'));
  const dlg = b.document.querySelector('#modalDialog');
  assert.equal(dlg.open, true);
  assert.match(dlg.textContent, /服务健康.*假数据：入口与 TCP 握手正常.*防火墙放行.*ufw · 已放行/);
  b.ctx.closeOverlay(true);

  await click(findButton(anytls.root, '日志'));
  assert.equal(b.get('state.tab'), 'system');
  assert.equal(b.document.querySelector('#sec-logs').hidden, false);
  assert.equal(b.document.querySelector('#logTargetSelect').value, 'ss');
  assert.match(b.document.querySelector('#sec-logs').textContent, /AnyTLS inbound ready/);
});

await test('所有代理服务（含默认 4 服务）均支持弹窗编辑、改端口防火墙同步、停用与彻底删除清理', async () => {
  const b = await boot();
  b.fixture.syncNodes();
  await b.tab('nodes', { refresh: true });
  const dlg = b.document.querySelector('#modalDialog');

  // 1. 弹窗编辑默认 AnyTLS 端口 -> 仅提交变更字段并提示防火墙同步
  await click(findButton(b.get('state.services.get("anytls").root'), '编辑'));
  assert.equal(dlg.open, true);
  const portInp = dlg.querySelector('input[type="number"]');
  input(portInp, 24458);
  await click(findButton(dlg, '保存修改'));
  assert.equal(dlg.open, false);
  assert.equal(b.posts.at(-1).key, 'services/update');
  assert.deepEqual(b.posts.at(-1).body, { id: 'anytls', port: 24458 });
  assert.match(b.document.querySelector('#toast').textContent, /UFW：已放行 24458\/tcp/);

  // 2. 弹窗新增自定义代理服务
  await click(findButton(b.document.querySelector('#sec-services'), '+ 新增代理服务'));
  assert.equal(dlg.open, true);
  const nameInp = dlg.querySelectorAll('input')[0];
  const createPort = dlg.querySelector('input[type="number"]');
  input(nameInp, 'AnyTLS 专线');
  input(createPort, 24800);
  await click(findButton(dlg, '创建服务'));
  assert.equal(b.posts.at(-1).key, 'services');
  assert.ok(b.get('state.services.has("1")'));

  // 3. 删除默认服务 anytls、naive、ss、socks 以及新增服务 1 -> 清空态不幽灵回退
  for (const id of ['anytls', 'naive', 'ss', 'socks', '1']) {
    const card = b.get(`state.services.get("${id}")`);
    assert.ok(card, '删除前应存在服务 ' + id);
    await click(findButton(card.root, '删除'));
    assert.equal(dlg.open, true);
    assert.match(dlg.textContent, /删除并清理代理服务/);
    await click(findButton(dlg, '确认删除并清理'));
    assert.equal(b.posts.at(-1).key, 'services/delete');
    assert.equal(b.get(`state.services.has("${id}")`), false);
  }
  assert.equal(b.get('state.serviceList.length'), 0);
  assert.match(b.document.querySelector('#serviceList').textContent, /当前没有任何代理服务/);
  // 刷新节点页后仍保持空态，不回退为旧 4 服务
  await b.tab('nodes', { refresh: true });
  assert.equal(b.get('state.serviceList.length'), 0);
});

await test('代理服务与落地节点均支持图标 / 列表 / 分栏三视图切换与自定义拖拽/键盘排序持久化', async () => {
  const b = await boot();
  b.fixture.syncNodes();
  await b.tab('nodes', { refresh: true });

  const svcSec = b.document.querySelector('#sec-services');
  const svcList = b.document.querySelector('#serviceList');

  // 1. 代理服务默认列表视图，切换为图标视图、分栏视图均持久化到 localStorage
  assert.equal(svcList.dataset.view, 'list');
  await click(svcSec.querySelector('[data-view="icon"]'));
  assert.equal(svcList.dataset.view, 'icon');
  assert.equal(b.storage.get('ansgo_view_services'), 'icon');
  assert.equal(svcList.querySelectorAll('.view-icon-card').length, 4);

  await click(svcSec.querySelector('[data-view="split"]'));
  assert.equal(svcList.dataset.view, 'split');
  assert.equal(b.storage.get('ansgo_view_services'), 'split');
  assert.equal(svcList.querySelectorAll('.split-item').length, 4);
  assert.match(svcList.querySelector('.split-detail').textContent, /AnyTLS/);
  // 分栏视图点击左侧 NaiveProxy -> 右侧详情即时切换
  const naiveBtn = svcList.querySelectorAll('.split-item-btn').find(x => x.textContent.includes('NaiveProxy'));
  await click(naiveBtn);
  assert.match(svcList.querySelector('.split-detail').textContent, /NaiveProxy.*your-domain\.com/);

  // 2. 分栏左侧通过键盘抓取移动将 AnyTLS 下移两位并提交保存
  const firstHandle = svcList.querySelector('.split-list').querySelector('.drag-handle');
  firstHandle.dispatchEvent(new DOMEvent('keydown', { key: ' ' }));
  assert.equal(firstHandle.getAttribute('aria-pressed'), 'true');
  firstHandle.dispatchEvent(new DOMEvent('keydown', { key: 'ArrowDown' }));
  firstHandle.dispatchEvent(new DOMEvent('keydown', { key: 'ArrowDown' }));
  firstHandle.dispatchEvent(new DOMEvent('keydown', { key: ' ' }));
  await settle();
  assert.equal(b.posts.at(-1).key, 'services/reorder');
  assert.deepEqual(b.posts.at(-1).body.ids, ['naive', 'ss', 'anytls', 'socks']);
  // 刷新节点页后保留用户自定义顺序与分栏视图
  await b.tab('nodes', { refresh: true });
  assert.equal(b.document.querySelector('#serviceList').dataset.view, 'split');
  assert.deepEqual([...b.get('state.serviceList.map(x => x.id)')], ['naive', 'ss', 'anytls', 'socks']);

  // 3. 切回列表视图并在「运行/已启用」筛选下排序：不丢失被筛选隐藏的 socks
  await click(b.document.querySelector('#sec-services').querySelector('[data-view="list"]'));
  await click(b.document.querySelector('#sec-services').querySelector('[data-filter="enabled"]'));
  const visibleHandles = b.document.querySelector('#serviceList').querySelectorAll('.drag-handle');
  assert.equal(visibleHandles.length, 3);
  visibleHandles[0].dispatchEvent(new DOMEvent('keydown', { key: ' ' }));
  visibleHandles[0].dispatchEvent(new DOMEvent('keydown', { key: 'ArrowDown' }));
  visibleHandles[0].dispatchEvent(new DOMEvent('keydown', { key: ' ' }));
  await settle();
  assert.equal(b.posts.at(-1).key, 'services/reorder');
  assert.deepEqual(b.posts.at(-1).body.ids, ['ss', 'naive', 'anytls', 'socks']);

  // 4. 排序接口报错时自动回滚旧顺序
  b.ctx.intercept = key => key === 'services/reorder' ? { status: 500, body: { error: '模拟保存失败' } } : null;
  const hErr = b.document.querySelector('#serviceList').querySelectorAll('.drag-handle')[0];
  hErr.dispatchEvent(new DOMEvent('keydown', { key: ' ' }));
  hErr.dispatchEvent(new DOMEvent('keydown', { key: 'ArrowDown' }));
  hErr.dispatchEvent(new DOMEvent('keydown', { key: ' ' }));
  await settle();
  b.ctx.intercept = null;
  assert.deepEqual([...b.get('state.serviceList.map(x => x.id)')], ['ss', 'naive', 'anytls', 'socks']);

  // 5. 落地节点切换图标 / 分栏 / 列表与拖拽排序 + Esc 取消 + 纯出站健康检测不显示入站端口
  await click(findTab(b.document, 'landings'));
  const ldSec = b.document.querySelector('#sec-landings');
  const ldList = b.document.querySelector('#landingList');
  await click(ldSec.querySelector('[data-view="icon"]'));
  assert.equal(ldList.dataset.view, 'icon');
  assert.equal(b.storage.get('ansgo_view_landings'), 'icon');
  assert.equal(ldList.querySelectorAll('.view-icon-card').length, 2);

  await click(ldSec.querySelector('[data-view="split"]'));
  assert.equal(ldList.dataset.view, 'split');
  assert.match(ldList.querySelector('.split-detail').textContent, /远端出口.*203\.0\.113\.20:8388/);
  // 纯出站落地健康检测不展示误导性入站端口行
  await click(findButton(ldList.querySelector('.split-detail'), '测试连通性'));
  const dlg = b.document.querySelector('#modalDialog');
  assert.equal(dlg.open, true);
  assert.match(dlg.textContent, /远端正常/);
  assert.ok(!dlg.textContent.includes('端口监听'), '纯出站落地连通性检测不应显示入站端口监听');
  b.ctx.closeOverlay(true);

  // 落地键盘抓取按 Esc 取消 -> 不发 reorder 请求
  const postsBeforeEsc = b.posts.length;
  const ldHandle = ldList.querySelector('.split-list').querySelector('.drag-handle');
  ldHandle.dispatchEvent(new DOMEvent('keydown', { key: ' ' }));
  ldHandle.dispatchEvent(new DOMEvent('keydown', { key: 'ArrowDown' }));
  ldHandle.dispatchEvent(new DOMEvent('keydown', { key: 'Escape' }));
  await settle();
  assert.equal(b.posts.length, postsBeforeEsc);

  // 落地正式重排并持久化
  ldHandle.dispatchEvent(new DOMEvent('keydown', { key: ' ' }));
  ldHandle.dispatchEvent(new DOMEvent('keydown', { key: 'ArrowDown' }));
  ldHandle.dispatchEvent(new DOMEvent('keydown', { key: ' ' }));
  await settle();
  assert.equal(b.posts.at(-1).key, 'landings/reorder');
  assert.deepEqual(b.posts.at(-1).body.ids, ['2', '1']);
  await b.tab('nodes', { refresh: true, subTab: 'landings' });
  assert.deepEqual([...b.get('state.landingList.map(x => x.id)')], ['2', '1']);
});

await test('面板升级成功后自动弹出刷新加载新版界面弹窗，避免浏览器继续运行旧版内存 JS', async () => {
  const b = await boot();
  await b.tab('system', { subTab: 'upgrade' });
  const upg = b.document.querySelector('#sec-upgrade');
  await click(findButton(upg, '一键升级'));
  // fixture 在第 3 次轮询返回 result: 'success'
  for (let i = 0; i < 4; i++) {
    await b.ctx.pollUpgrade();
    await settle();
  }
  const dlg = b.document.querySelector('#modalDialog');
  assert.equal(dlg.open, true, '升级成功后应弹出自动刷新遮罩加载新版前端');
  assert.match(dlg.textContent, /正在自动刷新加载新版管理面板/);
});

await test('服务编辑弹窗内就近提示（不被遮挡）、重置凭证保留草稿、SS256 校验与绑定主/备落地', async () => {
  const b = await boot();
  b.fixture.syncNodes();
  await b.tab('nodes', { refresh: true });
  const dlg = b.document.querySelector('#modalDialog');

  // 1. SS256 密钥随机生成 -> 提示直接显示在对应字段下方（.field-msg.good），而非仅右下角 toast
  await click(findButton(b.get('state.services.get("ss").root'), '编辑'));
  const ssInputs = dlg.querySelectorAll('input').filter(i => !i.disabled);
  // name, port, method, key
  input(ssInputs[2], '2022-blake3-aes-256-gcm');
  const diceBtn = ssInputs[3].parentNode.querySelector('button');
  await click(diceBtn);
  assert.equal(Buffer.from(ssInputs[3].value, 'base64').length, 32);
  const keyMsg = ssInputs[3].parentNode.nextElementSibling;
  assert.equal(keyMsg.hidden, false);
  assert.match(keyMsg.textContent, /已生成随机值，保存后生效/);
  // 输入非法 SS 密钥 -> 校验错误就近显示在密钥输入框下方并标 aria-invalid="true"
  input(ssInputs[3], 'not-valid-base64');
  await click(findButton(dlg, '保存修改'));
  assert.equal(dlg.open, true);
  assert.equal(ssInputs[3].getAttribute('aria-invalid'), 'true');
  assert.match(keyMsg.textContent, /SS2022/);
  b.ctx.closeOverlay(true);

  // 2. AnyTLS 弹窗内绑定主出口落地 + 兜底落地 + 重置凭证保留未保存草稿
  await click(findButton(b.get('state.services.get("anytls").root'), '编辑'));
  const atName = dlg.querySelectorAll('input').filter(i => !i.disabled)[0];
  input(atName, '未保存草稿名');
  await click(findButton(dlg, '重置凭证'));
  assert.equal(b.posts.at(-1).key, 'services/regen');
  assert.equal(atName.value, '未保存草稿名');
  assert.match(dlg.textContent, /未保存/);
  assert.match(dlg.querySelector('.modal-feedback').textContent, /服务凭证已重置/);

  // 直接在代理服务弹窗选择主出口落地 (#1) 与兜底落地 (#2, direct)
  const selects = dlg.querySelectorAll('select');
  const landingSel = selects[1]; // enabled, landing_id, failoverSelect
  change(landingSel, '1');
  const fSel = dlg.querySelector('.failover-picker').querySelector('select');
  change(fSel, '2');
  await click(findButton(dlg, '添加兜底'));
  change(fSel, 'direct');
  await click(findButton(dlg, '添加兜底'));
  assert.equal(dlg.querySelectorAll('.failover-item').length, 2);
  await click(findButton(dlg, '保存修改'));
  assert.equal(dlg.open, false);
  const updPost = b.posts.at(-1);
  assert.equal(updPost.key, 'services/update');
  assert.equal(updPost.body.landing_id, '1');
  assert.deepEqual(updPost.body.failover_ids, ['2', 'direct']);

  // 代理服务卡片立即展示出口徽章与故障转移条，且支持立即检测
  const anytlsCard = b.get('state.services.get("anytls")');
  assert.match(anytlsCard.root.textContent, /→ 远端出口 · 主备/);
  assert.equal(anytlsCard.failoverBar.hidden, false);
  await click(findButton(anytlsCard.failoverBar, '立即检测'));
  assert.equal(b.posts.at(-1).key, 'services/failover-switch');

  // 3. NaiveProxy 弹窗仅提示 Caddy 固定直连，不显示重复落地控件
  await click(findButton(b.get('state.services.get("naive").root'), '编辑'));
  assert.match(dlg.textContent, /NaiveProxy 由 Caddy 进程独立承载，固定走本机直连/);
  b.ctx.closeOverlay(true);
});

// ==================== 3. 落地节点精简弹窗（仅协议与远端信息、URI 导入、试测） ====================

await test('落地节点弹窗仅配协议与远端信息，支持 URI 就近反馈、双草稿与迟到试测丢弃', async () => {
  const b = await boot();
  await b.tab('nodes', { subTab: 'landings' });
  const dlg = b.document.querySelector('#modalDialog');

  // 1. 弹窗新增落地节点（无需重复配置入站端口/密码/兜底）
  await click(findButton(b.document.querySelector('#sec-landings'), '+ 新增落地节点'));
  assert.equal(dlg.open, true);
  assert.equal(dlg.querySelector('.failover-picker'), null, '落地节点弹窗不应重复出现故障转移选择器');

  // URI 导入非法字符串 -> 错误就近显示在导入栏下，不依赖隐藏 toast
  await click(findButton(dlg, '导入 URI'));
  const uriInp = dlg.querySelector('.uri-import-bar').querySelector('input');
  input(uriInp, 'vmess://bad');
  await click(findButton(dlg, '解析填入'));
  assert.equal(uriInp.getAttribute('aria-invalid'), 'true');
  assert.match(dlg.querySelector('.uri-import-wrap').querySelector('.field-msg').textContent, /仅支持 ss:\/\/ 或 socks5:\/\//);

  // 导入合法 SS URI -> 自动填入名称与 SS 远端参数
  const ssURI = 'ss://' + Buffer.from('2022-blake3-aes-128-gcm:AAAAAAAAAAAAAAAAAAAAAA==').toString('base64url') + '@203.0.113.40:8388#SG-Primary';
  input(uriInp, ssURI);
  await click(findButton(dlg, '解析填入'));
  assert.match(dlg.querySelector('.uri-import-wrap').querySelector('.field-msg').textContent, /已从 URI 自动填入/);

  // 连通性测试
  await click(findButton(dlg, '测试连通性'));
  assert.equal(b.posts.at(-1).key, 'landings/probe');
  assert.match(dlg.textContent, /远端可用/);

  // 正式创建（纯出站 enabled=false, remote_enabled=true，不提交冗余 port/password）
  await click(findButton(dlg, '添加落地节点'));
  assert.equal(dlg.open, false);
  const postCreate = b.posts.at(-1);
  assert.equal(postCreate.key, 'landings');
  assert.equal(postCreate.body.name, 'SG-Primary');
  assert.equal(postCreate.body.enabled, false);
  assert.equal(postCreate.body.remote_enabled, true);
  assert.equal('port' in postCreate.body, false);
  assert.ok(b.get('state.landings.has("3")'));

  // 2. 编辑落地 1：迟到试测结果必须被丢弃
  await click(findButton(b.get('state.landings.get("1").root'), '编辑'));
  let resolveProbe;
  b.ctx.intercept = key => key === 'landings/probe' ? new Promise(r => { resolveProbe = r; }) : null;
  findButton(dlg, '测试连通性').click();
  await settle();
  const hostInp = dlg.querySelector('#sec-remote').querySelectorAll('input')[0];
  input(hostInp, '203.0.113.99');
  resolveProbe({ status: 200, body: { ok: true, remote_enabled: true, all_ok: true, nodes: [{ role: 'primary', name: '旧结果', protocol: 'ss', status: 'yes', ms: 10 }], summary: '旧草稿试测结果' } });
  await settle();
  assert.ok(!dlg.textContent.includes('旧草稿试测结果'), '迟到试测结果必须被丢弃');
  b.ctx.intercept = null;
  b.ctx.closeOverlay(true);
});

await test('代理服务卡片故障转移条支持切回主落地（services/failover-switch）', async () => {
  const b = await boot();
  b.fixture.data.node.anytls.landing_id = '1';
  b.fixture.data.node.anytls.failover_ids = ['2'];
  b.fixture.data.node.anytls.failover_state = {
    landing_id: 'svc-anytls', active_tag: 'landing-out-2', active_id: '2', active_name: '备用线路',
    failed_over: true, all_down: false, last_check: 1795860000,
    nodes: [
      { id: '1', name: '远端出口', tag: 'landing-out-1', healthy: false, checked: true, delay_ms: 0 },
      { id: '2', name: '备用线路', tag: 'landing-out-2', healthy: true, checked: true, delay_ms: 42 },
    ],
  };
  b.fixture.syncNodes();
  await b.tab('nodes', { refresh: true });
  const first = b.get('state.services.get("anytls")');
  assert.match(first.root.textContent, /已转移 → 备用线路/);
  assert.match(first.failoverBar.textContent, /当前出口：备用线路 · 42 ms/);
  await click(findButton(first.failoverBar, '切回主落地'));
  assert.deepEqual(b.posts.at(-1), { key: 'services/failover-switch', body: { id: 'anytls', target: 'landing-out-1' } });
});

await test('parseRemoteURI 覆盖 SIP002/Legacy SS、UTF-8 密码及 IPv6 SOCKS5', async () => {
  const b = await boot();
  const legacySS = 'ss://' + Buffer.from('2022-blake3-aes-128-gcm:AAAAAAAAAAAAAAAAAAAAAA==@203.0.113.50:8388').toString('base64') + '#Legacy';
  assert.deepEqual({ ...b.ctx.parseRemoteURI(legacySS) }, { type: 'ss', host: '203.0.113.50', port: 8388, method: '2022-blake3-aes-128-gcm', password: 'AAAAAAAAAAAAAAAAAAAAAA==', name: 'Legacy' });
  const utf8SS = 'ss://' + Buffer.from('aes-256-gcm:中文密码!@#').toString('base64url') + '@203.0.113.50:8388#UTF8';
  assert.equal(b.ctx.parseRemoteURI(utf8SS).password, '中文密码!@#');
  const r2 = b.ctx.parseRemoteURI('socks5://u%3A1:p%232@[2001:db8::1]:1080#V6');
  assert.deepEqual({ ...r2 }, { type: 'socks', host: '2001:db8::1', port: 1080, user: 'u:1', password: 'p#2', name: 'V6' });
  assert.throws(() => b.ctx.parseRemoteURI('vmess://invalid'), /仅支持 ss:\/\/ 或 socks5:\/\//);
});

// ==================== 4. 面板与证书三子选项卡 ====================

await test('面板访问/网络分选项卡独立保存、校验 URL/端口、IP 迟到保护与改账号重登', async () => {
  const b = await boot();
  b.fixture.data.settings.server_ip = '';
  b.fixture.data.settings.caddy_enable = 'false';
  await b.tab('panel', { subTab: 'access' });

  input(b.document.querySelector('#s_url_path'), '/bad?x=1');
  await click(findButton(b.document.querySelector('#sec-access'), '保存访问设置'));
  assert.equal(b.posts.length, 0);
  assert.match(b.document.querySelector('#toast').textContent, /URL 路径/);
  input(b.document.querySelector('#s_url_path'), '/fixture01/');

  input(b.document.querySelector('#s_panel_port'), 70000);
  await click(findButton(b.document.querySelector('#sec-access'), '保存访问设置'));
  assert.equal(b.posts.length, 0);
  input(b.document.querySelector('#s_panel_port'), 23456);

  // 切到「网络与伪装」选项卡测试 IP 迟到不覆盖手工输入
  await click(findTab(b.document, 'network'));
  let resolveIP;
  b.ctx.intercept = key => key === 'detect-public-ip' ? new Promise(r => { resolveIP = r; }) : null;
  findButton(b.document.querySelector('#sec-network'), '自动检测').click();
  await settle();
  input(b.document.querySelector('#s_server_ip'), '203.0.113.88');
  resolveIP({ status: 200, body: { ok: true, ip: '203.0.113.7' } });
  await settle();
  assert.equal(b.document.querySelector('#s_server_ip').value, '203.0.113.88');
  b.ctx.intercept = null;
  await click(findButton(b.document.querySelector('#sec-network'), '保存网络设置'));
  assert.deepEqual(b.posts.at(-1).body, { server_ip: '203.0.113.88' });

  // 切回访问设置改账号触发重登
  await click(findTab(b.document, 'access'));
  input(b.document.querySelector('#s_admin_user'), 'ops_admin');
  await click(findButton(b.document.querySelector('#sec-access'), '保存访问设置'));
  assert.equal(b.document.querySelector('#login').hidden, false);
});

await test('TLS 证书弹窗展示 Docker 同步脚本（Bash 语法安全），manual 切换保护正确', async () => {
  const b = await boot({ docker: true, certMode: 'manual', dynu: 'none' });
  await b.tab('panel', { subTab: 'cert' });
  const btn = b.document.querySelector('#dockerSyncScriptBtn');
  assert.ok(btn && !btn.hidden);
  await click(btn);
  const dlg = b.document.querySelector('#modalDialog');
  assert.equal(dlg.open, true);
  assert.match(dlg.textContent, /ansgo-docker-sync-manual-cert/);
  b.ctx.closeOverlay(true);

  const path = "/etc/your-domain.com/a'quoted\nANSGO_SYNC_EOF\n$(touch /tmp/should-not-exist)";
  for (const text of [b.ctx.dockerManualSyncScript(path, '/etc/key.pem'), b.ctx.dockerManualCronInstallScript(path, '/etc/key.pem')]) {
    const r = spawnSync('/bin/bash', ['-n'], { input: text, encoding: 'utf8' });
    assert.equal(r.status, 0, r.stderr);
  }
});

// ==================== 5. 系统维护：防火墙管理、升级、提醒、迁移与日志 ====================

await test('裸金属防火墙管理：端口对账、一键同步、编辑来源 IP 白名单、就近校验与 SSH 保护', async () => {
  const b = await boot();
  await b.tab('system', { subTab: 'firewall' });
  const fwRoot = b.document.querySelector('#sec-firewall');
  const dlg = b.document.querySelector('#modalDialog');

  // 初始夹具故意缺少 Shadowsocks 23457/udp
  assert.match(fwRoot.textContent, /UFW.*1 个待处理.*缺少 UDP/);
  assert.match(fwRoot.textContent, /受保护/);

  // 一键同步全部所需端口 -> 缺失归零
  await click(findButton(fwRoot, '一键同步全部所需端口'));
  assert.equal(b.posts.at(-1).key, 'firewall/sync');
  assert.match(fwRoot.textContent, /已放行/);
  assert.ok(!fwRoot.textContent.includes('缺少 UDP'));

  // 编辑非受保护端口（AnyTLS :23458）来源 IP 白名单 -> 先校验非法 IP（就近显示在 textarea 旁），再填入当前 IP 并保存
  const editSrcBtns = fwRoot.querySelectorAll('button').filter(btn => btn.textContent.trim() === '编辑来源');
  assert.ok(editSrcBtns.length >= 1);
  // 找到 AnyTLS 23458 行的「编辑来源」按钮
  const anytlsRow = fwRoot.querySelectorAll('tr').find(tr => tr.textContent.includes(':23458'));
  assert.ok(anytlsRow);
  await click(findButton(anytlsRow, '编辑来源'));
  assert.equal(dlg.open, true);
  const modeSel = dlg.querySelectorAll('select')[1];
  change(modeSel, 'custom');
  const srcTa = dlg.querySelector('textarea');
  input(srcTa, 'bad-ip-entry');
  await click(findButton(dlg, '保存来源策略'));
  assert.equal(dlg.open, true, '非法来源 IP 须被拦截');
  assert.equal(srcTa.getAttribute('aria-invalid'), 'true');
  assert.match(srcTa.parentNode.nextElementSibling.textContent, /来源 IP 格式无效/);

  // 清空并点击「填入当前访问 IP」+ 追加 CIDR
  await click(findButton(dlg, '清空列表'));
  await click(findButton(dlg, '填入当前访问 IP (198.51.100.42)'));
  assert.equal(srcTa.value, '198.51.100.42');
  input(srcTa, '198.51.100.42\n203.0.113.0/24');
  await click(findButton(dlg, '保存来源策略'));
  assert.equal(dlg.open, false);
  assert.deepEqual(b.posts.at(-1), {
    key: 'firewall/rule',
    body: { action: 'set', port: 23458, proto: 'tcp', comment: 'ansgo', sources: ['198.51.100.42', '203.0.113.0/24'] },
  });
  assert.match(fwRoot.textContent, /仅限 IP.*198\.51\.100\.42/);

  // 弹窗手动放行自定义端口（全部来源）
  await click(findButton(fwRoot, '+ 手动放行端口'));
  assert.equal(dlg.open, true);
  input(dlg.querySelector('input[type="number"]'), 29999);
  change(dlg.querySelector('select'), 'both');
  await click(findButton(dlg, '立即放行'));
  assert.equal(dlg.open, false);
  assert.deepEqual(b.posts.at(-1), { key: 'firewall/rule', body: { action: 'allow', port: 29999, proto: 'both', comment: 'ansgo' } });
  assert.match(fwRoot.textContent, /29999/);

  // 弹窗查看原始防火墙规则
  await click(findButton(fwRoot, '查看原始规则'));
  assert.equal(dlg.open, true);
  assert.match(dlg.textContent, /Status: active/);
  b.ctx.closeOverlay(true);

  // 保存防火墙自动同步策略
  change(b.document.querySelector('#fw_auto_cleanup'), 'false');
  await click(findButton(fwRoot, '保存防火墙策略'));
  assert.deepEqual(b.posts.at(-1), { key: 'firewall/settings', body: { auto_sync: true, auto_cleanup: false } });
});

await test('Docker 模式防火墙管理支持编辑端口来源策略并即时刷新 4 套宿主机命令，不显示裸金属自动同步表单', async () => {
  const b = await boot({ docker: true });
  await b.tab('system', { subTab: 'firewall' });
  const fwRoot = b.document.querySelector('#sec-firewall');
  const dlg = b.document.querySelector('#modalDialog');
  assert.match(fwRoot.textContent, /Docker 宿主机网络.*宿主机防火墙放行命令.*ufw allow/);
  assert.equal(fwRoot.querySelector('#fw_auto_sync'), null);

  // Docker 下也可为非受保护端口设置允许来源 IP，宿主机命令立即切换为带 from <IP> 的精确规则
  const anytlsRow = fwRoot.querySelectorAll('tr').find(tr => tr.textContent.includes(':23458'));
  await click(findButton(anytlsRow, '编辑来源'));
  change(dlg.querySelectorAll('select')[1], 'custom');
  input(dlg.querySelector('textarea'), '198.51.100.42');
  await click(findButton(dlg, '保存来源策略'));
  assert.equal(dlg.open, false);
  assert.match(fwRoot.textContent, /ufw allow proto tcp from 198\.51\.100\.42 to any port 23458/);
});

await test('系统维护：资源清理、更新检查与升级轮询、提醒历史弹窗、导入导出与日志过滤', async () => {
  const b = await boot();
  await b.tab('system', { subTab: 'upgrade' });
  const upg = b.document.querySelector('#sec-upgrade');
  for (const text of ['物理内存', 'Journal', '配置备份', '64M']) assert.ok(upg.textContent.includes(text));
  await click(findButton(upg, '一键清理空间'));
  assert.match(upg.textContent, /已释放 22\.0 MB/);

  // 消息提醒 + 历史弹窗
  await click(findTab(b.document, 'notify'));
  const notifyRoot = b.document.querySelector('#sec-notify');
  await click(findButton(notifyRoot, '查看历史记录 (1)'));
  assert.equal(b.document.querySelector('#modalDialog').open, true);
  assert.match(b.document.querySelector('#modalDialog').textContent, /落地故障已自动转移/);
  b.ctx.closeOverlay(true);
  change(b.document.querySelector('#n_email_enabled'), 'true');
  input(b.document.querySelector('#n_smtp_pass'), 'fake-smtp-secret');
  await click(findButton(notifyRoot, '保存提醒配置'));
  assert.equal(b.posts.at(-1).key, 'notify');
  assert.equal(b.posts.at(-1).body.email_enabled, true);

  // 迁移与恢复：导出/导入模式切换 + 解析/预检
  await click(findTab(b.document, 'transfer'));
  const trRoot = b.document.querySelector('#sec-transfer');
  await click(findButton(trRoot, '复制 JSON'));
  const bundleText = b.copies.at(-1);
  assert.equal(JSON.parse(bundleText).format, 'ansgo-config-bundle');
  await click(findButton(trRoot, '导入与一键恢复'));
  assert.equal(b.document.querySelector('#transferImportCard').hidden, false);
  assert.equal(b.document.querySelector('#transferExportCard').hidden, true);
  input(b.document.querySelector('#importJsonText'), bundleText);
  await click(findButton(trRoot, '解析配置包'));
  await click(findButton(trRoot, '预检变更'));
  assert.match(trRoot.textContent, /预检通过/);

  // 运行日志 + 关键词过滤
  await click(findTab(b.document, 'logs'));
  const logRoot = b.document.querySelector('#sec-logs');
  await click(findButton(logRoot, '刷新日志'));
  assert.match(logRoot.textContent, /AnyTLS inbound ready/);
  input(logRoot.querySelector('.search-input'), 'caddy');
  assert.match(logRoot.textContent, /TLS certificate loaded/);
  assert.ok(!logRoot.textContent.includes('AnyTLS inbound ready'));
});

// ==================== 6. 安全、认证、竞态与主题 ====================

await test('恶意 XSS 字符串在所有页面与弹窗中仅作纯文本，零标签注入', async () => {
  const b = await boot(), hostile = '<img onerror="alert(1)" src=x>\'" `${alert(2)}` & <svg/onload=alert(3)>';
  b.fixture.data.node.anytls.password = hostile;
  b.fixture.data.landings.landings[0].name = hostile;
  b.fixture.data.settings.panel_title = hostile;
  b.fixture.data.logs.logs = hostile;
  for (const tab of ['nodes', 'panel', 'system']) {
    await b.tab(tab);
    assert.equal(b.document.querySelector('#content').querySelectorAll('img').length, 0);
  }
  await b.tab('nodes', { subTab: 'landings' });
  assert.ok(b.document.querySelector('#sec-landings').textContent.includes(hostile));
  assert.equal(b.document.querySelector('#sec-landings').querySelectorAll('img').length, 0);
});

await test('401 登出与旧会话迟到 401 隔离；默认跟随系统主题与三态切换', async () => {
  assert.doesNotMatch(html, /<html[^>]+data-theme=/);
  assert.match(html, /@media\s*\(prefers-color-scheme:\s*light\)/);
  assert.match(html, /\.content:focus-visible\{outline:none\}/);
  assert.doesNotMatch(html, /animation:appear|@keyframes appear/);

  const bl = await boot({ systemLight: true });
  assert.equal(bl.document.documentElement.getAttribute('data-theme'), 'light');
  assert.equal(bl.document.documentElement.getAttribute('data-theme-mode'), 'system');
  bl.setSystemLight(false);
  assert.equal(bl.document.documentElement.getAttribute('data-theme'), 'dark');
  bl.ctx.toggleTheme();
  assert.equal(bl.storage.get('ansgo_theme'), 'light');

  // 旧会话迟到 401 不踢出新登录会话
  let resolveStale401;
  bl.ctx.intercept = key => key === 'logs' ? new Promise(r => { resolveStale401 = r; }) : null;
  const staleP = bl.ctx.api('api/logs', { quiet: true }).catch(e => e);
  await settle();
  bl.ctx.intercept = key => key === 'node' ? { status: 401, body: { error: 'unauthorized' } } : null;
  await assert.rejects(bl.ctx.api('api/node'), /会话已过期/);
  bl.ctx.intercept = null;
  await bl.ctx.doLogin(); await settle();
  resolveStale401({ status: 401, body: { error: 'stale' } });
  const err = await staleP;
  assert.equal(err.staleAuth, true);
  assert.equal(bl.document.querySelector('#app').hidden, false);
});

await test('升级草稿保护、版本防循环、排序按钮/失败重载、纯出站零端口与旧入站兼容', async () => {
  const b = await boot();

  // 1. 升级成功但用户正在编辑弹窗草稿时，不覆盖弹窗、改为顶部非阻塞版本横幅
  await click(findButton(b.document.querySelector('#sec-services'), '+ 新增代理服务'));
  const dlg = b.document.querySelector('#modalDialog');
  assert.equal(dlg.open, true);
  input(dlg.querySelector('input[type="text"]'), '未保存草稿');
  const st = b.get('state');
  st.upgrading = true;
  st.upgradeSeen = true;
  b.ctx.intercept = key => {
    if (key === 'system/upgrade-status') return { status: 200, body: { running: false, result: 'success', log: 'done' } };
    if (key === 'auth') return { status: 200, body: { authed: true, user: 'admin', version: '1.13.0' } };
    if (key === 'system/info') return { status: 500, body: { error: 'transient' } };
    return null;
  };
  await b.ctx.pollUpgrade();
  await settle();
  assert.equal(dlg.open, true, '有草稿弹窗时升级完成绝不强制替换弹窗');
  assert.match(dlg.textContent, /新增代理服务/);
  const banner = b.document.querySelector('#uiVersionBanner');
  assert.equal(banner.hidden, false);
  assert.match(banner.textContent, /1\.13\.0.*先保存/);
  b.ctx.intercept = null;
  b.ctx.closeOverlay(true);

  // 2. 反向代理缓存旧 HTML 防循环：自动刷新达到上限后显示手动刷新横幅而非无限弹窗
  st.uiVersion = '1.12.0';
  b.session.set('ansgo_ui_reload_ver', '1.13.0');
  b.session.set('ansgo_ui_reload_cnt', '1');
  const triggered = b.ctx.checkUIVersionMismatch('1.13.0', { allowAutoOverlay: true });
  assert.equal(triggered, false);
  assert.equal(dlg.open, false);
  assert.match(banner.textContent, /反向代理或浏览器缓存/);

  // 3. 会话过期且存在未保存表单时重新登录，先恢复 #app 再提示刷新，避免卡在隐藏态
  await b.tab('panel', { subTab: 'access' });
  const titleInput = b.document.querySelector('#sec-access').querySelector('input');
  input(titleInput, '草稿标题');
  b.ctx.showLogin(true);
  b.ctx.intercept = key => key === 'auth' ? { status: 200, body: { authed: true, user: 'admin', version: '1.14.0' } } : null;
  await b.ctx.doLogin();
  await settle();
  assert.equal(b.document.querySelector('#app').hidden, false, '重登录后必须恢复 #app 以便取回草稿');
  assert.equal(banner.hidden, false);
  b.ctx.intercept = null;

  // 4. 单点 ↑/↓ 按钮排序 + 失败时从服务端重载权威状态（不复活已删除服务）
  await b.tab('nodes', { force: true });
  const svcList = b.document.querySelector('#serviceList');
  const firstDown = svcList.querySelectorAll('.reorder-down')[0];
  assert.ok(firstDown && !firstDown.disabled);
  await click(firstDown);
  assert.deepEqual([...b.get('state.serviceList.map(x => x.id)')].slice(0, 2), ['naive', 'anytls']);

  // 排序进行中并发删除服务 + 排序失败 -> 重载服务端状态，不复活已删除服务
  let resolveSlow;
  b.ctx.intercept = key => key === 'services/reorder' ? new Promise(r => { resolveSlow = r; }) : null;
  const secondDown = b.document.querySelector('#serviceList').querySelectorAll('.reorder-down')[0];
  secondDown.click();
  await settle();
  assert.ok(resolveSlow);
  assert.equal(b.fixture.request('services/delete', 'POST', { id: 'anytls' }).status, 200);
  b.ctx.removeServiceFromState('anytls');
  b.ctx.intercept = null;
  resolveSlow({ status: 500, body: { error: 'boom' } });
  await settle();
  assert.ok(!b.get('state.serviceList.some(x => x.id === "anytls")'), '排序失败重载不应复活已删除服务');

  // 5. 未配置远端的纯出站落地 health 诊断不显示 :0；最后一个服务解绑后清空绑定提示
  const box = b.ctx.buildHealthDiagnosticBox({
    ok: true, target: 'landing-1', enabled: false, port: '0', port_listening: 'no', tcp_connect: 'no',
    pure_outbound: true, landing_remote: 'skip', summary: '落地节点未启用远端出口',
  });
  assert.ok(!box.textContent.includes(':0'), '纯出站无远端落地不应显示 :0');
  st.landingList[0].used_by = [{ id: 'ghost', name: '旧服务', role: 'primary' }];
  assert.deepEqual([...b.ctx.landingUsedByList(st.landingList[0])], [], '已加载服务列表时不再回退陈旧 used_by');

  // 6. 兼容旧入站落地（enabled=true && port>0）在视图中保留旧入站徽标与 URI 操作
  const legacyCard = b.ctx.renderLandingRow({
    id: '9', name: '旧兼容落地', enabled: true, port: 31009, uri: 'anytls://pw@203.0.113.7:31009#legacy',
    remote_enabled: true, remote_type: 'socks', remote_socks: { host: '203.0.113.9', port: 1080, user: 'u', password: 'p' },
  }, st.nodesCtx);
  assert.match(legacyCard.root.textContent, /旧入站 :31009/);
  assert.ok(findButton(legacyCard.root, '复制 URI'));

  // 7. 会话过期暂存弹窗草稿并在重登录后恢复，不被新版自动刷新覆盖
  await click(findButton(b.document.querySelector('#sec-services'), '+ 新增代理服务'));
  assert.equal(dlg.open, true);
  input(dlg.querySelector('input'), '弹窗暂存草稿');
  b.ctx.showLogin(true);
  assert.equal(st.suspendedModal, true);
  b.ctx.intercept = key => key === 'auth' ? { status: 200, body: { authed: true, user: 'admin', version: '1.15.0' } } : null;
  await b.ctx.doLogin();
  await settle();
  assert.equal(dlg.open, true, '重登录后应恢复被暂存的编辑弹窗');
  assert.equal(dlg.querySelector('input').value, '弹窗暂存草稿');
  assert.equal(banner.hidden, false);
  b.ctx.intercept = null;
  b.ctx.closeOverlay(true);

  // 8. sessionStorage 不可用时不触发无限自动刷新；切换页面不累积断开的拖拽回调；排序失败且离线重载失败时恢复原序
  const origSS = b.ctx.sessionStorage;
  b.ctx.sessionStorage = { getItem() { throw new Error('blocked'); }, setItem() { throw new Error('blocked'); }, removeItem() { throw new Error('blocked'); } };
  st.uiVersion = '1.12.0';
  assert.equal(b.ctx.checkUIVersionMismatch('1.16.0', { allowAutoOverlay: true }), false);
  assert.equal(dlg.open, false);
  b.ctx.sessionStorage = origSS;

  for (let i = 0; i < 6; i++) {
    await b.tab('panel', { force: true });
    await b.tab('nodes', { force: true });
  }
  assert.ok(st.activeDragCancels.size <= 2, '断开的拖拽回调应自动清理，避免内存累积: ' + st.activeDragCancels.size);

  const beforeFailIDs = [...b.get('state.serviceList.map(x => x.id)')];
  b.ctx.intercept = key => (key === 'services/reorder' || key === 'dashboard' || key === 'node' || key === 'landings')
    ? { status: 500, body: { error: 'offline' } } : null;
  const dnBtn = b.document.querySelector('#serviceList').querySelectorAll('.reorder-down')[0];
  await click(dnBtn);
  b.ctx.intercept = null;
  assert.deepEqual([...b.get('state.serviceList.map(x => x.id)')], beforeFailIDs, '排序及重载均失败时应恢复原顺序');
});

console.log(`ALL ${passed} UI TESTS PASSED`);
