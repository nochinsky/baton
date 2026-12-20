package adapter

import (
	"regexp"
	"time"

	"github.com/nochinsky/baton/internal/types"
)

// vibeSpentPatterns are the strings in a vibe failure text (the stderr tail) that mean
// the account is spent, found in vibe 3.2.7: the plan/usage limit or credits (quota),
// or a rate limit (rate).
var vibeSpentPatterns = []spentPattern{
	{"out of vibe allowance", types.SpentQuota},
	{"usage_limit", types.SpentQuota},
	{"billing_denied", types.SpentQuota},
	{"no credit left", types.SpentQuota},
	{"rate limit exceeded", types.SpentRate},
	{"rate_limited", types.SpentRate},
}

// vibeResetsOn matches "It resets on January 2, 2006." in a failure text, capturing
// the date.
var vibeResetsOn = regexp.MustCompile(`(?i)it resets on ([a-z]+ \d{1,2}, \d{4})`)

// vibeResetAt parses the reset date vibe names in its failure text ("It resets on
// January 2, 2006.") as local midnight of that date, in unix seconds; 0 when the text
// names none or the date does not parse.
func vibeResetAt(text string) float64 {
	m := vibeResetsOn.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	t, err := time.ParseInLocation("January 2, 2006", m[1], time.Local)
	if err != nil {
		return 0
	}
	return float64(t.Unix())
}
