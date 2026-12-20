package adapter

import "github.com/nochinsky/baton/internal/types"

// claudeSpentPatterns are the strings in a claude failure text (the error fields plus
// the stderr tail) that mean the account is spent, found in claude 2.1.353: the
// plan/usage limit or credits (quota), or a rate limit (rate). A 429 status shows in
// the error text as "api_error_status 429". claude names no reset time.
var claudeSpentPatterns = []spentPattern{
	{"hit your limit", types.SpentQuota},
	{"hit your usage limit", types.SpentQuota},
	{"out of extra usage", types.SpentQuota},
	{"usage limit reached", types.SpentQuota},
	{"credit balance is too low", types.SpentQuota},
	{"requires usage credits", types.SpentQuota},
	{"exceeds your group's budget", types.SpentQuota},
	{"rate_limit_error", types.SpentRate},
	{"api_error_status 429", types.SpentRate},
	{"temporarily limiting requests", types.SpentRate},
}
