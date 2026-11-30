# ANS-GO v1.7.3 Release Notes

本版本修复落地故障转移的 sing-box 字段校验错误，升级安装器参数体验（自动启用选定服务、支持 `--node-info`、可靠输出面板登录信息），并将 Web 面板默认主题改为跟随系统外观。

---

## 核心修复与改进

### 1. 修复落地故障转移配置校验失败（`deploy/ansgo-genconf`）
- 修正 `selector` 出站组的字段名拼写：`interrupt_existing_connections` → `interrupt_exist_connections`（与 sing-box 官方 schema 一致）。
- 解决新增或更新带备用远端节点（Shadowsocks / SOCKS5）或级联备节点的落地服务时，`sing-box check` 报错 `json: unknown field "interrupt_existing_connections"` 导致配置生成失败并回滚的问题。

### 2. 安装体验增强（`install.sh`、`deploy/docker/entrypoint.sh`）
- **安装时自动启用选定的代理服务**：
  - 命令行中显式配置了某项服务的端口或凭证（`--ss-*`、`--anytls-*`、`--socks-*`、`--naive-*` / `--disguise-naive`）时，安装脚本会自动启用并启动对应服务（裸金属与 Docker 一体化模式同步生效），无需登录后再次逐一手动安装开启。
  - 新增 `--services <LIST>`（别名 `--enable-services`），支持 `ss,anytls,socks,naive` / `all` / `none`，可显式覆盖自动推断；未指定任何服务参数时保持原有“面板按需开启”默认行为。
  - Docker 容器入口同步维护 `multi-user.target.wants` 软链，确保容器首次启动 systemd 后准确拉起所有已启用服务。
- **新增节点信息参数 `--node-info`**：
  - 新增 `--node-info <NAME>`（别名 `--node-name`，完全兼容原 `--panel-title`），可在非交互/交互安装时直接指定节点信息基础名（驱动浏览器标题与节点 URI 名称前缀），并在安装完成摘要中回显。
- **安装后始终直接输出面板地址与账号密码**：
  - Docker 安装轮询改为免代理探测并兼容首次 ACME 证书签发失败后的自签降级启动场景：若因 DNS 尚未生效或 Dynu 凭证异常触发降级启动，安装器会等待面板就绪、打印最近签发日志，并**直接输出完整的 Web 面板地址、用户名、首次密码、节点信息与各服务端口状态**，方便直接登录「证书管理」补签。
  - 即便容器彻底启动失败，错误退出前也会一并输出本次生成的面板访问地址与首次密码；同时清理容器启动前陈旧的 `/etc/ansgo-cert.status` 避免状态误判。

### 3. 面板默认主题跟随系统（`deploy/panel/web/index.html`）
- 移除 HTML 根节点硬编码的深色主题，补充 `@media (prefers-color-scheme: light)` 首屏样式，消除浅色系统下的首屏闪烁。
- 默认采用 `system`（跟随系统）模式并实时监听操作系统深浅色切换；顶栏主题按钮升级为三态循环（跟随系统 / 浅色 / 深色），首次点击立即切换至当前反色以提供即时反馈。

---

## 升级方式

```bash
# 裸金属与 Docker 通用一键升级（宿主机执行）
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/deploy/upgrade.sh \
  | bash -s -- --yes
```

裸金属用户也可在面板「系统维护」页直接点击「一键升级」。升级完成后请硬刷新浏览器（`Ctrl+Shift+R` / `Cmd+Shift+R`）。

---

## 发布产物校验

- GitHub Release（`v1.7.3`）：`ansgo-panel-linux-{amd64,arm64}`、`caddy-naive-linux-{amd64,arm64}`、`sing-box-linux-{amd64,arm64}.tar.gz`、`SHA256SUMS`（共 7 项）
- 容器镜像：`ghcr.io/6667084/ansgo:v1.7.3` 与 `:latest`（`linux/amd64` + `linux/arm64`）
