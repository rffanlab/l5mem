package server

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSearchNewParams(t *testing.T) {
	s := newSrv(t)
	h := s.mux
	add := func(body string) {
		r := httptest.NewRequest("POST", "/api/v1/add", strings.NewReader(body))
		r.Header.Set("X-L5-Token", "secret")
		r.Header.Set("X-L5-Caller", "claude-code")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("add %d %s", w.Code, w.Body.String())
		}
	}
	add(`{"kind":"judgment","topic":"AI 写代码","body":"用户认为 vibe coding 上生产前必须有人 review"}`)
	add(`{"kind":"fact","topic":"新闻","body":"某公司发布 AI 写代码工具","unverified":true}`)
	get := func(qs string) map[string]any {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/search?"+qs, nil))
		var m map[string]any
		json.Unmarshal(w.Body.Bytes(), &m)
		if w.Code != 200 {
			t.Fatalf("%s → %d %s", qs, w.Code, w.Body.String())
		}
		return m
	}
	m := get("q=" + url.QueryEscape("vibe coding review") + "&kind=opinion&min_rel=0.3")
	hits := m["hits"].([]any)
	if len(hits) != 1 || hits[0].(map[string]any)["relevance"].(float64) < 0.3 {
		t.Fatalf("opinion+min_rel：%v", m)
	}
	m = get("q=" + url.QueryEscape("AI 写代码") + "&kind=principle,judgment,decision,lesson&verified=only&exclude_writer=hermes")
	if len(m["hits"].([]any)) != 1 {
		t.Fatalf("多类型：%v", m)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/msearch", strings.NewReader(`{"queries":[{"q":"vibe coding","kind":"opinion","min_rel":0.3},{"q":"写代码 工具","kind":"fact"},{"q":"x","kind":"bogus"}]}`)))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"results"`) || !strings.Contains(w.Body.String(), "不认识的类型") {
		t.Fatalf("msearch %d %s", w.Code, w.Body.String())
	}
	t.Log(w.Body.String()[:200])
}

func TestLegacySearchThreshold(t *testing.T) {
	h := newSrv(t).mux
	for _, v := range []string{`"0.3"`, `0.3`, `0`, `1`, `"NaN"`, `-1`, `1.01`} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/search", strings.NewReader(`{"q":"hello","min_rel":`+v+`}`)))
		valid := v == `"0.3"` || v == "0.3" || v == "0" || v == "1"
		if (w.Code == 200) != valid {
			t.Errorf("min_rel=%s status=%d", v, w.Code)
		}
	}
}
