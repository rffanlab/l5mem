package agent

import (
	"encoding/json"
	"testing"
)

func TestSearchThreshold(t *testing.T) {
	tool := Find("memory_search")
	for _, raw := range []string{`{"q":"x","min_rel":0.3}`, `{"q":"x","min_rel":"0.3"}`} {
		args, err := tool.Args(json.RawMessage(raw))
		if err != nil || args["min_rel"] != 0.3 {
			t.Fatalf("expected numeric threshold: %#v, %v", args, err)
		}
	}
	for _, v := range []string{`"NaN"`, `"x"`, `true`, `-0.1`, `1.01`} {
		if _, err := tool.Args(json.RawMessage(`{"q":"x","min_rel":` + v + `}`)); err == nil {
			t.Errorf("accepted invalid threshold %s", v)
		}
	}
}
