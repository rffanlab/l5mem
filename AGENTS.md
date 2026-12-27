# 给接手开发的智能体：先读这一页

L5 是一组 AI 机器人和业务系统**共用的长期记忆库**。Go + SQLite，编译成一个静态程序。2026-12-27 已完成单写迁移。主机和直连 URL 以当前私有部署记录为准，158 仅保留过渡转发。

> 这份是**开发者**入口。`docs/AGENTS.md` 是另一份：给**使用** L5 的智能体看的接入说明（怎么配 MCP、有哪些工具）。别弄混，也别合并。

## 阅读顺序

1. `docs/HANDOVER.md`：现在什么状态、已知的问题、接手第一天做什么
2. `docs/REQUIREMENTS.md`：用户定过的规矩和原因。**改行为之前先查**
3. `docs/ARCHITECTURE.md`：代码结构、数据表、读写流程
4. `docs/DEVELOPMENT.md`：怎么编译、测试、加功能
5. `docs/OPERATIONS.md`：部署、备份恢复、排障
6. `docs/PITFALLS.md`：踩过的坑

专题：`README.md`（功能和命令全集）、`docs/DESIGN.md`（设计对照）、`docs/ASSOCIATION.md`（联想和漫游）、`docs/TASKS.md`（任务队列）、`docs/SCALING.md`（数据量大了怎么办）、`docs/REFLECT_METHOD.md`（每日沉思的方法）、`BENCH.md`（基准）。

## 不能碰的

- **旧的 Python 版 L5**：在另一台机器上，Hermes 机器人在用。用户说先不动。
- 正式库 `/srv/e5-data/l5mem/l5.db` 不直接用 SQL 改。改数据走当前服务的接口或命令行。保留 158 冻结原库与启动保护，禁止双写。
- 158 上别的服务、`/etc/fstab`、别的 Docker 容器。
- InfoCollector 是独立项目 `D:\workspace\infocollector`，有自己的 `AGENTS.md`。

## 必须遵守

- 用**中文**回复用户。
- **记忆不删只标**：取代、撤回都要能回看。不要加「物理删除」类的接口。
- **接口只加不改**：InfoCollector、白泽、Hermes 和各种 MCP 客户端都在用。新参数必须可选，旧字段的名字和含义不变。
- 改表要兼容老库：服务启动时自动迁移，不能要求手工步骤。
- 令牌不进代码、不进日志、不进回复。服务端使用正式主机的 `/etc/e5-runtime/l5mem.env`，限制访问权限。
- 改 bug 要查完整条链路，找同类问题一起修。
- 按用户 2026-12-26 的约定，L5 修改完成、验证通过后及时提交并推送到 GitHub，核对远程提交号。部署、批量修改正式数据仍要有用户授权。

## 最常用的命令

```bash
# 测试（Linux / WSL；-tags 不能省，否则报 no such module: fts5）
go vet -tags sqlite_fts5 ./...
go test -tags sqlite_fts5 ./...

# 编译全部程序到 bin/（会先跑测试）
VER=2026.12.26.1 bash build.sh
```

部署前按 [运维文档](docs/OPERATIONS.md) 确认目标与授权。旧 158 部署脚本不适用于当前正式库。
