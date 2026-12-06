// Package detector provides pluggable anomaly detection backends.
// Current implementations: ZScore (univariate) and IsolationForest (multivariate).
// The LSTM backend interface is defined here for future wiring without code changes.
package detector

import (
	"math"
	"math/rand"
	"sort"
	"sync"
)

// MetricVector is a snapshot of all metric values at a point in time.
// Key = metric name, Value = numeric reading.
type MetricVector map[string]float64

// AnomalyScore represents how anomalous a MetricVector is.
type AnomalyScore struct {
	Score    float64 // 0–1; higher = more anomalous
	Reason   string
	Features []string // which features contributed most
}

// Detector is the common interface for all anomaly detection backends.
// Adding a new backend (e.g. LSTM) only requires implementing this interface.
type Detector interface {
	// Observe records a new metric vector into the rolling window.
	Observe(vec MetricVector)
	// Score returns an anomaly score for the most recently observed vector.
	Score() *AnomalyScore
	// MinObservations returns the minimum window size before scoring is reliable.
	MinObservations() int
}

// ─────────────────────────────────────────────────────────────────────────────
// ZScore Detector (univariate, per-metric)
// ─────────────────────────────────────────────────────────────────────────────

// ZScoreDetector detects anomalies per-metric using a rolling Z-score.
// It matches the original implementation but is now pluggable.
type ZScoreDetector struct {
	mu        sync.RWMutex
	windows   map[string][]float64 // metric → rolling values
	maxWindow int
	threshold float64
	latest    MetricVector
}

func NewZScoreDetector(windowSize int, threshold float64) *ZScoreDetector {
	return &ZScoreDetector{
		windows:   make(map[string][]float64),
		maxWindow: windowSize,
		threshold: threshold,
	}
}

func (z *ZScoreDetector) Observe(vec MetricVector) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.latest = vec
	for k, v := range vec {
		w := z.windows[k]
		w = append(w, v)
		if len(w) > z.maxWindow {
			w = w[len(w)-z.maxWindow:]
		}
		z.windows[k] = w
	}
}

func (z *ZScoreDetector) Score() *AnomalyScore {
	z.mu.RLock()
	defer z.mu.RUnlock()
	if len(z.latest) == 0 {
		return nil
	}
	maxZ := 0.0
	var topFeature string
	for metric, val := range z.latest {
		w := z.windows[metric]
		if len(w) < z.MinObservations() {
			continue
		}
		mean, std := meanStd(w[:len(w)-1])
		if std == 0 {
			continue
		}
		zv := math.Abs((val - mean) / std)
		if zv > maxZ {
			maxZ = zv
			topFeature = metric
		}
	}
	if maxZ < z.threshold {
		return nil
	}
	// Normalize: zThreshold → 0.5, 2×zThreshold → ~1.0
	score := math.Min(1.0, (maxZ-z.threshold)/(z.threshold)+0.5)
	return &AnomalyScore{
		Score:    score,
		Reason:   topFeature,
		Features: []string{topFeature},
	}
}

func (z *ZScoreDetector) MinObservations() int { return 10 }

// ─────────────────────────────────────────────────────────────────────────────
// Isolation Forest Detector (multivariate)
// ─────────────────────────────────────────────────────────────────────────────

// IsolationForest detects anomalies across all metrics jointly.
// A snapshot that is unusual in *combination* (e.g. low CPU + high memory + crashes)
// is flagged even if no single metric breaches its Z-score threshold.
type IsolationForest struct {
	mu          sync.RWMutex
	history     []MetricVector // rolling window of full snapshots
	maxHistory  int
	numTrees    int
	sampleSize  int
	threshold   float64 // isolation score threshold (0–1); default 0.6
	featureKeys []string
}

func NewIsolationForest(maxHistory, numTrees int, threshold float64) *IsolationForest {
	sampleSize := maxHistory
	if sampleSize > 256 {
		sampleSize = 256
	}
	return &IsolationForest{
		maxHistory: maxHistory,
		numTrees:   numTrees,
		sampleSize: sampleSize,
		threshold:  threshold,
	}
}

func (f *IsolationForest) Observe(vec MetricVector) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.history = append(f.history, vec)
	if len(f.history) > f.maxHistory {
		f.history = f.history[len(f.history)-f.maxHistory:]
	}
	// Keep a stable sorted feature key list
	if len(f.featureKeys) == 0 && len(vec) > 0 {
		for k := range vec {
			f.featureKeys = append(f.featureKeys, k)
		}
		sort.Strings(f.featureKeys)
	}
}

func (f *IsolationForest) Score() *AnomalyScore {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if len(f.history) < f.MinObservations() {
		return nil
	}
	target := f.history[len(f.history)-1]
	targetVec := f.toSlice(target)
	data := make([][]float64, len(f.history)-1)
	for i, h := range f.history[:len(f.history)-1] {
		data[i] = f.toSlice(h)
	}
	score := f.isolationScore(targetVec, data)
	if score < f.threshold {
		return nil
	}
	// Find the most contributing feature (highest deviation from median)
	topFeature, topDev := "", 0.0
	for i, key := range f.featureKeys {
		if i >= len(targetVec) {
			break
		}
		col := make([]float64, len(data))
		for j, row := range data {
			if i < len(row) {
				col[j] = row[i]
			}
		}
		med := median(col)
		dev := math.Abs(targetVec[i] - med)
		if dev > topDev {
			topDev = dev
			topFeature = key
		}
	}
	return &AnomalyScore{
		Score:    score,
		Reason:   topFeature,
		Features: f.featureKeys,
	}
}

func (f *IsolationForest) MinObservations() int { return 20 }

func (f *IsolationForest) toSlice(v MetricVector) []float64 {
	out := make([]float64, len(f.featureKeys))
	for i, k := range f.featureKeys {
		out[i] = v[k]
	}
	return out
}

// isolationScore runs numTrees isolation trees and returns the normalised anomaly score.
func (f *IsolationForest) isolationScore(target []float64, data [][]float64) float64 {
	if len(data) == 0 {
		return 0
	}
	totalPath := 0.0
	n := len(data)
	ss := f.sampleSize
	if ss > n {
		ss = n
	}
	for t := 0; t < f.numTrees; t++ {
		// Random subsample without replacement
		perm := rand.Perm(n)[:ss]
		sample := make([][]float64, ss)
		for i, idx := range perm {
			sample[i] = data[idx]
		}
		depth := iTreePathLength(target, sample, 0, maxTreeDepth(ss))
		totalPath += depth
	}
	avgPath := totalPath / float64(f.numTrees)
	cn := cFactor(ss)
	if cn == 0 {
		return 0
	}
	// s = 2^(-E[h(x)] / c(n))
	score := math.Pow(2.0, -avgPath/cn)
	return score
}

// iTreePathLength returns the path length to isolate target within sample.
func iTreePathLength(target []float64, sample [][]float64, depth, maxDepth int) float64 {
	if len(sample) <= 1 || depth >= maxDepth {
		return float64(depth) + cFactor(len(sample))
	}
	dim := len(target)
	if dim == 0 {
		return float64(depth)
	}
	// Pick random feature and split value
	feat := rand.Intn(dim)
	lo, hi := colRange(sample, feat)
	if lo == hi {
		return float64(depth) + cFactor(len(sample))
	}
	split := lo + rand.Float64()*(hi-lo)

	var left, right [][]float64
	for _, row := range sample {
		if feat < len(row) && row[feat] < split {
			left = append(left, row)
		} else {
			right = append(right, row)
		}
	}
	if feat < len(target) && target[feat] < split {
		return iTreePathLength(target, left, depth+1, maxDepth)
	}
	return iTreePathLength(target, right, depth+1, maxDepth)
}

func maxTreeDepth(n int) int {
	if n <= 1 {
		return 1
	}
	return int(math.Ceil(math.Log2(float64(n))))
}

// cFactor is the average path length of unsuccessful searches in a BST.
func cFactor(n int) float64 {
	if n <= 1 {
		return 0
	}
	return 2.0*(math.Log(float64(n-1))+0.5772156649) - (2.0 * float64(n-1) / float64(n))
}

func colRange(data [][]float64, col int) (lo, hi float64) {
	lo = math.MaxFloat64
	hi = -math.MaxFloat64
	for _, row := range data {
		if col < len(row) {
			if row[col] < lo {
				lo = row[col]
			}
			if row[col] > hi {
				hi = row[col]
			}
		}
	}
	return
}

// ─────────────────────────────────────────────────────────────────────────────
// Ensemble Detector — combines ZScore + IsolationForest
// ─────────────────────────────────────────────────────────────────────────────

// EnsembleDetector fires when either the Z-score OR the Isolation Forest signals an anomaly.
// This catches both single-metric spikes and correlated multi-metric failures.
type EnsembleDetector struct {
	ZScore  *ZScoreDetector
	IsoForest *IsolationForest
}

func NewEnsemble(windowSize int) *EnsembleDetector {
	return &EnsembleDetector{
		ZScore:    NewZScoreDetector(windowSize, 2.5),
		IsoForest: NewIsolationForest(windowSize, 100, 0.62),
	}
}

func (e *EnsembleDetector) Observe(vec MetricVector) {
	e.ZScore.Observe(vec)
	e.IsoForest.Observe(vec)
}

// Score returns the highest-scoring anomaly signal from either backend.
func (e *EnsembleDetector) Score() (*AnomalyScore, string) {
	z := e.ZScore.Score()
	iso := e.IsoForest.Score()
	if z == nil && iso == nil {
		return nil, ""
	}
	if z != nil && (iso == nil || z.Score >= iso.Score) {
		return z, "z-score"
	}
	return iso, "isolation-forest"
}

func (e *EnsembleDetector) MinObservations() int { return e.ZScore.MinObservations() }

// ─────────────────────────────────────────────────────────────────────────────
// Math helpers
// ─────────────────────────────────────────────────────────────────────────────

func meanStd(vals []float64) (mean, std float64) {
	if len(vals) == 0 {
		return 0, 0
	}
	sum := 0.0
	for _, v := range vals {
		sum += v
	}
	mean = sum / float64(len(vals))
	variance := 0.0
	for _, v := range vals {
		d := v - mean
		variance += d * d
	}
	variance /= float64(len(vals))
	std = math.Sqrt(variance)
	return
}

func median(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sorted := make([]float64, len(vals))
	copy(sorted, vals)
	sort.Float64s(sorted)
	n := len(sorted)
	if n%2 == 0 {
		return (sorted[n/2-1] + sorted[n/2]) / 2
	}
	return sorted[n/2]
}
