"""Private worker for dr-pair.py. Only accepts a fresh controller-created lab."""
import base64
import json
import os
from pathlib import Path
import runpy
import signal
import socket
import ssl
import struct
import subprocess
import sys
import tempfile

lib = runpy.run_path(str(Path(__file__).with_name("dr-lab.py")))
Lab, check, digest = (lib[name] for name in ("Lab", "check", "digest"))
read_image, persist, delta = (lib[name] for name in ("read_image", "persist", "delta"))
LIMIT, BLOCK = lib["LIMIT"], lib["BLOCK"]
ENC = "ascii"


def service():
    out = subprocess.check_output(
        ["systemctl", "show", "l5mem", "-p", "MainPID", "-p", "ActiveState", "-p", "NRestarts"],
        timeout=5, text=True)
    return dict(line.split("=", 1) for line in out.splitlines())


def exact(sock, size):
    data = bytearray()
    while len(data) < size:
        buf = sock.recv(size-len(data))
        if not buf:
            raise EOFError("replication link closed")
        data.extend(buf)
    return bytes(data)


def send(sock, msg):
    data = json.dumps(msg, separators=(",", ":")).encode()
    check(len(data) < 2*LIMIT, "frame too large")
    sock.sendall(struct.pack("!I", len(data)) + data)


def recv(sock):
    size, = struct.unpack("!I", exact(sock, 4))
    check(0 < size < 2*LIMIT, "bad frame")
    return json.loads(exact(sock, size))


class Node:
    def __init__(self, root, address, peer):
        self.root, self.address, self.peer = root, address, peer
        self.link = self.listener = self.lab = None
        self.term = 0
        self.key, self.cert = root/"private.pem", root/"public.pem"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt",
                        "ec_paramgen_curve:P-256", "-nodes", "-days", "1", "-subj", "/CN=l5-dr",
                        "-addext", "subjectAltName=IP:" + address,
                        "-keyout", self.key, "-out", self.cert], check=True,
                       timeout=10, stderr=subprocess.DEVNULL, stdin=subprocess.DEVNULL)

    def disconnect(self):
        for s in (self.link, self.listener):
            if s:
                s.close()
        self.link = self.listener = None

    def connect(self, public, port):
        server = port is None
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER if server else ssl.PROTOCOL_TLS_CLIENT)
        ctx.minimum_version = ssl.TLSVersion.TLSv1_3
        ctx.verify_mode = ssl.CERT_REQUIRED
        ctx.load_cert_chain(self.cert, self.key)
        ctx.load_verify_locations(cadata=public)
        if server:
            raw, addr = self.listener.accept()
            self.listener.close()
            self.listener = None
            check(addr[0] == self.peer, "wrong peer address")
        else:
            raw = socket.create_connection((self.peer, port), 8, (self.address, 0))
        raw.settimeout(12)
        raw.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        self.link = ctx.wrap_socket(raw, server_side=server,
                                    server_hostname=None if server else self.peer)
        check(self.link.getpeercert(True) == ssl.PEM_cert_to_DER_cert(public), "peer mismatch")
        return self.link.version()

    def apply(self, lose_ack):
        lab = self.lab
        check(not lab.proc, "cannot install on active")
        send(self.link, [self.term, lab.head])
        packet = recv(self.link)
        term, base, target, size, blocks = packet
        check(term == self.term and base == lab.head, "wrong epoch or parent")
        old = read_image(lab.a, base) if base else b""
        check(0 < size <= LIMIT and target[0] > 0, "bad image")
        if base:
            check(target[0] == base[0]+1, "sequence gap")
        data = bytearray(old[:size])
        data.extend(bytes(size-len(data)))
        prev = -1
        for pos, encoded in blocks:
            block = base64.b64decode(encoded, validate=True)
            check(prev < pos < size and pos % BLOCK == 0 and
                  len(block) == min(BLOCK, size-pos), "bad block")
            data[pos:pos+len(block)] = block
            prev = pos
        persist(lab.a, target, data)
        lab.head = target
        if lose_ack:
            self.disconnect()
        else:
            send(self.link, [term, target])
        return target

    def replicate(self, seed):
        lab = self.lab
        base = None if seed else lab.head
        if seed:
            target = lab.head
            data = read_image(lab.a, target)
        else:
            data = lib["snapshot"](lab.work)
            target = [(base[0] if base else 0)+1, digest(data)]
            lab.pending = target
            persist(lab.a, target, data)
        old = read_image(lab.a, base) if base else b""
        chunks = delta(old, data)
        blocks = [(i, base64.b64encode(b).decode(ENC)) for i, b in chunks]
        send(self.link, [self.term, base, target, len(data), blocks])
        try:
            reply = recv(self.link)
        except (EOFError, OSError):
            self.disconnect()
            return {"unknown": target}
        check(reply == [self.term, target], "unconfirmed generation")
        lab.head, lab.pending = target, None
        return {"head": target, "bytes": sum(len(b) for _, b in chunks)}

    def command(self, op, **p):
        if op == "listen":
            self.disconnect()
            self.listener = socket.socket()
            self.listener.settimeout(12)
            self.listener.bind((self.address, 0))
            self.listener.listen(1)
            return self.listener.getsockname()[1]
        if op == "connect":
            return self.connect(**p)
        if op == "drop":
            self.disconnect()
            return True
        if op == "init":
            check(self.lab is None or self.lab.proc is None, "still active")
            self.term = 0
            self.lab = Lab(Path(tempfile.mkdtemp(dir=self.root)), self.root/"l5")
            return True
        lab = self.lab
        if op == "state":
            if lab.head:
                read_image(lab.a, lab.head)
            return [self.term, lab.head, bool(lab.proc), lab.pending]
        if op == "role":
            if (lab.proc or lab.pending or p["term"] <= self.term or p["head"] != lab.head):
                return False
            self.term = p["term"]
            lab.ready = False
            if p["active"]:
                lab.start()
                return lab.version
            return True
        if p.pop("term") != self.term:
            return "stale"
        if op == "install":
            return self.apply(**p)
        if op == "stop":
            lab.stop(crash=p["crash"])
            if p["crash"]:
                self.disconnect()
                lab.a.rename(lab.root/"offline")
                lab.a.mkdir()
                lab.head = None
            return True
        if op == "verify":
            expected = {int(k): v for k, v in p["rows"].items()}
            lib["verify"](lab.a, lab.pending or lab.head, expected, p["status"])
            return True
        if op == "resolve":
            check(lab.pending == p["head"], "no matching commit")
            read_image(lab.a, lab.pending)
            lab.head, lab.pending = lab.pending, None
            return True
        if op == "read":
            check(p["name"] in ("get", "search", "task"), "not a lab read")
            return lab.api(p["name"], **p["args"])
        if op == "match":
            with lib["db"](lab.work/"l5.db") as con:
                return dict(con.execute("SELECT id,body FROM entries")) == {
                    int(k): v for k, v in p["rows"].items()}
        check(op == "commit", "unknown lab command")
        if lab.pending or not self.link or (p.get("name") and not lab.ready):
            return "fenced"
        lab.ready = False
        try:
            ready = recv(self.link)
        except (EOFError, OSError):
            self.disconnect()
            return "fenced"
        if ready != [self.term, None if p.get("seed") else lab.head]:
            self.disconnect()
            return "fenced"
        result = None
        if p.get("name"):
            check(p["name"] in ("add", "task_add", "task_claim", "task_done"), "not a lab write")
            result = lab.api(p["name"], **p["args"])
        sync = self.replicate(p.get("seed", False))
        if "head" in sync:
            lab.ready = bool(lab.proc) and not p.get("seed")
            sync["result"] = result
        return sync


def output(value):
    print(json.dumps(value, separators=(",", ":")), flush=True)


def main():
    check(os.geteuid() != 0 and sys.flags.isolated, "regular isolated user required")
    root = Path(__file__).parent
    before = service()
    node = Node(root, *sys.argv[1:3])
    output({"cert": node.cert.read_text(), "service": before,
            "binary": digest((root/"l5").read_bytes()),
            "boot": digest(Path("/proc/sys/kernel/random/boot_id").read_bytes())})
    try:
        while True:
            signal.alarm(90)
            line = sys.stdin.buffer.readline(2*LIMIT)
            if not line:
                break
            op, args = json.loads(line)
            if op == "close":
                break
            output(node.command(op, **args))
    finally:
        signal.alarm(0)
        node.disconnect()
        if node.lab:
            node.lab.stop()
    after = service()
    check(before == after, "unrelated service changed during drill")
    output({"unchanged": True})


if __name__ == "__main__":
    def expired(*_):
        raise TimeoutError("lab control session expired")

    signal.signal(signal.SIGALRM, expired)
    signal.signal(signal.SIGHUP, expired)
    signal.signal(signal.SIGTERM, expired)
    main()
