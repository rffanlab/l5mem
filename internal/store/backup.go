package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// 备份只接受这里列出的表、列。任务按原始时间戳和租约保存，不能用展示用的 Task 重建。
type backupTable struct {
	name, columns, order string
}

var backupTables = []backupTable{
	{"tag_links", "a,b,rel,caller,created_epoch", "a,b,rel"},
	{"tasks", "id,title,body,payload,tags,creator,assignee,dedupe_key,priority,status,claimed_by,claimed_epoch,lease_epoch,attempts,max_attempts,result,error,created_epoch,updated_epoch,expires_epoch,done_epoch", "id"},
	{"tag_daily", "tag,day,uses", "tag,day"},
}

type backupRow struct {
	Table string          `json:"l5_table"`
	Data  json.RawMessage `json:"row"`
}

// SELECT 和 INSERT 使用同一份列清单。JSON 由 SQLite 直接解码，保留整数精度和 NULL。
func exportTables(tx *sql.Tx, enc *json.Encoder) error {
	for _, table := range backupTables {
		var pairs []string
		for _, c := range strings.Split(table.columns, ",") {
			pairs = append(pairs, "'"+c+"',"+c)
		}
		rows, err := tx.Query("SELECT json_object(" + strings.Join(pairs, ",") + ") FROM " + table.name + " ORDER BY " + table.order)
		if err != nil {
			return err
		}
		for rows.Next() {
			var data string
			if err := rows.Scan(&data); err != nil {
				rows.Close()
				return err
			}
			if err := enc.Encode(backupRow{table.name, json.RawMessage(data)}); err != nil {
				rows.Close()
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

func importTables(tx *sql.Tx, data []backupRow, report *ImportReport) error {
	stmts := map[string]*sql.Stmt{}
	for _, table := range backupTables {
		var expr []string
		for _, c := range strings.Split(table.columns, ",") {
			expr = append(expr, "json_extract(?1,'$."+c+"')")
		}
		q := "INSERT INTO " + table.name + "(" + table.columns + ") VALUES(" + strings.Join(expr, ",") + ") ON CONFLICT DO NOTHING"
		st, err := tx.Prepare(q)
		if err != nil {
			return err
		}
		defer st.Close()
		stmts[table.name] = st
	}
	for _, r := range data {
		st := stmts[r.Table]
		if st == nil {
			return fmt.Errorf("不认识的备份表 %q", r.Table)
		}
		if r.Table == "tasks" {
			var key struct {
				ID int64 `json:"id"`
			}
			if json.Unmarshal(r.Data, &key) != nil || key.ID <= 0 {
				return fmt.Errorf("任务缺少有效编号")
			}
		}
		res, err := st.Exec(string(r.Data))
		if err != nil {
			return fmt.Errorf("恢复 %s 失败：%w", r.Table, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if report.Restored == nil {
			report.Restored = map[string]int{}
		}
		report.Restored[r.Table] += int(n)
	}
	return nil
}
