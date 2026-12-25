package analytics

import (
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apiv1 "github.com/foxcool/greedy-eye/api/v1"
)

// TestBuildWithinBudgets: the budgets stand for their portfolios and the rest
// counts by what is spent. A rest that is not known leaves a number only when it
// was read and nothing was spent.
func TestBuildWithinBudgets(t *testing.T) {
	home := &apiv1.RunwayBudget{PortfolioName: "Home", Currency: "USD", MonthlyValue: new("150000")}
	trips := &apiv1.RunwayBudget{PortfolioName: "Trips", Currency: "USD", MonthlyValue: new("50000")}
	unrated := &apiv1.RunwayBudget{PortfolioName: "Bali", Currency: "IDR"}
	known500, zero := new(dec("500")), new(decimal.Zero)
	for name, tc := range map[string]struct {
		budgets                  []*apiv1.RunwayBudget
		rest                     restSpending
		monthly, months          string // empty: no number
		restValue, reason, notes string // the last two are parts
	}{
		"a portfolio without a budget counts by what is spent": {[]*apiv1.RunwayBudget{home, trips},
			restSpending{monthly: known500, seen: true, read: true}, "250000", "8.0", "50000", "", ""},
		"every portfolio has one": {[]*apiv1.RunwayBudget{home, trips},
			restSpending{unknown: "nothing is read", read: true}, "200000", "10.0", "0", "", ""},
		"nothing spent and all read": {[]*apiv1.RunwayBudget{home},
			restSpending{monthly: zero, read: true, where: []string{"Stocks"}}, "150000", "13.3", "0", "", ""},
		"nothing seen spent and not read": {[]*apiv1.RunwayBudget{home},
			restSpending{unknown: "too few months", where: []string{"Stocks", "account IBKR"}}, "", "", "", "nothing was seen spent from Stocks, account IBKR, but not everything", ""},
		"an observed zero that was not read": {[]*apiv1.RunwayBudget{home},
			restSpending{monthly: zero, where: []string{"Stocks"}}, "", "", "", "not everything there is read", ""},
		"seen spent and not known": {[]*apiv1.RunwayBudget{home},
			restSpending{seen: true, read: true, unknown: "too few months", where: []string{"Crypto"}}, "", "", "", "what is spent from Crypto is not known, and there is no budget for it: too few months", ""},
		"known and one account not read": {[]*apiv1.RunwayBudget{home},
			restSpending{monthly: known500, seen: true}, "200000", "10.0", "50000", "", "may be more"},
		"a budget with no rate": {[]*apiv1.RunwayBudget{home, unrated},
			restSpending{monthly: known500, seen: true, read: true}, "", "", "50000", "the budget of Bali is in IDR", ""},
		"no budgets, spending known": {nil,
			restSpending{monthly: known500, seen: true}, "50000", "40.0", "50000", "", ""},
		"no budgets, spending not known": {nil,
			restSpending{read: true, unknown: "too few months"}, "", "", "", "no portfolio has a budget", ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := buildWithinBudgets(liquiditySplit{liquid: dec("20000"), liquidStable: dec("2000")}, tc.budgets, tc.rest, decimal.Zero, 2)
			require.NoError(t, err)
			assert.Equal(t, tc.monthly, got.GetMonthlyValue())
			assert.Equal(t, tc.months, got.MonthsWithoutIncome.GetMonths())
			assert.Equal(t, tc.months, got.Months.GetMonths(), "there is no income")
			assert.Equal(t, tc.months != "", got.StableMonths.GetStatus() == known)
			assert.Equal(t, tc.restValue, got.GetRestValue())
			assert.Equal(t, tc.monthly == "", got.UnknownReason != "", "a reason comes in place of a number: %q", got.UnknownReason)
			assert.Contains(t, got.UnknownReason, tc.reason)
			if tc.monthly == "" {
				assert.Equal(t, burnUnknown, got.Months.GetStatus())
			}
			if tc.notes == "" {
				assert.Empty(t, got.Notes)
			} else {
				require.Len(t, got.Notes, 1)
				assert.Contains(t, got.Notes[0], tc.notes)
			}
		})
	}
}

func TestSeenSpending(t *testing.T) {
	assert.False(t, seenSpending(&apiv1.GetBurnResponse{Months: []*apiv1.BurnMonth{{Value: "0", OneOffValue: "900"}},
		Unvalued: []*apiv1.UnvaluedSpending{{Symbol: "SPAM"}}}))
	assert.True(t, seenSpending(&apiv1.GetBurnResponse{Months: []*apiv1.BurnMonth{{Value: "0"}, {Value: "100"}}}), "in a month that is not covered as well")
	assert.True(t, seenSpending(&apiv1.GetBurnResponse{Unvalued: []*apiv1.UnvaluedSpending{{PriceGap: true}}}))
}
