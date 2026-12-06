package prometheus

import "testing"

func TestParseInstant(t *testing.T) {
	cases := []struct {
		raw  string
		want float64
		ok   bool
	}{
		{`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1700000000,"0.025"]}]}}`, 0.025, true},
		{`{"status":"success","data":{"resultType":"vector","result":[]}}`, 0, false},
		{`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1700000000,"NaN"]}]}}`, 0, false},
		{`{"status":"success","data":{"resultType":"scalar","result":[1700000000,"3"]}}`, 3, true},
	}
	for _, c := range cases {
		got, ok, err := parseInstant([]byte(c.raw))
		if err != nil || ok != c.ok || got != c.want {
			t.Errorf("%s: got %v %v %v", c.raw, got, ok, err)
		}
	}
	if _, _, err := parseInstant([]byte(`{"status":"error","error":"bad query"}`)); err == nil {
		t.Fatal("query error not reported")
	}
}
