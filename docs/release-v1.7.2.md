# ANS-GO v1.7.2 Release Notes

本版本专门修复部分 Docker 部署在证书过期后触发升级失败、自动回滚仍陷入重启循环、以及二次升级无法接管重启中容器的问题，并补齐升级失败前的诊断日志输出。

---

## 核心修复

### 1. 修复 Docker 过期证书导致容器重启死循环（`deploy/docker/entrypoint.sh`）
- **区分首次初始化与已有部署**：已有部署（卷内已存在 `panel.json`）重启或升级时，若 `manual` 模式证书已过期（或宿主同步目录证书已过期导致 `ansgo-sync-manual-cert` 返回非 0），只要卷内证书与私钥仍为合法匹配的 PEM 对，容器改为记录明确的 `WARN` 日志并写入 `EXPIRED manual-mode` 至 `/etc/ansgo-cert.status` 后**降级启动**，确保管理面板与非 TLS 代理服务持续可恢复，不再静默退出 `1` 造成无限重启循环（同时保证回滚不再连带崩溃）。
- **ACME 续签暂时失败不破坏既有证书**：已有部署在 `acme` 模式下证书过期且续签暂时失败时，不再用自签占位覆盖原有证书或中止 systemd，而是保留原证书并告警降级启动，便于登录面板检查 Dynu 凭证或手动续签。
- **首次安装严格把关不变**：首次初始化（无 `panel.json`）仍严格拒绝过期、损坏或密钥不匹配的证书；任意模式下证书损坏或与私钥不匹配均输出明确 `FATAL` 原因并中止。

### 2. 增强升级器异常恢复与失败诊断（`deploy/upgrade.sh`）
- **支持直接升级 `Restarting` / `Exited` 状态的 Docker 容器**：若旧容器已陷入重启循环或停止状态，升级器会先安全停止容器、离线快照全部持久化卷，并挂载真实 `/etc/ansgo` 卷通过临时容器执行 `ansgo_migrate` 后完成重建升级，无需用户手工停机修复后再重试。
- **回滚前保留失败现场日志**：Docker 升级等待健康检查超时、容器异常退出/多次重启、资源限制校验失败或面板 HTTP 探活失败时，在触发自动回滚销毁新容器之前，先输出新容器状态（`Status`/`ExitCode`/`RestartCount`/`OOMKilled`）与最近 30 行容器日志；裸金属 `ansgo-genconf` 校验失败同样输出最近日志。
- **升级后证书状态提示**：Docker 升级成功后自动检查 `/etc/ansgo-cert.status`，若处于 `EXPIRED`/`FAILED` 降级状态则给出明确续签提示。

---

## 升级方式

```bash
# 裸金属与 Docker 通用一键升级（宿主机执行；Docker 即使原容器处于 Restarting 也可直接恢复升级）
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/deploy/upgrade.sh \
  | bash -s -- --yes
```

裸金属用户也可在面板「系统维护」页直接点击「一键升级」。升级完成后请硬刷新浏览器（`Ctrl+Shift+R` / `Cmd+Shift+R`）。

---

## 发布产物校验

- GitHub Release（`v1.7.2`）：`ansgo-panel-linux-{amd64,arm64}`、`caddy-naive-linux-{amd64,arm64}`、`sing-box-linux-{amd64,arm64}.tar.gz`、`SHA256SUMS`（共 7 项）
- 容器镜像：`ghcr.io/6667084/ansgo:v1.7.2` 与 `:latest`（`linux/amd64` + `linux/arm64`）
