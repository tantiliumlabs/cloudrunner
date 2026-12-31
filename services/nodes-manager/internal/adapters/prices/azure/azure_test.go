package azure

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

// The items have the shape the Retail Prices API returns, cut down.
const page1 = `{"Items":[
 {"unitPrice":0.192,"armSkuName":"Standard_D4s_v5","skuName":"D4s v5","productName":"Virtual Machines Dsv5 Series","unitOfMeasure":"1 Hour","type":"Consumption"},
 {"unitPrice":0.376,"armSkuName":"Standard_D4s_v5","skuName":"D4s v5","productName":"Virtual Machines Dsv5 Series Windows","unitOfMeasure":"1 Hour","type":"Consumption"},
 {"unitPrice":0.038,"armSkuName":"Standard_D4s_v5","skuName":"D4s v5 Low Priority","productName":"Virtual Machines Dsv5 Series","unitOfMeasure":"1 Hour","type":"Consumption"}],
 "NextPageLink":"%s"}`

const page2 = `{"Items":[
 {"unitPrice":0.0219,"armSkuName":"Standard_D4s_v5","skuName":"D4s v5 Spot","productName":"Virtual Machines Dsv5 Series","unitOfMeasure":"1 Hour","type":"Consumption"}],
 "NextPageLink":null}`

func server(t *testing.T, next func(base string) string) (*List, *[]string) {
	var queries []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		if r.URL.Query().Get("page") == "2" {
			fmt.Fprint(w, page2)
			return
		}
		fmt.Fprintf(w, page1, next(srv.URL+"/prices"))
	}))
	t.Cleanup(srv.Close)
	return &List{base: srv.URL + "/prices", http: srv.Client()}, &queries
}

var d4 = entity.Machine{Region: "westeurope", InstanceType: "Standard_D4s_v5"}

func TestOnDemandAndSpot(t *testing.T) {
	l, queries := server(t, func(base string) string { return base + "?page=2" })
	got, err := l.HourlyPrice(context.Background(), d4)
	if err != nil || got.USDPerHour != 0.192 || got.Source != "azure retail prices" {
		t.Fatalf("on demand: %+v, %v", got, err)
	}
	if q := (*queries)[0]; !strings.Contains(q, "armSkuName+eq+%27Standard_D4s_v5%27") || !strings.Contains(q, "armRegionName+eq+%27westeurope%27") {
		t.Errorf("query %s", q)
	}
	spot := d4
	spot.Spot = true
	got, err = l.HourlyPrice(context.Background(), spot)
	if err != nil || got.USDPerHour != 0.0219 || got.Source != "azure spot prices" {
		t.Fatalf("spot: %+v, %v", got, err)
	}
}

func TestNextPageMustBeTheSameAPI(t *testing.T) {
	l, _ := server(t, func(string) string { return "https://elsewhere.example/prices?page=2" })
	if _, err := l.HourlyPrice(context.Background(), d4); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("err %v", err)
	}
}

func TestNoPrice(t *testing.T) {
	l, _ := server(t, func(string) string { return "" })
	m := d4
	m.InstanceType = "Standard_Nope"
	if _, err := l.HourlyPrice(context.Background(), m); !errors.Is(err, port.ErrNoPrice) {
		t.Errorf("err %v", err)
	}
}

func TestHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }))
	defer srv.Close()
	l := &List{base: srv.URL, http: srv.Client()}
	if _, err := l.HourlyPrice(context.Background(), d4); err == nil || !strings.Contains(err.Error(), "429") {
		t.Errorf("err %v", err)
	}
}

func TestODataQuotes(t *testing.T) {
	if got := odata("a'b"); got != "a''b" {
		t.Errorf("odata %q", got)
	}
}
