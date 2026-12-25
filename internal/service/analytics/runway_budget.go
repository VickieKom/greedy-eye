package analytics

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"github.com/shopspring/decimal"

	apiv1 "github.com/foxcool/greedy-eye/api/v1"
	"github.com/foxcool/greedy-eye/internal/entity"
	"github.com/foxcool/greedy-eye/internal/quoting"
)

// The second runway: what a month costs if every portfolio with a budget keeps to
// it. A budget stands for all the regular spending of its portfolio, and the rest
// is what the burn observes over everything without one.

// sameSet refuses to go on when two terms of the runway were read over different
// portfolios: a mark or an access changed in between, and money of one set must
// not be divided by the spending of another. Which portfolios count is the
// portfolio service's to say, each time; nothing here works it out.
func sameSet(want, got []*apiv1.CountedPortfolio) error {
	same := len(want) == len(got)
	ids := map[string]bool{}
	for _, p := range want {
		ids[p.GetId()] = true
	}
	for _, p := range got {
		same = same && ids[p.GetId()]
	}
	if !same {
		return connect.NewError(connect.CodeAborted, errors.New("the portfolios counted in the runway changed while it was read; ask again"))
	}
	return nil
}

// budgetsOf is the budgets of the portfolios, in their order, at today's rates to
// the display currency.
func (h *Handler) budgetsOf(ctx context.Context, portfolios []*apiv1.CountedPortfolio, quoteAssetID string, scale uint32) ([]*apiv1.RunwayBudget, error) {
	var out []*apiv1.RunwayBudget
	var currencies []string
	for _, p := range portfolios {
		if p.GetBudgetAmount() == "" {
			continue
		}
		currencies = append(currencies, p.GetBudgetCurrencyAssetId())
		out = append(out, &apiv1.RunwayBudget{
			PortfolioId: p.GetId(), PortfolioName: p.GetName(),
			MonthlyAmount: p.GetBudgetAmount(), CurrencyAssetId: p.GetBudgetCurrencyAssetId(),
		})
	}
	if len(out) == 0 {
		return nil, nil
	}
	symbols := map[string]string{}
	if err := h.eachAsset(ctx, currencies, func(a *apiv1.Asset) { symbols[a.GetId()] = a.GetSymbol() }); err != nil {
		return nil, err
	}
	prices, err := quoting.Prefetch(ctx, h.mdClient, currencies, quoteAssetID)
	if err != nil {
		return nil, err
	}
	for _, b := range out {
		b.Currency = symbols[b.CurrencyAssetId]
		rates, _, err := quoting.Candidates(ctx, prices, h.log, b.CurrencyAssetId, quoteAssetID)
		if err != nil {
			return nil, err
		}
		if len(rates) == 0 {
			continue
		}
		monthly, err := decimal.NewFromString(b.MonthlyAmount)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("budget of portfolio %s: %w", b.PortfolioId, err))
		}
		b.MonthlyValue = new(monthly.Mul(quoting.Freshest(rates).Unit).Shift(entity.DecI32(scale)).Round(0).String())
	}
	return out, nil
}

// restSpending is what a month costs outside the budgets.
type restSpending struct {
	monthly *decimal.Decimal // nil when not known
	// seen is whether anything regular was seen spent there in the months observed.
	seen bool
	// read is whether every account there is read in full. Without it, nothing seen
	// spent does not mean that nothing was.
	read bool
	// unknown is why it is not known.
	unknown string
	// where names, for a rest that cannot be counted, what a budget is wanting for:
	// the portfolios without one that spending was seen in, or, when none was seen,
	// all of them and the accounts nothing reads.
	where []string
}

// counts says whether the rest can be added to the budgets: it is known, and a
// zero is one that was read.
func (r restSpending) counts() bool {
	if r.seen {
		return r.monthly != nil
	}
	return r.read
}

func restOf(burn *apiv1.GetBurnResponse) (restSpending, error) {
	out := restSpending{unknown: burn.GetObservedUnknownReason(), seen: seenSpending(burn), read: burn.GetReadInFull()}
	if burn.MonthlyValue != nil {
		v, err := unscaled(burn.GetMonthlyValue(), burn.GetValueDecimals())
		if err != nil {
			return out, connect.NewError(connect.CodeInternal, err)
		}
		out.monthly = &v
	}
	return out, nil
}

// seenSpending says whether a burn has any regular spending in its months, the
// ones it leaves out of the average included. An outflow in a token nothing
// prices is none: anybody can make one up.
func seenSpending(burn *apiv1.GetBurnResponse) bool {
	for _, m := range burn.GetMonths() {
		if strings.Trim(m.GetValue(), "0") != "" {
			return true
		}
	}
	for _, u := range burn.GetUnvalued() {
		if u.GetPriceGap() {
			return true
		}
	}
	return false
}

// readRest reads what is spent outside the budgets. all is the burn over
// everything, which is the rest while there are no budgets.
func (h *Handler) readRest(ctx context.Context, all *apiv1.GetBurnResponse, portfolios []*apiv1.CountedPortfolio, budgets []*apiv1.RunwayBudget, quoteAssetID string, includeExcluded bool) (restSpending, error) {
	if len(budgets) == 0 {
		return restOf(all)
	}
	except := make([]string, 0, len(budgets))
	for _, b := range budgets {
		except = append(except, b.PortfolioId)
	}
	resp, err := h.pfClient.GetBurn(ctx, connect.NewRequest(&apiv1.GetBurnRequest{
		QuoteAssetId: &quoteAssetID, IncludeExcludedPortfolios: &includeExcluded, ExceptPortfolioIds: except,
	}))
	if err != nil {
		return restSpending{}, err
	}
	unbudgeted := slices.DeleteFunc(slices.Clone(portfolios), func(p *apiv1.CountedPortfolio) bool { return slices.Contains(except, p.GetId()) })
	if err := sameSet(unbudgeted, resp.Msg.GetPortfolios()); err != nil {
		return restSpending{}, err
	}
	out, err := restOf(resp.Msg)
	if err != nil || out.counts() {
		return out, err
	}
	for _, p := range unbudgeted {
		if out.seen {
			// Which of them needs a budget.
			of, err := h.pfClient.GetBurn(ctx, connect.NewRequest(&apiv1.GetBurnRequest{QuoteAssetId: &quoteAssetID, PortfolioId: &p.Id}))
			if err != nil {
				return restSpending{}, err
			}
			if !seenSpending(of.Msg) {
				continue
			}
		}
		out.where = append(out.where, p.GetName())
	}
	if out.seen && len(out.where) == 0 {
		out.where = []string{"the accounts in no portfolio"}
	}
	if !out.seen {
		for _, u := range resp.Msg.GetUnread() {
			if name := u.GetAccountName(); name != "" {
				out.where = append(out.where, "account "+name)
			}
		}
	}
	return out, nil
}

// buildWithinBudgets adds the budgets to the rest and divides the same money by
// the sum. A budget with no rate, or a rest that cannot be counted, leaves no
// number and a reason.
func buildWithinBudgets(money liquiditySplit, budgets []*apiv1.RunwayBudget, rest restSpending, income decimal.Decimal, scale uint32) (*apiv1.RunwayWithinBudgets, error) {
	out := &apiv1.RunwayWithinBudgets{Budgets: budgets}
	raw := func(d decimal.Decimal) *string { return new(d.Shift(entity.DecI32(scale)).Round(0).String()) }
	var reasons []string
	planned := decimal.Zero
	for _, b := range budgets {
		if b.MonthlyValue == nil {
			reasons = append(reasons, fmt.Sprintf("the budget of %s is in %s, which has no current rate to the display currency", b.PortfolioName, b.Currency))
			continue
		}
		v, err := unscaled(b.GetMonthlyValue(), scale)
		if err != nil {
			return nil, err
		}
		planned = planned.Add(v)
	}
	if len(reasons) == 0 {
		out.BudgetsValue = raw(planned)
	}
	where := strings.Join(rest.where, ", ")
	switch {
	case len(budgets) == 0:
		// The same as by what is spent, whatever that is.
		if rest.monthly == nil {
			reasons = append(reasons, "no portfolio has a budget, and what is spent is not known: "+rest.unknown)
		}
	case !rest.counts() && rest.seen:
		reasons = append(reasons, fmt.Sprintf("what is spent from %s is not known, and there is no budget for it: %s", where, rest.unknown))
		rest.monthly = nil
	case !rest.counts():
		reasons = append(reasons, fmt.Sprintf("nothing was seen spent from %s, but not everything there is read, and there is no budget for it", where))
		rest.monthly = nil
	case rest.monthly == nil:
		rest.monthly = new(decimal.Zero)
	case !rest.read:
		out.Notes = append(out.Notes, "what is spent without a budget is counted as observed, and not every account there is read, so it may be more")
	}
	if rest.monthly != nil {
		out.RestValue = raw(*rest.monthly)
	}
	var monthly *decimal.Decimal
	if len(reasons) == 0 {
		monthly = new(planned.Add(*rest.monthly))
		out.MonthlyValue = raw(*monthly)
	}
	out.UnknownReason = strings.Join(reasons, "; ")
	lasts := buildRunway(money, monthly, income)
	out.Months, out.MonthsWithoutIncome, out.StableMonths = lasts.withIncome, lasts.withoutIncome, lasts.stableOnly
	return out, nil
}
