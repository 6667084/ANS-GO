#!/usr/bin/env python3
"""隔离运行真实 genconf，覆盖模型兼容、只读、原子校验、权限与并发锁。"""
import ast
import base64
import copy
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


SCRIPT = Path(__file__).resolve().parents[1] / "deploy/ansgo-genconf"
SOURCE = SCRIPT.read_text().split("<<'PYEOF'\n", 1)[1].rsplit("\nPYEOF", 1)[0]
ast.parse(SOURCE)


def run(root, mode="sing-box", ok=True):
    result = subprocess.run(
        ["bash", str(SCRIPT), mode], env={**os.environ, "ANSGO_ROOT": str(root)},
        capture_output=True, text=True, timeout=15,
    )
    assert (result.returncode == 0) == ok, result.stdout + result.stderr
    return result


def main():
    with tempfile.TemporaryDirectory(prefix="ansgo-genconf-test-") as temporary:
        root = Path(temporary)
        conf = root / "etc/ansgo/panel.json"
        secrets = root / "etc/ansgo/secrets.env"
        generated = root / "etc/sing-box/config.json"
        caddy = root / "etc/caddy/Caddyfile"
        conf.parent.mkdir(parents=True)
        key = base64.b64encode(bytes(16)).decode()
        secrets.write_text(
            f"SS_KEY={key}\nANYTLS_PASS=example-pass\nANYTLS_UUID=example-uuid\n"
            "NAIVE_USER=example-user\nNAIVE_PASS=example-pass\n"
            "LANDING_1_PASS=example-pass\nLANDING_1_UUID=example-uuid\n"
        )
        base = {
            "domain": "your-domain.com", "panel_port": 15608,
            "svc_ss_enabled": "false", "svc_anytls_enabled": "false",
            "svc_naive_enabled": "false", "caddy_enable": "false",
            "landings_schema": 2,
            "landings": [{
                "id": "1", "name": "example", "port": 23001, "enabled": True,
                "remote_type": "ss", "remote_enabled": True,
                "remote_host": "old-invalid",
                "remote_ss": {"host": "your-domain.com", "port": 8388,
                              "method": "2022-blake3-aes-128-gcm", "password": key},
                "remote_socks": {"host": "your-domain.com", "port": 1080,
                                 "user": "example-user", "password": "example-pass"},
            }],
        }

        def generate(cfg):
            conf.write_text(json.dumps(cfg))
            before = conf.read_bytes()
            run(root)
            assert conf.read_bytes() == before, "生成器回写 panel.json"
            assert generated.stat().st_mode & 0o777 == 0o600
            return json.loads(generated.read_text())

        cfg = copy.deepcopy(base)
        out = generate(cfg)["outbounds"][-1]
        assert out["type"] == "shadowsocks" and out["server"] == "your-domain.com"
        assert out["password"] == key and out["server_port"] == 8388
        cfg["landings"][0]["remote_type"] = "socks"
        out = generate(cfg)["outbounds"][-1]
        assert out["type"] == "socks" and out["username"] == "example-user"
        cfg["landings"][0]["remote_type"] = "ss"
        assert generate(cfg)["outbounds"][-1]["password"] == key
        cfg["landings"][0]["remote_enabled"] = False
        assert len(generate(cfg)["outbounds"]) == 1, "schema2 显式关闭被覆盖"

        legacy = copy.deepcopy(base)
        legacy.pop("landings_schema")
        landing = legacy["landings"][0]
        remote = landing.pop("remote_ss")
        landing.pop("remote_socks")
        landing.update({"remote_" + k: v for k, v in remote.items()})
        landing["remote_enabled"] = False
        assert generate(legacy)["outbounds"][-1]["type"] == "shadowsocks"
        legacy["landings_schema"] = 2
        assert len(generate(legacy)["outbounds"]) == 1
        landing.update(remote_type="socks", remote_enabled=True, remote_user="example-user",
                       remote_password="example-pass", remote_port=1080)
        assert generate(legacy)["outbounds"][-1]["type"] == "socks"

        # 密钥读取全程字面化，主入站与落地入站必须得到同一密码。
        original_secrets = secrets.read_text()
        cfg = copy.deepcopy(base)
        cfg.update(svc_anytls_enabled="true", anytls_port=23458)
        for value in ["two words", "a$b", "O'Reilly", r"abc\def", " padded "]:
            for wrapped in [value, "'"+value+"'", '"'+value+'"']:
                secrets.write_text(original_secrets.replace("ANYTLS_PASS=example-pass", "ANYTLS_PASS="+wrapped)
                                   .replace("LANDING_1_PASS=example-pass", "LANDING_1_PASS="+wrapped))
                inbounds = generate(cfg)["inbounds"]
                anytls = [x for x in inbounds if x["type"] == "anytls"]
                assert len(anytls) == 2 and all(x["users"][0]["password"] == value for x in anytls)
        secrets.write_text(original_secrets)
        print("PASS secrets: genconf 主/落地密码的空格、美元符号、单引号、反斜杠及包裹引号")

        # 模拟目标二进制，校验时正式文件应仍为旧版本，临时文件已是 0600。
        binary_dir = root / "usr/local/bin"
        binary_dir.mkdir(parents=True)
        checker = """#!{python}
import os, pathlib, sys, time
root=pathlib.Path(os.environ["ANSGO_ROOT"])
marker=root/"run/check-active"
fd=os.open(marker, os.O_CREAT|os.O_EXCL|os.O_WRONLY, 0o600)
try:
    path=pathlib.Path(sys.argv[sys.argv.index("-c")+1] if "-c" in sys.argv else sys.argv[sys.argv.index("--config")+1])
    assert path.stat().st_mode & 0o777 == 0o600
    if path.name.startswith(".ansgo-"):
        official=root/("etc/sing-box/config.json" if "-c" in sys.argv else "etc/caddy/Caddyfile")
        assert official.read_text()=="original-runtime"
    with (root/"run/check-calls").open("a") as f:
        f.write(path.name+"\\n")
    time.sleep(.05)
    if pathlib.Path(sys.argv[0]).name=="caddy" and (root/"run/fail-caddy").exists():
        sys.exit(1)
finally:
    os.close(fd)
    marker.unlink()
""".format(python=sys.executable)
        for name in ("sing-box", "caddy"):
            path = binary_dir / name
            path.write_text(checker)
            path.chmod(0o700)
        generated.write_text("original-runtime")
        caddy.parent.mkdir(parents=True)
        caddy.write_text("original-runtime")
        caddy.chmod(0o600)
        conf.write_text(json.dumps(base))
        (root / "run/fail-caddy").touch()
        before = conf.read_bytes()
        run(root, "all", ok=False)
        assert generated.read_text() == caddy.read_text() == "original-runtime"
        assert conf.read_bytes() == before
        assert not list(generated.parent.glob(".ansgo-*"))
        assert not list(caddy.parent.glob(".ansgo-*"))
        run(root, "validate", ok=False)
        # validate 与源文件/密钥无关，且两个校验均执行。
        conf.unlink()
        secrets.unlink()
        (root / "run/fail-caddy").unlink()
        run(root, "validate")
        conf.write_text(json.dumps(base))
        secrets.write_text(f"SS_KEY={key}\nANYTLS_PASS=p\nANYTLS_UUID=u\nNAIVE_USER=u\nNAIVE_PASS=p\nLANDING_1_PASS=p\nLANDING_1_UUID=u\n")
        # 只验证文件锁：两个 validate 若重叠，checker 的 O_EXCL 会失败。
        processes = [
            subprocess.Popen(["bash", str(SCRIPT), "validate"],
                             env={**os.environ, "ANSGO_ROOT": str(root)},
                             stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            for _ in range(2)
        ]
        for process in processes:
            out, err = process.communicate(timeout=15)
            assert process.returncode == 0, (out + err).decode()
        run(root, "all")
        assert generated.stat().st_mode & 0o777 == caddy.stat().st_mode & 0o777 == 0o600

        # 回归测试：disguise_* IPv6 URL 支持与非法注入拒绝、cert_dir 读取、按需密钥校验
        (binary_dir / "sing-box").unlink()
        (binary_dir / "caddy").unlink()
        cfg = copy.deepcopy(base)
        cfg.update(
            caddy_enable="true", svc_naive_enabled="false", svc_ss_enabled="false",
            svc_anytls_enabled="true", anytls_port=23458,
            cert_dir="/etc/ssl/custom-ansgo",
            disguise_panel="proxy:https://[2001:db8::1]:8443",
            landings=[],
        )
        conf.write_text(json.dumps(cfg))
        # 仅启用 anytls + caddy 伪装站，故意清空 SS_KEY/NAIVE_* 验证按需校验
        secrets.write_text("ANYTLS_PASS=only-at\nANYTLS_UUID=only-uuid\n")
        run(root, "all")
        cf_text = caddy.read_text()
        sb_data = json.loads(generated.read_text())
        assert "reverse_proxy https://[2001:db8::1]:8443 {" in cf_text, cf_text
        assert "header_up Host [2001:db8::1]" in cf_text, cf_text
        assert "tls /etc/ssl/custom-ansgo/fullchain.pem /etc/ssl/custom-ansgo/privkey.pem" in cf_text, cf_text
        assert sb_data["inbounds"][0]["tls"]["certificate_path"] == "/etc/ssl/custom-ansgo/fullchain.pem"
        # caddy 模式不要求 sing-box 密钥（甚至 secrets.env 为空也成功）
        secrets.write_text("")
        run(root, "caddy")
        # 非法 disguise_* URL 必须拒绝
        for bad_url in (
            "proxy:https://example.com { respond 200 }",
            "proxy:https://example.com #inject",
            "proxy:https://example.com\nrespond 200",
            "proxy:ftp://example.com",
            "proxy:not-a-url",
        ):
            bad_cfg = copy.deepcopy(cfg)
            bad_cfg["disguise_panel"] = bad_url
            conf.write_text(json.dumps(bad_cfg))
            run(root, "caddy", ok=False)
        print("PASS genconf: IPv6 伪装反代、非法 URL 注入拦截、cert_dir 生效、按目标模式与开关按需校验密钥")

        # 回归测试：落地故障转移（A->B、A<->B 互备、纯备节点关闭入站、A->direct、clash_api 端口冲突）
        secrets.write_text(
            f"SS_KEY={key}\nANYTLS_PASS=p\nANYTLS_UUID=u\nNAIVE_USER=u\nNAIVE_PASS=p\n"
            "LANDING_1_PASS=p1\nLANDING_1_UUID=u1\n"
            "LANDING_2_PASS=p2\nLANDING_2_UUID=u2\n"
            "SINGBOX_API_SECRET=fake-clash-api-secret\n"
        )
        fo_cfg = {
            "domain": "your-domain.com", "panel_port": 15608,
            "svc_ss_enabled": "false", "svc_anytls_enabled": "false",
            "svc_naive_enabled": "false", "caddy_enable": "false",
            "landings_schema": 2, "singbox_api_port": 19091,
            "landings": [
                {
                    "id": "1", "name": "NodeA", "port": 23001, "enabled": True,
                    "remote_type": "ss", "remote_enabled": True, "failover_id": "2",
                    "remote_ss": {"host": "203.0.113.10", "port": 8388, "method": "2022-blake3-aes-128-gcm", "password": key},
                    "remote_socks": {},
                },
                {
                    "id": "2", "name": "NodeB", "port": 23002, "enabled": False,
                    "remote_type": "socks", "remote_enabled": True, "failover_id": "direct",
                    "remote_ss": {},
                    "remote_socks": {"host": "203.0.113.20", "port": 1080, "user": "example-user", "password": "example-pass"},
                },
            ],
        }
        sb_fo = generate(fo_cfg)
        assert sb_fo["experimental"]["clash_api"]["external_controller"] == "127.0.0.1:19091"
        assert sb_fo["experimental"]["clash_api"]["secret"] == "fake-clash-api-secret"
        assert len(sb_fo["inbounds"]) == 1 and sb_fo["inbounds"][0]["tag"] == "landing-in-1"
        by_tag = {o["tag"]: o for o in sb_fo["outbounds"]}
        assert "landing-out-1" in by_tag and "landing-out-2" in by_tag
        assert by_tag["landing-out-2"]["type"] == "socks"
        sel = by_tag["landing-failover-1"]
        assert sel["type"] == "selector" and sel["outbounds"] == ["landing-out-1", "landing-out-2", "direct"]
        assert sel["default"] == "landing-out-1" and sel["interrupt_exist_connections"] is False
        assert "interrupt_existing_connections" not in sel
        assert sb_fo["route"]["rules"] == [{"inbound": ["landing-in-1"], "outbound": "landing-failover-1"}]

        # A<->B 互备不死循环且不重复生成 outbound
        fo_cfg["landings"][1]["enabled"] = True
        fo_cfg["landings"][1]["failover_id"] = "1"
        sb_mutual = generate(fo_cfg)
        tags = [o["tag"] for o in sb_mutual["outbounds"]]
        assert len(tags) == len(set(tags)), f"重复 outbound: {tags}"
        by_tag = {o["tag"]: o for o in sb_mutual["outbounds"]}
        assert by_tag["landing-failover-1"]["outbounds"] == ["landing-out-1", "landing-out-2"]
        assert by_tag["landing-failover-2"]["outbounds"] == ["landing-out-2", "landing-out-1"]

        # singbox_api_port 与面板/节点端口冲突时必须拒绝
        conflict_cfg = copy.deepcopy(fo_cfg)
        conflict_cfg["singbox_api_port"] = 23001
        conf.write_text(json.dumps(conflict_cfg))
        run(root, "sing-box", ok=False)

        # 关闭故障转移后不再生成 experimental.clash_api
        no_fo = copy.deepcopy(fo_cfg)
        no_fo["landings"][0]["failover_id"] = ""
        no_fo["landings"][1]["failover_id"] = ""
        sb_plain = generate(no_fo)
        assert "experimental" not in sb_plain

        # 回归测试：单落地直接配置多个内联 Shadowsocks + SOCKS5 failover_remotes（无需第二个落地服务）
        inline_cfg = {
            "domain": "your-domain.com", "panel_port": 15608,
            "svc_ss_enabled": "false", "svc_anytls_enabled": "false",
            "svc_naive_enabled": "false", "caddy_enable": "false",
            "landings_schema": 2, "singbox_api_port": 19092,
            "landings": [{
                "id": "1", "name": "SingleLanding", "port": 23001, "enabled": True,
                "remote_type": "ss", "remote_enabled": True, "failover_id": "",
                "remote_ss": {"host": "203.0.113.10", "port": 8388, "method": "2022-blake3-aes-128-gcm", "password": key},
                "remote_socks": {},
                "failover_remotes": [
                    {"id": "2", "name": "SOCKS备1", "type": "socks", "host": "203.0.113.31", "port": 1081, "user": "u1", "password": "p1"},
                    {"name": "SS备2", "type": "ss", "host": "203.0.113.32", "port": 8389, "method": "2022-blake3-aes-128-gcm", "password": key.rstrip("=")},
                ],
            }],
        }
        sb_inline = generate(inline_cfg)
        assert sb_inline["experimental"]["clash_api"]["external_controller"] == "127.0.0.1:19092"
        by_tag = {o["tag"]: o for o in sb_inline["outbounds"]}
        assert by_tag["landing-out-1-fb-2"]["type"] == "socks" and by_tag["landing-out-1-fb-2"]["username"] == "u1"
        assert by_tag["landing-out-1-fb-1"]["type"] == "shadowsocks" and by_tag["landing-out-1-fb-1"]["password"] == key
        sel = by_tag["landing-failover-1"]
        assert sel["outbounds"] == ["landing-out-1", "landing-out-1-fb-2", "landing-out-1-fb-1"]
        assert sel["default"] == "landing-out-1" and sel["interrupt_exist_connections"] is False
        assert "interrupt_existing_connections" not in sel
        assert sb_inline["route"]["rules"] == [{"inbound": ["landing-in-1"], "outbound": "landing-failover-1"}]

        # 内联转移节点 + direct 终极兜底
        inline_direct = copy.deepcopy(inline_cfg)
        inline_direct["landings"][0]["failover_id"] = "direct"
        sb_inline_d = generate(inline_direct)
        by_tag = {o["tag"]: o for o in sb_inline_d["outbounds"]}
        assert by_tag["landing-failover-1"]["outbounds"] == ["landing-out-1", "landing-out-1-fb-2", "landing-out-1-fb-1", "direct"]

        # 启用远端时非法内联转移节点必须拒绝
        bad_inline = copy.deepcopy(inline_cfg)
        bad_inline["landings"][0]["failover_remotes"][0]["password"] = ""
        conf.write_text(json.dumps(bad_inline))
        run(root, "sing-box", ok=False)

        # 关闭 remote_enabled 时保留草稿不报错，且不生成 clash_api
        bad_inline["landings"][0]["remote_enabled"] = False
        sb_draft_off = generate(bad_inline)
        assert "experimental" not in sb_draft_off and len(sb_draft_off["outbounds"]) == 1
        print("PASS failover: 落地故障转移 selector/clash_api、多内联 SS/SOCKS 转移节点、纯备节点、互备防环、端口冲突检测")
    print("PASS: 新旧 SS/SOCKS、双草稿、显式禁用、源配置只读、临时校验、失败原子性、0600、validate 退出码、并发文件锁")


if __name__ == "__main__":
    main()
