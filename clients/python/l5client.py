"""L5 记忆库的 Python 客户端（只用标准库，复制到任何项目里就能用）。

连接顺序：本机 Unix socket（L5_SOCKET，默认 /run/l5mem/l5.sock，免令牌）→ HTTP（L5_URL + L5_TOKEN）。

    from l5client import L5
    l5 = L5(caller="infocollector")
    l5.add("GPU 租赁价格", "H100 云上租赁约 2 美元/小时", kind="fact", tags=["算力", "GPU"], source="https://example.com")
    for h in l5.search("租赁价格", limit=5)["hits"]:
        print(h["id"], h["topic"], h["body"])
"""

from __future__ import annotations

import http.client
import json
import os
import socket
import urllib.parse

DEFAULT_SOCKET = "/run/l5mem/l5.sock"


class L5Error(RuntimeError):
    def __init__(self, status: int, message: str):
        super().__init__(f"L5 {status}：{message}")
        self.status = status


class _UnixConn(http.client.HTTPConnection):
    def __init__(self, path: str, timeout: float):
        super().__init__("l5", timeout=timeout)
        self._path = path

    def connect(self):
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(self.timeout)
        s.connect(self._path)
        self.sock = s


class L5:
    def __init__(self, caller: str = "", url: str = "", token: str = "", sock: str = "", timeout: float = 15, e5_key: str = ""):
        self.caller = caller or os.getenv("L5_CALLER") or "python"
        self.sock = sock or os.getenv("L5_SOCKET") or DEFAULT_SOCKET
        self.url = (url or os.getenv("L5_URL") or "").rstrip("/")
        self.token = token or os.getenv("L5_TOKEN", "")
        self.e5_key = e5_key or os.getenv("L5_E5_KEY", "")  # 经 158 的 Nginx 访问时要带
        self.timeout = timeout

    def _conn(self):
        if not self.url and os.path.exists(self.sock):
            return _UnixConn(self.sock, self.timeout), ""
        u = urllib.parse.urlsplit(self.url or "http://127.0.0.1:19110")
        cls = http.client.HTTPSConnection if u.scheme == "https" else http.client.HTTPConnection
        return cls(u.hostname, u.port, timeout=self.timeout), u.path.rstrip("/")

    def call(self, op: str, query: dict | None = None, body: dict | None = None):
        q = {k: ("1" if v is True else v) for k, v in (query or {}).items() if v not in (None, "", False)}
        q["caller"] = self.caller
        conn, prefix = self._conn()
        path = f"{prefix}/api/v1/{op}?{urllib.parse.urlencode(q)}"
        headers = {"X-L5-Caller": self.caller}
        if self.token:
            headers["X-L5-Token"] = self.token
        if self.e5_key:
            headers["X-E5-API-Key"] = self.e5_key
        try:
            if body is None:
                conn.request("GET", path, headers=headers)
            else:
                headers["Content-Type"] = "application/json"
                conn.request("POST", path, body=json.dumps(body, ensure_ascii=False).encode(), headers=headers)
            resp = conn.getresponse()
            data = resp.read()
        except OSError as exc:
            raise L5Error(0, f"连不上 L5 服务：{exc}") from exc
        finally:
            conn.close()
        try:
            obj = json.loads(data or b"null")
        except ValueError:
            obj = {"error": data[:200].decode("utf-8", "replace")}
        if resp.status >= 400:
            raise L5Error(resp.status, (obj or {}).get("error", str(resp.status)))
        return obj

    # ---- 写 ----
    def add(self, topic: str, body: str, kind: str = "fact", tags=None, source: str = "", volatility: str = "",
            unverified: bool = False, supersedes=None, meta: dict | None = None, created_at: str = "",
            recheck_days: int = 0, cites=None, witnesses=None, ruling: str = "") -> dict:
        """返回 {"id", "existed", "volatility", "superseded"}；内容相同重复写入返回 existed=True。
        created_at（"YYYY-MM-DD HH:MM:SS"，本地时间）：补录旧资料时用资料本来的时间。
        recheck_days：自定多少天后到期核对（例如「60 天内见分晓」的假设填 60）。
        cites：这条是拿哪几条旧记忆推出来的（id 列表）；被引用的记忆算「被想起」，进 mind()。
        witnesses：说过这件事的来源（链接或名字，或 {"source", "official"}）；source 本身也算一个。
          独立来源（按网站，X/微博/抖音按账号）够 L5_TIGER_N 个（默认 3）自动核实——三人成虎。
        ruling="confirmed"：写的就是官方说法（官方证实，凌驾于来源个数）。
        返回里多了 witnesses（新记的来源数）、corroborates（和哪些旧事实是同一件事）、settled。"""
        return self.call("add", body={"topic": topic, "body": body, "kind": kind, "tags": list(tags or []), "source": source,
                                      "volatility": volatility, "unverified": unverified,
                                      "supersedes": [int(x) for x in (supersedes or [])], "meta": meta or {},
                                      "caller": self.caller, **({"created_at": created_at} if created_at else {}),
                                      **({"recheck_days": int(recheck_days)} if recheck_days else {}),
                                      **({"cites": [int(x) for x in cites]} if cites else {}),
                                      **({"witnesses": [w if isinstance(w, dict) else {"source": str(w)} for w in witnesses]}
                                         if witnesses else {}),
                                      **({"ruling": ruling} if ruling else {})})

    def supersede(self, old: int, new: int) -> dict:
        return self.call("supersede", body={"old": int(old), "new": int(new)})

    def retract(self, id: int, reason: str = "") -> dict:
        return self.call("retract", body={"id": int(id), "reason": reason})

    def verify(self, id: int, note: str = "", by: str = "") -> dict:
        return self.call("verify", body={"id": int(id), "note": note, "by": by or self.caller})

    # ---- 三人成虎 / 官方裁定 ----
    def witness(self, id: int, *sources) -> dict:
        """又有来源说了这件事：{"entry", "settled"}；settled == "corroborated" 表示够数自动核实了。"""
        return self.call("witness", body={"id": int(id), "witnesses": [s if isinstance(s, dict) else {"source": str(s)}
                                                                         for s in sources]})

    def witnesses(self, id: int) -> dict:
        """{"witnesses": [{"src", "url", "caller", "official", "at"}], "ruling": {...} 或 None}"""
        return self.call("witnesses", {"id": int(id)})

    def rule(self, id: int, ruling: str, note: str = "", url: str = "", cascade: bool = True) -> dict:
        """官方裁定：confirmed（证实）/ denied（辟谣，撤回且以后再多来源也翻不了）/ clear。
        cascade：同一件事的其他说法一起裁定。返回 {"ids": [...]}。"""
        return self.call("rule", body={"id": int(id), "ruling": ruling, "note": note, "url": url, "cascade": cascade})

    # ---- 查 ----
    def search(self, q: str, limit: int = 8, kind: str = "", tag: str = "", topic_prefix: str = "",
               history: bool = False, explain: bool = False, since: str = "", until: str = "",
               no_fold: bool = False, min_rel: float = 0, verified: str = "",
               writers: list | None = None, exclude_writers: list | None = None) -> dict:
        """since / until：「2026-11-01」「2026-11-01 08:00:00」「7d」「24h」。
        默认会把近似重复的条目挪到后面（no_fold=True 关掉）；结果里 expanded 是按同义词组一起查了的写法。
        kind：单个类型、逗号分隔多个（"principle,judgment"），或 "opinion"（原则+决策+判断+教训）。
        min_rel：相关度门槛 0-1（每条命中的 relevance 字段），查观点建议 0.3。
        verified："only" 不要未核实的；"first" 已核实的排前面。writers / exclude_writers：按写入方筛。"""
        return self.call("search", {"q": q, "limit": limit, "kind": kind, "tag": tag, "topic_prefix": topic_prefix,
                                    "history": history, "explain": explain, "since": since, "until": until,
                                    "no_fold": no_fold, "min_rel": min_rel or None, "verified": verified,
                                    "writer": ",".join(writers or []), "exclude_writer": ",".join(exclude_writers or [])})

    def msearch(self, queries: list[dict]) -> list:
        """一次多个检索（最多 10 个），每个 dict 的键和 search 的参数一样。返回每个检索的结果（失败的是 {"error": ...}）。"""
        return self.call("msearch", body={"queries": queries}).get("results") or []

    # ---------- 任务：一方发布、另一方领取（可点名接收方），见 docs/TASKS.md ----------
    def task_add(self, title: str, body: str = "", assignee: str = "", payload=None, tags: list | None = None,
                 priority: int = 0, key: str = "", ttl_days: int = 0, max_attempts: int = 0) -> dict:
        """发布任务。assignee 空 = 谁都能领；key 去重（同一个键还没结束的不重复发）；没人领 ttl_days（默认 30）天后撤下。
        返回任务（含 id、assignee_seen：接收方以前在 L5 出现过没有）。"""
        return self.call("task_add", body={"title": title, "body": body, "assignee": assignee, "payload": payload,
                                           "tags": tags or [], "priority": priority, "key": key, "ttl_days": ttl_days,
                                           "max_attempts": max_attempts})

    def task_claim(self, limit: int = 1, lease: int = 600, tag: str = "", only_mine: bool = False, wait: int = 0) -> list:
        """领任务（先给点名给自己的，再给谁都能领的）。lease 秒内要交付或续租；wait 秒内没有就等（长轮询，最多 30）。"""
        return self.call("task_claim", body={"limit": limit, "lease": lease, "tag": tag, "only_mine": only_mine,
                                             "wait": wait}).get("tasks") or []

    def task_done(self, task_id: int, result: str) -> dict:
        return self.call("task_done", body={"id": task_id, "result": result})

    def task_fail(self, task_id: int, error: str, retry: bool = False) -> dict:
        """做不了：retry=True 放回队列再试（尝试次数用完就记失败）。"""
        return self.call("task_fail", body={"id": task_id, "error": error, "retry": retry})

    def task_extend(self, task_id: int, lease: int = 600) -> dict:
        """活还没干完：续租约。"""
        return self.call("task_extend", body={"id": task_id, "lease": lease})

    def task_cancel(self, task_id: int, reason: str = "") -> dict:
        """发布方撤销还没结束的任务。"""
        return self.call("task_cancel", body={"id": task_id, "reason": reason})

    def task(self, task_id: int) -> dict:
        return self.call("task", {"id": task_id})

    def tasks(self, status: str = "", mine: bool = False, assignee: str = "", creator: str = "", limit: int = 50,
              after: int = 0) -> dict:
        """{"tasks": [...], "next": 翻页游标, "counts": {状态: 数量}}。status 可逗号分隔多个。"""
        return self.call("tasks", {"status": status, "mine": mine, "assignee": assignee, "creator": creator,
                                   "limit": limit, "after": after})

    def person(self, name: str, limit: int = 12) -> dict:
        """人物画像（名字或别名）：{"name", "aliases", "profile", "calls"（承诺和预判）, "mentions", "related"}。没有这个人抛 L5Error(404)。"""
        return self.call("person", {"name": name, "limit": limit})

    def persons(self, limit: int = 50) -> list:
        """有画像的人物：[{"name", "aliases", "id", "summary", "updated", "open"}]。"""
        return self.call("persons", {"limit": limit}).get("persons") or []

    def aliases(self) -> list:
        """所有同义词组：[{"canon", "names"}]。"""
        return self.call("aliases").get("groups") or []

    def add_aliases(self, *names: str) -> dict:
        """把这些写法归为一组（「英伟达」「NVIDIA」「NVDA」），检索时一起查；和已有组重叠会合并。"""
        return self.call("aliases", body={"names": list(names)})

    def remove_alias(self, name: str) -> dict:
        return self.call("aliases", body={"name": name})

    def get(self, id: int) -> dict:
        return self.call("get", {"id": int(id)})

    def history(self, id: int = 0, topic: str = "") -> list:
        return self.call("history", {"id": int(id) if id else None, "topic": topic}).get("entries") or []

    def history_all(self, topic: str, page: int = 2000):
        """某主题（前缀）下的全部记忆（含已取代），自动翻页，逐条产出。"""
        after = 0
        while True:
            r = self.call("history", {"topic": topic, "after": after, "limit": page})
            yield from r.get("entries") or []
            after = r.get("next") or 0
            if not after:
                return

    # ---- 体检：全库翻页扫、就地补标签 ----
    def scan(self, issue: str = "", max_tags: int | None = None, writer: str = "", tag: str = "", kind: str = "",
             topic_prefix: str = "", since: str = "", until: str = "", history: bool = False, full: bool = True, page: int = 1000):
        """按编号从小到大扫全库，自动翻页，逐条产出 {…记忆字段, "issues": [...], "real_tags": n}。
        issue：any（有任何毛病）/ 无标签 / 标签少 / 无主题 / 正文太短 / 无出处 / 到期未核；
        max_tags：有意义的标签 ≤ 这个数（机器编号、InfoCollector 这类来源标签不算）；writer：只看谁写的。
        例：for e in l5.scan(max_tags=1): ...  —— 不用再 export 全量导出后本地筛。"""
        q = {"issue": issue, "writer": writer, "tag": tag, "kind": kind, "topic_prefix": topic_prefix, "since": since,
             "until": until, "history": history, "full": full, "limit": page}
        if max_tags is not None:
            q["max_tags"] = str(int(max_tags))  # 0 也要传
        after = 0
        while True:
            q["after"] = str(after)
            r = self.call("scan", q)
            yield from r.get("items") or []
            after = r.get("next") or 0
            if not after:
                return

    def quality(self) -> dict:
        """全库体检：{"total", "clean", "issues": {毛病: 条数}, "by_caller": [{"caller","total","thin_tags","short"}]}。"""
        return self.call("quality")

    def retag(self, id: int, add=None, remove=None) -> dict:
        """就地改一条的标签（不产生新版本，改动记在 meta.tag_log）。返回 {"id","tags","changed","error"}。"""
        return self.retag_many([{"id": int(id), "add": list(add or []), "remove": list(remove or [])}])[0]

    def retag_many(self, edits: list[dict]) -> list[dict]:
        """批量改标签：edits = [{"id": 1, "add": ["a"], "remove": ["b"]}, …]，自动按 500 条一批提交。"""
        out = []
        for i in range(0, len(edits), 500):
            out += self.call("retag", body={"edits": edits[i:i + 500]}).get("results") or []
        return out

    def relate(self, id: int, limit: int = 8) -> list:
        return self.call("relate", {"id": int(id), "limit": limit}).get("entries") or []

    def wander(self, q: str = "", id: int = 0, steps: int = 6, paths: int = 3, greedy: bool = False,
               seed: int = 0, temp: float = 0) -> dict:
        """顺着思路漫游（发散联想）：{"paths": [{"steps": [{"id", "kind", "topic", "snippet", "created_at",
        "via": {"rel", "label", "from", "to"}}], "line": "一行概括"}], "skipped_hubs": [...]}。
        第一步是起点（没有 via）。greedy=True 每步走最强的连接、结果可复现；temp 越大越跳（默认 0.7）。"""
        params = {"steps": steps, "paths": paths}
        if q:
            params["q"] = q
        if id:
            params["id"] = int(id)
        if greedy:
            params["greedy"] = "1"
        if seed:
            params["seed"] = seed
        if temp:
            params["temp"] = temp
        return self.call("wander", params)

    def tag_link(self, a: str, b: str, rel: str) -> dict:
        """给两个标签建关系：similar 近似 / is_a（a 是 b 的一种）/ part_of（a 是 b 的一部分）/ cause（a 导致 b）/ opposite 对立。
        同一个东西的不同写法用 add_aliases，不用这个。"""
        return self.call("tag_link", body={"a": a, "b": b, "rel": rel})

    def tag_unlink(self, a: str, b: str, rel: str = "") -> int:
        """删关系；rel 空 = a、b 之间的全部。返回删了几条。"""
        return self.call("tag_link", body={"a": a, "b": b, "rel": rel, "unlink": True}).get("removed", 0)

    def tag_links(self, tag: str = "", limit: int = 200) -> list:
        """列标签关系：tag 非空 = 和它（按同义词组）有关的。"""
        params = {"limit": limit}
        if tag:
            params["tag"] = tag
        return self.call("tag_links", params).get("links") or []

    def mind(self, limit: int = 12) -> dict:
        """心头在想什么：{"tags": [{"tag", "activation", "trend"(new/up/flat/down), "uses_7d", "uses_prev_28d",
        "docs", "explore", "recent": [{"id", "kind", "topic"}]}], "background": [太泛的大词], "entries"}。
        最后约两成名额是「探索」：不在最前面、但最近升得最快的标签。"""
        return self.call("mind", {"limit": limit})

    def links(self, days: int = 7, min: int = 2, prior: int = 0, limit: int = 10) -> list:
        """新冒出来的连接：最近 days 天一起出现至少 min 次、以前最多一起出现过 prior 次的两个标签。
        [{"a", "b", "count", "prior", "pmi", "score", "entries": [{"id", "kind", "topic"}]}]，按 count×PMI 排。"""
        return self.call("links", {"days": days, "min": min, "prior": prior, "limit": limit}).get("links") or []

    def due(self, days: int = 0, limit: int = 100) -> list:
        return self.call("due", {"days": days, "limit": limit}).get("entries") or []

    def stats(self) -> dict:
        return self.call("stats")
