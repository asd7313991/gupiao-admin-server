package mobile

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	stock "api-server/api/app/v1/private/admin/platform/stock"
	"api-server/db/pgdb/system"
	"api-server/util/hkquote"
	"api-server/util/positionquote"
)

func parseAStockDetailSnapshot(body string, item system.StockSecurity, now time.Time) (securityDetailView, error) {
	code := positionquote.Symbol(item.Symbol)
	if code == "" || isHongKongSecurity(item) {
		return securityDetailView{}, fmt.Errorf("A股证券代码无效")
	}
	view, _, err := parseDetailCandidate(body, item, code, now)
	return view, err
}

func parseAStockDisplayDetail(body string, item system.StockSecurity, now time.Time) (securityDetailView, error) {
	code := positionquote.Symbol(item.Symbol)
	if code == "" || isHongKongSecurity(item) {
		return securityDetailView{}, fmt.Errorf("A股证券代码无效")
	}
	view, _, err := parseDetailCandidateForDisplay(body, item, code, now, true)
	if err == nil {
		if reference, referenceErr := positionquote.ClosingReference(item.Symbol,
			positionquote.Quote{Price: view.LastPrice, At: view.QuoteAt, Source: view.Source}, now); referenceErr == nil {
			view.CloseReferenceDate = reference.CloseReferenceDate
		}
		return view, nil
	}
	reference, referenceErr := positionquote.PreopenReference(body, item.Symbol, now)
	if referenceErr != nil {
		return securityDetailView{}, err
	}
	return securityDetailView{
		ID: item.ID, Code: item.Code, Symbol: item.Symbol, Name: item.Name, Market: item.Market,
		Exchange: item.Exchange, Board: item.Board, LastPrice: reference.Price,
		Source: reference.Source, QuoteAt: reference.At, UpdatedAt: now.Unix(),
		CloseReferenceDate: reference.CloseReferenceDate,
		SyncWarning:        stock.PriorityWarning(item.Symbol),
	}, nil
}

func parseHongKongDetailSnapshot(body string, item system.StockSecurity, now time.Time) (securityDetailView, []string, error) {
	if !isHongKongSecurity(item) || positionquote.Symbol(item.Symbol) == "" {
		return securityDetailView{}, nil, fmt.Errorf("港股证券代码无效")
	}
	var best securityDetailView
	var fields []string
	var failures []error
	for _, alias := range positionquote.TencentCodes(item.Symbol) {
		view, candidate, err := parseDetailCandidate(body, item, alias, now)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s：%w", alias, err))
			continue
		}
		if view.QuoteAt > best.QuoteAt {
			best, fields = view, candidate
		}
	}
	if fields == nil {
		return securityDetailView{}, nil, errors.Join(failures...)
	}
	return best, fields, nil
}

func parseDetailCandidate(body string, item system.StockSecurity, code string, now time.Time) (securityDetailView, []string, error) {
	return parseDetailCandidateForDisplay(body, item, code, now, false)
}

func parseDetailCandidateForDisplay(body string, item system.StockSecurity, code string, now time.Time, display bool) (securityDetailView, []string, error) {
	quotes, err := positionquote.Parse(body, map[string]string{code: item.Symbol}, now)
	if err != nil {
		return securityDetailView{}, nil, err
	}
	quote := quotes[item.Symbol]
	var fields []string
	for _, line := range strings.Split(body, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && key == "v_"+code {
			fields = strings.Split(strings.Trim(value, "\"\r\n "), "~")
			break
		}
	}
	if len(fields) <= 38 {
		return securityDetailView{}, nil, fmt.Errorf("完整报价字段缺失")
	}
	values := make(map[int]float64)
	for _, index := range []int{4, 5, 6, 31, 32, 33, 34, 37, 38} {
		value, err := strconv.ParseFloat(strings.TrimSpace(fields[index]), 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return securityDetailView{}, nil, fmt.Errorf("报价字段%d无效", index)
		}
		values[index] = value
	}
	previous, open, high, low := values[4], values[5], values[33], values[34]
	if previous <= 0 || open < 0 || high < 0 || low < 0 || values[6] < 0 || values[37] < 0 || values[38] < 0 {
		return securityDetailView{}, nil, fmt.Errorf("报价数值超出有效范围")
	}
	if math.Abs((quote.Price-previous)-values[31]) > 0.011 ||
		math.Abs((quote.Price-previous)/previous*100-values[32]) > 0.011 {
		return securityDetailView{}, nil, fmt.Errorf("昨收、价格和涨跌幅不一致")
	}
	// 集合竞价参考价可能不同于昨收，但尚无正式成交的开高低；仅供展示。
	noTrades := open == 0 && high == 0 && low == 0 && values[6] == 0 && values[37] == 0
	current := now.In(time.FixedZone("UTC+8", 8*3600))
	quoted := time.Unix(quote.At, 0).In(current.Location())
	minute, quotedMinute := current.Hour()*60+current.Minute(), quoted.Hour()*60+quoted.Minute()
	auctionReference := display && !isHongKongSecurity(item) && noTrades &&
		current.Weekday() != time.Saturday && current.Weekday() != time.Sunday &&
		minute >= 9*60+15 && minute < 9*60+30 &&
		quoted.Format(time.DateOnly) == current.Format(time.DateOnly) &&
		quotedMinute >= 9*60+15 && quotedMinute < 9*60+30 && quote.At <= now.Unix()
	if noTrades {
		if !auctionReference && math.Abs(quote.Price-previous) > 0.001 {
			return securityDetailView{}, nil, fmt.Errorf("无成交报价与昨收不一致")
		}
	} else if low <= 0 || open <= 0 || high < low ||
		quote.Price < low-0.001 || quote.Price > high+0.001 || open < low-0.001 || open > high+0.001 {
		return securityDetailView{}, nil, fmt.Errorf("现价、今开和高低价不一致")
	}
	amountScale := float64(10000)
	var metadata hkquote.Metadata
	if isHongKongSecurity(item) {
		amountScale = 1
		metadata, err = hkquote.ParseTencentMetadata(fields)
		if err != nil {
			return securityDetailView{}, nil, err
		}
	}
	return securityDetailView{
		Currency: metadata.Currency, LotSize: metadata.LotSize, SecurityKind: metadata.Kind,
		SnapshotValidated: !auctionReference, AuctionReference: auctionReference, SyncWarning: stock.PriorityWarning(item.Symbol),
		ID: item.ID, Code: item.Code, Symbol: item.Symbol, Name: item.Name, Market: item.Market,
		Exchange: item.Exchange, Board: item.Board, LastPrice: quote.Price, PrevClose: previous,
		Open: open, High: high, Low: low, ChangeRate: values[32], Volume: values[6],
		Amount: values[37] * amountScale, Turnover: values[38], Source: quote.Source,
		QuoteAt: quote.At, UpdatedAt: now.Unix(),
	}, fields, nil
}
