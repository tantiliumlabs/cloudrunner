// Package gcp prices Compute Engine machines from the Cloud Billing
// Catalog. Google prices a machine per vCPU and per GiB of memory, so the
// price is the machine type's size times those two prices, plus its GPUs,
// which are priced apart, per GPU.
package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

const (
	// computeService is Compute Engine's ID in the catalog.
	defaultCatalog = "https://cloudbilling.googleapis.com/v1/services/6F81-5844-456A/skus"
	scopeBilling   = "https://www.googleapis.com/auth/cloud-billing.readonly"
	catalogTTL     = 24 * time.Hour
	retryAfter     = 10 * time.Minute
	loadTimeout    = 3 * time.Minute
	maxPages       = 40
	maxBody        = 32 << 20
)

// List is Google's price list.
type List struct {
	catalog string
	client  func(ctx context.Context) (*http.Client, error)
	now     func() time.Time

	mu      sync.Mutex
	rates   map[rateKey]float64
	loaded  time.Time
	tried   time.Time
	loading bool
	lastErr error
}

// New signs in with Google's default credentials on first use.
func New() *List {
	return &List{catalog: defaultCatalog, now: time.Now, client: func(ctx context.Context) (*http.Client, error) {
		creds, err := google.FindDefaultCredentials(ctx, scopeBilling)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", port.ErrNotConfigured, err)
		}
		c := oauth2.NewClient(context.WithoutCancel(ctx), creds.TokenSource)
		c.Timeout = 30 * time.Second
		return c, nil
	}}
}

// Cloud implements port.PriceList.
func (l *List) Cloud() string { return "gcp" }

// rateKey is one SKU: a family's core or RAM, in a region, spot or not.
type rateKey struct {
	family, resource, region string
	spot                     bool
}

// families maps a machine family to the words its SKUs start with.
var families = map[string]string{
	"n1": "N1 Predefined Instance", "n2": "N2 Instance", "n2d": "N2D AMD Instance", "n4": "N4 Instance",
	"e2": "E2 Instance", "c2": "Compute optimized", "c2d": "C2D AMD Instance", "c3": "C3 Instance",
	"c3d": "C3D Instance", "c4": "C4 Instance", "t2d": "T2D AMD Instance", "t2a": "T2A Arm Instance",
	// Accelerator-optimized: their GPUs are priced apart, as on N1.
	"g2": "G2 Instance", "a2": "A2 Instance", "a3": "A3 Instance",
}

// gpuResource is the rateKey resource of a GPU SKU; its family is the GPU's
// name as gpuName gives it.
const gpuResource = "gpu"

// gpuName makes GKE's accelerator names (nvidia-tesla-t4, nvidia-l4,
// nvidia-a100-80gb), the catalog's (Nvidia Tesla T4, Nvidia A100 80GB) and
// short names (T4) the same: t4, l4, a100-80gb.
func gpuName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Join(strings.Fields(s), "-")
	for _, prefix := range []string{"nvidia-", "tesla-"} {
		s = strings.TrimPrefix(s, prefix)
	}
	return s
}

// HourlyPrice implements port.PriceList.
func (l *List) HourlyPrice(ctx context.Context, m entity.Machine) (port.Price, error) {
	family, cpus, gib, err := size(m)
	if err != nil {
		return port.Price{}, err
	}
	rates, err := l.load(ctx)
	if err != nil {
		return port.Price{}, err
	}
	core := rates[rateKey{family, "core", m.Region, m.Spot}]
	ram := rates[rateKey{family, "ram", m.Region, m.Spot}]
	if core <= 0 || ram <= 0 {
		return port.Price{}, port.ErrNoPrice
	}
	price := cpus*core + gib*ram
	if m.GPUs > 0 {
		// Better no price than one without the GPUs, which are most of it.
		name := gpuName(m.GPUModel)
		if name == "" || name == "unknown" {
			return port.Price{}, fmt.Errorf("%w: %s has GPUs of a model the node doesn't name", port.ErrNoPrice, m.InstanceType)
		}
		rate := rates[rateKey{name, gpuResource, m.Region, m.Spot}]
		if rate <= 0 {
			return port.Price{}, fmt.Errorf("%w: GPU %s in %s", port.ErrNoPrice, m.GPUModel, m.Region)
		}
		price += float64(m.GPUs) * rate
	}
	source := "gcp billing catalog"
	if m.Spot {
		source = "gcp spot prices"
	}
	return port.Price{USDPerHour: price, Source: source}, nil
}

// size reads a machine type's vCPUs and memory: from its name where the
// family fixes them, else from the node's capacity.
func size(m entity.Machine) (family string, cpus, gib float64, err error) {
	parts := strings.Split(m.InstanceType, "-")
	family = parts[0]
	if family == "custom" { // n1 custom types: custom-4-16384
		family, parts = "n1", append([]string{"n1"}, parts...)
	}
	if _, ok := families[family]; !ok {
		return "", 0, 0, fmt.Errorf("%w: machine family %q", port.ErrNoPrice, family)
	}
	switch m.InstanceType {
	case "e2-micro", "e2-small", "e2-medium":
		return "", 0, 0, fmt.Errorf("%w: %s is shared-core", port.ErrNoPrice, m.InstanceType)
	}
	if len(parts) == 4 && parts[1] == "custom" {
		c, err1 := strconv.Atoi(parts[2])
		mb, err2 := strconv.Atoi(strings.TrimSuffix(parts[3], "-ext"))
		if err1 == nil && err2 == nil && c > 0 && mb > 0 {
			return family, float64(c), float64(mb) / 1024, nil
		}
	}
	if len(parts) == 3 {
		if n, err := strconv.Atoi(parts[2]); err == nil && n > 0 {
			if per, ok := perCPU(family, parts[1]); ok {
				return family, float64(n), float64(n) * per, nil
			}
		}
	}
	if m.CPUMillis <= 0 || m.MemoryBytes <= 0 {
		return "", 0, 0, fmt.Errorf("%w: the size of %s isn't known", port.ErrNoPrice, m.InstanceType)
	}
	return family, float64(m.CPUMillis) / 1000, float64(m.MemoryBytes) / (1 << 30), nil
}

// perCPU is GiB of memory per vCPU for a family's predefined class.
func perCPU(family, class string) (float64, bool) {
	if family == "n1" {
		switch class {
		case "standard":
			return 3.75, true
		case "highmem":
			return 6.5, true
		case "highcpu":
			return 0.9, true
		}
		return 0, false
	}
	switch class {
	case "standard":
		return 4, true
	case "highmem":
		return 8, true
	case "highcpu":
		return 1, true
	}
	return 0, false
}

type sku struct {
	Description string `json:"description"`
	Category    struct {
		ResourceFamily string `json:"resourceFamily"`
		UsageType      string `json:"usageType"`
	} `json:"category"`
	ServiceRegions []string `json:"serviceRegions"`
	PricingInfo    []struct {
		PricingExpression struct {
			UsageUnit   string `json:"usageUnit"`
			TieredRates []struct {
				UnitPrice struct {
					Units string `json:"units"`
					Nanos int64  `json:"nanos"`
				} `json:"unitPrice"`
			} `json:"tieredRates"`
		} `json:"pricingExpression"`
	} `json:"pricingInfo"`
}

// load returns the catalog, read once a day in the background: it is
// several pages of thousands of SKUs, far more than one lookup may wait for.
// A failed refresh keeps the last catalog and is tried again after
// retryAfter.
func (l *List) load(context.Context) (map[rateKey]float64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	stale := l.rates == nil || now.Sub(l.loaded) >= catalogTTL
	if stale && !l.loading && now.Sub(l.tried) >= retryAfter {
		l.loading, l.tried = true, now
		go l.refresh()
	}
	switch {
	case l.rates != nil:
		return l.rates, nil
	case l.lastErr != nil:
		return nil, l.lastErr
	}
	return nil, errors.New("gcp billing catalog: still loading")
}

func (l *List) refresh() {
	ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
	defer cancel()
	rates, err := l.fetch(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.loading = false
	if err != nil {
		l.lastErr = err
		return
	}
	l.rates, l.loaded, l.lastErr = rates, l.now(), nil
}

// Wait blocks until a load started by HourlyPrice has finished (tests).
func (l *List) Wait() {
	for {
		l.mu.Lock()
		busy := l.loading
		l.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (l *List) fetch(ctx context.Context) (map[rateKey]float64, error) {
	c, err := l.client(ctx)
	if err != nil {
		return nil, err
	}
	rates := map[rateKey]float64{}
	token := ""
	for page := 0; page < maxPages; page++ {
		q := url.Values{"currencyCode": {"USD"}, "pageSize": {"5000"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		var out struct {
			Skus          []sku  `json:"skus"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := get(ctx, c, l.catalog+"?"+q.Encode(), &out); err != nil {
			return nil, err
		}
		for _, s := range out.Skus {
			add(rates, s)
		}
		if token = out.NextPageToken; token == "" {
			return rates, nil
		}
	}
	return nil, errors.New("gcp billing catalog: too many pages")
}

// add records a SKU if it is a family's core or RAM, on demand or spot.
func add(rates map[rateKey]float64, s sku) {
	if s.Category.ResourceFamily != "Compute" || len(s.PricingInfo) == 0 {
		return
	}
	var spot bool
	switch s.Category.UsageType {
	case "OnDemand":
	case "Preemptible":
		spot = true
	default:
		return // commitments
	}
	desc := strings.TrimPrefix(strings.TrimPrefix(s.Description, "Spot "), "Preemptible ")
	expr := s.PricingInfo[0].PricingExpression
	if len(expr.TieredRates) == 0 {
		return
	}
	last := expr.TieredRates[len(expr.TieredRates)-1].UnitPrice
	units, _ := strconv.ParseFloat(last.Units, 64)
	price := units + float64(last.Nanos)/1e9
	if name, ok := gpuSKU(desc); ok && expr.UsageUnit == "h" {
		for _, r := range s.ServiceRegions {
			k := rateKey{name, gpuResource, r, spot}
			rates[k] = max(rates[k], price)
		}
		return
	}
	for family, words := range families {
		var resource string
		switch {
		case strings.HasPrefix(desc, words+" Core running in ") && expr.UsageUnit == "h":
			resource = "core"
		case strings.HasPrefix(desc, words+" Ram running in ") && expr.UsageUnit == "GiBy.h":
			resource = "ram"
		default:
			continue
		}
		for _, r := range s.ServiceRegions {
			k := rateKey{family, resource, r, spot}
			rates[k] = max(rates[k], price)
		}
	}
}

// gpuSKU reads a GPU's name from a SKU such as "Nvidia Tesla T4 GPU running
// in Belgium" or "Nvidia L4 GPU attached to Spot Preemptible VMs running in
// Belgium". Workstation (licensed) and reservation SKUs aren't what a node
// pays.
func gpuSKU(desc string) (string, bool) {
	lower := strings.ToLower(desc)
	if !strings.HasPrefix(lower, "nvidia ") || !strings.Contains(lower, " running in ") {
		return "", false
	}
	for _, not := range []string{"workstation", "reserv", "commit", "dws", "calendar", "flex"} {
		if strings.Contains(lower, not) {
			return "", false
		}
	}
	name, _, ok := strings.Cut(desc, " GPU")
	if !ok {
		return "", false
	}
	return gpuName(name), true
}

func get(ctx context.Context, c *http.Client, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gcp billing catalog: %s", resp.Status)
	}
	return json.Unmarshal(body, out)
}
