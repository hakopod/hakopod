package aws

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sdk "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/hakopod/hakopod/internal/actions/vm"
	"github.com/hakopod/hakopod/internal/awsquery"
)

func priceClient(t *testing.T, handler http.HandlerFunc) *Client {
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	creds := sdk.CredentialsProviderFunc(func(context.Context) (sdk.Credentials, error) {
		return sdk.Credentials{AccessKeyID: "AKIDTEST", SecretAccessKey: "secret"}, nil
	})
	return &Client{ec2: awsquery.Client{HTTP: server.Client(), Credentials: creds, Region: "eu-central-1", Endpoint: func(string) string { return server.URL + "/" }},
		config: Config{Installation: "inst", Region: "eu-central-1"}}
}

func TestSpotPrices(t *testing.T) {
	answer := `<spotPriceHistorySet><item><instanceType>c7i.xlarge</instanceType><productDescription>Linux/UNIX</productDescription><spotPrice>0.071200</spotPrice><timestamp>2026-03-01T10:20:00.000Z</timestamp><availabilityZone>eu-central-1a</availabilityZone></item>
<item><instanceType>c7i.xlarge</instanceType><spotPrice>9</spotPrice><timestamp>2026-03-01T10:20:00.000Z</timestamp><availabilityZone>eu-central-1b</availabilityZone></item></spotPriceHistorySet><nextToken>more</nextToken>`
	pages := 0
	c := priceClient(t, func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		pages++
		if r.Form.Get("Action") != "DescribeSpotPriceHistory" || r.Form.Get("StartTime") != "2026-03-01T10:00:00Z" || r.Form.Get("AvailabilityZone") != "eu-central-1a" ||
			r.Form.Get("InstanceType.1") != "c7i.xlarge" || !strings.HasPrefix(r.Form.Get("ProductDescription.1"), "Linux") {
			t.Error("request", r.Form)
		}
		if r.Form.Get("NextToken") == "more" {
			answer = `<spotPriceHistorySet><item><instanceType>c7i.xlarge</instanceType><spotPrice>0.0700</spotPrice><timestamp>2026-03-01T02:00:00.000Z</timestamp><availabilityZone>eu-central-1a</availabilityZone></item></spotPriceHistorySet><nextToken/>`
		}
		io.WriteString(w, `<DescribeSpotPriceHistoryResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/">`+answer+`</DescribeSpotPriceHistoryResponse>`)
	})
	from := time.Date(2026, 3, 1, 10, 30, 0, 0, time.UTC)
	got, err := c.SpotPrices(context.Background(), "c7i.xlarge", "eu-central-1a", from, from.Add(time.Hour))
	if err != nil || pages != 2 || len(got.Points) != 2 || got.Currency != "USD" {
		t.Fatal(got, pages, err)
	}
	if average, err := got.Average(from, from.Add(time.Hour)); err != nil || average.FloatString(4) != "0.0706" {
		t.Fatal(average, err)
	}
	answer = `<spotPriceHistorySet/>`
	if _, err = c.SpotPrices(context.Background(), "c7i.xlarge", "eu-central-1a", from, from.Add(time.Hour)); !errors.Is(err, vm.ErrNoPrice) {
		t.Fatal("no history became a price", err)
	}
}

func TestOnDemandPrice(t *testing.T) {
	product := func(option, price string) string {
		v, _ := json.Marshal(map[string]any{"product": map[string]any{"attributes": map[string]string{"instanceType": "c7i.xlarge", "marketoption": option}},
			"terms": map[string]any{"OnDemand": map[string]any{"a": map[string]any{"priceDimensions": map[string]any{"b": map[string]any{"unit": "Hrs", "pricePerUnit": map[string]string{"USD": price}}}}}}})
		return string(v)
	}
	list, denied := []string{product("CapacityBlock", "0.0000000000"), product("OnDemand", "0.2037000000")}, false
	c := priceClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Amz-Target") != "AWSPriceListService.GetProducts" || !strings.Contains(r.Header.Get("Authorization"), "/us-east-1/pricing/aws4_request") ||
			!strings.Contains(string(body), `"Value":"eu-central-1"`) || strings.Contains(string(body), "inst\"") {
			t.Error("request", r.Header, string(body))
		}
		if denied {
			w.WriteHeader(400)
			io.WriteString(w, `{"__type":"com.amazon.coral.service#AccessDeniedException","Message":"User: arn:aws:sts::123456789012:assumed-role/x is not authorized"}`)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"FormatVersion": "aws_v1", "PriceList": list})
	})
	got, err := c.OnDemandPrice(context.Background(), "c7i.xlarge")
	if err != nil || len(got.Points) != 1 || got.Points[0].PerHour.FloatString(4) != "0.2037" || got.Currency != "USD" {
		t.Fatal(got, err)
	}
	// Two prices for one machine, or none, are not guessed at.
	for _, list = range [][]string{{product("OnDemand", "0.2"), product("OnDemand", "0.3")}, {}} {
		if _, err = c.OnDemandPrice(context.Background(), "c7i.xlarge"); !errors.Is(err, vm.ErrNoPrice) {
			t.Fatal(list, err)
		}
	}
	denied = true
	if _, err = c.OnDemandPrice(context.Background(), "c7i.xlarge"); err == nil || !strings.HasSuffix(err.Error(), "AccessDeniedException") || !errors.Is(err, vm.ErrPriceDenied) {
		t.Fatal("missing permission", err)
	}
}

func TestInstanceCharging(t *testing.T) {
	f := &fakeEC2{instances: map[string]string{}}
	item := func(id, state, reason, transition string) {
		f.instances[id] = strings.Replace(tagged(id, "inst", state, reason), "<instanceType>", "<reason>"+transition+"</reason><placement><availabilityZone>eu-central-1a</availabilityZone></placement><instanceType>", 1)
	}
	item("i-taken", "terminated", "Server.SpotInstanceTermination", "Server.SpotInstanceTermination: Instance terminated (2026-11-09 10:20:30 GMT)")
	item("i-ended", "terminated", "Client.UserInitiatedShutdown", "User initiated (2026-11-09 10:15:18 GMT)")
	item("i-silent", "terminated", "Client.InstanceInitiatedShutdown", "")
	item("i-running", "running", "", "")
	item("i-pending", "pending", "", "")
	item("i-refused", "terminated", "Server.InsufficientInstanceCapacity", "Server.InsufficientInstanceCapacity: no room (2026-11-09 10:00:02 GMT)")
	c := testClient(t, f)
	all, err := c.List(context.Background(), nil)
	if err != nil || len(all) != 6 {
		t.Fatal(all, err)
	}
	for _, i := range all {
		if ran := map[string]bool{"i-taken": true, "i-silent": true, "i-running": true}; i.Ran != ran[i.ID] {
			t.Fatalf("ran: %+v", i)
		}
		if i.ID == "i-pending" || i.ID == "i-refused" {
			continue
		}
		wantStop := map[string]string{"i-taken": "2026-11-09 10:20:30", "i-ended": "2026-11-09 10:15:18"}[i.ID]
		stop := ""
		if !i.StoppedAt.IsZero() {
			stop = i.StoppedAt.Format(time.DateTime)
		}
		if i.Zone != "eu-central-1a" || stop != wantStop || i.Charged() != (i.ID == "i-running") || (i.FreeWithin == time.Hour) != (i.ID == "i-taken") {
			t.Fatalf("%+v", i)
		}
	}
}
