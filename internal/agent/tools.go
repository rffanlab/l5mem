// Package agent 把 L5 记忆库包装成智能体能直接用的「工具」：
//
//   - MCP（Model Context Protocol）：Claude Desktop / Claude Code / Cursor / Codex CLI / Cherry Studio 等支持 MCP 的客户端。
//     本机用 `l5 mcp`（stdio），远程用服务端的 /api/mcp（Streamable HTTP）
//   - OpenAI 函数调用格式（/api/tools.json）：GPT、DeepSeek、通义、Kimi、智谱、Ollama 等兼容 OpenAI 接口的模型
//   - OpenAPI 3.1（/api/openapi.json）：ChatGPT 的 GPTs Actions、Dify、Coze 等按 OpenAPI 导入工具的平台
//
// 三种格式出自同一份工具清单（Tools），改一处全都跟着变。
package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Param 一个工具参数。
type Param struct {
	Name     string
	Type     string // string / integer / number / boolean / array
	Items    string // array 的元素类型
	Desc     string
	Required bool
	Enum     []string
}

// Tool 一个暴露给智能体的工具，对应 L5 的一个接口（Op）。
type Tool struct {
	Name   string
	Op     string
	Title  string
	Desc   string
	Write  bool // 写操作：需要写入令牌
	Params []Param
}

var kinds = []string{"principle", "decision", "judgment", "lesson", "fact", "memo"}

// Tools 是全部工具。描述写给模型看：什么时候该用、怎么用。
var Tools = []Tool{
	{Name: "memory_search", Op: "search", Title: "检索长期记忆",
		Desc: "在团队共享的长期记忆库（L5）里检索。回答涉及用户、项目、过去的决定、事实、判断之前，先查一下有没有已知的记忆；" +
			"做新判断前，查一下以前的判断和教训。中文按字检索，不需要分词；关键词 2-6 个字效果最好，可以空格分隔多个词。" +
			"Search the team's shared long-term memory before answering questions about the user, projects, past decisions or facts.",
		Params: []Param{
			{Name: "q", Type: "string", Desc: "检索词，例如「GPU 租赁价格」「黄仁勋 离任」", Required: true},
			{Name: "limit", Type: "integer", Desc: "返回条数，默认 8，最多 30"},
			{Name: "kind", Type: "string", Desc: "只看某一类：principle 原则 / decision 决策 / judgment 判断 / lesson 教训 / fact 事实 / memo 备忘；" +
				"opinion = 观点类（原则、决策、判断、教训四类一起，不要事实和备忘）", Enum: append(append([]string{}, kinds...), "opinion")},
			{Name: "min_rel", Type: "number", Desc: "相关度门槛 0-1（检索词按稀有程度加权、有多少落在这条里）；查观点建议 0.3，宁可空着也不硬凑"},
			{Name: "tag", Type: "string", Desc: "只看带这个标签的"},
			{Name: "since", Type: "string", Desc: "只看这之后写入的：7d、24h、2026-11-01"},
			{Name: "until", Type: "string", Desc: "只看这之前写入的（回看「当时怎么想」）"},
			{Name: "topic_prefix", Type: "string", Desc: "按主题前缀筛，例如「追踪线/」「决策/」"},
			{Name: "history", Type: "boolean", Desc: "连已被取代、撤回的旧值一起看"},
		}},
	{Name: "memory_get", Op: "get", Title: "读一条记忆",
		Desc:   "按编号读一条记忆的完整内容（出处、谁写的、核对记录、是否已被取代）。",
		Params: []Param{{Name: "id", Type: "integer", Desc: "记忆编号", Required: true}}},
	{Name: "memory_add", Op: "add", Title: "写入长期记忆", Write: true,
		Desc: "把值得长期记住的东西写进团队共享记忆：用户明确说过的事实和偏好、做出的决定和理由、经过验证的判断、踩过的坑（教训）、原则。" +
			"不要写闲聊、一次性的中间结果、没把握的猜测（真要写，unverified=true）。写之前先 memory_search 查重；" +
			"同一件事有了新值时，用 supersedes 取代旧条目，而不是另写一条。" +
			"Write durable facts, decisions, judgments and lessons. Search first; use supersedes to replace an outdated entry.",
		Params: []Param{
			{Name: "topic", Type: "string", Desc: "一句话主题，同一主题的新值会取代旧值，例如「部署/158 的 L5 端口」", Required: true},
			{Name: "body", Type: "string", Desc: "记忆正文：单独拿出来也看得懂，写清楚谁、什么、为什么、数字和日期", Required: true},
			{Name: "kind", Type: "string", Desc: "类型，默认 fact", Enum: kinds},
			{Name: "tags", Type: "array", Items: "string", Desc: "标签，2-5 个具体的词（公司名、项目名、领域），不要用太泛的词"},
			{Name: "source", Type: "string", Desc: "出处：链接、文件路径，或「用户在对话里说的」"},
			{Name: "volatility", Type: "string", Desc: "生命周期：stable 长期不变 / slow 半年核对一次 / volatile 一个月核对一次；不填自动判断", Enum: []string{"stable", "slow", "volatile"}},
			{Name: "unverified", Type: "boolean", Desc: "没有证据、只是推测时设 true（7 天后进待核对清单）"},
			{Name: "supersedes", Type: "array", Items: "integer", Desc: "这条取代哪些旧条目（编号）"},
			{Name: "cites", Type: "array", Items: "integer", Desc: "这条是根据哪些旧记忆推出来的（编号）"},
			{Name: "recheck_days", Type: "integer", Desc: "多少天后需要回头核对（预测、假设填它的期限）"},
			{Name: "witnesses", Type: "array", Items: "string", Desc: "说过这件事的来源（链接或媒体名），source 之外的都放这里；" +
				"独立来源（按网站算）够 3 个，L5 自动记为已核实（三人成虎）"},
			{Name: "official", Type: "boolean", Desc: "这条就是官网 / 官方账号的原话或公告时设 true（官方证实，凌驾于来源个数）；转述的新闻不要设"},
		}},
	{Name: "memory_witness", Op: "witness", Title: "给一条事实补来源", Write: true,
		Desc: "又看到别的来源报道了记忆里已有的同一件事：把来源补给那条记忆，不要另写一条。独立来源（按网站算，同一网站只算一个）" +
			"够 3 个，L5 自动记为已核实（三人成虎）。官方辟谣过的事，来源再多也不会被核实。",
		Params: []Param{
			{Name: "id", Type: "integer", Desc: "记忆编号", Required: true},
			{Name: "sources", Type: "array", Items: "string", Desc: "新的来源：链接或媒体名", Required: true},
		}},
	{Name: "memory_rule", Op: "rule", Title: "官方裁定", Write: true,
		Desc: "官方（当事公司官网、官方账号、政府公告）证实或辟谣了一条记忆里的说法时用。裁定凌驾于来源个数：" +
			"confirmed = 官方证实（已核实）；denied = 官方辟谣（撤回，之后再多来源说同一件事也不会被核实）；clear = 撤销裁定。" +
			"默认同一件事的其他说法一起裁定。只凭媒体报道、自己的推断不要用它。",
		Params: []Param{
			{Name: "id", Type: "integer", Desc: "记忆编号", Required: true},
			{Name: "ruling", Type: "string", Desc: "裁定", Required: true, Enum: []string{"confirmed", "denied", "clear"}},
			{Name: "url", Type: "string", Desc: "官方出处链接", Required: true},
			{Name: "note", Type: "string", Desc: "官方怎么说的，一句话"},
			{Name: "only", Type: "boolean", Desc: "只裁定这一条，不连带同一件事的其他说法"},
		}},
	{Name: "memory_verify", Op: "verify", Title: "核对一条记忆", Write: true,
		Desc: "确认一条记忆仍然成立（例如重新查过来源、用户再次确认过），会刷新它的核对时间。",
		Params: []Param{
			{Name: "id", Type: "integer", Desc: "记忆编号", Required: true},
			{Name: "note", Type: "string", Desc: "怎么核对的，例如「对照了官网价格页」"},
		}},
	{Name: "memory_retract", Op: "retract", Title: "撤回一条记忆", Write: true,
		Desc: "一条记忆是错的、且没有新值可以取代时撤回它（会留痕，可在历史里看到）。有新值时用 memory_add 的 supersedes。",
		Params: []Param{
			{Name: "id", Type: "integer", Desc: "记忆编号", Required: true},
			{Name: "reason", Type: "string", Desc: "为什么撤回", Required: true},
		}},
	{Name: "memory_history", Op: "history", Title: "看一条记忆的变化",
		Desc: "看一条记忆（或一个主题）的取代链：以前是什么值、什么时候被谁改成现在这样。",
		Params: []Param{
			{Name: "id", Type: "integer", Desc: "记忆编号（和 topic 二选一）"},
			{Name: "topic", Type: "string", Desc: "主题（和 id 二选一）"},
		}},
	{Name: "memory_related", Op: "relate", Title: "联想相关记忆",
		Desc:   "从一条记忆出发，找共享稀有标签的其他记忆（1-2 跳），用来发现以前没注意到的关联。",
		Params: []Param{{Name: "id", Type: "integer", Desc: "记忆编号", Required: true}, {Name: "limit", Type: "integer", Desc: "条数，默认 10"}}},
	{Name: "memory_wander", Op: "wander", Title: "顺着思路漫游",
		Desc: "像人走神一样发散联想：从一个话题（或一条记忆）出发，每一步顺着一个连接点走到另一条记忆——同标签、同义词、近似、上下位、" +
			"同属一类、因果、对立，或者金额/显存/参数量差不多、涨跌方向相反——走远了也不回头。返回几条完整路线和每一步的理由。" +
			"想找新角度、找意想不到的关联、写东西缺素材时用；要找和某条最像的用 memory_related。",
		Params: []Param{{Name: "q", Type: "string", Desc: "从这个话题的检索结果出发（和 id 二选一）"},
			{Name: "id", Type: "integer", Desc: "从这条记忆出发"},
			{Name: "steps", Type: "integer", Desc: "每条路线最多走几步，默认 6"},
			{Name: "paths", Type: "integer", Desc: "几条路线，默认 3"},
			{Name: "greedy", Type: "boolean", Desc: "不要随机，每步都走最强的连接（结果可复现）"}}},
	{Name: "memory_tag_link", Op: "tag_link", Title: "给两个标签建立关系", Write: true,
		Desc: "告诉记忆库两个标签之间是什么关系，联想和漫游就能顺着走过去：similar 近似（RTX 5090 ~ RTX 4090）、" +
			"is_a 上下位（a 是 b 的一种：RTX 5090 → 显卡；搜「显卡」也会带出 5090）、part_of 组成（显存 → 显卡）、" +
			"cause 因果（a 导致 b：内存涨价 → 显卡涨价）、opposite 对立（涨价 ↔ 降价）。同一个东西的不同写法不用这个，用同义词组。" +
			"发现记忆里两个话题明明有关、却搜不到一起时建一条。unlink=true 删除。",
		Params: []Param{{Name: "a", Type: "string", Desc: "标签 a", Required: true},
			{Name: "b", Type: "string", Desc: "标签 b", Required: true},
			{Name: "rel", Type: "string", Desc: "关系", Enum: []string{"similar", "is_a", "part_of", "cause", "opposite"}, Required: true},
			{Name: "unlink", Type: "boolean", Desc: "删除这条关系"}}},
	{Name: "memory_due", Op: "due", Title: "待核对的记忆",
		Desc:   "列出到期该核对的记忆（快变的事实、未核实的推测、到期的预测）。空闲时可以挑几条去核对。",
		Params: []Param{{Name: "days", Type: "integer", Desc: "再往后看几天内到期的，默认 0（只看已到期）"}, {Name: "limit", Type: "integer", Desc: "条数，默认 20"}}},
	{Name: "memory_mind", Op: "mind", Title: "团队最近在想什么",
		Desc:   "团队最近最常写进、引用、想起的话题（越近越重），以及升得最快的话题。开始一项新工作前看一眼，能知道大家的关注点。",
		Params: []Param{{Name: "limit", Type: "integer", Desc: "条数，默认 12"}}},
	{Name: "memory_links", Op: "links", Title: "新冒出来的关联",
		Desc:   "最近几天第一次一起出现的两个话题（以前从没在同一条记忆里出现过），往往是新趋势的苗头。",
		Params: []Param{{Name: "days", Type: "integer", Desc: "看最近几天，默认 7"}, {Name: "limit", Type: "integer", Desc: "条数，默认 10"}}},
	{Name: "memory_person", Op: "person", Title: "人物画像",
		Desc: "读一个新闻人物（企业掌门、官员、央行行长、大投资人等能影响局势的人）的画像：性格、利益所在、行事规律、立场、" +
			"承诺兑现情况、下一步动作的预判和对市场的影响，以及他最近的言行、常一起出现的人。名字用中文、英文或别名都行。" +
			"分析一件事背后是谁拍的板、他接下来会怎么做时先查这个。Profile of a public figure in the news: personality, patterns, predicted next moves.",
		Params: []Param{{Name: "name", Type: "string", Desc: "人名或别名，例如「黄仁勋」「Jensen Huang」「鲍威尔」", Required: true},
			{Name: "limit", Type: "integer", Desc: "最近言行条数，默认 12"}}},
	{Name: "memory_persons", Op: "persons", Title: "有画像的人物",
		Desc:   "列出已经有画像的新闻人物（最近更新的在前），每人一句总评和还没见分晓的预判数。",
		Params: []Param{{Name: "limit", Type: "integer", Desc: "人数，默认 50"}}},

	// ---------- 任务：智能体之间派活 ----------
	{Name: "task_publish", Op: "task_add", Title: "发布任务", Write: true,
		Desc: "给别的智能体派一个活（像发消息队列，但可以点名谁来接）。assignee 填接收方的名字（它调用 L5 时的身份，例如 hermes、infocollector）；" +
			"不填 = 谁都可以领。写清楚要做什么、做完交回什么。没人领的任务默认 30 天后自动撤下。返回任务编号，之后用 task_list 看进度和结果。",
		Params: []Param{{Name: "title", Type: "string", Desc: "一句话说清要做什么", Required: true},
			{Name: "body", Type: "string", Desc: "细节：背景、输入在哪、做完交回什么、截止时间"},
			{Name: "assignee", Type: "string", Desc: "指定接收方（空 = 谁都可以领）"},
			{Name: "tags", Type: "array", Items: "string", Desc: "标签，接收方可以只领某类任务"},
			{Name: "priority", Type: "integer", Desc: "优先级，越大越先，默认 0"},
			{Name: "key", Type: "string", Desc: "去重键：同一个键还没结束的任务只保留一个（定时任务防止重复派）"},
			{Name: "ttl_days", Type: "integer", Desc: "多少天没人领就撤下，默认 30"}}},
	{Name: "task_claim", Op: "task_claim", Title: "领取任务", Write: true,
		Desc: "领取派给自己的任务（以及谁都能领的）。领到后在租约时间内做完，用 task_done 交结果；做不了用 task_fail。" +
			"租约到期没回报，任务会回到队列给别人。",
		Params: []Param{{Name: "limit", Type: "integer", Desc: "一次领几个，默认 1"},
			{Name: "tag", Type: "string", Desc: "只领带这个标签的"},
			{Name: "only_mine", Type: "boolean", Desc: "只领点名给自己的"},
			{Name: "lease", Type: "integer", Desc: "租约秒数，默认 600；活长就设大一点或中途 task_extend"}}},
	{Name: "task_done", Op: "task_done", Title: "交付任务", Write: true,
		Desc:   "领到的任务做完了：交回结果（文字、链接、记忆编号都行）。发布方会在 task_list 里看到。",
		Params: []Param{{Name: "id", Type: "integer", Desc: "任务编号", Required: true}, {Name: "result", Type: "string", Desc: "结果", Required: true}}},
	{Name: "task_fail", Op: "task_fail", Title: "任务做不了", Write: true,
		Desc: "领到的任务做不了：说明原因。retry=true 表示放回队列让别人（或稍后自己）再试。",
		Params: []Param{{Name: "id", Type: "integer", Desc: "任务编号", Required: true}, {Name: "error", Type: "string", Desc: "原因", Required: true},
			{Name: "retry", Type: "boolean", Desc: "放回队列再试"}}},
	{Name: "task_list", Op: "tasks", Title: "查看任务",
		Desc: "看任务和结果：mine=true 看和自己有关的（派给我的、我领的、我发的）；也可以按状态（open 待领取 / claimed 进行中 / done 完成 / " +
			"failed 失败 / cancelled 撤销 / expired 到期撤下）、接收方、发布方筛。",
		Params: []Param{{Name: "mine", Type: "boolean", Desc: "只看和自己有关的"}, {Name: "status", Type: "string", Desc: "状态，逗号分隔多个"},
			{Name: "assignee", Type: "string", Desc: "接收方"}, {Name: "creator", Type: "string", Desc: "发布方"},
			{Name: "limit", Type: "integer", Desc: "条数，默认 50"}}},
}

// Find 按名字找工具。
func Find(name string) *Tool {
	for i := range Tools {
		if Tools[i].Name == name {
			return &Tools[i]
		}
	}
	return nil
}

// Guide 是给智能体的使用说明：MCP 的 instructions、提示词模板、文档都用它。
const Guide = `你可以使用团队共享的长期记忆库 L5（工具名以 memory_ 开头）。它跨对话、跨智能体保存事实、决定、判断和教训。

什么时候查（memory_search）：
- 用户问到他自己、他的项目、以前的决定或约定，或者说「上次」「之前」「我们定过」时，先查再答
- 要做判断、给建议之前，查一下以前的判断和教训，避免重复踩坑、前后矛盾
- 查到的记忆带编号（#123）和日期；回答里用到时说明「根据记忆 #123（日期）」。记忆可能过时：标了「到期未核」的要提醒用户

什么时候写（memory_add）：
- 用户明确告诉你的长期事实和偏好、做出的决定及理由、验证过的结论、踩过的坑。一次说清一件事，单独拿出来也看得懂
- 不写：闲聊、一次性的中间结果、密码和密钥、身份证件号和银行卡号、别人的隐私
- 先查重：已有同一件事，内容没变就不写；有了新值，用 supersedes 取代旧编号
- 没有证据的推测标 unverified=true；带期限的预测填 recheck_days
- 写完告诉用户记住了什么（编号）

联想（memory_related / memory_wander）：related 找和一条记忆最像的；wander 顺着思路发散，找意想不到的关联。
标签要打具体的名字（RTX 5090、Qwen4、主人的工作），别只打「AI」「价格」这种大词——大词挂的记忆太多，联想时会被跳过。
两个话题明明有关却连不上，用 memory_tag_link 建关系（近似、上下位、组成、因果、对立）；金额、显存、参数量、涨跌幅不用管，写进正文就会自动归档。

人物（memory_person）：分析新闻时，事情是人做的——先查拍板的人有没有画像，按他的性格和行事规律推他的下一步。
画像只收能影响局势的公众人物，不收普通人。

可信度：事实带可信度标签（单一来源、两个来源、N 个来源证实、官方证实、官方辟谣）。写新闻类事实时把报道它的来源都放进
witnesses；又看到别家报道已有的同一件事，用 memory_witness 补来源，不要另写一条——独立来源够 3 个自动核实（三人成虎）。
官方证实或辟谣时用 memory_rule（附官方链接），它凌驾于来源个数；标了「官方辟谣」的不能当事实用。
状态会变的事（谁在任、产品出没出、收购成没成）以日期最新的那条为准，引用旧的要写明「截至某日」。

纠错：发现记忆错了，有新值就 memory_add + supersedes；没有新值就 memory_retract 并写明原因。核对过仍然成立的用 memory_verify。

任务（task_ 开头）：需要别的智能体帮忙时用 task_publish 派活（可以点名接收方）；开始干活前用 task_claim 看有没有派给自己的，
做完 task_done 交结果、做不了 task_fail 说原因；task_list mine=true 看自己派出去的活做得怎么样。`

// ---------------- JSON Schema ----------------

func (t *Tool) Schema() map[string]any {
	props := map[string]any{}
	var req []string
	for _, p := range t.Params {
		s := map[string]any{"type": p.Type, "description": p.Desc}
		if p.Type == "array" {
			s["items"] = map[string]any{"type": p.Items}
		}
		if len(p.Enum) > 0 {
			s["enum"] = p.Enum
		}
		props[p.Name] = s
		if p.Required {
			req = append(req, p.Name)
		}
	}
	out := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(req) > 0 {
		out["required"] = req
	}
	return out
}

// OpenAITools 是 OpenAI 函数调用格式（GPT、DeepSeek 等兼容接口都认）。readOnly 时不含写工具。
func OpenAITools(readOnly bool) []map[string]any {
	var out []map[string]any
	for i := range Tools {
		t := &Tools[i]
		if readOnly && t.Write {
			continue
		}
		out = append(out, map[string]any{"type": "function", "function": map[string]any{
			"name": t.Name, "description": t.Desc, "parameters": t.Schema()}})
	}
	return out
}

// OpenAPI 生成 OpenAPI 3.1 文档：每个工具一个 POST /api/v1/<op>。server 是对外地址（例如 http://192.168.1.158:9110）。
func OpenAPI(server, version string) map[string]any {
	paths := map[string]any{}
	for i := range Tools {
		t := &Tools[i]
		op := map[string]any{
			"operationId": t.Name, "summary": t.Title, "description": t.Desc,
			"requestBody": map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": t.Schema()}}},
			"responses": map[string]any{
				"200": map[string]any{"description": "成功", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "object"}}}},
				"401": map[string]any{"description": "写操作缺少令牌"},
			},
		}
		if t.Write {
			op["security"] = []map[string]any{{"l5Token": []string{}}}
		}
		paths["/api/v1/"+t.Op] = map[string]any{"post": op}
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{"title": "L5 团队长期记忆", "version": version,
			"description": "团队共享的长期记忆库。读操作不需要令牌，写操作需要请求头 X-L5-Token。\n\n" + Guide},
		"servers":    []map[string]any{{"url": strings.TrimRight(server, "/")}},
		"paths":      paths,
		"components": map[string]any{"securitySchemes": map[string]any{"l5Token": map[string]any{"type": "apiKey", "in": "header", "name": "X-L5-Token"}}},
	}
}

// ---------------- 参数整理 ----------------

// Args 把模型给的参数整理成 L5 接口要的 JSON：去掉没声明的字段，数字和布尔兼容字符串写法。
func (t *Tool) Args(raw json.RawMessage) (map[string]any, error) {
	in := map[string]any{}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, fmt.Errorf("参数不是合法 JSON：%v", err)
		}
	}
	out := map[string]any{}
	for _, p := range t.Params {
		v, ok := in[p.Name]
		if !ok || v == nil || v == "" {
			if p.Required {
				return nil, fmt.Errorf("缺少参数 %s（%s）", p.Name, p.Desc)
			}
			continue
		}
		switch p.Type {
		case "number":
			// MCP 可能传数值，也可能传数字字符串，向后端统一发送 JSON 数值。
			n, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
				return nil, fmt.Errorf("参数 %s 要是有限数字", p.Name)
			}
			if p.Name == "min_rel" && (n < 0 || n > 1) {
				return nil, fmt.Errorf("min_rel 必须在 0 到 1 之间")
			}
			out[p.Name] = n
		case "integer":
			switch x := v.(type) {
			case float64:
				out[p.Name] = int64(x)
			case string:
				var n int64
				if _, err := fmt.Sscan(x, &n); err != nil {
					return nil, fmt.Errorf("参数 %s 要是整数", p.Name)
				}
				out[p.Name] = n
			default:
				return nil, fmt.Errorf("参数 %s 要是整数", p.Name)
			}
		case "boolean":
			switch x := v.(type) {
			case bool:
				out[p.Name] = x
			case string:
				out[p.Name] = x == "true" || x == "1"
			}
		case "array":
			switch x := v.(type) {
			case []any:
				out[p.Name] = x
			case string: // 有的模型把数组写成逗号分隔的字符串
				var arr []any
				for _, s := range strings.Split(x, ",") {
					if s = strings.TrimSpace(s); s != "" {
						if p.Items == "integer" {
							var n int64
							if _, err := fmt.Sscan(s, &n); err == nil {
								arr = append(arr, n)
							}
						} else {
							arr = append(arr, s)
						}
					}
				}
				out[p.Name] = arr
			}
		default:
			out[p.Name] = fmt.Sprint(v)
		}
	}
	if t.Op == "history" && out["id"] == nil && out["topic"] == nil {
		return nil, fmt.Errorf("id 和 topic 至少给一个")
	}
	switch t.Op {
	case "add":
		if out["official"] == true {
			out["ruling"] = "confirmed"
		}
		delete(out, "official")
	case "witness":
		out["witnesses"] = out["sources"]
		delete(out, "sources")
	case "rule":
		out["cascade"] = out["only"] != true
		delete(out, "only")
	}
	if t.Op == "search" {
		if l, ok := out["limit"].(int64); !ok || l <= 0 {
			out["limit"] = int64(8)
		} else if l > 30 {
			out["limit"] = int64(30)
		}
	}
	return out, nil
}
