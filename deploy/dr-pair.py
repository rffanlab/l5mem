"""Run two disposable L5 nodes over SSH management and a direct mutual TLS link."""
import argparse
from contextlib import ExitStack
import hashlib
import ipaddress
import json
import math
from pathlib import Path
import queue
import re
import shlex
import struct
import subprocess
import threading
import time
import zlib

HERE = Path(__file__).resolve().parent
CLOCK = time.monotonic

# The SSH process controls this scope. No service units, permanent keys or shared paths.
BOOT = """
import hashlib, os, pathlib, runpy, struct, sys, tempfile, zlib
assert sys.flags.isolated and os.geteuid()!=0
os.umask(0o077)
with tempfile.TemporaryDirectory(prefix="l5-cross-", dir="/tmp") as tmp:
    os.chdir(tmp)
    for name in ("l5", "dr-lab.py", "dr-node.py"):
        header = sys.stdin.buffer.read(36)
        n, checksum = struct.unpack("!I32s", header)
        assert 0 < n < 32*1024*1024
        data = zlib.decompress(sys.stdin.buffer.read(n))
        assert hashlib.sha256(data).digest() == checksum
        pathlib.Path(name).write_bytes(data)
    os.chmod("l5", 0o700)
    runpy.run_path(str(pathlib.Path(tmp)/"dr-node.py"), run_name="__main__")
"""


def check(ok, msg):
    if not ok:
        raise RuntimeError(msg)


def frame(data):
    payload = zlib.compress(data, 2)
    return struct.pack("!I32s", len(payload), hashlib.sha256(data).digest()) + payload


def ms(start):
    return round(1000*(CLOCK()-start), 2)


class Remote:
    def __init__(self, host, port, known, address, peer, upload):
        args = ["ssh", "-T", "-o", "StrictHostKeyChecking=yes", "-o", "BatchMode=yes",
                "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes", "-o", "ConnectTimeout=10",
                "-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=2", "-p", str(port)]
        if known:
            args += ["-o", "UserKnownHostsFile=" + known.resolve(strict=True).as_posix()]
        command = shlex.join(["env", "-i", "PATH=/usr/bin:/bin", "python3", "-IB", "-c", BOOT,
                              address, peer])
        self.proc = subprocess.Popen([*args, host, command], stdin=subprocess.PIPE,
                                     stdout=subprocess.PIPE)
        self.replies = queue.Queue()
        threading.Thread(target=self.read_loop, daemon=True).start()
        try:
            self.proc.stdin.write(upload)
            self.proc.stdin.flush()
            self.info = self.recv()
        except BaseException:
            self.close(False)
            raise

    def read_loop(self):
        try:
            for line in self.proc.stdout:
                self.replies.put(line)
        finally:
            self.replies.put(None)

    def send(self, op, **kwargs):
        self.proc.stdin.write(json.dumps([op, kwargs]).encode() + b"\n")
        self.proc.stdin.flush()

    def recv(self):
        line = self.replies.get(timeout=45)
        check(line, "SSH agent exited before acknowledgement")
        return json.loads(line)

    def call(self, op, **kwargs):
        self.send(op, **kwargs)
        return self.recv()

    def close(self, normal):
        try:
            if normal:
                check(self.call("close") == {"unchanged": True}, "service check failed")
        finally:
            try:
                self.proc.stdin.close()
            except OSError:
                pass
            try:
                code = self.proc.wait(timeout=20)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait()
                raise
            if normal:
                check(code == 0, "remote cleanup failed")

    def __enter__(self):
        return self

    def __exit__(self, typ, *_):
        self.close(typ is None)


def link(client, server):
    port = server.call("listen")
    server.send("connect", public=client.info["cert"], port=None)
    result = client.call("connect", public=server.info["cert"], port=port)
    check(result == server.recv() == "TLSv1.3", "replication TLS failed")


class Pair:
    """Single coordinator. No promotion without positive proof of prior shutdown."""
    def __init__(self, a, b):
        self.a, self.b = a, b
        self.term = self.sent = self.seed = 0
        self.head = self.unknown = None
        self.durations = []
        self.ready = False
        self.rows = {}
        for node in (a, b):
            node.call("init")
        self.promote(False)
        self.sync()
        self.ready = True

    def check_takeover(self, candidate, previous, fresh):
        check(candidate.call("state") == [self.term, self.head, False, None], "candidate not current")
        old = None if fresh else self.head
        check(previous.call("state") == [self.term, old, False, None], "previous writer not fenced")
        return old

    def promote(self, fresh):
        check(not self.ready and not self.unknown, "unresolved writes")
        old = self.check_takeover(self.a, self.b, fresh)
        self.term += 1
        check(self.b.call("role", term=self.term, head=old, active=False) is True, "fence failed")
        self.version = self.a.call("role", term=self.term, head=self.head, active=True)
        check(isinstance(self.version, str), "failed to promote")

    def sync(self, name=None, *, seed=False, lose=False, **args):
        start = CLOCK()
        self.b.send("install", term=self.term, lose_ack=lose)
        reply = self.a.call("commit", term=self.term, name=name, args=args, seed=seed)
        check(isinstance(reply, dict), "commit failed or fenced")
        if "unknown" in reply:
            self.unknown = reply["unknown"]
            check(lose and self.b.recv() == self.unknown, "unexpected lost reply")
            return None
        target = reply["head"]
        check(not lose and self.b.recv() == target, "remote durable ACK missing")
        if seed:
            check(self.head == target, "reseed changed generation")
            self.seed += reply["bytes"]
        else:
            check(target[0] == (self.head[0] if self.head else 0)+1, "generation gap")
            self.sent += reply["bytes"]
        self.head = target
        if name:
            self.durations.append(ms(start))
        return reply["result"]

    def write(self, name, **args):
        check(self.ready and not self.unknown, "write gate closed")
        self.ready = False
        result = self.sync(name, **args)
        self.ready = not self.unknown
        return result

    def add(self, body, **args):
        reply = self.write("add", topic="drtest", kind="fact", body=body,
                           source="synthetic", tags=["drtest"], **args)
        if reply is None:
            return
        check(not reply["existed"] and reply["id"] == len(self.rows)+1, "duplicate or gap")
        self.rows[reply["id"]] = body
        return reply["id"]

    def read(self, name, **args):
        return self.a.call("read", term=self.term, name=name, args=args)

    def verify(self, status):
        for node in (self.a, self.b):
            check(node.call("verify", term=self.term, rows=self.rows, status=status), "audit")

    def switch(self, crash):
        check(self.ready and not self.unknown, "failover blocked")
        self.ready = False
        check(self.a.call("stop", term=self.term, crash=crash) is True, "primary not stopped")
        if crash:
            self.b.call("drop")
        else:
            self.sync()
        self.a, self.b = self.b, self.a
        self.promote(crash)

    def resume(self, fresh):
        if fresh:
            self.sync(seed=True)
        self.sync()
        self.ready = True


def drill(a, b):
    p = Pair(a, b)
    first = p.add("first marker")
    p.add("bluewhale reference", supersedes=[first])
    task = p.write("task_add", title="dr-only", key="dr-pair")["id"]
    claim = p.write("task_claim", limit=1, lease=600)["tasks"][0]
    check(claim["id"] == task and claim["status"] == "claimed", "claim")
    for i in range(16):
        p.add(f"synthetic {i} " + hashlib.sha256(str(i).encode()).hexdigest()*16)

    # Sever only the disposable TLS connection, leaving SSH and the two hosts up.
    b.call("drop")
    check(a.call("commit", term=p.term, name="add", args={"body": "blocked"}) == "fenced",
          "partition allowed a write")
    check(a.call("match", term=p.term, rows=p.rows), "partition reached SQLite")
    check(b.call("role", term=p.term, head=p.head, active=True) is False, "stale promotion")
    try:
        p.check_takeover(b, a, False)
    except RuntimeError as exc:
        check(str(exc) == "previous writer not fenced", "wrong takeover rejection")
    else:
        raise RuntimeError("live primary not fenced")
    link(a, b)
    p.sync()
    body = "lost-ack-unique"
    check(p.add(body, lose=True) is None and p.unknown and not p.ready, "lost ACK")
    check(a.call("commit", term=p.term) == "fenced", "unknown did not block writes")
    try:
        p.switch(True)
    except RuntimeError as exc:
        check(str(exc) == "failover blocked", "wrong transition")
    else:
        raise RuntimeError("unsafe takeover")
    p.rows[len(p.rows)+1] = body
    check(b.call("state") == [p.term, p.unknown, False, None], "missing standby commit")
    p.verify("claimed")
    check(a.call("resolve", term=p.term, head=p.unknown), "reconciliation")
    p.head, p.unknown = p.unknown, None
    link(a, b)
    p.resume(False)
    last = p.add("lastconfirmed recovery marker")
    start = CLOCK()
    p.switch(True)
    hits = p.read("search", q="lastconfirmed")["hits"]
    check(any(h["id"] == last and h["body"] == p.rows[last] for h in hits), "last ACK lost")
    read_ms = ms(start)
    check(a.call("commit", term=1) == "stale", "old term accepted")
    check(b.call("commit", term=p.term, name="add", args={"body": "unpaired"}) == "fenced",
          "unpaired primary accepted a write")
    check(not p.ready and b.call("verify", term=p.term, rows=p.rows, status="claimed"), "audit")
    restored = p.read("task", id=task)
    for k in ("id", "status", "claimed_by", "lease_until", "attempts"):
        check(claim[k] == restored[k], "task lease changed")
    # No replication connection survives the crash. Only reconnect after the
    # promoted standby has proved it can serve the last confirmed record.
    link(a, b)
    p.resume(True)
    reverse = p.add("reverseconfirmed marker")
    write_ms = ms(start)
    check(p.write("task_done", id=task, result="done")["status"] == "done", "task finish")
    start = CLOCK()
    p.switch(False)
    check(p.a is a and p.read("get", id=reverse)["body"] == p.rows[reverse], "reverse loss")
    check(p.read("task", id=task)["result"] == "done", "task result lost")
    p.resume(False)
    p.add("backconfirmed marker")
    back_ms = ms(start)
    p.verify("done")
    check(a.call("state") == [3, p.head, True, None] and
          b.call("state") == [3, p.head, False, None], "wrong final roles")
    a.call("stop", term=p.term, crash=False)
    times = sorted(p.durations)
    return dict(version=p.version, writes=len(times), entries=len(p.rows), reconciled=1,
                live_takeover_refused=True, disconnected_read=True,
                term=p.term, generation=p.head[0], bytes=p.sent, seed_bytes=p.seed,
                p50_ms=times[math.ceil(len(times)*.50)-1], p95_ms=times[math.ceil(len(times)*.95)-1],
                crash_search_ms=read_ms, crash_write_ms=write_ms, failback_ms=back_ms)


def endpoint(host):
    user, addr = host.split("@")
    check(re.fullmatch("[a-z_][a-z0-9_-]*", user) and user != "root", "regular SSH user required")
    ip = ipaddress.IPv4Address(addr)
    check(ip.is_private and not ip.is_loopback and not ip.is_unspecified, "private IPv4 only")
    return str(ip)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("primary")
    parser.add_argument("standby")
    for prefix in ("primary", "standby"):
        parser.add_argument(f"--{prefix}-port", type=int, default=22)
        parser.add_argument(f"--{prefix}-hosts", type=Path)
    parser.add_argument("--loopback", action="store_true", help="one host, two sessions, rehearsal only")
    parser.add_argument("--runs", type=int, choices=range(1, 11), default=1)
    opts = parser.parse_args()
    x, y = endpoint(opts.primary), endpoint(opts.standby)
    check((x == y) == opts.loopback, "two different hosts required")
    if opts.loopback:
        x = y = "127.0.0.1"
    binary = opts.binary.read_bytes()
    check(binary.startswith(b"\x7fELF"), "expected trusted Linux L5 program")
    bundle = b"".join(frame(v) for v in
                      [binary, (HERE/"dr-lab.py").read_bytes(), (HERE/"dr-node.py").read_bytes()])
    outcomes = []
    with ExitStack() as stack:
        a = stack.enter_context(Remote(opts.primary, opts.primary_port, opts.primary_hosts, x, y, bundle))
        b = stack.enter_context(Remote(opts.standby, opts.standby_port, opts.standby_hosts, y, x, bundle))
        check((a.info["boot"] == b.info["boot"]) == opts.loopback, "host isolation mismatch")
        check(a.info["binary"] == b.info["binary"] == hashlib.sha256(binary).hexdigest(), "binary")
        print("mode", "loopback" if opts.loopback else "cross-host", "units",
              a.info["service"], b.info["service"], flush=True)
        link(a, b)
        for _ in range(opts.runs):
            outcomes.append(drill(a, b))
            print(json.dumps(outcomes[-1]), flush=True)
    print("PASS", len(outcomes), "sessions closed and service states unchanged")


if __name__ == "__main__":
    main()
