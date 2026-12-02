# ANS-GO v1.10.0 Release Notes

> 本次版本基于全栈深度审计，完成**面板界面 10 页 → 3 页一体化整合**，系统性修复前后端安全、事务一致性、并发竞态与 Docker/脚本运维边界缺陷，并落地多项低配 VPS 高收益运行效率优化。

---

## ✨ 界面架构重构：10 页精简为 3 页一体化工作台

遵循「能在一个界面内完成查看与修改的，不再拆分成多个功能页」原则，侧边栏由 10 个标签页收口为 3 个核心页面（保留旧路由别名无缝兼容）：

1. **「节点与服务」**（整合原仪表盘代理摘要 + 节点信息 + 服务管理代理卡 + 落地服务）
   - 顶部紧凑运行概况条直观呈现内存、负载、TCP、已启用代理/落地数量与异常数、共享证书剩余天数及快捷跳转；
   - **代理服务与落地服务同卡查看与编辑**：收起态即可一键复制 URI / 打开二维码，展开后上半区呈现完整连接参数、URI、二维码、全链路健康检测与日志直达，下半区原地编辑端口、参数、凭证、双远端草稿与故障转移优先级；
   - 默认 4 协议槽位与扩展多端口实例统一走单事务 `/api/services/update`，支持无变更拦截、仅改名称不重启运行进程与停用服务一键「保存并启用」，停用状态明确标示为「已停用」而非「未安装」。
2. **「面板与证书」**（整合原面板设置 + 服务管理面板卡 + 证书管理）
   - 集中管理面板标题、URL 路径（前端+后端严格校验）、面板端口（全站唯一修改入口）、管理员账号/密码、会话与登录锁定策略、面板启停与按部署形态生成的 SSH 恢复命令；
   - 同屏整合服务器公网 IP（含自动检测防覆盖）、伪装站配置与 TLS 证书全流程（ACME Dynu DNS-01 / 手动证书 / Docker 同步脚本与切换清理提示）。
3. **「系统维护」**（整合原系统维护 + 消息提醒 + 导入导出 + 运行日志）
   - 顶部快捷锚点直达「资源与升级」「消息提醒」「迁移与恢复（导入导出）」「运行日志」四分区；
   - 支持从任意代理/落地卡片点击「查看日志」直达日志区并自动定位对应共享进程（`caddy` / `sing-box` / `ansgo-panel`）。

---

## 🛡️ 安全、事务一致性与运维脚本修复

### 安全与认证
- **Cookie 路径隔离与反代去 Cookie**：管理员会话 Cookie `bv_sess` 限定 `Path` 为规范化面板 `url_path` 并主动清除历史 `/` Cookie；`ansgo-genconf` 为 `:443` 伪装反代添加 `header_up -Cookie` 与 `header_down -Set-Cookie`，防止会话泄露至伪装上游；状态变更 API 补齐同源 `Origin` / `Sec-Fetch-Site` CSRF 校验。
- **改密/改账号即刻撤销旧会话**：修改管理员账号或密码（含 `ansgo-panel -setpass-stdin` 离线改密）立即清空全部旧会话并递增凭据代次 `credEpoch`，阻断并发登录竞态。
- **导入与通信协议加固**：严格校验导入 bcrypt 哈希长度（60 字节）、字符集与代价上限（`MinCost..14`）；脱敏通知配置导入仅在目标端点与发信账号未变化时继承本机密钥，端点变化自动清空并关闭通道；SOCKS5 远端探测在配置凭据时仅协商 `0x02` 认证方法；SMTP `auto` 模式在服务端无 `STARTTLS` 时拒绝静默回退明文。

### 事务一致性与并发竞态
- **配置重载与回滚修复**：`reloadProxyServices()` 统一改用 `needSingBox(c)` / `needCaddy(c)`，修复仅启用扩展多端口服务时漏重载的问题；`services.go` 事务回调改为读取磁盘当前生效配置，确保回滚恢复旧进程状态；导入变更面板端口触发 Clash API 端口重分配时强制联动重载 `sing-box`；`restartVerify` 增加短暂二次稳定检查缓解 `Type=simple` 启动竞态；修改面板端口前实测绑定外部端口占用。
- **导入语义与故障转移并发修复**：配置导入 `merge` 模式不再覆盖本机默认代理槽位（为导入项分配独立扩展 ID），`dry_run` 与正式导入均返回具体对象级 `impact` 变更明细；故障转移为每条落地维护独立互斥锁与配置代次，防止自动巡检与手动切换互相覆盖，且取消/控制面错误不再污染节点失败计数。
- **前端交互修复**：导入文本修改或解析失败立即作废旧配置包并纳入离页脏表单保护；正式导入纳入全局忙碌保护阻断切页；代理服务重置凭证原地刷新 URI 并保留同卡其余草稿；公网 IP 自动检测迟到响应不覆盖手工输入；落地忙碌保存跳过 `refreshFailoverSelects` 重绘、试测结果绑定草稿版本并随编辑自动清理、兜底排序保持键盘焦点；引入 `authEpoch` 防止旧会话迟到 401 踢出新会话；修复剪贴板失败误报已复制、非 ASCII 传统 SS URI UTF-8 解码乱码及 `has_update=false` 残留旧版本问题。

### Docker、配置生成与运维脚本
- **Docker 命名卷原地恢复**：`ansgo_restore` 自动检测挂载点（`os.path.ismount`），采用卷内分阶段快照与原子替换，修复 Docker 默认部署 `ansgo-admin restore` 报 `EBUSY` 失败问题。
- **Docker 证书与启动状态加固**：容器重建启动在 ACME 模式下幂等补装 `acme.sh --install-cronjob`；`ansgo-sync-manual-cert` 持跨进程证书锁校验 `cert_mode == manual` 且先复制到暂存目录再做 `openssl` 校验消除 TOCTOU；`entrypoint.sh` 引入 `/etc/ansgo/.initialized` 持久完成标记，防止首次安装失败重启后误走存量降级分支。
- **升级、安装、卸载与配置生成**：`upgrade.sh` 记录容器停机来源、加固 `docker_rollback` 分步校验并在提交前验证必需代理进程 `active`；`install.sh` 卸载校验 systemd unit 受管指纹且 Docker `--purge` 严格限定目标项目与实际挂载卷（跳过他容器占用卷），重跑安装前备份 compose/env 并在失败时回滚；`ansgo-genconf` 生产环境校验器缺失 fail-closed 且双文件替换支持回滚；面板与 `ansgo-admin` 共享跨进程配置锁 `/run/ansgo-config.lock`。

---

## ⚡ 运行效率优化

- **后端 I/O 与锁优化**：`GET /api/landings` 合并为单次一致快照读盘（最多 64 次 → 1 次）；配置导入与密钥写入合并为单次原子落盘 `writeSecretsBatch`；HTTP 请求 JSON 解码全部移出 `configChangeMu` 写锁；仅改名称/未生效草稿/无变更保存跳过 `ansgo-genconf` 与代理重启；`system/info` 合并单次 `systemctl show`，并在已鉴权 `/api/auth` 与 `/api/dashboard` 附带 `deploy_mode`，节点页与面板页不再触发全量磁盘与 systemd 遍历。
- **前端渲染与轮询优化**：落地兜底 `<select>` 在收起态懒构建（0 个 `<option>`，展开或聚焦时按需填充）；点击当前已激活标签跳过 DOM 重建；仪表盘缓存引入代次与并发去重；升级轮询增加 `AbortController` 超时、切页/后台 8s 退避及日志无变化不重绘且仅贴底时自动跟随滚动。

---

## 📦 升级方式

- **裸金属一键升级**（或直接在面板「系统维护」页点击「一键升级」）：
  ```bash
  curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/deploy/upgrade.sh | bash -s -- --yes
  ```
- **Docker 一体化升级**（在宿主机执行）：
  ```bash
  curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/deploy/upgrade.sh | bash -s -- --docker --yes
  ```

> 升级完成后请硬刷新浏览器（`Ctrl+Shift+R` / `Cmd+Shift+R`）以加载全新的 3 页一体化前端。

---

## 🧪 验证摘要

- Go 面板单元测试（`go test -race ./...`）：**175 项全通过**（含新增 Cookie 路径隔离与 CSRF、改密清会话、严格 bcrypt、多端口重载、元数据免重启、合并导入与脱敏通知防护、SOCKS5 防降级、SMTP 防明文回退、故障转移控制面错误分类、64 落地迁移上限专项测试，零竞态）。
- 全量 9 套自动化回归测试（前端 VM UI 39 项覆盖 3 页整合与全部交互 Bug 回归、参数校验、容器入口、配置生成与反代去 Cookie、清理/Docker 挂载点原地恢复/ACME 同步跳过、下载源、升级器、卸载与无关卷/第三方 unit 保护、管理提示）：**全通过**。
- 静态交叉编译验证（`CGO_ENABLED=0`，`linux/amd64` 与 `linux/arm64`）：通过。
