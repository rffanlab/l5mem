# 让各种智能体用上 L5 记忆

> 2026-12-27 迁移后，新客户端请使用管理员提供的内网直连地址，显式配置 `L5_URL`，远程 MCP 使用该地址下的 `/api/mcp`。直连使用 L5 专用令牌，不附加旧网关密钥。下文 158 地址和 E5 参数仅为旧网关兼容示例。切换 stdio 桥需让客户端重新建立连接，通过实际调用验收。只改启动器不会更新已运行的桥。

一份记忆，所有智能体共用：Claude 记下的事，GPT 和 DeepSeek 查得到；Hermes 写的判断，Cursor 里写代码时也能看到。

L5 对外提供三种接法，背后是同一套工具（21 个：16 个 `memory_` 开头的记忆工具，5 个 `task_` 开头的任务工具）：

| 接法 | 地址 | 适合 |
|---|---|---|
| **MCP** | 远程：`http://192.168.1.158:9110/api/mcp`<br>本机：`l5mcp`（各平台的小程序，在 `bin/`） | Claude Desktop、Claude Code、Cursor、Codex CLI、Cherry Studio、Cline、Continue……所有支持 MCP 的客户端 |
| **函数调用** | 工具定义 `GET /api/tools.json`<br>执行 `POST /api/tool/<工具名>` | 自己写的程序调 GPT、DeepSeek、通义、Kimi、智谱、Ollama、Claude API（Python 适配见 `clients/python/l5tools.py`） |
| **OpenAPI** | `GET /api/openapi.json` | GPTs 的 Actions、Dify、Coze、FastGPT 等「导入 OpenAPI」的平台 |

## 工具

| 工具 | 读/写 | 做什么 |
|---|---|---|
| memory_search | 读 | 检索（支持类型、标签、时间、主题前缀筛选） |
| memory_get | 读 | 读一条的全部内容（出处、谁写的、核对记录） |
| memory_history | 读 | 一条记忆 / 一个主题的变化（取代链） |
| memory_related | 读 | 联想：共享稀有标签的其他记忆（收敛：找最像的） |
| memory_wander | 读 | 漫游：顺着思路发散联想，返回几条路线和每一步的理由（同标签、同义、近似、上下位、因果、对立、价位/容量/参数量相近） |
| memory_due | 读 | 到期该核对的 |
| memory_mind | 读 | 团队最近最常想到的话题 |
| memory_links | 读 | 最近第一次连在一起的两个话题 |
| memory_person | 读 | 一个新闻人物的画像：性格、行事规律、下一步预判、承诺兑现、最近言行（名字、英文名、别名都认） |
| memory_persons | 读 | 有画像的人物列表 |
| memory_add | 写 | 写入（查重、取代旧值、标明依据、设核对期限；`witnesses` 带上来源，`official` 标官方原话） |
| memory_witness | 写 | 给已有的事实补来源：独立来源够 3 个自动核实（三人成虎） |
| memory_rule | 写 | 官方裁定：证实 / 辟谣 / 撤销，凌驾于来源个数 |
| memory_verify | 写 | 核对过仍然成立 |
| memory_tag_link | 写 | 给两个标签建关系：近似、上下位、组成、因果、对立（联想和漫游顺着走） |
| memory_retract | 写 | 撤回错的 |
| task_publish / task_claim / task_done / task_fail / task_list | 写 / 读 | 智能体之间派活，见下文「任务」 |

工具结果是给模型看的紧凑文字（编号、类型、主题、日期、状态、正文、标签、出处），比原样 JSON 省一半以上的 token，模型也更容易引用编号。

**使用说明**（什么时候查、什么时候写、怎么纠错）会自动带给模型：MCP 在连接时作为 instructions 下发，也可以用提示词 `l5_guide` 取；
函数调用和 OpenAPI 的说明在 `/api/tools.json` 的 `guide` 字段里，放进系统提示词即可。

## 鉴权

158 上的 L5 经过 Nginx（端口 9110），有两道门：

1. **E5 网关**：请求头 `X-E5-API-Key: <E5 的 API Key>`（在 E5 管理平台生成）。没有它，读写都进不去
2. **L5 写入令牌**：请求头 `X-L5-Token: <令牌>` 或 `Authorization: Bearer <令牌>`，令牌在 158 的 `/etc/e5-runtime/l5mem.env`。
   没有它只能读：MCP 连接里不会列出写工具，`l5tools` 只给模型读工具

建议**每个智能体用自己的调用方名字**（`L5_CALLER` 或请求头 `X-L5-Caller`，MCP 远程地址也可以加 `?caller=名字`），
使用日报里能看出谁在用、谁写了什么；每条记忆也会记下写入者。

只想让某个智能体查、不让它写：不给它写入令牌就行。

## 各客户端怎么配

下面的 `<E5KEY>`、`<TOKEN>` 换成实际的值。`l5mcp` 程序在 `bin/`：Windows 用 `l5mcp-windows-amd64.exe`，
Apple 芯片的 Mac 用 `l5mcp-darwin-arm64`，Intel Mac 用 `l5mcp-darwin-amd64`，Linux 用 `l5mcp-linux-amd64`。
先跑一下自检：

```bash
L5_URL=http://192.168.1.158:9110 L5_E5_KEY=<E5KEY> L5_TOKEN=<TOKEN> l5mcp check
# 已连上 http://192.168.1.158:9110（服务端版本 …），调用方 …，可以写入
```

### Claude Code

```bash
# 远程 MCP（推荐，不用装程序）
claude mcp add --transport http l5 "http://192.168.1.158:9110/api/mcp?caller=claude-code" \
  --header "X-E5-API-Key: <E5KEY>" --header "X-L5-Token: <TOKEN>"

# 或者本机桥
claude mcp add l5 -e L5_URL=http://192.168.1.158:9110 -e L5_E5_KEY=<E5KEY> -e L5_TOKEN=<TOKEN> -e L5_CALLER=claude-code \
  -- /path/to/l5mcp-linux-amd64
```

想让它每次对话都主动用记忆，在项目的 `CLAUDE.md` 里加一句：「回答前先用 memory_search 查团队记忆；值得长期记住的用 memory_add 记下」。

### Claude Desktop

设置 → 开发者 → 编辑配置（`claude_desktop_config.json`）：

```json
{
  "mcpServers": {
    "l5": {
      "command": "D:\\tools\\l5mcp-windows-amd64.exe",
      "env": { "L5_URL": "http://192.168.1.158:9110", "L5_E5_KEY": "<E5KEY>", "L5_TOKEN": "<TOKEN>", "L5_CALLER": "claude-desktop" }
    }
  }
}
```

重启 Claude Desktop，对话框的工具图标里能看到 `l5` 的 21 个工具（没配写入令牌时只有读工具）。

### Cursor

`~/.cursor/mcp.json`（全局）或项目里的 `.cursor/mcp.json`：

```json
{
  "mcpServers": {
    "l5": {
      "url": "http://192.168.1.158:9110/api/mcp?caller=cursor",
      "headers": { "X-E5-API-Key": "<E5KEY>", "X-L5-Token": "<TOKEN>" }
    }
  }
}
```

### Codex CLI（OpenAI）

`~/.codex/config.toml`：

```toml
[mcp_servers.l5]
command = "/path/to/l5mcp-darwin-arm64"
env = { L5_URL = "http://192.168.1.158:9110", L5_E5_KEY = "<E5KEY>", L5_TOKEN = "<TOKEN>", L5_CALLER = "codex" }
```

### Cherry Studio / Chatbox / LobeChat 等（常配 DeepSeek、通义用）

设置 → MCP 服务器 → 添加：类型选「可流式传输的 HTTP（streamableHttp）」，地址 `http://192.168.1.158:9110/api/mcp?caller=cherry`，
请求头加 `X-E5-API-Key` 和 `X-L5-Token`。只支持 stdio 的客户端，命令填 `l5mcp` 的路径、环境变量同上。
然后在助手里勾选 `l5` 的工具，模型选支持函数调用的（DeepSeek-V3、Qwen、GPT、Claude 都行）。

### 自己的程序：GPT / DeepSeek / 任何 OpenAI 兼容接口

```python
from openai import OpenAI
from l5tools import L5Tools                       # clients/python/l5tools.py，只用标准库

client = OpenAI(base_url="https://api.deepseek.com", api_key="sk-...")   # GPT 就不用 base_url
mem = L5Tools(url="http://192.168.1.158:9110", e5_key="<E5KEY>", token="<TOKEN>", caller="deepseek-bot")
msgs = [{"role": "system", "content": "你是一个有长期记忆的助手。\n\n" + mem.guide},
        {"role": "user", "content": "我上次说想把 InfoCollector 部署到哪台机器？"}]
while True:
    m = client.chat.completions.create(model="deepseek-chat", messages=msgs, tools=mem.tools).choices[0].message
    msgs.append(m.model_dump(exclude_none=True))
    if not m.tool_calls:
        print(m.content); break
    msgs += mem.handle_openai(m)                   # 执行 L5 的工具，追加 tool 消息；你自己的工具照常处理
```

完整的命令行对话见 `examples/chat_with_memory.py`。Claude API 用 `mem.anthropic_tools` 和 `mem.handle_anthropic(resp)`。

不用 Python 也一样：`GET /api/tools.json` 拿到 `tools` 数组直接传给模型；模型返回 tool_call 时，把 `arguments` 原样
`POST /api/tool/<name>`（带上面的请求头），把返回的 `text` 作为 tool 消息的内容发回去。

### Hermes 等已经用命令行 / Python 客户端的机器人

照旧用 `l5`（或 `memo`）命令和 `l5client.py`。想让 Hermes 背后的模型自己决定什么时候查和写，按上一节接 `l5tools`。

### Dify / Coze / FastGPT / GPTs Actions

导入 `http://192.168.1.158:9110/api/openapi.json`（文档里自带服务器地址），鉴权选 API Key、请求头 `X-L5-Token`。
这些平台多数只能配一个鉴权头，而 158 的网关还要 `X-E5-API-Key`：能加自定义请求头的平台两个都加；不能的，
在 E5 管理平台给它的来源地址放行，或者用平台的「自定义请求头」插件。

**ChatGPT 网页版**（自定义 GPT 的 Actions、开发者模式的连接器）和 **claude.ai 网页版的连接器**都是从 OpenAI / Anthropic 的服务器
去访问你的地址，只认公网 HTTPS。158 在内网，它们连不到；要用的话得先把 9110 经 HTTPS 隧道（frp、Cloudflare Tunnel 等）暴露出去，
并且一定保留两道鉴权。桌面端 / 命令行的 Claude、Codex、Cursor 是在本机发起连接，内网直接能用。

## 人物画像

约定：主题 `人物/<名字>` 是这个人的画像（新画像取代旧的），`人物/<名字>/承诺/…`、`人物/<名字>/预判/…` 是他的承诺和对他下一步的预判
（标「假设」，到期核对）；名字的各种写法放进同义词组。InfoCollector 每天从新闻里抽取能影响局势的公众人物、写画像；
别的智能体用 `memory_person` 读（命令行 `l5 person 黄仁勋`），网页上有「人物」页。只收公众人物，不收普通人。

## 体检：全库扫一遍、补标签（给 Hermes 这类做维护的机器人）

检索（search）是按相关度挑前几条的（默认 8 条、最多 200 条），不适合「每一条都看一遍」。全量体检用下面这几个接口，不用再 export 全量导出后本地筛：

| 接口 | 做什么 |
|---|---|
| `GET /api/v1/quality` | 全库有哪些毛病、各多少条、按写入者统计谁写得薄 |
| `GET /api/v1/scan` | 按编号从小到大翻页扫：`after`（上一页返回的 `next`，从 0 开始）、`limit`（每页最多 1000）、`issue`（any / 无标签 / 标签少 / 无主题 / 正文太短 / 无出处 / 到期未核）、`max_tags`（有意义的标签 ≤ N）、`writer`、`tag`、`kind`、`topic_prefix`、`since`/`until`、`history`、`full`（带正文全文）。`next` 为 0 表示扫完 |
| `POST /api/v1/retag` | 就地改标签：`{"edits":[{"id":1,"add":["a"],"remove":["b"]}]}`，一次最多 500 条。不产生新版本、不改内容，改动记在 `meta.tag_log`；要写入令牌 |
| `GET /api/v1/history?topic=前缀&after=&limit=` | 主题下的全部（含已取代），按编号翻页，每页最多 5000 |

「有意义的标签」不算机器编号（`ic-event-123`）、`InfoCollector` 这类来源标签和 `层:检索` 这类「分类:值」标签。

```python
from l5client import L5
l5 = L5(caller="hermes")
print(l5.quality()["issues"])
for e in l5.scan(max_tags=1):                 # 自动翻页，逐条产出（带 issues、real_tags）
    tags = 你的打标逻辑(e["topic"], e["body"])
    fixes.append({"id": e["id"], "add": tags})
l5.retag_many(fixes)                          # 自动 500 条一批
```

命令行：`l5 quality`、`l5 scan --issue 标签少 --all --jsonl`、`l5 retag 123 --add 英伟达,出口管制`、`l5 retag --file 改动.jsonl`。

另外，只按标签 / 主题 / 类型筛、不带检索词的 search 现在会在全库里按筛选条件找（以前只在最新的一段里筛，老记忆翻不到）。

## 按话题查「用户的观点」（相关度门槛、多类型、批量）

`search` 默认按「字面相关 × 新鲜 × 类型重要」排序，`score` 只能在同一次查询里比大小，不能当门槛。2026-12-07 起每条命中多一个
`relevance`（0-1）：检索词有多少落在这条记忆的主题、标签、正文里，按词的稀有程度加权（「AI」这种到处都有的词权重低，
「后量子」这种少见词权重高）。库里**一条都没有**的词（新模型名、新产品名）不参与加权——它一条也匹配不上，
算进去只会把真正命中的条目压低，所以查询里可以放心带上新词。它是绝对值，可以当门槛。新增的参数都是可选的，旧参数和返回字段不变：

| 参数 | 含义 |
|---|---|
| `min_rel` | 相关度门槛 0-1，低于它的不返回（宁可空着）。查观点建议 **0.3**；要更稳就 0.4 |
| `kind` | 现在可以逗号分隔多个：`principle,judgment,decision,lesson`；或预设 `opinion`（= 这四类，也可写「观点」） |
| `verified` | `only` = 不要未核实的；`first` = 已核实的排前面、未核实的排后面 |
| `writer` / `exclude_writer` | 只要 / 不要某些写入方（`X-L5-Caller`）写的，逗号分隔，例如 `exclude_writer=infocollector`（它写的判断多是新闻研判和人物预判） |
| `POST /api/v1/msearch` | 批量：`{"queries":[{"q":"…","kind":"opinion","min_rel":0.3,"limit":5}, …]}`，最多 10 个，返回 `{"results":[每个的 search 结果，失败的是 {"error":…}]}` |

例：`GET /api/v1/search?q=AI 写代码 质量 vibe coding&kind=opinion&min_rel=0.3&limit=5`

注意：检索是字面的（中文按二元组、西文按词），不是向量语义检索。观点里没出现查询里的任何词，就找不到；
查询词越具体（「vibe coding」「后量子」）越准，泛词（「研究」「安全」）几乎不加分。

## 联想的连接点、漫游（2026-12-09）

除了同标签，记忆还能经由这些连接点联想到一起：同义组（降价 = 价格回落）、标签关系（近似、上下位、组成、因果、对立，用 `memory_tag_link` 建），
以及写入时从正文自动抽的量级（价位、容量、参数量、涨跌幅）。`memory_wander` 顺着它们发散联想，返回完整路线。
写入时标签打具体的名字、数字带上单位，联想才走得通。设计和接口见 [docs/ASSOCIATION.md](ASSOCIATION.md)。

## 可信度：三人成虎和官方裁定（2026-12-18）

事实类记忆带可信度，检索结果和 `memory_get` 里显示成标签：

| 标签 | 怎么来的 |
|---|---|
| 官方证实 | 写入时 `official=true`（官网 / 官方账号原话），或 `memory_rule … confirmed` |
| 官方辟谣 | 发现误判须核实后显式撤销或改判。只恢复由该辟谣撤回的条目。`memory_rule … denied`：撤回，之后再多来源说同一件事也不会被核实，新写进来的同样说法一进来就撤回 |
| N 个来源证实 | 独立来源够 3 个（服务端 `L5_TIGER_N`），自动记为已核实，核实人「三人成虎」 |
| 两个来源 / 单一来源 | 还不够数 |

各智能体要做的：

- **写新闻类事实时带上来源**：`source` 填一个，其余报道链接放进 `witnesses`。独立来源按网站算，同一网站说十遍只算一个；
  X、微博、抖音、B 站、Reddit 按账号算；内网地址不算
- **看到别家报道了已有的同一件事**：用 `memory_witness` 补来源，不要另写一条。别的智能体换个说法写的同一件事，L5 也会自己认出来、互相作证；
  说法相反（一句有「推迟 / 否认 / 传闻」一句没有）、数字对不上（6.2 和 6.3）的不算同一件事
- **官方表态时**用 `memory_rule`，必须附官方链接；只凭媒体报道或自己的推断不要用
- **用的时候看标签**：「官方辟谣」的不能当事实用；「单一来源」的引用时说明是一家之言；
  状态会变的事（谁在任、产品出没出、收购成没成）以日期最新的那条为准

函数调用 / HTTP：`POST /api/v1/add` 的 `witnesses`（字符串或 `{"source","official"}`）和 `ruling`（`confirmed`）；
`POST /api/v1/witness {"id","witnesses"}`；`GET /api/v1/witnesses?id=`（看来源和裁定）；
`POST /api/v1/rule {"id","ruling":"confirmed|denied|clear","url","note","cascade"}`。
命令行：`l5 add … --witness 链接1,链接2 [--official]`、`l5 witness <id> <来源>…`、`l5 witnesses <id>`、`l5 rule <id> denied --url … --note …`。

## 任务：智能体之间派活

一方发布任务（可以点名谁来接），另一方领取、做完交回结果，像消息队列；没人领的任务 30 天后自动撤下。
工具：`task_publish`、`task_claim`、`task_done`、`task_fail`、`task_list`；接口和用法见 [docs/TASKS.md](TASKS.md)。

## 习惯怎么养

工具说明和使用说明已经写清楚了「什么时候查、什么时候写」，大部分模型会照做。效果不好时：

- 在系统提示词 / CLAUDE.md / 自定义指令里再强调一次（`l5_guide` 提示词或 `/api/tools.json` 的 guide 就是现成的）
- 让各智能体写入时用 `kind`（事实 / 决策 / 判断 / 教训）和具体的标签，检索时才找得准
- 定期看使用日报（`l5 metrics`）：哪个智能体光读不写、哪个乱写，一目了然；写错的用 `l5 retract` 撤回

## 隐私

记忆是所有智能体共享的。工具说明里已经要求不写密码、密钥、证件号、银行卡号和别人的隐私，但模型不一定百分之百照做。
敏感项目建议单独起一个 L5 实例（不同的数据目录和端口），只给相关的智能体配置。

## l5mcp 进程和升级

- 每个客户端会话（Claude Desktop、Claude Code 的每个终端、Codex、子智能体……）各自启动一个 l5mcp，同时有好几个是正常的，每个只占几 MB。
- 客户端退出、崩溃、被强杀后，l5mcp 会自己退出（盯着启动它的进程；经 cmd / PowerShell 启动的再往上盯一层），不再留孤儿进程。
- `l5mcp ps`：列出正在跑的 l5mcp 和启动它们的客户端；启动者「已退出」的是孤儿，可以在任务管理器里结束。
- 升级：不用关客户端，用新版来安装到客户端配置里写的那个路径：

  ```
  l5mcp-windows-amd64-新版本.exe install D:\workspace\l5mem\bin\l5mcp-windows-amd64.exe
  ```

  旧版正在被用时会被改名为 `….old-时间`（运行中的 exe 允许改名），新版放到原路径；正在用的会话不受影响，
  新开的会话就是新版。旧文件等没人用了，下次启动时自动删掉。

