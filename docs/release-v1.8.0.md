# ANS-GO v1.8.0 Release Notes

本版本聚焦**代理服务多端口扩展、落地兜底流程简化与一键升级无感迁移、域名验证清理及全栈网络与面板性能优化**，同时覆盖裸金属与 Docker 一体化部署。

---

## 核心更新

### 1. 代理服务多端口 / 多实例支持（`services_schema: 1`）
- **同协议 / 多协议自由多端口**：支持在「服务管理」页随时新增多个 AnyTLS、NaiveProxy、Shadowsocks-2022 或 SOCKS5 独立端口实例（上限 64 条），支持留空自动分配不冲突端口与自动生成强随机凭证；NaiveProxy 实例支持配置独立伪装站（留空沿用全局）。
- **全链路同步与完全向后兼容**：
  - 原 4 个默认槽位沿用固定 ID 与原有 `secrets.env` 键名，并与顶层旧字段双向镜像同步，不破坏已有配置与 `ansgo-admin` 运维命令；新增实例使用递增 ID 与 `SVC_<id>_*` 凭证。
  - 新增 `GET/POST /api/services`、`/api/services/{update,delete,regen}`，所有写操作走原子事务预检回滚；`POST /api/health` 与 `POST /api/service` 支持 `target: "svc-<id>"`。
  - `ansgo-genconf` 同步生成多个 `sing-box` 入站与多个 `Caddyfile` NaiveProxy 站点块并做跨进程全局端口冲突拦截；仪表盘、节点信息页与 `ansgo-admin info` 展示全部启用实例的独立 URI 与二维码。

### 2. 落地兜底机制简化与一键升级自动拆分迁移（`landings_schema: 3`）
- **化繁为简**：移除落地卡片内重复填写备用远端地址的内联表单，统一改为从已有落地服务（或 `direct` 本机直连）按优先级有序选择兜底节点（`failover_ids[]`，上限 16 个；落地服务总数上限提升至 64），天然支持互备防环、BFS 多跳级联与纯备用落地（入站关闭）。
- **存量部署一键升级无感自动拆分**：
  - 升级脚本（`ansgo_migrate`）与 Go 面板启动迁移会自动检测旧版 `failover_remotes[]`，将其拆分为独立的纯备用落地服务（`enabled: false`，相同远端自动去重、自动分配不冲突端口，自动生成 `LANDING_<id>_PASS/UUID` 与 `SINGBOX_API_SECRET`），并按原有优先级顺序合并写入 `failover_ids[]`，实现一键升级不打扰用户、不改变既有主备切换顺序。

### 3. 域名自动验证 OAuth2 备用认证清理
- 全面清理历史 Dynu OAuth2 备用认证（`DYNU_CLIENT_ID`/`DYNU_SECRET`、`--dynu-client-id`/`--dynu-secret`、`dns_dynu` 降级分支及前端/API `has_oauth`），统一仅使用 Dynu API Key（`dns_dynukey.sh`），升级迁移自动清理 `panel.json` 中遗留的旧字段。

### 4. 系统整体排查与网络响应效率优化（裸金属 + Docker）
- **内核网络栈调优与跨形态覆盖**：
  - `ansgo-limits` 升级 `/etc/sysctl.d/99-ansgo-tune.conf`：自动加载 `tcp_bbr` 模块、启用 `tcp_notsent_lowat = 16384`、扩大连接队列 backlog（`4096`）、按可用内存自适应配置 socket 缓冲区（`<=512MB` 保守上限防 OOM，`>512MB` 提升至 `7.5MB/16MB` 满足 HTTP/3 与高 BDP 链路），采用 SHA256 内容指纹平滑升级并严格保留用户手改；执行 `sysctl -e` 兼容 LXC 受限内核。
  - 同步为 **Docker 宿主机安装/升级** 与 **独立落地机安装** 补齐宿主机网络栈调优；将 `sing-box` 与 `caddy` 的 `TasksMax` 提升至 `256`。
- **消除 Docker CPU 节流与启动开销**：移除 `docker-compose.yml` 与升级器默认注入的硬限 `cpus: 1.0`（保留 `cpu_shares: 512` 与内存/PID 边界），消除多核 KVM 下的 CFS 节流尾延迟；清理容器初始化阶段无效的 pre-systemd `systemctl` 调用。
- **代理配置与 Go 面板性能修复**：
  - `sing-box` 出站统一启用 `connect_timeout: 5s` 与 TCP keepalive（`5m / 30s`）；`Caddyfile` 统一开启 `auto_https off`。
  - 移除 `GET /api/node`、`GET /api/settings`、`GET /api/cert/config`、`GET /api/landings` 误持的全局写锁，消除证书签发/服务重启期间的面板假死；引入带锁单次读盘 `readAllSecretsMap()`；合并 `dashboard` 3 次 `systemctl is-active` 为单次调用；健康检测优先纯 Go 读取 `/proc/net/tcp{,6}` 消除子进程 fork；Docker 下 `currentTimeDiag()` 跳过无效 `timedatectl`；启用 SQLite WAL 模式、显式 TLS 1.2+ 与按需 gzip 响应压缩；故障转移巡检改为有界并发（4 并发）加单周期出站 tag 探测结果共享缓存。

---

## 升级方式

```bash
# 裸金属与 Docker 通用一键升级（宿主机执行；旧版内联兜底节点会自动拆分迁移）
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/deploy/upgrade.sh \
  | bash -s -- --yes
```

裸金属用户也可在面板「系统维护」页直接点击「一键升级」。升级完成后请硬刷新浏览器（`Ctrl+Shift+R` / `Cmd+Shift+R`）。

---

## 发布产物校验

- GitHub Release（`v1.8.0`）：`ansgo-panel-linux-{amd64,arm64}`、`caddy-naive-linux-{amd64,arm64}`、`sing-box-linux-{amd64,arm64}.tar.gz`、`SHA256SUMS`（共 7 项）
- 容器镜像：`ghcr.io/6667084/ansgo:v1.8.0` 与 `:latest`（`linux/amd64` + `linux/arm64`）
