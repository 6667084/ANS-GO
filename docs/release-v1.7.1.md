# ANS-GO v1.7.1 Release Notes

本版本增强了落地服务故障自动转移能力：无需额外创建多个落地服务，直接在任意落地服务卡片内即可新增多个 Shadowsocks 与 SOCKS5 远端地址作为故障转移备节点。

---

## 核心变更

### 1. 落地服务支持直接新增多个 Shadowsocks / SOCKS5 转移节点
- **多协议内联备节点（`failover_remotes[]`）**：单个落地服务最多可新增 16 个内联远端转移节点，每个备节点均可自由选择 `Shadowsocks`（含 SS2022 密钥自动规范化）或 `SOCKS5`（用户名/密码鉴权），支持备注名称、上下调整优先级顺序与一键移除。
- **多跳自动故障转移与平滑回切**：按「主远端 → 备 1 → 备 2 → … → 可选兜底备节点（其他落地或本机直连 `direct`）」顺序自动构建无环 `selector` 出站链（`interrupt_existing_connections: false`，v1.7.3 已修正字段名为 `interrupt_exist_connections`）。主远端或当前备节点连续探活失败 2 次自动零重启热切至下一健康节点，更高优先级节点连续恢复 3 次后平滑回切并发送告警通知。
- **草稿保留与向后兼容**：关闭 `remote_enabled` 切回直连时保留已配置的 `failover_remotes` 草稿；完全兼容 v1.7.0 的 `failover_id` 跨落地关联与 `direct` 兜底。

### 2. 前端交互与工程细节改进
- **落地卡片极简分区**：在远端出口下方新增「故障转移」区，提供 `+ Shadowsocks` / `+ SOCKS5` 快捷按钮、每项协议切换（切换保留草稿）、`↑`/`↓` 排序、`移除`、未保存脏状态追踪及实时候选链状态条。
- **工程健壮性**：`cloneConfig` 深拷贝 `FailoverRemotes`；配置更新后自动清理已移除备节点的内存追踪状态；CI `setup-go` 显式指定 `cache-dependency-path: deploy/panel/go.sum`。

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

- GitHub Release（`v1.7.1`）：`ansgo-panel-linux-{amd64,arm64}`、`caddy-naive-linux-{amd64,arm64}`、`sing-box-linux-{amd64,arm64}.tar.gz`、`SHA256SUMS`（共 7 项）
- 容器镜像：`ghcr.io/6667084/ansgo:v1.7.1` 与 `:latest`（`linux/amd64` + `linux/arm64`）
