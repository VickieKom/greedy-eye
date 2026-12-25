package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/shopspring/decimal"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	apiv1 "github.com/foxcool/greedy-eye/api/v1"
	"github.com/foxcool/greedy-eye/internal/eyectl/backend"
)

// registerBudgetTool wires the read-only budget tool. The budget is on the
// portfolio and what was spent of it in the spending report; the tool sets one
// against the other.
func registerBudgetTool(s *server.MCPServer, c *backend.Clients) {
	s.AddTool(
		mcp.NewTool("eye_get_budget",
			readOnlyTool(),
			mcp.WithDescription("Say how the monthly budget of ONE portfolio stands in a month: the plan, what was spent of "+
				"it and what is left (negative when overspent). A budget is a guide the owner or an editor set; it stops "+
				"nothing. The figures are in the budget's own currency and the same for everybody who sees the portfolio. "+
				"Unclassified outflows count as spent; `unclassified_value_human` says how much that is. One-off spends "+
				"are shown apart and use up nothing. "+
				"NEVER quote what is left alone: report `budget_note`, which has what may be missing or be no spending. "+
				"A past month is set against the budget of today: earlier budgets are not kept. "+
				"`has_budget` false means that none is set: that is not a budget of zero. "+crossChainSwapWarning+" Read-only."),
			mcp.WithString("portfolio_id", mcp.Required(), mcp.Description("Portfolio UUID, from eye_list_portfolios.")),
			mcp.WithString("month", mcp.Required(), mcp.Description("Calendar month, UTC: YYYY-MM. The current one unless the user asks for another.")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id, err := req.RequireString("portfolio_id")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			text, err := req.RequireString("month")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			month, err := time.Parse("2006-01", text)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("month %q is not YYYY-MM", text)), nil
			}
			out, err := budgetOf(ctx, c, id, month)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return resultJSON(out)
		},
	)
}

func budgetOf(ctx context.Context, c *backend.Clients, portfolioID string, month time.Time) (map[string]any, error) {
	resp, err := c.Portfolio.GetPortfolio(ctx, connect.NewRequest(&apiv1.GetPortfolioRequest{Id: portfolioID}))
	if err != nil {
		return nil, err
	}
	p := resp.Msg
	out := map[string]any{"portfolio_id": p.GetId(), "portfolio_name": p.GetName(), "has_budget": p.GetBudgetAmount() != ""}
	if p.GetBudgetAmount() == "" {
		out["budget_note"] = "This portfolio has no budget. That is not a budget of zero."
		return out, nil
	}
	end := month.AddDate(0, 1, 0)
	report, err := c.Portfolio.GetSpendingReport(ctx, connect.NewRequest(&apiv1.GetSpendingReportRequest{
		PortfolioId: &portfolioID, QuoteAssetId: &p.BudgetCurrencyAssetId, From: timestamppb.New(month), To: timestamppb.New(end),
	}))
	if err != nil {
		return nil, err
	}
	spending := spendingExtras(ctx, c, report.Msg)
	currency := fmt.Sprint(spending["currency"])
	plan, err := decimal.NewFromString(p.GetBudgetAmount())
	if err != nil {
		return nil, fmt.Errorf("budget %q: %w", p.GetBudgetAmount(), err)
	}
	value := func(raw string) decimal.Decimal {
		v, bad := decimal.NewFromString(raw)
		if bad != nil && err == nil {
			err = fmt.Errorf("spending %q: %w", raw, bad)
		}
		return v.Shift(-int32(report.Msg.GetValueDecimals())) // #nosec G115 -- a handful of decimals
	}
	oneOff, unclassified := value(report.Msg.GetOneOffValue()), value(report.Msg.GetUnclassifiedValue())
	spent := value(report.Msg.GetValue()).Sub(oneOff)
	if err != nil {
		return nil, err
	}
	left := plan.Sub(spent)
	for name, v := range map[string]decimal.Decimal{"plan": plan, "spent": spent, "unclassified": unclassified, "one_off": oneOff, "left": left} {
		out[name+"_value_human"] = v.String()
	}

	how := fmt.Sprintf("%s %s is left", left, currency)
	if left.IsNegative() {
		how = fmt.Sprintf("it is OVERSPENT by %s %s", left.Neg(), currency)
	}
	over := ""
	if end.After(time.Now()) {
		over = ", not over yet"
	}
	note := fmt.Sprintf("%s%s: of %s %s, %s was spent and %s. %s of the spending is unclassified and may be none.",
		month.Format("2006-01"), over, plan, currency, spent, how, unclassified)
	if !oneOff.IsZero() {
		note += fmt.Sprintf(" One-off spends of %s %s are not in it.", oneOff, currency)
	}
	out["month"], out["currency"] = month.Format("2006-01"), currency
	out["budget_note"] = note + " The spending in full: " + fmt.Sprint(spending["spending_note"])
	out["rows_human"] = spending["rows_human"]
	return out, nil
}

// registerBudgetWriteTool wires the tool that sets a budget, under the same
// ENABLE_MUTATIONS gate as the other write tools.
func registerBudgetWriteTool(s *server.MCPServer, c *backend.Clients) {
	s.AddTool(
		mcp.NewTool("eye_set_budget",
			writeTool(true, true),
			mcp.WithDescription("Set, change or remove the monthly budget of one portfolio. The amount is the USER's to "+
				"name: never set one you worked out yourself. It is a guide and stops nothing. Everybody who sees the "+
				"portfolio sees it, and the earlier one is not kept. The runway then also says how long the money lasts within the "+
				"budgets. "+
				"Simulation-first: dry_run defaults to true and answers with the current and the new budget; show both "+
				"and repeat with dry_run=false only after the user confirms."),
			mcp.WithString("portfolio_id", mcp.Required(), mcp.Description("Portfolio UUID, from eye_list_portfolios. The user's "+
				"own, or one they have edit access to.")),
			mcp.WithString("monthly_amount", mcp.Description("Positive monthly amount in units of currency, "+amountFormat+
				". Give it with currency, or pass remove=true instead.")),
			mcp.WithString("currency", mcp.Description("Currency of the amount: ticker (e.g. USD) or asset UUID. It must be "+
				"in the catalogue.")),
			mcp.WithBoolean("remove", mcp.Description("Remove the budget. Not together with monthly_amount or currency.")),
			mcp.WithBoolean("dry_run", mcp.Description("Plan without writing. Defaults to true — pass false only to commit a confirmed plan.")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			next, err := budgetArgs(req)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			out, err := setBudget(ctx, c, next, req.GetBool("dry_run", true)) // default to the safe path
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return resultJSON(out)
		},
	)
}

// budgetArgs reads what to set. The arguments are type-checked here because the
// typed getters turn a value of the wrong type into the default.
func budgetArgs(req mcp.CallToolRequest) (*apiv1.SetBudgetRequest, error) {
	id, err := req.RequireString("portfolio_id")
	if err != nil {
		return nil, err
	}
	out := &apiv1.SetBudgetRequest{PortfolioId: id}
	args := req.GetArguments()
	for name, dst := range map[string]*string{"monthly_amount": &out.MonthlyAmount, "currency": &out.Currency} {
		raw, given := args[name]
		if !given || raw == nil {
			continue
		}
		text, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("%s must be a string", name)
		}
		*dst = strings.TrimSpace(text)
	}
	if raw, given := args["remove"]; given && raw != nil {
		var ok bool
		if out.Remove, ok = raw.(bool); !ok {
			return nil, errors.New("remove must be true or false")
		}
	}
	switch {
	case out.Remove && (out.MonthlyAmount != "" || out.Currency != ""):
		return nil, errors.New("remove=true takes no monthly_amount or currency")
	case out.Remove:
	case out.MonthlyAmount == "" || out.Currency == "":
		return nil, errors.New("monthly_amount and currency are required together, or remove=true to remove the budget")
	case !positiveAmount(out.MonthlyAmount):
		return nil, fmt.Errorf("monthly_amount %q is not a positive %s", out.MonthlyAmount, amountFormat)
	}
	return out, nil
}

// setBudget plans or writes a budget. The RPC has no dry run, so the plan is
// composed here from the budget it would replace.
func setBudget(ctx context.Context, c *backend.Clients, next *apiv1.SetBudgetRequest, dryRun bool) (map[string]any, error) {
	current, err := c.Portfolio.GetPortfolio(ctx, connect.NewRequest(&apiv1.GetPortfolioRequest{Id: next.PortfolioId}))
	if err != nil {
		return nil, err
	}
	was := current.Msg
	out := map[string]any{"dry_run": dryRun, "portfolio_id": next.PortfolioId, "portfolio_name": was.GetName(),
		"current": describeBudget(ctx, c, was.GetBudgetAmount(), was.GetBudgetCurrencyAssetId())}
	if !dryRun {
		resp, err := c.Portfolio.SetBudget(ctx, connect.NewRequest(next))
		if err != nil {
			return nil, err
		}
		out["new"] = describeBudget(ctx, c, resp.Msg.GetBudgetAmount(), resp.Msg.GetBudgetCurrencyAssetId())
		return out, nil
	}

	effect, planned, currencyID := "Everybody who sees the portfolio will see this budget. The earlier one is not kept.", "not set", ""
	if !next.Remove {
		asset, err := c.MarketData.GetAsset(ctx, connect.NewRequest(&apiv1.GetAssetRequest{Id: next.Currency}))
		if connect.CodeOf(err) == connect.CodeNotFound {
			return nil, fmt.Errorf("currency %s is not in the catalogue: %w", next.Currency, err)
		}
		if err != nil {
			return nil, err
		}
		currencyID, planned = asset.Msg.GetId(), next.MonthlyAmount+" "+asset.Msg.GetSymbol()+" a month"
	}
	switch {
	case next.Remove && was.GetBudgetAmount() == "",
		!next.Remove && was.GetBudgetCurrencyAssetId() == currencyID && sameDecimal(was.GetBudgetAmount(), next.MonthlyAmount):
		effect = "Nothing would change."
	case next.Remove:
		effect = "The portfolio will have no budget; the runway counts it by what is spent."
	}
	out["new"], out["effect"] = planned, effect
	out["confirm_with"] = "Repeat this call with dry_run=false to commit."
	return out, nil
}

func describeBudget(ctx context.Context, c *backend.Clients, amount, currencyAssetID string) string {
	if amount == "" {
		return "not set"
	}
	currency, _ := quoteLabel(ctx, c, currencyAssetID) // the id when it has no name to give
	return amount + " " + currency + " a month"
}

// addWithinBudgets replaces the raw second runway with one in currency units.
func addWithinBudgets(extras map[string]any, resp *apiv1.GetRunwayResponse) error {
	within := resp.GetWithinBudgets()
	if within == nil {
		return nil
	}
	short := &apiv1.RunwayWithinBudgets{}
	proto.Merge(short, within)
	out, err := protoMap(short)
	if err != nil {
		return err
	}
	vd := resp.GetValueDecimals()
	for name, m := range map[string]*apiv1.RunwayMonths{
		"months": within.GetMonths(), "months_without_income": within.GetMonthsWithoutIncome(), "stable_months": within.GetStableMonths(),
	} {
		out[name] = runwayLength(m, within.GetUnknownReason())
	}
	for name, v := range map[string]*string{
		"monthly_value_human": within.MonthlyValue, "budgets_value_human": within.BudgetsValue, "rest_value_human": within.RestValue,
	} {
		if v != nil {
			out[name] = scaledDecimal(*v, vd)
		}
	}
	extras["within_budgets"] = out
	return nil
}

// withinBudgetsPhrase is the second runway in words; empty while no portfolio has
// a budget, when it would only repeat the first.
func withinBudgetsPhrase(resp *apiv1.GetRunwayResponse, currency string) string {
	within := resp.GetWithinBudgets()
	if len(within.GetBudgets()) == 0 {
		return ""
	}
	vd := resp.GetValueDecimals()
	names := make([]string, 0, len(within.GetBudgets()))
	for _, b := range within.GetBudgets() {
		names = append(names, fmt.Sprintf("%s (%s %s)", b.GetPortfolioName(), b.GetMonthlyAmount(), b.GetCurrency()))
	}
	parts := []string{fmt.Sprintf("Within the budgets of %s: %s; if the income stops: %s; on the stable part alone: %s.",
		strings.Join(names, ", "), lengthPhrase(within.GetMonths(), within.GetUnknownReason()),
		lengthPhrase(within.GetMonthsWithoutIncome(), within.GetUnknownReason()), lengthPhrase(within.GetStableMonths(), within.GetUnknownReason()))}
	if within.MonthlyValue != nil {
		parts = append(parts, fmt.Sprintf("That is %s %s a month, of which %s is observed spending of what has no budget.",
			scaledDecimal(within.GetMonthlyValue(), vd), currency, scaledDecimal(within.GetRestValue(), vd)))
	}
	for _, n := range within.GetNotes() {
		parts = append(parts, "Note: "+n+".")
	}
	return strings.Join(parts, " ")
}
