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

	"github.com/hakopod/hakopod/internal/actions/vm"
)

// SpotPrices returns the current Spot price. Azure publishes no history, and a
// price holds for the whole region.
func (c *Client) SpotPrices(ctx context.Context, size, _ string, _, _ time.Time) (vm.Prices, error) {
	return c.retailPrice(ctx, size, true)
}

func (c *Client) OnDemandPrice(ctx context.Context, size string) (vm.Prices, error) {
	return c.retailPrice(ctx, size, false)
}

// retailPrice asks Azure's public Retail Prices API for a Linux VM size in the
// capacity's region. It takes no sign-in, so nothing else is sent: no token,
// subscription or resource group.
func (c *Client) retailPrice(ctx context.Context, size string, spot bool) (vm.Prices, error) {
	out := vm.Prices{Source: "azure-retail-prices"}
	filter := fmt.Sprintf("serviceName eq 'Virtual Machines' and priceType eq 'Consumption' and armRegionName eq '%s' and armSkuName eq '%s'",
		strings.ReplaceAll(c.config.Region, "'", "''"), strings.ReplaceAll(size, "'", "''"))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.prices+"/api/retail/prices?"+url.Values{"$filter": {filter}}.Encode(), nil)
	if err != nil {
		return out, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return out, azureError("read retail prices", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("Azure could not read retail prices: HTTP %d", resp.StatusCode)
	}
	var found struct {
		Items []struct {
			Currency string      `json:"currencyCode"`
			Price    json.Number `json:"retailPrice"`
			Unit     string      `json:"unitOfMeasure"`
			Product  string      `json:"productName"`
			SKU      string      `json:"skuName"`
			Type     string      `json:"type"`
		} `json:"Items"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&found); err != nil {
		return out, azureError("read retail prices", err)
	}
	for _, i := range found.Items {
		// The same size is also sold for Windows, as Low Priority and through
		// the old Cloud Services. Linux has no name of its own: products are
		// called "Virtual Machines Dasv5 Series", "Lasv3 Series Linux" or
		// "DCasv7 Series VM".
		if i.Type != "Consumption" || i.Unit != "1 Hour" || strings.Contains(i.Product, "Windows") || strings.Contains(i.Product, "Cloud Services") || strings.Contains(i.Product, "CloudServices") ||
			strings.HasSuffix(i.SKU, " Low Priority") || strings.HasSuffix(i.SKU, " Spot") != spot {
			continue
		}
		point, err := vm.NewPrice(time.Time{}, i.Price.String())
		if err != nil {
			continue
		}
		if len(out.Points) > 0 && (out.Points[0].PerHour.Cmp(point.PerHour) != 0 || out.Currency != i.Currency) {
			return out, vm.ErrNoPrice // more than one price: do not guess
		}
		out.Points, out.Currency = []vm.PricePoint{point}, i.Currency
	}
	if len(out.Points) == 0 {
		return out, vm.ErrNoPrice
	}
	return out, nil
}
