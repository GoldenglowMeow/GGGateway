"""Black-box tests of the shipped /bin/sh installer without root, a daemon or network."""
import fcntl
import hashlib
import json
import os
from pathlib import Path
import pty
import re
import select
import struct
import subprocess
import tempfile
import termios
import unittest

SOURCE = Path(__file__).resolve().parents[1] / "ggg"

# Use real shell utilities, files, locks, terminals and signals. Intercept
# only the privileged commands and external services at the process boundary.
FAKE = r'''#!/bin/sh
set -eu
cd "$TEST_ROOT"
name=${0##*/}
case $name in
    id) echo 0; exit ;;
    sleep) exit 0 ;;
    uname) if [ "$1" = -m ]; then echo "${ARCH:-x86_64}"; else echo Linux; fi; exit ;;
    curl)
        while [ "$1" != -o ]; do shift; done
        case $3 in
            *api.github.com/*) file=page-${3##*=} ;;
            *) file=remote/${3##*/} ;;
        esac
        echo "get $file" >>calls
        cp "$file" "$2"; exit ;;
esac
[ -z "${GG_VERSION-}${GG_IMAGE-}${GG_ADMIN_KEY-}${COMPOSE_FILE-}" ] && [ "$GG_MANAGED" = 1 ] || exit 74
printf '%s %s\n' "$name" "$*" >>calls
signal_once() {
    if [ "${INTERRUPT-}" = "$1" ] && [ ! -e interrupted ]; then
        touch interrupted
        kill -s "${TEST_SIGNAL:-TERM}" "$PPID"
    fi
}
gateway() {
    case $1 in
        init)
            case " $* " in
                *' --check '*) if [ -e data/admin.key ]; then echo configured; else echo empty; fi ;;
                *' --password-stdin '*) cat >data/admin.key ;;
                *) test -f data/admin.key || echo generated >data/admin.key ;;
            esac ;;
        status) test ! -f unhealthy && echo '控制台 http://127.0.0.1:18080 · API 已停止' || exit 1 ;;
        admin) echo '管理地址 http://127.0.0.1:18080'; echo '管理密码 test' ;;
        start|stop|doctor) echo "$1" ;;
        *) exit 83 ;;
    esac
}
case $name in
    docker)
        case $1 in
            info) test ! -e no-daemon; exit ;;
            ps) if [ -f occupied ]; then echo container; fi; exit ;;
            image) test ! -e missing-image; exit ;;
            load) test "$2" = -i && cmp "$3" expected-archive || exit 78; rm -f missing-image; exit ;;
            compose) shift ;;
            *) exit 81 ;;
        esac
        if [ "$1" = version ]; then test ! -e no-compose; exit; fi
        [ "$1" = --project-name ] && [ "$2" = ggg-managed ] && [ "$3" = --project-directory ] &&
            [ "$4" = "$TEST_ROOT/etc" ] && [ "$5" = --env-file ] && [ "$6" = "$TEST_ROOT/etc/.env" ] &&
            [ "$7" = -f ] && [ -f "$8" ] || exit 82
        shift 8
        case $1 in
            config)
                if [ "$2" = --images ]; then printf 'gateway:1\nrenderer:1\n'; fi
                test ! -e bad-config ;;
            ps) if [ -f active ]; then echo container; fi ;;
            port) echo "127.0.0.1:$(sed -n 's/^GG_PORT=//p' etc/.env | tail -1)" ;;
            run) shift 5; gateway "$@" ;;
            exec)
                # Compose must not try to read the terminal from timeout's process group.
                if [ -t 0 ]; then exit 87; fi
                shift 4; gateway "$@" ;;
            up)
                test -f data/admin.key || echo generated >data/admin.key
                touch active
                signal_once up ;;
            down|stop) rm -f active ;;
            logs) if [ -f follow ]; then echo 'following logs'; read -r line; fi ;;
            pull) : ;;
            *) exit 84 ;;
        esac ;;
    systemctl)
        case $1 in
            is-active) test -f active ;;
            show) if [ -f occupied ]; then echo existing; fi ;;
            stop|disable) rm -f active; signal_once stop ;;
            start|restart) touch active; signal_once up ;;
            daemon-reload|enable|is-enabled) : ;;
            *) exit 85 ;;
        esac ;;
    getent) echo "gggateway:x:123:123::$TEST_ROOT/data:/usr/sbin/nologin" ;;
    stat) echo 123 ;;
    systemd-run) test ! -e no-browser ;;
    apt-get|dnf|pacman) rm -f no-browser ;;
    runuser) shift 4; gateway "$@" ;;
    chown|journalctl) : ;;
    *) exit 86 ;;
esac
'''


class ManagerTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.etc = self.root / "etc"
        self.state = self.etc / "deployment.json"
        self.manager = self.root / "bin/ggg"
        self.binary = self.root / "lib/gggateway"
        self.unit = self.root / "system/gggateway.service"
        self.password = self.root / "data/admin.key"
        self.active = self.root / "active"
        self.log = self.root / "calls"
        self.log.touch()
        self.os_release = self.root / "os-release"
        self.os_release.write_text('ID="debian"\n')
        self.tcp_table = self.root / "tcp"
        self.tcp_table.touch()
        self.password.parent.mkdir()
        self.unit.parent.mkdir()
        fake = self.root / "fake"
        fake.mkdir()
        tool = fake / "stub"
        tool.write_text(FAKE)
        tool.chmod(0o755)
        for name in ("id sleep uname curl docker systemctl getent stat systemd-run apt-get dnf pacman "
                     "runuser chown journalctl useradd").split():
            (fake / name).symlink_to(tool)
        text = SOURCE.read_text()
        for name, value in {
            "PATH": f"{fake}:/usr/bin:/bin", "ROOT": self.etc, "MANAGER": self.manager,
            "BINARY": self.binary, "DATA": self.password.parent, "UNIT": self.unit,
            "SYSTEMD": self.unit.parent, "OS_RELEASE": self.os_release, "TCP_TABLE": self.tcp_table,
        }.items():
            text, count = re.subn(rf"^{name}=.*$", f"{name}={value}", text, flags=re.M)
            self.assertEqual(count, 1)
        self.cli = self.root / "ggg"
        self.cli.write_text(text)
        self.cli.chmod(0o755)
        self.env = dict(os.environ, TEST_ROOT=str(self.root), GG_ADMIN_KEY="ignored",
                        COMPOSE_FILE="ignored", GG_VERSION="ignored", GG_IMAGE="ignored")
        self.release = self.package("1.2.0", "local release")

    def package(self, version, name, arch="amd64", docker_only=False):
        folder = self.root / name
        folder.mkdir(exist_ok=True)
        assets = {"ggg": self.cli.read_text() + f"# {version}\n",
                  "compose.yaml": "image: example:$" + "{GG_VERSION:-" + version + "}\n"}
        if not docker_only:
            assets[f"GGGateway-Linux-{arch}-v{version}"] = version
        sums = []
        for filename, body in assets.items():
            (folder / filename).write_text(body)
            sums.append(f"{hashlib.sha256(body.encode()).hexdigest()}  {filename}\n")
        (folder / "SHA256SUMS").write_text("".join(sums))
        return folder

    def invoke(self, *args, fail=False, shell=None, pipe=False, **variables):
        path = self.manager if self.state.is_file() else self.cli
        cmd = ([shell or "sh", "-s", "--"] if pipe else ([shell] if shell else []) + [str(path)])
        result = subprocess.run(cmd + [str(x) for x in args], cwd=self.root, env={**self.env, **variables},
                                input=path.read_text() if pipe else "", text=True, capture_output=True,
                                timeout=12, start_new_session=True)
        self.assertEqual(result.returncode == 0, not fail, (args, result.stdout, result.stderr))
        self.assertNotIn("unbound variable", result.stderr)
        self.assertNotIn("parameter not set", result.stderr)
        return result.stdout + result.stderr

    def install(self, mode="docker", *options, **kwargs):
        return self.invoke("install", mode, "--from-dir", self.release, "--auto-password", *options, **kwargs)

    def test_release_pages_and_local_version(self):
        def release(tag, **extra):
            files = ("ggg", "SHA256SUMS", "compose.yaml", "GGGateway-Linux-arm64-v" + tag[4:])
            return dict(
                body='text "go-v99.0.0" \\" [{ }], 中文', author={"name": "ggg", "tag_name": "go-v9.9.9"},
                assets=[dict(name=file, uploader={"name": "other"}, size=42, state="uploaded")
                        for file in files], tag_name=tag, **extra)
        missing = release("go-v1.20.0")
        missing["assets"][0]["state"] = "new"
        (self.root / "page-1").write_text(json.dumps([{"tag_name": "android-v1.0.0"}] * 100))
        (self.root / "page-2").write_text(json.dumps([
            release("ios-v3.0.0"), release("go-v2.0.0", prerelease=True), release("go-v2.1.0", draft=True),
            missing, release("go-v1.10.0"), release("go-v1.9.0"), release("go-v1.99.0-rc"),
        ], indent=2))
        self.package("1.10.0", "remote", arch="arm64")
        self.assertIn("1.10.0", self.invoke("docker", "--auto-password", pipe=True, ARCH="aarch64"))
        self.assertIn("pull", self.log.read_text())
        self.assertIn("没有可用", self.invoke("update", "--from-dir", self.release, "-y"))

    def test_checksum_version_and_offline_images(self):
        self.invoke("install", "docker", "--version", "1.3.0", "--from-dir", self.release, fail=True)
        self.invoke("install", "docker", "--version=1.2.0;echo", fail=True)
        (self.release / "ggg").write_text("corrupted")
        self.assertIn("校验失败", self.install("native", fail=True))
        self.assertFalse(self.binary.exists())
        self.release = self.package("1.2.1", "offline", docker_only=True)
        self.assertIn("镜像版本不符", self.install("docker", "--version", "1.2.0", fail=True))
        (self.root / "missing-image").touch()
        self.assertIn("本地缺少镜像", self.install(fail=True))
        (self.root / "missing-image").unlink()
        self.assertIn("1.2.1", self.install(shell="bash"))
        self.assertNotIn("get ", self.log.read_text())
        self.assertNotIn("pull\n", self.log.read_text())
        self.assertEqual(self.manager.stat().st_mode & 0o777, 0o755)
        self.assertEqual(self.state.stat().st_mode & 0o777, 0o600)
        self.assertEqual((self.etc / "compose.yaml").stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.manager.read_bytes(), (self.release / "ggg").read_bytes())

    def test_conflicts_and_prerequisites(self):
        for flag, msg in (("no-daemon", "无法连接 Docker"), ("no-compose", "插件"), ("occupied", "同名")):
            (self.root / flag).touch()
            self.assertIn(msg, self.install(fail=True))
            (self.root / flag).unlink()
        self.unit.touch()
        self.assertIn("未覆盖", self.install("native", fail=True))
        self.manager.parent.mkdir()
        self.manager.symlink_to("dangling")
        self.assertIn("已被占用", self.install(fail=True))
        self.manager.unlink()
        for address in ("0100007F", "00000000"):
            self.tcp_table.write_text(f"0: {address}:{28080:04X} 00000000:0000 0A\n")
            self.assertIn("无法监听", self.install("docker", "--port", 28080, fail=True))
        self.assertFalse(self.state.exists())
        self.assertFalse(self.password.is_file())

    def test_password_file_and_recover_first_start(self):
        args = ["install", "docker", "--from-dir", self.release]
        path = self.root / "password file"
        for value in ("short", " 密码需足够长" * 4, "a" * 257, "bad\nvalue", "aa\x00" * 12, "名字" * 4):
            path.write_text(value)
            self.assertIn("密码文件", self.invoke(*args, "--password-file", path, fail=True))
        self.assertIn("非交互安装", self.invoke(*args, fail=True))
        value = "中文密码测试$'\x60\\* abc!"
        path.write_text(value + "\r\n")
        (self.root / "unhealthy").touch()
        self.assertNotIn(value, self.invoke(*args, "--password-file", path, fail=True))
        self.assertFalse(self.manager.exists())
        self.assertFalse(self.state.exists())
        self.assertEqual(self.password.read_text(), value)
        (self.root / "unhealthy").unlink()
        self.assertIn("已有管理密码", self.invoke(*args, "--password-file", path, fail=True))
        self.assertIn("沿用", self.invoke(*args))
        self.assertNotIn(value, self.log.read_text())
        self.assertEqual(self.password.read_text(), value)

    def terminal(self, *args, pipe=False, path=None, rows=36, **variables):
        master, slave = pty.openpty()
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", rows, 90, 0, 0))

        def attach_terminal():
            os.setsid()
            fcntl.ioctl(slave, termios.TIOCSCTTY, 0)

        path = path or (self.manager if self.state.is_file() else self.cli)
        script = subprocess.PIPE if pipe else slave
        cmd = ["sh", "-s", "--", *args] if pipe else [path, *args]
        proc = subprocess.Popen(cmd, stdin=script, stdout=slave, stderr=slave, env={**self.env, **variables},
                                cwd=self.root, preexec_fn=attach_terminal)
        self.addCleanup(proc.wait, 4)
        self.addCleanup(proc.kill)
        if pipe:
            with proc.stdin:
                proc.stdin.write(path.read_bytes())

        def respond(message, answer, hidden=False, before_send=None):
            output = b""
            while message.encode() not in output:
                self.assertTrue(select.select([master], [], [], 5)[0], output.decode(errors="replace"))
                output += os.read(master, 4096)
            self.assertEqual(bool(termios.tcgetattr(slave)[3] & termios.ECHO), not hidden)
            if before_send:
                before_send()
            os.write(master, answer if isinstance(answer, bytes) else (answer + "\n").encode())
            return output.decode(errors="replace")
        return proc, respond

    def test_password_confirmation_and_terminal(self):
        for visible in (False, True):
            with self.subTest(visible=visible):
                proc, reply = self.terminal("install", "--from-dir", self.release, pipe=visible)
                menu = reply("请输入编号（直接回车选择 1）", "" if visible else "1")
                self.assertRegex(menu, r"请选择安装方式\s+1\. Docker Compose（推荐）\s+2\. 原生 systemd"
                                       r"\s+0\. 取消安装\s+请输入编号")
                reply("输入时显示密码", "y" if visible else "n")
                reply("管理密码：", "first-test-password", not visible)
                reply("再次输入：", "different-password", not visible)
                reply("管理密码：", "final-test-password", not visible)
                reply("再次输入：", "final-test-password", not visible)
                self.assertEqual(proc.wait(6), 0)
                self.assertEqual(json.loads(self.state.read_text())["mode"], "docker")
                self.assertEqual(self.password.read_text(), "final-test-password")
                self.assertNotIn("final-test-password", self.log.read_text())
                self.invoke("uninstall", "--yes")
                self.password.unlink()

    def test_menu_and_read_only_commands_do_not_hold_lock(self):
        self.install()
        proc, reply = self.terminal()
        with (self.etc / "manager.lock").open() as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            reply("请输入编号：", "5")
            reply("请输入编号：", "0")
            self.assertEqual(proc.wait(4), 0)
            self.assertIn("logs --tail 100 -f", self.log.read_text())
            self.assertIn("API 已停止", self.invoke("status"))
            self.assertIn("管理密码 test", self.invoke("admin"))
            self.assertIn("doctor", self.invoke("doctor"))
            self.assertIn("操作正在进行", self.invoke("api", "start", fail=True))
            self.assertIn("操作正在进行", self.invoke("stop", fail=True))
        self.invoke("api", "start")
        self.invoke("api", "stop")
        proc, reply = self.terminal()
        replacement = json.dumps({"version": "2.0.0", "mode": "native"})
        reply("请输入编号：", "2", before_send=lambda: self.state.write_text(replacement))
        self.assertIn("安装信息已变更", reply("请输入编号：", "0"))
        self.assertEqual(proc.wait(4), 0)
        self.assertTrue(self.active.exists())

    def test_first_menu_help_check_and_back_do_not_install(self):
        proc, reply = self.terminal(pipe=True, TERM="xterm", NO_COLOR="1")
        main = reply("请输入编号：", "2")
        self.assertRegex(main, r"未安装\s+请选择操作\s+1\. 安装 GG Gateway\s+2\. 检查安装环境"
                               r"\s+3\. 查看命令帮助\s+0\. 退出")
        self.assertNotIn("\033[", main)
        self.assertIn("Docker Compose 已就绪", reply("请输入编号：", "3"))
        self.assertIn("ggg install", reply("请输入编号：", "1"))
        self.assertIn("0. 返回上一级", reply("请输入编号（直接回车选择 1）", "0"))
        self.assertIn("未安装", reply("请输入编号：", "0"))
        self.assertEqual(proc.wait(4), 0)
        self.assertFalse(self.etc.exists())
        self.assertNotIn("get ", self.log.read_text())

    def test_local_menu_install_manage_and_uninstall(self):
        bundle = self.package("1.2.1", "offline kit", docker_only=True)
        installer = bundle / "ggg"
        installer.chmod(0o755)
        proc, reply = self.terminal(path=installer, TERM="xterm", rows=24)
        reply("请输入编号：", "1")
        mode = reply("请输入编号（直接回车选择 1）", "2")
        self.assertIn("本地安装包", mode)
        self.assertIn("本地包未包含", mode)
        reply("请输入编号（直接回车选择 1）", "")
        reply("输入时显示密码", "n")
        reply("管理密码：", "", hidden=True)
        main = reply("请输入编号：", "2")
        self.assertIn("GG Gateway v1.2.1", main)
        self.assertIn("网关状态", main)
        self.assertIn("API 状态", main)
        self.assertRegex(main, r"1\. 启动网关\s+2\. 停止网关\s+3\. 重启网关\s+4\. 查看管理地址和密码")
        self.assertIn("已停止", reply("请输入编号：", "1"))
        self.assertIn("运行中", reply("请输入编号：", "4"))
        with_password = reply("请输入编号：", "9")
        self.assertIn("管理地址 http://127.0.0.1", "\n".join(with_password.splitlines()[-24:]))
        self.assertIn("管理密码 test", with_password)
        reply("保留数据和配置", "y")
        self.assertIn("未安装", reply("请输入编号：", "0"))
        self.assertEqual(proc.wait(4), 0)
        self.assertFalse(self.state.exists())
        self.assertTrue(self.password.exists())
        self.assertNotIn("get ", self.log.read_text())

    def test_log_interrupt_and_failed_install_return_to_menu(self):
        (self.root / "unhealthy").touch()
        installer = self.release / "ggg"
        installer.chmod(0o755)
        proc, reply = self.terminal(path=installer)
        reply("请输入编号：", "1")
        reply("直接回车选择 1", "1")
        reply("输入时显示密码", "n")
        reply("管理密码：", "", hidden=True)

        def healthy():
            self.assertFalse(self.manager.exists())
            self.assertFalse(self.state.exists())
            (self.root / "unhealthy").unlink()
            (self.root / "follow").touch()

        self.assertIn("控制台未就绪", reply("请输入编号：", "1", before_send=healthy))
        reply("直接回车选择 1", "1")
        self.assertIn("沿用", reply("请输入编号：", "5"))
        reply("following logs", b"\x03")
        self.assertIn("请选择操作", reply("请输入编号：", "0"))
        self.assertEqual(proc.wait(4), 0)
        self.assertTrue(self.active.exists())

    def test_checksum_before_loading_packaged_images(self):
        (self.root / "missing-image").touch()
        archive = self.release / "images.tar"
        content = b"fixture"
        (self.root / "expected-archive").write_bytes(content)
        with (self.release / "SHA256SUMS").open("a") as sums:
            sums.write(f"{hashlib.sha256(content).hexdigest()}  images.tar\n")
        for data in (b"wrong", content):
            archive.write_bytes(data)
            proc, reply = self.terminal("install", "docker", "--from-dir", self.release, "--auto-password")
            reply("是否从安装包导入", "y")
            self.assertEqual(proc.wait(6) == 0, data == content)
            self.assertEqual("docker load" in self.log.read_text(), data == content)

    def test_browser_check_and_package_install(self):
        (self.root / "no-browser").touch()
        self.assertIn("浏览器检查未通过", self.install("native", fail=True))
        self.assertNotIn("apt-get", self.log.read_text())
        self.assertFalse(self.binary.exists())
        self.assertFalse(self.unit.exists())
        self.assertFalse(self.password.exists())
        self.install("native", "--install-browser", "--port", 28080)
        calls = self.log.read_text()
        self.assertIn("apt-get install -y chromium-headless-shell", calls)
        self.assertEqual(calls.count("init --check-browser"), 3)
        for prop in ("User=gggateway", "WorkingDirectory=" + str(self.password.parent),
                     "PrivateTmp=true", "UMask=0077", "Environment=HOME=" + str(self.password.parent)):
            self.assertIn("--property=" + prop, calls)
            self.assertIn(prop, self.unit.read_text())
        self.invoke("config", "--port", 28081, "--admin-port", 28082)
        self.assertIn("init --port 28081 --admin-port 28082", self.log.read_text())
        self.invoke("config", "--bind", "127.0.0.1", fail=True)
        self.invoke("config", "--port", 28081, "--admin-port", 28081, fail=True)
        self.assertIn("systemd", self.invoke("status"))
        self.invoke("stop")
        self.invoke("config", "--admin-port", 28083)
        self.assertFalse(self.active.exists())
        self.invoke("logs")
        self.assertIn("journalctl", self.log.read_text())

    def test_browser_optional_and_already_available(self):
        (self.root / "no-browser").touch()
        proc, reply = self.terminal("install", "native", "--from-dir", self.release, "--auto-password")
        reply("安装 Chromium", "n")
        reply("仅安装控制台", "2")
        self.assertEqual(proc.wait(6), 0)
        self.invoke("uninstall", "-y")
        (self.root / "no-browser").unlink()
        self.install("native", "--install-browser")
        self.assertNotIn("apt-get", self.log.read_text())

    def test_port_edits_preserve_settings_and_stopped_state(self):
        self.install("docker", "--bind=127.0.0.1", "--port=28080")
        env = self.etc / ".env"
        env.write_text("GG_BIND=127.0.0.1\nGG_PORT=28080\nGG_DATA_DIR=/tmp/example\n# custom\n")
        self.invoke("config", "--port", 28081)
        self.assertEqual(env.read_text(), "GG_BIND=127.0.0.1\nGG_DATA_DIR=/tmp/example\n# custom\nGG_PORT=28081\n")
        self.assertEqual(env.stat().st_mode & 0o777, 0o600)
        previous = env.read_bytes()
        for args in (("--admin-port", 28082), ("--port", 1024), ("--port", 65536),
                     ("--bind", "256.0.0.1"), ("--bind", "1.1.1.1\nGG_VERSION=2.0.0")):
            self.invoke("config", *args, fail=True)
        self.invoke("config", "--port", 28083, fail=True, INTERRUPT="up", TEST_SIGNAL="HUP")
        self.assertEqual(env.read_bytes(), previous)
        self.assertTrue(self.active.exists())
        self.invoke("stop")
        self.invoke("config", "--port", 28084)
        self.assertFalse(self.active.exists())
        self.invoke("doctor", fail=True)
        self.invoke("admin", fail=True)
        self.assertIn("28084", self.invoke("start"))

    def test_upgrade_rollback_signals_and_uninstall(self):
        update = self.package("1.10.0", "new")
        for mode, target in (("native", self.binary), ("docker", self.etc / "compose.yaml")):
            with self.subTest(mode=mode):
                self.install(mode)
                self.assertTrue(self.active.exists())
                old = [target, self.manager, self.state] + ([self.unit] if mode == "native" else [])
                previous = {file: file.read_bytes() for file in old}
                args = ["update", "--from-dir", update, "-y"]
                for step in (["stop", "up"] if mode == "native" else ["up"]):
                    for sig in ("HUP", "TERM", "INT"):
                        self.invoke(*args, fail=True, INTERRUPT=step, TEST_SIGNAL=sig)
                        (self.root / "interrupted").unlink()
                        self.assertTrue(self.active.exists())
                        self.assertEqual(previous, {file: file.read_bytes() for file in old})
                (self.root / "unhealthy").touch()
                self.assertIn("恢复旧版本", self.invoke(*args, fail=True))
                self.assertEqual(previous, {file: file.read_bytes() for file in old})
                (self.root / "unhealthy").unlink()
                self.invoke("stop")
                self.assertIn("保留停止状态", self.invoke(*args))
                self.assertFalse(self.active.exists())
                self.assertEqual(json.loads(self.state.read_text()), {"version": "1.10.0", "mode": mode})
                self.assertNotEqual(previous[target], target.read_bytes())
                self.invoke("restart")
                self.assertTrue(self.active.exists())
                self.invoke("uninstall", "-y")
                self.assertFalse(any(path.exists() for path in old))
                self.assertTrue(self.password.exists())
                self.assertTrue((self.etc / f"{mode}.kept").exists())
                self.assertNotIn("down -v", self.log.read_text())
                self.assertFalse(list(self.etc.glob(".ggg.*")))


if __name__ == "__main__":
    unittest.main()
