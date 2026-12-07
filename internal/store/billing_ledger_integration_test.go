//go:build integration

package store

import (
	"context"
	"testing"
	"time"
)

func TestBillingLedgerFoldsBeforePagination(t *testing.T) {
	ctx := context.Background()
	s := informationIntegrationStore(t, ctx)
	member := globalUsageIntegrationUser(t, ctx, s, "ledger-member", UserRoleMember)
	other := globalUsageIntegrationUser(t, ctx, s, "ledger-other", UserRoleMember)
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	list := func(fold bool, limit, offset int) BillingState {
		t.Helper()
		page, err := s.GetBillingStateWithLedger(ctx, member.ID, limit, offset, fold)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	operation := func(userID, kind string, when time.Time) {
		t.Helper()
		_, err := s.db.ExecContext(ctx, `INSERT INTO billing_ledger_entries
			(user_id, entry_type, amount_usd, reason, created_at) VALUES ($1, $2, 5, 'test operation', $3)`, userID, kind, when)
		if err != nil {
			t.Fatal(err)
		}
	}
	charges := func(prefix string, n int, when time.Time) {
		t.Helper()
		_, err := s.db.ExecContext(ctx, `INSERT INTO billing_ledger_entries
			(user_id, entry_type, request_id, created_at, amount_usd, actual_cost_usd, charged_usd,
			 personal_charged_usd, group_charged_usd, cash_delta_usd, uncovered_usd)
			SELECT $1, 'usage_charge', 'billing-request-' || $2 || i::text, $3, 3.250000000001, 3.250000000001, 3.000000000001,
			 2.500000000001, 0.5, -1.000000000001, 0.25 FROM generate_series(1, $4::int) AS i`,
			member.ID, prefix, when, n)
		if err != nil {
			t.Fatal(err)
		}
	}
	if page := list(true, 2, 0); len(page.Ledger) != 0 || page.LedgerTotal != 0 {
		t.Fatalf("empty ledger: %+v", page)
	}
	charges("old-", 1, at.Add(-time.Hour))
	if page := list(true, 1, 0); len(page.Ledger) != 1 || page.LedgerTotal != 1 || page.Ledger[0].Summary.Requests != 1 {
		t.Fatalf("requests only: %+v", page)
	}
	operation(member.ID, "recharge", at.Add(-time.Minute))
	charges("a-", 30, at.Add(-30*time.Second))
	operation(other.ID, "adjustment", at)
	charges("b-", 30, at)
	operation(member.ID, "plan_refund", at)
	operation(member.ID, "adjustment", at)
	// A self-use charge has a recorded cost, with no money paid or uncovered.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO billing_ledger_entries
		(user_id, entry_type, request_id, created_at, amount_usd, actual_cost_usd, charged_usd,
		 personal_charged_usd, group_charged_usd, uncovered_usd)
		VALUES ($1,'usage_charge','billing-self-use-request',$2,10,10,0,0,0,0)`, member.ID, at); err != nil {
		t.Fatal(err)
	}
	first, middle, last := list(true, 2, 0), list(true, 2, 2), list(true, 2, 4)
	if len(first.Ledger) != 2 || len(middle.Ledger) != 2 || len(last.Ledger) != 2 ||
		first.LedgerTotal != 6 || middle.LedgerTotal != 6 || last.LedgerTotal != 6 {
		t.Fatalf("unexpected folded pages: %+v %+v %+v", first, middle, last)
	}
	if first.Ledger[0].Summary == nil || first.Ledger[0].Summary.ChargedUSD != "0.000000000000" ||
		first.Ledger[0].Summary.UncoveredUSD != "0.000000000000" || first.Ledger[1].EntryType != "adjustment" ||
		middle.Ledger[0].EntryType != "plan_refund" || last.Ledger[0].EntryType != "recharge" ||
		last.Ledger[0].Reason != "test operation" || last.Ledger[1].Summary.Requests != 1 {
		t.Fatal("folded rows lost the order, non-request details or self-use amounts")
	}
	row := middle.Ledger[1]
	sum := row.Summary
	if row.BillingLedgerEntry != nil || sum == nil || sum.Requests != 60 ||
		sum.ChargedUSD != "180.000000000060" || sum.SubscriptionUSD != "90.000000000000" ||
		sum.CashUSD != "60.000000000060" || sum.GroupUSD != "30.000000000000" || sum.UncoveredUSD != "15.000000000000" ||
		!sum.FirstAt.Equal(at.Add(-30*time.Second)) || !sum.LastAt.Equal(at) {
		t.Fatalf("mixed funding summary: %+v", sum)
	}
	if beyond := list(true, 2, 10); beyond.LedgerTotal != 6 || len(beyond.Ledger) != 0 {
		t.Fatalf("page past end: %+v", beyond)
	}
	raw := list(false, 100, 0)
	if raw.LedgerTotal != 65 || len(raw.Ledger) != 65 || !raw.Ledger[0].SelfUse || raw.Ledger[3].Summary != nil ||
		*raw.Ledger[3].RequestID != "billing-request-b-30" || *raw.Ledger[64].RequestID != "billing-request-old-1" {
		t.Fatalf("unexpected raw ledger: %d entries", len(raw.Ledger))
	}
}
