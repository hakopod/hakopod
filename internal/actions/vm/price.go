package vm

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"time"
)

// Pricer is implemented by the clouds whose public prices Hakopod can read.
// Only an instance type, region and zone are sent to them.
type Pricer interface {
	// SpotPrices returns the spot prices of a type in a zone that applied
	// between from and to.
	SpotPrices(ctx context.Context, instanceType, zone string, from, to time.Time) (Prices, error)
	// OnDemandPrice returns the current on-demand list price of a type.
	OnDemandPrice(ctx context.Context, instanceType string) (Prices, error)
}

// ErrNoPrice means the cloud answered but lists no single price for this.
var ErrNoPrice = errors.New("the cloud lists no price for this machine")

// ErrPriceDenied means the capacity's credentials may not read this price.
var ErrPriceDenied = errors.New("the capacity may not read this price")

// Prices are Linux list prices for one hour of one machine.
type Prices struct {
	Points   []PricePoint
	Currency string
	Source   string
}

// PricePoint is a price from At until the next point.
type PricePoint struct {
	At      time.Time
	PerHour *big.Rat
}

// NewPrice parses a cloud's decimal price exactly.
func NewPrice(at time.Time, perHour string) (PricePoint, error) {
	v, ok := new(big.Rat).SetString(perHour)
	if !ok || v.Sign() <= 0 {
		return PricePoint{}, ErrNoPrice
	}
	return PricePoint{at, v}, nil
}

// Average is the price per hour of a machine that ran between from and to,
// weighted by time. AWS charges each UTC hour at the price in effect when that
// hour began; a single current price is the same for the whole run.
func (p Prices) Average(from, to time.Time) (*big.Rat, error) {
	if len(p.Points) == 0 {
		return nil, ErrNoPrice
	}
	points := slices.Clone(p.Points)
	slices.SortStableFunc(points, func(a, b PricePoint) int { return a.At.Compare(b.At) })
	if !to.After(from) {
		to = from.Add(time.Second)
	}
	total := new(big.Rat)
	for start := from; start.Before(to); {
		hour := start.Truncate(time.Hour)
		end := hour.Add(time.Hour)
		if end.After(to) {
			end = to
		}
		price := points[0].PerHour
		for _, point := range points {
			if point.At.After(hour) {
				break
			}
			price = point.PerHour
		}
		total.Add(total, new(big.Rat).Mul(price, new(big.Rat).SetInt64(int64(end.Sub(start)))))
		start = end
	}
	return total.Quo(total, new(big.Rat).SetInt64(int64(to.Sub(from)))), nil
}
