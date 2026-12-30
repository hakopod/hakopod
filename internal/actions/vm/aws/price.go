package aws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/hakopod/hakopod/internal/actions/vm"
	"github.com/hakopod/hakopod/internal/awsquery"
)

// SpotPrices reads the Linux price changes of one spot pool, which the
// documented ec2:Describe* allows. EC2 also returns the last change before the
// start, the price in effect then, and keeps 90 days.
func (c *Client) SpotPrices(ctx context.Context, instanceType, zone string, from, to time.Time) (vm.Prices, error) {
	out := vm.Prices{Currency: "USD", Source: "aws-spot-price-history"}
	p := url.Values{"InstanceType.1": {instanceType}, "AvailabilityZone": {zone},
		"ProductDescription.1": {"Linux/UNIX"}, "ProductDescription.2": {"Linux/UNIX (Amazon VPC)"},
		// The first hour is charged at the price its UTC hour began with.
		"StartTime": {from.UTC().Truncate(time.Hour).Format(time.RFC3339)}, "EndTime": {to.UTC().Format(time.RFC3339)}}
	for page := 0; page < 10; page++ {
		var found struct {
			Prices []struct {
				Type  string    `xml:"instanceType"`
				Zone  string    `xml:"availabilityZone"`
				Price string    `xml:"spotPrice"`
				At    time.Time `xml:"timestamp"`
			} `xml:"spotPriceHistorySet>item"`
			NextToken string `xml:"nextToken"`
		}
		if err := c.call(ctx, "DescribeSpotPriceHistory", p, &found); err != nil {
			return out, priceError("read spot prices", err)
		}
		for _, i := range found.Prices {
			if i.Type != instanceType || i.Zone != zone {
				continue
			}
			point, err := vm.NewPrice(i.At, i.Price)
			if err != nil {
				return out, err
			}
			out.Points = append(out.Points, point)
		}
		if found.NextToken == "" {
			if len(out.Points) == 0 {
				return out, vm.ErrNoPrice
			}
			return out, nil
		}
		p.Set("NextToken", found.NextToken)
	}
	return out, errors.New("more spot price changes than expected; not using a partial history")
}

// priceError tells a missing permission from a failure worth retrying soon.
func priceError(action string, err error) error {
	var api *awsquery.Error
	if errors.As(err, &api) && (api.Code == "AccessDeniedException" || api.Code == "UnauthorizedOperation") {
		return fmt.Errorf("%w: %w", vm.ErrPriceDenied, awsError(action, err))
	}
	return awsError(action, err)
}

// OnDemandPrice reads the Linux on-demand price from the Price List API, which
// needs the optional pricing:GetProducts permission. The API answers from a
// few regions for all of them.
func (c *Client) OnDemandPrice(ctx context.Context, instanceType string) (vm.Prices, error) {
	out := vm.Prices{Currency: "USD", Source: "aws-price-list"}
	filters := []map[string]string{}
	for _, f := range [][2]string{{"instanceType", instanceType}, {"regionCode", c.config.Region}, {"operatingSystem", "Linux"},
		{"tenancy", "Shared"}, {"preInstalledSw", "NA"}, {"capacitystatus", "Used"}} {
		filters = append(filters, map[string]string{"Type": "TERM_MATCH", "Field": f[0], "Value": f[1]})
	}
	var found struct{ PriceList []string }
	pricing := c.ec2
	pricing.Region = "us-east-1"
	err := pricing.CallJSON(ctx, "api.pricing", "pricing", "AWSPriceListService.GetProducts",
		map[string]any{"ServiceCode": "AmazonEC2", "FormatVersion": "aws_v1", "MaxResults": 100, "Filters": filters}, &found)
	if err != nil {
		return out, priceError("read on-demand prices", err)
	}
	for _, raw := range found.PriceList {
		var product struct {
			Product struct {
				Attributes map[string]string `json:"attributes"`
			} `json:"product"`
			Terms struct {
				OnDemand map[string]struct {
					PriceDimensions map[string]struct {
						Unit         string            `json:"unit"`
						PricePerUnit map[string]string `json:"pricePerUnit"`
					} `json:"priceDimensions"`
				} `json:"OnDemand"`
			} `json:"terms"`
		}
		if err = json.Unmarshal([]byte(raw), &product); err != nil {
			return out, vm.ErrNoPrice
		}
		if option := product.Product.Attributes["marketoption"]; option != "" && option != "OnDemand" {
			continue // capacity blocks
		}
		for _, term := range product.Terms.OnDemand {
			for _, d := range term.PriceDimensions {
				point, err := vm.NewPrice(time.Time{}, d.PricePerUnit["USD"])
				if err != nil || d.Unit != "Hrs" {
					continue
				}
				if len(out.Points) > 0 && out.Points[0].PerHour.Cmp(point.PerHour) != 0 {
					return out, vm.ErrNoPrice // more than one price: do not guess
				}
				out.Points = []vm.PricePoint{point}
			}
		}
	}
	if len(out.Points) == 0 {
		return out, vm.ErrNoPrice
	}
	return out, nil
}
