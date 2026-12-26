# 开发流程

## 1. 编译环境

需要 **Linux x86_64**（WSL 也行）、**Go 1.24.7 以上**、**gcc**。SQLite 通过 cgo 编进程序，所以主程序 `l5` 不能在 Windows 上直接交叉编译。

之前是在云端 Linux 容器里编译，再把 `bin/` 拷回本机的。**用户这台 Windows 有没有 WSL、Docker 没有确认过**，接手时先查：

```powershell
wsl -l -v
docker version
```

**WSL（Ubuntu）**

```bash
sudo apt install -y gcc libc6-dev
# Go 用官网的包装 1.24.7 以上；apt 里的版本通常太旧
cd /mnt/d/workspace/l5mem
export GOPROXY=https://goproxy.cn,direct
VER=$(date +%Y.%m.%d).1 bash build.sh
```

**Docker**（写文档时没有实际跑过）

```powershell
docker run --rm -v D:\workspace\l5mem:/src -w /src -e GOPROXY=https://goproxy.cn,direct -e VER=2026.12.26.1 golang:1.24 bash build.sh
```

都没有的话，可以问用户要不要在 158 上临时编译。

`build.sh` 先跑测试，再生成 `bin/l5`（静态链接，任何 x86_64 Linux 都能跑）和 5 个平台的 `bin/l5mcp-*`。报 `error obtaining VCS status` 是 git 目录有问题，加 `GOFLAGS="-mod=mod -buildvcs=false"`，注意 `build.sh` 里会重设 `GOFLAGS`，要改那一行。

`bin/` 不进 git。只改 `l5mcp` 的话不需要 gcc，Windows 上装了 Go 就能编：

```powershell
$env:CGO_ENABLED="0"; go build -trimpath -ldflags "-s -w -X main.version=2026.12.26.1" -o bin\l5mcp-windows-amd64-2026.12.26.1.exe .\cmd\l5mcp
```

版本号写成 `年.月.日.当天第几版`。

## 2. 测试

```bash
go vet -tags sqlite_fts5 ./...
go test -tags sqlite_fts5 ./...
go test -tags sqlite_fts5 -run TestOfficialOverrides -v ./internal/store/
```

**`-tags sqlite_fts5` 不能省**，否则全部报 `no such module: fts5`。

测试都用临时库，不会碰正式库。

| 测试 | 覆盖 |
|---|---|
| `store_test.go`、`v2_test.go` | 写入、检索、取代、并发、导出导入、同义词、折叠、时间筛选 |
| `witness_test.go` | 三人成虎、反话不互证、官方裁定 |
| `search_rel_test.go` | 相关度 |
| `wander_test.go`、`mind_test.go`、`person_test.go`、`scan_test.go`、`task_test.go` | 对应功能 |
| `internal/server/*_test.go` | HTTP 接口、MCP、工具清单 |

默认跳过的性能测试：

```bash
L5_PROF=1  go test -tags sqlite_fts5 -run TestProfSearch -v ./internal/store/
L5_PERF=1  go test -tags sqlite_fts5 -run TestWanderPerf -v ./internal/store/
L5_SCALE=200000 L5_SCALE_DIR=/tmp/l5scale go test -tags sqlite_fts5 -run TestScaleProf -v ./internal/store/
go run -tags sqlite_fts5 ./cmd/l5bench -sizes 1000,10000,50000
```

## 3. 本地跑一个试验用的

```bash
D=$(mktemp -d)
L5_TOKEN=test ./bin/l5 serve --data $D --socket $D/l5.sock --http 127.0.0.1:19119 &
export L5_SOCKET=$D/l5.sock
./bin/l5 add "测试" "第一条记忆" -t 试验
./bin/l5 search 记忆 --explain
```

网页在 `http://127.0.0.1:19119/`。**注意环境变量**：设了 `L5_URL` 时命令行会连那个地址，可能就是正式库。做试验前先 `unset L5_URL`。

## 4. 一次改动的步骤

1. 查 REQUIREMENTS.md 和 PITFALLS.md。
2. 先写一个会失败的测试。
3. 改代码，找同类写法一起改。
4. `go vet` 和全部测试。
5. 动了 `search.go` 要跑基准，和 `BENCH.md` 比，不能明显变慢，recall@5 应该还是 1.00。
6. 更新文档：接口和命令改 `README.md`（中英文都改）；工具改 `docs/AGENTS.md`；其他改对应专题。
7. 验证通过后及时提交并推送到远端，核对提交号。部署前确认授权，编译后部署，核对线上版本号。

## 5. 常见改动怎么做

**加一个接口**，要改这些地方：

1. `internal/store/` 实现，写操作要拿 `wmu`、用事务。
2. `internal/server/server.go`：`req` 加参数；`parseReq` 里加 GET 参数的解析；`dispatch` 加分支；只读的加进 `readOnly`。
3. `cmd/l5/main.go`：命令行、输出格式、`usage` 说明。
4. `clients/python/l5client.py`。InfoCollector 有一份拷贝在 `apps/core/l5client.py`，它要用的话那边也得更新。

**加一个智能体工具**：在 `internal/agent/tools.go` 的 `Tools` 加一项，MCP、函数调用、OpenAPI 都会自动有。然后在 `format.go` 的 `Format` 里写怎么显示成文字。写操作标 `Write: true`。工具说明是写给模型看的，要讲清楚**什么时候该用、什么时候不该用**。每多一个工具，每次对话都多花 token，能并进已有工具的就别新加。

**加一列或一张表**：在对应文件的 schema 常量里写 `CREATE TABLE IF NOT EXISTS`，加列要自己判断有没有再 `ALTER TABLE`，都放进 `store.go` 的 `migrate`。然后想三件事：

- `export` / `import` 要不要带上它（这里漏过，见 HANDOVER.md）；
- `repair` 要不要重建它；
- `doctor` 要不要检查它。

**改量级抽取规则**（`facet.go`）：改完要把规则版本加一，下次启动会对全部记忆重算。

**改排序权重**：先用环境变量试（`L5_W_LEX` 等），确认有效再改默认值。

## 6. 代码习惯

- 注释、日志、报错都用中文。报错要告诉调用的人怎么改。
- 注释写「为什么」。
- 尽量不加依赖，现在只有一个 `go-sqlite3`。Python 客户端只用标准库。
- 时间存两份：给人看的字符串和 unix 秒。比较一律用 unix 秒。
- 读路径不写库。
