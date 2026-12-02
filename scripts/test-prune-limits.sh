#!/usr/bin/env bash
# 全部路径放临时根目录，macOS / Debian 均不触碰宿主 /etc。
set -euo pipefail
PROJECT=$(cd "$(dirname "$0")/.." && pwd)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
export ANSGO_ROOT="$TMP/root" ANSGO_LIB="$PROJECT/deploy/ansgo-limits"
source "$ANSGO_LIB"
mkdir -p "$ANSGO_ROOT/etc/ansgo" "$ANSGO_ROOT/proc/self" "$ANSGO_ROOT/sys/fs/cgroup/test"
printf '{"backup_keep":2}\n' > "$ANSGO_ROOT/etc/ansgo/panel.json"
printf 'MemTotal: 262144 kB\n' > "$ANSGO_ROOT/proc/meminfo"
printf '0::/test\n' > "$ANSGO_ROOT/proc/self/cgroup"
printf 'max\n' > "$ANSGO_ROOT/sys/fs/cgroup/memory.max"
printf '268435456\n' > "$ANSGO_ROOT/sys/fs/cgroup/test/memory.max"
ansgo_limits
python3 - "$ANSGO_ROOT" <<'PY'
import pathlib,sys
root=pathlib.Path(sys.argv[1])
for unit,maximum,high,gomem,oom in [('sing-box',96,76,60,-500),('caddy',64,51,40,-400),('ansgo-panel',48,38,30,500)]:
    s=(root/('etc/systemd/system/'+unit+'.service.d/10-ansgo-limits.conf')).read_text()
    for value in ['# managed-by: ansgo','MemoryMax=%sM'%maximum,'MemoryHigh=%sM'%high,
                  'GOMEMLIMIT=%sMiB'%gomem,'OOMScoreAdjust=%s'%oom,'LimitNOFILE=65535']:
        assert value in s, (unit,value,s)
print('PASS limits: 256MB 下限、GOMEMLIMIT、OOM 优先级及 fd 上限')
PY
printf 'MemTotal: 8388608 kB\n' > "$ANSGO_ROOT/proc/meminfo"
printf '536870912\n' > "$ANSGO_ROOT/sys/fs/cgroup/test/memory.max"
[ "$(ansgo_memory_mb)" = 512 ]
ansgo_limits
grep -q 'MemoryMax=179M' "$ANSGO_ROOT/etc/systemd/system/sing-box.service.d/10-ansgo-limits.conf"
ANSGO_MEM_MB=8192 ansgo_limits
grep -q 'MemoryMax=128M' "$ANSGO_ROOT/etc/systemd/system/ansgo-panel.service.d/10-ansgo-limits.conf"
printf '[Service]\nMemoryMax=77M\n' > "$ANSGO_ROOT/etc/systemd/system/caddy.service.d/10-ansgo-limits.conf"
ansgo_limits >/dev/null
grep -q 'MemoryMax=77M' "$ANSGO_ROOT/etc/systemd/system/caddy.service.d/10-ansgo-limits.conf"
echo 'PASS limits: cgroup v2 实际预算、面板上限、用户 drop-in 保留'
mkdir -p "$ANSGO_ROOT/etc/systemd/journald.conf.d"
printf '[Journal]\nSystemMaxUse=8M\nRuntimeMaxUse=4M\n' > "$ANSGO_ROOT/etc/systemd/journald.conf.d/size.conf"
ANSGO_MEM_MB=256 ansgo_tune
ANSGO_MEM_MB=256 ansgo_tune
grep -q 'SystemMaxUse=8M' "$ANSGO_ROOT/etc/systemd/journald.conf.d/60-ansgo.conf"
grep -q 'RuntimeMaxUse=4M' "$ANSGO_ROOT/etc/systemd/journald.conf.d/60-ansgo.conf"
grep -q '^# ansgo-hash: ' "$ANSGO_ROOT/etc/sysctl.d/99-ansgo-tune.conf"
grep -q '^net\.ipv4\.tcp_notsent_lowat = 16384$' "$ANSGO_ROOT/etc/sysctl.d/99-ansgo-tune.conf"
grep -q '^net\.core\.rmem_max = 2621440$' "$ANSGO_ROOT/etc/sysctl.d/99-ansgo-tune.conf"
ANSGO_MEM_MB=2048 ansgo_tune
grep -q '^net\.core\.rmem_max = 7500000$' "$ANSGO_ROOT/etc/sysctl.d/99-ansgo-tune.conf"
printf '\n# user custom tune\n' >> "$ANSGO_ROOT/etc/sysctl.d/99-ansgo-tune.conf"
cp "$ANSGO_ROOT/etc/sysctl.d/99-ansgo-tune.conf" "$TMP/user-tune"
ANSGO_MEM_MB=256 ansgo_tune > "$TMP/tune-output"
cmp "$ANSGO_ROOT/etc/sysctl.d/99-ansgo-tune.conf" "$TMP/user-tune"
grep -q '保留用户网络调优配置' "$TMP/tune-output"
echo 'PASS tune: 保留 size.conf，自适应内存 sysctl 缓冲区与指纹升级，严格保留用户编辑'
python3 - "$ANSGO_ROOT" <<'PY'
import os,sys
root=sys.argv[1]
os.makedirs(root+'/root',exist_ok=True)
open(root+'/root/ansgo-cert-issue.log','wb').write(b'x'*1048577)
PY
ansgo_logs_init
[ -L "$ANSGO_ROOT/root/ansgo-cert-issue.log" ]
[ "$(wc -c < "$ANSGO_ROOT/var/log/ansgo/cert-issue.log" | tr -d ' ')" = 262144 ]
printf 'tail\n' >> "$ANSGO_ROOT/root/ansgo-cert-issue.log"
grep -q tail "$ANSGO_ROOT/var/log/ansgo/cert-issue.log"
echo 'PASS logs: 旧日志迁移、兼容软链接、1MB/256KB 裁剪'
python3 - "$ANSGO_ROOT" <<'PY'
import os,pathlib,sys,time
root=pathlib.Path(sys.argv[1]); backup=root/'etc/ansgo-backup'; backup.mkdir()
for category in ('manual','upgrade'):
    for i in range(1,5): (backup/(category+'-2026010%s-000000.tar.gz'%i)).write_bytes(b'x'*100)
for i in range(1,5):
    p=root/('etc/ansgo-backup-upgrade-2025010%s-000000'%i);p.mkdir();(p/'file').write_bytes(b'x'*100)
for sub,name,age in [('etc/ansgo/probe-tmp','old.json',700),('etc/ansgo/probe-tmp','fresh.json',0),
                     ('tmp','sing-box-stale',700),('tmp','sing-box-fresh',0),('tmp','unrelated',700)]:
    p=root/sub/name;p.parent.mkdir(parents=True,exist_ok=True);p.write_text('test')
    os.utime(p,(time.time()-age,time.time()-age))
(backup/'user-file').write_text('keep')
# 模拟旧 admin 的宽权限双份备份，并放链接验证不越界 chmod。
for suffix in ('', '.tar.gz'):
    p=root/('etc/ansgo-backup-20260101-000000'+suffix)
    if suffix: p.write_bytes(b'secrets');p.chmod(0o644)
    else:
        p.mkdir();p.chmod(0o755)
        (p/'secrets.env').write_text('EXAMPLE=secret');(p/'secrets.env').chmod(0o644)
outside=root/'outside';outside.write_text('keep mode');outside.chmod(0o644)
(backup/'outside-link').symlink_to(outside)
PY
# 升级和 prune 共用权限修复，幂等且不需要删除备份。
ansgo_secure_backups
ansgo_secure_backups
python3 - "$ANSGO_ROOT" <<'PY'
import pathlib,sys
root=pathlib.Path(sys.argv[1])
directory=root/'etc/ansgo-backup-20260101-000000'
assert directory.stat().st_mode & 0o777 == 0o700
assert (directory/'secrets.env').stat().st_mode & 0o777 == 0o600
# 恢复成旧权限，确认 prune 自己也会修复，不依赖升级先跑过。
(directory/'secrets.env').chmod(0o644)
directory.chmod(0o644)
(root/'etc/ansgo-backup-20260101-000000.tar.gz').chmod(0o644)
PY
OUT=$(bash "$PROJECT/deploy/ansgo-admin" prune --yes)
printf '%s\n' "$OUT"
python3 - "$ANSGO_ROOT" "$OUT" <<'PY'
import pathlib,re,sys
root=pathlib.Path(sys.argv[1]); base=root/'etc/ansgo-backup'
assert len(list(base.glob('manual-*.tar.gz')))==2
assert len(list(base.glob('upgrade-*.tar.gz')))==2
assert len(list((root/'etc').glob('ansgo-backup-upgrade-*')))==2
assert not (root/'etc/ansgo/probe-tmp/old.json').exists()
assert (root/'etc/ansgo/probe-tmp/fresh.json').exists()
assert not (root/'tmp/sing-box-stale').exists()
assert (root/'tmp/sing-box-fresh').exists() and (root/'tmp/unrelated').exists()
assert (base/'user-file').exists()
assert re.fullmatch(r'FREED_BYTES=\d+',sys.argv[2].splitlines()[-1])
assert int(sys.argv[2].split('=')[-1])>0
for path in [base, root/'etc/ansgo-backup-20260101-000000']:
    assert path.stat().st_mode & 0o777 == 0o700
for path in [root/'etc/ansgo-backup-20260101-000000.tar.gz',
             root/'etc/ansgo-backup-20260101-000000/secrets.env', *base.glob('*.tar.gz')]:
    assert path.stat().st_mode & 0o777 == 0o600
assert (root/'outside').stat().st_mode & 0o777 == 0o644
print('PASS prune: 分类别保留、旧路径、10分钟边界、不清理无关文件、释放字节')
print('PASS backup permissions: 新旧位置 0700/0600，递归修复且不跟随链接')
PY
python3 - "$ANSGO_ROOT" <<'PY'
import pathlib,sys
p=pathlib.Path(sys.argv[1])/'etc/ansgo-backup/large-20260101-000000.tar.gz'
with p.open('wb') as f: f.truncate(201*1024*1024)
PY
bash "$PROJECT/deploy/ansgo-admin" prune --yes > "$TMP/size.out"
[ ! -f "$ANSGO_ROOT/etc/ansgo-backup/large-20260101-000000.tar.gz" ]
echo 'PASS prune: 200MB 总量上限'
# 备份只能留一份压缩包，SQLite 使用一致性快照，恢复覆盖 manifest 全部路径。
printf 'SAFE_KEY=abc\n' > "$ANSGO_ROOT/etc/ansgo/secrets.env"
python3 - "$ANSGO_ROOT" <<'PY'
import sqlite3,sys
with sqlite3.connect(sys.argv[1]+'/etc/ansgo/sessions.db') as db:
    db.execute('create table sessions(token text, expires integer)');db.execute("insert into sessions values ('test', 9999999999)")
PY
archive=$(ansgo_backup test /etc/ansgo/panel.json /etc/ansgo/secrets.env /etc/ansgo/sessions.db /etc/ansgo/absent)
python3 - "$archive" <<'PY'
import pathlib,sys
p=pathlib.Path(sys.argv[1])
assert p.stat().st_mode & 0o777 == 0o600
assert p.parent.stat().st_mode & 0o777 == 0o700
PY
printf 'broken' > "$ANSGO_ROOT/etc/ansgo/secrets.env"
printf 'new' > "$ANSGO_ROOT/etc/ansgo/absent"
ansgo_restore "$archive"
grep -q 'SAFE_KEY=abc' "$ANSGO_ROOT/etc/ansgo/secrets.env"
[ ! -e "$ANSGO_ROOT/etc/ansgo/absent" ]
[ "$(find "$ANSGO_ROOT/etc/ansgo-backup" -type d | wc -l | tr -d ' ')" = 1 ]
python3 - "$ANSGO_ROOT" <<'PY'
import sqlite3,sys
with sqlite3.connect(sys.argv[1]+'/etc/ansgo/sessions.db') as db:
    assert db.execute('select token from sessions').fetchone()[0]=='test'
PY
python3 - "$ANSGO_ROOT" <<'PY'
import sqlite3,sys
with sqlite3.connect(sys.argv[1]+'/etc/ansgo/sessions.db') as db:
    db.execute("update sessions set expires=1")
PY
bash "$PROJECT/deploy/ansgo-admin" prune --yes >/dev/null 2>&1
python3 - "$ANSGO_ROOT" <<'PY'
import sqlite3,sys
with sqlite3.connect(sys.argv[1]+'/etc/ansgo/sessions.db') as db:
    assert db.execute('select count(*) from sessions').fetchone()[0]==0
print('PASS prune: 过期会话清理')
PY
echo 'PASS backup: 单一 tar.gz、manifest 完整恢复、SQLite 一致快照'
# 嵌套链接必须递归解引用；循环/失效软链应跳过而不伪造文本文件。
mkdir -p "$ANSGO_ROOT/etc/ansgo/links-root/sub"
printf 'nested\n' > "$ANSGO_ROOT/etc/ansgo/links-root/sub/nested.txt"
ln -s sub "$ANSGO_ROOT/etc/ansgo/links-root/alias"
ln -s .. "$ANSGO_ROOT/etc/ansgo/links-root/sub/back"
ln -s /nonexistent-ansgo-target "$ANSGO_ROOT/etc/ansgo/links-root/sub/dangling"
link_archive=$(ansgo_backup links /etc/ansgo/links-root 2>/dev/null)
rm -rf "$ANSGO_ROOT/etc/ansgo/links-root"
ansgo_restore "$link_archive"
grep -q nested "$ANSGO_ROOT/etc/ansgo/links-root/alias/nested.txt"
[ ! -L "$ANSGO_ROOT/etc/ansgo/links-root/alias" ]
[ ! -e "$ANSGO_ROOT/etc/ansgo/links-root/sub/back" ]
[ ! -L "$ANSGO_ROOT/etc/ansgo/links-root/sub/back" ]
[ ! -e "$ANSGO_ROOT/etc/ansgo/links-root/sub/dangling" ]
[ ! -L "$ANSGO_ROOT/etc/ansgo/links-root/sub/dangling" ]
echo 'PASS backup: 嵌套链接递归解引用、循环/失效链接跳过且不伪造文本文件'
python3 - "$ANSGO_ROOT" "$ANSGO_LIB" <<'PY'
import io,json,os,sqlite3,subprocess,sys,tarfile,tempfile
root,lib=sys.argv[1:]
# 整目录备份也必须使用 SQLite backup API，不能把仍在 WAL 内的数据漏掉。
with sqlite3.connect(root+'/etc/ansgo/wal%.db') as db:
    db.execute('PRAGMA journal_mode=WAL')
    db.execute('CREATE TABLE committed(v TEXT)')
    db.execute("INSERT INTO committed VALUES ('in-wal')")
    db.commit()
    archive=subprocess.check_output(['bash','-c','source "$1"; ansgo_backup wal /etc/ansgo','_',lib],text=True).strip()
    with tempfile.TemporaryDirectory() as d:
        with tarfile.open(archive) as tar:
            assert not any(m.name.endswith(('-wal','-shm')) for m in tar)
            data=tar.extractfile('files/etc/ansgo/wal%.db').read()
        open(d+'/copy.db','wb').write(data)
        with sqlite3.connect(d+'/copy.db') as snap:
            assert snap.execute('SELECT v FROM committed').fetchone()[0]=='in-wal'
# manifest 中后续路径缺失时，前面路径也不能被部分提交。
archive=root+'/invalid.tar.gz'
manifest=[dict(path='etc/ansgo/secrets.env',exists=True,kind='file'),
          dict(path='etc/ansgo/missing',exists=True,kind='file')]
before=open(root+'/etc/ansgo/secrets.env','rb').read()
with tarfile.open(archive,'w:gz') as tar:
    for name,data in [('manifest.json',json.dumps(manifest).encode()),('files/etc/ansgo/secrets.env',b'BAD=changed\n')]:
        member=tarfile.TarInfo(name);member.size=len(data);tar.addfile(member,io.BytesIO(data))
res=subprocess.run(['bash','-c','source "$1"; ansgo_restore "$2"','_',lib,archive],capture_output=True)
assert res.returncode!=0
assert open(root+'/etc/ansgo/secrets.env','rb').read()==before
assert not any(n.startswith('.ansgo-restore-') for n in os.listdir(root+'/etc/ansgo'))
# Docker 命名卷挂载点目录原地恢复（ANSGO_FORCE_MOUNT_RESTORE=1）：不重命名目录根，内容完整还原且清理临时快照
mnt_dir = root + '/etc/ansgo/mnt-vol'
os.makedirs(mnt_dir, exist_ok=True)
open(mnt_dir + '/a.txt', 'w').write('v1')
mnt_inode_before = os.stat(mnt_dir).st_ino
mnt_archive = subprocess.check_output(['bash', '-c', 'source "$1"; ansgo_backup mnt /etc/ansgo/mnt-vol', '_', lib], text=True).strip()
open(mnt_dir + '/a.txt', 'w').write('v2')
open(mnt_dir + '/extra.txt', 'w').write('stale')
subprocess.run(['bash', '-c', 'ANSGO_FORCE_MOUNT_RESTORE=1 source "$1"; ANSGO_FORCE_MOUNT_RESTORE=1 ansgo_restore "$2"', '_', lib, mnt_archive], check=True)
assert os.stat(mnt_dir).st_ino == mnt_inode_before, '挂载点目录根 inode 不得改变'
assert open(mnt_dir + '/a.txt').read() == 'v1'
assert not os.path.exists(mnt_dir + '/extra.txt')
assert not any(n.startswith('.ansgo-restore-') for n in os.listdir(mnt_dir))
print('PASS backup: 整目录 WAL 一致快照、百分号路径、缺文件恢复失败保持原内容、Docker 挂载点原地恢复')
PY
# 证书同步：首次返回 10，第二次 0；模拟证书 mv 失败时旧对必须完整恢复。
SYNC="$PROJECT/deploy/ansgo-sync-manual-cert"
mkdir -p "$ANSGO_ROOT/host/manual-certs" "$ANSGO_ROOT/etc/ssl/ansgo"
printf '{"cert_mode":"manual"}\n' > "$ANSGO_ROOT/etc/ansgo/panel.json"
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$ANSGO_ROOT/host/manual-certs/privkey.pem"   -out "$ANSGO_ROOT/host/manual-certs/fullchain.pem" -days 1 -subj '/CN=your-domain.com' >/dev/null 2>&1
rc=0; ansgo_sync_once(){ ANSGO_ROOT="$ANSGO_ROOT" ANSGO_LIB="$ANSGO_LIB" bash "$SYNC" >/dev/null 2>&1; }
ansgo_sync_once || rc=$?; [ "$rc" = 10 ]
rc=0; ansgo_sync_once || rc=$?; [ "$rc" = 0 ]
echo 'PASS cert-sync: 首次 10、无变化 0'
cp "$ANSGO_ROOT/etc/ssl/ansgo/fullchain.pem" "$TMP/old-full"
cp "$ANSGO_ROOT/etc/ssl/ansgo/privkey.pem" "$TMP/old-key"
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$ANSGO_ROOT/host/manual-certs/privkey.pem" \
  -out "$ANSGO_ROOT/host/manual-certs/fullchain.pem" -days 1 -subj '/CN=your-domain.com' >/dev/null 2>&1
mkdir -p "$TMP/bin"
cat > "$TMP/bin/mv" <<'SH'
#!/bin/bash
case "$*" in *.ansgo-sync.*/fullchain.pem*) exit 1;; esac
exec /bin/mv "$@"
SH
chmod +x "$TMP/bin/mv"
rc=0; PATH="$TMP/bin:$PATH" ansgo_sync_once || rc=$?
[ "$rc" != 0 ] && [ "$rc" != 10 ]
cmp "$TMP/old-full" "$ANSGO_ROOT/etc/ssl/ansgo/fullchain.pem"
cmp "$TMP/old-key" "$ANSGO_ROOT/etc/ssl/ansgo/privkey.pem"
echo 'PASS cert-sync: 第二个 mv 注入失败后完整恢复旧证书与私钥'
# cert_mode=acme 时手动同步脚本必须直接退出 0 且不覆盖 ACME 证书
printf '{"cert_mode":"acme"}\n' > "$ANSGO_ROOT/etc/ansgo/panel.json"
rc=0; ansgo_sync_once || rc=$?; [ "$rc" = 0 ]
cmp "$TMP/old-full" "$ANSGO_ROOT/etc/ssl/ansgo/fullchain.pem"
cmp "$TMP/old-key" "$ANSGO_ROOT/etc/ssl/ansgo/privkey.pem"
echo 'PASS cert-sync: cert_mode=acme 时跳过手动同步不覆盖 ACME 证书'
printf '{"group2_enabled":"true","anytls2_port":23456,"ss_landing_host":"your-domain.com","ss_landing_port":8388,"svc_ss_enabled":"false"}\n' > "$ANSGO_ROOT/etc/ansgo/panel.json"
printf 'ANYTLS2_PASS=oldpass\nANYTLS2_UUID=oldid\n' > "$ANSGO_ROOT/etc/ansgo/secrets.env"
ansgo_migrate "$ANSGO_ROOT/etc/ansgo/panel.json" "$ANSGO_ROOT/etc/ansgo/secrets.env"
ansgo_migrate "$ANSGO_ROOT/etc/ansgo/panel.json" "$ANSGO_ROOT/etc/ansgo/secrets.env"
python3 - "$ANSGO_ROOT" <<'PY'
import json,os,sys
root=sys.argv[1]; c=json.load(open(root+'/etc/ansgo/panel.json'))
assert len(c['landings'])==1 and c['landings'][0]['enabled']
assert c['landings'][0]['remote_host']=='your-domain.com'
assert 'group2_enabled' not in c and 'landings_schema' not in c
assert c['auto_upgrade']=='false' and c['backup_keep']==5
assert 'LANDING_1_PASS=oldpass' in open(root+'/etc/ansgo/secrets.env').read()
assert os.stat(root+'/etc/ansgo/panel.json').st_mode & 0o777 == 0o600
print('PASS migration: 旧落地/凭证幂等迁移、0600、新字段默认值，保留 Go schema 迁移入口')
PY
# 测试一键升级自动将旧版内联 failover_remotes[] 拆分为独立备用落地服务 + 去重 + 密钥生成 + genconf 端到端通过
python3 - "$ANSGO_ROOT" "$PROJECT" <<'PYSPLIT'
import json, os, subprocess, sys
root, project = sys.argv[1], sys.argv[2]
conf = root + '/etc/ansgo/panel.json'
secrets = root + '/etc/ansgo/secrets.env'
key = 'AAAAAAAAAAAAAAAAAAAAAA=='
legacy = {
    'domain': 'your-domain.com', 'panel_port': 15608,
    'ss_port': 23456, 'anytls_port': 23457, 'socks_port': 23458, 'naive_port': 23459,
    'svc_ss_enabled': 'false', 'svc_anytls_enabled': 'false', 'svc_socks_enabled': 'false', 'svc_naive_enabled': 'false',
    'caddy_enable': 'false', 'landings_schema': 2, 'landing_next_id': 3,
    'landings': [
        {
            'id': '1', 'name': '主节点A', 'enabled': True, 'port': 23461,
            'remote_enabled': True, 'remote_type': 'ss',
            'remote_ss': {'host': '203.0.113.10', 'port': 8388, 'method': '2022-blake3-aes-128-gcm', 'password': key},
            'remote_socks': {},
            'failover_remotes': [
                {'id': '1', 'name': '共用SS备', 'type': 'ss', 'host': '203.0.113.30', 'port': 8389, 'method': '2022-blake3-aes-128-gcm', 'password': key.rstrip('=')},
                {'id': '2', 'name': '', 'type': 'socks', 'host': '203.0.113.31', 'port': 1081, 'user': 'u1', 'password': 'p1'},
            ],
            'failover_id': 'direct',
        },
        {
            'id': '2', 'name': '主节点B', 'enabled': True, 'port': 23462,
            'remote_enabled': True, 'remote_type': 'ss',
            'remote_ss': {'host': '203.0.113.11', 'port': 8388, 'method': '2022-blake3-aes-128-gcm', 'password': key},
            'remote_socks': {},
            'failover_remotes': [
                {'id': '1', 'name': '重复SS备', 'type': 'ss', 'host': '203.0.113.30', 'port': 8389, 'method': '2022-blake3-aes-128-gcm', 'password': key},
            ],
            'failover_id': '1',
        },
    ],
}
open(conf, 'w').write(json.dumps(legacy))
open(secrets, 'w').write('LANDING_1_PASS=p1\nLANDING_1_UUID=u1\nLANDING_2_PASS=p2\nLANDING_2_UUID=u2\n')
cmd = 'source "$ANSGO_LIB"; ansgo_migrate "$1" "$2"; ansgo_migrate "$1" "$2"'
subprocess.run(['bash', '-ec', cmd, '_', conf, secrets], check=True)
c = json.load(open(conf))
assert c['landings_schema'] == 3 and c['landing_next_id'] == 5
assert len(c['landings']) == 4, f"应去重拆分为 4 条落地: {c['landings']}"
assert c['landings'][0]['failover_ids'] == ['3', '4', 'direct']
assert c['landings'][1]['failover_ids'] == ['3', '1']
assert 'failover_remotes' not in c['landings'][0] and 'failover_id' not in c['landings'][0]
assert c['landings'][2]['enabled'] is False and c['landings'][2]['remote_enabled'] is True
assert c['landings'][2]['remote_ss']['password'] == key
assert c['landings'][3]['enabled'] is False and c['landings'][3]['name'] == '主节点A-备2'
sec_text = open(secrets).read()
for k in ('LANDING_3_PASS=', 'LANDING_3_UUID=', 'LANDING_4_PASS=', 'LANDING_4_UUID=', 'SINGBOX_API_SECRET='):
    assert k in sec_text, f'缺少迁移生成密钥 {k}'
# 立即执行 ansgo-genconf sing-box 验证无缝衔接
os.makedirs(root + '/etc/sing-box', exist_ok=True)
subprocess.run(['bash', project + '/deploy/ansgo-genconf', 'sing-box'], env={**os.environ, 'ANSGO_ROOT': root}, check=True)
sb = json.load(open(root + '/etc/sing-box/config.json'))
by_tag = {o['tag']: o for o in sb['outbounds']}
assert by_tag['landing-failover-1']['outbounds'] == ['landing-out-1', 'landing-out-3', 'landing-out-4', 'direct']
assert by_tag['landing-failover-2']['outbounds'] == ['landing-out-2', 'landing-out-3', 'landing-out-1', 'landing-out-4', 'direct']
print('PASS migration-split: 升级自动拆分 failover_remotes 为独立备用落地、去重、补密钥并直接通过 genconf')
PYSPLIT
# 管理标记仍在、但主体已被用户编辑时也不能覆盖。
file="$ANSGO_ROOT/etc/systemd/system/sing-box.service.d/10-ansgo-limits.conf"
printf '\n# user edit\n' >> "$file"
cp "$file" "$TMP/user-limits"
ANSGO_MEM_MB=2048 ansgo_limits > "$TMP/limits-output"
cmp "$file" "$TMP/user-limits"
grep -q '保留用户资源配置' "$TMP/limits-output"
echo 'PASS limits: 内容指纹匹配才更新，保留带管理标记的用户编辑'
python3 - "$ANSGO_ROOT" "$PROJECT" <<'PYCOMPAT'
import json, os, pathlib, re, shutil, subprocess, sys
root, project = map(pathlib.Path, sys.argv[1:])
conf = root/'etc/ansgo/panel.json'
secrets = root/'etc/ansgo/secrets.env'
admin = (project/'deploy/ansgo-admin').read_text()
def fn(name):
    return re.search(r'^'+re.escape(name)+r'\(\).*?^}', admin, re.M|re.S)[0]
for value in ['two words', 'a$b', "O'Reilly", r'abc\def', ' padded ']:
    for wrapped in [value, "'"+value+"'", '"'+value+'"']:
        conf.write_text(json.dumps(dict(svc_ss_enabled='false', landings=[])))
        secrets.write_text('ANYTLS_PASS='+wrapped+'\nANYTLS2_PASS='+wrapped+'\nANYTLS2_UUID=example-id\n')
        for suffix in ('', '-wal', '-shm'):
            p = root/('etc/ansgo/sessions.db'+suffix)
            p.touch(); p.chmod(0o644)
        command = 'source "$ANSGO_LIB"; ansgo_migrate "$1" "$2"; ansgo_migrate "$1" "$2"'
        subprocess.run(['bash','-ec',command,'_',str(conf),str(secrets)],check=True)
        text = secrets.read_text()
        assert 'ANYTLS_PASS='+wrapped+'\n' in text, repr(text)
        assert 'LANDING_1_PASS='+value+'\n' in text, repr(text)
        assert 'ANYTLS2_PASS=' not in text
        shell = fn('_secret')+'\n'+fn('_setsecret')+'\nSECRETS="$1"; _secret ANYTLS_PASS; _secret LANDING_1_PASS; _setsecret ANYTLS_PASS "$2"; _secret ANYTLS_PASS'
        out = subprocess.check_output(['bash','-ec',shell,'_',str(secrets),value],text=True)
        assert out.splitlines() == [value,value,value], repr(out)
        for suffix in ('', '-wal', '-shm'):
            assert (root/('etc/ansgo/sessions.db'+suffix)).stat().st_mode & 0o777 == 0o600
print('PASS secrets: 迁移幂等/逐字保留、admin 读写兼容四类历史密码；已有 SQLite/sidecar 权限修复')
for keep in (5, 1):
    base = root/'etc/ansgo-backup'
    shutil.rmtree(base); base.mkdir()
    conf.write_text(json.dumps(dict(backup_keep=keep)))
    for category in ('upgrade','manual'):
        for i in range(1,7):
            (base/(category+'-20261024-12000'+str(i)+'.tar.gz')).write_bytes(b'x')
    # 权限探针不是真实 SQLite 文件，清理前移除。
    for suffix in ('', '-wal', '-shm'):
        (root/('etc/ansgo/sessions.db'+suffix)).unlink()
    out = subprocess.check_output(['bash',str(project/'deploy/ansgo-admin'),'prune','--yes'],text=True)
    assert len(list(base.glob('upgrade-*'))) == min(keep,2)
    assert len(list(base.glob('manual-*'))) == keep
    assert re.search(r'^FREED_BYTES=\d+$',out,re.M)
    for suffix in ('', '-wal', '-shm'):
        (root/('etc/ansgo/sessions.db'+suffix)).touch()
print('PASS prune: 升级备份 min(2, backup_keep)，其他类别 backup_keep')
PYCOMPAT

# ---- 回归测试：expired cert 拒绝、chacha20 migrate、lockout prune、ansgo-admin 核心修复、ansgo-cert-issue exit 2 与 status 保留、dns_dynukey ----
python3 - "$ANSGO_ROOT" "$PROJECT" "$TMP" <<'PYREG'
import base64, json, os, pathlib, sqlite3, subprocess, sys, time
root, project, tmp = map(pathlib.Path, sys.argv[1:])
lib = str(project / 'deploy/ansgo-limits')
admin = str(project / 'deploy/ansgo-admin')
sync = str(project / 'deploy/ansgo-sync-manual-cert')
cert_issue = str(project / 'deploy/ansgo-cert-issue.sh')
dns_hook = str(project / 'deploy/dns_dynukey.sh')

# 1. ansgo-sync-manual-cert 拒绝过期证书
ca_dir = tmp / 'expired-ca'
ca_dir.mkdir()
(ca_dir / 'index.txt').write_text('')
(ca_dir / 'serial').write_text('01\n')
(ca_dir / 'ca.cnf').write_text(f"""[ca]
default_ca = CA_default
[CA_default]
dir = {ca_dir}
database = $dir/index.txt
serial = $dir/serial
new_certs_dir = $dir
default_md = sha256
policy = policy_any
[policy_any]
commonName = supplied
""")
subprocess.run(['openssl','req','-x509','-newkey','rsa:2048','-nodes',
                '-keyout',str(ca_dir/'ca.key'),'-out',str(ca_dir/'ca.crt'),
                '-days','365','-subj','/CN=TestCA'], check=True, capture_output=True)
subprocess.run(['openssl','req','-new','-newkey','rsa:2048','-nodes',
                '-keyout',str(ca_dir/'srv.key'),'-out',str(ca_dir/'srv.csr'),
                '-subj','/CN=your-domain.com'], check=True, capture_output=True)
subprocess.run(['openssl','ca','-batch','-config',str(ca_dir/'ca.cnf'),
                '-cert',str(ca_dir/'ca.crt'),'-keyfile',str(ca_dir/'ca.key'),
                '-startdate','20200101000000Z','-enddate','20200102000000Z',
                '-in',str(ca_dir/'srv.csr'),'-out',str(ca_dir/'srv.crt')], check=True, capture_output=True)
(root / 'etc/ansgo/panel.json').write_text(json.dumps({'cert_mode': 'manual'}))
(root / 'host/manual-certs/fullchain.pem').write_bytes((ca_dir / 'srv.crt').read_bytes())
(root / 'host/manual-certs/privkey.pem').write_bytes((ca_dir / 'srv.key').read_bytes())
r = subprocess.run(['bash', sync], env={**os.environ, 'ANSGO_ROOT': str(root), 'ANSGO_LIB': lib},
                   capture_output=True, text=True)
assert r.returncode == 3 and '过期' in r.stderr, (r.returncode, r.stdout, r.stderr)
print('PASS cert-sync: 拒绝已过期源证书')

# 2. ansgo_migrate 处理 2022-blake3-chacha20-poly1305 (32B) 及带空白的 SS_KEY
conf = root / 'etc/ansgo/panel.json'
secrets = root / 'etc/ansgo/secrets.env'
k32 = base64.b64encode(bytes(range(32))).decode()
conf.write_text(json.dumps(dict(svc_ss_enabled='true', ss_method='2022-blake3-chacha20-poly1305', landings=[])))
secrets.write_text(f'SS_METHOD=2022-blake3-chacha20-poly1305\nSS_KEY=  {k32.rstrip("=")}  \n')
subprocess.run(['bash', '-ec', 'source "$1"; ansgo_migrate "$2" "$3"', '_', lib, str(conf), str(secrets)], check=True)
sec_map = dict(line.split('=', 1) for line in secrets.read_text().splitlines() if '=' in line)
assert sec_map['SS_KEY'] == k32, sec_map
print('PASS migration: chacha20-poly1305 32 字节校验与 SS_KEY 空白规范化')

# 3. ansgo-admin prune SQLite lockout 精确清理（不误删近期未锁定失败计数）
db_path = root / 'etc/ansgo/sessions.db'
if db_path.exists(): db_path.unlink()
now = int(time.time())
with sqlite3.connect(db_path) as db:
    db.execute('CREATE TABLE sessions(token TEXT PRIMARY KEY, expires INTEGER)')
    db.execute('CREATE TABLE lockout(ip TEXT PRIMARY KEY, fails INTEGER, locked_until INTEGER, updated INTEGER NOT NULL DEFAULT 0)')
    db.execute("INSERT INTO lockout VALUES('recent-fail', 3, 0, ?)", (now - 60,))
    db.execute("INSERT INTO lockout VALUES('stale-fail', 2, 0, ?)", (now - 7200,))
    db.execute("INSERT INTO lockout VALUES('expired-lock', 5, ?, ?)", (now - 10, now - 600))
    db.execute("INSERT INTO lockout VALUES('active-lock', 5, ?, ?)", (now + 600, now))
subprocess.run(['bash', admin, 'prune', '--yes'],
               env={**os.environ, 'ANSGO_ROOT': str(root), 'ANSGO_LIB': lib}, check=True, capture_output=True)
with sqlite3.connect(db_path) as db:
    ips = {row[0] for row in db.execute('SELECT ip FROM lockout')}
assert ips == {'recent-fail', 'active-lock'}, ips
print('PASS prune: SQLite lockout 保留近期未锁定失败计数与有效锁定，仅清过期项')

# 4. ansgo-admin: AES-256 regen ss 32B & 失败回滚、manual cert status、unpaired OAuth、info URI、panel-port/firewall 校验、group2 status
mock_bin = tmp / 'admin-mock-bin'
mock_bin.mkdir()
(mock_bin / 'ansgo-genconf').write_text('#!/bin/sh\n[ "${TEST_FAIL_GENCONF:-0}" = 1 ] && exit 1\nexit 0\n')
(mock_bin / 'ansgo-genconf').chmod(0o755)
(mock_bin / 'systemctl').write_text('#!/bin/sh\nexit 0\n')
(mock_bin / 'systemctl').chmod(0o755)
custom_cert = root / 'etc/custom-certs/fullchain.pem'
custom_cert.parent.mkdir(parents=True, exist_ok=True)
custom_cert.write_bytes((ca_dir / 'ca.crt').read_bytes())
conf.write_text(json.dumps({
    'domain': 'your-domain.com', 'server_ip': '203.0.113.7', 'panel_title': '节点 A',
    'panel_port': 15608, 'ss_port': 23456, 'anytls_port': 8443, 'socks_port': 10808, 'naive_port': 44333,
    'ss_method': '2022-blake3-aes-256-gcm', 'svc_ss_enabled': 'true', 'svc_anytls_enabled': 'false',
    'svc_socks_enabled': 'false', 'svc_naive_enabled': 'true', 'caddy_enable': 'true',
    'cert_mode': 'manual', 'cert_fullchain': '/etc/custom-certs/fullchain.pem', 'cert_privkey': '/etc/custom-certs/privkey.pem',
    'dynu_api_key': '',
    'landings': [{'id': '1', 'name': '东京 #1', 'enabled': True, 'port': 24001, 'remote_enabled': False}]
}))
secrets.write_text(f'SS_METHOD=2022-blake3-aes-256-gcm\nSS_KEY={k32}\nANYTLS_PASS=atp\nNAIVE_USER=nu\nNAIVE_PASS=np\nLANDING_1_PASS=lp1\n')
admin_env = {**os.environ, 'ANSGO_ROOT': str(root), 'ANSGO_LIB': lib, 'PATH': str(mock_bin) + os.pathsep + os.environ['PATH']}
# regen ss -> 32B
subprocess.run(['bash', admin, 'regen', 'ss'], env=admin_env, check=True, capture_output=True)
new_k = dict(line.split('=', 1) for line in secrets.read_text().splitlines() if '=' in line)['SS_KEY']
assert len(base64.b64decode(new_k)) == 32 and new_k != k32
# regen ss 失败回滚 secrets.env
before_sec = secrets.read_text()
r = subprocess.run(['bash', admin, 'regen', 'ss'], env={**admin_env, 'TEST_FAIL_GENCONF': '1'}, capture_output=True, text=True)
assert r.returncode != 0 and secrets.read_text() == before_sec
# cert status manual
r = subprocess.run(['bash', admin, 'cert', 'status'], env=admin_env, check=True, capture_output=True, text=True)
assert 'manual' in r.stdout and 'custom-certs/fullchain.pem' in r.stdout and '剩余天数:' in r.stdout, r.stdout
# cert issue missing API Key
r = subprocess.run(['bash', admin, 'cert', 'issue'], env=admin_env, capture_output=True, text=True)
assert r.returncode != 0 and 'dynu_api_key' in r.stderr, r.stderr
# info URI
r = subprocess.run(['bash', admin, 'info'], env=admin_env, check=True, capture_output=True, text=True)
assert '@203.0.113.7:23456#节点_A-SS' in r.stdout, r.stdout
assert '@your-domain.com:44333#节点_A-NV' in r.stdout, r.stdout
assert 'AnyTLS' not in r.stdout and 'SOCKS5' not in r.stdout, r.stdout
assert '@203.0.113.7:24001/?sni=your-domain.com#节点_A-LD-东京__1' in r.stdout, r.stdout
# panel-port conflict & range
assert subprocess.run(['bash', admin, 'panel-port', '70000'], env=admin_env, capture_output=True).returncode != 0
assert subprocess.run(['bash', admin, 'panel-port', '23456'], env=admin_env, capture_output=True).returncode != 0
# firewall invalid port
assert subprocess.run(['bash', admin, 'firewall', 'open', 'abc'], env=admin_env, capture_output=True).returncode != 0
assert subprocess.run(['bash', admin, 'firewall', 'close', '70000'], env=admin_env, capture_output=True).returncode != 0
# group2 status reads secrets.env
r = subprocess.run(['bash', admin, 'group2', 'status'], env=admin_env, check=True, capture_output=True, text=True)
assert 'LANDING_1_PASS=lp1' in r.stdout, r.stdout
print('PASS admin: AES-256 regen 与回滚、manual cert status、缺 API Key 校验、info URI、端口校验、group2 status')

# 5. ansgo-cert-issue.sh: acme.sh exit 2 有效本地证书继续安装 + FAILED 具体原因不被 trap 覆盖
ci_dir = tmp / 'cert-issue-test'
ci_acme = ci_dir / 'acme'
ci_deploy = ci_dir / 'deploy'
ci_certdir = ci_dir / 'ssl'
ci_acme.mkdir(parents=True)
ci_deploy.mkdir(parents=True)
ci_certdir.mkdir(parents=True)
(ci_deploy / 'ansgo-cert-reload').write_text('#!/bin/sh\nexit 0\n')
(ci_deploy / 'ansgo-cert-reload').chmod(0o755)
(ci_deploy / 'dns_dynukey.sh').write_text('# stub\n')
(ci_acme / 'your-domain.com_ecc').mkdir()
(ci_acme / 'your-domain.com_ecc/fullchain.cer').write_bytes((ca_dir / 'ca.crt').read_bytes())
(ci_acme / 'your-domain.com_ecc/your-domain.com.key').write_bytes((ca_dir / 'ca.key').read_bytes())
fake_acme = ci_acme / 'acme.sh'
fake_acme.write_text(r'''#!/bin/sh
case "$1" in
  --set-default-ca|--register-account) exit 0 ;;
  --issue) exit "${TEST_ACME_ISSUE_RC:-2}" ;;
  --install-cert)
    [ "${TEST_ACME_INSTALL_FAIL:-0}" = 1 ] && exit 1
    while [ $# -gt 0 ]; do
      case "$1" in
        --key-file) cp "$ACME_HOME/your-domain.com_ecc/your-domain.com.key" "$2"; shift 2 ;;
        --fullchain-file) cp "$ACME_HOME/your-domain.com_ecc/fullchain.cer" "$2"; shift 2 ;;
        *) shift ;;
      esac
    done
    exit 0 ;;
esac
exit 0
''')
fake_acme.chmod(0o755)
ci_status = ci_dir / 'cert.status'
ci_env = {
    **os.environ, 'ANSGO_ROOT': str(root), 'ANSGO_LIB': lib,
    '_ANSGO_CERT_TIMED': '1', '_ANSGO_CERT_LOCK_HELD': '1',
    'DOMAIN': 'your-domain.com', 'EMAIL': 'admin@your-domain.com',
    'DYNU_API_KEY': 'fake-key', 'CERTDIR': str(ci_certdir),
    'STATUS_FILE': str(ci_status), 'ACME_HOME': str(ci_acme), 'ACME': str(fake_acme),
    'CERT_LOG': str(ci_dir / 'cert.log'), 'LOCK_FILE': str(ci_dir / 'cert.lock'),
    'ANSGO_DEPLOY_DIR': str(ci_deploy), 'ANSGO_RELOAD_BIN': str(ci_dir / 'reload-bin'),
}
if ci_status.exists(): ci_status.unlink()
r = subprocess.run(['bash', cert_issue], env={**ci_env, 'TEST_ACME_ISSUE_RC': '2'}, capture_output=True, text=True)
assert r.returncode == 0 and ci_status.read_text().strip() == 'SUCCESS', (
    r.returncode, r.stdout, r.stderr,
    ci_status.read_text() if ci_status.exists() else '',
    (ci_dir / 'cert.log').read_text() if (ci_dir / 'cert.log').exists() else '',
)
# install-cert 失败时保留 FAILED:install-cert，不被 trap 覆盖为 FAILED:exit-1
ci_status.unlink()
r = subprocess.run(['bash', cert_issue], env={**ci_env, 'TEST_ACME_ISSUE_RC': '0', 'TEST_ACME_INSTALL_FAIL': '1'}, capture_output=True, text=True)
assert r.returncode != 0 and ci_status.read_text().strip() == 'FAILED:install-cert', ci_status.read_text()
# exit 2 但本地证书过期 -> 失败且保留 FAILED
ci_status.unlink()
(ci_acme / 'your-domain.com_ecc/fullchain.cer').write_bytes((ca_dir / 'srv.crt').read_bytes())
r = subprocess.run(['bash', cert_issue], env={**ci_env, 'TEST_ACME_ISSUE_RC': '2'}, capture_output=True, text=True)
assert r.returncode != 0 and ci_status.read_text().strip() == 'FAILED', ci_status.read_text()
print('PASS cert-issue: acme exit 2 本地有效证书继续安装；过期/install-cert 失败保留具体 FAILED 状态')

# 6. dns_dynukey.sh: set -u 兼容 + 精确匹配 "statusCode":200
hook_test = f'''
set -eu
_err(){{ echo "ERR: $*" >&2; }}
_info(){{ :; }}
_debug(){{ :; }}
_debug2(){{ :; }}
_contains(){{ case "$1" in *"$2"*) return 0;; *) return 1;; esac; }}
_readaccountconf_mutable(){{ echo ""; }}
_saveaccountconf_mutable(){{ :; }}
_egrep_o(){{ grep -Eo "$1"; }}
_math(){{ echo $(($1 $2 $3)); }}
_get(){{ echo '{{"statusCode":200,"id":99,"domainName":"example.com"}}'; }}
_post(){{ echo "$TEST_POST_RESP"; }}
. "{dns_hook}"
DYNU_API_KEY=fake
_dynukey_rest GET "dns/getroot/example.com"
TEST_POST_RESP='{{"statusCode":500,"id":200123}}'
if dns_dynukey_add _acme-challenge.example.com txtval 2>/dev/null; then exit 1; fi
TEST_POST_RESP='{{"statusCode":200,"id":123}}'
dns_dynukey_add _acme-challenge.example.com txtval
'''
subprocess.run(['sh', '-c', hook_test], check=True)
print('PASS dns_dynukey: set -u 下 _data 可选，精确匹配 "statusCode":200 拒绝含 200 的错误响应')
PYREG
printf 'ALL PRUNE/LIMITS TESTS PASSED\n'
