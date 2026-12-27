package accountstate

import (
	"fmt"
	"time"
)

// AllowanceVerdict is the vendor's last verdict on one allowance window, as
// the account_usage row stores it. Empty is "no verdict observed yet".
type AllowanceVerdict string

// The verdicts, spelled as the rows store them.
const (
	VerdictNone           AllowanceVerdict = ""
	VerdictAllowed        AllowanceVerdict = "allowed"
	VerdictAllowedWarning AllowanceVerdict = "allowed_warning"
	VerdictRejected       AllowanceVerdict = "rejected"
)

// Valid reports whether v is one of the stored verdicts.
func (v AllowanceVerdict) Valid() bool {
	switch v {
	case VerdictNone, VerdictAllowed, VerdictAllowedWarning, VerdictRejected:
		return true
	}
	return false
}

// AllowanceFigures is one figured allowance window.
type AllowanceFigures struct {
	// Utilization is the drawn fraction, 0..1.
	Utilization float64
	// ResetsAtS is when the window resets, epoch seconds.
	ResetsAtS int64
	// Verdict is the vendor's last verdict on the window.
	Verdict AllowanceVerdict
	// VerdictResetsAtS is the reset, epoch seconds, of the window instance
	// the verdict is about; 0 when unknown.
	VerdictResetsAtS int64
}

// MonthlySpendFigures is the account's month-to-date spend, in the currency's
// minor unit.
type MonthlySpendFigures struct {
	// SpentMinor is what the account spent this month.
	SpentMinor int64
	// LimitMinor is the monthly limit, nil when the spend is uncapped.
	LimitMinor *int64
	// Currency is the ISO 4217 code both amounts are in.
	Currency string
}

// AccountUsage is the last usage evidence the daemon read for one account
// root: the allowance windows the vendor's rate-limit events and plan-usage
// reads figured, and the monthly spend the plan-usage reads stated.
type AccountUsage struct {
	// ConfigDir is the account root's path.
	ConfigDir string
	// ObservedAt is when the daemon last filed evidence for the account.
	ObservedAt time.Time
	// Weekly, WeeklyOpus, WeeklySonnet and Overage are the figured windows,
	// nil when a window was never figured.
	Weekly       *AllowanceFigures
	WeeklyOpus   *AllowanceFigures
	WeeklySonnet *AllowanceFigures
	Overage      *AllowanceFigures
	// MonthlySpend is the month-to-date spend, nil when none was read.
	MonthlySpend *MonthlySpendFigures
}

// Windows is the usage's windows in accountUsageWindowNames order.
func (u *AccountUsage) Windows() []**AllowanceFigures {
	return []**AllowanceFigures{&u.Weekly, &u.WeeklyOpus, &u.WeeklySonnet, &u.Overage}
}

// Validate refuses what the table cannot faithfully hold.
func (u AccountUsage) Validate() error {
	if u.ConfigDir == "" {
		return fmt.Errorf("wsm: account usage names no account root")
	}
	for _, w := range u.Windows() {
		if *w != nil && !(*w).Verdict.Valid() {
			return fmt.Errorf("wsm: invalid allowance verdict %q", (*w).Verdict)
		}
	}
	if m := u.MonthlySpend; m != nil && m.Currency == "" {
		return fmt.Errorf("wsm: a monthly spend names no currency")
	}
	return nil
}
