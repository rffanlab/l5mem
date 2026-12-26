package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// 工具结果写成紧凑的文字给模型看：比原样的 JSON 省一半以上的 token，而且模型更容易引用编号。

type entry struct {
	ID               int64    `json:"id"`
	Kind             string   `json:"kind"`
	Topic            string   `json:"topic"`
	Body             string   `json:"body"`
	Tags             []string `json:"tags"`
	Source           string   `json:"source"`
	CreatedAt        string   `json:"created_at"`
	Caller           string   `json:"caller"`
	ValidTo          *int64   `json:"valid_to"`
	SupersededBy     *int64   `json:"superseded_by"`
	Volatility       string   `json:"volatility"`
	Verified         bool     `json:"verified"`
	RecheckEpoch     *int64   `json:"recheck_epoch"`
	LastVerifiedAt   string   `json:"last_verified_at"`
	LastVerifiedBy   string   `json:"last_verified_by"`
	LastVerifiedNote string   `json:"last_verified_note"`
	Stale            bool     `json:"stale"`
	Overdue          int      `json:"overdue_days"`
	Shared           []string `json:"shared"`
	Via              int64    `json:"via"`
	Credibility      *struct {
		Level string `json:"level"`
		Label string `json:"label"`
	} `json:"credibility"`
}

var kindCN = map[string]string{"principle": "原则", "decision": "决策", "judgment": "判断", "lesson": "教训", "fact": "事实", "memo": "备忘"}

func day(s string) string {
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

func clip(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

func (e *entry) status() string {
	var st []string
	switch {
	case e.SupersededBy != nil:
		st = append(st, fmt.Sprintf("已被 #%d 取代", *e.SupersededBy))
	case e.ValidTo != nil:
		st = append(st, "已撤回")
	}
	if !e.Verified {
		st = append(st, "未核实")
	}
	if c := e.Credibility; c != nil && c.Level != "" && c.Level != "none" && e.Kind == "fact" {
		st = append(st, c.Label)
	}
	if e.Stale {
		if e.Overdue > 0 {
			st = append(st, fmt.Sprintf("到期未核 %d 天", e.Overdue))
		} else {
			st = append(st, "到期未核")
		}
	}
	return strings.Join(st, "，")
}

func (e *entry) line(bodyMax int) string {
	day := e.CreatedAt
	if len(day) >= 10 {
		day = day[:10]
	}
	head := fmt.Sprintf("#%d [%s] %s（%s", e.ID, kindCN[e.Kind], e.Topic, day)
	if s := e.status(); s != "" {
		head += "，" + s
	}
	head += "）"
	var b strings.Builder
	b.WriteString(head + "\n" + clip(e.Body, bodyMax))
	var meta []string
	if len(e.Tags) > 0 {
		meta = append(meta, "标签："+strings.Join(e.Tags, "、"))
	}
	if e.Source != "" {
		meta = append(meta, "出处："+clip(e.Source, 120))
	}
	if len(e.Shared) > 0 {
		via := "共享标签：" + strings.Join(e.Shared, "、")
		if e.Via > 0 {
			via += fmt.Sprintf("（经由 #%d）", e.Via)
		}
		meta = append(meta, via)
	}
	if len(meta) > 0 {
		b.WriteString("\n" + strings.Join(meta, "；"))
	}
	return b.String()
}

func entries(raw json.RawMessage, key string, bodyMax int, empty string) string {
	var wrap map[string]json.RawMessage
	var list []entry
	if json.Unmarshal(raw, &wrap) == nil {
		json.Unmarshal(wrap[key], &list)
	}
	if len(list) == 0 {
		return empty
	}
	out := make([]string, 0, len(list))
	for i := range list {
		out = append(out, list[i].line(bodyMax))
	}
	return strings.Join(out, "\n\n")
}

// Format 把 L5 接口的返回写成给模型看的文字。
func Format(op string, raw json.RawMessage) string {
	switch op {
	case "search":
		var r struct {
			Expanded []string `json:"expanded"`
		}
		json.Unmarshal(raw, &r)
		s := entries(raw, "hits", 800, "没有找到相关记忆。可以换更短的关键词、去掉筛选条件再试；确实没有的话，必要时用 memory_add 记下来。")
		if len(r.Expanded) > 0 {
			s = "（同义词也一起查了：" + strings.Join(r.Expanded, "、") + "）\n\n" + s
		}
		return s
	case "get":
		var e entry
		if json.Unmarshal(raw, &e) != nil || e.ID == 0 {
			break
		}
		s := e.line(4000)
		s += fmt.Sprintf("\n写入者：%s；生命周期：%s", e.Caller, e.Volatility)
		if e.LastVerifiedAt != "" {
			s += fmt.Sprintf("\n最近核对：%s（%s）%s", e.LastVerifiedAt, e.LastVerifiedBy, e.LastVerifiedNote)
		}
		if e.RecheckEpoch != nil {
			s += "\n下次核对：" + time.Unix(*e.RecheckEpoch, 0).Format("2006-01-02")
		}
		return s
	case "add":
		var r struct {
			ID         int64   `json:"id"`
			Existed    bool    `json:"existed"`
			Volatility string  `json:"volatility"`
			Superseded []int64 `json:"superseded"`
			Corrob     []int64 `json:"corroborates"`
			Settled    string  `json:"settled"`
		}
		if json.Unmarshal(raw, &r) != nil || r.ID == 0 {
			break
		}
		tiger := ""
		if len(r.Corrob) > 0 {
			var ids []string
			for _, x := range r.Corrob {
				ids = append(ids, fmt.Sprintf("#%d", x))
			}
			tiger += "和 " + strings.Join(ids, "、") + " 是同一件事，来源已合并。"
		}
		switch r.Settled {
		case "corroborated":
			tiger += "独立来源够数，已自动核实（三人成虎）。"
		case "confirmed":
			tiger += "已记为官方证实。"
		case "denied":
			tiger += "这件事官方辟谣过，这条已撤回。"
		}
		if r.Existed {
			return fmt.Sprintf("同样的内容已经存在（#%d），没有重复写入。", r.ID) + tiger
		}
		s := fmt.Sprintf("已写入 #%d（生命周期 %s）。", r.ID, r.Volatility)
		if len(r.Superseded) > 0 {
			var ids []string
			for _, x := range r.Superseded {
				ids = append(ids, fmt.Sprintf("#%d", x))
			}
			s += "取代了 " + strings.Join(ids, "、") + "（旧值保留在历史里）。"
		}
		return s + tiger
	case "witness":
		var r struct {
			Entry   entry  `json:"entry"`
			Settled string `json:"settled"`
		}
		if json.Unmarshal(raw, &r) == nil && r.Entry.ID > 0 {
			s := "来源已补上：" + r.Entry.line(200)
			if r.Settled == "corroborated" {
				s += "\n独立来源够数，已自动核实（三人成虎）。"
			}
			return s
		}
	case "rule":
		var r struct {
			IDs []int64 `json:"ids"`
		}
		if json.Unmarshal(raw, &r) == nil {
			var ids []string
			for _, x := range r.IDs {
				ids = append(ids, fmt.Sprintf("#%d", x))
			}
			return fmt.Sprintf("已裁定 %d 条：%s（同一件事的其他说法一起）。", len(r.IDs), strings.Join(ids, "、"))
		}
	case "verify":
		var e entry
		if json.Unmarshal(raw, &e) == nil && e.ID > 0 {
			return fmt.Sprintf("已核对 #%d，核对时间已刷新。", e.ID)
		}
	case "retract":
		var r struct {
			ID int64 `json:"id"`
		}
		if json.Unmarshal(raw, &r) == nil && r.ID > 0 {
			return fmt.Sprintf("已撤回 #%d（留痕，可在历史里看到）。", r.ID)
		}
	case "history":
		return entries(raw, "entries", 600, "没有找到这条记忆或这个主题。")
	case "due":
		return entries(raw, "entries", 300, "目前没有到期需要核对的记忆。")
	case "relate":
		return entries(raw, "entries", 300, "没有找到共享稀有标签的相关记忆。")
	case "wander":
		var r struct {
			Paths []struct {
				Steps []struct {
					ID        int64  `json:"id"`
					Topic     string `json:"topic"`
					Snippet   string `json:"snippet"`
					CreatedAt string `json:"created_at"`
					Via       *struct {
						Label string `json:"label"`
					} `json:"via"`
				} `json:"steps"`
			} `json:"paths"`
			Skipped []string `json:"skipped_hubs"`
		}
		if json.Unmarshal(raw, &r) != nil {
			break
		}
		var L []string
		for i, p := range r.Paths {
			if len(p.Steps) < 2 {
				continue
			}
			var ls []string
			for j, st := range p.Steps {
				pre := "起点"
				if st.Via != nil {
					pre = "→ " + st.Via.Label
				}
				name := st.Topic
				if name == "" {
					name = clip(st.Snippet, 30)
				}
				line := fmt.Sprintf("%d. %s：#%d %s（%s）", j, pre, st.ID, name, day(st.CreatedAt))
				if st.Snippet != "" && st.Snippet != st.Topic {
					line += "\n   " + clip(st.Snippet, 100)
				}
				ls = append(ls, line)
			}
			L = append(L, fmt.Sprintf("路线 %d：\n%s", i+1, strings.Join(ls, "\n")))
		}
		if len(L) == 0 {
			return "走不出去：起点的标签太少或太泛，连不到别的记忆。可以给它补具体的标签，或用 memory_tag_link 建关系。"
		}
		out := strings.Join(L, "\n\n")
		if len(r.Skipped) > 0 {
			out += "\n\n（太泛没走的连接点：" + strings.Join(r.Skipped, "、") + "）"
		}
		return out
	case "tag_link":
		var r struct {
			A       string `json:"a"`
			Phrase  string `json:"phrase"`
			Removed *int   `json:"removed"`
		}
		if json.Unmarshal(raw, &r) != nil {
			break
		}
		if r.Removed != nil {
			return fmt.Sprintf("已删除 %d 条关系。", *r.Removed)
		}
		if r.A != "" {
			return fmt.Sprintf("已建立关系：%s。之后联想和漫游会顺着它走。", r.Phrase)
		}
	case "mind":
		var r struct {
			Tags []struct {
				Tag     string  `json:"tag"`
				Trend   string  `json:"trend"`
				Uses7   float64 `json:"uses_7d"`
				Docs    int     `json:"docs"`
				Explore bool    `json:"explore"`
				Recent  []struct {
					ID    int64  `json:"id"`
					Topic string `json:"topic"`
				} `json:"recent"`
			} `json:"tags"`
			Background []struct {
				Tag string `json:"tag"`
			} `json:"background"`
		}
		if json.Unmarshal(raw, &r) != nil {
			break
		}
		if len(r.Tags) == 0 {
			return "还没有足够的使用记录。"
		}
		tr := map[string]string{"new": "新出现", "up": "上升", "down": "下降", "flat": "平稳"}
		var L []string
		for _, t := range r.Tags {
			s := fmt.Sprintf("- %s（%s，近 7 天使用 %.0f 次，%d 条记忆）", t.Tag, tr[t.Trend], t.Uses7, t.Docs)
			if t.Explore {
				s += " 【升得最快】"
			}
			for _, b := range t.Recent {
				s += fmt.Sprintf("\n  #%d %s", b.ID, b.Topic)
			}
			L = append(L, s)
		}
		if len(r.Background) > 0 {
			var bg []string
			for _, t := range r.Background {
				bg = append(bg, t.Tag)
			}
			L = append(L, "一直都在的大话题："+strings.Join(bg, "、"))
		}
		return strings.Join(L, "\n")
	case "links":
		var r struct {
			Days  int `json:"days"`
			Links []struct {
				A, B    string
				Count   int     `json:"count"`
				PMI     float64 `json:"pmi"`
				Entries []struct {
					ID    int64  `json:"id"`
					Topic string `json:"topic"`
				} `json:"entries"`
			} `json:"links"`
		}
		if json.Unmarshal(raw, &r) != nil {
			break
		}
		if len(r.Links) == 0 {
			return fmt.Sprintf("最近 %d 天没有新冒出来的关联。", r.Days)
		}
		var L []string
		for _, l := range r.Links {
			s := fmt.Sprintf("- %s ⟷ %s：最近一起出现 %d 次，以前从没有过", l.A, l.B, l.Count)
			for _, b := range l.Entries {
				s += fmt.Sprintf("\n  #%d %s", b.ID, b.Topic)
			}
			L = append(L, s)
		}
		return strings.Join(L, "\n")
	case "person":
		var c struct {
			Name     string   `json:"name"`
			Aliases  []string `json:"aliases"`
			Profile  *entry   `json:"profile"`
			Calls    []entry  `json:"calls"`
			Mentions []entry  `json:"mentions"`
			Related  []struct {
				Name  string `json:"name"`
				Count int    `json:"count"`
			} `json:"related"`
		}
		if json.Unmarshal(raw, &c) != nil || c.Name == "" {
			break
		}
		var L []string
		head := c.Name
		if len(c.Aliases) > 0 {
			head += "（" + strings.Join(c.Aliases, "、") + "）"
		}
		if c.Profile != nil {
			L = append(L, fmt.Sprintf("%s 画像 #%d（%s 更新，推断）：\n%s", head, c.Profile.ID, day(c.Profile.CreatedAt), clip(c.Profile.Body, 3000)))
		} else {
			L = append(L, head+"：还没有画像（出现次数还不够），下面是记忆里和他有关的条目。")
		}
		if len(c.Calls) > 0 {
			var cs []string
			for _, e := range c.Calls {
				st := "待见分晓"
				switch {
				case e.SupersededBy != nil || e.ValidTo != nil:
					st = "落空"
				case e.Verified && e.LastVerifiedAt != "":
					st = "应验"
				}
				cs = append(cs, fmt.Sprintf("- #%d %s（%s，%s）", e.ID, strings.TrimPrefix(e.Topic, "人物/"+c.Name+"/"), day(e.CreatedAt), st))
			}
			L = append(L, "承诺和预判：\n"+strings.Join(cs, "\n"))
		}
		if len(c.Mentions) > 0 {
			var ms []string
			for _, e := range c.Mentions {
				ms = append(ms, fmt.Sprintf("- #%d %s %s：%s", e.ID, day(e.CreatedAt), e.Topic, clip(e.Body, 160)))
			}
			L = append(L, "最近的言行和相关事件：\n"+strings.Join(ms, "\n"))
		}
		if len(c.Related) > 0 {
			var rs []string
			for _, r := range c.Related {
				rs = append(rs, fmt.Sprintf("%s（%d 次）", r.Name, r.Count))
			}
			L = append(L, "常一起出现的人："+strings.Join(rs, "、"))
		}
		return strings.Join(L, "\n\n")
	case "task_add":
		var r struct {
			task
			Existed      bool  `json:"existed"`
			AssigneeSeen *bool `json:"assignee_seen"`
		}
		if json.Unmarshal(raw, &r) != nil || r.ID == 0 {
			break
		}
		s := fmt.Sprintf("已发布任务 #%d「%s」", r.ID, r.Title)
		if r.Existed {
			s = fmt.Sprintf("同一个去重键的任务 #%d 还没结束，没有重复发布（状态：%s）", r.ID, taskStatus(r.Status))
		}
		if r.Assignee != "" {
			s += "，指定 " + r.Assignee + " 接收"
			if r.AssigneeSeen != nil && !*r.AssigneeSeen {
				s += "（注意：L5 里从没见过 " + r.Assignee + "，名字可能写错了；没人领的话 " + day(r.ExpiresAt) + " 自动撤下）"
			}
		} else {
			s += "，谁都可以领"
		}
		return s + "。"
	case "task_claim":
		var r struct {
			Tasks []task `json:"tasks"`
		}
		if json.Unmarshal(raw, &r) != nil {
			break
		}
		if len(r.Tasks) == 0 {
			return "现在没有可领的任务。"
		}
		var L []string
		for _, t := range r.Tasks {
			L = append(L, t.line(true)+fmt.Sprintf("\n  租约到 %s，做完用 task_done 交结果，做不了用 task_fail", t.LeaseUntil))
		}
		return "领到：\n" + strings.Join(L, "\n")
	case "task_done", "task_fail", "task_extend", "task_cancel", "task":
		var t task
		if json.Unmarshal(raw, &t) != nil || t.ID == 0 {
			break
		}
		return t.line(true)
	case "tasks":
		var r struct {
			Tasks  []task         `json:"tasks"`
			Counts map[string]int `json:"counts"`
		}
		if json.Unmarshal(raw, &r) != nil {
			break
		}
		if len(r.Tasks) == 0 {
			return "没有符合条件的任务。"
		}
		var L []string
		for _, t := range r.Tasks {
			L = append(L, t.line(false))
		}
		return strings.Join(L, "\n")
	case "persons":
		var r struct {
			Persons []struct {
				Name    string   `json:"name"`
				Aliases []string `json:"aliases"`
				ID      int64    `json:"id"`
				Summary string   `json:"summary"`
				Updated string   `json:"updated"`
				Open    int      `json:"open"`
			} `json:"persons"`
		}
		if json.Unmarshal(raw, &r) != nil {
			break
		}
		if len(r.Persons) == 0 {
			return "还没有人物画像。"
		}
		var L []string
		for _, p := range r.Persons {
			s := fmt.Sprintf("- %s #%d（%s 更新", p.Name, p.ID, day(p.Updated))
			if p.Open > 0 {
				s += fmt.Sprintf("，%d 条预判待见分晓", p.Open)
			}
			s += "）：" + p.Summary
			L = append(L, s)
		}
		return strings.Join(L, "\n")
	}
	s := string(raw)
	if len(s) > 8000 {
		s = s[:8000] + "…"
	}
	return s
}

type task struct {
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	Creator    string `json:"creator"`
	Assignee   string `json:"assignee"`
	Status     string `json:"status"`
	ClaimedBy  string `json:"claimed_by"`
	LeaseUntil string `json:"lease_until"`
	Result     string `json:"result"`
	Error      string `json:"error"`
	CreatedAt  string `json:"created_at"`
	ExpiresAt  string `json:"expires_at"`
}

func taskStatus(s string) string {
	return map[string]string{"open": "待领取", "claimed": "进行中", "done": "已完成", "failed": "失败",
		"cancelled": "已撤销", "expired": "到期撤下"}[s]
}

func (t task) line(withBody bool) string {
	s := fmt.Sprintf("- 任务 #%d【%s】%s（%s 发布 %s", t.ID, taskStatus(t.Status), t.Title, t.Creator, day(t.CreatedAt))
	if t.Assignee != "" {
		s += "，指定 " + t.Assignee
	}
	if t.ClaimedBy != "" {
		s += "，" + t.ClaimedBy + " 在做"
	}
	s += "）"
	if withBody && t.Body != "" {
		s += "\n  " + clip(t.Body, 1500)
	}
	if t.Result != "" {
		s += "\n  结果：" + clip(t.Result, 1500)
	}
	if t.Error != "" {
		s += "\n  说明：" + clip(t.Error, 300)
	}
	return s
}
