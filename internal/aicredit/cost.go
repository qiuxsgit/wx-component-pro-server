// Package aicredit calculates and settles workspace AI credits.
package aicredit

import (
	"errors"
	"math/big"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

const decimalScale int64 = 100_000_000

var ErrAmount = errors.New("AI 用量或计费金额无效")

type Charge struct {
	Price oaedit.PriceRates
	Usage *oaedit.TokenUsage
}

// Points rounds the sum of rated calls once and skips calls without final usage.
func Points(calls []Charge, markup, pointValue string) (int64, error) {
	multiplier, valid := oaedit.DecimalUnits(markup)
	point, validPoint := oaedit.DecimalUnits(pointValue)
	if !valid || !validPoint || multiplier < decimalScale || point <= 0 {
		return 0, ErrAmount
	}
	total := new(big.Int)
	for _, call := range calls {
		if call.Usage == nil {
			continue
		}
		units, err := rateUsage(call)
		if err != nil {
			return 0, err
		}
		total.Add(total, units)
	}
	total.Mul(total, big.NewInt(multiplier))
	denominator := new(big.Int).Mul(big.NewInt(point), big.NewInt(1_000_000*decimalScale))
	points, remainder := new(big.Int), new(big.Int)
	points.QuoRem(total, denominator, remainder)
	if remainder.Sign() > 0 {
		points.Add(points, big.NewInt(1))
	}
	if !points.IsInt64() {
		return 0, ErrAmount
	}
	return points.Int64(), nil
}

func rateUsage(call Charge) (*big.Int, error) {
	if call.Usage.CacheUnknown {
		hit, validHit := oaedit.DecimalUnits(call.Price.InputHitCost)
		miss, validMiss := oaedit.DecimalUnits(call.Price.InputMissCost)
		if !validHit || !validMiss || call.Usage.InputHit != 0 {
			return nil, ErrAmount
		}
		if hit > miss {
			call.Price.InputMissCost = call.Price.InputHitCost
		}
	}
	amount := new(big.Int)
	for _, part := range []struct {
		rate string
		used int64
	}{
		{call.Price.InputHitCost, call.Usage.InputHit},
		{call.Price.InputMissCost, call.Usage.InputMiss},
		{call.Price.OutputCost, call.Usage.Output},
	} {
		units, valid := oaedit.DecimalUnits(part.rate)
		if !valid || part.used < 0 {
			return nil, ErrAmount
		}
		amount.Add(amount, new(big.Int).Mul(big.NewInt(units), big.NewInt(part.used)))
	}
	return amount, nil
}
