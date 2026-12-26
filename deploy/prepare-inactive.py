"""首次部署前预置 L5。默认只演练，绝不注册服务、导入数据库或生成凭据。"""
import argparse
import hashlib
import os
from pathlib import Path
import platform
import re
import stat
import subprocess
import sys
import tempfile


UNIT = """[Unit]
Description=L5 shared memory
After=network.target
ConditionPathExists=/etc/e5-runtime/l5mem.active
ConditionFileNotEmpty=/srv/e5-data/l5mem/l5.db

[Service]
Type=simple
User=l5mem
Group=l5mem
WorkingDirectory=/srv/e5-data/l5mem
EnvironmentFile=/etc/e5-runtime/l5mem.env
ExecStartPre=/usr/bin/python3 -IB -c 'import os,sys; sys.exit(0 if os.getenv("L5_TOKEN","").strip() else 1)'
ExecStart=@@BIN@@ serve --data /srv/e5-data/l5mem --db /srv/e5-data/l5mem/l5.db --socket /run/l5mem/l5.sock --http 127.0.0.1:19110
RuntimeDirectory=l5mem
RuntimeDirectoryMode=0750
UMask=0007
Restart=on-failure
RestartSec=5
TimeoutStopSec=30
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths=/srv/e5-data/l5mem /srv/e5-logs/l5mem
StandardOutput=append:/srv/e5-logs/l5mem/l5mem.log
StandardError=append:/srv/e5-logs/l5mem/l5mem.log
"""
USERS = 'u l5mem - "L5 memory" /srv/e5-data/l5mem /usr/sbin/nologin\n'
DIRS = """d /srv/e5-data/l5mem 0750 l5mem l5mem -
d /srv/e5-logs/l5mem 0750 l5mem l5mem -
"""


def require(ok, message):
    if not ok:
        raise SystemExit(message)


def checked_binary(source, digest):
    require(not source.is_symlink() and source.is_file(), "需要普通程序文件")
    with source.open("rb") as f:
        data = f.read(64 * 1024 * 1024 + 1)
    require(len(data) <= 64 * 1024 * 1024 and data.startswith(b"\x7fELF"), "程序格式或大小异常")
    require(hashlib.sha256(data).hexdigest() == digest, "程序摘要不符")
    return data


def preflight(host):
    require(os.geteuid() == 0 and platform.node() == host, "仅允许目标主机的管理员安装")
    for parent in ("/", "/srv", "/srv/e5-apps"):
        st = os.lstat(parent)
        require(stat.S_ISDIR(st.st_mode) and st.st_uid == 0 and not st.st_mode & 0o022,
                "父目录必须属于 root 且不能由组或其他人写入")
    for name in ("/srv/e5-apps/l5mem", "/srv/e5-data/l5mem", "/run/l5mem",
                 "/etc/e5-runtime/l5mem.active", "/etc/systemd/system/l5mem.service",
                 "/run/systemd/system/l5mem.service", "/usr/lib/systemd/system/l5mem.service"):
        require(not os.path.lexists(name), "已有服务或数据，禁止覆盖 " + name)
    state = subprocess.check_output(
        ["/usr/bin/systemctl", "show", "-p", "LoadState", "--value", "l5mem.service"], text=True)
    require(state.strip() == "not-found", "已有 L5 单元")
    listeners = subprocess.check_output(["/usr/bin/ss", "-Hlt", "( sport = :9110 or sport = :19110 )"])
    require(not listeners.strip(), "端口已占用，暂停预置")


def bundle(parent, version, data):
    # 先在同一文件系统的私有临时目录准备，最后用独占 mkdir 抢占目标名。
    dest = parent / "l5mem"
    executable = "/srv/e5-apps/l5mem/releases/" + version + "/l5"
    files = {
        "l5": (data, 0o755),
        "l5mem.service": (UNIT.replace("@@BIN@@", executable).encode(), 0o644),
        "l5mem.sysusers": (USERS.encode(), 0o644),
        "l5mem.tmpfiles": (DIRS.encode(), 0o644),
    }
    with tempfile.TemporaryDirectory(prefix=".l5-stage-", dir=parent) as td:
        release = Path(td) / version
        release.mkdir()
        for name, (content, mode) in files.items():
            p = release / name
            with p.open("xb") as f:
                f.write(content)
                os.fchmod(f.fileno(), mode)
                os.fsync(f.fileno())
            require(p.read_bytes() == content, "落盘校验失败")
        dest.mkdir(exist_ok=False)
        (dest / "releases").mkdir()
        for p in (dest, dest / "releases", release):
            p.chmod(0o755)
        final = dest / "releases" / version
        release.rename(final)
    return final


def main():
    p = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    p.add_argument("binary", type=Path)
    p.add_argument("--sha256", required=True)
    p.add_argument("--version", required=True)
    p.add_argument("--target-host", required=True)
    p.add_argument("--install-inactive", action="store_true")
    args = p.parse_args()
    require(sys.flags.isolated and not sys.flags.optimize, "请用 python3 -IB 执行")
    require(platform.node() == args.target_host and platform.machine() == "x86_64", "主机或架构不符")
    require(re.fullmatch(r"[0-9]+(?:\.[0-9]+){2,4}", args.version), "版本格式错误")
    os.umask(0o077)
    if args.install_inactive:
        preflight(args.target_host)
        final = bundle(Path("/srv/e5-apps"), args.version, checked_binary(args.binary, args.sha256))
        print("staged-inactive", final)
        return
    require(os.geteuid() != 0, "演练使用普通用户")
    data = checked_binary(args.binary, args.sha256)
    with tempfile.TemporaryDirectory(prefix="rehearse-", dir=Path.cwd()) as td:
        final = bundle(Path(td), args.version, data)
        exe = final / "l5"
        v = subprocess.check_output([str(exe), "version"], cwd=td, timeout=10,
                                    env={"PATH": "/usr/bin:/bin", "HOME": td}, text=True)
        require(v.strip() == args.version, "版本不匹配")
        # 演练时正式路径不存在，只在临时单元中替换程序路径做语法验证。
        test_unit = Path(td) / "l5mem.service"
        test_unit.write_text(UNIT.replace("@@BIN@@", str(exe)))
        subprocess.run(["/usr/bin/systemd-analyze", "verify", "--man=no", "--recursive-errors=no",
                        str(test_unit)], check=True, timeout=30)
        try:
            bundle(Path(td), args.version, data)
        except FileExistsError:
            pass
        else:
            raise SystemExit("重复安装未被拒绝")
        print("rehearsal OK", v.strip(), "unit verified; collision rejected")
        for f in sorted(final.iterdir()):
            print(f.name, oct(stat.S_IMODE(f.stat().st_mode)), hashlib.sha256(f.read_bytes()).hexdigest())


if __name__ == "__main__":
    main()
