package store

import (
	"context"
	"time"
)

// AccountCPAErrorScope resolves a live OAuth credential and the earliest
// timestamp for which this reader has access. Only a platform Owner passes an
// empty tenant. Every other reader must hold the account now.
func (s *Store) AccountCPAErrorScope(ctx context.Context, account, tenant string, asOf time.Time) (string, time.Time, error) {
	var provider string
	var since time.Time
	err := s.db.QueryRowContext(ctx, `SELECT a.provider,
		CASE WHEN $2 = '' THEN a.created_at ELSE GREATEST(
			a.created_at, $3::timestamptz,
			(SELECT max(e.occurred_at) FROM audit_events e
			 WHERE e.subject_type='upstream_account' AND e.subject_id=a.id AND e.success
			 AND e.event_type IN ('upstream_account.owner_changed','upstream_account.released'))
		) END
		FROM upstream_accounts a
		WHERE a.id=$1 AND a.credential_kind='oauth' AND a.credential_removed_at IS NULL
		  AND a.owner_deleted_at IS NULL AND ($2 = '' OR a.owner_user_id = NULLIF($2,'')::uuid)`,
		account, tenant, asOf.Add(-AuditRetention)).Scan(&provider, &since)
	return provider, since, mapDBError("resolve CPA error history ownership", err)
}
