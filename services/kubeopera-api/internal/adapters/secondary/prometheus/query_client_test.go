package prometheus

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseRangeSkipsNaNAndReadsFirstSeries(t *testing.T) {
	body := `{"status":"success","data":{"resultType":"matrix","result":[
		{"metric":{},"values":[[1700000000,"1.5"],[1700000060,"NaN"],[1700000120,"+Inf"],[1700000180,"2"]]}]}}`
	got, err := parseRange(200, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1700000000] != 1.5 || got[1700000180] != 2 {
		t.Fatalf("got %v", got)
	}
}

func TestParseRangeReportsPrometheusErrors(t *testing.T) {
	if _, err := parseRange(400, []byte(`{"status":"error","errorType":"bad_data","error":"parse error"}`)); err == nil {
		t.Fatal("want an error")
	}
	got, err := parseRange(200, []byte(`{"status":"success","data":{"resultType":"matrix","result":[]}}`))
	if err != nil || len(got) != 0 {
		t.Fatalf("empty result: %v %v", got, err)
	}
}

func TestQueryRangeSendsTheQuery(t *testing.T) {
	var gotQuery, gotStep string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotQuery, gotStep = r.Form.Get("query"), r.Form.Get("step")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[{"values":[[1700000000,"3"]]}]}}`))
	}))
	defer srv.Close()
	got, err := NewQueryClient(srv.URL+"/").QueryRange(context.Background(), `sum(up{namespace="a"})`,
		time.Unix(1700000000, 0), time.Unix(1700003600, 0), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != `sum(up{namespace="a"})` || gotStep != "60" || got[1700000000] != 3 {
		t.Fatalf("query=%q step=%q got=%v", gotQuery, gotStep, got)
	}
}

func TestQueryVectorAndRangeSeriesReturnEverySeries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/api/v1/query":
			if r.Form.Get("time") != "1700000000" {
				t.Errorf("time = %s", r.Form.Get("time"))
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"vns":"shop"},"value":[1700000000,"2.5"]},
				{"metric":{"vns":"blog"},"value":[1700000000,"NaN"]}]}}`))
		case "/api/v1/query_range":
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[
				{"metric":{"vns":"shop"},"values":[[1700000000,"1"]]},
				{"metric":{"vns":"blog"},"values":[[1700000000,"3"],[1700000060,"Inf"]]}]}}`))
		}
	}))
	defer srv.Close()
	c := NewQueryClient(srv.URL)
	vec, err := c.QueryVector(context.Background(), "q", time.Unix(1700000000, 0))
	if err != nil || len(vec) != 1 || vec[0].Labels["vns"] != "shop" || vec[0].Value != 2.5 {
		t.Fatalf("vector: %+v %v", vec, err)
	}
	series, err := c.QueryRangeSeries(context.Background(), "q", time.Unix(1700000000, 0), time.Unix(1700000060, 0), time.Minute)
	if err != nil || len(series) != 2 || series[1].Labels["vns"] != "blog" || len(series[1].Values) != 1 {
		t.Fatalf("series: %+v %v", series, err)
	}
}
