package store

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestReconsiderDenial(t *testing.T) {
	for _, action := range []string{"clear", "confirmed"} {
		t.Run(action, func(t *testing.T) {
			s := newTest(t)
			in := AddInput{Kind: "fact", Topic: "星云芯片", Body: "星云公司将在本月发布新型芯片", Unverified: true, Meta: []byte(`{"keep":1}`)}
			a := mustAdd(t, s, in)
			if _, err := s.Rule(a, "denied", "ic", "误判", "https://example.org", true); err != nil {
				t.Fatal(err)
			}
			in.Body += "。"
			b := mustAdd(t, s, in)
			for _, id := range []int64{a, b} {
				e, _ := s.Get(id)
				if e.Active {
					t.Fatal("未撤回", id)
				}
			}
			opts := SearchOpts{Q: "星云芯片", NoFold: true}
			if r, err := s.Search(opts); err != nil || len(r.Hits) != 0 {
				t.Fatal(r, err)
			}
			if _, err := s.Rule(a, action, "ic", "更正", "https://example.org", true); err != nil {
				t.Fatal(err)
			}
			for _, id := range []int64{a, b} {
				e, _ := s.Get(id)
				if !e.Active || e.Verified != (action == "confirmed") || strings.Contains(string(e.Meta), "retracted_") || !strings.Contains(string(e.Meta), "keep") {
					t.Errorf("更正后状态错误 %+v", e)
				}
			}
			if r, err := s.Search(opts); err != nil || len(r.Hits) != 2 {
				t.Fatal("应检索出两条", r, err)
			}
			if _, err := s.Rule(a, "clear", "ic", "", "", false); err != nil {
				t.Fatal(err)
			}
			e, _ := s.Get(a)
			if e.Verified || e.LastVerifiedBy == "官方裁定" {
				t.Fatal("撤销后不应保留官方核实")
			}
		})
	}
}
func TestRulingPreservesHistory(t *testing.T) {
	s := newTest(t)
	a := mustAdd(t, s, AddInput{Topic: "人工", Body: "人工撤回"})
	if err := s.Retract(a, "编辑删除", "editor"); err != nil {
		t.Fatal(err)
	}
	b := mustAdd(t, s, AddInput{Topic: "旧版", Body: "旧消息"})
	for _, id := range []int64{a, b} {
		if _, err := s.Rule(id, "denied", "ic", "", "", false); err != nil {
			t.Fatal(err)
		}
	}
	mustAdd(t, s, AddInput{Topic: "新版", Body: "新消息", Supersedes: []int64{b}})
	for _, id := range []int64{a, b} {
		if _, err := s.Rule(id, "confirmed", "ic", "", "", true); err != nil {
			t.Fatal(err)
		}
		e, _ := s.Get(id)
		if e.Active || e.ValidTo == nil {
			t.Fatal("错误恢复历史", id)
		}
	}
}
func TestBackupAuxiliaryData(t *testing.T) {
	s := newTest(t)
	if _, err := s.AddTagLink("石英", "矿物", "is_a", "ic"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTask(TaskInput{Title: "查证", Payload: []byte(`{"id":123}`), Key: "day1", Assignee: "bot", Tags: []string{"石英"}}, "ic"); err != nil {
		t.Fatal(err)
	}
	got, err := s.ClaimTasks(ClaimOpts{Worker: "bot"})
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	mustAdd(t, s, AddInput{Topic: "石英", Body: "石英是一种矿物", Tags: []string{"石英"}})
	var buf bytes.Buffer
	if _, _, err := s.Export(&buf); err != nil {
		t.Fatal(err)
	}
	dst := newTest(t)
	for i := 0; i < 2; i++ {
		rep, err := dst.Import(bytes.NewReader(buf.Bytes()))
		if err != nil || !rep.Verified {
			t.Fatal(rep, err)
		}
		task, err := dst.GetTask(got[0].ID)
		if err != nil || !reflect.DeepEqual(got[0], task) {
			t.Errorf("任务丢失 %+v %v", task, err)
		}
		if links, err := dst.TagLinks("石英", 10); err != nil || len(links) != 1 {
			t.Error("标签关系丢失", links, err)
		}
		var uses float64
		if err := dst.db.QueryRow("SELECT sum(uses) FROM tag_daily WHERE tag='石英'").Scan(&uses); err != nil || uses != useWrite {
			t.Error("心头记录错误", uses, err)
		}
	}
}

func TestLegacyBackupAndInvalidAuxiliaryRow(t *testing.T) {
	s := newTest(t)
	const legacy = `{"id":71,"topic":"松树","body":"松树是一种植物","kind":"fact"}
{"names":["pine","松树"],"alias_group":"松树"}
`
	if _, err := s.Import(strings.NewReader(legacy + `{"l5_table":"tasks","row":{"id":7}}`)); err == nil {
		t.Fatal("损坏的任务不应静默跳过")
	}
	if _, err := s.Get(71); err == nil {
		t.Fatal("恢复失败仍写入了部分备份")
	}
	rep, err := s.Import(strings.NewReader(legacy))
	if err != nil || !rep.Verified || rep.Inserted != 1 || s.canon("pine") != "松树" {
		t.Fatal(rep, err)
	}
}
func TestRulingOnlyAndCorroboration(t *testing.T) {
	s := newTest(t)
	in := AddInput{Topic: "算法更新", Body: "星云发布算法更新，所有设备同步升级", Unverified: true, Witnesses: []WitnessIn{{Source: "a.com"}, {Source: "b.com"}, {Source: "c.com"}}}
	a := mustAdd(t, s, in)
	if _, err := s.Rule(a, "denied", "ic", "", "", true); err != nil {
		t.Fatal(err)
	}
	in.Body += "。"
	b := mustAdd(t, s, in)
	if _, err := s.Rule(a, "clear", "ic", "", "", false); err != nil {
		t.Fatal(err)
	}
	x, _ := s.Get(a)
	y, _ := s.Get(b)
	if !x.Active || !x.Verified || x.LastVerifiedBy != "三人成虎" || y.Active {
		t.Fatal(x, y)
	}
	if _, err := s.Rule(a, "clear", "ic", "", "", true); err != nil {
		t.Fatal(err)
	}
	y, _ = s.Get(b)
	if y.Active {
		t.Fatal("没有原裁定时不应撤掉其他条目的裁定")
	}
}
