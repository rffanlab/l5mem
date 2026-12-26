"""对独立 SQLite 备份做离线恢复演练。只读文件，恢复目的地仅为内存。"""
import argparse
from contextlib import closing
import hashlib
import json
import os
from pathlib import Path
import sqlite3
import stat
import sys


TABLES = ("entries", "entry_tags", "kv", "aliases", "tag_daily", "tasks",
          "entry_facets", "tag_links", "witnesses", "rulings", "fts_bi", "fts_tri")


def require(ok, message):
    if not ok:
        raise SystemExit(message)


def audit(event, args):
    if event.startswith(("socket.", "subprocess.", "os.exec", "os.posix_spawn")):
        raise PermissionError("离线检查不允许网络或子进程")
    if event == "sqlite3.connect":
        require(args[0] == ":memory:" or str(args[0]).endswith("?mode=ro&immutable=1"),
                "拒绝可写数据库连接")


def fingerprint(path, expected):
    st = path.lstat()
    require(stat.S_ISREG(st.st_mode) and st.st_uid == os.getuid() and not st.st_mode & 0o077,
            "仅检查当前用户的私有普通文件")
    for suffix in ("-wal", "-shm", "-journal"):
        require(not os.path.lexists(str(path) + suffix), "发现旁文件，请先生成完整的独立快照")
    with path.open("rb") as f:
        require(hashlib.file_digest(f, "sha256").hexdigest() == expected, "快照 SHA-256 不符")
    return st.st_dev, st.st_ino, st.st_size, st.st_mtime_ns


def summary(db):
    counts = {name: db.execute(f"SELECT count(*) FROM {name}").fetchone()[0] for name in TABLES}
    return dict(tables=counts, max_id=db.execute("SELECT max(id) FROM entries").fetchone()[0])


def check_index(db, name):
    require(not db.execute(f"SELECT rowid FROM {name} EXCEPT SELECT id FROM entries LIMIT 1").fetchone(),
            "全文索引存在孤立记录")
    checked = 0
    for row, text in db.execute(f"SELECT rowid,text FROM {name} WHERE rowid % 67 = 1 ORDER BY rowid"):
        if name == "fts_bi":
            phrase = next((w for w in text.split() if w.isalnum()), "")
        else:
            phrase = text.strip()[:18]
            if len(phrase) < 3:
                continue
        if not phrase:
            continue
        query = '"' + phrase.replace('"', '""') + '"'
        require(db.execute(f"SELECT 1 FROM {name} WHERE rowid=? AND {name} MATCH ?", (row, query)).fetchone(),
                f"{name} 抽检失败")
        checked += 1
    require(checked > 0, "没有可检索样本")
    return checked


def verify(path, expected):
    require(path.absolute() == path.resolve(), "快照路径不可经由符号链接")
    require(not path.parent.stat().st_mode & 0o077, "快照所在目录必须私有")
    before = fingerprint(path, expected)
    uri = path.absolute().as_uri() + "?mode=ro&immutable=1"
    with closing(sqlite3.connect(uri, uri=True)) as src, closing(sqlite3.connect(":memory:")) as restored:
        src.execute("PRAGMA temp_store=MEMORY")
        src.execute("PRAGMA query_only=ON")
        restored.execute("PRAGMA temp_store=MEMORY")
        src.backup(restored)
        restored.execute("PRAGMA query_only=ON")
        for db in (src, restored):
            require(db.execute("PRAGMA query_only").fetchone() == (1,), "只读模式失效")
        # 只在内存副本发起零行写探针，必须明确返回 SQLITE_READONLY。
        try:
            restored.execute("UPDATE entries SET use_count=use_count WHERE 0")
        except sqlite3.OperationalError as exc:
            require(exc.sqlite_errorcode == sqlite3.SQLITE_READONLY, "写探针未按预期拒绝")
        else:
            raise SystemExit("内存副本未拒绝写入")
        require(restored.execute("PRAGMA integrity_check").fetchall() == [("ok",)], "数据库完整性失败")
        require(not restored.execute("PRAGMA foreign_key_check").fetchone(), "外键检查失败")
        result = summary(restored)
        require(result == summary(src), "恢复前后表计数不一致")
        for table, key in (("entries", "superseded_by"), ("entry_tags", "eid"),
                           ("entry_facets", "eid"), ("witnesses", "eid"), ("rulings", "eid")):
            orphan = restored.execute(f"SELECT 1 FROM {table} e LEFT JOIN entries d ON e.{key}=d.id "
                                      f"WHERE e.{key} IS NOT NULL AND d.id IS NULL LIMIT 1").fetchone()
            require(not orphan, table + " 有无效引用")
        cnt = result["tables"]
        require(cnt["entries"] == cnt["fts_bi"] == cnt["fts_tri"], "索引行数不一致")
        result["matched"] = {t: check_index(restored, t) for t in ("fts_bi", "fts_tri")}
    require(before == fingerprint(path, expected), "运行期间快照发生变化")
    print(json.dumps(dict(result, integrity="ok", read_only=True, unchanged=True, sha256=expected)))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("snapshot", type=Path)
    parser.add_argument("--sha256", required=True)
    args = parser.parse_args()
    require(sys.flags.isolated and os.geteuid() != 0 and sys.version_info >= (3, 11),
            "请用普通用户执行 python3 -IB（3.11 或更高版本）")
    sys.addaudithook(audit)
    verify(args.snapshot, args.sha256)
