# ANS-GO

在低配 VPS 上部署 Shadowsocks、AnyTLS、SOCKS5、NaiveProxy 与 Go Web 管理面板。支持裸金属 systemd 与 Docker 一体化部署，共享一张证书，并提供可恢复升级、离线管理和多落地服务。

![status](https://img.shields.io/badge/status-已部署验证-brightgreen) ![version](https://img.shields.io/badge/latest_release-v1.13.0-blue) ![license](https://img.shields.io/badge/license-MIT-blue)

> 所有命令默认以 `root` 执行；非 root 用户请加 `sudo`。`<...>` 是需替换的占位符。当前稳定版为 **v1.13.0**（内置 `sing-box 1.14.6`、`caddy-naive`、`Go 1.27`），Release 提供 6 项资产、`SHA256SUMS` 与 `ghcr.io/6667084/ansgo:v1.13.0` / `latest` 多架构镜像。

## 🚀 一键安装

### 裸金属（LXC / 低配推荐）

适合 256MB 起的低配 VPS；`ansgo-panel`、`sing-box`、`caddy` 由 systemd 分别管理。

```bash
# Dynu DNS-01 自动签发证书：最常用的非交互安装
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh \
  | bash -s -- --domain your-domain.com --dynu-key <DYNU_API_KEY> \
      --email <EMAIL> --non-interactive
```

```bash
# 带常用参数的一键部署：端口、面板账号/路径/节点信息、Naive 用户名与伪装站一次指定
# 命令行显式配置了端口或凭证的代理服务会自动启用；也可用 --services all/none/ss,anytls,socks,naive 显式指定
# 未写的端口与凭证随机生成；已有 nginx/宝塔占用 :80/:443 时保留 --no-caddy，否则删掉该行
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh \
  | bash -s -- --domain your-domain.com \
             --dynu-key <DYNU_API_KEY> \
             --email <EMAIL> \
             --anytls-port <ANYTLS_PORT> \
             --naive-port <NAIVE_PORT> \
             --naive-user <NAIVE_USER> \
             --ss-port <SS_PORT> \
             --disguise-naive proxy:https://example.com \
             --panel-port <PANEL_PORT> \
             --panel-user <PANEL_USER> \
             --panel-url-path /<PANEL_PATH>/ \
             --node-info <NODE_NAME> \
             --non-interactive \
             --no-caddy
```

```bash
# 交互安装：首次使用推荐
bash <(curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh)
```

### Docker 一体化（KVM 推荐）

适合 KVM 或资源更充足的主机。安装后 compose 目录固定为 `/etc/ansgo-docker`，容器名固定为 `ansgo`。

```bash
# Dynu DNS-01 自动签发证书：最常用的非交互安装
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh \
  | bash -s -- --domain your-domain.com --dynu-key <DYNU_API_KEY> \
      --email <EMAIL> --docker --non-interactive
```

```bash
# 带常用参数的一键部署（与裸金属相同，仅多 --docker；显式配置参数的代理服务会自动启用）
# 未写的端口与凭证随机生成；已有 nginx/宝塔占用 :80/:443 时保留 --no-caddy，否则删掉该行
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh \
  | bash -s -- --domain your-domain.com \
             --dynu-key <DYNU_API_KEY> \
             --email <EMAIL> \
             --anytls-port <ANYTLS_PORT> \
             --naive-port <NAIVE_PORT> \
             --naive-user <NAIVE_USER> \
             --ss-port <SS_PORT> \
             --disguise-naive proxy:https://example.com \
             --panel-port <PANEL_PORT> \
             --panel-user <PANEL_USER> \
             --panel-url-path /<PANEL_PATH>/ \
             --node-info <NODE_NAME> \
             --docker \
             --non-interactive \
             --no-caddy
```

```bash
# 交互安装 Docker 模式（须显式传入 --docker）
bash <(curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh) --docker
```

<details>
<summary>手动证书、Web 共存和落地机变体</summary>

```bash
# 裸金属或 Docker 手动证书：Docker 时在末尾增加 --docker
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh \
  | bash -s -- --domain your-domain.com --cert-mode manual \
      --cert-fullchain <FULLCHAIN_PATH> --cert-privkey <PRIVKEY_PATH> \
      --non-interactive

# nginx / 宝塔继续占用 :80/:443；通常配合已有手动证书
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh \
  | bash -s -- --domain your-domain.com --cert-mode manual \
      --cert-fullchain <FULLCHAIN_PATH> --cert-privkey <PRIVKEY_PATH> \
      --no-caddy --non-interactive

# 独立 Shadowsocks 落地机
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh \
  | bash -s -- --landing --port <PORT> --non-interactive
```

Docker 的 manual 模式请按面板“证书管理”页生成宿主同步任务；不要自行把任意宿主证书路径挂入容器。

</details>

## 🔄 一键升级

```bash
# 自动识别裸金属或 Docker；Docker 必须在宿主机执行
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/deploy/upgrade.sh | bash -s -- --yes
```

裸金属 v1.6.0+ 也可在面板“系统维护”页检查并发起升级；Docker 面板会提示回宿主机执行上面的命令。升级完成后请硬刷新浏览器（`Ctrl+Shift+R` / `Cmd+Shift+R`）。

<details>
<summary>指定版本、自动升级与升级说明</summary>

```bash
# 裸金属（已安装升级器）：指定部署形态或版本
/usr/local/bin/ansgo-upgrade --metal --yes --ver v1.13.0

# Docker（宿主机）：指定部署形态或版本
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/deploy/upgrade.sh \
  | bash -s -- --docker --yes --ver v1.13.0

# 查询并升级至最新稳定版（含同版本修复重装）
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/deploy/upgrade.sh \
  | bash -s -- --latest --yes

# 仅裸金属：自动升级 timer 默认关闭
systemctl enable --now ansgo-autoupgrade.timer
systemctl disable --now ansgo-autoupgrade.timer
```

升级器先暂存、校验、备份，再切换和验证；失败会自动回滚。未带 `--yes` 时会从 `/dev/tty` 确认，自动化与管道执行必须显式使用 `--yes`。若主机同时存在两种部署标记，升级器会拒绝猜测，请加 `--metal` 或 `--docker`。

</details>

## 🧰 常用命令

<details>
<summary>裸金属常用命令</summary>

| 场景 | 命令 |
|---|---|
| 重置面板密码 | `ansgo-admin panel-pass` |
| 重置面板路径 | `ansgo-admin panel-path` |
| 重置面板端口 | `ansgo-admin panel-port <PORT>` |
| 查看状态、端口、资源、证书 | `ansgo-admin status` |
| 查看节点信息 / URI | `ansgo-admin info` |
| 查看日志 | `ansgo-admin logs all` |
| 重启全部服务 | `ansgo-admin restart all` |
| 重启单项服务 | `ansgo-admin restart <目标>`；目标为 ss、anytls、socks、naive、panel。 |
| 重置代理凭证 | `ansgo-admin regen <目标>`；目标为 ss、anytls、socks、naive。 |
| 重置某条落地凭证 | `ansgo-admin regen-landing <ID>` |
| 查看证书 / 续期 / 签发 | `ansgo-admin cert status` / `ansgo-admin cert renew` / `ansgo-admin cert issue` |
| 重载证书 | `ansgo-cert-reload` |
| 查看或放行防火墙端口 | `ansgo-admin firewall status` / `ansgo-admin firewall allow <PORT> [tcp\|udp\|both]` |
| 清理空间 | `ansgo-admin prune --yes` |
| 创建日常备份 | `ansgo-admin backup` |
| 恢复日常备份 | `ansgo-admin restore /etc/ansgo-backup/<CATEGORY>-<TIMESTAMP>.tar.gz` |
| 查看升级日志 | `tail -n 200 /var/log/ansgo/upgrade.log` |
| 升级 | `ansgo-admin upgrade --yes` |
| 卸载（保留配置） | 使用下方“卸载”中的在线命令。 |
| 彻底卸载 | 使用下方“卸载”中的在线命令并追加 `--purge`。 |

</details>

<details>
<summary>Docker 常用命令（均在宿主机执行）</summary>

| 场景 | 命令 |
|---|---|
| 重置面板密码 | `docker exec -it ansgo ansgo-admin panel-pass` |
| 重置面板路径 | `docker exec -it ansgo ansgo-admin panel-path` |
| 重置面板端口 | `docker exec -it ansgo ansgo-admin panel-port <PORT>` |
| 查看状态、端口、资源、证书 | `docker exec ansgo ansgo-admin status` |
| 查看节点信息 / URI | `docker exec ansgo ansgo-admin info` |
| 查看容器日志 | `cd /etc/ansgo-docker && docker compose logs --tail=200 ansgo` |
| 查看容器内服务日志 | `docker exec ansgo ansgo-admin logs all` |
| 重启整个一体化容器 | `cd /etc/ansgo-docker && docker compose restart ansgo` |
| 重启容器内单项服务 | `docker exec ansgo ansgo-admin restart <目标>`；目标为 ss、anytls、socks、naive、panel。 |
| 重置代理凭证 | `docker exec -it ansgo ansgo-admin regen <目标>`；目标为 ss、anytls、socks、naive。 |
| 重置某条落地凭证 | `docker exec -it ansgo ansgo-admin regen-landing <ID>` |
| 查看证书 / 续期 / 签发 | `docker exec ansgo ansgo-admin cert status` / `docker exec -it ansgo ansgo-admin cert renew` / `docker exec -it ansgo ansgo-admin cert issue` |
| 重载证书 | `docker exec ansgo ansgo-cert-reload` |
| 清理空间 | `docker exec ansgo ansgo-admin prune --yes` |
| 创建容器内日常备份 | `docker exec ansgo ansgo-admin backup` |
| 恢复容器内日常备份 | `docker exec -it ansgo ansgo-admin restore /etc/ansgo-backup/<CATEGORY>-<TIMESTAMP>.tar.gz` |
| 查看宿主升级备份 | `ls -lt /etc/ansgo-backup/docker-*.tar.gz` |
| 升级 | 执行上方“一键升级”命令（必须在宿主机）。 |
| 卸载（保留卷） | 使用下方“卸载”中的在线命令。 |
| 彻底卸载（删除卷、镜像及配置） | 使用下方“卸载”中的在线命令并追加 `--purge`。 |

容器内 `ansgo-admin backup` 的归档位于 `/etc/ansgo-backup/`。自 **v1.6.2** 起，该目录挂载为命名卷 `ansgo_backup`，升级脚本会为存量部署自动补上挂载，容器重建后仍保留；**v1.6.1 及更早版本**该目录不在持久卷中，升级重建会丢失。统一升级器创建的 `docker-*.tar.gz` 位于**宿主机** `/etc/ansgo-backup/`，用于升级自动回滚，不能和容器内日常备份混为一谈。

</details>

## ✨ 核心特性

- Shadowsocks-2022、AnyTLS、SOCKS5 和 NaiveProxy 按需启用，支持**同协议多端口实例**与**全量服务（含默认槽位）彻底删除清理**（同步清理对应密钥，空列表安全运行）；未使用的协议不占端口与常驻内存，安装时显式指定服务参数或 `--services` 会自动启用并启动。
- **裸金属防火墙管理与自动放行**：支持自动识别 `ufw`、`firewalld`、`nftables` 与 `iptables`，修改面板/代理/落地端口、启停或导入配置后自动放行新端口（可选自动回收旧端口）；内置防火墙状态页对比系统规则、端口监听与 ANS-GO 所需端口，支持手动放行/删除规则，强制保护 SSH 与面板端口且永不写入 `DROP`/`REJECT` 规则（Docker 形态提供宿主对账与放行命令）。
- 多落地服务支持**一步创建**与 `ss://` / `socks5://` URI 一键导入，为 SS 与 SOCKS5 分别保存远端草稿；故障转移简化为按优先级直接选择其他落地节点（或 `direct` 本机直连），支持多跳、互备与纯备用落地（入站关闭）的**零重启故障自动转移**，存量部署一键升级时会自动将历史内联备节点拆分为独立备用落地服务。
- **主备全链路运行检测**：节点信息页与落地服务页一键并发检测本机入站、主节点与全部备用节点（含 RFC 1928/1929 SOCKS5 协议级鉴权与代理连通性探测），并支持保存前草稿预试测。
- 后台内置**消息提醒**（支持 Telegram Bot 与邮箱 SMTP），实时推送落地故障转移/恢复、核心服务异常、证书临期、登录锁定与系统升级结果。
- 面板内置**配置与节点导入导出**（支持全选或按模块/单个代理服务/单个落地服务精选导出 JSON 配置包、脱敏模板与节点 URI；支持覆盖恢复与增量合并、干跑预检、端口冲突自动避让、故障转移依赖重映射及事务失败完整回滚），方便跨机迁移与重装后一键恢复。
- 极简暗/亮双主题控制台（默认跟随系统外观并实时联动，可三态切换），支持移动端抽屉、未保存提示、统一错误反馈与系统维护。
- 裸金属服务与 Docker 容器均有内存、进程数、日志和备份保留边界，适配低配主机；ACME Dynu DNS-01 与已有证书 `manual` 模式二选一（存量 Docker 遇证书过期自动降级启动避免重启死循环）；升级采用“暂存校验 → 备份 → 切换验证 → 失败回滚”并支持恢复异常容器。

<details>
<summary>安装详细说明</summary>

### 裸金属

- 推荐 LXC 和 256MB 起的小型 VPS；caddy、sing-box、ansgo-panel 是独立 systemd 服务。
- `--no-caddy` 不部署 caddy 的 `:80/:443` 站点，让 nginx、宝塔或其他 Web 服务共存；NaiveProxy 仍使用独立端口。
- 未显式指定的代理端口与面板端口会在 `10000-65535` 随机生成，并避开冲突端口。

### Docker

- 推荐 KVM 或资源更充足的主机；all-in-one 容器以 host 网络运行，配置、密钥、证书和 acme 状态使用持久卷。
- 安装器会生成 `/etc/ansgo-docker/docker-compose.yml` 与权限为 600 的 `ansgo.env`；日常 compose 命令先执行 `cd /etc/ansgo-docker`。
- 可用 `--docker-mem <MB>` 覆盖容器内存硬上限。Docker Compose v1 不兼容当前升级流程，请使用 Compose v2。

### 证书

默认 `acme` 通过 Dynu DNS-01 签发，使用 `--dynu-key <DYNU_API_KEY>`。已有证书使用 `manual` 模式。

</details>

<details>
<summary>参数全集</summary>

以 `bash install.sh --help` 为准；除 `--landing` 外，未指定端口随机生成。

| 参数 | 说明 |
|---|---|
| `--domain <DOMAIN>` | 必填域名。 |
| `--dynu-key <KEY>` | Dynu API Key，ACME 自动签发凭证。 |
| `--email <EMAIL>` | ACME 注册邮箱，默认 `admin@<DOMAIN>`。 |
| `--cert-mode <acme 或 manual>` | 选择自动签发或已有证书。 |
| `--cert-fullchain <PATH>`、`--cert-privkey <PATH>` | manual 模式必填的绝对路径。 |
| `--ss-port`、`--anytls-port`、`--socks-port`、`--naive-port`、`--panel-port` | 指定监听端口；Naive 端口不要使用 `443`。 |
| `--panel-user`、`--panel-password`、`--panel-url-path` | 设置管理员、密码和面板 URL 路径。 |
| `--node-info <NAME>`（兼容 `--node-name`、`--panel-title`） | 指定节点信息基础名（驱动浏览器标题与节点 URI 名称前缀）。 |
| `--services <LIST>`（兼容 `--enable-services`） | 安装后自动启用的代理服务（`ss,anytls,socks,naive` / `all` / `none`）；不传时自动启用命令行显式配置了端口或凭证的服务。 |
| `--server-ip <IP>` | 显式公网入口 IPv4/IPv6；NAT/VPC 下建议填写。 |
| `--ss-password`、`--anytls-password`、`--anytls-uuid` | 指定 SS / AnyTLS 凭证。 |
| `--socks-user`、`--socks-password`、`--naive-user`、`--naive-password` | 指定 SOCKS5 / Naive 凭证。 |
| `--disguise-panel`、`--disguise-naive` | 伪装站：`proxy:<URL>` 或 `page`。 |
| `--docker`、`--docker-mem <MB>` | 启用 Docker 与设置容器内存硬上限。 |
| `--no-caddy` | 让其他 Web 服务占用 `:80/:443`。 |
| `--force-bin` | 强制重新获取 sing-box 与 caddy。 |
| `--non-interactive` | 禁止交互；自动化场景必须提供完整参数。 |
| `--landing --port <PORT>` | 切换为独立 Shadowsocks 落地机安装。 |
| `--uninstall`、`--purge` | 卸载；`--purge` 仅与 `--uninstall` 同用。 |

升级器参数：`--metal` / `--docker` 强制形态，`--ver vX.Y.Z` 指定版本，`--latest` 查询最新稳定版并升级（含同版本修复重装），`--yes` 跳过确认，`--auto` 供裸金属自动升级 timer 仅在发现更新时升级。

</details>

<details>
<summary>面板功能导览（3 页标签工作台 + 弹窗交互）</summary>

| 页面 | 用途 |
|---|---|
| 节点与服务 | 顶部紧凑运行概况 + 页内「代理服务」「落地服务」标签切换；高密度表格一目了然呈现协议、端口、运行/监听/防火墙状态，并通过独立弹窗完成节点详情与二维码查看、主备全链路健康诊断、新增/编辑配置与彻底删除清理。 |
| 面板与证书 | 页内划分为「访问与安全」「网络与伪装」「TLS 证书」三组独立标签页，不再长页堆叠；集中管理面板端口（修改自动同步防火墙）、URL 路径、管理员与锁定策略、公网入口 IP、伪装站及 ACME/手动证书（Docker 同步脚本弹窗查看）。 |
| 系统维护 | 页内划分为「概览与升级」「防火墙管理」「消息提醒」「迁移与恢复」「运行日志」五组独立标签页；集中查看系统资源与一键升级、核对并管理防火墙放行规则、配置 Telegram/SMTP 提醒、执行配置导入导出及按进程查看日志。 |

</details>

<details>
<summary>资源占用与上限</summary>

裸金属的三项服务使用 `/etc/systemd/system/<UNIT>.service.d/10-ansgo-limits.conf`。生成器按可用内存设置 `MemoryHigh`、`MemoryMax`、`TasksMax`、`CPUWeight`、`OOMScoreAdjust` 和 `GOMEMLIMIT`；用户手动修改过的 drop-in 不会被升级静默覆盖。

| 对象 | 默认边界 |
|---|---|
| 项目日志 | `/var/log/ansgo/` 单文件超过 1MB 时裁剪，保留末尾 256KB。 |
| journald | 最多 50MB、单文件 10MB、运行时 16MB、最多保留 14 天；已有更严格设置时取更小值。 |
| 配置备份 | `/etc/ansgo-backup/`；每类默认 5 份，升级类最多 2 份，全部超过 200MB 时从最旧开始清理。 |
| Docker 日志 | json-file 轮转 `10m × 3`。 |
| Docker 资源 | 内存、内存+swap、PID 数和 CPU 受 compose 约束；安装时可用 `--docker-mem` 覆盖。 |

调整裸金属预算后执行：

```bash
systemctl daemon-reload
systemctl restart <UNIT>
```

</details>

<details>
<summary>备份与回滚</summary>

### 裸金属

```bash
# 日常备份、清理、恢复
ansgo-admin backup
ansgo-admin prune --yes
ansgo-admin restore /etc/ansgo-backup/<CATEGORY>-<TIMESTAMP>.tar.gz

# 升级日志与升级备份
tail -n 200 /var/log/ansgo/upgrade.log
ls -lt /etc/ansgo-backup/upgrade-*.tar.gz
```

### Docker（宿主机）

```bash
# 容器内日常备份、清理、恢复
docker exec ansgo ansgo-admin backup
docker exec ansgo ansgo-admin prune --yes
docker exec -it ansgo ansgo-admin restore /etc/ansgo-backup/<CATEGORY>-<TIMESTAMP>.tar.gz

# 宿主升级日志与升级器创建的 Docker 回滚归档
tail -n 200 /var/log/ansgo/upgrade.log
ls -lt /etc/ansgo-backup/docker-*.tar.gz
```

容器内 `ansgo-admin backup` 的归档位于 `/etc/ansgo-backup/`。自 **v1.6.2** 起，该目录是命名卷 `ansgo_backup`，升级脚本会为存量 Docker 部署自动补齐挂载，容器重建后仍保留；**v1.6.1 及更早版本**该目录不持久化，升级重建会丢失。宿主 `/etc/ansgo-backup/docker-*.tar.gz` 是统一升级器的回滚归档，与容器内日常备份不同。

恢复命令仅接受含 `manifest.json` 的归档。升级器的 Docker 归档用于自动回滚；常规人工恢复优先使用容器内 `ansgo-admin backup` 创建的归档。

</details>

<details>
<summary>卸载</summary>

```bash
# 自动识别裸金属 / Docker，保留配置、证书与 Docker 卷
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh | bash -s -- --uninstall

# 彻底删除配置、密钥、证书、备份、相关卷、镜像和受管调优文件
curl -fsSL https://raw.githubusercontent.com/6667084/ANS-GO/main/install.sh | bash -s -- --uninstall --purge
```

卸载必须在终端中输入 `yes` 确认；无 TTY 的 CI 或自动化环境不能安全替代人工确认。Docker 用户在宿主机执行，默认保留 `/etc/ansgo-docker/` 和数据卷，`--purge` 才删除。

</details>

<details>
<summary>故障排查</summary>

| 现象 | 裸金属 | Docker（宿主机） |
|---|---|---|
| 升级失败或界面未变化 | `tail -n 200 /var/log/ansgo/upgrade.log` | 同左；确认在宿主执行升级命令。 |
| 服务启动失败 | `journalctl -u ansgo-panel -u sing-box -u caddy -n 200 --no-pager` | `cd /etc/ansgo-docker && docker compose logs --tail=200 ansgo` |
| 服务被 systemd 限流 | `systemctl reset-failed <UNIT> && systemctl restart <UNIT>` | `docker exec ansgo systemctl reset-failed <UNIT> && docker exec ansgo systemctl restart <UNIT>` |
| 磁盘紧张 | `ansgo-admin prune --yes` | `docker exec ansgo ansgo-admin prune --yes`；不要执行全局 `docker system prune`。 |
| 证书签发或续期失败 | `tail -n 200 /var/log/ansgo/cert-issue.log` | `docker exec ansgo ansgo-admin logs all`，并检查 compose 日志。 |
| 面板不可访问 | `ansgo-admin status && ansgo-admin logs panel` | `docker exec ansgo ansgo-admin status && docker exec ansgo ansgo-admin logs panel` |

手动证书模式不能使用 `cert renew`；存量 Docker 若遇证书过期会以告警降级启动并保留面板可访问，可登录后在「证书管理」续签或同步新证书，若容器已处于 `Restarting` / `Exited` 状态也可直接在宿主机运行一键升级恢复。远端落地不通时，在节点信息页或落地服务页点击「健康检测」可并发排查主节点与全部备用节点（区分 SOCKS5 鉴权失败、代理超时与 TCP 不可达），编辑或新建前也可先「试测主/备远端」；SS2022 还要求两端时间同步。

</details>

<details>
<summary>架构</summary>

```text
Browser / Client
      |
HTTPS panel / proxy protocols
      |
+------------------------+------------------------+
|                                                 |
裸金属：systemd                                  Docker：all-in-one
|                                                 |
ansgo-panel + caddy + sing-box                    容器内 systemd + 持久卷
      |
      +--> ansgo-admin（SSH / docker exec 离线维护）
      +--> 后台消息提醒（Telegram Bot / 邮箱 SMTP）
      +--> 可选 AnyTLS 落地 -> 主远端（SS / SOCKS5）+ 多备节点故障自动转移（selector + 回环 clash_api）
```

`ansgo-genconf` 只读取 `panel.json` 与 `secrets.env`，校验通过后原子替换 caddy / sing-box 运行配置。存在启用故障转移的落地时按需启用回环 `clash_api` 与 `selector` 出站组，实现零重启热切换；关闭落地远端出口时走 direct。

</details>

<details>
<summary>仓库结构</summary>

```text
ANS-GO/
├── AGENTS.md                   # 工程规范与唯一事实来源
├── install.sh                  # 新安装、落地机、卸载与 purge
├── deploy/
│   ├── upgrade.sh              # 裸金属 / Docker 统一升级器
│   ├── ansgo-admin             # SSH / 容器离线管理命令
│   ├── ansgo-limits            # 资源、日志、备份和迁移共享实现
│   ├── ansgo-genconf           # caddy / sing-box 配置生成与预检
│   ├── ansgo-landing.sh        # 独立 Shadowsocks 落地机安装脚本
│   ├── Dockerfile.allinone     # Docker all-in-one 多架构镜像构建
│   ├── docker-compose.yml      # Docker all-in-one 编排模板
│   ├── docker/entrypoint.sh    # 容器初始化、证书校验与服务启动入口
│   ├── systemd/                # sing-box / caddy / autoupgrade unit
│   └── panel/                  # Go 面板与嵌入式 Web 前端
├── docs/                       # 各版本 Release Notes 与运维指南
└── scripts/                    # 安装、升级、清理、生成与 UI 回归测试
```

</details>

<details>
<summary>版本历史</summary>

### v1.13.0

- **代理服务与落地节点三视图切换（图标 / 列表 / 分栏）与自定义排序持久化**：
  - 「代理服务」与「落地节点」均新增 **`图标` / `列表` / `分栏`** 三种展示方式一键切换并持久化偏好（`localStorage`），满足批量概览、紧凑清单与主从详情工作台三种操作场景。
  - 全面支持 **自定义拖拽排序**（Pointer Capture 真实条目抬起、间隙落点指示线、边缘自动滚动、FLIP 动效、窄屏单列纵向自适应、`Esc` 取消）、**键盘抓取移动**（`Space`/`Enter` + 方向键 / `Home` / `End`）以及 **单点 `↑`/`↓` 排序按钮**，通过 `POST /api/services/reorder` 与 `POST /api/landings/reorder` 在跨进程文件锁内原子落盘且零进程重启；导出与覆盖导入同步保留代理服务自定义排序。
- **纯出站落地彻底净化与升级后前端版本一致性保障**：
  - 后端 `POST /api/landings` 省略 `enabled/port/password` 时默认创建纯出站落地，不生成冗余入站密钥；纯出站落地健康检测显式标记 `pure_outbound` 且隐藏误导性 `:0` 监听诊断行；兼容旧版保留入站的落地条目仍保留对应徽标与 URI/故障转移入口。
  - 修复面板在线升级后浏览器不刷新继续运行旧版内存 JS 的根因：升级完成自动弹出可延后刷新弹窗（存在未保存草稿或弹窗时改为顶部非阻塞横幅绝不丢草稿），新增 `<meta name="ansgo-ui-version">` 与 `X-ANSGO-Version` 响应头版本偏移检测及防循环保护，会话过期暂存并恢复弹窗草稿，宿主机升级指引自动携带 `--latest --yes`。
- **深度安全与一致性加固**：
  - 历史落地入站迁移前校验代理服务上限、平铺完整级联链并在启动期 `sing-box` 应用失败时完整回滚；统一 `ansgo-genconf` 与 Go 故障转移管理器的 BFS 级联展开；覆盖导入仅替换落地列表时校验完整生效链路阻止静默改道；旧接口主槽位镜像按严格稳定 ID 选取且不随展示排序或启停漂移；`ansgo-admin panel-port` 补齐跨进程配置锁。

详见 [v1.13.0 release notes](docs/release-v1.13.0.md)。

### v1.12.0

- **节点服务编辑就近提示（绝不被弹窗遮挡）**：
  - 修复原生 `<dialog>` 顶层弹窗遮挡右下角全局 Toast 的问题；全部输入校验、随机生成（🎲）、URI 解析、端口冲突、SS2022 密钥长度及服务端报错提示统一直接显示在对应输入框下方（附非颜色图标与无障碍 `aria-invalid` / `aria-describedby` 关联，失败自动聚焦首个错误项），弹窗底部同步内置顶层提示条。
- **防火墙非受保护端口自定义来源 IP 控制**：
  - 保留 SSH（解析 `sshd_config`）与当前 `panel_port` 永久受保护（禁止删除与禁止限制来源 IP）；其余代理端口与自定义端口均支持配置 **IPv4 / IPv6 单地址与 CIDR 网段白名单**，全量适配 `ufw`、`firewalld`（rich rules）、`nftables`（`ip`/`ip6 saddr`）与 `iptables`/`ip6tables`（`-s`）。
  - 规则替换严格执行「先增新规则 → 再删旧规则」防瞬断，支持按 `rule_id` 精确删除单条来源规则、一键填入当前管理员 IP 及改端口自动迁移白名单；Docker 形态同步支持编辑端口来源策略并实时生成 4 套带来源 IP 的宿主机放行命令。
- **标准服务与落地节点单一配置源重构（去重）**：
  - 「落地节点」（`landings_schema: 4`）精简为纯协议（Shadowsocks / SOCKS5）与远端节点定义（含双草稿、URI 一键解析与连通性试测），移除重复的入站端口/密码与冗余故障转移配置；列表展示实时绑定引用关系，被引用落地禁止误删。
  - `sing-box` 承载的 `AnyTLS` / `Shadowsocks` / `SOCKS5` 代理服务支持在编辑弹窗内直接选择主出口落地与有序兜底落地（含 `direct`），服务卡片直接呈现出口状态与故障转移热切条（`/api/services/failover-switch`）；`NaiveProxy`（Caddy 承载）保持直连说明无冗余控件；存量升级自动将旧版启用入站的独立落地无损迁入 `services[]`。

详见 [v1.12.0 release notes](docs/release-v1.12.0.md)。

### v1.11.0

- **代理服务全量支持删除并清理（含默认 4 协议槽位）**：
  - 解除默认槽位（`anytls` / `naive` / `ss` / `socks`）仅允许停用、不可删除的限制，支持在面板一键「删除并停用」并同步清理 `secrets.env` 中对应的历史密钥；删除后需要时可通过「+ 新增代理服务」随时重新创建。
  - 修复全部代理服务清空为空列表（`services: []`）时的 JSON 序列化与 `ansgo-genconf` 兼容性，确保无代理服务时仅保留面板与 `:443` 伪装站正常运行。
- **裸金属防火墙自动放行与可视化防火墙管理**：
  - 新增 `deploy/panel/firewall.go` 与 `/api/firewall*` 系列接口，自动适配 `ufw`、`firewalld`、`nftables`、`iptables`/`ip6tables` 及无防火墙环境；在裸金属部署下修改代理/落地/面板端口、新建/启停/删除服务或导入配置时，默认自动同步放行新端口（并支持开启“自动清理已移除/旧端口”）。
  - 面板「系统维护 → 防火墙管理」直观展示当前防火墙后端、系统已放行规则列表、ANS-GO 所需端口与真实监听/放行对账状态，支持一键同步全部必需端口、手动新增/删除规则与弹窗查看原始规则集；全程强制保护 SSH（自动解析 `sshd_config`）与面板端口，严禁添加 `DROP`/`REJECT` 规则防止锁死服务器；Docker 形态自动切换为宿主对账与放行命令指引。
  - 同步升级 `ansgo-admin firewall` 离线命令，兼容 `ufw`/`firewalld`/`nft`/`iptables` 并支持 `[tcp|udp|both]` 协议参数；健康检测新增端口防火墙状态巡检。
- **面板界面深度重构：页内选项卡 + 原生弹窗交互**：
  - 彻底告别长页面纵向堆叠，三大页面全部升级为真正的 ARIA 页内水平选项卡（「节点与服务」分代理/落地；「面板与证书」分访问安全/网络伪装/TLS 证书；「系统维护」分概览升级/防火墙管理/消息提醒/迁移恢复/运行日志）。
  - 代理服务与落地服务改用高密度响应式清单，将「新增/编辑」「查看连接参数与二维码」「主备全链路健康诊断」「删除确认」「防火墙规则操作」「提醒历史」「Docker 证书同步脚本」全部迁移至原生 `<dialog>` 模态弹窗，并优化移动端体验与暗/亮主题对比度。

详见 [v1.11.0 release notes](docs/release-v1.11.0.md)。

### v1.10.0

- **面板界面 10 页精简为 3 页一体化工作台**：
  - 将原 10 个分散标签页整合为「**节点与服务**」「**面板与证书**」「**系统维护**」3 页（保留全部旧路由别名兼容），实现代理服务与落地服务同卡查看连接参数、复制 URI/二维码、全链路检测、日志直达与原地编辑；面板端口收口至「面板与证书」唯一修改点。
- **全栈安全、事务一致性与运维脚本深度加固（全量审计修复）**：
  - **安全与认证**：管理员会话 Cookie 按面板 `url_path` 隔离路径并清除历史 `/` Cookie、Caddy `:443` 伪装反代移除 `Cookie`/`Set-Cookie`、状态变更接口补齐同源 `Origin`/`Sec-Fetch-Site` CSRF 校验；修改管理员账号或密码立即撤销全部旧会话；严格校验导入 bcrypt 哈希长度/字符集/cost；脱敏通知导入在端点变化时拒绝复用旧凭据；SOCKS5 探测带凭据时禁止降级无认证 `0x00`；SMTP `auto` 拒绝静默回退明文。
  - **事务与并发**：默认代理槽位与扩展实例统一走单事务 `/api/services/update`（仅提交变更字段，无变化或仅改名称不重启共享代理进程）；修复 `reloadProxyServices` 漏掉仅开启扩展多端口服务的问题、`services.go` 事务回滚误用新配置闭包、`transfer.go` `merge` 覆盖默认槽位及 Clash API 端口联动重载；同一落地巡检/手动切换串行化防竞态，区分控制面错误与真实节点故障；`POST /api/settings` 严格校验 URL 路径并实测面板端口占用。
  - **Docker 与脚本可靠性**：修复 `ansgo_restore` 在 Docker 命名卷挂载点 `EBUSY` 失败问题（支持原地分阶段原子恢复）、容器重建自动幂等重装 ACME crontab、`ansgo-sync-manual-cert` 持锁检查 `cert_mode == manual` 且先暂存再校验消除 TOCTOU、引入 `/etc/ansgo/.initialized` 防首装失败被误判存量降级、加固 `upgrade.sh` 停机恢复/回滚/代理就绪校验与 `install.sh` 卸载归属判定，面板与 `ansgo-admin` 共享跨进程配置锁。
- **前后端效率与交互细节优化**：
  - `GET /api/landings` 降为单次读盘一致快照、配置导入合并为单次原子写 `secrets.env`、HTTP 请求解码移出全局写锁、轻量化 `deploy_mode` 下发免去节点/面板页调用 `/api/system/info`；前端实现兜底选择器收起态懒加载、导入旧包即时作废与变更影响明细展示、导入忙碌防切页、重置凭证保草稿、公网 IP 迟到不覆盖手工输入、`authEpoch` 防迟到 401 误踢及升级轮询超时退避。

详见 [v1.10.0 release notes](docs/release-v1.10.0.md)。

### v1.9.0

- **配置与节点信息可选 / 全选导入导出**：
  - 新增 `GET /api/config/overview`、`POST /api/config/export`、`POST /api/config/import`（独立 2MB 体积上限）及面板侧边栏「导入导出」页面。
  - 支持全选或按模块及单个代理/落地节点精选导出标准 JSON 配置包（含敏感凭证开关与所选节点 URI 批量复制），导入支持覆盖恢复 / 增量合并、干跑预检、端口冲突自动避让、故障转移依赖重映射、证书安全保护与事务失败自动完整回滚。

详见 [v1.9.0 release notes](docs/release-v1.9.0.md)。

### v1.8.0

- **代理服务多端口 / 多实例支持**：
  - 新增 `services_schema: 1` 多实例模型（上限 64 条），支持同协议（AnyTLS、NaiveProxy、Shadowsocks-2022、SOCKS5）或不同协议配置多个独立监听端口、独立凭证、独立 URI/二维码与全局跨进程端口冲突校验；保留 4 个默认槽位与原有 `secrets.env` 键名及旧 API 100% 兼容。
- **落地服务兜底简化 + 一键升级无感自动拆分迁移**：
  - 故障转移简化为按优先级直接从已有落地服务（或 `direct` 本机直连）有序选择兜底节点（`failover_ids[]`，支持多跳 BFS 级联、互备防环与纯备用落地，落地总数上限提升至 64）。
  - 存量部署执行一键升级时，`ansgo_migrate` 与 Go 面板启动迁移会自动将旧版内联 `failover_remotes[]` 拆分为独立纯备用落地服务（`enabled: false`，相同远端自动去重、自动分配不冲突端口并补齐密钥），再按原优先级合并写入 `failover_ids[]`，升级不中断现有主备顺序。
- **清理域名自动验证备用 OAuth2 认证**：
  - 统一使用 Dynu API Key（`dns_dynukey.sh`），彻底清理历史 OAuth2 备用参数、脚本分支与旧字段（升级迁移自动清理 `panel.json` 残留旧键）。
- **全栈系统排查与网络响应效率优化（裸金属 + Docker）**：
  - 升级内核网络调优 `ansgo_tune`（自动加载 `tcp_bbr`、启用 `tcp_notsent_lowat=16384`、扩大连接队列与按内存自适应 socket 缓冲，支持内容指纹升级并保留用户手改），并补齐 Docker 宿主机安装/升级与落地机的网络调优；`sing-box` 出站配置 `connect_timeout: 5s` 与 TCP keepalive，`Caddyfile` 统一启用 `auto_https off`。
  - 移除 Docker Compose 默认硬 `cpus: 1.0` 配额避免多核 CFS 节流尾延迟，清理容器启动前无效 `systemctl` 调用，提升 `sing-box`/`caddy` 的 `TasksMax=256`。
  - 优化 Go 面板并发与响应速度：移除只读 GET 接口误持的全局写锁、引入单次读盘缓存、合并 `systemctl is-active` 批量查询、健康检测改用纯 Go `/proc/net/tcp{,6}` 监听检查、Docker 跳过无效 `timedatectl`、启用 SQLite WAL 与按需 gzip 压缩、故障转移巡检改为有界并发加单周期共享探测缓存。

详见 [v1.8.0 release notes](docs/release-v1.8.0.md)。

### v1.7.5

- **运行时与工具链版本升级**：
  - `sing-box` 由 `1.13.13` 升级至 **`1.14.6`**（同步更新 Docker 镜像、GitHub Releases 资产与裸金属安装脚本，并完成全配置预检与 `clash_api` 运行验证）。
  - Go 工具链升级至 **`1.27.4`**（Docker 与 CI 同步切换 `golang:1.27-alpine`），面板依赖升级至 `golang.org/x/crypto v0.59.0` 与 `modernc.org/sqlite v1.63.0`。
- **项目文档与发版流水线同步**：
  - 全面更新 `README.md`、`deploy/README.md`、`AGENTS.md` 与 `docs/`：补齐「消息提醒」页面导览、升级器 `--latest` 参数、一步创建落地/URI 导入/主备全链路健康检测与组件版本基线说明。
  - 优化 CI 发布流水线，自动读取 `docs/release-vX.Y.Z.md` 生成 GitHub Release 说明；修正 `deploy/ansgo-landing.sh` 提示页面名（「出口落地」→「落地服务」）、`deploy/Dockerfile.allinone` 阶段注释及 `scripts/panel-ui-fixture.mjs` 遗留版本号。

详见 [v1.7.5 release notes](docs/release-v1.7.5.md)。

### v1.7.4

- **主备节点全链路运行检测**：
  - 节点信息页与落地服务页的「健康检测」现同步并发检测本机入站、**主节点与全部备用节点**（内联 `failover_remotes[]` + 级联备落地 + `direct` 兜底），直接展示逐项协议、地址、延迟与错误原因；任一备用节点异常即标示「需要关注」，纯备用落地（入站关闭）也可直接测远端。
  - 补齐 SOCKS5 协议级鉴权与真实 HTTP 代理连通性探测，修复故障转移「立即检测」在主节点失败或已转移状态下漏测备节点的问题，并新增保存前草稿预检测接口 `/api/landings/probe`。
- **新增落地服务一步到位**：
  - 「新增落地服务」单屏整合入站、主远端（SS / SOCKS5）与故障转移备用节点配置，一次提交原子生效并自动展开新卡片；支持入站端口留空自动分配或随机生成、密码留空自动生成、填写远端即自动启用远端出口，以及 `ss://` / `socks5://` 节点 URI 一键解析填入。

详见 [v1.7.4 release notes](docs/release-v1.7.4.md)。

### v1.7.3

- **修复落地故障转移 sing-box 配置校验失败**：修正 `ansgo-genconf` 生成 `selector` 出站组时的字段名拼写（`interrupt_existing_connections` → `interrupt_exist_connections`），彻底解决启用备用转移节点时 `sing-box check` 报 `unknown field` 的问题。
- **安装体验升级（自动启用服务 + 直接输出面板信息 + `--node-info`）**：
  - 安装时命令行显式指定了端口或凭证的代理服务现会自动启用并启动（裸金属与 Docker 同步生效），并新增 `--services` / `--enable-services`（支持 `ss,anytls,socks,naive` / `all` / `none`）显式控制；未指定任何服务参数时保持原有“面板按需开启”语义。
  - 新增 `--node-info`（兼容 `--node-name` / `--panel-title`）安装参数并在交互安装与部署完成摘要中展示节点信息。
  - 优化 Docker 安装等待与输出逻辑：即使首次 ACME 证书签发受 DNS/凭证影响走自签降级启动，也会等待面板就绪、打印最近签发日志并直接输出完整的 Web 面板地址、账号、首次密码与各服务状态（即便彻底失败也会打印已生成的凭证）。
- **面板主题默认跟随系统**：Web 控制台默认跟随操作系统浅色/深色外观（无首屏闪烁并实时响应系统切换），顶栏按钮支持三态循环切换（跟随系统 / 浅色 / 深色）。

详见 [v1.7.3 release notes](docs/release-v1.7.3.md)。

### v1.7.2

- **修复 Docker 升级/重启遇过期证书进入重启死循环的问题**：已有部署在手动证书过期或 ACME 续签暂时失败时改为告警并降级启动，保证管理面板与非 TLS 代理服务可恢复，不再静默退出 `1` 导致回滚也失败；首次安装仍严格拒绝过期或无效证书。
- **增强升级器恢复与诊断能力**：Docker 升级器现支持直接接管并恢复处于 `Restarting` / `Exited` 状态的 `ansgo` 容器（离线安全备份卷与配置迁移）；升级健康检查失败在自动回滚前会输出容器状态与最近日志，裸金属 `ansgo-genconf` 失败也会直接打印日志便于定位。

详见 [v1.7.2 release notes](docs/release-v1.7.2.md)。

### v1.7.1

- **落地故障转移支持多远端备节点**：每个落地服务可直接新增多个 Shadowsocks 与 SOCKS5 远端转移节点（上限 16 个），支持自定义名称、协议切换、优先级排序与移除，并与可选兜底备节点（其他落地或本机直连 `direct`）共同组成有序故障转移链。

详见 [v1.7.1 release notes](docs/release-v1.7.1.md)。

### v1.7.0

- **落地服务故障自动转移**：主落地故障自动零重启无痛热切换至备节点（支持互备、级联及直连兜底），主节点恢复后平滑回切。
- **后台消息提醒**：新增 Telegram Bot 与邮箱 SMTP 提醒渠道，覆盖落地故障转移/恢复、核心服务异常、证书临期、登录锁定与升级结果，支持即时测试与历史日志。
- **极简 UI 升级与全栈加固**：控制台升级为极简高对比风格；全面修复后端、脚本、Docker 与 CI 安全事务问题；升级器新增 `--latest` 选项。

详见 [v1.7.0 release notes](docs/release-v1.7.0.md)。

### v1.6.2

- 面板「忘记密码」等 SSH 兜底提示区分部署形态：登录页同时列出裸金属与 Docker（`docker exec -it ansgo ansgo-admin panel-pass`）命令，登录后按实际形态显示。
- Docker 日常备份目录 `/etc/ansgo-backup` 改为命名卷 `ansgo_backup`，容器重建/升级后不再丢失；升级脚本自动为存量部署补挂载。
- README 按裸金属 / Docker 分开教程与常用命令，默认只展开核心一键命令。

详见 [v1.6.2 release notes](docs/release-v1.6.2.md)。

### v1.6.1

- Docker 升级仅最小化编辑原始 compose，不会把 `env_file` 凭证展开写回文件。
- 拉镜像前预检磁盘，只清理本项目可确认无用的旧镜像；修复 `pipefail` 下的备份校验问题。
- `--uninstall --purge` 清理本项目所有版本镜像与受管调优文件，旧安装器可自动补装共享库。

详见 [v1.6.1 release notes](docs/release-v1.6.1.md)。

### v1.6.0

- 落地服务改为独立 SS / SOCKS5 草稿与事务化保存。
- 控制台新增暗/亮主题、移动端抽屉、未保存提示和“系统维护”页。
- 裸金属与 Docker 统一资源、日志、备份和可恢复升级边界。

详见 [v1.6.0 release notes](docs/release-v1.6.0.md)；更早版本、下载资产和校验文件以 GitHub Releases 为准。

</details>

<details>
<summary>安全提示</summary>

- 不要把 API Key、密码、节点 URI、真实 IP 或真实域名写进 issue、日志或提交。
- 手动设置密码时避免 shell 历史泄露；优先交互安装或安全的变量注入方式。
- `--server-ip` 应填写客户端实际可连接的公网入口，而不是 NAT/VPC 的公网出口猜测值。
- 安装器与升级器可为单次命令设置 `ANSGO_RAW_BASE`、`ANSGO_REL_BASE`、`ANSGO_RELEASE_API` 下载源覆盖；覆盖源必须保持官方路径结构、版本和可信校验资产。

</details>
