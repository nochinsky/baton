package adapter

import "github.com/nochinsky/baton/internal/types"

// agySpentPatterns are the strings in an agy failure text (the error field plus the
// stderr tail) that mean the account is spent, found in agy 1.6.1: the plan/usage
// limit or credits (quota), or a rate limit (rate). agy names no reset time.
var agySpentPatterns = []spentPattern{
	{"quota_exhausted", types.SpentQuota},
	{"individual quota reached", types.SpentQuota},
	{"out of ai credits", types.SpentQuota},
	{"credits balance is too low", types.SpentQuota},
	{"out of prepaid ai credits", types.SpentQuota},
	{"model rate limited", types.SpentRate},
	{"secondary rate limit", types.SpentRate},
}
