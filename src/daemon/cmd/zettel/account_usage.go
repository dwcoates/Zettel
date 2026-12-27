package main

import (
	"context"

	"zettel/daemon/internal/state/accountstate"
)

// accountUsageWriter is the state store's account-usage write.
type accountUsageWriter interface {
	SetAccountUsage(ctx context.Context, usage accountstate.AccountUsage) error
}

// accountUsageSink keeps an account root's usage evidence durable for the
// footer (footer.WithAccountUsageSink). The store records its own failure,
// and the footer records the error it is handed.
func accountUsageSink(db accountUsageWriter) func(accountstate.AccountUsage) error {
	return func(usage accountstate.AccountUsage) error {
		return db.SetAccountUsage(context.Background(), usage)
	}
}
