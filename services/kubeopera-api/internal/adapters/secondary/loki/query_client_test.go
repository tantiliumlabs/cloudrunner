package loki

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

func TestQueryLogs(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[
			{"stream":{"pod":"a"},"values":[["1796927814709604245","one"],["x","bad"]]},
			{"stream":{"pod":"b"},"values":[["1796927809709961722","two"]]}]}}`))
	}))
	defer srv.Close()
	out, err := NewQueryClient(srv.URL+"/").QueryLogs(context.Background(), ports.LogQuery{
		LogQL: `{namespace="x"}`, Start: time.Unix(1, 5), End: time.Unix(2, 0), Limit: 7, Oldest: true})
	if err != nil || len(out) != 2 || out[0].TimeNS != 1796927814709604245 || out[0].Line != "one" || out[1].Labels["pod"] != "b" {
		t.Fatalf("%+v %v", out, err)
	}
	q := got.URL.Query()
	if got.URL.Path != "/loki/api/v1/query_range" || q.Get("query") != `{namespace="x"}` || q.Get("start") != "1000000005" ||
		q.Get("end") != "2000000000" || q.Get("limit") != "7" || q.Get("direction") != "forward" {
		t.Errorf("asked %s", got.URL)
	}
}

func TestQueryLogsFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "too many outstanding requests", http.StatusTooManyRequests)
	}))
	defer srv.Close()
	if _, err := NewQueryClient(srv.URL).QueryLogs(context.Background(), ports.LogQuery{}); err == nil || !strings.Contains(err.Error(), "too many outstanding") {
		t.Fatalf("got %v", err)
	}
}
