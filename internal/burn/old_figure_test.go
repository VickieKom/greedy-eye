package burn

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOldFigure(t *testing.T) {
	for raw, want := range map[string]string{
		`{}`:                                  "",
		`{"monthly_amount":"","currency":""}`: "",
		`{"monthly_amount":"2500","currency":"USD"}`: "2500 USD",
		`{"monthly_amount":"2500"}`:                  `{"monthly_amount":"2500"}`,
		`null`:                                       "null",
		`{"monthly":"2500"}`:                         `{"monthly":"2500"}`,
		`{"monthly_amount":2500,"currency":"USD","note":"x"}`: `{"monthly_amount":2500,"currency":"USD","note":"x"}`,
	} {
		assert.Equal(t, want, OldFigure([]byte(raw)), raw)
	}
}
