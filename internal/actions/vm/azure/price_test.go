package azure

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/actions/vm"
)

// Shaped like the public API's answer for one size in one region.
const retailPrices = `{"BillingCurrency":"USD","Items":[
{"currencyCode":"USD","retailPrice":0.1720,"unitOfMeasure":"1 Hour","productName":"Virtual Machines Dasv5 Series","skuName":"Standard_D4as_v5","type":"Consumption"},
{"currencyCode":"USD","retailPrice":0.0319,"unitOfMeasure":"1 Hour","productName":"Virtual Machines Dasv5 Series","skuName":"D4as v5 Spot","type":"Consumption"},
{"currencyCode":"USD","retailPrice":0.0344,"unitOfMeasure":"1 Hour","productName":"Virtual Machines Dasv5 Series","skuName":"D4as v5 Low Priority","type":"Consumption"},
{"currencyCode":"USD","retailPrice":0.356,"unitOfMeasure":"1 Hour","productName":"Virtual Machines Dasv5 Series Windows","skuName":"D4as v5","type":"Consumption"},
{"currencyCode":"USD","retailPrice":0.2,"unitOfMeasure":"1 Hour","productName":"Dasv5 Series Cloud Services","skuName":"D4as v5","type":"Consumption"},
{"currencyCode":"USD","retailPrice":900,"unitOfMeasure":"1 Hour","productName":"Virtual Machines Dasv5 Series","skuName":"D4as v5","type":"Reservation"}]}`

func TestRetailPrices(t *testing.T) {
	answer, status := retailPrices, 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only the size and region may leave for a public API.
		if r.Header.Get("Authorization") != "" || strings.Contains(r.URL.String(), "Inst-1") || strings.Contains(r.URL.String(), "sub-id") || strings.Contains(r.URL.String(), "my-group") {
			t.Error("more than a size and region was sent:", r.URL, r.Header)
		}
		if f := r.URL.Query().Get("$filter"); !strings.Contains(f, "armRegionName eq 'eastus'") || !strings.Contains(f, "armSkuName eq 'Standard_D4as_v5'") {
			t.Error("filter", f)
		}
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	defer srv.Close()
	c := &Client{config: Config{Installation: "Inst-1", SubscriptionID: "sub-id", ResourceGroup: "my-group", Region: "eastus"}, http: srv.Client(), prices: srv.URL, token: staticToken("tok")}
	ctx := context.Background()
	spot, err := c.SpotPrices(ctx, "Standard_D4as_v5", "1", time.Time{}, time.Time{})
	if err != nil || len(spot.Points) != 1 || spot.Points[0].PerHour.FloatString(4) != "0.0319" || spot.Currency != "USD" {
		t.Fatal(spot, err)
	}
	full, err := c.OnDemandPrice(ctx, "Standard_D4as_v5")
	if err != nil || len(full.Points) != 1 || full.Points[0].PerHour.FloatString(4) != "0.1720" {
		t.Fatal(full, err)
	}
	answer = `{"Items":[]}`
	if _, err = c.OnDemandPrice(ctx, "Standard_D4as_v5"); !errors.Is(err, vm.ErrNoPrice) {
		t.Fatal("an empty answer became a price", err)
	}
	status = 429
	if _, err = c.OnDemandPrice(ctx, "Standard_D4as_v5"); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatal(err)
	}
}

// Azure names products in several ways; only the other systems say so.
func TestRetailPriceProductNames(t *testing.T) {
	for product, sold := range map[string]bool{
		"Virtual Machines Dasv5 Series": true, "Lasv3 Series Linux": true, "DCasv7 Series VM": true, "ECadsv5-series Linux": true,
		"Virtual Machines Dasv5 Series Windows": false, "Lasv3 Series Windows": false, "Dasv5 Series Cloud Services": false, "Easv5 Series CloudServices": false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"Items":[{"currencyCode":"USD","retailPrice":0.5,"unitOfMeasure":"1 Hour","productName":"`+product+`","skuName":"L8as v3","type":"Consumption"}]}`)
		}))
		c := &Client{config: Config{Region: "eastus"}, http: srv.Client(), prices: srv.URL}
		got, err := c.OnDemandPrice(context.Background(), "Standard_L8as_v3")
		srv.Close()
		if (err == nil && len(got.Points) == 1) != sold {
			t.Errorf("%s: %v %v", product, got, err)
		}
	}
}

func TestStoppedVMIsStillCharged(t *testing.T) {
	c, f := testClient(t, "1")
	ctx := context.Background()
	i, err := c.Launch(ctx, vm.LaunchInput{Name: "slot1", InstanceTypes: []string{"Standard_D4as_v5"}, Spot: true, Tags: map[string]string{vm.TagSlot: "slot1"}})
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimPrefix(i.ID, "rg/")
	for power, charged := range map[string]bool{"running": true, "stopping": true, "stopped": true, "deallocating": false, "deallocated": false} {
		f.power[name] = power
		if s, err := c.State(ctx, i.ID); err != nil || s.Charged() != charged || s.Zone != "1" {
			t.Fatal(power, s, err)
		}
	}
	// Waiting for room, or refused: Azure shows no power state, or creating.
	for power, ran := range map[string]bool{"": false, "creating": false, "starting": false, "running": true, "stopped": true, "deallocated": true} {
		f.power[name] = power
		if s, err := c.State(ctx, i.ID); err != nil || s.Ran != ran {
			t.Fatal(power, s, err)
		}
	}
	f.power[name] = "stopped"
	f.vms[name]["properties"].(map[string]any)["provisioningState"] = "Deleting"
	if s, _ := c.State(ctx, i.ID); s.Charged() {
		t.Fatal("a VM being deleted is still counted", s)
	}
}
