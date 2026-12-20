package adapter

import "github.com/nochinsky/baton/internal/types"

// codexSpentPatterns are the strings in a codex failure text (the failure messages
// plus the stderr tail) that mean the account is spent, found in codex 0.179.0: the
// plan/usage limit or credits (quota), or a rate limit (rate). Codex writes a curly
// apostrophe (U+2019) in "You’ve", so the patterns match the part after it.
var codexSpentPatterns = []spentPattern{
	{"hit your usage limit", types.SpentQuota},
	{"usage_limit_reached", types.SpentQuota},
	{"quota_exceeded", types.SpentQuota},
	{"api_spend_limit_exceeded", types.SpentQuota},
	{"purchase more credits", types.SpentQuota},
	{"credits_depleted", types.SpentQuota},
	{"upgrade to plus to continue", types.SpentQuota},
	{"rate_limit_reached", types.SpentRate},
	{"rate limit", types.SpentRate},
}

// codexResetsAt reads the resets_at number a failure event carries, if any: codex says
// when the limit resets in the failure JSON itself (unix seconds), at the top level or
// in the error object.
func codexResetsAt(e *codexEvent) *float64 {
	if e.ResetsAt != nil {
		return e.ResetsAt
	}
	if e.Error != nil {
		return e.Error.ResetsAt
	}
	return nil
}
