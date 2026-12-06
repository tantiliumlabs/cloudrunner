package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
)

type fakeIncidentReports struct {
	tenant, space string
}

func (f *fakeIncidentReports) CountAppIncidents(_ context.Context, tenantID, cloudSpaceID string, _, _ time.Time) (*domain.AppIncidentCounts, error) {
	f.tenant, f.space = tenantID, cloudSpaceID
	return &domain.AppIncidentCounts{Total: 3, Open: 1, Fixed: 1, Manual: 1}, nil
}

func TestIncidentReportValidatesItsInput(t *testing.T) {
	h := &Handler{reports: &fakeIncidentReports{}}
	for _, target := range []string{
		"/incidents/report",
		"/incidents/report?cloud_space_id=c&from=x&to=2026-12-01T00:00:00Z",
		"/incidents/report?cloud_space_id=c&from=2026-12-01T00:00:00Z&to=2026-11-01T00:00:00Z",
		// No tenant: a caller that isn't a customer has to name one.
		"/incidents/report?cloud_space_id=c&from=2026-11-01T00:00:00Z&to=2026-12-01T00:00:00Z",
	} {
		rec := httptest.NewRecorder()
		h.getIncidentReport(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d", target, rec.Code)
		}
	}
}

func TestIncidentReportNamesTheTenant(t *testing.T) {
	reports := &fakeIncidentReports{}
	h := &Handler{reports: reports}
	rec := httptest.NewRecorder()
	h.getIncidentReport(rec, httptest.NewRequest(http.MethodGet,
		"/incidents/report?tenant_id=t1&cloud_space_id=c&from=2026-11-01T00:00:00Z&to=2026-12-01T00:00:00Z", nil))
	if rec.Code != http.StatusOK || reports.tenant != "t1" || reports.space != "c" {
		t.Fatalf("status %d, tenant %q, space %q", rec.Code, reports.tenant, reports.space)
	}
	var got domain.AppIncidentCounts
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Total != 3 || got.Fixed != 1 {
		t.Fatalf("body = %s", rec.Body)
	}
}
