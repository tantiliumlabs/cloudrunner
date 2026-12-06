package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/pricing"
)

func newPricingHandler() *PricingHandler {
	rates := pricing.DefaultRates()
	return NewPricingHandler(&rates, zap.NewNop())
}

func TestAppSizesReturnsCreatePayloadShapesWithPrices(t *testing.T) {
	rec := httptest.NewRecorder()
	newPricingHandler().AppSizes(rec, httptest.NewRequest(http.MethodGet, "/api/v1/pricing/app-sizes?region=eu-west-2&currency=GBP", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Sizes []struct {
			ID        string `json:"id"`
			Resources struct {
				Requests struct {
					CPU    string `json:"cpu"`
					Memory string `json:"memory"`
				} `json:"requests"`
			} `json:"resources"`
			Autoscaling struct {
				Enabled bool `json:"enabled"`
				Min     int  `json:"min"`
				Max     int  `json:"max"`
			} `json:"autoscaling"`
			Quote struct {
				Currency   string  `json:"currency"`
				MonthlyMin float64 `json:"monthly_min"`
			} `json:"quote"`
		} `json:"sizes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Sizes) != 3 || body.Sizes[1].ID != "M" {
		t.Fatalf("unexpected sizes: %+v", body.Sizes)
	}
	m := body.Sizes[1]
	if m.Resources.Requests.CPU != "500m" || m.Resources.Requests.Memory != "1Gi" || !m.Autoscaling.Enabled || m.Autoscaling.Min != 2 {
		t.Fatalf("M must use the POST /apps configuration shape: %+v", m)
	}
	if m.Quote.Currency != "GBP" || m.Quote.MonthlyMin <= 0 {
		t.Fatalf("M must carry a GBP price: %+v", m.Quote)
	}
}

func TestQuoteValidatesInput(t *testing.T) {
	h := newPricingHandler()
	for url, want := range map[string]int{
		"/api/v1/pricing/quote?cpu=500m&memory=1Gi&min=2&max=4&currency=EUR": http.StatusOK,
		"/api/v1/pricing/quote?cpu=500m&memory=1Gi":                          http.StatusOK,
		"/api/v1/pricing/quote?cpu=lots&memory=1Gi":                          http.StatusBadRequest,
		"/api/v1/pricing/quote?cpu=500m&memory=1Gi&min=two":                  http.StatusBadRequest,
		"/api/v1/pricing/quote?cpu=500m&memory=1Gi&min=3&max=2":              http.StatusBadRequest,
		"/api/v1/pricing/quote?cpu=500m&memory=1Gi&currency=JPY":             http.StatusBadRequest,
	} {
		rec := httptest.NewRecorder()
		h.Quote(rec, httptest.NewRequest(http.MethodGet, url, nil))
		if rec.Code != want {
			t.Fatalf("%s: status %d, want %d (%s)", url, rec.Code, want, rec.Body.String())
		}
	}
}

func TestPricingUnavailableWithoutRates(t *testing.T) {
	h := NewPricingHandler(nil, zap.NewNop())
	rec := httptest.NewRecorder()
	h.AppSizes(rec, httptest.NewRequest(http.MethodGet, "/api/v1/pricing/app-sizes", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
}

func TestJobQuote(t *testing.T) {
	get := func(query string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		newPricingHandler().JobQuote(rec, httptest.NewRequest(http.MethodGet, "/api/v1/pricing/job-quote?"+query, nil))
		return rec
	}

	rec := get("cpu=500m&memory=1Gi&duration_minutes=10&schedule=0+2+*+*+*&time_zone=Europe/London&currency=GBP")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var q pricing.JobQuote
	if err := json.Unmarshal(rec.Body.Bytes(), &q); err != nil {
		t.Fatal(err)
	}
	if q.PerRun <= 0 || q.RunsPerMonth == nil || *q.RunsPerMonth < 30 || *q.RunsPerMonth > 31 || q.Monthly == nil || q.Currency != "GBP" {
		t.Fatalf("quote %+v", q)
	}

	rec = get("cpu=500m&memory=1Gi&duration_minutes=10")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "monthly") {
		t.Fatalf("on-demand: %d %s", rec.Code, rec.Body)
	}

	for _, bad := range []string{
		"cpu=500m&memory=1Gi",
		"cpu=500m&memory=1Gi&duration_minutes=0",
		"cpu=nope&memory=1Gi&duration_minutes=5",
		"cpu=500m&memory=1Gi&duration_minutes=5&schedule=daily",
		"cpu=500m&memory=1Gi&duration_minutes=5&currency=XXX",
	} {
		if rec := get(bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
}

func TestJobQuoteUnavailableWithoutRates(t *testing.T) {
	rec := httptest.NewRecorder()
	NewPricingHandler(nil, zap.NewNop()).JobQuote(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
}
