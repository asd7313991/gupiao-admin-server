package positionquote

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"api-server/util/positionsettlement"
)

func preopenDate(now time.Time) (string, error) {
	current := now.In(positionsettlement.Location)
	if current.Hour()*60+current.Minute() >= 9*60+15 {
		return "", fmt.Errorf("不在9:15前的收盘参考展示时段")
	}
	day, err := positionsettlement.PreviousTradingDay(current)
	if err != nil {
		return "", err
	}
	return day.Format(time.DateOnly), nil
}

// ClosingReference 只供只读展示使用，不放宽成交和风控报价的时效校验。
func ClosingReference(symbol string, quote Quote, now time.Time) (Quote, error) {
	date, err := preopenDate(now)
	if err != nil {
		return Quote{}, err
	}
	at := time.Unix(quote.At, 0).In(positionsettlement.Location)
	minute := at.Hour()*60 + at.Minute()
	if Symbol(symbol) == "" || strings.HasSuffix(symbol, ".HK") ||
		at.Format(time.DateOnly) != date || minute < 15*60 || minute >= 15*60+30 ||
		!validReferencePrice(quote.Price) || (quote.Source != "tencent" && quote.Source != "eastmoney") {
		return Quote{}, fmt.Errorf("不是上一交易日的有效收盘报价")
	}
	quote.CloseReferenceDate = date
	return quote, nil
}

func validReferencePrice(price float64) bool {
	return !math.IsNaN(price) && !math.IsInf(price, 0) && price > 0 && price <= 1_000_000
}

// PreopenReference 区分昨日收盘快照与今日盘前重置后的昨收字段，不拼接盘中报价。
func PreopenReference(body, symbol string, now time.Time) (Quote, error) {
	date, err := preopenDate(now)
	if err != nil {
		return Quote{}, err
	}
	code := Symbol(symbol)
	if code == "" || strings.HasSuffix(symbol, ".HK") {
		return Quote{}, fmt.Errorf("不是有效A股证券")
	}
	var fields []string
	for _, line := range strings.Split(body, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || key != "v_"+code {
			continue
		}
		if fields != nil {
			return Quote{}, fmt.Errorf("收盘参考返回重复报价")
		}
		fields = strings.Split(strings.Trim(value, "\"\r\n "), "~")
	}
	if len(fields) <= 30 || fields[2] != strings.Split(symbol, ".")[0] {
		return Quote{}, fmt.Errorf("收盘参考代码不匹配或字段缺失")
	}
	at, err := time.ParseInLocation("20060102150405", fields[30], positionsettlement.Location)
	if err != nil || at.Unix() > now.Unix() || at.Unix() <= 0 {
		return Quote{}, fmt.Errorf("收盘参考源端时间无效")
	}
	index := 3
	if at.Format(time.DateOnly) == now.In(positionsettlement.Location).Format(time.DateOnly) {
		index = 4
	} else if at.Format(time.DateOnly) != date || at.Hour()*60+at.Minute() < 15*60 || at.Hour()*60+at.Minute() >= 15*60+30 {
		return Quote{}, fmt.Errorf("收盘参考不是上一交易日收盘数据")
	}
	price, err := strconv.ParseFloat(strings.TrimSpace(fields[index]), 64)
	if err != nil || !validReferencePrice(price) {
		return Quote{}, fmt.Errorf("收盘参考价格无效")
	}
	return Quote{Price: price, At: at.Unix(), Source: "tencent", CloseReferenceDate: date}, nil
}
