package adapter

import (
	"regexp"
	"strconv"
	"time"

	"github.com/nochinsky/baton/internal/types"
)

// opencodeSpentPatterns are the strings in an opencode failure text (the error
// messages plus the stderr tail) that mean the account is spent, found in opencode
// 2.6.4: the plan/usage limit or credits (quota), or a rate limit (rate).
var opencodeSpentPatterns = []spentPattern{
	{"usage limit reached", types.SpentQuota},
	{"quota-exceeded", types.SpentQuota},
	{"provider.quota", types.SpentQuota},
	{"allowance in third-party apps", types.SpentQuota},
	{"rate limit exceeded", types.SpentRate},
	{"too many requests", types.SpentRate},
	{"provider.rate-limit", types.SpentRate},
}

// opencodeResetsIn matches "It resets in 2h 5m." (d, h, m units) in a failure text,
// capturing the duration.
var opencodeResetsIn = regexp.MustCompile(`(?i)it resets in ((?:\d+\s*[dhm]\s*)+)`)

// opencodeDurationUnit is one number+unit of a captured duration.
var opencodeDurationUnit = regexp.MustCompile(`(\d+)\s*([dhm])`)

// opencodeResetAt parses the relative reset time opencode names in its failure text
// ("It resets in 2h 5m.", "3d 4h") as unix seconds from now; 0 when the text names
// none.
func opencodeResetAt(text string, now time.Time) float64 {
	m := opencodeResetsIn.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	var d time.Duration
	for _, u := range opencodeDurationUnit.FindAllStringSubmatch(m[1], -1) {
		n, err := strconv.Atoi(u[1])
		if err != nil {
			return 0
		}
		switch u[2] {
		case "d":
			d += time.Duration(n) * 24 * time.Hour
		case "h":
			d += time.Duration(n) * time.Hour
		case "m":
			d += time.Duration(n) * time.Minute
		}
	}
	if d == 0 {
		return 0
	}
	return float64(now.Add(d).Unix())
}
