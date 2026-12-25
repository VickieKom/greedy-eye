//go:build integration

package postgres

import (
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/foxcool/greedy-eye/api/v1"
	"github.com/foxcool/greedy-eye/internal/entity"
)

func (f *sharedFixture) setBudget(u *entity.User, portfolioID, monthly, currency string) (*apiv1.Portfolio, error) {
	resp, err := f.handler.SetBudget(f.as(u), connect.NewRequest(&apiv1.SetBudgetRequest{PortfolioId: portfolioID, MonthlyAmount: monthly, Currency: currency}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

// budgetOf is the budget on main as u reads it, alone and in the list.
func (f *sharedFixture) budgetOf(t *testing.T, u *entity.User) (amount, currencyID string) {
	t.Helper()
	one, err := f.handler.GetPortfolio(f.as(u), connect.NewRequest(&apiv1.GetPortfolioRequest{Id: f.main.ID}))
	require.NoError(t, err)
	list, err := f.handler.ListPortfolios(f.as(u), connect.NewRequest(&apiv1.ListPortfoliosRequest{SharedWithMe: u.ID != f.user.ID}))
	require.NoError(t, err)
	for _, p := range list.Msg.Portfolios {
		if p.Id == f.main.ID {
			assert.Equal(t, one.Msg.BudgetAmount, p.BudgetAmount)
			assert.Equal(t, one.Msg.BudgetCurrencyAssetId, p.BudgetCurrencyAssetId)
		}
	}
	return one.Msg.BudgetAmount, one.Msg.BudgetCurrencyAssetId
}

// The owner and an editor set the budget, a viewer reads it, and nobody else may
// do either. An administrator's role reads it and sets none.
func TestSetBudget_WhoMay(t *testing.T) {
	f := newSharedFixture(t)
	amount, currency := f.budgetOf(t, f.partner)
	assert.Empty(t, amount+currency)

	_, err := testDB.Pool.Exec(f.ctx, `UPDATE portfolios SET data = '{"note": "mine"}' WHERE id = $1`, f.main.ID)
	require.NoError(t, err)
	set, err := f.setBudget(f.user, f.main.ID, "2500.50", f.usd.Symbol)
	require.NoError(t, err)
	assert.NotEmpty(t, set.Data)
	assert.Equal(t, "2500.5", set.BudgetAmount)
	assert.Equal(t, f.usd.ID, set.BudgetCurrencyAssetId, "a symbol is stored as the asset")
	_, err = f.setBudget(f.partner, f.main.ID, "1", f.usd.ID)
	assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err), "a viewer")
	for _, u := range []*entity.User{f.user, f.partner} {
		amount, currency = f.budgetOf(t, u)
		assert.Equal(t, "2500.5 "+f.usd.ID, amount+" "+currency)
	}

	f.gives(t, entity.AccessEdit)
	set, err = f.setBudget(f.partner, f.main.ID, "3000", f.usdt.ID)
	require.NoError(t, err)
	assert.Empty(t, set.Data, "answered as a guest")
	amount, currency = f.budgetOf(t, f.user)
	assert.Equal(t, "3000 "+f.usdt.ID, amount+" "+currency)

	f.shares(t, false)
	admin := *f.partner
	admin.Roles = []string{"admin"}
	for name, u := range map[string]*entity.User{"after access ended": f.partner, "an administrator": &admin} {
		_, err = f.setBudget(u, f.main.ID, "1", f.usd.ID)
		assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err), name)
	}
	amount, _ = f.budgetOf(t, &admin)
	assert.Equal(t, "3000", amount)

	_, err = f.handler.SetBudget(f.owner(), connect.NewRequest(&apiv1.SetBudgetRequest{PortfolioId: f.main.ID, Remove: true}))
	require.NoError(t, err)
	amount, currency = f.budgetOf(t, f.user)
	assert.Empty(t, amount+currency)
}

func TestSetBudget_Refusals(t *testing.T) {
	f := newSharedFixture(t)
	for name, req := range map[string]*apiv1.SetBudgetRequest{
		"zero":                  {MonthlyAmount: "0", Currency: f.usd.ID},
		"negative":              {MonthlyAmount: "-1", Currency: f.usd.ID},
		"an exponent":           {MonthlyAmount: "1e3", Currency: f.usd.ID},
		"no currency":           {MonthlyAmount: "10"},
		"no amount":             {Currency: f.usd.ID},
		"nothing":               {},
		"removed with a figure": {Remove: true, MonthlyAmount: "10", Currency: f.usd.ID},
	} {
		req.PortfolioId = f.main.ID
		_, err := f.handler.SetBudget(f.owner(), connect.NewRequest(req))
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), name)
	}
	_, err := f.setBudget(f.user, f.main.ID, "10", "NOSUCH")
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
	amount, _ := f.budgetOf(t, f.user)
	assert.Empty(t, amount)
}

// An ordinary edit neither changes nor wipes a budget, whether the client that
// makes it knows of budgets or not, and says what it is.
func TestUpdatePortfolio_LeavesTheBudget(t *testing.T) {
	f := newSharedFixture(t)
	_, err := f.setBudget(f.user, f.main.ID, "2500", f.usd.ID)
	require.NoError(t, err)
	all := []string{"name", "description", "data", "excluded_from_totals"}
	for name, sent := range map[string]*apiv1.Portfolio{
		"an old client":        {Id: f.main.ID, Name: "renamed", Data: map[string]*anypb.Any{}},
		"one that sends other": {Id: f.main.ID, Name: "again", BudgetAmount: "1", BudgetCurrencyAssetId: f.usdt.ID},
	} {
		got, err := f.handler.UpdatePortfolio(f.owner(), connect.NewRequest(&apiv1.UpdatePortfolioRequest{Portfolio: sent, UpdateMask: &fieldmaskpb.FieldMask{Paths: all}}))
		require.NoError(t, err, name)
		assert.Equal(t, sent.Name, got.Msg.Name, name)
		assert.Equal(t, "2500", got.Msg.BudgetAmount, name)
		amount, currency := f.budgetOf(t, f.user)
		assert.Equal(t, "2500 "+f.usd.ID, amount+" "+currency, name)
	}
	_, err = f.handler.UpdatePortfolio(f.owner(), connect.NewRequest(&apiv1.UpdatePortfolioRequest{
		Portfolio: &apiv1.Portfolio{Id: f.main.ID, BudgetAmount: "1"}, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"budget_amount"}}}))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	made, err := f.handler.CreatePortfolio(f.owner(), connect.NewRequest(&apiv1.CreatePortfolioRequest{
		Portfolio: &apiv1.Portfolio{Name: "new", BudgetAmount: "1", BudgetCurrencyAssetId: f.usd.ID}}))
	require.NoError(t, err)
	assert.Empty(t, made.Msg.BudgetAmount)
}

// What was spent of a budget is the spending report of the portfolio over the
// month: the same for the owner and a guest, with one-offs and what nobody has
// classified apart, and with why it may be short.
func TestSpendingReport_OfTheMonthOfABudget(t *testing.T) {
	f := newSharedFixture(t)
	now := time.Now().UTC()
	f.price(t, f.usdt.ID, "test", "1", now)
	f.spend(t, f.hot.ID, "0xshop", "100", now, entity.ExpenseSpend, f.food)
	f.spend(t, f.hot.ID, "0xsomebody", "40", now, "", "")
	f.spend(t, f.hot.ID, "0xlandlord", "70", now, entity.ExpenseOneOff, f.food)
	f.spend(t, f.hot.ID, "0xcold", "300", now, "", "")  // to the owner's own
	f.spend(t, f.cold.ID, "0xshop", "500", now, "", "") // from another portfolio
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	report := func(u *entity.User) *apiv1.GetSpendingReportResponse {
		t.Helper()
		resp, err := f.handler.GetSpendingReport(f.as(u), connect.NewRequest(&apiv1.GetSpendingReportRequest{
			PortfolioId: &f.main.ID, QuoteAssetId: &f.usd.ID, From: timestamppb.New(month), To: timestamppb.New(month.AddDate(0, 1, 0))}))
		require.NoError(t, err)
		return resp.Msg
	}
	owner, guest := report(f.user), report(f.partner)
	assert.Equal(t, "21000", owner.Value)
	assert.Equal(t, "7000", owner.OneOffValue)
	assert.Equal(t, "4000", owner.UnclassifiedValue)
	assert.Empty(t, owner.Gaps)
	assert.Empty(t, owner.Unread)
	requireEqual(t, owner, guest, "report")

	_, err := testDB.Pool.Exec(f.ctx, "UPDATE ledger_cursors SET covered_until = $1 WHERE account_id = $2", now.AddDate(0, 0, -3), f.hot.ID)
	require.NoError(t, err)
	owner, guest = report(f.user), report(f.partner)
	assert.Equal(t, owner.Value, guest.Value)
	require.Len(t, owner.Gaps, 1)
	assert.Contains(t, owner.Gaps[0], "read only up to")
	require.Len(t, guest.Gaps, 1)
	assert.Contains(t, guest.Gaps[0], "may be missing")
	assert.NotContains(t, guest.Gaps[0], "read")
}

// The runway within the budgets counts a budget for its portfolio and what is
// spent for the others, and has no number while that is not known.
func TestRunway_WithinBudgets(t *testing.T) {
	f := newSharedFixture(t)
	within := func(u *entity.User) *apiv1.RunwayWithinBudgets {
		t.Helper()
		return f.figures(t, u).WithinBudgets
	}
	runway := f.figures(t, f.user)
	assert.Equal(t, "100000", runway.WithinBudgets.GetMonthlyValue(), "no budgets: what is spent")
	requireEqual(t, runway.Months, runway.WithinBudgets.Months, "and the same length")

	_, err := f.setBudget(f.user, f.main.ID, "500", f.usd.ID)
	require.NoError(t, err)
	got := within(f.user)
	assert.Equal(t, "50000", got.GetMonthlyValue(), "not the 1000 that is spent there")
	assert.Equal(t, "0", got.GetRestValue())
	assert.Equal(t, "25.0", got.MonthsWithoutIncome.GetMonths(), "12500 / 500")
	assert.Equal(t, "12.5", f.figures(t, f.user).MonthsWithoutIncome.GetMonths(), "the length by what is spent stays")
	require.Len(t, got.Budgets, 1)
	assert.Equal(t, "SPDUSD", got.Budgets[0].Currency)
	assert.Equal(t, "main", got.Budgets[0].PortfolioName)

	// The other person with the same set reads the same.
	f.marks(t, f.partner, f.main.ID, nil, new(true))
	assert.Equal(t, "50000", within(f.partner).GetMonthlyValue())

	// Another portfolio without a budget: not read, then read, then spent from.
	f.marks(t, f.user, f.aside.ID, nil, new(true))
	got = within(f.user)
	assert.Nil(t, got.MonthlyValue)
	assert.Equal(t, apiv1.RunwayStatus_RUNWAY_STATUS_BURN_UNKNOWN, got.Months.Status)
	assert.Contains(t, got.UnknownReason, "nothing was seen spent from aside, account cold")
	f.read(t, f.cold, "bsc", time.Now())
	assert.Equal(t, "50000", within(f.user).GetMonthlyValue(), "read, and nothing was spent")
	f.spend(t, f.cold.ID, "0xshop", "1", f.months[0].AddDate(0, 0, -9), "", "")
	f.spend(t, f.cold.ID, "0xshop", "1200", f.months[2].AddDate(0, 0, 9), "", "")
	got = within(f.user)
	assert.Equal(t, "20000", got.GetRestValue(), "1200 over six months")
	assert.Equal(t, "70000", got.GetMonthlyValue())
	f.read(t, f.cold, "bsc", f.months[1])
	got = within(f.user)
	assert.Nil(t, got.MonthlyValue)
	assert.Contains(t, got.UnknownReason, "what is spent from aside is not known, and there is no budget for it")

	// A budget there takes the place of what is not known.
	_, err = f.setBudget(f.user, f.aside.ID, "100", f.usd.ID)
	require.NoError(t, err)
	assert.Equal(t, "60000", within(f.user).GetMonthlyValue())
	unrated, err := f.assets.CreateAsset(f.ctx, &entity.Asset{Symbol: "BGTTHB", Name: "Budget THB", Type: entity.AssetTypeForex})
	require.NoError(t, err)
	_, err = f.setBudget(f.user, f.aside.ID, "100", unrated.ID)
	require.NoError(t, err)
	assert.Contains(t, within(f.user).UnknownReason, "the budget of aside is in BGTTHB")
	f.price(t, unrated.ID, "test", "0.5", time.Now())
	assert.Equal(t, "55000", within(f.user).GetMonthlyValue())
}

// What a caller leaves out of the burn is out of it, and the rest is as it was.
func TestGetBurn_Except(t *testing.T) {
	f := newSharedFixture(t)
	f.spend(t, f.manual.ID, "0xshop", "60", f.months[1].AddDate(0, 0, 9), "", "")
	burn := func(req *apiv1.GetBurnRequest) (*apiv1.GetBurnResponse, error) {
		req.QuoteAssetId = &f.usd.ID
		resp, err := f.handler.GetBurn(f.owner(), connect.NewRequest(req))
		if err != nil {
			return nil, err
		}
		return resp.Msg, nil
	}
	got, err := burn(&apiv1.GetBurnRequest{ExceptPortfolioIds: []string{f.main.ID, f.aside.ID, "nonsense"}})
	require.NoError(t, err)
	assert.Equal(t, "6000", got.Months[1].Value, "the account in no portfolio")
	assert.True(t, got.ReadInFull)
	all, err := burn(&apiv1.GetBurnRequest{})
	require.NoError(t, err)
	assert.Equal(t, "106000", all.Months[1].Value)
	_, err = burn(&apiv1.GetBurnRequest{PortfolioId: &f.main.ID, ExceptPortfolioIds: []string{f.aside.ID}})
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
}
