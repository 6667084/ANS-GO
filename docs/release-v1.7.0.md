# ANS-GO v1.7.0 Release Notes

v1.7.0 聚焦 **落地高可用（无痛自动故障转移）**、**后台多渠道告警提醒（Telegram Bot + 邮箱 SMTP）**、**极简控制台 UI 升级** 与 **全栈安全事务加固**。已安装用户（裸金属 / Docker）可通过在线升级命令一键平滑升级，旧配置 100% 向后兼容。

## 新功能

1. **落地服务故障自动转移（无痛热切换）**
   - 在「落地服务」中，任意开启远端出口的落地节点均可指定「故障转移备节点」（可选其他已配置远端出口的落地节点，或选择「本机直连 `direct`」兜底）；支持 **A ↔ B 互备**、**A → B → C 级联** 以及**关闭入站的纯备用落地节点**（不额外占用公网端口）。
   - 底层仅在存在故障转移落地时按需启用仅限回环的 `sing-box` Clash API（`127.0.0.1:<port>` + 随机 Bearer Secret + 端口冲突校验）与 `selector` 出站组（`interrupt_existing_connections: false`，v1.7.3 已修正字段名为 `interrupt_exist_connections`）。
   - `ansgo-panel` 内置轻量化巡检状态机，复用已运行的 `sing-box` 进程完成真实端到端代理探活（零额外子进程开销）；主节点连续失败 2 次自动毫秒级热切换至健康备节点，**不重启 `sing-box`、不中断其他协议与正常连接，客户端零配置变动、无痛感知**；主节点连续恢复 3 次后平滑回切，防网络抖动乒乓切换。
   - 面板实时展示当前生效出口、延迟、候选链状态，并支持一键「立即检测」与「切回主节点」。

2. **后台消息提醒（Telegram Bot + 邮箱 SMTP）**
   - 面板新增「消息提醒」页，纯 Go 标准库零外部依赖实现：
     - **Telegram Bot**：支持多 Chat ID（逗号分隔）与可选自定义 API 地址。
     - **邮箱（SMTP）**：自动适配 465 SSL/TLS 与 587 STARTTLS，同时支持 `AUTH PLAIN` / `AUTH LOGIN`（兼容主流邮箱服务商）与 UTF-8 中文标题编码。
   - 支持 5 类高信噪比运维事件按需开关：落地故障转移与恢复、核心服务异常与恢复、证书临期（可配置提前天数，24 小时去重）、面板登录触发 IP 锁定、系统升级结果。
   - 支持直接针对表单参数即时「测试发送」；GET 接口绝不回传明文 Token / SMTP 密码，错误日志自动脱敏；最近 50 条发送记录持久化至 SQLite 便于排查。

3. **极简 UI 升级与在线一键升级增强**
   - 控制台全面重构为 Linear Dark / Apple Notes Light 极简风格：去除多余标语、提示噪音与嵌套卡片，以高对比排版、一致间距与明确状态徽章提升 UX / DX / AX。
   - `deploy/upgrade.sh` 新增 `--latest` 选项；面板「系统维护 → 一键升级」未先检查更新时自动拉取最新稳定版；Docker 宿主升级命令补全 `-s -- --yes`。

## 安全与稳定性修复

- **后端安全与事务**：`writeAcmeAccountConf` 严防 shell 注入、`validateDisguise` 严防 Caddyfile 注入、`TrustedProxy` 校验回环/私网来源、`serviceHandler`/`portHandler`/`keyHandler` 全事务化与端口互斥、`binCertIssue` 超时对齐、`applySingBoxState` 补全 enable/disable。
- **脚本与基础设施**：`ansgo-cert-issue.sh` 处理 acme.sh exit 2 与状态保留、`upgrade.sh` 仅检查敏感键防止 `NO_CADDY=1` 误报、`entrypoint.sh` Python 解析消除 `set -e` 崩溃、`install.sh --uninstall --purge` 保护共享目录与动态识别 SSH 端口、`ansgo-genconf` IPv6 安全校验与按需密钥检查、CI 新增全量测试阻塞门禁。
- **工程文档标准化**：收敛为单一事实来源 `AGENTS.md`，提供多 Agent 统一入口并清理过期文档。

## 一键升级

```bash
# 自动识别裸金属或 Docker；Docker 请在宿主机执行
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/deploy/upgrade.sh | bash -s -- --yes
```

- 裸金属 v1.6.0+ 也可在面板「系统维护」页检查更新后点击「一键升级」。
- 升级完成后请硬刷新浏览器（`Ctrl+Shift+R` / `Cmd+Shift+R`）。
- 存量旧版 `panel.json` 无需任何手工改动，升级后自动向后兼容。
