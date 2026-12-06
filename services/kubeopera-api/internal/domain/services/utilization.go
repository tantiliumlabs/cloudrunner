package services

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

// ErrInvalidRange is returned for a range other than 24h, 7d or 30d.
var ErrInvalidRange = errors.New("range must be 24h, 7d or 30d")

// SharedUsageLabel names usage that belongs to no app: the environment itself,
// its DNS and GitOps agents.
const SharedUsageLabel = "Environment overhead"

var utilizationRanges = map[string]struct {
	span   time.Duration
	bucket time.Duration
}{
	"24h": {24 * time.Hour, 5 * time.Minute},
	"7d":  {7 * 24 * time.Hour, time.Hour},
	"30d": {30 * 24 * time.Hour, 6 * time.Hour},
}

// UtilizationPoint is the average over one bucket. Used values are null where
// actual usage wasn't measured, which is different from zero.
type UtilizationPoint struct {
	T                time.Time `json:"t"`
	CPUReservedCores float64   `json:"cpu_reserved_cores"`
	CPUUsedCores     *float64  `json:"cpu_used_cores"`
	MemReservedGB    float64   `json:"mem_reserved_gb"`
	MemUsedGB        *float64  `json:"mem_used_gb"`
}

// UtilizationSeries is one environment's or app's points. Buckets with no data
// (such as the nightly stop) are left out rather than reported as zero.
type UtilizationSeries struct {
	Key    string             `json:"key"`
	Label  string             `json:"label"`
	Points []UtilizationPoint `json:"points"`
}

// UtilizationReport is a cloudspace's reserved and used CPU and memory over time.
type UtilizationReport struct {
	CloudSpaceID  string              `json:"cloud_space_id"`
	Range         string              `json:"range"`
	From          time.Time           `json:"from"`
	To            time.Time           `json:"to"`
	BucketSecs    int                 `json:"bucket_secs"`
	Environment   string              `json:"environment,omitempty"`
	GroupBy       string              `json:"group_by"`
	Buckets       []time.Time         `json:"buckets"`
	Series        []UtilizationSeries `json:"series"`
	UsageMeasured bool                `json:"usage_measured"`
}

// UtilizationService reports what a cloudspace's environments and apps reserve
// and use, from the cost meter's samples.
type UtilizationService struct {
	usage ports.UsageRepository
	now   func() time.Time
}

func NewUtilizationService(usage ports.UsageRepository) *UtilizationService {
	return &UtilizationService{usage: usage, now: time.Now}
}

// Utilization groups by environment, or by app when environment (a host
// namespace) is given. Rows are only ever read for tenantID.
func (s *UtilizationService) Utilization(ctx context.Context, tenantID, cloudSpaceID, environment, rangeName string) (*UtilizationReport, error) {
	if rangeName == "" {
		rangeName = "24h"
	}
	r, ok := utilizationRanges[rangeName]
	if !ok {
		return nil, ErrInvalidRange
	}
	to := s.now().UTC()
	from := to.Add(-r.span).Truncate(r.bucket)
	rows, err := s.usage.Utilization(ctx, tenantID, cloudSpaceID, environment, from, to, int(r.bucket/time.Second))
	if err != nil {
		return nil, err
	}
	rep := buildUtilization(rows, environment != "")
	rep.CloudSpaceID, rep.Range, rep.From, rep.To = cloudSpaceID, rangeName, from, to
	rep.BucketSecs, rep.Environment = int(r.bucket/time.Second), environment
	return rep, nil
}

func buildUtilization(rows []models.UtilizationRow, byApp bool) *UtilizationReport {
	rep := &UtilizationReport{GroupBy: "environment", Buckets: []time.Time{}, Series: []UtilizationSeries{}}
	if byApp {
		rep.GroupBy = "app"
	}
	// Every key's share of a bucket is averaged over the bucket's windows, not
	// just the ones it appears in, so stacked series add up to the total.
	type bucketInfo struct{ windows, measured, secs int }
	buckets := map[time.Time]*bucketInfo{}
	for _, row := range rows {
		b, ok := buckets[row.Bucket]
		if !ok {
			b = &bucketInfo{}
			buckets[row.Bucket] = b
			rep.Buckets = append(rep.Buckets, row.Bucket)
		}
		b.windows = max(b.windows, row.Windows)
		b.measured = max(b.measured, row.MeasuredWindows)
		b.secs = max(b.secs, row.WindowSecs)
	}
	sort.Slice(rep.Buckets, func(i, j int) bool { return rep.Buckets[i].Before(rep.Buckets[j]) })

	series := map[string]*UtilizationSeries{}
	var keys []string
	for _, row := range rows {
		b := buckets[row.Bucket]
		if b.windows == 0 || b.secs == 0 {
			continue
		}
		s, ok := series[row.Key]
		if !ok {
			label := row.Label
			if byApp && row.Key == "" {
				label = SharedUsageLabel
			}
			s = &UtilizationSeries{Key: row.Key, Label: label}
			series[row.Key] = s
			keys = append(keys, row.Key)
		}
		reservedSecs := float64(b.windows * b.secs)
		p := UtilizationPoint{
			T:                row.Bucket,
			CPUReservedCores: row.CPUCoreSeconds / reservedSecs,
			MemReservedGB:    row.MemGBSeconds / reservedSecs,
		}
		// A key with no measured window here (its metrics failed, say) is
		// unknown, not zero, even if others in the bucket were measured.
		if row.MeasuredWindows > 0 && b.measured > 0 {
			usedSecs := float64(b.measured * b.secs)
			cpu, mem := row.CPUUsedCoreSeconds/usedSecs, row.MemUsedGBSeconds/usedSecs
			p.CPUUsedCores, p.MemUsedGB = &cpu, &mem
			rep.UsageMeasured = true
		}
		s.Points = append(s.Points, p)
	}
	// A stable order, so each environment or app keeps its colour: by name,
	// with overhead last.
	sort.Slice(keys, func(i, j int) bool {
		if (keys[i] == "") != (keys[j] == "") {
			return keys[j] == ""
		}
		return series[keys[i]].Label < series[keys[j]].Label
	})
	for _, k := range keys {
		rep.Series = append(rep.Series, *series[k])
	}
	return rep
}
