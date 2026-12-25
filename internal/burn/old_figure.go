// Package burn knows what is left of the monthly spending a person once set by
// hand, whose place the budget of a portfolio has taken.
package burn

import "encoding/json"

// SettingKey names the per-user setting in which a person once set their
// monthly spending by hand:
//
//	{"monthly_amount": "2500", "currency": "USD"}
//
// No figure is made of it any more. What is stored stays until its owner removes
// it by writing an empty object: whose budget it should become is theirs to say.
const SettingKey = "burn.v1"

// OldFigure is the figure in that setting in words, empty when there is none. One
// it cannot read is given as it is stored.
func OldFigure(raw []byte) string {
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil || v == nil {
		return string(raw)
	}
	if len(v) == 0 {
		return ""
	}
	monthly, okM := v["monthly_amount"].(string)
	currency, okC := v["currency"].(string)
	switch {
	case okM && okC && monthly == "" && currency == "" && len(v) == 2:
		return "" // cleared by empty fields, which meant the same
	case monthly == "" || currency == "":
		return string(raw)
	}
	return monthly + " " + currency
}
