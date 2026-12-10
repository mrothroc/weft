package model

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// WSJFFactors are the four integral judgments used to prioritize a task.
type WSJFFactors struct {
	UserValue       int `json:"wsjf_user_value"`
	TimeCriticality int `json:"wsjf_time_criticality"`
	RiskReduction   int `json:"wsjf_risk_reduction"`
	JobSize         int `json:"wsjf_job_size"`
}

// TaskWSJF is a complete, attributed set of factors. A nil value means unscored.
type TaskWSJF struct {
	WSJFFactors
	ScoredBy string    `json:"wsjf_scored_by"`
	ScoredAt time.Time `json:"wsjf_scored_at"`
}

// WSJFHundredths rounds the score to hundredths, with positive halves rounding up.
// The caller supplies validated factors.
func WSJFHundredths(f WSJFFactors) int {
	sum := f.UserValue + f.TimeCriticality + f.RiskReduction
	return (200*sum + f.JobSize) / (2 * f.JobSize)
}

// FormatWSJF projects a validated scorecard as a fixed-precision decimal.
func FormatWSJF(score *TaskWSJF) string {
	if score == nil {
		return ""
	}
	hundredths := WSJFHundredths(score.WSJFFactors)
	return fmt.Sprintf("%d.%02d", hundredths/100, hundredths%100)
}

// ParseWSJFFactor accepts exact JSON numbers whose value is integral and in
// range. JSON callers may use an integral decimal or exponent spelling.
func ParseWSJFFactor(field string, raw []byte) (int, error) {
	text := strings.TrimSpace(string(raw))
	if value, ok := exactWSJFInteger(text); ok {
		return value, nil
	}
	return 0, fmt.Errorf("%s must be an integer from 1 to 10: %w", field, ErrInvalid)
}

func exactWSJFInteger(text string) (int, bool) {
	if text == "" || text[0] < '0' || text[0] > '9' || !json.Valid([]byte(text)) {
		return 0, false
	}
	mantissa := text
	exponent := 0
	if index := strings.IndexAny(text, "eE"); index >= 0 {
		var err error
		exponent, err = strconv.Atoi(text[index+1:])
		if err != nil || exponent > len(text) || exponent < -len(text) {
			return 0, false
		}
		mantissa = text[:index]
	}
	digits, fraction, _ := strings.Cut(mantissa, ".")
	digits = strings.TrimLeft(digits+fraction, "0")
	significant := strings.TrimRight(digits, "0")
	if len(significant) != 1 {
		return 0, false
	}
	scale := exponent - len(fraction) + len(digits) - len(significant)
	if scale == 0 {
		return int(significant[0] - '0'), true
	}
	return 10, scale == 1 && significant == "1"
}

// ValidateWSJFFactors checks an optional set of evidence factors.
func ValidateWSJFFactors(factors *WSJFFactors) error {
	if factors == nil {
		return nil
	}
	for _, factor := range []struct {
		name  string
		value int
	}{
		{"wsjf_user_value", factors.UserValue},
		{"wsjf_time_criticality", factors.TimeCriticality},
		{"wsjf_risk_reduction", factors.RiskReduction},
		{"wsjf_job_size", factors.JobSize},
	} {
		if factor.value < 1 || factor.value > 10 {
			return fmt.Errorf("%s must be an integer from 1 to 10: %w", factor.name, ErrInvalid)
		}
	}
	return nil
}
