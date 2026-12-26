package store

import (
	"bytes"
	"testing"
)

func TestSourceKey(t *testing.T) {
	cases := map[string]string{
		"https://www.36kr.com/p/123":                "36kr.com",
		"https://36kr.com/p/456":                    "36kr.com",
		"https://x.com/OpenAI/status/1":             "x.com/openai",
		"https://twitter.com/openai/status/2":       "x.com/openai",
		"https://x.com/sama/status/3":               "x.com/sama",
		"http://192.168.1.158:9100/admin/core/1":    "",
		"36氪":                                       "name:36氪",
		"openai.com":                                "openai.com",
		"https://www.reddit.com/r/LocalLLaMA/c/abc": "reddit.com/r/localllama",
		"": "",
	}
	for in, want := range cases {
		if got := SourceKey(in); got != want {
			t.Errorf("SourceKey(%q) = %q，应当是 %q", in, got, want)
		}
	}
}

func TestThreeMakeATiger(t *testing.T) {
	s := newTest(t)
	body := "据报道，某公司将在下月发布新一代芯片 X9，采用 2 纳米工艺"
	r, err := s.Add(AddInput{Kind: "fact", Topic: "X9 芯片", Body: body, Unverified: true,
		Source: "https://www.36kr.com/p/1", Caller: "ic"})
	if err != nil {
		t.Fatal(err)
	}
	e, _ := s.Get(r.ID)
	if e.Verified || e.Credibility.Level != "single" {
		t.Fatalf("一个来源不该核实：%+v %+v", e.Verified, e.Credibility)
	}
	// 同一网站再说一遍不算
	s.AddWitnesses(r.ID, []WitnessIn{{Source: "https://36kr.com/p/2"}}, "ic")
	e, _ = s.Get(r.ID)
	if e.Credibility.Sources != 1 {
		t.Fatalf("同一网站不该算两个来源：%+v", e.Credibility)
	}
	s.AddWitnesses(r.ID, []WitnessIn{{Source: "https://www.ithome.com/0/1.htm"}}, "ic")
	e, _ = s.Get(r.ID)
	if e.Verified || e.Credibility.Level != "two" {
		t.Fatalf("两个来源还不该核实：%+v", e.Credibility)
	}
	_, what, _ := s.AddWitnesses(r.ID, []WitnessIn{{Source: "https://x.com/someone/status/9"}}, "ic")
	e, _ = s.Get(r.ID)
	if !e.Verified || what != "corroborated" || e.LastVerifiedBy != "三人成虎" || e.Credibility.Level != "corroborated" {
		t.Fatalf("三个独立来源应当自动核实：%v %+v %s", what, e.Credibility, e.LastVerifiedBy)
	}
}

func TestNearDuplicatesCorroborate(t *testing.T) {
	s := newTest(t)
	a := mustAdd(t, s, AddInput{Kind: "fact", Topic: "X9 芯片", Body: "某公司下月发布新一代芯片 X9，采用 2 纳米工艺", Unverified: true,
		Source: "https://www.36kr.com/p/1", Caller: "ic"})
	b := mustAdd(t, s, AddInput{Kind: "fact", Topic: "X9 芯片", Body: "某公司下月发布新一代芯片 X9，采用 2 纳米工艺。", Unverified: true,
		Source: "https://www.ithome.com/0/1.htm", Caller: "baize"})
	r, err := s.Add(AddInput{Kind: "fact", Topic: "X9 芯片", Body: "消息称某公司下月发布新一代芯片 X9，采用 2 纳米工艺", Unverified: true,
		Source: "https://www.ifanr.com/1", Caller: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Corroborates) < 2 {
		t.Fatalf("应当认出和 #%d #%d 是同一件事：%+v", a, b, r)
	}
	for _, id := range []int64{a, b, r.ID} {
		e, _ := s.Get(id)
		if !e.Verified || e.Credibility.Sources != 3 {
			t.Fatalf("#%d 应当三个来源、已核实：%+v %v", id, e.Credibility, e.Verified)
		}
	}
}

func TestOppositeClaimsDoNotCorroborate(t *testing.T) {
	s := newTest(t)
	mustAdd(t, s, AddInput{Kind: "fact", Topic: "GPT-6.2", Body: "OpenAI 发布 GPT-6.2 Astra", Source: "https://a.com/1", Unverified: true})
	r, _ := s.Add(AddInput{Kind: "fact", Topic: "GPT-6.2", Body: "OpenAI 推迟发布 GPT-6.2 Astra", Source: "https://b.com/1", Unverified: true})
	if len(r.Corroborates) != 0 {
		t.Fatalf("反话不能互相作证：%+v", r)
	}
	r, _ = s.Add(AddInput{Kind: "fact", Topic: "GPT-6.2", Body: "OpenAI 发布 GPT-6.3 Astra", Source: "https://c.com/1", Unverified: true})
	if len(r.Corroborates) != 0 {
		t.Fatalf("版本号对不上不能互相作证：%+v", r)
	}
	if !SameClaim("X9 采用 2 纳米", "X9 用的是 2 纳米工艺") || SameClaim("X9 采用 2 纳米", "X9 采用 3 纳米") {
		t.Fatal("SameClaim 数字判断不对")
	}
}

func TestOfficialOverrides(t *testing.T) {
	s := newTest(t)
	body := "传闻某公司下月发布 X9 芯片"
	r, _ := s.Add(AddInput{Kind: "fact", Topic: "X9", Body: body, Unverified: true, Source: "https://a.com/1",
		Witnesses: []WitnessIn{{Source: "https://b.com/1"}, {Source: "https://c.com/1"}, {Source: "https://d.com/1"}}})
	e, _ := s.Get(r.ID)
	if !e.Verified {
		t.Fatal("四个来源应当核实")
	}
	// 官方辟谣：撤回，再多来源也翻不了
	if _, err := s.Rule(r.ID, "denied", "ic", "官方声明不实", "https://x9corp.com/statement", true); err != nil {
		t.Fatal(err)
	}
	e, _ = s.Get(r.ID)
	if e.Active || e.Verified || e.Credibility.Level != "official_denied" {
		t.Fatalf("辟谣后应当撤回、未核实：active=%v verified=%v %+v", e.Active, e.Verified, e.Credibility)
	}
	s.AddWitnesses(r.ID, []WitnessIn{{Source: "https://e.com/1"}, {Source: "https://f.com/1"}}, "ic")
	e, _ = s.Get(r.ID)
	if e.Verified {
		t.Fatal("辟谣过的，再多来源也不能核实")
	}
	// 之后再有人写同一件事：一进来就撤回
	r2, _ := s.Add(AddInput{Kind: "fact", Topic: "X9", Body: "传闻某公司下月发布 X9 芯片。", Unverified: true, Source: "https://g.com/1"})
	if r2.Settled != "denied" {
		t.Fatalf("同一件事官方辟谣过，新写的应当直接撤回：%+v", r2)
	}
	e2, _ := s.Get(r2.ID)
	if e2.Active {
		t.Fatal("应当已撤回")
	}

	// 官方证实：一个来源也算定论
	r3, _ := s.Add(AddInput{Kind: "fact", Topic: "Y1", Body: "某公司正式发布 Y1 手机", Source: "https://y1corp.com/news", Ruling: "confirmed",
		Unverified: true})
	e3, _ := s.Get(r3.ID)
	if !e3.Verified || e3.Credibility.Level != "official_confirmed" {
		t.Fatalf("官方说法应当是官方证实：%+v", e3.Credibility)
	}
}

func TestSupersedeCarriesWitnesses(t *testing.T) {
	s := newTest(t)
	a := mustAdd(t, s, AddInput{Kind: "fact", Topic: "事件 1", Body: "第一版", Unverified: true,
		Witnesses: []WitnessIn{{Source: "https://a.com"}, {Source: "https://b.com"}}})
	r, _ := s.Add(AddInput{Kind: "fact", Topic: "事件 1", Body: "第二版，有新进展", Unverified: true, Supersedes: []int64{a},
		Source: "https://c.com/x"})
	e, _ := s.Get(r.ID)
	if e.Credibility.Sources != 3 || !e.Verified {
		t.Fatalf("取代时应当带上旧值的来源：%+v", e.Credibility)
	}
}

func TestExportImportKeepsWitnesses(t *testing.T) {
	s := newTest(t)
	r, _ := s.Add(AddInput{Kind: "fact", Topic: "Z", Body: "某事", Unverified: true,
		Witnesses: []WitnessIn{{Source: "https://a.com"}, {Source: "https://b.com"}}})
	s.Rule(r.ID, "confirmed", "ic", "官网", "https://z.com", false)
	var buf bytes.Buffer
	if _, _, err := s.Export(&buf); err != nil {
		t.Fatal(err)
	}
	s2 := newTest(t)
	if _, err := s2.Import(&buf); err != nil {
		t.Fatal(err)
	}
	e, _ := s2.Get(r.ID)
	if e.Credibility.Sources != 2 || e.Credibility.Level != "official_confirmed" {
		t.Fatalf("导出导入应当保留来源和裁定：%+v", e.Credibility)
	}
}
