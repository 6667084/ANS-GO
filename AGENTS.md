# AGENTS.md — ANS-GO 工程规范与唯一事实来源

> 本文件面向所有 AI Agent 与项目维护者，是 ANS-GO 仓库的**唯一工程事实来源**。
> 用户侧安装、升级、常用命令与排障教程以 [`README.md`](./README.md) 为准；历史版本变更见 [`docs/`](./docs/) 与 GitHub Releases。

---

## 1. 项目概况与当前基线

| 项 | 值 |
|---|---|
| 项目名称 | **ANS-GO**（低配 VPS 多协议代理与 Go Web 管理面板） |
| 仓库与分支 | `https://github.com/6667084/ANS-GO`（公开仓库，默认分支 `main`） |
| 容器镜像 | `ghcr.io/6667084/ansgo`（多架构 `linux/amd64` + `linux/arm64`，tag `:latest` 与 `:vX.Y.Z`） |
| 当前已发布版本 | **v1.13.0**（Release 含 6 项二进制资产 + `SHA256SUMS`，共 7 个文件；双架构镜像齐全） |
| 运行与构建基线 | `Go 1.27.4`（Docker / CI 使用 `golang:1.27-alpine`，`CGO_ENABLED=0`，`modernc.org/sqlite v1.63.0`，`golang.org/x/crypto v0.59.0`）、`sing-box 1.14.6`、`caddy-naive`（复用 `v1.5.16` 预编译二进制）、Debian `bookworm-slim`、`acme.sh` |
| 技术栈 | Go（纯静态 `CGO_ENABLED=0`，`//go:embed` 单文件原生 HTML/JS 前端）、Python 3（配置生成与迁移）、Bash（安装/升级/离线运维）、systemd、Docker Compose v2 |
| 沟通语言 | 默认简体中文；代码标识、路径与命令保持英文 |

---

## 2. 核心架构与数据契约

### 2.1 双轨部署形态
- **裸金属（LXC / 256MB+ 低配推荐）**：`install.sh` 直装，systemd 分别管理 `ansgo-panel`、`sing-box`、`caddy` 三服务；三服务均通过带指纹的 `/etc/systemd/system/<unit>.service.d/10-ansgo-limits.conf` 施加 cgroup 资源限制（用户手改不覆盖）。
- **Docker 一体化（KVM / 资源充裕推荐）**：`install.sh --docker`，compose 目录固定为 `/etc/ansgo-docker`，容器名固定为 `ansgo`，以 `host` 网络 + 容器内 systemd 运行全套。配置、密钥、证书、ACME 状态与日常备份（`ansgo_backup:/etc/ansgo-backup`）均持久化于命名卷。

### 2.2 三进程解耦与共享证书
- **面板优先 + 按需/按参启用**：未指定任何代理服务参数时，`install.sh` 仅安装面板、证书与 `:443` 伪装站（`--no-caddy` 时让位于 nginx/宝塔），各代理服务在面板按需启停；若安装时通过命令行显式配置了服务端口/凭证或传入 `--services`，则自动启用并启动对应服务。未显式指定的端口在 `10000-65535` 随机生成；安装支持 `--node-info`（兼容 `--node-name`/`--panel-title`），完成后（含首次 ACME 失败走自签降级启动场景）直接输出面板地址与首次凭证。
- **进程职责**：
  - `ansgo-panel`：Go Web 管理面板（配置 `/etc/ansgo/panel.json`，密钥 `/etc/ansgo/secrets.env`，会话/登录锁定 SQLite `/etc/ansgo/sessions.db`，启用 WAL + 按需 gzip 压缩）；前端默认跟随系统主题（`system` / `light` / `dark` 三态循环），代理服务与落地节点均支持「图标 / 列表 / 分栏」三视图切换与自定义拖拽/键盘/按钮排序，通过 `<meta name="ansgo-ui-version">` 与 `X-ANSGO-Version` 自动检测升级版本偏移并在保障未保存草稿的前提下触发安全刷新。
  - `sing-box`（`1.14.6`）：承载多端口 Shadowsocks-2022、AnyTLS、SOCKS5（强制鉴权）及 `landings[]` 多落地入站/出站；无任何启用入站时不运行；出站统一配置 `connect_timeout: 5s` 与 TCP keepalive。
  - `caddy`（`klzgrad/forwardproxy` naive 分支）：承载 `:80` 跳转、`:443` 伪装反代（`--no-caddy` 时关闭）及多个独立端口的 NaiveProxy 实例。`Caddyfile` 始终启用 `admin off` 与 `auto_https off`，变更或续期必须 `restart` 而非 `reload`；NaiveProxy 站点块必须用 `route {}` 包裹确保 `forward_proxy` 排在 `reverse_proxy` 之前。
- **多端口代理服务模型（`services_schema: 1`）**：`panel.json` 的 `services[]`（上限 64 条，空数组显式序列化为 `[]` 不省略）与 `service_next_id` 支持同协议或不同协议配置多个独立端口实例；4 个默认槽位沿用固定 ID（`anytls`/`naive`/`ss`/`socks`）与原有密钥名以保持向后兼容，新增实例使用递增数字 ID 与 `SVC_<id>_*` 密钥，顶层 `ss_port`/`svc_ss_enabled` 等字段按严格稳定 ID 双向镜像同步（不随展示排序漂移）；全部代理服务（含默认 4 槽位）均支持经 `POST /api/services/delete` 彻底删除并同步清理对应 `secrets.env` 密钥；`sing-box` 承载的代理服务（`anytls`/`ss`/`socks`）支持直接配置 `landing_id`（主出口落地）与有序 `failover_ids[]`（兜底落地，上限 16 个，支持 `direct` 与 BFS 级联），`naive` 由 `caddy` 承载固定直连；API 路由为 `GET/POST /api/services`、`/api/services/{update,delete,regen,reorder,failover-switch}`，`POST /api/health` 与 `POST /api/service` 支持 `target: "svc-<id>"`。
- **裸金属防火墙管理与来源 IP 控制（`deploy/panel/firewall.go`）**：自动识别 `ufw`、`firewalld`（含 rich rules）、`nftables`（含 `ip`/`ip6 saddr`）、`iptables`/`ip6tables`（含 `-s`）与 `none`（Docker 形态支持编辑端口来源策略并实时生成 4 套宿主机放行命令）；仅操作 `ALLOW`/`ACCEPT` 放行规则（严禁写入 `DROP`/`REJECT` 或修改默认策略），强制保护 SSH（自动解析 `sshd_config`）与当前 `panel_port`（禁止删除或限制来源 IP）。非受保护服务端口与用户自定义端口支持配置 IPv4/IPv6 与 CIDR 白名单（持久化于 `panel.json` 的 `firewall_policies[]`，遵循先增新规则再删旧规则防瞬断，支持单条规则按 `rule_id` 精确移除）。默认开启 `firewall_auto_sync`（变更端口时自动迁移来源白名单并按策略放行），可选开启 `firewall_auto_cleanup` 回收旧端口；路由为 `GET /api/firewall`、`POST /api/firewall/{sync,rule,settings}`，`POST /api/health` 同步核验端口防火墙放行状态与来源限制。
- **证书模式（二选一）**：`panel.json` 的 `cert_mode` 控制 `acme`（acme.sh + Dynu DNS-01，仅使用 Dynu API Key `dns_dynukey.sh`，已清理历史 OAuth2 备用认证，写入 `/etc/ssl/ansgo/`）或 `manual`（引用用户已有证书；Docker manual 经宿主机同步到 `/etc/ansgo-docker/manual-certs` 只读挂载至容器 `/host/manual-certs`，由 `ansgo-sync-manual-cert` 校验并原子复制到 `/etc/ssl/ansgo/`）。Docker 已有部署遇证书过期或 ACME 暂失败时记录 `EXPIRED` 状态并降级启动以防重启死循环，首次安装仍严格拒绝无效/过期证书。

### 2.3 纯出站落地节点（`landings_schema: 4`）、代理服务直选落地与全链路检测
- **物理约束**：`caddy` 与 `sing-box` 进程隔离，**NaiveProxy 恒走 direct，不参与远端落地**；`sing-box` 承载的 `anytls`/`ss`/`socks` 代理服务均可直接绑定主落地与兜底落地。
- **数据结构、单一配置源与无感升级迁移**：`panel.json` 保存 `landings_schema: 4`、`landing_next_id`（单调递增，删除不回收）与 `landings[]`（上限 64 条，支持经 `POST /api/landings/reorder` 零重启自定义排序）。每条落地节点仅定义名称与远端协议（`remote_type: "ss" | "socks"`，独立保存 `remote_ss` / `remote_socks` 双草稿，切换不丢另一套草稿，前端支持 `ss://` / `socks5://` URI 一键解析填入与就近校验提示），默认以纯出站形态存储（`enabled: false, port: 0`，无需生成冗余入站密钥，健康检测返回 `pure_outbound: true`）。主出口落地与有序兜底列表（`failover_ids[]`，上限 16 个，支持多跳 BFS 级联、互备防环与 `direct` 兜底）统一在代理服务中直接选择，避免二次重复配置；被代理服务引用中的落地禁止删除。存量部署升级启动时，Go 面板在校验容量上限与完整级联链的前提下将旧版启用入站的独立落地平滑迁入 `services[]`（完整保留原端口、AnyTLS 密码/UUID 与兜底链，失败完整回滚），原落地条目转为纯出站落地并兼容旧 API/生成器。
- **无痛故障转移与全链路运行检测**：存在启用故障转移的代理服务（`svc-failover-<id>`）或历史落地（`landing-failover-<id>`）时，`ansgo-genconf` 按需生成 `selector` 出站组（`interrupt_exist_connections: false`）与仅限回环的 `experimental.clash_api`（`127.0.0.1:<singbox_api_port>` + `SINGBOX_API_SECRET`，纳入端口冲突检查）。`deploy/panel/failover.go` 复用 `sing-box` 自身进程每 15s 并发探活（单周期按出站 tag 共享探测缓存避免重复探测），连续失败 2 次自动零重启热切备节点，连续恢复 3 次平滑回切。`POST /api/health` 检测代理服务或落地节点时并发探测本机入站（优先纯 Go `/proc/net/tcp{,6}` 监听检查）、主节点与全部备用节点并返回 `landing_nodes[]`；SOCKS5 远端采用纯 Go RFC 1928/1929 协议级鉴权与代理连通性探测，临时 SS 子进程探测受并发上限（≤2）保护；另提供无副作用保存前草稿预检测接口 `POST /api/landings/probe`。
- **密钥与只读生成**：落地凭证为 `secrets.env` 中的 `LANDING_<id>_PASS` / `LANDING_<id>_UUID`（故障转移另按需生成 `SINGBOX_API_SECRET`）。`ansgo-genconf` 严格**只读源配置、不回写 `panel.json`**，在生成 `/etc/sing-box/config.json` 与 `/etc/caddy/Caddyfile` 后分别执行 `sing-box check` / `caddy validate`，校验通过后以 `0600` 原子替换，失败立即回滚。
- **后台提醒（`deploy/panel/notify.go`）**：配置存于 `panel.json` 的 `notify` 字段（`0600`），支持 Telegram Bot 与邮箱 SMTP（465 SSL / 587 STARTTLS，PLAIN/LOGIN）；覆盖故障转移/恢复、核心服务异常、证书临期、登录锁定与升级结果。GET 接口仅返回 `has_tg_token` / `has_smtp_pass` 布尔，不回传明文；最近 50 条记录存于 SQLite `notify_logs` 表。
- **配置与节点导入导出（`deploy/panel/transfer.go`）**：面向迁移与重装一键恢复，提供 `GET /api/config/overview`（不暴露明文凭据）、`POST /api/config/export`（`Cache-Control: no-store`，支持全选或按模块/单个服务/单个落地精选导出 `ansgo-config-bundle` v1 JSON、可选脱敏模式与启用节点 URI 清单）与 `POST /api/config/import`（独立 2MB 请求体上限，支持 `replace` 覆盖恢复 / `merge` 增量合并、`dry_run` 预检、`auto_resolve_ports` 端口冲突避让、故障转移 ID 自动重映射、证书安全保护与全事务回滚）。

### 2.4 资源、日志、备份与升级边界
- **日志与网络调优**：`/var/log/ansgo/` 单文件超 1MB 保留末尾 256KB；journald 由 `/etc/systemd/journald.conf.d/60-ansgo.conf` 约束（≤50MB、14 天）；Docker 日志 `json-file` 轮转 `10m × 3`（compose 默认不设硬 `cpus` 配额以避免多核 CFS 节流尾延迟，保留 `cpu_shares: 512` 与内存/PID 约束）；内核调优在 `/etc/sysctl.d/99-ansgo-tune.conf`（带内容指纹自动升级且保留用户手改，自动加载 `tcp_bbr`、启用 `tcp_notsent_lowat=16384` 与按内存自适应 socket 缓冲区，裸金属/Docker 宿主机/落地机统一生效）。
- **备份**：`/etc/ansgo-backup/<CATEGORY>-<TIMESTAMP>[-n].tar.gz`（含 `manifest.json`），每类默认保留 5 份（升级类最多 2 份），总量上限 200MB。Docker 容器内日常备份在命名卷 `ansgo_backup`，与宿主机 `/etc/ansgo-backup/docker-*.tar.gz` 升级回滚归档区分。
- **升级**：`deploy/upgrade.sh` 统一处理裸金属与 Docker 升级（支持 `--ver`、`--latest`、`--auto`、`--yes`），遵循「暂存下载 → SHA256 校验 → 备份 → 切换 → 健康验证 → 失败自动回滚」；Docker 升级支持直接接管 `Restarting` / `Exited` 容器并在回滚前输出容器诊断日志；面板「系统维护」页（`/api/system/*`）复用同一升级器，周度自动升级 `ansgo-autoupgrade.timer` 默认关闭。

---

## 3. 仓库结构与关键文件导航

| 路径 | 职责 |
|---|---|
| `install.sh` | 一键安装（裸金属 / Docker / 落地机）、卸载与 `--purge` 彻底清理 |
| `deploy/upgrade.sh` | 裸金属 / Docker 统一可恢复升级器 |
| `deploy/ansgo-admin` | 零依赖 Bash 离线管理工具（状态、节点、改密、重启、证书、备份、恢复、清理、升级） |
| `deploy/ansgo-genconf` | Python 配置生成器（只读源配置 + `sing-box check` / `caddy validate` 预检回滚） |
| `deploy/ansgo-limits` | 资源配额、日志裁剪、备份保留与配置迁移共享库 |
| `deploy/ansgo-cert-issue.sh` / `ansgo-cert-reload` / `ansgo-sync-manual-cert` / `dns_dynukey.sh` | ACME 签发（Dynu API Key 钩子）、证书重载与 Docker 手动证书同步 |
| `deploy/ansgo-landing.sh` | 独立 Shadowsocks 落地机安装脚本 |
| `deploy/ansgo-panel.service`、`deploy/systemd/` | `ansgo-panel`、`caddy`、`sing-box` 及 `ansgo-autoupgrade.{service,timer}` unit 文件 |
| `deploy/Dockerfile.allinone`、`deploy/docker-compose.yml`、`deploy/docker/entrypoint.sh` | Docker 一体化镜像、编排模板与容器启动入口 |
| `deploy/panel/` | Go 面板源码（`main.go`、`handlers.go`、`services.go`、`landings.go`、`failover.go`、`firewall.go`、`notify.go`、`transfer.go`、`runtime.go`、`system.go`、`crypto.go` 及单元测试） |
| `deploy/panel/web/index.html` | 单文件嵌入式前端（`//go:embed`，3 页 ARIA 选项卡 + 原生 `<dialog>` 弹窗工作台；**修改后必须重新编译 Go 二进制 + 浏览器硬刷新**） |
| `scripts/` | 9 套自动化回归测试（Bash / Python / Node 前端 UI 测试） |
| `.github/workflows/docker-publish.yml` | CI 门禁与发版流水线（测试 → 双架构镜像 → 6 项二进制资产 + `SHA256SUMS`） |
| `docs/` | 各版本 Release Notes 与可选运维指南（如 [`docs/ssh-hardening.md`](./docs/ssh-hardening.md)） |

---

## 4. 关键工程不变量（改动前必读）

1. **配置写入必须同步事务化并预检回滚**：严禁 fire-and-forget。所有影响运行的写操作必须遵循 `加互斥锁 → 备份旧状态 → 写配置/密钥 → ansgo-genconf（validate/check）→ systemctl restart → 轮询验证 is-active=active`，任一步失败即完整回滚旧配置与密钥。
2. **端口冲突必须全局跨进程校验**：`caddy`、`sing-box`（含全部 `landings[]`）与 `ansgo-panel` 共享同一网络命名空间（含 Docker `host` 网络），所有监听端口（含 `80`/`443`）必须全局互斥。
3. **SS2022 密钥严格规范化**：`sing-box` 仅接受带 `=` padding 的标准 base64（16 字节对应 `aes-128`，32 字节对应 `aes-256` / `chacha20-poly1305`），Go 后端、生成器与迁移脚本必须统一规范化，不可放行 raw 或 url-safe 格式。
4. **用户输入进入结构化配置必须防注入**：写入 Caddyfile（NaiveProxy 凭证、`disguise_*` URL）、`account.conf`（Dynu 凭证/邮箱）或 URI fragment 的字段必须做严格字符/语法校验并转义，再由生成器预检兜底。
5. **副作用触发用真实变化判断**：表单全量回传字段时，是否重启面板或重载服务必须按 `新值 != 旧值` 判断，绝不可按字段非空判断。
6. **Docker Compose 仅做原文最小化编辑**：严禁用 `docker compose config` 输出覆写用户文件（会展开 `env_file` 凭据并丢失注释与自定义挂载）；升级容器必须 `--force-recreate`；容器内跨重建需保留的目录必须挂载到命名卷。
7. **Shell 脚本防御 `pipefail` 与 `set -u`**：避免在 `set -o pipefail` 下用 `cmd | grep -q`（易触发上游 SIGPIPE 141）；变量紧接全角标点时必须 `${var}` 界定；输出 ANSI 颜色统一用 `printf '%b'` 不用 `echo`。
8. **SSH 兜底提示按部署形态生成**：登录后所有命令提示由统一 helper 按部署形态输出（Docker 前缀 `docker exec [-it] ansgo`）；未鉴权页面（登录页）不暴露部署形态，同时列出两种写法。
9. **前端契约红线**：`deploy/panel/web/index.html` 必须保持零外部依赖、零 `innerHTML`/内联事件处理器、`fetch` 仅使用相对路径、保留 `<title>ANS-GO 管理面板</title>` 供服务端替换，并保持与 `scripts/test-panel-ui.mjs` 兼容。
10. **敏感 API 最小暴露**：Dynu 凭证与密钥在 GET 响应中只返回存在性布尔，不回传明文；健康检测临时配置须 root-only `0600` 并脱敏日志。
11. **入口 IP 与出口 IP 区分**：`server_ip` 优先级为 `显式配置 > 首次空值异步公网 IPv4 查询落盘 > 路由探测回退 > 域名`；节点 URI 除 NaiveProxy 固定域名外均优先 IP（SNI 保持域名）。
12. **只提交源码不发版 = 没修复**：线上升级依赖 GitHub Release 资产与 GHCR 镜像，发版必须走标准 tag 流水线并核验全部产物。

---

## 5. 本地开发、测试与发版速查

```bash
# 1. Go 面板单元测试（deploy/panel）
cd deploy/panel && go test -v ./...

# 2. 全量脚本与前端 UI 回归测试（仓库根目录执行）
bash scripts/test-admin-hints.sh
bash scripts/test-install-params.sh
bash scripts/test-entrypoint-panel-json.sh
bash scripts/test-prune-limits.sh
bash scripts/test-upgrade.sh
python3 scripts/test-genconf-landings.py
python3 scripts/test-download-sources.py
python3 scripts/test-uninstall.py
node scripts/test-panel-ui.mjs

# 3. 前端本地预览（Mock 后端，便于浏览器验收）
node scripts/panel-ui-fixture.mjs

# 4. 静态交叉编译验证（与 CI 一致）
cd deploy/panel && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -ldflags "-s -w -X main.version=1.13.0" -o /tmp/ansgo-panel-linux-amd64 .
```

**标准发版流程**：更新版本号与 `docs/release-vX.Y.Z.md` → 全量测试通过 → 提交并推送 `main` → `git tag vX.Y.Z && git push origin vX.Y.Z` → 等待 `.github/workflows/docker-publish.yml` 全绿（CI 创建 Release 时自动读取 `docs/release-vX.Y.Z.md`）→ 核验产物齐全：
```bash
gh release view vX.Y.Z -R 6667084/ANS-GO --json assets --jq '[.assets[].name]'
# 必须含 7 项：ansgo-panel-linux-{amd64,arm64}、caddy-naive-linux-{amd64,arm64}、
# sing-box-linux-{amd64,arm64}.tar.gz、SHA256SUMS；且 ghcr.io/6667084/ansgo:vX.Y.Z 与 :latest 可拉取
```

---

## 6. 安全与公开仓库脱敏红线

1. **严禁泄露真实部署信息**：任何入库文件（代码、文档、测试、Release Notes、提交信息）禁止出现真实公网 IP、真实域名、真实实例端口、面板真实 URL 路径、服务器代号、本机绝对路径、私钥文件名、云厂商/机房位置、本机代理端口或具体部署时间戳；一律使用占位符（`<SERVER_IP>`、`your-domain.com`、`example.com`、`<PORT>`、`<TIMESTAMP>`）。
2. **敏感凭据绝不入库或输出**：仅允许存放在已 `.gitignore` 忽略的 `.secrets.local`，严禁在代码中硬编码默认值或打印至日志。
3. **默认伪装目标**：代码与文档默认值仅允许使用 `example.com`，禁止硬编码真实第三方站点。
4. **生产变更先确认、先备份**：对真实服务器重启服务、改配置、删数据或改防火墙前，必须先说明影响面与回滚方案并获用户明确确认；不擅自添加防火墙 DROP 规则避免锁死 SSH。
5. **提交前自检**：每次提交前对变更集做敏感关键词、绝对路径与未脱敏字段扫描，确保零命中。
