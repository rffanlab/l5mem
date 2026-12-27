# 部署和运维

[双节点容灾规划](DISASTER_RECOVERY.md)、[单机隔离演练](DR_DRILL.md)和[跨机同步与故障接管实测](DR_CROSS_HOST.md)仅用于测试。生产仍为单写，演练脚本不能用于生产切换。

## 1. 当前部署与历史环境

2026-12-27 起，正式库只有新主机一份在写。使用私有部署记录确认主机与直连地址。服务单元为 `l5mem`，内网入口 9110 代理到回环 19110。启动许可与对外放行分开控制。排障先看单元、回环、网关、授权结果，再确认客户端实际读写。健康请求成功不能证明写入鉴权通过。

158 只保留旧入口兼容转发、冻结副本和禁止误启动的单元条件。不得调用旧部署脚本、在旧机恢复写入或用旧机本地命令操作冻结副本。恢复、升级和备份前先确认唯一活动库，放写后回退必须隔离并核对增量。

### 迁移前的 158 布局，仅作历史参考

| 项 | 值 |
|---|---|
| 服务 | `l5mem`（systemd，用户 `l5mem`） |
| 对外地址 | `http://192.168.1.158:9110/`（nginx，要 E5 登录或 API Key） |
| 内部地址 | `127.0.0.1:19110`；socket `/run/l5mem/l5.sock` |
| 程序 | `/srv/e5-apps/l5mem/current` → `releases/<时间>`，保留 3 版 |
| 命令行 | `/usr/local/bin/l5`，`memo` 是同一个 |
| 数据库 | `/srv/e5-data/l5mem/l5.db`（还有 `-wal`、`-shm`） |
| 备份、巡检报告、使用日志 | 数据目录下的 `backups/`、`reports/`、`logs/usage.jsonl` |
| 运行日志 | `/srv/e5-logs/l5mem/l5mem.log` |
| 配置和写入令牌 | `/etc/e5-runtime/l5mem.env`，root 才能读 |

`rffanlab` 和 `infocollector` 在 `l5mem` 组里，所以在 158 上能直接用 `l5` 命令。

## 2. 部署

### 新主机预置与隔离验收

在 Linux x86_64 新主机上，以普通用户进入权限为 0700 的专用目录。使用 Python 3.11 以上版本及带 FTS5 的 SQLite。事先通过可信渠道核对两份脚本和程序的 SHA-256。使用一致性快照，不要使用运行库或旁边仍有 WAL、SHM 或回滚日志的文件。

```bash
python3 -IB prepare-inactive.py "$binary" --version "$version" --sha256 "$binary_sha" --target-host "$target_host"
python3 -IB verify-offline.py "$snapshot" --sha256 "$snapshot_sha"
```

首条命令只在当前目录创建临时演练树，执行程序的 version 子命令、静态检查候选单元并验证冲突保护。第二条用 immutable 和只读连接打开快照，恢复到内存，核对表计数、引用、两个 FTS 索引及检索抽样，并验证内存副本拒绝写入。前后均需核对快照摘要。检查不连接业务接口，不启动后台维护任务。

需要正式预置时，管理员应先将已审核脚本复制到 root 独占的目录，并再次比对摘要。由管理员用该脚本绝对路径执行第一条命令并显式追加 `--install-inactive`。仅适用于首次安装，要求 /srv/e5-apps 已存在且路径各级由 root 控制。已有目标目录、服务、运行数据、激活标志或端口冲突时拒绝安装。

预置仅落盘到 `/srv/e5-apps/l5mem/releases/<版本>/`，包含 l5、l5mem.service、l5mem.sysusers、l5mem.tmpfiles。后面三份是待审核的配置样本，未注册。脚本不会创建系统用户、环境文件、正式库、current 链接或激活标志，也不会修改 nginx 或 systemd 状态。

切换需另行协调。先冻结所有 HTTP 和 Unix socket 调用方，排空旧进程并正常结束以刷回访问计数，再取最终全量快照并复验。不要以最大编号推断数据完全一致。目标端正式数据、专用用户和目录、非空写令牌、网关与单写保护都准备好后，才可由切换负责人安装候选配置并授权激活。候选单元要求 `/etc/e5-runtime/l5mem.active`、非空正式库及独立环境文件，后端只绑定回环。切勿将演练快照当作切换时最新数据。

### 历史升级流程，仅供识别旧脚本，禁止用于当前生产

先编译出新的 `bin/l5`（部署脚本**不会**编译，只打包现成的）。然后由用户在 Windows 上运行：

```
D:\workspace\l5mem\deploy\deploy-158.bat        # 只部署 L5
D:\workspace\deploy-158-all.bat -Only l5        # 同上
D:\workspace\deploy-158-all.bat                 # 先 L5，再 InfoCollector
```

日志分别在 `l5mem\deploy-158.log` 和 `D:\workspace\deploy-158-all.log`。

脚本会：装新版本 → 重启 → 等健康检查，起不来自动退回上一版 → 载入同义词表 → 装 nginx 配置 → 登记 → 检查。不动数据；数据库升级在服务启动时自动做。

**怎么算成功**：看检查结果，`l5mem active`、`healthz 200`、体检通过，**版本号是刚编译的那个**。

- 登记返回 422：已知，不影响。
- 部署保留已有的 nginx 配置，首次安装才使用仓库模板。158 的网关策略可能与模板不同，排障时检查实际配置。
- 重启只要几秒。这期间 InfoCollector 写不进来的，会自己排队补写。

**手动退回上一版**：

```bash
ls /srv/e5-apps/l5mem/releases
sudo ln -sfn /srv/e5-apps/l5mem/releases/<旧版本> /srv/e5-apps/l5mem/current
sudo install -m 0755 /srv/e5-apps/l5mem/current/l5 /usr/local/bin/l5
sudo systemctl restart l5mem
```

### 更新 Windows 上的 l5mcp

不用关客户端，用新版程序来安装：

```powershell
D:\workspace\l5mem\bin\l5mcp-windows-amd64-<新版本>.exe install D:\workspace\l5mem\bin\l5mcp-windows-amd64.exe
```

已开着的会话继续用旧版，新开的会话用新版。`l5mcp check` 能看连没连上、能不能写；`l5mcp ps` 看有哪些在跑。

## 3. 日常查看

在当前正式主机上，先确认命令行已安装且指向正确的服务。使用 systemd 的部署可先执行 `systemctl status l5mem` 和 `journalctl -u l5mem`。以下为已配置本机命令行时的示例。

```bash
l5 stats                      # 条数、大小、到期多少
l5 doctor                     # 体检
l5 metrics --hours 24         # 谁在用、快不快
l5 quality                    # 哪些记忆写得薄、谁写的
l5 due                        # 该核对的
tail -n 50 /srv/e5-logs/l5mem/l5mem.log
```

改配置：

```bash
sudo nano /etc/e5-runtime/l5mem.env      # 可用的变量见 README.md「配置」
sudo systemctl restart l5mem
```

## 4. 备份和恢复

每天巡检时自动导出到 `backups/l5-日期.jsonl.gz`，保留 14 份。

从 2026.12.26.1 起，JSONL 也包含标签关系、任务和心头记录。旧文件可以导入，缺失的三类数据不能从旧文件恢复。恢复到空库后，核对 verified 和 restored 里的各表行数。另可停服复制整库。

```bash
sudo systemctl stop l5mem
sudo cp -a /srv/e5-data/l5mem/l5.db* <存放目录>/
sudo systemctl start l5mem
```

要停服务再拷：运行中只拷 `l5.db` 会漏掉 `-wal` 里还没合并的内容。

**从整库恢复**：停服务，移走现在的 `l5.db`、`l5.db-wal`、`l5.db-shm`，放回备份，属主改成 `l5mem:l5mem`，启动。

**从 JSONL 恢复**：要导入到**空库**。编号或内容已存在的会被跳过，不会覆盖。

```bash
sudo systemctl stop l5mem
sudo mv /srv/e5-data/l5mem/l5.db /srv/e5-data/l5mem/l5.db.old      # -wal、-shm 如果还在，也一起移走
sudo systemctl start l5mem
zcat l5-日期.jsonl.gz > /tmp/l5.jsonl && l5 import /tmp/l5.jsonl    # 看结果里 verified 是不是 true
```

恢复、批量改标签、`import-sqlite` 之前，都先做一次整库复制，并且先问用户。

## 5. 出问题怎么查

| 现象 | 先看什么 |
|---|---|
| 服务起不来 | `journalctl -u l5mem -n 50`，`l5mem.log` 末尾；磁盘满没满 |
| 401「需要 E5 登录或 X-E5-API-Key」 | nginx 拦的：没带或带错 `X-E5-API-Key` |
| 401「需要令牌」 | L5 拦的：没带或带错 `X-L5-Token` |
| MCP 里看不到写入工具 | 没配写入令牌，这是故意的 |
| MCP 里工具比文档少 | 服务端或 `l5mcp` 是旧版。远程 MCP 看服务端的版本，本机桥看 `l5mcp` 的版本 |
| 明明写过却查不到 | `l5 search 词 --history` 看是不是被取代或撤回；`l5 get <id>` 看状态；是「官方辟谣」的见 HANDOVER.md |
| 写入返回「已存在」但查不到 | 同样内容以前写过又被撤回了 |
| 换个说法就查不到 | 检索是按字面的。建同义词组：`l5 alias add 降价 价格回落` |
| 查出一堆不相干的 | 加 `min_rel=0.3`；查询词用具体的名字 |
| 检索变慢 | `l5 metrics` 看 p95；对照 SCALING.md 第 6 节的门槛 |
| 体检说索引对不上 | `l5 repair` 重建索引，不动记忆本体 |
| InfoCollector 写不进来 | 它的运行用户在不在 `l5mem` 组：`id infocollector`；加组之后要重启它 |
