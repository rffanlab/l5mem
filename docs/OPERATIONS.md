# 部署和运维

## 1. 158 上有什么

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
- **nginx 配置每次部署都会被项目里的覆盖**（`deploy/nginx-l5mem.conf` → `/etc/nginx/sites-available/e5-l5mem.conf`）。在 158 上手改过的会丢，要改就改项目里这份。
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

在 158 上：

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

⚠ **这份备份不含标签关系、任务、心头记录**（见 HANDOVER.md 第 4 节）。要完整的，复制整个库：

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
