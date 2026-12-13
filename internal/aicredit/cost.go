// Package aicredit calculates and settles workspace AI credits.
package aicredit

import (
	"errors"
	"math/big"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

const decimalScale int64 = 100_000_000

var ErrAmount = errors.New("AI 用量或计费金额无效")

func maxDecimal(a, b string) string {
	x, _ := oaedit.DecimalUnits(a)
	y, _ := oaedit.DecimalUnits(b)
	if y > x {
		return b
	}
	return a
}

type Charge struct {
	Price      oaedit.PriceRates
	Usage      *oaedit.TokenUsage
	ImageUsage *oaedit.ImageUsage
	Meter      oaedit.PriceMeter
	Markup     string
}

// Points rounds the sum of rated calls once and skips calls without final usage.
func Points(calls []Charge, markup, pointValue string) (int64, error) {
	defaultMultiplier, valid := oaedit.DecimalUnits(markup)
	point, validPoint := oaedit.DecimalUnits(pointValue)
	if !valid || !validPoint || defaultMultiplier < decimalScale || point <= 0 {
		return 0, ErrAmount
	}
	total := new(big.Int)
	for _, call := range calls {
		if call.Usage == nil && call.ImageUsage == nil {
			continue
		}
		units, err := rateUsage(call)
		if err != nil {
			return 0, err
		}
		multiplier := defaultMultiplier
		if call.Markup != "" {
			value, ok := oaedit.DecimalUnits(call.Markup)
			if !ok || value < decimalScale {
				return 0, ErrAmount
			}
			multiplier = value
		}
		total.Add(total, units.Mul(units, big.NewInt(multiplier)))
	}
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
	if call.ImageUsage != nil {
		return rateImageUsage(call)
	}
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
	return rateParts([]ratePart{
		{call.Price.InputHitCost, call.Usage.InputHit},
		{call.Price.InputMissCost, call.Usage.InputMiss},
		{call.Price.OutputCost, call.Usage.Output},
	})
}

type ratePart struct {
	rate string
	used int64
}

func rateParts(parts []ratePart) (*big.Int, error) {
	amount := new(big.Int)
	for _, part := range parts {
		if part.used == 0 {
			continue
		}
		units, valid := oaedit.DecimalUnits(part.rate)
		if !valid || part.used < 0 {
			return nil, ErrAmount
		}
		amount.Add(amount, new(big.Int).Mul(big.NewInt(units), big.NewInt(part.used)))
	}
	return amount, nil
}

func rateImageUsage(call Charge) (*big.Int, error) {
	p, u := call.Price, call.ImageUsage
	switch call.Meter {
	case oaedit.ImageCount:
		first := p.FirstImageCost
		if first == "" {
			first = p.InputImageCost
		}
		count, err := rateParts([]ratePart{
			{first, min(u.InputImages, 1)}, {p.InputImageCost, max(0, u.InputImages-1)}, {p.OutputImageCost, u.OutputImages},
		})
		if err != nil {
			return nil, err
		}
		return count.Mul(count, big.NewInt(1_000_000)), nil
	case oaedit.ImageToken:
		return rateParts([]ratePart{
			{p.TextInputCost, u.TextInput}, {p.ImageInputCost, u.ImageInput},
			{p.CachedTextInputCost, u.CachedTextInput}, {p.CachedImageInputCost, u.CachedImageInput},
			{p.TextOutputCost, u.TextOutput}, {p.ImageOutputCost, u.ImageOutput},
		})
	default:
		return nil, ErrAmount
	}
}
