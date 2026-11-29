# SSH 加固指南（部署后可选操作）

> 本指南为**部署后人工加固步骤**，不在 `install.sh` 自动执行范围内。所有涉及端口、IP、密钥路径与时间戳处均为占位符，请按实际环境替换。

## 目标与原则

- 启用 ED25519 公钥认证并禁用密码登录（`PermitRootLogin prohibit-password`、`PasswordAuthentication no`）。
- 将 SSH 迁移至自定义高位端口 `<SSH_PORT>`（避开代理与面板端口）。
- 不随意修改防火墙默认策略（避免锁死 SSH）。

## 1. 准备与验证公钥（保留当前会话）

```bash
# 本地生成密钥
ssh-keygen -t ed25519 -f ~/.ssh/your_key -N ""

# 上传公钥到服务器 /root/.ssh/authorized_keys 后，在新终端确认公钥登录成功
ssh -i ~/.ssh/your_key root@<SERVER_IP>
```

## 2. 备份并写入 SSH Drop-in

```bash
TS=$(date +%Y%m%d%H%M%S)
mkdir -p "/etc/ansgo-backup-ssh-harden-${TS}"
cp -a /etc/ssh/sshd_config /etc/ssh/sshd_config.d "/etc/ansgo-backup-ssh-harden-${TS}/"
[ -f /etc/sysctl.d/99-ansgo-tune.conf ] && cp -a /etc/sysctl.d/99-ansgo-tune.conf "/etc/ansgo-backup-ssh-harden-${TS}/"

cat > /etc/ssh/sshd_config.d/10-hardening.conf <<'EOF'
Port <SSH_PORT>
PermitRootLogin prohibit-password
PasswordAuthentication no
KbdInteractiveAuthentication no
MaxAuthTries 3
LoginGraceTime 30
X11Forwarding no
AllowAgentForwarding no
EOF

sshd -t
```

## 3. 重启并关闭默认 22 端口 Socket Activation

> Debian 12+ 使用 `ssh.socket` 监听 22 端口；不 mask 则重启后 22 端口可能被重新拉起。

```bash
# 保持当前会话不断开！
systemctl restart sshd

# 在新终端验证新端口 + 密钥登录成功后，再执行：
systemctl mask ssh.socket
```

可选 sysctl 网络加固（仅 KVM / 支持写入该内核参数的环境，追加至 `/etc/sysctl.d/99-ansgo-tune.conf`）：

```ini
net.ipv4.conf.all.send_redirects = 0
net.ipv4.conf.default.send_redirects = 0
net.ipv4.conf.all.log_martians = 1
net.ipv4.conf.default.log_martians = 1
```

## 4. 回滚方式

```bash
rm -f /etc/ssh/sshd_config.d/10-hardening.conf
systemctl unmask ssh.socket
systemctl restart sshd
```

若密钥遗失且无法登录，需通过主机商控制台（VNC / LXC console）恢复。
