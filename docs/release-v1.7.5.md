# ANS-GO v1.7.5 Release Notes

本版本聚焦**运行时组件与构建工具链版本升级**及**项目全套文档与发版流水线同步**，使文档说明、组件基线与最新功能特性保持完全一致。

---

## 核心更新

### 1. 运行时与工具链版本升级
- **`sing-box` 升级至 `1.14.6`**（原 `1.13.13`）：同步更新 `deploy/Dockerfile.allinone`、`.github/workflows/docker-publish.yml` 与 `install.sh` 的下载/预检基线，完成全协议配置（SS2022 / AnyTLS / SOCKS5 / 多落地 `selector` + 回环 `clash_api` / 占位与临时探活配置）的 `sing-box check` 及运行期 `clash_api` 切换验证。
- **Go 工具链升级至 `1.27.4`**（原 `1.26.4`）：`deploy/panel/go.mod`、Docker 多阶段构建与 CI 发布流水线统一升级至 `golang:1.27-alpine`，裸金属兜底 Go 工具链同步至 `go1.27.4`。
- **Go 面板依赖升级**：
  - `golang.org/x/crypto`：`v0.53.0` → **`v0.59.0`**
  - `modernc.org/sqlite`：`v1.52.0` → **`v1.63.0`**

### 2. 全套文档与工程规范同步
- **`README.md` / `deploy/README.md`**：
  - 更新版本徽章、运行时基线与升级示例至 `v1.7.5`。
  - 补齐「面板功能导览」缺失的**消息提醒**页、升级器 `--latest` 参数说明，并同步核心特性、故障排查、架构图与仓库目录树（覆盖一步创建落地、`ss://`/`socks5://` URI 导入、主备全链路健康检测、保存前草稿试测与 Docker 异常恢复）。
- **`AGENTS.md` / `docs/`**：
  - 补齐运行与构建基线（Go `1.27.4`、`sing-box 1.14.6`、`caddy-naive`、依赖版本）以及 v1.7.2–v1.7.4 新增的架构契约与接口说明。
  - 在历史发布说明 `docs/release-v1.7.0.md` 与 `docs/release-v1.7.1.md` 补充 `interrupt_exist_connections` 字段修正注记，避免误参考。

### 3. 脚本细节与 CI 流水线完善
- **CI 自动载入发布说明（`.github/workflows/docker-publish.yml`）**：`upload-assets` 作业创建 GitHub Release 时自动读取 `docs/release-<TAG>.md` 作为 Release Notes，避免占位文案。
- **脚本与夹具修正**：修正 `deploy/ansgo-landing.sh` 完成提示中的旧页面名称（「出口落地」→「落地服务」），修正 `deploy/Dockerfile.allinone` 阶段注释编号，并同步 `scripts/panel-ui-fixture.mjs` 中遗留的 `v1.6.0` 版本字符串至 `v1.7.5`。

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

- GitHub Release（`v1.7.5`）：`ansgo-panel-linux-{amd64,arm64}`、`caddy-naive-linux-{amd64,arm64}`、`sing-box-linux-{amd64,arm64}.tar.gz`、`SHA256SUMS`（共 7 项）
- 容器镜像：`ghcr.io/6667084/ansgo:v1.7.5` 与 `:latest`（`linux/amd64` + `linux/arm64`）
