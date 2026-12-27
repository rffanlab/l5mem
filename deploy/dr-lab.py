"""Linux-only L5 synchronous replication lab. No production paths or network endpoints."""
import argparse
from contextlib import closing
import fcntl
import hashlib
import http.client
import json
import math
import multiprocessing as mp
import os
from pathlib import Path
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time

BLOCK = 4096
LIMIT = 16 * 1024 * 1024
CLOCK = time.monotonic


def check(ok, message):
    if not ok:
        raise RuntimeError(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def db(path, frozen=False):
    return closing(sqlite3.connect(path.as_uri() + "?mode=ro" + ("&immutable=1" if frozen else ""),
                                   uri=True, timeout=3))


def snapshot(work):
    # Include committed WAL frames. Never copy a live main file.
    with db(work / "l5.db") as src, closing(sqlite3.connect(":memory:")) as dest:
        src.backup(dest)
        return dest.serialize()


def image(root, index):
    return root / f"{index:06}.db"


def read_image(root, head):
    path = image(root, head[0])
    data = path.read_bytes()
    check(digest(data) == head[1], "generation digest mismatch")
    return data


def persist(root, head, data):
    check(len(data) <= LIMIT and digest(data) == head[1], "invalid image")
    final = image(root, head[0])
    with tempfile.TemporaryDirectory(dir=root) as staging:
        tmp = Path(staging) / "staged.db"
        with tmp.open("xb") as out:
            out.write(data)
            out.flush()
            os.fsync(out.fileno())
        with db(tmp, True) as con:
            check(con.execute("PRAGMA integrity_check").fetchall() == [("ok",)], "integrity")
            check(not con.execute("PRAGMA foreign_key_check").fetchone(), "foreign keys")
        # No replacement of a previously committed generation.
        os.link(tmp, final)
        fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)


def delta(old, new):
    return [(pos, new[pos:pos+BLOCK]) for pos in range(0, len(new), BLOCK)
            if old[pos:pos+BLOCK] != new[pos:pos+BLOCK]]


def receiver(pipe, root, head):
    """One private parent-child pipe. Only this process installs standby images."""
    with pipe:
        try:
            if head:
                read_image(root, head)
            pipe.send(head)
            while True:
                op, base, target, size, blocks = pipe.recv()
                if base != head:
                    pipe.send("stale")
                    continue
                if op == "probe":
                    pipe.send(head)
                    continue
                if op == "seed":
                    check(not head and target[0] > 0, "not a fresh node")
                else:
                    check(op in ("apply", "lose_ack"), "unknown command")
                    check(target[0] == (head[0] if head else 0) + 1, "generation gap")
                check(0 < size <= LIMIT, "invalid size")
                old = read_image(root, head) if head else b""
                data = bytearray(old[:size])
                data.extend(bytes(size - len(data)))
                for offset, chunk in blocks:
                    check(0 <= offset < size and offset % BLOCK == 0 and
                          len(chunk) == min(BLOCK, size-offset), "invalid block")
                    data[offset:offset+len(chunk)] = chunk
                persist(root, target, data)
                head = target
                if op == "lose_ack":
                    return
                pipe.send(head)
        except EOFError:
            return


class Replica:
    def __init__(self, root, head):
        ctx = mp.get_context("spawn")
        self.pipe, other = ctx.Pipe()
        self.proc = ctx.Process(target=receiver, args=(other, root, head), daemon=True)
        self.proc.start()
        other.close()
        check(self.recv() == head, "standby not ready")

    def recv(self):
        if not self.pipe.poll(8):
            raise TimeoutError("standby timeout")
        return self.pipe.recv()

    def request(self, op, base, target=None, size=0, blocks=()):
        self.pipe.send((op, base, target, size, blocks))
        return self.recv()

    def close(self):
        self.pipe.close()
        self.proc.join(3)
        if self.proc.is_alive():
            self.proc.kill()
            self.proc.join()

def launch(binary, root, work):
    # The child inherits the lock descriptor, including if the controller dies.
    with (root / "writer.lock").open("ab") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        args = [binary, "serve", "--data", work, "--db", work / "l5.db",
                "--socket", work / "l5.sock", "--http=",
                "--watch-at", time.strftime("%H:%M", time.gmtime(time.time()+3600))]
        return subprocess.Popen(args, cwd=work, pass_fds=(lock.fileno(),),
                                env={"HOME": str(work), "PATH": "/usr/bin:/bin",
                                     "L5_BACKUP_KEEP": "0", "TZ": "UTC"},
                                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL)


class Uncertain(Exception):
    pass


class Lab:
    def __init__(self, root, binary):
        self.root, self.binary = root, binary
        self.a, self.b = root / "A", root / "B"
        self.a.mkdir()
        self.b.mkdir()
        self.proc = self.peer = self.head = self.pending = None
        self.timings = []
        self.total = self.transferred = self.epoch = 0
        self.ready = False

    def api(self, op, **body):
        check(self.proc.poll() is None, "service exited")
        with socket.socket(socket.AF_UNIX) as sock:
            sock.settimeout(5)
            sock.connect(str(self.work / "l5.sock"))
            conn = http.client.HTTPConnection("localhost")
            conn.sock = sock
            conn.auto_open = False
            try:
                conn.request("POST", "/api/v1/" + op, json.dumps(body),
                             {"Content-Type": "application/json", "X-L5-Caller": "dr-lab"})
                with conn.getresponse() as response:
                    check(response.status == 200, f"{op}: HTTP {response.status}")
                    return json.load(response)
            finally:
                conn.close()

    def start(self):
        self.ready = False
        check(self.pending is None and not self.proc, "unresolved or active primary")
        self.epoch += 1
        self.work = self.a / f"run-{self.epoch}"
        self.work.mkdir()
        if self.head:
            (self.work / "l5.db").write_bytes(read_image(self.a, self.head))
        self.proc = launch(self.binary, self.root, self.work)
        deadline = CLOCK() + 10
        while True:
            try:
                health = self.api("health")
                check(health["ok"] and health["db"] == str(self.work / "l5.db"), "wrong database")
                self.version = health["version"]
                return
            except (FileNotFoundError, ConnectionRefusedError):
                check(CLOCK() < deadline, "startup timeout")
                time.sleep(.01)

    def pair(self, *, fresh=False):
        check(not self.pending and not self.peer, "cannot pair")
        if fresh:
            check(not any(self.b.iterdir()), "refuse to overwrite another replica")
            data = read_image(self.a, self.head)
            self.peer = Replica(self.b, None)
            ack = self.peer.request("seed", None, self.head, len(data), delta(b"", data))
            check(ack == self.head, "reseed failed")
            self.seed_bytes = len(data)
        else:
            self.peer = Replica(self.b, self.head)
        self.sync()
        self.ready = True

    def sync(self, lose_ack=False):
        data = snapshot(self.work)
        index = (self.head[0] if self.head else 0) + 1
        target = [index, digest(data)]
        old = read_image(self.a, self.head) if self.head else b""
        blocks = delta(old, data)
        self.pending = target
        persist(self.a, target, data)
        ack = self.peer.request("lose_ack" if lose_ack else "apply", self.head,
                                target, len(data), blocks)
        check(ack == target, "standby rejected update")
        self.head, self.pending = target, None
        self.total += len(data)
        self.transferred += sum(len(chunk) for _, chunk in blocks)

    def write(self, op, *, lose_ack=False, **body):
        if not self.ready or not self.peer:
            raise ConnectionRefusedError("writes gated")
        self.ready = False
        start = CLOCK()
        try:
            check(self.peer.request("probe", self.head) == self.head, "standby behind")
        except (OSError, EOFError) as exc:
            raise ConnectionRefusedError("failed before dispatch") from exc
        try:
            result = self.api(op, **body)
            self.sync(lose_ack)
        except Exception as exc:
            raise Uncertain("dispatched, reconcile before continuing") from exc
        self.timings.append(ms(start))
        self.ready = True
        return result

    def disconnect(self):
        if self.peer:
            self.peer.close()
            self.peer = None

    def stop(self, crash=False):
        self.ready = False
        if self.proc:
            if crash:
                self.proc.kill()
            else:
                self.proc.terminate()
            rc = self.proc.wait(timeout=10)
            self.proc = None
            check(rc == (-9 if crash else 0), f"unexpected exit {rc}")
        self.disconnect()

    def switch(self, crash):
        check(self.ready and not self.pending, "not safe to switch")
        self.stop(crash)
        if not crash:
            # Include any buffered counters flushed by Go during shutdown.
            self.peer = Replica(self.b, self.head)
            self.sync()
            self.disconnect()
        self.a, self.b = self.b, self.a
        if crash:
            # Make the whole old primary directory unavailable before takeover.
            self.b.rename(self.root / "offline-A")
            self.b.mkdir()
        self.start()


def ms(since):
    return round((CLOCK() - since) * 1000, 2)


def expect(error, fn, *args, **kwargs):
    try:
        fn(*args, **kwargs)
    except error as exc:
        return exc
    raise RuntimeError(f"expected {error.__name__}")

def verify(root, head, expected, task_state):
    read_image(root, head)
    with db(image(root, head[0]), True) as con:
        rows = con.execute("SELECT id,body FROM entries").fetchall()
        check(dict(rows) == expected and len(rows) == len(expected), "missing/duplicate entries")
        check(con.execute("SELECT superseded_by FROM entries WHERE id=1").fetchone() == (2,),
              "missing supersession")
        check(con.execute("SELECT count(*) FROM entry_tags WHERE tag='drtest'").fetchone()[0]
              == len(rows), "lost tags")
        for table in ("fts_bi", "fts_tri"):
            check(con.execute(f"SELECT count(*) FROM {table}").fetchone()[0] == len(rows),
                  "FTS count")
            text = con.execute(f"SELECT text FROM {table} WHERE rowid=2").fetchone()[0]
            sample = next(w for w in text.split() if w.isalnum()) if table == "fts_bi" else text[:12]
            query = '"' + sample.replace('"', '""') + '"'
            check(con.execute(f"SELECT 1 FROM {table} WHERE rowid=2 AND {table} MATCH ?",
                              (query,)).fetchone(), "FTS lookup")
        check(con.execute("SELECT status,attempts FROM tasks").fetchall() == [(task_state, 1)],
              "task not preserved")


def drill(lab):
    lab.start()
    lab.pair()
    expect(BlockingIOError, launch, lab.binary, lab.root, lab.b)
    check(lab.peer.request("probe", None) == "stale", "stale base accepted")
    expected = {}

    def add(body, **kw):
        result = lab.write("add", topic="drtest", body=body, tags=["drtest"], kind="fact",
                           source="synthetic", **kw)
        check(not result["existed"] and result["id"] not in expected, "unexpected duplicate")
        expected[result["id"]] = body
        return result["id"]

    first = add("第一代演练数据 baseline")
    second = add("接管演练蓝鲸标记 bluewhale", supersedes=[first])
    check((first, second) == (1, 2), "unexpected baseline")
    task = lab.write("task_add", title="dr-test", key="dr-task")["id"]
    claim = lab.write("task_claim", limit=1, lease=600)["tasks"][0]
    check(claim["id"] == task and claim["claimed_by"] == "dr-lab", "claim failed")
    for i in range(16):
        add(f"sample-{i} " + digest(str(i).encode()) * 16)

    # A dead receiver must reject the write before the API sees it.
    lab.peer.proc.kill()
    lab.peer.proc.join(3)
    expect(ConnectionRefusedError, add, "must never arrive")
    with db(lab.work / "l5.db") as live:
        check(dict(live.execute("SELECT id,body FROM entries")) == expected, "preflight leaked")
    lab.disconnect()
    lab.pair()

    # Failure after durable install, before confirmation. Resolve by evidence only.
    marker = "uncertain-transaction-unique"
    exc = expect(Uncertain, add, marker, lose_ack=True)
    check(isinstance(exc.__cause__, EOFError), "wrong failure injection")
    expect(ConnectionRefusedError, add, "must remain fenced")
    expect(RuntimeError, lab.switch, True)
    lab.disconnect()
    for root in (lab.a, lab.b):
        read_image(root, lab.pending)
        with db(image(root, lab.pending[0]), True) as con:
            matches = con.execute("SELECT id FROM entries WHERE body=?", (marker,)).fetchall()
            check(len(matches) == 1, "cannot reconcile")
            check(matches[0][0] == 19, 'unexpected marker ID')
            expected[matches[0][0]] = marker
        verify(root, lab.pending, expected, claim["status"])
    lab.head, lab.pending = lab.pending, None
    lab.pair()

    # Corrupt only a disposable copy of the latest generation.
    broken = lab.root / "corrupt"
    broken.mkdir()
    image(broken, lab.head[0]).write_bytes(read_image(lab.b, lab.head)[:-1])
    expect(RuntimeError, read_image, broken, lab.head)
    last = add("最后确认记录 lastconfirmed")
    start = CLOCK()
    lab.switch(crash=True)
    hits = lab.api("search", q="lastconfirmed")["hits"]
    check(any(h["id"] == last and h["body"] == expected[last] for h in hits), "lost final ACK")
    read_ms = ms(start)
    expect(ConnectionRefusedError, add, "unpaired")
    verify(lab.a, lab.head, expected, claim["status"])
    restored = lab.api("task", id=task)
    for key in ("id", "status", "claimed_by", "lease_until", "attempts"):
        check(restored[key] == claim[key], "lost lease")
    lab.pair(fresh=True)
    reverse = add("反向同步回切 reverseconfirmed")
    write_ms = ms(start)
    lab.write("task_done", id=task, result="complete")
    start = CLOCK()
    lab.switch(crash=False)
    check(lab.api("get", id=reverse)["body"] == expected[reverse], "lost reverse write")
    check(lab.api("task", id=task)["result"] == "complete", "lost task result")
    lab.pair()
    add("切回后双份确认 failbackconfirmed")
    back_ms = ms(start)
    for root in (lab.a, lab.b):
        verify(root, lab.head, expected, "done")
    times = sorted(lab.timings)
    return dict(version=lab.version, entries=len(expected), acknowledged_writes=len(times),
                unknown_reconciled=1, rejected_before_dispatch=True, lock_blocked=True,
                stale_blocked=True, corruption_blocked=True, verified_copies=2,
                last_generation=lab.head[0], db_bytes=image(lab.a, lab.head[0]).stat().st_size,
                compared_bytes=lab.total, changed_bytes=lab.transferred, reseed_bytes=lab.seed_bytes,
                write_p50_ms=times[math.ceil(len(times)*.5)-1],
                write_p95_ms=times[math.ceil(len(times)*.95)-1],
                crash_to_search_ms=read_ms, crash_to_write_ms=write_ms, failback_ms=back_ms)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    args = parser.parse_args()
    check(sys.flags.isolated and os.geteuid() != 0 and sys.version_info >= (3, 11),
          "use python3 -IB as a regular user")
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="l5-dr-", dir="/tmp") as tmp:
        lab = Lab(Path(tmp), args.binary.resolve(strict=True))
        try:
            result = drill(lab)
        finally:
            lab.stop()
    print(json.dumps(result))
