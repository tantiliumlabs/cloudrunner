// Package azure prices Azure virtual machines from the Retail Prices API,
// which is public and needs no sign-in.
package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/entity"
	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/domain/port"
)

const (
	defaultBase = "https://prices.azure.com/api/retail/prices"
	maxPages    = 5
	maxBody     = 4 << 20
)

// List is the Azure price list.
type List struct {
	base string
	http *http.Client
}

// New returns the price list for prices.azure.com.
func New() *List { return &List{base: defaultBase, http: &http.Client{Timeout: 15 * time.Second}} }

// Cloud implements port.PriceList.
func (l *List) Cloud() string { return "azure" }

type item struct {
	UnitPrice     float64 `json:"unitPrice"`
	ArmSkuName    string  `json:"armSkuName"`
	SkuName       string  `json:"skuName"`
	ProductName   string  `json:"productName"`
	UnitOfMeasure string  `json:"unitOfMeasure"`
	Type          string  `json:"type"`
}

// HourlyPrice implements port.PriceList. Node labels carry the ARM size
// name (Standard_D4s_v5) and region (westeurope) the API uses.
func (l *List) HourlyPrice(ctx context.Context, m entity.Machine) (port.Price, error) {
	q := url.Values{}
	q.Set("currencyCode", "USD")
	q.Set("$filter", fmt.Sprintf("serviceName eq 'Virtual Machines' and priceType eq 'Consumption' and armRegionName eq '%s' and armSkuName eq '%s'",
		odata(strings.ToLower(m.Region)), odata(m.InstanceType)))
	next := l.base + "?" + q.Encode()
	best := 0.0
	for page := 0; next != "" && page < maxPages; page++ {
		items, more, err := l.get(ctx, next)
		if err != nil {
			return port.Price{}, err
		}
		for _, it := range items {
			if matches(it, m) {
				best = max(best, it.UnitPrice)
			}
		}
		// Only pages of the same API: the link comes from a response.
		if more != "" && !strings.HasPrefix(more, l.base+"?") {
			return port.Price{}, fmt.Errorf("azure retail prices: next page outside %s", l.base)
		}
		next = more
	}
	if best <= 0 {
		return port.Price{}, port.ErrNoPrice
	}
	source := "azure retail prices"
	if m.Spot {
		source = "azure spot prices"
	}
	return port.Price{USDPerHour: best, Source: source}, nil
}

// matches: Linux, pay as you go, at the machine's capacity type.
func matches(it item, m entity.Machine) bool {
	sku := strings.ToLower(it.SkuName)
	switch {
	case !strings.EqualFold(it.ArmSkuName, m.InstanceType), it.UnitOfMeasure != "1 Hour",
		it.Type != "" && it.Type != "Consumption",
		strings.Contains(strings.ToLower(it.ProductName), "windows"),
		strings.Contains(sku, "low priority"):
		return false
	}
	return strings.HasSuffix(sku, " spot") == m.Spot
}

func (l *List) get(ctx context.Context, u string) ([]item, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := l.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("azure retail prices: %s", resp.Status)
	}
	var out struct {
		Items        []item `json:"Items"`
		NextPageLink string `json:"NextPageLink"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, "", fmt.Errorf("azure retail prices: %w", err)
	}
	return out.Items, out.NextPageLink, nil
}

// odata quotes a string literal for an OData filter.
func odata(s string) string { return strings.ReplaceAll(s, "'", "''") }
