// l5：第五层记忆。一个程序两种用法：
//
//	l5 serve ...      起服务（Unix socket + HTTP + 网页）
//	l5 <命令> ...     命令行客户端（装成 memo 也行：memo search 订阅）
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"l5mem/internal/agent"
	"l5mem/internal/client"
	"l5mem/internal/server"
	"l5mem/internal/store"
)

var version = "dev"

const usage = `L5 记忆库 %s

起服务：
  l5 serve [--db 路径] [--data 目录] [--socket 路径] [--http 127.0.0.1:19110] [--watch-at 10:17]

写：
  l5 add <主题> <正文> [-k 类型] [-t 标签1,标签2] [-s 出处] [--vol stable|slow|volatile] [--unverified] [--supersedes 旧id,..] [--meta JSON] [--recheck-days N] [--cites 旧id,..]
       --cites：这条是拿哪几条旧记忆推出来的（被引用的记忆算「被想起」，影响 l5 mind）
       类型：原则 principle / 决策 decision / 判断 judgment / 教训 lesson / 事实 fact（默认）/ 备忘 memo
  l5 supersede <旧id> <新id>          新值取代旧值（旧值不删，--history 能回看）
  l5 retract <id> [--reason 原因]      撤回一条错的（没有新值时用）
  l5 verify <id> [--note 怎么核的]     核对过，重新计时
  l5 vol <id> stable|slow|volatile    手动改生命周期

三人成虎（来源个数）和官方裁定：
  l5 add … --witness 链接1,链接2 [--official]   写入时带上说过这件事的来源；--official：这就是官方说法（官方证实）
  l5 witness <id> <来源链接或名字>…   又有来源说了这件事。独立来源（按网站，X/微博/抖音按账号）够 L5_TIGER_N 个（默认 3）自动核实
  l5 witnesses <id>                  看有哪些来源、官方怎么裁定的
  l5 rule <id> confirmed|denied|clear [--note 说明] [--url 官方出处] [--only]
       官方证实 / 官方辟谣，凌驾于来源个数之上；辟谣的撤回，之后再多来源说同一件事也不会被核实。
       默认同一件事的其他说法一起裁定，--only 只裁这一条

查：
  l5 search <词…> [-n 8] [-k 类型] [--tag 标签] [--topic 主题前缀] [--since 7d|2026-11-01] [--until 日期] [--history] [--explain] [--no-fold]
  l5 get <id>      l5 history <id|主题>      l5 relate <id> [-n 8]
  l5 due [--days 0]       到期该核对的      l5 tags [-n 50]      l5 stats
  l5 mind [-n 12]         心头在想什么：最近最常被写、被引用、被想起的标签（越近越重，大词单列）
  l5 person <名字>        人物画像：性格、行事规律、下一步预判，加上他的承诺、最近言行、常一起出现的人（别名也认）
  l5 persons [-n 50]      有画像的人物
  l5 links [--days 7] [--min 2] [--prior 0] [-n 10]   新冒出来的连接：最近一起出现、以前没一起出现过的两个标签
  l5 wander <#id|话题> [--steps 6] [--paths 3] [--greedy] [--seed N]   漫游：顺着思路发散联想，打印几条路线和每一步的理由

标签关系（联想、漫游顺着走；搜上位词会带出下位词）：
  l5 link "RTX 5090" 显卡 is_a        关系：similar 近似 / is_a 是一种 / part_of 是一部分 / cause 导致 / opposite 对立
  l5 link ls [标签]                   l5 link rm "RTX 5090" 显卡 [is_a]

同义词（检索时一起查）：
  l5 alias add 英伟达 NVIDIA NVDA      l5 alias ls      l5 alias rm NVDA      l5 alias load deploy/aliases.txt

给智能体用（Claude、GPT、DeepSeek 等，详见 docs/AGENTS.md）：
  l5 mcp                  以 MCP（stdio）方式运行，供 Claude Desktop / Claude Code / Cursor / Codex 等启动
  l5 tools [--openapi 地址]  打印 OpenAI 函数调用格式的工具定义（加 --openapi 打印 OpenAPI 3.1 文档）

体检（全库翻页扫、就地补标签；详见 docs/AGENTS.md「体检」）：
  l5 quality                          全库有哪些毛病、各多少条、谁写得薄
  l5 scan [--issue any|无标签|标签少|无主题|正文太短|无出处|到期未核] [--max-tags 1] [--writer 写入者] [--tag 标签]
          [-k 类型] [--topic 主题前缀] [--since 30d] [--history] [-n 200] [--after 游标] [--all] [--jsonl] [--full]
          按编号从小到大翻页；--all 一直翻到底；--jsonl 每条一行 JSON（自己再筛）
  l5 retag <id> [--add 标签1,标签2] [--remove 标签]     就地改标签（不产生新版本，改动留痕）
  l5 retag --file 改动.jsonl          批量：每行 {"id":1,"add":["a"],"remove":["b"]}

维护：
  l5 consolidate | doctor | repair | reclassify | watch
  l5 metrics [--since-last] [--hours 24]
  l5 export > 备份.jsonl      l5 import 备份.jsonl      l5 import-sqlite 旧库.db（只能在服务器本机）

通用：--json 输出原始 JSON。连接：默认本机 socket %s；远程用 L5_URL=http://192.168.1.158:9110 和 L5_TOKEN
      （经 158 的 Nginx 还要 L5_E5_KEY=E5 的 API Key）；L5_CALLER=机器人名 用来在使用日报里区分是谁在用。
`

func main() {
	log.SetFlags(log.LstdFlags)
	args := os.Args[1:]
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Printf(usage, version, client.DefaultSocket)
		return
	}
	if args[0] == "version" || args[0] == "--version" {
		fmt.Println(version)
		return
	}
	if args[0] == "serve" {
		serve(args[1:])
		return
	}
	if args[0] == "mcp" {
		c := client.New()
		if os.Getenv("L5_CALLER") == "" {
			c.Caller = "mcp"
		}
		m := &agent.MCP{B: stdioBackend{c}, Version: version, CanWrite: c.CanWrite()}
		if err := m.ServeStdio(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "错误："+err.Error())
			os.Exit(1)
		}
		return
	}
	if args[0] == "tools" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if len(args) > 2 && args[1] == "--openapi" {
			enc.Encode(agent.OpenAPI(args[2], version))
		} else {
			enc.Encode(agent.OpenAITools(false))
		}
		return
	}
	if err := runClient(args); err != nil {
		fmt.Fprintln(os.Stderr, "错误："+err.Error())
		os.Exit(1)
	}
}

// stdioBackend：`l5 mcp` 用本机 socket 或 L5_URL 调服务端。
type stdioBackend struct{ c *client.Client }

func (b stdioBackend) Call(op string, args map[string]any) (json.RawMessage, error) {
	var raw json.RawMessage
	err := b.c.Call(op, nil, args, &raw)
	var ae *client.APIError
	if errors.As(err, &ae) && ae.Code == 401 {
		if strings.Contains(ae.Msg, "E5") {
			return nil, fmt.Errorf("158 网关拒绝访问：请配置 L5_E5_KEY（E5 的 API Key）")
		}
		return nil, agent.ErrUnauthorized
	}
	return raw, err
}

// ---------------- 参数解析：位置参数 + 任意位置的 --flag 值 ----------------

type argv struct {
	pos   []string
	flags map[string]string
}

var boolFlags = map[string]bool{"json": true, "history": true, "explain": true, "unverified": true, "since-last": true, "no-fold": true, "greedy": true}
var short = map[string]string{"k": "kind", "t": "tags", "s": "source", "n": "limit"}

func parse(args []string) argv {
	a := argv{flags: map[string]string{}}
	for i := 0; i < len(args); i++ {
		x := args[i]
		if strings.HasPrefix(x, "-") && len(x) > 1 && !isNumber(x) {
			k := strings.TrimLeft(x, "-")
			v := ""
			if eq := strings.Index(k, "="); eq >= 0 {
				k, v = k[:eq], k[eq+1:]
			} else if !boolFlags[k] && i+1 < len(args) {
				v = args[i+1]
				i++
			} else {
				v = "1"
			}
			if l, ok := short[k]; ok {
				k = l
			}
			a.flags[k] = v
			continue
		}
		a.pos = append(a.pos, x)
	}
	return a
}

func isNumber(s string) bool { _, err := strconv.ParseFloat(s, 64); return err == nil }

func (a argv) get(k, d string) string {
	if v, ok := a.flags[k]; ok {
		return v
	}
	return d
}

func (a argv) has(k string) bool { _, ok := a.flags[k]; return ok }

func (a argv) id(i int) (int64, error) {
	if len(a.pos) <= i {
		return 0, fmt.Errorf("缺少 id")
	}
	return strconv.ParseInt(strings.TrimPrefix(a.pos[i], "#"), 10, 64)
}

func ids(s string) []int64 {
	var out []int64
	for _, x := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '，' }) {
		if v, err := strconv.ParseInt(strings.TrimPrefix(x, "#"), 10, 64); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// ---------------- 服务 ----------------

func serve(args []string) {
	a := parse(args)
	dataDir := a.get("data", envOr("L5_DATA", "/srv/e5-data/l5mem"))
	dbPath := a.get("db", envOr("L5_DB", filepath.Join(dataDir, "l5.db")))
	os.MkdirAll(filepath.Dir(dbPath), 0o750)
	st, err := store.Open(dbPath, filepath.Join(dataDir, "logs"))
	if err != nil {
		log.Fatalf("打开记忆库失败：%v", err)
	}
	defer st.Close()
	cfg := server.Config{
		Socket: a.get("socket", envOr("L5_SOCKET", client.DefaultSocket)), HTTP: a.get("http", envOr("L5_HTTP", "127.0.0.1:19110")),
		Token: envOr("L5_TOKEN", ""), DataDir: dataDir, WatchAt: a.get("watch-at", envOr("L5_WATCH_AT", "10:17")),
		Notify: envOr("L5_NOTIFY_URL", ""), Version: version, Keep: envInt("L5_BACKUP_KEEP", 14),
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stats, _ := st.Stats()
	log.Printf("L5 %s 启动：%s（%d 条，其中有效 %d）", version, dbPath, stats.Entries, stats.Active)
	if err := server.New(st, cfg).Run(ctx); err != nil {
		log.Fatal(err)
	}
	log.Printf("已停止")
}

func envInt(k string, d int) int {
	if v, err := strconv.Atoi(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// ---------------- 客户端命令 ----------------

func runClient(args []string) error {
	c := client.New()
	cmd := args[0]
	a := parse(args[1:])
	asJSON := a.has("json")
	q := url.Values{}
	var out any = &json.RawMessage{}
	var body any
	op := cmd
	switch cmd {
	case "add":
		if len(a.pos) < 2 {
			return fmt.Errorf("用法：l5 add <主题> <正文> [-k 类型] [-t 标签]")
		}
		in := store.AddInput{Topic: a.pos[0], Body: strings.Join(a.pos[1:], " "), Kind: a.get("kind", "fact"),
			Tags: []string{a.get("tags", "")}, Source: a.get("source", ""), Volatility: a.get("vol", a.get("volatility", "")),
			Unverified: a.has("unverified"), Supersedes: ids(a.get("supersedes", "")), Caller: c.Caller}
		if m := a.get("meta", ""); m != "" {
			in.Meta = json.RawMessage(m)
		}
		if d, err := strconv.Atoi(a.get("recheck-days", "0")); err == nil {
			in.RecheckDays = d
		}
		in.Cites = ids(a.get("cites", ""))
		for _, w := range strings.Split(a.get("witness", ""), ",") {
			if w = strings.TrimSpace(w); w != "" {
				in.Witnesses = append(in.Witnesses, store.WitnessIn{Source: w})
			}
		}
		if a.has("official") {
			in.Ruling = store.RulingConfirmed
		}
		body = in
	case "search", "s":
		op = "search"
		q.Set("q", strings.Join(a.pos, " "))
		q.Set("limit", a.get("limit", "8"))
		for _, k := range []string{"kind", "tag"} {
			if v := a.get(k, ""); v != "" {
				q.Set(k, v)
			}
		}
		if v := a.get("topic", ""); v != "" {
			q.Set("topic_prefix", v)
		}
		if a.has("history") {
			q.Set("history", "1")
		}
		if a.has("explain") {
			q.Set("explain", "1")
		}
		if a.has("no-fold") {
			q.Set("no_fold", "1")
		}
		for _, k := range []string{"since", "until"} {
			if v := a.get(k, ""); v != "" {
				q.Set(k, v)
			}
		}
	case "alias", "aliases":
		op = "aliases"
		sub := ""
		if len(a.pos) > 0 {
			sub = a.pos[0]
		}
		switch sub {
		case "", "ls", "list":
		case "add":
			if len(a.pos) < 3 {
				return fmt.Errorf("用法：l5 alias add 写法1 写法2 [写法3…]")
			}
			body = map[string]any{"names": a.pos[1:]}
		case "load":
			if len(a.pos) < 2 {
				return fmt.Errorf("用法：l5 alias load 文件（每行一组，写法之间用空格或 / 分开，# 开头是注释）")
			}
			b, err := os.ReadFile(a.pos[1])
			if err != nil {
				return err
			}
			n := 0
			for _, ln := range strings.Split(string(b), "\n") {
				ln = strings.TrimSpace(ln)
				if ln == "" || strings.HasPrefix(ln, "#") {
					continue
				}
				names := strings.FieldsFunc(ln, func(r rune) bool { return r == '/' || r == '|' || r == '｜' || r == '\t' })
				if len(names) < 2 {
					names = strings.Fields(ln)
				}
				for i := range names {
					names[i] = strings.TrimSpace(names[i])
				}
				if err := c.Call("aliases", nil, map[string]any{"names": names}, nil); err != nil {
					fmt.Fprintf(os.Stderr, "跳过「%s」：%v\n", ln, err)
					continue
				}
				n++
			}
			fmt.Printf("载入 %d 组同义词\n", n)
			return nil
		case "rm", "remove", "del":
			if len(a.pos) < 2 {
				return fmt.Errorf("用法：l5 alias rm 写法")
			}
			body = map[string]any{"name": a.pos[1]}
		default:
			return fmt.Errorf("用法：l5 alias add|ls|rm")
		}
	case "get":
		id, err := a.id(0)
		if err != nil {
			return err
		}
		q.Set("id", fmt.Sprint(id))
	case "history":
		if len(a.pos) == 0 {
			return fmt.Errorf("用法：l5 history <id|主题>")
		}
		if id, err := strconv.ParseInt(strings.TrimPrefix(a.pos[0], "#"), 10, 64); err == nil {
			q.Set("id", fmt.Sprint(id))
		} else {
			q.Set("topic", strings.Join(a.pos, " "))
		}
	case "relate":
		id, err := a.id(0)
		if err != nil {
			return err
		}
		q.Set("id", fmt.Sprint(id))
		q.Set("limit", a.get("limit", "8"))
	case "supersede":
		o, err1 := a.id(0)
		n, err2 := a.id(1)
		if err1 != nil || err2 != nil {
			return fmt.Errorf("用法：l5 supersede <旧id> <新id>")
		}
		body = map[string]any{"old": o, "new": n}
	case "retract":
		id, err := a.id(0)
		if err != nil {
			return err
		}
		body = map[string]any{"id": id, "reason": a.get("reason", "")}
	case "verify":
		id, err := a.id(0)
		if err != nil {
			return err
		}
		body = map[string]any{"id": id, "note": a.get("note", ""), "by": a.get("by", "")}
	case "witness":
		id, err := a.id(0)
		if err != nil || len(a.pos) < 2 {
			return fmt.Errorf("用法：l5 witness <id> <来源链接或名字>…")
		}
		ws := []store.WitnessIn{}
		for _, x := range a.pos[1:] {
			ws = append(ws, store.WitnessIn{Source: x})
		}
		body = map[string]any{"id": id, "witnesses": ws}
	case "witnesses":
		id, err := a.id(0)
		if err != nil {
			return err
		}
		q.Set("id", strconv.FormatInt(id, 10))
	case "rule":
		id, err := a.id(0)
		if err != nil || len(a.pos) < 2 {
			return fmt.Errorf("用法：l5 rule <id> confirmed|denied|clear [--note 说明] [--url 官方出处] [--only]")
		}
		cascade := !a.has("only")
		body = map[string]any{"id": id, "ruling": a.pos[1], "note": a.get("note", ""), "url": a.get("url", ""),
			"cascade": cascade}
	case "vol", "volatility":
		op = "volatility"
		id, err := a.id(0)
		if err != nil || len(a.pos) < 2 {
			return fmt.Errorf("用法：l5 vol <id> stable|slow|volatile")
		}
		body = map[string]any{"id": id, "volatility": a.pos[1]}
	case "due":
		q.Set("days", a.get("days", "0"))
		q.Set("limit", a.get("limit", "100"))
	case "tags":
		q.Set("limit", a.get("limit", "50"))
	case "mind":
		q.Set("limit", a.get("limit", "12"))
	case "wander":
		if len(a.pos) == 0 {
			return fmt.Errorf("用法：l5 wander <id|话题> [--steps 6] [--paths 3] [--greedy] [--seed N]")
		}
		// 「#123」或 --id 才当编号：5090、4090 这种型号是话题，不是编号
		if id, err := strconv.ParseInt(strings.TrimPrefix(a.pos[0], "#"), 10, 64); err == nil && len(a.pos) == 1 && strings.HasPrefix(a.pos[0], "#") {
			q.Set("id", fmt.Sprint(id))
		} else if v := a.get("id", ""); v != "" {
			q.Set("id", v)
		} else {
			q.Set("q", strings.Join(a.pos, " "))
		}
		q.Set("steps", a.get("steps", "6"))
		q.Set("paths", a.get("paths", "3"))
		if a.has("greedy") {
			q.Set("greedy", "1")
		}
		if v := a.get("seed", ""); v != "" {
			q.Set("seed", v)
		}
	case "link":
		switch {
		case len(a.pos) == 0 || a.pos[0] == "ls":
			op = "tag_links"
			if len(a.pos) > 1 {
				q.Set("tag", a.pos[1])
			}
			q.Set("limit", a.get("limit", "200"))
		case a.pos[0] == "rm" && len(a.pos) >= 3:
			op = "tag_link"
			rel := ""
			if len(a.pos) > 3 {
				rel = a.pos[3]
			}
			body = map[string]any{"a": a.pos[1], "b": a.pos[2], "rel": rel, "unlink": true}
		case len(a.pos) == 3:
			op = "tag_link"
			body = map[string]any{"a": a.pos[0], "b": a.pos[1], "rel": a.pos[2]}
		default:
			return fmt.Errorf("用法：l5 link <a> <b> <similar|is_a|part_of|cause|opposite>；l5 link ls [标签]；l5 link rm <a> <b> [关系]")
		}
	case "person":
		if len(a.pos) == 0 {
			return fmt.Errorf("用法：l5 person <名字或别名>")
		}
		q.Set("name", strings.Join(a.pos, " "))
		q.Set("limit", a.get("limit", "12"))
	case "persons":
		q.Set("limit", a.get("limit", "50"))
	case "links":
		q.Set("days", a.get("days", "7"))
		q.Set("min", a.get("min", "2"))
		q.Set("prior", a.get("prior", "0"))
		q.Set("limit", a.get("limit", "10"))
	case "stats", "doctor":
	case "consolidate", "repair", "reclassify", "watch":
		body = map[string]any{}
	case "metrics":
		if a.has("since-last") {
			q.Set("since_last", "1")
		}
		q.Set("since_hours", a.get("hours", "24"))
	case "scan":
		return scanCmd(c, a)
	case "retag":
		return retagCmd(c, a)
	case "quality":
	case "export":
		return c.Call("export", nil, nil, os.Stdout)
	case "import":
		if len(a.pos) == 0 {
			return fmt.Errorf("用法：l5 import 文件.jsonl")
		}
		f, err := os.Open(a.pos[0])
		if err != nil {
			return err
		}
		defer f.Close()
		body = f
	case "import-sqlite":
		if len(a.pos) == 0 {
			return fmt.Errorf("用法：l5 import-sqlite 旧库.db")
		}
		p, _ := filepath.Abs(a.pos[0])
		body = map[string]any{"path": p}
	default:
		return fmt.Errorf("不认识的命令 %q，l5 help 看用法", cmd)
	}
	t0 := time.Now()
	if err := c.Call(op, q, body, out); err != nil {
		return err
	}
	raw := *out.(*json.RawMessage)
	if asJSON {
		os.Stdout.Write(raw)
		fmt.Println()
		return nil
	}
	return pretty(op, raw, time.Since(t0))
}

// ---------------- 人读输出 ----------------

var kindLabel = store.KindLabel
var volLabel = map[string]string{"stable": "长期", "slow": "缓变", "volatile": "快变"}

func line(e *store.Entry) string {
	flags := []string{volLabel[e.Volatility]}
	if !e.Active {
		if e.SupersededBy != nil {
			flags = append(flags, fmt.Sprintf("已被 #%d 取代", *e.SupersededBy))
		} else {
			flags = append(flags, "已撤回")
		}
	}
	if e.Stale {
		flags = append(flags, fmt.Sprintf("该核对了（逾期 %d 天）", e.Overdue))
	}
	if !e.Verified {
		flags = append(flags, "未核实")
	}
	if c := e.Credibility; c != nil && c.Level != "none" {
		flags = append(flags, c.Label)
	}
	tags := ""
	if len(e.Tags) > 0 {
		tags = "  #" + strings.Join(e.Tags, " #")
	}
	src := ""
	if e.Source != "" {
		src = "\n      出处：" + e.Source
	}
	return fmt.Sprintf("#%d [%s] %s（%s，%s）%s\n      %s%s", e.ID, kindLabel[e.Kind], e.Topic, strings.Join(flags, "，"),
		e.CreatedAt[:10], tags, strings.ReplaceAll(e.Body, "\n", "\n      "), src)
}

func pretty(op string, raw json.RawMessage, d time.Duration) error {
	switch op {
	case "quality":
		var r store.QualityReport
		json.Unmarshal(raw, &r)
		fmt.Printf("有效记忆 %d 条，没毛病的 %d 条（%.0f%%），用时 %.0f ms\n", r.Total, r.Clean, pct(r.Clean, r.Total), r.Ms)
		for _, k := range store.AllIssues {
			if n := r.Issues[k]; n > 0 {
				fmt.Printf("  %-6s %6d 条   查看：l5 scan --issue %s\n", k, n, k)
			}
		}
		if len(r.ByCaller) > 0 {
			fmt.Println("按写入者（标签薄 = 无标签 + 标签少）：")
			for i, c := range r.ByCaller {
				if i >= 10 {
					break
				}
				fmt.Printf("  %-20s 共 %6d 条，标签薄 %6d（%.0f%%），正文太短 %d\n", c.Caller, c.Total, c.ThinTags, pct(c.ThinTags, c.Total), c.Short)
			}
		}
	case "add":
		var r store.AddResult
		json.Unmarshal(raw, &r)
		if r.Existed {
			fmt.Printf("已存在 #%d（内容相同，没有重复写入）", r.ID)
		} else {
			fmt.Printf("已写入 #%d（%s）", r.ID, volLabel[r.Volatility])
		}
		if len(r.Superseded) > 0 {
			fmt.Printf("，取代了 %v", r.Superseded)
		}
		fmt.Println()
	case "aliases":
		var r struct {
			Groups  []store.AliasGroup `json:"groups"`
			Canon   string             `json:"canon"`
			Names   []string           `json:"names"`
			Removed string             `json:"removed"`
		}
		json.Unmarshal(raw, &r)
		switch {
		case r.Removed != "":
			fmt.Printf("已移出：%s\n", r.Removed)
		case r.Canon != "":
			fmt.Printf("同义词组「%s」：%s\n", r.Canon, strings.Join(r.Names, " / "))
		case len(r.Groups) == 0:
			fmt.Println("还没有同义词组。l5 alias add 英伟达 NVIDIA Nvidia")
		default:
			for _, g := range r.Groups {
				fmt.Printf("%s：%s\n", g.Canon, strings.Join(g.Names, " / "))
			}
		}
	case "search":
		var r store.SearchResult
		json.Unmarshal(raw, &r)
		if len(r.Hits) == 0 {
			fmt.Println("没有找到。")
		}
		if len(r.Expanded) > 0 {
			fmt.Printf("（同义写法一起查了：%s）\n", strings.Join(r.Expanded, "、"))
		}
		for _, h := range r.Hits {
			fmt.Printf("%s\n      得分 %.3f", line(h.Entry), h.Score)
			if h.Explain != nil {
				var rs []string
				for k, v := range h.Explain.Routes {
					rs = append(rs, fmt.Sprintf("%s#%d", k, v))
				}
				sort.Strings(rs)
				fmt.Printf("  = 相关 %.3f · 邻近 %.3f · 新鲜 %.3f · 重要 %.3f · 标签 +%.2f  [%s]", h.Explain.Lex, h.Explain.Prox,
					h.Explain.Rec, h.Explain.Imp, h.Explain.TagBoost, strings.Join(rs, " "))
			}
			fmt.Println()
		}
		extra := ""
		if r.Cached {
			extra = "，缓存"
		}
		if len(r.HubTags) > 0 {
			extra += "，放弃了太泛的标签：" + strings.Join(r.HubTags, "、")
		}
		fmt.Printf("— %d 条，服务端 %.2f ms%s\n", len(r.Hits), r.Ms, extra)
	case "witness":
		var r struct {
			Entry   *store.Entry `json:"entry"`
			Settled string       `json:"settled"`
		}
		json.Unmarshal(raw, &r)
		if r.Entry != nil {
			fmt.Println(line(r.Entry))
		}
		if r.Settled == "corroborated" {
			fmt.Println("      独立来源够数了，已自动核实（三人成虎）")
		}
	case "witnesses":
		var r struct {
			Witnesses []store.Witness `json:"witnesses"`
			Ruling    *store.Ruling   `json:"ruling"`
		}
		json.Unmarshal(raw, &r)
		if r.Ruling != nil {
			lab := map[string]string{"confirmed": "官方证实", "denied": "官方辟谣"}[r.Ruling.Ruling]
			fmt.Printf("裁定：%s（%s %s）%s %s\n", lab, r.Ruling.At, r.Ruling.By, r.Ruling.Note, r.Ruling.URL)
		}
		fmt.Printf("%d 个独立来源：\n", len(r.Witnesses))
		for _, w := range r.Witnesses {
			off := ""
			if w.Official {
				off = "（官方）"
			}
			fmt.Printf("  %s%s  %s  %s %s\n", w.Src, off, w.URL, w.At, w.Caller)
		}
	case "rule":
		var r struct {
			IDs []int64 `json:"ids"`
		}
		json.Unmarshal(raw, &r)
		fmt.Printf("已裁定 %d 条：%v\n", len(r.IDs), r.IDs)
	case "get", "verify", "volatility":
		var e store.Entry
		json.Unmarshal(raw, &e)
		fmt.Println(line(&e))
		if e.LastVerifiedAt != "" {
			fmt.Printf("      上次核对：%s %s %s\n", e.LastVerifiedAt, e.LastVerifiedBy, e.LastVerifiedNote)
		}
	case "history", "due":
		var r struct {
			Entries []*store.Entry `json:"entries"`
		}
		json.Unmarshal(raw, &r)
		if len(r.Entries) == 0 {
			fmt.Println(map[string]string{"history": "没有记录。", "due": "没有到期要核对的。"}[op])
		}
		for _, e := range r.Entries {
			fmt.Println(line(e))
		}
	case "relate":
		var r struct {
			Entries []struct {
				*store.Entry
				Score  float64  `json:"score"`
				Shared []string `json:"shared"`
				Hop    int      `json:"hop"`
				Via    int64    `json:"via"`
			} `json:"entries"`
			Hubs []string `json:"hub_tags"`
		}
		json.Unmarshal(raw, &r)
		if len(r.Entries) == 0 {
			fmt.Println("没有相关记忆（没有共享的稀有标签）。")
		}
		for _, e := range r.Entries {
			how := "直接"
			if e.Hop == 2 {
				how = fmt.Sprintf("经由 #%d", e.Via)
			}
			fmt.Printf("%s\n      关联 %.2f（%s，共享：%s）\n", line(e.Entry), e.Score, how, strings.Join(e.Shared, "、"))
		}
	case "tags":
		var r struct {
			Tags []store.TagCount `json:"tags"`
		}
		json.Unmarshal(raw, &r)
		for _, t := range r.Tags {
			fmt.Printf("%6d  %s\n", t.Count, t.Tag)
		}
	case "person", "persons", "wander", "tag_link":
		fmt.Println(agent.Format(op, raw))
	case "tag_links":
		var r struct {
			Links []store.TagLink `json:"links"`
		}
		json.Unmarshal(raw, &r)
		if len(r.Links) == 0 {
			fmt.Println("还没有标签关系。")
		}
		for _, l := range r.Links {
			fmt.Printf("%s   (%s)   %s %s\n", l.Phrase, l.Rel, l.Created, l.Caller)
		}
	case "mind":
		var r store.MindResult
		json.Unmarshal(raw, &r)
		if len(r.Tags) == 0 {
			fmt.Println("还没有足够的使用记录。")
		}
		arrow := map[string]string{"new": "新", "up": "↑", "flat": "·", "down": "↓"}
		for _, t := range r.Tags {
			ex := ""
			if t.Explore {
				ex = "  （探索：升得快）"
			}
			fmt.Printf("%6.2f %s  %s  近7天 %.0f / 之前4周 %.0f，%d 条%s\n", t.Activation, arrow[t.Trend], t.Tag, t.Uses7, t.UsesPrev, t.Docs, ex)
			for _, b := range t.Recent {
				fmt.Printf("         #%d %s\n", b.ID, b.Topic)
			}
		}
		if len(r.Background) > 0 {
			var bg []string
			for _, t := range r.Background {
				bg = append(bg, t.Tag)
			}
			fmt.Printf("背景（太泛，不排）：%s\n", strings.Join(bg, "、"))
		}
	case "links":
		var r store.LinksResult
		json.Unmarshal(raw, &r)
		if len(r.Links) == 0 {
			fmt.Printf("最近 %d 天没有新冒出来的连接。\n", r.Days)
		}
		for _, l := range r.Links {
			fmt.Printf("%s ⟷ %s   一起出现 %d 次（以前 %d 次），PMI %.2f\n", l.A, l.B, l.Count, l.Prior, l.PMI)
			for _, b := range l.Entries {
				fmt.Printf("         #%d %s\n", b.ID, b.Topic)
			}
		}
	default:
		var v any
		json.Unmarshal(raw, &v)
		b, _ := json.MarshalIndent(v, "", "  ")
		fmt.Println(string(b))
	}
	return nil
}

// ---------------- 体检 ----------------

func scanCmd(c *client.Client, a argv) error {
	q := url.Values{}
	for flag, key := range map[string]string{"issue": "issue", "max-tags": "max_tags", "writer": "writer", "tag": "tag", "kind": "kind",
		"topic": "topic_prefix", "since": "since", "until": "until", "limit": "limit"} {
		if v := a.get(flag, ""); v != "" {
			q.Set(key, v)
		}
	}
	if a.has("history") {
		q.Set("history", "1")
	}
	jsonl := a.has("jsonl") || a.has("json")
	if a.has("full") || jsonl {
		q.Set("full", "1")
	}
	after := a.get("after", "0")
	total, scanned := 0, 0
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	for {
		q.Set("after", after)
		var r struct {
			Items []struct {
				store.Entry
				Issues   []string `json:"issues"`
				RealTags int      `json:"real_tags"`
			} `json:"items"`
			Next    int64 `json:"next"`
			Scanned int   `json:"scanned"`
		}
		if err := c.Call("scan", q, nil, &r); err != nil {
			return err
		}
		scanned += r.Scanned
		for i := range r.Items {
			it := &r.Items[i]
			total++
			if jsonl {
				enc.Encode(it)
				continue
			}
			iss := ""
			if len(it.Issues) > 0 {
				iss = "  【" + strings.Join(it.Issues, "、") + "】"
			}
			fmt.Println(line(&it.Entry) + iss)
		}
		if r.Next == 0 {
			if !jsonl {
				fmt.Fprintf(os.Stderr, "共 %d 条（翻过 %d 条），已到底。\n", total, scanned)
			}
			return nil
		}
		after = fmt.Sprint(r.Next)
		if !a.has("all") {
			fmt.Fprintf(os.Stderr, "本页 %d 条（翻过 %d 条）。下一页：--after %s（或加 --all 一直翻到底）\n", len(r.Items), r.Scanned, after)
			return nil
		}
	}
}

func retagCmd(c *client.Client, a argv) error {
	var edits []map[string]any
	if f := a.get("file", ""); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		for i, ln := range strings.Split(string(b), "\n") {
			if ln = strings.TrimSpace(ln); ln == "" {
				continue
			}
			var e map[string]any
			if err := json.Unmarshal([]byte(ln), &e); err != nil {
				return fmt.Errorf("第 %d 行不是合法 JSON：%v", i+1, err)
			}
			edits = append(edits, e)
		}
	} else {
		id, err := a.id(0)
		if err != nil {
			return fmt.Errorf("用法：l5 retag <id> --add 标签1,标签2 [--remove 标签]；批量：l5 retag --file 改动.jsonl")
		}
		split := func(s string) []string {
			return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '，' })
		}
		edits = append(edits, map[string]any{"id": id, "add": split(a.get("add", "")), "remove": split(a.get("remove", ""))})
	}
	changed, failed := 0, 0
	for i := 0; i < len(edits); i += 500 {
		j := min(i+500, len(edits))
		var r struct {
			Results []store.RetagResult `json:"results"`
		}
		if err := c.Call("retag", nil, map[string]any{"edits": edits[i:j]}, &r); err != nil {
			return err
		}
		for _, x := range r.Results {
			switch {
			case x.Error != "":
				failed++
				fmt.Fprintf(os.Stderr, "#%d 没改成：%s\n", x.ID, x.Error)
			case x.Changed:
				changed++
				if len(edits) <= 20 {
					fmt.Printf("#%d → #%s\n", x.ID, strings.Join(x.Tags, " #"))
				}
			}
		}
	}
	fmt.Printf("改了 %d 条，没变化 %d 条，失败 %d 条\n", changed, len(edits)-changed-failed, failed)
	return nil
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return float64(a) * 100 / float64(b)
}
