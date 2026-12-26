package store

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// SearchOpts 检索参数。
type SearchOpts struct {
	Q       string `json:"q"`
	Limit   int    `json:"limit"`
	Kind    string `json:"kind"`
	Tag     string `json:"tag"`
	Topic   string `json:"topic"`   // 主题前缀
	History bool   `json:"history"` // 包含已被取代/撤回的
	Explain bool   `json:"explain"`
	Caller  string `json:"caller"`
	NoCache bool   `json:"no_cache"`
	Since   int64  `json:"since"`   // 只要这个时间（unix 秒）之后写入的；0 = 不限
	Until   int64  `json:"until"`   // 只要这个时间之前写入的
	NoFold  bool   `json:"no_fold"` // 关掉近似重复折叠
	// 以下 2026-12-07 为白泽「按话题查用户观点」新增，都是可选的
	MinRel         float64  `json:"min_rel"`         // 相关度门槛（0-1，见 Hit.Relevance）；低于它的不返回，宁可空着
	Verified       string   `json:"verified"`        // ""=不管；"only"=不要未核实的；"first"=已核实的排前面、未核实的排后面
	Writers        []string `json:"writers"`         // 只要这些写入方写的（X-L5-Caller）
	ExcludeWriters []string `json:"exclude_writers"` // 不要这些写入方写的
	kinds          []string // Kind 解析后的类型列表（Kind 可以是逗号分隔的多个，或预设 opinion）
}

// KindPresets：一次查一组类型。opinion = 观点类（原则、决策、判断、教训），排除事实和备忘这类流水与新闻转述。
var KindPresets = map[string][]string{
	"opinion": {"principle", "decision", "judgment", "lesson"}, "观点": {"principle", "decision", "judgment", "lesson"},
}

// ParseKinds：kind 参数 → 类型列表。支持单个（judgment / 判断）、逗号分隔多个（principle,judgment）、预设（opinion / 观点）。
func ParseKinds(s string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '，' || r == '、' || r == ' ' || r == '|' }) {
		ks := KindPresets[strings.ToLower(strings.TrimSpace(part))]
		if ks == nil {
			k, err := NormKind(part)
			if err != nil {
				return nil, err
			}
			ks = []string{k}
		}
		for _, k := range ks {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func splitList(xs []string) []string {
	var out []string
	for _, x := range xs {
		for _, p := range strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == '，' || r == ' ' }) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

type Explain struct {
	Lex      float64        `json:"lex"`
	Prox     float64        `json:"proximity"`
	Rec      float64        `json:"recency"`
	Imp      float64        `json:"importance"`
	TagBoost float64        `json:"tag_boost"`
	Rel      float64        `json:"relevance"`
	Routes   map[string]int `json:"routes"` // 路名 → 在该路的名次（1 起）
}

type Hit struct {
	*Entry
	Score float64 `json:"score"`
	// Relevance：查询词有多少落在这条记忆里（按词的稀有程度加权，0-1；常见词如 AI 权重低，罕见词权重高）。
	// 和 score 不同，它是绝对值，能跨查询比较、能当门槛；没有检索词（只按条件列）时不给。
	Relevance float64  `json:"relevance,omitempty"`
	Explain   *Explain `json:"explain,omitempty"`
}

type SearchResult struct {
	Hits       []Hit    `json:"hits"`
	Candidates int      `json:"candidates"`
	Cached     bool     `json:"cached"`
	Ms         float64  `json:"ms"`
	TagTop1    bool     `json:"tag_top1"`
	TagCands   int      `json:"tag_cands"`
	HubTags    []string `json:"hub_tags,omitempty"` // 因为太泛被放弃的标签
	Routes     []string `json:"routes"`
	Expanded   []string `json:"expanded,omitempty"` // 按同义词组扩展出来的写法
	Folded     int      `json:"folded,omitempty"`   // 近似重复、被挪到后面的条数
}

type candMeta struct {
	id            int64
	kind          string
	topic         string
	created       int64
	volatility    string
	useCount      int
	notSuperseded bool
	validTo       int64
	verified      bool
	caller        string
}

func (m *candMeta) active(t int64) bool { return m.notSuperseded && (m.validTo == 0 || m.validTo > t) }

const routeLimit = 300

func (s *Store) ids(q string, args ...any) []int64 {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

func appendUnique(dst []int64, seen map[int64]bool, src []int64) []int64 {
	for _, id := range src {
		if !seen[id] {
			seen[id] = true
			dst = append(dst, id)
		}
	}
	return dst
}

func (s *Store) tagCap(limit int) int {
	c := s.hubCapN * limit
	if c < 60 {
		c = 60
	}
	return c
}

// Search 四路并行（二元组 / 三元组 / 主题范围 / 标签点查）→ RRF 融合 → 相关×邻近×新鲜×重要。读路径不写库。
func (s *Store) Search(o SearchOpts) (*SearchResult, error) {
	t0 := time.Now()
	if o.Limit <= 0 {
		o.Limit = 8
	}
	if o.Limit > 200 {
		o.Limit = 200
	}
	if o.Kind != "" {
		ks, err := ParseKinds(o.Kind)
		if err != nil {
			return nil, err
		}
		o.kinds = ks
		o.Kind = strings.Join(ks, ",")
	}
	if o.Verified != "" && o.Verified != "only" && o.Verified != "first" {
		return nil, fmt.Errorf("verified 只能是 only（不要未核实的）或 first（已核实的排前面）")
	}
	o.Writers, o.ExcludeWriters = splitList(o.Writers), splitList(o.ExcludeWriters)
	key := ""
	if !o.NoCache {
		kb, _ := json.Marshal(struct {
			SearchOpts
			G uint64
		}{SearchOpts{Q: o.Q, Limit: o.Limit, Kind: o.Kind, Tag: o.Tag, Topic: o.Topic, History: o.History, Explain: o.Explain,
			Since: o.Since, Until: o.Until, NoFold: o.NoFold, MinRel: o.MinRel, Verified: o.Verified, Writers: o.Writers,
			ExcludeWriters: o.ExcludeWriters}, s.Generation()})
		key = string(kb)
		if v, ok := s.cache.get(key); ok {
			r := *(v.(*SearchResult))
			r.Cached = true
			r.Ms = float64(time.Since(t0).Microseconds()) / 1000
			s.countHits(r.Hits)
			s.noteSearch(o.Caller, r.Hits)
			return &r, nil
		}
	}
	res, err := s.search(o)
	if err != nil {
		return nil, err
	}
	res.Ms = float64(time.Since(t0).Microseconds()) / 1000
	if key != "" {
		s.cache.put(key, res)
	}
	s.countHits(res.Hits)
	s.noteSearch(o.Caller, res.Hits)
	cp := *res
	return &cp, nil
}

var traceSearch bool

func (s *Store) search(o SearchOpts) (*SearchResult, error) {
	tt := time.Now()
	mark := func(label string) {
		if traceSearch {
			fmt.Printf("  %-12s %v\n", label, time.Since(tt))
			tt = time.Now()
		}
	}
	defer mark("end")
	pq := parseQuery(o.Q)
	nowT := time.Now()
	var termDF []int // 每个检索词命中多少条（-1 = 不参与）
	res := &SearchResult{Hits: []Hit{}}
	routes := map[string][]int64{}

	if pq.Raw == "" {
		// 没有检索词：按筛选条件列最新的
		until := o.Until
		if until <= 0 {
			until = 1 << 62
		}
		// 筛选条件放进 SQL：只按标签 / 主题 / 类型列的时候，老记忆也能列出来（以前只在最新的一段里筛，老的永远翻不到）
		q := `SELECT id FROM entries WHERE created_epoch >= ? AND created_epoch < ?`
		args := []any{o.Since, until}
		if o.Tag != "" {
			q += ` AND id IN (SELECT eid FROM entry_tags WHERE tag = ?)`
			args = append(args, strings.TrimPrefix(o.Tag, "#"))
		}
		if o.Topic != "" {
			q += ` AND topic >= ? AND topic < ?`
			args = append(args, o.Topic, o.Topic+"\U0010ffff")
		}
		if len(o.kinds) > 0 {
			q += ` AND kind IN (?` + strings.Repeat(",?", len(o.kinds)-1) + `)`
			for _, k := range o.kinds {
				args = append(args, k)
			}
		}
		if o.Verified == "only" {
			q += ` AND verified = 1`
		}
		if len(o.Writers) > 0 {
			q += ` AND caller IN (?` + strings.Repeat(",?", len(o.Writers)-1) + `)`
			for _, w := range o.Writers {
				args = append(args, w)
			}
		}
		for _, w := range o.ExcludeWriters {
			q += ` AND COALESCE(caller,'') != ?`
			args = append(args, w)
		}
		if !o.History {
			q += ` AND superseded_by IS NULL AND (valid_to IS NULL OR valid_to > ?)`
			args = append(args, nowT.Unix())
		}
		routes["recent"] = s.ids(q+` ORDER BY created_epoch DESC LIMIT ?`, append(args, routeLimit*3)...)
	} else {
		// 各路并行跑（WAL 下读不互相阻塞）；延迟 ≈ 最慢的一路，而不是几路之和
		var wg sync.WaitGroup
		var mu sync.Mutex
		t0 := time.Now()
		put := func(name string, list []int64) {
			if traceSearch {
				fmt.Printf("    route %-8s %v n=%d\n", name, time.Since(t0), len(list))
			}
			if len(list) > 0 {
				mu.Lock()
				routes[name] = list
				mu.Unlock()
			}
		}
		goRoute := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }
		// 每个词的所有写法（同义词组）：词内 OR，词与词之间 AND
		variants := make([][]string, len(pq.Terms))
		for i, t := range pq.Terms {
			variants[i] = s.termVariants(t)
			for _, v := range variants[i][1:] {
				res.Expanded = append(res.Expanded, v)
			}
		}
		// 1) 二元组表达式：中文按重叠二元组 AND，西文词前缀
		var groups []string
		for _, vs := range variants {
			var ex []string
			seen := map[string]bool{}
			for k, v := range vs {
				// 用户自己敲的词：西文按前缀匹配；同义扩展出来的写法：整词匹配（免得 Arm 带出 army）
				if e := termExpr(v, k == 0); e != "" && !seen[e] {
					seen[e] = true
					ex = append(ex, e)
				}
			}
			if len(ex) == 1 {
				groups = append(groups, ex[0])
			} else if len(ex) > 1 {
				groups = append(groups, "("+strings.Join(ex, " OR ")+")")
			}
		}
		biMatch := strings.Join(groups, " AND ")
		// 多个词：任意一个词命中也算候选（「any」路）。以前只有全部词都命中才进全文候选，
		// 白泽那种 6、7 个词的查询几乎永远凑不齐，结果只剩标签 / 主题两路的字面沾边
		if len(groups) >= 2 {
			anyMatch := strings.Join(groups, " OR ")
			goRoute(func() { list, _ := s.ftsRoute("fts_bi", anyMatch); put("any", list) })
			// 原则 / 决策 / 判断 / 教训另有小索引：在里面单独找一遍，免得被几千条新闻挤出前 300 名（查观点时尤其要紧）
			goRoute(func() {
				put("any_imp", s.ids(`SELECT rowid FROM fts_imp WHERE fts_imp MATCH ? ORDER BY bm25(fts_imp) LIMIT ?`, anyMatch, routeLimit))
			})
		}
		// 每个词的稀有程度（命中多少条），算相关度的权重用；和 pq.Terms 一一对应
		termDF = make([]int, len(pq.Terms))
		for i, vs := range variants {
			var ex []string
			for k, v := range vs {
				if e := termExpr(v, k == 0); e != "" {
					ex = append(ex, e)
				}
			}
			if len(ex) == 0 {
				termDF[i] = -1 // 没法查（比如纯标点）：不参与相关度
				continue
			}
			i, g := i, "("+strings.Join(ex, " OR ")+")"
			goRoute(func() {
				var n int
				s.db.QueryRow(`SELECT count(*) FROM (SELECT 1 FROM fts_bi WHERE fts_bi MATCH ? LIMIT 5000)`, g).Scan(&n)
				termDF[i] = n
			})
		}
		// 2) 三元组表达式：≥3 字的词做子串精确匹配（同义写法都 ≥3 字才扩展，否则这个词交给二元组）
		var tp []string
		triCover := len(pq.Terms) > 0 // 每个词（含同义写法）都 ≥3 字：三元组一路就够了
		for i, t := range pq.Terms {
			if utf8.RuneCountInString(t) < 3 {
				triCover = false
				continue
			}
			ok, ex := true, []string{}
			for _, v := range variants[i] {
				lv := strings.ToLower(strings.TrimSpace(v))
				if utf8.RuneCountInString(lv) < 3 {
					ok = false
					break
				}
				ex = append(ex, ftsQuote(lv))
			}
			if !ok {
				ex = []string{ftsQuote(t)}
				triCover = false
			}
			if len(ex) == 1 {
				tp = append(tp, ex[0])
			} else {
				tp = append(tp, "("+strings.Join(ex, " OR ")+")")
			}
		}
		triMatch := strings.Join(tp, " AND ")
		// 窗口之外的原则/决策/判断/教训从小索引补上（不该因为旧就漏掉）
		withImportant := func(list []int64, floor int64) []int64 {
			if floor <= 0 || biMatch == "" {
				return list
			}
			seen := make(map[int64]bool, len(list))
			for _, id := range list {
				seen[id] = true
			}
			return appendUnique(list, seen, s.ids(`SELECT rowid FROM fts_imp WHERE fts_imp MATCH ? AND rowid < ?
				ORDER BY rowid DESC LIMIT 100`, biMatch, floor))
		}
		bigram := func() {
			if biMatch != "" {
				list, floor := s.ftsRoute("fts_bi", biMatch)
				put("bigram", withImportant(list, floor))
			}
		}
		if triCover && triMatch != "" {
			// 词都够长：三元组（原文连续出现）一路就能找全，不再在二元组上做多词求交（20 万条时省 10 ms 左右）；
			// 三元组一条都没找到（词在原文里被拆开了）再退回二元组
			goRoute(func() {
				list, floor := s.ftsRoute("fts_tri", triMatch)
				if len(list) == 0 {
					bigram()
					return
				}
				put("trigram", withImportant(list, floor))
			})
		} else {
			goRoute(bigram)
			if triMatch != "" {
				goRoute(func() { list, _ := s.ftsRoute("fts_tri", triMatch); put("trigram", list) })
			}
		}
		allKeys := []string{pq.Raw}
		for _, vs := range variants {
			allKeys = append(allKeys, vs...)
		}
		// 主题前缀只用够具体的写法：两个字母的西文词（AI、UI）当前缀会把 ai-vuln-panel 这种主题都带出来
		var topicKeys []string
		for _, k := range allKeys {
			rs := []rune(strings.TrimSpace(k))
			if len(rs) >= 3 || (len(rs) == 2 && isCJK(rs[0])) {
				topicKeys = append(topicKeys, k)
			}
		}
		// 3) 主题范围查（BINARY 范围，中文前缀也走索引）。前缀太泛时只看按主题排的前 1000 条再按时间排，不全表排序
		goRoute(func() {
			seen := map[int64]bool{}
			var list []int64
			done := map[string]bool{}
			for _, k := range topicKeys {
				if k == "" || done[k] {
					continue
				}
				done[k] = true
				list = appendUnique(list, seen, s.ids(`SELECT id FROM (SELECT id, created_epoch FROM entries WHERE topic >= ? AND topic < ?
					ORDER BY topic LIMIT 1000) ORDER BY created_epoch DESC LIMIT 100`, k, k+"\U0010ffff"))
			}
			put("topic", list)
		})
		// 4) 标签点查：查询词 = 标签名 → 直接顶到第一梯队；太泛的枢纽标签放弃（交给全文）
		goRoute(func() {
			cap := s.tagCap(o.Limit)
			seen := map[int64]bool{}
			tried := map[string]bool{}
			var list []int64
			// 上位词下钻一层：查「显卡」也点查「RTX 5090」「RTX 4090」这些标了是一种显卡的（tag_links is_a）
			keys := append([]string(nil), allKeys...)
			for _, k := range allKeys {
				for _, ch := range s.ChildrenOf(strings.TrimPrefix(strings.TrimSpace(k), "#")) {
					keys = append(keys, s.members(ch)...)
				}
			}
			for _, k := range keys {
				k = strings.TrimPrefix(strings.TrimSpace(k), "#")
				lk := strings.ToLower(k)
				if k == "" || tried[lk] {
					continue
				}
				tried[lk] = true
				var df int
				s.db.QueryRow(`SELECT count(*) FROM (SELECT 1 FROM entry_tags WHERE tag=? LIMIT ?)`, k, cap+1).Scan(&df)
				if df == 0 {
					continue
				}
				if df > cap {
					mu.Lock()
					res.HubTags = append(res.HubTags, k)
					mu.Unlock()
					continue
				}
				list = appendUnique(list, seen, s.ids(`SELECT t.eid FROM entry_tags t JOIN entries e ON e.id=t.eid WHERE t.tag=?
					ORDER BY e.created_epoch DESC`, k))
			}
			if len(list) > 0 {
				put("tag", list)
				mu.Lock()
				res.TagCands = len(list)
				mu.Unlock()
			}
		})
		// 5) 单个汉字：没有二元组可用，走有界 LIKE（只扫最近 2 万条）
		if len(pq.Singles) > 0 && len(pq.Bigrams) == 0 && len(pq.Words) == 0 {
			var maxID int64
			s.db.QueryRow(`SELECT COALESCE(max(id),0) FROM entries`).Scan(&maxID)
			cond := []string{}
			args := []any{maxID - 20000}
			for _, c := range pq.Singles {
				cond = append(cond, `(body LIKE ? OR topic LIKE ? OR tags LIKE ?)`)
				p := "%" + c + "%"
				args = append(args, p, p, p)
			}
			args = append(args, routeLimit)
			put("like", s.ids(`SELECT id FROM entries WHERE id > ? AND `+strings.Join(cond, " AND ")+
				` ORDER BY created_epoch DESC LIMIT ?`, args...))
		}
		wg.Wait()
	}

	mark("routes")
	for name := range routes {
		res.Routes = append(res.Routes, name)
	}
	sort.Strings(res.Routes)

	// RRF 融合
	k := s.W.RRFK
	rrf := map[int64]float64{}
	rank := map[int64]map[string]int{}
	for name, list := range routes {
		for i, id := range list {
			rrf[id] += 1 / (k + float64(i) + 1)
			if rank[id] == nil {
				rank[id] = map[string]int{}
			}
			rank[id][name] = i + 1
		}
	}
	if len(rrf) == 0 {
		return res, nil
	}

	// 候选的元数据 + 筛选
	ids := make([]int64, 0, len(rrf))
	for id := range rrf {
		ids = append(ids, id)
	}
	metas, err := s.candMetas(ids, o, nowT)
	if err != nil {
		return nil, err
	}
	mark("metas")
	res.Candidates = len(metas)
	if len(metas) == 0 {
		return res, nil
	}
	maxRRF := 0.0
	for _, m := range metas {
		if rrf[m.id] > maxRRF {
			maxRRF = rrf[m.id]
		}
	}
	pending := s.pendingHits()

	type scored struct {
		m  candMeta
		ex Explain
		sc float64
	}
	all := make([]scored, 0, len(metas))
	for _, m := range metas {
		ex := Explain{Routes: rank[m.id]}
		ex.Lex = rrf[m.id] / maxRRF
		ex.Rec = s.recency(m.created, m.volatility, nowT)
		ex.Imp = importance(m.kind, m.useCount+pending[m.id])
		if _, ok := rank[m.id]["tag"]; ok {
			ex.TagBoost = s.W.TagBoost
		}
		sc := s.W.Lex*ex.Lex + s.W.Rec*ex.Rec + s.W.Imp*ex.Imp + ex.TagBoost
		all = append(all, scored{m, ex, sc})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].sc > all[j].sc })

	mark("score1")
	// 第二阶段：只给前 3n 算邻近度（原文连续出现才加分）
	n2 := o.Limit * 3
	if pq.Raw != "" && n2 < 60 {
		n2 = 60 // 相关度要看正文才算得出：多看一些候选，免得字面分高、真正相关的排在 3n 之外
	}
	if n2 > len(all) {
		n2 = len(all)
	}
	top := all[:n2]
	full := map[int64]*Entry{}
	{
		args := make([]any, len(top))
		ph := make([]string, len(top))
		for i, x := range top {
			args[i] = x.m.id
			ph[i] = "?"
		}
		rows, err := s.db.Query(`SELECT `+entryCols+` FROM entries WHERE id IN (`+strings.Join(ph, ",")+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			if e, err := scanEntry(rows); err == nil {
				full[e.ID] = e
			}
		}
		rows.Close()
		cred := make([]*Entry, 0, len(full))
		for _, e := range full {
			cred = append(cred, e)
		}
		s.attachCred(cred...)
	}
	mark("load")
	termW := termWeights(termDF, len(s.metas))
	for i := range top {
		e := full[top[i].m.id]
		if e == nil {
			continue
		}
		if pq.Raw != "" {
			top[i].ex.Prox = proximity(pq, e, s.termVariants)
			top[i].ex.Rel = relevance(pq, e, s.termVariants, termW)
		}
		top[i].sc += s.W.Prox * top[i].ex.Prox
		if pq.Raw != "" {
			// 相关度乘进总分：只沾一个常见词的（标签、主题字面沾边）不再因为新、因为类型重要就排第一
			top[i].sc *= 0.4 + 0.6*top[i].ex.Rel
		}
	}
	if o.MinRel > 0 && pq.Raw != "" {
		kept := top[:0]
		for _, x := range top {
			if x.ex.Rel >= o.MinRel {
				kept = append(kept, x)
			}
		}
		top = kept
	}
	sort.Slice(top, func(i, j int) bool {
		if o.Verified == "first" && top[i].m.verified != top[j].m.verified {
			return top[i].m.verified
		}
		return top[i].sc > top[j].sc
	})
	// 近似重复折叠：和排在前面的某条几乎一样（同一件事的不同版本、补录的同类事实）就挪到后面，
	// 让有限的名额留给不同的信息。只挪不删：名额够就还在。
	if !o.NoFold && len(top) > 1 {
		var picked, later []int
		sigs := make([][]uint64, len(top))
		i := 0
		for ; i < len(top) && len(picked) < o.Limit; i++ { // 选够 limit 条就停，后面的不用算
			if e := full[top[i].m.id]; e != nil {
				sigs[i] = shingles(e.Topic + " " + e.Body)
			}
			dup := false
			for _, j := range picked {
				if jaccard(sigs[i], sigs[j]) >= foldJaccard {
					dup = true
					break
				}
			}
			if dup {
				later = append(later, i)
			} else {
				picked = append(picked, i)
			}
		}
		for ; i < len(top); i++ {
			picked = append(picked, i)
		}
		if len(later) > 0 {
			order := append(picked, later...)
			nt := make([]scored, len(top))
			for k, i := range order {
				nt[k] = top[i]
			}
			top = nt
			res.Folded = len(later)
		}
	}
	if len(top) > o.Limit {
		top = top[:o.Limit]
	}
	for _, x := range top {
		e := full[x.m.id]
		if e == nil {
			continue
		}
		e.UseCount += pending[e.ID]
		h := Hit{Entry: e, Score: round3(x.sc)}
		if pq.Raw != "" {
			h.Relevance = round3(x.ex.Rel)
		}
		if o.Explain {
			ex := x.ex
			ex.Lex, ex.Prox, ex.Rec, ex.Imp, ex.Rel = round3(ex.Lex), round3(ex.Prox), round3(ex.Rec), round3(ex.Imp), round3(ex.Rel)
			h.Explain = &ex
		}
		res.Hits = append(res.Hits, h)
	}
	if len(res.Hits) > 0 {
		_, res.TagTop1 = rank[res.Hits[0].ID]["tag"]
	}
	return res, nil
}

// bm25 要给每个命中打分（每条都要查一次文档长度），高频词命中几千条时这是检索的大头。
// 命中少：全部按 bm25 排；命中多：高频词本身区分度就低，只在最新的 bm25Window 条里按 bm25 排。
// 返回 (名单, 窗口下沿 rowid；0 = 没开窗口)。「原则/决策/判断/教训」由调用方从 fts_imp 小索引补上窗口之外的。
const bm25Full = 1500
const bm25Window = 600

func (s *Store) ftsRoute(table, match string) ([]int64, int64) {
	var n int
	s.db.QueryRow(`SELECT count(*) FROM (SELECT 1 FROM `+table+` WHERE `+table+` MATCH ? LIMIT ?)`, match, bm25Full+1).Scan(&n)
	if n == 0 {
		return nil, 0
	}
	if n <= bm25Full {
		return s.ids(`SELECT rowid FROM `+table+` WHERE `+table+` MATCH ? ORDER BY bm25(`+table+`) LIMIT ?`, match, routeLimit), 0
	}
	var floor int64
	s.db.QueryRow(`SELECT rowid FROM `+table+` WHERE `+table+` MATCH ? ORDER BY rowid DESC LIMIT 1 OFFSET ?`, match, bm25Window-1).Scan(&floor)
	return s.ids(`SELECT rowid FROM `+table+` WHERE `+table+` MATCH ? AND rowid >= ? ORDER BY bm25(`+table+`) LIMIT ?`,
		match, floor, routeLimit), floor
}

func round3(f float64) float64 { return float64(int64(f*1000+0.5)) / 1000 }

func (s *Store) candMetas(ids []int64, o SearchOpts, t time.Time) ([]candMeta, error) {
	var tagSet map[int64]bool
	if o.Tag != "" {
		tagSet = map[int64]bool{}
		for _, id := range s.ids(`SELECT eid FROM entry_tags WHERE tag=?`, strings.TrimPrefix(o.Tag, "#")) {
			tagSet[id] = true
		}
	}
	ts := t.Unix()
	out := make([]candMeta, 0, len(ids))
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	for _, id := range ids {
		m := s.metas[id]
		if m == nil {
			continue
		}
		if !o.History && !m.active(ts) {
			continue
		}
		if len(o.kinds) > 0 && !containsStr(o.kinds, m.kind) {
			continue
		}
		if o.Verified == "only" && !m.verified {
			continue
		}
		if len(o.Writers) > 0 && !containsStr(o.Writers, m.caller) {
			continue
		}
		if len(o.ExcludeWriters) > 0 && containsStr(o.ExcludeWriters, m.caller) {
			continue
		}
		if (o.Since > 0 && m.created < o.Since) || (o.Until > 0 && m.created >= o.Until) {
			continue
		}
		if o.Topic != "" && !strings.HasPrefix(m.topic, o.Topic) {
			continue
		}
		if tagSet != nil && !tagSet[id] {
			continue
		}
		out = append(out, *m)
	}
	return out, nil
}

// proximity：检索词在原文里连续出现的程度（bigram AND 只说明字都在，不说明词真的在）。
func proximity(pq Query, e *Entry, variants func(string) []string) float64 {
	text := strings.ToLower(e.Topic + "\n" + strings.Join(e.Tags, " ") + "\n" + e.Body)
	if len(pq.Terms) == 0 {
		return 0
	}
	hit := 0
	for _, t := range pq.Terms {
		for _, v := range variants(t) {
			if strings.Contains(text, strings.ToLower(v)) {
				hit++
				break
			}
		}
	}
	frac := float64(hit) / float64(len(pq.Terms))
	whole := 0.0
	if strings.Contains(text, strings.ToLower(strings.Join(strings.Fields(pq.Raw), " "))) {
		whole = 1
	}
	if len(pq.Terms) == 1 {
		return frac
	}
	return 0.6*frac + 0.4*whole
}

func containsStr(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// termWeights：检索词的权重 = 稀有程度 ln(1 + N/(命中数+1))。
// df < 0（没法查，比如纯标点）和 df == 0（库里一条都没有）都不参与相关度：
// 后者没有任何条目能命中它，留在分母里只会把真正命中的条目一起压低。
// 字面检索里“库里没有的词”本来就不提供任何信号——查询里混进一个新词（新模型、新产品名，
// 恰恰是最该用的那类具体词）时，别的词明明命中也会被压到门槛以下、整次返回空。
func termWeights(df []int, n int) []float64 {
	w := make([]float64, len(df))
	for i, d := range df {
		if d <= 0 {
			continue
		}
		w[i] = math.Log(1 + float64(n)/float64(d+1))
	}
	return w
}

// relevance：查询词（含同义写法）有多少落在这条记忆的主题、标签、正文里，按权重算占比，0-1。
// 西文词按整词比（ai 不算命中 said），中文按子串。
func relevance(pq Query, e *Entry, variants func(string) []string, w []float64) float64 {
	if len(pq.Terms) == 0 {
		return 0
	}
	text := strings.ToLower(e.Topic + "\n" + strings.Join(e.Tags, " ") + "\n" + e.Body)
	var got, total float64
	for i, t := range pq.Terms {
		wt := 1.0
		if i < len(w) {
			wt = w[i]
		}
		if wt <= 0 {
			continue
		}
		total += wt
		for _, v := range variants(t) {
			if containsTerm(text, strings.ToLower(strings.TrimSpace(v))) {
				got += wt
				break
			}
		}
	}
	if total == 0 {
		return 0
	}
	return got / total
}

// containsTerm：中文子串；西文整词（前后不是字母数字）。
func containsTerm(text, v string) bool {
	if v == "" {
		return false
	}
	rs := []rune(v)
	if isCJK(rs[0]) {
		return strings.Contains(text, v)
	}
	for from := 0; ; {
		i := strings.Index(text[from:], v)
		if i < 0 {
			return false
		}
		i += from
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, _ := utf8.DecodeRuneInString(text[i+len(v):])
		if (i == 0 || !isWordRune(before) || isCJK(before)) && (i+len(v) == len(text) || !isWordRune(after) || isCJK(after)) {
			return true
		}
		from = i + 1
	}
}

// ---------------- 访问计数：读路径只记内存，consolidate / 定时回写 ----------------

func (s *Store) countHits(hits []Hit) {
	if len(hits) == 0 {
		return
	}
	s.hitsMu.Lock()
	for _, h := range hits {
		s.hits[h.ID]++
	}
	s.hitsMu.Unlock()
}

func (s *Store) pendingHits() map[int64]int {
	s.hitsMu.Lock()
	defer s.hitsMu.Unlock()
	cp := make(map[int64]int, len(s.hits))
	for k, v := range s.hits {
		cp[k] = v
	}
	return cp
}

// FlushHits 把内存里的访问次数批量写回库；返回写回的条数。
func (s *Store) FlushHits() int {
	s.flushMind()
	s.hitsMu.Lock()
	h := s.hits
	s.hits = map[int64]int{}
	s.hitsMu.Unlock()
	if len(h) == 0 {
		return 0
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		s.mergeBack(h)
		return 0
	}
	for id, n := range h {
		tx.Exec(`UPDATE entries SET use_count=use_count+? WHERE id=?`, n, id)
	}
	if err := tx.Commit(); err != nil {
		s.mergeBack(h)
		return 0
	}
	s.metaMu.Lock()
	for id, n := range h {
		if m := s.metas[id]; m != nil {
			m.useCount += n
		}
	}
	s.metaMu.Unlock()
	// 访问次数只影响重要性的一小部分，不清缓存
	return len(h)
}

func (s *Store) mergeBack(h map[int64]int) {
	s.hitsMu.Lock()
	for k, v := range h {
		s.hits[k] += v
	}
	s.hitsMu.Unlock()
}

const foldJaccard = 0.6

// shingles：文本前 300 字的相邻字对（编码成整数、排好序去重），近似重复判断用。
func shingles(text string) []uint64 {
	out := make([]uint64, 0, 300)
	var prev rune = -1
	n := 0
	for _, r := range text {
		if n >= 300 {
			break
		}
		n++
		r = unicode.ToLower(r)
		if unicode.IsSpace(r) {
			prev = -1
			continue
		}
		if prev >= 0 {
			out = append(out, uint64(prev)<<32|uint64(r))
		}
		prev = r
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	k := 0
	for i, v := range out {
		if i == 0 || v != out[k-1] {
			out[k] = v
			k++
		}
	}
	return out[:k]
}

// jaccard：两个排好序的集合，归并求交。
func jaccard(a, b []uint64) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	i, j, inter := 0, 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			inter++
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// termVariants：一个检索词的所有写法。词本身是某组的成员 → 整组；
// 中文串里包含某个别名（「英伟达财报」里的「英伟达」）→ 把那一段换成组里的每个写法。
func (s *Store) termVariants(t string) []string {
	if vs := s.Expand(t); len(vs) > 1 {
		return vs
	}
	rs := []rune(t)
	if len(rs) < 3 || !isCJK(rs[0]) {
		return []string{t}
	}
	s.aliasMu.RLock()
	best := ""
	for name := range s.aliasOf {
		if utf8.RuneCountInString(name) >= 2 && utf8.RuneCountInString(name) > utf8.RuneCountInString(best) && strings.Contains(t, name) {
			best = name
		}
	}
	s.aliasMu.RUnlock()
	if best == "" {
		return []string{t}
	}
	out := []string{t}
	for _, v := range s.Expand(best)[1:] {
		out = append(out, strings.Replace(t, best, " "+v+" ", 1))
		if len(out) >= 8 {
			break
		}
	}
	return out
}

// termExpr：一个写法 → FTS 表达式（中文二元组 AND，西文词前缀或整词）。
func termExpr(v string, prefix bool) string {
	var parts []string
	for _, tk := range splitTokens(v) {
		if !tk.cjk {
			if prefix {
				parts = append(parts, ftsQuote(tk.text)+"*")
			} else {
				parts = append(parts, ftsQuote(tk.text))
			}
			continue
		}
		rs := []rune(tk.text)
		for i := 0; i+1 < len(rs); i++ {
			parts = append(parts, ftsQuote(string(rs[i:i+2])))
		}
	}
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	}
	return "(" + strings.Join(parts, " AND ") + ")"
}
