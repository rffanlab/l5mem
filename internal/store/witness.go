package store

// 三人成虎 + 官方裁定。
//
// 每条记忆可以有若干「证人」（witnesses）：说过这件事的独立来源。来源按网站（x.com / 微博 / 抖音等按账号）算，
// 同一个网站说十遍也只算一个。
//
//   - 写入时带上来源（AddInput.Witnesses，source 字段本身也算一个）；内容相同的再写一次，来源合并进去
//   - 写入事实时会找近似重复的旧事实（同一件事换了个说法、别的智能体也写了一条）：双方互相作证
//   - 新值取代旧值时，旧值的证人带过来（同一件事有了新进展，说过它的来源还算数）
//   - 独立来源达到 L5_TIGER_N 个（默认 3，三人成虎）：自动记为「已核实」，核实人写「三人成虎」
//
// 官方裁定（rulings）凌驾于来源个数之上：
//   - confirmed（官方证实）：已核实，以后再多来源反对也不动
//   - denied（官方辟谣）：撤回（valid_to），之后再多来源说同一件事也不会被核实；
//     以后写进来的近似重复条目，一进来就撤回，原因写「官方已辟谣 #id」
//
// 每条记忆的可信度（Entry.Credibility）由这两样算出来，检索结果、get 都带。

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const witnessSchema = `
CREATE TABLE IF NOT EXISTS witnesses(
  eid INTEGER NOT NULL,
  src TEXT NOT NULL,
  url TEXT NOT NULL DEFAULT '',
  caller TEXT NOT NULL DEFAULT '',
  official INTEGER NOT NULL DEFAULT 0,
  at_epoch INTEGER NOT NULL,
  PRIMARY KEY(eid, src)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS rulings(
  eid INTEGER PRIMARY KEY,
  ruling TEXT NOT NULL,
  by TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL DEFAULT '',
  at TEXT NOT NULL,
  at_epoch INTEGER NOT NULL
);
`

// TigerN：几个独立来源都这么说，就算成立。
func TigerN() int {
	if v, err := strconv.Atoi(os.Getenv("L5_TIGER_N")); err == nil && v >= 2 {
		return v
	}
	return 3
}

// 近似重复到什么程度算「同一件事」（相邻字对的 Jaccard）。比检索折叠（0.6）稍严。
func tigerJaccard() float64 { return envF("L5_TIGER_JACCARD", 0.62) }

const (
	RulingConfirmed = "confirmed"
	RulingDenied    = "denied"
)

// WitnessIn 一个说过这件事的来源。Source 可以是链接，也可以是名字（「36氪」）。
type WitnessIn struct {
	Source   string `json:"source"`
	URL      string `json:"url,omitempty"`
	Official bool   `json:"official,omitempty"`
}

// UnmarshalJSON：既接受 {"source": …, "official": …}，也接受一个字符串（链接或名字）。
func (w *WitnessIn) UnmarshalJSON(b []byte) error {
	var str string
	if json.Unmarshal(b, &str) == nil {
		w.Source = str
		return nil
	}
	type plain WitnessIn
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*w = WitnessIn(p)
	return nil
}

// Witness 记下来的证人。
type Witness struct {
	Src      string `json:"src"`
	URL      string `json:"url,omitempty"`
	Caller   string `json:"caller,omitempty"`
	Official bool   `json:"official,omitempty"`
	At       string `json:"at"`
}

// Ruling 官方裁定。
type Ruling struct {
	Ruling string `json:"ruling"`
	By     string `json:"by,omitempty"`
	Note   string `json:"note,omitempty"`
	URL    string `json:"url,omitempty"`
	At     string `json:"at"`
}

// Credibility 可信度（派生）。
type Credibility struct {
	Level    string `json:"level"` // official_confirmed / official_denied / corroborated / two / single / none
	Label    string `json:"label"`
	Sources  int    `json:"sources"`
	Official int    `json:"official_sources,omitempty"`
	Ruling   string `json:"ruling,omitempty"`
	Note     string `json:"note,omitempty"`
}

var privateHost = []string{"localhost", "127.", "10.", "192.168.", "172.16.", "172.17.", "172.18.", "172.19.", "172.2", "172.30.", "172.31."}

// 按账号算独立来源的平台
var perAccount = map[string]bool{"x.com": true, "twitter.com": true, "weibo.com": true, "douyin.com": true,
	"bilibili.com": true, "space.bilibili.com": true, "youtube.com": true, "github.com": true, "reddit.com": true,
	"mp.weixin.qq.com": false, "zhihu.com": false, "medium.com": true, "substack.com": false, "threads.net": true}

// SourceKey 把来源归一成「独立来源」的键；内网地址、空值返回空（不算证人）。
func SourceKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		if strings.Contains(raw, ".") && !strings.ContainsAny(raw, " \t") && !strings.ContainsAny(raw, "，。") {
			raw = "https://" + raw
		} else {
			return "name:" + strings.ToLower(raw)
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	for _, p := range privateHost {
		if strings.HasPrefix(host, p) || host == strings.TrimSuffix(p, ".") {
			return ""
		}
	}
	for _, pre := range []string{"www.", "m.", "mobile.", "amp.", "news.", "en.", "cn."} {
		if strings.HasPrefix(host, pre) && strings.Count(host, ".") >= 2 {
			host = strings.TrimPrefix(host, pre)
			break
		}
	}
	if host == "twitter.com" {
		host = "x.com"
	}
	if subdomainOf(host, "substack.com") || subdomainOf(host, "medium.com") {
		return host // 每个作者一个子域
	}
	if perAccount[host] {
		seg := strings.Split(strings.Trim(u.Path, "/"), "/")[0]
		if host == "reddit.com" { // /r/<sub>
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(parts) >= 2 {
				seg = parts[0] + "/" + parts[1]
			}
		}
		if seg != "" {
			return host + "/" + strings.ToLower(seg)
		}
	}
	return host
}

func subdomainOf(h, d string) bool { return h != d && strings.HasSuffix(h, "."+d) }

// witnessesTx 记下证人（重复的忽略）。返回新增条数。
func witnessesTx(tx *sql.Tx, eid int64, ws []WitnessIn, caller string, t time.Time) (int, error) {
	n := 0
	for _, w := range ws {
		k := SourceKey(w.Source)
		u := w.URL
		if k == "" && w.URL != "" {
			k = SourceKey(w.URL)
		}
		if k == "" {
			continue
		}
		if u == "" && strings.Contains(w.Source, "://") {
			u = w.Source
		}
		r, err := tx.Exec(`INSERT INTO witnesses(eid,src,url,caller,official,at_epoch) VALUES(?,?,?,?,?,?)
			ON CONFLICT(eid,src) DO UPDATE SET official=max(official,excluded.official)`,
			eid, k, u, caller, boolInt(w.Official), t.Unix())
		if err != nil {
			return n, err
		}
		if c, _ := r.RowsAffected(); c > 0 {
			n++
		}
	}
	return n, nil
}

// copyWitnessesTx 把 from 的证人抄给 to（取代、互证时用）。
func copyWitnessesTx(tx *sql.Tx, from []int64, to int64) error {
	for _, f := range from {
		if f == to {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO witnesses(eid,src,url,caller,official,at_epoch)
			SELECT ?,src,url,caller,official,at_epoch FROM witnesses WHERE eid=?`, to, f); err != nil {
			return err
		}
	}
	return nil
}

func rulingTx(tx *sql.Tx, eid int64) string {
	var r string
	tx.QueryRow(`SELECT ruling FROM rulings WHERE eid=?`, eid).Scan(&r)
	return r
}

// settleTx 按证人个数和裁定，更新这一条的核实状态。返回做了什么（给日志 / 结果）。
func settleTx(tx *sql.Tx, eid int64, t time.Time) (string, error) {
	r := rulingTx(tx, eid)
	switch r {
	case RulingDenied:
		note, _ := json.Marshal(map[string]string{"retracted_reason": "官方辟谣", "retracted_by": "官方裁定", "retracted_at": fmtTime(t)})
		_, err := tx.Exec(`UPDATE entries SET valid_to=?, verified=0, meta=json_patch(meta, ?) WHERE id=? AND valid_to IS NULL`,
			t.Unix(), string(note), eid)
		return "denied", err
	case RulingConfirmed:
		var vol string
		tx.QueryRow(`SELECT volatility FROM entries WHERE id=?`, eid).Scan(&vol)
		_, err := tx.Exec(`UPDATE entries SET verified=1, last_verified_at=?, last_verified_epoch=?, last_verified_by='官方裁定',
			last_verified_note='官方证实', recheck_epoch=? WHERE id=? AND (verified=0 OR COALESCE(last_verified_by,'')<>'官方裁定')`,
			fmtTime(t), t.Unix(), recheckFor(vol, true, t), eid)
		return "confirmed", err
	}
	var n int
	tx.QueryRow(`SELECT count(*) FROM witnesses WHERE eid=?`, eid).Scan(&n)
	if n < TigerN() {
		return "", nil
	}
	var verified int
	var vol, by string
	if err := tx.QueryRow(`SELECT verified, volatility, COALESCE(last_verified_by,'') FROM entries WHERE id=?`, eid).
		Scan(&verified, &vol, &by); err != nil {
		return "", err
	}
	if verified == 1 && by != "" {
		return "", nil // 已经有人核过了
	}
	srcs := []string{}
	rows, err := tx.Query(`SELECT src FROM witnesses WHERE eid=? ORDER BY at_epoch LIMIT 6`, eid)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var s string
		rows.Scan(&s)
		srcs = append(srcs, strings.TrimPrefix(s, "name:"))
	}
	rows.Close()
	note := fmt.Sprintf("%d 个独立来源都这么说：%s", n, strings.Join(srcs, "、"))
	_, err = tx.Exec(`UPDATE entries SET verified=1, last_verified_at=?, last_verified_epoch=?, last_verified_by='三人成虎',
		last_verified_note=?, recheck_epoch=? WHERE id=?`, fmtTime(t), t.Unix(), note, recheckFor(vol, true, t), eid)
	return "corroborated", err
}

// nearFacts 找近似重复的有效事实（同一件事的另一种说法）：同主题，或正文相邻字对 Jaccard 达到门槛。
// 不持写锁调用（只读）。
func (s *Store) nearFacts(topic, body string, exclude int64) []int64 {
	q := strings.TrimSpace(topic)
	if q == "" {
		r := []rune(body)
		if len(r) > 40 {
			r = r[:40]
		}
		q = string(r)
	}
	// 带上已撤回的：官方辟谣过的条目是撤回状态，新来的同一件事要能认出来
	res, err := s.search(SearchOpts{Q: q, Kind: "fact", kinds: []string{"fact"}, Limit: 16, NoFold: true, History: true})
	if err != nil || res == nil {
		return nil
	}
	sig := shingles(topic + " " + body)
	text := topic + " " + body
	var out []int64
	for _, h := range res.Hits {
		if h.ID == exclude {
			continue
		}
		denied := h.Credibility != nil && h.Credibility.Ruling == RulingDenied
		if !h.Active && !denied { // 被取代、被普通撤回的不算
			continue
		}
		if jaccard(sig, shingles(h.Topic+" "+h.Body)) >= tigerJaccard() && SameClaim(text, h.Topic+" "+h.Body) {
			out = append(out, h.ID)
		}
	}
	return out
}

// 字面很像、意思相反的两句话不能互相作证：「GPT-6.2 推迟发布」和「GPT-6.2 发布」只差两个字。
var negRe = regexp.MustCompile(`推迟|延期|延后|跳票|否认|辟谣|不实|谣言|不会|没有|并未|未能|尚未|取消|暂停|叫停|撤回|下架|传闻|据传|或将|` +
	`(?i:delay|postpone|deny|denied|false|rumou?r|not\s)`)
var numRe = regexp.MustCompile(`\d+(?:\.\d+)?`)

// SameClaim：两段说的是不是同一件事的同一个说法（不是反话、数字对得上）。
func SameClaim(a, b string) bool {
	if negRe.MatchString(a) != negRe.MatchString(b) {
		return false
	}
	na, nb := numRe.FindAllString(a, -1), numRe.FindAllString(b, -1)
	if len(na) > 0 && len(nb) > 0 {
		sa := map[string]bool{}
		for _, x := range na {
			sa[x] = true
		}
		sb := map[string]bool{}
		for _, x := range nb {
			sb[x] = true
		}
		// 一边有、另一边没有的数字：两边都提到了数字却对不上，就不是同一个说法
		for x := range sa {
			if !sb[x] {
				return false
			}
		}
		for x := range sb {
			if !sa[x] {
				return false
			}
		}
	}
	return true
}

// AddWitnesses 给一条记忆补证人（又有来源说了这件事），够数了自动核实。
func (s *Store) AddWitnesses(id int64, ws []WitnessIn, caller string) (*Entry, string, error) {
	s.wmu.Lock()
	t := now()
	tx, err := s.db.Begin()
	if err != nil {
		s.wmu.Unlock()
		return nil, "", err
	}
	var x int64
	if err := tx.QueryRow(`SELECT id FROM entries WHERE id=?`, id).Scan(&x); err != nil {
		tx.Rollback()
		s.wmu.Unlock()
		return nil, "", ErrNotFound
	}
	if _, err := witnessesTx(tx, id, ws, caller, t); err != nil {
		tx.Rollback()
		s.wmu.Unlock()
		return nil, "", err
	}
	what, err := settleTx(tx, id, t)
	if err == nil {
		err = tx.Commit()
	} else {
		tx.Rollback()
	}
	s.wmu.Unlock()
	if err != nil {
		return nil, "", err
	}
	s.bump()
	s.refreshMetas(id)
	e, err := s.Get(id)
	return e, what, err
}

// inheritedRulingsTx 追溯原裁定带出的后续写入。普通检索只返回前 16 条，
// 且旧版 clear 可能已清掉根裁定，不能只靠当前的检索结果找这些记录。
func inheritedRulingsTx(tx *sql.Tx, ids []int64, previous string) ([]int64, error) {
	rows, err := tx.Query(`SELECT r.eid, r.note, e.topic, e.body, p.topic, p.body
 FROM rulings r JOIN entries e ON e.id=r.eid
 JOIN entries p ON p.id=CAST(substr(r.note,4) AS INTEGER)
 WHERE r.note LIKE '和 #% 是同一件事' AND r.ruling=?`, previous)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	children := map[int64][]int64{}
	for rows.Next() {
		var id, parent int64
		var note, topic, body, pt, pb string
		if err := rows.Scan(&id, &note, &topic, &body, &pt, &pb); err != nil {
			return nil, err
		}
		if _, err := fmt.Sscanf(note, "和 #%d 是同一件事", &parent); err == nil && note == fmt.Sprintf("和 #%d 是同一件事", parent) {
			// 备注也可能由用户填写，只有确为相同说法才沿这条关系继续。
			a, b := topic+" "+body, pt+" "+pb
			if SameClaim(a, b) && jaccard(shingles(a), shingles(b)) >= tigerJaccard() {
				children[parent] = append(children[parent], id)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	seen := map[int64]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	for i := 0; i < len(ids); i++ {
		for _, child := range children[ids[i]] {
			if !seen[child] {
				seen[child] = true
				ids = append(ids, child)
			}
		}
	}
	return ids, nil
}

// 只解除由官方辟谣造成的撤回。手动撤回、已取代的历史绝不能重新出现在检索里。
func reconsiderTx(tx *sql.Tx, id int64, clear bool, t time.Time) error {
	_, err := tx.Exec(`UPDATE entries SET valid_to=NULL,
 meta=json_remove(meta,'$.retracted_by','$.retracted_at','$.retracted_reason')
 WHERE id=? AND superseded_by IS NULL AND valid_to IS NOT NULL
 AND json_extract(meta,'$.retracted_by')='官方裁定' AND json_extract(meta,'$.retracted_reason')='官方辟谣'`, id)
	if err != nil || !clear {
		return err
	}
	var vol string
	if err = tx.QueryRow(`SELECT volatility FROM entries WHERE id=?`, id).Scan(&vol); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE entries SET verified=0,last_verified_by=NULL,last_verified_note=NULL,
 last_verified_at=NULL,last_verified_epoch=NULL,recheck_epoch=? WHERE id=? AND last_verified_by='官方裁定'`, recheckFor(vol, false, t), id)
	return err
}

// Rule 官方裁定：confirmed（证实）/ denied（辟谣）。裁定凌驾于来源个数之上。
// cascade=true：近似重复的其他事实（同一件事的别的说法）一起裁定。返回一起被裁定的条目。
func (s *Store) Rule(id int64, ruling, by, note, link string, cascade bool) ([]int64, error) {
	ruling = strings.ToLower(strings.TrimSpace(ruling))
	switch ruling {
	case "confirm", "confirmed", "证实", "肯定", "true":
		ruling = RulingConfirmed
	case "deny", "denied", "辟谣", "否认", "false":
		ruling = RulingDenied
	case "clear", "撤销", "":
		ruling = ""
	default:
		return nil, fmt.Errorf("裁定只能是 confirmed（官方证实）/ denied（官方辟谣）/ clear（撤销裁定）")
	}
	e, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	ids := []int64{id}
	if cascade {
		ids = append(ids, s.nearFacts(e.Topic, e.Body, id)...)
	}
	s.wmu.Lock()
	t := now()
	tx, err := s.db.Begin()
	if err != nil {
		s.wmu.Unlock()
		return nil, err
	}
	if cascade {
		// 撤销只影响同类裁定，不抹掉另有证据的独立反向裁定。
		old := rulingTx(tx, id)
		if old == "" && !e.Active && e.SupersededBy == nil {
			// 旧版可能只清掉裁定，漏了恢复有效时间。
			var official bool
			err = tx.QueryRow(`SELECT COALESCE(json_extract(meta,'$.retracted_by')='官方裁定' AND json_extract(meta,'$.retracted_reason')='官方辟谣',0) FROM entries WHERE id=?`, id).Scan(&official)
			if err != nil {
				tx.Rollback()
				s.wmu.Unlock()
				return nil, err
			}
			if official {
				old = RulingDenied
			}
		}
		if ruling == "" {
			keep := ids[:1]
			for _, other := range ids[1:] {
				if old != "" && rulingTx(tx, other) == old {
					keep = append(keep, other)
				}
			}
			ids = keep
		}
		if old != "" && old != ruling {
			ids, err = inheritedRulingsTx(tx, ids, old)
			if err != nil {
				tx.Rollback()
				s.wmu.Unlock()
				return nil, err
			}
		}
	}
	for _, x := range ids {
		if ruling == "" {
			_, err = tx.Exec(`DELETE FROM rulings WHERE eid=?`, x)
		} else {
			_, err = tx.Exec(`INSERT INTO rulings(eid,ruling,by,note,url,at,at_epoch) VALUES(?,?,?,?,?,?,?)
				ON CONFLICT(eid) DO UPDATE SET ruling=excluded.ruling, by=excluded.by, note=excluded.note, url=excluded.url,
				at=excluded.at, at_epoch=excluded.at_epoch`, x, ruling, by, note, link, fmtTime(t), t.Unix())
		}
		if err == nil && ruling != RulingDenied {
			err = reconsiderTx(tx, x, ruling == "", t)
		}
		if err == nil {
			_, err = settleTx(tx, x, t)
		}
		if err != nil {
			break
		}
	}
	if err == nil {
		err = tx.Commit()
	} else {
		tx.Rollback()
	}
	s.wmu.Unlock()
	if err != nil {
		return nil, err
	}
	s.bump()
	s.refreshMetas(ids...)
	return ids, nil
}

// Witnesses 一条记忆的证人和裁定。
func (s *Store) Witnesses(id int64) ([]Witness, *Ruling, error) {
	rows, err := s.db.Query(`SELECT src,url,caller,official,at_epoch FROM witnesses WHERE eid=? ORDER BY at_epoch`, id)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := []Witness{}
	for rows.Next() {
		var w Witness
		var off int
		var at int64
		rows.Scan(&w.Src, &w.URL, &w.Caller, &off, &at)
		w.Src = strings.TrimPrefix(w.Src, "name:")
		w.Official = off == 1
		w.At = fmtTime(time.Unix(at, 0))
		out = append(out, w)
	}
	var r Ruling
	if err := s.db.QueryRow(`SELECT ruling,by,note,url,at FROM rulings WHERE eid=?`, id).Scan(&r.Ruling, &r.By, &r.Note, &r.URL, &r.At); err != nil {
		return out, nil, nil
	}
	return out, &r, nil
}

// attachCred 批量算可信度。
func (s *Store) attachCred(es ...*Entry) {
	if len(es) == 0 {
		return
	}
	ph := make([]string, 0, len(es))
	args := make([]any, 0, len(es))
	by := map[int64]*Entry{}
	for _, e := range es {
		if e == nil {
			continue
		}
		by[e.ID] = e
		ph = append(ph, "?")
		args = append(args, e.ID)
	}
	if len(ph) == 0 {
		return
	}
	in := strings.Join(ph, ",")
	cnt := map[int64][2]int{}
	if rows, err := s.db.Query(`SELECT eid, count(*), sum(official) FROM witnesses WHERE eid IN (`+in+`) GROUP BY eid`, args...); err == nil {
		for rows.Next() {
			var id int64
			var n, off int
			rows.Scan(&id, &n, &off)
			cnt[id] = [2]int{n, off}
		}
		rows.Close()
	}
	rul := map[int64][2]string{}
	if rows, err := s.db.Query(`SELECT eid, ruling, note FROM rulings WHERE eid IN (`+in+`)`, args...); err == nil {
		for rows.Next() {
			var id int64
			var r, n string
			rows.Scan(&id, &r, &n)
			rul[id] = [2]string{r, n}
		}
		rows.Close()
	}
	for id, e := range by {
		c := &Credibility{Sources: cnt[id][0], Official: cnt[id][1]}
		if r, ok := rul[id]; ok {
			c.Ruling, c.Note = r[0], r[1]
		}
		switch {
		case c.Ruling == RulingDenied:
			c.Level, c.Label = "official_denied", "官方辟谣"
		case c.Ruling == RulingConfirmed:
			c.Level, c.Label = "official_confirmed", "官方证实"
		case c.Sources >= TigerN():
			c.Level, c.Label = "corroborated", fmt.Sprintf("%d 个来源证实", c.Sources)
		case c.Sources == 2:
			c.Level, c.Label = "two", "两个来源"
		case c.Sources == 1:
			c.Level, c.Label = "single", "单一来源"
		default:
			c.Level, c.Label = "none", "没有来源"
		}
		if c.Level != "official_confirmed" && c.Level != "official_denied" && c.Official > 0 {
			c.Label += "（含官方）"
		}
		e.Credibility = c
	}
}

// TigerStats 统计（stats 用）。
func (s *Store) TigerStats() map[string]int {
	out := map[string]int{}
	var a, b, c int
	s.db.QueryRow(`SELECT count(*) FROM rulings WHERE ruling='confirmed'`).Scan(&a)
	s.db.QueryRow(`SELECT count(*) FROM rulings WHERE ruling='denied'`).Scan(&b)
	s.db.QueryRow(`SELECT count(*) FROM entries WHERE last_verified_by='三人成虎'`).Scan(&c)
	out["official_confirmed"], out["official_denied"], out["corroborated"] = a, b, c
	return out
}
